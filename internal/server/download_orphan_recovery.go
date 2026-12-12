package server

import (
	"fmt"
	"os"
	"time"
)

// A failed completion write can leave a running row after its worker exits.
// Registration and claiming are serialized under downloadMu. Never reset a
// live worker, never resurrect trash, and never retry indefinitely on errors.
func (a *App) recoverOrphanedDownloads(now time.Time) {
	a.downloadMu.Lock()
	defer a.downloadMu.Unlock()
	s := a.store
	s.mu.Lock()
	defer s.mu.Unlock()
	var repairs []Job
	for _, j := range s.jobs {
		if j == nil || j.DeletedAt != nil || j.State != "running" || a.downloadCancel[j.ID] != nil ||
			now.Sub(j.UpdatedAt) < 15*time.Second {
			continue
		}
		next := cloneStorageJob(*j)
		next.State = "failed"
		next.Error = "загрузка прервана: активный обработчик отсутствует; повторите загрузку"
		next.UpdatedAt = now
		repairs = append(repairs, next)
	}
	if len(repairs) == 0 {
		return
	}
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return
	}
	if err := s.replaceStorageBatchLocked(repairs, nil); err != nil {
		fmt.Fprintf(os.Stderr, "cannot persist orphaned download recovery: %v\n", err)
	}
}
