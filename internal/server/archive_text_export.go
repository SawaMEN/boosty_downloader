package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const maxExportTextBytes = 16 << 20

func boundedPostPayload(ctx context.Context, base string) ([]byte, error) {
	return boundedArchiveJSONPayload(ctx, base, "post.json")
}

func boundedArchiveJSONPayload(ctx context.Context, base, name string) ([]byte, error) {
	if name != "post.json" && name != "comments.json" {
		return nil, errors.New("unsupported archive payload")
	}
	file, err := openArchiveRegular(base, name)
	if err == nil {
		defer file.Close()
		return io.ReadAll(io.LimitReader(file, maxExportTextBytes+1))
	}
	file, err = openArchiveRegular(base, name+".zst")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	binary, err := exec.LookPath("zstd")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "-q", "-d", "-c", "-M64M")
	cmd.Stdin = file
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(stdout, maxExportTextBytes+1))
	if readErr != nil || len(raw) > maxExportTextBytes {
		_ = cmd.Process.Kill()
		_ = stdout.Close()
		_ = cmd.Wait()
		return nil, errors.New("post export payload too large or unreadable")
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return raw, nil
}

func postMarkdownText(value string) string {
	return strings.NewReplacer("\\", "\\\\", "*", "\\*", "_", "\\_", "#", "\\#", "[", "\\[", "]", "\\]", "<", "\\<", ">", "\\>", "`", "\\`").Replace(value)
}

func formatArchivedPostText(post *boosty.Post, author string, markdown bool) string {
	var out strings.Builder
	title := post.Title
	if markdown {
		title = "# " + postMarkdownText(title)
	}
	out.WriteString(title + "\n" + author + "\n\n")
	for _, block := range postContentBlocks(post) {
		if block.Text == "" {
			continue
		}
		value := block.Text
		if markdown {
			value = postMarkdownText(value)
			switch block.Type {
			case "header":
				value = "## " + value
			case "list":
				value = "- " + value
			}
		}
		out.WriteString(value + "\n\n")
	}
	return out.String()
}

func (a *App) exportArchiveText(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format != "txt" && format != "md" {
		fail(w, 400, "выберите TXT или Markdown")
		return
	}
	job, ok := a.readableJob(r)
	if !ok || (job.State != "done" && job.State != "partial") {
		fail(w, 404, "архив не готов")
		return
	}
	unlock, ok := a.archiveGates.tryRead(job)
	if !ok {
		fail(w, 409, "архив обновляется")
		return
	}
	defer unlock()
	transfer := a.archiveTransfer(w, r, job)
	if !transfer.permitted() {
		fail(w, 404, "архив недоступен")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	raw, err := boundedPostPayload(ctx, a.store.archiveDir(job.OwnerID, job.Author, job.PostID))
	var post boosty.Post
	if err != nil || len(raw) > maxExportTextBytes || json.Unmarshal(raw, &post) != nil ||
		post.ID != job.PostID || !post.HasAccess || (post.User.BlogURL != "" && !strings.EqualFold(post.User.BlogURL, job.Author)) {
		fail(w, 409, "локальный текст публикации отсутствует или повреждён")
		return
	}
	content := formatArchivedPostText(&post, job.Author, format == "md")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=publication."+format)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(transfer, content)
}
