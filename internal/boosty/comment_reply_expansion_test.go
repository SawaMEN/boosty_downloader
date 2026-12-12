package boosty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func replyExpansionFixture(count int) Comment {
	root := Comment{ID: "root", ReplyCount: 150}
	root.Replies.Data = make([]Comment, count)
	for i := range root.Replies.Data {
		root.Replies.Data[i].ID = strconv.Itoa(i + 1)
	}
	return root
}

func TestCommentReplyExpansion(t *testing.T) {
	for _, mode := range []string{"complete", "ignored", "changed", "duplicate", "error", "cursor"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				root := replyExpansionFixture(100)
				last := true
				switch r.URL.Query().Get("reply_limit") {
				case "100":
				case "300":
					switch mode {
					case "error":
						http.Error(w, "offline", 503)
						return
					case "ignored":
					default:
						root = replyExpansionFixture(150)
						switch mode {
						case "changed":
							root.Replies.Data[0].Author.Name = "changed"
						case "duplicate":
							root.Replies.Data[149].ID = root.Replies.Data[0].ID
						case "cursor":
							last = false
						}
					}
				default:
					t.Error("unexpected reply limit")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{root}, "extra": map[string]any{"isLast": last}})
			}))
			defer api.Close()
			client := New(Tokens{}, nil)
			client.api, client.apiBase = api.Client(), api.URL
			got, err := client.Comments(context.Background(), "author", "post", 151)
			want := 101
			if mode == "complete" {
				want = 151
			}
			if err != nil || got.Received != want || got.Partial != (mode != "complete") || requests.Load() != 2 {
				t.Fatalf("reply expansion: received=%d partial=%v requests=%d err=%v", got.Received, got.Partial, requests.Load(), err)
			}
			if mode != "error" {
				var envelope struct {
					Pages []json.RawMessage `json:"pages"`
				}
				if err := json.Unmarshal(got.Raw, &envelope); err != nil || len(envelope.Pages) != 2 {
					t.Fatal("reply retry raw responses missing")
				}
			}
		})
	}
}

func TestCommentReplyExpansionRejectsReorderedChildren(t *testing.T) {
	old := commentPage{Data: []Comment{replyExpansionFixture(100)}}
	next := commentPage{Data: []Comment{replyExpansionFixture(150)}}
	children := next.Data[0].Replies.Data
	children[0], children[1] = children[1], children[0]
	if safeCommentReplyExpansion(old, next) {
		t.Fatal("reordered reply history accepted")
	}
}

func TestCommentReplyExpansionAcrossPages(t *testing.T) {
	for _, pageCount := range []int{2, maxCommentReplyExpansions + 2} {
		t.Run(strconv.Itoa(pageCount), func(t *testing.T) {
			var expanded atomic.Int32
			var requests atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				page, _ := strconv.Atoi(r.URL.Query().Get("offset"))
				count := 100
				if r.URL.Query().Get("reply_limit") == "300" {
					expanded.Add(1)
					count = 150
				}
				root := replyExpansionFixture(count)
				root.ID = fmt.Sprintf("root-%d", page)
				for i := range root.Replies.Data {
					root.Replies.Data[i].ID = fmt.Sprintf("%d-%d", page, i)
				}
				last := page == pageCount-1
				extra := map[string]any{"isLast": last}
				if !last {
					extra["offset"] = strconv.Itoa(page + 1)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{root}, "extra": extra})
			}))
			defer api.Close()
			client := New(Tokens{}, nil)
			client.api, client.apiBase = api.Client(), api.URL
			got, err := client.Comments(context.Background(), "author", "post", 151*pageCount)
			wantExpanded := min(pageCount, maxCommentReplyExpansions)
			wantCount := 101*pageCount + 50*wantExpanded
			if err != nil || got.Received != wantCount || got.Partial != (pageCount > wantExpanded) ||
				int(expanded.Load()) != wantExpanded || int(requests.Load()) != pageCount+wantExpanded {
				t.Fatalf("unexpected multi-page expansion: received=%d partial=%v expanded=%d requests=%d err=%v", got.Received, got.Partial, expanded.Load(), requests.Load(), err)
			}
			if got.Partial && !strings.Contains(got.Reason, "предел") {
				t.Fatalf("missing expansion budget reason: %q", got.Reason)
			}
		})
	}
}

func TestCommentsRejectAccountChangeDuringPagination(t *testing.T) {
	for _, mode := range []string{"next-page", "reply-expansion"} {
		t.Run(mode, func(t *testing.T) {
			client := New(Tokens{AccessToken: "old"}, nil)
			var requests atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 2 {
					if err := client.SetTokens(Tokens{AccessToken: "new"}); err != nil {
						t.Error(err)
					}
				}
				if mode == "reply-expansion" {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{replyExpansionFixture(100)}, "extra": map[string]any{"isLast": true}})
					return
				}
				if r.URL.Query().Get("offset") == "" {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{{ID: "first"}}, "extra": map[string]any{"isLast": false, "offset": "next"}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{{ID: "second"}}, "extra": map[string]any{"isLast": true}})
			}))
			defer api.Close()
			client.api, client.apiBase = api.Client(), api.URL
			got, err := client.Comments(context.Background(), "author", "post", 151)
			if !errors.Is(err, errCredentialsChanged) || len(got.Comments) != 0 || len(got.Raw) != 0 {
				t.Fatalf("account change returned partial old discussion: %+v, %v", got, err)
			}
		})
	}
}

func TestSmallReplyThreadsWithMatchingPostCount(t *testing.T) {
	for _, mode := range []string{"recover", "confirmed", "ignored", "unconfirmed", "changed"} {
		t.Run(mode, func(t *testing.T) {
			var requests atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				root := Comment{ID: "root", ReplyCount: 31}
				root.Replies.Data = make([]Comment, 31)
				for i := range root.Replies.Data {
					root.Replies.Data[i].ID = strconv.Itoa(i + 1)
				}
				last := false
				root.Replies.Extra.IsLast = &last
				root.Replies.Extra.Offset = "next"
				if r.URL.Query().Get("reply_limit") == "300" {
					switch mode {
					case "recover":
						root.Replies.Data = append(root.Replies.Data, Comment{ID: "32"})
						last = true
						root.Replies.Extra.Offset = ""
					case "confirmed":
						last = true
						root.Replies.Extra.Offset = ""
					case "unconfirmed":
						root.Replies.Extra.IsLast = nil
						root.Replies.Extra.Offset = ""
					case "changed":
						last = true
						root.Replies.Extra.Offset = ""
						root.Replies.Data[0].Author.Name = "changed"
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []Comment{root}, "extra": map[string]any{"isLast": true}})
			}))
			defer api.Close()
			client := New(Tokens{}, nil)
			client.api, client.apiBase = api.Client(), api.URL
			got, err := client.Comments(context.Background(), "author", "post", 32)
			wantCount := 32
			if mode == "recover" {
				wantCount = 33
			}
			wantPartial := mode != "recover" && mode != "confirmed"
			if err != nil || got.Received != wantCount || got.Partial != wantPartial || requests.Load() != 2 {
				t.Fatalf("small thread: received=%d partial=%v requests=%d err=%v", got.Received, got.Partial, requests.Load(), err)
			}
			if wantPartial && (!strings.Contains(got.Reason, "веток с неполными ответами — 1") || !strings.Contains(got.Reason, "общий счётчик поста совпадает")) {
				t.Fatalf("missing discrepancy diagnostics: %q", got.Reason)
			}
		})
	}
}
