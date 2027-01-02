// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/metadata/discparse"
	"github.com/autobrr/upbrr/internal/trackers"
	isimpl "github.com/autobrr/upbrr/internal/trackers/impl/standalone/is"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	ltimpl "github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/lt"
	"github.com/autobrr/upbrr/pkg/api"
)

type aitherRuleDefinition struct{}

func (aitherRuleDefinition) Name() string           { return "AITHER" }
func (aitherRuleDefinition) DefaultBaseURL() string { return "https://aither.cc" }
func (aitherRuleDefinition) UploadContentMode() trackers.UploadContentMode {
	return trackers.UploadContentModeDescription
}
func (aitherRuleDefinition) Prepare(ctx context.Context, input trackers.PreparationInput) (trackers.TrackerPlan, *trackers.PreparationFailure) {
	return preparePolicyDefinition(ctx, input)
}
func (aitherRuleDefinition) ClaimPolicy() *trackers.ClaimPolicy {
	return &trackers.ClaimPolicy{APIBacked: true}
}
func preparePolicyDefinition(ctx context.Context, input trackers.PreparationInput) (trackers.TrackerPlan, *trackers.PreparationFailure) {
	return trackers.PrepareAdapter(
		ctx,
		input,
		func(context.Context, trackers.PreparationInput) (trackers.DescriptionResult, error) {
			return trackers.DescriptionResult{}, nil
		},
		func(context.Context, trackers.PreparationInput) (trackers.PreparedOperation, error) {
			return trackers.NewPreparedOperation(
				api.TrackerDryRunEntry{Tracker: input.Tracker, Status: "ready"},
				func(context.Context) (api.UploadSummary, error) { return api.UploadSummary{}, nil },
				nil,
			), nil
		},
	)
}

func TestEditionFromMetaMultiPlaylistAggregatesIMDbMatches(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{File: "00001.MPLS", Duration: 7200},
			{File: "00002.MPLS", Duration: 7500},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"120": {
						DisplayName: "2h",
						Seconds:     7200,
						Minutes:     120,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"Extended"},
					},
				},
			},
		},
	}

	edition, repack := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "2in1" {
		t.Fatalf("expected aggregated edition, got %q", edition)
	}
	if repack != "" {
		t.Fatalf("expected no repack, got %q", repack)
	}
}

func TestValidateMediaInfoSettingsRequiresVideoSettingsRegardlessOfAudioTracks(t *testing.T) {
	validVideo := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"Video","Encoded_Library_Settings":"ref=4 / crf=18"}]}}`)
	if !validateMediaInfoSettings(validVideo) {
		t.Fatal("expected video encode settings without audio tracks to pass")
	}

	missingVideoSettings := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"Video"}]}}`)
	if validateMediaInfoSettings(missingVideoSettings) {
		t.Fatal("expected video track without encode settings to fail")
	}
}

func TestDeriveMediaFactsReturnsMediaInfoScanFailure(t *testing.T) {
	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	_, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(t.TempDir(), "source.mkv"),
		MediaInfoJSONPath: filepath.Join(t.TempDir(), "missing.json"),
	})
	if err == nil {
		t.Fatal("expected media inspection failure")
	}
}

func TestDeriveMediaFactsProjectsHardcodedSubtitleLanguageIntent(t *testing.T) {
	t.Parallel()

	languages := []string{"English", "French"}
	tests := []struct {
		name          string
		sourcePath    string
		hardcodedSubs *bool
		wantSubs      bool
		wantSubsFrom  api.FactProvenance
		wantLanguages []string
		wantManual    bool
	}{
		{
			name:          "manual no suppresses filename marker and languages",
			sourcePath:    "Example.Movie.2026.HARDSUB-GRP.mkv",
			hardcodedSubs: new(false),
			wantSubsFrom:  api.FactProvenanceManual,
		},
		{
			name:          "manual yes retains languages",
			sourcePath:    "Example.Movie.2026-GRP.mkv",
			hardcodedSubs: new(true),
			wantSubs:      true,
			wantSubsFrom:  api.FactProvenanceManual,
			wantLanguages: []string{"English", "French"},
			wantManual:    true,
		},
		{
			name:          "explicit languages enable hardcoded without marker",
			sourcePath:    "Example.Movie.2026-GRP.mkv",
			wantSubs:      true,
			wantSubsFrom:  api.FactProvenanceManual,
			wantLanguages: []string{"English", "French"},
			wantManual:    true,
		},
		{
			name:          "automatic marker retains languages",
			sourcePath:    "Example.Movie.2026.HARDSUB-GRP.mkv",
			wantSubs:      true,
			wantSubsFrom:  api.FactProvenanceManual,
			wantLanguages: []string{"English", "French"},
			wantManual:    true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := preparationstate.State{
				SourcePath: test.sourcePath,
				Release:    api.ReleaseInfo{Title: "Example Movie"},
				MetadataOverrides: api.MetadataOverrides{
					HardcodedSubs:              test.hardcodedSubs,
					HardcodedSubtitleLanguages: &languages,
				},
			}
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), input)
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			if meta.HardcodedSubs != test.wantSubs {
				t.Fatalf("hardcoded subtitles = %t, want %t", meta.HardcodedSubs, test.wantSubs)
			}
			if meta.HardcodedSubsProvenance != test.wantSubsFrom {
				t.Fatalf("hardcoded subtitle provenance = %q, want %q", meta.HardcodedSubsProvenance, test.wantSubsFrom)
			}
			if !slices.Equal(meta.HardcodedSubtitleLanguages, test.wantLanguages) {
				t.Fatalf("hardcoded subtitle languages = %#v, want %#v", meta.HardcodedSubtitleLanguages, test.wantLanguages)
			}
			if got := meta.HardcodedSubtitleLanguagesProvenance.IsManual(); got != test.wantManual {
				t.Fatalf("hardcoded subtitle language provenance manual = %t, want %t", got, test.wantManual)
			}
			manual := api.MediaFacts{
				HardcodedSubtitleLanguages:           meta.HardcodedSubtitleLanguages,
				HardcodedSubtitleLanguagesProvenance: meta.HardcodedSubtitleLanguagesProvenance,
			}.ManualLanguages()
			if !slices.Equal(manual.HardcodedSubtitles, test.wantLanguages) {
				t.Fatalf("manual hardcoded subtitle annotation = %#v, want %#v", manual.HardcodedSubtitles, test.wantLanguages)
			}
			if meta.MetadataOverrides.HardcodedSubtitleLanguages == nil ||
				!slices.Equal(*meta.MetadataOverrides.HardcodedSubtitleLanguages, languages) {
				t.Fatalf("stored hardcoded subtitle override changed: %#v", meta.MetadataOverrides.HardcodedSubtitleLanguages)
			}
		})
	}
}

func TestRebuildReleaseNamePersistsGeneratedEpisodeVariants(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		Identity:     api.ExternalIdentity{Category: api.CanonicalCategoryTV},
		Type:         "WEBDL",
		Source:       "WEB",
		Service:      "EXM",
		Audio:        "AAC 2.0",
		VideoEncode:  "H.264",
		Tag:          "-GRP",
		SeasonInt:    1,
		EpisodeInt:   2,
		SeasonStr:    "S01",
		EpisodeStr:   "E02",
		EpisodeTitle: "Example Episode",
		Release: api.ReleaseInfo{
			Title:      "Example Show",
			Resolution: "1080p",
		},
	}

	RebuildReleaseName(&meta, api.NopLogger{})

	included := meta.GeneratedReleaseNames.IncludeEpisodeTitle
	omitted := meta.GeneratedReleaseNames.OmitEpisodeTitle
	if meta.ReleaseName != included.Name || included.Name == omitted.Name {
		t.Fatalf("generated release names = current %q variants %#v", meta.ReleaseName, meta.GeneratedReleaseNames)
	}
	if !strings.Contains(included.Name, "Example Episode") || strings.Contains(omitted.Name, "Example Episode") {
		t.Fatalf("generated episode variants = %#v", meta.GeneratedReleaseNames)
	}
}

func TestRebuildReleaseNamePersistsResolvedAlternateTitle(t *testing.T) {
	t.Parallel()

	for _, category := range []api.CanonicalCategory{api.CanonicalCategoryMovie, api.CanonicalCategoryTV} {
		t.Run(string(category), func(t *testing.T) {
			t.Parallel()

			meta := preparationstate.State{
				Identity: api.ExternalIdentity{
					Category: category,
					TMDBID:   1,
					IMDBID:   1234567,
					TVDBID:   2,
				},
				Release: api.ReleaseInfo{
					Title:      "Example Title",
					Alt:        "Example Title",
					Year:       2026,
					Resolution: "1080p",
				},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{
						TMDBID:        1,
						Title:         "Example Title",
						OriginalTitle: "例の作品",
						RetrievedAKA:  "AKA Rei no Sakuhin",
					},
					IMDB: &api.IMDBMetadata{
						IMDBID: 1234567,
						Title:  "Example Title",
						AKA:    "Rei no Sakuhin",
					},
					TVDB: &api.TVDBMetadata{
						TVDBID:      2,
						Name:        "例の作品",
						NameEnglish: "Example Title",
					},
				},
				Type:        "WEBDL",
				Source:      "WEB",
				Audio:       "AAC 2.0",
				VideoEncode: "H.264",
				SeasonStr:   "S01",
				EpisodeStr:  "E02",
				Tag:         "-GRP",
			}

			RebuildReleaseName(&meta, api.NopLogger{})
			const want = "AKA Rei no Sakuhin"
			if meta.ResolvedNaming.AlternateTitle != want || !strings.Contains(meta.ReleaseName, want) {
				t.Fatalf("resolved alternate = %q, generated name = %q", meta.ResolvedNaming.AlternateTitle, meta.ReleaseName)
			}
			if meta.Release.Alt != "Example Title" {
				t.Fatalf("parsed alternate changed to %q", meta.Release.Alt)
			}

			meta.ProviderMetadata.TMDB.RetrievedAKA = ""
			meta.ProviderMetadata.TMDB.OriginalTitle = "Example Title"
			meta.ProviderMetadata.IMDB.AKA = "Example Title"
			meta.ProviderMetadata.TVDB.Name = "Example Title"
			RebuildReleaseName(&meta, api.NopLogger{})
			if meta.ResolvedNaming.AlternateTitle != "" || strings.Contains(meta.ReleaseName, " AKA ") {
				t.Fatalf("obsolete alternate survived rebuild: %q in %q", meta.ResolvedNaming.AlternateTitle, meta.ReleaseName)
			}
		})
	}
}

func TestRebuildReleaseNameCapturesResolvedNamingBeforePresentation(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		SourcePath: "Example.Movie.2026.1080p.WEB-DL.H.264-GRP.mkv",
		Identity: api.ExternalIdentity{
			Category: api.CanonicalCategoryMovie,
			TMDBID:   123456,
		},
		Release: api.ReleaseInfo{
			Category:   "MOVIE",
			Title:      "Parsed Title",
			Alt:        "Resolved Title",
			Genre:      "Parsed Genre",
			Resolution: "1080p",
			Source:     "unknown",
			Type:       "MOVIE",
		},
		ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{
			TMDBID:        123456,
			Title:         "Resolved Title",
			OriginalTitle: "Resolved Original",
			RetrievedAKA:  "AKA Resolved Alternate",
			Year:          2026,
			Genres:        "Drama, Mystery",
		}},
		Audio:       "AAC 2.0",
		VideoEncode: "H.264",
		Tag:         "-GRP",
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			NoAKA:  new(true),
			NoYear: new(true),
		},
	}

	RebuildReleaseName(&meta, api.NopLogger{})
	want := preparationstate.ResolvedNaming{
		Category:       api.CanonicalCategoryMovie,
		Type:           "WEBDL",
		Title:          "Resolved Title",
		AlternateTitle: "AKA Resolved Original",
		OriginalTitle:  "Resolved Original",
		Year:           2026,
		Source:         "Web",
		Resolution:     "1080p",
		Genre:          "Drama, Mystery",
	}
	if meta.ResolvedNaming != want {
		t.Fatalf("resolved naming = %#v, want %#v", meta.ResolvedNaming, want)
	}
	if strings.Contains(meta.ReleaseName, "Resolved Original") || strings.Contains(meta.ReleaseName, "2026") {
		t.Fatalf("presentation omissions missing from %q", meta.ReleaseName)
	}
	if meta.Release.Title != "Parsed Title" || meta.Release.Alt != "Resolved Title" || meta.Release.Year != 0 ||
		meta.Release.Type != "MOVIE" || meta.Release.Source != "unknown" {
		t.Fatalf("parser evidence changed during rebuild: %#v", meta.Release)
	}

	meta.Identity.TMDBID = 0
	meta.ProviderMetadata.TMDB = nil
	meta.Release.Title = "Replacement Parsed Title"
	meta.Release.Alt = ""
	meta.Release.Genre = "Replacement Genre"
	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ResolvedNaming.Title != "Replacement Parsed Title" || meta.ResolvedNaming.AlternateTitle != "" || meta.ResolvedNaming.Year != 0 ||
		meta.ResolvedNaming.Genre != "Replacement Genre" {
		t.Fatalf("stale resolved naming survived rebuild: %#v", meta.ResolvedNaming)
	}
}

func TestRebuildReleaseNameCapturesResolvedEpisodeTitleBeforePresentation(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 22},
		ProviderMetadata: api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{
			TVDBID:             22,
			NameEnglish:        "Example Show",
			OriginalLanguage:   "ja",
			EpisodeSeason:      1,
			EpisodeNumber:      2,
			EpisodeName:        "Original Episode",
			EpisodeNameEnglish: "English Episode",
		}},
		Release:      api.ReleaseInfo{Title: "Parsed Show", Resolution: "1080p"},
		Type:         "WEBDL",
		Source:       "WEB",
		Service:      "EXM",
		Audio:        "AAC 2.0",
		VideoEncode:  "H.264",
		SeasonInt:    1,
		EpisodeInt:   2,
		SeasonStr:    "S01",
		EpisodeStr:   "E02",
		EpisodeTitle: "Parsed Episode",
	}

	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ResolvedNaming.EpisodeTitle != "English Episode" {
		t.Fatalf("resolved episode title = %q, want TVDB English title", meta.ResolvedNaming.EpisodeTitle)
	}

	meta.TVPack = true
	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ResolvedNaming.EpisodeTitle != "English Episode" {
		t.Fatalf("TV pack resolved episode title = %q, want TVDB English title", meta.ResolvedNaming.EpisodeTitle)
	}
	if strings.Contains(meta.ReleaseName, "English Episode") {
		t.Fatalf("TV pack release name retained episode title: %q", meta.ReleaseName)
	}

	meta.ReleaseNameOverrides.EpisodeTitle = new("Manual Episode")
	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ResolvedNaming.EpisodeTitle != "Manual Episode" {
		t.Fatalf("manual resolved episode title = %q", meta.ResolvedNaming.EpisodeTitle)
	}
}

