package server

import (
	"errors"
	"net/http"
	"strings"
	"time"
)

const queuedPauseReason = "ожидающее задание приостановлено пользователем"
const pauseWarningSeparator = "; не весь прогресс сохранён: "

func isPausedDownload(j Job) bool {
	return j.State == "failed" && (j.Error == queuedPauseReason || strings.HasPrefix(j.Error, queuedPauseReason+pauseWarningSeparator))
}

func validJobPriority(p int) bool { return p >= -1 && p <= 1 }

func queuedBefore(a, b *Job) bool {
	if a.Priority != b.Priority {
		return a.Priority > b.Priority
	}
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.Before(b.UpdatedAt)
	}
	return a.ID < b.ID
}

// Only the owner's waiting/paused jobs can be changed. Preserve the existing
// storage state vocabulary and all archive options and shares.
func (s *Storage) changeQueuedDownload(owner, id string, pause bool, priority int) error {
	if !validJobPriority(priority) {
		return errors.New("приоритет: -1, 0 или 1")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	j, ok := s.jobs[id]
	if !ok || j.OwnerID != owner || j.DeletedAt != nil {
		return errors.New("задание не найдено")
	}
	if j.State != "queued" && (pause || !isPausedDownload(*j)) {
		return errors.New("изменить можно только ожидающее задание")
	}
	next := cloneStorageJob(*j)
	if pause {
		next.State = "failed"
		next.Error = queuedPauseReason
		next.UpdatedAt = time.Now().UTC()
	} else {
		next.Priority = priority
	}
	return s.replaceStorageJobLocked(next)
}

func (a *App) pauseQueuedDownload(w http.ResponseWriter, r *http.Request) {
	owner, id := principal(r).ID, r.PathValue("id")
	a.downloadMu.Lock()
	defer a.downloadMu.Unlock()
	if job, ok := a.store.get(id); ok && job.OwnerID == owner && job.DeletedAt == nil && job.State == "running" {
		if run := a.downloadCancel[id]; run != nil && run.owner == owner {
			if run.stopRequested {
				fail(w, 409, "загрузка уже останавливается")
				return
			}
			run.pause.Store(true)
			run.cancel()
			reply(w, 200, map[string]bool{"ok": true, "pausing": true})
			return
		}
	}
	if err := a.store.changeQueuedDownload(owner, id, true, 0); err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

func (a *App) setDownloadPriority(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Priority *int `json:"priority"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	if input.Priority == nil || !validJobPriority(*input.Priority) {
		fail(w, 400, "приоритет: -1, 0 или 1")
		return
	}
	if err := a.store.changeQueuedDownload(principal(r).ID, r.PathValue("id"), false, *input.Priority); err != nil {
		fail(w, 409, err.Error())
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}
