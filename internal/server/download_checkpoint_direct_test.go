package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func checkpointFixture(t *testing.T) (string, Job, string) {
	t.Helper()
	root := t.TempDir()
	j := Job{ID: "job", OwnerID: "alice", Author: "author", PostID: "post", CreatedAt: time.Now().UTC()}
	source := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(source+".part", []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	hash := partialMediaURLHash("https://cdn.example/sample")
	if err := writeJSON(source+".part.meta", partialMedia{
		Validator: `"v1"`, Total: 10, URLSHA256: hash, FinalURLSHA256: hash,
	}); err != nil {
		t.Fatal(err)
	}
	return root, j, source
}

func TestDirectCheckpointSaveRestoreAndResume(t *testing.T) {
	root, j, source := checkpointFixture(t)
	ctx := context.Background()
	if err := saveDirectDownloadCheckpoint(ctx, root, j, "best", "sample", source); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source + ".part"); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "sample")
	if err := restoreDirectDownloadCheckpoint(ctx, root, j, "best", "sample", dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(dest + ".part"); err != nil || string(b) != "hello" {
		t.Fatalf("restored payload %q: %v", b, err)
	}
	if p, err := readPartialMedia(dest + ".part.meta"); err != nil || p.Total != 10 || p.Validator != `"v1"` ||
		p.FinalURLSHA256 != partialMediaURLHash("https://cdn.example/sample") {
		t.Fatalf("restored validator %+v: %v", p, err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("partial exposed as complete")
	}
	if err := restoreDirectDownloadCheckpoint(ctx, root, j, "best", "sample", dest); err == nil {
		t.Fatal("existing restore target overwritten")
	}
}

func TestDirectCheckpointRejectsStaleAndCorrupt(t *testing.T) {
	root, j, source := checkpointFixture(t)
	ctx := context.Background()
	if err := saveDirectDownloadCheckpoint(ctx, root, j, "best", "sample", source); err != nil {
		t.Fatal(err)
	}
	if err := saveDirectDownloadCheckpoint(ctx, root, j, "best", "sample", source); err == nil {
		t.Fatal("committed checkpoint replaced")
	}
	dest := filepath.Join(t.TempDir(), "sample")
	if err := restoreDirectDownloadCheckpoint(ctx, root, j, "medium", "sample", dest); err == nil {
		t.Fatal("stale quality accepted")
	}
	other := j
	other.OwnerID = "bob"
	if err := restoreDirectDownloadCheckpoint(ctx, root, other, "best", "sample", dest); err == nil {
		t.Fatal("foreign checkpoint accepted")
	}
	path, err := directCheckpointPath(root, j, "sample")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, checkpointPayloadName), []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := restoreDirectDownloadCheckpoint(ctx, root, j, "best", "sample", dest); err == nil {
		t.Fatal("corrupt payload accepted")
	}
	for _, suffix := range []string{"", ".part", ".part.meta"} {
		if _, err := os.Lstat(dest + suffix); !os.IsNotExist(err) {
			t.Fatalf("failed restore left target %s: %v", suffix, err)
		}
	}
}

func TestDirectCheckpointRejectsUnvalidatedPartial(t *testing.T) {
	root, j, source := checkpointFixture(t)
	hash := partialMediaURLHash("https://cdn.example/sample")
	for _, invalid := range []partialMedia{
		{Validator: `W/"weak"`, Total: 10, URLSHA256: hash, FinalURLSHA256: hash},
		{Validator: `"v1"`, Total: 10, URLSHA256: hash},
	} {
		if err := writeJSON(source+".part.meta", invalid); err != nil {
			t.Fatal(err)
		}
		if err := saveDirectDownloadCheckpoint(context.Background(), root, j, "", "sample", source); err == nil {
			t.Fatalf("unvalidated checkpoint accepted: %+v", invalid)
		}
	}
	path, err := directCheckpointPath(root, j, "sample")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid checkpoint published")
	}
}