func TestRebuildReleaseNameOmitsGeneratedEpisodeTitle(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryTV},
		Type:                 "WEBDL",
		Source:               "WEB",
		Service:              "EXM",
		Audio:                "AAC 2.0",
		VideoEncode:          "H.264",
		SeasonStr:            "S01",
		EpisodeStr:           "E02",
		EpisodeTitle:         "Example Episode",
		ReleaseNameOverrides: api.ReleaseNameOverrides{NoEpisodeTitle: new(true)},
		Release: api.ReleaseInfo{
			Title:      "Example Show",
			Resolution: "1080p",
		},
	}

	RebuildReleaseName(&meta, api.NopLogger{})

	if strings.Contains(meta.ReleaseName, "Example Episode") ||
		strings.Contains(meta.GeneratedReleaseNames.IncludeEpisodeTitle.Name, "Example Episode") {
		t.Fatalf("generated release names retained episode title: %#v", meta.GeneratedReleaseNames)
	}
	if meta.ResolvedNaming.EpisodeTitle != "" {
		t.Fatalf("resolved episode title = %q, want explicit clear", meta.ResolvedNaming.EpisodeTitle)
	}
}

func TestRebuildReleaseNameFinalizesTVPresentationAndIgnoresNoYear(t *testing.T) {
	meta := preparationstate.State{
		SourcePath:       "Example.Show.2026.02.03.1080p.WEB-DL.H.264-GRP",
		Identity:         api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 1234567},
		DailyEpisodeDate: "2026-02-03",
		Release: api.ReleaseInfo{
			Title:      "Example Show",
			Alt:        "Example Original",
			Resolution: "1080p",
		},
		ProviderMetadata: api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{
			TVDBID:        1234567,
			NameEnglish:   "Example Show",
			Year:          2026,
			YearFromAlias: true,
		}},
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			NoAKA:    new(true),
			NoSeason: new(true),
			NoYear:   new(true),
		},
	}

	RebuildReleaseName(&meta, api.NopLogger{})

	if !strings.Contains(meta.ReleaseName, "2026 ") {
		t.Fatalf("NoYear suppressed TVDB naming year in %q", meta.ReleaseName)
	}
	want := api.ReleaseNamePresentation{
		Version:            api.ReleaseNamePresentationVersionV1,
		OmitAlternateTitle: true,
		OmitYear:           false,
		OmitSeasonEpisode:  true,
		UseDailyDate:       true,
	}
	if meta.ReleaseNamePresentation != want {
		t.Fatalf("presentation = %#v, want %#v", meta.ReleaseNamePresentation, want)
	}
}

func TestEditionFromMetaMultiPlaylistDeduplicatesMatches(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{File: "00001.MPLS", Duration: 7200},
			{File: "00002.MPLS", Duration: 7205},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"120": {
						DisplayName: "2h",
						Seconds:     7200,
						Minutes:     120,
						Attributes:  []string{"Director's Cut"},
					},
				},
			},
		},
	}

	edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Director's Cut" {
		t.Fatalf("expected deduped edition, got %q", edition)
	}
}

func TestEditionFromMetaMultiDiscAggregatesProviderBackedEditions(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{
				ID:       "disc-a:00001.MPLS",
				DiscID:   "disc-a",
				File:     "00001.MPLS",
				Duration: 7200,
			},
			{
				ID:       "disc-b:00001.MPLS",
				DiscID:   "disc-b",
				File:     "00001.MPLS",
				Duration: 7500,
			},
		},
		ProviderMetadata: api.SourceScopedMetadata{IMDB: &api.IMDBMetadata{EditionDetails: map[string]api.IMDBEditionDetail{
			"120": {Seconds: 7200, Minutes: 120},
			"125": {
				Seconds:    7500,
				Minutes:    125,
				Attributes: []string{"Extended"},
			},
		}}},
	}
	if edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{}); edition != "2in1" {
		t.Fatalf("multi-disc edition = %q", edition)
	}
}

func TestEditionFromMetaDoesNotPromoteSplitOrExtrasDurations(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{
				ID:       "disc-a:00001.MPLS",
				DiscID:   "disc-a",
				Duration: 3600,
			},
			{
				ID:       "disc-b:00001.MPLS",
				DiscID:   "disc-b",
				Duration: 1800,
			},
		},
		ProviderMetadata: api.SourceScopedMetadata{IMDB: &api.IMDBMetadata{EditionDetails: map[string]api.IMDBEditionDetail{
			"120": {Seconds: 7200, Minutes: 120},
			"125": {
				Seconds:    7500,
				Minutes:    125,
				Attributes: []string{"Extended"},
			},
		}}},
	}
	if edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{}); edition != "" {
		t.Fatalf("split/extras durations invented edition %q", edition)
	}
}

func TestEditionFromMetaMultiPlaylistTieBreaksEqualRuntimeMatches(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{File: "00001.MPLS", Duration: 7500},
			{File: "00002.MPLS", Duration: 7500},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"124": {
						DisplayName: "2h 4m 50s",
						Seconds:     7490,
						Minutes:     124,
						Attributes:  []string{"extended cut"},
					},
					"125": {
						DisplayName: "2h 5m 10s",
						Seconds:     7510,
						Minutes:     125,
						Attributes:  []string{"director's cut"},
					},
				},
			},
		},
	}

	edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Director's Cut" {
		t.Fatalf("expected deterministic tie-broken edition, got %q", edition)
	}
}

func TestEditionFromMetaMultiPlaylistFallsBackWhenNoIMDbMatch(t *testing.T) {
	meta := preparationstate.State{
		DiscType: "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{
			{File: "00001.MPLS", Duration: 7200},
			{File: "00002.MPLS", Duration: 7500},
		},
		Release: api.ReleaseInfo{
			Edition: []string{"Collector's", "Edition"},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"90": {
						DisplayName: "1h 30m",
						Seconds:     5400,
						Minutes:     90,
						Attributes:  []string{"Extended"},
					},
				},
			},
		},
	}

	edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Collector's" {
		t.Fatalf("expected fallback edition, got %q", edition)
	}
}

func TestEditionFromMetaMatchesIMDbRuntimeForSingleFile(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended edition"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7502.000"}]}}`)

	edition, repack := combinedEditionFromMeta(meta, doc)
	if edition != "Extended" {
		t.Fatalf("expected IMDb runtime edition, got %q", edition)
	}
	if repack != "" {
		t.Fatalf("expected no repack, got %q", repack)
	}
}

func TestEditionFromMetaIgnoresIMDbRuntimeTheatricalOnlyForSingleFile(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7502.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "" {
		t.Fatalf("expected theatrical-only IMDb runtime match to be ignored, got %q", edition)
	}
}

func TestEditionFromMetaChoosesClosestIMDbRuntimeForSingleFile(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"124": {
						DisplayName: "2h 4m",
						Seconds:     7440,
						Minutes:     124,
						Attributes:  []string{"director's cut"},
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended cut"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7478.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "Extended" {
		t.Fatalf("expected closest IMDb runtime edition, got %q", edition)
	}
}

func TestEditionFromMetaSuppressesEditionWhenCloserIMDbRuntimeIsTheatrical(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"124": {
						DisplayName: "2h 4m",
						Seconds:     7440,
						Minutes:     124,
						Attributes:  []string{"director's cut"},
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7498.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "" {
		t.Fatalf("expected closer theatrical match to suppress edition, got %q", edition)
	}
}

func TestEditionFromMetaSkipsIMDbRuntimeWhenManualEditionOverridePresent(t *testing.T) {
	manual := "Hybrid"
	meta := preparationstate.State{
		ReleaseNameOverrides: api.ReleaseNameOverrides{Edition: &manual},
		Release:              api.ReleaseInfo{Edition: []string{"Collector's", "Edition"}},
		Identity:             api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7500.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "Collector's" {
		t.Fatalf("expected parsed release edition when manual override skips IMDb auto edition, got %q", edition)
	}
}

func TestEditionFromMetaSeparatesOnlyExactHybridOther(t *testing.T) {
	tests := []struct {
		name    string
		release api.ReleaseInfo
		want    string
	}{
		{
			name:    "exact case insensitive value",
			release: api.ReleaseInfo{Other: []string{" HYBRiD "}},
			want:    "",
		},
		{
			name:    "keeps existing edition",
			release: api.ReleaseInfo{Edition: []string{"Extended"}, Other: []string{"HYBRiD", "RETAiL"}},
			want:    "Extended",
		},
		{
			name:    "ignores unrelated values",
			release: api.ReleaseInfo{Other: []string{"RETAiL", "REMUX", "Hybridish", "HYBRiD REMUX"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			edition, _ := combinedEditionFromMeta(preparationstate.State{Release: tc.release}, mediaInfoDoc{})
			if edition != tc.want {
				t.Fatalf("expected edition %q, got %q", tc.want, edition)
			}
		})
	}
}

func TestEditionFromMetaRetainsAvailableValueWhenNoEditionOverridePresent(t *testing.T) {
	noEdition := true
	meta := preparationstate.State{
		ReleaseNameOverrides: api.ReleaseNameOverrides{NoEdition: &noEdition},
		Release: api.ReleaseInfo{
			Collection: "IMAX",
			Edition:    []string{"Collectors.Edition"},
			Other:      []string{"HYBRiD"},
		},
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7500.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "IMAX Collectors" {
		t.Fatalf("expected available filename edition when no-edition override is present, got %q", edition)
	}
}

func TestEditionFromMetaSkipsIMDbRuntimeWhenAnimeOverridePresent(t *testing.T) {
	anime := true
	meta := preparationstate.State{
		MetadataOverrides: api.MetadataOverrides{Anime: &anime},
		Identity:          api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7500.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "" {
		t.Fatalf("expected anime override to skip IMDb runtime edition, got %q", edition)
	}
}

func TestEditionFromMetaExtractsRepackAndCleansEdition(t *testing.T) {
	meta := preparationstate.State{
		Release: api.ReleaseInfo{Edition: []string{"Limited", "Extended", "Edition", "REPACK2"}},
	}

	edition, repack := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Extended" {
		t.Fatalf("expected cleaned edition, got %q", edition)
	}
	if repack != "REPACK2" {
		t.Fatalf("expected repack extraction, got %q", repack)
	}
}

func TestEditionFromMetaDropsPunctuationOnlyEditionResidue(t *testing.T) {
	meta := preparationstate.State{
		Release: api.ReleaseInfo{Edition: []string{"Limited.Edition", "Limited.Edition"}},
	}

	edition, repack := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "" {
		t.Fatalf("expected punctuation-only edition residue to be dropped, got %q", edition)
	}
	if repack != "" {
		t.Fatalf("expected no repack, got %q", repack)
	}
}

func TestEditionFromMetaTrimsPunctuationAroundKeptEdition(t *testing.T) {
	meta := preparationstate.State{
		Release: api.ReleaseInfo{Edition: []string{"Limited.Edition", "Extended.Edition"}},
	}

	edition, _ := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Extended" {
		t.Fatalf("expected punctuation around kept edition to be trimmed, got %q", edition)
	}
}

func TestEditionFromMetaStripsRepackAliasesFromEdition(t *testing.T) {
	meta := preparationstate.State{
		Release: api.ReleaseInfo{Edition: []string{"Director's", "Cut", "V3"}},
	}

	edition, repack := combinedEditionFromMeta(meta, mediaInfoDoc{})
	if edition != "Director's Cut" {
		t.Fatalf("expected cleaned edition without repack alias, got %q", edition)
	}
	if repack != "REPACK2" {
		t.Fatalf("expected normalized repack alias, got %q", repack)
	}
}

func TestEditionFromMetaExtractsRepackFromSourcePath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{
			name: "explicit repack2",
			path: `C:\Movies\Example.Movie.2026.REPACK2.1080p.BluRay.DTS.x264-GRP`,
			want: "REPACK2",
		},
		{
			name: "v3 maps to repack2",
			path: `C:\Movies\Example.Movie.2026.V3.1080p.BluRay.DTS.x264-GRP`,
			want: "REPACK2",
		},
		{
			name: "v4 maps to repack3",
			path: `C:\Movies\Example.Movie.2026.V4.1080p.BluRay.DTS.x264-GRP`,
			want: "REPACK3",
		},
		{
			name: "proper2",
			path: `C:\Movies\Example.Movie.2026.PROPER2.1080p.BluRay.DTS.x264-GRP`,
			want: "PROPER2",
		},
		{
			name: "parent path marker ignored",
			path: `C:\Movies\REPACK\Example.Movie.2026.1080p.BluRay.DTS.x264-GRP`,
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			edition, repack := combinedEditionFromMeta(preparationstate.State{SourcePath: tc.path}, mediaInfoDoc{})
			if edition != "" {
				t.Fatalf("expected empty edition, got %q", edition)
			}
			if repack != tc.want {
				t.Fatalf("expected repack %q, got %q", tc.want, repack)
			}
		})
	}
}

func TestEditionRuntimeRequiresOneVideoPresentation(t *testing.T) {
	for _, tc := range []struct {
		name, extra string
		want        float64
	}{
		{"one track", "", 6000},
		{"multiple tracks", `,{"@type":"Video","Duration":"6150.000"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"6000.000"},{"@type":"Video"}` + tc.extra + `]}}`)
			if got, fps, original := editionRuntime(preparationstate.State{FileList: []string{"Example.mkv"}}, doc, nil); got != tc.want || fps != 0 || original != 0 {
				t.Fatalf("runtime = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEditionRuntimeUsesSelectedDVDTitleNotIndividualVOB(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"8269.760"},{"@type":"Video"}]}}`)
	state := preparationstate.State{
		DiscType:            "DVD",
		DVDVOBSet:           "01",
		DVDVOBMediaInfoJSON: `{"media":{"track":[{"@type":"General","Duration":"120.000"},{"@type":"Video","FrameRate":"25.000"}]}}`,
	}
	if got, fps, original := editionRuntime(state, doc, nil); got != 8269.760 || fps != 25 || original != 0 {
		t.Fatalf("title duration = %v, fps = %v, original = %v", got, fps, original)
	}
	for _, rate := range []string{"29.970", "23.976"} {
		ntsc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7920.000"},{"@type":"Video","Standard":"NTSC","FrameRate":"` +
			rate + `","FrameRate_Original":"23.976"}]}}`)
		if got, fps, original := editionRuntime(state, ntsc, nil); got != 7920 || fps != editionFrameRateText(rate) || original != 24000.0/1001 {
			t.Fatalf("NTSC playback duration at %s = %v, fps = %v, original = %v", rate, got, fps, original)
		}
	}
	state.Discs = make([]preparationstate.DiscResource, 2)
	if got, fps, original := editionRuntime(state, doc, nil); got != 0 || fps != 0 || original != 0 {
		t.Fatalf("DVD collection incorrectly has one edition runtime: %v, fps = %v, original = %v", got, fps, original)
	}
	state.Discs = nil
	state.DVDVOBSet = ""
	if got, fps, original := editionRuntime(state, doc, nil); got != 0 || fps != 0 || original != 0 {
		t.Fatalf("DVD without selected title incorrectly has an edition runtime: %v, fps = %v, original = %v", got, fps, original)
	}
}

