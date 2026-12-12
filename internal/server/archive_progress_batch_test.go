package server

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestArchiveProgressBatchReducesDurableWrites(t *testing.T) {
	s, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	job := Job{ID: "one", OwnerID: "alice", State: "running", TotalFiles: 65}
	if err := s.upsert(job); err != nil {
		t.Fatal(err)
	}
	initial := s.metadataMutationEpoch
	run := &downloadRun{}
	ctx := context.WithValue(context.Background(), downloadRunKey{}, run)
	batch := archiveProgressBatch{lastWrite: now}
	for i := 1; i <= 63; i++ {
		job.DoneFiles = i
		if err := batch.record(ctx, job, now, s.upsert); err != nil {
			t.Fatal(err)
		}
		if live := run.files.Load(); live == nil || live.Done != i || live.Total != 65 {
			t.Fatalf("incorrect live counters: %+v", live)
		}
	}
	if writes := s.metadataMutationEpoch - initial; writes != 3 {
		t.Fatalf("expected 3 intermediate writes for 63 files, got %d", writes)
	}
	if current, _ := s.get(job.ID); current.DoneFiles != 48 {
		t.Fatal("unexpected persisted counters")
	}
	job.DoneFiles = 64
	if err := batch.record(ctx, job, now, s.upsert); err != nil {
		t.Fatal(err)
	}
	job.DoneFiles = 65
	if err := batch.record(ctx, job, now.Add(3*time.Second), s.upsert); err != nil {
		t.Fatal(err)
	}
	if current, _ := s.get(job.ID); current.DoneFiles != 65 {
		t.Fatal("elapsed-time threshold did not flush")
	}
	job.State, job.Error = "failed", queuedPauseReason
	if err := s.upsert(job); err != nil {
		t.Fatal(err)
	}
	if current, _ := s.get(job.ID); !isPausedDownload(current) || current.DoneFiles != 65 {
		t.Fatal("finalization lost durable pause state")
	}
}

func TestArchiveProgressBatchFailureDoesNotAdvance(t *testing.T) {
	now := time.Now()
	batch := archiveProgressBatch{lastWrite: now}
	job := Job{DoneFiles: 16, TotalFiles: 20}
	failWrite := errors.New("disk write failed")
	if err := batch.record(context.Background(), job, now, func(Job) error { return failWrite }); !errors.Is(err, failWrite) {
		t.Fatal("persistence failure suppressed")
	}
	if batch.lastDone != 0 || !batch.lastWrite.Equal(now) {
		t.Fatal("failed write advanced checkpoint")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := batch.record(ctx, job, now, func(Job) error {
		t.Fatal("canceled worker attempted progress write")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation suppressed")
	}
}
