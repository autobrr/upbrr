// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"slices"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestASCUploadFields(t *testing.T) {
	t.Parallel()

	fields := func(meta api.UploadSubject) map[string][]string {
		return apiUploadFields(meta, config.TrackerConfig{Anon: true}, "Synthetic description", "Synthetic release", "General report")
	}
	for _, tc := range []struct {
		category api.CanonicalCategory
		anime    bool
		want     string
	}{
		{api.CanonicalCategoryTV, false, "tv/123456"},
		{api.CanonicalCategoryMovie, false, "movie/123456"},
		{api.CanonicalCategoryTV, true, "tv/123456"},
	} {
		got := fields(api.UploadSubject{Anime: tc.anime, Identity: api.ExternalIdentity{Category: tc.category, TMDBID: 123456}})
		if !slices.Equal(got["tmdb_code"], []string{tc.want}) || len(got["imdb_id"]) != 0 {
			t.Errorf("%s anime=%t TMDB fallback = %v, want [%s]", tc.category, tc.anime, got["tmdb_code"], tc.want)
		}
	}
	film := fields(api.UploadSubject{Identity: api.ExternalIdentity{
		Category: api.CanonicalCategoryMovie,
		IMDBID:   1234567,
		TMDBID:   123456,
	}})
	for key, want := range map[string]string{
		"category_id": categoryMovie,
		"imdb_id":     "tt1234567",
		"name":        "Synthetic release",
		"description": "Synthetic description",
		"mediainfo":   "General report",
		"anonymous":   "1",
	} {
		if !slices.Equal(film[key], []string{want}) {
			t.Errorf("%s = %v, want [%s]", key, film[key], want)
		}
	}
	if len(film["tmdb_code"]) != 0 || len(film["personal_release"]) != 0 || len(film["internal"]) != 0 {
		t.Errorf("IMDb must take precedence over TMDB, and an ordinary release carries no marks: %v", film)
	}
	marked := fields(api.UploadSubject{
		Identity:        api.ExternalIdentity{Category: api.CanonicalCategoryTV},
		PersonalRelease: true,
		Internal:        true,
	})
	if !slices.Equal(marked["category_id"], []string{categorySeries}) ||
		!slices.Equal(marked["personal_release"], []string{"1"}) || !slices.Equal(marked["internal"], []string{"1"}) {
		t.Errorf("personal and internal releases must be marked, got %v", marked)
	}
}
