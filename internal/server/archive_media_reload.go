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
	"slices"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func validReloadMedia(keys []string) bool {
	if len(keys) > maxSelectedArchiveFiles || !validExcludedMedia(keys) {
		return false
	}
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

type archiveMediaSource struct {
	Key      string `json:"key"`
	Filename string `json:"filename"`
	Title    string `json:"title"`
	Type     string `json:"type"`
	Present  bool   `json:"present"`
	Excluded bool   `json:"excluded"`
	Disk     string `json:"disk,omitempty"`
}

// Only stable, unambiguous original sources are offered. The browser never
// receives signed source URLs. Category-level settings remain authoritative.
func archiveReloadSources(job Job, post *boosty.Post, man ArchiveManifest) []archiveMediaSource {
	media := boosty.ExtractMedia(post)
	keys := mediaSelectionKeys(media)
	conflicts := archiveMediaConflicts(media)
	assets := make(map[string]ArchiveAsset, len(man.Assets))
	for _, asset := range man.Assets {
		assets[asset.Filename] = asset
	}
	options := job
	options.ExcludedMedia = nil
	result := make([]archiveMediaSource, 0)
	for i, item := range media {
		name := boosty.MediaName(item, i)
		if keys[i] == "" || conflicts[name] || !archiveIncludesMedia(options, item, keys[i]) {
			continue
		}
		asset, present := assets[name]
		if present && asset.Type != item.Type {
			continue
		}
		result = append(result, archiveMediaSource{Key: keys[i], Filename: name, Title: item.Title,
			Type: item.Type, Present: present, Excluded: slices.Contains(job.ExcludedMedia, keys[i])})
	}
	return result
}

func readReloadPost(ctx context.Context, base string, job Job) (*boosty.Post, error) {
	raw, err := boundedPostPayload(ctx, base)
	var post boosty.Post
	if err != nil || len(raw) > maxExportTextBytes || json.Unmarshal(raw, &post) != nil ||
		post.ID != job.PostID || !post.HasAccess ||
		(post.User.BlogURL != "" && !strings.EqualFold(post.User.BlogURL, job.Author)) {
		return nil, errors.New("исходная публикация отсутствует или повреждена")
	}
	if post.User.BlogURL == "" {
		post.User.BlogURL = job.Author
	}
	post.Raw = raw
	return &post, nil
}

func (a *App) archiveMediaSources(w http.ResponseWriter, r *http.Request) {
	job, ok := a.ownedJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 404, "архив не найден")
		return
	}
	unlock, ready := a.archiveGates.tryRead(job)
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
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	base := a.store.archiveDir(job.OwnerID, job.Author, job.PostID)
	_, man, err := readArchiveManifestNoFollow(base)
	if err != nil || man.Author != job.Author || man.PostID != job.PostID {
		fail(w, 409, "некорректный манифест")
		return
	}
	post, err := readReloadPost(ctx, base, job)
	if err != nil || !a.store.archiveTransferJob(job, job.OwnerID) {
		fail(w, 409, "исходная публикация недоступна")
		return
	}
	sources := archiveReloadSources(job, post, man)
	assets := make(map[string]ArchiveAsset, len(man.Assets))
	for _, asset := range man.Assets {
		assets[asset.Filename] = asset
	}
	for i := range sources {
		if err := ctx.Err(); err != nil {
			return
		}
		if asset, ok := assets[sources[i].Filename]; ok {
			sources[i].Disk = archiveReloadDiskState(base, asset)
		}
	}
	if !a.store.archiveTransferJob(job, job.OwnerID) {
		fail(w, 409, "архив изменился")
		return
	}
	reply(w, 200, map[string]any{"capturedAt": man.CapturedAt, "sources": sources})
}

