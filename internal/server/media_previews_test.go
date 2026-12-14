package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestMediaPreviewServesCachedImageWithoutUpstreamRequests(t *testing.T) {
	a := &App{}
	client := boosty.New(boosty.Tokens{}, nil)
	key := newPreviewKey(client, client.CredentialGeneration(), "Creator", "post", 0)
	const address = "https://cdn.example.test/preview"
	a.previews.remember(key, address)
	a.previews.store(key, address, "image/png", []byte("fixture"))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	res := httptest.NewRecorder()
	a.serveMediaPreview(res, req, client, "creator", "post", 0)
	if res.Code != 200 || res.Body.String() != "fixture" || res.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("cached preview response: %d %v %q", res.Code, res.Header(), res.Body)
	}
	other := boosty.New(boosty.Tokens{}, nil)
	if entry := a.previews.get(newPreviewKey(other, 0, "creator", "post", 0)); entry.address != "" {
		t.Fatal("preview was shared with another client")
	}
	if err := client.SetTokens(boosty.Tokens{AccessToken: "fixture"}); err != nil {
		t.Fatal(err)
	}
	if entry := a.previews.get(newPreviewKey(client, client.CredentialGeneration(), "creator", "post", 0)); entry.address != "" {
		t.Fatal("preview survived a credential change")
	}
	entry := a.previews.entries[key]
	entry.expires = time.Now().Add(-time.Second)
	a.previews.entries[key] = entry
	if expired := a.previews.get(key); expired.address != "" || a.previews.bytes != 0 {
		t.Fatal("expired preview remained accessible")
	}
}

func TestMediaPreviewAcceptsGenericImageAndRejectsDocuments(t *testing.T) {
	for _, sample := range []struct {
		body, want string
	}{
		{"\x89PNG\r\n\x1a\n", "image/png"},
		{"<html>expired</html>", ""},
	} {
		contentType, _, err := fetchPreview(context.Background(), func(context.Context, string, string, string) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/octet-stream"}},
				Body: io.NopCloser(strings.NewReader(sample.body))}, nil
		}, "https://cdn.example.test/preview")
		if contentType != sample.want || (err != nil) != (sample.want == "") {
			t.Fatalf("preview content type: %q, error: %v", contentType, err)
		}
	}
}
