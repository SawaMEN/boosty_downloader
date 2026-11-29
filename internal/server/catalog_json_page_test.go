package server

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func jsonCatalogFixture(n int) *Storage {
	s := &Storage{jobs: make(map[string]*Job, n)}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%024x", i)
		j := &Job{
			ID: id, OwnerID: "other", Author: "Creator", PostID: id,
			Title: fmt.Sprintf("Post %04d", i%173), State: "done",
			CreatedAt: time.Unix(int64(i%101), 0), SharedWith: []string{"viewer"},
		}
		if i%3 == 0 {
			j.OwnerID = "viewer"
		}
		if i%7 == 0 {
			j.SharedWith = []string{"private"}
		}
		if i%11 == 0 {
			at := time.Unix(1, 0)
			j.DeletedAt = &at
		}
		if i%13 == 0 {
			j.State = "queued"
		}
		s.jobs[id] = j
	}
	return s
}

func detachedCatalogPage(s *Storage, filter catalogFilter, page, perPage int) catalogPage {
	selection := newCatalogSelection(page, perPage, "title", "asc")
	for _, job := range s.all() {
		if item, ok := filter.item(job); ok {
			selection.add(item)
		}
	}
	return selection.result()
}

func TestCatalogJSONPageParityAndDetachedResults(t *testing.T) {
	s := jsonCatalogFixture(1000)
	for _, scope := range []string{"mine", "shared"} {
		for _, query := range []string{"", "post 00", "other-name"} {
			filter := catalogFilter{viewer: "viewer", scope: scope, query: query,
				ownerNames: map[string]string{"other": "Other-name"}}
			for _, page := range []int{1, 3, 50} {
				selection := newCatalogSelection(page, 20, "title", "asc")
				got, ok := s.catalogJSONPage(filter, selection)
				want := detachedCatalogPage(s, filter, page, 20)
				if !ok || !reflect.DeepEqual(got, want) {
					t.Fatalf("catalog mismatch: scope=%s query=%s page=%d", scope, query, page)
				}
				if len(selection.rank.values) != 0 {
					t.Fatal("borrowed ranking references retained")
				}
				for _, item := range got.Items {
					if scope == "shared" && (item.OwnerID != "" || item.SharedWith != nil) {
						t.Fatal("shared metadata leaked")
					}
					if len(item.SharedWith) != 0 {
						item.SharedWith[0] = "changed"
						if s.jobs[item.ID].SharedWith[0] == "changed" {
							t.Fatal("page aliases storage")
						}
					}
				}
			}
		}
	}
	if got, ok := s.catalogJSONPage(catalogFilter{viewer: "viewer", scope: "mine"}, newCatalogSelection(1000, 20, "title", "asc")); !ok || len(got.Items) != 0 || got.Total == 0 {
		t.Fatal("deep empty page lost its exact total")
	}
}

func BenchmarkCatalogJSONPage(b *testing.B) {
	for _, n := range []int{1000, 10000, 100000} {
		s := jsonCatalogFixture(n)
		filter := catalogFilter{viewer: "viewer", scope: "mine"}
		for _, mode := range []string{"snapshot", "direct"} {
			b.Run(fmt.Sprintf("%d/%s", n, mode), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					var result catalogPage
					if mode == "snapshot" {
						result = detachedCatalogPage(s, filter, 1, 20)
					} else {
						result, _ = s.catalogJSONPage(filter, newCatalogSelection(1, 20, "title", "asc"))
					}
					if len(result.Items) != 20 || result.Total < 20 {
						b.Fatal("invalid result")
					}
				}
			})
		}
	}
}

func TestCompactCatalogDeepPageParity(t *testing.T) {
	s := jsonCatalogFixture(16000)
	for _, scope := range []string{"mine", "shared"} {
		for _, order := range []string{"updated", "created", "title", "author"} {
			for _, direction := range []string{"asc", "desc"} {
				for _, page := range []int{206, 1000000} {
					filter := catalogFilter{viewer: "viewer", scope: scope, ownerNames: map[string]string{"other": "Other"}}
					var input []catalogItem
					for _, job := range s.all() {
						if item, ok := filter.item(job); ok {
							input = append(input, item)
						}
					}
					want := referenceCatalogPage(input, page, 20, order, direction)
					got, ok := s.catalogJSONPage(filter, newCatalogSelection(page, 20, order, direction))
					if !ok || !reflect.DeepEqual(got, want) {
						t.Fatalf("deep page differs: %s %s %s %d", scope, order, direction, page)
					}
					for _, item := range got.Items {
						if scope == "shared" && (item.OwnerID != "" || item.SharedWith != nil || item.Subscription != nil || item.Error != "") {
							t.Fatal("private metadata leaked")
						}
						if len(item.SharedWith) > 0 {
							item.SharedWith[0] = "changed"
							if s.jobs[item.ID].SharedWith[0] == "changed" {
								t.Fatal("deep page aliases storage")
							}
						}
					}
				}
			}
		}
	}
}

