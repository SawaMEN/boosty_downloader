package server

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"strings"
	"testing"
	"time"
)

func TestPlaybackManifestUsesSessionBoundResources(t *testing.T) {
	block, err := aes.NewCipher(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	tickets := playbackTickets{gcm, []byte("owner-session")}
	expiry := time.Now().Add(playbackLifetime)
	base := "https://cdn.example/video/index.m3u8?secret=hidden"
	master := []byte(`#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio",NAME="Track", URI="audio/list.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=400000,RESOLUTION=640x360,AUDIO="audio"
video/list.m3u8
`)
	output, err := rewritePlaybackManifest(master, base, 0, expiry, tickets)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output, "https://") || strings.Contains(output, "hidden") {
		t.Fatalf("CDN credentials escaped: %s", output)
	}
	lines := strings.Split(output, "\n")
	audio, err := hlsQuotedURI(lines[1])
	if err != nil {
		t.Fatal(err)
	}
	assertTicket := func(path, want string, wantDepth byte) {
		t.Helper()
		token, found := strings.CutPrefix(path, playbackResourcePath)
		if !found {
			t.Fatalf("not an application resource: %q", path)
		}
		address, depth, _, ok := tickets.open(token, time.Now())
		if !ok || address != want || depth != wantDepth {
			t.Fatalf("resource %q (%d) differs from %q (%d)", address, depth, want, wantDepth)
		}
		other := playbackTickets{gcm, []byte("another-session")}
		if _, _, _, ok := other.open(token, time.Now()); ok {
			t.Fatal("ticket accepted from a different session")
		}
		if _, _, _, ok := tickets.open(token, expiry); ok {
			t.Fatal("expired ticket accepted")
		}
	}
	assertTicket(audio, "https://cdn.example/video/audio/list.m3u8?secret=hidden", 1)
	assertTicket(lines[3], "https://cdn.example/video/video/list.m3u8?secret=hidden", 1)

	media := []byte(`#EXTM3U
#EXT-X-MAP:URI="https://other.example/init.mp4",BYTERANGE="128@0"
#EXTINF:4,Original title
#EXT-X-BYTERANGE:1024@0
data.mp4
#EXTINF:4,
#EXT-X-BYTERANGE:1024
data.mp4
#EXT-X-ENDLIST
`)
	output, err = rewritePlaybackManifest(media, base, 1, expiry, tickets)
	if err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(output, "\n")
	init, err := hlsQuotedURI(lines[1])
	if err != nil {
		t.Fatal(err)
	}
	assertTicket(init, "https://other.example/init.mp4", playbackAsset)
	assertTicket(lines[4], "https://cdn.example/video/data.mp4?secret=hidden", playbackAsset)
	if lines[4] != lines[7] || !strings.Contains(output, "#EXT-X-BYTERANGE:1024@0") {
		t.Fatalf("byte range URI identity was not preserved: %s", output)
	}
	for name, payload := range map[string]string{
		"encrypted": "#EXT-X-KEY:METHOD=AES-128,URI=\"key\"\n#EXTINF:4,\ndata.mp4\n#EXT-X-ENDLIST\n",
		"live":      "#EXTINF:4,\ndata.mp4\n",
		"non-HTTPS": "#EXTINF:4,\nhttp://other.example/data.mp4\n#EXT-X-ENDLIST\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := rewritePlaybackManifest([]byte("#EXTM3U\n"+payload), base, 1, expiry, tickets); err == nil {
				t.Fatal("unsupported playlist was sent to playback")
			}
		})
	}
}
