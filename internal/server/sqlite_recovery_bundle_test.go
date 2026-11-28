package server

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestSQLiteRecoveryBundlePreparesWithoutActivating(t *testing.T) {
	cfg, _, _ := sqlActivationFixture(t)
	root := cfg.DataDir
	dest := filepath.Join(t.TempDir(), "bundle")
	before, err := os.ReadFile(filepath.Join(root, sqliteBackendSelectionName))
	if err != nil {
		t.Fatal(err)
	}
	if err := PrepareSQLiteRecoveryBundle(root, dest); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(filepath.Join(root, sqliteBackendSelectionName))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("bundle changed backend selection", err)
	}
	backup, full := filepath.Join(dest, "metadata"), filepath.Join(dest, "full")
	if err := VerifySQLiteCutoverFullPreflight(root, backup, full); err != nil {
		t.Fatal(err)
	}
	if err := PrepareSQLiteRecoveryBundle(root, dest); err == nil {
		t.Fatal("existing bundle overwritten")
	}
	if err := VerifyFullDataSnapshot(full); err != nil {
		t.Fatal("existing full snapshot changed", err)
	}
	if err := os.WriteFile(filepath.Join(root, "later-private-file"), []byte("later"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := VerifySQLiteCutoverFullPreflight(root, backup, full); err == nil {
		t.Fatal("stale bundle accepted")
	}
}

func TestSQLiteRecoveryBundleRejectsBusyAndOverlappingSource(t *testing.T) {
	cfg, _, _ := sqlActivationFixture(t)
	root := cfg.DataDir
	inside := filepath.Join(root, "bundle")
	if err := PrepareSQLiteRecoveryBundle(root, inside); err == nil {
		t.Fatal("bundle inside live source accepted")
	}
	if _, err := os.Lstat(inside); !os.IsNotExist(err) {
		t.Fatal("overlap created destination", err)
	}
	dest := filepath.Join(t.TempDir(), "bundle")
	lock, err := lockDataDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := PrepareSQLiteRecoveryBundle(root, dest); err == nil {
		t.Fatal("busy source accepted")
	}
	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Fatal("busy source created destination", err)
	}
}

// The same advisory lock must remain held after each snapshot and be released
// only after the final preflight (or an interrupted bundle).
func TestSQLiteRecoveryBundleHoldsLockAcrossPhases(t *testing.T) {
	cfg, _, _ := sqlActivationFixture(t)
	root := cfg.DataDir
	dest := filepath.Join(t.TempDir(), "bundle")
	var phases []string
	err := prepareSQLiteRecoveryBundle(root, dest, func(phase string) error {
		phases = append(phases, phase)
		lock, err := lockDataDirectory(root)
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			t.Fatalf("lock not held at %s: %v", phase, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(phases) != 2 || phases[0] != "metadata" || phases[1] != "full" {
		t.Fatalf("unexpected snapshot phases: %v", phases)
	}
	lock, err := lockDataDirectory(root)
	if err != nil {
		t.Fatal("lock not released after bundle", err)
	}
	lock.Close()
}

func TestSQLiteRecoveryBundleReleasesLockOnFailure(t *testing.T) {
	cfg, _, _ := sqlActivationFixture(t)
	root := cfg.DataDir
	dest := filepath.Join(t.TempDir(), "bundle")
	interrupted := errors.New("interrupted after metadata")
	err := prepareSQLiteRecoveryBundle(root, dest, func(phase string) error {
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal("expected interrupted bundle", err)
	}
	if err := VerifySQLiteMetadataBackup(filepath.Join(dest, "metadata")); err != nil {
		t.Fatal("completed metadata backup not retained", err)
	}
	if _, err := os.Lstat(filepath.Join(dest, "full")); !os.IsNotExist(err) {
		t.Fatal("unexpected full snapshot", err)
	}
	lock, err := lockDataDirectory(root)
	if err != nil {
		t.Fatal("lock not released on error", err)
	}
	lock.Close()
}
