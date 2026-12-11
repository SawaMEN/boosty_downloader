package server

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

type downloadRun struct {
	cancel  context.CancelFunc
	owner   string
	started time.Time
	bytes   atomic.Int64
	phase   atomic.Value
}

type downloadRunKey struct{}

func setDownloadPhase(ctx context.Context, phase string) {
	if run, ok := ctx.Value(downloadRunKey{}).(*downloadRun); ok {
		run.phase.Store(phase)
	}
}

type countedDownloadBody struct {
	io.ReadCloser
	counter *atomic.Int64
}

func (b countedDownloadBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.counter.Add(int64(n))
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
			res.Body = countedDownloadBody{ReadCloser: res.Body, counter: &run.bytes}
		}
		return res, err
	}
}

func (a *App) downloadProgress(w http.ResponseWriter, r *http.Request) {
	owner := principal(r).ID
	type progress struct {
		Started time.Time `json:"started"`
		Bytes   int64     `json:"bytes"`
		Phase   string    `json:"phase"`
	}
	result := make(map[string]progress)
	a.downloadMu.Lock()
	for id, run := range a.downloadCancel {
		if run.owner != owner {
			continue
		}
		phase, _ := run.phase.Load().(string)
		result[id] = progress{Started: run.started, Bytes: run.bytes.Load(), Phase: phase}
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
		if j.State == "queued" {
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
	for _, jobID := range running {
		a.downloadCancel[jobID].cancel()
	}
	reply(w, 200, map[string]int{"stopped": len(queued), "stopping": len(running), "importsStopped": len(imports)})
}
