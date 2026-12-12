package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	jobEventFile     = "job-events.json"
	maxJobEvents     = 5000
	maxOwnerEvents   = 500
	maxJobEventBytes = 4 << 20
)

// Operational history, not an authorization source or a transactional audit
// log. Only fixed event kinds and local identifiers are retained. In
// particular, no external URLs, post bodies, titles, labels, or errors are
// persisted here. Deleted archives leave only their local identifiers.
type jobEvent struct {
	Owner string    `json:"owner"`
	JobID string    `json:"jobId"`
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
}

type jobEventLedger struct {
	mu      sync.Mutex
	root    string
	records []jobEvent
	dirty   bool
	blocked bool
	warning bool
}

func validJobEventKind(kind string) bool {
	switch kind {
	case "queued", "running", "done", "partial", "failed", "paused", "stopped", "trashed", "restored", "labels", "priority", "updated":
		return true
	}
	return false
}

func newJobEventLedger(root string) *jobEventLedger {
	l := &jobEventLedger{root: root}
	raw, err := videoPublicationReadFile(root, jobEventFile, maxJobEventBytes)
	if errors.Is(err, os.ErrNotExist) {
		return l
	}
	var records []jobEvent
	if err != nil || json.Unmarshal(raw, &records) != nil || records == nil || len(records) > maxJobEvents {
		l.blocked, l.warning = true, true
		return l
	}
	counts := make(map[string]int)
	for _, e := range records {
		counts[e.Owner]++
		if !safeArchivePart(e.Owner) || !safeArchivePart(e.JobID) || !validJobEventKind(e.Kind) ||
			e.At.IsZero() || counts[e.Owner] > maxOwnerEvents {
			l.blocked, l.warning = true, true
			return l
		}
	}
	l.records = records
	return l
}

func jobEventState(j Job) string {
	if j.State == "failed" {
		if j.Error == queuedPauseReason || strings.HasPrefix(j.Error, queuedPauseReason+pauseWarningSeparator) {
			return "paused"
		}
		if j.Error == "загрузка остановлена пользователем" {
			return "stopped"
		}
	}
	return j.State
}

func jobEventKind(previous *Job, next Job) string {
	if previous == nil {
		return jobEventState(next)
	}
	if previous.OwnerID != next.OwnerID || previous.ID != next.ID {
		return ""
	}
	if previous.DeletedAt == nil && next.DeletedAt != nil {
		return "trashed"
	}
	if previous.DeletedAt != nil && next.DeletedAt == nil {
		return "restored"
	}
	if jobEventState(*previous) != jobEventState(next) {
		return jobEventState(next)
	}
	if !previous.ArchiveUpdatedAt.Equal(next.ArchiveUpdatedAt) {
		return "updated"
	}
	if previous.Category != next.Category || !slices.Equal(previous.Tags, next.Tags) {
		return "labels"
	}
	if previous.Priority != next.Priority {
		return "priority"
	}
	return ""
}

func (l *jobEventLedger) record(previous *Job, next Job) {
	if l == nil || !safeArchivePart(next.OwnerID) || !safeArchivePart(next.ID) {
		return
	}
	kind := jobEventKind(previous, next)
	if !validJobEventKind(kind) {
		return // per-file progress, timestamp-only writes and no-op edits
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blocked {
		return
	}
	count := 0
	oldest := -1
	for i, event := range l.records {
		if event.Owner == next.OwnerID {
			count++
			if oldest < 0 {
				oldest = i
			}
		}
	}
	if count >= maxOwnerEvents {
		l.records = slices.Delete(l.records, oldest, oldest+1)
	}
	if len(l.records) >= maxJobEvents {
		l.records = slices.Delete(l.records, 0, 1)
	}
	l.records = append(l.records, jobEvent{Owner: next.OwnerID, JobID: next.ID, Kind: kind, At: time.Now().UTC()})
	l.dirty = true
}

// Runs at the existing 30-second statistics cadence, and on orderly
// shutdown. Journal errors never roll back a committed archive. A crash
// can lose the recent, not-yet-flushed operational history.
func (l *jobEventLedger) flush() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.dirty || l.blocked {
		return
	}
	raw, err := json.Marshal(l.records)
	if err != nil || len(raw) > maxJobEventBytes || writeSyncedMetadata(l.root, jobEventFile, raw) != nil {
		l.warning = true
		return
	}
	l.dirty, l.warning = false, false
}

type jobEventPage struct {
	Items   []jobEvent `json:"items"`
	Total   int        `json:"total"`
	Page    int        `json:"page"`
	Pages   int        `json:"pages"`
	Warning bool       `json:"warning"`
}

func (l *jobEventLedger) page(owner, kind, id string, page, perPage int) jobEventPage {
	result := jobEventPage{Items: []jobEvent{}, Page: page}
	if l == nil {
		result.Warning = true
		return result
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	result.Warning = l.warning
	start := (page - 1) * perPage
	for i := len(l.records) - 1; i >= 0; i-- {
		e := l.records[i]
		if e.Owner != owner || (kind != "" && e.Kind != kind) || (id != "" && e.JobID != id) {
			continue
		}
		if result.Total >= start && len(result.Items) < perPage {
			result.Items = append(result.Items, e)
		}
		result.Total++
	}
	result.Pages = (result.Total + perPage - 1) / perPage
	return result
}

func (a *App) ownJobEvents(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	kind, id := query.Get("kind"), query.Get("job")
	page, validPage := catalogNumber(query.Get("page"), 1, 1, maxJobEvents)
	perPage, validSize := catalogNumber(query.Get("perPage"), 50, 1, 100)
	if !validPage || !validSize || (kind != "" && !validJobEventKind(kind)) || (id != "" && !safeArchivePart(id)) {
		fail(w, 400, "неверный фильтр журнала")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	reply(w, 200, a.store.jobEvents.page(principal(r).ID, kind, id, page, perPage))
}
