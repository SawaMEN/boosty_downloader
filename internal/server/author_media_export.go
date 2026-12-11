package server

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

type authorExportEntry struct {
	job   Job
	asset ArchiveAsset
}

// Export only the requesting owner's published archives. Never walk the data
// directory or include raw API responses, credentials or other users' files.
func (a *App) exportAuthorMedia(w http.ResponseWriter, r *http.Request) {
	owner, author := principal(r).ID, r.PathValue("author")
	if !boosty.ValidBlog(author) || !safeArchivePart(author) {
		fail(w, 400, "неверный автор")
		return
	}
	types := make(map[string]bool)
	for _, kind := range strings.Split(r.URL.Query().Get("types"), ",") {
		switch kind {
		case "image", "ok_video", "audio_file", "file":
			types[kind] = true
		default:
			fail(w, 400, "выберите типы медиа")
			return
		}
	}
	jobs, err := a.store.catalogJobs(r.Context(), owner, "mine", a.catalogSQLReads)
	if err != nil {
		fail(w, 409, "медиатека недоступна")
		return
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].PostID < jobs[j].PostID })
	entries := make([]authorExportEntry, 0)
	digests := make(map[string]bool)
	var unlocks []func()
	defer func() {
		for _, unlock := range unlocks {
			unlock()
		}
	}()
	for _, job := range jobs {
		if r.Context().Err() != nil {
			return
		}
		if job.OwnerID != owner || job.Author != author || job.DeletedAt != nil || (job.State != "done" && job.State != "partial") {
			continue
		}
		if len(unlocks) >= 2000 {
			fail(w, 409, "слишком много публикаций для одной выгрузки")
			return
		}
		unlock, ok := a.archiveGates.tryRead(job)
		if !ok {
			fail(w, 409, "один из архивов обновляется; повторите позже")
			return
		}
		unlocks = append(unlocks, unlock)
		if !a.store.archiveTransferJob(job, owner) {
			fail(w, 409, "архив изменился")
			return
		}
		base := a.store.archiveDir(owner, author, job.PostID)
		_, man, err := readArchiveManifestNoFollow(base)
		if err != nil || man.Author != author || man.PostID != job.PostID || !safeArchivePart(job.PostID) {
			fail(w, 409, "повреждён манифест архива")
			return
		}
		names := make(map[string]bool)
		for _, asset := range man.Assets {
			if !types[asset.Type] {
				continue
			}
			if !safeArchivePart(asset.Filename) || names[asset.Filename] || asset.Size <= 0 {
				fail(w, 409, "некорректный файл архива")
				return
			}
			names[asset.Filename] = true
			hash := strings.ToLower(asset.SHA256)
			if decoded, err := hex.DecodeString(hash); err != nil || len(decoded) != 32 {
				fail(w, 409, "нужна проверенная контрольная сумма файла")
				return
			}
			if digests[hash] {
				continue
			}
			f, err := openArchiveRegular(base, "media/"+asset.Filename)
			if err != nil {
				fail(w, 409, "медиа отсутствует")
				return
			}
			info, err := f.Stat()
			_ = f.Close()
			if err != nil || info.Size() != asset.Size || len(entries) >= 5000 {
				fail(w, 409, "размер файла изменился или превышен лимит выгрузки")
				return
			}
			digests[hash] = true
			entries = append(entries, authorExportEntry{job: job, asset: asset})
		}
	}
	if len(entries) == 0 {
		fail(w, 404, "нет подходящих сохранённых медиа")
		return
	}
	transfer := a.archiveTransfer(w, r, entries[0].job)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", author+"-media.zip"))
	w.Header().Set("Cache-Control", "no-store")
	writer := zip.NewWriter(transfer)
	buffer := acquireGuardedCopyBuffer()
	defer releaseGuardedCopyBuffer(buffer)
	for _, item := range entries {
		transfer.allowed = a.archiveTransfer(w, r, item.job).allowed
		if !transfer.permitted() {
			return
		}
		base := a.store.archiveDir(owner, author, item.job.PostID)
		f, err := openArchiveRegular(base, "media/"+item.asset.Filename)
		if err != nil {
			return
		}
		dst, err := writer.CreateHeader(&zip.FileHeader{Name: item.asset.Type+"/"+item.job.PostID+"/"+item.asset.Filename, Method: zip.Store})
		if err == nil {
			hash := sha256.New()
			n, copyErr := copyPortableZIPEntry(r.Context(), dst, io.TeeReader(f, hash), buffer[:archiveTransferChunk])
			if copyErr != nil || n != item.asset.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), item.asset.SHA256) {
				_ = f.Close()
				return
			}
		}
		_ = f.Close()
		if err != nil {
			return
		}
	}
	for _, item := range entries {
		if !a.archiveTransfer(w, r, item.job).permitted() {
			return
		}
	}
	_ = writer.Close()
}
