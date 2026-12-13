package server

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

type videoSeek struct {
	Index   int   `json:"index"`
	Seconds int64 `json:"seconds"`
}

type videoChapter struct {
	Seconds int64  `json:"seconds"`
	Title   string `json:"title"`
}

const maxVideoChapters = 200
const maxChapterSeconds = 7 * 24 * 60 * 60

func postVideoIDs(media []boosty.Media) map[string]int {
	out := make(map[string]int)
	for i, item := range media {
		if item.Type != "ok_video" || item.ID == "" {
			continue
		}
		if _, duplicate := out[item.ID]; duplicate {
			out[item.ID] = -1
		} else {
			out[item.ID] = i
		}
	}
	return out
}

// Boosty emits timestamp links as type=link with a URL to this same
// post, t in seconds and tmid identifying the video block inside the post.
func postVideoSeek(raw string, post *boosty.Post, media []boosty.Media, videoByID map[string]int) *videoSeek {
	if len(videoByID) == 0 {
		return nil
	}
	author, id, err := boosty.PostURL(raw)
	if err != nil || id != post.ID || !strings.EqualFold(author, post.User.BlogURL) {
		return nil
	}
	u, _ := url.Parse(strings.TrimSpace(raw))
	query := u.Query()
	index, found := videoByID[query.Get("tmid")]
	seconds, err := strconv.ParseInt(query.Get("t"), 10, 64)
	if !found || index < 0 || err != nil || !validChapterTime(seconds, media[index]) {
		return nil
	}
	return &videoSeek{Index: index, Seconds: seconds}
}

func validChapterTime(seconds int64, m boosty.Media) bool {
	duration := boosty.VideoDuration(m)
	return seconds >= 0 && seconds < maxChapterSeconds && (duration == 0 || seconds < duration)
}

var chapterLine = regexp.MustCompile(`^[\s•*\-]*(\d{1,4}:[0-5]\d(?::[0-5]\d)?)(?:[\t ]+[–—.-]?[\t ]*|[–—-][\t ]*)(\S.*)$`)

func chapterLineTime(value string) int64 {
	var seconds int64
	for _, part := range strings.Split(value, ":") {
		n, _ := strconv.ParseInt(part, 10, 64)
		seconds = seconds*60 + n
	}
	return seconds
}

func postVideoChapters(blocks []sourceBlock, media []boosty.Media) map[int][]videoChapter {
	chapters := make(map[int][]videoChapter)
	singleVideo := -1
	for i, m := range media {
		if m.Type != "ok_video" {
			continue
		}
		if singleVideo != -1 {
			singleVideo = -1
			break
		}
		singleVideo = i
	}
	seen := make(map[videoSeek]bool)
	add := func(seek videoSeek, title string) {
		if seen[seek] || len(chapters[seek.Index]) >= maxVideoChapters {
			return
		}
		seen[seek] = true
		title = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(title), "-–—.:"))
		runes := []rune(title)
		if len(runes) > 160 {
			title = string(runes[:160])
		}
		chapters[seek.Index] = append(chapters[seek.Index], videoChapter{Seconds: seek.Seconds, Title: title})
	}
	for _, block := range blocks {
		for i, run := range block.Runs {
			if run.Seek == nil {
				continue
			}
			label := ""
			if i+1 < len(block.Runs) && block.Runs[i+1].Seek == nil {
				label, _, _ = strings.Cut(block.Runs[i+1].Text, "\n")
			}
			add(*run.Seek, label)
		}
	}
	// Plain timecodes are only assigned when the target video is unambiguous.
	if singleVideo >= 0 {
		for _, block := range blocks {
			for _, line := range strings.Split(block.Text, "\n") {
				if parts := chapterLine.FindStringSubmatch(line); parts != nil {
					seconds := chapterLineTime(parts[1])
					if validChapterTime(seconds, media[singleVideo]) {
						add(videoSeek{Index: singleVideo, Seconds: seconds}, parts[2])
					}
				}
			}
		}
	}
	for index, list := range chapters {
		sort.Slice(list, func(i, j int) bool { return list[i].Seconds < list[j].Seconds })
		chapters[index] = list
	}
	return chapters
}

func videoTimeLabel(seconds int64) string {
	if seconds < 3600 {
		return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d:%02d", seconds/3600, seconds/60%60, seconds%60)
}
