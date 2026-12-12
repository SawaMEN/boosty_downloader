package server

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

const maxExcludedMedia = 5000

// Stable opaque keys never contain the signed media URL. Ambiguous identities
// cannot be individually excluded, since reordering would change their meaning.
func mediaSelectionKeys(media []boosty.Media) []string {
	keys := make([]string, len(media))
	counts := make(map[string]int, len(media))
	for i, m := range media {
		if m.ID == "" {
			continue
		}
		key := sha256.Sum256([]byte(m.Type + "\x00" + m.ID))
		keys[i] = hex.EncodeToString(key[:])
		counts[keys[i]]++
	}
	for i, key := range keys {
		if counts[key] != 1 {
			keys[i] = ""
		}
	}
	return keys
}

func validExcludedMedia(keys []string) bool {
	if len(keys) > maxExcludedMedia {
		return false
	}
	for _, key := range keys {
		if len(key) != 64 {
			return false
		}
		decoded, err := hex.DecodeString(key)
		if err != nil || hex.EncodeToString(decoded) != key {
			return false
		}
	}
	return true
}

func archiveIncludesMedia(j Job, m boosty.Media, key string) bool {
	if m.Type == "file" && !j.IncludeFiles || m.Type == "ok_video" && !j.IncludeVideos || m.Type == "audio_file" && !j.IncludeAudio {
		return false
	}
	return key == "" || !slices.Contains(j.ExcludedMedia, key)
}
