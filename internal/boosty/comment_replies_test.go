package boosty

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func TestCommentReplyPagesConfirmThirtySevenComments(t *testing.T) {
	for _, mode := range []string{"matched", "stale counters", "missing reply", "wrong thread"} {
		t.Run(mode, func(t *testing.T) {
			roots := make([]Comment, 13)
			children := make(map[int64][]Comment)
			for i := range roots {
				id := int64(i + 1)
				for n := 0; n < 2; n++ {
					if i >= 11 && n == 1 {
						break
					}
					children[id] = append(children[id], Comment{
						ID: fmt.Sprintf("reply-%d-%d", id, n), IntID: id*100 + int64(n), ParentID: id,
					})
				}
				root := Comment{ID: fmt.Sprintf("root-%d", id), IntID: id, ReplyCount: len(children[id]) + 1}
				root.Replies.Data = children[id]
				if mode == "missing reply" && i == 0 {
					root.Replies.Data = children[id][:1]
				}
				if mode != "stale counters" {
					last := false
					root.Replies.Extra.IsLast = &last
				}
				roots[i] = root
			}
			var targeted atomic.Int32
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				last := true
				page := commentPage{Data: roots, Extra: commentPageExtra{IsLast: &last}}
				if parent, _ := strconv.ParseInt(q.Get("parent_id"), 10, 64); parent > 0 {
					targeted.Add(1)
					page.Data = children[parent]
					if parent == 1 {
						if q.Get("offset") == "" {
							page.Data = page.Data[:1]
							last = false
						} else if q.Get("offset") == "100" {
							page.Data = page.Data[1:]
						} else {
							t.Errorf("incorrect continuation %q", q.Get("offset"))
						}
						if mode == "wrong thread" {
							page.Data = []Comment{{ID: "different-thread", IntID: 999, ParentID: 3}}
						}
					}
				}
				_ = json.NewEncoder(w).Encode(page)
			}))
			defer api.Close()
			client := New(Tokens{}, nil)
			client.api, client.apiBase = api.Client(), api.URL
			got, err := client.Comments(context.Background(), "author", "post", 37)
			wantPages := 14
			if mode == "wrong thread" {
				wantPages = 13
			} else if mode == "stale counters" {
				wantPages = 0
			}
			if err != nil || got.Received != 37 || got.Partial != (mode == "wrong thread") || targeted.Load() != int32(wantPages) {
				t.Fatalf("received=%d partial=%v targeted=%d reason=%q err=%v", got.Received, got.Partial, targeted.Load(), got.Reason, err)
			}
		})
	}
}
