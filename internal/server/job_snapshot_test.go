package server

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestJobSnapshotConditionalOwnerIsolation(t *testing.T) {
	jobs := []Job{{ID: "one", OwnerID: "alice", State: "queued"}}
	request := func(owner, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/jobs", nil)
		r.Header.Set("If-None-Match", tag)
		w := httptest.NewRecorder()
		replyJobSnapshot(w, r, owner, jobs)
		return w
	}
	first := request("alice", "")
	tag := first.Header().Get("ETag")
	var decoded []Job
	if first.Code != 200 || tag == "" || json.Unmarshal(first.Body.Bytes(), &decoded) != nil || len(decoded) != 1 {
		t.Fatal("invalid job snapshot")
	}
	if same := request("alice", tag); same.Code != 304 || same.Body.Len() != 0 || same.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("unchanged snapshot sent a body")
	}
	if other := request("bob", tag); other.Code != 200 || other.Header().Get("ETag") == tag {
		t.Fatal("validator reused across owners")
	}
	jobs[0].State = "running"
	if changed := request("alice", tag); changed.Code != 200 || changed.Header().Get("ETag") == tag {
		t.Fatal("changed job state was hidden")
	}
}

func TestOwnerJobSnapshotCacheChecksActualRecords(t *testing.T) {
	s, err := newStorage(t.TempDir(), testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []Job{
		{ID: "one", OwnerID: "alice", State: "queued", SharedWith: []string{"member"}},
		{ID: "two", OwnerID: "bob", State: "done"},
	} {
		if err := s.upsert(job); err != nil {
			t.Fatal(err)
		}
	}
	first, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil {
		t.Fatal(err)
	}
	second, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil || first.tag != second.tag || &first.body[0] != &second.body[0] {
		t.Fatal("unchanged owner response was not reused")
	}
	// Deliberately mutate without advancing the epoch to ensure the cache
	// cannot hide an ACL or ownership change on a missed invalidation.
	s.mu.Lock()
	s.jobs["one"].SharedWith[0] = "other"
	s.jobs["two"].Title = "unrelated"
	s.mu.Unlock()
	changed, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil || changed.tag == first.tag {
		t.Fatal("nested mutation did not invalidate snapshot")
	}
	s.mu.Lock()
	s.jobs["one"].OwnerID = "bob"
	s.mu.Unlock()
	empty, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil || string(empty.body) != "[]" {
		t.Fatal("former owner retained cached job")
	}
	for i := 0; i < jobSnapshotOwners+2; i++ {
		if _, ok, err := s.ownerJobSnapshot(fmt.Sprintf("owner-%d", i)); !ok || err != nil {
			t.Fatal(err)
		}
	}
	if len(s.jobSnapshots) > jobSnapshotOwners {
		t.Fatal("cache exceeded owner limit")
	}
}

func TestOwnerJobSnapshotDoesNotBypassSQLPrimary(t *testing.T) {
	s, _, _ := sqlFirstStorageFixture(t)
	if _, ok, err := s.ownerJobSnapshot("alice"); ok || err != nil {
		t.Fatal("SQL-primary used JSON snapshot fast path")
	}
}

func TestJobSnapshotSignedZeroInvalidatesCachedJSON(t *testing.T) {
	s := &Storage{jobs: map[string]*Job{
		"one": {ID: "one", OwnerID: "alice", RequiredTier: &boosty.PostRequirement{}},
	}}
	first, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.jobs["one"].RequiredTier.TierPrice = math.Copysign(0, -1)
	s.mu.Unlock()
	second, ok, err := s.ownerJobSnapshot("alice")
	if !ok || err != nil {
		t.Fatal(err)
	}
	// The field might be omitted for zero in the JSON schema. The cache
	// still takes the conservative miss path for different float bits.
	if &first.body[0] == &second.body[0] {
		t.Fatal("signed zero reused the previous encoded snapshot")
	}
}
