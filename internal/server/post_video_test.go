package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestPostVideoChaptersAndArchivePlayback(t *testing.T) {
	post := &boosty.Post{ID: "post", Data: []json.RawMessage{
		json.RawMessage(`{"type":"ok_video","id":"first","duration":180,"title":"Video"}`),
		json.RawMessage(`{"type":"link","content":"0:05","url":"https://boosty.to/creator/posts/post?t=5&tmid=first"}`),
		json.RawMessage(`{"type":"text","content":" — Начало","modificator":"BLOCK_END"}`),
		json.RawMessage(`{"type":"text","content":"1:05 — <Тест>\n3:30 — Вне ролика","modificator":"BLOCK_END"}`),
		json.RawMessage(`{"type":"link","content":"Внешняя","url":"https://example.com/creator/posts/post?t=7&tmid=first"}`),
		json.RawMessage(`{"type":"link","content":"Другая","url":"https://boosty.to/creator/posts/other?t=8&tmid=first"}`),
		json.RawMessage(`{"type":"link","content":"Неизвестный ролик","url":"https://boosty.to/creator/posts/post?t=9&tmid=missing"}`),
	}}
	post.User.BlogURL = "creator"
	media := boosty.ExtractMedia(post)
	blocks := postContentBlocks(post)
	chapters := postVideoChapters(blocks, media)
	want := []videoChapter{{Seconds: 5, Title: "Начало"}, {Seconds: 65, Title: "<Тест>"}}
	if !reflect.DeepEqual(chapters[0], want) {
		t.Fatalf("chapters = %#v, want %#v", chapters, want)
	}
	if got := blocks[1].Runs[0].Seek; got == nil || got.Seconds != 5 || got.Index != 0 {
		t.Fatalf("missing valid inline seek: %#v", got)
	}
	for _, run := range blocks[len(blocks)-1].Runs {
		if run.Seek != nil {
			t.Fatalf("foreign timecode exposed: %#v", run)
		}
	}
	original := boosty.MediaName(media[0], 0)
	alternatives := []ArchiveAsset{
		{Filename: original, Type: "ok_video", SHA256: "source"},
		{Filename: original + ".h264.mp4", Type: "transcoded_video", SourceFile: original, SourceSHA256: "source"},
		{Filename: "wrong.mp4", Type: "transcoded_video", SourceFile: original, SourceSHA256: "different"},
	}
	var html bytes.Buffer
	if err := pageTemplate.Execute(&html, renderData{Blocks: archiveContentBlocks(post, alternatives)}); err != nil {
		t.Fatal(err)
	}
	page := html.String()
	for _, expected := range []string{
		`data-seek-index="0" data-seek-time="5"`,
		`data-seek-index="0" data-seek-time="65"`,
		`value="media/` + original + `"`,
		`value="media/` + original + `.h264.mp4" selected`,
		"&lt;Тест&gt;",
	} {
		if !strings.Contains(page, expected) {
			t.Errorf("missing %q", expected)
		}
	}
	if strings.Contains(page, "wrong.mp4") || strings.Contains(page, "id=\"plainText\"") {
		t.Fatal("an unrelated rendition or legacy switch was rendered")
	}
	_, script, ok := strings.Cut(page, "<script>")
	script, _, closed := strings.Cut(script, "</script>")
	digest := sha256.Sum256([]byte(script))
	if !ok || !closed || archivePlaybackCSP != "'sha256-"+base64.StdEncoding.EncodeToString(digest[:])+"'" {
		t.Fatal("the generated archive player does not match the CSP")
	}
	dir := t.TempDir()
	index := filepath.Join(dir, "index.html")
	if err := os.WriteFile(index, html.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	view := httptest.NewRecorder()
	serveArchiveRegular(view, httptest.NewRequest(http.MethodGet, "/index.html", nil), dir, "index.html")
	loader := `<script src="/ui/player.js?v=` + uiVersion + `" integrity="` + archivePlaybackIntegrity +
		`" data-orbita-integrity="` + orbitaPlayerIntegrity + `"></script>`
	if rendered := view.Body.String(); view.Code != 200 || len(rendered) != len(page) ||
		!strings.Contains(rendered, loader) || strings.Contains(rendered, script) {
		t.Fatal("the archived page did not use the current embedded player")
	}
	if snapshot, err := os.ReadFile(index); err != nil || !bytes.Equal(snapshot, html.Bytes()) {
		t.Fatalf("the portable snapshot was modified: %v", err)
	}
	file, err := os.Open(index)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	exported, err := io.ReadAll(portableArchiveIndex(file, int64(html.Len())))
	if err != nil || !bytes.Equal(exported, html.Bytes()) || !bytes.Contains(exported, []byte(`<style data-native-video-style>`)) {
		t.Fatal("export must retain the inline script and settings styles")
	}

	post.Data = append(post.Data, json.RawMessage(`{"type":"ok_video","id":"second","duration":90}`))
	chapters = postVideoChapters(postContentBlocks(post), boosty.ExtractMedia(post))
	if !reflect.DeepEqual(chapters[0], want[:1]) || len(chapters[1]) != 0 {
		t.Fatalf("unbound timecodes must not be assigned across videos: %#v", chapters)
	}
}

func TestOldArchiveViewDropsFormattingControlAndPreservesRanges(t *testing.T) {
	dir := t.TempDir()
	html := []byte("<html><main>")
	html = append(html, legacyArchiveFormatControl...)
	html = append(html, []byte("</main><p>Saved text</p></html>")...)
	if err := os.WriteFile(filepath.Join(dir, "index.html"), html, 0600); err != nil {
		t.Fatal(err)
	}
	view := func(method, byteRange string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/library/example/index.html", nil)
		r.Header.Set("Range", byteRange)
		serveArchiveRegular(w, r, dir, "index.html")
		return w
	}
	w := view(http.MethodGet, "")
	if w.Code != 200 || bytes.Contains(w.Body.Bytes(), legacyArchiveFormatControl) ||
		w.Body.Len() != len(html) || !bytes.Contains(w.Body.Bytes(), []byte("Saved text")) {
		t.Fatalf("unexpected archived page: %d %q", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "script-src "+archivePlaybackCSP) {
		t.Fatalf("archive CSP lacks its exact player hash: %s", csp)
	}
	part := view(http.MethodGet, "bytes=0-31")
	if part.Code != 206 || !bytes.Equal(part.Body.Bytes(), w.Body.Bytes()[:32]) {
		t.Fatalf("archive range differs: %d %q", part.Code, part.Body.String())
	}
}
