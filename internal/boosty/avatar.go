package boosty

import (
	"encoding/json"
	"strings"
)

func (p Post) AvatarURL() string {
	return avatarURL(p.User.AvatarURL, p.User.HasAvatar)
}

func avatarURL(raw json.RawMessage, hasAvatar *bool) string {
	if hasAvatar != nil && !*hasAvatar || len(raw) > 4096 {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	value = strings.TrimSpace(value)
	if validateMediaURL(value) != nil {
		return ""
	}
	return value
}
