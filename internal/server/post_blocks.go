package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

// sourceBlock is the shared ordered representation for the live page and offline HTML.
// Media indices match boosty.ExtractMedia, not Post.Data (which also contains text).
type sourceBlock struct {
	Type   string      `json:"type"`
	Text   string      `json:"text,omitempty"`
	Runs   []inlineRun `json:"runs,omitempty"`
	Index  int         `json:"index,omitempty"`
	Digest string      `json:"-"`
}

// The archive fingerprint must change when previously unsupported content
// changes, or its old revision could be discarded. Never put unknown payloads
// (including signed CDN metadata) into the offline or live HTML.
func unsupportedSourceBlock(raw json.RawMessage) sourceBlock {
	digest := sha256.Sum256(raw)
	return sourceBlock{Type: "unsupported", Digest: hex.EncodeToString(digest[:])}
}

func postContentBlocks(post *boosty.Post) []sourceBlock {
	return postBlocksWithMedia(post, boosty.ExtractMedia(post), nil)
}

func postBlocksWithMedia(post *boosty.Post, media []boosty.Media, videoByID map[string]int) []sourceBlock {
	if videoByID == nil {
		videoByID = postVideoIDs(media)
	}
	out := make([]sourceBlock, 0, len(post.Data))
	mediaIndex := 0
	var paragraph strings.Builder
	var styled []inlineRun
	flushParagraph := func() {
		if paragraph.Len() != 0 {
			out = append(out, sourceBlock{Type: "text", Text: paragraph.String(), Runs: styled})
			paragraph.Reset()
			styled = nil
		}
	}
	for _, raw := range post.Data {
		var header struct {
			Type        string `json:"type"`
			Modificator string `json:"modificator"`
			URL         string `json:"url"`
		}
		if json.Unmarshal(raw, &header) != nil {
			flushParagraph()
			out = append(out, unsupportedSourceBlock(raw))
			continue
		}
		switch header.Type {
		case "text", "link":
			// Boosty stores a visual paragraph as adjacent Draft.js runs.
			// Never add synthetic spaces: run-boundary whitespace belongs to
			// the author's text; BLOCK_END terminates the visual paragraph.
			run := draftInlineRun(raw)
			if run.Text != "" {
				if header.Type == "link" {
					run.Seek = postVideoSeek(header.URL, post, media, videoByID)
				}
				paragraph.WriteString(run.Text)
				styled = appendInlineRun(styled, run)
			}
			if header.Modificator == "BLOCK_END" {
				flushParagraph()
			}
		case "header", "list":
			flushParagraph()
			if run := draftInlineRun(raw); run.Text != "" {
				out = append(out, sourceBlock{Type: header.Type, Text: run.Text, Runs: []inlineRun{run}})
			}
		case "ok_video", "audio_file", "image", "file":
			flushParagraph()
			if _, ok := boosty.ParseMediaBlock(raw); !ok {
				out = append(out, unsupportedSourceBlock(raw))
				continue
			}
			out = append(out, sourceBlock{Type: header.Type, Index: mediaIndex})
			mediaIndex++
		default:
			flushParagraph()
			out = append(out, unsupportedSourceBlock(raw))
		}
	}
	flushParagraph()
	return out
}

// Reject ambiguous or unsafe filenames instead of allowing two different
// source blocks to overwrite or reuse the same local asset. Compare all
// source media, even excluded types, so rendering and capture agree.
func archiveMediaConflicts(media []boosty.Media) map[string]bool {
	seen := make(map[string]bool)
	conflicts := make(map[string]bool)
	for i, m := range media {
		name := boosty.MediaName(m, i)
		if seen[name] || !safeArchivePart(name) {
			conflicts[name] = true
		}
		seen[name] = true
	}
	return conflicts
}

type archiveBlock struct {
	Type          string
	Text          string
	Runs          []inlineRun
	Digest        string
	Asset         *ArchiveAsset
	Missing       bool
	VideoIndex    int                   `json:",omitempty"`
	VideoVariants []archiveVideoVariant `json:",omitempty"`
	Chapters      []videoChapter        `json:",omitempty"`
}

type archiveVideoVariant struct {
	Filename string
	Label    string
	Selected bool
}

// Archive pages reference only files in the snapshot manifest, never signed CDN URLs.
// Missing or excluded media are explicitly shown as unavailable.
func archiveContentBlocks(post *boosty.Post, captured []ArchiveAsset) []archiveBlock {
	available := make(map[string]ArchiveAsset, len(captured))
	derived := make(map[string][]ArchiveAsset)
	for _, a := range captured {
		available[a.Filename] = a
		if a.Type == "transcoded_video" && a.SourceFile != "" && a.SourceSHA256 != "" && safeArchivePart(a.Filename) {
			derived[a.SourceFile] = append(derived[a.SourceFile], a)
		}
	}
	media := boosty.ExtractMedia(post)
	conflicts := archiveMediaConflicts(media)
	source := postBlocksWithMedia(post, media, nil)
	chapters := postVideoChapters(source, media)
	videoAvailable := make(map[int]bool)
	out := make([]archiveBlock, 0, len(source))
	for _, b := range source {
		block := archiveBlock{Type: b.Type, Text: b.Text, Runs: b.Runs, Digest: b.Digest}
		switch b.Type {
		case "ok_video", "audio_file", "image", "file":
			if b.Index >= len(media) {
				block.Missing = true
				out = append(out, block)
				continue
			}
			name := boosty.MediaName(media[b.Index], b.Index)
			if a, ok := available[name]; ok && a.Type == b.Type && !conflicts[name] {
				copied := a
				if b.Type == "ok_video" {
					block.VideoIndex = b.Index
					block.Chapters = chapters[b.Index]
					videoAvailable[b.Index] = true
					for _, alt := range derived[name] {
						if alt.SourceSHA256 == a.SHA256 && alt.Filename != name {
							copied = alt
							label := "Перекодированное"
							for _, codec := range []string{"h264", "hevc", "av1"} {
								if strings.HasSuffix(alt.Filename, "."+codec+".mp4") {
									label += " · " + strings.ToUpper(codec)
								}
							}
							block.VideoVariants = append(block.VideoVariants, archiveVideoVariant{Filename: alt.Filename, Label: label})
						}
					}
					if len(block.VideoVariants) > 0 {
						block.VideoVariants[len(block.VideoVariants)-1].Selected = true
						block.VideoVariants = append([]archiveVideoVariant{{Filename: name, Label: "Исходное"}}, block.VideoVariants...)
					}
				}
				block.Asset = &copied
			} else {
				block.Missing = true
				block.Text = media[b.Index].Title
			}
		}
		out = append(out, block)
	}
	for i := range out {
		for j := range out[i].Runs {
			run := &out[i].Runs[j]
			if run.Seek != nil && !videoAvailable[run.Seek.Index] {
				run.Seek = nil
			}
		}
	}
	return out
}
