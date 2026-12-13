package boosty

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDirectVideoMetadata(t *testing.T) {
	raw := json.RawMessage(`{"type":"ok_video","duration":7240,"preview":{"defaultPreview":"https://cdn.example/cover"},"playerUrls":[
		{"type":"hls","url":"https://cdn.example/playlist"},
		{"type":"ultra_hd","url":""},
		{"type":"low","url":"https://cdn.example/low"},
		{"type":"quad_hd","url":"https://cdn.example/quad"},
		{"type":"full_hd","url":"http://cdn.example/not-https"},
		{"type":"medium","url":"https://cdn.example/low"},
		{"type":"tiny","url":"https://cdn.example/tiny"}]}`)
	video, ok := ParseMediaBlock(raw)
	if !ok || MediaPreviewURL(video) != "https://cdn.example/cover" || VideoDuration(video) != 7240 {
		t.Fatalf("video metadata: %#v", video)
	}
	if got, want := DirectVideoQualities(video), []string{"quad_hd", "medium", "tiny"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("qualities = %v, want %v", got, want)
	}
	malformed, ok := ParseMediaBlock(json.RawMessage(`{"type":"ok_video","duration":[],"preview":"invalid"}`))
	if !ok || VideoDuration(malformed) != 0 || MediaPreviewURL(malformed) != "" {
		t.Fatalf("optional metadata changed recognition of older media: %#v", malformed)
	}
}