func TestEditionRuntimeCollectsFrameRatesBeyondDVD(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"6000.000"},
        {"@type":"Video","FrameRate_Num":"24000","FrameRate_Den":"1001","FrameRate_Original":"24.000"}]}}`)
	if duration, fps, original := editionRuntime(preparationstate.State{}, doc, nil); duration != 6000 || fps != 24000.0/1001 || original != 24 {
		t.Fatalf("file runtime = %v, fps = %v, original = %v", duration, fps, original)
	}
	variable := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"6000.000"},
        {"@type":"Video","FrameRate_Mode":"VFR","FrameRate":"25.000"}]}}`)
	if duration, fps, original := editionRuntime(preparationstate.State{}, variable, nil); duration != 6000 || fps != 0 || original != 0 {
		t.Fatalf("variable-rate file runtime = %v, fps = %v, original = %v", duration, fps, original)
	}
	bd := preparationstate.State{
		DiscType:              "BDMV",
		SelectedBDMVPlaylists: []api.PlaylistInfo{{Duration: 6000}},
	}
	report := &discparse.BDInfo{Video: []discparse.BDVideo{{FPS: "25.000 fps"}}}
	if duration, fps, original := editionRuntime(bd, mediaInfoDoc{}, report); duration != 6000 || fps != 25 || original != 0 {
		t.Fatalf("playlist runtime = %v, fps = %v, original = %v", duration, fps, original)
	}
}

func TestMediaDurationSecondsParsesMediaInfoDurationFormats(t *testing.T) {
	tests := []struct {
		name string
		doc  string
		want float64
	}{
		{
			name: "numeric duration",
			doc:  `{"media":{"track":[{"@type":"General","Duration":"7,502.000"}]}}`,
			want: 7502,
		},
		{
			name: "string3 colon duration",
			doc:  `{"media":{"track":[{"@type":"General","Duration/String3":"02:05:02.000"}]}}`,
			want: 7502,
		},
		{
			name: "token duration",
			doc:  `{"media":{"track":[{"@type":"General","Duration/String":"2 h 5 min 2 s"}]}}`,
			want: 7502,
		},
		{
			name: "invalid duration",
			doc:  `{"media":{"track":[{"@type":"General","Duration":"not a duration"}]}}`,
			want: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := mustParseMediaInfoDoc(tt.doc)
			if got := mediaDurationSeconds(doc); got != tt.want {
				t.Fatalf("expected duration %.3f, got %.3f", tt.want, got)
			}
		})
	}
}

func TestEditionFromMetaMatchesIMDbRuntimeFromDurationString(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"extended"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration/String":"2 h 5 min"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "Extended" {
		t.Fatalf("expected IMDb runtime edition from duration string, got %q", edition)
	}
}

func TestEditionFromMetaPreservesIMDbEditionAttributeText(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				EditionDetails: map[string]api.IMDBEditionDetail{
					"100": {
						DisplayName: "1h 40m",
						Seconds:     6000,
						Minutes:     100,
					},
					"125": {
						DisplayName: "2h 5m",
						Seconds:     7500,
						Minutes:     125,
						Attributes:  []string{"IMAX", "remastered version"},
					},
				},
			},
		},
	}
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General","Duration":"7500.000"}]}}`)

	edition, _ := combinedEditionFromMeta(meta, doc)
	if edition != "IMAX Remastered Version" {
		t.Fatalf("expected preserved IMDb attribute edition, got %q", edition)
	}
}

func TestSmartEditionWordHandlesUnicodeFirstRune(t *testing.T) {
	if got := smartEditionWord("édition"); got != "Édition" {
		t.Fatalf("expected unicode-safe titlecase, got %q", got)
	}
}

func TestSourceAndTypeInfersWebDLFromParsedRelease(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Movie.2026.1080p.WEB-DL.DDP5.1.H.264-GRP.mkv",
		Release: api.ReleaseInfo{
			Source: "Web",
			Type:   "WEBDL",
		},
	}, mediaInfoDoc{})

	if source != "Web" {
		t.Fatalf("expected Web source, got %q", source)
	}
	if typeValue != "WEBDL" {
		t.Fatalf("expected WEBDL type, got %q", typeValue)
	}
}

func TestSourceAndTypeBareWebEncodeDefaultsToWebDL(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Movie.2026.HDR.2160p.WEB.h265-GRP.mkv",
		Release: api.ReleaseInfo{
			Source: "WEB",
			Type:   "ENCODE",
		},
	}, mediaInfoDoc{})

	if source != "Web" {
		t.Fatalf("expected Web source, got %q", source)
	}
	if typeValue != "WEBDL" {
		t.Fatalf("expected WEBDL type, got %q", typeValue)
	}
}

func TestSourceAndTypeBareWebMissingTypeDefaultsToWebDL(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Movie.2026.HDR.2160p.WEB.h265-GRP.mkv",
		Release: api.ReleaseInfo{
			Source: "WEB",
		},
	}, mediaInfoDoc{})

	if source != "Web" {
		t.Fatalf("expected Web source, got %q", source)
	}
	if typeValue != "WEBDL" {
		t.Fatalf("expected WEBDL type, got %q", typeValue)
	}
}

func TestDeriveMediaFactsSuppliesStructuredAudioMarkersToISPolicy(t *testing.T) {
	miPath := filepath.Join(t.TempDir(), "mediainfo.json")
	if err := os.WriteFile(miPath, []byte(`{"media":{"track":[{"@type":"General"},{"@type":"Video","Format":"AVC","Width":"1920","Height":"1080"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"en","StreamOrder":"1"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"ja","StreamOrder":"2"}]}}`), 0o600); err != nil {
		t.Fatalf("write mediainfo: %v", err)
	}

	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
		SourcePath:        "Dubbed.Story.S01E02.1080p.WEB-DL.H.264-GRP.mkv",
		MediaInfoJSONPath: miPath,
		Release: api.ReleaseInfo{
			Category:   "TV",
			Title:      "Dubbed Story",
			Year:       2026,
			Resolution: "1080p",
			Source:     "Web",
			Type:       "WEBDL",
			Group:      "GRP",
		},
		Tag:                  "-GRP",
		ProviderMetadata:     api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"}},
		ReleaseNameOverrides: api.ReleaseNameOverrides{NoDub: new(true)},
	})
	if err != nil {
		t.Fatalf("derive media facts: %v", err)
	}
	if strings.Count(meta.Audio, "Dual-Audio") != 1 {
		t.Fatalf("derived audio has duplicated marker: %q", meta.Audio)
	}
	subject := trackerLookupSubject(meta)
	if subject.GeneratedName == nil {
		t.Fatal("metadata producer did not supply the generated name document")
	}
	dual, ok := subject.GeneratedName.Component(api.NameRoleDualAudio)
	if !ok || !dual.Present || dual.Manual {
		t.Fatalf("dual marker component = %#v, found=%t", dual, ok)
	}
	prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(
		trackers.PreparationInput{Tracker: "IS", Meta: subject}, isimpl.Profile().ReleaseNamePolicy,
	)
	if failure != nil {
		t.Fatalf("prepare IS name policy: %v", failure)
	}
	if strings.Contains(prepared.Projection.UploadReleaseName, "Dual-Audio") || !strings.Contains(prepared.Projection.UploadReleaseName, "Dubbed.Story") {
		t.Fatalf("IS upload name = %q", prepared.Projection.UploadReleaseName)
	}
}

