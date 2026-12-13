package server

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestAuthorAvatarCacheDownloadsOnceAndKeepsViewerScope(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "avatars")
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	var fetched atomic.Int32
	fetch := func(_ context.Context, raw, _, _ string) (*http.Response, error) {
		fetched.Add(1)
		body := pngData.Bytes()
		if raw == "https://cdn.example.org/not-an-image" {
			body = []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	}
	const remote = "https://cdn.example.org/avatar.png?token=private"
	key := authorAvatarKey{"first", "artist"}
	var cache authorAvatarCache
	if link := cache.address(key.owner, "Artist", remote); len(link) != len("/api/author-avatar/artist?v=")+16 {
		t.Fatalf("expected a local avatar URL, got %q", link)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got := cache.image(context.Background(), dir, key, fetch)
			if !bytes.Equal(got, pngData.Bytes()) {
				t.Error("registered author's image did not load")
			}
		}()
	}
	wg.Wait()
	if got := cache.image(context.Background(), dir, authorAvatarKey{"second", key.blog}, fetch); got != nil {
		t.Fatal("a different viewer resolved an unregistered author")
	}
	var restarted authorAvatarCache
	restarted.address(key.owner, key.blog, remote)
	if !bytes.Equal(restarted.image(context.Background(), dir, key, fetch), pngData.Bytes()) || fetched.Load() != 1 {
		t.Fatalf("avatar should be reused after a restart, downloads %d", fetched.Load())
	}
	cache.address(key.owner, key.blog, "https://cdn.example.org/not-an-image")
	if got := cache.image(context.Background(), dir, key, fetch); got != nil {
		t.Fatal("the avatar endpoint accepted an active document")
	}
}
