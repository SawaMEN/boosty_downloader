package server

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestParallelDownloadPauseAndStopIsolation(t *testing.T) {
	app, cookie, _, _, _ := hashedZIPFixture(t, []byte("fixture"))
	now := time.Now().UTC()
	jobs := []Job{
		{ID: "parallel-pause", OwnerID: "admin", Author: "creator", PostID: "parallel-pause", State: "queued", CreatedAt: now},
		{ID: "parallel-stop", OwnerID: "admin", Author: "creator", PostID: "parallel-stop", State: "queued", CreatedAt: now},
	}
	_, _, source := checkpointFixture(t)
	for _, job := range jobs {
		if err := app.store.upsert(job); err != nil {
			t.Fatal(err)
		}
		if err := saveDirectDownloadCheckpoint(context.Background(), app.store.root, job, "", "one", source); err != nil {
			t.Fatal(err)
		}
	}
	first, firstCtx, firstRun, ok := app.startDownload(jobs[0].ID)
	if !ok {
		t.Fatal("first job not claimed")
	}
	defer firstRun.cancel()
	second, secondCtx, secondRun, ok := app.startDownload(jobs[1].ID)
	if !ok {
		t.Fatal("second job not claimed")
	}
	defer secondRun.cancel()
	policyRequest(t, app, cookie, "POST", "/api/jobs/"+first.ID+"/pause", "", 200)
	if firstCtx.Err() == nil || secondCtx.Err() != nil || secondRun.pause.Load() {
		t.Fatal("pause affected another active job")
	}
	policyRequest(t, app, cookie, "POST", "/api/jobs/"+second.ID+"/stop", "", 200)
	if secondCtx.Err() == nil || !firstRun.pause.Load() {
		t.Fatal("stop affected another active job")
	}
	// Both workers have been canceled before their first network request.
	// Finalize concurrently using the production worker and archive gates.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		app.runClaimedDownload(firstCtx, first, firstRun)
	}()
	go func() {
		defer wg.Done()
		app.runClaimedDownload(secondCtx, second, secondRun)
	}()
	wg.Wait()
	paused, ok := app.store.get(first.ID)
	if !ok || !isPausedDownload(paused) {
		t.Fatalf("first job not paused: %+v", paused)
	}
	stopped, ok := app.store.get(second.ID)
	if !ok || stopped.State != "failed" || stopped.Error != "загрузка остановлена пользователем" {
		t.Fatalf("second job not stopped: %+v", stopped)
	}
	app.downloadMu.Lock()
	remaining := len(app.downloadCancel)
	app.downloadMu.Unlock()
	if remaining != 0 {
		t.Fatalf("finished workers retained: %d", remaining)
	}
	dest := filepath.Join(t.TempDir(), "sample")
	if err := restoreDirectDownloadCheckpoint(context.Background(), app.store.root, paused, "", "one", dest); err != nil {
		t.Fatalf("paused checkpoint lost: %v", err)
	}
	stoppedDir, err := downloadCheckpointDir(app.store.root, stopped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stoppedDir); !os.IsNotExist(err) {
		t.Fatal("stopped job retained checkpoint")
	}
	if _, err := app.store.transitionToQueued(first.ID, first.OwnerID); err != nil {
		t.Fatal(err)
	}
	_, _, resumed, ok := app.startDownload(first.ID)
	if !ok {
		t.Fatal("paused job could not reclaim its slot")
	}
	resumed.cancel()
	app.downloadMu.Lock()
	delete(app.downloadCancel, first.ID)
	app.downloadMu.Unlock()
}

func TestExplicitDownloadStopWinsServiceShutdown(t *testing.T) {
	app, cookie, _, _, _ := hashedZIPFixture(t, []byte("fixture"))
	job := Job{ID: "shutdown-stop", OwnerID: "admin", Author: "creator", PostID: "shutdown-stop", State: "queued", CreatedAt: time.Now().UTC()}
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	_, _, source := checkpointFixture(t)
	if err := saveDirectDownloadCheckpoint(context.Background(), app.store.root, job, "", "one", source); err != nil {
		t.Fatal(err)
	}
	claimed, ctx, run, ok := app.startDownload(job.ID)
	if !ok {
		t.Fatal("job not claimed")
	}
	defer run.cancel()
	policyRequest(t, app, cookie, "POST", "/api/jobs/"+job.ID+"/stop", "", 200)
	app.cancel()
	app.runClaimedDownload(ctx, claimed, run)
	stopped, ok := app.store.get(job.ID)
	if !ok || stopped.State != "failed" || stopped.Error != "загрузка остановлена пользователем" {
		t.Fatalf("shutdown requeued an explicitly stopped job: %+v", stopped)
	}
	path, err := downloadCheckpointDir(app.store.root, stopped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("explicitly stopped job retained checkpoint")
	}
}
