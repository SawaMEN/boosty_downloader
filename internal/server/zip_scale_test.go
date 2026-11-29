package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestPortableZIPFilesBoundedLargeManifest(t *testing.T) {
	manifest := ArchiveManifest{Assets: make([]ArchiveAsset, 4998)}
	for i := range manifest.Assets {
		manifest.Assets[i].Filename = fmt.Sprintf("asset-%04d.mp4", i)
	}
	files, err := portableZipFiles(manifest)
	if err != nil {
		t.Fatalf("4998 assets must fit with two portable files: %v", err)
	}
	if len(files) != 5000 || !sort.StringsAreSorted(files) {
		t.Fatalf("incorrect large archive inventory: %d entries", len(files))
	}

	manifest.Assets = append(manifest.Assets, ArchiveAsset{Filename: "new.mp4"})
	if _, err := portableZipFiles(manifest); err == nil {
		t.Fatal("5001 unique portable ZIP entries were accepted")
	}

	// Repeated media names must not multiply ZIP entries or bypass the
	// absolute limit on the number of manifest records.
	manifest.Assets = make([]ArchiveAsset, 5000)
	for i := range manifest.Assets {
		manifest.Assets[i].Filename = "duplicate.mp4"
	}
	files, err = portableZipFiles(manifest)
	if err != nil || len(files) != 3 {
		t.Fatalf("duplicate manifest entry handling: %d files, %v", len(files), err)
	}
	manifest.Assets = append(manifest.Assets, ArchiveAsset{Filename: "duplicate.mp4"})
	if _, err := portableZipFiles(manifest); err == nil {
		t.Fatal("unbounded manifest entries accepted despite duplicate ZIP names")
	}
}

// Covers thousands of sequential O_NOFOLLOW descriptor opens with a real
// authenticated HTTP handler. A per-file descriptor leak or ZIP method
// regression must fail rather than silently passing a trivial one-file test.
func TestZIPThousandMediaEntries(t *testing.T) {
	const n = 1000
	app, err := New(Config{
		AdminUser: "admin", AdminPassword: "strong-password-123",
		SecretKey: testKey(t), DataDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	owner := testLogin(t, app, "admin", "strong-password-123")
	j := Job{
		ID: strings.Repeat("c", 24), OwnerID: "admin",
		Author: "creator", PostID: "many-small-media",
		Title: "Media stress fixture", State: "done",
		CreatedAt: time.Now().UTC(),
	}
	if err := app.store.upsert(j); err != nil {
		t.Fatal(err)
	}
	base := app.store.archiveDir(j.OwnerID, j.Author, j.PostID)
	mediaDir := filepath.Join(base, "media")
	if err := os.MkdirAll(mediaDir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := ArchiveManifest{
		Title: j.Title, Author: j.Author, PostID: j.PostID,
		CapturedAt: time.Now().UTC(),
		Assets:     make([]ArchiveAsset, n),
	}
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("chunk-%04d.bin", i)
		data := []byte(fmt.Sprintf("payload-%04d", i))
		manifest.Assets[i] = ArchiveAsset{
			Filename: name, Type: "file", Size: int64(len(data)),
		}
		if err := os.WriteFile(filepath.Join(mediaDir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSON(filepath.Join(base, "manifest.json"), manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "index.html"), []byte("<h1>Many media</h1>"), 0600); err != nil {
		t.Fatal(err)
	}

	raw := testArchiveResponse(t, app, owner, "GET",
		"/api/jobs/"+j.ID+"/zip", "", http.StatusOK)
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) != n+2 {
		t.Fatalf("expected %d ZIP files, got %d", n+2, len(zr.File))
	}
	for _, item := range zr.File {
		if !strings.HasPrefix(item.Name, "media/") {
			continue
		}
		if item.Method != zip.Store {
			t.Fatalf("%s: expected method STORE, got %d", item.Name, item.Method)
		}
		r, err := item.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(r)
		closeErr := r.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("invalid %s: %v, %v", item.Name, readErr, closeErr)
		}
		if len(body) != len("payload-0000") {
			t.Fatalf("incomplete archived file %s", item.Name)
		}
	}
}

type zipCancelWriter struct {
	cancel context.CancelFunc
	sizes  []int
}

func (w *zipCancelWriter) Write(p []byte) (int, error) {
	w.sizes = append(w.sizes, len(p))
	w.cancel()
	return len(p), nil
}

func TestPortableZIPCopyUsesBoundedBufferAndCancellation(t *testing.T) {
	payload := bytes.Repeat([]byte("a"), 3*archiveTransferChunk)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &zipCancelWriter{cancel: cancel}
	// bytes.Reader implements WriterTo. The helper must still use the
	// bounded buffer and stop after the first write canceled the request.
	buffer := make([]byte, archiveTransferChunk)
	n, err := copyPortableZIPEntry(ctx, w, bytes.NewReader(payload), buffer)
	if !errors.Is(err, context.Canceled) || n != archiveTransferChunk || len(w.sizes) != 1 || w.sizes[0] != archiveTransferChunk {
		t.Fatalf("copy bypassed bounded cancellation: %d %v %v", n, err, w.sizes)
	}
	var out bytes.Buffer
	n, err = copyPortableZIPEntry(context.Background(), &out, bytes.NewReader(payload), buffer)
	if err != nil || n != int64(len(payload)) || !bytes.Equal(out.Bytes(), payload) {
		t.Fatal("bounded copy changed payload", err)
	}
}

func BenchmarkPortableZIPStreaming(b *testing.B) {
	// Synthetic 64 MiB media payload, split across 1024 entries. The
	// sink discards bytes to measure packing/hashing, not network or disk.
	payload := bytes.Repeat([]byte("media payload 12"), 4096)
	for _, mode := range []string{"per-file", "reused"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(payload) * 1024))
			for i := 0; i < b.N; i++ {
				zw := zip.NewWriter(io.Discard)
				var buffer *guardedCopyBuffer
				if mode == "reused" {
					buffer = acquireGuardedCopyBuffer()
				}
				for j := 0; j < 1024; j++ {
					entry, err := zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("media/%04d.bin", j), Method: zip.Store})
					if err != nil {
						b.Fatal(err)
					}
					digest := sha256.New()
					src := io.TeeReader(bytes.NewReader(payload), digest)
					var copied int64
					if buffer == nil {
						copied, err = io.Copy(entry, src)
					} else {
						copied, err = copyPortableZIPEntry(context.Background(), entry, src, buffer[:archiveTransferChunk])
					}
					if err != nil || copied != int64(len(payload)) {
						b.Fatal("copy failed", err)
					}
				}
				if buffer != nil {
					releaseGuardedCopyBuffer(buffer)
				}
				if err := zw.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
