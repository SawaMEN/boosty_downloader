package server

import (
	"strings"
	"testing"
)

func TestSixCharacterPasswordPolicy(t *testing.T) {
	for _, password := range []string{"abc12", "абвгд", strings.Repeat("x", 1025)} {
		if err := validateNewPassword(password); err == nil {
			t.Fatal("invalid password accepted")
		}
	}
	for _, password := range []string{"abc123", "абвгде"} {
		if err := validateNewPassword(password); err != nil {
			t.Fatal("six-character password rejected", err)
		}
	}
	root := t.TempDir()
	a, err := newAccounts(root, "admin", "T3st!a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.authenticate("admin", "T3st!a", "admin-peer"); err != nil {
		t.Fatal("six-character administrator login rejected", err)
	}
	if err := a.setRegistration(true); err != nil {
		t.Fatal(err)
	}
	if _, err := a.register("member", "abc123"); err != nil {
		t.Fatal("six-character registration rejected", err)
	}
	if _, err := a.authenticate("member", "abc123", "member-peer"); err != nil {
		t.Fatal("six-character member login rejected", err)
	}
	if err := ResetAdminPassword(root, "admin", "T3st!a", "N3w!ab"); err != nil {
		t.Fatal("six-character reset rejected", err)
	}
	reloaded, err := newAccounts(root, "admin", "T3st!a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.authenticate("admin", "N3w!ab", "admin-peer"); err != nil {
		t.Fatal("reset password rejected", err)
	}
}
