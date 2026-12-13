package server

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestPostBlockOrderAndOfflineMedia(t *testing.T) {
	post := &boosty.Post{Data: []json.RawMessage{
		json.RawMessage(`{"type":"header","content":"Первый заголовок"}`),
		json.RawMessage(`{"type":"text","content":"Вступление"}`),
		json.RawMessage(`{"type":"image","id":"cover","title":"Обложка","url":"https://cdn.example/private?token=SECRET_CDN_TOKEN"}`),
		json.RawMessage(`{"type":"text","content":"После изображения"}`),
		json.RawMessage(`{"type":"ok_video","id":"clip","title":"Видео","playerUrls":[{"type":"full_hd","url":"https://cdn.example/video?token=SECRET_CDN_TOKEN"}]}`),
		json.RawMessage(`{"type":"file","id":"doc","title":"report.pdf"}`),
		json.RawMessage(`{"type":"list","content":"Первый пункт"}`),
	}}
	blocks := postContentBlocks(post)
	want := []string{"header", "text", "image", "text", "ok_video", "file", "list"}
	if len(blocks) != len(want) {
		t.Fatalf("unexpected number of blocks: %d", len(blocks))
	}
	for i, kind := range want {
		if blocks[i].Type != kind {
			t.Fatalf("block %d got %s, want %s", i, blocks[i].Type, kind)
		}
	}
	if blocks[2].Index != 0 || blocks[4].Index != 1 || blocks[5].Index != 2 {
		t.Fatal("media indices lost original order")
	}
	// The zero index is required on the wire, including when a post only
	// has a single attachment.
	wire, err := json.Marshal(blocks[2])
	if err != nil || !bytes.Contains(wire, []byte(`"index":0`)) {
		t.Fatalf("first media index missing from post JSON: %s (%v)", wire, err)
	}
	assets := []ArchiveAsset{
		{Type: "image", Filename: "cover.jpg", Title: "Обложка"},
		{Type: "ok_video", Filename: "clip.mp4", Title: "Видео"},
	}
	offline := archiveContentBlocks(post, assets)
	if !offline[5].Missing || offline[5].Asset != nil {
		t.Fatal("excluded attachment must be marked missing")
	}
	var out bytes.Buffer
	if err := pageTemplate.Execute(&out, renderData{ArchiveManifest: ArchiveManifest{Title: "Тест", CapturedAt: time.Now()}, Blocks: offline}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	previous := -1
	for _, part := range []string{"Первый заголовок", "Вступление", "cover.jpg", "После изображения", "clip.mp4", "Медиа не сохранено в этой копии", "Первый пункт"} {
		position := strings.Index(html, part)
		if position <= previous {
			t.Fatalf("out of order: %s", part)
		}
		previous = position
	}
	if strings.Contains(html, "SECRET_CDN_TOKEN") {
		t.Fatal("signed CDN URL exposed in archive")
	}
}

func TestArchivedBlocksEscapeUntrustedText(t *testing.T) {
	post := &boosty.Post{Data: []json.RawMessage{
		json.RawMessage(`{"type":"header","content":"<script>alert(1)</script>"}`),
		json.RawMessage(`{"type":"image","id":"bad","title":"<img src=x onerror=alert(1)>"}`),
	}}
	var out bytes.Buffer
	if err := pageTemplate.Execute(&out, renderData{Blocks: archiveContentBlocks(post, nil)}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "<script>") || strings.Contains(out.String(), "<img src=x") {
		t.Fatal("HTML injection")
	}
}

func TestMalformedMediaDoesNotShiftFollowingBlockIndices(t *testing.T) {
	post := &boosty.Post{Data: []json.RawMessage{
		json.RawMessage(`{"type":"image","id":"broken","size":"not-a-number"}`),
		json.RawMessage(`{"type":"image","id":"valid","title":"First"}`),
		json.RawMessage(`{"type":"ok_video","id":"broken-video","playerUrls":"invalid"}`),
		json.RawMessage(`{"type":"audio_file","id":"audio","title":"Second"}`),
		json.RawMessage(`{"type":"file","id":"bad-size","size":-1}`),
		json.RawMessage(`{"type":"file","id":"doc","title":"report.pdf"}`),
	}}
	media := boosty.ExtractMedia(post)
	blocks := postContentBlocks(post)
	if len(media) != 3 || len(blocks) != 6 {
		t.Fatalf("unexpected inventory: %d media, %d blocks", len(media), len(blocks))
	}
	for i := range media {
		if blocks[2*i].Type != "unsupported" || blocks[2*i].Digest == "" ||
			blocks[2*i+1].Index != i || blocks[2*i+1].Type != media[i].Type {
			t.Fatalf("source block/media mismatch: %+v", blocks)
		}
	}
	offline := archiveContentBlocks(post, []ArchiveAsset{
		{Type: "image", Filename: "valid.jpg"},
		{Type: "audio_file", Filename: "audio.mp3"},
		{Type: "file", Filename: "doc.pdf"},
	})
	for i := range media {
		if offline[2*i+1].Missing || offline[2*i+1].Asset == nil {
			t.Fatalf("valid media lost at index %d", i)
		}
	}
	var man ArchiveManifest
	recordUnsupportedPostBlocks(&man, offline)
	if len(man.Failures) != 1 || !strings.Contains(man.Failures[0], "3;") {
		t.Fatalf("malformed blocks not reported: %+v", man.Failures)
	}
}

func TestArchiveMediaFilenameCollisionsNeverReuseAnAsset(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first string
		last  string
		file  string
	}{
		{name: "same ID", first: `{"type":"image","id":"same"}`, last: `{"type":"image","id":"same"}`, file: "same.jpg"},
		{name: "sanitized ID", first: `{"type":"image","id":"a.b"}`, last: `{"type":"image","id":"ab"}`, file: "ab.jpg"},
		{name: "fallback ID", first: `{"type":"image"}`, last: `{"type":"image","id":"0"}`, file: "0.jpg"},
		{name: "different media types", first: `{"type":"image","id":"same"}`, last: `{"type":"file","id":"same","title":"attachment.jpg"}`, file: "same.jpg"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			post := &boosty.Post{Data: []json.RawMessage{
				json.RawMessage(tc.first), json.RawMessage(tc.last),
				json.RawMessage(`{"type":"image","id":"other"}`),
			}}
			conflicts := archiveMediaConflicts(boosty.ExtractMedia(post))
			if !conflicts[tc.file] || conflicts["other.jpg"] {
				t.Fatalf("wrong collision inventory: %+v", conflicts)
			}
			blocks := archiveContentBlocks(post, []ArchiveAsset{
				{Type: "image", Filename: tc.file},
				{Type: "image", Filename: "other.jpg"},
			})
			if len(blocks) != 3 || !blocks[0].Missing || !blocks[1].Missing ||
				blocks[0].Asset != nil || blocks[1].Asset != nil ||
				blocks[2].Missing || blocks[2].Asset == nil {
				t.Fatalf("ambiguous local asset reused: %+v", blocks)
			}
		})
	}
}