func TestDerivedMetadataCorrectionsPreserveNamingAuthority(t *testing.T) {
	for _, test := range []struct {
		name       string
		overrides  api.MetadataOverrides
		trackKind  api.MediaTrackKind
		commentary bool
		languages  []string
		role       api.ReleaseNameRole
		present    bool
		manual     bool
	}{
		{
			name:    "automatic dubbed",
			role:    api.NameRoleDubbed,
			present: true,
		},
		{
			name:      "manual original",
			overrides: api.MetadataOverrides{OriginalLanguage: new("ja")},
			role:      api.NameRoleDubbed,
			present:   true,
			manual:    true,
		},
		{
			name:      "cleared original",
			overrides: api.MetadataOverrides{OriginalLanguage: new("")},
			role:      api.NameRoleDubbed,
			manual:    true,
		},
		{
			name:      "manual audio aggregate",
			overrides: api.MetadataOverrides{AudioLanguages: new([]string{"en", "ja"})},
			role:      api.NameRoleDualAudio,
			present:   true,
			manual:    true,
		},
		{
			name:      "cleared audio aggregate",
			overrides: api.MetadataOverrides{AudioLanguages: new([]string{})},
			role:      api.NameRoleDubbed,
			manual:    true,
		},
		{
			name:      "manual audio track",
			trackKind: api.MediaTrackAudio,
			languages: []string{"en", "ja"},
			role:      api.NameRoleDualAudio,
			present:   true,
			manual:    true,
		},
		{
			name:      "cleared audio track",
			trackKind: api.MediaTrackAudio,
			languages: []string{},
			role:      api.NameRoleDubbed,
			manual:    true,
		},
		{
			name:      "subtitle correction is unrelated",
			trackKind: api.MediaTrackSubtitle,
			languages: []string{"ja"},
			role:      api.NameRoleDubbed,
			present:   true,
		},
		{
			name:       "commentary correction is unrelated",
			trackKind:  api.MediaTrackAudio,
			commentary: true,
			languages:  []string{"ja"},
			role:       api.NameRoleDubbed,
			present:    true,
		},
		{
			name:      "manual hybrid",
			overrides: api.MetadataOverrides{WebDV: new(true)},
			role:      api.NameRoleHybrid,
			present:   true,
			manual:    true,
		},
		{
			name:      "cleared hybrid",
			overrides: api.MetadataOverrides{WebDV: new(false)},
			role:      api.NameRoleHybrid,
			manual:    true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			miPath := filepath.Join(t.TempDir(), "mediainfo.json")
			if err := os.WriteFile(miPath, []byte(`{"media":{"track":[{"@type":"General"},{"@type":"Video","Format":"AVC","Width":"1920","Height":"1080"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"en","StreamOrder":"1"},{"@type":"Audio","Format":"AC-3","Channels":"2","Language":"fr","Title":"Commentary","StreamOrder":"2"},{"@type":"Text","Language":"en","StreamOrder":"3"}]}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			state := preparationstate.State{
				SourcePath:        "Example.Show.S01E02.1080p.WEB-DL.H.264-GRP.mkv",
				MediaInfoJSONPath: miPath,
				Release: api.ReleaseInfo{
					Category:   "TV",
					Title:      "Example Show",
					Year:       2026,
					Resolution: "1080p",
					Source:     "Web",
					Type:       "WEBDL",
					Group:      "GRP",
				},
				Tag:               "-GRP",
				ProviderMetadata:  api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"}},
				MetadataOverrides: test.overrides,
			}
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			if test.trackKind != "" {
				inspected, err := svc.deriveMediaFacts(t.Context(), state)
				if err != nil {
					t.Fatal(err)
				}
				for _, track := range inspected.MediaTracks {
					if track.Kind == test.trackKind && track.Commentary == test.commentary {
						state.MetadataOverrides.TrackLanguages = []api.TrackLanguageCorrection{{
							TrackID:             track.ID,
							ManifestFingerprint: track.ManifestFingerprint,
							Languages:           test.languages,
						}}
						break
					}
				}
				if len(state.MetadataOverrides.TrackLanguages) == 0 {
					t.Fatal("real inspection did not provide the correction target")
				}
			}
			meta, err := svc.deriveMediaFacts(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			subject := trackerLookupSubject(meta)
			component, exists := subject.GeneratedName.Component(test.role)
			if !exists || component.Present != test.present || component.Manual != test.manual {
				t.Fatalf("role %s = %#v, exists=%t, want present=%t manual=%t", test.role, component, exists, test.present, test.manual)
			}
			policy := isimpl.Profile().ReleaseNamePolicy
			if test.role == api.NameRoleHybrid {
				policy = trackers.StructuredReleaseNamePolicy("metadata/hybrid-default/v1", trackers.StructuredNamePolicy{
					Defaults: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
						return editor.Omit(api.NameRoleHybrid)
					},
				})
			}
			prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "IS", Meta: subject}, policy)
			if failure != nil {
				t.Fatal(failure)
			}
			marker := "Dubbed"
			if test.role == api.NameRoleDualAudio {
				marker = "Dual-Audio"
			}
			if test.role == api.NameRoleHybrid {
				marker = "Hybrid"
			}
			if got := strings.Contains(prepared.Projection.UploadReleaseName, marker); got != (test.present && test.manual) {
				t.Fatalf("default policy marker=%t, name=%q", got, prepared.Projection.UploadReleaseName)
			}
			// An absent manually controlled role must also resist optional insertion.
			if test.manual {
				policy = trackers.StructuredReleaseNamePolicy("metadata/manual-insert/v1", trackers.StructuredNamePolicy{
					Defaults: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
						return editor.InsertBefore(test.role, "DEFAULT-MARKER", api.NameRoleGroup)
					},
				})
				prepared, failure = trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: subject}, policy)
				if failure != nil || prepared.Projection.UploadReleaseName != meta.ReleaseName {
					t.Fatalf("optional insertion changed manual name: failure=%v name=%q want=%q", failure, prepared.Projection.UploadReleaseName, meta.ReleaseName)
				}
				policy = trackers.StructuredReleaseNamePolicy("metadata/manual-mandatory/v1", trackers.StructuredNamePolicy{
					Authority: []trackers.NameAuthority{{Role: test.role, Aspect: trackers.NameValue}, {Role: test.role, Aspect: trackers.NamePresence}},
					Mandatory: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
						if err := editor.Set(test.role, "REQUIRED-MARKER"); err != nil {
							return fmt.Errorf("set required marker: %w", err)
						}
						return editor.Include(test.role)
					},
				})
				prepared, failure = trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: subject}, policy)
				if failure != nil || !strings.Contains(prepared.Projection.UploadReleaseName, "REQUIRED-MARKER") {
					t.Fatalf("mandatory rule did not override manual role: failure=%v name=%q", failure, prepared.Projection.UploadReleaseName)
				}
			}
		})
	}
}

func TestDeriveMediaFactsFoldsValueInstructionsIntoFactsAndName(t *testing.T) {
	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(context.Background(), preparationstate.State{
		SourcePath: "Example.Movie.2026.1080p.WEB.H.264-GRP.mkv",
		Release: api.ReleaseInfo{
			Category:   "movie",
			Title:      "Example Movie",
			Year:       2026,
			Resolution: "1080p",
			Source:     "Web",
			Type:       "ENCODE",
			Group:      "GRP",
		},
		Tag: "-GRP",
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			Type:       new("REMUX"),
			Source:     new("BluRay"),
			Resolution: new("2160p"),
			Edition:    new("Extended"),
			ManualYear: new(2027),
			Tag:        new("OTHER"),
		},
	})
	if err != nil {
		t.Fatalf("derive media facts: %v", err)
	}
	if meta.Type != "REMUX" || meta.Release.Type != "REMUX" {
		t.Fatalf("type facts = %q/%q", meta.Type, meta.Release.Type)
	}
	if meta.Source != "BluRay" || meta.Release.Source != "BluRay" {
		t.Fatalf("source facts = %q/%q", meta.Source, meta.Release.Source)
	}
	if meta.Release.Resolution != "2160p" {
		t.Fatalf("resolution fact = %q", meta.Release.Resolution)
	}
	if meta.Edition != "Extended" {
		t.Fatalf("edition fact = %q", meta.Edition)
	}
	if meta.Release.Year != 2027 {
		t.Fatalf("year fact = %d", meta.Release.Year)
	}
	if meta.Tag != "-OTHER" || meta.Release.Group != "OTHER" {
		t.Fatalf("tag facts = %q/%q", meta.Tag, meta.Release.Group)
	}
	for _, token := range []string{"2027", "2160p", "Extended", "BluRay REMUX"} {
		if !strings.Contains(meta.ReleaseName, token) {
			t.Fatalf("expected rebuilt name to include %q, got %q", token, meta.ReleaseName)
		}
	}
	if !strings.HasSuffix(meta.ReleaseName, "-OTHER") {
		t.Fatalf("expected rebuilt name to end with corrected tag, got %q", meta.ReleaseName)
	}
	if strings.HasSuffix(meta.ReleaseNameNoTag, "-OTHER") {
		t.Fatalf("expected no tag in tagless name, got %q", meta.ReleaseNameNoTag)
	}
}

func TestDeriveMediaFactsRetainsPrePresentationNamingAvailability(t *testing.T) {
	baseMovie := func(overrides api.ReleaseNameOverrides) preparationstate.State {
		return preparationstate.State{
			SourcePath: "Example.Movie.2026.1080p.WEB-DL.H.264-GRP.mkv",
			Type:       "WEBDL",
			Source:     "Web",
			Release: api.ReleaseInfo{
				Category:   "MOVIE",
				Title:      "Example Movie",
				Year:       2026,
				Resolution: "1080p",
				Source:     "Web",
				Type:       "WEBDL",
				Group:      "GRP",
			},
			Tag:                  "-GRP",
			ReleaseNameOverrides: overrides,
		}
	}
	baseTV := func(overrides api.ReleaseNameOverrides) preparationstate.State {
		return preparationstate.State{
			SourcePath: "Example.Show.S01E02.1080p.WEB-DL.H.264-GRP.mkv",
			Type:       "WEBDL",
			Source:     "Web",
			Release: api.ReleaseInfo{
				Category:   "TV",
				Title:      "Example Show",
				Year:       2026,
				Resolution: "1080p",
				Source:     "Web",
				Type:       "WEBDL",
				Group:      "GRP",
			},
			Tag:                  "-GRP",
			ReleaseNameOverrides: overrides,
		}
	}
	tests := []struct {
		name    string
		state   preparationstate.State
		role    api.ReleaseNameRole
		want    string
		wantErr bool
	}{
		{
			name:  "manual year hidden by no year",
			state: baseMovie(api.ReleaseNameOverrides{ManualYear: new(2027), NoYear: new(true)}),
			role:  api.NameRoleYear,
			want:  "2027",
		},
		{
			name:  "manual edition hidden by no edition",
			state: baseMovie(api.ReleaseNameOverrides{Edition: new("Uncut"), NoEdition: new(true)}),
			role:  api.NameRoleEdition,
			want:  "Uncut",
		},
		{
			name: "manual episode title hidden by no episode title",
			state: baseTV(api.ReleaseNameOverrides{
				Season:         new("S03"),
				Episode:        new("E04"),
				EpisodeTitle:   new("Manual Episode"),
				NoEpisodeTitle: new(true),
			}),
			role: api.NameRoleEpisodeTitle,
			want: "Manual Episode",
		},
		{
			name: "manual season hidden by no season",
			state: baseTV(api.ReleaseNameOverrides{
				Season:   new("S03"),
				Episode:  new("E04"),
				NoSeason: new(true),
			}),
			role: api.NameRoleSeason,
			want: "S03",
		},
		{
			name: "manual episode hidden by no season",
			state: baseTV(api.ReleaseNameOverrides{
				Season:   new("S03"),
				Episode:  new("E04"),
				NoSeason: new(true),
			}),
			role: api.NameRoleEpisode,
			want: "E04",
		},
		{
			name:    "manual empty edition remains unavailable",
			state:   baseMovie(api.ReleaseNameOverrides{Edition: new(""), NoEdition: new(true)}),
			role:    api.NameRoleEdition,
			wantErr: true,
		},
		{
			name: "automatic edition hidden by no edition",
			state: func() preparationstate.State {
				state := baseMovie(api.ReleaseNameOverrides{NoEdition: new(true)})
				state.Release.Edition = []string{"Director's Cut"}
				return state
			}(),
			role: api.NameRoleEdition,
			want: "Director's Cut",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), test.state)
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			subject := trackerLookupSubject(meta)
			component, ok := subject.GeneratedName.Component(test.role)
			if !ok {
				t.Fatalf("generated document has no %q component", test.role)
			}
			if component.AvailableValue != test.want {
				t.Fatalf("available %q = %q, want %q", test.role, component.AvailableValue, test.want)
			}
			policy := trackers.StructuredReleaseNamePolicy("metadata/availability/v1", trackers.StructuredNamePolicy{
				Mandatory: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
					return editor.Include(test.role)
				},
				Authority: []trackers.NameAuthority{{Role: test.role, Aspect: trackers.NamePresence}},
			})
			prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: subject}, policy)
			if test.wantErr {
				if failure == nil {
					t.Fatal("mandatory Include unexpectedly succeeded")
				}
				return
			}
			if failure != nil {
				t.Fatalf("mandatory Include: %v (%v)", failure, failure.Unwrap())
			}
			if !strings.Contains(prepared.Projection.UploadReleaseName, test.want) {
				t.Fatalf("included upload name = %q, missing %q", prepared.Projection.UploadReleaseName, test.want)
			}
		})
	}
}

func TestDeriveMediaFactsNoEditionRetainsRepackAvailabilityWithoutPublicRepack(t *testing.T) {
	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
		SourcePath: "Example.Movie.2026.REPACK.1080p.WEB-DL.H.264-GRP.mkv",
		Type:       "WEBDL",
		Source:     "Web",
		Release: api.ReleaseInfo{
			Category:   "MOVIE",
			Title:      "Example Movie",
			Year:       2026,
			Resolution: "1080p",
			Source:     "Web",
			Type:       "WEBDL",
			Group:      "GRP",
		},
		Tag:                  "-GRP",
		ReleaseNameOverrides: api.ReleaseNameOverrides{NoEdition: new(true)},
	})
	if err != nil {
		t.Fatalf("derive media facts: %v", err)
	}
	if meta.Repack != "" || strings.Contains(meta.ReleaseName, "REPACK") {
		t.Fatalf("NoEdition public repack = %q in %q", meta.Repack, meta.ReleaseName)
	}
	repack, ok := meta.GeneratedName.Component(api.NameRoleRepack)
	if !ok || repack.Present || !repack.Manual || repack.AvailableValue != "REPACK" {
		t.Fatalf("repack availability = %#v, found=%t", repack, ok)
	}
}

func TestDeriveMediaFactsRetainsAbsentLayoutRolesForMandatoryInclude(t *testing.T) {
	tests := []struct {
		name  string
		state preparationstate.State
		roles map[api.ReleaseNameRole]string
	}{
		{
			name: "TV HDDVD season episode and episode title",
			state: preparationstate.State{
				SourcePath: "Example.Show.S03E04.HDDVD-GRP.mkv",
				DiscType:   "HDDVD",
				Type:       "DISC",
				Source:     "HDDVD",
				Release: api.ReleaseInfo{
					Category: "TV",
					Title:    "Example Show",
					Year:     2026,
					Source:   "HDDVD",
					Type:     "DISC",
					Group:    "GRP",
				},
				Tag: "-GRP",
				ReleaseNameOverrides: api.ReleaseNameOverrides{
					Season:       new("S03"),
					Episode:      new("E04"),
					EpisodeTitle: new("Manual Episode"),
				},
			},
			roles: map[api.ReleaseNameRole]string{
				api.NameRoleSeason:       "S03",
				api.NameRoleEpisode:      "E04",
				api.NameRoleEpisodeTitle: "Manual Episode",
			},
		},
		{
			name: "TV DVDRIP episode edition and repack",
			state: preparationstate.State{
				SourcePath: "Example.Show.S03E04.REPACK.DVDRip-GRP.mkv",
				Type:       "DVDRIP",
				Source:     "DVD",
				Release: api.ReleaseInfo{
					Category:   "TV",
					Title:      "Example Show",
					Year:       2026,
					Source:     "DVD",
					Type:       "DVDRIP",
					Resolution: "720p",
					Group:      "GRP",
				},
				Tag: "-GRP",
				ReleaseNameOverrides: api.ReleaseNameOverrides{
					Season:       new("S03"),
					Episode:      new("E04"),
					EpisodeTitle: new("Manual Episode"),
					Edition:      new("Uncut"),
				},
			},
			roles: map[api.ReleaseNameRole]string{
				api.NameRoleEpisode:      "E04",
				api.NameRoleEpisodeTitle: "Manual Episode",
				api.NameRoleEdition:      "Uncut",
				api.NameRoleRepack:       "REPACK",
				api.NameRoleResolution:   "720p",
			},
		},
		{
			name: "daily date retains season episode and episode title",
			state: preparationstate.State{
				SourcePath: "Example.Show.2026-01-02.WEB-DL-GRP.mkv",
				Type:       "WEBDL",
				Source:     "Web",
				Release: api.ReleaseInfo{
					Category:   "TV",
					Title:      "Example Show",
					Year:       2026,
					Source:     "Web",
					Type:       "WEBDL",
					Resolution: "1080p",
					Group:      "GRP",
				},
				Tag: "-GRP",
				ReleaseNameOverrides: api.ReleaseNameOverrides{
					Season:       new("S03"),
					Episode:      new("E04"),
					EpisodeTitle: new("Manual Episode"),
					ManualDate:   new("2026-01-02"),
				},
			},
			roles: map[api.ReleaseNameRole]string{
				api.NameRoleDailyDate:    "2026-01-02",
				api.NameRoleSeason:       "S03",
				api.NameRoleEpisode:      "E04",
				api.NameRoleEpisodeTitle: "Manual Episode",
			},
		},
		{
			name: "movie DVDRIP edition repack resolution and source",
			state: preparationstate.State{
				SourcePath: "Example.Movie.2026.REPACK.DVDRip-GRP.mkv",
				Type:       "DVDRIP",
				Source:     "DVD",
				Release: api.ReleaseInfo{
					Category:   "MOVIE",
					Title:      "Example Movie",
					Year:       2026,
					Source:     "DVD",
					Type:       "DVDRIP",
					Resolution: "720p",
					Group:      "GRP",
				},
				Tag:                  "-GRP",
				ReleaseNameOverrides: api.ReleaseNameOverrides{Edition: new("Uncut")},
			},
			roles: map[api.ReleaseNameRole]string{
				api.NameRoleEdition:    "Uncut",
				api.NameRoleRepack:     "REPACK",
				api.NameRoleResolution: "720p",
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), test.state)
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			subject := trackerLookupSubject(meta)
			for role, want := range test.roles {
				if got := subject.GeneratedName.Render().Name; got != meta.ReleaseName {
					t.Fatalf("retained document changed presentation: %q != %q", got, meta.ReleaseName)
				}
				component, ok := subject.GeneratedName.Component(role)
				if !ok || component.AvailableValue != want {
					t.Fatalf("available %q = %#v, found=%t, want %q", role, component, ok, want)
				}
				policy := trackers.StructuredReleaseNamePolicy("metadata/retained-layout/v1", trackers.StructuredNamePolicy{
					Mandatory: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
						return editor.Include(role)
					},
					Authority: []trackers.NameAuthority{{Role: role, Aspect: trackers.NamePresence}},
				})
				prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: subject}, policy)
				if failure != nil {
					t.Fatal(failure)
				}
				if !strings.Contains(prepared.Projection.UploadReleaseName, want) {
					t.Fatalf("mandatory Include %q failure=%v name=%q", role, failure, prepared.Projection.UploadReleaseName)
				}
			}
		})
	}
}

func TestDeriveMediaFactsPreservesOpaqueManualEditionAvailability(t *testing.T) {
	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
		SourcePath: "Example.Movie.2026.DVDRip-GRP.mkv",
		Type:       "DVDRIP",
		Source:     "DVD",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example Movie",
			Year:     2026,
			Source:   "DVD",
			Type:     "DVDRIP",
			Group:    "GRP",
		},
		Tag:                  "-GRP",
		ReleaseNameOverrides: api.ReleaseNameOverrides{Edition: new("Hybrid Uncut")},
	})
	if err != nil {
		t.Fatalf("derive media facts: %v", err)
	}
	edition, editionOK := meta.GeneratedName.Component(api.NameRoleEdition)
	hybrid, hybridOK := meta.GeneratedName.Component(api.NameRoleHybrid)
	if !editionOK || edition.AvailableValue != "Hybrid Uncut" || !edition.Manual || hybridOK && hybrid.Present {
		t.Fatalf("manual hybrid/edition = %#v / %#v", edition, hybrid)
	}
}

func TestDerivedNamingManualAuthorityThroughTrackerDefaults(t *testing.T) {
	tests := []struct {
		name       string
		overrides  api.ReleaseNameOverrides
		role       api.ReleaseNameRole
		disc       bool
		wantManual bool
	}{
		{
			name:      "season does not own episode",
			overrides: api.ReleaseNameOverrides{Season: new("S03")},
			role:      api.NameRoleEpisode,
		},
		{
			name:      "episode does not own season",
			overrides: api.ReleaseNameOverrides{Episode: new("E04")},
			role:      api.NameRoleSeason,
		},
		{
			name:      "no season does not own date",
			overrides: api.ReleaseNameOverrides{NoSeason: new(true)},
			role:      api.NameRoleDailyDate,
		},
		{
			name:       "manual date owns season mode",
			overrides:  api.ReleaseNameOverrides{ManualDate: new("2026-04-05")},
			role:       api.NameRoleSeason,
			wantManual: true,
		},
		{
			name:       "manual hybrid",
			overrides:  api.ReleaseNameOverrides{Edition: new("Uncut / Hybrid")},
			role:       api.NameRoleHybrid,
			wantManual: true,
		},
		{
			name:       "omitted hybrid",
			overrides:  api.ReleaseNameOverrides{Edition: new("Hybrid Uncut"), NoEdition: new(true)},
			role:       api.NameRoleHybrid,
			wantManual: true,
		},
		{
			name:       "empty edition does not own hybrid",
			overrides:  api.ReleaseNameOverrides{Edition: new("")},
			role:       api.NameRoleHybrid,
			wantManual: false,
		},
		{
			name:       "omitted unavailable repack",
			overrides:  api.ReleaseNameOverrides{NoEdition: new(true)},
			role:       api.NameRoleRepack,
			wantManual: true,
		},
		{
			name:       "manual DVD system",
			overrides:  api.ReleaseNameOverrides{Source: new("PAL DVD")},
			role:       api.NameRoleDVDSystem,
			disc:       true,
			wantManual: true,
		},
		{
			name:       "manual video format",
			overrides:  api.ReleaseNameOverrides{Type: new("DVDRIP")},
			role:       api.NameRoleVideoFormat,
			wantManual: true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := preparationstate.State{
				SourcePath: "Example.Show.S01E02.DVDRip-GRP.mkv",
				Type:       "DVDRIP",
				Source:     "DVD",
				Tag:        "-GRP",
				Release: api.ReleaseInfo{
					Category: "TV",
					Title:    "Example Show",
					Year:     2026,
					Type:     "DVDRIP",
					Source:   "DVD",
					Group:    "GRP",
				},
				ReleaseNameOverrides: test.overrides,
			}
			if test.disc {
				state.Type = "DISC"
				state.DiscType = "DVD"
				state.Release.Type = "DISC"
			}
			meta, err := newTestService(t, &fakeRepo{}, WithConfig(config.Config{})).deriveMediaFacts(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			subject := trackerLookupSubject(meta)
			component, exists := subject.GeneratedName.Component(test.role)
			if test.wantManual && (!exists || !component.Manual) {
				t.Fatalf("manual role %s = %#v, exists=%t", test.role, component, exists)
			}
			policy := trackers.StructuredReleaseNamePolicy("metadata/manual-default/v1", trackers.StructuredNamePolicy{
				Defaults: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
					return editor.InsertBefore(test.role, "DEFAULT-MARKER", api.NameRoleGroup)
				},
			})
			prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: subject}, policy)
			if failure != nil {
				t.Fatal(failure)
			}
			if got := strings.Contains(prepared.Projection.UploadReleaseName, "DEFAULT-MARKER"); got == test.wantManual {
				t.Fatalf("default marker=%t, manual=%t, name=%q", got, test.wantManual, prepared.Projection.UploadReleaseName)
			}
			if test.wantManual && prepared.Projection.UploadReleaseName != meta.ReleaseName {
				t.Fatalf("default changed manual presentation: %q != %q", prepared.Projection.UploadReleaseName, meta.ReleaseName)
			}
		})
	}
}

func TestDerivedNamingRequiredOmittedAndUnavailableComponents(t *testing.T) {
	for _, test := range []struct {
		name    string
		role    api.ReleaseNameRole
		edition string
		want    string
	}{
		{
			name:    "known hybrid",
			role:    api.NameRoleHybrid,
			edition: "Uncut / Hybrid",
			want:    "Hybrid",
		},
		{
			name:    "opaque hybrid wording",
			role:    api.NameRoleHybrid,
			edition: "Hybrid Uncut",
		},
		{name: "unknown hybrid", role: api.NameRoleHybrid},
		{name: "unknown repack", role: api.NameRoleRepack},
		{name: "unknown dual audio", role: api.NameRoleDualAudio},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta, err := newTestService(t, &fakeRepo{}, WithConfig(config.Config{})).deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath: "Example.Movie.2026.DVDRip-GRP.mkv",
				Type:       "DVDRIP",
				Source:     "DVD",
				Tag:        "-GRP",
				Release: api.ReleaseInfo{
					Category: "MOVIE",
					Title:    "Example Movie",
					Year:     2026,
					Type:     "DVDRIP",
					Source:   "DVD",
					Group:    "GRP",
				},
				ReleaseNameOverrides: api.ReleaseNameOverrides{Edition: new(test.edition), NoEdition: new(true)},
			})
			if err != nil {
				t.Fatal(err)
			}
			policy := trackers.StructuredReleaseNamePolicy("metadata/required-evidence/v1", trackers.StructuredNamePolicy{
				Mandatory: func(editor *trackers.NameEditor, _ api.UploadSubject, _ config.TrackerConfig) error {
					return editor.Include(test.role)
				},
				Authority: []trackers.NameAuthority{{Role: test.role, Aspect: trackers.NamePresence}},
			})
			prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "TEST", Meta: trackerLookupSubject(meta)}, policy)
			if test.want == "" {
				if failure == nil {
					t.Fatal("required unsupported value accepted")
				}
				return
			}
			if failure != nil {
				t.Fatal(failure)
			}
			if !strings.Contains(prepared.Projection.UploadReleaseName, test.want) {
				t.Fatalf("required value missing: %q", prepared.Projection.UploadReleaseName)
			}
		})
	}
}

func TestDerivedNamingManualDateReplacesAvailableEvidence(t *testing.T) {
	for _, prior := range []string{"", "2025-01-02"} {
		t.Run("prior="+prior, func(t *testing.T) {
			meta, err := newTestService(t, &fakeRepo{}, WithConfig(config.Config{})).deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath:       "Example.Show.S01E02.WEB-DL-GRP.mkv",
				Type:             "WEBDL",
				Source:           "Web",
				DailyEpisodeDate: prior,
				Release: api.ReleaseInfo{
					Category: "TV",
					Title:    "Example Show",
					Year:     2026,
					Type:     "WEBDL",
					Source:   "Web",
				},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualDate: new("2026-04-05")},
			})
			if err != nil {
				t.Fatal(err)
			}
			date, exists := trackerLookupSubject(meta).GeneratedName.Component(api.NameRoleDailyDate)
			if !exists || date.AvailableValue != "2026-04-05" || !date.Manual {
				t.Fatalf("manual date = %#v, exists=%t", date, exists)
			}
			if got := meta.GeneratedName.Render().Name; got != meta.ReleaseName {
				t.Fatalf("document %q != generated %q", got, meta.ReleaseName)
			}
		})
	}
}

func TestDeriveMediaFactsManualYearClearOverridesProviderFacts(t *testing.T) {
	stored, err := api.ApplyReleaseCorrectionUpdate(api.ReleaseCorrectionsSnapshot{}, api.ReleaseCorrectionUpdate{
		Mode: api.ReleaseCorrectionUpdatePatch,
		Patch: &api.ReleaseCorrectionPatch{Values: api.ReleaseCorrectionValues{
			ReleaseName: api.ReleaseNameOverrides{ManualYear: new(0)},
		}},
	})
	if err != nil {
		t.Fatalf("apply manual-year correction patch: %v", err)
	}
	persisted, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal correction: %v", err)
	}
	var reloaded api.StoredReleaseCorrectionsV1
	if err := json.Unmarshal(persisted, &reloaded); err != nil {
		t.Fatalf("reload correction: %v", err)
	}
	if reloaded.ReleaseName.ManualYear == nil || *reloaded.ReleaseName.ManualYear != 0 {
		t.Fatalf("reloaded manual year = %#v", reloaded.ReleaseName.ManualYear)
	}

	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(context.Background(), preparationstate.State{
		SourcePath: "Example.Movie.2026.1080p.WEB.H.264-GRP.mkv",
		Identity:   api.ExternalIdentity{Category: api.CanonicalCategoryMovie, TMDBID: 123},
		Release: api.ReleaseInfo{
			Category:   "MOVIE",
			Title:      "Example Movie",
			Year:       2024,
			Resolution: "1080p",
			Source:     "Web",
			Type:       "ENCODE",
		},
		ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{
			TMDBID: 123,
			Title:  "Provider Title",
			Year:   2026,
		}},
		ReleaseNameOverrides: reloaded.ReleaseName,
	})
	if err != nil {
		t.Fatalf("derive media facts: %v", err)
	}
	if meta.Release.Year != 0 || meta.ResolvedNaming.Year != 0 || meta.EffectiveMetadata.Year != 0 ||
		meta.EffectiveMetadata.YearProvenance != api.FactProvenanceManualEmpty {
		t.Fatalf("manual clear year facts = release=%d naming=%d effective=%#v", meta.Release.Year, meta.ResolvedNaming.Year, meta.EffectiveMetadata)
	}
	if strings.Contains(meta.ReleaseName, "2024") || strings.Contains(meta.ReleaseName, "2026") {
		t.Fatalf("generated name restored a provider year: %q", meta.ReleaseName)
	}
}

func TestDeriveMediaFactsPreservesScanInResolvedNaming(t *testing.T) {
	for _, tc := range []struct {
		scan       string
		resolution string
	}{
		{scan: "MBAFF", resolution: "1080i"},
		{scan: " mbaff ", resolution: "1080i"},
		{scan: "Interlaced", resolution: "1080i"},
		{scan: "Progressive", resolution: "1080p"},
		{scan: "", resolution: "1080p"},
	} {
		t.Run(tc.scan, func(t *testing.T) {
			miPath := filepath.Join(t.TempDir(), "mediainfo.json")
			payload := `{"media":{"track":[{"@type":"Video","Format":"AVC","Width":"1920","Height":"1080","ScanType":"` + tc.scan + `"}]}}`
			if err := os.WriteFile(miPath, []byte(payload), 0o600); err != nil {
				t.Fatalf("write mediainfo: %v", err)
			}
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "source.mkv"),
				MediaInfoJSONPath: miPath,
				Release:           api.ReleaseInfo{Title: "Example Film"},
			})
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			if meta.Release.Resolution != tc.resolution || meta.ResolvedNaming.Resolution != tc.resolution {
				t.Fatalf("resolution=%q resolved=%q, want %q", meta.Release.Resolution, meta.ResolvedNaming.Resolution, tc.resolution)
			}
			if !strings.Contains(meta.ReleaseName, tc.resolution) {
				t.Fatalf("release name %q lacks %q", meta.ReleaseName, tc.resolution)
			}
		})
	}
}

func TestDeriveMediaFactsResolvesNonDisc3D(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tracks string
		want   string
	}{
		{
			name:   "stereoscopic primary video",
			tracks: `{"@type":"General"},{"@type":"Video","MultiView_Count":"2"}`,
			want:   "3D",
		},
		{name: "single view", tracks: `{"@type":"Video","MultiView_Count":"1"}`},
		{name: "missing count", tracks: `{"@type":"Video"}`},
		{name: "invalid count", tracks: `{"@type":"Video","MultiView_Count":"unknown"}`},
		{name: "secondary video only", tracks: `{"@type":"Video","MultiView_Count":"1"},{"@type":"Video","MultiView_Count":"2"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			miPath := filepath.Join(t.TempDir(), "mediainfo.json")
			if err := os.WriteFile(miPath, []byte(`{"media":{"track":[`+tc.tracks+`]}}`), 0o600); err != nil {
				t.Fatalf("write mediainfo: %v", err)
			}
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Movie.3D.mkv"),
				MediaInfoJSONPath: miPath,
				Release:           api.ReleaseInfo{Title: "Example Movie"},
			})
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			if meta.Is3D != tc.want {
				t.Fatalf("3D = %q, want %q", meta.Is3D, tc.want)
			}
		})
	}
}

