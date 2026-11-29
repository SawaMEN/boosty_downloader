package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// Exercise concurrent HTTP projections and ZIP streaming while competing
// workers try to commit the same import page. No live Boosty requests.
func TestLibraryConcurrentLoad(t *testing.T) {
	payload := bytes.Repeat([]byte("archive payload"), 1<<16)
	app, owner, _, zipPath, _ := hashedZIPFixture(t, payload)
	member := testMember(t, app, "loadreader")
	id := strings.TrimSuffix(strings.TrimPrefix(zipPath, "/api/jobs/"), "/zip")
	testArchiveResponse(t, app, owner, "POST", "/api/jobs/"+id+"/shares", `{"username":"loadreader"}`, http.StatusOK)

	now := time.Now().UTC()
	current := AuthorImport{ID: "load-import", OwnerID: "admin", Author: "creator", State: "queued", CreatedAt: now}
	var fixture []Job
	for i := 0; i < 1000; i++ {
		post := fmt.Sprintf("load-old-%d", i)
		fixture = append(fixture, Job{ID: post, OwnerID: "admin", Author: "creator", PostID: post, Title: "Private load fixture", State: "done", CreatedAt: now, UpdatedAt: now})
	}
	app.store.mu.Lock()
	err := app.store.replaceStorageBatchLocked(fixture, nil)
	app.store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if added, err := app.store.createImports([]AuthorImport{current}); err != nil || len(added) != 1 {
		t.Fatalf("import fixture: %v", err)
	}
	current, ok := app.store.claimImport(current.ID)
	if !ok {
		t.Fatal("could not claim import")
	}
	feed := boosty.FeedResult{HasMore: true, NextOffset: "next"}
	for i := 0; i < 20; i++ {
		feed.Posts = append(feed.Posts, boosty.FeedPost{ID: fmt.Sprintf("load-new-%d", i), HasAccess: true})
	}
	feed.Posts = append(feed.Posts, feed.Posts[0], boosty.FeedPost{ID: "load-old-0", HasAccess: true})
	handler := app.Handler()
	start := make(chan struct{})
	var workers sync.WaitGroup
	errs := make(chan error, 8)
	results := make(chan bool, 2)
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			next, ids, err := app.store.commitImportPage(current, feed, 100, false)
			results <- err == nil
			if err == nil && (len(ids) != 20 || next.Scanned != 22 || next.Skipped != 2 || next.NextOffset != "next") {
				errs <- fmt.Errorf("incorrect concurrent import checkpoint")
			}
			if err != nil && len(ids) != 0 {
				errs <- fmt.Errorf("failed import returned new jobs")
			}
		}()
	}
	for i := 0; i < 4; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			for j := 0; j < 5; j++ {
				for _, scope := range []string{"mine", "shared"} {
					cookie := owner
					if scope == "shared" {
						cookie = member
					}
					rec := httptest.NewRecorder()
					handler.ServeHTTP(rec, reqAs("GET", "/api/catalog?scope="+scope+"&sort=title&perPage=20", "", cookie))
					var page catalogPage
					if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &page) != nil {
						errs <- fmt.Errorf("catalog request failed: %d", rec.Code)
						return
					}
					if scope == "mine" {
						if (page.Total != 1001 && page.Total != 1021) || len(page.Items) != 20 {
							errs <- fmt.Errorf("partial import visible in catalog: %d", page.Total)
							return
						}
					} else if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].OwnerID != "" || page.Items[0].SharedWith != nil {
						errs <- fmt.Errorf("private archive leaked through concurrent catalog")
						return
					}
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, reqAs("GET", zipPath, "", member))
			zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
			if rec.Code != http.StatusOK || err != nil {
				errs <- fmt.Errorf("concurrent ZIP failed: %d %v", rec.Code, err)
				return
			}
			for _, item := range zr.File {
				if item.Name != "media/video.bin" {
					continue
				}
				f, err := item.Open()
				if err != nil {
					errs <- err
					return
				}
				hash := sha256.New()
				size, err := io.Copy(hash, f)
				closeErr := f.Close()
				want := sha256.Sum256(payload)
				if err != nil || closeErr != nil || size != int64(len(payload)) || !bytes.Equal(hash.Sum(nil), want[:]) {
					errs <- fmt.Errorf("concurrent ZIP payload changed")
				}
				return
			}
			errs <- fmt.Errorf("concurrent ZIP missing media")
		}()
	}
	close(start)
	workers.Wait()
	close(errs)
	close(results)
	for err := range errs {
		t.Error(err)
	}
	successes := 0
	for result := range results {
		if result {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("competing import commits succeeded %d times", successes)
	}
	jobs, err := sqliteShadowReadJobs(filepath.Join(app.store.root, "jobs.json"))
	if err != nil || len(jobs) != 1021 {
		t.Fatalf("durable inventory: %d %v", len(jobs), err)
	}
	imports, err := sqliteShadowReadImports(filepath.Join(app.store.root, "imports.json"))
	if err != nil {
		t.Fatal(err)
	}
	if item := imports[current.ID]; item.Scanned != 22 || item.Queued != 20 || item.Skipped != 2 || item.NextOffset != "next" {
		t.Fatal("durable import checkpoint differs")
	}
}