func BenchmarkCatalogJSONPageDeep(b *testing.B) {
	s := jsonCatalogFixture(100000)
	filter := catalogFilter{viewer: "viewer", scope: "mine"}
	for _, mode := range []string{"snapshot", "compact"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var result catalogPage
				if mode == "snapshot" {
					result = detachedCatalogPage(s, filter, 1000, 20)
				} else {
					result, _ = s.catalogJSONPage(filter, newCatalogSelection(1000, 20, "title", "asc"))
				}
				if len(result.Items) != 20 || result.Total < 20000 {
					b.Fatal("invalid deep page")
				}
			}
		})
	}
}

// Independent reference preserves the former search predicate and ordering.
func legacyCatalogSearchItem(f catalogFilter, job Job) (catalogItem, bool) {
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

func TestCatalogSearchNormalizationParity(t *testing.T) {
	s := jsonCatalogFixture(18000)
	for _, job := range s.jobs {
		job.Title = "КОНЦЕРТ " + job.Title + " K"
		job.Author = "Автор İ"
	}
	for _, scope := range []string{"mine", "shared"} {
		for _, query := range []string{"", "концерт", "k", "автор", "имя", "absent"} {
			for _, order := range []string{"title", "author", "updated"} {
				for _, page := range []int{1, 206} {
					filter := catalogFilter{viewer: "viewer", scope: scope, query: query, author: "автор",
						status: "done", ownerNames: map[string]string{"other": "ИМЯ"}}
					var input []catalogItem
					for _, job := range s.jobs {
						if item, ok := legacyCatalogSearchItem(filter, *job); ok {
							input = append(input, item)
						}
					}
					want := referenceCatalogPage(input, page, 20, order, "asc")
					got, ok := s.catalogJSONPage(filter, newCatalogSelection(page, 20, order, "asc"))
					if !ok || !reflect.DeepEqual(got, want) {
						t.Fatalf("search changed: %s %q %s %d", scope, query, order, page)
					}
				}
			}
		}
	}
}

func TestCatalogTextCacheBoundedAndRequestLocal(t *testing.T) {
	f := catalogFilter{}.withTextCache()
	for i := 0; i < 2*catalogTextCacheLimit; i++ {
		name := fmt.Sprintf("Автор-%d", i)
		if f.lowerName(name) != strings.ToLower(name) {
			t.Fatal("normalization changed beyond cache capacity")
		}
	}
	if len(f.textCache) != catalogTextCacheLimit {
		t.Fatal("request cache not bounded")
	}
	next := f.withTextCache()
	if len(next.textCache) != 0 {
		t.Fatal("cache reused across requests")
	}
}

func BenchmarkCatalogSearch(b *testing.B) {
	s := jsonCatalogFixture(100000)
	for _, job := range s.jobs {
		job.Title = "КОНЦЕРТ " + job.Title
		job.Author = "Автор"
	}
	filter := catalogFilter{viewer: "viewer", scope: "shared", query: "концерт", author: "автор",
		ownerNames: map[string]string{"other": "ВЛАДЕЛЕЦ"}}
	for _, mode := range []string{"previous", "optimized"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				selection := newCatalogSelection(1, 20, "title", "asc")
				current := filter
				if mode == "optimized" {
					current = filter.withTextCache()
				}
				for _, job := range s.jobs {
					if mode == "previous" {
						if item, ok := legacyCatalogSearchItem(current, *job); ok {
							selection.add(item)
						}
					} else if item, key, ok := current.itemWithSort(*job, selection.orderBy); ok {
						selection.addWithText(item, key)
					}
				}
				if result := selection.result(); result.Total < 20 || len(result.Items) != 20 {
					b.Fatal("invalid search result")
				}
			}
		})
	}
}
