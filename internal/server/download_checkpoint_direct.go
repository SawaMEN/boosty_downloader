package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const checkpointRecordName = "checkpoint.json"
const checkpointPayloadName = "payload.part"

type directDownloadCheckpoint struct {
	Version int          `json:"version"`
	Job     string       `json:"job"`
	Size    int64        `json:"size"`
	SHA256  string       `json:"sha256"`
	Partial partialMedia `json:"partial"`
}

func validCheckpointSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == sha256.Size && hex.EncodeToString(b) == s
}

func (c directDownloadCheckpoint) valid(fingerprint string) bool {
	h := http.Header{"Etag": []string{c.Partial.Validator}}
	return c.Version == 1 && validCheckpointSHA256(fingerprint) &&
		c.Job == fingerprint && c.Size > 0 && c.Size < c.Partial.Total &&
		c.Partial.Total <= maxArchiveMediaSize && validCheckpointSHA256(c.SHA256) &&
		validCheckpointSHA256(c.Partial.URLSHA256) && validCheckpointSHA256(c.Partial.FinalURLSHA256) &&
		c.Partial.Validator != "" && usableValidator(h) == c.Partial.Validator
}

func directCheckpointPath(root string, j Job, asset string) (string, error) {
	if !safeArchivePart(asset) {
		return "", errors.New("invalid checkpoint asset")
	}
	jobDir, err := downloadCheckpointDir(root, j)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(asset))
	path := filepath.Join(jobDir, hex.EncodeToString(sum[:]))
	if _, err := purgeSafePath(root, path); err != nil {
		return "", err
	}
	return path, nil
}

// The data directory is private and locked by the service. Callers must also
// serialize checkpoint mutations with the archive/owner gates. Sync all new
// parent entries, not just the leaf directory, before publishing a checkpoint.
func prepareCheckpointParent(root, parent string) error {
	if _, err := purgeSafePath(root, parent); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return err
	}
	if info, err := purgeSafePath(root, parent); err != nil || info == nil {
		return errors.New("unsafe checkpoint parent")
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(parent)
	if err != nil {
		return err
	}
	for ; dir != base; dir = filepath.Dir(dir) {
		if err := syncMetadataDirectory(dir); err != nil {
			return err
		}
	}
	return syncMetadataDirectory(base)
}

// Copy into a new private file. Never overwrite an existing destination.
// Account for peak disk use and hash the exact bytes that are copied.
func copyDirectCheckpoint(ctx context.Context, source, target string, size int64) (string, error) {
	if size <= 0 || size > maxArchiveMediaSize {
		return "", errors.New("invalid checkpoint payload size")
	}
	in, err := openArchiveRegular(filepath.Dir(source), filepath.Base(source))
	if err != nil {
		return "", err
	}
	defer in.Close()
	before, err := in.Stat()
	if err != nil || before.Size() != size {
		return "", errors.New("checkpoint source size mismatch")
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	n, copyErr := guardedCopy(ctx, io.MultiWriter(out, hash), io.LimitReader(in, size+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
		return "", err
	}
	after, err := in.Stat()
	if err != nil || n != size || after.Size() != size || !after.ModTime().Equal(before.ModTime()) {
		return "", errors.New("checkpoint source changed during copy")
	}
	current, err := os.Lstat(source)
	if err != nil || !os.SameFile(before, current) || !current.ModTime().Equal(before.ModTime()) {
		return "", errors.New("checkpoint source replaced during copy")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// Save a stopped direct transfer without modifying the live archive or source.
// The caller supplies a fresh bounded context after the worker stops writing.
// Existing committed checkpoints are never overwritten by this primitive.
func saveDirectDownloadCheckpoint(ctx context.Context, root string, j Job, quality, asset, source string) error {
	return persistDirectDownloadCheckpoint(ctx, root, j, quality, asset, source, false)
}

func persistDirectDownloadCheckpoint(ctx context.Context, root string, j Job, quality, asset, source string, replace bool) error {
	fingerprint, err := downloadCheckpointFingerprint(j, quality)
	if err != nil {
		return err
	}
	target, err := directCheckpointPath(root, j, asset)
	if err != nil {
		return err
	}
	partial, err := readPartialMedia(source + ".part.meta")
	if err != nil {
		return err
	}
	info, err := os.Lstat(source + ".part")
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("missing regular checkpoint source")
	}
	record := directDownloadCheckpoint{Version: 1, Job: fingerprint, Size: info.Size(), Partial: partial}
	// Check the source metadata before allocating disk space.
	record.SHA256 = fingerprint
	if !record.valid(fingerprint) {
		return errors.New("direct download cannot be resumed safely")
	}
	exists := false
	if _, err := os.Lstat(target); err == nil {
		if !replace {
			return errors.New("checkpoint already exists")
		}
		exists = true
	} else if !os.IsNotExist(err) {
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
	defer os.RemoveAll(stage)
	record.SHA256, err = copyDirectCheckpoint(ctx, source+".part", filepath.Join(stage, checkpointPayloadName), record.Size)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := writeBudgetedArchiveFile(ctx, filepath.Join(stage, checkpointRecordName), raw); err != nil {
		return err
	}
	if err := syncMetadataDirectory(stage); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if exists {
		// Atomically swap whole directories; the old complete checkpoint
		// remains at stage until the new name is durable.
		if err := unix.Renameat2(unix.AT_FDCWD, stage, unix.AT_FDCWD, target, unix.RENAME_EXCHANGE); err != nil {
			return err
		}
	} else if err := os.Rename(stage, target); err != nil {
		return err
	}
	return syncMetadataDirectory(parent)
}

// Restore only into an empty private stage. The existing HTTP range logic
// still checks the requested and final URLs, strong ETag and Content-Range.
// Keep the original checkpoint until the caller durably completes the job.
func restoreDirectDownloadCheckpoint(ctx context.Context, root string, j Job, quality, asset, dest string) (err error) {
	fingerprint, err := downloadCheckpointFingerprint(j, quality)
	if err != nil {
		return err
	}
	path, err := directCheckpointPath(root, j, asset)
	if err != nil {
		return err
	}
	raw, err := videoPublicationReadFile(path, checkpointRecordName, 4096)
	if err != nil {
		return err
	}
	var record directDownloadCheckpoint
	if err := json.Unmarshal(raw, &record); err != nil || !record.valid(fingerprint) {
		return errors.New("invalid or stale direct download checkpoint")
	}
	part, meta := dest+".part", dest+".part.meta"
	for _, p := range []string{dest, part, meta} {
		if _, err := os.Lstat(p); err == nil {
			return errors.New("checkpoint restore target already exists")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	// The caller owns the target stage exclusively.
	defer func() {
		if err != nil {
			_ = os.Remove(part)
			_ = os.Remove(meta)
		}
	}()
	digest, err := copyDirectCheckpoint(ctx, filepath.Join(path, checkpointPayloadName), part, record.Size)
	if err != nil {
		return err
	}
	if digest != record.SHA256 {
		return errors.New("checkpoint SHA-256 mismatch")
	}
	raw, err = json.Marshal(record.Partial)
	if err != nil {
		return err
	}
	if err = writeBudgetedArchiveFile(ctx, meta, raw); err != nil {
		return err
	}
	return syncMetadataDirectory(filepath.Dir(dest))
}
