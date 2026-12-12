package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
	"golang.org/x/sys/unix"
)

const completedPauseRecordName = "completed.json"
const completedPausePayloadName = "payload"

type completedPauseAsset struct {
	key, identity, path, digest string
	size                        int64
}

type completedPauseRecord struct {
	Version  int
	Job      string
	Identity string
	Size     int64
	SHA256   string
}

// Completed media is a snapshot, not an incomplete byte range. Bind it
// conservatively to the exact post representation, media descriptor and
// selected quality. Do not retain source URLs or signed parameters in JSON.
func completedMediaIdentity(post []byte, media boosty.Media, quality string) string {
	if len(post) == 0 || media.ID == "" {
		return ""
	}
	sum := sha256.Sum256(post)
	raw, err := json.Marshal(struct {
		Post    string
		Media   boosty.Media
		Quality string
	}{hex.EncodeToString(sum[:]), media, quality})
	if err != nil {
		return ""
	}
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func completedPausePath(root string, job Job, key string) (string, error) {
	return directCheckpointPath(root, job, "completed-"+key)
}

func (r completedPauseRecord) valid(job, identity string) bool {
	return r.Version == 1 && r.Job == job && validCheckpointSHA256(job) &&
		r.Identity == identity && validCheckpointSHA256(identity) &&
		r.Size > 0 && r.Size <= maxArchiveMediaSize && validCheckpointSHA256(r.SHA256)
}

// Like archive revision snapshots, these links are immutable. Writers always
// replace stage pathnames atomically, never truncate shared inodes in place.
// Count the additional logical pathname but not another physical payload.
func linkCompletedPausePayload(ctx context.Context, source, target string, size int64, digest string) error {
	n, actual, err := fileDigestContext(ctx, source)
	if err != nil {
		return err
	}
	if n != size || actual != digest {
		return errors.New("completed checkpoint SHA-256 or size mismatch")
	}
	file, err := openArchiveRegular(filepath.Dir(source), filepath.Base(source))
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() != size {
		return errors.New("completed checkpoint source changed")
	}
	if err := file.Sync(); err != nil {
		return err
	}
	release, err := acquireMediaDiskWrite(ctx)
	if err != nil {
		return err
	}
	defer release()
	b, _ := ctx.Value(storageBudgetKey{}).(*storageBudget)
	if b != nil {
		b.mu.Lock()
		defer b.mu.Unlock()
		if err := b.checkLocked(0); err != nil {
			return err
		}
		if b.maxUser > 0 && size > b.maxUser-b.used {
			return errStorageUserQuota
		}
	}
	if err := os.Link(source, target); err != nil {
		return err
	}
	linked, err := os.Lstat(target)
	if err != nil || !linked.Mode().IsRegular() || !os.SameFile(info, linked) {
		_ = os.Remove(target)
		return errors.New("completed checkpoint link changed")
	}
	if b != nil {
		b.used += size
	}
	return nil
}

func persistCompletedPauseAsset(ctx context.Context, root string, job Job, a completedPauseAsset) error {
	fingerprint, err := downloadCheckpointFingerprint(job, downloadQuality(ctx))
	if err != nil {
		return err
	}
	record := completedPauseRecord{Version: 1, Job: fingerprint, Identity: a.identity, Size: a.size, SHA256: a.digest}
	if !record.valid(fingerprint, a.identity) {
		return errors.New("invalid completed checkpoint")
	}
	target, err := completedPausePath(root, job, a.key)
	if err != nil {
		return err
	}
	parent := filepath.Dir(target)
	if err := prepareCheckpointParent(root, parent); err != nil {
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
	if err := linkCompletedPausePayload(ctx, a.path, filepath.Join(stage, completedPausePayloadName), a.size, a.digest); err != nil {
		return err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage, completedPauseRecordName), raw); err != nil {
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

func saveCompletedPauseAssets(ctx context.Context, root string, job Job, assets []completedPauseAsset) {
	run, ok := ctx.Value(downloadRunKey{}).(*downloadRun)
	if !ok || !run.pause.Load() || !errors.Is(ctx.Err(), context.Canceled) || len(assets) == 0 {
		return
	}
	run.phase.Store("Сохранение готовых файлов")
	saveCtx, cancel := context.WithTimeout(withoutMediaStageBudget(context.WithoutCancel(ctx)), 10*time.Minute)
	defer cancel()
	if err := reconcileArchiveStorageBudget(saveCtx); err != nil {
		run.pauseErr = errors.Join(run.pauseErr, err)
		return
	}
	for _, asset := range assets {
		if !run.pause.Load() {
			return
		}
		if err := saveCtx.Err(); err != nil {
			run.pauseErr = errors.Join(run.pauseErr, err)
			return
		}
		if err := persistCompletedPauseAsset(saveCtx, root, job, asset); err != nil {
			run.pauseErr = errors.Join(run.pauseErr, err)
		}
	}
}

// A missing, changed or corrupt record is a cache miss. Never replace a
// published file: dest is the private archive stage, and only the final
// rename can replace an old stage pathname. Keep the durable checkpoint
// until the entire archive transaction has committed.
func restoreCompletedPauseAsset(ctx context.Context, identity, dest string) (int64, string, bool, error) {
	checkpoint, ok := ctx.Value(directPauseKey{}).(directPauseCheckpoint)
	if !ok || identity == "" {
		return 0, "", false, nil
	}
	path, err := completedPausePath(checkpoint.root, checkpoint.job, checkpoint.asset)
	if err != nil {
		return 0, "", false, err
	}
	raw, err := videoPublicationReadFile(path, completedPauseRecordName, 4096)
	if err != nil {
		return 0, "", false, nil
	}
	fingerprint, err := downloadCheckpointFingerprint(checkpoint.job, downloadQuality(ctx))
	if err != nil {
		return 0, "", false, err
	}
	var record completedPauseRecord
	if json.Unmarshal(raw, &record) != nil || !record.valid(fingerprint, identity) {
		return 0, "", false, nil
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".completed-")
	if err != nil {
		return 0, "", false, err
	}
	defer os.RemoveAll(stage)
	target := filepath.Join(stage, completedPausePayloadName)
	if err := linkCompletedPausePayload(ctx, filepath.Join(path, completedPausePayloadName), target, record.Size, record.SHA256); err != nil {
		if fatalArchiveMediaError(err) {
			return 0, "", false, err
		}
		return 0, "", false, nil
	}
	if err := os.Rename(target, dest); err != nil {
		_ = os.Remove(target)
		_ = reconcileArchiveStorageBudget(ctx)
		return 0, "", false, err
	}
	if err := os.RemoveAll(stage); err != nil {
		return 0, "", false, err
	}
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return 0, "", false, err
	}
	return record.Size, record.SHA256, true, nil
}
