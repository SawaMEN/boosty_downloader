package server

import (
	"bufio"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const (
	playbackManifestType = "application/vnd.apple.mpegurl"
	playbackResourcePath = "/api/playback/hls/"
	playbackMaxURL       = 4096
	playbackAsset        = byte(255)
	playbackLifetime     = 4 * time.Hour
)

const playbackTokenHeader = 9

var errPlaybackManifest = errors.New("Boosty вернул неподдерживаемый плейлист HLS")

// Encrypt upstream addresses so CDN credentials never appear in the HTML,
// playlists, browser requests or HTTP logs. Resource tickets are also tied to
// the authenticated session that opened the post and expire with playback.
type playbackTickets struct {
	cipher  cipher.AEAD
	binding []byte
}

func (a *App) playbackTickets(r *http.Request) playbackTickets {
	derive := hmac.New(sha256.New, a.store.key)
	_, _ = derive.Write([]byte("boosty-hls-playback-v1"))
	block, _ := aes.NewCipher(derive.Sum(nil))
	box, _ := cipher.NewGCM(block)
	return playbackTickets{box, []byte(sessionToken(r))}
}

func (t playbackTickets) seal(address string, depth byte, expires time.Time) (string, error) {
	if len(address) == 0 || len(address) > playbackMaxURL {
		return "", errPlaybackManifest
	}
	nonce := make([]byte, t.cipher.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	raw := make([]byte, playbackTokenHeader, playbackTokenHeader+len(address))
	binary.BigEndian.PutUint64(raw, uint64(expires.Unix()))
	raw[8] = depth
	raw = append(raw, address...)
	return base64.RawURLEncoding.EncodeToString(t.cipher.Seal(nonce, nonce, raw, t.binding)), nil
}

func (t playbackTickets) open(token string, now time.Time) (address string, depth byte, expires time.Time, ok bool) {
	nonceSize := t.cipher.NonceSize()
	if len(token) > base64.RawURLEncoding.EncodedLen(playbackMaxURL+playbackTokenHeader+nonceSize+t.cipher.Overhead()) {
		return "", 0, time.Time{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(data) <= nonceSize {
		return "", 0, time.Time{}, false
	}
	raw, err := t.cipher.Open(nil, data[:nonceSize], data[nonceSize:], t.binding)
	if err != nil || len(raw) <= playbackTokenHeader {
		return "", 0, time.Time{}, false
	}
	expires = time.Unix(int64(binary.BigEndian.Uint64(raw)), 0)
	return string(raw[playbackTokenHeader:]), raw[8], expires, expires.After(now)
}

// Only rewrite resource-bearing tags understood by the browser player. Omit
// optional tags with unrelated URLs, and reject encrypted or live playlists.
var playbackURIAttribute = regexp.MustCompile(`(^|,)[ \t]*URI="([^"]+)"`)

func rewritePlaybackManifest(raw []byte, base string, depth byte, expires time.Time, tickets playbackTickets) (string, error) {
	if len(raw) == 0 || len(raw) > maxHLSManifestBytes || depth >= maxHLSDepth {
		return "", errPlaybackManifest
	}
	scan := bufio.NewScanner(strings.NewReader(strings.TrimPrefix(string(raw), "\ufeff")))
	scan.Buffer(make([]byte, 8192), playbackMaxURL*2)
	if !scan.Scan() || strings.TrimSpace(scan.Text()) != "#EXTM3U" {
		return "", errPlaybackManifest
	}
	var out strings.Builder
	out.WriteString("#EXTM3U\n")
	type reference struct {
		address string
		depth   byte
	}
	links := make(map[reference]string)
	resolve := func(raw string, childDepth byte) (string, error) {
		address, err := hlsResourceURL(base, raw)
		if err != nil || strings.Contains(raw, "{") {
			return "", errPlaybackManifest
		}
		ref := reference{address, childDepth}
		if link, ok := links[ref]; ok {
			return link, nil // Keep URI identity for implicit byte ranges.
		}
		if len(links) >= maxHLSSegments {
			return "", errPlaybackManifest
		}
		token, err := tickets.seal(address, childDepth, expires)
		if err != nil {
			return "", err
		}
		link := playbackResourcePath + token
		links[ref] = link
		return link, nil
	}

	var segments, variants int
	var nextIsVariant, endList bool
	for scan.Scan() {
		line := strings.TrimSpace(scan.Text())
		if line == "" {
			continue
		}
		tag, value, _ := strings.Cut(line, ":")
		switch tag {
		case "#EXT-X-STREAM-INF":
			if nextIsVariant || segments > 0 {
				return "", errPlaybackManifest
			}
			nextIsVariant = true
		case "#EXT-X-MEDIA", "#EXT-X-MAP":
			attributes, err := hlsMasterAttributeList(value)
			if err != nil {
				return "", errPlaybackManifest
			}
			uri, exists := attributes["URI"]
			if exists {
				bounds := playbackURIAttribute.FindStringSubmatchIndex(value)
				if len(bounds) != 6 || value[bounds[4]:bounds[5]] != uri {
					return "", errPlaybackManifest
				}
				childDepth := playbackAsset
				if tag == "#EXT-X-MEDIA" {
					childDepth = depth + 1
				}
				link, err := resolve(uri, childDepth)
				if err != nil {
					return "", err
				}
				line = tag + ":" + value[:bounds[4]] + link + value[bounds[5]:]
			} else if tag == "#EXT-X-MAP" {
				return "", errPlaybackManifest
			}
		case "#EXT-X-KEY":
			attributes, err := hlsMasterAttributeList(value)
			if err != nil || attributes["METHOD"] != "NONE" {
				return "", errPlaybackManifest
			}
			continue
		case "#EXT-X-DEFINE", "#EXT-X-SESSION-KEY", "#EXT-X-PART", "#EXT-X-PRELOAD-HINT", "#EXT-X-SKIP":
			return "", errPlaybackManifest
		case "#EXT-X-ENDLIST":
			endList = true
		case "#EXT-X-INDEPENDENT-SEGMENTS", "#EXT-X-VERSION", "#EXT-X-TARGETDURATION", "#EXT-X-MEDIA-SEQUENCE",
			"#EXT-X-DISCONTINUITY-SEQUENCE", "#EXT-X-DISCONTINUITY", "#EXT-X-PLAYLIST-TYPE",
			"#EXT-X-BYTERANGE", "#EXT-X-START", "#EXT-X-GAP", "#EXTINF":
			// These tags do not contain resources. EXTINF titles needn't leave the server.
			if tag == "#EXTINF" {
				duration, _, _ := strings.Cut(value, ",")
				line = tag + ":" + duration + ","
			}
		default:
			if strings.HasPrefix(line, "#") {
				continue
			}
			if endList {
				return "", errPlaybackManifest
			}
			childDepth := playbackAsset
			if nextIsVariant {
				childDepth = depth + 1
				variants++
				nextIsVariant = false
			} else {
				segments++
			}
			var err error
			line, err = resolve(line, childDepth)
			if err != nil {
				return "", err
			}
		}
		out.WriteString(line)
		out.WriteByte('\n')
		if out.Len() > 8*maxHLSManifestBytes {
			return "", errPlaybackManifest
		}
	}
	if scan.Err() != nil || nextIsVariant || (variants > 0 && segments > 0) || (variants == 0 && (!endList || segments == 0)) {
		return "", errPlaybackManifest
	}
	return out.String(), nil
}

func servePlaybackManifest(w http.ResponseWriter, ctx context.Context, c *boosty.Client, address string,
	depth byte, expires time.Time, tickets playbackTickets) {
	res, err := c.MediaGet(ctx, address, "", "")
	if err != nil {
		fail(w, 502, "не удалось открыть плейлист Boosty")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > maxHLSManifestBytes || !hlsIdentityEncoding(res) {
		fail(w, 502, "Boosty не выдал плейлист для просмотра")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxHLSManifestBytes+1))
	if err != nil {
		fail(w, 502, "не удалось прочитать плейлист Boosty")
		return
	}
	if res.Request != nil && res.Request.URL != nil {
		address = res.Request.URL.String()
	}
	manifest, err := rewritePlaybackManifest(raw, address, depth, expires, tickets)
	if err != nil {
		fail(w, 502, errPlaybackManifest.Error())
		return
	}
	setIsolatedMediaHeaders(w.Header(), "playback.m3u8", playbackManifestType, "ok_video", true)
	w.Header().Set("Content-Length", strconv.Itoa(len(manifest)))
	_, _ = io.WriteString(w, manifest)
}

func (a *App) playbackHLSResource(w http.ResponseWriter, r *http.Request) {
	tickets := a.playbackTickets(r)
	address, depth, expires, ok := tickets.open(r.PathValue("token"), time.Now())
	if !ok {
		fail(w, 404, "ссылка воспроизведения истекла")
		return
	}
	c, err := a.client(principal(r).ID)
	if err != nil {
		fail(w, 502, "ошибка авторизации Boosty")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if depth != playbackAsset {
		servePlaybackManifest(w, ctx, c, address, depth, expires, tickets)
		return
	}
	res, err := c.MediaGet(ctx, address, r.Header.Get("Range"), "")
	if err != nil {
		fail(w, 502, "не удалось получить сегмент Boosty")
		return
	}
	defer res.Body.Close()
	if (res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent) ||
		res.ContentLength > maxHLSSegmentBytes || !hlsIdentityEncoding(res) {
		fail(w, 502, "сегмент Boosty недоступен")
		return
	}
	setIsolatedMediaHeaders(w.Header(), "segment", res.Header.Get("Content-Type"), "", true)
	for _, name := range []string{"Content-Range", "Accept-Ranges", "Content-Length"} {
		if value := res.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, maxHLSSegmentBytes))
}
