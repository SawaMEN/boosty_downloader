package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// All media is written to a private .part file first. A partial file is resumed
// only when its server-issued validator is available for If-Range; otherwise it
// is restarted so a replaced media object cannot silently corrupt an archive.
const maxArchiveMediaSize int64 = 10 << 30

type mediaFetcher func(context.Context, string, string, string) (*http.Response, error)

type partialMedia struct {
	Validator      string `json:"validator"`
	Total          int64  `json:"total"`
	URLSHA256      string `json:"urlSha256"`
	FinalURLSHA256 string `json:"finalUrlSha256"`
}

func mediaResponseURL(res *http.Response, requested string) string {
	if res.Request != nil && res.Request.URL != nil {
		return res.Request.URL.String()
	}
	return requested
}

func usableValidator(h http.Header) string {
	// Only a strong entity tag can establish byte identity. Last-Modified
	// has insufficient resolution for a changed object of the same size.
	tag := strings.TrimSpace(h.Get("ETag"))
	if len(tag) < 3 || len(tag) > 1024 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return ""
	}
	for i := 1; i < len(tag)-1; i++ {
		if tag[i] < 0x21 || tag[i] == '"' || tag[i] == 0x7f {
			return ""
		}
	}
	return tag
}

func partialMediaURLHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func readPartialMedia(path string) (partialMedia, error) {
	var state partialMedia
	f, err := openArchiveRegular(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return state, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return state, errors.New("неверные метаданные частичного файла")
	}
	err = json.Unmarshal(raw, &state)
	return state, err
}

func parseByteRange(s string) (start, end, total int64, err error) {
	if !strings.HasPrefix(s, "bytes ") {
		return 0, 0, 0, errors.New("CDN не передал Content-Range")
	}
	bounds, full, ok := strings.Cut(strings.TrimPrefix(s, "bytes "), "/")
	if !ok || full == "*" {
		return 0, 0, 0, errors.New("неизвестен полный размер Content-Range")
	}
	from, to, ok := strings.Cut(bounds, "-")
	if !ok {
		return 0, 0, 0, errors.New("неверный Content-Range")
	}
	start, err = strconv.ParseInt(from, 10, 64)
	if err != nil {
		return
	}
	end, err = strconv.ParseInt(to, 10, 64)
	if err != nil {
		return
	}
	total, err = strconv.ParseInt(full, 10, 64)
	if err != nil {
		return
	}
	if start < 0 || end < start || total <= end || total > maxArchiveMediaSize {
		err = errors.New("недопустимые границы Content-Range")
	}
	return
}

func fileDigest(path string) (int64, string, error) {
	return fileDigestContext(context.Background(), path)
}

