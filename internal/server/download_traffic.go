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

type downloadTrafficEntry struct {
	Day        string `json:"day"`
	TodayBytes int64  `json:"todayBytes"`
	TotalBytes int64  `json:"totalBytes"`
}

type downloadTrafficView struct {
	TodayBytes int64 `json:"todayBytes"`
	TotalBytes int64 `json:"totalBytes"`
	Warning    bool  `json:"warning"`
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
			entry.TodayBytes < 0 || entry.TotalBytes < entry.TodayBytes {
			l.blocked, l.warning = true, true
			return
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
	if entry.Day != day {
		entry.Day, entry.TodayBytes = day, 0
	}
	entry.TotalBytes += min(bytes, math.MaxInt64-entry.TotalBytes)
	entry.TodayBytes += min(bytes, math.MaxInt64-entry.TodayBytes)
	l.entries[owner] = entry
	l.dirty = true
}

func (l *downloadTrafficLedger) view(owner string, now time.Time) downloadTrafficView {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.entries[owner]
	if entry.Day != now.UTC().Format("2006-01-02") {
		entry.TodayBytes = 0
	}
	return downloadTrafficView{TodayBytes: entry.TodayBytes, TotalBytes: entry.TotalBytes, Warning: l.warning}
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
		}
	}
}

func (a *App) ownDownloadTraffic(w http.ResponseWriter, r *http.Request) {
	a.sampleDownloadTraffic()
	reply(w, 200, a.downloadTraffic.view(principal(r).ID, time.Now().UTC()))
}
