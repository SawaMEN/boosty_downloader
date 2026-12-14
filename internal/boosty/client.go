package boosty

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// PostURL rejects arbitrary remote URLs. Only Boosty post URLs are accepted.
func PostURL(raw string) (author, id string, err error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil || u.Scheme != "https" || (u.Hostname() != "boosty.to" && u.Hostname() != "www.boosty.to") || u.Port() != "" || u.User != nil {
		return "", "", errors.New("требуется HTTPS-ссылка на пост boosty.to")
	}
	p := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if len(p) != 3 || p[1] != "posts" {
		return "", "", errors.New("ожидается ссылка /автор/posts/идентификатор")
	}
	for i := range p {
		p[i], err = url.PathUnescape(p[i])
		if err != nil {
			return "", "", errors.New("неверная кодировка ссылки")
		}
	}
	if !safeSegment(p[0]) || !safeSegment(p[2]) {
		return "", "", errors.New("недопустимый идентификатор поста")
	}
	return p[0], p[2], nil
}
func safeSegment(s string) bool {
	if s == "" || len(s) > 128 || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// Public media transport blocks private, loopback, link-local and reserved IPs,
// including redirects and DNS-resolved addresses. No proxy env variables are used.
func permittedIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	if v := ip.To4(); v != nil {
		if v[0] == 0 || v[0] == 10 || v[0] == 127 || v[0] >= 224 || v[0] == 169 && v[1] == 254 || v[0] == 100 && v[1] >= 64 && v[1] <= 127 || v[0] == 192 && v[1] == 0 && v[2] == 0 || v[0] == 192 && v[1] == 0 && v[2] == 2 || v[0] == 198 && v[1] == 18 || v[0] == 198 && v[1] == 19 || v[0] == 198 && v[1] == 51 && v[2] == 100 || v[0] == 203 && v[1] == 0 && v[2] == 113 {
			return false
		}
	}
	return true
}
func validateMediaURL(raw string) error {
	u, e := url.Parse(raw)
	if e != nil || u == nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return errors.New("разрешены только HTTPS-адреса медиа")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("недопустимый порт медиа")
	}
	return nil
}

type Tokens struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken,omitempty"`
	DeviceID     string `json:"deviceId,omitempty"`
	ExpiresAt    int64  `json:"expiresAt,omitempty"`
}
type Media struct {
	ID             string          `json:"id"`
	Type           string          `json:"type"`
	Title          string          `json:"title"`
	URL            string          `json:"url"`
	Size           int64           `json:"size"`
	PlayerURLs     []PlayerURL     `json:"playerUrls"`
	Duration       json.RawMessage `json:"duration"`
	Preview        json.RawMessage `json:"preview"`
	DefaultPreview json.RawMessage `json:"defaultPreview"`
}
type PlayerURL struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// PostRequirement is the tier Boosty reports on the post itself, which
// differs from the viewer's own subscribed tier. All fields are observational:
// the server must still verify Post.HasAccess with that specific account.
type PostRequirement struct {
	TierName       string  `json:"tierName,omitempty"`
	TierPrice      float64 `json:"tierPrice,omitempty"`
	SinglePurchase float64 `json:"singlePurchase,omitempty"`
	Source         string  `json:"source"`
}

