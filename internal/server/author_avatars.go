package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const (
	maxAuthorAvatarBytes   = 512 << 10
	maxCachedAuthorAvatars = 256
	maxKnownAuthorAvatars  = 4096
	authorAvatarTTL        = 24 * time.Hour
)

type authorAvatarKey struct {
	owner, blog string
}

type authorAvatarSource struct {
	mu           sync.Mutex
	remote, file string
	flight       *authorAvatarFlight
	retryAfter   time.Time
}

type authorAvatarFlight struct {
	done chan struct{}
	data []byte
}

type authorAvatarCache struct {
	mu, diskMu sync.Mutex
	sources    map[authorAvatarKey]*authorAvatarSource
}

// Only URLs observed in Boosty responses can be fetched by the image endpoint.
// The browser receives a local URL and each registration belongs to its viewer.
func (c *authorAvatarCache) address(owner, blog, remote string) string {
	if !boosty.ValidBlog(blog) || remote == "" {
		return ""
	}
	key := authorAvatarKey{owner, strings.ToLower(blog)}
	c.mu.Lock()
	defer c.mu.Unlock()
	source := c.sources[key]
	if source == nil || source.remote != remote {
		if c.sources == nil {
			c.sources = make(map[authorAvatarKey]*authorAvatarSource)
		}
		if len(c.sources) >= maxKnownAuthorAvatars && source == nil {
			for evicted := range c.sources {
				delete(c.sources, evicted)
				break
			}
		}
		digest := sha256.Sum256([]byte(owner + "\x00" + key.blog + "\x00" + remote))
		source = &authorAvatarSource{remote: remote, file: hex.EncodeToString(digest[:])}
		c.sources[key] = source
	}
	return "/api/author-avatar/" + url.PathEscape(key.blog) + "?v=" + source.file[:16]
}

func authorAvatarType(data []byte) string {
	switch kind := http.DetectContentType(data); kind {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
		return kind
	}
	return ""
}

func readCachedAvatar(dir, name string) []byte {
	f, err := openArchiveRegular(dir, name)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() > maxAuthorAvatarBytes || time.Since(info.ModTime()) >= authorAvatarTTL {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, maxAuthorAvatarBytes+1))
	if err != nil || len(data) > maxAuthorAvatarBytes || authorAvatarType(data) == "" {
		return nil
	}
	return data
}

func (c *authorAvatarCache) store(dir, name string, data []byte) {
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var files []os.FileInfo
	for _, entry := range entries {
		if entry.Name() == name || len(entry.Name()) != 64 || !entry.Type().IsRegular() {
			continue
		}
		if _, err := hex.DecodeString(entry.Name()); err != nil {
			continue
		}
		if info, err := entry.Info(); err == nil {
			files = append(files, info)
		}
	}
	if len(files) >= maxCachedAuthorAvatars {
		slices.SortFunc(files, func(a, b os.FileInfo) int { return a.ModTime().Compare(b.ModTime()) })
		for _, file := range files[:len(files)-maxCachedAuthorAvatars+1] {
			if err := os.Remove(filepath.Join(dir, file.Name())); err != nil && !os.IsNotExist(err) {
				return
			}
		}
	}
	_ = writeAtomic(filepath.Join(dir, name), data)
}

func fetchAvatar(ctx context.Context, remote string, fetch mediaFetcher) []byte {
	response, err := fetch(ctx, remote, "", "")
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxAuthorAvatarBytes {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAuthorAvatarBytes+1))
	if err != nil || len(data) > maxAuthorAvatarBytes || authorAvatarType(data) == "" {
		return nil
	}
	return data
}

func (c *authorAvatarCache) image(ctx context.Context, dir string, key authorAvatarKey, fetch mediaFetcher) []byte {
	c.mu.Lock()
	source := c.sources[key]
	c.mu.Unlock()
	if source == nil {
		return nil
	}
	source.mu.Lock()
	if cached := readCachedAvatar(dir, source.file); cached != nil {
		source.mu.Unlock()
		return cached
	}
	if running := source.flight; running != nil {
		source.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil
		case <-running.done:
			return running.data
		}
	}
	if time.Now().Before(source.retryAfter) {
		source.mu.Unlock()
		return nil
	}
	flight := &authorAvatarFlight{done: make(chan struct{})}
	source.flight = flight
	source.mu.Unlock()

	downloadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	data := fetchAvatar(downloadCtx, source.remote, fetch)
	cancel()
	if data != nil {
		c.store(dir, source.file, data)
	}
	source.mu.Lock()
	if data == nil && ctx.Err() == nil {
		source.retryAfter = time.Now().Add(time.Minute)
	}
	flight.data = data
	source.flight = nil
	close(flight.done)
	source.mu.Unlock()
	return data
}

func (a *App) authorAvatar(w http.ResponseWriter, r *http.Request) {
	blog := r.PathValue("author")
	if !boosty.ValidBlog(blog) {
		http.NotFound(w, r)
		return
	}
	owner := principal(r).ID
	dir := filepath.Join(a.store.root, "author-avatars")
	data := a.authorAvatars.image(r.Context(), dir, authorAvatarKey{owner, strings.ToLower(blog)},
		func(ctx context.Context, raw, byteRange, ifRange string) (*http.Response, error) {
			client, err := a.client(owner)
			if err != nil {
				return nil, err
			}
			return client.MediaGet(ctx, raw, byteRange, ifRange)
		})
	if data == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", authorAvatarType(data))
	w.Header().Set("Content-Length", fmt.Sprint(len(data)))
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Add("Vary", "Cookie")
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}
