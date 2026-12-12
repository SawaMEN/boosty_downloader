package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type directPauseKey struct{}

type directPauseCheckpoint struct {
	root  string
	job   Job
	asset string
}

func withDirectPauseCheckpoint(ctx context.Context, root string, job Job, asset string) context.Context {
	return context.WithValue(ctx, directPauseKey{}, directPauseCheckpoint{root: root, job: job, asset: asset})
}

func logCheckpointError(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "download checkpoint:", err)
	}
}

func restoreMediaPauseCheckpoint(ctx context.Context, dest string) error {
	checkpoint, ok := ctx.Value(directPauseKey{}).(directPauseCheckpoint)
	if !ok {
		return nil
	}
	// A refresh stage can already contain a hardlink to the live archive.
	// Never overwrite that file or its pending metadata.
	if _, err := os.Lstat(dest); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	err := restoreDirectDownloadCheckpoint(ctx, checkpoint.root, checkpoint.job, downloadQuality(ctx), checkpoint.asset, dest)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	if fatalArchiveMediaError(err) {
		return err
	}
	// Stale or damaged checkpoints are not trusted. Restore removes any
	// failed copy; rebuild the budget before a clean network transfer.
	logCheckpointError(err)
	return reconcileArchiveStorageBudget(ctx)
}

func saveMediaPauseCheckpoint(ctx context.Context, dest string) {
	checkpoint, ok := ctx.Value(directPauseKey{}).(directPauseCheckpoint)
	run, running := ctx.Value(downloadRunKey{}).(*downloadRun)
	if !ok || !running || !run.pause.Load() || !errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	partial, err := readPartialMedia(dest + ".part.meta")
	if err != nil {
		return // no resumable direct response (including segmented streams)
	}
	info, err := os.Lstat(dest + ".part")
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() >= partial.Total {
		return
	}
	run.phase.Store("Сохранение паузы")
	saveCtx, cancel := context.WithTimeout(withoutMediaStageBudget(context.WithoutCancel(ctx)), 10*time.Minute)
	defer cancel()
	if err := reconcileArchiveStorageBudget(saveCtx); err != nil {
		run.pauseErr = errors.Join(run.pauseErr, err)
		return
	}
	run.pauseErr = errors.Join(run.pauseErr, persistDirectDownloadCheckpoint(saveCtx, checkpoint.root, checkpoint.job, downloadQuality(ctx), checkpoint.asset, dest, true))
}

func discardJobDownloadCheckpoint(root string, job Job) error {
	path, err := downloadCheckpointDir(root, job)
	if err != nil {
		return err
	}
	return durableRevisionRestoreRemove(root, path)
}

// Runs before workers, after metadata and archive journal recovery. Retain
// only checkpoints associated with a live queued, running or paused job.
func cleanupDownloadCheckpoints(root string, jobs map[string]*Job) error {
	base := filepath.Join(root, downloadCheckpointTree)
	if info, err := purgeSafePath(root, base); err != nil || info == nil {
		return err
	}
	keep := make(map[string]bool)
	for _, job := range jobs {
		if job == nil || job.DeletedAt != nil ||
			(job.State != "queued" && job.State != "running" && !isPausedDownload(*job)) {
			continue
		}
		path, err := downloadCheckpointDir(root, *job)
		if err != nil {
			return err
		}
		keep[path] = true
	}
	return filepath.WalkDir(base, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == base {
			return nil
		}
		rel, err := filepath.Rel(base, path)
		if err != nil {
			return err
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) > 5 || !entry.IsDir() || !safeArchivePart(entry.Name()) {
			return errors.New("unexpected download checkpoint directory entry")
		}
		if len(parts) == 4 && !keep[path] {
			if err := durableRevisionRestoreRemove(root, path); err != nil {
				return err
			}
			return filepath.SkipDir
		}
		if len(parts) == 5 {
			if strings.HasPrefix(entry.Name(), ".pending-") {
				if err := durableRevisionRestoreRemove(root, path); err != nil {
					return err
				}
			} else if !validCheckpointSHA256(entry.Name()) {
				return errors.New("unexpected download checkpoint identifier")
			}
			return filepath.SkipDir
		}
		return nil
	})
}

// Startup runs before HTTP admission and workers. Snapshot only immutable
// identities while holding the same generation guard used by other readers.
func (s *Storage) recoverDownloadCheckpoints() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	jobs := make(map[string]*Job, len(s.jobs))
	for id, job := range s.jobs {
		if job == nil {
			return errors.New("nil job in checkpoint recovery")
		}
		copy := cloneStorageJob(*job)
		jobs[id] = &copy
	}
	return cleanupDownloadCheckpoints(s.root, jobs)
}
