package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
)

// Validate the authenticated, owner-filtered representation, not a global
// generation or timestamp. Never allow a shared intermediary to cache jobs.
func replyJobSnapshot(w http.ResponseWriter, r *http.Request, owner string, jobs []Job) {
	body, err := json.Marshal(jobs)
	if err != nil {
		fail(w, http.StatusInternalServerError, "не удалось подготовить список заданий")
		return
	}
	h := sha256.New()
	h.Write([]byte(owner))
	h.Write([]byte{0})
	h.Write(body)
	tag := "\"" + hex.EncodeToString(h.Sum(nil)) + "\""
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("ETag", tag)
	w.Header().Set("Vary", "Cookie")
	for _, candidate := range strings.Split(r.Header.Get("If-None-Match"), ",") {
		if strings.TrimPrefix(strings.TrimSpace(candidate), "W/") == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(body)
}
