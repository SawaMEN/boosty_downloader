package server

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifiedSegmentsSurvivePause(t *testing.T) {
	root, job, _ := checkpointFixture(t)
	raw := "https://cdn.example/segment?token=private"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := &downloadRun{cancel: cancel}
	run.pause.Store(true)
	ctx = withDirectPauseCheckpoint(context.WithValue(ctx, downloadRunKey{}, run), root, job, "video")
	dir := t.TempDir()
	cacheCtx, cleanup := withVerifiedSegmentCache(ctx, filepath.Join(dir, "movie.mp4"))
	defer cleanup()
	full, probes := 0, 0
	fetch := func(_ context.Context, url, byteRange, ifRange string) (*http.Response, error) {
		if url != raw {
			t.Fatal("hashed URL used as network address")
		}
		if byteRange == "" {
			full++
			return fakeMedia(200, "abcdef", map[string]string{"ETag": "\"v1\""}, 6), nil
		}
		probes++
		if byteRange != "bytes=0-0" || ifRange != "\"v1\"" {
			t.Fatal("invalid revalidation")
		}
		return fakeMedia(206, "a", map[string]string{"ETag": "\"v1\"", "Content-Range": "bytes 0-0/6"}, 1), nil
	}
	if _, err := fetchHLSSegment(cacheCtx, fetch, raw, filepath.Join(dir, "first"), 100); err != nil {
		t.Fatal(err)
	}
	cancel()
	cleanup()
	checkpoint := directPauseCheckpoint{root: root, job: job, asset: "video"}
	path, err := pauseSegmentPath(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	record, err := os.ReadFile(filepath.Join(path, pauseSegmentManifest))
	if err != nil || strings.Contains(string(record), "token=private") || strings.Contains(string(record), "https://") {
		t.Fatalf("invalid persistent record: %v", err)
	}
	next := withDirectPauseCheckpoint(context.Background(), root, job, "video")
	next, done := withVerifiedSegmentCache(next, filepath.Join(dir, "movie.mp4"))
	defer done()
	dest := filepath.Join(dir, "second")
	if n, err := fetchHLSSegment(next, fetch, raw, dest, 100); err != nil || n != 6 {
		t.Fatalf("resumed segment: %d %v", n, err)
	}
	if full != 1 || probes != 1 {
		t.Fatalf("segment was downloaded again: full=%d probes=%d", full, probes)
	}
	if b, err := os.ReadFile(dest); err != nil || string(b) != "abcdef" {
		t.Fatalf("wrong segment: %q %v", b, err)
	}
}
