package server

import (
	"context"
	"time"
)

const (
	archiveProgressBatchFiles = 16
	archiveProgressBatchDelay = 2 * time.Second
)

type archiveFileProgress struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Only the worker publishes these immutable values. Readers can get the
// current counters without locking Storage or mutating durable metadata.
func setArchiveFileProgress(ctx context.Context, job Job) {
	if run, ok := ctx.Value(downloadRunKey{}).(*downloadRun); ok {
		run.files.Store(&archiveFileProgress{Done: job.DoneFiles, Total: job.TotalFiles})
	}
}

// Intermediate counters are advisory. Persist at a file boundary after
// at most 16 new completions or 2 elapsed seconds. The initial inventory,
// pause/stop/error finalization and archive commit remain synchronous.
// A killed worker already restarts its unpublished archive with counters
// reset, so no additional archive bytes or committed state can be lost.
type archiveProgressBatch struct {
	lastWrite time.Time
	lastDone  int
}

func (b *archiveProgressBatch) record(ctx context.Context, job Job, now time.Time, save func(Job) error) error {
	setArchiveFileProgress(ctx, job)
	if err := ctx.Err(); err != nil {
		return err
	}
	if job.DoneFiles-b.lastDone < archiveProgressBatchFiles && now.Sub(b.lastWrite) < archiveProgressBatchDelay {
		return nil
	}
	if err := save(job); err != nil {
		return err
	}
	b.lastDone, b.lastWrite = job.DoneFiles, now
	return nil
}
