package server

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// This worker is launched only by the isolated CLI rehearsal. A real
// SIGKILL leaves the committed SQL generation ahead of its JSON mirrors.
func TestSQLiteCLIRehearsalCrashWorker(t *testing.T) {
	if os.Getenv("BD_TEST_CLI_REHEARSAL_CRASH") != "1" {
		return
	}
	root := os.Getenv("BD_TEST_CLI_REHEARSAL_ROOT")
	lock, err := lockDataDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if mode, err := readSQLiteBackendSelection(root); err != nil || mode != "sqlite" {
		t.Fatal("expected isolated SQLite-primary fixture", mode, err)
	}
	jobs, err := sqliteShadowReadJobs(filepath.Join(root, "jobs.json"))
	if err != nil {
		t.Fatal(err)
	}
	imports, err := sqliteShadowReadImports(filepath.Join(root, "imports.json"))
	if err != nil {
		t.Fatal(err)
	}
	id := os.Getenv("BD_TEST_CLI_REHEARSAL_JOB")
	job, ok := jobs[id]
	if !ok || len(job.SharedWith) != 1 || job.SharedForAll {
		t.Fatal("fixture must have exactly one personal grant")
	}
	job.SharedWith = nil
	job.UpdatedAt = job.UpdatedAt.Add(time.Second)
	jobs[id] = job
	meta, err := openSQLiteMetadata(filepath.Join(root, "metadata.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer meta.close()
	err = sqlitePrimaryCommitMetadata(root, meta, jobs, imports, &sqlitePrimaryCommitHooks{
		checkpoint: func(phase string) error {
			if phase == "sql-committed" {
				return syscall.Kill(os.Getpid(), syscall.SIGKILL)
			}
			return nil
		},
	})
	t.Fatalf("crash worker escaped checkpoint: %v", err)
}

// Opt-in: the real compiled CLI is supplied by CI or an explicit local
// command. No external data path, network credentials or service is accepted.
func TestSQLiteCLIRecoveryRehearsal(t *testing.T) {
	binary := os.Getenv("BD_TEST_DBCHECK_BIN")
	if binary == "" {
		t.Skip("set BD_TEST_DBCHECK_BIN to a freshly built boosty-dbcheck")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	run := func(want int, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if os.Getenv("BD_TEST_DBCHECK_SUBCOMMAND") == "1" {
			args = append([]string{"dbcheck"}, args...)
		}
		out, err := exec.CommandContext(ctx, binary, args...).CombinedOutput()
		if want == 0 {
			if err != nil {
				t.Fatalf("dbcheck %v: %v: %s", args, err, out)
			}
			return
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != want {
			t.Fatalf("dbcheck %v: expected exit %d, got %v: %s", args, want, err, out)
		}
	}
	crash := func(worker string, env ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+worker+"$")
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if ctx.Err() != nil || !errors.As(err, &exit) {
			t.Fatalf("expected checkpoint crash: %v: %s", err, out)
		}
		status, ok := exit.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Fatalf("worker did not terminate by SIGKILL: %v: %s", err, out)
		}
	}
	for _, flag := range []string{"BD_SQLITE_PRIMARY", "BD_SQLITE_SHADOW", "BD_SQLITE_VERIFY", "BD_SQLITE_MEDIA_SHADOW", "BD_SQLITE_CATALOG_READS"} {
		t.Setenv(flag, "0")
	}
	source, key, job, _ := sqlVideoFixture(t)
	scratch := t.TempDir()
	original := filepath.Join(scratch, "original")
	root := filepath.Join(scratch, "detached")
	bundle := filepath.Join(scratch, "cutover")
	rollback := filepath.Join(scratch, "rollback")
	run(0, "--data-dir", source, "--pin-json-backend")
	run(0, "--data-dir", source, "--prepare-sqlite-bundle-dir", original)
	run(0, "--verify-backup-dir", filepath.Join(original, "metadata"))
	run(0, "--verify-full-snapshot-dir", filepath.Join(original, "full"))
	run(0, "--restore-full-snapshot-dir", filepath.Join(original, "full"), "--restore-to", root)
	run(1, "--restore-full-snapshot-dir", filepath.Join(original, "full"), "--restore-to", root)
	t.Log("1/5: original recovery bundle verified and restored to a new directory")

	run(0, "--data-dir", root, "--prepare-sqlite-bundle-dir", bundle)
	backup, full := filepath.Join(bundle, "metadata"), filepath.Join(bundle, "full")
	run(0, "--data-dir", root, "--cutover-preflight", "--recovery-dir", backup, "--cutover-full-snapshot-dir", full)
	run(2, "--data-dir", root, "--activate-sqlite-primary", "--recovery-dir", backup, "--cutover-full-snapshot-dir", full)
	run(0, "--data-dir", root, "--activate-sqlite-primary", "--confirm-experimental-sqlite", "--recovery-dir", backup, "--cutover-full-snapshot-dir", full)
	t.Setenv("BD_SQLITE_PRIMARY", "1")
	cfg := Config{DataDir: root, SecretKey: key, AdminUser: "admin", AdminPassword: "strong-password-123"}
	open := func(sql bool) *App {
		t.Helper()
		app, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(app.Close)
		if (app.store.primary != nil) != sql {
			t.Fatal("wrong active backend")
		}
		testArchiveResponse(t, app, nil, "GET", "/healthz", "", 200)
		return app
	}
	api := "/api/jobs/" + job.ID
	media := "/library/" + job.ID + "/media/movie.mp4"
	assertAccess := func(app *App, cookie *http.Cookie, allowed bool) {
		t.Helper()
		want := 404
		if allowed {
			want = 200
		}
		raw := testArchiveResponse(t, app, cookie, "GET", media, "", want)
		if allowed && !bytes.Equal(raw, []byte("original source media")) {
			t.Fatal("media bytes changed")
		}
		testArchiveResponse(t, app, cookie, "GET", api+"/manifest", "", want)
	}
	app := open(true)
	owner := testLogin(t, app, "admin", "strong-password-123")
	alice := testMember(t, app, "rehearsalalice")
	bob := testMember(t, app, "rehearsalbob")
	testArchiveResponse(t, app, owner, "POST", api+"/shares", `{"username":"rehearsalalice"}`, 200)
	assertAccess(app, owner, true)
	assertAccess(app, alice, true)
	assertAccess(app, bob, false)
	run(1, "--data-dir", root, "--full-snapshot-dir", filepath.Join(scratch, "busy"))
	app.Close()
	t.Log("2/5: SQLite activated, grants enforced, busy offline snapshot refused")

	crash("TestSQLiteCLIRehearsalCrashWorker", "BD_TEST_CLI_REHEARSAL_CRASH=1",
		"BD_TEST_CLI_REHEARSAL_ROOT="+root, "BD_TEST_CLI_REHEARSAL_JOB="+job.ID)
	if _, err := os.Lstat(filepath.Join(root, sqlitePrimaryTransactionName)); err != nil {
		t.Fatal("missing durable commit intent", err)
	}
	mirrors, err := sqliteShadowReadJobs(filepath.Join(root, "jobs.json"))
	if err != nil || len(mirrors[job.ID].SharedWith) != 1 {
		t.Fatal("crash did not leave old JSON mirror", err)
	}
	app = open(true)
	owner = testLogin(t, app, "admin", "strong-password-123")
	alice = testLogin(t, app, "rehearsalalice", "strong-user-password-123")
	bob = testLogin(t, app, "rehearsalbob", "strong-user-password-123")
	assertAccess(app, owner, true)
	assertAccess(app, alice, false)
	assertAccess(app, bob, false)
	testArchiveResponse(t, app, owner, "POST", api+"/shares", `{"username":"rehearsalbob"}`, 200)
	assertAccess(app, bob, true)
	app.Close()
	if _, err := os.Lstat(filepath.Join(root, sqlitePrimaryTransactionName)); !os.IsNotExist(err) {
		t.Fatal("commit journal not recovered", err)
	}
	t.Log("3/5: startup recovered committed ACL revocation after SIGKILL")

	run(0, "--data-dir", root, "--full-snapshot-dir", rollback)
	run(1, "--data-dir", root, "--rollback-sqlite-to-json", "--rollback-full-snapshot-dir", full)
	hash, _, err := backupFileDigest(root, "metadata.db")
	if err != nil {
		t.Fatal(err)
	}
	crash("TestSQLiteRollbackSIGKILLWorker", "BOOSTY_TEST_ROLLBACK_ROOT="+root,
		"BOOSTY_TEST_ROLLBACK_FULL="+rollback, "BOOSTY_TEST_ROLLBACK_PHASE=selector")
	if _, err := os.Lstat(filepath.Join(root, sqliteRollbackJournalName)); err != nil {
		t.Fatal("missing rollback intent", err)
	}
	run(0, "--data-dir", root, "--recover-sqlite-rollback")
	run(0, "--data-dir", root, "--recover-sqlite-rollback")
	retired, _, err := backupFileDigest(root, "metadata.retired-"+hash+".db")
	if err != nil || retired != hash {
		t.Fatal("retired database changed", err)
	}
	t.Setenv("BD_SQLITE_PRIMARY", "0")
	for i := 0; i < 2; i++ {
		app = open(false)
		owner = testLogin(t, app, "admin", "strong-password-123")
		alice = testLogin(t, app, "rehearsalalice", "strong-user-password-123")
		bob = testLogin(t, app, "rehearsalbob", "strong-user-password-123")
		assertAccess(app, owner, true)
		assertAccess(app, alice, false)
		assertAccess(app, bob, true)
		testArchiveResponse(t, app, nil, "GET", media, "", 401)
		app.Close()
	}
	t.Log("4/5: interrupted rollback recovered twice, JSON restarted with latest grants")

	for _, dir := range []string{filepath.Join(original, "full"), full, rollback} {
		run(0, "--verify-full-snapshot-dir", dir)
	}
	for _, dir := range []string{filepath.Join(original, "metadata"), backup} {
		run(0, "--verify-backup-dir", dir)
	}
	run(0, "--data-dir", source, "--cutover-preflight", "--recovery-dir", filepath.Join(original, "metadata"),
		"--cutover-full-snapshot-dir", filepath.Join(original, "full"))
	if mode, err := readSQLiteBackendSelection(source); err != nil || mode != "json" {
		t.Fatal("original fixture changed backend", mode, err)
	}
	t.Log("5/5: all backups verified; source data and backend unchanged")
}
