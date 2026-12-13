package server

import (
	"math"
	"slices"
	"time"
)

// A conservative proof of successful time.Time JSON encoding. Restrict
// the shortcut to UTC so offset formatting never needs to be reproduced.
func sqliteMetadataSafeTime(t time.Time) bool {
	return t.Location() == time.UTC && t.Year() >= 0 && t.Year() <= 9999
}

func sqliteMetadataSafeSubscription(s *CapturedSubscription) bool {
	return s == nil || sqliteMetadataSafeTime(s.ObservedAt)
}

func sqliteMetadataSafeJob(j Job) bool {
	if !sqliteMetadataSafeTime(j.CreatedAt) || !sqliteMetadataSafeTime(j.UpdatedAt) ||
		!sqliteMetadataSafeTime(j.ArchiveUpdatedAt) ||
		(j.DeletedAt != nil && !sqliteMetadataSafeTime(*j.DeletedAt)) ||
		!sqliteMetadataSafeSubscription(j.Subscription) {
		return false
	}
	tier := j.RequiredTier
	return tier == nil || (!math.IsNaN(tier.TierPrice) && !math.IsInf(tier.TierPrice, 0) &&
		!math.IsNaN(tier.SinglePurchase) && !math.IsInf(tier.SinglePurchase, 0))
}

func sqliteMetadataSafeImport(i AuthorImport) bool {
	return sqliteMetadataSafeTime(i.CreatedAt) && sqliteMetadataSafeTime(i.UpdatedAt) &&
		sqliteMetadataSafeTime(i.LastCheckedAt) && sqliteMetadataSafeSubscription(i.Subscription)
}

// A successful proof is sufficient, never necessary. All other cases
// fall back to the original JSON semantics (including omitempty and
// equivalent encodings). The schema and per-field mutation tests guard
// the typed comparator and the validation of fallible JSON fields.
func sqliteEqualPointer[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sqliteMetadataEqualJob(a, b *Job) bool {
	// Compare every field, including reference contents. Time equality
	// is deliberately stricter than JSON equality; fallback handles offsets
	// and monotonic clock differences. Preserve nil versus empty slices.
	return a.ID == b.ID && a.URL == b.URL && a.Author == b.Author &&
		a.PostID == b.PostID && a.Title == b.Title && a.State == b.State && a.Priority == b.Priority &&
		a.Error == b.Error && a.CreatedAt == b.CreatedAt && a.UpdatedAt == b.UpdatedAt &&
		a.ArchiveUpdatedAt == b.ArchiveUpdatedAt && a.PublishTime == b.PublishTime &&
		a.IncludeComments == b.IncludeComments && a.IncludeFiles == b.IncludeFiles &&
		a.IncludeVideos == b.IncludeVideos && a.IncludeAudio == b.IncludeAudio &&
		(a.ExcludedMedia == nil) == (b.ExcludedMedia == nil) && slices.Equal(a.ExcludedMedia, b.ExcludedMedia) &&
		(a.ReloadMedia == nil) == (b.ReloadMedia == nil) && slices.Equal(a.ReloadMedia, b.ReloadMedia) &&
		a.Category == b.Category && (a.Tags == nil) == (b.Tags == nil) && slices.Equal(a.Tags, b.Tags) &&
		a.AutoSync == b.AutoSync && a.DoneFiles == b.DoneFiles && a.TotalFiles == b.TotalFiles &&
		a.CommentsPartial == b.CommentsPartial && a.OwnerID == b.OwnerID &&
		a.SharedForAll == b.SharedForAll &&
		(a.SharedWith == nil) == (b.SharedWith == nil) && slices.Equal(a.SharedWith, b.SharedWith) &&
		sqliteEqualPointer(a.DeletedAt, b.DeletedAt) &&
		sqliteEqualPointer(a.Subscription, b.Subscription) &&
		sqliteEqualPointer(a.RequiredTier, b.RequiredTier) &&
		sqliteMetadataSafeJob(*a)
}

func sqliteMetadataEqualImport(a, b *AuthorImport) bool {
	if !sqliteEqualPointer(a.Subscription, b.Subscription) {
		return false
	}
	left, right := *a, *b
	left.Subscription, right.Subscription = nil, nil
	return left == right && sqliteMetadataSafeImport(*a)
}

// The hot streaming SQL guard already has typed records. Avoid boxing
// both large values into interface{} on the ordinary equal path.
func sqliteShadowEqualJob(a, b *Job) bool {
	return sqliteMetadataEqualJob(a, b) || sqliteShadowEqual(*a, *b)
}

func sqliteShadowEqualImport(a, b *AuthorImport) bool {
	return sqliteMetadataEqualImport(a, b) || sqliteShadowEqual(*a, *b)
}

func sqliteMetadataEqualValidated(a, b any) bool {
	switch left := a.(type) {
	case Job:
		right, ok := b.(Job)
		return ok && sqliteMetadataEqualJob(&left, &right)
	case AuthorImport:
		right, ok := b.(AuthorImport)
		return ok && sqliteMetadataEqualImport(&left, &right)
	default:
		return false
	}
}
