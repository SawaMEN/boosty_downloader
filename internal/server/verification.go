package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
)

type AssetVerification struct {
	Filename string `json:"filename"`
	State    string `json:"state"`
	Size     int64  `json:"size"`
}
type ArchiveVerification struct {
	Valid     bool                `json:"valid"`
	Partial   bool                `json:"partial"`
	Verified  int                 `json:"verified"`
	Missing   int                 `json:"missing"`
	Damaged   int                 `json:"damaged"`
	Unchecked int                 `json:"unchecked"`
	Total     int                 `json:"total"`
	Items     []AssetVerification `json:"items"`
	HTMLState string              `json:"htmlState"`
}

func verifyArchive(base string) (ArchiveVerification, error) {
	return verifyArchiveContext(context.Background(), base, "", "")
}

func verifyArchiveContext(ctx context.Context, base, author, post string) (ArchiveVerification, error) {
	if err := ctx.Err(); err != nil {
		return ArchiveVerification{}, err
	}
	// The verification endpoint also must not follow archive symlinks.
	// Reading manifest.json via os.ReadFile would bypass the protections
	// already used by media downloads, shared ZIPs, and offline previews.
	raw, manifest, err := readArchiveManifestNoFollow(base)
	if err != nil {
		return ArchiveVerification{}, err
	}
	if (author != "" && manifest.Author != author) || (post != "" && manifest.PostID != post) {
		return ArchiveVerification{}, errors.New("манифест принадлежит другой публикации")
	}
	result := ArchiveVerification{
		Valid: true,
		Partial: len(manifest.Failures) > 0 ||
			manifest.CommentsStatus == "частично" || manifest.CommentsStatus == "ошибка получения",
		Total: len(manifest.Assets), Items: []AssetVerification{},
	}
	result.HTMLState = verifyArchiveHTML(base)
	counts := make(map[string]int, len(manifest.Assets))
	for _, asset := range manifest.Assets {
		counts[asset.Filename]++
	}
	for _, asset := range manifest.Assets {
		if err := ctx.Err(); err != nil {
			return ArchiveVerification{}, err
		}
		v := AssetVerification{Filename: asset.Filename, Size: asset.Size}
		if !safeArchivePart(asset.Filename) || !asset.validSize() || counts[asset.Filename] != 1 {
			v.State = "damaged"
		} else {
			// openArchiveRegular pins every directory and final file using
			// openat(O_NOFOLLOW); never Lstat then reopen a path for hashing.
			file, openErr := openArchiveRegular(base, "media/"+asset.Filename)
			switch {
			case errors.Is(openErr, os.ErrNotExist):
				v.State = "missing"
			case openErr != nil:
				v.State = "damaged"
			default:
				info, statErr := file.Stat()
				switch {
				case statErr != nil || info.Size() != asset.Size || info.Size() > maxArchiveMediaSize:
					v.State = "damaged"
				case asset.SHA256 == "":
					v.State = "unchecked"
				case len(asset.SHA256) != 64:
					v.State = "damaged"
				default:
					if _, err := hex.DecodeString(asset.SHA256); err != nil {
						v.State = "damaged"
					} else {
						// Only hash the already-open descriptor. A concurrent
						// rename cannot replace the bytes under this handle.
						digest := sha256.New()
						n, readErr := io.Copy(digest, io.LimitReader(sqliteContextReader{ctx: ctx, file: file}, maxArchiveMediaSize+1))
						after, statErr := file.Stat()
						if readErr != nil || statErr != nil || n != asset.Size ||
							after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) ||
							!strings.EqualFold(hex.EncodeToString(digest.Sum(nil)), asset.SHA256) {
							v.State = "damaged"
						} else {
							v.State = "verified"
						}
					}
				}
				if closeErr := file.Close(); closeErr != nil {
					v.State = "damaged"
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return ArchiveVerification{}, err
		}
		switch v.State {
		case "missing":
			result.Missing++
		case "damaged":
			result.Damaged++
		case "unchecked":
			result.Unchecked++
		case "verified":
			result.Verified++
		}
		result.Items = append(result.Items, v)
	}
	if err := ctx.Err(); err != nil {
		return ArchiveVerification{}, err
	}
	// A verifier must not certify media against a manifest that changed
	// during the scan. Internal writers are excluded by the archive gate.
	current, _, err := readArchiveManifestNoFollow(base)
	if err != nil || !bytes.Equal(raw, current) {
		return ArchiveVerification{}, errors.New("манифест изменился во время проверки")
	}
	result.Valid = result.HTMLState == "present" && result.Missing == 0 && result.Damaged == 0 && result.Unchecked == 0
	return result, nil
}

// HTML is not hashed by legacy manifests. Report only structural presence,
// never imply that its content was authenticated by a media digest.
func verifyArchiveHTML(base string) string {
	file, err := openArchiveRegular(base, "index.html")
	if errors.Is(err, os.ErrNotExist) {
		return "missing"
	}
	if err != nil {
		return "damaged"
	}
	info, err := file.Stat()
	closeErr := file.Close()
	if err != nil || closeErr != nil || info.Size() <= 0 {
		return "damaged"
	}
	return "present"
}

// Explicit user action: hashes can be expensive for multi-gigabyte archives.
func (a *App) verifyJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.ownedJob(r)
	if !ok || (j.State != "done" && j.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	unlock, ready := a.archiveGates.tryRead(j)
	if !ready {
		fail(w, http.StatusConflict, "архив обновляется или восстанавливается")
		return
	}
	defer unlock()
	j, ok = a.ownedJob(r)
	if !ok || (j.State != "done" && j.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	result, err := verifyArchiveContext(r.Context(), a.store.archiveDir(j.OwnerID, j.Author, j.PostID), j.Author, j.PostID)
	if r.Context().Err() != nil {
		return
	}
	if err != nil {
		fail(w, 500, "не удалось проверить целостность архива")
		return
	}
	// Soft deletion can revoke admission without acquiring the read gate.
	// Do not disclose the verification result if the job is no longer owned.
	current, ok := a.ownedJob(r)
	if !ok || current.ID != j.ID || current.OwnerID != j.OwnerID ||
		current.Author != j.Author || current.PostID != j.PostID || !current.CreatedAt.Equal(j.CreatedAt) {
		fail(w, 404, "архив не найден")
		return
	}
	reply(w, 200, result)
}
