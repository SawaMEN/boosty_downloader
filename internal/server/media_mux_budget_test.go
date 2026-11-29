package server

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMediaMuxOutputLimit(t *testing.T) {
	root := t.TempDir()
	ctx := withStorageBudget(context.Background(), root, "owner", 0, 1)
	b := ctx.Value(storageBudgetKey{}).(*storageBudget)
	b.initialized, b.used, b.maxUser = true, 7, 10
	limit, err := mediaMuxOutputLimit(ctx, 100)
	if err != nil || limit != 3 {
		t.Fatalf("limit=%d err=%v", limit, err)
	}
	b.used = 10
	if _, err := mediaMuxOutputLimit(ctx, 100); err == nil {
		t.Fatal("zero remaining quota allowed mux")
	}
}

func TestBoundedMediaMuxRejectsFastOverflow(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mp4")
	err := runBoundedMediaMux(context.Background(), "/bin/sh", []string{"-c", "printf 123456789 > \"$1\"", "fixture", output}, output, 5)
	if !errors.Is(err, errMediaMuxLimit) {
		t.Fatalf("fast overflow accepted: %v", err)
	}
}

func TestBoundedMediaMuxStopsRunningOverflow(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := runBoundedMediaMux(ctx, "/bin/sh", []string{"-c", "printf 123456789 > \"$1\"; while :; do :; done", "fixture", output}, output, 5)
	if !errors.Is(err, errMediaMuxLimit) {
		t.Fatalf("running overflow not stopped: %v", err)
	}
}

func TestBoundedMediaMuxAcceptsSmallOutputAndRejectsExisting(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mp4")
	args := []string{"-c", "printf 123 > \"$1\"", "fixture", output}
	if err := runBoundedMediaMux(context.Background(), "/bin/sh", args, output, 5); err != nil {
		t.Fatal(err)
	}
	if err := runBoundedMediaMux(context.Background(), "/bin/sh", args, output, 5); err == nil {
		t.Fatal("existing output was reused")
	}
	got, err := os.ReadFile(output)
	if err != nil || string(got) != "123" {
		t.Fatalf("existing output modified: %q %v", got, err)
	}
}

func TestBoundedMediaMuxCancellation(t *testing.T) {
	output := filepath.Join(t.TempDir(), "out.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	err := runBoundedMediaMux(ctx, "/bin/sh", []string{"-c", "while :; do :; done"}, output, 5)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

// The longer rendition runner shares the same logical quota and output
// enforcement even when the encoder writes more than one polling interval
// would normally observe.
func TestBoundedRenditionRejectsQuotaOverflow(t *testing.T) {
	root := t.TempDir()
	ctx := withStorageBudget(context.Background(), root, "owner", 0, 1)
	b := ctx.Value(storageBudgetKey{}).(*storageBudget)
	b.initialized, b.used, b.maxUser = true, 7, 10
	output := filepath.Join(root, "rendition.mp4")
	err := runBoundedMediaMuxFor(ctx, "/bin/sh", []string{"-c", "printf 1234 > \"$1\"", "fixture", output}, output, maxArchiveMediaSize, time.Second)
	if !errors.Is(err, errMediaMuxLimit) {
		t.Fatalf("rendition exceeded remaining quota: %v", err)
	}
	if b.used != 7 {
		t.Fatal("failed rendition charged logical quota")
	}
}

func TestBoundedRenditionHonorsTimeout(t *testing.T) {
	output := filepath.Join(t.TempDir(), "rendition.mp4")
	err := runBoundedMediaMuxFor(context.Background(), "/bin/sh",
		[]string{"-c", "while :; do :; done"}, output, maxArchiveMediaSize, 100*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("rendition timeout lost: %v", err)
	}
}

func TestMediaMuxSlotWaitIsCancelableAndDoesNotStartProcess(t *testing.T) {
	release, err := acquireMediaMuxSlot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "out.mp4")
	args := []string{"-c", "printf 123 > \"$1\"", "fixture", output}
	err = runBoundedMediaMuxFor(context.Background(), "/bin/sh", args, output, 5, 50*time.Millisecond)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued mux did not honor its deadline: %v", err)
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatal("queued mux started while the slot was occupied")
	}
	if err := runBoundedMediaMuxFor(context.Background(), "/bin/sh", args, output, 5, time.Second); err != nil {
		t.Fatal("slot was not reusable after queue cancellation", err)
	}
}