func fileDigestContext(ctx context.Context, path string) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	f, err := openArchiveRegular(filepath.Dir(path), filepath.Base(path))
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(sqliteContextReader{ctx: ctx, file: f}, maxArchiveMediaSize+1))
	if err != nil {
		return 0, "", err
	}
	if n > maxArchiveMediaSize {
		return 0, "", errors.New("файл превышает лимит размера")
	}
	after, err := f.Stat()
	if err != nil || n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return 0, "", errors.New("файл изменился во время вычисления SHA-256")
	}
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func verifyAsset(path string, asset ArchiveAsset) (bool, error) {
	if len(asset.SHA256) != 64 {
		return false, nil // Older archives have no digest and must be revalidated by downloading.
	}
	if !asset.validSize() {
		return false, nil
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != asset.Size {
		return false, nil
	}
	size, digest, err := fileDigest(path)
	return err == nil && size == asset.Size && strings.EqualFold(digest, asset.SHA256), err
}

func downloadFile(ctx context.Context, clientMedia mediaFetcher, raw, dest string, expected int64) (int64, string, error) {
	if raw == "" {
		return 0, "", errors.New("медиа без URL")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return 0, "", errors.New("неверная ссылка на медиа")
	}
	remotePath := strings.ToLower(u.Path)
	if strings.HasSuffix(remotePath, ".m3u8") || strings.HasSuffix(remotePath, ".mpd") {
		return 0, "", errors.New("HLS/DASH требует загрузки плейлиста и всех сегментов")
	}
	if expected > maxArchiveMediaSize {
		return 0, "", errors.New("медиа превышает предел 10 ГиБ")
	}
	tmp, sidecar := dest+".part", dest+".part.meta"
	urlHash := partialMediaURLHash(raw)
	video := strings.EqualFold(filepath.Ext(dest), ".mp4")
	var state partialMedia
	var existing int64
	resetPartial := func() error {
		if err := discardMediaPartial(ctx, tmp); err != nil {
			return err
		}
		if err := os.Remove(sidecar); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	retryFresh := func(reason string) (int64, string, error) {
		if err := resetPartial(); err != nil {
			return 0, "", err
		}
		return 0, "", fmt.Errorf("%w: %s", errMediaIncomplete, reason)
	}
	if info, err := os.Lstat(tmp); err == nil {
		if !info.Mode().IsRegular() {
			return 0, "", errors.New("необычный тип частичного файла")
		}
		existing = info.Size()
		var metaErr error
		state, metaErr = readPartialMedia(sidecar)
		h := http.Header{"Etag": []string{state.Validator}}
		if metaErr != nil || usableValidator(h) != state.Validator || state.Validator == "" ||
			state.URLSHA256 != urlHash || !validCheckpointSHA256(state.FinalURLSHA256) ||
			state.Total <= existing || state.Total > maxArchiveMediaSize ||
			existing <= 0 || (expected > 0 && state.Total != expected) {
			existing = 0
			if err := resetPartial(); err != nil {
				return 0, "", err
			}
		}
	} else if !os.IsNotExist(err) {
		return 0, "", err
	}

	rangeHeader, ifRange := "", ""
	if existing > 0 {
		rangeHeader = fmt.Sprintf("bytes=%d-", existing)
		ifRange = state.Validator
	}
	res, err := clientMedia(ctx, raw, rangeHeader, ifRange)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	if existing > 0 && res.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return retryFresh("CDN отклонил сохранённый диапазон")
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
		return 0, "", &mediaHTTPError{status: res.StatusCode}
	}
	// HLS and DASH playlists are NOT MP4 files. They require a separate
	// segment downloader/FFmpeg pipeline and are never archived as .mp4.
	ct := strings.ToLower(strings.Split(res.Header.Get("Content-Type"), ";")[0])
	if strings.Contains(ct, "mpegurl") || ct == "application/dash+xml" || ct == "application/vnd.ms-sstr+xml" {
		return 0, "", errors.New("HLS/DASH требует отдельного загрузчика сегментов")
	}
	if video && (ct == "text/html" || ct == "application/json" || ct == "text/plain") {
		return 0, "", errors.New("CDN вернул страницу вместо видео")
	}

	encoding := strings.TrimSpace(res.Header.Get("Content-Encoding"))
	if res.Uncompressed || (encoding != "" && !strings.EqualFold(encoding, "identity")) {
		return retryFresh("CDN вернул закодированное представление")
	}
	total, responseBytes := int64(-1), res.ContentLength
	finalURLHash := partialMediaURLHash(mediaResponseURL(res, raw))
	if res.StatusCode == http.StatusPartialContent {
		if existing == 0 {
			return retryFresh("CDN вернул незапрошенный диапазон")
		}
		var start, end int64
		start, end, total, err = parseByteRange(res.Header.Get("Content-Range"))
		if err != nil || start != existing {
			return retryFresh("CDN вернул неверный Content-Range")
		}
		responseBytes = end - start + 1
		if res.ContentLength >= 0 && res.ContentLength != responseBytes {
			return retryFresh("CDN вернул неверный Content-Length диапазона")
		}
		if state.Total != total || usableValidator(res.Header) != state.Validator {
			return retryFresh("CDN не подтвердил прежний размер и сильный ETag")
		}
		if state.FinalURLSHA256 != finalURLHash {
			return retryFresh("конечный адрес CDN изменился")
		}
	} else {
		// An ignored If-Range means the server sent a fresh complete object.
		existing = 0
		if res.ContentLength >= 0 {
			total = res.ContentLength
		}
	}
	if total > maxArchiveMediaSize {
		return 0, "", errors.New("медиа превышает предел 10 ГиБ")
	}
	if expected > 0 && total >= 0 && expected != total {
		return 0, "", errors.New("Boosty и CDN сообщили разные размеры медиа")
	}
	if existing == 0 {
		// Never truncate a previously charged partial in place. Discard
		// it first and credit only bytes charged by this recovery scope.
		if err := resetPartial(); err != nil {
			return 0, "", err
		}
		state = partialMedia{
			Validator: usableValidator(res.Header), Total: total,
			URLSHA256: urlHash, FinalURLSHA256: finalURLHash,
		}
		if state.Validator != "" && state.Total > 0 {
			if err := writeJSON(sidecar, state); err != nil {
				return 0, "", err
			}
		}
	}
	flag := os.O_CREATE | os.O_WRONLY
	if existing == 0 {
		flag |= os.O_TRUNC
	} else {
		flag |= os.O_APPEND
	}
	f, err := os.OpenFile(tmp, flag, 0600)
	if err != nil {
		return 0, "", err
	}
	// Read one additional byte to reject a response larger than the limit.
	limit := maxArchiveMediaSize - existing
	if responseBytes >= 0 {
		limit = min(limit, responseBytes)
	}
	run := beginDirectDownload(ctx, existing, total)
	n, copyErr := guardedCopy(ctx, currentDownloadWriter{out: f, run: run}, io.LimitReader(res.Body, limit+1))
	syncErr := f.Sync()
	closeErr := f.Close()
	if n > limit {
		if err := resetPartial(); err != nil {
			return 0, "", err
		}
		if copyErr != nil && fatalArchiveMediaError(copyErr) {
			return 0, "", copyErr
		}
		return 0, "", fmt.Errorf("%w: CDN передал больше байтов, чем объявлено", errMediaIncomplete)
	}
	// A partial that failed its durability checks must never be reused.
	// Keep cancellation and disk errors visible to the archive worker.
	if syncErr != nil || closeErr != nil {
		return 0, "", errors.Join(copyErr, syncErr, closeErr, resetPartial())
	}
	size := existing + n
	// Persist the .part and sidecar directory entries before returning an
	// interrupted transfer to a future checkpoint/resume caller.
	if copyErr != nil || (responseBytes >= 0 && n != responseBytes) || (total >= 0 && size != total) {
		dir, dirErr := os.Open(filepath.Dir(tmp))
		if dirErr == nil {
			dirErr = errors.Join(dir.Sync(), dir.Close())
		}
		if dirErr != nil {
			return 0, "", errors.Join(copyErr, dirErr, resetPartial())
		}
	}
	if copyErr != nil {
		return 0, "", copyErr
	}
	if size > maxArchiveMediaSize {
		_ = discardMediaPartial(ctx, tmp)
		_ = os.Remove(sidecar)
		return 0, "", errors.New("медиа превышает предел 10 ГиБ")
	}
	if responseBytes >= 0 && n != responseBytes {
		return 0, "", fmt.Errorf("%w: CDN передал неполный файл", errMediaIncomplete)
	}
	if total >= 0 && size != total {
		if size < total {
			return 0, "", errMediaIncomplete
		}
		return 0, "", errors.New("несовпадение полного размера файла")
	}
	if expected > 0 && size != expected {
		return 0, "", errors.New("несовпадение размера с метаданными Boosty")
	}
	if video && size == 0 {
		return retryFresh("CDN вернул пустое видео")
	}
	hashedSize, digest, err := fileDigestContext(ctx, tmp)
	if ctx.Err() != nil {
		return 0, "", ctx.Err()
	}
	if err != nil || hashedSize != size {
		return 0, "", errors.New("ошибка контрольной суммы медиа")
	}
	if err := os.Rename(tmp, dest); err != nil {
		return 0, "", err
	}
	_ = os.Remove(sidecar)
	// Synchronize the directory entry after the atomic final rename.
	if dir, err := os.Open(filepath.Dir(dest)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return size, digest, nil
}
