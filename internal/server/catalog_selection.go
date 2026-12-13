package server

import (
	"container/heap"
	"sort"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// For shallow pages retain only the requested sorted prefix. Deep pages use
// the full sort rather than maintaining an increasingly expensive heap.
// The authoritative inventory and ACL checks remain outside this selector.
const catalogHeapLimit = 4096

type catalogRankedItem struct {
	item catalogItem
	key  catalogSortKey
}

type catalogSortKey struct {
	text               string
	date               time.Time
	missingPublication bool
}

func publicationSortKey(job Job, fallback time.Time) catalogSortKey {
	date := boosty.PublicationDate(job.PublishTime)
	if date.IsZero() {
		return catalogSortKey{date: fallback, missingPublication: true}
	}
	return catalogSortKey{date: date}
}

func jobPublicationBefore(a, b Job) bool {
	return catalogKeyBefore(false, false, publicationSortKey(a, a.CreatedAt), publicationSortKey(b, b.CreatedAt), a.ID, b.ID)
}

func archiveCatalogSortKey(job Job, orderBy, text string) catalogSortKey {
	switch orderBy {
	case "title", "author":
		return catalogSortKey{text: text}
	case "created":
		return catalogSortKey{date: job.CreatedAt}
	case "published":
		return publicationSortKey(job, catalogDate(job))
	default:
		return catalogSortKey{date: catalogDate(job)}
	}
}

type catalogRankHeap struct {
	values []catalogRankedItem
	asc    bool
	text   bool
}

func (h catalogRankHeap) before(a, b catalogRankedItem) bool {
	return catalogKeyBefore(h.text, h.asc, a.key, b.key, a.item.ID, b.item.ID)
}

func catalogKeyBefore(textOrder, asc bool, left, right catalogSortKey, leftID, rightID string) bool {
	if left.missingPublication != right.missingPublication {
		return !left.missingPublication
	}
	var cmp int
	if textOrder {
		cmp = strings.Compare(left.text, right.text)
	} else {
		cmp = left.date.Compare(right.date)
	}
	if cmp == 0 {
		return leftID < rightID
	}
	if asc {
		return cmp < 0
	}
	return cmp > 0
}

// Heap root is the worst retained item, not the first item in display order.
func (h catalogRankHeap) Len() int { return len(h.values) }
func (h catalogRankHeap) Less(i, j int) bool {
	return h.before(h.values[j], h.values[i])
}
func (h catalogRankHeap) Swap(i, j int) {
	h.values[i], h.values[j] = h.values[j], h.values[i]
}
func (h *catalogRankHeap) Push(x any) {
	h.values = append(h.values, x.(catalogRankedItem))
}
func (h *catalogRankHeap) Pop() any {
	last := len(h.values) - 1
	x := h.values[last]
	h.values[last] = catalogRankedItem{}
	h.values = h.values[:last]
	return x
}

type catalogSelection struct {
	page, perPage, total, limit int
	orderBy                     string
	rank                        catalogRankHeap
}

func newCatalogSelection(page, perPage int, orderBy, direction string) *catalogSelection {
	limit := page * perPage
	if limit > catalogHeapLimit {
		limit = 0
	}
	return &catalogSelection{
		page: page, perPage: perPage, limit: limit, orderBy: orderBy,
		rank: catalogRankHeap{asc: direction == "asc", text: orderBy == "title" || orderBy == "author"},
	}
}

func (s *catalogSelection) add(item catalogItem) {
	var key string
	switch s.orderBy {
	case "title":
		key = strings.ToLower(item.Title)
	case "author":
		key = strings.ToLower(item.Author)
	}
	s.addWithText(item, key)
}

func (s *catalogSelection) addWithText(item catalogItem, key string) {
	s.total++
	r := catalogRankedItem{item: item, key: archiveCatalogSortKey(item.Job, s.orderBy, key)}
	if s.limit == 0 {
		s.rank.values = append(s.rank.values, r)
		return
	}
	if s.rank.Len() < s.limit {
		heap.Push(&s.rank, r)
		return
	}
	if s.rank.before(r, s.rank.values[0]) {
		s.rank.values[0] = r
		heap.Fix(&s.rank, 0)
	}
}

// Called once after scanning all eligible rows. Total is exact, including
// rows outside the retained prefix. Empty pages serialize as [].
func (s *catalogSelection) result() catalogPage {
	sort.Slice(s.rank.values, func(i, j int) bool {
		return s.rank.before(s.rank.values[i], s.rank.values[j])
	})
	start := min((s.page-1)*s.perPage, len(s.rank.values))
	end := min(start+s.perPage, len(s.rank.values))
	items := make([]catalogItem, 0, end-start)
	for _, r := range s.rank.values[start:end] {
		items = append(items, r.item)
	}
	return catalogPage{
		Items: items, Total: s.total, Page: s.page, PerPage: s.perPage,
		Pages: (s.total + s.perPage - 1) / s.perPage,
	}
}
