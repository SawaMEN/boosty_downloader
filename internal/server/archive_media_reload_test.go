package server

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestArchiveReloadSelectionAndFreshAccess(t *testing.T) {
	saved := &boosty.Post{ID: "post", HasAccess: true, Data: []json.RawMessage{
		json.RawMessage(`{"type":"image","id":"first","url":"https://cdn.example/old","size":5}`),
		json.RawMessage(`{"type":"image","id":"second","url":"https://cdn.example/old2","size":6}`),
	}}
	media := boosty.ExtractMedia(saved)
	keys := mediaSelectionKeys(media)
	job := Job{PostID: "post", ExcludedMedia: []string{keys[0]}, ReloadMedia: []string{keys[0]}}
	remote := &boosty.Post{ID: "post", HasAccess: true, Data: []json.RawMessage{saved.Data[1],
		json.RawMessage(`{"type":"image","id":"first","url":"https://cdn.example/new","size":5}`)}}
	man := ArchiveManifest{Assets: []ArchiveAsset{{Filename: "second.jpg", Type: "image"}}}
	sources := archiveReloadSources(job, saved, man)
	if len(sources) != 2 || !sources[0].Excluded || sources[0].Present || !sources[1].Present {
		t.Fatalf("wrong source list: %+v", sources)
	}
	plan, err := planArchiveMediaReload(job, saved, remote, man)
	if err != nil || len(plan) != 1 || plan[0].name != "first.jpg" || plan[0].media.URL != "https://cdn.example/new" {
		t.Fatalf("wrong plan: %+v %v", plan, err)
	}
	remote.HasAccess = false
	if _, err := planArchiveMediaReload(job, saved, remote, man); err == nil {
		t.Fatal("revoked source accepted")
	}
	remote.HasAccess = true
	remote.Data[1] = json.RawMessage(`{"type":"image","id":"first","size":7}`)
	if _, err := planArchiveMediaReload(job, saved, remote, man); err == nil {
		t.Fatal("changed source accepted")
	}
}

func TestReloadQueuePersistenceAndCheckpointIdentity(t *testing.T) {
	root, secret := t.TempDir(), testKey(t)
	s, err := newStorage(root, secret)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("a", 64)
	job := Job{ID: "job", OwnerID: "alice", Author: "author", PostID: "post", State: "done",
		CreatedAt: time.Now().UTC(), ArchiveUpdatedAt: time.Now().UTC(), ExcludedMedia: []string{key}}
	if err := s.upsert(job); err != nil {
		t.Fatal(err)
	}
	other := job
	other.OwnerID = "bob"
	if err := s.enqueueMediaReload(other, []string{key}); err == nil {
		t.Fatal("another owner changed queue")
	}
	selection := []string{key}
	if err := s.enqueueMediaReload(job, selection); err != nil {
		t.Fatal(err)
	}
	selection[0] = strings.Repeat("b", 64)
	current, ok := s.get(job.ID)
	if !ok || current.State != "queued" || !slices.Equal(current.ReloadMedia, []string{key}) || len(current.ExcludedMedia) != 1 {
		t.Fatal("queue lost selection or changed exclusions early")
	}
	old, _ := downloadCheckpointFingerprint(job, "best")
	next, err := downloadCheckpointFingerprint(current, "best")
	if err != nil || next == old {
		t.Fatal("checkpoint did not bind reload selection")
	}
	reopened, err := newStorage(root, secret)
	if err != nil {
		t.Fatal(err)
	}
	current, ok = reopened.claimQueued(job.ID)
	if !ok || !slices.Equal(current.ReloadMedia, []string{key}) {
		t.Fatal("selection lost on restart")
	}
}
