package server

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestDownloadQualityCeilingAndRenewal(t *testing.T) {
	m := boosty.Media{ID: "one", Type: "ok_video", PlayerURLs: []boosty.PlayerURL{
		{Type: "full_hd", URL: "https://cdn.example/full"},
		{Type: "medium", URL: "https://cdn.example/medium"},
	}}
	for _, tc := range []struct{ preferred, want string }{
		{"best", "full_hd"}, {"high", "medium"}, {"medium", "medium"}, {"low", ""},
	} {
		got, _ := chooseDownloadVideo(m, tc.preferred)
		if got != tc.want {
			t.Fatalf("%s: selected %s, want %s", tc.preferred, got, tc.want)
		}
	}
	fresh := m
	fresh.PlayerURLs = []boosty.PlayerURL{{Type: "full_hd", URL: "https://cdn.example/new-full"}, {Type: "medium", URL: "https://cdn.example/new-medium"}}
	post, current := recoveryPost(t, m, true), recoveryPost(t, fresh, true)
	if raw, err := renewedMediaURLForQuality(post, current, m, "medium"); err != nil || raw != "https://cdn.example/new-medium" {
		t.Fatalf("selected rendition changed: %q %v", raw, err)
	}
}

func TestDownloadControlOwnerIsolation(t *testing.T) {
	app, owner, _, _, _ := hashedZIPFixture(t, []byte("fixture"))
	member := testMember(t, app, "stopmember")
	user, ok := app.accounts.userByName("stopmember")
	if !ok {
		t.Fatal("member missing")
	}
	now := time.Now().UTC()
	queued := Job{ID: "stop-queued", OwnerID: user.ID, Author: "creator", PostID: "stop-queued", State: "queued", CreatedAt: now, UpdatedAt: now}
	other := Job{ID: "stop-other", OwnerID: "admin", Author: "creator", PostID: "stop-other", State: "queued", CreatedAt: now, UpdatedAt: now}
	running := Job{ID: "stop-running", OwnerID: user.ID, Author: "creator", PostID: "stop-running", State: "running", CreatedAt: now, UpdatedAt: now}
	app.store.mu.Lock()
	err := app.store.replaceStorageBatchLocked([]Job{queued, other, running}, nil)
	app.store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.downloadMu.Lock()
	if app.downloadCancel == nil {
		app.downloadCancel = make(map[string]*downloadRun)
	}
	app.downloadCancel[running.ID] = &downloadRun{owner: user.ID, cancel: cancel, started: now}
	app.downloadMu.Unlock()
	defer func() {
		app.downloadMu.Lock()
		delete(app.downloadCancel, running.ID)
		app.downloadMu.Unlock()
	}()
	report := policyRequest(t, app, owner, "GET", "/api/downloads/progress", "", 200)
	if strings.Contains(string(report), running.ID) {
		t.Fatal("another owner's progress leaked")
	}
	report = policyRequest(t, app, member, "POST", "/api/downloads/stop", "", 200)
	var result map[string]int
	if json.Unmarshal(report, &result) != nil || result["stopped"] != 1 || result["stopping"] != 1 || ctx.Err() == nil {
		t.Fatalf("unexpected stop result: %s", report)
	}
	if j, _ := app.store.get(queued.ID); j.State != "failed" {
		t.Fatal("queued task was not stopped")
	}
	if j, _ := app.store.get(other.ID); j.State != "queued" {
		t.Fatal("other owner's task was stopped")
	}
}

func TestCountedDownloadBodyReportsActualBytes(t *testing.T) {
	run := &downloadRun{}
	ctx := context.WithValue(context.Background(), downloadRunKey{}, run)
	fetch := trackDownloadBytes(ctx, func(context.Context, string, string, string) (*http.Response, error) {
		return &http.Response{Body: io.NopCloser(strings.NewReader("sample"))}, nil
	})
	res, err := fetch(ctx, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err != nil || run.bytes.Load() != 6 {
		t.Fatal("incorrect network byte accounting")
	}
}

func TestAuthorMediaExportOwnArchiveOnly(t *testing.T) {
	payload := []byte("author media payload")
	app, owner, _, zipPath, _ := hashedZIPFixture(t, payload)
	id := strings.TrimSuffix(strings.TrimPrefix(zipPath, "/api/jobs/"), "/zip")
	job, ok := app.store.get(id)
	if !ok {
		t.Fatal("missing archive")
	}
	path := "/api/authors/" + job.Author + "/media.zip?types=file"
	raw := policyRequest(t, app, owner, "GET", path, "", 200)
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(z.File) != 1 {
		t.Fatalf("invalid media ZIP: %v", err)
	}
	f, err := z.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatal("export changed the media")
	}
	member := testMember(t, app, "exportmember")
	policyRequest(t, app, member, "GET", path, "", 404)
}

func TestDirectDownloadReportsValidatedProgress(t *testing.T) {
	run := &downloadRun{}
	ctx := context.WithValue(context.Background(), downloadRunKey{}, run)
	fetch := trackDownloadBytes(ctx, func(context.Context, string, string, string) (*http.Response, error) {
		return fakeMedia(200, "hello", nil, 5), nil
	})
	dest := filepath.Join(t.TempDir(), "sample.bin")
	n, _, err := downloadFile(ctx, fetch, "https://cdn.example/sample.bin", dest, 5)
	if err != nil || n != 5 {
		t.Fatalf("direct download: %d %v", n, err)
	}
	run.fileMu.Lock()
	file := run.file
	run.fileMu.Unlock()
	if file.Total != 5 || file.Received != 5 || run.bytes.Load() != 5 {
		t.Fatalf("unexpected progress: %+v, network=%d", file, run.bytes.Load())
	}
	resetCurrentDownload(ctx)
	run.fileMu.Lock()
	file = run.file
	run.fileMu.Unlock()
	if file.Total != 0 || file.Received != 0 || file.Sequence != 2 {
		t.Fatalf("old file progress survived reset: %+v", file)
	}
}
