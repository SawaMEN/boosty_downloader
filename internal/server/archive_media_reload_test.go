package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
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
	current, ok = reopened.claimQueued(job.ID, nil)
	if !ok || !slices.Equal(current.ReloadMedia, []string{key}) {
		t.Fatal("selection lost on restart")
	}
}

func TestArchiveReloadTransactionPreservesOtherMedia(t *testing.T) {
	for _, mode := range []string{"success", "network-failure", "publication-failure", "missing-file", "damaged-file", "missing-rollback", "unselected-missing"} {
		t.Run(mode, func(t *testing.T) {
			app, _, clip, _, man := hashedZIPFixture(t, []byte("old!!"))
			base := filepath.Dir(filepath.Dir(clip))
			raw := []byte(`{"id":"hashed-media","hasAccess":true,"title":"Hashed media","data":[{"type":"file","id":"video","title":"video.bin","size":5,"url":"https://cdn.example/old"},{"type":"image","id":"cover","size":5,"url":"https://cdn.example/cover"},{"type":"image","id":"removed","size":5,"url":"https://cdn.example/removed"}]}`)
			if err := os.WriteFile(filepath.Join(base, "post.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
			var saved boosty.Post
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			saved.Raw = raw
			keys := mediaSelectionKeys(boosty.ExtractMedia(&saved))
			cover := filepath.Join(base, "media", "cover.jpg")
			if err := os.WriteFile(cover, []byte("cover"), 0600); err != nil {
				t.Fatal(err)
			}
			coverInfo, err := os.Stat(cover)
			if err != nil {
				t.Fatal(err)
			}
			man.Assets = append(man.Assets, ArchiveAsset{Filename: "cover.jpg", Type: "image", Size: 5, SHA256: shaText("cover")})
			man.Failures = []string{"Удалено пользователем из текущей копии файлов: 1"}
			if err := writeJSON(filepath.Join(base, "manifest.json"), man); err != nil {
				t.Fatal(err)
			}
			job, _ := app.store.get(strings.Repeat("e", 24))
			job.State, job.IncludeFiles = "running", true
			job.ArchiveUpdatedAt = man.CapturedAt
			job.ReloadMedia = []string{keys[0], keys[2]}
			job.ExcludedMedia = []string{keys[2]}
			if err := app.store.upsert(job); err != nil {
				t.Fatal(err)
			}
			if mode == "missing-file" || mode == "missing-rollback" {
				if err := os.Remove(clip); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "damaged-file" {
				if err := os.WriteFile(clip, []byte("bad!!"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "unselected-missing" {
				if err := os.Remove(cover); err != nil {
					t.Fatal(err)
				}
			}
			originalManifest, err := os.ReadFile(filepath.Join(base, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			remote := saved
			remote.Data = slices.Clone(saved.Data)
			remote.Data[0] = json.RawMessage(`{"type":"file","id":"video","title":"video.bin","size":5,"url":"https://cdn.example/new"}`)
			remote.Raw, err = json.Marshal(remote)
			if err != nil {
				t.Fatal(err)
			}
			var calls []string
			fetch := func(_ context.Context, url, _, _ string) (*http.Response, error) {
				calls = append(calls, url)
				switch url {
				case "https://cdn.example/new":
					return fakeMedia(200, "new!!", nil, 5), nil
				case "https://cdn.example/removed":
					if mode == "network-failure" {
						return fakeMedia(404, "", nil, 0), nil
					}
					return fakeMedia(200, "back!", nil, 5), nil
				default:
					t.Fatalf("unexpected media fetch %s", url)
					return nil, nil
				}
			}
			if mode == "publication-failure" || mode == "missing-rollback" {
				app.store.archiveUpdateCheckpoint = func(phase string) error {
					if phase == "new-moved" {
						return os.ErrPermission
					}
					return nil
				}
			}
			err = app.reloadArchiveMedia(context.Background(), &job, &remote, fetch, nil)
			if mode == "unselected-missing" {
				if err == nil || len(calls) != 0 {
					t.Fatalf("unselected broken media was ignored: %v %v", err, calls)
				}
				after, readErr := os.ReadFile(filepath.Join(base, "manifest.json"))
				if readErr != nil || !bytes.Equal(after, originalManifest) {
					t.Fatal("unselected damage modified manifest")
				}
				return
			}
			if len(calls) != 2 {
				t.Fatalf("wrong requests: %v", calls)
			}
			current, _ := app.store.get(job.ID)
			afterCover, statErr := os.Stat(cover)
			if statErr != nil || !os.SameFile(coverInfo, afterCover) {
				t.Fatal("unselected media inode was replaced")
			}
			data, readErr := os.ReadFile(clip)
			if mode == "missing-rollback" {
				after, manifestErr := os.ReadFile(filepath.Join(base, "manifest.json"))
				if err == nil || !os.IsNotExist(readErr) || manifestErr != nil || !bytes.Equal(after, originalManifest) ||
					len(current.ReloadMedia) != 2 || len(current.ExcludedMedia) != 1 {
					t.Fatal("rollback did not restore the original incomplete generation")
				}
				return
			}
			if readErr != nil {
				t.Fatal(readErr)
			}
			if mode == "network-failure" || mode == "publication-failure" {
				after, readErr := os.ReadFile(filepath.Join(base, "manifest.json"))
				if err == nil || string(data) != "old!!" || readErr != nil || !bytes.Equal(after, originalManifest) ||
					len(current.ReloadMedia) != 2 || len(current.ExcludedMedia) != 1 {
					t.Fatalf("failed operation changed published archive: %v %+v", err, current)
				}
				return
			}
			if err != nil || string(data) != "new!!" || current.State != "done" || len(current.ReloadMedia) != 0 ||
				len(current.ExcludedMedia) != 0 || current.DoneFiles != 3 || current.TotalFiles != 3 {
				t.Fatalf("reload did not commit: %v %+v", err, current)
			}
			if restored, err := os.ReadFile(filepath.Join(base, "media", "removed.jpg")); err != nil || string(restored) != "back!" {
				t.Fatal("excluded media not restored")
			}
			_, manifest, err := readArchiveManifestNoFollow(base)
			if err != nil || len(manifest.Assets) != 3 || len(manifest.Failures) != 0 {
				t.Fatal("manifest not reconciled")
			}
			revisions, err := app.store.listArchiveRevisions(job)
			if mode == "missing-file" || mode == "damaged-file" {
				if err != nil || len(revisions) != 0 {
					t.Fatalf("broken archive must not become a historical revision: %v %v", revisions, err)
				}
				return
			}
			if err != nil || len(revisions) != 1 {
				t.Fatalf("missing previous revision: %v", err)
			}
			old := filepath.Join(app.store.revisionsDir(job), revisions[0].ID, "media", "video.bin")
			if before, err := os.ReadFile(old); err != nil || string(before) != "old!!" {
				t.Fatal("replacement mutated previous revision")
			}
		})
	}
}
