package server

import (
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

type syncResult struct {
	Posts   int  `json:"posts"`
	Authors int  `json:"authors"`
	Limited bool `json:"limited"`
}

func validSyncAuthor(author string) bool {
	return author == "" || (boosty.ValidBlog(author) && safeArchivePart(author))
}

// Select only the owner's records, with one latest import per author.
// Durable queue changes are committed as one metadata transaction.
func (s *Storage) prepareManualSync(owner, author string, postLimit, importLimit int) ([]string, []string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return nil, nil, false, err
	}
	matches := func(id, blog string) bool {
		return id == owner && (author == "" || strings.EqualFold(author, blog))
	}
	var candidates []Job
	for _, j := range s.jobs {
		if matches(j.OwnerID, j.Author) && j.DeletedAt == nil && len(j.ReloadMedia) == 0 && (j.State == "done" || j.State == "partial" || (j.State == "failed" && !isPausedDownload(*j))) {
			candidates = append(candidates, cloneStorageJob(*j))
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].UpdatedAt.Before(candidates[j].UpdatedAt)
	})
	latest := map[string]AuthorImport{}
	busy := map[string]bool{}
	for _, v := range s.imports {
		if !matches(v.OwnerID, v.Author) {
			continue
		}
		key := strings.ToLower(v.Author)
		if v.State == "queued" || v.State == "running" {
			busy[key] = true
		}
		if old, ok := latest[key]; !ok || v.CreatedAt.After(old.CreatedAt) || (v.CreatedAt.Equal(old.CreatedAt) && v.ID > old.ID) {
			latest[key] = cloneStorageImport(*v)
		}
	}
	var scans []AuthorImport
	for key, v := range latest {
		if !busy[key] {
			scans = append(scans, v)
		}
	}
	sort.Slice(scans, func(i, j int) bool { return scans[i].UpdatedAt.Before(scans[j].UpdatedAt) })
	limited := len(candidates) > postLimit || (importLimit > 0 && len(scans) > importLimit)
	candidates = candidates[:min(len(candidates), max(0, postLimit))]
	scans = scans[:min(len(scans), max(0, importLimit))]
	now := time.Now().UTC()
	var jobs, imports []string
	for i := range candidates {
		j := &candidates[i]
		j.State, j.Error, j.UpdatedAt = "queued", "", now
		j.DoneFiles, j.TotalFiles, j.CommentsPartial = 0, 0, false
		jobs = append(jobs, j.ID)
	}
	for i := range scans {
		v := &scans[i]
		v.State, v.Error, v.NextOffset, v.UpdatedAt = "queued", "", "", now
		v.Scanned, v.Queued, v.Skipped = 0, 0, 0
		v.Limited, v.Incremental = false, false
		imports = append(imports, v.ID)
	}
	if err := s.replaceStorageBatchLocked(candidates, scans); err != nil {
		return nil, nil, false, err
	}
	return jobs, imports, limited, nil
}

func (a *App) manualSync(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Author string `json:"author"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	if !validSyncAuthor(input.Author) {
		fail(w, 400, "неверный автор")
		return
	}
	owner := principal(r).ID
	importLimit := 0
	if a.accounts.allowed(owner, "importAuthors") {
		importLimit = cap(a.importQueue) - len(a.importQueue)
	}
	jobs, imports, limited, err := a.store.prepareManualSync(owner, input.Author, cap(a.queue)-len(a.queue), importLimit)
	if err != nil {
		fail(w, 409, "не удалось поставить синхронизацию в очередь")
		return
	}
	for _, id := range jobs {
		if !a.queueJob(id) {
			break
		}
	}
	for _, id := range imports {
		select {
		case <-a.ctx.Done():
			return
		case a.importQueue <- id:
		}
	}
	reply(w, 202, syncResult{Posts: len(jobs), Authors: len(imports), Limited: limited})
}

func (s *Storage) setSyncSchedule(owner, author string, enabled, allowImports bool) (syncResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return syncResult{}, err
	}
	matches := func(id, blog string) bool {
		return owner == id && (author == "" || strings.EqualFold(author, blog))
	}
	var jobs []Job
	var imports []AuthorImport
	for _, j := range s.jobs {
		if matches(j.OwnerID, j.Author) && j.DeletedAt == nil && j.AutoSync != enabled {
			if j.State == "running" || j.State == "queued" {
				return syncResult{}, errors.New("сначала завершите активные загрузки")
			}
			next := cloneStorageJob(*j)
			next.AutoSync = enabled
			jobs = append(jobs, next)
		}
	}
	for _, v := range s.imports {
		if matches(v.OwnerID, v.Author) && v.AutoSync != enabled && (!enabled || allowImports) {
			if v.State == "running" || v.State == "queued" {
				return syncResult{}, errors.New("сначала остановите активный поиск")
			}
			next := cloneStorageImport(*v)
			next.AutoSync = enabled
			imports = append(imports, next)
		}
	}
	if err := s.replaceStorageBatchLocked(jobs, imports); err != nil {
		return syncResult{}, err
	}
	return syncResult{Posts: len(jobs), Authors: len(imports)}, nil
}

func (a *App) syncSchedule(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Author  string `json:"author"`
		Enabled bool   `json:"enabled"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	owner := principal(r).ID
	if !validSyncAuthor(input.Author) {
		fail(w, 400, "неверный автор")
		return
	}
	if input.Enabled && (!a.accounts.allowed(owner, "autoArchive") || !a.accounts.allowed(owner, "createArchives")) {
		fail(w, 403, "автосинхронизация отключена администратором")
		return
	}
	result, err := a.store.setSyncSchedule(owner, input.Author, input.Enabled, a.accounts.allowed(owner, "importAuthors"))
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 200, result)
}

func (a *App) deleteAllArchives(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Confirm string `json:"confirm"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	if input.Confirm != "УДАЛИТЬ" {
		fail(w, 400, "требуется подтверждение удаления всех публикаций")
		return
	}
	count, err := a.store.removeOwned(principal(r).ID, "", "")
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 200, map[string]int{"deleted": count, "trashed": count})
}