func ParsePostRequirement(raw json.RawMessage) *PostRequirement {
	var payload struct {
		SubscriptionLevel json.RawMessage `json:"subscriptionLevel"`
		Price             json.RawMessage `json:"price"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	result := &PostRequirement{Source: "boosty_post"}
	if len(payload.SubscriptionLevel) > 0 && string(payload.SubscriptionLevel) != "null" {
		var level struct {
			Name  string          `json:"name"`
			Price json.RawMessage `json:"price"`
		}
		if json.Unmarshal(payload.SubscriptionLevel, &level) == nil && level.Name != "" {
			name := []rune(level.Name)
			if len(name) > 128 {
				name = name[:128]
			}
			result.TierName = string(name)
			_ = json.Unmarshal(level.Price, &result.TierPrice)
			if result.TierPrice < 0 {
				result.TierPrice = 0
			}
		}
	}
	if len(payload.Price) > 0 {
		_ = json.Unmarshal(payload.Price, &result.SinglePurchase)
	}
	if result.SinglePurchase < 0 {
		result.SinglePurchase = 0
	}
	// Missing/unknown price and tier never imply a paid or free entitlement.
	if result.TierName == "" && result.SinglePurchase == 0 {
		return nil
	}
	return result
}

type Post struct {
	Raw         json.RawMessage   `json:"-"`
	ID          string            `json:"id"`
	Title       string            `json:"title"`
	HasAccess   bool              `json:"hasAccess"`
	PublishTime int64             `json:"publishTime"`
	SignedQuery string            `json:"signedQuery"`
	Data        []json.RawMessage `json:"data"`
	Count       struct {
		Comments int `json:"comments"`
	} `json:"count"`
	User struct {
		Name      string          `json:"name"`
		BlogURL   string          `json:"blogUrl"`
		AvatarURL json.RawMessage `json:"avatarUrl"`
		HasAvatar *bool           `json:"hasAvatar"`
	} `json:"user"`
}
type Comment struct {
	ID         string            `json:"id"`
	IntID      int64             `json:"intId,omitempty"`
	ParentID   int64             `json:"parentId,omitempty"`
	Content    json.RawMessage   `json:"content"`
	Data       []json.RawMessage `json:"data"`
	ReplyCount int               `json:"replyCount"`
	IsDeleted  bool              `json:"isDeleted"`
	Replies    struct {
		Data  []Comment        `json:"data"`
		Extra commentPageExtra `json:"extra"`
	} `json:"replies"`
	Author struct {
		Name string `json:"name"`
	} `json:"author"`
	CreatedAt int64 `json:"createdAt"`
}

// The undocumented comments endpoint may report pagination hints without
// serving a working offset. A page that explicitly reports more results
// must never be labelled complete just because it contains fewer than limit.
type commentPageExtra struct {
	IsLast *bool  `json:"isLast"`
	Offset string `json:"offset"`
}

type CommentResult struct {
	Raw      json.RawMessage `json:"-"`
	Comments []Comment       `json:"comments"`
	Partial  bool            `json:"partial"`
	Expected int             `json:"expected"`
	Received int             `json:"received"`
	Reason   string          `json:"reason,omitempty"`
}

type Client struct {
	mu         sync.Mutex
	tokens     Tokens
	generation uint64
	refreshing *tokenRefresh
	save       func(Tokens) error
	api        *http.Client
	media      *http.Client
	apiBase    string
}

type tokenRefresh struct {
	done chan struct{}
	err  error
}

var errCredentialsChanged = errors.New("учётные данные Boosty изменились; повторите запрос")

func New(tokens Tokens, save func(Tokens) error) *Client {
	return &Client{tokens: tokens, save: save, api: safeMediaClient(), media: safeMediaClient(), apiBase: "https://api.boosty.to"}
}

// CloseIdleConnections releases both owner-local HTTP pools without
// interrupting active requests or changing credentials.
func (c *Client) CloseIdleConnections() {
	if c.api != nil {
		c.api.CloseIdleConnections()
	}
	if c.media != nil {
		c.media.CloseIdleConnections()
	}
}

func (c *Client) SetTokens(t Tokens) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.save != nil {
		if err := c.save(t); err != nil {
			return err
		}
	}
	c.tokens = t
	c.generation++
	c.refreshing = nil
	return nil
}
func (c *Client) HasToken() bool   { c.mu.Lock(); defer c.mu.Unlock(); return c.tokens.AccessToken != "" }
func (c *Client) Snapshot() Tokens { c.mu.Lock(); defer c.mu.Unlock(); return c.tokens }
func (c *Client) CredentialGeneration() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}
func (c *Client) doJSON(ctx context.Context, route string, result any) error {
	c.mu.Lock()
	t, generation := c.tokens, c.generation
	c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+route, nil)
		if e != nil {
			return e
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", "Mozilla/5.0 BoostyArchiver/0.1")
		if t.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+t.AccessToken)
		}
		resp, e := c.api.Do(req)
		if e != nil {
			return e
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && t.RefreshToken != "" {
			resp.Body.Close()
			if e = c.refresh(ctx, t, generation); e != nil {
				return fmt.Errorf("сессия Boosty истекла: %w", e)
			}
			c.mu.Lock()
			if c.generation != generation {
				c.mu.Unlock()
				return errCredentialsChanged
			}
			t = c.tokens
			c.mu.Unlock()
			continue
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("Boosty API вернул HTTP %d", resp.StatusCode)
		}
		if e := json.NewDecoder(io.LimitReader(resp.Body, 12<<20)).Decode(result); e != nil {
			return e
		}
		c.mu.Lock()
		changed := c.generation != generation
		c.mu.Unlock()
		if changed {
			return errCredentialsChanged
		}
		return nil
	}
	return errors.New("не удалось авторизоваться в Boosty")
}
func (c *Client) refresh(ctx context.Context, previous Tokens, generation uint64) error {
	c.mu.Lock()
	if c.generation != generation {
		c.mu.Unlock()
		return errCredentialsChanged
	}
	if c.tokens != previous {
		c.mu.Unlock()
		return nil
	}
	if flight := c.refreshing; flight != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-flight.done:
			return flight.err
		}
	}
	flight := &tokenRefresh{done: make(chan struct{})}
	c.refreshing = flight
	c.mu.Unlock()

	updated, err := c.requestRefreshedTokens(ctx, previous)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation || c.tokens != previous || c.refreshing != flight {
		err = errCredentialsChanged
	} else if err == nil {
		if c.save != nil {
			err = c.save(updated)
		}
		if err == nil {
			c.tokens = updated
		}
	}
	if c.refreshing == flight {
		c.refreshing = nil
	}
	flight.err = err
	close(flight.done)
	return err
}

func (c *Client) requestRefreshedTokens(ctx context.Context, previous Tokens) (Tokens, error) {
	if previous.DeviceID == "" {
		return Tokens{}, errors.New("для обновления токена требуется deviceId")
	}
	b, _ := json.Marshal(map[string]string{"device_id": previous.DeviceID, "refresh_token": previous.RefreshToken})
	req, e := http.NewRequestWithContext(ctx, "POST", c.apiBase+"/oauth/token/", bytes.NewReader(b))
	if e != nil {
		return Tokens{}, e
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	res, e := c.api.Do(req)
	if e != nil {
		return Tokens{}, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return Tokens{}, fmt.Errorf("обновление отклонено (HTTP %d)", res.StatusCode)
	}
	var v struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int64  `json:"expires_in"`
	}
	if e := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&v); e != nil {
		return Tokens{}, e
	}
	if v.Access == "" || v.Refresh == "" {
		return Tokens{}, errors.New("Boosty не вернул токены")
	}
	previous.AccessToken = v.Access
	previous.RefreshToken = v.Refresh
	previous.ExpiresAt = time.Now().Unix() + v.Expires
	return previous, nil
}
func (c *Client) Post(ctx context.Context, author, id string) (*Post, error) {
	if !safeSegment(author) || !safeSegment(id) {
		return nil, errors.New("недопустимый путь")
	}
	var raw json.RawMessage
	e := c.doJSON(ctx, "/v1/blog/"+url.PathEscape(author)+"/post/"+url.PathEscape(id), &raw)
	if e != nil {
		return nil, e
	}
	p, err := decodePostIdentity(raw, author)
	if err != nil {
		return nil, err
	}
	if p.ID != id {
		return nil, errors.New("Boosty вернул другую публикацию")
	}
	if p.HasAccess && p.Data == nil {
		return nil, errors.New("Boosty не вернул содержимое доступной публикации")
	}
	if p.User.BlogURL == "" {
		p.User.BlogURL = author
	}
	p.Raw = raw
	return &p, nil
}

// Require an explicit entitlement from the API, not a guessed default.
// Feed summaries may omit content; a full accessible post may not.
func decodePostIdentity(raw json.RawMessage, author string) (Post, error) {
	var p Post
	if err := json.Unmarshal(raw, &p); err != nil {
		return Post{}, err
	}
	var access struct {
		HasAccess *bool `json:"hasAccess"`
	}
	if err := json.Unmarshal(raw, &access); err != nil {
		return Post{}, err
	}
	if !safeSegment(p.ID) || access.HasAccess == nil {
		return Post{}, errors.New("Boosty не подтвердил идентификатор или доступ к публикации")
	}
	if p.User.BlogURL != "" && !strings.EqualFold(p.User.BlogURL, author) {
		return Post{}, errors.New("Boosty вернул публикацию другого автора")
	}
	return p, nil
}
func commentPageHasMore(extra commentPageExtra) bool {
	return extra.IsLast != nil && !*extra.IsLast ||
		extra.Offset != "" && (extra.IsLast == nil || !*extra.IsLast)
}

func countComments(arr []Comment) (n int, truncated bool) {
	n, truncated, _ = inspectComments(arr, true)
	return
}

func inspectComments(arr []Comment, checkReplyCounts bool) (n int, truncated bool, threads int) {
	// Use the same traversal limits as the offline and live renderers.
	// Counting nodes that cannot be displayed would falsely report a fully
	// preserved discussion. Deleted stubs still preserve their reply trees.
	seen := make(map[string]bool)
	limited := WalkCommentTree(arr, func(x *Comment, _ int) {
		duplicate := x.ID != "" && seen[x.ID]
		if duplicate {
			truncated = true
		}
		if x.ID != "" {
			seen[x.ID] = true
		}
		if !x.IsDeleted && !duplicate {
			n++ // Boosty does not include deleted stubs in published counts.
		}
		if commentRepliesUnverified(x) || checkReplyCounts && commentReplyIncomplete(x) {
			threads++
		}
	})
	return n, truncated || limited || threads > 0, threads
}

// ParseMediaBlock is shared by the downloader and ordered content renderer.
// A malformed media record must not consume an index in only one of them.
func ParseMediaBlock(raw json.RawMessage) (Media, bool) {
	var m Media
	if json.Unmarshal(raw, &m) != nil || m.Size < 0 {
		return Media{}, false
	}
	switch m.Type {
	case "ok_video", "audio_file", "file", "image":
		return m, true
	default:
		return Media{}, false
	}
}

func ExtractMedia(p *Post) []Media {
	out := make([]Media, 0)
	for _, raw := range p.Data {
		if m, ok := ParseMediaBlock(raw); ok {
			out = append(out, m)
		}
	}
	return out
}
func BestVideo(m Media) string {
	order := []string{"ultra_hd", "full_hd", "high", "medium", "low", "tiny"}
	for _, q := range order {
		for _, p := range m.PlayerURLs {
			if p.Type == q && p.URL != "" {
				return p.URL
			}
		}
	}
	for _, p := range m.PlayerURLs {
		if p.URL != "" {
			return p.URL
		}
	}
	return ""
}
func MediaURL(p *Post, m Media) string {
	raw := m.URL
	if m.Type == "ok_video" {
		raw = BestVideo(m)
	}
	if raw == "" {
		return ""
	}
	if (m.Type == "audio_file" || m.Type == "file") && p.SignedQuery != "" {
		u, e := url.Parse(raw)
		if e != nil {
			return ""
		}
		extra := strings.TrimPrefix(p.SignedQuery, "?")
		if u.RawQuery == "" {
			u.RawQuery = extra
		} else {
			u.RawQuery += "&" + extra
		}
		raw = u.String()
	}
	return raw
}
func MediaName(m Media, i int) string {
	ext := ".bin"
	switch m.Type {
	case "ok_video":
		ext = ".mp4"
	case "audio_file":
		ext = ".mp3"
	case "image":
		ext = ".jpg"
	case "file":
		ext = path.Ext(m.Title)
	}
	base := m.ID
	if base == "" {
		base = strconv.Itoa(i)
	}
	return safeFilename(base) + ext
}
func safeFilename(s string) string {
	var b strings.Builder
	for _, c := range s {
		if c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' {
			b.WriteRune(c)
		}
	}
	if b.Len() == 0 {
		return "file"
	}
	return b.String()
}
func (c *Client) MediaGet(ctx context.Context, raw string, rangeHeader string, ifRange string) (*http.Response, error) {
	if err := validateMediaURL(raw); err != nil {
		return nil, err
	}
	req, e := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept-Encoding", "identity")
	if ifRange != "" {
		req.Header.Set("If-Range", ifRange)
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	return c.media.Do(req)
}

// Feed is a compact view of an author's recent posts. It deliberately never
// returns signed URLs or raw embedded media credentials to browsers.
type FeedPost struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	HasAccess   bool   `json:"hasAccess"`
	PublishTime int64  `json:"publishTime"`
	Comments    int    `json:"comments"`
	MediaCount  int    `json:"mediaCount"`
	MediaKind   string `json:"mediaKind,omitempty"`
	CoverIndex  *int   `json:"coverIndex,omitempty"`
	CoverURL    string `json:"-"`
	Duration    int64  `json:"duration,omitempty"`
	URL         string `json:"url"`
}
type FeedResult struct {
	Posts      []FeedPost `json:"posts"`
	NextOffset string     `json:"nextOffset,omitempty"`
	HasMore    bool       `json:"hasMore"`
	AuthorName string     `json:"authorName,omitempty"`
	Avatar     string     `json:"avatar,omitempty"`
	AvatarURL  string     `json:"-"`
}

func ValidBlog(name string) bool { return safeSegment(name) }
func (c *Client) Feed(ctx context.Context, blog, offset string) (FeedResult, error) {
	if !safeSegment(blog) {
		return FeedResult{}, errors.New("недопустимое имя автора")
	}
	endpoint := "/v1/blog/" + url.PathEscape(blog) + "/post/?limit=20&reply_limit=0&comments_limit=0"
	if len(offset) > 200 || strings.ContainsAny(offset, "\r\n") {
		return FeedResult{}, errors.New("неверный offset")
	}
	if offset != "" {
		endpoint += "&offset=" + url.QueryEscape(offset)
	}
	var result struct {
		Data  []json.RawMessage `json:"data"`
		Extra commentPageExtra  `json:"extra"`
	}
	if err := c.doJSON(ctx, endpoint, &result); err != nil {
		return FeedResult{}, err
	}
	if result.Data == nil {
		return FeedResult{}, errors.New("Boosty не вернул корректный массив публикаций")
	}
	if result.Extra.IsLast == nil && result.Extra.Offset == "" {
		return FeedResult{}, errors.New("Boosty не подтвердил конец списка публикаций")
	}
	out := FeedResult{Posts: []FeedPost{}, NextOffset: result.Extra.Offset, HasMore: commentPageHasMore(result.Extra)}
	if out.HasMore && (len(result.Data) == 0 || out.NextOffset == "" || out.NextOffset == offset ||
		len(out.NextOffset) > 200 || strings.ContainsAny(out.NextOffset, "\r\n")) {
		return FeedResult{}, errors.New("Boosty вернул неполную страницу или неверный offset публикаций")
	}
	if !out.HasMore {
		out.NextOffset = ""
	}
	seen := make(map[string]bool)
	for _, raw := range result.Data {
		p, err := decodePostIdentity(raw, blog)
		if err != nil {
			return FeedResult{}, err
		}
		if seen[p.ID] {
			return FeedResult{}, errors.New("Boosty вернул повторяющуюся публикацию")
		}
		seen[p.ID] = true
		if out.AuthorName == "" {
			out.AuthorName = p.User.Name
		}
		if out.AvatarURL == "" {
			out.AvatarURL = p.AvatarURL()
		}
		media := ExtractMedia(&p)
		item := FeedPost{ID: p.ID, Title: p.Title, HasAccess: p.HasAccess, PublishTime: p.PublishTime,
			Comments: p.Count.Comments, MediaCount: len(media), URL: PostURLFor(blog, p.ID)}
		if p.HasAccess {
			for i, m := range media {
				if item.MediaKind == "" || m.Type == "ok_video" && item.MediaKind != "ok_video" {
					item.MediaKind = m.Type
					item.Duration = VideoDuration(m)
				}
				if MediaPreviewURL(m) != "" && (item.CoverIndex == nil ||
					(m.Type == "ok_video" && media[*item.CoverIndex].Type != "ok_video")) {
					index := i
					item.CoverIndex = &index
					item.CoverURL = MediaPreviewURL(m)
				}
			}
		}
		out.Posts = append(out.Posts, item)
	}
	return out, nil
}
