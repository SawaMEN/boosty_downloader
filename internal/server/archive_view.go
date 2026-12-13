package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"io"
	"os"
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

func archiveScriptIntegrity(source []byte) string {
	digest := sha256.Sum256(source)
	return "sha256-" + base64.StdEncoding.EncodeToString(digest[:])
}

var archiveTemplateFunctions = template.FuncMap{
	"videoTime": videoTimeLabel,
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
}

var legacyArchiveFormatControl = []byte(`<input id="plainText" class="archive-format-toggle" type="checkbox"><label for="plainText" class="archive-format-label">Обычный текст (без оформления)</label>`)

// Keep exports standalone while served copies use the current embedded assets.
// Length-preserving edits keep range requests valid and leave the snapshot intact.
func archiveIndexView(file *os.File, size int64) io.ReadSeeker {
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
	if edit, ok := archivePlaybackEdit(file, size); ok {
		view.edits = append(view.edits, edit)
	}
	if len(view.edits) == 0 {
		return file
	}
	return io.NewSectionReader(view, 0, size)
}

func archivePlaybackEdit(file *os.File, size int64) (archiveIndexEdit, bool) {
	const open = "</main><script>"
	const close = "</script></body></html>"
	tail := make([]byte, min(size, 16384))
	offset := size - int64(len(tail))
	if _, err := file.ReadAt(tail, offset); err != nil {
		return archiveIndexEdit{}, false
	}
	tail = bytes.TrimRight(tail, " \t\r\n")
	if !bytes.HasSuffix(tail, []byte(close)) {
		return archiveIndexEdit{}, false
	}
	start := bytes.LastIndex(tail, []byte(open))
	if start < 0 {
		return archiveIndexEdit{}, false
	}
	end := len(tail) - len(close)
	switch archiveScriptIntegrity(tail[start+len(open) : end]) {
	case archivePlaybackIntegrity, firstOrbitaArchivePlaybackIntegrity, legacyArchivePlaybackIntegrity:
	default:
		return archiveIndexEdit{}, false
	}
	start += len("</main>")
	end += len("</script>")
	loader := `<script src="/ui/player.js?v=` + uiVersion + `" integrity="` + archivePlaybackIntegrity +
		`" data-orbita-integrity="` + orbitaPlayerIntegrity + `"></script>`
	if len(loader) > end-start {
		return archiveIndexEdit{}, false
	}
	edit := bytes.Repeat([]byte(" "), end-start)
	copy(edit, loader)
	return archiveIndexEdit{offset: offset + int64(start), data: edit}, true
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
