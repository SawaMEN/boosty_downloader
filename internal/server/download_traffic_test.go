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
