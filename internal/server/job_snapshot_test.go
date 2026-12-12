package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