func TestThreeDFromMediaPreservesBDInfoAuthority(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"Video","MultiView_Count":"2"}]}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, eye := range []string{"Left Eye", ""} {
		info := &discparse.BDInfo{Video: []discparse.BDVideo{{ThreeD: eye}}}
		want := ""
		if eye != "" {
			want = "3D"
		}
		if got := threeDFromMedia(doc, info); got != want {
			t.Fatalf("eye %q: 3D = %q, want %q", eye, got, want)
		}
	}
}

func TestDeriveMediaFactsFromCollectedUHDDiscSummary(t *testing.T) {
	tests := []struct {
		name       string
		video      string
		bitDepth   string
		hdrFormats []api.HDRFormat
	}{
		{
			name:       "HDR10",
			video:      "MPEG-H HEVC Video / 76852 kbps / 2160p / 23.976 fps / 16:9 / Main 10@Level 5.1@High / 4:2:0 / 10 bits / HDR10 / BT.2020",
			bitDepth:   "10",
			hdrFormats: []api.HDRFormat{api.HDRFormatHDR10},
		},
		{
			name:       "10-bit SDR",
			video:      "MPEG-H HEVC Video / 76852 kbps / 2160p / 23.976 fps / 16:9 / Main 10@Level 5.1@High / 4:2:0 / 10 bits / SDR / BT.2020",
			bitDepth:   "10",
			hdrFormats: []api.HDRFormat{api.HDRFormatSDR},
		},
		{
			name:       "missing bit depth",
			video:      "MPEG-H HEVC Video / 76852 kbps / 2160p / 23.976 fps / 16:9 / Main 10@Level 5.1@High",
			hdrFormats: []api.HDRFormat{api.HDRFormatSDR},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sourcePath := filepath.Join(t.TempDir(), "Example.Movie.2026.2160p.UHD.BluRay.HEVC-GRP")
			input := preparationstate.State{
				SourcePath: sourcePath,
				DiscType:   "BDMV",
				Release: api.ReleaseInfo{
					Title:      "Example Movie",
					Year:       2026,
					Resolution: "2160p",
					Group:      "GRP",
				},
			}
			summary := strings.Join([]string{
				"Disc Title: Example Movie",
				"Playlist: 00001.MPLS",
				"Length: 01:30:00.000",
				"Video: " + tt.video,
			}, "\n")
			input.Discs = []preparationstate.DiscResource{{
				Type: "BDMV",
				Reports: []preparationstate.DiscReportResource{{
					Playlist: api.PlaylistInfo{File: "00001.MPLS"},
					Summary:  summary,
				}},
			}}

			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), input)
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			if meta.BitDepth != tt.bitDepth {
				t.Fatalf("bit depth = %q, want %q", meta.BitDepth, tt.bitDepth)
			}
			if meta.VideoCodec != "HEVC" || meta.VideoEncode != "" || !strings.Contains(meta.ReleaseName, "HEVC") {
				t.Fatalf("disc video naming = codec %q encode %q name %q", meta.VideoCodec, meta.VideoEncode, meta.ReleaseName)
			}
			if meta.HDRFacts.Origin != api.HDREvidenceBDInfo || meta.HDRFacts.Status != api.HDREvidenceComplete ||
				!slices.Equal(meta.HDRFacts.Formats, tt.hdrFormats) {
				t.Fatalf("HDR facts = %#v, want complete BDInfo formats %v", meta.HDRFacts, tt.hdrFormats)
			}
		})
	}
}

func TestApplyMediaDetailsTreatsUsableMediaInfoWithoutHDRAsSDR(t *testing.T) {
	miPath := filepath.Join(t.TempDir(), "mediainfo.json")
	if err := os.WriteFile(miPath, []byte(`{"media":{"track":[{"@type":"General"},{"@type":"Video","Format":"HEVC","Width":"3840","Height":"2160"}]}}`), 0o600); err != nil {
		t.Fatalf("write mediainfo: %v", err)
	}

	svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
	meta, err := svc.deriveMediaFacts(context.Background(), preparationstate.State{
		SourcePath:        "Movie.2026.[DV].HDR10+.HLG.2160p.WEB-DL.H.265-GRP.mkv",
		MediaInfoJSONPath: miPath,
		Release:           api.ReleaseInfo{HDR: []string{"HDR"}, Resolution: "2160p"},
	})
	if err != nil {
		t.Fatalf("apply media details: %v", err)
	}
	if meta.HDR != "" {
		t.Fatalf("expected confirmed SDR display, got %q", meta.HDR)
	}
	if meta.HDRFacts.Origin != api.HDREvidenceMediaInfo || meta.HDRFacts.Status != api.HDREvidenceContradictory ||
		!slices.Equal(meta.HDRFacts.Formats, []api.HDRFormat{api.HDRFormatSDR}) {
		t.Fatalf("unexpected structured SDR facts: %#v", meta.HDRFacts)
	}
	if strings.Contains(meta.ReleaseName, "DV HDR10+ HLG") {
		t.Fatalf("expected authoritative SDR to suppress filename HDR, got %q", meta.ReleaseName)
	}
}