func (s *Storage) enqueueMediaReload(job Job, keys []string) error {
	if len(keys) == 0 || !validReloadMedia(keys) {
		return errors.New("некорректный выбор исходных файлов")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	current := s.jobs[job.ID]
	if current == nil || current.DeletedAt != nil || current.OwnerID != job.OwnerID ||
		current.Author != job.Author || current.PostID != job.PostID ||
		!current.CreatedAt.Equal(job.CreatedAt) || !current.ArchiveUpdatedAt.Equal(job.ArchiveUpdatedAt) ||
		(current.State != "done" && current.State != "partial") {
		return errors.New("архив изменился или уже используется")
	}
	next := cloneStorageJob(*current)
	next.ReloadMedia = slices.Clone(keys)
	slices.Sort(next.ReloadMedia)
	next.State, next.Error, next.UpdatedAt = "queued", "", time.Now().UTC()
	next.DoneFiles, next.TotalFiles = 0, len(keys)
	return s.replaceStorageJobLocked(next)
}

func (a *App) queueArchiveMediaReload(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Keys       []string  `json:"keys"`
		CapturedAt time.Time `json:"capturedAt"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	if len(input.Keys) == 0 || !validReloadMedia(input.Keys) {
		fail(w, 400, "выберите от 1 до 32 исходных файлов")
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
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	base := a.store.archiveDir(job.OwnerID, job.Author, job.PostID)
	_, man, err := readArchiveManifestNoFollow(base)
	if err != nil || man.Author != job.Author || man.PostID != job.PostID ||
		input.CapturedAt.IsZero() || !man.CapturedAt.Equal(input.CapturedAt) {
		fail(w, 409, "архив изменился, обновите список")
		return
	}
	post, err := readReloadPost(ctx, base, job)
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	allowed := make(map[string]bool)
	for _, item := range archiveReloadSources(job, post, man) {
		allowed[item.Key] = true
	}
	for _, key := range input.Keys {
		if !allowed[key] {
			fail(w, 400, "исходный файл недоступен для повторной загрузки")
			return
		}
	}
	if err := a.store.enqueueMediaReload(job, input.Keys); err != nil {
		fail(w, 409, err.Error())
		return
	}
	a.queueJob(job.ID)
	reply(w, 200, map[string]any{"queued": len(input.Keys)})
}

type mediaReloadItem struct {
	key, name string
	media     boosty.Media
}

func planArchiveMediaReload(job Job, saved, remote *boosty.Post, man ArchiveManifest) ([]mediaReloadItem, error) {
	if saved == nil || remote == nil || !saved.HasAccess || !remote.HasAccess || saved.ID != job.PostID ||
		remote.ID != saved.ID || (remote.User.BlogURL != "" && !strings.EqualFold(remote.User.BlogURL, job.Author)) ||
		len(job.ReloadMedia) == 0 || !validReloadMedia(job.ReloadMedia) {
		return nil, errors.New("не удалось подтвердить доступ и исходные файлы")
	}
	old, fresh := boosty.ExtractMedia(saved), boosty.ExtractMedia(remote)
	oldKeys, freshKeys := mediaSelectionKeys(old), mediaSelectionKeys(fresh)
	freshByKey := make(map[string]boosty.Media, len(fresh))
	for i, key := range freshKeys {
		if key != "" {
			freshByKey[key] = fresh[i]
		}
	}
	sources := make(map[string]archiveMediaSource)
	for _, item := range archiveReloadSources(job, saved, man) {
		sources[item.Key] = item
	}
	plan := make([]mediaReloadItem, 0, len(job.ReloadMedia))
	for _, key := range job.ReloadMedia {
		source, ok := sources[key]
		newMedia, found := freshByKey[key]
		i := slices.Index(oldKeys, key)
		if !ok || !found || i < 0 || old[i].Type != newMedia.Type || old[i].Size != newMedia.Size || old[i].Title != newMedia.Title {
			return nil, errors.New("исходное медиа изменилось; требуется обычное обновление публикации")
		}
		plan = append(plan, mediaReloadItem{key: key, name: source.Filename, media: newMedia})
	}
	return plan, nil
}

// Runs inside the normal archive worker, archive gate and owner storage
// budget. Preserve the saved post and comments, and publish all selected
// replacements together or none. No unrelated CDN requests are made.
func (a *App) reloadArchiveMedia(ctx context.Context, job *Job, remote *boosty.Post, fetch mediaFetcher, refresh mediaPostRefresh) error {
	base := a.store.archiveDir(job.OwnerID, job.Author, job.PostID)
	_, man, err := readArchiveManifestNoFollow(base)
	if err != nil || man.Author != job.Author || man.PostID != job.PostID || !man.CapturedAt.Equal(job.ArchiveUpdatedAt) {
		return errors.New("архив изменился перед повторной загрузкой")
	}
	saved, err := readReloadPost(ctx, base, *job)
	if err != nil {
		return err
	}
	plan, err := planArchiveMediaReload(*job, saved, remote, man)
	if err != nil {
		return err
	}
	var comments []commentView
	if man.CommentCount > 0 {
		raw, err := boundedArchiveJSONPayload(ctx, base, "comments.json")
		var result boosty.CommentResult
		if err != nil || len(raw) > maxExportTextBytes || json.Unmarshal(raw, &result) != nil || result.Received != man.CommentCount {
			return errors.New("сохранённые комментарии повреждены")
		}
		appendComments(&comments, result.Comments, 0)
	}
	if err := a.store.guardArchiveFileMutation(*job); err != nil {
		return err
	}
	omit, err := archiveReloadRepairSelection(ctx, base, man, plan)
	if err != nil {
		return err
	}
	if len(omit) != 0 && a.store.primary != nil {
		return errors.New("повреждённый архив SQLite-primary требует отдельного восстановления индекса и истории")
	}
	if len(omit) == 0 {
		revision, err := a.store.saveArchiveRevision(*job)
		if err != nil || revision == "" {
			return errors.New("не удалось сохранить предыдущую версию")
		}
	}
	// A broken previous generation is not a valid historical snapshot.
	// Keep it in place until the normal journal commits or rolls back.
	stage, err := a.store.beginArchiveUpdateForRepair(*job, omit)
	if err != nil {
		return err
	}
	defer func() {
		a.store.archiveUpdateMu.Lock()
		defer a.store.archiveUpdateMu.Unlock()
		if _, pending, err := archiveUpdateReadJournal(a.store.root); err == nil && !pending {
			_ = os.RemoveAll(stage.Path)
		}
	}()
	mediaFolder := filepath.Join(stage.Path, "media")
	if err := os.MkdirAll(mediaFolder, 0700); err != nil {
		return err
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return err
	}
	job.DoneFiles, job.TotalFiles = 0, len(plan)
	setArchiveFileProgress(ctx, *job)
	if err := a.store.upsert(*job); err != nil {
		return err
	}
	progress := archiveProgressBatch{lastWrite: time.Now()}
	var completed []completedPauseAsset
	defer func() { saveCompletedPauseAssets(ctx, a.store.root, *job, completed) }()
	for _, item := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.store.guardArchiveFileMutation(*job); err != nil {
			return err
		}
		setDownloadPhase(ctx, "Повторная загрузка "+item.name)
		resetCurrentDownload(ctx)
		dest := filepath.Join(mediaFolder, item.name)
		quality, expected := "", item.media.Size
		if item.media.Type == "ok_video" {
			var source string
			quality, source = chooseDownloadVideo(item.media, downloadQuality(ctx))
			if source == "" {
				return errors.New("выбранное качество недоступно")
			}
			expected = 0
		}
		// The staged original is a hardlink to the live archive and
		// history. Unlink only this private pathname so the direct
		// checkpoint can be restored without touching the old bytes.
		if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := reconcileArchiveStorageBudget(ctx); err != nil {
			return err
		}
		mediaCtx := withDirectPauseCheckpoint(ctx, a.store.root, *job, item.key)
		identity := completedMediaIdentity(remote.Raw, item.media, quality)
		size, digest, restored, err := restoreCompletedPauseAsset(mediaCtx, identity, dest)
		refreshed := false
		if err == nil && !restored {
			var renew mediaPostRefresh
			if refresh != nil {
				renew = func(ctx context.Context) (*boosty.Post, error) {
					refreshed = true
					return refresh(ctx)
				}
			}
			size, digest, err = downloadMediaWithRecovery(mediaCtx, fetch, renew, remote, item.media, dest, expected)
		}
		if err != nil {
			return fmt.Errorf("повторная загрузка %s: %w", item.name, err)
		}
		if !restored && !refreshed && identity != "" && size > 0 {
			completed = append(completed, completedPauseAsset{key: item.key, identity: identity, path: dest, size: size, digest: digest})
		}
		// Invalidate derivative files of the replaced source. They may be
		// regenerated by the existing video worker after publication.
		man.Assets = slices.DeleteFunc(man.Assets, func(asset ArchiveAsset) bool {
			return asset.Filename == item.name || asset.SourceFile == item.name
		})
		title := item.media.Title
		if title == "" {
			title = item.media.Type
		}
		man.Assets = append(man.Assets, ArchiveAsset{Filename: item.name, Type: item.media.Type, Title: title,
			Size: size, SHA256: digest, SourceQuality: quality})
		job.DoneFiles++
		if err := progress.record(ctx, *job, time.Now(), a.store.upsert); err != nil {
			return err
		}
	}
	resetCurrentDownload(ctx)
	setDownloadPhase(ctx, "Сохранение архива")
	man.CapturedAt = time.Now().UTC()
	options := *job
	options.ExcludedMedia = slices.DeleteFunc(slices.Clone(job.ExcludedMedia), func(key string) bool { return slices.Contains(job.ReloadMedia, key) })
	total, allPresent := reloadArchiveCoverage(options, saved, man)
	if allPresent {
		// The local-removal message is no longer true when every
		// configured original is present. Keep all other failures:
		// they may describe comments or unsupported post blocks.
		man.Failures = slices.DeleteFunc(man.Failures, func(reason string) bool {
			return strings.HasPrefix(reason, "Удалено пользователем из текущей копии файлов: ")
		})
	}
	blocks := archiveContentBlocks(saved, man.Assets)
	man.ContentSHA256, err = archiveContentFingerprint(man, blocks, comments)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return err
	}
	var html bytes.Buffer
	if err := pageTemplate.Execute(&html, renderData{ArchiveManifest: man, Blocks: blocks, Comments: comments}); err != nil {
		return err
	}
	if err := archiveUpdateRemoveUnpublishedMedia(stage.Path, man); err != nil {
		return err
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return err
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage.Path, "manifest.json"), data); err != nil {
		return err
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage.Path, "index.html"), html.Bytes()); err != nil {
		return err
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return err
	}
	if err := checkStorageBudget(ctx, 0); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// The committed archive total includes all configured original sources,
	// not only the selected transfer. Exclusions change only on commit.
	final := *job
	final.TotalFiles = total
	if err := a.store.guardArchiveFileMutation(*job); err != nil {
		return err
	}
	published, err := a.store.publishArchiveUpdate(final, stage)
	if err != nil || !published {
		return fmt.Errorf("не удалось опубликовать выбранные файлы: %v", err)
	}
	job.ArchiveUpdatedAt = man.CapturedAt
	return nil
}

func reloadArchiveCoverage(job Job, saved *boosty.Post, man ArchiveManifest) (int, bool) {
	items := boosty.ExtractMedia(saved)
	keys := mediaSelectionKeys(items)
	conflicts := archiveMediaConflicts(items)
	assets := make(map[string]string, len(man.Assets))
	for _, asset := range man.Assets {
		assets[asset.Filename] = asset.Type
	}
	total, all := 0, true
	for i, item := range items {
		if !archiveIncludesMedia(job, item, keys[i]) {
			continue
		}
		total++
		name := boosty.MediaName(item, i)
		if conflicts[name] || assets[name] != item.Type {
			all = false
		}
	}
	return total, all
}

// A cheap status check for the source picker. "present" means only that
// the regular file has the expected size; full SHA-256 verification stays
// an explicit operation.
func archiveReloadDiskState(base string, asset ArchiveAsset) string {
	file, err := openArchiveRegular(base, "media/"+asset.Filename)
	if os.IsNotExist(err) {
		return "missing"
	}
	if err != nil {
		return "unsafe"
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() != asset.Size || asset.Size < 0 {
		return "size-mismatch"
	}
	return "present"
}

// Never copy a known corrupt selected file into history. In JSON storage
// only, stage the replacement with those broken entries omitted. Unselected
// missing/unsafe files are a hard failure, not silently deleted. A symlink
// or other nonregular entry always fails closed, even when selected.
func archiveReloadRepairSelection(ctx context.Context, base string, man ArchiveManifest, plan []mediaReloadItem) (map[string]bool, error) {
	selected := make(map[string]bool, len(plan))
	for _, item := range plan {
		selected[item.name] = true
	}
	omit := make(map[string]bool)
	seen := make(map[string]bool, len(man.Assets))
	for _, asset := range man.Assets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !safeArchivePart(asset.Filename) || seen[asset.Filename] || asset.Size < 0 {
			return nil, errors.New("неоднозначный манифест")
		}
		seen[asset.Filename] = true
		replaced := selected[asset.Filename] || (asset.SourceFile != "" && selected[asset.SourceFile])
		state := archiveReloadDiskState(base, asset)
		switch state {
		case "unsafe":
			return nil, errors.New("небезопасный файл архива")
		case "missing", "size-mismatch":
			if !replaced {
				return nil, fmt.Errorf("выберите также повреждённый или отсутствующий файл: %s", asset.Filename)
			}
			omit[asset.Filename] = true
		case "present":
			if !replaced || asset.SHA256 == "" {
				continue
			}
			// Check selected originals/derivatives before declaring the
			// previous generation recoverable. Do not hash all media on
			// every source listing.
			n, digest, err := fileDigestContext(ctx, filepath.Join(base, "media", asset.Filename))
			if err != nil {
				return nil, err
			}
			if n != asset.Size || !strings.EqualFold(digest, asset.SHA256) {
				omit[asset.Filename] = true
			}
		}
	}
	return omit, nil
}
