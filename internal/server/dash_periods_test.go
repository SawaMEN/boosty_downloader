package server

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDASHMultiPeriodPlan(t *testing.T) {
	const base = "https://cdn.example/main.mpd?token=private"
	period := func(start, duration, folder string) string {
		return fmt.Sprintf(`<Period %s %s><BaseURL>%s/</BaseURL><AdaptationSet mimeType="video/mp4"><Representation id="v" bandwidth="100"><SegmentTemplate initialization="init.mp4" media="s-$Number$.m4s" duration="1"/></Representation></AdaptationSet></Period>`, start, duration, folder)
	}
	first := period("", "", "one")
	second := period(`start="PT2S"`, "", "two")
	wrap := func(p string) string {
		return `<MPD type="static" mediaPresentationDuration="PT5S">` + p + "</MPD>"
	}
	raw := wrap(first + second)
	plans, err := resolveDASHPresentation(context.Background(), dashFixture(map[string][]byte{base: []byte(raw)}), base)
	if err != nil || len(plans) != 2 || len(plans[0].video.segments) != 2 || len(plans[1].video.segments) != 3 {
		t.Fatalf("invalid period plan: %+v %v", plans, err)
	}
	if plans[1].video.init != "https://cdn.example/two/init.mp4?token=private" || plans[0].duration != 2 || plans[1].duration != 3 {
		t.Fatalf("incorrect period boundary or base URL: %+v", plans)
	}
	for _, bad := range []string{
		wrap(period("", `duration="PT1S"`, "one") + second),
		wrap(period("", `duration="PT3S"`, "one") + second),
		wrap(first + period("", "", "two")),
		wrap(first + period(`start="PT2S"`, `duration="PT4S"`, "two")),
		strings.Replace(raw, "<BaseURL>two/", "<ContentProtection/><BaseURL>two/", 1),
		strings.Replace(raw, `type="static"`, `type="dynamic"`, 1),
	} {
		if _, err := resolveDASHPresentation(context.Background(), dashFixture(map[string][]byte{base: []byte(bad)}), base); err == nil {
			t.Fatalf("unsafe multi-period presentation accepted: %s", bad)
		}
	}
}

func TestDASHMultiPeriodRemuxOffline(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	dir := t.TempDir()
	init, parts := fragmented(t, ffmpeg, dir, "video")
	const base = "https://cdn.example/main.mpd"
	assets := map[string][]byte{}
	var manifest strings.Builder
	manifest.WriteString(`<MPD type="static" mediaPresentationDuration="PT4S">`)
	for i := 0; i < 2; i++ {
		prefix := fmt.Sprintf("p%d", i)
		fmt.Fprintf(&manifest, `<Period start="PT%dS" duration="PT2S"><BaseURL>%s/</BaseURL><AdaptationSet mimeType="video/mp4"><Representation id="v" bandwidth="100"><SegmentList><Initialization sourceURL="init.mp4"/>`, i*2, prefix)
		assets["https://cdn.example/"+prefix+"/init.mp4"] = init
		for j, part := range parts {
			name := fmt.Sprintf("s%d.m4s", j)
			fmt.Fprintf(&manifest, `<SegmentURL media="%s"/>`, name)
			assets["https://cdn.example/"+prefix+"/"+name] = part
		}
		manifest.WriteString("</SegmentList></Representation></AdaptationSet></Period>")
	}
	manifest.WriteString("</MPD>")
	assets[base] = []byte(manifest.String())
	dest := filepath.Join(dir, "joined.mp4")
	fetch := dashFixture(assets)
	checkedCleanup := false
	checkedFetch := func(ctx context.Context, raw, byteRange, ifRange string) (*http.Response, error) {
		if raw == "https://cdn.example/p1/init.mp4" {
			stages, err := filepath.Glob(filepath.Join(dir, ".boosty-dash-periods-*"))
			if err != nil || len(stages) != 1 {
				t.Fatalf("expected a private DASH stage: %v %v", stages, err)
			}
			if _, err := os.Lstat(filepath.Join(stages[0], "period-000-video.mp4")); !os.IsNotExist(err) {
				t.Fatal("verified previous period retained its assembled input")
			}
			if _, err := os.Stat(filepath.Join(stages[0], "period-000.mp4")); err != nil {
				t.Fatal("verified previous period was removed", err)
			}
			checkedCleanup = true
		}
		return fetch(ctx, raw, byteRange, ifRange)
	}
	if size, digest, err := archiveDASH(context.Background(), checkedFetch, base, dest); err != nil || size <= 0 || len(digest) != 64 {
		t.Fatalf("multi-period archive failed: size=%d err=%v", size, err)
	}
	if !checkedCleanup {
		t.Fatal("second period did not check early input cleanup")
	}
	old, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	delete(assets, "https://cdn.example/p1/init.mp4")
	if _, _, err := archiveDASH(context.Background(), dashFixture(assets), base, dest); err == nil {
		t.Fatal("missing second period accepted")
	}
	current, err := os.ReadFile(dest)
	if err != nil || string(current) != string(old) {
		t.Fatal("failed second period replaced previous archive")
	}
}

