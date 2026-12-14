package server

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func (a *App) feedSources(w http.ResponseWriter, r *http.Request) {
	owner := principal(r).ID
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query != "" {
		if len(query) > 256 {
			fail(w, http.StatusBadRequest, "слишком длинный поиск автора")
			return
		}
		a.searchFeedAuthors(w, r, owner, query)
		return
	}
	public := []string{}
	if a.accounts.allowed(owner, "browseShared") {
		seen := make(map[string]bool)
		for _, job := range a.store.all() {
			// A personal grant must not promote a private author to this list.
			if job.SharedForAll && boosty.ValidBlog(job.Author) && (job.State == "done" || job.State == "partial") {
				blog := strings.ToLower(job.Author)
				if !seen[blog] {
					seen[blog] = true
					public = append(public, blog)
				}
			}
		}
		sort.Strings(public)
	}
	reply(w, http.StatusOK, map[string]any{
		"public": public,
		"saved":  a.store.authorsFor(owner),
	})
}

func (a *App) searchFeedAuthors(w http.ResponseWriter, r *http.Request, owner, query string) {
	client, err := a.client(owner)
	if err != nil {
		fail(w, http.StatusInternalServerError, "не удалось открыть подключение Boosty")
		return
	}
	if !client.HasToken() {
		reply(w, http.StatusOK, []boosty.AuthorProfile{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	authors, err := client.SearchAuthors(ctx, query)
	if err != nil {
		fail(w, http.StatusBadGateway, "поиск Boosty недоступен")
		return
	}
	for i := range authors {
		author := &authors[i]
		author.Avatar = a.authorAvatars.address(owner, author.Blog, author.AvatarURL)
	}
	reply(w, http.StatusOK, authors)
}