func TestHDRFromMediaPrefersMediaInfoOverFilenameHDR(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","HDR_Format":"HDR10+"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{
		SourcePath: "Movie.2026.DV.HDR.2160p.WEB-DL.H.265-GRP.mkv",
	})
	if got != "HDR10+" {
		t.Fatalf("expected MediaInfo HDR precedence, got %q", got)
	}
}

func TestHDRFromMediaNormalizesPQTransferToHDR(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","transfer_characteristics":"PQ"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "PQ10" {
		t.Fatalf("expected PQ transfer to preserve PQ10, got %q", got)
	}
}

func TestHDRFromMediaDetectsDolbyVisionHDR10Compatibility(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","HDR_Format":"Dolby Vision","HDR_Format_String":"Dolby Vision, Version 1.0, Profile 8.1, dvhe.08.06, BL+RPU, no metadata compression, HDR10 compatible"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "DV HDR" {
		t.Fatalf("expected Dolby Vision HDR10 compatibility to normalize to DV HDR, got %q", got)
	}
	facts := hdrFactsFromMedia(doc, nil, preparationstate.State{})
	if facts.DolbyVisionProfile != "8.1" ||
		!slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatDolbyVision, api.HDRFormatHDR10}) {
		t.Fatalf("unexpected Dolby Vision HDR10 facts: %#v", facts)
	}
}

func TestHDRFromMediaDoesNotTreatOmittedFallbackAsContradiction(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","HDR_Format_String":"Dolby Vision, Profile 8.1, HDR10 compatible"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	facts := hdrFactsFromMedia(doc, nil, preparationstate.State{
		SourcePath: "Example.Release.2026.DV.2160p.WEB-DL.H.265-GRP.mkv",
	})
	if facts.Status != api.HDREvidenceComplete ||
		!slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatDolbyVision, api.HDRFormatHDR10}) {
		t.Fatalf("omitted filename fallback facts = %#v", facts)
	}
}

func TestHDRFromMediaRetainsContradictionWhenFilenameAddsUnsupportedFallback(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","HDR_Format_String":"Dolby Vision, Profile 5"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	facts := hdrFactsFromMedia(doc, nil, preparationstate.State{
		SourcePath: "Example.Release.2026.DV.HDR.2160p.WEB-DL.H.265-GRP.mkv",
	})
	if facts.Status != api.HDREvidenceContradictory ||
		!slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatDolbyVision}) {
		t.Fatalf("unsupported filename fallback facts = %#v", facts)
	}
}

func TestHDRFromMediaDetectsDolbyVisionHDR10PlusCompatibility(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","HDR_Format":"Dolby Vision","HDR_Format_String":"Dolby Vision, Version 1.0, Profile 8.1, dvhe.08.06, BL+RPU, no metadata compression, HDR10 compatible / SMPTE ST 2094 App 4, Version 1, HDR10+ Profile B compatible"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "DV HDR10+" {
		t.Fatalf("expected Dolby Vision HDR10+ compatibility to normalize to DV HDR10+, got %q", got)
	}
}

func TestHDRFromMediaDetectsDolbyVisionOnly(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","HDR_Format_String":"Dolby Vision, Version 1.0, Profile 5"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "DV" {
		t.Fatalf("expected Dolby Vision metadata to normalize to DV, got %q", got)
	}
	if facts := hdrFactsFromMedia(doc, nil, preparationstate.State{}); facts.DolbyVisionProfile != "5" {
		t.Fatalf("expected Dolby Vision profile 5, got %#v", facts)
	}
}

func TestHDRFromMediaDetectsSMPTE2094AsHDR(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","HDR_Format_String":"SMPTE ST 2094 App 4, Version 1"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "HDR" {
		t.Fatalf("expected SMPTE ST 2094 metadata to normalize to HDR, got %q", got)
	}
}

func TestHDRFromMediaDetectsHLGFormat(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","HDR_Format_String":"HLG"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "HLG" {
		t.Fatalf("expected HLG format metadata to normalize to HLG, got %q", got)
	}
}

func TestHDRFromMediaDetectsHLGTransfer(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","transfer_characteristics":"HLG"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "HLG" {
		t.Fatalf("expected HLG transfer metadata to normalize to HLG, got %q", got)
	}
}

func TestHDRFromMediaDetectsBT2020TransferAsWCG(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video","colour_primaries":"BT.2020","transfer_characteristics_Original":"BT.2020 (10-bit)"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	got := hdrFromMedia(doc, nil, preparationstate.State{})
	if got != "WCG" {
		t.Fatalf("expected BT.2020 transfer metadata to normalize to WCG, got %q", got)
	}
}

func TestHDRFromMediaDetectsBT2020PrimariesAsWCG(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(
		`{"media":{"track":[{"@type":"General"},{"@type":"Video","Format":"HEVC","colour_primaries":"BT.2020"}]}}`,
	)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	facts := hdrFactsFromMedia(doc, nil, preparationstate.State{})
	if !slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatWCG}) || facts.Origin != api.HDREvidenceMediaInfo {
		t.Fatalf("expected WCG MediaInfo facts, got %#v", facts)
	}
}

func TestHDRFromMediaFallsBackWhenVideoTrackHasNoUsableFields(t *testing.T) {
	doc, err := loadMediaInfoDocFromJSONPayload(`{"media":{"track":[{"@type":"General"},{"@type":"Video"}]}}`)
	if err != nil {
		t.Fatalf("parse mediainfo: %v", err)
	}

	facts := hdrFactsFromMedia(doc, nil, preparationstate.State{
		SourcePath: "Example.Release.2026.DV.HDR10+.2160p.WEB-DL.H.265-GRP.mkv",
	})
	if facts.Origin != api.HDREvidenceContentFilename || facts.Status != api.HDREvidencePartial ||
		!slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatDolbyVision, api.HDRFormatHDR10Plus}) {
		t.Fatalf("expected filename fallback facts, got %#v", facts)
	}
}

func TestHDRFromMediaPrefersBDInfoOverFilenameHDR(t *testing.T) {
	got := hdrFromMedia(mediaInfoDoc{}, &discparse.BDInfo{
		Video: []discparse.BDVideo{
			{HDRDV: "HDR10+"},
			{HDRDV: "Dolby Vision"},
		},
	}, preparationstate.State{
		SourcePath: "Movie.2026.HDR.2160p.BluRay-GRP",
	})
	if got != "DV HDR10+" {
		t.Fatalf("expected BDInfo HDR precedence, got %q", got)
	}
}

func TestHDRFromMediaPreservesCombinedBDInfoDVAndHDR10Plus(t *testing.T) {
	facts := hdrFactsFromMedia(mediaInfoDoc{}, &discparse.BDInfo{
		Video: []discparse.BDVideo{{
			HDRDV:   "Dolby Vision / HDR10+",
			Profile: "Profile 8.1",
		}},
	}, preparationstate.State{})
	if facts.DolbyVisionProfile != "8.1" ||
		!slices.Equal(facts.Formats, []api.HDRFormat{api.HDRFormatDolbyVision, api.HDRFormatHDR10Plus}) {
		t.Fatalf("unexpected combined BDInfo facts: %#v", facts)
	}
}

func TestFilenameHDRFromMetaNormalizesSafeTokens(t *testing.T) {
	tests := []struct {
		name string
		meta preparationstate.State
		want string
	}{
		{
			name: "dot bracket space tokens",
			meta: preparationstate.State{SourcePath: "Movie.2026.[DV].HDR10+.HLG.2160p.WEB-DL.H.265-GRP.mkv"},
			want: "DV HDR10+ HLG",
		},
		{
			name: "underscore separator",
			meta: preparationstate.State{SourcePath: "Movie_2026_HDR_2160p_WEB-DL_H265-GRP.mkv"},
			want: "HDR",
		},
		{
			name: "hyphen separator",
			meta: preparationstate.State{SourcePath: "Movie-2026-HDR10-2160p-WEB-DL-H265-GRP.mkv"},
			want: "HDR",
		},
		{
			name: "source path tokens win over stale parsed release tokens",
			meta: preparationstate.State{
				SourcePath: "Movie.2026.DV.HDR10+.2160p.WEB-DL.H265-GRP.mkv",
				Release:    api.ReleaseInfo{HDR: []string{"HDR"}},
			},
			want: "DV HDR10+",
		},
		{
			name: "parsed release tokens fallback when source path has no hdr",
			meta: preparationstate.State{Release: api.ReleaseInfo{HDR: []string{"DV", "HDR10+", "SDR"}}},
			want: "DV HDR10+",
		},
		{
			name: "sdr token ignored",
			meta: preparationstate.State{SourcePath: "Movie.2026.SDR.2160p.WEB-DL.H.265-GRP.mkv"},
			want: "",
		},
		{
			name: "hdrip source ignored",
			meta: preparationstate.State{SourcePath: "Movie.2026.1080p.HDRip.H.264-GRP.mkv"},
			want: "",
		},
		{
			name: "group suffix ignored",
			meta: preparationstate.State{SourcePath: "Movie.2026.2160p.WEB-DL.H.265-GRP-HDR.mkv"},
			want: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := filenameHDRFromMeta(tt.meta)
			if got != tt.want {
				t.Fatalf("expected filename HDR %q, got %q", tt.want, got)
			}
		})
	}
}

func TestSourceAndTypeInfersRemuxWhenReleaseTypeMissing(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Movie.2026.1080p.BluRay.REMUX.AVC.DTS-HD.MA.5.1-GRP.mkv",
		Release: api.ReleaseInfo{
			Source: "BluRay",
		},
	}, mediaInfoDoc{})

	if source != "BluRay" {
		t.Fatalf("expected BluRay source, got %q", source)
	}
	if typeValue != "REMUX" {
		t.Fatalf("expected REMUX type, got %q", typeValue)
	}
}

func TestSourceAndTypeFinalizesBDRemuxAsBluRayRemux(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Example.Show.S01.2026.BDRemux.1080p",
		Release:    api.ReleaseInfo{},
	}, mediaInfoDoc{})

	if source != "BluRay" {
		t.Fatalf("expected BluRay source, got %q", source)
	}
	if typeValue != "REMUX" {
		t.Fatalf("expected REMUX type, got %q", typeValue)
	}
}

// The parser retains the rls-native "BDRiP" source spelling; media-fact
// derivation must finalize the non-canonical value as BluRay.
func TestSourceAndTypeFinalizesBDRipAsBluRayEncode(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Example.Show.S01.2026.BDRip.1080p.x265-GRP",
		Release: api.ReleaseInfo{
			Source: "BDRiP",
			Type:   "ENCODE",
		},
	}, mediaInfoDoc{})

	if source != "BluRay" {
		t.Fatalf("expected BluRay source, got %q", source)
	}
	if typeValue != "ENCODE" {
		t.Fatalf("expected ENCODE type, got %q", typeValue)
	}
}

// Unknown type remains missing until Input receives an explicit correction.
func TestSourceAndTypePreservesMissingTypeForUnknownRelease(t *testing.T) {
	_, typeValue := sourceAndType(preparationstate.State{
		SourcePath: "Some.Unknown.Movie.2026-GRP.mkv",
		Release:    api.ReleaseInfo{},
	}, mediaInfoDoc{})

	if typeValue != "" {
		t.Fatalf("expected missing type for unknown release, got %q", typeValue)
	}
}

func TestSourceAndTypeEncodeDefaultNotAppliedForDiscs(t *testing.T) {
	for _, discType := range []string{"BDMV", "DVD", "HDDVD"} {
		t.Run(discType, func(t *testing.T) {
			t.Parallel()
			_, typeValue := sourceAndType(preparationstate.State{
				DiscType:   discType,
				SourcePath: "/media/disc",
				Release:    api.ReleaseInfo{},
			}, mediaInfoDoc{})
			if typeValue != "DISC" {
				t.Fatalf("disc type %q should default to DISC, got %q", discType, typeValue)
			}
		})
	}
}

func TestSourceAndTypeDefaultsDiscSourceForBDMV(t *testing.T) {
	source, typeValue := sourceAndType(preparationstate.State{
		DiscType:   "BDMV",
		SourcePath: "/media/disc",
		Release:    api.ReleaseInfo{},
	}, mediaInfoDoc{})

	if typeValue != "DISC" {
		t.Fatalf("expected DISC type for BDMV, got %q", typeValue)
	}
	if source != "Blu-ray" {
		t.Fatalf("expected Blu-ray source for BDMV DISC, got %q", source)
	}
}

