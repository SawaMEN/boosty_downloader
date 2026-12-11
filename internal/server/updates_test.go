package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUpdatePolicyValidation(t *testing.T) {
	p := defaultAutoUpdatePolicy()
	if p.AutoApply || p.Channel != "dev" || p.CheckHours != 24 {
		t.Fatalf("unsafe update defaults: %+v", p)
	}
	if err := validateAutoUpdatePolicy(p); err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int{30, 60, 300, 3600, 86400} {
		if err := validateAutoUpdatePolicy(AutoUpdatePolicy{Channel: "dev", CheckSeconds: seconds}); err != nil {
			t.Fatalf("interval %d: %v", seconds, err)
		}
	}
	for _, bad := range []AutoUpdatePolicy{
		{Channel: "http://invalid", CheckSeconds: 30},
		{Channel: "stable"},
		{Channel: "dev", CheckHours: 169},
		{Channel: "dev", CheckSeconds: 29},
		{Channel: "dev", CheckSeconds: 31},
		{Channel: "dev", CheckSeconds: 86430},
	} {
		if err := validateAutoUpdatePolicy(bad); err == nil {
			t.Fatalf("accepted invalid policy %+v", bad)
		}
	}
}

func TestLegacyUpdateIntervalMigration(t *testing.T) {
	for hours, want := range map[int]int{1: 3600, 7: 25200, 24: 86400, 168: 86400} {
		got := (AutoUpdatePolicy{Channel: "stable", CheckHours: hours, AutoApply: true}).withCheckSeconds()
		if got.CheckSeconds != want || got.CheckHours != want/3600 || !got.AutoApply || got.Channel != "stable" {
			t.Errorf("interval %d hours: %+v, want %d seconds", hours, got, want)
		}
	}
}

