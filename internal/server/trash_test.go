package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrashRestoreAndPurge(t *testing.T) {
	root := t.TempDir()
	key := testKey(t)
	s, err := newStorage(root, key)
	if err != nil {
		t.Fatal(err)
	}
	j := Job{ID: "123456789012345678901234", OwnerID: "admin", Author: "example", PostID: "post1", Title: "A post", State: "done", SharedForAll: true, SharedWith: []string{"guest"}, AutoSync: true}
	if err := s.upsert(j); err != nil {
		t.Fatal(err)
	}
	folder := s.archiveDir(j.OwnerID, j.Author, j.PostID)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "index.html"), []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(folder, "manifest.json"), ArchiveManifest{Author: j.Author, PostID: j.PostID, Title: j.Title}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.purgeOwned("admin", j.ID, ""); err == nil {
		t.Fatal("live archive purged")
	}
	if _, err := s.removeOwned("guest", j.ID, ""); err == nil {
		t.Fatal("non-owner trash")
	}
	if n, err := s.removeOwned("admin", j.ID, ""); err != nil || n != 1 {
		t.Fatalf("trash: %d %v", n, err)
	}
	if _, ok := s.get(j.ID); ok || len(s.all()) != 0 || len(s.trashed("admin")) != 1 {
		t.Fatal("trashed archive leaked")
	}
	if len(s.trashed("guest")) != 0 {
		t.Fatal("trash visible to other user")
	}
	if _, _, err := s.createUniqueJob(Job{ID: "abcdef0123456789abcdef01", OwnerID: "admin", Author: j.Author, PostID: j.PostID}); err == nil {
		t.Fatal("overwrite of trashed content")
	}
	again, err := newStorage(root, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.trashed("admin")) != 1 {
		t.Fatal("trash not persisted")
	}
	if _, err := again.restoreOwned("guest", j.ID); err == nil {
		t.Fatal("non-owner restore")
	}
	restored, err := again.restoreOwned("admin", j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restored.DeletedAt != nil || restored.SharedForAll || len(restored.SharedWith) != 0 || restored.AutoSync {
		t.Fatal("old sharing or sync restored")
	}
	if _, ok := again.get(j.ID); !ok {
		t.Fatal("restore invisible")
	}
	if _, err := os.Stat(filepath.Join(folder, "index.html")); err != nil {
		t.Fatal(err)
	}
	if n, err := again.removeOwned("admin", j.ID, ""); err != nil || n != 1 {
		t.Fatalf("second trash: %d %v", n, err)
	}
	if _, err := again.purgeOwned("guest", j.ID, ""); err == nil {
		t.Fatal("non-owner purge")
	}
	if n, err := again.purgeOwned("admin", j.ID, ""); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("purged file still present", err)
	}
	if len(again.trashed("admin")) != 0 {
		t.Fatal("purged entry remained")
	}
}

func TestTrashRestoreRejectsInvalidArchive(t *testing.T) {
	for _, mode := range []string{"missing manifest", "foreign manifest", "missing HTML", "missing media", "wrong size", "duplicate media", "symlink media", "invalid hash"} {
		t.Run(mode, func(t *testing.T) {
			store, err := newStorage(t.TempDir(), testKey(t))
			if err != nil {
				t.Fatal(err)
			}
			job := trashTestJob(t, store, "aaaaaaaaaaaaaaaaaaaaaaaa")
			base := store.archiveDir(job.OwnerID, job.Author, job.PostID)
			if err := os.MkdirAll(filepath.Join(base, "media"), 0700); err != nil {
				t.Fatal(err)
			}
			clip := filepath.Join(base, "media", "clip.mp4")
			if err := os.WriteFile(clip, []byte("media"), 0600); err != nil {
				t.Fatal(err)
			}
			man := ArchiveManifest{Author: job.Author, PostID: job.PostID, Assets: []ArchiveAsset{{Filename: "clip.mp4", Size: 5}}}
			switch mode {
			case "foreign manifest":
				man.PostID = "foreign"
			case "wrong size":
				man.Assets[0].Size = 6
			case "duplicate media":
				man.Assets = append(man.Assets, man.Assets[0])
			case "invalid hash":
				man.Assets[0].SHA256 = "invalid"
			}
			if err := writeJSON(filepath.Join(base, "manifest.json"), man); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "missing manifest":
				err = os.Remove(filepath.Join(base, "manifest.json"))
			case "missing HTML":
				err = os.Remove(filepath.Join(base, "index.html"))
			case "missing media", "symlink media":
				err = os.Remove(clip)
				if err == nil && mode == "symlink media" {
					err = os.Symlink(filepath.Join(base, "index.html"), clip)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.removeOwned(job.OwnerID, job.ID, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := store.restoreOwned(job.OwnerID, job.ID); err == nil {
				t.Fatal("invalid archive restored")
			}
			if _, ok := store.get(job.ID); ok || len(store.trashed(job.OwnerID)) != 1 {
				t.Fatal("failed restore changed visibility or trash")
			}
		})
	}
}

func TestTrashPurgeRejectsStaleDeletionGeneration(t *testing.T) {
	store, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	job := trashTestJob(t, store, "bbbbbbbbbbbbbbbbbbbbbbbb")
	if _, err := store.removeOwned(job.OwnerID, job.ID, ""); err != nil {
		t.Fatal(err)
	}
	stale, ok := store.trashedJob(job.OwnerID, job.ID)
	if !ok {
		t.Fatal("missing trash generation")
	}
	if _, err := store.restoreOwned(job.OwnerID, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.removeOwned(job.OwnerID, job.ID, ""); err != nil {
		t.Fatal(err)
	}
	unlock, ok := store.gates.tryWrite(job)
	if !ok {
		t.Fatal("cannot acquire purge gate")
	}
	n, err := store.purgeOwnedBeforeUnderGate(job.OwnerID, job.ID, "", time.Time{}, stale)
	unlock()
	if err == nil || n != 0 || len(store.trashed(job.OwnerID)) != 1 {
		t.Fatal("stale purge removed a new trash generation")
	}
	if _, err := os.Stat(store.archiveDir(job.OwnerID, job.Author, job.PostID)); err != nil {
		t.Fatal("stale purge removed files", err)
	}
	if n, err := store.purgeOwned(job.OwnerID, job.ID, ""); err != nil || n != 1 {
		t.Fatalf("fresh purge failed: %d %v", n, err)
	}
}
