package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDownloadTrafficCheckpointAndIsolation(t *testing.T) {
	root := t.TempDir()
	var a App
	a.downloadTraffic.load(root)
	run := &downloadRun{owner: "alice"}
	a.downloadCancel = map[string]*downloadRun{"job": run}
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	run.bytes.Store(100)
	a.accountDownloadRunLocked(run, now)
	run.bytes.Store(150)
	a.accountDownloadRunLocked(run, now)
	a.accountDownloadRunLocked(run, now)
	a.downloadTraffic.add("bob", 10, now)
	a.downloadTraffic.flush()
	var next downloadTrafficLedger
	next.load(root)
	if got := next.view("alice", now); got.TotalBytes != 150 || got.TodayBytes != 150 || got.Warning {
		t.Fatalf("unexpected traffic: %+v", got)
	}
	if got := next.view("bob", now); got.TotalBytes != 10 {
		t.Fatalf("owner isolation lost: %+v", got)
	}
	tomorrow := now.Add(24 * time.Hour)
	next.add("alice", 25, tomorrow)
	if got := next.view("alice", tomorrow); got.TotalBytes != 175 || got.TodayBytes != 25 {
		t.Fatalf("day rollover: %+v", got)
	}
}

func TestDownloadTrafficDoesNotOverwriteCorruptLedger(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, trafficFile)
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	var ledger downloadTrafficLedger
	ledger.load(root)
	now := time.Now().UTC()
	ledger.add("alice", 25, now)
	ledger.flush()
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "invalid" || !ledger.view("alice", now).Warning {
		t.Fatal("corrupt ledger overwritten or error hidden")
	}
}

func TestDownloadTrafficHistoryMigrationAndRetention(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, trafficFile)
	if err := os.WriteFile(path, []byte(`{"alice":{"day":"2026-01-01","todayBytes":100,"totalBytes":500},"bob":{"day":"2026-01-01","todayBytes":5,"totalBytes":5}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var ledger downloadTrafficLedger
	ledger.load(root)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	got := ledger.view("alice", start)
	if got.HistoryStart != "2026-01-01" || len(got.Daily) != 1 || got.Daily[0].Bytes != 100 || got.TotalBytes != 500 {
		t.Fatalf("legacy migration: %+v", got)
	}
	for i := 1; i <= 100; i++ {
		ledger.add("alice", 10, start.AddDate(0, 0, i))
	}
	now := start.AddDate(0, 0, 100)
	ledger.add("alice", 5, now.AddDate(0, 0, -1))
	ledger.flush()
	var next downloadTrafficLedger
	next.load(root)
	got = next.view("alice", now)
	if got.Warning || got.TotalBytes != 1505 || got.TodayBytes != 10 || len(got.Daily) != 90 ||
		got.HistoryStart != now.AddDate(0, 0, -89).Format("2006-01-02") || got.Daily[88].Bytes != 15 {
		t.Fatalf("history retention: %+v", got)
	}
	if bob := next.view("bob", now); bob.TotalBytes != 5 || len(bob.Daily) != 0 {
		t.Fatalf("owner isolation: %+v", bob)
	}
	if unknown := next.view("new", now); unknown.HistoryStart != "" || len(unknown.Daily) != 0 {
		t.Fatalf("unknown history fabricated: %+v", unknown)
	}
}

func TestDownloadTrafficRejectsInvalidHistory(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, trafficFile)
	raw := []byte(`{"alice":{"day":"2026-01-02","todayBytes":10,"totalBytes":10,"historyStart":"2026-01-01","daily":[{"day":"2026-01-01","bytes":20},{"day":"2026-01-02","bytes":10}]}}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var ledger downloadTrafficLedger
	ledger.load(root)
	ledger.add("alice", 15, time.Now())
	ledger.flush()
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(raw) || !ledger.view("alice", time.Now()).Warning {
		t.Fatal("invalid history overwritten")
	}
}
