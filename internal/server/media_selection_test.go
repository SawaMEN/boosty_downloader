package server

import (
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func TestMediaSelectionSurvivesReorderAndNewFiles(t *testing.T) {
	first := boosty.Media{ID: "one", Type: "image", URL: "https://cdn.example/old"}
	second := boosty.Media{ID: "two", Type: "ok_video"}
	keys := mediaSelectionKeys([]boosty.Media{first, second})
	job := Job{IncludeVideos: true, ExcludedMedia: []string{keys[0]}}
	first.URL = "https://cdn.example/renewed"
	media := []boosty.Media{second, {ID: "three", Type: "image"}, first}
	reordered := mediaSelectionKeys(media)
	if !archiveIncludesMedia(job, media[0], reordered[0]) || !archiveIncludesMedia(job, media[1], reordered[1]) || archiveIncludesMedia(job, media[2], reordered[2]) {
		t.Fatal("individual file choice did not survive reordering")
	}
	if !validExcludedMedia(job.ExcludedMedia) || validExcludedMedia([]string{"../file"}) {
		t.Fatal("invalid selection validation")
	}
	copy := cloneStorageJob(job)
	copy.ExcludedMedia[0] = keys[1]
	if sqliteMetadataEqualJob(&job, &copy) || job.ExcludedMedia[0] != keys[0] {
		t.Fatal("metadata clone or comparator ignored media selection")
	}
}

func TestAmbiguousMediaSelection(t *testing.T) {
	media := []boosty.Media{{ID: "one", Type: "image"}, {ID: "one", Type: "image"}, {Type: "image"}}
	for _, key := range mediaSelectionKeys(media) {
		if key != "" {
			t.Fatal("ambiguous media offered for individual selection")
		}
	}
}
