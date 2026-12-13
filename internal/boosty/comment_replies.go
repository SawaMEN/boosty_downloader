package boosty

// Keep the inline replies until a complete list confirms their membership.
// A server that ignores parent_id or offset must not attach unrelated comments.
func loadCommentReplies(parent *Comment, depth int, knownIDs map[string]bool, load func(string) (commentPage, bool)) {
	old := make(map[string]Comment, len(parent.Replies.Data))
	for _, child := range parent.Replies.Data {
		old[child.ID] = child
	}
	replies := make([]Comment, 0, len(old))
	addedIDs := make(map[string]bool)
	replyIDs := make(map[string]bool)
	seenCursors := make(map[string]bool)
	cursor := ""
	for {
		page, ok := load(cursor)
		if !ok {
			return
		}
		for _, child := range page.Data {
			existing, found := old[child.ID]
			if child.ID == "" || replyIDs[child.ID] ||
				child.ParentID != parent.IntID && (!found || child.ParentID != 0) {
				return
			}
			replyIDs[child.ID] = true
			if found {
				replies = append(replies, existing)
				delete(old, child.ID)
				continue
			}
			valid := true
			truncated := WalkCommentTree([]Comment{child}, func(node *Comment, level int) {
				if node.ID == "" || knownIDs[node.ID] || addedIDs[node.ID] ||
					depth+1+level >= MaxCommentTreeDepth || len(knownIDs)+len(addedIDs) >= MaxCommentTreeNodes {
					valid = false
				}
				addedIDs[node.ID] = true
			})
			if !valid || truncated {
				return
			}
			replies = append(replies, child)
		}
		if page.Extra.IsLast != nil && *page.Extra.IsLast {
			if len(old) != 0 {
				return
			}
			parent.Replies.Data = replies
			parent.Replies.Extra = page.Extra
			for id := range addedIDs {
				knownIDs[id] = true
			}
			return
		}
		if !commentPageHasMore(page.Extra) {
			return
		}
		next := page.nextCursor()
		if next == "" || seenCursors[next] {
			return
		}
		seenCursors[next] = true
		cursor = next
	}
}
