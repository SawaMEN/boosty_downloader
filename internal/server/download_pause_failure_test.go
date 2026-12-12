package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPauseCheckpointFailedReplacementKeepsOld(t *testing.T) {
	root, job, source := checkpointFixture(t)
	ctx := context.Background()
	if err := saveDirectDownloadCheckpoint(ctx, root, job, "", "one", source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source+".part", []byte("hellowo"), 0600); err != nil {
		t.Fatal(err)
	}
	used, err := userStoredBytes(root, job.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	bounded := withStorageBudget(ctx, root, job.OwnerID, 0, 1)
	bounded.Value(storageBudgetKey{}).(*storageBudget).maxUser = used + 1
	err = persistDirectDownloadCheckpoint(bounded, root, job, "", "one", source, true)
	if !errors.Is(err, errStorageUserQuota) {
		t.Fatalf("quota failure: %v", err)
	}
	job.State, job.Error = "failed", queuedPauseReason+pauseWarningSeparator+"quota"
	if !isPausedDownload(job) {
		t.Fatal("warning changed pause state")
	}
	if err := cleanupDownloadCheckpoints(root, map[string]*Job{job.ID: &job}); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "sample")
	if err := restoreDirectDownloadCheckpoint(ctx, root, job, "", "one", dest); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest + ".part"); err != nil || string(data) != "hello" {
		t.Fatalf("last committed checkpoint lost: %q %v", data, err)
	}
}

func TestPauseWarningExcludedFromManualSync(t *testing.T) {
	s, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	_, job, _ := checkpointFixture(t)
	job.State, job.Error = "failed", queuedPauseReason+pauseWarningSeparator+"quota"
	if err := s.upsert(job); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.prepareManualSync(job.OwnerID, "", 10, 0); err != nil {
		t.Fatal(err)
	}
	if actual, ok := s.get(job.ID); !ok || !isPausedDownload(actual) {
		t.Fatal("manual sync restarted paused job with warning")
	}
	if err := s.changeQueuedDownload(job.OwnerID, job.ID, false, 1); err != nil {
		t.Fatal(err)
	}
	if actual, err := s.transitionToQueued(job.ID, job.OwnerID); err != nil || actual.Priority != 1 || actual.Error != "" {
		t.Fatalf("manual resume: %+v %v", actual, err)
	}
}

// A real killed subprocess leaves a durable but uncommitted pending
// directory next to an already committed checkpoint.
func TestPauseCrashWorker(t *testing.T) {
	root := os.Getenv("BD_TEST_PAUSE_CRASH_ROOT")
	if root == "" {
		return
	}
	parent := filepath.Join(root, downloadCheckpointTree, "alice", "author", "post", "job")
	stage, err := os.MkdirTemp(parent, ".pending-")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSyncedMetadata(stage, checkpointPayloadName, []byte("uncommitted")); err != nil {
		t.Fatal(err)
	}
	if err := syncMetadataDirectory(parent); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	t.Fatal("worker survived SIGKILL")
}

func TestPauseStartupAfterSIGKILL(t *testing.T) {
	root, job, source := checkpointFixture(t)
	if err := saveDirectDownloadCheckpoint(context.Background(), root, job, "", "one", source); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestPauseCrashWorker$")
	cmd.Env = append(os.Environ(), "BD_TEST_PAUSE_CRASH_ROOT="+root)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("worker not killed: %v %s", err, output)
	}
	wait, ok := exit.Sys().(syscall.WaitStatus)
	if !ok || !wait.Signaled() || wait.Signal() != syscall.SIGKILL {
		t.Fatalf("unexpected worker exit: %v %s", err, output)
	}
	job.State, job.Error = "failed", queuedPauseReason
	if err := cleanupDownloadCheckpoints(root, map[string]*Job{job.ID: &job}); err != nil {
		t.Fatal(err)
	}
	parent, err := downloadCheckpointDir(root, job)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 || !validCheckpointSHA256(entries[0].Name()) {
		t.Fatalf("uncommitted checkpoint survived: %v %v", entries, err)
	}
	dest := filepath.Join(t.TempDir(), "sample")
	if err := restoreDirectDownloadCheckpoint(context.Background(), root, job, "", "one", dest); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest + ".part"); err != nil || string(data) != "hello" {
		t.Fatalf("committed checkpoint damaged: %q %v", data, err)
	}
}

func TestCompletedPauseQuotaPreservesPublishedInode(t *testing.T) {
	root, job, _ := checkpointFixture(t)
	live := filepath.Join(root, "library", job.OwnerID, job.Author, job.PostID)
	if err := os.MkdirAll(live, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(live, "sample")
	if err := os.WriteFile(source, []byte("complete"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := withStorageBudget(context.Background(), root, job.OwnerID, 0, 1)
	ctx.Value(storageBudgetKey{}).(*storageBudget).maxUser = 8
	a := completedPauseAsset{key: "one", identity: shaText("identity"), path: source, size: 8, digest: shaText("complete")}
	if err := persistCompletedPauseAsset(ctx, root, job, a); !errors.Is(err, errStorageUserQuota) {
		t.Fatalf("hardlink bypassed logical quota: %v", err)
	}
	if err := discardJobDownloadCheckpoint(root, job); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(source); err != nil || string(data) != "complete" {
		t.Fatalf("live archive changed on failure: %q %v", data, err)
	}
}
