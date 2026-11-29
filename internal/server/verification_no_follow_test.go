package server

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestArchiveVerificationPinsManifestAndMediaDescriptors(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "library", "admin", "creator", "verified-post")
	media := filepath.Join(base, "media")
	if err := os.MkdirAll(media, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "index.html"), []byte("archive HTML"), 0600); err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(media, "clip.bin")
	data := []byte("saved-media-bytes")
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := os.WriteFile(clip, data, 0600); err != nil {
		t.Fatal(err)
	}
	manifest := ArchiveManifest{
		Title: "Verified post", Author: "creator", PostID: "verified-post",
		CapturedAt: time.Now().UTC(),
		Assets:     []ArchiveAsset{{Filename: "clip.bin", Type: "file", Size: int64(len(data)), SHA256: hash}},
	}
	manifestPath := filepath.Join(base, "manifest.json")
	writeManifest := func() {
		t.Helper()
		if err := writeJSON(manifestPath, manifest); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		got, err := verifyArchive(base)
		if err != nil {
			t.Fatalf("verification failed unexpectedly: %v", err)
		}
		if len(got.Items) != 1 || got.Items[0].State != want {
			t.Fatalf("state = %+v, want %s", got, want)
		}
		if got.Valid != (want == "verified") {
			t.Fatalf("valid flag inconsistent with %s: %+v", want, got)
		}
		switch want {
		case "verified":
			if got.Verified != 1 || got.Damaged != 0 || got.Missing != 0 || got.Unchecked != 0 {
				t.Fatalf("wrong verified counters: %+v", got)
			}
		case "damaged":
			if got.Damaged != 1 {
				t.Fatalf("wrong damaged counter: %+v", got)
			}
		case "missing":
			if got.Missing != 1 {
				t.Fatalf("wrong missing counter: %+v", got)
			}
		case "unchecked":
			if got.Unchecked != 1 {
				t.Fatalf("wrong unchecked counter: %+v", got)
			}
		}
	}
	writeManifest()
	check("verified")

	// A same-size byte mutation is always detected on the pinned handle.
	if err := os.WriteFile(clip, []byte("other-media-bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	check("damaged")
	if err := os.Remove(clip); err != nil {
		t.Fatal(err)
	}
	check("missing")

	// A symlink to another file must never be followed for SHA-256 hashing.
	private := filepath.Join(root, "private-token")
	if err := os.WriteFile(private, []byte("do-not-hash-this-private-token"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, clip); err != nil {
		t.Fatal(err)
	}
	check("damaged")
	if err := os.Remove(clip); err != nil {
		t.Fatal(err)
	}

	// An attacker-controlled FIFO must not hang the verification endpoint.
	if err := syscall.Mkfifo(clip, 0600); err != nil {
		t.Fatal(err)
	}
	check("damaged")
	if err := os.Remove(clip); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(clip, data, 0600); err != nil {
		t.Fatal(err)
	}
	manifest.Assets[0].SHA256 = ""
	writeManifest()
	check("unchecked")
	manifest.Assets[0].SHA256 = "bad-hex-digest"
	writeManifest()
	check("damaged")
	manifest.Assets[0].SHA256 = hash
	writeManifest()
	check("verified")

	// Reject symlinked parent directories as well as final media files.
	originalMediaDir := media + "-real"
	if err := os.Rename(media, originalMediaDir); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(originalMediaDir, media); err != nil {
		t.Fatal(err)
	}
	check("damaged")

	// A forged symlinked manifest must be rejected even when its target is
	// valid JSON that would otherwise pass the archive verifier.
	forged := filepath.Join(root, "private-manifest.json")
	if err := writeJSON(forged, manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(forged, manifestPath); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyArchive(base); err == nil {
		t.Fatal("verification followed a symlinked archive manifest")
	}
}

func TestArchiveVerificationRejectsIncompleteStructure(t *testing.T) {
	for _, mode := range []string{"complete", "missing HTML", "empty HTML", "symlink HTML", "duplicate media", "wrong post", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			media := filepath.Join(base, "media")
			if err := os.Mkdir(media, 0700); err != nil {
				t.Fatal(err)
			}
			data := []byte("media bytes")
			if err := os.WriteFile(filepath.Join(media, "clip.bin"), data, 0600); err != nil {
				t.Fatal(err)
			}
			man := ArchiveManifest{Author: "author", PostID: "post", Assets: []ArchiveAsset{{
				Filename: "clip.bin", Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
			}}}
			html := filepath.Join(base, "index.html")
			switch mode {
			case "missing HTML":
			case "empty HTML":
				if err := os.WriteFile(html, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "symlink HTML":
				if err := os.Symlink(filepath.Join(media, "clip.bin"), html); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(html, []byte("HTML"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "duplicate media" {
				man.Assets = append(man.Assets, man.Assets[0])
			}
			if mode == "wrong post" {
				man.PostID = "foreign"
			}
			if err := writeJSON(filepath.Join(base, "manifest.json"), man); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "canceled" {
				cancel()
			}
			got, err := verifyArchiveContext(ctx, base, "author", "post")
			if mode == "canceled" {
				if !errors.Is(err, context.Canceled) || got.Total != 0 {
					t.Fatalf("canceled verification returned results: %+v %v", got, err)
				}
				return
			}
			if mode == "wrong post" {
				if err == nil {
					t.Fatal("foreign manifest was accepted")
				}
				return
			}
			if err != nil || got.Valid != (mode == "complete") {
				t.Fatalf("wrong verification result: %+v %v", got, err)
			}
			wantHTML := "present"
			switch mode {
			case "missing HTML":
				wantHTML = "missing"
			case "empty HTML", "symlink HTML":
				wantHTML = "damaged"
			}
			if got.HTMLState != wantHTML {
				t.Fatalf("HTML state: %q, want %q", got.HTMLState, wantHTML)
			}
			if mode == "duplicate media" {
				if got.Damaged != 2 || got.Verified != 0 {
					t.Fatalf("ambiguous media counted as verified: %+v", got)
				}
			} else if got.Verified != 1 {
				t.Fatal("intact media was not verified")
			}
		})
	}
}