func TestDASHTimelineRejectsGapsAndIncompleteCoverage(t *testing.T) {
	const base = "https://cdn.example/main.mpd"
	for _, tc := range []struct {
		name, timeline string
	}{
		{"gap", `<S t="0" d="1"/><S t="2" d="1" r="1"/>`},
		{"short", `<S t="0" d="1" r="1"/>`},
		{"extra segment", `<S t="0" d="1" r="4"/>`},
		{"overlap", `<S t="0" d="2"/><S t="1" d="1" r="2"/>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mpd := dashNegativeRepeatMPD("PT4S", "1", "1", tc.timeline)
			if _, _, err := resolveDASH(context.Background(), dashFixture(map[string][]byte{base: []byte(mpd)}), base); err == nil {
				t.Fatal("invalid timeline accepted")
			}
		})
	}
}

func TestDASHRejectsDuplicateSegmentURLsAndTrackMismatch(t *testing.T) {
	const base = "https://cdn.example/main.mpd"
	for _, body := range []string{
		`<AdaptationSet mimeType="video/mp4"><Representation id="v" bandwidth="100"><SegmentTemplate initialization="init.mp4" media="same.m4s" duration="1"/></Representation></AdaptationSet>`,
		`<AdaptationSet mimeType="video/mp4"><Representation id="v" bandwidth="100"><SegmentList><Initialization sourceURL="init.mp4"/><SegmentURL media="a.m4s"/><SegmentURL media="a.m4s"/></SegmentList></Representation></AdaptationSet>`,
		`<AdaptationSet contentType="video" mimeType="audio/mp4"><Representation id="v" bandwidth="100"><SegmentTemplate initialization="init.mp4" media="s-$Number$.m4s" duration="1"/></Representation></AdaptationSet>`,
	} {
		mpd := `<MPD type="static" mediaPresentationDuration="PT2S"><Period>` + body + "</Period></MPD>"
		if _, _, err := resolveDASH(context.Background(), dashFixture(map[string][]byte{base: []byte(mpd)}), base); err == nil {
			t.Fatal("ambiguous segment URLs or mismatched MIME accepted")
		}
	}
}

func TestDASHPeriodProbeChecksIndividualStreams(t *testing.T) {
	for _, tc := range []struct {
		name, audioLength, audioStart string
		valid                         bool
	}{
		{"complete", "2.02", "0", true},
		{"short audio", "0.4", "0", false},
		{"late audio", "2", "1", false},
		{"unknown duration", "N/A", "0", false},
		{"nonfinite", "NaN", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A deterministic local FFprobe fixture. The container always
			// reports 2s, even when one stream is truncated.
			raw := fmt.Sprintf(`{"streams":[{"codec_type":"video","codec_name":"h264","time_base":"1/1000","extradata_hash":"SHA256:fixture","duration":"2","start_time":"0"},{"codec_type":"audio","codec_name":"aac","time_base":"1/48000","extradata_hash":"SHA256:fixture","duration":"%s","start_time":"%s"}],"format":{"duration":"2"}}`, tc.audioLength, tc.audioStart)
			probe := filepath.Join(t.TempDir(), "ffprobe")
			if err := os.WriteFile(probe, []byte("#!/bin/sh\ncat <<'JSON'\n"+raw+"\nJSON\n"), 0700); err != nil {
				t.Fatal(err)
			}
			signature, err := probeDASHPeriod(context.Background(), probe, "fixture.mp4", 2)
			if (err == nil) != tc.valid || (tc.valid && len(signature) != 2) {
				t.Fatalf("incorrect stream validation: %+v %v", signature, err)
			}
		})
	}
}
