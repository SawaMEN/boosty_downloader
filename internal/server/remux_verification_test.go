package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemuxProbeRejectsIncompleteMedia(t *testing.T) {
	for _, mode := range []string{"complete", "missing audio", "empty video", "short video", "late audio", "invalid codec", "wrong container", "error diagnostic", "oversize response", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			video := `{"codec_type":"video","codec_name":"h264","width":640,"height":360,"duration":"2","start_time":"0","nb_read_packets":"20"}`
			audio := `{"codec_type":"audio","codec_name":"aac","channels":2,"duration":"2","start_time":"0","nb_read_packets":"90"}`
			format := "mov,mp4,m4a,3gp,3g2,mj2"
			switch mode {
			case "missing audio":
				audio = ""
			case "empty video":
				video = strings.Replace(video, `"20"`, `"0"`, 1)
			case "short video":
				video = strings.Replace(video, `"duration":"2"`, `"duration":"0.5"`, 1)
			case "late audio":
				audio = strings.Replace(audio, `"start_time":"0"`, `"start_time":"1"`, 1)
			case "invalid codec":
				video = strings.Replace(video, "h264", "unknown", 1)
			case "wrong container":
				format = "matroska,webm"
			}
			if audio != "" {
				video += "," + audio
			}
			raw := fmt.Sprintf(`{"streams":[%s],"format":{"format_name":"%s","duration":"2"}}`, video, format)
			if mode == "oversize response" {
				raw += strings.Repeat(" ", maxRemuxProbeBytes)
			}
			script := "#!/bin/sh\ncat <<'JSON'\n" + raw + "\nJSON\n"
			if mode == "error diagnostic" {
				script += "echo broken >&2\n"
			}
			probe := filepath.Join(t.TempDir(), "ffprobe")
			if err := os.WriteFile(probe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "canceled" {
				cancel()
			}
			err := probeRemuxedMedia(ctx, probe, "fixture.mp4", 2, 2, true)
			if (err == nil) != (mode == "complete") {
				t.Fatalf("unexpected verification result: %v", err)
			}
			if mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
		})
	}
}

func TestFileDigestContextRejectsLinksAndCancellation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.bin")
	if err := os.WriteFile(path, []byte("media"), 0600); err != nil {
		t.Fatal(err)
	}
	if size, hash, err := fileDigestContext(context.Background(), path); err != nil || size != 5 || hash != shaText("media") {
		t.Fatalf("incorrect digest: %d %s %v", size, hash, err)
	}
	link := filepath.Join(dir, "link.bin")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := fileDigestContext(context.Background(), link); err == nil {
		t.Fatal("digest followed symbolic link")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := fileDigestContext(ctx, path); !errors.Is(err, context.Canceled) {
		t.Fatal("digest ignored cancellation", err)
	}
}
