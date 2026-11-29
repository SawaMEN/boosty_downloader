package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const cliRehearsalImportID = "eeeeeeeeeeeeeeeeeeeeeeee"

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
	// Simulate a combined metadata commit containing both the revocation
	// and a newer import checkpoint. A restart must recover both mirrors
	// from the same SQL generation, not just the archive ACL.
	imp, ok := imports[cliRehearsalImportID]
	if !ok || imp.State != "done" || imp.Scanned != 1 || imp.Skipped != 1 || imp.Queued != 0 {
		t.Fatal("missing committed import fixture")
	}
	imp.Scanned, imp.Skipped = 2, 2
	imp.NextOffset = "recovered-checkpoint"
	imp.UpdatedAt = job.UpdatedAt
	imports[imp.ID] = imp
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
	secondBundle := filepath.Join(scratch, "second-cutover")
	secondRollback := filepath.Join(scratch, "second-rollback")
	run(0, "--data-dir", source, "--pin-json-backend")
	run(0, "--data-dir", source, "--prepare-sqlite-bundle-dir", original)
	run(0, "--verify-backup-dir", filepath.Join(original, "metadata"))
	run(0, "--verify-full-snapshot-dir", filepath.Join(original, "full"))
	run(0, "--restore-full-snapshot-dir", filepath.Join(original, "full"), "--restore-to", root)
	run(1, "--restore-full-snapshot-dir", filepath.Join(original, "full"), "--restore-to", root)
	t.Log("1/7: original recovery bundle verified and restored to a new directory")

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
	assertImport := func(app *App, scanned int, offset, title string) AuthorImport {
		t.Helper()
		for _, imp := range app.store.importsFor(job.OwnerID) {
			if imp.ID != cliRehearsalImportID {
				continue
			}
			if imp.State != "done" || imp.Scanned != scanned || imp.Skipped != scanned ||
				imp.Queued != 0 || imp.NextOffset != offset || imp.Title != title || imp.Author != job.Author {
				t.Fatalf("wrong import generation: %+v", imp)
			}
			return imp
		}
		t.Fatal("missing import checkpoint")
		return AuthorImport{}
	}
	app := open(true)
	owner := testLogin(t, app, "admin", "strong-password-123")
	alice := testMember(t, app, "rehearsalalice")
	bob := testMember(t, app, "rehearsalbob")
	testArchiveResponse(t, app, owner, "POST", api+"/shares", `{"username":"rehearsalalice"}`, 200)
	assertAccess(app, owner, true)
	assertAccess(app, alice, true)
	assertAccess(app, bob, false)
	// A real duplicate-only discovery page writes an import checkpoint
	// without scheduling any background network access.
	now := time.Now().UTC()
	imp := AuthorImport{ID: cliRehearsalImportID, OwnerID: job.OwnerID, Author: job.Author,
		Title: "SQLite import", State: "running", CreatedAt: now, UpdatedAt: now}
	if added, err := app.store.createImports([]AuthorImport{imp}); err != nil || len(added) != 1 {
		t.Fatalf("create import fixture: %v", err)
	}
	feed := boosty.FeedResult{Posts: []boosty.FeedPost{{ID: job.PostID, HasAccess: true}}}
	if next, ids, err := app.store.commitImportPage(imp, feed, 100, false); err != nil || len(ids) != 0 || next.State != "done" {
		t.Fatalf("duplicate-only SQL import: %+v %v", next, err)
	}
	assertImport(app, 1, "", "SQLite import")
	run(1, "--data-dir", root, "--full-snapshot-dir", filepath.Join(scratch, "busy"))
	app.Close()
	t.Log("2/7: SQLite activated, grants enforced, busy offline snapshot refused")

	crash("TestSQLiteCLIRehearsalCrashWorker", "BD_TEST_CLI_REHEARSAL_CRASH=1",
		"BD_TEST_CLI_REHEARSAL_ROOT="+root, "BD_TEST_CLI_REHEARSAL_JOB="+job.ID)
	if _, err := os.Lstat(filepath.Join(root, sqlitePrimaryTransactionName)); err != nil {
		t.Fatal("missing durable commit intent", err)
	}
	mirrors, err := sqliteShadowReadJobs(filepath.Join(root, "jobs.json"))
	if err != nil || len(mirrors[job.ID].SharedWith) != 1 {
		t.Fatal("crash did not leave old JSON mirror", err)
	}
	oldImports, err := sqliteShadowReadImports(filepath.Join(root, "imports.json"))
	if err != nil || oldImports[cliRehearsalImportID].Scanned != 1 || oldImports[cliRehearsalImportID].NextOffset != "" {
		t.Fatal("crash did not leave old import mirror", err)
	}
	app = open(true)
	assertImport(app, 2, "recovered-checkpoint", "SQLite import")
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
	t.Log("3/7: startup recovered committed ACL and import checkpoint after SIGKILL")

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
		if i == 0 {
			updated := assertImport(app, 2, "recovered-checkpoint", "SQLite import")
			updated.Title = "JSON import after rollback"
			if err := app.store.updateImport(updated); err != nil {
				t.Fatal("JSON import update after rollback", err)
			}
		} else {
			assertImport(app, 2, "recovered-checkpoint", "JSON import after rollback")
		}
		app.Close()
	}
	t.Log("4/7: interrupted rollback recovered twice; JSON retained grants and import writes")

	// Modify ACLs and metadata while JSON is authoritative. The retired
	// database deliberately contains the old grant and import checkpoint.
	app = open(false)
	owner = testLogin(t, app, "admin", "strong-password-123")
	alice = testLogin(t, app, "rehearsalalice", "strong-user-password-123")
	bob = testLogin(t, app, "rehearsalbob", "strong-user-password-123")
	testArchiveResponse(t, app, owner, "DELETE", api+"/shares", `{"username":"rehearsalbob"}`, 200)
	assertAccess(app, alice, false)
	assertAccess(app, bob, false)
	updatedJob, ok := app.store.get(job.ID)
	if !ok {
		t.Fatal("archive missing after rollback")
	}
	updatedJob.Title = "Updated in JSON before second migration"
	if err := app.store.upsert(updatedJob); err != nil {
		t.Fatal(err)
	}
	app.Close()

	// A new export, not the retired SQL file, is required for reactivation.
	if _, err := os.Lstat(filepath.Join(root, "metadata.db")); !os.IsNotExist(err) {
		t.Fatal("retired database still active", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	out, err := exec.CommandContext(ctx, "python3", "../../tools/sqlite_migrate.py", "--data-dir", root,
		"--output", filepath.Join(root, "metadata.db")).CombinedOutput()
	cancel()
	if err != nil {
		t.Fatalf("fresh SQL export: %v: %s", err, out)
	}
	run(1, "--data-dir", root, "--activate-sqlite-primary", "--confirm-experimental-sqlite", "--recovery-dir", backup, "--cutover-full-snapshot-dir", full)
	if mode, err := readSQLiteBackendSelection(root); err != nil || mode != "json" {
		t.Fatal("stale recovery points changed backend", mode, err)
	}
	run(0, "--data-dir", root, "--prepare-sqlite-bundle-dir", secondBundle)
	secondBackup, secondFull := filepath.Join(secondBundle, "metadata"), filepath.Join(secondBundle, "full")
	run(0, "--data-dir", root, "--cutover-preflight", "--recovery-dir", secondBackup, "--cutover-full-snapshot-dir", secondFull)
	run(0, "--data-dir", root, "--activate-sqlite-primary", "--confirm-experimental-sqlite", "--recovery-dir", secondBackup, "--cutover-full-snapshot-dir", secondFull)
	t.Setenv("BD_SQLITE_PRIMARY", "1")
	for i := 0; i < 2; i++ {
		app = open(true)
		owner = testLogin(t, app, "admin", "strong-password-123")
		alice = testLogin(t, app, "rehearsalalice", "strong-user-password-123")
		bob = testLogin(t, app, "rehearsalbob", "strong-user-password-123")
		assertAccess(app, owner, true)
		assertAccess(app, bob, false)
		assertAccess(app, alice, i == 1)
		got, ok := app.store.get(job.ID)
		if !ok || got.Title != updatedJob.Title {
			t.Fatal("fresh export lost JSON archive metadata")
		}
		if i == 0 {
			updated := assertImport(app, 2, "recovered-checkpoint", "JSON import after rollback")
			updated.Title = "Second SQLite generation"
			if err := app.store.updateImport(updated); err != nil {
				t.Fatal(err)
			}
			testArchiveResponse(t, app, owner, "POST", api+"/shares", `{"username":"rehearsalalice"}`, 200)
			assertAccess(app, alice, true)
		} else {
			assertImport(app, 2, "recovered-checkpoint", "Second SQLite generation")
		}
		app.Close()
	}
	t.Log("5/7: fresh export reactivated SQLite with current JSON ACLs and import metadata")

	run(0, "--data-dir", root, "--full-snapshot-dir", secondRollback)
	secondHash, _, err := backupFileDigest(root, "metadata.db")
	if err != nil || secondHash == hash {
		t.Fatal("second SQL generation was not distinct", err)
	}
	run(0, "--data-dir", root, "--rollback-sqlite-to-json", "--rollback-full-snapshot-dir", secondRollback)
	t.Setenv("BD_SQLITE_PRIMARY", "0")
	app = open(false)
	owner = testLogin(t, app, "admin", "strong-password-123")
	alice = testLogin(t, app, "rehearsalalice", "strong-user-password-123")
	bob = testLogin(t, app, "rehearsalbob", "strong-user-password-123")
	assertAccess(app, owner, true)
	assertAccess(app, alice, true)
	assertAccess(app, bob, false)
	assertImport(app, 2, "recovered-checkpoint", "Second SQLite generation")
	got, ok := app.store.get(job.ID)
	if !ok || got.Title != updatedJob.Title {
		t.Fatal("second rollback lost archive metadata")
	}
	app.Close()
	for _, digest := range []string{hash, secondHash} {
		actual, _, err := backupFileDigest(root, "metadata.retired-"+digest+".db")
		if err != nil || actual != digest {
			t.Fatal("retired SQL generation was modified", err)
		}
	}
	t.Log("6/7: second rollback preserved both retired databases and latest ACLs")

	for _, dir := range []string{filepath.Join(original, "full"), full, rollback, secondFull, secondRollback} {
		run(0, "--verify-full-snapshot-dir", dir)
	}
	for _, dir := range []string{filepath.Join(original, "metadata"), backup, secondBackup} {
		run(0, "--verify-backup-dir", dir)
	}
	run(0, "--data-dir", source, "--cutover-preflight", "--recovery-dir", filepath.Join(original, "metadata"),
		"--cutover-full-snapshot-dir", filepath.Join(original, "full"))
	if mode, err := readSQLiteBackendSelection(source); err != nil || mode != "json" {
		t.Fatal("original fixture changed backend", mode, err)
	}
	t.Log("7/7: all backups verified; source data and backend unchanged")

	// Run the real operator tool against the verified original snapshot.
	// The workspace is separate from both the source and prior rehearsal.
	pilotWorkspace := filepath.Join(scratch, "operator-pilot")
	ctx, cancel = context.WithTimeout(context.Background(), 90*time.Second)
	out, err = exec.CommandContext(ctx, "python3", "../../tools/sqlite_pilot.py",
		"--snapshot", filepath.Join(original, "full"), "--workspace", pilotWorkspace,
		"--binary", binary, "--timeout", "30").CombinedOutput()
	cancel()
	if err != nil {
		t.Fatalf("operator pilot: %v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(pilotWorkspace, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var report struct {
		Status           string `json:"status"`
		LiveVPSConfirmed bool   `json:"live_vps_confirmed"`
		Steps            []struct {
			Status string `json:"status"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(raw, &report); err != nil || report.Status != "ok" || report.LiveVPSConfirmed || len(report.Steps) != 11 {
		t.Fatalf("invalid operator pilot report: %s (%v)", raw, err)
	}
	for _, step := range report.Steps {
		if step.Status != "ok" {
			t.Fatal("operator pilot reported incomplete step")
		}
	}
	// Existing workspaces and paths within the input snapshot are refused.
	for _, path := range []string{pilotWorkspace, filepath.Join(original, "full", "forbidden")} {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, "python3", "../../tools/sqlite_pilot.py",
			"--snapshot", filepath.Join(original, "full"), "--workspace", path, "--binary", binary)
		err := cmd.Run()
		cancel()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatal("operator pilot accepted an unsafe workspace", err)
		}
	}
	run(0, "--verify-full-snapshot-dir", filepath.Join(original, "full"))
	t.Log("operator pilot: detached roundtrip and unsafe workspace rejection verified")
}
