package server

import (
	"context"
	"net/http"
	"time"
)

type downloadRun struct {
	cancel context.CancelFunc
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
	if len(queued) != 0 {
		if err := a.store.replaceStorageBatchLocked(queued, nil); err != nil {
			fail(w, 500, "не удалось сохранить остановку очереди")
			return
		}
	}
	for _, jobID := range running {
		a.downloadCancel[jobID].cancel()
	}
	reply(w, 200, map[string]int{"stopped": len(queued), "stopping": len(running)})
}