func TestSourceAndTypePreservesPreRetailSourceForLTValidation(t *testing.T) {
	t.Parallel()

	dvdscrPath := filepath.Join(t.TempDir(), "Example.Movie.2026.DVDSCR.x264-GRP.mkv")
	dvdscrRelease := ParseReleaseInfo(dvdscrPath)
	source, typeValue := sourceAndType(preparationstate.State{
		SourcePath: dvdscrPath,
		Release:    dvdscrRelease,
	}, mediaInfoDoc{})
	if source != "DVDSCR" {
		t.Fatalf("expected DVDSCR source to be preserved, got %q", source)
	}
	if !slices.Contains(unit3d.NormalizeRuleValues([]string{source, typeValue}), "dvdscr") {
		t.Fatalf("expected normalized rule values to contain dvdscr, got source=%q type=%q", source, typeValue)
	}

	policy := ltimpl.ValidationPolicy()
	subject := api.NewTrackerValidationSubject(api.UploadSubject{
		Source:  source,
		Type:    typeValue,
		Release: dvdscrRelease,
	}, "LT")
	failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
	if err != nil {
		t.Fatalf("LT validation for DVDSCR failed: %v", err)
	}
	if !slices.ContainsFunc(failures, func(failure api.RuleFailure) bool {
		return failure.Rule == "lt_prohibited_source" && failure.Disposition == api.RuleDispositionStrict
	}) {
		t.Fatalf("expected strict lt_prohibited_source for DVDSCR, got %+v", failures)
	}

	dvdPath := filepath.Join(t.TempDir(), "Example.Movie.2026.DVDRip.x264-GRP.mkv")
	dvdRelease := ParseReleaseInfo(dvdPath)
	dvdSource, dvdType := sourceAndType(preparationstate.State{
		SourcePath: dvdPath,
		Release:    dvdRelease,
	}, mediaInfoDoc{})
	if dvdSource != "DVD" || dvdType != "ENCODE" {
		t.Fatalf("expected legitimate DVDRip to finalize as DVD/ENCODE, got source=%q type=%q", dvdSource, dvdType)
	}
	dvdSubject := api.NewTrackerValidationSubject(api.UploadSubject{
		Source:  dvdSource,
		Type:    dvdType,
		Release: dvdRelease,
	}, "LT")
	dvdFailures, err := policy.Check(t.Context(), dvdSubject, api.NopLogger{})
	if err != nil {
		t.Fatalf("LT validation for DVDRip failed: %v", err)
	}
	if slices.ContainsFunc(dvdFailures, func(failure api.RuleFailure) bool {
		return failure.Rule == "lt_prohibited_source"
	}) {
		t.Fatalf("did not expect lt_prohibited_source for DVDRip, got %+v", dvdFailures)
	}

	dvdscrState := preparationstate.State{
		SourcePath: dvdscrPath,
		Release:    dvdscrRelease,
		Source:     source,
		Type:       typeValue,
	}
	RebuildReleaseName(&dvdscrState, api.NopLogger{})
	if dvdscrState.ResolvedNaming.Source != "DVDSCR" || dvdscrState.ResolvedNaming.Type != "ENCODE" {
		t.Fatalf("expected RebuildReleaseName ResolvedNaming DVDSCR/ENCODE, got %q/%q",
			dvdscrState.ResolvedNaming.Source, dvdscrState.ResolvedNaming.Type)
	}
	rebuiltSubject := api.NewTrackerValidationSubject(api.UploadSubject{
		Source:  dvdscrState.ResolvedNaming.Source,
		Type:    dvdscrState.ResolvedNaming.Type,
		Release: dvdscrRelease,
	}, "LT")
	rebuiltFailures, err := policy.Check(t.Context(), rebuiltSubject, api.NopLogger{})
	if err != nil {
		t.Fatalf("LT validation for rebuilt DVDSCR failed: %v", err)
	}
	if !slices.ContainsFunc(rebuiltFailures, func(failure api.RuleFailure) bool {
		return failure.Rule == "lt_prohibited_source" && failure.Disposition == api.RuleDispositionStrict
	}) {
		t.Fatalf("expected strict lt_prohibited_source for rebuilt DVDSCR, got %+v", rebuiltFailures)
	}

	webScrPath := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p.WEB-Scr-GRP.mkv")
	webScrRelease := ParseReleaseInfo(webScrPath)
	webScrSource, webScrType := sourceAndType(preparationstate.State{
		SourcePath: webScrPath,
		Release:    webScrRelease,
	}, mediaInfoDoc{})
	if webScrSource != "WEBSCR" {
		t.Fatalf("expected WEB-Scr to preserve WEBSCR source, got source=%q type=%q", webScrSource, webScrType)
	}
	webScrState := preparationstate.State{
		SourcePath: webScrPath,
		Release:    webScrRelease,
		Source:     webScrSource,
		Type:       webScrType,
	}
	RebuildReleaseName(&webScrState, api.NopLogger{})
	if webScrState.ResolvedNaming.Source != "WEBSCR" {
		t.Fatalf("expected RebuildReleaseName ResolvedNaming.Source WEBSCR, got %q (type=%q)",
			webScrState.ResolvedNaming.Source, webScrState.ResolvedNaming.Type)
	}
	webScrSubject := api.NewTrackerValidationSubject(api.UploadSubject{
		Source:  webScrState.ResolvedNaming.Source,
		Type:    webScrState.ResolvedNaming.Type,
		Release: webScrRelease,
	}, "LT")
	webScrFailures, err := policy.Check(t.Context(), webScrSubject, api.NopLogger{})
	if err != nil {
		t.Fatalf("LT validation for WEB-Scr failed: %v", err)
	}
	if !slices.ContainsFunc(webScrFailures, func(failure api.RuleFailure) bool {
		return failure.Rule == "lt_prohibited_source" && failure.Disposition == api.RuleDispositionStrict
	}) {
		t.Fatalf("expected strict lt_prohibited_source for WEB-Scr, got %+v", webScrFailures)
	}

	webDLPath := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p.WEB-DL-GRP.mkv")
	webDLRelease := ParseReleaseInfo(webDLPath)
	webDLSource, webDLType := sourceAndType(preparationstate.State{
		SourcePath: webDLPath,
		Release:    webDLRelease,
	}, mediaInfoDoc{})
	if webDLSource != "Web" || webDLType != "WEBDL" {
		t.Fatalf("expected legitimate WEB-DL to finalize as Web/WEBDL, got source=%q type=%q", webDLSource, webDLType)
	}
	webDLSubject := api.NewTrackerValidationSubject(api.UploadSubject{
		Source:  webDLSource,
		Type:    webDLType,
		Release: webDLRelease,
	}, "LT")
	webDLFailures, err := policy.Check(t.Context(), webDLSubject, api.NopLogger{})
	if err != nil {
		t.Fatalf("LT validation for WEB-DL failed: %v", err)
	}
	if slices.ContainsFunc(webDLFailures, func(failure api.RuleFailure) bool {
		return failure.Rule == "lt_prohibited_source"
	}) {
		t.Fatalf("did not expect lt_prohibited_source for WEB-DL, got %+v", webDLFailures)
	}
}

// Python get_uhd() does NOT include WEBRIP in the 2160p→UHD check.
// Verify that a 2160p WEBRIP does not produce a UHD flag.
func TestUHDFromMetaWEBRIP2160pNotUHD(t *testing.T) {
	meta := preparationstate.State{
		Type: "WEBRIP",
		Release: api.ReleaseInfo{
			Resolution: "2160p",
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "" {
		t.Fatalf("expected no UHD for WEBRIP 2160p, got %q", uhd)
	}
}

func TestUHDFromMetaWEBDL2160pNotUHD(t *testing.T) {
	meta := preparationstate.State{
		Type: "WEBDL",
		Release: api.ReleaseInfo{
			Resolution: "2160p",
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "" {
		t.Fatalf("expected no UHD for WEBDL 2160p, got %q", uhd)
	}
}

func TestUHDFromMetaBareWebEncode2160pNotUHD(t *testing.T) {
	meta := preparationstate.State{
		Type:   "ENCODE",
		Source: "WEB",
		Release: api.ReleaseInfo{
			Resolution: "2160p",
			Source:     "WEB",
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "" {
		t.Fatalf("expected no UHD for WEB ENCODE 2160p, got %q", uhd)
	}
}

func TestUHDFromMetaENCODE2160pIsUHD(t *testing.T) {
	meta := preparationstate.State{
		Type: "ENCODE",
		Release: api.ReleaseInfo{
			Resolution: "2160p",
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "UHD" {
		t.Fatalf("expected UHD for ENCODE 2160p, got %q", uhd)
	}
}

func TestUHDFromMetaUHDInPath(t *testing.T) {
	meta := preparationstate.State{
		Type:       "WEBRIP",
		SourcePath: "/media/Movie.2160p.UHD.WEBRip-GRP.mkv",
		Release: api.ReleaseInfo{
			Resolution: "2160p",
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "UHD" {
		t.Fatalf("expected UHD when path contains UHD, got %q", uhd)
	}
}

func TestUHDFromMetaUltraHDReleaseOther(t *testing.T) {
	meta := preparationstate.State{
		Release: api.ReleaseInfo{
			Other: []string{"Ultra HD"},
		},
	}
	if uhd := uhdFromMeta(meta); uhd != "UHD" {
		t.Fatalf("expected UHD when release other contains Ultra HD, got %q", uhd)
	}
}

func TestAudioFromMediaAddsDualAudioForEnglishAndOriginalLanguage(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"en","StreamOrder":"1"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"ja","StreamOrder":"2"}]}}`)
	meta := preparationstate.State{
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}
	audio, channels, commentary := audioFromMedia(meta, doc, nil)
	if audio != "Dual-Audio DD 5.1" {
		t.Fatalf("expected Dual-Audio DD 5.1, got %q", audio)
	}
	if channels != "5.1" || commentary {
		t.Fatalf("expected 5.1 with no commentary, got channels=%q commentary=%t", channels, commentary)
	}
	meta.ProviderMetadata.TMDB.OriginalLanguage = "gaa"
	doc.Media.Track[2]["Language"] = ""
	doc.Media.Track[2]["Language_String"] = "Ga"
	if audio, _, _ := audioFromMedia(meta, doc, nil); audio != "Dual-Audio DD 5.1" {
		t.Fatalf("human-name ingress lost original Ga audio: %q", audio)
	}
	meta.ProviderMetadata.TMDB.OriginalLanguage = "en"
	doc.Media.Track[1]["Language"], doc.Media.Track[2]["Language"] = "en-US", "en-GB"
	if audio, _, _ := audioFromMedia(meta, doc, nil); audio != "DD 5.1" {
		t.Fatalf("English variants invented Dual-Audio: %q", audio)
	}
}

func TestAudioFromMediaSkipsCommentaryTitleVariantsForDualAudio(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"MLP FBA","Format_AdditionalFeatures":"16-ch","Channels":"8","ChannelLayout":"L R C LFE Ls Rs Lb Rb","Language":"en","StreamOrder":"1"},{"@type":"Audio","Format":"AC-3","Channels":"2","ChannelLayout":"L R","Language":"ja","StreamOrder":"2","Title_String":"Director Commentary"}]}}`)
	meta := preparationstate.State{
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}

	audio, channels, commentary := audioFromMedia(meta, doc, nil)
	if audio != "Dubbed TrueHD 7.1 Atmos" {
		t.Fatalf("expected commentary track to be ignored for dual-audio prefix, got %q", audio)
	}
	if channels != "7.1" || !commentary {
		t.Fatalf("expected 7.1 with commentary detected, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestAudioFromMediaSkipsCompatibilityTitleStringForPrimaryAudio(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"2","ChannelLayout":"L R","StreamOrder":"0","Title_String":"Compatibility Track"},{"@type":"Audio","Format":"MLP FBA","Format_AdditionalFeatures":"16-ch","Channels":"8","ChannelLayout":"L R C LFE Ls Rs Lb Rb","StreamOrder":"1"}]}}`)

	audio, channels, commentary := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "TrueHD 7.1 Atmos" {
		t.Fatalf("expected compatibility Title_String track to be ignored for primary audio, got %q", audio)
	}
	if channels != "7.1" || commentary {
		t.Fatalf("expected 7.1 with no commentary, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestAudioFromMediaSkipsCommentaryTitleStringForPrimaryAudio(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"2","ChannelLayout":"L R","StreamOrder":"0","Title_String":"Director Commentary"},{"@type":"Audio","Format":"MLP FBA","Format_AdditionalFeatures":"16-ch","Channels":"8","ChannelLayout":"L R C LFE Ls Rs Lb Rb","StreamOrder":"1"}]}}`)

	audio, channels, commentary := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "TrueHD 7.1 Atmos" {
		t.Fatalf("expected commentary Title_String track to be ignored for primary audio, got %q", audio)
	}
	if channels != "7.1" || !commentary {
		t.Fatalf("expected 7.1 with commentary detected, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestAudioFromMediaDetectsAuro3DFromPrimaryAudioTitle(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"2","ChannelLayout":"L R","StreamOrder":"0","Title_String":"Compatibility Track"},{"@type":"Audio","Format":"DTS","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1","Title_String":"Auro3D"}]}}`)

	audio, channels, commentary := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "DTS 5.1 Auro3D" {
		t.Fatalf("expected selected primary audio title to drive Auro3D marker, got %q", audio)
	}
	if channels != "5.1" || commentary {
		t.Fatalf("expected 5.1 with no commentary, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestAudioFromMediaAddsDubbedWhenOnlyEnglishTrackPresent(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"en","StreamOrder":"1"}]}}`)
	meta := preparationstate.State{
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}
	audio, _, _ := audioFromMedia(meta, doc, nil)
	if audio != "Dubbed DD 5.1" {
		t.Fatalf("expected Dubbed DD 5.1, got %q", audio)
	}
}

func TestAudioFromMediaSkipsLanguagePrefixForDiscs(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"en","StreamOrder":"1"},{"@type":"Audio","Format":"AC-3","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","Language":"ja","StreamOrder":"2"}]}}`)
	meta := preparationstate.State{
		DiscType: "BDMV",
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}
	audio, _, _ := audioFromMedia(meta, doc, nil)
	if audio != "DD 5.1" {
		t.Fatalf("expected disc audio to skip Dual-Audio prefix, got %q", audio)
	}
}

func TestApplyAudioLanguagePrefixFiltersCommentaryAndCompatibilityEntries(t *testing.T) {
	meta := preparationstate.State{
		AudioLanguages: []string{"English Commentary", "Compatibility Track", "Japanese"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}

	got := applyAudioLanguagePrefix("DD 5.1", meta)
	if got != "DD 5.1" {
		t.Fatalf("expected commentary and compatibility entries to be ignored, got %q", got)
	}
}

func TestApplyAudioLanguagePrefixReplacesSelectedAudioMarkerIdempotently(t *testing.T) {
	meta := preparationstate.State{
		AudioLanguages: []string{"English"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		},
	}
	if got, want := applyAudioLanguagePrefix("Dubbed DD 5.1", meta), "Dubbed DD 5.1"; got != want {
		t.Fatalf("idempotent audio prefix = %q, want %q", got, want)
	}
	english := "English"
	meta.MetadataOverrides.OriginalLanguage = &english
	if got, want := applyAudioLanguagePrefix("Dubbed DD 5.1", meta), "DD 5.1"; got != want {
		t.Fatalf("overridden audio prefix = %q, want %q", got, want)
	}
}

func TestAudioFromMediaAddsEXFormatSetting(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Format_Settings":"Dolby Surround EX","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`)
	audio, _, _ := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "DD EX 5.1" {
		t.Fatalf("expected DD EX 5.1, got %q", audio)
	}
}

func TestAudioFromMediaDistinguishesLossyAndLosslessCodecs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "ADPCM remains lossy",
			input: `{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"ADPCM","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`,
			want:  "ADPCM 5.1",
		},
		{
			name:  "PCM remains LPCM",
			input: `{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"PCM","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`,
			want:  "LPCM 5.1",
		},
		{
			name:  "DTS lossless extensions include DTS:X",
			input: `{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"DTS","Format_AdditionalFeatures":"XLL X","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`,
			want:  "DTS:X 5.1",
		},
		{
			name:  "DTS lossless extensions without DTS:X",
			input: `{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"DTS","Format_AdditionalFeatures":"XLL","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`,
			want:  "DTS-HD MA 5.1",
		},
		{
			name:  "DTS without lossless extensions",
			input: `{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"DTS","Channels":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`,
			want:  "DTS 5.1",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			audio, channels, commentary := audioFromMedia(preparationstate.State{}, mustParseMediaInfoDoc(test.input), nil)
			if audio != test.want || channels != "5.1" || commentary {
				t.Fatalf("audio=%q channels=%q commentary=%t, want audio=%q channels=5.1 commentary=false", audio, channels, commentary, test.want)
			}
		})
	}
}

func TestAudioFromMediaUsesCodecIDWhenFormatIsGenericAudio(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"Audio","CodecID":"A_VORBIS","Channels":"2","StreamOrder":"1"}]}}`)
	audio, channels, _ := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "VORBIS 2.0" {
		t.Fatalf("expected VORBIS 2.0, got %q", audio)
	}
	if channels != "2.0" {
		t.Fatalf("expected 2.0 channels, got %q", channels)
	}
}

func TestAudioFromMediaKeepsGenericFormatWhenCodecIDUnknown(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"Audio","CodecID":"A_UNKNOWN","Channels":"2","StreamOrder":"1"}]}}`)
	audio, channels, _ := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "Audio 2.0" {
		t.Fatalf("expected Audio 2.0, got %q", audio)
	}
	if channels != "2.0" {
		t.Fatalf("expected 2.0 channels, got %q", channels)
	}
}

