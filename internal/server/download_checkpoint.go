package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
)

const downloadCheckpointTree = "download-checkpoints"

// Keep unpublished download data outside library and revisions. The job
// component prevents reuse by a new task for the same post. No raw CDN URL
// is used as a path or persisted as part of this identity.
func downloadCheckpointDir(root string, j Job) (string, error) {
	if !safeArchivePart(j.OwnerID) || !safeArchivePart(j.Author) ||
		!safeArchivePart(j.PostID) || !safeArchivePart(j.ID) {
		return "", errors.New("invalid download checkpoint identity")
	}
	path := filepath.Join(root, downloadCheckpointTree, j.OwnerID, j.Author, j.PostID, j.ID)
	if _, err := purgeSafePath(root, path); err != nil {
		return "", err
	}
	return path, nil
}

// Bind checkpoints to an archive generation and its effective download
// options. Mutable queue status, priority, progress and ACL are not part of
// the identity; callers must separately revalidate current authorization.
func downloadCheckpointFingerprint(j Job, quality string) (string, error) {
	if !safeArchivePart(j.OwnerID) || !safeArchivePart(j.Author) ||
		!safeArchivePart(j.PostID) || !safeArchivePart(j.ID) ||
		j.CreatedAt.IsZero() || j.DeletedAt != nil || !validExcludedMedia(j.ExcludedMedia) || !validReloadMedia(j.ReloadMedia) {
		return "", errors.New("invalid download checkpoint job")
	}
	if quality == "" {
		quality = "best"
	}
	if !validDownloadQuality(quality) {
		return "", errors.New("invalid download checkpoint quality")
	}
	excluded := slices.Clone(j.ExcludedMedia)
	slices.Sort(excluded)
	excluded = slices.Compact(excluded)
	if len(excluded) == 0 {
		excluded = nil
	}
	// Encode an explicit versioned schema rather than hashing the entire
	// mutable Job. UTC removes differences in timestamp representation.
	identity := struct {
		Version                                               int
		Owner, Author, Post, JobID, Created, Capture, Quality string
		Comments, Files, Videos, Audio                        bool
		Excluded                                              []string
		Reload                                                []string `json:",omitempty"`
	}{
		Version: 1, Owner: j.OwnerID, Author: j.Author, Post: j.PostID,
		JobID: j.ID, Created: j.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		Capture: j.ArchiveUpdatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00"),
		Quality: quality, Comments: j.IncludeComments, Files: j.IncludeFiles,
		Videos: j.IncludeVideos, Audio: j.IncludeAudio, Excluded: excluded, Reload: j.ReloadMedia,
	}
	raw, err := json.Marshal(identity)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