// One iteration is an eight-request wave even with CI's -benchtime=1x.
// Measure the entire concurrent wave, not a single-request latency.
func BenchmarkCatalogConcurrentWave(b *testing.B) {
	s := jsonCatalogFixture(100000)
	for _, page := range []int{1, 1000} {
		b.Run(fmt.Sprintf("page-%d", page), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var group sync.WaitGroup
				for j := 0; j < 8; j++ {
					group.Add(1)
					go func() {
						defer group.Done()
						filter := catalogFilter{viewer: "viewer", scope: "mine"}
						result, ok := s.catalogJSONPage(filter, newCatalogSelection(page, 20, "title", "asc"))
						if !ok || len(result.Items) != 20 || result.Total < 20000 {
							b.Error("invalid concurrent catalog result")
						}
					}()
				}
				group.Wait()
			}
			b.ReportMetric(8, "requests/op")
		})
	}
}

type scaleZIPCountingWriter struct {
	bytes int64
}

func (w *scaleZIPCountingWriter) Write(p []byte) (int, error) {
	w.bytes += int64(len(p))
	return len(p), nil
}

// Exercise actual file reads and ZIP STORE + hashing on a sparse 2 GiB
// fixture. The sink never holds the ZIP in RAM or writes it to disk.
func BenchmarkPortableZIPMultiGiB(b *testing.B) {
	const size int64 = 2 << 30
	root := b.TempDir()
	f, err := os.Create(filepath.Join(root, "large.bin"))
	if err != nil {
		b.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(size)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		src, err := openArchiveRegular(root, "large.bin")
		if err != nil {
			b.Fatal(err)
		}
		sink := &scaleZIPCountingWriter{}
		zw := zip.NewWriter(sink)
		entry, err := zw.CreateHeader(&zip.FileHeader{Name: "media/large.bin", Method: zip.Store})
		if err != nil {
			src.Close()
			b.Fatal(err)
		}
		digest := sha256.New()
		buffer := acquireGuardedCopyBuffer()
		copied, err := copyPortableZIPEntry(context.Background(), entry, io.TeeReader(src, digest), buffer[:archiveTransferChunk])
		releaseGuardedCopyBuffer(buffer)
		closeErr := src.Close()
		if err != nil || closeErr != nil || copied != size {
			b.Fatalf("large media copy: %d %v %v", copied, err, closeErr)
		}
		if err := zw.Close(); err != nil || sink.bytes <= size {
			b.Fatalf("large ZIP finalization: %d %v", sink.bytes, err)
		}
		if len(digest.Sum(nil)) != sha256.Size {
			b.Fatal("missing SHA-256")
		}
	}
}
