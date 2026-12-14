package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

//go:embed ui/*
var ui embed.FS

// Tie the HTML and every embedded UI asset to a single bundle generation.
var uiVersion = embeddedUIVersion()
var sessionIndex, guestIndex = renderIndexPages()

func embeddedUIVersion() string {
	h := sha256.New()
	entries, err := ui.ReadDir("ui")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := ui.ReadFile("ui/" + entry.Name())
		if err != nil {
			panic(err)
		}
		h.Write([]byte(entry.Name()))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func renderIndexPages() (string, string) {
	index := template.Must(template.ParseFS(ui, "ui/index.html"))
	render := func(guest bool) string {
		var page strings.Builder
		if err := index.Execute(&page, guest); err != nil {
			panic(err)
		}
		return strings.NewReplacer(
			"/ui/style.css", "/ui/style.css?v="+uiVersion,
			"/ui/player.css", "/ui/player.css?v="+uiVersion,
			"/ui/workspace.css", "/ui/workspace.css?v="+uiVersion,
			"/ui/startup.js", "/ui/startup.js?v="+uiVersion,
			"/ui/theme.js", "/ui/theme.js?v="+uiVersion,
			"/ui/app.js", "/ui/app.js?v="+uiVersion,
			"/ui/feed.js", "/ui/feed.js?v="+uiVersion,
			"/ui/player.js", "/ui/player.js?v="+uiVersion,
			"/ui/library.js", "/ui/library.js?v="+uiVersion,
			"/ui/subscriptions.js", "/ui/subscriptions.js?v="+uiVersion,
			"/ui/admin.js", "/ui/admin.js?v="+uiVersion,
			"/ui/settings.js", "/ui/settings.js?v="+uiVersion,
			"/ui/pwa.js", "/ui/pwa.js?v="+uiVersion,
		).Replace(page.String())
	}
	return render(false), render(true)
}

type Config struct {
	Address       string
	AllowHTTP     bool
	DataDir       string
	AdminUser     string
	AdminPassword string
	SecretKey     string
	SyncInterval  time.Duration
}
type App struct {
	cfg                Config
	dataDirLock        *os.File
	store              *Storage
	archiveGates       *archiveGates
	mediaOwnerGates    mediaOwnerGates
	authorAvatars      authorAvatarCache
	catalogSQLReads    bool
	accounts           *Accounts
	clients            map[string]*boosty.Client
	clientsMu          sync.Mutex
	downloadTraffic    downloadTrafficLedger
	downloadLimiter    mediaRateLimiter
	downloadMu         sync.Mutex
	downloadCancel     map[string]*downloadRun
	queue              chan string
	importQueue        chan string
	subscriptionSource func(context.Context, string) (boosty.SubscriptionList, error)
	feedSource         func(context.Context, string, string, string) (boosty.FeedResult, error)
	ctx                context.Context
	cancel             context.CancelFunc
	wg                 sync.WaitGroup
	closeOnce          sync.Once
	videoQueue         chan VideoTask
	videoMu            sync.Mutex
	videoStatuses      map[string]VideoJobStatus
	videoFailures      map[string]time.Time
	trashQueue         chan struct{}
	trashMu            sync.Mutex
	trashSweepQueued   bool
	trashSweepRunning  bool
}

func New(cfg Config) (*App, error) {
	switch os.Getenv("BD_SQLITE_PRIMARY") {
	case "", "0":
		return newAppMode(cfg, false)
	case "1":
		return newAppMode(cfg, true)
	default:
		return nil, errors.New("BD_SQLITE_PRIMARY must be 0 or 1")
	}
}

// SQL-primary requires BOTH the explicit environment opt-in and durable
// offline selection in production. The internal constructor also supports
// integration tests without changing process-global configuration.
func newAppMode(cfg Config, sqlPrimary bool) (*App, error) {
	if cfg.AdminUser == "" || len(cfg.AdminPassword) < minPasswordChars {
		return nil, errors.New("задайте BD_ADMIN_USER и пароль BD_ADMIN_PASSWORD от 6 символов")
	}
	if sqlPrimary {
		for _, flag := range []string{"BD_SQLITE_SHADOW", "BD_SQLITE_VERIFY", "BD_SQLITE_MEDIA_SHADOW", "BD_SQLITE_CATALOG_READS"} {
			if os.Getenv(flag) == "1" {
				return nil, fmt.Errorf("SQL-primary conflicts with %s", flag)
			}
		}
	}
	if os.Getenv("BD_SQLITE_SHADOW") == "1" && os.Getenv("BD_SQLITE_VERIFY") == "1" {
		return nil, errors.New("BD_SQLITE_SHADOW и BD_SQLITE_VERIFY не должны использоваться одновременно")
	}
	if os.Getenv("BD_SQLITE_MEDIA_SHADOW") == "1" && os.Getenv("BD_SQLITE_SHADOW") != "1" {
		return nil, errors.New("BD_SQLITE_MEDIA_SHADOW требует BD_SQLITE_SHADOW=1")
	}
	if os.Getenv("BD_SQLITE_CATALOG_READS") == "1" && os.Getenv("BD_SQLITE_SHADOW") != "1" {
		return nil, errors.New("BD_SQLITE_CATALOG_READS требует BD_SQLITE_SHADOW=1")
	}
	// A directory-scoped OS lock prevents two server processes, or an offline
	// SQLite administration command, from trusting a moving data set.
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return nil, err
	}
	dataDirLock, err := lockDataDirectory(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("каталог данных уже используется или небезопасен: %w", err)
	}
	initialized := false
	var s *Storage
	defer func() {
		if !initialized {
			if s != nil {
				if s.primary != nil {
					_ = s.primary.close()
				}
				if s.shadow != nil {
					_ = s.shadow.meta.close()
				}
			}
			_ = dataDirLock.Close()
		}
	}()
	// An explicit offline SQL rollback can be interrupted before the JSON
	// selector changes. Finish only its verified roll-forward intent.
	if err := recoverSQLiteRollbackLocked(cfg.DataDir, nil); err != nil {
		return nil, fmt.Errorf("SQLite rollback requires recovery: %w", err)
	}
	// Fail closed on a corrupt/unsupported durable selection before even
	// replaying the legacy JSON transaction journal.
	backend, err := readSQLiteBackendSelection(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("небезопасный выбор хранилища метаданных: %w", err)
	}
	if sqlPrimary {
		if backend != "sqlite" {
			return nil, errors.New("experimental SQL application requires a durable SQLite selection")
		}
		// The offline migration must have completed legacy token migration.
		// Never perform unrelated legacy filesystem migrations on SQL startup.
		if _, err := os.Lstat(filepath.Join(cfg.DataDir, "boosty-auth.enc")); err == nil {
			return nil, errors.New("legacy authorization must be migrated before SQL startup")
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	} else {
		if backend != "json" {
			return nil, errors.New("SQLite backend is durably selected; explicit BD_SQLITE_PRIMARY=1 is required, or perform a verified offline rollback")
		}
		// A crash may have interrupted the JSON two-file transaction. Resolve the
		// journal before comparing either JSON file with an offline SQLite export.
		if err := recoverMetadataPair(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("восстановление метаданных не удалось: %w", err)
		}
		// SQL can have committed newer grants before a SIGKILL interrupted the
		// JSON mirror. Finish or abort that transaction BEFORE serving any ACL.
		if err := recoverSQLitePrimaryCommitLocked(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("SQL-primary journal requires manual recovery: %w", err)
		}
		// Resolve any interrupted archive folder staging BEFORE SQLite preflight
		// and before exposing archive metadata or bytes to authenticated users.
		if err := recoverArchivePurgeLocked(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("archive purge journal requires manual recovery: %w", err)
		}
		if err := recoverArchiveRestoreLocked(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("archive restore journal requires manual recovery: %w", err)
		}
		// A SIGKILL during an offline SQLite cutover rehearsal can leave a durable
		// prepared intent. Cancel it only if the pinned recovery snapshot still
		// exactly matches JSON, SQL, ACL and media; otherwise fail closed before
		// account migration, new HTTP access, or background workers can run.
		if err := recoverSQLiteCutoverRehearsalLocked(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("незавершённое переключение SQLite требует ручной проверки: %w", err)
		}
		// Validate against the raw JSON before any legacy migration or default
		// serialization can rewrite authoritative files. No workers run yet.
		if os.Getenv("BD_SQLITE_VERIFY") == "1" {
			if err := verifySQLiteExport(cfg.DataDir); err != nil {
				return nil, fmt.Errorf("проверка SQLite не пройдена; JSON остаётся основной базой: %w", err)
			}
		}
	}
	s, err = newStorageMode(cfg.DataDir, cfg.SecretKey, sqlPrimary, nil)
	if err != nil {
		return nil, err
	}
	if sqlPrimary {
		if err := verifySQLPrimaryAccounts(cfg.DataDir); err != nil {
			return nil, err
		}
	}
	accounts, err := newAccounts(cfg.DataDir, cfg.AdminUser, cfg.AdminPassword)
	if err != nil {
		return nil, err
	}
	if err = accounts.initializePolicy(cfg.SyncInterval); err != nil {
		return nil, err
	}
	if !sqlPrimary {
		if err = s.migrateLegacyAuth(); err != nil {
			return nil, err
		}
		if err = s.migrateLegacyJobs(); err != nil {
			return nil, err
		}
	}
	if err := s.recoverDownloadCheckpoints(); err != nil {
		return nil, fmt.Errorf("download checkpoint recovery: %w", err)
	}
	if err = s.migrateArchiveTimestamps(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	if os.Getenv("BD_SQLITE_SHADOW") == "1" {
		if err := s.enableSQLiteShadow(ctx); err != nil {
			cancel()
			return nil, fmt.Errorf("режим SQLite shadow не включён; JSON остаётся основным: %w", err)
		}
	}
	a := &App{cfg: cfg, dataDirLock: dataDirLock, store: s, archiveGates: s.gates, catalogSQLReads: os.Getenv("BD_SQLITE_CATALOG_READS") == "1", accounts: accounts, clients: make(map[string]*boosty.Client), queue: make(chan string, 128), importQueue: make(chan string, 64), videoQueue: make(chan VideoTask, 64), trashQueue: make(chan struct{}, 1), ctx: ctx, cancel: cancel}
	a.downloadTraffic.load(cfg.DataDir)
	s.jobEvents = newJobEventLedger(cfg.DataDir)
	// Snapshot both persistent queues before any worker/scheduler can
	// change their state. Deliver them after startup without blocking HTTP
	// admission on the capacity of either bounded channel.
	recoveredJobs, recoveredImports := s.queued(), s.queuedImports()
	a.wg.Add(7)
	go func() { defer a.wg.Done(); a.downloadTrafficLoop() }()
	if s.shadow != nil {
		a.wg.Add(1)
		go func() { defer a.wg.Done(); s.sqliteShadowLoop(ctx) }()
	}
	go func() { defer a.wg.Done(); a.worker() }()
	go func() { defer a.wg.Done(); a.importWorker() }()
	go func() { defer a.wg.Done(); a.syncLoop() }()
	go func() { defer a.wg.Done(); a.importSyncLoop() }()
	go func() { defer a.wg.Done(); a.videoWorker() }()
	go func() { defer a.wg.Done(); a.trashCleanupLoop() }()
	a.restorePendingQueue(a.queue, recoveredJobs)
	a.restorePendingQueue(a.importQueue, recoveredImports)
	initialized = true
	return a, nil
}
func (a *App) client(owner string) (*boosty.Client, error) {
	a.clientsMu.Lock()
	defer a.clientsMu.Unlock()
	if c := a.clients[owner]; c != nil {
		return c, nil
	}
	t, err := a.store.loadUserTokens(owner)
	if err != nil {
		return nil, err
	}
	c := boosty.New(t, func(t boosty.Tokens) error { return a.store.saveUserTokens(owner, t) })
	a.clients[owner] = c
	return c, nil
}

// Close stops discovery, streaming downloads and scheduled work. Persisted
// queued jobs are picked up by the next service process.
func (a *App) Close() {
	a.closeOnce.Do(func() {
		a.cancel()
		a.wg.Wait()
		a.downloadTraffic.flush()
		a.store.jobEvents.flush()
		a.clientsMu.Lock()
		for _, client := range a.clients {
			client.CloseIdleConnections()
		}
		a.clientsMu.Unlock()
		// Serialize database closure with any final metadata operation.
		// The caller must stop HTTP admission before closing the app.
		a.store.mu.Lock()
		if a.store.primary != nil {
			_ = a.store.primary.close()
		}
		a.store.mu.Unlock()
		if a.store.shadow != nil {
			_ = a.store.shadow.meta.close()
		}
		if a.dataDirLock != nil {
			_ = a.dataDirLock.Close()
		}
	})
}
func (a *App) queueJob(id string) bool {
	if a.ctx.Err() != nil {
		return false
	}
	// The channel is only a wake signal. The durable queue is authoritative.
	// A full channel must not block HTTP or discovery after a metadata commit.
	select {
	case a.queue <- id:
	default:
	}
	return true
}
func (a *App) worker() {
	var running sync.WaitGroup
	defer running.Wait()
	finished := make(chan struct{}, maxArchiveWorkers)
	active := 0
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		var queue <-chan string
		if active < a.accounts.archiveWorkerLimit() {
			queue = a.queue
		}
		select {
		case <-a.ctx.Done():
			return
		case <-finished:
			active--
		case <-ticker.C:
			// Recover a lost wake or a transient claim failure without a restart.
			a.recoverOrphanedDownloads(time.Now().UTC())
		case <-queue:
		}
		// The limit may have changed while waiting for a queue signal.
		for a.ctx.Err() == nil && active < a.accounts.archiveWorkerLimit() {
			// Claim synchronously so concurrent workers cannot choose the
			// same job. A canceled or stale wake may have no queued job.
			job, ctx, run, ok := a.startDownload("")
			if !ok {
				break
			}
			active++
			running.Add(1)
			go func(job Job, ctx context.Context, run *downloadRun) {
				defer running.Done()
				defer func() { finished <- struct{}{} }()
				a.runClaimedDownload(ctx, job, run)
				if a.accounts.policy().Video.Enabled && a.accounts.policy().Video.Automatic {
					select {
					case a.videoQueue <- VideoTask{JobID: job.ID}:
					default:
					}
				}
			}(job, ctx, run)
		}
	}
}
func reply(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, code int, msg string) {
	reply(w, code, map[string]string{"error": msg})
}

type accountContext struct{}

func principal(r *http.Request) Account {
	v, _ := r.Context().Value(accountContext{}).(Account)
	return v
}
func (a *App) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := a.accounts.current(sessionToken(r))
		if !ok {
			if !writeBrowserError(w, r, 401) {
				fail(w, 401, "войдите в учётную запись загрузчика")
			}
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accountContext{}, u)))
	})
}
func (a *App) stateChangeGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
			if r.Header.Get("X-BD-Request") != "1" {
				if !writeBrowserError(w, r, 403) {
					fail(w, 403, "неверный CSRF-заголовок")
				}
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				if !writeBrowserError(w, r, 403) {
					fail(w, 403, "запрос другого сайта запрещён")
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
func (a *App) Handler() http.Handler {
	public := http.NewServeMux()
	public.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		a.store.mu.Lock()
		err := a.store.sqlitePrimaryGuardMutationLocked()
		a.store.mu.Unlock()
		if err != nil {
			reply(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		reply(w, 200, map[string]string{"status": "ok"})
	})
	public.HandleFunc("GET /api/public-config", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]bool{"registrationOpen": a.accounts.registration()})
	})
	public.HandleFunc("POST /api/account/login", a.login)
	public.HandleFunc("POST /api/account/register", a.register)
	public.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline'; script-src 'self'; img-src 'self' data:; media-src 'self' blob:; base-uri 'none'; object-src 'none'; frame-ancestors 'none'")
		w.Header().Set("Cache-Control", "no-store")
		page := sessionIndex
		site := r.Header.Get("Sec-Fetch-Site")
		// Cross-site navigations may omit a valid SameSite=Strict cookie.
		// In that case, let the same-origin account request check the session.
		if sessionToken(r) == "" && (site == "none" || site == "same-origin") {
			page = guestIndex
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, page)
	})
	public.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'")
		b, err := ui.ReadFile("ui/sw.js")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	})
	public.HandleFunc("GET /ui/{asset}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("asset")
		w.Header().Set("Cache-Control", "no-store")
		if version := r.URL.Query().Get("v"); version != "" && version != uiVersion {
			http.Error(w, "UI version changed; reload the page", http.StatusConflict)
			return
		}
		switch name {
		case "startup.js", "app.js", "feed.js", "player.js", "library.js", "subscriptions.js", "admin.js", "settings.js", "pwa.js", "theme.js":
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case "orbita-player.js":
			serveOrbitaPlayer(w, r)
			return
		case "style.css", "workspace.css", "player.css", "orbita-player.css":
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case "manifest.webmanifest":
			w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
		case "icon-192.png", "icon-512.png":
			w.Header().Set("Content-Type", "image/png")
		default:
			http.NotFound(w, r)
			return
		}
		b, e := ui.ReadFile("ui/" + name)
		if e != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	private := http.NewServeMux()
	private.HandleFunc("GET /api/account", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		reply(w, 200, map[string]any{"id": u.ID, "username": u.Username, "admin": u.Admin, "permissions": a.accounts.effective(u.ID)})
	})
	private.HandleFunc("PUT /api/account/profile", a.updateProfile)
	private.HandleFunc("POST /api/account/logout", func(w http.ResponseWriter, r *http.Request) {
		err := a.accounts.logout(sessionToken(r))
		setSessionCookie(w, "", -1, !a.cfg.AllowHTTP || r.TLS != nil)
		if err != nil {
			fail(w, 500, "сессия отозвана в памяти, но не удалось сохранить отзыв")
			return
		}
		reply(w, 200, map[string]bool{"ok": true})
	})
	private.HandleFunc("GET /api/admin/video", a.videoAdmin)
	private.HandleFunc("GET /api/admin/video/setup", a.videoSetup)
	private.HandleFunc("POST /api/admin/video/setup", a.videoSetup)
	private.HandleFunc("POST /api/admin/video/jobs/{id}", a.videoEnqueue)
	private.HandleFunc("GET /api/admin/policy", a.adminPolicy)
	private.HandleFunc("PUT /api/admin/policy", a.adminPolicy)
	private.HandleFunc("GET /api/admin/storage", a.adminStorage)
	private.HandleFunc("GET /api/admin/storage/revision-preview", a.adminRevisionPreview)
	private.HandleFunc("GET /api/admin/sqlite-shadow", a.adminSQLiteShadow)
	private.HandleFunc("POST /api/admin/sqlite-shadow/commit", a.adminCommitSQLiteShadow)
	private.HandleFunc("GET /api/admin/trash", a.adminTrashStatus)
	private.HandleFunc("POST /api/admin/trash/cleanup", a.adminTrashCleanup)
	private.HandleFunc("GET /api/admin/updates", a.adminUpdates)
	private.HandleFunc("POST /api/admin/updates/{action}", a.adminRunUpdate)
	private.HandleFunc("GET /api/admin/users", a.adminUsers)
	private.HandleFunc("PUT /api/admin/users/{id}/quota", a.adminUserQuota)
	private.HandleFunc("GET /api/account/storage", a.accountStorage)
	private.HandleFunc("PUT /api/admin/users/{id}/permissions", a.adminUserPermissions)
	private.HandleFunc("GET /api/admin/registration", a.adminRegistration)
	private.HandleFunc("POST /api/admin/registration", a.adminRegistration)
	private.HandleFunc("GET /api/subscriptions", a.require("importAuthors", a.subscribedAuthors))
	private.HandleFunc("POST /api/subscriptions/import", a.require("importAuthors", a.importSubscriptions))
	private.HandleFunc("GET /api/imports", a.importsForUser)
	private.HandleFunc("POST /api/sync", a.require("createArchives", a.manualSync))
	private.HandleFunc("PUT /api/sync/schedule", a.syncSchedule)
	private.HandleFunc("DELETE /api/jobs", a.require("deleteArchives", a.deleteAllArchives))
	private.HandleFunc("POST /api/imports/{id}/cancel", a.cancelImport)
	private.HandleFunc("PUT /api/imports/{id}/schedule", a.importSchedule)
	private.HandleFunc("GET /api/auth", a.boostyAuth)
	private.HandleFunc("POST /api/auth/check", a.checkBoostyAuth)
	private.HandleFunc("POST /api/auth", a.require("connectBoosty", a.boostyAuth))
	private.HandleFunc("DELETE /api/auth", a.boostyAuth)
	private.HandleFunc("GET /api/post", a.require("browsePosts", a.postDetails))
	private.HandleFunc("GET /api/comments", a.require("browsePosts", a.postComments))
	private.HandleFunc("GET /api/feed/subscriptions", a.require("browsePosts", a.subscribedAuthors))
	private.HandleFunc("GET /api/feed/sources", a.require("browsePosts", a.feedSources))
	private.HandleFunc("GET /api/feed", a.require("browsePosts", a.feed))
	private.HandleFunc("GET /api/author-avatar/{author}", a.require("browsePosts", a.authorAvatar))
	private.HandleFunc("GET /api/settings", a.settings)
	private.HandleFunc("GET /api/stream", a.require("streamMedia", a.stream))
	private.HandleFunc("GET "+playbackResourcePath+"{token}", a.require("streamMedia", a.playbackHLSResource))
	private.HandleFunc("GET /api/shared", a.require("browseShared", a.sharedJobs))
	private.HandleFunc("GET /api/catalog", a.catalog)
	private.HandleFunc("PUT /api/jobs/{id}/labels", a.changeJobLabels)
	private.HandleFunc("PUT /api/jobs/labels", a.changeJobLabelsBatch)
	private.HandleFunc("GET /api/authors", a.authors)
	private.HandleFunc("POST /api/authors", a.authors)
	private.HandleFunc("DELETE /api/authors/{author}", a.unpinAuthor)
	private.HandleFunc("DELETE /api/authors/{author}/archives", a.require("deleteArchives", a.deleteAuthorArchives))
	private.HandleFunc("GET /api/jobs/{id}/shares", a.jobShares)
	private.HandleFunc("POST /api/jobs/{id}/shares", a.jobShares)
	private.HandleFunc("DELETE /api/jobs/{id}/shares", a.jobShares)
	private.HandleFunc("PUT /api/jobs/{id}/visibility", a.setJobVisibility)
	private.HandleFunc("DELETE /api/jobs/{id}", a.require("deleteArchives", a.deleteJob))
	private.HandleFunc("GET /api/trash", a.require("deleteArchives", a.listTrash))
	private.HandleFunc("POST /api/trash/{id}/restore", a.require("deleteArchives", a.restoreTrash))
	private.HandleFunc("DELETE /api/trash/{id}", a.require("deleteArchives", a.purgeTrash))
	private.HandleFunc("GET /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		owner := principal(r).ID
		if !a.catalogSQLReads {
			if snapshot, ok, err := a.store.ownerJobSnapshot(owner); err != nil {
				fail(w, http.StatusInternalServerError, "не удалось подготовить список заданий")
				return
			} else if ok {
				writeJobSnapshot(w, r, snapshot)
				return
			}
		}
		// Optional SQL owner index is safe only after full JSON parity checks.
		jobs, _ := a.store.catalogJobs(r.Context(), owner, "mine", a.catalogSQLReads)
		selected := make([]Job, 0)
		for _, j := range jobs {
			if j.OwnerID == owner {
				selected = append(selected, j)
			}
		}
		sort.Slice(selected, func(i, j int) bool {
			return jobPublicationBefore(selected[i], selected[j])
		})
		replyJobSnapshot(w, r, owner, selected)
	})
	private.HandleFunc("POST /api/jobs", a.require("createArchives", a.newJob))
	private.HandleFunc("POST /api/jobs/{id}/retry", a.require("createArchives", a.retryJob))
	private.HandleFunc("POST /api/jobs/{id}/stop", a.stopDownloads)
	private.HandleFunc("POST /api/jobs/{id}/pause", a.pauseQueuedDownload)
	private.HandleFunc("PUT /api/jobs/{id}/priority", a.require("createArchives", a.setDownloadPriority))
	private.HandleFunc("POST /api/downloads/stop", a.stopDownloads)
	private.HandleFunc("GET /api/downloads/progress", a.downloadProgress)
	private.HandleFunc("GET /api/downloads/traffic", a.ownDownloadTraffic)
	private.HandleFunc("GET /api/events", a.ownJobEvents)
	private.HandleFunc("GET /api/events/export", a.exportJobEvents)
	private.HandleFunc("GET /api/jobs/{id}/zip", a.zipJob)
	private.HandleFunc("GET /api/jobs/{id}/selected.zip", a.zipSelectedMedia)
	private.HandleFunc("POST /api/jobs/{id}/files/remove", a.require("deleteArchives", a.removeArchiveMedia))
	private.HandleFunc("GET /api/jobs/{id}/files/sources", a.archiveMediaSources)
	private.HandleFunc("POST /api/jobs/{id}/files/reload", a.require("createArchives", a.queueArchiveMediaReload))
	private.HandleFunc("GET /api/jobs/{id}/text", a.exportArchiveText)
	private.HandleFunc("GET /api/authors/{author}/media.zip", a.exportAuthorMedia)
	private.HandleFunc("GET /api/jobs/{id}/manifest", a.jobManifest)
	private.HandleFunc("GET /api/jobs/{id}/revisions", a.listJobRevisions)
	private.HandleFunc("POST /api/jobs/{id}/revisions/{rev}/restore", a.require("createArchives", a.restoreJobRevision))
	private.HandleFunc("POST /api/jobs/{id}/verify", a.verifyJob)
	private.HandleFunc("GET /library/{id}/revisions/{rev}/{file...}", a.revisionFile)
	private.HandleFunc("GET /library/{id}/{file...}", a.libraryFile)
	secured := a.auth(private)
	return withDocumentErrors(a.stateChangeGuard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/sw.js" || strings.HasPrefix(r.URL.Path, "/ui/") || r.URL.Path == "/healthz" || r.URL.Path == "/api/public-config" || r.URL.Path == "/api/account/login" || r.URL.Path == "/api/account/register" {
			public.ServeHTTP(w, r)
			return
		}
		// Unknown pages are public 404s; real archives retain all access checks.
		if (!strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != "/api" &&
			!strings.HasPrefix(r.URL.Path, "/library/")) || r.URL.Path == "/library/" {
			documentNotFound(w, r)
			return
		}
		secured.ServeHTTP(w, r)
	})))
}
func decodeRequest(w http.ResponseWriter, r *http.Request, v any) error {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		fail(w, 415, "требуется application/json")
		return errors.New("content-type")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if e := dec.Decode(v); e != nil {
		fail(w, 400, "ошибка JSON")
		return e
	}
	if dec.Decode(new(any)) != io.EOF {
		fail(w, 400, "ожидается один объект JSON")
		return errors.New("trailing data")
	}
	return nil
}
func (a *App) login(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if decodeRequest(w, r, &v) != nil {
		return
	}
	acc, err := a.accounts.authenticate(v.Username, v.Password, r.RemoteAddr)
	if err != nil {
		fail(w, 401, err.Error())
		return
	}
	token, err := a.accounts.sessionForAccount(acc)
	if err != nil {
		fail(w, 500, "не удалось открыть сессию")
		return
	}
	setSessionCookie(w, token, int(sessionTTL.Seconds()), !a.cfg.AllowHTTP || r.TLS != nil)
	reply(w, 200, map[string]any{"username": acc.Username, "admin": acc.Admin})
}
func (a *App) register(w http.ResponseWriter, r *http.Request) {
	var v struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if decodeRequest(w, r, &v) != nil {
		return
	}
	acc, err := a.accounts.register(v.Username, v.Password)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	token, err := a.accounts.sessionForAccount(acc)
	if err != nil {
		fail(w, 500, "не удалось открыть сессию")
		return
	}
	setSessionCookie(w, token, int(sessionTTL.Seconds()), !a.cfg.AllowHTTP || r.TLS != nil)
	reply(w, 201, map[string]any{"username": acc.Username, "admin": false})
}
func (a *App) adminRegistration(w http.ResponseWriter, r *http.Request) {
	if !principal(r).Admin {
		fail(w, 403, "только администратор")
		return
	}
	if r.Method == "GET" {
		reply(w, 200, map[string]bool{"registrationOpen": a.accounts.registration()})
		return
	}
	var v struct {
		RegistrationOpen bool `json:"registrationOpen"`
	}
	if decodeRequest(w, r, &v) != nil {
		return
	}
	if err := a.accounts.setRegistration(v.RegistrationOpen); err != nil {
		fail(w, 500, "не удалось сохранить настройки")
		return
	}
	reply(w, 200, map[string]bool{"registrationOpen": v.RegistrationOpen})
}

