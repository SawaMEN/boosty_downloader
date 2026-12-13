package boosty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxCommentPage      = 300
	maxCommentPages     = 16
	maxCommentRawBytes  = 24 << 20
	maxCommentCursorLen = 200
)

// Bound extra reply requests independently of the total page/request budget.
const maxCommentReplyExpansions = 4
const maxCommentReplyPages = 32

type commentPage struct {
	Data  []Comment        `json:"data"`
	Extra commentPageExtra `json:"extra"`
}

func (page commentPage) nextCursor() string {
	if len(page.Data) == 0 {
		return ""
	}
	next := page.Extra.Offset
	if last := page.Data[len(page.Data)-1]; next == "" && last.IntID > 0 {
		next = strconv.FormatInt(last.IntID, 10)
	}
	if len(next) > maxCommentCursorLen || strings.ContainsAny(next, "\r\n") {
		return ""
	}
	return next
}

// Follow only explicit continuation hints on the same post endpoint. Some
// Boosty responses ignore offset; a duplicate or nonadvancing page must not
// be counted as new comments.
func (c *Client) Comments(ctx context.Context, author, id string, expected int) (CommentResult, error) {
	if !safeSegment(author) || !safeSegment(id) {
		return CommentResult{}, errors.New("недопустимый путь")
	}
	// All pages belong to the same account generation. A token refresh may
	// update credentials without changing generation; an account replacement may not.
	c.mu.Lock()
	generation := c.generation
	c.mu.Unlock()
	checkGeneration := func() error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.generation != generation {
			return errCredentialsChanged
		}
		return nil
	}
	limit := 101
	if expected >= maxCommentPage {
		limit = maxCommentPage
	} else if expected >= limit {
		limit = expected + 1
	}
	postRoute := "/v1/blog/" + url.PathEscape(author) + "/post/" + url.PathEscape(id) + "/comment/"
	route := postRoute + "?limit=" + strconv.Itoa(limit) + "&reply_limit=100"
	var result CommentResult
	result.Expected = expected
	var pages []json.RawMessage
	rawBytes := 0
	seenCursors := make(map[string]bool)
	seenIDs := make(map[string]bool)
	nodes := 0
	cursor := ""
	reason := ""
	requests := 0
	replyExpansions := 0
	for requests < maxCommentPages {
		firstPage := len(pages) == 0
		endpoint := route
		if cursor != "" {
			endpoint += "&offset=" + url.QueryEscape(cursor)
		}
		var raw json.RawMessage
		requests++
		if err := checkGeneration(); err != nil {
			return CommentResult{}, err
		}
		if err := c.doJSON(ctx, endpoint, &raw); err != nil {
			if len(pages) == 0 || ctx.Err() != nil || errors.Is(err, errCredentialsChanged) {
				return CommentResult{}, err
			}
			reason = "Не удалось получить следующую страницу комментариев"
			break
		}
		if err := checkGeneration(); err != nil {
			return CommentResult{}, err
		}
		var page commentPage
		if err := json.Unmarshal(raw, &page); err != nil || page.Data == nil {
			if len(pages) == 0 {
				return CommentResult{}, errors.New("Boosty не вернул корректный массив комментариев")
			}
			reason = "Boosty вернул некорректную следующую страницу комментариев"
			break
		}
		if len(raw) > maxCommentRawBytes-rawBytes {
			reason = "Достигнут предел размера ответов комментариев"
			break
		}
		pages = append(pages, raw)
		rawBytes += len(raw)
		// The existing endpoint already accepts reply_limit. Try a larger
		// value once per affected page, within both request budgets.
		if replyExpansions < maxCommentReplyExpansions && requests < maxCommentPages && needsCommentReplyExpansion(page.Data) {
			replyExpansions++
			requests++
			var expandedRaw json.RawMessage
			expandedEndpoint := strings.Replace(endpoint, "&reply_limit=100", "&reply_limit=300", 1)
			if err := c.doJSON(ctx, expandedEndpoint, &expandedRaw); err == nil {
				var expanded commentPage
				if len(expandedRaw) <= maxCommentRawBytes-rawBytes &&
					json.Unmarshal(expandedRaw, &expanded) == nil && expanded.Data != nil {
					pages = append(pages, expandedRaw)
					rawBytes += len(expandedRaw)
					if safeCommentReplyExpansion(page, expanded) {
						page = expanded
					}
				}
			} else if ctx.Err() != nil || errors.Is(err, errCredentialsChanged) {
				return CommentResult{}, err
			}
			if err := checkGeneration(); err != nil {
				return CommentResult{}, err
			}
		}
		// Validate the entire page before accepting any new root, so a
		// repeated or overlapping response cannot inflate Received.
		pageIDs := make(map[string]bool)
		pageNodes := 0
		overlap := false
		truncated := WalkCommentTree(page.Data, func(node *Comment, _ int) {
			pageNodes++
			if node.ID == "" || seenIDs[node.ID] || pageIDs[node.ID] {
				overlap = true
			}
			pageIDs[node.ID] = true
		})
		if !firstPage && (overlap || truncated || nodes+pageNodes > MaxCommentTreeNodes) {
			reason = "Boosty вернул повторяющуюся или слишком большую страницу комментариев"
			break
		}
		result.Comments = append(result.Comments, page.Data...)
		for id := range pageIDs {
			seenIDs[id] = true
		}
		nodes += pageNodes
		if overlap {
			reason = "Boosty вернул повторяющиеся или неопознанные комментарии"
			break
		}
		if truncated || nodes >= MaxCommentTreeNodes {
			if truncated || commentPageHasMore(page.Extra) || ((!firstPage || len(page.Data) >= limit) && page.Extra.IsLast == nil) {
				reason = "Достигнут предел дерева комментариев"
			}
			break
		}
		if !commentPageHasMore(page.Extra) {
			if (!firstPage || len(page.Data) >= limit) && page.Extra.IsLast == nil {
				reason = "Boosty не подтвердил последнюю страницу комментариев"
			}
			break
		}
		next := page.nextCursor()
		if next == "" || seenCursors[next] {
			reason = "Boosty не подтвердил последнюю страницу комментариев"
			break
		}
		if requests == maxCommentPages {
			reason = "Достигнут предел страниц комментариев"
			break
		}
		seenCursors[next] = true
		cursor = next
	}
	if err := checkGeneration(); err != nil {
		return CommentResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return CommentResult{}, err
	}
	if result.Comments == nil {
		result.Comments = []Comment{}
	}
	replyPages := 0
	if reason == "" && needsCommentReplyExpansion(result.Comments) {
		replyCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		received, _ := countComments(result.Comments)
		matchesPostCount := expected > 0 && received == expected
		WalkCommentTree(result.Comments, func(node *Comment, depth int) {
			// A total matching the post is sufficient for estimated counts,
			// but still fetch threads with explicit or missing pagination data.
			if node.IntID <= 0 || replyCtx.Err() != nil ||
				!commentRepliesUnverified(node) && (matchesPostCount || !commentReplyIncomplete(node)) {
				return
			}
			query := postRoute + "?limit=" + strconv.Itoa(maxCommentPage) + "&parent_id=" + strconv.FormatInt(node.IntID, 10)
			loadCommentReplies(node, depth, seenIDs, func(cursor string) (commentPage, bool) {
				var page commentPage
				if replyPages >= maxCommentReplyPages || rawBytes >= maxCommentRawBytes || checkGeneration() != nil {
					return page, false
				}
				endpoint := query
				if cursor != "" {
					endpoint += "&offset=" + url.QueryEscape(cursor)
				}
				replyPages++
				var raw json.RawMessage
				pageCtx, stopPage := context.WithTimeout(replyCtx, 5*time.Second)
				err := c.doJSON(pageCtx, endpoint, &raw)
				stopPage()
				if err != nil || len(raw) > maxCommentRawBytes-rawBytes ||
					json.Unmarshal(raw, &page) != nil || page.Data == nil {
					return page, false
				}
				pages = append(pages, raw)
				rawBytes += len(raw)
				return page, true
			})
		})
		cancel()
		if err := checkGeneration(); err != nil {
			return CommentResult{}, err
		}
		if err := ctx.Err(); err != nil {
			return CommentResult{}, err
		}
	}
	var threads int
	result.Received, result.Partial, threads = inspectComments(result.Comments, true)
	if reason == "" && result.Partial && expected > 0 && result.Received == expected {
		// Boosty can retain stale per-thread counts. A matching live post count
		// supersedes those estimates, while explicit reply cursors still count.
		_, result.Partial, threads = inspectComments(result.Comments, false)
	}
	switch {
	case reason != "":
		result.Partial, result.Reason = true, reason
	case result.Partial:
		if threads > 0 {
			result.Reason = fmt.Sprintf("Boosty не подтвердил полноту ответов: веток с неполными ответами — %d", threads)
			if expected > 0 && result.Received == expected {
				result.Reason += "; общий счётчик поста совпадает"
			}
		} else {
			result.Reason = "Не удалось подтвердить полноту дерева комментариев"
		}
	case expected > 0 && result.Received < expected:
		result.Partial = true
		result.Reason = "Boosty вернул меньше комментариев, чем указано в посте"
	}
	if result.Partial && reason == "" && (replyExpansions >= maxCommentReplyExpansions || replyPages >= maxCommentReplyPages) {
		result.Reason += "; достигнут предел дополнительных запросов ответов"
	}
	// Preserve the historical single-page raw format. Multiple pages
	// retain all successfully decoded responses, even a rejected repeat,
	// in a private forensic envelope (not part of the browser response).
	if len(pages) == 1 {
		result.Raw = pages[0]
	} else if len(pages) > 1 {
		raw, err := json.Marshal(struct {
			Pages []json.RawMessage `json:"pages"`
		}{Pages: pages})
		if err != nil {
			return CommentResult{}, err
		}
		result.Raw = raw
	}
	return result, nil
}
