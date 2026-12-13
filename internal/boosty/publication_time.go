package boosty

import "time"

// PublicationDate accepts timestamps in seconds and milliseconds as returned
// by Boosty. An absent timestamp stays unknown.
func PublicationDate(stamp int64) time.Time {
	switch {
	case stamp <= 0 || stamp > 253402300799999:
		return time.Time{}
	case stamp >= 100_000_000_000:
		return time.UnixMilli(stamp).UTC()
	default:
		return time.Unix(stamp, 0).UTC()
	}
}
