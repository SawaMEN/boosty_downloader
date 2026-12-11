package server

import (
	"context"
	"errors"
	"net/http"
	"time"
)

func (a *Accounts) ownerQuota(owner string) (int, *int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if q, ok := a.data.UserQuotaGiB[owner]; ok {
		return q, &q
	}
	if a.data.MaxUserGiB != nil {
		return *a.data.MaxUserGiB, nil
	}
	return 0, nil
}

func (a *Accounts) setOwnerQuota(owner string, limit *int) error {
	if limit != nil && (*limit < 0 || *limit > 16384) {
		return errors.New("квота: от 0 до 16384 ГиБ")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.data.Accounts[owner]; !ok {
		return errors.New("пользователь не найден")
	}
	before := a.data.UserQuotaGiB
	next := make(map[string]int, len(before)+1)
	for id, q := range before {
		next[id] = q
	}
	if limit == nil {
		delete(next, owner)
	} else {
		next[owner] = *limit
	}
	a.data.UserQuotaGiB = next
	if err := a.saveLocked(); err != nil {
		a.data.UserQuotaGiB = before
		return err
	}
	return nil
}

func (a *App) adminUserQuota(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Admin {
		fail(w, 403, "только администратор")
		return
	}
	var input struct {
		LimitGiB *int `json:"limitGiB"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	if err := a.accounts.setOwnerQuota(r.PathValue("id"), input.LimitGiB); err != nil {
		fail(w, 400, err.Error())
		return
	}
	reply(w, 200, map[string]bool{"ok": true})
}

func (a *App) accountStorage(w http.ResponseWriter, r *http.Request) {
	owner := principal(r).ID
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	used, err := ownerStorageTreeBytes(ctx, a.store.root, "library", owner)
	if err != nil {
		fail(w, 503, "не удалось подсчитать объём библиотеки")
		return
	}
	limit, _ := a.accounts.ownerQuota(owner)
	reply(w, 200, map[string]any{"bytes": used, "limitGiB": limit})
}
