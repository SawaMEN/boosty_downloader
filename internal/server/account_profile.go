package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"
)

var (
	errProfileSession  = errors.New("сеанс завершён; войдите снова")
	errProfileConflict = errors.New("логин уже занят")
	errProfileChanged  = errors.New("учётная запись изменилась; повторите операцию")
	errProfileSave     = errors.New("не удалось сохранить профиль")
)

// Change the credentials and rotate sessions in a single persisted account
// generation. Expensive password work uses the existing admission and login
// rate limits; do not hold the account mutex during hashing.
func (a *Accounts) changeProfile(expected Account, oldToken, peer, username, currentPassword, newPassword string) (Account, string, error) {
	if !usernamePattern.MatchString(username) {
		return Account{}, "", errors.New("логин: 3–32 латинских символа, цифры, точка, дефис или подчёркивание")
	}
	if newPassword != "" && (len(newPassword) < 12 || len(newPassword) > 1024) {
		return Account{}, "", errors.New("новый пароль должен содержать от 12 до 1024 байт")
	}
	if username == expected.Username && newPassword == "" {
		return Account{}, "", errors.New("нет изменений")
	}
	verified, err := a.authenticate(expected.Username, currentPassword, peer)
	if err != nil {
		return Account{}, "", err
	}
	if verified != expected {
		return Account{}, "", errProfileChanged
	}
	updated := expected
	updated.Username = username
	if newPassword != "" {
		if !tryPasswordWork() {
			return Account{}, "", errPasswordBusy
		}
		updated.Password, err = hashPassword(newPassword)
		releasePasswordWork()
		if err != nil {
			return Account{}, "", errProfileSave
		}
	}
	token, err := randomHex(32)
	if err != nil {
		return Account{}, "", errProfileSave
	}
	oldDigest := sha256.Sum256([]byte(oldToken))
	newDigest := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UTC()
	current, exists := a.data.Accounts[expected.ID]
	if !exists || current != expected {
		return Account{}, "", errProfileChanged
	}
	session, exists := a.data.Sessions[hex.EncodeToString(oldDigest[:])]
	if !exists || session.UserID != expected.ID || !session.Expires.After(now) {
		return Account{}, "", errProfileSession
	}
	for id, u := range a.data.Accounts {
		if id != expected.ID && strings.EqualFold(u.Username, username) {
			return Account{}, "", errProfileConflict
		}
	}

	before := a.data.Sessions
	next := make(map[string]LoginSession, len(before)+1)
	for key, sess := range before {
		if sess.UserID != expected.ID {
			next[key] = sess
		}
	}
	next[hex.EncodeToString(newDigest[:])] = LoginSession{UserID: expected.ID, Expires: now.Add(sessionTTL)}
	a.data.Accounts[expected.ID] = updated
	a.data.Sessions = next
	if err := a.saveLocked(); err != nil {
		a.data.Accounts[expected.ID] = current
		a.data.Sessions = before
		return Account{}, "", errProfileSave
	}
	return updated, token, nil
}

func (a *App) updateProfile(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Username        string `json:"username"`
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if decodeRequest(w, r, &v) != nil {
		return
	}
	u, token, err := a.accounts.changeProfile(principal(r), sessionToken(r), r.RemoteAddr, strings.TrimSpace(v.Username), v.CurrentPassword, v.NewPassword)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, errProfileSession):
			status = http.StatusUnauthorized
		case errors.Is(err, errProfileConflict), errors.Is(err, errProfileChanged):
			status = http.StatusConflict
		case errors.Is(err, errPasswordBusy):
			status = http.StatusTooManyRequests
		case errors.Is(err, errProfileSave):
			status = http.StatusInternalServerError
		}
		fail(w, status, err.Error())
		return
	}
	setSessionCookie(w, token, int(sessionTTL.Seconds()), !a.cfg.AllowHTTP || r.TLS != nil)
	reply(w, http.StatusOK, map[string]any{"id": u.ID, "username": u.Username, "admin": u.Admin})
}
