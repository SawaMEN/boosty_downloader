package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestIndividualQuotaAndUsageIsolation(t *testing.T) {
	root := t.TempDir()
	cfg := Config{DataDir: root, AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t)}
	app, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	admin := testLogin(t, app, "admin", "strong-password-123")
	member := testMember(t, app, "quotauser")
	user, ok := app.accounts.userByName("quotauser")
	if !ok {
		t.Fatal("missing user")
	}
	policy := app.accounts.policy()
	policy.MaxUserGiB = 20
	if err := app.accounts.changePolicy(policy); err != nil {
		t.Fatal(err)
	}
	for id, content := range map[string]string{user.ID: "hello", "admin": "other content"} {
		dir := filepath.Join(root, "library", id, "creator", "post-one")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sample"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/admin/users/" + user.ID + "/quota"
	policyRequest(t, app, member, "PUT", path, `{"limitGiB":0}`, 403)
	policyRequest(t, app, admin, "PUT", path, `{"limitGiB":-1}`, 400)
	policyRequest(t, app, admin, "PUT", path, `{"limitGiB":0}`, 200)
	if app.accounts.policyForOwner(user.ID).MaxUserGiB != 0 || app.accounts.policy().MaxUserGiB != 20 {
		t.Fatal("individual quota changed the server default")
	}
	var usage struct {
		Bytes    int64 `json:"bytes"`
		LimitGiB int   `json:"limitGiB"`
	}
	if err := json.Unmarshal(policyRequest(t, app, member, "GET", "/api/account/storage", "", 200), &usage); err != nil {
		t.Fatal(err)
	}
	if usage.Bytes != 5 || usage.LimitGiB != 0 {
		t.Fatalf("unexpected personal storage: %+v", usage)
	}
	policyRequest(t, app, member, "GET", "/api/admin/storage", "", 403)
	policyRequest(t, app, admin, "PUT", path, `{"limitGiB":8}`, 200)
	app.Close()
	reopened, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.accounts.policyForOwner(user.ID).MaxUserGiB != 8 {
		t.Fatal("individual quota was not persisted")
	}
	if err := reopened.accounts.setOwnerQuota(user.ID, nil); err != nil {
		t.Fatal(err)
	}
	if reopened.accounts.policyForOwner(user.ID).MaxUserGiB != 20 {
		t.Fatal("inherited quota was not restored")
	}
}
