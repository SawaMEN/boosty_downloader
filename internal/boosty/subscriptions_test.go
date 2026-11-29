package boosty

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestSubscriptionsPaginateAndFilter(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/user/subscriptions" || r.URL.Query().Get("with_follow") != "true" || r.URL.Query().Get("limit") != "100" {
			t.Errorf("bad URL %s", r.URL.String())
		}
		if r.Header.Get("Authorization") != "Bearer test-account-token" {
			t.Error("missing bearer token")
		}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		list := make([]map[string]any, 0)
		for i := offset; i < offset+100 && i < 103; i++ {
			item := map[string]any{"blog": map[string]any{"blogUrl": fmt.Sprintf("author%03d", i), "title": fmt.Sprintf("Автор %d", i)}, "subscriptionLevel": map[string]any{"name": "Level", "id": 12345}, "price": 100, "isArchived": false}
			if i == 101 {
				item["isArchived"] = true
			}
			if i == 102 {
				item["blog"].(map[string]any)["blogUrl"] = "../../bad"
			}
			list = append(list, item)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "total": 103, "limit": 100, "offset": offset})
	}))
	defer server.Close()
	c := New(Tokens{AccessToken: "test-account-token"}, nil)
	c.api = server.Client()
	c.apiBase = server.URL
	result, err := c.Subscriptions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 || result.Partial || len(result.Authors) != 101 || result.Total != 103 {
		t.Fatalf("pagination/filter mismatch: requests=%d result=%+v", requests, result)
	}
	if result.Authors[0].Blog != "author000" || !result.Authors[0].Paid || result.Authors[0].Price != 100 || result.Authors[0].LevelID != "12345" {
		t.Errorf("bad first: %+v", result.Authors[0])
	}
}
func TestSubscriptionsOffsetIgnoredIsPartial(t *testing.T) {
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count++
		list := make([]map[string]any, 100)
		for i := range list {
			list[i] = map[string]any{"blog": map[string]any{"blogUrl": fmt.Sprintf("author%03d", i)}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "total": 150, "limit": 100, "offset": 0})
	}))
	defer server.Close()
	c := New(Tokens{AccessToken: "test"}, nil)
	c.api = server.Client()
	c.apiBase = server.URL
	result, err := c.Subscriptions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Partial || count != 2 || len(result.Authors) != 100 {
		t.Errorf("offset not detected: %+v count=%d", result, count)
	}
}
func TestSubscriptionsRequiresAccount(t *testing.T) {
	c := New(Tokens{}, nil)
	if _, err := c.Subscriptions(context.Background()); err == nil {
		t.Fatal("unauthorized subscriptions")
	}
}

func TestSubscriptionsRejectMalformedInitialPage(t *testing.T) {
	for _, body := range []string{"{}", "{\"data\":null}", "{\"data\":[],\"total\":-1}", "{\"data\":[],\"offset\":100}"} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			c := New(Tokens{AccessToken: "test"}, nil)
			c.api, c.apiBase = server.Client(), server.URL
			if _, err := c.Subscriptions(context.Background()); err == nil {
				t.Fatal("invalid initial page accepted")
			}
		})
	}
}

func TestSubscriptionsReportsShortPageBeforeTotal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"blog":{"blogUrl":"author"}}],"total":3,"offset":0}`))
	}))
	defer server.Close()
	c := New(Tokens{AccessToken: "test"}, nil)
	c.api, c.apiBase = server.Client(), server.URL
	result, err := c.Subscriptions(context.Background())
	if err != nil || !result.Partial || result.Total != 3 || len(result.Authors) != 1 {
		t.Fatalf("short page not reported: %+v, %v", result, err)
	}
}

func TestSubscriptionsRejectsRepeatedContentWithAdvancingOffset(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		list := make([]map[string]any, 100)
		for i := range list {
			// Reverse the order on the second page: it is still a repeat.
			index := i
			if offset != 0 {
				index = 99 - i
			}
			list[i] = map[string]any{"blog": map[string]any{"blogUrl": fmt.Sprintf("author%03d", index)}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "total": 200, "offset": offset})
	}))
	defer server.Close()
	c := New(Tokens{AccessToken: "test"}, nil)
	c.api, c.apiBase = server.Client(), server.URL
	result, err := c.Subscriptions(context.Background())
	if err != nil || !result.Partial || requests != 2 || len(result.Authors) != 100 {
		t.Fatalf("repeated page accepted: %+v, %v, requests=%d", result, err, requests)
	}
}

func TestSubscriptionsContinuationIntegrity(t *testing.T) {
	for _, tc := range []struct {
		name string
		last map[string]any
		want int
	}{
		{name: "missing offset", last: map[string]any{"data": []any{}, "total": 101}, want: 100},
		{name: "missing array", last: map[string]any{"offset": 100, "total": 101}, want: 100},
		{name: "changed total", last: map[string]any{"offset": 100, "total": 100, "data": []any{}}, want: 100},
		{name: "short final page", last: map[string]any{"offset": 100, "total": 101, "data": []any{}}, want: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("offset") == "0" {
					list := make([]map[string]any, 100)
					for i := range list {
						list[i] = map[string]any{"blog": map[string]any{"blogUrl": fmt.Sprintf("author%03d", i)}}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "total": 101, "offset": 0})
					return
				}
				_ = json.NewEncoder(w).Encode(tc.last)
			}))
			defer server.Close()
			c := New(Tokens{AccessToken: "test"}, nil)
			c.api, c.apiBase = server.Client(), server.URL
			result, err := c.Subscriptions(context.Background())
			if err != nil || !result.Partial || len(result.Authors) != tc.want {
				t.Fatalf("invalid continuation accepted: %+v, %v", result, err)
			}
		})
	}
}
