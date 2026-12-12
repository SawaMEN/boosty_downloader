package server

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestArchiveLabelsOwnershipFilteringAndPersistence(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	owner := testLogin(t, app, "admin", "strong-password-123")
	member := testMember(t, app, "labelmember")
	id := strings.Repeat("a", 24)
	job := Job{ID: id, OwnerID: "admin", Author: "author", PostID: "post", State: "done", SharedForAll: true, CreatedAt: time.Now().UTC()}
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	endpoint := "/api/jobs/" + id + "/labels"
	body := `{"category":" Видео ","tags":["Избранное","избранное","Уроки"]}`
	policyRequest(t, app, member, "PUT", endpoint, body, 404)
	policyRequest(t, app, owner, "PUT", endpoint, body, 200)
	current, _ := app.store.get(id)
	if current.Category != "Видео" || len(current.Tags) != 2 || !current.CreatedAt.Equal(job.CreatedAt) {
		t.Fatalf("labels not stored: %+v", current)
	}
	current.Tags[0] = "forged"
	current, _ = app.store.get(id)
	if current.Tags[0] != "Избранное" {
		t.Fatal("storage tag slice escaped")
	}
	for _, tc := range []struct {
		tag  string
		want int
	}{
		{"УРОКИ", 1},
		{"нет", 0},
	} {
		w := httptest.NewRecorder()
		args := url.Values{"scope": {"mine"}, "category": {"видео"}, "tag": {tc.tag}}
		app.Handler().ServeHTTP(w, reqAs("GET", "/api/catalog?"+args.Encode(), "", owner))
		var page catalogPage
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Total != tc.want {
			t.Fatalf("filter result: %d %s", w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, reqAs("GET", "/api/catalog?scope=shared", "", member))
	if w.Code != 200 || strings.Contains(w.Body.String(), "Избранное") || strings.Contains(w.Body.String(), "Видео") {
		t.Fatalf("private labels leaked: %s", w.Body.String())
	}
	policyRequest(t, app, member, "GET", "/api/catalog?scope=shared&tag=test", "", 400)
	current.State = "running"
	if err := app.store.upsert(current); err != nil {
		t.Fatal(err)
	}
	policyRequest(t, app, owner, "PUT", endpoint, body, 409)
}

func TestArchiveLabelValidation(t *testing.T) {
	for _, value := range []string{"a\nb", "a\u202eb", strings.Repeat("я", 49), "a,b"} {
		if validArchiveLabel(value) {
			t.Fatalf("invalid label accepted: %q", value)
		}
	}
	if _, _, err := normalizeArchiveLabels("", make([]string, 13)); err == nil {
		t.Fatal("too many tags accepted")
	}
}
