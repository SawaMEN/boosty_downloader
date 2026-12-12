package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestCompletedPauseSnapshotReuse(t *testing.T) {
	root, job, _ := checkpointFixture(t)
	source := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(source, []byte("complete"), 0600); err != nil {
		t.Fatal(err)
	}
	media := boosty.Media{ID: "one", Type: "file", URL: "https://cdn.example/sample"}
	post := []byte("post revision")
	identity := completedMediaIdentity(post, media, "")
	asset := completedPauseAsset{key: "one", identity: identity, path: source, size: 8, digest: shaText("complete")}
	ctx := context.Background()
	if err := persistCompletedPauseAsset(ctx, root, job, asset); err != nil {
		t.Fatal(err)
	}
	path, err := completedPausePath(root, job, asset.key)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	retained, err := os.Stat(filepath.Join(path, completedPausePayloadName))
	if err != nil || !os.SameFile(before, retained) {
		t.Fatal("completed file was physically copied")
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	job.State, job.Error = "failed", queuedPauseReason
	if err := cleanupDownloadCheckpoints(root, map[string]*Job{job.ID: &job}); err != nil {
		t.Fatal(err)
	}
	ctx = withDirectPauseCheckpoint(ctx, root, job, asset.key)
	dest := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(dest, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []string{
		completedMediaIdentity([]byte("edited post"), media, ""),
		completedMediaIdentity(post, media, "medium"),
		completedMediaIdentity(post, boosty.Media{ID: "one", Type: "file", URL: "https://cdn.example/new"}, ""),
	} {
		if _, _, ok, err := restoreCompletedPauseAsset(ctx, changed, dest); err != nil || ok {
			t.Fatalf("changed snapshot accepted: %t %v", ok, err)
		}
	}
	if n, digest, ok, err := restoreCompletedPauseAsset(ctx, identity, dest); err != nil || !ok || n != 8 || digest != asset.digest {
		t.Fatalf("restore: %d %q %t %v", n, digest, ok, err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "complete" {
		t.Fatalf("restored bytes: %q %v", data, err)
	}
	after, err := os.Stat(dest)
	if err != nil || !os.SameFile(retained, after) {
		t.Fatal("restore physically copied the completed file")
	}
	if err := discardJobDownloadCheckpoint(root, job); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "complete" {
		t.Fatal("checkpoint cleanup removed restored data")
	}
}

func TestCompletedPauseRejectsCorruptPayload(t *testing.T) {
	root, job, _ := checkpointFixture(t)
	source := filepath.Join(t.TempDir(), "sample")
	if err := os.WriteFile(source, []byte("complete"), 0600); err != nil {
		t.Fatal(err)
	}
	identity := shaText("identity")
	ctx := context.Background()
	if err := persistCompletedPauseAsset(ctx, root, job, completedPauseAsset{key: "one", identity: identity, path: source, size: 8, digest: shaText("complete")}); err != nil {
		t.Fatal(err)
	}
	// Deliberate external corruption of the shared inode.
	if err := os.WriteFile(source, []byte("damaged!"), 0600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "sample")
	ctx = withDirectPauseCheckpoint(ctx, root, job, "one")
	if _, _, ok, err := restoreCompletedPauseAsset(ctx, identity, dest); err != nil || ok {
		t.Fatalf("corrupt payload accepted: %t %v", ok, err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("corrupt output exposed")
	}
}
