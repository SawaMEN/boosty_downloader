package server

import (
	"encoding/json"
	"strings"
)

// inlineRun holds only visible text and a small allowlist of formatting.
// Never pass Boosty HTML, URLs, CSS or Draft.js metadata to html/template.
type inlineRun struct {
	Text      string     `json:"text"`
	Bold      bool       `json:"bold,omitempty"`
	Italic    bool       `json:"italic,omitempty"`
	Underline bool       `json:"underline,omitempty"`
	Strike    bool       `json:"strike,omitempty"`
	Code      bool       `json:"code,omitempty"`
	Seek      *videoSeek `json:"seek,omitempty"`
}

// decodeDraftTuple supports both native arrays and the JSON-encoded strings
// observed in Boosty text and comment content. Only a recognized tuple shape
// is unwrapped, once; normal text (including JSON examples) stays literal.
// Metadata is never returned as visible content.
func decodeDraftTuple(content json.RawMessage) (string, json.RawMessage, bool) {
	payload := content
	// Some responses wrap a serialized tuple in another JSON string.
	for i := 0; i < 2; i++ {
		var encoded string
		if json.Unmarshal(payload, &encoded) != nil {
			break
		}
		trimmed := strings.TrimSpace(encoded)
		if !strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "\"") {
			return "", nil, false
		}
		payload = json.RawMessage(trimmed)
	}
	var tuple []json.RawMessage
	if json.Unmarshal(payload, &tuple) != nil || len(tuple) != 3 {
		return "", nil, false
	}
	var literal string
	if json.Unmarshal(tuple[0], &literal) != nil || len(tuple[0]) == 0 || tuple[0][0] != '"' {
		return "", nil, false
	}
	meta := strings.TrimSpace(string(tuple[2]))
	if meta != "null" && !strings.HasPrefix(meta, "[") && !strings.HasPrefix(meta, "{") {
		return "", nil, false
	}
	var style string
	if json.Unmarshal(tuple[1], &style) == nil && isDraftStyleName(style) {
		return literal, tuple[1], true
	}
	var styles []string
	if json.Unmarshal(tuple[1], &styles) != nil || styles == nil || len(styles) > 8 {
		return "", nil, false
	}
	for _, mark := range styles {
		if !isDraftStyleName(mark) {
			return "", nil, false
		}
	}
	return literal, tuple[1], true
}

// draftInlineRun deliberately reads only the FIRST two fields of the
// Draft.js [text, style, metadata] tuple. The third field may contain signed
// URLs, private embed metadata, or arbitrary attacker-controlled markup.
func draftInlineRun(raw json.RawMessage) inlineRun {
	result := inlineRun{Text: extractText(raw)}
	if result.Text == "" {
		return result
	}
	var block struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &block) != nil {
		return result
	}
	literal, styleRaw, ok := decodeDraftTuple(block.Content)
	if !ok || literal != result.Text {
		return result
	}
	apply := func(style string) {
		switch strings.ToLower(strings.TrimSpace(style)) {
		case "bold":
			result.Bold = true
		case "italic":
			result.Italic = true
		case "underline":
			result.Underline = true
		case "strikethrough":
			result.Strike = true
		case "code":
			result.Code = true
		}
	}
	var style string
	if json.Unmarshal(styleRaw, &style) == nil {
		apply(style)
		return result
	}
	var styles []string
	if json.Unmarshal(styleRaw, &styles) == nil {
		for _, item := range styles {
			apply(item)
		}
	}
	return result
}

func appendInlineRun(runs []inlineRun, next inlineRun) []inlineRun {
	if next.Text == "" {
		return runs
	}
	if n := len(runs); n > 0 && next.Seek == nil && runs[n-1].Seek == nil && runs[n-1].Bold == next.Bold && runs[n-1].Italic == next.Italic &&
		runs[n-1].Underline == next.Underline && runs[n-1].Strike == next.Strike && runs[n-1].Code == next.Code {
		runs[n-1].Text += next.Text
		return runs
	}
	return append(runs, next)
}
