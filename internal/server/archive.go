package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/SawaMEN/boosty_downloader/internal/boosty"
	"html/template"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ArchiveAsset struct {
	Filename      string `json:"filename"`
	Type          string `json:"type"`
	Title         string `json:"title"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256,omitempty"`
	SourceQuality string `json:"sourceQuality,omitempty"`
	SourceFile    string `json:"sourceFile,omitempty"`
	SourceSHA256  string `json:"sourceSha256,omitempty"`
}

func (a ArchiveAsset) validSize() bool {
	if a.Type == "ok_video" || a.Type == "transcoded_video" {
		return a.Size > 0
	}
	return a.Size >= 0
}

type ArchiveManifest struct {
	Title           string                  `json:"title"`
	Author          string                  `json:"author"`
	PostID          string                  `json:"postId"`
	Source          string                  `json:"source"`
	PublishTime     int64                   `json:"publishTime,omitempty"`
	CapturedAt      time.Time               `json:"capturedAt"`
	ContentSHA256   string                  `json:"contentSha256,omitempty"`
	Assets          []ArchiveAsset          `json:"assets"`
	CommentsStatus  string                  `json:"commentsStatus"`
	CommentsNote    string                  `json:"commentsNote,omitempty"`
	CommentCount    int                     `json:"commentCount"`
	CommentExpected int                     `json:"commentExpected"`
	Failures        []string                `json:"failures,omitempty"`
	Subscription    *CapturedSubscription   `json:"subscription,omitempty"`
	RequiredTier    *boosty.PostRequirement `json:"requiredTier,omitempty"`
}
type renderData struct {
	ArchiveManifest
	Blocks   []archiveBlock
	Comments []commentView
}
type commentView struct {
	Author string
	Text   string
	Runs   []inlineRun
	Level  int
	Date   string
}

