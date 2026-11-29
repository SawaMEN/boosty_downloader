package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// Measure durable JSON writes, not CDN/network speed. Both paths begin
// with the same existing inventory and discover the same twenty posts.
// Fixture setup is outside the timed section.
func BenchmarkImportPagePersistence(b *testing.B) {
	for _, count := range []int{1000, 10000} {
		for _, mode := range []string{"per-post", "atomic-page"} {
			b.Run(fmt.Sprintf("%d/%s", count, mode), func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					root := b.TempDir()
					key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
					s, err := newStorage(root, key)
					if err != nil {
						b.Fatal(err)
					}
					now := time.Now().UTC()
					v := AuthorImport{ID: "bench-import", OwnerID: "owner", Author: "creator", State: "running", CreatedAt: now}
					jobs := make([]Job, 0, count)
					for n := 0; n < count; n++ {
						id := fmt.Sprintf("old-%d", n)
						jobs = append(jobs, Job{ID: id, OwnerID: v.OwnerID, Author: v.Author, PostID: id, State: "done", CreatedAt: now})
					}
					s.mu.Lock()
					err = s.replaceStorageBatchLocked(jobs, []AuthorImport{v})
					s.mu.Unlock()
					if err != nil {
						b.Fatal(err)
					}
					feed := boosty.FeedResult{HasMore: true, NextOffset: "next"}
					for n := 0; n < 20; n++ {
						feed.Posts = append(feed.Posts, boosty.FeedPost{ID: fmt.Sprintf("new-%d", n), HasAccess: true})
					}
					b.StartTimer()
					if mode == "per-post" {
						for _, post := range feed.Posts {
							id, err := randomHex(12)
							if err != nil {
								b.Fatal(err)
							}
							_, created, err := s.createUniqueJob(Job{ID: id, OwnerID: v.OwnerID, Author: v.Author,
								PostID: post.ID, URL: boosty.PostURLFor(v.Author, post.ID), State: "queued", CreatedAt: now})
							if err != nil || !created {
								b.Fatalf("legacy persistence: %v", err)
							}
							v.Scanned++
							v.Queued++
						}
						if err := s.updateImport(v); err != nil {
							b.Fatal(err)
						}
						v.NextOffset = feed.NextOffset
						if err := s.updateImport(v); err != nil {
							b.Fatal(err)
						}
					} else {
						next, ids, err := s.commitImportPage(v, feed, importHardLimit, false)
						if err != nil || len(ids) != 20 || next.Scanned != 20 || next.NextOffset != "next" {
							b.Fatalf("batch persistence: %v", err)
						}
					}
					b.StopTimer()
					if got := s.queued(); len(got) != 20 {
						b.Fatalf("expected 20 queued jobs, got %d", len(got))
					}
				}
			})
		}
	}
}

// Isolate deduplication allocations from durable checkpoint serialization.
func BenchmarkImportPageDeduplication(b *testing.B) {
	current := AuthorImport{OwnerID: "owner", Author: "creator"}
	jobs := make(map[string]*Job, 100000)
	for i := 0; i < 100000; i++ {
		id := fmt.Sprintf("post-%d", i)
		jobs[id] = &Job{ID: id, OwnerID: current.OwnerID, Author: current.Author, PostID: id}
	}
	posts := make([]boosty.FeedPost, 20)
	for i := range posts {
		posts[i] = boosty.FeedPost{ID: fmt.Sprintf("post-%d", 99990+i), HasAccess: true}
	}
	for _, mode := range []string{"full-author", "page-only"} {
		b.Run(mode, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				matches := 0
				if mode == "full-author" {
					known := make(map[string]bool)
					for _, job := range jobs {
						if job.OwnerID == current.OwnerID && job.Author == current.Author {
							known[job.PostID] = known[job.PostID] || job.DeletedAt != nil
						}
					}
					for _, post := range posts {
						if _, ok := known[post.ID]; ok {
							matches++
						}
					}
				} else {
					known := importPageKnownPosts(jobs, current, posts, len(posts))
					for _, post := range posts {
						if known[post.ID] != importPostUnknown {
							matches++
						}
					}
				}
				if matches != 10 {
					b.Fatal("incorrect deduplication")
				}
			}
		})
	}
}
