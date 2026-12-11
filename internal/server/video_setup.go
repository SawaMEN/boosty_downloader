package server

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
)

func (a *App) videoSetup(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Admin {
		fail(w, 403, "только администратор")
		return
	}
	root := a.store.root
	available := !runningInContainer() && updateBridgeReady(root)
	if r.Method == http.MethodGet {
		status, err := readUpdateStatus(filepath.Join(root, "video-setup-status.json"))
		if err != nil {
			fail(w, 500, "не удалось прочитать состояние настройки")
			return
		}
		if status.State == "not_checked" {
			status.Detail = ""
		}
		reply(w, 200, map[string]any{"available": available, "status": status, "pendingRunId": pendingUpdateRun(root)})
		return
	}
	if !available {
		fail(w, 503, "автонастройка доступна только в Native с подключённой системной службой")
		return
	}
	id, err := queueHostUpdate(root, "video-setup", nil)
	if errors.Is(err, os.ErrExist) {
		fail(w, 409, "другая системная операция уже выполняется")
		return
	}
	if err != nil {
		fail(w, 500, "не удалось передать запрос системной службе")
		return
	}
	reply(w, 202, map[string]string{"runId": id})
}
