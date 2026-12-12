package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestActivePauseDirectMediaRecoveryTwice(t *testing.T) {
	root, job, _ := checkpointFixture(t)
	media := boosty.Media{ID: "one", Type: "file", URL: "https://cdn.example/sample", Size: 10}
	post := recoveryPost(t, media, true)
	for _, step := range []struct {
		start, data, contentRange string
		length                    int64
		status                    int
	}{
		{"", "hello", "", 10, 200},
		{"bytes=5-", "wo", "bytes 5-9/10", 5, 206},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		run := &downloadRun{cancel: cancel}
		run.pause.Store(true)
		ctx = withDirectPauseCheckpoint(context.WithValue(ctx, downloadRunKey{}, run), root, job, "one")
		dest := filepath.Join(t.TempDir(), "sample")
		fetch := func(_ context.Context, _, byteRange, ifRange string) (*http.Response, error) {
			if byteRange != step.start || (byteRange != "" && ifRange != "\"v1\"") {
				t.Fatalf("unexpected range: %q %q", byteRange, ifRange)
			}
			headers := map[string]string{"ETag": "\"v1\""}
			if step.contentRange != "" {
				headers["Content-Range"] = step.contentRange
			}
			res := fakeMedia(step.status, "", headers, step.length)
			res.Body = io.NopCloser(io.MultiReader(strings.NewReader(step.data), canceledCheckpointReader{cancel: cancel}))
			return res, nil
		}
		_, _, err := downloadMediaWithRecovery(ctx, fetch, nil, post, media, dest, 10)
		cancel()
		if !errors.Is(err, context.Canceled) || run.pauseErr != nil {
			t.Fatalf("pause: %v, checkpoint: %v", err, run.pauseErr)
		}
		if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
			t.Fatal("unpublished partial not cleaned")
		}
	}
	job.State, job.Error = "failed", queuedPauseReason
	if err := cleanupDownloadCheckpoints(root, map[string]*Job{job.ID: &job}); err != nil {
		t.Fatal(err)
	}
	ctx := withDirectPauseCheckpoint(context.Background(), root, job, "one")
	dest := filepath.Join(t.TempDir(), "sample")
	fetch := func(_ context.Context, _, byteRange, ifRange string) (*http.Response, error) {
		if byteRange != "bytes=7-" || ifRange != "\"v1\"" {
			t.Fatalf("latest checkpoint not used: %q %q", byteRange, ifRange)
		}
		return fakeMedia(206, "rld", map[string]string{"ETag": "\"v1\"", "Content-Range": "bytes 7-9/10"}, 3), nil
	}
	n, digest, err := downloadMediaWithRecovery(ctx, fetch, nil, post, media, dest, 10)
	if err != nil || n != 10 || digest != shaText("helloworld") {
		t.Fatalf("resume: %d %q %v", n, digest, err)
	}
	if err := discardJobDownloadCheckpoint(root, job); err != nil {
		t.Fatal(err)
	}
	if path, err := downloadCheckpointDir(root, job); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("checkpoint retained after discard")
	}
}

func TestDownloadCheckpointStartupCleanup(t *testing.T) {
	root, job, source := checkpointFixture(t)
	job.State, job.Error = "failed", queuedPauseReason
	other := job
	other.ID = "other"
	for _, j := range []Job{job, other} {
		if err := saveDirectDownloadCheckpoint(context.Background(), root, j, "", "one", source); err != nil {
			t.Fatal(err)
		}
	}
	path, err := downloadCheckpointDir(root, job)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := os.MkdirTemp(path, ".pending-")
	if err != nil {
		t.Fatal(err)
	}
	if err := cleanupDownloadCheckpoints(root, map[string]*Job{job.ID: &job}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal("abandoned temporary checkpoint retained")
	}
	if otherPath, err := downloadCheckpointDir(root, other); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(otherPath); !os.IsNotExist(err) {
		t.Fatal("orphaned checkpoint retained")
	}
	if err := restoreDirectDownloadCheckpoint(context.Background(), root, job, "", "one", filepath.Join(t.TempDir(), "sample")); err != nil {
		t.Fatalf("paused checkpoint lost: %v", err)
	}
}

func TestActivePauseOwnerAndStop(t *testing.T) {
	app, owner, _, _, _ := hashedZIPFixture(t, []byte("fixture"))
	member := testMember(t, app, "pausemember")
	user, ok := app.accounts.userByName("pausemember")
	if !ok {
		t.Fatal("member missing")
	}
	now := time.Now().UTC()
	job := Job{ID: "pause-active", OwnerID: user.ID, Author: "author", PostID: "post", State: "running", CreatedAt: now, UpdatedAt: now}
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &downloadRun{owner: user.ID, cancel: cancel, started: now}
	app.downloadMu.Lock()
	if app.downloadCancel == nil {
		app.downloadCancel = make(map[string]*downloadRun)
	}
	app.downloadCancel[job.ID] = run
	app.downloadMu.Unlock()
	defer func() {
		app.downloadMu.Lock()
		delete(app.downloadCancel, job.ID)
		app.downloadMu.Unlock()
	}()
	policyRequest(t, app, owner, "POST", "/api/jobs/"+job.ID+"/pause", "", 409)
	if run.pause.Load() || ctx.Err() != nil {
		t.Fatal("foreign owner paused job")
	}
	policyRequest(t, app, member, "POST", "/api/jobs/"+job.ID+"/pause", "", 200)
	if !run.pause.Load() || ctx.Err() == nil {
		t.Fatal("active pause not requested")
	}
	policyRequest(t, app, member, "POST", "/api/jobs/"+job.ID+"/stop", "", 200)
	if run.pause.Load() {
		t.Fatal("stop did not supersede pause")
	}
	policyRequest(t, app, member, "POST", "/api/jobs/"+job.ID+"/pause", "", 409)
	if run.pause.Load() {
		t.Fatal("pause superseded a pending stop")
	}
}
