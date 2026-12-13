package server

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SawaMEN/boosty_downloader/internal/boosty"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Storage struct {
	mu                            sync.Mutex
	blobMu                        sync.Mutex
	videoPublicationMu            sync.Mutex
	archiveUpdateMu               sync.Mutex
	root                          string
	key                           []byte
	metadataMutationEpoch         uint64
	jobEvents                     *jobEventLedger
	jobSnapshots                  map[string]cachedJobSnapshot
	jobSnapshotSerial             uint64
	jobs                          map[string]*Job
	authors                       map[string][]string
	imports                       map[string]*AuthorImport
	shadow                        *sqliteShadow
	primary                       *sqliteMetadata    // internal SQL-first adapter; never enabled by production configuration
	primaryFatal                  error              // no further writes after unresolvable SQL/JSON divergence
	purgeCheckpoint               func(string) error // crash/failure injection in tests only
	restoreCheckpoint             func(string) error // crash/failure injection in tests only
	videoCheckpoint               func(string) error // video journal crash/failure injection
	archiveUpdateCheckpoint       func(string) error // whole-archive crash/failure injection
	sqliteHistoryCheckpoint       func(string) error
	sqliteHistoryDeleteCheckpoint func(string) error
	gates                         *archiveGates
}

// CapturedSubscription is a snapshot of the owner's Boosty subscription
// when their account was checked. It is NOT a claim about the post's minimum
// required tier, and never grants access to another owner's archive.
type CapturedSubscription struct {
	Level      string    `json:"level,omitempty"`
	LevelID    string    `json:"levelId,omitempty"`
	Price      int64     `json:"price,omitempty"`
	Paid       bool      `json:"paid"`
	Paused     bool      `json:"paused,omitempty"`
	ObservedAt time.Time `json:"observedAt"`
	Source     string    `json:"source"`
}

func captureSubscription(author boosty.SubscriptionAuthor, at time.Time) *CapturedSubscription {
	return &CapturedSubscription{
		Level: author.Level, LevelID: author.LevelID, Price: author.Price, Paid: author.Paid, Paused: author.Paused,
		ObservedAt: at.UTC(), Source: "boosty_subscriptions",
	}
}

type Job struct {
	ID               string                  `json:"id"`
	URL              string                  `json:"url"`
	Author           string                  `json:"author"`
	PostID           string                  `json:"postId"`
	Title            string                  `json:"title"`
	PublishTime      int64                   `json:"publishTime,omitempty"`
	State            string                  `json:"state"`
	Priority         int                     `json:"priority,omitempty"`
	Error            string                  `json:"error,omitempty"`
	CreatedAt        time.Time               `json:"createdAt"`
	UpdatedAt        time.Time               `json:"updatedAt"`
	ArchiveUpdatedAt time.Time               `json:"archiveUpdatedAt,omitempty"`
	IncludeComments  bool                    `json:"includeComments"`
	IncludeFiles     bool                    `json:"includeFiles"`
	IncludeVideos    bool                    `json:"includeVideos"`
	IncludeAudio     bool                    `json:"includeAudio"`
	ExcludedMedia    []string                `json:"excludedMedia,omitempty"`
	ReloadMedia      []string                `json:"reloadMedia,omitempty"`
	Category         string                  `json:"category,omitempty"`
	Tags             []string                `json:"tags,omitempty"`
	AutoSync         bool                    `json:"autoSync"`
	DoneFiles        int                     `json:"doneFiles"`
	TotalFiles       int                     `json:"totalFiles"`
	CommentsPartial  bool                    `json:"commentsPartial"`
	OwnerID          string                  `json:"ownerId"`
	SharedWith       []string                `json:"sharedWith,omitempty"`
	SharedForAll     bool                    `json:"sharedForAll,omitempty"`
	DeletedAt        *time.Time              `json:"deletedAt,omitempty"`
	Subscription     *CapturedSubscription   `json:"subscription,omitempty"`
	RequiredTier     *boosty.PostRequirement `json:"requiredTier,omitempty"`
}

func newStorage(root, keyString string) (*Storage, error) {
	return newStorageMode(root, keyString, false, nil)
}

