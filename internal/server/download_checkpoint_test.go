package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDownloadCheckpointIdentity(t *testing.T) {
	j := Job{ID: "job", OwnerID: "alice", Author: "author", PostID: "post",
		CreatedAt: time.Now().UTC(), IncludeVideos: true,
		ExcludedMedia: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}}
	want, err := downloadCheckpointFingerprint(j, "")
	if err != nil || len(want) != 64 {
		t.Fatalf("fingerprint: %q %v", want, err)
	}
	same := j
	same.Priority, same.DoneFiles, same.State = 1, 2, "failed"
	same.ExcludedMedia = []string{j.ExcludedMedia[1], j.ExcludedMedia[0], j.ExcludedMedia[1]}
	if got, err := downloadCheckpointFingerprint(same, "best"); err != nil || got != want {
		t.Fatalf("mutable queue fields changed identity: %q %v", got, err)
	}
	for name, change := range map[string]func(*Job){
		"owner":      func(v *Job) { v.OwnerID = "bob" },
		"author":     func(v *Job) { v.Author = "other" },
		"post":       func(v *Job) { v.PostID = "other" },
		"job":        func(v *Job) { v.ID = "other" },
		"created":    func(v *Job) { v.CreatedAt = v.CreatedAt.Add(time.Nanosecond) },
		"capture":    func(v *Job) { v.ArchiveUpdatedAt = time.Now().UTC() },
		"comments":   func(v *Job) { v.IncludeComments = true },
		"files":      func(v *Job) { v.IncludeFiles = true },
		"videos":     func(v *Job) { v.IncludeVideos = false },
		"audio":      func(v *Job) { v.IncludeAudio = true },
		"exclusions": func(v *Job) { v.ExcludedMedia = nil },
	} {
		t.Run(name, func(t *testing.T) {
			v := j
			change(&v)
			if got, err := downloadCheckpointFingerprint(v, "best"); err != nil || got == want {
				t.Fatalf("changed job reused fingerprint: %q %v", got, err)
			}
		})
	}
	if got, err := downloadCheckpointFingerprint(j, "medium"); err != nil || got == want {
		t.Fatalf("changed quality reused fingerprint: %q %v", got, err)
	}
	deleted := j
	now := time.Now()
	deleted.DeletedAt = &now
	if _, err := downloadCheckpointFingerprint(deleted, "best"); err == nil {
		t.Fatal("deleted job accepted")
	}
}

func TestDownloadCheckpointQuotaAndPaths(t *testing.T) {
	root := t.TempDir()
	j := Job{ID: "job", OwnerID: "alice", Author: "author", PostID: "post"}
	dir, err := downloadCheckpointDir(root, j)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range []struct{ folder, data string }{
		{dir, "12345"},
		{filepath.Join(root, "library", "alice"), "123"},
		{filepath.Join(root, downloadCheckpointTree, "bob"), "foreign"},
		{filepath.Join(root, "revisions", "alice"), "history"},
	} {
		if err := os.MkdirAll(entry.folder, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(entry.folder, "sample"), []byte(entry.data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := userStoredBytes(root, "alice"); err != nil || n != 8 {
		t.Fatalf("checkpoint quota: %d %v", n, err)
	}
	if n, err := ownerStorageTreeBytes(context.Background(), root, "revisions", "alice"); err != nil || n != 7 {
		t.Fatalf("history accounting changed: %d %v", n, err)
	}
	ctx := withStorageBudget(context.Background(), root, "alice", 0, 1)
	ctx.Value(storageBudgetKey{}).(*storageBudget).maxUser = 8
	if err := checkStorageBudget(ctx, 1); !errors.Is(err, errStorageUserQuota) {
		t.Fatalf("checkpoint bytes not enforced: %v", err)
	}
	j.ID = "../job"
	if _, err := downloadCheckpointDir(root, j); err == nil {
		t.Fatal("invalid job path accepted")
	}
	j.ID, j.OwnerID = "job", "linked"
	if err := os.Symlink(filepath.Join(root, downloadCheckpointTree, "bob"), filepath.Join(root, downloadCheckpointTree, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := downloadCheckpointDir(root, j); err == nil {
		t.Fatal("symlinked owner accepted")
	}
	if _, err := userStoredBytes(root, "linked"); err == nil {
		t.Fatal("symlinked checkpoint usage accepted")
	}
}
