package server

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

type downloadRun struct {
	cancel        context.CancelFunc
	owner         string
	started       time.Time
	bytes         atomic.Int64
	accounted     int64 // protected by App.downloadMu
	phase         atomic.Value
	fileMu        sync.Mutex
	file          currentDownload
	files         atomic.Pointer[archiveFileProgress]
	limiter       *mediaRateLimiter
	rate          func() int
	pause         atomic.Bool
	pauseErr      error // worker-only, read after archive returns
	stopRequested bool  // protected by App.downloadMu
}

type downloadRunKey struct{}

type currentDownload struct {
	Sequence uint64 `json:"sequence"`
	Received int64  `json:"received"`
	Total    int64  `json:"total"`
}

func resetCurrentDownload(ctx context.Context) {
	if run, ok := ctx.Value(downloadRunKey{}).(*downloadRun); ok {
		run.fileMu.Lock()
		run.file = currentDownload{Sequence: run.file.Sequence + 1}
		run.fileMu.Unlock()
	}
}

// A direct response's length is trustworthy only after the downloader has
// validated Content-Range, Content-Length and the resume validator.
func beginDirectDownload(ctx context.Context, received, total int64) *downloadRun {
	run, _ := ctx.Value(downloadRunKey{}).(*downloadRun)
	if run != nil {
		run.fileMu.Lock()
		run.file = currentDownload{Sequence: run.file.Sequence + 1, Received: received, Total: max(0, total)}
		run.fileMu.Unlock()
	}
	return run
}

type currentDownloadWriter struct {
	out io.Writer
	run *downloadRun
}

func (w currentDownloadWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	if w.run != nil {
		w.run.fileMu.Lock()
		w.run.file.Received += int64(n)
		w.run.fileMu.Unlock()
	}
	return n, err
}

func setDownloadPhase(ctx context.Context, phase string) {
	if run, ok := ctx.Value(downloadRunKey{}).(*downloadRun); ok {
		run.phase.Store(phase)
	}
}

type countedDownloadBody struct {
	io.ReadCloser
	counter *atomic.Int64
	ctx     context.Context
	limiter *mediaRateLimiter
	rate    func() int
}

func (b countedDownloadBody) Read(p []byte) (int, error) {
	if b.limiter != nil && len(p) > mediaRateChunk {
		p = p[:mediaRateChunk]
	}
	n, err := b.ReadCloser.Read(p)
	b.counter.Add(int64(n))
	if n > 0 && b.limiter != nil && b.rate != nil {
		if waitErr := b.limiter.wait(b.ctx, n, b.rate); waitErr != nil {
			return 0, waitErr
		}
	}
	return n, err
}

func trackDownloadBytes(ctx context.Context, fetch mediaFetcher) mediaFetcher {
	run, ok := ctx.Value(downloadRunKey{}).(*downloadRun)
	if !ok {
		return fetch
	}
	return func(ctx context.Context, raw, byteRange, etag string) (*http.Response, error) {
		res, err := fetch(ctx, raw, byteRange, etag)
		if err == nil && res != nil && res.Body != nil {
			res.Body = countedDownloadBody{ReadCloser: res.Body, counter: &run.bytes, ctx: ctx, limiter: run.limiter, rate: run.rate}
		}
		return res, err
	}
}

func (a *App) downloadProgress(w http.ResponseWriter, r *http.Request) {
	owner := principal(r).ID
	type progress struct {
		Started time.Time            `json:"started"`
		Bytes   int64                `json:"bytes"`
		Phase   string               `json:"phase"`
		File    currentDownload      `json:"file"`
		Files   *archiveFileProgress `json:"files,omitempty"`
	}
	result := make(map[string]progress)
	a.downloadMu.Lock()
	for id, run := range a.downloadCancel {
		if run.owner != owner {
			continue
		}
		phase, _ := run.phase.Load().(string)
		run.fileMu.Lock()
		file := run.file
		run.fileMu.Unlock()
		result[id] = progress{Started: run.started, Bytes: run.bytes.Load(), Phase: phase, File: file, Files: run.files.Load()}
	}
	a.downloadMu.Unlock()
	reply(w, 200, result)
}

// Stopping is scoped to the current owner. Reuse the retryable failed state
// rather than introducing a new persisted SQL/JSON state. A running archive
// owns its staging transaction and only that worker can finalize it.
func (a *App) stopDownloads(w http.ResponseWriter, r *http.Request) {
	owner, id := principal(r).ID, r.PathValue("id")
	a.downloadMu.Lock()
	defer a.downloadMu.Unlock()
	a.store.mu.Lock()
	defer a.store.mu.Unlock()
	if err := a.store.sqlitePrimaryGuardMutationLocked(); err != nil {
		fail(w, 409, "хранилище недоступно")
		return
	}
	var queued []Job
	var running []string
	for _, j := range a.store.jobs {
		if j.OwnerID != owner || j.DeletedAt != nil || (id != "" && j.ID != id) {
			continue
		}
		if j.State == "queued" || isPausedDownload(*j) {
			next := cloneStorageJob(*j)
			next.State = "failed"
			next.Error = "загрузка остановлена пользователем"
			next.UpdatedAt = time.Now().UTC()
			queued = append(queued, next)
		} else if j.State == "running" && a.downloadCancel[j.ID] != nil {
			running = append(running, j.ID)
		}
	}
	var imports []AuthorImport
	if id == "" {
		for _, v := range a.store.imports {
			if v.OwnerID == owner && (v.State == "queued" || v.State == "running") {
				next := cloneStorageImport(*v)
				next.State = "canceled"
				next.UpdatedAt = time.Now().UTC()
				imports = append(imports, next)
			}
		}
	}
	if len(queued) != 0 || len(imports) != 0 {
		if err := a.store.replaceStorageBatchLocked(queued, imports); err != nil {
			fail(w, 500, "не удалось сохранить остановку очереди")
			return
		}
	}
	for _, job := range queued {
		if err := discardJobDownloadCheckpoint(a.store.root, job); err != nil {
			logCheckpointError(err)
		}
	}
	for _, jobID := range running {
		a.downloadCancel[jobID].stopRequested = true
		a.downloadCancel[jobID].pause.Store(false)
		a.downloadCancel[jobID].cancel()
	}
	reply(w, 200, map[string]int{"stopped": len(queued), "stopping": len(running), "importsStopped": len(imports)})
}