// The experimental SQL startup caller must own the OS data-directory lock.
// No public server option invokes it until activation and shutdown are audited.
func newStorageMode(root, keyString string, sqlPrimary bool, checkpoint func(string) error) (*Storage, error) {
	key, e := base64.StdEncoding.DecodeString(keyString)
	if e != nil || len(key) != 32 {
		return nil, errors.New("BD_SECRET_KEY должен содержать 32 байта в base64")
	}
	if e = os.MkdirAll(root, 0700); e != nil {
		return nil, e
	}
	if e = os.Chmod(root, 0700); e != nil {
		return nil, e
	}
	if e = recoverSQLiteRollbackLocked(root, nil); e != nil {
		return nil, fmt.Errorf("SQLite rollback recovery failed: %w", e)
	}
	backend, backendErr := readSQLiteBackendSelection(root)
	if backendErr != nil {
		return nil, fmt.Errorf("metadata backend selection failed: %w", backendErr)
	}
	if sqlPrimary {
		if backend != "sqlite" {
			return nil, errors.New("experimental SQL startup requires an explicit SQLite selector")
		}
		if _, err := os.Lstat(filepath.Join(root, sqliteCutoverIntentName)); err == nil {
			return nil, errors.New("experimental SQL startup refuses a pending cutover rehearsal")
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	} else if backend != "json" {
		return nil, errors.New("SQLite-primary backend is selected but production Storage is not yet supported")
	}
	// Repair an interrupted cross-file metadata commit before parsing either
	// JSON store or accepting any background work. Invalid journals fail closed.
	if e = recoverMetadataPair(root); e != nil {
		return nil, fmt.Errorf("metadata transaction recovery failed: %w", e)
	}
	if e = recoverSQLitePrimaryCommitLocked(root); e != nil {
		return nil, fmt.Errorf("SQL-primary transaction recovery failed: %w", e)
	}
	if e = recoverSQLHistoryDeleteLocked(root, nil); e != nil {
		return nil, fmt.Errorf("SQL history deletion recovery failed: %w", e)
	}
	if e = recoverSQLHistoryLocked(root, nil); e != nil {
		return nil, fmt.Errorf("SQL history journal recovery failed: %w", e)
	}
	if e = recoverArchivePurgeLocked(root); e != nil {
		return nil, fmt.Errorf("archive purge journal recovery failed: %w", e)
	}
	if e = recoverArchiveRestoreLocked(root); e != nil {
		return nil, fmt.Errorf("archive restore journal recovery failed: %w", e)
	}
	if _, e = recoverArchiveUpdateJournal(root); e != nil {
		return nil, fmt.Errorf("archive update journal recovery failed: %w", e)
	}
	if e = cleanupAbandonedArchiveUpdates(root); e != nil {
		return nil, fmt.Errorf("orphaned archive update cleanup failed: %w", e)
	}
	if _, e = recoverVideoPublicationJournal(root); e != nil {
		return nil, fmt.Errorf("video publication journal recovery failed: %w", e)
	}
	if e = cleanupAbandonedVideoPublicationStages(root); e != nil {
		return nil, fmt.Errorf("orphaned video publication cleanup failed: %w", e)
	}
	// A killed encoder leaves only private, unpublished staging data.
	// Remove it before serving users or starting new workers.
	if e = cleanupAbandonedVideoStages(root); e != nil {
		return nil, fmt.Errorf("orphaned video staging cleanup failed: %w", e)
	}
	if e = cleanupAbandonedRevisionStages(root); e != nil {
		return nil, fmt.Errorf("orphaned revision staging cleanup failed: %w", e)
	}
	if sqlPrimary {
		return openSQLPrimaryStorageLocked(root, key, checkpoint)
	}
	// A persistent JSON selection is stronger than the legacy implicit JSON
	// default: if SQLite was subsequently changed, refuse to initialize JSON
	// or restart workers before verifying the complete SQL/JSON/ACL generation.
	if _, selectionErr := os.Lstat(filepath.Join(root, sqliteBackendSelectionName)); selectionErr == nil {
		if e = verifyJSONSQLiteAgreement(root); e != nil {
			return nil, fmt.Errorf("pinned JSON backend startup parity failed: %w", e)
		}
	} else if !os.IsNotExist(selectionErr) {
		return nil, selectionErr
	}
	s := &Storage{root: root, key: key, jobs: make(map[string]*Job), authors: make(map[string][]string), imports: make(map[string]*AuthorImport), gates: &archiveGates{}}
	raw, e := os.ReadFile(filepath.Join(root, "jobs.json"))
	if e == nil {
		if e = json.Unmarshal(raw, &s.jobs); e != nil {
			return nil, fmt.Errorf("повреждена база задач: %w", e)
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	rawAuthors, e := os.ReadFile(filepath.Join(root, "authors.json"))
	if e == nil {
		if e = json.Unmarshal(rawAuthors, &s.authors); e != nil {
			return nil, fmt.Errorf("повреждён каталог авторов: %w", e)
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	if s.authors == nil {
		s.authors = map[string][]string{}
	}
	for _, j := range s.jobs {
		if j.State == "running" {
			j.State = "queued"
			j.Error = ""
		}
	}
	if e = s.loadImports(); e != nil {
		return nil, e
	}
	return s, nil
}
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, e := os.CreateTemp(dir, ".write-*")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	if e = f.Chmod(0600); e != nil {
		f.Close()
		return e
	}
	if _, e = f.Write(data); e != nil {
		f.Close()
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	return os.Rename(name, path)
}
func (s *Storage) saveJobsLocked() error {
	s.invalidateMetadataEpochLocked()
	if s.primary != nil {
		return s.saveSQLitePrimaryLocked()
	}
	b, e := json.MarshalIndent(s.jobs, "", "  ")
	if e != nil {
		return e
	}
	if err := recoverMetadataPair(s.root); err != nil {
		return err
	}
	if err := writeSyncedMetadata(s.root, "jobs.json", b); err != nil {
		return err
	}
	s.notifySQLiteShadowLocked()
	return nil
}
func (s *Storage) upsert(job Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	job.UpdatedAt = time.Now().UTC()
	return s.replaceStorageJobLocked(job)
}
func (s *Storage) get(id string) (Job, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return Job{}, false
	}
	if s.primaryFatal != nil {
		return Job{}, false
	}
	j, ok := s.jobs[id]
	if !ok || j.DeletedAt != nil {
		return Job{}, false
	}
	return cloneStorageJob(*j), true
}
func (s *Storage) all() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primaryFatal != nil {
		return nil
	}
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return nil
	}
	out := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		if j.DeletedAt == nil {
			out = append(out, cloneStorageJob(*j))
		}
	}
	return out
}
func (s *Storage) queued() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primaryFatal != nil {
		return nil
	}
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return nil
	}
	out := make([]string, 0)
	for id, j := range s.jobs {
		if j.DeletedAt == nil && j.State == "queued" {
			out = append(out, id)
		}
	}
	return out
}
func (s *Storage) saveTokens(t boosty.Tokens) error {
	b, e := json.Marshal(t)
	if e != nil {
		return e
	}
	block, e := aes.NewCipher(s.key)
	if e != nil {
		return e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return e
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return e
	}
	out := gcm.Seal(nonce, nonce, b, nil)
	return writeAtomic(filepath.Join(s.root, "boosty-auth.enc"), out)
}
func (s *Storage) loadTokens() (boosty.Tokens, error) {
	b, e := readPrivateCredentialFile(s.root, "boosty-auth.enc", maxUserTokenVaultBytes)
	if os.IsNotExist(e) {
		return boosty.Tokens{}, nil
	}
	if e != nil {
		return boosty.Tokens{}, e
	}
	block, e := aes.NewCipher(s.key)
	if e != nil {
		return boosty.Tokens{}, e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return boosty.Tokens{}, e
	}
	if len(b) < gcm.NonceSize() {
		return boosty.Tokens{}, errors.New("неверный формат хранилища авторизации")
	}
	pt, e := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], nil)
	if e != nil {
		return boosty.Tokens{}, e
	}
	var t boosty.Tokens
	return t, json.Unmarshal(pt, &t)
}
func (s *Storage) archiveDir(owner, author, id string) string {
	return filepath.Join(s.root, "library", owner, author, id)
}

