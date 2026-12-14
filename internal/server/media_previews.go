package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const (
	previewLifetime     = time.Minute
	maxPreviewBytes     = 8 << 20
	previewCacheBytes   = 24 << 20
	previewCacheEntries = 2048
)

// Scope positive access decisions to the Boosty client and account generation.
// CDN addresses and bytes stay on the server and expire together.
type previewKey struct {
	client       *boosty.Client
	generation   uint64
	author, post string
	index        int
}

func newPreviewKey(client *boosty.Client, generation uint64, author, post string, index int) previewKey {
	return previewKey{client, generation, strings.ToLower(author), post, index}
}

type cachedPreview struct {
	address, contentType string
	expires              time.Time
	body                 []byte
}

type previewCache struct {
	mu      sync.Mutex
	entries map[previewKey]cachedPreview
	bytes   int
}

func (c *previewCache) get(key previewKey) cachedPreview {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if !time.Now().Before(entry.expires) {
		c.remove(key)
		return cachedPreview{}
	}
	return entry
}

func (c *previewCache) remove(key previewKey) {
	c.bytes -= len(c.entries[key].body)
	delete(c.entries, key)
}

func (c *previewCache) remember(key previewKey, address string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[previewKey]cachedPreview)
	}
	now := time.Now()
	entry := c.entries[key]
	if entry.address != address || !now.Before(entry.expires) {
		c.remove(key)
		entry = cachedPreview{address: address}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= previewCacheEntries {
		var oldest previewKey
		var expires time.Time
		for candidate, value := range c.entries {
			if expires.IsZero() || value.expires.Before(expires) {
				oldest, expires = candidate, value.expires
			}
		}
		c.remove(oldest)
	}
	entry.expires = now.Add(previewLifetime)
	c.entries[key] = entry
}

func (c *previewCache) store(key previewKey, address, contentType string, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry.address != address || !time.Now().Before(entry.expires) || len(entry.body) != 0 {
		return
	}
	if c.bytes+len(body) > previewCacheBytes {
		for candidate, value := range c.entries {
			if len(value.body) == 0 {
				continue
			}
			c.bytes -= len(value.body)
			value.body, value.contentType = nil, ""
			c.entries[candidate] = value
			if c.bytes+len(body) <= previewCacheBytes {
				break
			}
		}
	}
	entry.body, entry.contentType = body, contentType
	c.entries[key] = entry
	c.bytes += len(body)
}

var errPreviewAddressExpired = errors.New("CDN отклонил ссылку на обложку")

func fetchPreview(ctx context.Context, fetch mediaFetcher, address string) (string, []byte, error) {
	res, err := fetch(ctx, address, "", "")
	if err != nil {
		return "", nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return "", nil, errPreviewAddressExpired
	case http.StatusOK:
	default:
		return "", nil, errors.New("CDN не вернул обложку")
	}
	if res.ContentLength > maxPreviewBytes {
		return "", nil, errors.New("обложка слишком большая")
	}
	rawType := res.Header.Get("Content-Type")
	contentType := safeInlineMediaType(rawType, "image")
	mediaType, _, _ := mime.ParseMediaType(rawType)
	generic := rawType == "" || mediaType == "application/octet-stream"
	if contentType == "" && !generic {
		return "", nil, errors.New("CDN вернул файл вместо обложки")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxPreviewBytes+1))
	if err != nil || len(body) == 0 || len(body) > maxPreviewBytes {
		return "", nil, errors.New("не удалось получить обложку")
	}
	if generic {
		contentType = safeInlineMediaType(http.DetectContentType(body), "image")
		if contentType == "" {
			return "", nil, errors.New("CDN вернул файл вместо обложки")
		}
	}
	return contentType, body, nil
}

func (a *App) serveMediaPreview(w http.ResponseWriter, r *http.Request, client *boosty.Client, author, post string, index int) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	key := newPreviewKey(client, client.CredentialGeneration(), author, post, index)
	entry := a.previews.get(key)
	contentType, body := entry.contentType, entry.body
	var err error
	if entry.address != "" && len(body) == 0 {
		contentType, body, err = fetchPreview(ctx, client.MediaGet, entry.address)
	}
	if entry.address == "" || errors.Is(err, errPreviewAddressExpired) {
		p, postErr := client.Post(ctx, author, post)
		if postErr != nil {
			fail(w, 502, "не удалось обновить данные обложки")
			return
		}
		if !p.HasAccess {
			fail(w, 403, "нет доступа к посту")
			return
		}
		media := boosty.ExtractMedia(p)
		address := ""
		if index < len(media) {
			address = boosty.MediaPreviewURL(media[index])
		}
		if address == "" {
			fail(w, 404, "обложка недоступна")
			return
		}
		if address != entry.address {
			a.previews.remember(key, address)
			entry.address = address
			contentType, body, err = fetchPreview(ctx, client.MediaGet, address)
		}
	}
	if err != nil {
		fail(w, 502, "не удалось загрузить обложку с CDN")
		return
	}
	if key.generation != client.CredentialGeneration() {
		fail(w, 403, "подключение Boosty изменилось")
		return
	}
	a.previews.store(key, entry.address, contentType, body)
	setIsolatedMediaHeaders(w.Header(), "preview", contentType, "image", true)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}
