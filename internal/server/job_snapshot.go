package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strings"
)

// Validate the authenticated, owner-filtered representation, not a global
// generation or timestamp. Never allow a shared intermediary to cache jobs.
func replyJobSnapshot(w http.ResponseWriter, r *http.Request, owner string, jobs []Job) {
	snapshot, err := encodeJobSnapshot(owner, jobs)
	if err != nil {
		fail(w, http.StatusInternalServerError, "не удалось подготовить список заданий")
		return
	}
	writeJobSnapshot(w, r, snapshot)
}

type encodedJobSnapshot struct {
	body []byte
	tag  string
}

func encodeJobSnapshot(owner string, jobs []Job) (encodedJobSnapshot, error) {
	body, err := json.Marshal(jobs)
	if err != nil {
		return encodedJobSnapshot{}, err
	}
	h := sha256.New()
	h.Write([]byte(owner))
	h.Write([]byte{0})
	h.Write(body)
	return encodedJobSnapshot{body: body, tag: "\"" + hex.EncodeToString(h.Sum(nil)) + "\""}, nil
}

func writeJobSnapshot(w http.ResponseWriter, r *http.Request, snapshot encodedJobSnapshot) {
	tag := snapshot.tag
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
	_, _ = w.Write(snapshot.body)
}

// Bound the amount retained even when many owners have large inventories.
// A large response is still served correctly, but is not cached.
const (
	jobSnapshotOwners = 8
	jobSnapshotRows   = 1024
	jobSnapshotBytes  = 512 << 10
)

type cachedJobSnapshot struct {
	snapshot encodedJobSnapshot
	records  map[string]Job
	used     uint64
}

// JSON only. Check every current owner record against a detached copy under
// Storage.mu before returning cached bytes. Do not rely on the diagnostic
// mutation epoch, timestamps, pointers, or the SQL shadow. SQL-primary
// and opt-in SQL index callers keep their original parity-checked path.
// No mutable job references escape the lock; encoded bytes are immutable.
func (s *Storage) ownerJobSnapshot(owner string) (encodedJobSnapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primary != nil || s.primaryFatal != nil {
		return encodedJobSnapshot{}, false, nil
	}
	cached, found := s.jobSnapshots[owner]
	count := 0
	match := found
	for _, job := range s.jobs {
		if !catalogJobVisible(*job, owner, "mine") {
			continue
		}
		count++
		if match {
			previous, ok := cached.records[job.ID]
			if !ok || !sameJobSnapshotRecord(job, &previous) {
				match = false
			}
		}
	}
	s.jobSnapshotSerial++
	if match && count == len(cached.records) {
		cached.used = s.jobSnapshotSerial
		s.jobSnapshots[owner] = cached
		return cached.snapshot, true, nil
	}
	delete(s.jobSnapshots, owner)
	selected := make([]Job, 0, count)
	for _, job := range s.jobs {
		if catalogJobVisible(*job, owner, "mine") {
			// References remain borrowed only until encoding under this lock.
			selected = append(selected, *job)
		}
	}
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].CreatedAt.Equal(selected[j].CreatedAt) {
			return selected[i].ID < selected[j].ID
		}
		return selected[i].CreatedAt.After(selected[j].CreatedAt)
	})
	snapshot, err := encodeJobSnapshot(owner, selected)
	if err != nil {
		return encodedJobSnapshot{}, true, err
	}
	if len(selected) > jobSnapshotRows || len(snapshot.body) > jobSnapshotBytes {
		return snapshot, true, nil
	}
	records := make(map[string]Job, len(selected))
	for _, job := range selected {
		records[job.ID] = cloneStorageJob(job)
	}
	if s.jobSnapshots == nil {
		s.jobSnapshots = make(map[string]cachedJobSnapshot)
	}
	if len(s.jobSnapshots) >= jobSnapshotOwners {
		var oldest string
		var used uint64
		for id, entry := range s.jobSnapshots {
			if oldest == "" || entry.used < used {
				oldest, used = id, entry.used
			}
		}
		delete(s.jobSnapshots, oldest)
	}
	s.jobSnapshots[owner] = cachedJobSnapshot{snapshot: snapshot, records: records, used: s.jobSnapshotSerial}
	return snapshot, true, nil
}

// The typed comparator is covered by the metadata schema inventory and
// per-field mutation tests. Its positive result is stricter than necessary
// for JSON equality, except signed floating-point zero, which JSON encodes
// differently. On any uncertain value, rebuild rather than reuse bytes.
func sameJobSnapshotRecord(a, b *Job) bool {
	if !sqliteMetadataEqualJob(a, b) {
		return false
	}
	if a.RequiredTier == nil {
		return true
	}
	return math.Float64bits(a.RequiredTier.TierPrice) == math.Float64bits(b.RequiredTier.TierPrice) &&
		math.Float64bits(a.RequiredTier.SinglePurchase) == math.Float64bits(b.RequiredTier.SinglePurchase)
}