const postHTML = `<!doctype html>
<html lang="ru"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer">
<title>{{.Title}}</title><style>
:root {
  color-scheme: dark;
  --bg: #090e1c;
  --panel: #141e30;
  --stroke: #33415c;
  --text: #f0f3fa;
  --muted: #abb8d0;
  --accent: #ead29b;
  --radius: 20px;
  font: 16px/1.6 system-ui, -apple-system, "Segoe UI", sans-serif;
  color: var(--text);
  background: var(--bg);
}
* { box-sizing: border-box; }
body {
  margin: 0;
  min-height: 100vh;
  background:
    radial-gradient(circle at 33px 47px, #b8cdf469 0 1px, transparent 1.3px) 0 0 / 193px 169px,
    radial-gradient(circle at 106px 32px, #ead29b64 0 1px, transparent 1.3px) 0 0 / 281px 209px,
    radial-gradient(ellipse at 84% 0%, #304674b0, transparent 45rem),
    radial-gradient(ellipse at 7% 95%, #253a6459, transparent 55rem);
  background-attachment: fixed;
}
main { width: min(100%, 820px); margin-inline: auto; padding: 18px clamp(12px, 3vw, 28px) 40px; }
h1 { margin: 0 0 14px; font-size: clamp(1.35rem, 3vw, 1.8rem); line-height: 1.25; }
h1, h2, p, li { overflow-wrap: anywhere; }
h2 { margin: 0 0 10px; font-size: 1.15rem; }
a { color: var(--accent); overflow-wrap: anywhere; }
:focus-visible { outline: 2px solid #a8c9ff; outline-offset: 3px; }
.archive-nav { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; padding: 0 0 14px; font-size: .88rem; }
.archive-nav a, .archive-source { text-decoration: none; }
.archive-brand { font-weight: 750; color: var(--accent); }
.archive-back, .archive-source { display: inline-flex; align-items: center; min-height: 36px; padding: 6px 12px; border: 1px solid var(--stroke); border-radius: 9px; color: var(--text); background: #101a2b; }
.archive-back:hover, .archive-source:hover { background: #253650; }
.post-card, .panel {
  margin-block: 0 14px; padding: clamp(14px, 3vw, 24px);
  border: 1px solid #bdcff438; border-radius: var(--radius);
  background: var(--panel); box-shadow: 0 12px 34px #0307124c;
}
.post-header { display: flex; align-items: center; flex-wrap: wrap; gap: 12px; margin-bottom: 20px; }
.avatar { flex: 0 0 auto; display: grid; place-items: center; width: 42px; height: 42px; border-radius: 50%; background: #263a59; color: var(--accent); font-weight: 700; }
.post-author { min-width: 0; flex: 1; }
.post-author strong { display: block; overflow-wrap: anywhere; }
.post-author small { display: block; }
small, .dim { color: var(--muted); font-size: .86rem; }
[hidden] { display: none !important; }
.post-content { min-width: 0; }
.video-player { overflow: hidden; border: 1px solid var(--stroke); border-radius: 12px; background: #101a2b; }
.video-player > video, .native-video-surface > video { max-height: 65vh; }
.orbita-player-view video { border-radius: 0; }
.video-toolbar { display: flex; flex-wrap: wrap; gap: 8px 14px; align-items: end; padding: 10px 12px; }
.video-setting { display: grid; gap: 3px; color: var(--muted); font-size: .85rem; }
.video-setting select { color: var(--text); background: var(--panel); border: 1px solid var(--stroke); border-radius: 7px; padding: 7px; font: inherit; max-width: 100%; }
.video-chapters { border-top: 1px solid var(--stroke); padding: 10px 12px; }
.video-chapters summary { cursor: pointer; color: var(--accent); }
.video-chapter-list { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(200px, 100%), 1fr)); gap: 5px; max-height: 11rem; overflow: auto; margin: 8px 0 0; padding: 3px; }
.video-chapter { display: flex; align-items: baseline; gap: 8px; padding: 6px 9px; border: 1px solid var(--stroke); border-radius: 7px; background: var(--panel); color: var(--text); font: inherit; text-align: left; cursor: pointer; }
.video-chapter:is(:hover,[aria-current]) { background: #263a59; }
.video-time { color: var(--accent); font-variant-numeric: tabular-nums; white-space: nowrap; }
.video-time-link { padding: 0; border: 0; color: var(--accent); background: transparent; text-decoration: underline; font: inherit; cursor: pointer; }
.media-block [data-video-error] { padding-inline: 12px; }
.body-block, .comment-body { white-space: pre-wrap; overflow-wrap: anywhere; }
.body-block { margin-block: 0 14px; }
.body-block:last-child { margin-bottom: 0; }
ul { padding-inline-start: 22px; }
.media-block { margin-block: 12px; }
.media-block p { margin: 0 0 8px; color: var(--muted); font-size: .9rem; }
video, audio, img { display: block; max-width: 100%; border-radius: 12px; }
video, img { height: auto; }
img { max-height: 76vh; object-fit: contain; }
video, audio { width: 100%; }
.post-footer { display: flex; flex-wrap: wrap; gap: 10px; align-items: center; margin-top: 20px; padding-top: 14px; border-top: 1px solid var(--stroke); }
.post-footer a { text-decoration: none; font-weight: 600; }
.comments-heading { display: flex; align-items: baseline; flex-wrap: wrap; justify-content: space-between; gap: 6px; }
.comments-heading h2 { margin: 0; }
.comments-note { color: var(--muted); font-size: .88rem; margin: 8px 0; }
article { display: grid; grid-template-columns: 34px minmax(0, 1fr); gap: 10px; margin-inline-start: calc(min(var(--level), 5) * clamp(6px, 2vw, 16px)); padding: 13px 0; border-top: 1px solid #33415c99; overflow-wrap: anywhere; }
article .avatar { width: 34px; height: 34px; font-size: .8rem; }
.comment-author { color: var(--blue, #b8cdf4); font-size: .94rem; }
.comment-body { margin: 3px 0 4px; }
.comment-date { display: block; }
.unavailable { border: 1px dashed var(--stroke); padding: 10px 12px; border-radius: 8px; }
@media (max-width: 520px) { .post-header { gap: 8px; } .post-header .archive-source { font-size: .82rem; } article { margin-inline-start: calc(min(var(--level), 3) * 8px); } }
</style>{{if hasVideo .Blocks}}<style data-native-video-style>{{videoStyles}}</style>{{end}}</head>
<body><main><nav class="archive-nav" aria-label="Навигация архива"><span class="archive-brand">Boosty Downloader</span><a class="archive-back" href="/#library">← Мои архивы</a></nav>
<section class="post-card" aria-label="Публикация"><header class="post-header"><span class="avatar" aria-hidden="true">{{authorInitial .Author}}</span><div class="post-author"><strong>{{.Author}}</strong>{{with publishedDate .PublishTime}}<small>Опубликовано {{.}} UTC</small>{{end}}<small>Сохранено {{.CapturedAt.Format "02.01.2006 15:04"}} UTC</small></div><a class="archive-source" href="{{.Source}}" target="_blank" rel="noreferrer noopener">Оригинал Boosty</a></header>
<h1>{{.Title}}</h1>{{if or .Failures (eq .CommentsStatus "частично") (eq .CommentsStatus "ошибка получения")}}<p class="dim unavailable">Архив частичный. Подробности ниже.</p>{{end}}
<div class="post-content">{{range .Blocks}}
{{if eq .Type "header"}}<h2 class="body-block">{{template "inline" .}}</h2>
{{else if eq .Type "list"}}<ul class="body-block"><li>{{template "inline" .}}</li></ul>
{{else if eq .Type "text"}}<p class="body-block">{{template "inline" .}}</p>
{{else if eq .Type "link"}}<p class="body-block">{{template "inline" .}}</p>
{{else if eq .Type "unsupported"}}<p class="dim unavailable body-block">Неподдерживаемый блок публикации: исходные данные сохранены, но не отображены в этой копии.</p>
{{else if .Asset}}<div class="media-block">{{if .Asset.Title}}<p>{{.Asset.Title}}</p>{{end}}
{{if eq .Type "ok_video"}}<div class="video-player archive-player" data-video-index="{{.VideoIndex}}" data-video-quality="{{.Asset.SourceQuality}}">
<video controls playsinline preload="metadata" src="media/{{.Asset.Filename}}"></video>
<div class="video-toolbar">
{{if .VideoVariants}}<label class="video-setting">Качество<select data-video-quality>{{range .VideoVariants}}<option value="media/{{.Filename}}"{{if .Selected}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>{{end}}
<label class="video-setting">Скорость<select data-video-rate><option value="0.5">0.5×</option><option value="0.75">0.75×</option><option value="1" selected>Обычная</option><option value="1.25">1.25×</option><option value="1.5">1.5×</option><option value="1.75">1.75×</option><option value="2">2×</option></select></label>
</div>
<p data-video-error hidden>Видео не воспроизводится в этом браузере.</p>
{{if .Chapters}}<details class="video-chapters" open><summary>Таймкоды</summary><div class="video-chapter-list">
{{$index := .VideoIndex}}{{range .Chapters}}<button class="video-chapter" type="button" data-seek-index="{{$index}}" data-seek-time="{{.Seconds}}"><span class="video-time">{{videoTime .Seconds}}</span>{{if .Title}}<span>{{.Title}}</span>{{end}}</button>{{end}}
</div></details>{{end}}</div>
{{else if eq .Type "audio_file"}}<audio controls preload="none" src="media/{{.Asset.Filename}}"></audio>
{{else if eq .Type "image"}}<img loading="lazy" src="media/{{.Asset.Filename}}" alt="{{.Asset.Title}}">
{{else if eq .Type "file"}}<a href="media/{{.Asset.Filename}}" download>Скачать: {{.Asset.Title}}</a>{{end}}
</div>{{else if .Missing}}<p class="dim unavailable body-block">Медиа не сохранено в этой копии{{if .Text}}: {{.Text}}{{end}}</p>{{end}}
{{else}}<p class="dim">В исходном посте нет распознанных блоков.</p>{{end}}</div>
<footer class="post-footer"><a href="#comments">Комментарии · {{.CommentCount}}</a><span class="dim">Вложений: {{len .Assets}}</span></footer></section>
<section class="panel" id="comments" aria-label="Комментарии"><div class="comments-heading"><h2>Комментарии · {{.CommentCount}}</h2><small>{{.CommentsStatus}}{{if .CommentExpected}} · В посте: {{.CommentExpected}}{{end}}</small></div>{{if .CommentsNote}}<p class="comments-note">{{.CommentsNote}}</p>{{end}}{{range .Comments}}<article style="--level:{{.Level}}"><span class="avatar" aria-hidden="true">•</span><div><strong class="comment-author">{{.Author}}</strong><p class="comment-body">{{template "inline" .}}</p>{{if .Date}}<small class="comment-date">{{.Date}} UTC</small>{{end}}</div></article>{{else}}<p class="dim">Комментарии не включены или отсутствуют.</p>{{end}}</section>
{{if .Failures}}<section class="panel"><h2>Не удалось сохранить</h2><ul>{{range .Failures}}<li>{{.}}</li>{{end}}</ul></section>{{end}}
</main>{{if hasVideo .Blocks}}<script>{{videoScript}}</script>{{end}}</body></html>
{{define "inline"}}{{if .Runs}}{{range .Runs}}{{if .Seek}}<button class="video-time-link" type="button" data-seek-index="{{.Seek.Index}}" data-seek-time="{{.Seek.Seconds}}">{{end}}{{if .Bold}}<strong>{{end}}{{if .Italic}}<em>{{end}}{{if .Underline}}<u>{{end}}{{if .Strike}}<s>{{end}}{{if .Code}}<code>{{end}}{{.Text}}{{if .Code}}</code>{{end}}{{if .Strike}}</s>{{end}}{{if .Underline}}</u>{{end}}{{if .Italic}}</em>{{end}}{{if .Bold}}</strong>{{end}}{{if .Seek}}</button>{{end}}{{end}}{{else}}{{.Text}}{{end}}{{end}}`

