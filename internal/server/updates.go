package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The host updater verifies and applies releases. The web panel can only
// queue predefined operations.
type AutoUpdatePolicy struct {
	Channel        string `json:"channel"`
	ChannelVersion int    `json:"channelVersion,omitempty"`
	CheckSeconds   int    `json:"checkSeconds"`
	CheckHours     int    `json:"checkHours"` // Compatibility with older host updaters and API clients.
	AutoApply      bool   `json:"autoApply"`
}

func defaultAutoUpdatePolicy() AutoUpdatePolicy {
	return AutoUpdatePolicy{Channel: "dev", CheckSeconds: 86400, CheckHours: 24}
}

func validateAutoUpdatePolicy(p AutoUpdatePolicy) error {
	if p.Channel != "stable" && p.Channel != "dev" {
		return errors.New("канал обновлений: stable или dev")
	}
	if p.ChannelVersion != 0 && p.ChannelVersion != 1 {
		return errors.New("неподдерживаемая версия настройки канала")
	}
	if p.CheckSeconds == 0 && p.CheckHours >= 1 && p.CheckHours <= 168 {
		return nil
	}
	if p.CheckSeconds < 30 || p.CheckSeconds > 86400 || p.CheckSeconds%30 != 0 {
		return errors.New("интервал проверки обновлений: от 30 секунд до суток с шагом 30 секунд")
	}
	return nil
}

func (p AutoUpdatePolicy) withCheckSeconds() AutoUpdatePolicy {
	if p.CheckSeconds == 0 {
		p.CheckSeconds = 86400
		if p.CheckHours >= 1 && p.CheckHours <= 24 {
			p.CheckSeconds = p.CheckHours * 3600
		}
	}
	p.CheckHours = (p.CheckSeconds + 3599) / 3600
	return p
}

// Legacy stable was ignored by the host. Preserve its previous effective
// dev channel until the administrator explicitly saves the new selector.
func (p AutoUpdatePolicy) effectiveChannel() AutoUpdatePolicy {
	if p.ChannelVersion != 1 || p.Channel != "stable" {
		p.Channel = "dev"
	}
	return p
}

type updateStatus struct {
	CheckedAt         string `json:"checkedAt"`
	State             string `json:"state"`
	Detail            string `json:"detail"`
	Channel           string `json:"channel"`
	Latest            string `json:"latest"`
	Installed         string `json:"installed"`
	AutoApply         bool   `json:"autoApply"`
	AutoApplyHeld     bool   `json:"autoApplyHeld,omitempty"`
	RunID             string `json:"runId,omitempty"`
	RollbackAvailable bool   `json:"rollbackAvailable"`
}

const maxUpdateStatusBytes = 16 << 10

func readUpdateStatus(path string) (updateStatus, error) {
	var result updateStatus
	file, err := openArchiveRegular(filepath.Dir(path), filepath.Base(path))
	if os.IsNotExist(err) {
		return updateStatus{State: "not_checked", Detail: "Служба проверки обновлений ещё не запускалась"}, nil
	}
	if err != nil {
		return result, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, maxUpdateStatusBytes+1))
	if err != nil {
		return result, err
	}
	if len(b) > maxUpdateStatusBytes {
		return result, errors.New("неверный размер журнала обновлений")
	}
	if err := json.Unmarshal(b, &result); err != nil {
		return updateStatus{}, errors.New("повреждён журнал обновлений")
	}
	if len(result.Detail) > 1024 || len(result.Latest) > 128 || len(result.Installed) > 128 || len(result.RunID) > 32 {
		return updateStatus{}, errors.New("журнал обновлений содержит слишком длинные поля")
	}
	return result, nil
}

func (a *App) adminUpdates(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Admin {
		fail(w, 403, "только администратор")
		return
	}
	status, err := readUpdateStatus(filepath.Join(a.store.root, "update-status.json"))
	if err != nil {
		fail(w, 500, "не удалось прочитать журнал обновлений")
		return
	}
	root := a.store.root
	reply(w, 200, map[string]any{
		"status":       status,
		"policy":       a.accounts.policy().Updates,
		"webActions":   updateBridgeReady(root),
		"pendingRunId": pendingUpdateRun(root),
	})
}

const updateRequestFile = "update-request.txt"
const updateBridgeFile = "update-web-ready"

func updateBridgeReady(root string) bool {
	info, err := os.Lstat(filepath.Join(root, updateBridgeFile))
	return err == nil && info.Mode().IsRegular()
}

func pendingUpdateRun(root string) string {
	f, err := openArchiveRegular(root, updateRequestFile)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65))
	fields := strings.Fields(string(data))
	if err != nil || len(data) > 64 || len(fields) != 2 || len(fields[1]) != 32 {
		return ""
	}
	if _, err := hex.DecodeString(fields[1]); err != nil {
		return ""
	}
	return fields[1]
}

// Publish a complete request in one operation without replacing a queued or
// running operation. The host removes the request after writing its outcome.
func queueHostUpdate(root, action string) (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	runID := hex.EncodeToString(random[:])
	f, err := os.CreateTemp(root, ".update-request-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	_, writeErr := io.WriteString(f, action+" "+runID+"\n")
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return "", err
	}
	if err := os.Link(f.Name(), filepath.Join(root, updateRequestFile)); err != nil {
		return "", err
	}
	return runID, nil
}

func (a *App) adminRunUpdate(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Admin {
		fail(w, 403, "только администратор")
		return
	}
	action := r.PathValue("action")
	switch action {
	case "check", "apply", "rollback":
	default:
		fail(w, 400, "неизвестное действие обновления")
		return
	}
	root := a.store.root
	if !updateBridgeReady(root) {
		fail(w, 503, "служба обновлений ещё не подключена к панели")
		return
	}
	runID, err := queueHostUpdate(root, action)
	if errors.Is(err, os.ErrExist) {
		fail(w, 409, "другое действие уже выполняется")
		return
	}
	if err != nil {
		fail(w, 500, "не удалось передать запрос службе обновлений")
		return
	}
	reply(w, 202, map[string]string{"runId": runID})
}
