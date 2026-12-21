// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"slices"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestASCMigratedUploadPayload(t *testing.T) {
	t.Parallel()
	meta := api.UploadSubject{
		Identity:          api.ExternalIdentity{Category: api.CanonicalCategoryTV, IMDBID: 1234567},
		Anime:             true,
		Type:              "WEBDL",
		Container:         "mkv",
		Audio:             "DD+ 5.1",
		AudioLanguages:    []string{"Portuguese", "English"},
		SubtitleLanguages: []string{"pt-BR"},
		VideoCodec:        "AVC",
		Release:           api.ReleaseInfo{Year: 2026, Resolution: "1080p"},
		ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{
			OriginalLanguage: "ja",
			Genres:           "Drama, Drama, Comedy",
		}},
	}
	payload := buildPayload(meta, config.TrackerConfig{Anon: true}, "Synthetic overview", "Synthetic release", "General report")
	wantAttributes := []string{"5", "59", "199", "92", "195", "161", "231", "227"}
	fields := payload.multipartFields([]string{"screenshots/synthetic-a.png", "screenshots/synthetic-b.png"})
	if !slices.Equal(fields["attribute_ids[]"], wantAttributes) {
		t.Fatalf("attribute IDs = %v, want %v", fields["attribute_ids[]"], wantAttributes)
	}
	for k, want := range map[string]string{
		"category_id": "3",
		"anonymous":   "1",
		"subtitle":    "embedded",
		"name":        "Synthetic release",
		"width":       "1920",
		"height":      "1080",
		"mediainfo":   "General report",
	} {
		if !slices.Equal(fields[k], []string{want}) {
			t.Errorf("%s = %v, want [%q]", k, fields[k], want)
		}
	}
	if len(fields["screenshot_paths[]"]) != 2 {
		t.Fatalf("missing repeated screenshot fields")
	}
}

func TestASCAPIUploadProviderFallback(t *testing.T) {
	t.Parallel()

	payload := uploadPayload{fields: map[string]string{}}
	for _, tc := range []struct {
		category api.CanonicalCategory
		anime    bool
		want     string
	}{
		{api.CanonicalCategoryTV, false, "tv/123456"},
		{api.CanonicalCategoryMovie, false, "movie/123456"},
		{api.CanonicalCategoryTV, true, "tv/123456"},
	} {
		meta := api.UploadSubject{Anime: tc.anime, Identity: api.ExternalIdentity{Category: tc.category, TMDBID: 123456}}
		if got := apiUploadFields(meta, payload)["tmdb_code"]; !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%s anime=%t TMDB fallback = %v, want [%s]", tc.category, tc.anime, got, tc.want)
		}
	}
	flags := apiUploadFields(api.UploadSubject{PersonalRelease: true, Internal: true}, payload)
	if !slices.Equal(flags["personal_release"], []string{"1"}) || !slices.Equal(flags["internal"], []string{"1"}) {
		t.Errorf("personal and internal releases must be marked, got %v", flags)
	}
	if plain := apiUploadFields(api.UploadSubject{}, payload); len(plain["personal_release"]) != 0 || len(plain["internal"]) != 0 {
		t.Errorf("an ordinary release must not be marked, got %v", plain)
	}
	withIMDb := uploadPayload{fields: map[string]string{"imdb_id": "tt1234567"}}
	fields := apiUploadFields(api.UploadSubject{Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie, TMDBID: 123456}}, withIMDb)
	if !slices.Equal(fields["imdb_id"], []string{"tt1234567"}) || len(fields["tmdb_code"]) != 0 {
		t.Errorf("IMDb must take precedence over TMDB, got %v", fields)
	}
}

func TestResolveDiscQualityIDUsesUsableCapacity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		size int64
		want string
	}{
		{25_025_314_816, "75"},
		{25_025_314_817, "76"},
		{50_050_629_632, "76"},
		{50_050_629_633, "77"},
		{66_500_000_000, "77"},
		{66_735_570_944, "77"},
		{66_735_570_945, "78"},
	} {
		if got := resolveDiscQualityID(api.UploadSubject{DiscType: "BDMV", SourceSize: tc.size}); got != tc.want {
			t.Errorf("disc class for %d bytes = %q, want %q", tc.size, got, tc.want)
		}
	}
}

func TestResolveQualityIDDistinguishesDVDFromHDDVDEncodes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ source, want string }{
		{"DVD", "44"}, {"PAL DVD", "44"}, {"NTSC DVD", "44"}, {"HDDVD", ""}, {"HD DVD", ""}, {"HD-DVD", ""},
	} {
		meta := api.UploadSubject{Type: "ENCODE", Source: tc.source}
		if got := resolveQualityID(meta); got != tc.want {
			t.Errorf("quality for %s encode = %q, want %q", tc.source, got, tc.want)
		}
	}
}
