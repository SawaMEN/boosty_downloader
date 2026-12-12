package server

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const maxSelectedArchiveFiles = 32

// A bounded, owner-only selection from the published manifest. No arbitrary
// filesystem paths, raw post metadata, or unlisted files enter the ZIP.
func (a *App) zipSelectedMedia(w http.ResponseWriter, r *http.Request) {
	job, ok := a.ownedJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	names := query["file"]
	if err != nil || len(query) != 1 || len(names) == 0 || len(names) > maxSelectedArchiveFiles || len(r.URL.RawQuery) > 8192 {
		fail(w, 400, "выберите от 1 до 32 файлов")
		return
	}
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if !safeArchivePart(name) || wanted[name] {
			fail(w, 400, "некорректный выбор файлов")
			return
		}
		wanted[name] = true
	}
	unlock, ready := a.archiveGates.tryRead(job)
	if !ready {
		fail(w, 409, "архив обновляется или восстанавливается")
		return
	}
	defer unlock()
	job, ok = a.ownedJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	base := a.store.archiveDir(job.OwnerID, job.Author, job.PostID)
	_, manifest, err := readArchiveManifestNoFollow(base)
	if err != nil || manifest.Author != job.Author || manifest.PostID != job.PostID {
		fail(w, 409, "повреждён манифест архива")
		return
	}
	entries := make(map[string]ArchiveAsset, len(names))
	for _, asset := range manifest.Assets {
		if !wanted[asset.Filename] {
			continue
		}
		_, duplicate := entries[asset.Filename]
		digest, hashErr := hex.DecodeString(asset.SHA256)
		if duplicate || hashErr != nil || len(digest) != sha256.Size || asset.Size < 0 || asset.Size > maxArchiveMediaSize {
			fail(w, 409, "файл не имеет корректной контрольной суммы")
			return
		}
		f, err := openArchiveRegular(base, "media/"+asset.Filename)
		if err != nil {
			fail(w, 409, "выбранный файл отсутствует")
			return
		}
		info, err := f.Stat()
		_ = f.Close()
		if err != nil || info.Size() != asset.Size {
			fail(w, 409, "размер выбранного файла изменился")
			return
		}
		entries[asset.Filename] = asset
	}
	if len(entries) != len(names) {
		fail(w, 404, "выбранный файл отсутствует в манифесте")
		return
	}
	transfer := a.archiveTransfer(w, r, job)
	if !transfer.permitted() {
		fail(w, 403, "доступ к архиву отозван")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "selected-media.zip"))
	w.Header().Set("Cache-Control", "private, no-store")
	writer := zip.NewWriter(transfer)
	buffer := acquireGuardedCopyBuffer()
	defer releaseGuardedCopyBuffer(buffer)
	for _, name := range names {
		if !transfer.permitted() {
			return
		}
		asset := entries[name]
		f, err := openArchiveRegular(base, "media/"+name)
		if err != nil {
			return
		}
		dst, err := writer.CreateHeader(&zip.FileHeader{Name: "media/" + name, Method: zip.Store})
		if err != nil {
			_ = f.Close()
			return
		}
		hash := sha256.New()
		n, copyErr := copyPortableZIPEntry(r.Context(), dst, io.TeeReader(io.LimitReader(f, asset.Size+1), hash), buffer[:archiveTransferChunk])
		closeErr := f.Close()
		if copyErr != nil || closeErr != nil || n != asset.Size || !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), asset.SHA256) {
			// No valid central directory is emitted on corruption or revocation.
			return
		}
	}
	if transfer.permitted() {
		_ = writer.Close()
	}
}