// Verify saved credentials with a read-only request to Boosty. Keep upstream
// error details and credentials out of the response.
func (a *App) checkBoostyAuth(w http.ResponseWriter, r *http.Request) {
	owner := principal(r).ID
	c, err := a.client(owner)
	if err != nil {
		fail(w, 500, "не удалось прочитать сохранённое подключение")
		return
	}
	if !c.HasToken() {
		fail(w, 400, "сначала сохраните данные подключения")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	if _, err := a.lookupSubscriptions(ctx, owner); err != nil {
		fail(w, 502, "Boosty не подтвердил подключение. Проверьте срок действия данных доступа и соединение сервера с Boosty.")
		return
	}
	reply(w, 200, map[string]bool{"verified": true})
}

func (a *App) boostyAuth(w http.ResponseWriter, r *http.Request) {
	c, err := a.client(principal(r).ID)
	if err != nil {
		fail(w, 500, "ошибка хранилища Boosty")
		return
	}
	if r.Method == "GET" {
		reply(w, 200, map[string]bool{"connected": c.HasToken()})
		return
	}
	if r.Method == "DELETE" {
		if err = c.SetTokens(boosty.Tokens{}); err != nil {
			fail(w, 500, "не удалось очистить токены")
			return
		}
		reply(w, 200, map[string]bool{"connected": false})
		return
	}
	var v struct {
		Method       string `json:"method"`
		Value        string `json:"value"`
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		DeviceID     string `json:"deviceId"`
	}
	if decodeRequest(w, r, &v) != nil {
		return
	}
	t := boosty.Tokens{AccessToken: strings.TrimSpace(v.AccessToken), RefreshToken: strings.TrimSpace(v.RefreshToken), DeviceID: strings.TrimSpace(v.DeviceID)}
	if v.Method == "cookie" || v.Method == "json" {
		cookie := strings.TrimSpace(v.Value)
		if strings.HasPrefix(cookie, "auth=") {
			cookie = strings.SplitN(strings.TrimPrefix(cookie, "auth="), ";", 2)[0]
		}
		if decoded, e := url.PathUnescape(cookie); e == nil {
			cookie = decoded
		}
		var raw struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			DeviceID     string `json:"deviceId"`
		}
		if e := json.Unmarshal([]byte(cookie), &raw); e != nil {
			fail(w, 400, "неверный JSON cookie Boosty")
			return
		}
		t = boosty.Tokens{AccessToken: raw.AccessToken, RefreshToken: raw.RefreshToken, DeviceID: raw.DeviceID}
	} else if v.Method != "" && v.Method != "tokens" && v.Method != "verified" {
		fail(w, 400, "неподдерживаемый способ входа")
		return
	}
	if len(t.AccessToken) == 0 || len(t.AccessToken) > 16384 || len(t.RefreshToken) > 16384 || len(t.DeviceID) > 1024 {
		fail(w, 400, "укажите действительный access token")
		return
	}
	if v.Method == "verified" {
		// Check the explicitly supplied key in an isolated client. On failure,
		// the owner's existing connection remains unchanged.
		candidate := boosty.New(t, nil)
		defer candidate.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
		defer cancel()
		if _, err := candidate.Subscriptions(ctx); err != nil {
			fail(w, 502, "Boosty не подтвердил ключ. Проверьте срок действия ключа и доступность Boosty; прежнее подключение сохранено.")
			return
		}
		t = candidate.Snapshot()
	}
	if err = c.SetTokens(t); err != nil {
		fail(w, 500, "не удалось сохранить токены")
		return
	}
	reply(w, 200, map[string]bool{"connected": true})
}
func (a *App) ownedJob(r *http.Request) (Job, bool) {
	j, ok := a.store.get(r.PathValue("id"))
	return j, ok && j.OwnerID == principal(r).ID
}
func (a *App) libraryFile(w http.ResponseWriter, r *http.Request) {
	j, ok := a.readableJob(r)
	if !ok || (j.State != "done" && j.State != "partial") {
		documentNotFound(w, r)
		return
	}
	unlock, ready := a.archiveGates.tryRead(j)
	if !ready {
		if !writeBrowserError(w, r, http.StatusConflict) {
			fail(w, http.StatusConflict, "архив обновляется или восстанавливается")
		}
		return
	}
	defer unlock()
	j, ok = a.readableJob(r)
	if !ok || (j.State != "done" && j.State != "partial") {
		documentNotFound(w, r)
		return
	}
	base := a.store.archiveDir(j.OwnerID, j.Author, j.PostID)
	file := r.PathValue("file")
	if file == "" {
		file = "index.html"
	}
	if file != "index.html" {
		if !strings.HasPrefix(file, "media/") || strings.Count(file, "/") != 1 {
			documentNotFound(w, r)
			return
		}
		_, manifest, err := readArchiveManifestNoFollow(base)
		if err != nil {
			documentNotFound(w, r)
			return
		}
		allowed := false
		for _, asset := range manifest.Assets {
			if safeArchivePart(asset.Filename) && "media/"+asset.Filename == file {
				allowed = true
				break
			}
		}
		if !allowed {
			documentNotFound(w, r)
			return
		}
	}
	// Serve the already opened regular inode; never follow a newly inserted
	// symlink between metadata validation and file streaming.
	serveArchiveRegular(a.archiveTransfer(w, r, j), r, base, file)
}
func (a *App) preview(w http.ResponseWriter, r *http.Request) { a.postDetails(w, r) }
func (a *App) stream(w http.ResponseWriter, r *http.Request) {
	author, id, e := boosty.PostURL(r.URL.Query().Get("url"))
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	i, e := strconv.Atoi(r.URL.Query().Get("index"))
	if e != nil || i < 0 || i > 1024 {
		fail(w, 400, "недопустимый номер медиа")
		return
	}
	c, e := a.client(principal(r).ID)
	if e != nil {
		fail(w, 500, "ошибка авторизации Boosty")
		return
	}
	preview := r.URL.Query().Get("preview") == "1"
	playlist := r.URL.Query().Get("playlist") == "1"
	timeout := 2 * time.Hour
	if preview || playlist {
		timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	p, e := c.Post(ctx, author, id)
	if e != nil {
		fail(w, 502, e.Error())
		return
	}
	if !p.HasAccess {
		fail(w, 403, "нет доступа к посту")
		return
	}
	medias := boosty.ExtractMedia(p)
	if i >= len(medias) {
		fail(w, 404, "медиа не найдено")
		return
	}
	m := medias[i]
	if playlist && !preview {
		address := boosty.OnDemandHLSURL(m)
		if m.Type != "ok_video" || address == "" {
			fail(w, 404, "плейлист Boosty недоступен")
			return
		}
		servePlaybackManifest(w, ctx, c, address, 0, time.Now().Add(playbackLifetime), a.playbackTickets(r))
		return
	}
	mediaURL := boosty.MediaURL(p, m)
	rangeHeader := r.Header.Get("Range")
	if preview {
		mediaURL = boosty.MediaPreviewURL(m)
		if mediaURL == "" {
			fail(w, 404, "обложка недоступна")
			return
		}
		rangeHeader = ""
	} else if quality := r.URL.Query().Get("quality"); m.Type == "ok_video" && quality != "" {
		mediaURL = boosty.VideoURL(m, quality)
		if mediaURL == "" {
			fail(w, 400, "указанное качество недоступно")
			return
		}
	}
	res, e := c.MediaGet(ctx, mediaURL, rangeHeader, "")
	if e != nil {
		fail(w, 502, "ошибка CDN: "+redactNetError(e))
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusPartialContent {
		fail(w, 502, fmt.Sprintf("CDN HTTP %d", res.StatusCode))
		return
	}
	if preview {
		const maxPreviewBytes = 8 << 20
		contentType := res.Header.Get("Content-Type")
		if res.StatusCode != http.StatusOK || safeInlineMediaType(contentType, "image") == "" ||
			res.ContentLength > maxPreviewBytes {
			fail(w, 502, "CDN вернул недоступную обложку")
			return
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, maxPreviewBytes+1))
		if err != nil || len(body) > maxPreviewBytes {
			fail(w, 502, "не удалось получить обложку")
			return
		}
		setIsolatedMediaHeaders(w.Header(), "preview", contentType, "image", true)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	for _, key := range []string{"Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := res.Header.Get(key); v != "" {
			w.Header().Set(key, v)
		}
	}
	setIsolatedMediaHeaders(w.Header(), boosty.MediaName(m, i), res.Header.Get("Content-Type"),
		m.Type, r.URL.Query().Get("inline") == "1")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, res.Body)
}
func (a *App) newJob(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL             string   `json:"url"`
		IncludeComments bool     `json:"includeComments"`
		IncludeFiles    bool     `json:"includeFiles"`
		IncludeVideos   bool     `json:"includeVideos"`
		IncludeAudio    bool     `json:"includeAudio"`
		ExcludedMedia   []string `json:"excludedMedia"`
		AutoSync        bool     `json:"autoSync"`
	}
	if decodeRequest(w, r, &body) != nil {
		return
	}
	author, id, e := boosty.PostURL(body.URL)
	if e != nil {
		fail(w, 400, e.Error())
		return
	}
	for _, feature := range []struct {
		requested bool
		key       string
	}{
		{body.IncludeComments, "saveComments"}, {body.IncludeFiles, "saveFiles"},
		{body.IncludeVideos, "saveVideos"}, {body.IncludeAudio, "saveAudio"},
	} {
		if feature.requested && !a.accounts.allowed(principal(r).ID, feature.key) {
			fail(w, 403, "тип вложений отключён администратором: "+feature.key)
			return
		}
	}
	if !validExcludedMedia(body.ExcludedMedia) {
		fail(w, 400, "некорректный выбор файлов")
		return
	}
	if body.AutoSync && !a.accounts.allowed(principal(r).ID, "autoArchive") {
		fail(w, 403, "автоматическая архивация отключена администратором")
		return
	}
	if len(a.queue) >= cap(a.queue) {
		fail(w, 429, "очередь заполнена")
		return
	}
	buf := make([]byte, 12)
	if _, e = rand.Read(buf); e != nil {
		fail(w, 500, "невозможно создать задачу")
		return
	}
	j := Job{ID: hex.EncodeToString(buf), OwnerID: principal(r).ID, Author: author, PostID: id, URL: "https://boosty.to/" + url.PathEscape(author) + "/posts/" + url.PathEscape(id), State: "queued", CreatedAt: time.Now().UTC(), IncludeComments: body.IncludeComments, IncludeFiles: body.IncludeFiles, IncludeVideos: body.IncludeVideos, IncludeAudio: body.IncludeAudio, ExcludedMedia: body.ExcludedMedia, AutoSync: body.AutoSync}
	createdJob, created, err := a.store.createOrRetryJob(j, true)
	if err != nil {
		fail(w, 409, "не удалось поставить публикацию в очередь: "+err.Error())
		return
	}
	if !created {
		reply(w, 200, createdJob)
		return
	}
	a.queueJob(createdJob.ID)
	reply(w, 202, createdJob)
}
func FromEnv() Config {
	addr := os.Getenv("BD_LISTEN")
	if addr == "" {
		addr = ":8443"
	}
	data := os.Getenv("BD_DATA_DIR")
	if data == "" {
		data = "./state"
	}
	user := os.Getenv("BD_ADMIN_USER")
	if user == "" {
		user = "admin"
	}
	return Config{Address: addr, AllowHTTP: os.Getenv("BD_HTTP") == "1", DataDir: data, AdminUser: user, AdminPassword: os.Getenv("BD_ADMIN_PASSWORD"), SecretKey: os.Getenv("BD_SECRET_KEY"), SyncInterval: normalizeInterval(os.Getenv("BD_SYNC_INTERVAL_HOURS"))}
}
