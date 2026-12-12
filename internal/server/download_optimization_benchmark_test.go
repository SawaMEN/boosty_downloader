package server

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"
)

const optimizationBenchKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

func optimizationBenchJobs(count int) []Job {
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	jobs := make([]Job, count)
	for i := range jobs {
		owner := "alice"
		if i%4 == 0 {
			owner = "bob"
		}
		id := fmt.Sprintf("job-%06d", i)
		jobs[i] = Job{
			ID: id, OwnerID: owner, Author: "creator", PostID: id,
			Title: "Example archived post " + id, State: "done",
			CreatedAt: now.Add(time.Duration(i) * time.Second),
			UpdatedAt: now, DoneFiles: 8, TotalFiles: 8,
			SharedWith: []string{"member"}, IncludeFiles: true,
		}
	}
	return jobs
}

// Reproduce the uncached owner projection used immediately before the
// bounded cache was introduced, including the complete detached inventory.
func uncachedBenchJobSnapshot(s *Storage, owner string) (encodedJobSnapshot, error) {
	all := s.all()
	selected := make([]Job, 0)
	for _, job := range all {
		if job.OwnerID == owner {
			selected = append(selected, job)
		}
	}
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].CreatedAt.Equal(selected[j].CreatedAt) {
			return selected[i].ID < selected[j].ID
		}
		return selected[i].CreatedAt.After(selected[j].CreatedAt)
	})
	return encodeJobSnapshot(owner, selected)
}

// Measure repeated idle reads. Compare exact bodies and ETags first;
// report allocation cost and elapsed time, not process RSS or CPU usage.
// The large fixture also covers the uncached size-limit fallback.
func BenchmarkJobSnapshotComparison(b *testing.B) {
	for _, count := range []int{64, 512, 2048} {
		s := &Storage{jobs: make(map[string]*Job)}
		for _, job := range optimizationBenchJobs(count) {
			copy := cloneStorageJob(job)
			s.jobs[job.ID] = &copy
		}
		baseline, err := uncachedBenchJobSnapshot(s, "alice")
		if err != nil {
			b.Fatal(err)
		}
		candidate, ok, err := s.ownerJobSnapshot("alice")
		if err != nil || !ok || baseline.tag != candidate.tag || !bytes.Equal(baseline.body, candidate.body) {
			b.Fatal("snapshot paths differ")
		}
		for _, mode := range []string{"uncached", "verified-cache"} {
			b.Run(fmt.Sprintf("%d/%s", count, mode), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					var snapshot encodedJobSnapshot
					var err error
					if mode == "uncached" {
						snapshot, err = uncachedBenchJobSnapshot(s, "alice")
					} else {
						var ok bool
						snapshot, ok, err = s.ownerJobSnapshot("alice")
						if !ok {
							b.Fatal("unexpected fallback")
						}
					}
					if err != nil || snapshot.tag != baseline.tag {
						b.Fatal("incorrect snapshot")
					}
				}
				b.ReportMetric(float64(len(baseline.body)), "json-B/op")
			})
		}
	}
}

func TestConditionalSnapshotResponseBodyBytes(t *testing.T) {
	snapshot, err := encodeJobSnapshot("alice", optimizationBenchJobs(64))
	if err != nil {
		t.Fatal(err)
	}
	for _, conditional := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodGet, "/api/jobs", nil)
		if conditional {
			request.Header.Set("If-None-Match", snapshot.tag)
		}
		w := httptest.NewRecorder()
		writeJobSnapshot(w, request, snapshot)
		if conditional {
			if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
				t.Fatal("conditional response sent JSON")
			}
		} else if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), snapshot.body) {
			t.Fatal("full response did not contain the expected JSON")
		}
		t.Logf("conditional=%t status=%d body-bytes=%d", conditional, w.Code, w.Body.Len())
	}
}

// Both modes use real durable JSON writes on the same initial inventory.
// The final job is committed in both modes. Count full metadata persistence
// attempts via the epoch, not estimated system calls or SSD wear.
func BenchmarkArchiveProgressPersistence(b *testing.B) {
	for _, count := range []int{100, 1000} {
		for _, mode := range []string{"per-file", "batched"} {
			b.Run(fmt.Sprintf("%d/%s", count, mode), func(b *testing.B) {
				s, err := newStorage(b.TempDir(), optimizationBenchKey)
				if err != nil {
					b.Fatal(err)
				}
				now := time.Now().UTC()
				job := Job{ID: "active", OwnerID: "alice", Author: "creator", PostID: "active", State: "running", CreatedAt: now, TotalFiles: 64}
				s.mu.Lock()
				err = s.replaceStorageBatchLocked(append(optimizationBenchJobs(count), job), nil)
				s.mu.Unlock()
				if err != nil {
					b.Fatal(err)
				}
				ctx := context.WithValue(context.Background(), downloadRunKey{}, &downloadRun{})
				var writes uint64
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					job.State, job.DoneFiles = "running", 0
					if err := s.upsert(job); err != nil {
						b.Fatal(err)
					}
					epoch := s.metadataMutationEpoch
					batch := archiveProgressBatch{lastWrite: now}
					b.StartTimer()
					for n := 1; n <= 64; n++ {
						job.DoneFiles = n
						if mode == "per-file" {
							setArchiveFileProgress(ctx, job)
							err = s.upsert(job)
						} else {
							// Same synthetic completion times isolate the batching
							// policy from CDN latency and runner scheduling.
							err = batch.record(ctx, job, now, s.upsert)
						}
						if err != nil {
							b.Fatal(err)
						}
					}
					job.State = "done"
					if err := s.upsert(job); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					writes += s.metadataMutationEpoch - epoch
					final, ok := s.get(job.ID)
					if !ok || final.State != "done" || final.DoneFiles != 64 {
						b.Fatal("durable final state differs")
					}
					b.StartTimer()
				}
				b.ReportMetric(float64(writes)/float64(b.N), "writes/op")
			})
		}
	}
}
