package server

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxArchiveTags = 12

func validArchiveLabel(value string) bool {
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 48 || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ',' {
			return false
		}
	}
	return true
}

func normalizeArchiveLabels(category string, tags []string) (string, []string, error) {
	category = strings.TrimSpace(category)
	if !validArchiveLabel(category) || len(tags) > maxArchiveTags {
		return "", nil, errors.New("категория или теги превышают допустимый размер")
	}
	var normalized []string
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag == "" || !validArchiveLabel(tag) {
			return "", nil, errors.New("некорректный тег")
		}
		if !slices.ContainsFunc(normalized, func(old string) bool { return strings.EqualFold(old, tag) }) {
			normalized = append(normalized, tag)
		}
	}
	return category, normalized, nil
}

func (s *Storage) changeArchiveLabels(owner, id, category string, tags []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return http.StatusConflict, err
	}
	job := s.jobs[id]
	if job == nil || job.OwnerID != owner || job.DeletedAt != nil {
		return http.StatusNotFound, errors.New("архив не найден")
	}
	if job.State == "running" || job.State == "queued" {
		return http.StatusConflict, errors.New("дождитесь завершения загрузки или приостановите её")
	}
	next := cloneStorageJob(*job)
	next.Category, next.Tags = category, slices.Clone(tags)
	// Labels do not change the publication timestamp or its queue order.
	if err := s.replaceStorageJobLocked(next); err != nil {
		return http.StatusInternalServerError, errors.New("не удалось сохранить метки")
	}
	return http.StatusOK, nil
}

func (a *App) changeJobLabels(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Category string   `json:"category"`
		Tags     []string `json:"tags"`
	}
	if decodeRequest(w, r, &input) != nil {
		return
	}
	category, tags, err := normalizeArchiveLabels(input.Category, input.Tags)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	status, err := a.store.changeArchiveLabels(principal(r).ID, r.PathValue("id"), category, tags)
	if err != nil {
		fail(w, status, err.Error())
		return
	}
	reply(w, 200, map[string]any{"category": category, "tags": tags})
}
