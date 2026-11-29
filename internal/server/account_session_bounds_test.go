package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestBoundedLoginSessions(t *testing.T) {
	now := time.Now()
	accounts := map[string]Account{"a": {ID: "a"}, "b": {ID: "b"}}
	before := map[string]LoginSession{
		"expired": {UserID: "a", Expires: now},
		"orphan":  {UserID: "missing", Expires: now.Add(time.Hour)},
		"other":   {UserID: "b", Expires: now.Add(time.Hour)},
	}
	for i := 0; i < maxSessionsPerOwner+2; i++ {
		before[fmt.Sprint(i)] = LoginSession{UserID: "a", Expires: now.Add(time.Duration(i+1) * time.Minute)}
	}
	next := boundedLoginSessions(before, accounts, "a", now)
	if len(next) != maxSessionsPerOwner || next["other"].UserID != "b" ||
		next["0"].UserID != "" || next["expired"].UserID != "" || next["orphan"].UserID != "" ||
		len(before) != maxSessionsPerOwner+5 {
		t.Fatalf("session pruning changed another owner or input: %d", len(next))
	}
}

func TestSessionSaveFailureKeepsPreviousGeneration(t *testing.T) {
	root := t.TempDir()
	a := &Accounts{path: filepath.Join(root, "accounts.json"), data: accountFile{
		Accounts: map[string]Account{"a": {ID: "a"}},
		Sessions: map[string]LoginSession{"old": {UserID: "a", Expires: time.Now().Add(time.Hour)}},
	}}
	if err := os.Mkdir(a.path, 0700); err != nil {
		t.Fatal(err)
	}
	if token, err := a.session("a"); err == nil || token != "" {
		t.Fatal("failed session save succeeded")
	}
	if len(a.data.Sessions) != 1 || a.data.Sessions["old"].UserID != "a" {
		t.Fatal("failed session changed in-memory state")
	}
	if err := a.setRegistration(true); err == nil || a.registration() {
		t.Fatal("failed registration setting remained active")
	}
}

func TestLoginPeerStateBounded(t *testing.T) {
	now := time.Now()
	a := &Accounts{failed: make(map[string][]time.Time), failedSweep: now}
	for i := 0; i < maxLoginPeers; i++ {
		a.failed[fmt.Sprint(i)] = []time.Time{now}
	}
	a.failed["0"] = make([]time.Time, 10)
	for i := range a.failed["0"] {
		a.failed["0"][i] = now
	}
	if a.allowLoginPeerLocked("new", now) || a.allowLoginPeerLocked("0", now) {
		t.Fatal("full rate limit table bypassed")
	}
	if len(a.failed) != maxLoginPeers {
		t.Fatal("rate-limit entries were evicted or grew")
	}
	if !a.allowLoginPeerLocked("new", now.Add(16*time.Minute)) || len(a.failed) != 1 {
		t.Fatal("expired rate-limit entries not collected")
	}
}

func TestUserTokenVaultRejectsUnsafeFiles(t *testing.T) {
	root := t.TempDir()
	s, err := newStorage(root, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	token := boosty.Tokens{AccessToken: "fixture-token"}
	if err := s.saveUserTokens("alice", token); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "vault", "alice.enc")
	if got, err := s.loadUserTokens("alice"); err != nil || got.AccessToken != token.AccessToken {
		t.Fatalf("valid vault failed: %v", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadUserTokens("alice"); err == nil {
		t.Fatal("world-readable vault accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "private"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadUserTokens("alice"); err == nil {
		t.Fatal("symlinked vault accepted")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := s.saveUserTokens("alice", boosty.Tokens{AccessToken: strings.Repeat("x", maxUserTokenVaultBytes)}); err == nil {
		t.Fatal("oversized token accepted")
	}
	if err := os.WriteFile(path, make([]byte, maxUserTokenVaultBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.loadUserTokens("alice"); err == nil {
		t.Fatal("oversized vault accepted")
	}
}

func TestSessionIssuanceRejectsChangedAccount(t *testing.T) {
	a := &Accounts{path: filepath.Join(t.TempDir(), "accounts.json"), data: accountFile{
		Accounts: map[string]Account{"a": {ID: "a", Username: "alice", Password: "previous"}},
		Sessions: map[string]LoginSession{},
	}}
	previous := a.data.Accounts["a"]
	current := previous
	current.Password = "changed"
	a.data.Accounts["a"] = current
	if token, err := a.sessionForAccount(previous); err == nil || token != "" || len(a.data.Sessions) != 0 {
		t.Fatal("session issued for stale account")
	}
	token, err := a.sessionForAccount(current)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := a.current(token); !ok || got != current {
		t.Fatal("current account session rejected")
	}
}

func TestUnknownLoginUsesPasswordVerification(t *testing.T) {
	a := &Accounts{data: accountFile{Accounts: map[string]Account{}}}
	called := false
	_, err := a.authenticateWith("missing", "long-password", "peer", func(_, stored string) bool {
		called = strings.HasPrefix(stored, "pbkdf2-sha256:310000:")
		return true
	})
	if !called || err == nil {
		t.Fatal("unknown account did not perform bounded work or was authenticated")
	}
}

func TestAccountFileRejectsUnsafeOrEmptyExistingDatabase(t *testing.T) {
	for _, scenario := range []string{"empty-accounts", "null", "public", "symlink", "oversized"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "accounts.json")
			switch scenario {
			case "symlink":
				target := filepath.Join(root, "other")
				if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			case "oversized":
				f, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Chmod(0600); err != nil {
					f.Close()
					t.Fatal(err)
				}
				err = f.Truncate((64 << 20) + 1)
				closeErr := f.Close()
				if err != nil || closeErr != nil {
					t.Fatal(err, closeErr)
				}
			default:
				raw := []byte(`{"accounts":{},"sessions":{}}`)
				if scenario == "null" {
					raw = []byte("null")
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
				if scenario == "public" {
					if err := os.Chmod(path, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := newAccounts(root, "admin", "strong-password-123"); err == nil {
				t.Fatal("unsafe account database accepted")
			}
			after, err := os.Lstat(path)
			if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() {
				t.Fatal("rejected database was replaced")
			}
		})
	}
}

func TestVaultWriteRejectsSymlinkDirectory(t *testing.T) {
	root := t.TempDir()
	s, err := newStorage(root, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	vault := filepath.Join(root, "vault")
	if err := os.Remove(vault); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, vault); err != nil {
		t.Fatal(err)
	}
	if err := s.saveUserTokens("alice", boosty.Tokens{AccessToken: "secret"}); err == nil {
		t.Fatal("symlinked vault accepted for write")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatal("credentials written outside the vault", err)
	}
}

func TestDecodeRequestStrictMediaType(t *testing.T) {
	for _, item := range []struct {
		ct string
		ok bool
	}{
		{"application/json", true},
		{"application/json; charset=utf-8", true},
		{"application/jsonp", false},
		{"application/json-invalid", false},
		{"application/json; malformed", false},
		{"text/plain", false},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"value":"ok"}`))
		r.Header.Set("Content-Type", item.ct)
		rec := httptest.NewRecorder()
		var body struct {
			Value string `json:"value"`
		}
		err := decodeRequest(rec, r, &body)
		if item.ok && (err != nil || body.Value != "ok") || !item.ok && (err == nil || rec.Code != http.StatusUnsupportedMediaType) {
			t.Fatalf("wrong media type handling for %q: %d %v", item.ct, rec.Code, err)
		}
	}
}
