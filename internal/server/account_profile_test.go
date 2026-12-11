package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestProfileCredentialsAndSessionRotation(t *testing.T) {
	root := t.TempDir()
	a, err := newAccounts(root, "admin", "initial-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.setRegistration(true); err != nil {
		t.Fatal(err)
	}
	member, err := a.register("member", "member-password-123")
	if err != nil {
		t.Fatal(err)
	}
	admin := a.data.Accounts["admin"]
	old, err := a.session(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	other, err := a.session(admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	unrelated, err := a.session(member.ID)
	if err != nil {
		t.Fatal(err)
	}

	app := &App{accounts: a, cfg: Config{AllowHTTP: true}}
	h := app.Handler()
	req := func(token, body string, csrf bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPut, "/api/account/profile", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if csrf {
			r.Header.Set("X-BD-Request", "1")
		}
		if token != "" {
			r.AddCookie(&http.Cookie{Name: sessionCookie, Value: token})
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	body := func(user, current, next string) string {
		b, _ := json.Marshal(map[string]string{"username": user, "currentPassword": current, "newPassword": next})
		return string(b)
	}
	good := body("renamed", "initial-password-123", "replacement-password-123")
	for _, c := range []struct {
		token, body string
		csrf        bool
		code        int
	}{
		{"", good, true, 401},
		{old, good, false, 403},
		{old, body("renamed", "incorrect-password-123", ""), true, 400},
		{old, body("MEMBER", "initial-password-123", ""), true, 409},
		{old, body("renamed", "initial-password-123", "short"), true, 400},
		{old, body("admin", "initial-password-123", ""), true, 400},
	} {
		if rec := req(c.token, c.body, c.csrf); rec.Code != c.code {
			t.Fatalf("unexpected status %d, want %d: %s", rec.Code, c.code, rec.Body.String())
		}
	}
	if got, ok := a.current(old); !ok || got != admin {
		t.Fatal("failed requests changed account")
	}
	rec := req(old, good, true)
	if rec.Code != 200 {
		t.Fatalf("profile update: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "password") {
		t.Fatal("response contains credential fields")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatal("incorrect HTTP session cookie")
	}
	for _, revoked := range []string{old, other} {
		if _, ok := a.current(revoked); ok {
			t.Fatal("old session survived")
		}
	}
	if got, ok := a.current(unrelated); !ok || got != member {
		t.Fatal("other owner session changed")
	}
	updated, ok := a.current(cookies[0].Value)
	if !ok || updated.ID != admin.ID || !updated.Admin || updated.CreatedAt != admin.CreatedAt || updated.Username != "renamed" {
		t.Fatal("identity or session not preserved")
	}
	reloaded, err := newAccounts(root, "admin", "initial-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.authenticate("admin", "initial-password-123", "peer"); err == nil {
		t.Fatal("old login accepted")
	}
	if _, err := reloaded.authenticate("renamed", "initial-password-123", "peer"); err == nil {
		t.Fatal("old password accepted")
	}
	if _, err := reloaded.authenticate("renamed", "replacement-password-123", "peer"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.current(cookies[0].Value); !ok {
		t.Fatal("new session not durable")
	}

	// A member can change only their own name, without becoming administrator.
	memberUpdated, _, err := a.changeProfile(member, unrelated, "member-peer", "newmember", "member-password-123", "")
	if err != nil || memberUpdated.ID != member.ID || memberUpdated.Admin || memberUpdated.Password != member.Password {
		t.Fatal("member rename changed identity, role or password", err)
	}
}

func TestProfileSaveFailureRollsBackCredentialsAndSessions(t *testing.T) {
	a, err := newAccounts(t.TempDir(), "admin", "initial-password-123")
	if err != nil {
		t.Fatal(err)
	}
	before := a.data.Accounts["admin"]
	token, err := a.session(before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(a.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.path, 0700); err != nil {
		t.Fatal(err)
	}
	_, replacement, err := a.changeProfile(before, token, "peer", "renamed", "initial-password-123", "replacement-password-123")
	if err != errProfileSave || replacement != "" {
		t.Fatal("failed write accepted", err)
	}
	if got, ok := a.current(token); !ok || got != before || len(a.data.Sessions) != 1 {
		t.Fatal("failed write changed credentials or sessions")
	}
}
