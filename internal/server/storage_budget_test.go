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

func TestStorageUsageCountsOwnerOnlyAndTemporary(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "library", "alice", "post")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "movie.part"), []byte("five!"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "library", "bob"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "library", "bob", "secret"), []byte("other data"), 0600); err != nil {
		t.Fatal(err)
	}
	used, err := userStoredBytes(root, "alice")
	if err != nil || used != 5 {
		t.Fatalf("used=%d err=%v", used, err)
	}
	used, err = userStoredBytes(root, "no-such-owner")
	if err != nil || used != 0 {
		t.Fatalf("missing owner: %d %v", used, err)
	}
	if _, err := userStoredBytes(root, "../bob"); err == nil {
		t.Fatal("path traversal accepted")
	}
}

func TestStorageUsageRejectsSymlinks(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "library", "alice")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/passwd", filepath.Join(folder, "foreign")); err != nil {
		t.Fatal(err)
	}
	if _, err := userStoredBytes(root, "alice"); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestStorageQuotaRejectsWriteBeforeItReachesDisk(t *testing.T) {
	root := t.TempDir()
	folder := filepath.Join(root, "library", "alice")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "full.bin"), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := withStorageBudget(context.Background(), root, "alice", 0, 1)
	budget := ctx.Value(storageBudgetKey{}).(*storageBudget)
	budget.maxUser = 9 // fixture: 9-byte logical quota
	var written bytes.Buffer
	if _, err := guardedCopy(ctx, &written, strings.NewReader("123")); err == nil {
		t.Fatal("quota exceeded")
	}
	if written.Len() != 0 {
		t.Fatalf("wrote %d bytes before quota check", written.Len())
	}
	if _, err := guardedCopy(ctx, &written, strings.NewReader("!")); err != nil {
		t.Fatal(err)
	}
	if written.String() != "!" {
		t.Fatal("allowed byte lost")
	}
}

func TestStorageGuardEnforcesFreeReserveAndCancellation(t *testing.T) {
	root := t.TempDir()
	_, free, err := filesystemBytes(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withStorageBudget(context.Background(), root, "alice", 1, 0)
	budget := ctx.Value(storageBudgetKey{}).(*storageBudget)
	budget.minFree = free + 1
	var out bytes.Buffer
	if _, err := guardedCopy(ctx, &out, strings.NewReader("video")); err == nil {
		t.Fatal("free-space reserve bypassed")
	}
	if out.Len() != 0 {
		t.Fatal("data was written despite low free space")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := guardedCopy(canceled, &out, strings.NewReader("x")); err == nil {
		t.Fatal("cancellation ignored")
	}
}

type chunkRecordingWriter struct {
	sizes []int
}

func (w *chunkRecordingWriter) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	return len(p), nil
}

func TestGuardedCopyBoundsWriterTo(t *testing.T) {
	payload := bytes.Repeat([]byte("x"), 2*guardedCopyChunkBytes+17)
	// bytes.Reader implements io.WriterTo; the old CopyBuffer path issued
	// one write for the whole payload, ignoring the supplied buffer.
	var out chunkRecordingWriter
	n, err := guardedCopy(context.Background(), &out, bytes.NewReader(payload))
	if err != nil || n != int64(len(payload)) {
		t.Fatalf("copy: n=%d err=%v", n, err)
	}
	if len(out.sizes) != 3 || out.sizes[0] != guardedCopyChunkBytes ||
		out.sizes[1] != guardedCopyChunkBytes || out.sizes[2] != 17 {
		t.Fatalf("unbounded writes: %v", out.sizes)
	}
}

func TestGuardedCopyCanceledEmptySource(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if n, err := guardedCopy(ctx, &out, strings.NewReader("")); n != 0 || err != context.Canceled {
		t.Fatalf("canceled empty copy: n=%d err=%v", n, err)
	}
}

func TestBudgetedArchiveMetadataPreservesPreviousHardlink(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "library", "alice")
	live, stage := filepath.Join(parent, "post"), filepath.Join(parent, "stage")
	for _, dir := range []string{live, stage} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	original, target := filepath.Join(live, "post.json"), filepath.Join(stage, "post.json")
	if err := os.WriteFile(original, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(original, target); err != nil {
		t.Fatal(err)
	}
	ctx := withStorageBudget(context.Background(), root, "alice", 0, 1)
	b := ctx.Value(storageBudgetKey{}).(*storageBudget)
	b.maxUser = 9
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		t.Fatal(err)
	}
	if err := writeBudgetedArchiveFile(ctx, target, []byte("four")); !errors.Is(err, errStorageUserQuota) {
		t.Fatalf("atomic replacement peak not checked: %v", err)
	}
	if b.used != 6 {
		t.Fatal("rejected write changed quota")
	}
	b.maxUser = 10
	if err := writeBudgetedArchiveFile(ctx, target, []byte("four")); err != nil {
		t.Fatal(err)
	}
	if b.used != 7 {
		t.Fatalf("replacement accounting: %d", b.used)
	}
	if err := removeBudgetedArchiveFile(ctx, target); err != nil {
		t.Fatal(err)
	}
	if err := removeBudgetedArchiveFile(ctx, target); err != nil || b.used != 3 {
		t.Fatalf("duplicate removal credited quota: %d %v", b.used, err)
	}
	if got, err := os.ReadFile(original); err != nil || string(got) != "old" {
		t.Fatal("metadata operation changed live archive", err)
	}
}

func TestBudgetedArchiveMetadataRejectsLowReserveAndCancellation(t *testing.T) {
	root := t.TempDir()
	_, free, err := filesystemBytes(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx := withStorageBudget(context.Background(), root, "alice", 1, 0)
	b := ctx.Value(storageBudgetKey{}).(*storageBudget)
	b.minFree = free
	path := filepath.Join(root, "metadata.json")
	if err := writeArchiveJSONWithBudget(ctx, path, "payload", 0); !errors.Is(err, errStorageFreeReserve) {
		t.Fatalf("metadata bypassed free reserve: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := writeBudgetedArchiveFile(canceled, path, []byte("data")); !errors.Is(err, context.Canceled) {
		t.Fatalf("metadata ignored cancellation: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("failed metadata write left a file", err)
	}
}

func TestBudgetedArchiveMetadataSharesMediaDiskGate(t *testing.T) {
	root := t.TempDir()
	release, err := acquireMediaDiskWrite(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	path := filepath.Join(root, "index.html")
	if err := writeBudgetedArchiveFile(ctx, path, []byte("html")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("metadata bypassed disk gate: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("metadata written while another writer held gate", err)
	}
}
