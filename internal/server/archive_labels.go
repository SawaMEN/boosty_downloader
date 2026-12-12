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

const maxArchiveLabelBatch = 100

type archiveLabelBatch struct {
	IDs      []string `json:"ids"`
	Category *string  `json:"category"`
	AddTags  []string `json:"addTags"`
	DropTags []string `json:"dropTags"`
}

func (s *Storage) changeArchiveLabelsBatch(owner string, input archiveLabelBatch) (int, error) {
	if len(input.IDs) == 0 || len(input.IDs) > maxArchiveLabelBatch {
		return http.StatusBadRequest, errors.New("выберите от 1 до 100 архивов")
	}
	category := ""
	if input.Category != nil {
		category = *input.Category
	}
	category, add, err := normalizeArchiveLabels(category, input.AddTags)
	if err != nil {
		return http.StatusBadRequest, err
	}
	_, drop, err := normalizeArchiveLabels("", input.DropTags)
	if err != nil {
		return http.StatusBadRequest, err
	}
	if input.Category == nil && len(add) == 0 && len(drop) == 0 {
		return http.StatusBadRequest, errors.New("укажите изменения")
	}
	for _, tag := range add {
		if slices.ContainsFunc(drop, func(v string) bool { return strings.EqualFold(v, tag) }) {
			return http.StatusBadRequest, errors.New("один тег нельзя одновременно добавить и удалить")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return http.StatusConflict, err
	}
	seen := make(map[string]bool, len(input.IDs))
	next := make([]Job, 0, len(input.IDs))
	for _, id := range input.IDs {
		if !safeArchivePart(id) || seen[id] {
			return http.StatusBadRequest, errors.New("некорректный выбор архивов")
		}
		seen[id] = true
		job := s.jobs[id]
		if job == nil || job.OwnerID != owner || job.DeletedAt != nil {
			return http.StatusNotFound, errors.New("один из архивов не найден")
		}
		if job.State == "running" || job.State == "queued" {
			return http.StatusConflict, errors.New("один из архивов находится в очереди или загружается")
		}
		item := cloneStorageJob(*job)
		if input.Category != nil {
			item.Category = category
		}
		item.Tags = slices.DeleteFunc(item.Tags, func(tag string) bool {
			return slices.ContainsFunc(drop, func(v string) bool { return strings.EqualFold(v, tag) })
		})
		for _, tag := range add {
			if !slices.ContainsFunc(item.Tags, func(v string) bool { return strings.EqualFold(v, tag) }) {
				item.Tags = append(item.Tags, tag)
			}
		}
		if len(item.Tags) > maxArchiveTags {
			return http.StatusConflict, errors.New("один из архивов превысит лимит тегов")
		}
		next = append(next, item)
	}
	if err := s.replaceStorageBatchLocked(next, nil); err != nil {
		return http.StatusInternalServerError, errors.New("не удалось сохранить метки")
	}
	return http.StatusOK, nil
}

func (a *App) changeJobLabelsBatch(w http.ResponseWriter, r *http.Request) {
	var input archiveLabelBatch
	if decodeRequest(w, r, &input) != nil {
		return
	}
	status, err := a.store.changeArchiveLabelsBatch(principal(r).ID, input)
	if err != nil {
		fail(w, status, err.Error())
		return
	}
	reply(w, 200, map[string]int{"updated": len(input.IDs)})
}
