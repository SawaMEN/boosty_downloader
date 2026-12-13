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

var archivePlaybackCSP = func() string {
	digest := sha256.Sum256(archivePlaybackScript)
	return "'sha256-" + base64.StdEncoding.EncodeToString(digest[:]) + "'"
}()

// The preceding release bundled native controls inline in archived HTML.
const legacyArchivePlaybackCSP = "'sha256-vnLhnai7VZvtNAQbwBwpP0Sy7VCEoX3f50vB8lnnxA4='"

var archiveTemplateFunctions = template.FuncMap{
	"videoTime":       videoTimeLabel,
	"orbitaIntegrity": func() string { return orbitaPlayerIntegrity },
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

// Mask the old formatting switch in archived pages without rewriting the
// snapshot. A same-size prefix preserves content ranges and streams the
// remainder directly from the opened file.
var legacyArchiveFormatControl = []byte(`<input id="plainText" class="archive-format-toggle" type="checkbox"><label for="plainText" class="archive-format-label">Обычный текст (без оформления)</label>`)

func archiveIndexView(file *os.File, size int64) io.ReadSeeker {
	prefix := make([]byte, min(size, 8192))
	if _, err := file.ReadAt(prefix, 0); err != nil {
		return file
	}
	start := bytes.Index(prefix, legacyArchiveFormatControl)
	if start < 0 {
		return file
	}
	for i := start; i < start+len(legacyArchiveFormatControl); i++ {
		prefix[i] = ' '
	}
	return io.NewSectionReader(archiveIndexReader{prefix: prefix, file: file}, 0, size)
}

type archiveIndexReader struct {
	prefix []byte
	file   *os.File
}

func (view archiveIndexReader) ReadAt(buf []byte, offset int64) (int, error) {
	if offset >= int64(len(view.prefix)) {
		return view.file.ReadAt(buf, offset)
	}
	n := copy(buf, view.prefix[offset:])
	if n == len(buf) {
		return n, nil
	}
	read, err := view.file.ReadAt(buf[n:], offset+int64(n))
	return n + read, err
}
