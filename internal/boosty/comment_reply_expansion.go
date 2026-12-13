package boosty

import "reflect"

// Retry any explicitly incomplete thread, even below the requested reply limit.
// A server can cap the returned replies independently of that limit.
func needsCommentReplyExpansion(comments []Comment) bool {
	needed := false
	truncated := WalkCommentTree(comments, func(node *Comment, _ int) {
		if commentReplyIncomplete(node) {
			needed = true
		}
	})
	return needed && !truncated
}

// Count live direct replies consistently with countComments.
func commentReplyIncomplete(node *Comment) bool {
	if node.Replies.Extra.IsLast != nil && *node.Replies.Extra.IsLast {
		return false
	}
	live := 0
	for _, reply := range node.Replies.Data {
		if !reply.IsDeleted {
			live++
		}
	}
	return node.ReplyCount > live || commentPageHasMore(node.Replies.Extra)
}

func commentRepliesUnverified(node *Comment) bool {
	return commentPageHasMore(node.Replies.Extra) ||
		node.ReplyCount > 0 && node.Replies.Data == nil && node.Replies.Extra.IsLast == nil
}

// Only replace a page when it adds consistent replies or explicitly
// confirms previously unfinished threads without changing existing nodes.
// Reject changed roots, missing/reordered children, duplicates, changed
// content and changed outer page cursor.
func safeCommentReplyExpansion(old, next commentPage) bool {
	if len(old.Data) != len(next.Data) || !reflect.DeepEqual(old.Extra, next.Extra) {
		return false
	}
	inventory := func(comments []Comment) (int, bool) {
		seen := make(map[string]bool)
		valid := true
		n := 0
		truncated := WalkCommentTree(comments, func(node *Comment, _ int) {
			n++
			if node.ID == "" || seen[node.ID] {
				valid = false
			}
			seen[node.ID] = true
		})
		return n, valid && !truncated
	}
	before, beforeOK := inventory(old.Data)
	after, afterOK := inventory(next.Data)
	if !beforeOK || !afterOK || after < before {
		return false
	}
	if after == before {
		_, oldPartial := countComments(old.Data)
		_, newPartial := countComments(next.Data)
		if !oldPartial || newPartial {
			return false
		}
	}
	// Both trees are already bounded by MaxCommentTreeDepth and
	// MaxCommentTreeNodes. Existing children must remain a prefix.
	var preserves func(Comment, Comment) bool
	preserves = func(a, b Comment) bool {
		childrenA, childrenB := a.Replies.Data, b.Replies.Data
		if commentPageHasMore(a.Replies.Extra) && !commentPageHasMore(b.Replies.Extra) &&
			len(childrenA) == len(childrenB) && (b.Replies.Extra.IsLast == nil || !*b.Replies.Extra.IsLast) {
			return false
		}
		a.Replies = b.Replies
		if !reflect.DeepEqual(a, b) || len(childrenA) > len(childrenB) {
			return false
		}
		for i := range childrenA {
			if !preserves(childrenA[i], childrenB[i]) {
				return false
			}
		}
		return true
	}
	for i := range old.Data {
		if !preserves(old.Data[i], next.Data[i]) {
			return false
		}
	}
	return true
}
