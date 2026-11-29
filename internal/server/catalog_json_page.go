package server

import (
	"slices"
	"strings"
	"time"
)

type catalogFilter struct {
	viewer, scope, query, author, status string
	ownerNames                           map[string]string
}

func (a *Accounts) catalogOwnerNames() map[string]string {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := make(map[string]string, len(a.data.Accounts))
	for id, account := range a.data.Accounts {
		names[id] = account.Username
	}
	return names
}

// This function never mutates references contained in Job. Shared fields
// are removed from the local value only; the canonical record is untouched.
func (f catalogFilter) item(job Job) (catalogItem, bool) {
	if !catalogJobVisible(job, f.viewer, f.scope) {
		return catalogItem{}, false
	}
	author := strings.ToLower(job.Author)
	if f.author != "" && !strings.Contains(author, f.author) {
		return catalogItem{}, false
	}
	if f.status == "active" {
		if job.State != "queued" && job.State != "running" {
			return catalogItem{}, false
		}
	} else if f.status != "" && job.State != f.status {
		return catalogItem{}, false
	}
	owner := ""
	if f.scope == "shared" {
		owner = f.ownerNames[job.OwnerID]
	}
	if f.query != "" && !strings.Contains(strings.ToLower(job.Title), f.query) &&
		!strings.Contains(author, f.query) &&
		!(f.scope == "shared" && strings.Contains(strings.ToLower(owner), f.query)) {
		return catalogItem{}, false
	}
	if f.scope == "shared" {
		job.SharedWith = nil
		job.Subscription = nil
		job.OwnerID = ""
		job.Error = ""
	}
	return catalogItem{Job: job, OwnerName: owner}, true
}

// Select directly from the authoritative map, including SQL-primary
// only after full SQL/ACL parity validation. The map and all borrowed
// references stay under Storage.mu throughout scanning and ranking.
// Only detached rows leave this method; account locks are not acquired.
// The historical name is retained for existing JSON benchmark callers.
func (s *Storage) catalogJSONPage(filter catalogFilter, selection *catalogSelection) (catalogPage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		// Preserve the fail-closed empty catalog contract of Storage.all.
		// Never fall back to an older JSON generation after SQL drift.
		return selection.result(), true
	}
	if selection.limit == 0 {
		return compactCatalogPage(s.jobs, filter, selection), true
	}
	for _, job := range s.jobs {
		if item, ok := filter.item(*job); ok {
			selection.add(item)
		}
	}
	page := selection.result()
	for i := range page.Items {
		page.Items[i].Job = cloneStorageJob(page.Items[i].Job)
	}
	// Clear borrowed references even if a future caller reuses selection.
	clear(selection.rank.values)
	selection.rank.values = nil
	return page, true
}

// Deep JSON pages need a full ranking, but not a full clone of every Job
// and its grants. Keep only compact keys and borrowed pointers, then clone
// the selected rows. The caller holds Storage.mu until the result is detached.
type compactCatalogRank struct {
	job  *Job
	text string
	date time.Time
}

func compactCatalogPage(jobs map[string]*Job, filter catalogFilter, selection *catalogSelection) catalogPage {
	// Avoid allocating a large ranking for requests beyond the entire map.
	start := (selection.page - 1) * selection.perPage
	var ranks []compactCatalogRank
	for _, job := range jobs {
		if _, ok := filter.item(*job); !ok {
			continue
		}
		selection.total++
		if start >= len(jobs) {
			continue
		}
		rank := compactCatalogRank{job: job}
		switch selection.orderBy {
		case "title":
			rank.text = strings.ToLower(job.Title)
		case "author":
			rank.text = strings.ToLower(job.Author)
		case "created":
			rank.date = job.CreatedAt
		default:
			rank.date = catalogDate(*job)
		}
		ranks = append(ranks, rank)
	}
	page := catalogPage{
		Items: make([]catalogItem, 0), Total: selection.total,
		Page: selection.page, PerPage: selection.perPage,
		Pages: (selection.total + selection.perPage - 1) / selection.perPage,
	}
	if start >= len(ranks) {
		return page
	}
	slices.SortFunc(ranks, func(a, b compactCatalogRank) int {
		if catalogKeyBefore(selection.rank.text, selection.rank.asc, a.text, b.text, a.date, b.date, a.job.ID, b.job.ID) {
			return -1
		}
		if catalogKeyBefore(selection.rank.text, selection.rank.asc, b.text, a.text, b.date, a.date, b.job.ID, a.job.ID) {
			return 1
		}
		return 0
	})
	end := min(start+selection.perPage, len(ranks))
	page.Items = make([]catalogItem, 0, end-start)
	for _, rank := range ranks[start:end] {
		// Apply the same redaction before copying reference fields. No
		// mutable references from the authoritative map leave the lock.
		item, ok := filter.item(*rank.job)
		if ok {
			item.Job = cloneStorageJob(item.Job)
			page.Items = append(page.Items, item)
		}
	}
	return page
}