func TestMediaMuxSlotReleasedAfterProcessFailure(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "failed.mp4")
	if err := runBoundedMediaMuxFor(context.Background(), "/bin/sh", []string{"-c", "exit 1"}, output, 5, time.Second); err == nil {
		t.Fatal("failed process accepted")
	}
	output = filepath.Join(dir, "next.mp4")
	if err := runBoundedMediaMuxFor(context.Background(), "/bin/sh", []string{"-c", "printf 123 > \"$1\"", "fixture", output}, output, 5, time.Second); err != nil {
		t.Fatal("failed process retained mux slot", err)
	}
}

func TestMediaMuxReservationBlocksCompetingWritesAndReleases(t *testing.T) {
	root := t.TempDir()
	_, free, err := filesystemBytes(root)
	if err != nil || free < 4<<20 {
		t.Skip("not enough fixture disk space")
	}
	ctx := withStorageBudget(context.Background(), root, "owner", 1, 0)
	b := ctx.Value(storageBudgetKey{}).(*storageBudget)
	// Consume almost all admissible headroom without allocating the disk.
	b.minFree = free - (1 << 20)
	limit, release, err := reserveMediaMuxOutput(ctx, filepath.Join(root, "mux.mp4"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if limit <= 0 || limit > 1<<20 {
		t.Fatalf("invalid reserved limit %d", limit)
	}
	// A write larger than the unreserved headroom cannot proceed even
	// when its own policy has no disk limit.
	for _, base := range []context.Context{context.Background(), ctx} {
		wait, cancel := context.WithTimeout(base, 40*time.Millisecond)
		var out bytes.Buffer
		n, err := guardedCopy(wait, &out, strings.NewReader(strings.Repeat("a", guardedCopyChunkBytes)))
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || n != 0 || out.Len() != 0 {
			t.Fatalf("writer bypassed reservation: %d %v", n, err)
		}
	}
	wait, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	meta := filepath.Join(root, "manifest.json")
	err = writeBudgetedArchiveFile(wait, meta, bytes.Repeat([]byte("x"), guardedCopyChunkBytes))
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("metadata bypassed reservation: %v", err)
	}
	if _, err := os.Lstat(meta); !os.IsNotExist(err) {
		t.Fatal("blocked metadata was written")
	}
	release()
	release()
	var out bytes.Buffer
	if n, err := guardedCopy(context.Background(), &out, strings.NewReader("ok")); n != 2 || err != nil {
		t.Fatalf("writer did not resume after release: %d %v", n, err)
	}
}

func TestMediaMuxReservationDoesNotCreditSparseLength(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "mux.mp4")
	limit, release, err := reserveMediaMuxOutput(context.Background(), path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(limit); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	unlock, err := acquireMediaDiskWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	left := activeMediaMuxReservation.remaining()
	unlock()
	if left != limit {
		t.Fatalf("sparse apparent length was credited: %d of %d", left, limit)
	}
}

func TestMediaMuxReservationReleasedAfterFailedProcess(t *testing.T) {
	for _, mode := range []string{"start", "overflow", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "out.mp4")
			binary := "/bin/sh"
			args := []string{"-c", "printf 123456 > \"$1\"", "fixture", output}
			if mode == "start" {
				binary = filepath.Join(t.TempDir(), "nonexistent")
			}
			if mode == "timeout" {
				args = []string{"-c", "while :; do :; done"}
			}
			if err := runBoundedMediaMuxFor(context.Background(), binary, args, output, 5, 100*time.Millisecond); err == nil {
				t.Fatal("expected failed mux")
			}
			unlock, err := acquireMediaDiskWrite(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			active := activeMediaMuxReservation != nil
			unlock()
			if active {
				t.Fatal("failed mux retained reservation")
			}
		})
	}
}
