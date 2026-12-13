package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"io"
	"os"
	"unicode"
	"unicode/utf8"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

var archivePlaybackScript = func() []byte {
	source, err := ui.ReadFile("ui/player.js")
	if err != nil {
		panic(err)
	}
	return source
}()

var archivePlaybackIntegrity = archiveScriptIntegrity(archivePlaybackScript)
var archivePlaybackCSP = "'" + archivePlaybackIntegrity + "'"

// Previous inline scripts from the native and first Orbita archive players.
const legacyArchivePlaybackIntegrity = "sha256-vnLhnai7VZvtNAQbwBwpP0Sy7VCEoX3f50vB8lnnxA4="
const firstOrbitaArchivePlaybackIntegrity = "sha256-W5Uh4WuXXpgO0n4X2GUNfPBCf0Gm7xHnCxvEVQjL8IQ="
const toolbarOrbitaArchivePlaybackIntegrity = "sha256-Od0fuuQBvc8TecqKvTfLq9jOLSbDPKsosHdhDPT4h3U="

func archiveScriptIntegrity(source []byte) string {
	digest := sha256.Sum256(source)
	return "sha256-" + base64.StdEncoding.EncodeToString(digest[:])
}

var archiveTemplateFunctions = template.FuncMap{
	"videoTime": videoTimeLabel,
	"publishedDate": func(stamp int64) string {
		if date := boosty.PublicationDate(stamp); !date.IsZero() {
			return date.Format("02.01.2006 15:04")
		}
		return ""
	},
	"authorInitial": func(author string) string {
		initial, _ := utf8.DecodeRuneInString(author)
		return string(unicode.ToUpper(initial))
	},
	"hasVideo": func(blocks []archiveBlock) bool {
		for _, block := range blocks {
			if block.Type == "ok_video" && block.Asset != nil {
				return true
			}
		}
		return false
	},
	"videoScript": func() template.JS {
		// Only the embedded script is executable. Publication text and archive
		// filenames are still escaped by html/template.
		return template.JS(archivePlaybackScript)
	},
	"videoStyles": func() template.CSS {
		return template.CSS(archivePlaybackStyles)
	},
}

var archivePlaybackStyles = func() []byte {
	source, err := ui.ReadFile("ui/player.css")
	if err != nil {
		panic(err)
	}
	return source
}()

var legacyArchiveFormatControl = []byte(`<input id="plainText" class="archive-format-toggle" type="checkbox"><label for="plainText" class="archive-format-label">Обычный текст (без оформления)</label>`)

func archiveIndexBaseView(file *os.File, size int64) (archiveIndexReader, []byte) {
	view := archiveIndexReader{file: file}
	head := make([]byte, min(size, 8192))
	if _, err := file.ReadAt(head, 0); err == nil {
		if start := bytes.Index(head, legacyArchiveFormatControl); start >= 0 {
			view.edits = append(view.edits, archiveIndexEdit{
				offset: int64(start),
				data:   bytes.Repeat([]byte(" "), len(legacyArchiveFormatControl)),
			})
		}
	}
	return view, head
}

// Length-preserving edits keep HTTP ranges valid without changing the saved copy.
func archiveIndexView(file *os.File, size int64) io.ReadSeeker {
	view, _ := archiveIndexBaseView(file, size)
	if start, end, integrity := archivePlaybackSpan(file, size); integrity != "" {
		start -= int64(len("<script>"))
		end += int64(len("</script>"))
		loader := `<script src="/ui/player.js?v=` + uiVersion + `" integrity="` + archivePlaybackIntegrity +
			`" data-orbita-integrity="` + orbitaPlayerIntegrity + `"></script>`
		if int64(len(loader)) <= end-start {
			edit := bytes.Repeat([]byte(" "), int(end-start))
			copy(edit, loader)
			view.edits = append(view.edits, archiveIndexEdit{offset: start, data: edit})
		}
	}
	if len(view.edits) == 0 {
		return file
	}
	return io.NewSectionReader(view, 0, size)
}

// ZIPs carry the inline controls so they still work after extraction.
func portableArchiveIndex(file *os.File, size int64) io.Reader {
	view, head := archiveIndexBaseView(file, size)
	start, end, integrity := archivePlaybackSpan(file, size)
	headEnd := int64(bytes.Index(head, []byte("</head>")))
	if integrity == "" || integrity == archivePlaybackIntegrity || headEnd < 0 || headEnd >= start {
		return io.NewSectionReader(view, 0, size)
	}
	return io.MultiReader(
		io.NewSectionReader(view, 0, headEnd),
		bytes.NewReader([]byte(`<style data-native-video-style>`)),
		bytes.NewReader(archivePlaybackStyles),
		bytes.NewReader([]byte("</style>")),
		io.NewSectionReader(view, headEnd, start-headEnd),
		bytes.NewReader(archivePlaybackScript),
		io.NewSectionReader(view, end, size-end),
	)
}

func archivePlaybackSpan(file *os.File, size int64) (int64, int64, string) {
	const open = "</main><script>"
	const close = "</script></body></html>"
	tail := make([]byte, min(size, 16384))
	offset := size - int64(len(tail))
	if _, err := file.ReadAt(tail, offset); err != nil {
		return 0, 0, ""
	}
	tail = bytes.TrimRight(tail, " \t\r\n")
	if !bytes.HasSuffix(tail, []byte(close)) {
		return 0, 0, ""
	}
	start := bytes.LastIndex(tail, []byte(open))
	if start < 0 {
		return 0, 0, ""
	}
	start += len(open)
	end := len(tail) - len(close)
	integrity := archiveScriptIntegrity(tail[start:end])
	switch integrity {
	case archivePlaybackIntegrity, toolbarOrbitaArchivePlaybackIntegrity, firstOrbitaArchivePlaybackIntegrity, legacyArchivePlaybackIntegrity:
		return offset + int64(start), offset + int64(end), integrity
	default:
		return 0, 0, ""
	}
}

type archiveIndexEdit struct {
	offset int64
	data   []byte
}

type archiveIndexReader struct {
	edits []archiveIndexEdit
	file  *os.File
}

func (view archiveIndexReader) ReadAt(buf []byte, offset int64) (int, error) {
	n, err := view.file.ReadAt(buf, offset)
	for _, edit := range view.edits {
		start := max(offset, edit.offset)
		end := min(offset+int64(n), edit.offset+int64(len(edit.data)))
		if start < end {
			copy(buf[start-offset:end-offset], edit.data[start-edit.offset:end-edit.offset])
		}
	}
	return n, err
}
