package server

import (
	"context"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

type downloadQualityKey struct{}

var downloadQualityOrder = []string{"ultra_hd", "full_hd", "high", "medium", "low", "tiny"}

func validDownloadQuality(q string) bool {
	if q == "best" {
		return true
	}
	for _, item := range downloadQualityOrder {
		if q == item {
			return true
		}
	}
	return false
}

func withDownloadQuality(ctx context.Context, q *string) context.Context {
	if q == nil || !validDownloadQuality(*q) {
		return ctx
	}
	return context.WithValue(ctx, downloadQualityKey{}, *q)
}

func downloadQuality(ctx context.Context) string {
	q, _ := ctx.Value(downloadQualityKey{}).(string)
	return q
}

func exactVideoURL(m boosty.Media, q string) string {
	for _, u := range m.PlayerURLs {
		if u.Type == q && u.URL != "" {
			return u.URL
		}
	}
	return ""
}

// Prefer the requested quality or the next available lower named quality.
// Do not silently download a larger rendition when a lower one was requested.
func chooseDownloadVideo(m boosty.Media, preferred string) (string, string) {
	if preferred == "" || preferred == "best" {
		raw := boosty.BestVideo(m)
		for _, u := range m.PlayerURLs {
			if u.URL == raw && raw != "" {
				return u.Type, raw
			}
		}
		return "", raw
	}
	eligible := false
	for _, q := range downloadQualityOrder {
		if q == preferred {
			eligible = true
		}
		if eligible {
			if raw := exactVideoURL(m, q); raw != "" {
				return q, raw
			}
		}
	}
	return "", ""
}