func TestAudioFromMediaUsesChannelsOriginalWhenPresent(t *testing.T) {
	doc := mustParseMediaInfoDoc(`{"media":{"track":[{"@type":"General"},{"@type":"Audio","Format":"AC-3","Channels":"8 / 6","Channels_Original":"6","ChannelLayout":"L R C LFE Ls Rs","StreamOrder":"1"}]}}`)
	audio, channels, _ := audioFromMedia(preparationstate.State{}, doc, nil)
	if audio != "DD 5.1" {
		t.Fatalf("expected DD 5.1, got %q", audio)
	}
	if channels != "5.1" {
		t.Fatalf("expected 5.1 channels, got %q", channels)
	}
}

func TestAudioFromMediaNormalizesBDInfoCodec(t *testing.T) {
	audio, channels, commentary := audioFromMedia(preparationstate.State{}, mediaInfoDoc{}, &discparse.BDInfo{
		Audio: []discparse.BDAudio{{
			Codec:    "Dolby TrueHD Audio",
			Channels: "5.1",
		}},
	})

	if audio != "TrueHD 5.1" {
		t.Fatalf("expected normalized BDInfo audio to be TrueHD 5.1, got %q", audio)
	}
	if channels != "5.1" || commentary {
		t.Fatalf("expected channels=5.1 commentary=false, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestAudioFromMediaNormalizesBDInfoCodecWithAtmos(t *testing.T) {
	audio, channels, commentary := audioFromMedia(preparationstate.State{}, mediaInfoDoc{}, &discparse.BDInfo{
		Audio: []discparse.BDAudio{{
			Codec:    "Dolby TrueHD Audio",
			Channels: "7.1",
			Atmos:    "Yes",
		}},
	})

	if audio != "TrueHD 7.1 Atmos" {
		t.Fatalf("expected normalized BDInfo audio to be TrueHD 7.1 Atmos, got %q", audio)
	}
	if channels != "7.1" || commentary {
		t.Fatalf("expected channels=7.1 commentary=false, got channels=%q commentary=%t", channels, commentary)
	}
}

func TestCanonicalAudioLanguagePreservesCompleteScottishGaelicLabel(t *testing.T) {
	t.Parallel()

	if got := canonicalAudioLanguage("gd"); got != "scottish gaelic" {
		t.Fatalf("Scottish Gaelic ISO canonical language = %q", got)
	}
	if got := canonicalAudioLanguage("Scottish Gaelic"); got != "scottish gaelic" {
		t.Fatalf("Scottish Gaelic display canonical language = %q", got)
	}
	if got := languageutil.NormalizeLanguageLabel("mul"); got != "Multiple Languages" {
		t.Fatalf("multiple-language label = %q", got)
	}
}

func TestCanonicalAudioLanguagePreservesEstablishedAliasesAndMultipleLanguages(t *testing.T) {
	t.Parallel()

	for input, want := range map[string]string{
		"nb":                 "norwegian",
		"nob":                "norwegian",
		"cmn":                "chinese",
		"gd":                 "scottish gaelic",
		"Scottish Gaelic":    "scottish gaelic",
		"mul":                "multiple languages",
		"Multiple Languages": "multiple languages",
	} {
		if got := canonicalAudioLanguage(input); got != want {
			t.Fatalf("canonical audio language %q = %q, want %q", input, got, want)
		}
	}
}

// combinedEditionFromMeta keeps historical cleanup and runtime-selection assertions
// independent of the newly separate canonical components.
func combinedEditionFromMeta(meta preparationstate.State, doc mediaInfoDoc) (string, string) {
	parts := editionFromMeta(meta, doc)
	if parts.Set != "" {
		return parts.Set, parts.Repack
	}
	edition := parts.Edition
	if api.EditionDisplayText(parts.EditionDisplay) != "" {
		edition = api.EditionDisplayText(parts.EditionDisplay)
	}
	return strings.Join(strings.Fields(strings.Join([]string{parts.Cut, parts.Presentation, edition}, " ")), " "), parts.Repack
}

func TestDeriveMediaFactsReleaseVersionCorrections(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name      string
		overrides api.ReleaseNameOverrides
		want      string
		manual    bool
	}{
		{name: "automatic", want: "REPACK2"},
		{
			name:      "explicit",
			overrides: api.ReleaseNameOverrides{Repack: new("PROPER")},
			want:      "PROPER",
			manual:    true,
		},
		{
			name:      "clear",
			overrides: api.ReleaseNameOverrides{Repack: new("")},
			manual:    true,
		},
		{
			name:      "edition clear",
			overrides: api.ReleaseNameOverrides{Edition: new("")},
			want:      "REPACK2",
		},
		{
			name:      "explicit wins legacy no edition",
			overrides: api.ReleaseNameOverrides{NoEdition: new(true), Repack: new("PROPER")},
			want:      "PROPER",
			manual:    true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath: "Example.Movie.2026.REPACK2.1080p.WEB-DL.H.264-GRP.mkv",
				Type:       "WEBDL",
				Source:     "Web",
				Tag:        "-GRP",
				Edition:    "Uncut",
				Release: api.ReleaseInfo{
					Category:   "MOVIE",
					Title:      "Example Movie",
					Year:       2026,
					Resolution: "1080p",
					Source:     "Web",
					Type:       "WEBDL",
					Group:      "GRP",
				},
				ReleaseNameOverrides: test.overrides,
			})
			if err != nil {
				t.Fatal(err)
			}
			if meta.Repack != test.want {
				t.Fatalf("repack=%q want %q", meta.Repack, test.want)
			}
			version, ok := meta.GeneratedName.Component(api.NameRoleRepack)
			if !ok || version.Manual != test.manual || version.Present != (test.want != "") || version.Value != test.want {
				t.Fatalf("version=%#v", version)
			}
			if test.want != "" && !strings.Contains(meta.ReleaseName, test.want+" 1080p") {
				t.Fatalf("name=%q", meta.ReleaseName)
			}
			if test.want == "" && strings.Contains(meta.ReleaseName, "REPACK") {
				t.Fatalf("detected version survived clear: %q", meta.ReleaseName)
			}
		})
	}
}

func TestEmptyHardcodedLanguagesClearOrRetainExplicitUnknownIntent(t *testing.T) {
	for _, enabled := range []*bool{nil, new(true), new(false)} {
		languages := []string{}
		input := preparationstate.State{
			SourcePath:        "Example.Movie.2026.HARDSUB-GRP.mkv",
			Release:           api.ReleaseInfo{Title: "Example Movie"},
			MetadataOverrides: api.MetadataOverrides{HardcodedSubs: enabled, HardcodedSubtitleLanguages: &languages},
		}
		svc := newTestService(t, &fakeRepo{}, WithConfig(config.Config{}))
		meta, err := svc.deriveMediaFacts(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		want := enabled != nil && *enabled
		if meta.HardcodedSubs != want || len(meta.HardcodedSubtitleLanguages) != 0 {
			t.Fatalf("empty languages = hardcoded %v languages %v", meta.HardcodedSubs, meta.HardcodedSubtitleLanguages)
		}
	}
}

func TestHardcodedCoverageKeepsBaseLanguageFacts(t *testing.T) {
	languages := []string{"English Forced", "Spanish", "English Full", "Custom Dialect", "English"}
	input := preparationstate.State{MetadataOverrides: api.MetadataOverrides{HardcodedSubtitleLanguages: &languages}}
	if err := applyMetadataOverrides(&input); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(input.HardcodedSubtitleLanguages, []string{"English", "Spanish", "Custom Dialect"}) {
		t.Fatalf("languages=%v", input.HardcodedSubtitleLanguages)
	}
	if len(input.HardcodedSubtitleCoverage) != 5 || input.HardcodedSubtitleCoverage[0].Coverage != api.SubtitleCoverageForced || input.HardcodedSubtitleCoverage[1].Coverage != api.SubtitleCoverageUnspecified || input.HardcodedSubtitleCoverage[2].Coverage != api.SubtitleCoverageFull || input.HardcodedSubtitleCoverage[4].Coverage != api.SubtitleCoverageUnspecified {
		t.Fatalf("coverage=%v", input.HardcodedSubtitleCoverage)
	}
}

func TestHardcodedCoveragePreservesCustomBareNames(t *testing.T) {
	languages := []string{"Custom Dialect Full", "Custom Dialect Forced"}
	input := preparationstate.State{MetadataOverrides: api.MetadataOverrides{HardcodedSubtitleLanguages: &languages}}
	if err := applyMetadataOverrides(&input); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(input.HardcodedSubtitleLanguages, languages) {
		t.Fatalf("custom language names changed: %v", input.HardcodedSubtitleLanguages)
	}
	for _, detail := range input.HardcodedSubtitleCoverage {
		if detail.Coverage != api.SubtitleCoverageUnspecified {
			t.Fatalf("custom language acquired inferred coverage: %#v", detail)
		}
	}
}

func TestDeriveMediaFactsResolutionHeightFloor(t *testing.T) {
	for _, tc := range []struct {
		name       string
		parsed     string
		manual     *string
		width      int
		height     int
		discType   string
		scan       string
		resolution string
	}{
		{name: "dimension fallback", resolution: "720p"},
		{
			name:       "portrait filename retains 1080 tier",
			parsed:     "1080p",
			width:      1080,
			height:     1920,
			resolution: "1080p",
		},
		{
			name:       "portrait manual correction",
			manual:     new("480p"),
			width:      1080,
			height:     1920,
			resolution: "480p",
		},
		{
			name:       "cropped DCI dimension fallback",
			width:      2048,
			height:     864,
			resolution: "1080p",
		},
		{
			name:       "lower filename",
			parsed:     "540p",
			resolution: "720p",
		},
		{
			name:       "higher filename",
			parsed:     "1080p",
			resolution: "1080p",
		},
		{
			name:       "manual correction",
			parsed:     "540p",
			manual:     new("480p"),
			resolution: "480p",
		},
		{
			name:       "explicit interlaced replaces filename scan",
			parsed:     "1080p",
			width:      1920,
			height:     1080,
			scan:       "Interlaced",
			resolution: "1080i",
		},
		{
			name:   "unsupported interlaced clears filename",
			parsed: "720p",
			scan:   "Interlaced",
		},
		{
			name:       "manual correction overrides explicit scan",
			parsed:     "720p",
			manual:     new("720p"),
			scan:       "Interlaced",
			resolution: "720p",
		},
		{
			name:     "unsupported DVD interlaced floor clears filename",
			parsed:   "540i",
			discType: "DVD",
			scan:     "Interlaced",
		},
		{
			name:       "manual DVD correction",
			parsed:     "540i",
			manual:     new("540i"),
			discType:   "DVD",
			scan:       "Interlaced",
			resolution: "540i",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			miPath := filepath.Join(t.TempDir(), "mediainfo.json")
			scan := tc.scan
			if scan == "" {
				scan = "Progressive"
			}
			width, height := tc.width, tc.height
			if width == 0 {
				width, height = 960, 720
			}
			payload := fmt.Sprintf(`{"media":{"track":[{"@type":"Video","Format":"AVC","Width":"%d","Height":"%d","ScanType":"%s"}]}}`, width, height, scan)
			if err := os.WriteFile(miPath, []byte(payload), 0o600); err != nil {
				t.Fatalf("write mediainfo: %v", err)
			}
			svc := NewService(&stubRepo{}, WithConfig(config.Config{}))
			meta, err := svc.deriveMediaFacts(t.Context(), preparationstate.State{
				SourcePath:           filepath.Join(t.TempDir(), "source.mkv"),
				MediaInfoJSONPath:    miPath,
				Release:              api.ReleaseInfo{Title: "Example Film", Resolution: tc.parsed},
				ReleaseNameOverrides: api.ReleaseNameOverrides{Resolution: tc.manual},
				DiscType:             tc.discType,
			})
			if err != nil {
				t.Fatalf("derive media facts: %v", err)
			}
			if meta.Release.Resolution != tc.resolution || meta.ResolvedNaming.Resolution != tc.resolution {
				t.Fatalf("resolution=%q resolved=%q, want %q", meta.Release.Resolution, meta.ResolvedNaming.Resolution, tc.resolution)
			}
			if tc.discType == "" && tc.parsed != "" && tc.parsed != tc.resolution && strings.Contains(meta.ReleaseName, tc.parsed) {
				t.Fatalf("release name %q retains stale resolution %q", meta.ReleaseName, tc.parsed)
			}
			if tc.discType == "" && !strings.Contains(meta.ReleaseName, tc.resolution) {
				t.Fatalf("release name %q lacks %q", meta.ReleaseName, tc.resolution)
			}
		})
	}
}

func TestSpokenLanguageAudioMarkersRespectSoundtrackOrigins(t *testing.T) {
	for _, tc := range []struct {
		name       string
		tracks     []api.MediaTrackFacts
		want       string
		incomplete bool
	}{
		{"English original despite scalar Japanese", []api.MediaTrackFacts{{Languages: []string{"English"}, AudioOrigin: api.TrackAudioOriginal}}, "DD 5.1", false},
		{"listed English remains a confirmed dub", []api.MediaTrackFacts{{Languages: []string{"French"}, AudioOrigin: api.TrackAudioOriginal}, {Languages: []string{"English"}, AudioOrigin: api.TrackAudioDubbed}}, "Dual-Audio DD 5.1", false},
		{"listed English dub alone", []api.MediaTrackFacts{{Languages: []string{"English"}, AudioOrigin: api.TrackAudioDubbed}}, "Dubbed DD 5.1", false},
		{"non-English original and confirmed dub", []api.MediaTrackFacts{{Languages: []string{"French"}, AudioOrigin: api.TrackAudioOriginal}, {Languages: []string{"German"}, AudioOrigin: api.TrackAudioDubbed}}, "Dual-Audio DD 5.1", false},
		{"English dub with unresolved companion", []api.MediaTrackFacts{{Languages: []string{"French"}, AudioOrigin: api.TrackAudioUnresolved}, {Languages: []string{"English"}, AudioOrigin: api.TrackAudioDubbed}}, "DD 5.1", false},
		{"English dub with incomplete coverage", []api.MediaTrackFacts{{Languages: []string{"English"}, AudioOrigin: api.TrackAudioDubbed}}, "DD 5.1", true},
		{"positive original survives incomplete coverage", []api.MediaTrackFacts{{Languages: []string{"French"}, AudioOrigin: api.TrackAudioOriginal}, {Languages: []string{"English"}, AudioOrigin: api.TrackAudioDubbed}}, "Dual-Audio DD 5.1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := preparationstate.State{ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{OriginalLanguage: "ja", SpokenLanguages: []string{"en", "fr"}}}, TrackCoverageComplete: !tc.incomplete}
			for _, track := range tc.tracks {
				track.Kind, track.Role = api.MediaTrackAudio, api.AudioRoleProgramme
				meta.MediaTracks = append(meta.MediaTracks, track)
				meta.AudioLanguages = append(meta.AudioLanguages, track.Languages...)
			}
			if got := applyAudioLanguagePrefix("Dual-Audio DD 5.1", meta); got != tc.want {
				t.Fatalf("audio marker = %q, want %q", got, tc.want)
			}
		})
	}
}