func TestReadUpdateStatus(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-status.json")
	v, err := readUpdateStatus(path)
	if err != nil || v.State != "not_checked" {
		t.Fatalf("uninitialized: %+v %v", v, err)
	}
	if err := os.WriteFile(path, []byte(`{"state":"available","latest":"v1.2.3","detail":"Доступно обновление"}`), 0600); err != nil {
		t.Fatal(err)
	}
	v, err = readUpdateStatus(path)
	if err != nil || v.State != "available" || v.Latest != "v1.2.3" {
		t.Fatalf("parsed: %+v %v", v, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readUpdateStatus(path); err == nil {
		t.Fatal("corrupt JSON accepted")
	}
	if err := os.WriteFile(path, []byte(`{"detail":"`+strings.Repeat("x", 1025)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = readUpdateStatus(path); err == nil {
		t.Fatal("unbounded text accepted")
	}
}
func TestReadUpdateStatusRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "target"), []byte(`{"state":"updated"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "target"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStatus(filepath.Join(dir, "link")); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestAutoUpdatePolicyPersistsAfterRestart(t *testing.T) {
	root := t.TempDir()
	acc, err := newAccounts(root, "admin", "strong-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := acc.initializePolicy(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	p := acc.policy()
	if p.Updates.AutoApply || p.Updates.Channel != "dev" || p.Updates.CheckHours != 24 {
		t.Fatalf("unsafe default policy: %+v", p.Updates)
	}
	p.Updates = AutoUpdatePolicy{Channel: "dev", CheckSeconds: 30, AutoApply: true}
	if err := acc.changePolicy(p); err != nil {
		t.Fatal(err)
	}
	again, err := newAccounts(root, "admin", "strong-password-123")
	if err != nil {
		t.Fatal(err)
	}
	if err := again.initializePolicy(24 * time.Hour); err != nil {
		t.Fatal(err)
	}
	actual := again.policy().Updates
	if !actual.AutoApply || actual.Channel != "dev" || actual.CheckSeconds != 30 || actual.CheckHours != 1 {
		t.Fatalf("policy lost on restart: %+v", actual)
	}
}

func TestUpdateStatusRequiresAdmin(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	handler := app.Handler()
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, reqAs("GET", "/api/admin/updates", "", nil))
	if unauth.Code != 401 {
		t.Fatalf("unauthorized status=%d", unauth.Code)
	}
	member := testMember(t, app, "updateviewer")
	forbidden := httptest.NewRecorder()
	handler.ServeHTTP(forbidden, reqAs("GET", "/api/admin/updates", "", member))
	if forbidden.Code != 403 {
		t.Fatalf("member status=%d", forbidden.Code)
	}
	admin := testLogin(t, app, "admin", "strong-password-123")
	allowed := httptest.NewRecorder()
	handler.ServeHTTP(allowed, reqAs("GET", "/api/admin/updates", "", admin))
	if allowed.Code != 200 || !strings.Contains(allowed.Body.String(), "not_checked") {
		t.Fatalf("admin status=%d body=%s", allowed.Code, allowed.Body.String())
	}
}

// A valid JSON document followed by whitespace must still respect the
// byte limit, and symlinked parents must not bypass the no-follow open.
func TestReadUpdateStatusBoundedAndNoFollow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "update-status.json")
	payload := []byte(`{"state":"updated"}`)
	exact := append(append([]byte(nil), payload...), []byte(strings.Repeat(" ", maxUpdateStatusBytes-len(payload)))...)
	if err := os.WriteFile(path, exact, 0600); err != nil {
		t.Fatal(err)
	}
	if status, err := readUpdateStatus(path); err != nil || status.State != "updated" {
		t.Fatalf("exact limit: %+v %v", status, err)
	}
	if err := os.WriteFile(path, append(exact, ' '), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStatus(path); err == nil {
		t.Fatal("oversized valid JSON accepted")
	}
	if err := os.WriteFile(path, payload, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-parent")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStatus(filepath.Join(link, "update-status.json")); err == nil {
		t.Fatal("symlinked parent accepted")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readUpdateStatus(fifo); err == nil {
		t.Fatal("FIFO accepted")
	}
}

func TestAdminQueuesOneHostUpdateAtATime(t *testing.T) {
	root := t.TempDir()
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	handler := app.Handler()
	admin := testLogin(t, app, "admin", "strong-password-123")
	member := testMember(t, app, "updateguest")
	checkPath := "/api/admin/updates/check"
	request := func(method, path string, cookie *http.Cookie, want int) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, reqAs(method, path, "", cookie))
		if recorder.Code != want {
			t.Fatalf("%s %s: want %d, got %d: %s", method, path, want, recorder.Code, recorder.Body.String())
		}
		return recorder.Body.String()
	}
	request("POST", checkPath, member, http.StatusForbidden)
	request("POST", checkPath, admin, http.StatusServiceUnavailable)
	if err := os.WriteFile(filepath.Join(root, updateBridgeFile), nil, 0644); err != nil {
		t.Fatal(err)
	}
	request("POST", "/api/admin/updates/restart", admin, http.StatusBadRequest)
	result := request("POST", checkPath, admin, http.StatusAccepted)
	request("POST", "/api/admin/updates/apply", admin, http.StatusConflict)

	runID := pendingUpdateRun(root)
	if len(runID) != 32 || !strings.Contains(result, runID) {
		t.Fatalf("request and response disagree on run ID: %q, %s", runID, result)
	}
	data, err := os.ReadFile(filepath.Join(root, updateRequestFile))
	if err != nil || string(data) != "check "+runID+"\n" {
		t.Fatalf("unexpected host request: %q, %v", data, err)
	}
	result = request("GET", "/api/admin/updates", admin, http.StatusOK)
	if !strings.Contains(result, runID) || !strings.Contains(result, `"webActions":true`) {
		t.Fatalf("queued operation not visible: %s", result)
	}
}

func TestExplicitUpdateChannelCompatibility(t *testing.T) {
	for _, item := range []struct {
		policy AutoUpdatePolicy
		want   string
	}{
		{AutoUpdatePolicy{Channel: "stable"}, "dev"},
		{AutoUpdatePolicy{Channel: "stable", ChannelVersion: 1}, "stable"},
		{AutoUpdatePolicy{Channel: "dev", ChannelVersion: 1}, "dev"},
	} {
		if got := item.policy.effectiveChannel().Channel; got != item.want {
			t.Fatalf("effective channel = %q, want %q", got, item.want)
		}
	}
}

func TestConfirmedUpdateCandidate(t *testing.T) {
	sha := strings.Repeat("b", 40)
	manifest := strings.Repeat("c", 64)
	candidate := updateCandidate{Channel: "dev", Version: "dev-" + sha, SHA: sha, ManifestSHA: manifest}
	if !candidate.valid() {
		t.Fatal("valid candidate rejected")
	}
	root := t.TempDir()
	run, err := queueHostUpdate(root, "apply", &candidate)
	if err != nil {
		t.Fatal(err)
	}
	if pendingUpdateRun(root) != run {
		t.Fatal("pinned request is not visible")
	}
	raw, err := os.ReadFile(filepath.Join(root, updateRequestFile))
	if err != nil || string(raw) != "apply "+run+" dev dev-"+sha+" "+sha+" "+manifest+"\n" {
		t.Fatalf("unexpected pinned request: %q %v", raw, err)
	}
	for _, invalid := range []updateCandidate{
		{Channel: "dev", Version: "dev-" + strings.Repeat("a", 40), SHA: sha, ManifestSHA: manifest},
		{Channel: "stable", Version: "v01.0.0", SHA: sha, ManifestSHA: manifest},
		{Channel: "stable", Version: "v1.0.0", SHA: sha, ManifestSHA: "wrong"},
	} {
		if invalid.valid() {
			t.Fatal("invalid candidate accepted")
		}
	}
	if _, err := queueHostUpdate(t.TempDir(), "apply", nil); err == nil {
		t.Fatal("unpinned apply accepted")
	}
}

func TestVideoSetupQueueSharesMaintenanceLock(t *testing.T) {
	root := t.TempDir()
	run, err := queueHostUpdate(root, "video-setup", nil)
	if err != nil || pendingUpdateRun(root) != run {
		t.Fatal("video setup request not published", err)
	}
	data, err := os.ReadFile(filepath.Join(root, updateRequestFile))
	if err != nil || string(data) != "video-setup "+run+"\n" {
		t.Fatal("unexpected request format", err)
	}
	if _, err := queueHostUpdate(root, "check", nil); err == nil {
		t.Fatal("another maintenance operation replaced video setup")
	}
	if _, err := queueHostUpdate(t.TempDir(), "arbitrary", nil); err == nil {
		t.Fatal("unknown operation accepted")
	}
}
