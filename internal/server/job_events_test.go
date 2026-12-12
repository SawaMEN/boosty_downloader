package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJobEventLedgerTransitionsRetentionAndPrivacy(t *testing.T) {
	root := t.TempDir()
	l := newJobEventLedger(root)
	job := Job{ID: "one", OwnerID: "alice", State: "queued", Title: "private title"}
	l.record(nil, job)
	next := job
	next.State = "running"
	l.record(&job, next)
	progress := next
	progress.DoneFiles = 1
	l.record(&next, progress)
	stopped := progress
	stopped.State = "failed"
	stopped.Error = "загрузка остановлена пользователем"
	l.record(&progress, stopped)
	other := Job{ID: "other", OwnerID: "bob", State: "failed", Error: "private CDN token"}
	l.record(nil, other)
	if result := l.page("alice", "", "", 1, 50); result.Total != 3 || result.Items[0].Kind != "stopped" {
		t.Fatalf("unexpected history: %+v", result)
	}
	if result := l.page("bob", "", "", 1, 50); result.Total != 1 || result.Items[0].JobID != "other" {
		t.Fatalf("owner isolation: %+v", result)
	}
	for i := 0; i < maxOwnerEvents+10; i++ {
		l.record(nil, job)
	}
	l.flush()
	raw, err := os.ReadFile(filepath.Join(root, jobEventFile))
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatalf("unexpected persisted history: %v", err)
	}
	nextLedger := newJobEventLedger(root)
	page := nextLedger.page("alice", "queued", "one", 2, 100)
	if page.Warning || page.Total != maxOwnerEvents || page.Pages != 5 || len(page.Items) != 100 {
		t.Fatalf("retention/reopen failed: %+v", page)
	}
	if nextLedger.page("bob", "", "", 1, 50).Total != 1 {
		t.Fatal("one owner erased another owner's retained history")
	}
}

func TestJobEventLedgerInvalidFileIsNotOverwritten(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, jobEventFile)
	raw := []byte("{broken")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	l := newJobEventLedger(root)
	l.record(nil, Job{ID: "one", OwnerID: "alice", State: "queued"})
	l.flush()
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(raw) || !l.page("alice", "", "", 1, 50).Warning {
		t.Fatal("invalid history overwritten")
	}
}

func TestJobEventLedgerStorageCommitAndOwnerAPI(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	owner := testLogin(t, app, "admin", "strong-password-123")
	member := testMember(t, app, "eventmember")
	job := Job{ID: "eventjob", OwnerID: "admin", State: "done", Author: "author", PostID: "post"}
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	body := policyRequest(t, app, owner, "GET", "/api/events?kind=done", "", 200)
	if !strings.Contains(string(body), "eventjob") {
		t.Fatal("committed job not recorded")
	}
	body = policyRequest(t, app, member, "GET", "/api/events", "", 200)
	if strings.Contains(string(body), "eventjob") {
		t.Fatal("foreign event leaked")
	}
	policyRequest(t, app, owner, "GET", "/api/events?kind=invalid", "", 400)
}

func TestJobEventReasonIsFixedVocabulary(t *testing.T) {
	for _, tc := range []struct {
		message string
		want    string
	}{
		{"превышена квота архива пользователя", "quota"},
		{"no space left on device", "disk"},
		{"нет доступа к этому посту", "access"},
		{"context deadline exceeded", "timeout"},
		{"CDN: https://example.invalid/?token=PRIVATE", "cdn"},
		{"не удалось атомарно опубликовать архив", "publication"},
		{"arbitrary remote secret", "other"},
	} {
		if got := jobEventReason("failed", tc.message); got != tc.want {
			t.Fatalf("unexpected classification: %s", got)
		}
	}
	if jobEventReason("stopped", "private token") != "" || validJobEventReason("private token") {
		t.Fatal("invalid diagnostic reason")
	}
}

func TestJobEventCSVIsOwnerFiltered(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	owner := testLogin(t, app, "admin", "strong-password-123")
	member := testMember(t, app, "exportmember")
	app.store.jobEvents.record(nil, Job{ID: "-legacy", OwnerID: "admin", State: "failed", Error: "CDN private secret"})
	app.store.jobEvents.record(nil, Job{ID: "completed", OwnerID: "admin", State: "done"})
	body := string(policyRequest(t, app, owner, "GET", "/api/events/export?kind=failed", "", 200))
	if !strings.Contains(body, "'-legacy;failed;cdn") || strings.Contains(body, "completed") || strings.Contains(body, "private secret") {
		t.Fatalf("unexpected CSV: %s", body)
	}
	body = string(policyRequest(t, app, member, "GET", "/api/events/export", "", 200))
	if strings.Contains(body, "legacy") || strings.Contains(body, "completed") {
		t.Fatal("foreign event leaked")
	}
}
