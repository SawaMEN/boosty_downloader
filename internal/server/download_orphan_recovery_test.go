package server

import (
	"context"
	"testing"
	"time"
)

func TestRecoverOrphanedDownloadsKeepsActiveAndTrash(t *testing.T) {
	s, _, _ := importBatchFixture(t, false)
	now := time.Now().UTC()
	for _, id := range []string{"orphan", "active", "trash"} {
		j := Job{ID: id, OwnerID: "owner", Author: "creator", PostID: id, State: "running", CreatedAt: now}
		if id == "trash" {
			j.DeletedAt = &now
		}
		if err := s.upsert(j); err != nil {
			t.Fatal(err)
		}
	}
	a := &App{store: s, downloadCancel: map[string]*downloadRun{"active": {}}}
	a.recoverOrphanedDownloads(now.Add(time.Minute))
	orphan, ok := s.get("orphan")
	if !ok || orphan.State != "failed" || orphan.Error == "" {
		t.Fatalf("orphan was not recovered: %+v", orphan)
	}
	active, ok := s.get("active")
	if !ok || active.State != "running" {
		t.Fatal("live download was reset")
	}
	trash := s.trashed("owner")
	if len(trash) != 1 || trash[0].State != "running" {
		t.Fatal("trash modified")
	}
}

func TestDownloadWakeDoesNotBlockFullChannel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &App{ctx: ctx, queue: make(chan string, 1)}
	a.queue <- "stale"
	done := make(chan bool, 1)
	go func() { done <- a.queueJob("durable") }()
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("wake rejected while service active")
		}
	case <-time.After(time.Second):
		t.Fatal("full wake channel blocked producer")
	}
}
