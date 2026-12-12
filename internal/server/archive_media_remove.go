package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// Only remove entries already declared by this exact published manifest.
// Derivatives of a removed original cannot remain independently accessible.
func selectArchiveMediaRemoval(man ArchiveManifest, names []string) ([]ArchiveAsset, []ArchiveAsset, error) {
	if len(names) == 0 || len(names) > maxSelectedArchiveFiles {
		return nil, nil, errors.New("выберите от 1 до 32 файлов")
	}
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		if !safeArchivePart(name) || wanted[name] {
			return nil, nil, errors.New("некорректный выбор файлов")
		}
		wanted[name] = true
	}
	seen := make(map[string]bool, len(man.Assets))
	for _, asset := range man.Assets {
		if !safeArchivePart(asset.Filename) || seen[asset.Filename] {
			return nil, nil, errors.New("неоднозначный манифест")
		}
		seen[asset.Filename] = true
	}
	for name := range wanted {
		if !seen[name] {
			return nil, nil, errors.New("выбранный файл отсутствует")
		}
	}
	keep, removed := make([]ArchiveAsset, 0, len(man.Assets)), make([]ArchiveAsset, 0, len(names))
	for _, asset := range man.Assets {
		if wanted[asset.Filename] || (asset.SourceFile != "" && wanted[asset.SourceFile]) {
			removed = append(removed, asset)
		} else {
			keep = append(keep, asset)
		}
	}
	return keep, removed, nil
}

func (a *App) removeArchiveMedia(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Files      []string  `json:"files"`
		CapturedAt time.Time `json:"capturedAt"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	job, ok := a.ownedJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	unlock, ready := a.archiveGates.tryWrite(job)
	if !ready {
		fail(w, 409, "архив используется")
		return
	}
	defer unlock()
	job, ok = a.ownedJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 409, "архив изменился")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	unlockOwner, err := a.mediaOwnerGates.acquire(ctx, job.OwnerID)
	if err != nil {
		fail(w, 409, "хранилище занято")
		return
	}
	defer unlockOwner()
	policy := a.accounts.policyForOwner(job.OwnerID)
	ctx = withStorageBudget(ctx, a.store.root, job.OwnerID, policy.MinFreeGiB, policy.MaxUserGiB)
	base := a.store.archiveDir(job.OwnerID, job.Author, job.PostID)
	_, man, err := readArchiveManifestNoFollow(base)
	if err != nil || man.Author != job.Author || man.PostID != job.PostID ||
		input.CapturedAt.IsZero() || !man.CapturedAt.Equal(input.CapturedAt) {
		fail(w, 409, "архив изменился, обновите список файлов")
		return
	}
	keep, removed, err := selectArchiveMediaRemoval(man, input.Files)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	raw, err := boundedPostPayload(ctx, base)
	var post boosty.Post
	if err != nil || len(raw) > maxExportTextBytes || json.Unmarshal(raw, &post) != nil ||
		post.ID != job.PostID || !post.HasAccess {
		fail(w, 409, "исходные данные публикации отсутствуют или повреждены")
		return
	}
	post.Raw = raw
	var cv []commentView
	if man.CommentCount > 0 {
		raw, err := boundedArchiveJSONPayload(ctx, base, "comments.json")
		var comments boosty.CommentResult
		if err != nil || len(raw) > maxExportTextBytes || json.Unmarshal(raw, &comments) != nil ||
			comments.Received != man.CommentCount {
			fail(w, 409, "не удалось восстановить сохранённые комментарии")
			return
		}
		appendComments(&cv, comments.Comments, 0)
	}
	if err := checkStorageBudget(ctx, 0); err != nil {
		fail(w, 409, "недостаточно свободного места для безопасного изменения")
		return
	}
	revision, err := a.store.saveArchiveRevision(job)
	if err != nil || revision == "" {
		fail(w, 409, "не удалось сохранить предыдущую версию")
		return
	}
	stage, err := a.store.beginArchiveUpdate(job)
	if err != nil {
		fail(w, 409, "не удалось подготовить изменение архива")
		return
	}
	defer func() {
		a.store.archiveUpdateMu.Lock()
		defer a.store.archiveUpdateMu.Unlock()
		if _, pending, err := archiveUpdateReadJournal(a.store.root); err == nil && !pending {
			_ = os.RemoveAll(stage.Path)
		}
	}()
	man.Assets = keep
	man.CapturedAt = time.Now().UTC()
	originalCount := 0
	for _, asset := range removed {
		if asset.Type != "transcoded_video" {
			originalCount++
		}
	}
	if originalCount > 0 {
		man.Failures = append(man.Failures, fmt.Sprintf("Удалено пользователем из текущей копии файлов: %d", originalCount))
	}
	blocks := archiveContentBlocks(&post, man.Assets)
	man.ContentSHA256, err = archiveContentFingerprint(man, blocks, cv)
	if err != nil {
		fail(w, 409, "не удалось сформировать контрольную сумму архива")
		return
	}
	var html bytes.Buffer
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil || pageTemplate.Execute(&html, renderData{ArchiveManifest: man, Blocks: blocks, Comments: cv}) != nil {
		fail(w, 409, "не удалось сформировать новую копию")
		return
	}
	if err := archiveUpdateRemoveUnpublishedMedia(stage.Path, man); err != nil {
		fail(w, 409, "не удалось подготовить удаление")
		return
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		fail(w, 409, "недостаточно места для изменения")
		return
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage.Path, "manifest.json"), data); err != nil {
		fail(w, 409, "не удалось сохранить манифест")
		return
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage.Path, "index.html"), html.Bytes()); err != nil {
		fail(w, 409, "не удалось сохранить HTML")
		return
	}
	if ctx.Err() != nil || !a.accounts.allowed(job.OwnerID, "deleteArchives") {
		fail(w, 409, "операция отменена")
		return
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		fail(w, 409, "недостаточно места для публикации")
		return
	}
	published, err := a.store.publishArchiveUpdate(job, stage, true)
	if err != nil || !published {
		fail(w, 409, "не удалось опубликовать изменение")
		return
	}
	// Keep the newly created recovery revision. Normal history retention
	// can reclaim it later; physical hardlinked bytes are not freed yet.
	reply(w, 200, map[string]any{"removed": len(removed), "revision": revision})
}
