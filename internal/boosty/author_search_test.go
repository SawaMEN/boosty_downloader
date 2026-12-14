package boosty

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSearchAuthorsReadsPublicProfilesWithoutExposingCDNLinks(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/search/blog/" || r.URL.Query().Get("search_query") != "Музыка & звук" ||
			r.URL.Query().Get("limit") != "20" {
			t.Errorf("unexpected author search: %s", r.URL)
		}
		_, _ = w.Write([]byte(`{"data":{"searchBlogs":[
			{"blog":{"blogUrl":"sound","title":"Музыка","owner":{"avatarUrl":"https://example.test/avatar.jpg?token=private","hasAvatar":true}}},
			{"blog":{"blogUrl":"Sound","title":"Дубликат"}},
			{"blog":{"blogUrl":"../not-a-blog"}}
		]}}`))
	}))
	defer api.Close()
	client := New(Tokens{}, nil)
	client.api, client.apiBase = api.Client(), api.URL
	authors, err := client.SearchAuthors(context.Background(), " Музыка & звук ")
	if err != nil || len(authors) != 1 || authors[0].Blog != "sound" || authors[0].AvatarURL == "" {
		t.Fatalf("unexpected authors: %+v, %v", authors, err)
	}
	raw, err := json.Marshal(authors)
	if err != nil || strings.Contains(string(raw), "token=private") {
		t.Fatalf("exposed remote image data: %s, %v", raw, err)
	}
}