func (s *Storage) migrateLegacyJobs() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	for _, j := range s.jobs {
		if j.OwnerID != "" {
			continue
		}
		if !safeArchivePart(j.Author) || !safeArchivePart(j.PostID) {
			return errors.New("неверный путь старого архива")
		}
		old := filepath.Join(s.root, "library", j.Author, j.PostID)
		dst := s.archiveDir("admin", j.Author, j.PostID)
		if _, e := os.Stat(old); e == nil {
			if e = os.MkdirAll(filepath.Dir(dst), 0700); e != nil {
				return e
			}
			if _, e = os.Stat(dst); os.IsNotExist(e) {
				if e = os.Rename(old, dst); e != nil {
					return e
				}
			}
		}
		j.OwnerID = "admin"
	}
	return s.saveJobsLocked()
}
func safeArchivePart(s string) bool {
	if s == "" || len(s) > 128 || s == "." || s == ".." || strings.ContainsAny(s, "/\\") {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

const maxUserTokenVaultBytes = 256 << 10

func (s *Storage) saveUserTokens(owner string, t boosty.Tokens) error {
	if !safeArchivePart(owner) {
		return errors.New("неверный ID пользователя")
	}
	b, e := json.Marshal(t)
	if e != nil {
		return e
	}
	block, e := aes.NewCipher(s.key)
	if e != nil {
		return e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return e
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, e = rand.Read(nonce); e != nil {
		return e
	}
	vault := filepath.Join(s.root, "vault")
	if e = os.Mkdir(vault, 0700); e != nil && !os.IsExist(e) {
		return e
	}
	info, e := os.Lstat(vault)
	if e != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("небезопасный каталог учётных данных")
	}
	sealed := gcm.Seal(nonce, nonce, b, []byte(owner))
	if len(sealed) > maxUserTokenVaultBytes {
		return errors.New("учётные данные превышают допустимый размер")
	}
	return writeAtomic(filepath.Join(s.root, "vault", owner+".enc"), sealed)
}
func (s *Storage) loadUserTokens(owner string) (boosty.Tokens, error) {
	if !safeArchivePart(owner) {
		return boosty.Tokens{}, errors.New("неверный ID пользователя")
	}
	file, e := openArchiveRegular(s.root, "vault/"+owner+".enc")
	if os.IsNotExist(e) {
		return boosty.Tokens{}, nil
	}
	if e != nil {
		return boosty.Tokens{}, e
	}
	defer file.Close()
	info, e := file.Stat()
	if e != nil || info.Size() > maxUserTokenVaultBytes || info.Mode().Perm()&0077 != 0 {
		return boosty.Tokens{}, errors.New("небезопасный размер или права файла учётных данных")
	}
	b, e := io.ReadAll(io.LimitReader(file, maxUserTokenVaultBytes+1))
	if e != nil {
		return boosty.Tokens{}, e
	}
	if len(b) > maxUserTokenVaultBytes {
		return boosty.Tokens{}, errors.New("учётные данные превышают допустимый размер")
	}
	block, e := aes.NewCipher(s.key)
	if e != nil {
		return boosty.Tokens{}, e
	}
	gcm, e := cipher.NewGCM(block)
	if e != nil {
		return boosty.Tokens{}, e
	}
	if len(b) < gcm.NonceSize() {
		return boosty.Tokens{}, errors.New("повреждены учётные данные")
	}
	pt, e := gcm.Open(nil, b[:gcm.NonceSize()], b[gcm.NonceSize():], []byte(owner))
	if e != nil {
		return boosty.Tokens{}, e
	}
	var t boosty.Tokens
	e = json.Unmarshal(pt, &t)
	return t, e
}
func (s *Storage) migrateLegacyAuth() error {
	old := filepath.Join(s.root, "boosty-auth.enc")
	if _, e := os.Lstat(old); os.IsNotExist(e) {
		return nil
	} else if e != nil {
		return e
	}
	if _, e := os.Lstat(filepath.Join(s.root, "vault", "admin.enc")); e == nil {
		// A valid newer vault must never be overwritten by legacy tokens.
		_, e = s.loadUserTokens("admin")
		return e
	} else if !os.IsNotExist(e) {
		return e
	}
	t, e := s.loadTokens()
	if e != nil {
		return e
	}
	if e = s.saveUserTokens("admin", t); e != nil {
		return e
	}
	return os.Remove(old)
}

// Backfill capture and publication dates from existing local snapshots.
func (s *Storage) migrateArchiveTimestamps() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sqlitePrimaryGuardMutationLocked(); err != nil {
		return err
	}
	var changed []Job
	for _, j := range s.jobs {
		if !j.ArchiveUpdatedAt.IsZero() && j.PublishTime > 0 {
			continue
		}
		if j.ArchiveUpdatedAt.IsZero() && j.State != "done" && j.State != "partial" {
			continue
		}
		if !safeArchivePart(j.OwnerID) || !safeArchivePart(j.Author) || !safeArchivePart(j.PostID) {
			continue
		}
		base := s.archiveDir(j.OwnerID, j.Author, j.PostID)
		_, man, _ := readArchiveManifestNoFollow(base)
		next := *j
		if next.ArchiveUpdatedAt.IsZero() {
			next.ArchiveUpdatedAt = man.CapturedAt
			if next.ArchiveUpdatedAt.IsZero() {
				if file, err := openArchiveRegular(base, "index.html"); err == nil {
					if stat, err := file.Stat(); err == nil {
						next.ArchiveUpdatedAt = stat.ModTime().UTC()
					}
					_ = file.Close()
				}
			}
		}
		if next.PublishTime == 0 {
			if man.Author == j.Author && man.PostID == j.PostID && !boosty.PublicationDate(man.PublishTime).IsZero() {
				next.PublishTime = man.PublishTime
			}
			if next.PublishTime == 0 {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				if post, err := readReloadPost(ctx, base, *j); err == nil && !boosty.PublicationDate(post.PublishTime).IsZero() {
					next.PublishTime = post.PublishTime
				}
				cancel()
			}
		}
		if next.PublishTime != j.PublishTime || next.ArchiveUpdatedAt != j.ArchiveUpdatedAt {
			changed = append(changed, next)
		}
	}
	return s.replaceStorageBatchLocked(changed, nil)
}
