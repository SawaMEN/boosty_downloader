package server

import (
	"errors"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// Commit one discovery page and its new jobs in the same durable metadata
// transaction. Never enqueue a job before persistence. The storage mutex
// serializes deduplication, import cancellation and the cursor checkpoint.
func (s *Storage) commitImportPage(current AuthorImport, feed boosty.FeedResult, limit int, invalidOffset bool) (AuthorImport, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return current, nil, err
	}
	previous := s.imports[current.ID]
	if previous == nil || previous.State == "canceled" {
		return current, nil, errImportCanceled
	}
	if previous.State != "running" || current.State != "running" ||
		previous.OwnerID != current.OwnerID || previous.Author != current.Author ||
		previous.NextOffset != current.NextOffset || previous.Scanned != current.Scanned ||
		previous.Queued != current.Queued || previous.Skipped != current.Skipped {
		return current, nil, errors.New("изменилось состояние импорта")
	}
	if limit <= 0 || limit > importHardLimit || len(feed.Posts) > importHardLimit {
		return current, nil, errors.New("недопустимый размер страницы импорта")
	}
	if feed.HasMore && (len(feed.Posts) == 0 || feed.NextOffset == "") {
		return current, nil, errors.New("Boosty не подтвердил продолжение списка постов")
	}
	// Only index accessible IDs on this page. Keep the scan under the
	// storage lock so trash, concurrent imports and new jobs are consistent.
	known := importPageKnownPosts(s.jobs, current, feed.Posts, limit-current.Scanned)
	// Manual imports may retry a single unambiguous failed/trashed archive.
	// Scheduled imports never resurrect deleted posts or repeatedly retry failures.
	retry := make(map[string]*Job)
	if !current.Incremental {
		for _, job := range s.jobs {
			if job.OwnerID != current.OwnerID || job.Author != current.Author || known[job.PostID] == importPostUnknown {
				continue
			}
			if _, seen := retry[job.PostID]; seen {
				retry[job.PostID] = nil // ambiguous legacy duplicate
			} else {
				retry[job.PostID] = job
			}
		}
	}
	next := cloneStorageImport(current)
	created := make([]Job, 0, min(len(feed.Posts), limit))
	ids := make([]string, 0, cap(created))
	batchIDs := make(map[string]bool)
	now := time.Now().UTC()
	stop := false
	for _, post := range feed.Posts {
		if next.Scanned >= limit {
			next.Limited = true
			stop = true
			break
		}
		next.Scanned++
		if !post.HasAccess {
			next.Skipped++
			continue
		}
		if !safeArchivePart(post.ID) || !boosty.ValidBlog(post.ID) {
			return current, nil, errors.New("недопустимый идентификатор поста")
		}
		if state := known[post.ID]; state != importPostUnknown {
			if old := retry[post.ID]; old != nil && (old.DeletedAt != nil || old.State == "failed") {
				requested := Job{IncludeComments: next.IncludeComments, IncludeFiles: next.IncludeFiles,
					IncludeVideos: next.IncludeVideos, IncludeAudio: next.IncludeAudio, AutoSync: next.AutoSync}
				retried := manualArchiveRetry(*old, requested, now)
				if post.PublishTime > 0 {
					retried.PublishTime = post.PublishTime
				}
				created = append(created, retried)
				ids = append(ids, old.ID)
				next.Queued++
				delete(retry, post.ID)
				known[post.ID] = importPostKnown
				continue
			}
			// Known posts are not a discovery boundary, including trash on
			// scheduled scans and ambiguous legacy duplicates.
			next.Skipped++
			continue
		}
		id, err := randomHex(12)
		if err != nil {
			return current, nil, err
		}
		if _, exists := s.jobs[id]; exists || batchIDs[id] {
			return current, nil, errors.New("идентификатор архива уже существует")
		}
		batchIDs[id] = true
		known[post.ID] = importPostKnown
		created = append(created, Job{
			ID: id, OwnerID: next.OwnerID, Author: next.Author, PostID: post.ID,
			URL: boosty.PostURLFor(next.Author, post.ID), Title: post.Title, PublishTime: post.PublishTime,
			State: "queued", CreatedAt: now, UpdatedAt: now,
			IncludeComments: next.IncludeComments, IncludeFiles: next.IncludeFiles,
			IncludeVideos: next.IncludeVideos, IncludeAudio: next.IncludeAudio,
			AutoSync: next.AutoSync, Subscription: next.Subscription,
		})
		ids = append(ids, id)
		next.Queued++
	}
	if next.Scanned >= limit && feed.HasMore {
		next.Limited = true
		stop = true
	}
	if stop || !feed.HasMore || feed.NextOffset == "" || len(feed.Posts) == 0 {
		next.State = "done"
		next.Error = ""
		next.LastCheckedAt = now
	} else {
		if invalidOffset || len(feed.NextOffset) > 200 || strings.ContainsAny(feed.NextOffset, "\r\n") || feed.NextOffset == current.NextOffset {
			return current, nil, errors.New("Boosty возвратил повторяющийся или неверный offset списка постов")
		}
		next.NextOffset = feed.NextOffset
	}
	next.UpdatedAt = now
	if err := s.replaceStorageBatchLocked(created, []AuthorImport{next}); err != nil {
		return current, nil, err
	}
	return next, ids, nil
}

type importPostState uint8

const (
	importPostUnknown importPostState = iota
	importPostKnown
	importPostTrashed
)

// At most one entry per accessible ID in the remaining page prefix, not
// per archive. Trash wins over active duplicates even in damaged legacy
// inventories. Nothing is cached across pages or metadata generations.
func importPageKnownPosts(jobs map[string]*Job, current AuthorImport, posts []boosty.FeedPost, remaining int) map[string]importPostState {
	count := min(len(posts), max(0, remaining))
	known := make(map[string]importPostState, count)
	for _, post := range posts[:count] {
		if post.HasAccess {
			known[post.ID] = importPostUnknown
		}
	}
	if len(known) == 0 {
		return known
	}
	for _, job := range jobs {
		if job.OwnerID != current.OwnerID || job.Author != current.Author {
			continue
		}
		state, wanted := known[job.PostID]
		if !wanted || state == importPostTrashed {
			continue
		}
		if job.DeletedAt != nil {
			known[job.PostID] = importPostTrashed
		} else {
			known[job.PostID] = importPostKnown
		}
	}
	return known
}
