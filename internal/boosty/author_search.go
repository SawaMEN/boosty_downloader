package boosty

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

type AuthorProfile struct {
	Blog      string `json:"blog"`
	Title     string `json:"title,omitempty"`
	Avatar    string `json:"avatar,omitempty"`
	AvatarURL string `json:"-"`
}

func (c *Client) SearchAuthors(ctx context.Context, query string) ([]AuthorProfile, error) {
	query = strings.TrimSpace(query)
	if query == "" || len(query) > 256 {
		return nil, errors.New("укажите имя автора")
	}
	var response struct {
		Data struct {
			Blogs []struct {
				Blog struct {
					URL   string `json:"blogUrl"`
					Title string `json:"title"`
					Owner struct {
						Name      string          `json:"name"`
						Avatar    json.RawMessage `json:"avatarUrl"`
						HasAvatar *bool           `json:"hasAvatar"`
					} `json:"owner"`
				} `json:"blog"`
			} `json:"searchBlogs"`
		} `json:"data"`
	}
	if err := c.doJSON(ctx, "/v1/search/blog/?limit=20&search_query="+url.QueryEscape(query), &response); err != nil {
		return nil, err
	}
	out := make([]AuthorProfile, 0, min(len(response.Data.Blogs), 20))
	seen := make(map[string]bool)
	for _, entry := range response.Data.Blogs {
		blog := entry.Blog
		key := strings.ToLower(blog.URL)
		if !ValidBlog(blog.URL) || seen[key] {
			continue
		}
		seen[key] = true
		title := blog.Title
		if title == "" {
			title = blog.Owner.Name
		}
		out = append(out, AuthorProfile{Blog: blog.URL, Title: title, AvatarURL: avatarURL(blog.Owner.Avatar, blog.Owner.HasAvatar)})
		if len(out) == 20 {
			break
		}
	}
	return out, nil
}
