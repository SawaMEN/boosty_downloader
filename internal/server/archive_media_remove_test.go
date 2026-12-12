package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestArchiveMediaRemovalSelection(t *testing.T) {
	man := ArchiveManifest{Assets: []ArchiveAsset{
		{Filename: "clip.mp4", Type: "ok_video"},
		{Filename: "derived.mp4", Type: "transcoded_video", SourceFile: "clip.mp4"},
		{Filename: "cover.jpg", Type: "image"},
	}}
	keep, removed, err := selectArchiveMediaRemoval(man, []string{"clip.mp4"})
	if err != nil || len(keep) != 1 || keep[0].Filename != "cover.jpg" || len(removed) != 2 {
		t.Fatalf("wrong selection: %v %v %v", keep, removed, err)
	}
	for _, names := range [][]string{nil, {"../clip.mp4"}, {"clip.mp4", "clip.mp4"}, {"unknown"}} {
		if _, _, err := selectArchiveMediaRemoval(man, names); err == nil {
			t.Fatalf("accepted invalid selection %v", names)
		}
	}
}

func TestArchiveMediaRemovalKeepsPreviousRevision(t *testing.T) {
	app, owner, clip, path, man := hashedZIPFixture(t, []byte("fixture"))
	base := filepath.Dir(filepath.Dir(clip))
	id := strings.Repeat("e", 24)
	job, _ := app.store.get(id)
	job.DoneFiles, job.TotalFiles = 1, 1
	job.ArchiveUpdatedAt = man.CapturedAt
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "post.json"), []byte(`{"id":"hashed-media","hasAccess":true,"title":"Hashed media","data":[{"type":"text","content":"Preserve text"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"files": []string{"video.bin"}, "capturedAt": man.CapturedAt})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.TrimSuffix(path, "/zip") + "/files/remove"
	raw := policyRequest(t, app, owner, "POST", endpoint, string(body), http.StatusOK)
	var result struct {
		Removed  int    `json:"removed"`
		Revision string `json:"revision"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Removed != 1 || !validRevisionID(result.Revision) {
		t.Fatalf("invalid result: %s", raw)
	}
	if _, err := os.Stat(clip); !os.IsNotExist(err) {
		t.Fatal("removed media still in live archive")
	}
	old := filepath.Join(app.store.revisionsDir(job), result.Revision, "media", "video.bin")
	if data, err := os.ReadFile(old); err != nil || string(data) != "fixture" {
		t.Fatal("previous revision lost")
	}
	_, actual, err := readArchiveManifestNoFollow(base)
	if err != nil || len(actual.Assets) != 0 || actual.CapturedAt.Equal(man.CapturedAt) {
		t.Fatal("manifest not updated")
	}
	if data, err := os.ReadFile(filepath.Join(base, "index.html")); err != nil || !strings.Contains(string(data), "Preserve text") {
		t.Fatal("post text not preserved")
	}
	if current, ok := app.store.get(id); !ok || current.State != "partial" || current.DoneFiles != 0 || current.TotalFiles != 1 {
		t.Fatalf("incorrect final job: %+v", current)
	}
	policyRequest(t, app, owner, "POST", endpoint, string(body), http.StatusConflict)
}

func TestArchiveMediaPermanentExclusionUsesStableIdentity(t *testing.T) {
	app, owner, clip, path, man := hashedZIPFixture(t, []byte("fixture"))
	base := filepath.Dir(filepath.Dir(clip))
	id := strings.Repeat("e", 24)
	job, _ := app.store.get(id)
	job.IncludeFiles = true
	job.DoneFiles, job.TotalFiles = 1, 1
	job.ArchiveUpdatedAt = man.CapturedAt
	if err := app.store.upsert(job); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"id":"hashed-media","hasAccess":true,"title":"Hashed media","data":[{"type":"file","id":"video","title":"attachment.bin","url":"https://cdn.example/old"}]}`)
	if err := os.WriteFile(filepath.Join(base, "post.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"files": []string{"video.bin"}, "capturedAt": man.CapturedAt, "exclude": true})
	if err != nil {
		t.Fatal(err)
	}
	endpoint := strings.TrimSuffix(path, "/zip") + "/files/remove"
	policyRequest(t, app, owner, "POST", endpoint, string(body), http.StatusOK)
	current, ok := app.store.get(id)
	media := boosty.Media{ID: "video", Type: "file", Title: "renamed.bin", URL: "https://cdn.example/new"}
	key := mediaSelectionKeys([]boosty.Media{media})[0]
	if !ok || len(current.ExcludedMedia) != 1 || current.ExcludedMedia[0] != key ||
		archiveIncludesMedia(current, media, key) || current.TotalFiles != 0 || current.State != "done" {
		t.Fatalf("permanent exclusion not committed: %+v", current)
	}
}

func TestArchiveMediaExclusionRejectsAmbiguousIdentity(t *testing.T) {
	post := &boosty.Post{Data: []json.RawMessage{
		json.RawMessage(`{"type":"image","id":"a","url":"https://cdn.example/1"}`),
		json.RawMessage(`{"type":"image","id":"a","url":"https://cdn.example/2"}`),
	}}
	if _, err := archiveMediaExclusionKeys(post, []ArchiveAsset{{Filename: "a.jpg", Type: "image"}}); err == nil {
		t.Fatal("ambiguous source identity was excluded")
	}
	if _, err := archiveMediaExclusionKeys(post, []ArchiveAsset{{Filename: "encoded.mp4", Type: "transcoded_video", SourceFile: "original.mp4"}}); err == nil {
		t.Fatal("derived-only file was permanently excluded")
	}
}