var pageTemplate = template.Must(template.New("post").Funcs(archiveTemplateFunctions).Parse(postHTML))

func extractText(raw json.RawMessage) string {
	var m struct {
		Type    string          `json:"type"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	if m.Type != "text" && m.Type != "header" && m.Type != "link" && m.Type != "list" {
		return ""
	}
	if literal, _, ok := decodeDraftTuple(m.Content); ok {
		return literal
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return text
	}
	var val any
	if json.Unmarshal(m.Content, &val) != nil {
		return ""
	}
	return flattenText(val)
}
func isDraftStyleName(style string) bool {
	switch strings.ToLower(strings.TrimSpace(style)) {
	case "bold", "italic", "unstyled", "link", "underline", "strikethrough", "code",
		"header-one", "header-two", "header-three", "header-four", "header-five", "header-six",
		"unordered-list-item", "ordered-list-item", "blockquote", "code-block":
		return true
	}
	return false
}

func flattenText(x any) string {
	switch v := x.(type) {
	case string:
		raw, _ := json.Marshal(v)
		if literal, _, ok := decodeDraftTuple(raw); ok {
			return literal
		}
		return v
	case []any:
		if len(v) >= 2 {
			if first, ok := v[0].(string); ok {
				switch mark := v[1].(type) {
				case string:
					if isDraftStyleName(mark) {
						return first
					}
				case []any:
					// Some Draft.js runs carry multiple style names in an
					// array: [literal text, ["bold", "italic"], metadata].
					// The style array is not part of the visible post.
					if len(v) >= 3 && len(mark) <= 8 {
						supported := true
						for _, item := range mark {
							name, ok := item.(string)
							if !ok || !isDraftStyleName(name) {
								supported = false
								break
							}
						}
						if supported {
							return first
						}
					}
				}
			}
		}
		var items []string
		for _, item := range v {
			if text := flattenText(item); text != "" {
				items = append(items, text)
			}
		}
		return strings.Join(items, " ")
	case map[string]any:
		if t, ok := v["text"].(string); ok {
			return flattenText(t)
		}
		for _, key := range []string{"content", "blocks", "items", "children"} {
			if nested, ok := v[key]; ok {
				return flattenText(nested)
			}
		}
	}
	return ""
}
func commentText(c boosty.Comment) string {
	var texts []string
	var paragraph strings.Builder
	flush := func() {
		if paragraph.Len() != 0 {
			texts = append(texts, paragraph.String())
			paragraph.Reset()
		}
	}
	for _, raw := range c.Data {
		var header struct {
			Type        string `json:"type"`
			Modificator string `json:"modificator"`
		}
		if json.Unmarshal(raw, &header) != nil {
			flush()
			continue
		}
		if header.Type != "text" && header.Type != "link" {
			flush()
		}
		if txt := extractText(raw); txt != "" {
			paragraph.WriteString(txt)
		}
		if header.Modificator == "BLOCK_END" || header.Type == "header" || header.Type == "list" {
			flush()
		}
	}
	flush()
	if len(texts) == 0 && len(c.Content) > 0 {
		var fallback any
		if json.Unmarshal(c.Content, &fallback) == nil {
			return flattenText(fallback)
		}
	}
	return strings.Join(texts, "\n")
}
func appendComments(out *[]commentView, comments []boosty.Comment, depth int) {
	// Match the same bounded preorder used by countComments and live previews.
	// Any omitted nodes force the result to be marked partial by countComments.
	boosty.WalkCommentTree(comments, func(c *boosty.Comment, level int) {
		a := c.Author.Name
		if a == "" {
			a = "Пользователь"
		}
		date := ""
		if c.CreatedAt > 0 {
			date = time.Unix(c.CreatedAt, 0).UTC().Format("02.01.2006 15:04")
		}
		content := commentText(*c)
		if c.IsDeleted {
			content = "Комментарий удалён"
		}
		*out = append(*out, commentView{Author: a, Text: content, Runs: commentInlineRuns(*c), Level: depth + level, Date: date})
	})
}

// Unsupported Boosty blocks are preserved verbatim in post.json, but cannot
// be represented as complete content. Mark the archive partial rather than
// silently reporting success or dropping the old revision of changed data.
func recordUnsupportedPostBlocks(man *ArchiveManifest, blocks []archiveBlock) {
	missing := 0
	for _, block := range blocks {
		if block.Type == "unsupported" {
			missing++
		}
	}
	if missing > 0 {
		man.Failures = append(man.Failures, fmt.Sprintf("Не отображено неподдерживаемых блоков публикации: %d; исходные данные сохранены в post.json", missing))
	}
}

// Derive the visible partial status from the published manifest, not
// from an intermediate worker flag. Reasons are also available offline.
func archivePartialReason(man ArchiveManifest, done, total int) string {
	var reasons []string
	switch man.CommentsStatus {
	case "частично", "ошибка получения":
		note := man.CommentsNote
		if note == "" {
			note = "не удалось получить все комментарии"
		}
		reasons = append(reasons, "Комментарии: "+note)
	}
	if done < total {
		reasons = append(reasons, fmt.Sprintf("Медиа: сохранено %d из %d", done, total))
	}
	if len(man.Failures) != 0 {
		reasons = append(reasons, fmt.Sprintf("Ошибок сохранения: %d", len(man.Failures)))
	}
	if len(reasons) == 0 {
		return ""
	}
	return "Архив частичный: " + strings.Join(reasons, "; ") + ". Подробности в manifest.json."
}

func redactNetError(err error) string {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err.Error()
	}
	return err.Error()
}
func writeJSON(p string, val any) error {
	b, e := json.MarshalIndent(val, "", "  ")
	if e != nil {
		return e
	}
	return writeAtomic(p, b)
}
func (a *App) runJob(id string) {
	job, ctx, run, ok := a.startDownload(id)
	if ok {
		a.runClaimedDownload(ctx, job, run)
	}
}

func (a *App) startDownload(id string) (Job, context.Context, *downloadRun, bool) {
	a.downloadMu.Lock()
	defer a.downloadMu.Unlock()
	// A quota serializes writes for the owner. Keep its extra jobs in the
	// durable queue so they do not consume global slots while waiting.
	var blockedOwners map[string]bool
	for _, run := range a.downloadCancel {
		if quota, _ := a.accounts.ownerQuota(run.owner); quota > 0 {
			if blockedOwners == nil {
				blockedOwners = make(map[string]bool)
			}
			blockedOwners[run.owner] = true
		}
	}
	job, ok := a.store.claimQueued(id, blockedOwners)
	if !ok {
		return Job{}, nil, nil, false
	}
	ctx, cancel := context.WithTimeout(a.ctx, 3*time.Hour)
	if a.downloadCancel == nil {
		a.downloadCancel = make(map[string]*downloadRun)
	}
	run := &downloadRun{cancel: cancel, owner: job.OwnerID, started: time.Now().UTC(), limiter: &a.downloadLimiter, rate: a.accounts.downloadRate}
	ctx = context.WithValue(ctx, downloadRunKey{}, run)
	a.downloadCancel[job.ID] = run
	return job, ctx, run, true
}

func (a *App) runClaimedDownload(ctx context.Context, job Job, run *downloadRun) {
	defer func() {
		run.cancel()
		a.downloadMu.Lock()
		a.accountDownloadRunLocked(run, time.Now().UTC())
		if a.downloadCancel[job.ID] == run {
			delete(a.downloadCancel, job.ID)
		}
		a.downloadMu.Unlock()
	}()
	// Hold the write gate through durable completion metadata. A ZIP, HTML
	// or Range reader must never observe a partially refreshed live archive.
	run.phase.Store("Ожидание доступа к архиву")
	gateCtx, cancelGate := context.WithTimeout(ctx, 2*time.Minute)
	unlock, gateErr := a.archiveGates.writeContext(gateCtx, job)
	cancelGate()
	keepCheckpoint := gateErr != nil
	if gateErr == nil {
		defer unlock()
		defer func() {
			if !keepCheckpoint {
				logCheckpointError(discardJobDownloadCheckpoint(a.store.root, job))
			}
		}()
	}
	// A permission can be revoked while a job is waiting in the queue.
	for _, feature := range []struct {
		requested bool
		key       string
	}{
		{true, "createArchives"}, {job.IncludeComments, "saveComments"}, {job.IncludeFiles, "saveFiles"},
		{job.IncludeVideos, "saveVideos"}, {job.IncludeAudio, "saveAudio"},
	} {
		if feature.requested && !a.accounts.allowed(job.OwnerID, feature.key) {
			job.State = "failed"
			job.Error = "загрузка запрещена администратором: " + feature.key
			if err := a.store.upsert(job); err != nil {
				fmt.Fprintf(os.Stderr, "cannot persist archive policy rejection: %v\n", err)
			}
			return
		}
	}
	job.Error = ""
	previousCapture := job.ArchiveUpdatedAt
	err := gateErr
	if err == nil {
		err = a.archive(ctx, &job)
	} else {
		err = fmt.Errorf("ожидание доступа к архиву: %w", err)
	}
	// The directory transaction has already persisted the final job and
	// notified the shadow. Do not reapply stale grants or reset a committed
	// archive to queued just because shutdown arrived after its commit.
	if !job.ArchiveUpdatedAt.Equal(previousCapture) {
		return
	}
	a.downloadMu.Lock()
	defer a.downloadMu.Unlock()
	finishUnpublishedArchiveAttempt(&job, err, a.ctx.Err() != nil)
	if run.pause.Load() && errors.Is(ctx.Err(), context.Canceled) {
		job.State = "failed"
		job.Error = queuedPauseReason
		keepCheckpoint = true
		if run.pauseErr != nil {
			job.Error = queuedPauseReason + pauseWarningSeparator + redactNetError(run.pauseErr)
			logCheckpointError(run.pauseErr)
		}
	} else if run.stopRequested || (a.ctx.Err() == nil && errors.Is(ctx.Err(), context.Canceled)) {
		// An explicit user stop must survive concurrent service shutdown.
		job.State = "failed"
		job.Error = "загрузка остановлена пользователем"
		// The gate can be canceled before acquisition. In that case the
		// archive cleanup defer was never installed. The checkpoint belongs
		// to this job, and downloadMu prevents a new worker from claiming it
		// before the stopped state is persisted.
		if gateErr != nil {
			logCheckpointError(discardJobDownloadCheckpoint(a.store.root, job))
		}
	} else if a.ctx.Err() != nil {
		keepCheckpoint = true
	}
	if err := a.store.upsert(job); err == nil {
		// File history and manifest changes have finished. SQL media shadow
		// is non-authoritative and follows only after the durable JSON status.
		a.store.notifySQLiteMedia()
	} else {
		fmt.Fprintf(os.Stderr, "cannot persist archive completion: %v\n", err)
	}
}

// Only a committed directory transaction may mark a job done or partial.
func finishUnpublishedArchiveAttempt(job *Job, err error, stopping bool) {
	job.CommentsPartial = false
	if stopping {
		job.State = "queued"
		job.Error = ""
		return
	}
	job.State = "failed"
	if err == nil {
		job.Error = "архив не опубликован"
	} else {
		job.Error = redactNetError(err)
	}
}

func (a *App) archive(ctx context.Context, j *Job) error {
	// The archive worker holds its archive gate. The video worker never
	// blocks on archive gates while holding an owner gate (tryRead/tryWrite).
	setDownloadPhase(ctx, "Ожидание записи")
	policy := a.accounts.policyForOwner(j.OwnerID)
	shared := policy.MaxUserGiB == 0
	acquire := a.mediaOwnerGates.acquire
	if shared {
		acquire = a.mediaOwnerGates.acquireShared
	}
	unlockOwner, err := acquire(ctx, j.OwnerID)
	if err != nil {
		return err
	}
	// A quota may have been enabled while waiting. Never begin a quota
	// snapshot under a shared lease. Existing jobs keep their policy snapshot.
	policy = a.accounts.policyForOwner(j.OwnerID)
	if shared && policy.MaxUserGiB > 0 {
		unlockOwner()
		unlockOwner, err = a.mediaOwnerGates.acquire(ctx, j.OwnerID)
		if err != nil {
			return err
		}
		policy = a.accounts.policyForOwner(j.OwnerID)
	}
	defer unlockOwner()
	ctx = withStorageBudget(ctx, a.store.root, j.OwnerID, policy.MinFreeGiB, policy.MaxUserGiB)
	ctx = withSegmentWorkers(ctx, policy.SegmentWorkers)
	ctx = withDownloadQuality(ctx, policy.DownloadQuality)
	if err := checkStorageBudget(ctx, 0); err != nil {
		return err
	}
	c, e := a.client(j.OwnerID)
	if e != nil {
		return e
	}
	setDownloadPhase(ctx, "Получение публикации")
	p, e := c.Post(ctx, j.Author, j.PostID)
	if e != nil {
		return e
	}
	if !p.HasAccess {
		return errors.New("нет доступа к этому посту: необходима действующая подписка")
	}
	if len(j.ReloadMedia) != 0 {
		return a.reloadArchiveMedia(ctx, j, p, trackDownloadBytes(ctx, c.MediaGet), func(ctx context.Context) (*boosty.Post, error) {
			return c.Post(ctx, j.Author, j.PostID)
		})
	}
	// Only Boosty's own subscription listing can supply the owner's tier.
	// An accessible post may also be free or purchased independently, so we
	// deliberately do not infer its required tier from this snapshot.
	if j.Subscription == nil && c.HasToken() {
		checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		listing, checkErr := a.lookupSubscriptions(checkCtx, j.OwnerID)
		cancel()
		if checkErr == nil {
			for _, sub := range listing.Authors {
				if strings.EqualFold(sub.Blog, j.Author) {
					j.Subscription = captureSubscription(sub, time.Now().UTC())
					break
				}
			}
		}
	}
	j.Title = p.Title
	if !boosty.PublicationDate(p.PublishTime).IsZero() {
		j.PublishTime = p.PublishTime
	}
	j.RequiredTier = boosty.ParsePostRequirement(p.Raw)
	// Capture the previous complete copy before staging the new archive.
	// Failed downloads will not affect the still-published directory.
	// Revalidate the SQL-first ACL/memory generation before touching archive
	// files; a later progress checkpoint alone cannot undo file writes.
	if err := a.store.guardArchiveFileMutation(*j); err != nil {
		return fmt.Errorf("unsafe archive generation before file changes: %w", err)
	}
	revisionID, e := a.store.saveArchiveRevision(*j)
	if e != nil {
		return fmt.Errorf("не удалось сохранить прошлую версию: %w", e)
	}
	stage, e := a.store.beginArchiveUpdate(*j)
	if e != nil {
		return fmt.Errorf("не удалось подготовить новую версию архива: %w", e)
	}
	defer func() {
		// Never discard the stage while a prepared journal may need it for
		// recovery. Otherwise drop all interrupted, unpublished downloads.
		a.store.archiveUpdateMu.Lock()
		defer a.store.archiveUpdateMu.Unlock()
		if _, pending, err := archiveUpdateReadJournal(a.store.root); err == nil && !pending {
			_ = os.RemoveAll(stage.Path)
		}
	}()
	folder := stage.Path
	mediaFolder := filepath.Join(folder, "media")
	if e = os.MkdirAll(mediaFolder, 0700); e != nil {
		return e
	}
	// The new stage may contain hardlinks to the previous archive. Count
	// their logical bytes before any raw payload or HTML is replaced.
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return fmt.Errorf("квота перед записью метаданных: %w", err)
	}
	compressionPolicy := a.accounts.policy()
	man := ArchiveManifest{Title: p.Title, Author: j.Author, PostID: j.PostID, Source: j.URL, PublishTime: p.PublishTime, CapturedAt: time.Now().UTC(), CommentsStatus: "не запрашивались", CommentExpected: p.Count.Comments, Subscription: j.Subscription, RequiredTier: j.RequiredTier}
	if e = writeArchiveJSONWithBudget(ctx, filepath.Join(folder, "post.json"), json.RawMessage(p.Raw), compressionPolicy.CompressionLevel); e != nil {
		return e
	}
	var comments boosty.CommentResult
	if j.IncludeComments {
		setDownloadPhase(ctx, "Загрузка комментариев")
		comments, e = c.Comments(ctx, j.Author, j.PostID, p.Count.Comments)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			man.CommentsStatus = "ошибка получения"
			man.CommentsNote = redactNetError(e)
			man.Failures = append(man.Failures, "Комментарии: "+man.CommentsNote)
		} else {
			if e = writeArchiveJSONWithBudget(ctx, filepath.Join(folder, "comments.json"), comments, compressionPolicy.CompressionLevel); e != nil {
				return e
			}
			if len(comments.Raw) > 0 {
				if e = writeArchiveJSONWithBudget(ctx, filepath.Join(folder, "comments-raw.json"), json.RawMessage(comments.Raw), compressionPolicy.CompressionLevel); e != nil {
					return e
				}
			}
			man.CommentCount = comments.Received
			if comments.Partial {
				man.CommentsStatus = "частично"
				man.CommentsNote = comments.Reason
			} else {
				man.CommentsStatus = "сохранены полностью (по данным API)"
			}
		}
	}
	// Read the previous manifest solely as a verification baseline. Existing
	// media without a digest cannot be trusted, even if it has a nonzero size.
	prior := map[string]ArchiveAsset{}
	if b, err := os.ReadFile(filepath.Join(folder, "manifest.json")); err == nil {
		var old ArchiveManifest
		if json.Unmarshal(b, &old) == nil {
			for _, asset := range old.Assets {
				prior[asset.Filename] = asset
			}
		}
	}
	// The stage now contains hardlinked old files plus newly written raw
	// metadata. Refresh the accounting before any media transfer begins.
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return fmt.Errorf("квота перед загрузкой медиа: %w", err)
	}
	rawMedia := boosty.ExtractMedia(p)
	// Preserve only fully verified, newly completed assets from this
	// unpublished attempt, before the stage cleanup runs.
	var completed []completedPauseAsset
	defer func() {
		saveCompletedPauseAssets(ctx, a.store.root, *j, completed)
	}()
	conflicts := archiveMediaConflicts(rawMedia)
	selectionKeys := mediaSelectionKeys(rawMedia)
	// Startup can requeue a job with its last persisted counters.
	j.TotalFiles, j.DoneFiles = 0, 0
	for i, m := range rawMedia {
		if !archiveIncludesMedia(*j, m, selectionKeys[i]) {
			continue
		}
		j.TotalFiles++
	}
	if err := a.store.upsert(*j); err != nil {
		return fmt.Errorf("cannot persist archive media inventory: %w", err)
	}
	progress := archiveProgressBatch{lastWrite: time.Now(), lastDone: j.DoneFiles}
	setArchiveFileProgress(ctx, *j)
	for i, m := range rawMedia {
		if !archiveIncludesMedia(*j, m, selectionKeys[i]) {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if err := a.store.guardArchiveFileMutation(*j); err != nil {
			return fmt.Errorf("unsafe archive generation before media write: %w", err)
		}
		name := boosty.MediaName(m, i)
		if conflicts[name] {
			man.Failures = append(man.Failures, fmt.Sprintf("%s: неоднозначное или недопустимое имя файла (медиа %d)", m.Type, i+1))
			continue
		}
		dest := filepath.Join(mediaFolder, name)
		quality := ""
		if m.Type == "ok_video" {
			var source string
			quality, source = chooseDownloadVideo(m, downloadQuality(ctx))
			if source == "" {
				man.Failures = append(man.Failures, "Видео: выбранное качество недоступно")
				continue
			}
		}
		setDownloadPhase(ctx, "Файл "+name)
		resetCurrentDownload(ctx)
		if previous, known := prior[name]; known && previous.Type == m.Type &&
			(m.Type != "ok_video" || previous.SourceQuality == quality || (previous.SourceQuality == "" && downloadQuality(ctx) == "best")) {
			valid, err := verifyAsset(dest, previous)
			if err == nil && valid && (m.Size <= 0 || m.Size == previous.Size) {
				verified := previous
				verified.Title = m.Title
				verified.SourceQuality = quality
				if verified.Title == "" {
					verified.Title = m.Type
				}
				man.Assets = append(man.Assets, verified)
				if compressionPolicy.DeduplicateMedia {
					_ = a.store.deduplicateAsset(dest, previous.SHA256, previous.Size)
				}
				j.DoneFiles++
				if err := progress.record(ctx, *j, time.Now(), a.store.upsert); err != nil {
					return fmt.Errorf("cannot persist reused media progress: %w", err)
				}
				continue
			}
		}
		expectedSize := m.Size
		if m.Type == "ok_video" {
			expectedSize = 0 // Boosty may report a different resolution’s size.
		}
		mediaCtx := ctx
		if selectionKeys[i] != "" {
			mediaCtx = withDirectPauseCheckpoint(ctx, a.store.root, *j, selectionKeys[i])
		}
		identity := completedMediaIdentity(p.Raw, m, quality)
		size, digest, restored, downloadErr := restoreCompletedPauseAsset(mediaCtx, identity, dest)
		refreshed := false
		if downloadErr == nil && !restored {
			size, digest, downloadErr = downloadMediaWithRecovery(mediaCtx, trackDownloadBytes(ctx, c.MediaGet), func(ctx context.Context) (*boosty.Post, error) {
				refreshed = true
				return c.Post(ctx, j.Author, j.PostID)
			}, p, m, dest, expectedSize)
		}
		if downloadErr != nil {
			// Running out of local storage is not a remote missing asset.
			// Abort the entire staged refresh, leaving the published archive
			// intact even when cleanup frees enough space for a manifest.
			if fatalArchiveMediaError(downloadErr) {
				return fmt.Errorf("запись медиа прервана: %w", downloadErr)
			}
			man.Failures = append(man.Failures, fmt.Sprintf("%s: %s", m.Type, redactNetError(downloadErr)))
			continue
		}
		title := m.Title
		if title == "" {
			title = m.Type
		}
		man.Assets = append(man.Assets, ArchiveAsset{Filename: name, Type: m.Type, Title: title, Size: size, SHA256: digest, SourceQuality: quality})
		if compressionPolicy.DeduplicateMedia {
			if err := a.store.deduplicateAsset(dest, digest, size); err != nil {
				// Deduplication is an optimization; a complete downloaded file remains valid.
				// Never fail an archive or silently swap damaged data because the cache failed.
				fmt.Fprintf(os.Stderr, "dedup: %v\n", err)
			}
		}
		if !restored && !refreshed && selectionKeys[i] != "" && identity != "" && size > 0 {
			completed = append(completed, completedPauseAsset{key: selectionKeys[i], identity: identity, path: dest, size: size, digest: digest})
		}
		// Old blobs remain untouched until the new directory commits.
		j.DoneFiles++
		if err := progress.record(ctx, *j, time.Now(), a.store.upsert); err != nil {
			return fmt.Errorf("cannot persist downloaded media progress: %w", err)
		}
	}
	// Keep completed encodes only when the original SHA-256 still matches.
	// This prevents a refresh from losing an Immich-style derivative copy.
	retainVerifiedRenditions(&man, prior, mediaFolder)
	var cv []commentView
	if j.IncludeComments {
		appendComments(&cv, comments.Comments, 0)
	}
	// A completed archive has its own immutable capture date, independent of
	// the task's UpdatedAt (which changes on shares, retries and progress).
	resetCurrentDownload(ctx)
	setDownloadPhase(ctx, "Сохранение архива")
	man.CapturedAt = time.Now().UTC()
	blocks := archiveContentBlocks(p, man.Assets)
	recordUnsupportedPostBlocks(&man, blocks)
	man.ContentSHA256, e = archiveContentFingerprint(man, blocks, cv)
	if e != nil {
		return e
	}
	if err := a.store.guardArchiveFileMutation(*j); err != nil {
		return fmt.Errorf("unsafe archive generation before publishing manifest: %w", err)
	}
	manifestBytes, e := json.MarshalIndent(man, "", "  ")
	if e != nil {
		return e
	}
	if e = writeBudgetedArchiveFile(ctx, filepath.Join(folder, "manifest.json"), manifestBytes); e != nil {
		return e
	}
	var html bytes.Buffer
	if e = pageTemplate.Execute(&html, renderData{ArchiveManifest: man, Blocks: blocks, Comments: cv}); e != nil {
		return e
	}
	if e = writeBudgetedArchiveFile(ctx, filepath.Join(folder, "index.html"), html.Bytes()); e != nil {
		return e
	}
	// Include manifest, HTML, deduplication and temporary files that were
	// not charged through guardedWriter. No media budget scope is active.
	if err := reconcileArchiveStorageBudget(ctx); err != nil {
		return fmt.Errorf("квота перед публикацией архива: %w", err)
	}
	if err := a.store.guardArchiveFileMutation(*j); err != nil {
		return fmt.Errorf("unsafe archive generation before directory publication: %w", err)
	}
	// Manifest/HTML generation and other workers may have consumed the
	// physical reserve since the last media write. Do not replace a live
	// archive after a failed final storage check.
	if err := checkStorageBudget(ctx, 0); err != nil {
		return fmt.Errorf("публикация архива прервана: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	published, err := a.store.publishArchiveUpdate(*j, stage)
	if err != nil {
		return fmt.Errorf("не удалось атомарно опубликовать архив: %w", err)
	}
	if !published {
		return errors.New("публикация архива была отменена")
	}

	j.ArchiveUpdatedAt = man.CapturedAt
	j.CommentsPartial = archivePartialReason(man, j.DoneFiles, j.TotalFiles) != ""
	if !j.CommentsPartial {
		if _, err := a.store.discardIdenticalRevision(*j, revisionID); err != nil {
			fmt.Fprintf(os.Stderr, "revisions dedup: %v\n", err)
		}
	}
	retention := a.accounts.policy()
	if err := a.store.pruneArchiveRevisions(*j, retention.RevisionLimit, retention.revisionMaxGiB()); err != nil {
		fmt.Fprintf(os.Stderr, "revisions cleanup: %v\n", err)
	}
	// Reclaim only after the current revision and history retention commit.
	digests := make([]string, 0, len(prior))
	for _, previous := range prior {
		if previous.SHA256 != "" {
			digests = append(digests, previous.SHA256)
		}
	}
	if err := a.store.discardBlobsIfUnreferenced(digests); err != nil {
		fmt.Fprintf(os.Stderr, "CAS cleanup: %v\n", err)
	}
	// A published partial archive is a committed result, not a failed write.
	return nil
}
