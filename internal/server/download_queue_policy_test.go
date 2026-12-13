package server

import (
	"context"
	"testing"
	"time"
)

func TestQueuedDownloadPriorityPauseAndResume(t *testing.T) {
	s, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, job := range []Job{
		{ID: "older", OwnerID: "alice", Author: "author", PostID: "one", State: "queued", CreatedAt: now.Add(-time.Hour)},
		{ID: "urgent", OwnerID: "alice", Author: "author", PostID: "two", State: "queued", CreatedAt: now},
		{ID: "paused", OwnerID: "alice", Author: "author", PostID: "three", State: "queued", Priority: 1, IncludeComments: true},
	} {
		if err := s.upsert(job); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.changeQueuedDownload("other", "urgent", false, 1); err == nil {
		t.Fatal("foreign queue mutation accepted")
	}
	if err := s.changeQueuedDownload("alice", "urgent", false, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.changeQueuedDownload("alice", "paused", true, 0); err != nil {
		t.Fatal(err)
	}
	if j, ok := s.claimQueued("", nil); !ok || j.ID != "urgent" {
		t.Fatalf("priority not used: %+v", j)
	}
	if j, ok := s.claimQueued("", nil); !ok || j.ID != "older" {
		t.Fatalf("ordinary queue not selected: %+v", j)
	}
	if _, ok := s.claimQueued("", nil); ok {
		t.Fatal("paused item was claimed")
	}
	if _, _, _, err := s.prepareManualSync("alice", "", 10, 0); err != nil {
		t.Fatal(err)
	}
	if j, _ := s.get("paused"); j.Error != queuedPauseReason || j.State != "failed" {
		t.Fatal("manual synchronization resumed a paused item")
	}
	j, err := s.transitionToQueued("paused", "alice")
	if err != nil || j.Priority != 1 || !j.IncludeComments {
		t.Fatalf("resume lost options or priority: %+v %v", j, err)
	}
	if j, ok := s.claimQueued("", nil); !ok || j.ID != "paused" {
		t.Fatal("resumed item not claimed")
	}
}

func TestDownloadQueueSkipsBusyOwnerWithQuota(t *testing.T) {
	root := t.TempDir()
	s, err := newStorage(root, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := newAccounts(root, "admin", "queue-test-password")
	if err != nil {
		t.Fatal(err)
	}
	aliceQuota := 1
	if err := accounts.setOwnerQuota("admin", &aliceQuota); err != nil {
		t.Fatal(err)
	}
	app := &App{store: s, accounts: accounts, ctx: context.Background()}
	for _, job := range []Job{
		{ID: "first", OwnerID: "admin", Author: "author", PostID: "one", State: "queued", Priority: 1},
		{ID: "second", OwnerID: "admin", Author: "author", PostID: "two", State: "queued", Priority: 1},
		{ID: "other", OwnerID: "bob", Author: "author", PostID: "one", State: "queued"},
	} {
		if err := s.upsert(job); err != nil {
			t.Fatal(err)
		}
	}
	first, _, run, ok := app.startDownload("")
	if !ok || first.ID != "first" {
		t.Fatalf("unexpected first claim: %+v", first)
	}
	defer run.cancel()
	other, _, nextRun, ok := app.startDownload("")
	if !ok || other.ID != "other" {
		t.Fatalf("quota wait occupied another worker slot: %+v", other)
	}
	defer nextRun.cancel()
	if j, _ := s.get("second"); j.State != "queued" {
		t.Fatalf("blocked job must remain queued: %+v", j)
	}
	delete(app.downloadCancel, first.ID)
	next, _, resumedRun, ok := app.startDownload("")
	if !ok || next.ID != "second" {
		t.Fatalf("job did not become eligible after owner slot release: %+v", next)
	}
	defer resumedRun.cancel()
}
