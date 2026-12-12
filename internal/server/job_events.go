package server

import (
	"encoding/csv"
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
	Owner  string    `json:"owner"`
	JobID  string    `json:"jobId"`
	Kind   string    `json:"kind"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason,omitempty"`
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
			!validJobEventReason(e.Reason) || e.At.IsZero() || counts[e.Owner] > maxOwnerEvents {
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

// Reasons are deliberately coarse. Persist only a fixed vocabulary, not
// arbitrary strings from the remote server, URLs or local filesystem paths.
// Classification is best effort; unknown messages remain unclassified.
func validJobEventReason(reason string) bool {
	switch reason {
	case "", "quota", "disk", "access", "timeout", "cdn", "publication", "other":
		return true
	}
	return false
}

func jobEventReason(kind, message string) string {
	if kind != "failed" && kind != "partial" {
		return ""
	}
	m := strings.ToLower(message)
	switch {
	case strings.Contains(m, "квота"), strings.Contains(m, "квоту"):
		return "quota"
	case strings.Contains(m, "недостаточный резерв свободного места"), strings.Contains(m, "no space left on device"):
		return "disk"
	case strings.HasPrefix(m, "нет доступа к этому посту"), strings.HasPrefix(m, "загрузка запрещена администратором"):
		return "access"
	case strings.Contains(m, "context deadline exceeded"), strings.Contains(m, "i/o timeout"):
		return "timeout"
	case strings.Contains(m, "cdn"):
		return "cdn"
	case strings.Contains(m, "публикация архива"), strings.Contains(m, "опубликовать архив"), strings.Contains(m, "archive publication"):
		return "publication"
	default:
		return "other"
	}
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
	l.records = append(l.records, jobEvent{Owner: next.OwnerID, JobID: next.ID, Kind: kind, At: time.Now().UTC(), Reason: jobEventReason(kind, next.Error)})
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

// Export takes one owner-filtered snapshot rather than following changing
// pages. The upper bound is the same 500 records used for retention.
func (a *App) exportJobEvents(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	kind, id := query.Get("kind"), query.Get("job")
	if (kind != "" && !validJobEventKind(kind)) || (id != "" && !safeArchivePart(id)) {
		fail(w, 400, "неверный фильтр журнала")
		return
	}
	result := a.store.jobEvents.page(principal(r).ID, kind, id, 1, maxOwnerEvents)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="job-events.csv"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte{0xef, 0xbb, 0xbf})
	writer := csv.NewWriter(w)
	writer.Comma = ';'
	writer.UseCRLF = true
	_ = writer.Write([]string{"timestamp_utc", "job_id", "event", "reason"})
	for _, event := range result.Items {
		// All columns are fixed codes, timestamps or safe archive parts.
		// A leading '-' in a legacy ID must not become an Excel formula.
		id := event.JobID
		if strings.HasPrefix(id, "-") {
			id = "'" + id
		}
		if err := writer.Write([]string{event.At.UTC().Format(time.RFC3339), id, event.Kind, event.Reason}); err != nil {
			return
		}
	}
	writer.Flush()
}
