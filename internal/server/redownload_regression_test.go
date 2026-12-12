package server

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestManualRedownloadKeepsIdentity(t *testing.T) {
	s, _, _ := importBatchFixture(t, false)
	old := Job{ID: "old", OwnerID: "owner", Author: "creator", PostID: "post", State: "failed", Error: "old error", CreatedAt: time.Now().UTC()}
	if err := s.upsert(old); err != nil {
		t.Fatal(err)
	}
	if _, err := s.removeOwned(old.OwnerID, old.ID, ""); err != nil {
		t.Fatal(err)
	}
	request := Job{ID: "new", OwnerID: old.OwnerID, Author: old.Author, PostID: old.PostID, IncludeVideos: true}
	got, queued, err := s.createOrRetryJob(request, true)
	if err != nil || !queued || got.ID != old.ID || got.DeletedAt != nil || got.State != "queued" || got.Error != "" || !got.IncludeVideos || got.SharedForAll || len(got.SharedWith) != 0 {
		t.Fatalf("redownload: %+v queued=%v err=%v", got, queued, err)
	}
	if _, queued, err := s.createOrRetryJob(request, true); queued || err != nil {
		t.Fatalf("duplicate admission: queued=%v err=%v", queued, err)
	}
	if len(s.queued()) != 1 {
		t.Fatal("duplicate job")
	}
}

func TestImportRedownloadTrashAndFailureOnlyManually(t *testing.T) {
	for _, incremental := range []bool{false, true} {
		s, _, v := importBatchFixture(t, incremental)
		now := time.Now().UTC()
		for _, j := range []Job{
			{ID: "trash", OwnerID: v.OwnerID, Author: v.Author, PostID: "old", State: "done", DeletedAt: &now, CreatedAt: now},
			{ID: "failure", OwnerID: v.OwnerID, Author: v.Author, PostID: "failed", State: "failed", CreatedAt: now},
		} {
			if err := s.upsert(j); err != nil {
				t.Fatal(err)
			}
		}
		feed := boosty.FeedResult{Posts: []boosty.FeedPost{
			{ID: "old", HasAccess: true}, {ID: "new", HasAccess: true},
			{ID: "failed", HasAccess: true}, {ID: "old", HasAccess: true},
		}}
		next, ids, err := s.commitImportPage(v, feed, 100, false)
		want := 3
		if incremental {
			want = 1
		}
		if err != nil || len(ids) != want || next.Queued != want || next.Skipped != 4-want || next.State != "done" {
			t.Fatalf("incremental=%v next=%+v ids=%v err=%v", incremental, next, ids, err)
		}
		if got := len(s.trashed(v.OwnerID)); (got == 1) != incremental {
			t.Fatalf("incremental=%v trash=%d", incremental, got)
		}
	}
}

func TestDownloadArchiveGateCancellation(t *testing.T) {
	var gates archiveGates
	job := Job{OwnerID: "owner", Author: "creator", PostID: "post"}
	release, ok := gates.tryRead(job)
	if !ok {
		t.Fatal("reader not acquired")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	unlock, err := gates.writeContext(ctx, job)
	if unlock != nil {
		unlock()
	}
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("gate ignored timeout: %v", err)
	}
	unlock, err = gates.writeContext(context.Background(), job)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
}
