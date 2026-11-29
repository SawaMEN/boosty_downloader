package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const maxRemuxProbeBytes = 256 << 10
const remuxDurationTolerance = 0.5

// FFprobe can emit metadata proportional to an untrusted input. Bound
// stdout; retain only the fact of a diagnostic on stderr, not its contents.
type remuxProbeBuffer struct {
	// Do not embed bytes.Buffer: its promoted ReadFrom bypasses Write
	// when os/exec copies subprocess stdout with io.Copy.
	buf bytes.Buffer
}

func (b *remuxProbeBuffer) Write(p []byte) (int, error) {
	if len(p) > maxRemuxProbeBytes-b.buf.Len() {
		return 0, errors.New("FFprobe: превышен размер диагностики")
	}
	return b.buf.Write(p)
}

type remuxProbeDiagnostics struct {
	reported bool
}

func (d *remuxProbeDiagnostics) Write(p []byte) (int, error) {
	if len(p) > 0 {
		d.reported = true
	}
	return len(p), nil
}

func hlsTrackDuration(parts []hlsPart) float64 {
	var total float64
	for _, part := range parts {
		total += part.duration
	}
	return total
}

func verifyRemuxedMedia(ctx context.Context, path string, videoDuration, audioDuration float64, requireAudio bool) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		return 0, "", errors.New("для проверки готового HLS/DASH видео необходим FFprobe")
	}
	if err := probeRemuxedMedia(ctx, probe, path, videoDuration, audioDuration, requireAudio); err != nil {
		return 0, "", err
	}
	return fileDigestContext(ctx, path)
}

func probeRemuxedMedia(ctx context.Context, probe, path string, videoDuration, audioDuration float64, requireAudio bool) error {
	if videoDuration <= 0 || math.IsNaN(videoDuration) || math.IsInf(videoDuration, 0) ||
		audioDuration < 0 || math.IsNaN(audioDuration) || math.IsInf(audioDuration, 0) ||
		(requireAudio && audioDuration <= 0) {
		return errors.New("неверная ожидаемая длительность видео")
	}
	if audioDuration == 0 {
		audioDuration = videoDuration
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	fields := "stream=codec_type,codec_name,width,height,channels,duration,start_time,nb_read_packets:format=format_name,duration"
	cmd := exec.CommandContext(probeCtx, probe, "-v", "error", "-protocol_whitelist", "file,pipe,data", "-count_packets", "-show_entries", fields, "-of", "json", path)
	var raw remuxProbeBuffer
	var diagnostics remuxProbeDiagnostics
	cmd.Stdout, cmd.Stderr = &raw, &diagnostics
	err := cmd.Run()
	if probeCtx.Err() != nil {
		return probeCtx.Err()
	}
	if err != nil || diagnostics.reported {
		return errors.New("FFprobe: ошибка чтения пакетов готового видео")
	}
	var result struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			Channels  int    `json:"channels"`
			Duration  string `json:"duration"`
			StartTime string `json:"start_time"`
			Packets   string `json:"nb_read_packets"`
		} `json:"streams"`
		Format struct {
			Name     string `json:"format_name"`
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(raw.buf.Bytes(), &result); err != nil {
		return errors.New("FFprobe: неверный результат проверки")
	}
	if !strings.Contains(","+result.Format.Name+",", ",mp4,") || len(result.Streams) == 0 || len(result.Streams) > 16 {
		return errors.New("FFprobe: неподдерживаемый контейнер или состав дорожек")
	}
	videoCount, audioCount := 0, 0
	for _, stream := range result.Streams {
		expected := videoDuration
		switch stream.CodecType {
		case "video":
			videoCount++
			if stream.Width < 2 || stream.Height < 2 {
				return errors.New("FFprobe: неверный размер видеокадра")
			}
		case "audio":
			audioCount++
			expected = audioDuration
			if stream.Channels <= 0 {
				return errors.New("FFprobe: нет аудиоканалов")
			}
		default:
			return errors.New("FFprobe: неожиданная дорожка")
		}
		packets, packetErr := strconv.ParseUint(stream.Packets, 10, 64)
		length, lengthErr := strconv.ParseFloat(stream.Duration, 64)
		start, startErr := strconv.ParseFloat(stream.StartTime, 64)
		if stream.CodecName == "" || stream.CodecName == "unknown" || packetErr != nil || packets == 0 ||
			lengthErr != nil || startErr != nil || !validRemuxTiming(start, length, expected) {
			return errors.New("FFprobe: отсутствуют пакеты или нарушена длительность дорожки")
		}
	}
	if videoCount != 1 || (requireAudio && audioCount != 1) {
		return errors.New("FFprobe: отсутствует заявленная видео- или аудиодорожка")
	}
	expected := videoDuration
	if audioCount > 0 {
		expected = max(expected, audioDuration)
	}
	actual, err := strconv.ParseFloat(result.Format.Duration, 64)
	if err != nil || !validRemuxTiming(0, actual, expected) {
		return errors.New("FFprobe: длительность контейнера не соответствует плейлисту")
	}
	return nil
}

func validRemuxTiming(start, length, expected float64) bool {
	return !math.IsNaN(start) && !math.IsInf(start, 0) &&
		!math.IsNaN(length) && !math.IsInf(length, 0) && length > 0 &&
		math.Abs(start) <= remuxDurationTolerance &&
		math.Abs(length-expected) <= remuxDurationTolerance &&
		math.Abs(start+length-expected) <= remuxDurationTolerance
}
