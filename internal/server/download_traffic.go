package server

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"sync"
	"time"
)

const trafficFile = "download-traffic.json"
const trafficHistoryDays = 90

type downloadTrafficDay struct {
	Day   string `json:"day"`
	Bytes int64  `json:"bytes"`
}

type downloadTrafficEntry struct {
	Day          string               `json:"day"`
	TodayBytes   int64                `json:"todayBytes"`
	TotalBytes   int64                `json:"totalBytes"`
	HistoryStart string               `json:"historyStart,omitempty"`
	Daily        []downloadTrafficDay `json:"daily,omitempty"`
}

type downloadTrafficView struct {
	TodayBytes   int64                `json:"todayBytes"`
	TotalBytes   int64                `json:"totalBytes"`
	Warning      bool                 `json:"warning"`
	Today        string               `json:"today"`
	HistoryStart string               `json:"historyStart,omitempty"`
	Daily        []downloadTrafficDay `json:"daily"`
}

type downloadTrafficLedger struct {
	mu      sync.Mutex
	root    string
	entries map[string]downloadTrafficEntry
	dirty   bool
	blocked bool
	warning bool
}

func (l *downloadTrafficLedger) load(root string) {
	l.root = root
	l.entries = make(map[string]downloadTrafficEntry)
	raw, err := videoPublicationReadFile(root, trafficFile, 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var records map[string]downloadTrafficEntry
	if err != nil || json.Unmarshal(raw, &records) != nil || records == nil {
		l.blocked, l.warning = true, true
		return
	}
	for id, entry := range records {
		if _, err := time.Parse("2006-01-02", entry.Day); err != nil || !safeArchivePart(id) ||
			entry.TodayBytes < 0 || entry.TotalBytes < entry.TodayBytes || !validTrafficHistory(entry) {
			l.blocked, l.warning = true, true
			return
		}
		// Legacy ledgers know only their last recorded day. Never
		// reconstruct earlier daily totals from the lifetime counter.
		if entry.HistoryStart == "" {
			entry.HistoryStart = entry.Day
			entry.Daily = []downloadTrafficDay{{Day: entry.Day, Bytes: entry.TodayBytes}}
			records[id] = entry
		}
	}
	l.entries = records
}

func (l *downloadTrafficLedger) add(owner string, bytes int64, now time.Time) {
	if bytes <= 0 || !safeArchivePart(owner) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[string]downloadTrafficEntry)
	}
	entry := l.entries[owner]
	day := now.UTC().Format("2006-01-02")
	if entry.HistoryStart == "" {
		entry.HistoryStart = day
	}
	if day > entry.Day {
		entry.Day, entry.TodayBytes = day, 0
	}
	added := min(bytes, math.MaxInt64-entry.TotalBytes)
	entry.TotalBytes += added
	if entry.Day == day {
		entry.TodayBytes += min(added, math.MaxInt64-entry.TodayBytes)
	}
	// Late samples (clock rollback) may update a retained day but
	// must not reset the latest day's counter or extend retention.
	latest, _ := time.Parse("2006-01-02", entry.Day)
	cutoff := latest.AddDate(0, 0, 1-trafficHistoryDays).Format("2006-01-02")
	if entry.HistoryStart < cutoff {
		entry.HistoryStart = cutoff
	}
	if day >= entry.HistoryStart {
		i := 0
		for i < len(entry.Daily) && entry.Daily[i].Day < day {
			i++
		}
		if i < len(entry.Daily) && entry.Daily[i].Day == day {
			entry.Daily[i].Bytes += min(added, math.MaxInt64-entry.Daily[i].Bytes)
		} else if added > 0 {
			entry.Daily = append(entry.Daily, downloadTrafficDay{})
			copy(entry.Daily[i+1:], entry.Daily[i:])
			entry.Daily[i] = downloadTrafficDay{Day: day, Bytes: added}
		}
	}
	first := 0
	for first < len(entry.Daily) && entry.Daily[first].Day < entry.HistoryStart {
		first++
	}
	entry.Daily = entry.Daily[first:]
	l.entries[owner] = entry
	l.dirty = true
}

func (l *downloadTrafficLedger) view(owner string, now time.Time) downloadTrafficView {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[owner]
	today := now.UTC().Format("2006-01-02")
	cutoff := now.UTC().AddDate(0, 0, 1-trafficHistoryDays).Format("2006-01-02")
	result := downloadTrafficView{Today: today, TotalBytes: entry.TotalBytes, Warning: l.warning, Daily: []downloadTrafficDay{}}
	if entry.HistoryStart != "" && entry.HistoryStart <= today {
		result.HistoryStart = max(entry.HistoryStart, cutoff)
	}
	for _, day := range entry.Daily {
		if day.Day == today {
			result.TodayBytes = day.Bytes
		}
		if day.Day >= cutoff && day.Day <= today {
			result.Daily = append(result.Daily, day)
		}
	}
	return result
}

func (l *downloadTrafficLedger) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.dirty || l.blocked || l.root == "" {
		return
	}
	raw, err := json.Marshal(l.entries)
	if err == nil && len(raw) <= 16<<20 {
		err = writeSyncedMetadata(l.root, trafficFile, raw)
	} else if err == nil {
		err = errors.New("traffic ledger too large")
	}
	l.warning = err != nil
	if err == nil {
		l.dirty = false
	}
}

// Sample each run under downloadMu. Finalization uses the same cursor,
// ensuring short downloads and canceled transfers are counted once.
func (a *App) accountDownloadRunLocked(run *downloadRun, now time.Time) {
	n := run.bytes.Load()
	a.downloadTraffic.add(run.owner, n-run.accounted, now)
	run.accounted = n
}

func (a *App) sampleDownloadTraffic() {
	a.downloadMu.Lock()
	now := time.Now().UTC()
	for _, run := range a.downloadCancel {
		a.accountDownloadRunLocked(run, now)
	}
	a.downloadMu.Unlock()
}

func (a *App) downloadTrafficLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			a.sampleDownloadTraffic()
			a.downloadTraffic.flush()
			a.store.jobEvents.flush()
		}
	}
}

func (a *App) ownDownloadTraffic(w http.ResponseWriter, r *http.Request) {
	a.sampleDownloadTraffic()
	reply(w, 200, a.downloadTraffic.view(principal(r).ID, time.Now().UTC()))
}

func validTrafficHistory(entry downloadTrafficEntry) bool {
	if entry.HistoryStart == "" {
		return len(entry.Daily) == 0
	}
	start, err := time.Parse("2006-01-02", entry.HistoryStart)
	if err != nil || entry.HistoryStart > entry.Day || len(entry.Daily) > trafficHistoryDays {
		return false
	}
	latest, err := time.Parse("2006-01-02", entry.Day)
	if err != nil || latest.After(start.AddDate(0, 0, trafficHistoryDays-1)) {
		return false
	}
	var sum, today int64
	previous := ""
	for _, day := range entry.Daily {
		if _, err := time.Parse("2006-01-02", day.Day); err != nil || day.Day <= previous ||
			day.Day < entry.HistoryStart || day.Day > entry.Day || day.Bytes < 0 || day.Bytes > entry.TotalBytes-sum {
			return false
		}
		sum += day.Bytes
		previous = day.Day
		if day.Day == entry.Day {
			today = day.Bytes
		}
	}
	return today == entry.TodayBytes
}
