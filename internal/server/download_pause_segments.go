package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const pauseSegmentManifest = "segments.json"
const maxPauseSegmentManifest = 2 << 20

type pauseSegmentEntry struct {
	URLHash   string
	FinalHash string
	Offset    int64
	Length    int64
	Size      int64
	Total     int64
	ETag      string
	SHA256    string
}

type pauseSegmentRecord struct {
	Version int
	Job     string
	Entries []pauseSegmentEntry
}

func (e pauseSegmentEntry) valid() bool {
	tag := strongSegmentETag(http.Header{"Etag": []string{e.ETag}})
	return validCheckpointSHA256(e.URLHash) && validCheckpointSHA256(e.FinalHash) &&
		validCheckpointSHA256(e.SHA256) && tag != "" && tag == e.ETag && len(tag) <= 1024 &&
		e.Size > 0 && e.Size <= maxHLSSegmentBytes && e.Total >= e.Size &&
		e.Total <= maxArchiveMediaSize && e.Offset >= 0 && e.Offset <= e.Total-e.Size &&
		((e.Length == 0 && e.Offset == 0 && e.Size == e.Total) || e.Length == e.Size)
}

func pauseSegmentPath(checkpoint directPauseCheckpoint) (string, error) {
	return directCheckpointPath(checkpoint.root, checkpoint.job, "segments-"+checkpoint.asset)
}

// Restore only bounded, verified cache bytes into the private remux attempt.
// URL hashes are used solely as lookup keys; the normal conditional range
// probe still revalidates the live resource before any bytes are reused.
func (c *verifiedSegmentCache) loadPauseSegments(ctx context.Context, checkpoint directPauseCheckpoint) error {
	path, err := pauseSegmentPath(checkpoint)
	if err != nil {
		return err
	}
	raw, err := videoPublicationReadFile(path, pauseSegmentManifest, maxPauseSegmentManifest)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	fingerprint, err := downloadCheckpointFingerprint(checkpoint.job, downloadQuality(ctx))
	if err != nil {
		return err
	}
	var record pauseSegmentRecord
	if json.Unmarshal(raw, &record) != nil || record.Version != 1 || record.Job != fingerprint ||
		len(record.Entries) > verifiedSegmentCacheMaxEntries {
		return errors.New("invalid paused segment manifest")
	}
	var total int64
	seen := make(map[videoSegmentKey]bool, len(record.Entries))
	for _, e := range record.Entries {
		key := videoSegmentKey{url: e.URLHash, offset: e.Offset, length: e.Length}
		if !e.valid() || seen[key] || e.Size > verifiedSegmentCacheMaxBytes-total {
			return errors.New("invalid paused segment inventory")
		}
		seen[key] = true
		total += e.Size
	}
	for i, e := range record.Entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !c.ensureDir() {
			return errors.New("could not restore segment cache")
		}
		c.serial++
		name := fmt.Sprintf("segment-%06d", c.serial)
		dest := filepath.Join(c.dir, name)
		digest, err := copyDirectCheckpoint(ctx, filepath.Join(path, fmt.Sprintf("segment-%06d", i+1)), dest, e.Size)
		if err != nil || digest != e.SHA256 {
			_ = os.Remove(dest)
			if reconcileErr := reconcileArchiveStorageBudget(ctx); reconcileErr != nil {
				return reconcileErr
			}
			continue
		}
		c.bytes += e.Size
		c.entries[videoSegmentKey{url: e.URLHash, offset: e.Offset, length: e.Length}] = cachedVideoSegment{
			name: name, etag: e.ETag, digest: digest, finalURL: e.FinalHash, size: e.Size, total: e.Total,
		}
	}
	return nil
}

// Called under cache.mu after segment workers join. This is optional cached
// data, never a published video. Retain the old complete cache on failure.
func (c *verifiedSegmentCache) savePauseSegments(ctx context.Context) {
	run, ok := ctx.Value(downloadRunKey{}).(*downloadRun)
	checkpoint, hasCheckpoint := ctx.Value(directPauseKey{}).(directPauseCheckpoint)
	if !ok || !hasCheckpoint || !run.pause.Load() || !errors.Is(ctx.Err(), context.Canceled) || len(c.entries) == 0 {
		return
	}
	saveCtx, cancel := context.WithTimeout(withoutMediaStageBudget(context.WithoutCancel(ctx)), 10*time.Minute)
	defer cancel()
	if err := c.persistPauseSegments(saveCtx, checkpoint); err != nil {
		run.pauseErr = errors.Join(run.pauseErr, err)
	}
}

func (c *verifiedSegmentCache) persistPauseSegments(ctx context.Context, checkpoint directPauseCheckpoint) error {
	fingerprint, err := downloadCheckpointFingerprint(checkpoint.job, downloadQuality(ctx))
	if err != nil {
		return err
	}
	target, err := pauseSegmentPath(checkpoint)
	if err != nil {
		return err
	}
	parent := filepath.Dir(target)
	if err := prepareCheckpointParent(checkpoint.root, parent); err != nil {
		return err
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(parent, ".pending-")
	if err != nil {
		return err
	}
	defer func() {
		_ = os.RemoveAll(stage)
		_ = reconcileArchiveStorageBudget(ctx)
	}()
	record := pauseSegmentRecord{Version: 1, Job: fingerprint}
	for key, item := range c.entries {
		e := pauseSegmentEntry{URLHash: key.url, FinalHash: item.finalURL, Offset: key.offset, Length: key.length,
			Size: item.size, Total: item.total, ETag: item.etag, SHA256: item.digest}
		if !e.valid() {
			continue
		}
		dest := filepath.Join(stage, fmt.Sprintf("segment-%06d", len(record.Entries)+1))
		digest, err := copyDirectCheckpoint(ctx, filepath.Join(c.dir, item.name), dest, item.size)
		if err != nil || digest != item.digest {
			return errors.New("could not persist verified segment")
		}
		record.Entries = append(record.Entries, e)
	}
	if len(record.Entries) == 0 {
		return nil
	}
	raw, err := json.Marshal(record)
	if err != nil || len(raw) > maxPauseSegmentManifest {
		return errors.New("paused segment manifest too large")
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage, pauseSegmentManifest), raw); err != nil {
		return err
	}
	if err := syncMetadataDirectory(stage); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, target, unix.RENAME_EXCHANGE); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if err := os.Rename(stage, target); err != nil {
		return err
	}
	return syncMetadataDirectory(parent)
}
