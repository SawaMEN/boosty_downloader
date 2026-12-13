package boosty

import "encoding/json"

// These PlayerURLs are progressive files. Manifests use other type names.
var directVideoQualityOrder = [...]string{"ultra_hd", "quad_hd", "full_hd", "high", "medium", "low", "lowest", "tiny"}

func DirectVideoQualities(m Media) []string {
	var qualities []string
	seen := make(map[string]bool)
	for _, quality := range directVideoQualityOrder {
		if mediaURL := VideoURL(m, quality); mediaURL != "" && !seen[mediaURL] {
			seen[mediaURL] = true
			qualities = append(qualities, quality)
		}
	}
	return qualities
}

func VideoURL(m Media, quality string) string {
	for _, player := range m.PlayerURLs {
		if player.Type == quality && validateMediaURL(player.URL) == nil {
			return player.URL
		}
	}
	return ""
}

// Prefer an on-demand rendition. The playback proxy validates that
// the final media playlist is finite before handing it to the player.
func OnDemandHLSURL(m Media) string {
	for _, format := range []string{"hls", "ondemand_hls", "live_playback_hls", "live_ondemand_hls"} {
		if address := VideoURL(m, format); address != "" {
			return address
		}
	}
	return ""
}

func VideoDuration(m Media) int64 {
	var seconds float64
	if json.Unmarshal(m.Duration, &seconds) != nil || seconds <= 0 || seconds > 7*24*60*60 {
		return 0
	}
	return int64(seconds)
}

// Video previews are strings in newer responses and may be objects in older
// ones. Leave these URLs in the client and serve them through the media proxy.
func MediaPreviewURL(m Media) string {
	if m.Type == "image" && validateMediaURL(m.URL) == nil {
		return m.URL
	}
	if m.Type != "ok_video" {
		return ""
	}
	for _, raw := range []json.RawMessage{m.Preview, m.DefaultPreview} {
		var address string
		if json.Unmarshal(raw, &address) != nil {
			var preview struct {
				Default string `json:"defaultPreview"`
			}
			_ = json.Unmarshal(raw, &preview)
			address = preview.Default
		}
		if validateMediaURL(address) == nil {
			return address
		}
	}
	return ""
}
