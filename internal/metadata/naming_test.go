// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestBuildReleaseNameMovieWebDL(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Example Movie",
		Year:        2026,
		Resolution:  "2160p",
		Service:     "NF",
		Audio:       "DD+5.1",
		HDR:         "HDR",
		VideoEncode: "H.265",
		Tag:         "-GRP",
	}, api.NopLogger{})

	expectedName := "Example Movie 2026 2160p NF WEB-DL DD+5.1 HDR H.265-GRP"
	if result.Name != expectedName {
		t.Fatalf("expected name %q, got %q", expectedName, result.Name)
	}
	if result.NameNoTag != "Example Movie 2026 2160p NF WEB-DL DD+5.1 HDR H.265" {
		t.Fatalf("expected name without tag, got %q", result.NameNoTag)
	}
	if result.CleanName == "" {
		t.Fatalf("expected clean name")
	}
	if len(result.MissingFields) != 2 {
		t.Fatalf("expected missing fields, got %v", result.MissingFields)
	}
	if result.GeneratedName == nil {
		t.Fatal("expected generated name document")
	}
	if err := result.GeneratedName.Validate(); err != nil {
		t.Fatalf("generated document validation: %v", err)
	}
	if got := result.GeneratedName.Render(); got != (api.ReleaseNameVariant{
		NameNoTag: result.NameNoTag,
		Name:      result.Name,
		CleanName: result.CleanName,
	}) {
		t.Fatalf("generated document rendered %#v, result %#v", got, result)
	}
	if hdr, ok := result.GeneratedName.Component(api.NameRoleHDR); !ok || hdr.Value != "HDR" {
		t.Fatalf("HDR component = %#v, found=%t", hdr, ok)
	}
	if format, ok := result.GeneratedName.Component(api.NameRoleVideoFormat); !ok || format.Value != "WEB-DL" {
		t.Fatalf("video format component = %#v, found=%t", format, ok)
	}
	if encode, ok := result.GeneratedName.Component(api.NameRoleVideoEncode); !ok || encode.Value != "H.265" {
		t.Fatalf("video encode component = %#v, found=%t", encode, ok)
	}
}

func TestMergeGeneratedNameAvailabilityRetainsClearedManualValue(t *testing.T) {
	t.Parallel()

	available := &api.ReleaseNameDocument{Version: api.ReleaseNameDocumentVersionV1, Components: []api.ReleaseNameComponent{
		{
			Role:           api.NameRoleTitle,
			Value:          "Example Release",
			AvailableValue: "Example Release",
			Present:        true,
			Join:           " ",
		},
		{
			Role:           api.NameRoleEdition,
			Value:          "Director's Cut",
			AvailableValue: "Director's Cut",
			Present:        true,
			Join:           " ",
		},
	}}
	document := &api.ReleaseNameDocument{Version: api.ReleaseNameDocumentVersionV1, Components: []api.ReleaseNameComponent{
		{
			Role:           api.NameRoleTitle,
			Value:          "Example Release",
			AvailableValue: "Example Release",
			Present:        true,
			Join:           " ",
		},
		{
			Role:    api.NameRoleEdition,
			Present: false,
			Join:    " ",
		},
	}}
	mergeGeneratedNameAvailability(document, available, &preparationstate.State{ReleaseNameOverrides: api.ReleaseNameOverrides{NoEdition: new(true)}}, api.ReleaseNameRequest{})

	edition, ok := document.Component(api.NameRoleEdition)
	if !ok || edition.AvailableValue != "Director's Cut" || !edition.Manual || edition.Present {
		t.Fatalf("edition component = %#v, found=%t", edition, ok)
	}
}

func TestBuildReleaseNameSeparatesAudioMarkersWithoutTouchingTitle(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Dubbed Story",
		Year:        2026,
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "Dubbed DD+5.1 Dual-Audio",
		VideoEncode: "H.265",
	}, api.NopLogger{})
	if got, want := result.NameNoTag, "Dubbed Story 2026 1080p NF WEB-DL Dubbed DD+5.1 Dual-Audio H.265"; got != want {
		t.Fatalf("NameNoTag = %q, want %q", got, want)
	}
	if title, ok := result.GeneratedName.Component(api.NameRoleTitle); !ok || title.Value != "Dubbed Story" {
		t.Fatalf("title component = %#v, found=%t", title, ok)
	}
	if dubbed, ok := result.GeneratedName.Component(api.NameRoleDubbed); !ok || !dubbed.Present || dubbed.Value != "Dubbed" {
		t.Fatalf("dubbed component = %#v, found=%t", dubbed, ok)
	}
	if dual, ok := result.GeneratedName.Component(api.NameRoleDualAudio); !ok || !dual.Present || dual.Value != "Dual-Audio" {
		t.Fatalf("dual audio component = %#v, found=%t", dual, ok)
	}
	if audio, ok := result.GeneratedName.Component(api.NameRoleAudio); !ok || audio.Value != "DD+5.1" {
		t.Fatalf("audio component = %#v, found=%t", audio, ok)
	}
}

func TestBuildReleaseNamePreservesLeadingDualAudioMarker(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Example Release",
		Year:        2026,
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "Dual-Audio DD+5.1",
		VideoEncode: "H.265",
	}, api.NopLogger{})
	if got, want := result.NameNoTag, "Example Release 2026 1080p NF WEB-DL Dual-Audio DD+5.1 H.265"; got != want {
		t.Fatalf("NameNoTag = %q, want %q", got, want)
	}
	dual, ok := result.GeneratedName.Component(api.NameRoleDualAudio)
	if !ok || !dual.Present || dual.Join != " " {
		t.Fatalf("dual audio component = %#v, found=%t", dual, ok)
	}
}

func TestBuildReleaseNameDoesNotFabricateAbsentDualAudioAvailability(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Example Release",
		Year:        2026,
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "DD+5.1",
		VideoEncode: "H.265",
	}, api.NopLogger{})
	dual, ok := result.GeneratedName.Component(api.NameRoleDualAudio)
	if !ok || dual.Present || dual.Value != "" || dual.AvailableValue != "" {
		t.Fatalf("absent dual audio component = %#v, found=%t", dual, ok)
	}
}

func TestBuildReleaseNameTVDVDRipRetainsSeasonOnlyAndNormalizesWhitespace(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "DVDRIP",
		Title:       "Example\t Show",
		Year:        2026,
		Season:      "S01",
		Episode:     "E02",
		Resolution:  "576p",
		Source:      "DVD",
		Audio:       "DD   2.0",
		VideoEncode: "x264",
	}, api.NopLogger{})
	if got, want := result.NameNoTag, "Example Show S01 576p DVDRip DD 2.0 x264"; got != want {
		t.Fatalf("NameNoTag = %q, want %q", got, want)
	}
	season, ok := result.GeneratedName.Component(api.NameRoleSeason)
	if !ok || season.Value != "S01" {
		t.Fatalf("season component = %#v, found=%t", season, ok)
	}
}

func TestDVDRipNamingHonorsResolutionCorrections(t *testing.T) {
	for _, resolution := range []string{"480p", "576p", ""} {
		t.Run("resolution="+resolution, func(t *testing.T) {
			meta := preparationstate.State{
				Identity:    api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
				Type:        "DVDRIP",
				Source:      "DVD",
				Audio:       "DD 2.0",
				VideoEncode: "x264",
				Release: api.ReleaseInfo{
					Title:      "576p Story",
					Year:       2026,
					Resolution: "480p",
				},
				ReleaseNameOverrides: api.ReleaseNameOverrides{Resolution: &resolution},
			}
			applyReleaseNameValueOverrides(&meta)
			result := BuildReleaseName(releaseNameRequestFromMeta(meta, api.NopLogger{}), api.NopLogger{})
			want := "576p Story 2026 "
			if resolution != "" {
				want += resolution + " "
			}
			want += "DVDRip DD 2.0 x264"
			if result.NameNoTag != want {
				t.Fatalf("corrected name = %q, want %q", result.NameNoTag, want)
			}
		})
	}
}

func TestBuildReleaseNameTVKeepsThreeDIndependentOfSeasonEpisode(t *testing.T) {
	t.Parallel()

	request := api.ReleaseNameRequest{
		Category: "TV",
		Type:     "DISC",
		DiscType: "DVD",
		Title:    "Example Show",
		Year:     2026,
		Season:   "S01",
		Episode:  "E02",
		ThreeD:   "3D",
		Source:   "DVD",
		DVDSize:  "DVD9",
		Audio:    "DD 5.1",
	}
	result := BuildReleaseName(request, api.NopLogger{})
	if got, want := result.NameNoTag, "Example Show S01E02 3D DVD9 DD 5.1"; got != want {
		t.Fatalf("NameNoTag = %q, want %q", got, want)
	}
	season, _ := result.GeneratedName.Component(api.NameRoleSeason)
	episode, _ := result.GeneratedName.Component(api.NameRoleEpisode)
	threeD, _ := result.GeneratedName.Component(api.NameRoleThreeD)
	if len(episode.AttachTo) != 1 || episode.AttachTo[0] != api.NameRoleSeason || len(threeD.AttachTo) != 0 {
		t.Fatalf("attachment layout season=%#v episode=%#v 3D=%#v", season, episode, threeD)
	}

	request.NoSeason = true
	result = BuildReleaseName(request, api.NopLogger{})
	if got, want := result.NameNoTag, "Example Show 3D DVD9 DD 5.1"; got != want {
		t.Fatalf("NameNoTag without season = %q, want %q", got, want)
	}
}

func TestMergeGeneratedNameAvailabilityKeepsPresentAudioMarkerLayout(t *testing.T) {
	t.Parallel()

	base := api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Example Release",
		Year:        2026,
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "Dual-Audio DD+5.1",
		VideoEncode: "H.265",
	}
	automatic := BuildReleaseName(base, api.NopLogger{}).GeneratedName
	overrides := api.ReleaseNameOverrides{NoDual: new(true), DualAudio: new(true)}
	base.Audio = applyAudioOverrides(base.Audio, overrides)
	result := BuildReleaseName(base, api.NopLogger{})
	mergeGeneratedNameAvailability(result.GeneratedName, automatic, &preparationstate.State{ReleaseNameOverrides: overrides}, base)
	if got, want := result.GeneratedName.Render(), (api.ReleaseNameVariant{
		NameNoTag: result.NameNoTag,
		Name:      result.Name,
		CleanName: result.CleanName,
	}); got != want {
		t.Fatalf("rendered document = %#v, result = %#v", got, want)
	}
	dual, _ := result.GeneratedName.Component(api.NameRoleDualAudio)
	if !dual.Present || !dual.Manual || dual.Join != " " {
		t.Fatalf("dual component = %#v", dual)
	}
}

func TestMergeGeneratedNameAvailabilityRetainsOmittedDubbedMarker(t *testing.T) {
	t.Parallel()

	base := api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "WEBDL",
		Title:       "Dubbed Story",
		Year:        2026,
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "Dubbed DD+5.1",
		VideoEncode: "H.265",
	}
	automatic := BuildReleaseName(base, api.NopLogger{}).GeneratedName
	base.Audio = applyAudioOverrides(base.Audio, api.ReleaseNameOverrides{NoDub: new(true)})
	final := BuildReleaseName(base, api.NopLogger{}).GeneratedName
	mergeGeneratedNameAvailability(final, automatic, &preparationstate.State{ReleaseNameOverrides: api.ReleaseNameOverrides{NoDub: new(true)}}, base)

	if got, want := final.Render().NameNoTag, "Dubbed Story 2026 1080p NF WEB-DL DD+5.1 H.265"; got != want {
		t.Fatalf("rendered name = %q, want %q", got, want)
	}
	dubbed, ok := final.Component(api.NameRoleDubbed)
	if !ok || dubbed.Present || !dubbed.Manual || dubbed.AvailableValue != "Dubbed" {
		t.Fatalf("omitted dubbed component = %#v, found=%t", dubbed, ok)
	}
	title, ok := final.Component(api.NameRoleTitle)
	if !ok || title.Value != "Dubbed Story" || title.Manual {
		t.Fatalf("title component = %#v, found=%t", title, ok)
	}
}

func TestMergeGeneratedNameAvailabilityPreservesManualFacts(t *testing.T) {
	t.Parallel()

	document := &api.ReleaseNameDocument{Version: api.ReleaseNameDocumentVersionV1, Components: []api.ReleaseNameComponent{
		{
			Role:    api.NameRoleTitle,
			Value:   "Manual Title",
			Present: true,
		},
		{
			Role:    api.NameRoleYear,
			Value:   "2030",
			Present: true,
		},
		{
			Role:    api.NameRoleEpisodeTitle,
			Value:   "Manual Episode",
			Present: true,
		},
	}}
	mergeGeneratedNameAvailability(document, nil, &preparationstate.State{EffectiveMetadata: api.EffectiveMetadata{
		TitleProvenance: api.FactProvenanceManual,
		YearProvenance:  api.FactProvenanceManual,
	}}, api.ReleaseNameRequest{ManualEpisodeTitle: true})
	for _, role := range []api.ReleaseNameRole{api.NameRoleTitle, api.NameRoleYear, api.NameRoleEpisodeTitle} {
		component, ok := document.Component(role)
		if !ok || !component.Manual {
			t.Fatalf("manual component %q = %#v, found=%t", role, component, ok)
		}
	}
}

func TestCaptureAvailableGeneratedNameRefreshesCurrentFacts(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
		Type:     "ENCODE",
		Source:   "BluRay",
		Edition:  "Current Edition",
		Release: api.ReleaseInfo{
			Category:   "MOVIE",
			Type:       "ENCODE",
			Title:      "Example Release",
			Year:       2026,
			Resolution: "1080p",
			Source:     "BluRay",
		},
		AvailableGeneratedName: &api.ReleaseNameDocument{Version: api.ReleaseNameDocumentVersionV1, Components: []api.ReleaseNameComponent{
			{
				Role:           api.NameRoleEdition,
				Value:          "Stale Edition",
				AvailableValue: "Stale Edition",
				Present:        true,
			},
		}},
	}
	captureAvailableGeneratedName(&meta, api.NopLogger{})

	edition, ok := meta.AvailableGeneratedName.Component(api.NameRoleEdition)
	if !ok || edition.Value != "Current Edition" {
		t.Fatalf("available edition = %#v, found=%t", edition, ok)
	}
}

func TestBuildReleaseNameDVDDiscDoesNotRepeatDVD(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		category string
		title    string
		season   string
		source   string
		size     string
		want     string
	}{
		{
			name:     "PAL movie",
			category: "MOVIE",
			title:    "Example Release",
			source:   "PAL DVD",
			size:     "DVD9",
			want:     "Example Release 2026 PAL DVD9",
		},
		{
			name:     "NTSC TV",
			category: "TV",
			title:    "Example Show",
			season:   "S01",
			source:   "NTSC DVD",
			size:     "DVD5",
			want:     "Example Show 2026 S01 NTSC DVD5",
		},
		{
			name:     "unspecified system",
			category: "MOVIE",
			title:    "Example Release",
			source:   "DVD",
			size:     "DVD9",
			want:     "Example Release 2026 DVD9",
		},
		{
			name:     "PAL movie missing size",
			category: "MOVIE",
			title:    "Example Release",
			source:   "PAL DVD",
			want:     "Example Release 2026 PAL DVD",
		},
		{
			name:     "NTSC TV unknown size",
			category: "TV",
			title:    "Example Show",
			season:   "S01",
			source:   "NTSC DVD",
			size:     "DVD10",
			want:     "Example Show 2026 S01 NTSC DVD DVD10",
		},
		{
			name:     "other movie known size",
			category: "MOVIE",
			title:    "Example Release",
			source:   "Other",
			size:     "DVD5",
			want:     "Example Release 2026 Other DVD5",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			result := BuildReleaseName(api.ReleaseNameRequest{
				Category:   test.category,
				Type:       "DISC",
				Title:      test.title,
				Year:       2026,
				SearchYear: "2026",
				Season:     test.season,
				DiscType:   "DVD",
				Source:     test.source,
				DVDSize:    test.size,
			}, api.NopLogger{})

			if result.NameNoTag != test.want {
				t.Fatalf("name = %q, want %q", result.NameNoTag, test.want)
			}
		})
	}
}

func TestRebuildReleaseNameUsesPreparedDVDCapacityWithoutNameToken(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		SourcePath: "Example Release 2026",
		DiscType:   "DVD",
		SourceSize: dvd5CapacityThreshold + 1,
		Source:     "PAL DVD",
		Type:       "DISC",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Type:     "DISC",
			Title:    "Example Release",
			Year:     2026,
			Source:   "PAL DVD",
		},
	}
	applyDVDCapacity(&meta)
	RebuildReleaseName(&meta, api.NopLogger{})

	const want = "Example Release 2026 PAL DVD9"
	if meta.Release.Size != "DVD9" || meta.ReleaseNameNoTag != want {
		t.Fatalf("size/name = %q/%q, want DVD9/%q", meta.Release.Size, meta.ReleaseNameNoTag, want)
	}
	if meta.GeneratedReleaseNames.IncludeEpisodeTitle.NameNoTag != want || meta.GeneratedReleaseNames.OmitEpisodeTitle.NameNoTag != want {
		t.Fatalf("generated names = %#v, want both %q", meta.GeneratedReleaseNames, want)
	}
}

func TestBuildReleaseNameMovieBareWebEncodeUsesWebDLNaming(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "ENCODE",
		Title:       "Example Movie 2: Migration",
		Year:        2026,
		Resolution:  "2160p",
		Service:     "iT",
		Source:      "WEB",
		Audio:       "DD+ Atmos 5.1",
		HDR:         "HDR10+",
		VideoEncode: "x265",
		Tag:         "-GRP",
	}, api.NopLogger{})

	expectedName := "Example Movie 2: Migration 2026 2160p iT WEB-DL DD+ 5.1 Atmos HDR10+ x265-GRP"
	if result.Name != expectedName {
		t.Fatalf("expected name %q, got %q", expectedName, result.Name)
	}
	if strings.Contains(result.NameNoTag, "UHD") {
		t.Fatalf("expected no UHD in WEB-DL name, got %q", result.NameNoTag)
	}
}

func TestBuildReleaseNameHybridEdition(t *testing.T) {
	for _, webDV := range []bool{false, true} {
		t.Run(fmt.Sprintf("webdv_%t", webDV), func(t *testing.T) {
			result := BuildReleaseName(api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "ENCODE",
				Title:       "Hybrid Cut",
				Year:        2020,
				Edition:     "Hybrid Director",
				WebDV:       webDV,
				Resolution:  "1080p",
				Source:      "BluRay",
				Audio:       "DTS",
				VideoEncode: "x264",
			}, api.NopLogger{})

			expected := "Hybrid Cut 2020 Director Hybrid 1080p BluRay DTS x264"
			if result.NameNoTag != expected {
				t.Fatalf("expected %q, got %q", expected, result.NameNoTag)
			}
		})
	}
}

func TestBuildReleaseNameEncodeFallsBackToVideoCodec(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:   "MOVIE",
		Type:       "ENCODE",
		Title:      "Example Animation",
		Year:       2026,
		Resolution: "1080p",
		Audio:      "VORBIS 2.0",
		VideoCodec: "VP8",
	}, api.NopLogger{})

	expected := "Example Animation 2026 1080p VORBIS 2.0 VP8"
	if result.NameNoTag != expected {
		t.Fatalf("expected %q, got %q", expected, result.NameNoTag)
	}
}

func TestBuildReleaseNameCleanName(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category: "MOVIE",
		Type:     "HDTV",
		Title:    "Bad:Name",
		Year:     2001,
		Source:   "HDTV",
		Audio:    "AAC",
	}, api.NopLogger{})

	if result.CleanName == "" {
		t.Fatalf("expected clean name")
	}
	if result.CleanName == result.Name {
		t.Fatalf("expected clean name to sanitize invalid characters")
	}
}

func TestApplyReleaseNameOverridesKeepsNamingOnlyControls(t *testing.T) {
	base := api.ReleaseNameRequest{
		Category:     "MOVIE",
		Title:        "Example",
		Tag:          "-GROUP",
		Audio:        "DD+5.1",
		Edition:      "Director",
		EpisodeTitle: "Example Episode",
	}
	overrides := api.ReleaseNameOverrides{
		NoTag:          new(true),
		NoEdition:      new(true),
		NoEpisodeTitle: new(true),
		ManualDate:     new("2025-01-01"),
		NoAKA:          new(true),
		Type:           new("REMUX"),
	}
	updated := applyReleaseNameOverrides(base, overrides, api.NopLogger{})
	if updated.Tag != "" {
		t.Fatalf("expected tag cleared, got %q", updated.Tag)
	}
	if updated.Edition != "" {
		t.Fatalf("expected edition cleared, got %q", updated.Edition)
	}
	if updated.EpisodeTitle != "" {
		t.Fatalf("expected episode title cleared, got %q", updated.EpisodeTitle)
	}
	if !updated.ManualDate {
		t.Fatalf("expected manual date naming mode, got manual=%t", updated.ManualDate)
	}
	if !updated.NoAKA {
		t.Fatalf("expected no aka override")
	}
	if updated.Type != "" {
		t.Fatalf("expected value instruction to stay out of the naming request, got type %q", updated.Type)
	}
}

func TestApplyReleaseNameValueOverridesUpdatesCanonicalFacts(t *testing.T) {
	baseState := func() preparationstate.State {
		return preparationstate.State{
			Identity:         api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			Type:             "ENCODE",
			Source:           "Web",
			Service:          "NF",
			ServiceLongName:  "Netflix",
			Region:           "A",
			Edition:          "Extended",
			Distributor:      "Example Distributor",
			Audio:            "DD+ 5.1",
			Tag:              "-GRP",
			EpisodeTitle:     "Parsed Title",
			SeasonInt:        1,
			EpisodeInt:       2,
			SeasonStr:        "S01",
			EpisodeStr:       "E02",
			DailyEpisodeDate: "2026-01-01",
			Release: api.ReleaseInfo{
				Type:       "ENCODE",
				Source:     "Web",
				Resolution: "1080p",
				Region:     "A",
				Year:       2024,
				Group:      "GRP",
				Edition:    []string{"Extended"},
			},
		}
	}
	tests := []struct {
		name      string
		overrides api.ReleaseNameOverrides
		assert    func(*testing.T, preparationstate.State)
	}{
		{
			name:      "type updates media and naming facts",
			overrides: api.ReleaseNameOverrides{Type: new(" REMUX ")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Type != "REMUX" || meta.Release.Type != "REMUX" {
					t.Fatalf("type facts = %q/%q", meta.Type, meta.Release.Type)
				}
			},
		},
		{
			name:      "source updates media and naming facts",
			overrides: api.ReleaseNameOverrides{Source: new("BluRay")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Source != "BluRay" || meta.Release.Source != "BluRay" {
					t.Fatalf("source facts = %q/%q", meta.Source, meta.Release.Source)
				}
			},
		},
		{
			name:      "resolution updates naming facts",
			overrides: api.ReleaseNameOverrides{Resolution: new("2160p")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Release.Resolution != "2160p" {
					t.Fatalf("resolution fact = %q", meta.Release.Resolution)
				}
			},
		},
		{
			name:      "service updates code and long name",
			overrides: api.ReleaseNameOverrides{Service: new("AMZN")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Service != "AMZN" || meta.ServiceLongName != "Amazon Prime" {
					t.Fatalf("service facts = %q/%q", meta.Service, meta.ServiceLongName)
				}
			},
		},
		{
			name:      "unknown service keeps raw value without stale long name",
			overrides: api.ReleaseNameOverrides{Service: new("ZZZZ")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Service != "ZZZZ" || meta.ServiceLongName != "" {
					t.Fatalf("service facts = %q/%q", meta.Service, meta.ServiceLongName)
				}
			},
		},
		{
			name:      "explicit service clear removes both values",
			overrides: api.ReleaseNameOverrides{Service: new("")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Service != "" || meta.ServiceLongName != "" {
					t.Fatalf("service facts = %q/%q", meta.Service, meta.ServiceLongName)
				}
			},
		},
		{
			name:      "region updates media and naming facts",
			overrides: api.ReleaseNameOverrides{Region: new("B")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Region != "B" || meta.Release.Region != "B" {
					t.Fatalf("region facts = %q/%q", meta.Region, meta.Release.Region)
				}
			},
		},
		{
			name:      "edition updates media and naming facts",
			overrides: api.ReleaseNameOverrides{Edition: new("Director's Cut")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Cut != "Director's Cut" || len(meta.Release.Cut) != 1 || meta.Release.Cut[0] != "Director's Cut" || meta.Edition != "" || len(meta.Release.Edition) != 0 {
					t.Fatalf("cut/edition facts = %q/%v / %q/%v", meta.Cut, meta.Release.Cut, meta.Edition, meta.Release.Edition)
				}
			},
		},
		{
			name:      "no edition clears the edition fact",
			overrides: api.ReleaseNameOverrides{Edition: new("Director's Cut"), NoEdition: new(true)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Edition != "" || len(meta.Release.Edition) != 0 {
					t.Fatalf("edition facts = %q/%v", meta.Edition, meta.Release.Edition)
				}
			},
		},
		{
			name:      "manual year updates naming fact",
			overrides: api.ReleaseNameOverrides{ManualYear: new(2025)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Release.Year != 2025 {
					t.Fatalf("year fact = %d", meta.Release.Year)
				}
			},
		},
		{
			name:      "zero manual year clears the derived year",
			overrides: api.ReleaseNameOverrides{ManualYear: new(0)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Release.Year != 0 {
					t.Fatalf("year fact = %d", meta.Release.Year)
				}
			},
		},
		{
			name:      "episode title updates episode fact",
			overrides: api.ReleaseNameOverrides{EpisodeTitle: new("Corrected Title")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.EpisodeTitle != "Corrected Title" {
					t.Fatalf("episode title fact = %q", meta.EpisodeTitle)
				}
			},
		},
		{
			name:      "explicit episode title clear removes the fact",
			overrides: api.ReleaseNameOverrides{EpisodeTitle: new("")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.EpisodeTitle != "" {
					t.Fatalf("episode title fact = %q", meta.EpisodeTitle)
				}
			},
		},
		{
			name:      "no episode title clears the fact",
			overrides: api.ReleaseNameOverrides{NoEpisodeTitle: new(true)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.EpisodeTitle != "" {
					t.Fatalf("episode title fact = %q", meta.EpisodeTitle)
				}
			},
		},
		{
			name:      "no distributor clears the fact",
			overrides: api.ReleaseNameOverrides{NoDistributor: new(true)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Distributor != "" {
					t.Fatalf("distributor fact = %q", meta.Distributor)
				}
			},
		},
		{
			name:      "season and episode tokens update episode facts",
			overrides: api.ReleaseNameOverrides{Season: new("S03"), Episode: new("7")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.SeasonInt != 3 || meta.SeasonStr != "S03" || meta.EpisodeInt != 7 || meta.EpisodeStr != "E07" {
					t.Fatalf("episode facts = %d/%q %d/%q", meta.SeasonInt, meta.SeasonStr, meta.EpisodeInt, meta.EpisodeStr)
				}
			},
		},
		{
			name:      "explicit season and episode clears remove episode facts",
			overrides: api.ReleaseNameOverrides{Season: new(""), Episode: new("")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.SeasonInt != 0 || meta.SeasonStr != "" || meta.EpisodeInt != 0 || meta.EpisodeStr != "" {
					t.Fatalf("episode facts = %d/%q %d/%q", meta.SeasonInt, meta.SeasonStr, meta.EpisodeInt, meta.EpisodeStr)
				}
			},
		},
		{
			name:      "manual date updates the daily date fact",
			overrides: api.ReleaseNameOverrides{ManualDate: new("2026-02-03")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.DailyEpisodeDate != "2026-02-03" {
					t.Fatalf("daily date fact = %q", meta.DailyEpisodeDate)
				}
			},
		},
		{
			name:      "empty manual date keeps the parsed daily date fact",
			overrides: api.ReleaseNameOverrides{ManualDate: new("")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.DailyEpisodeDate != "2026-01-01" {
					t.Fatalf("daily date fact = %q", meta.DailyEpisodeDate)
				}
			},
		},
		{
			name:      "dual audio flag updates the audio fact",
			overrides: api.ReleaseNameOverrides{DualAudio: new(true)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Audio != "DD+ 5.1 Dual-Audio" {
					t.Fatalf("audio fact = %q", meta.Audio)
				}
			},
		},
		{
			name:      "tag updates tag and group facts",
			overrides: api.ReleaseNameOverrides{Tag: new("OTHER")},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Tag != "-OTHER" || meta.Release.Group != "OTHER" {
					t.Fatalf("tag facts = %q/%q", meta.Tag, meta.Release.Group)
				}
			},
		},
		{
			name:      "no tag clears tag and group facts",
			overrides: api.ReleaseNameOverrides{NoTag: new(true)},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.Tag != "" || meta.Release.Group != "" {
					t.Fatalf("tag facts = %q/%q", meta.Tag, meta.Release.Group)
				}
			},
		},
		{
			name: "naming-only suppression flags keep canonical facts",
			overrides: api.ReleaseNameOverrides{
				NoSeason: new(true),
				NoYear:   new(true),
				NoAKA:    new(true),
			},
			assert: func(t *testing.T, meta preparationstate.State) {
				if meta.SeasonInt != 1 || meta.EpisodeInt != 2 || meta.Release.Year != 2024 {
					t.Fatalf("facts changed by naming-only flags: %d/%d year=%d", meta.SeasonInt, meta.EpisodeInt, meta.Release.Year)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			meta := baseState()
			meta.ReleaseNameOverrides = tc.overrides
			applyReleaseNameValueOverrides(&meta)
			tc.assert(t, meta)
		})
	}
}

func TestFullDiscNamesKeepOnlyExplicitAudioMarkers(t *testing.T) {
	t.Parallel()
	const marked, clean = "Dubbed DD 5.1 Dual-Audio", "DD 5.1"
	for _, test := range []struct {
		name, releaseType, discType, want string
		overrides                         api.ReleaseNameOverrides
	}{
		{
			name:        "canonical disc",
			releaseType: "DISC",
			want:        clean,
		},
		{
			name:        "labelled disc",
			releaseType: "DISC",
			discType:    "BDMV",
			want:        clean,
		},
		{
			name:        "manual disc type",
			releaseType: "ENCODE",
			overrides:   api.ReleaseNameOverrides{Type: new("DISC")},
			want:        clean,
		},
		{
			name:        "explicit dual audio",
			releaseType: "DISC",
			discType:    "BDMV",
			overrides:   api.ReleaseNameOverrides{DualAudio: new(true)},
			want:        "DD 5.1 Dual-Audio",
		},
		{
			name:        "disc-sourced remux",
			releaseType: "REMUX",
			discType:    "BDMV",
			want:        marked,
		},
		{
			name:        "encode",
			releaseType: "ENCODE",
			want:        marked,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			meta := preparationstate.State{
				Type:                 test.releaseType,
				DiscType:             test.discType,
				Audio:                marked,
				ReleaseNameOverrides: test.overrides,
			}
			applyReleaseNameValueOverrides(&meta)
			if got := releaseNameRequestFromMeta(meta, api.NopLogger{}).Audio; got != test.want {
				t.Fatalf("name audio = %q, want %q", got, test.want)
			}
			// Tracker payload tags still read the markers from the prepared fact.
			if meta.Audio != marked {
				t.Fatalf("audio fact = %q, want %q", meta.Audio, marked)
			}
		})
	}
}

func TestApplyReleaseNameValueOverridesIgnoresManualYearForTV(t *testing.T) {
	for _, manualYear := range []int{0, 2030} {
		t.Run(strconv.Itoa(manualYear), func(t *testing.T) {
			meta := preparationstate.State{
				Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 123},
				Release:              api.ReleaseInfo{Year: 2024},
				ProviderMetadata:     api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{TVDBID: 123, Name: "Example Series"}},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(manualYear)},
			}
			applyReleaseNameValueOverrides(&meta)
			if meta.Release.Year != 2024 {
				t.Fatalf("TV manual year changed canonical release year to %d", meta.Release.Year)
			}
		})
	}
}

func TestValidateReleaseNameFactInstructions(t *testing.T) {
	valid := []api.ReleaseNameOverrides{
		{},
		{
			Season:     new(""),
			Episode:    new(""),
			ManualDate: new(""),
		},
		{Season: new("05"), Episode: new("07")},
		{Season: new("5"), Episode: new("5")},
		{Season: new("S123")},
		{Season: new("0"), Episode: new("5")},
		{Season: new("S05"), Episode: new("E07")},
		{Season: new("S00"), Episode: new("E01")},
		{Season: new("s05"), Episode: new("e7")},
		{Season: new("99"), Episode: new("999")},
		{Season: new("2026"), Episode: new("03")},
		{Season: new("S2026"), Episode: new("E03")},
		{ManualDate: new("2026-02-03")},
	}
	for _, overrides := range valid {
		if err := validateReleaseNameFactInstructions(overrides); err != nil {
			t.Fatalf("expected valid instructions %#v, got %v", overrides, err)
		}
	}

	invalid := []api.ReleaseNameOverrides{
		{Season: new("S01E05")},
		{Season: new("S01-S02")},
		{Season: new("1x05")},
		{Season: new("10000")},
		{Season: new("abc")},
		{Season: new("S")},
		{Season: new("-1")},
		{Season: new("E05")},
		{Episode: new("E01-E03")},
		{Episode: new("E01E02")},
		{Episode: new("0")},
		{Episode: new("E00")},
		{Episode: new("1000")},
		{Episode: new("S05")},
		{ManualDate: new("2026-13-99")},
		{ManualDate: new("yesterday")},
	}
	for _, overrides := range invalid {
		err := validateReleaseNameFactInstructions(overrides)
		if err == nil {
			t.Fatalf("expected invalid instructions %#v to be rejected", overrides)
		}
		if !errors.Is(err, internalerrors.ErrInvalidInput) {
			t.Fatalf("expected typed invalid-input error for %#v, got %v", overrides, err)
		}
	}
}

func TestReleaseNameRequestFromMetaDefaultsToDailyWithoutEpisodeTitle(t *testing.T) {
	meta := preparationstate.State{
		Identity:         api.ExternalIdentity{Category: "TV"},
		Release:          api.ReleaseInfo{Title: "Example Show", Resolution: "1080p"},
		Type:             "WEBDL",
		Source:           "Web",
		Service:          "AMZN",
		Audio:            "AAC 2.0",
		VideoEncode:      "H.264",
		DailyEpisodeDate: "2025-11-10",
		EpisodeTitle:     "Episode Title",
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if !req.ManualDate {
		t.Fatalf("expected daily naming to be enabled by default")
	}
	if req.DailyDate != "2025-11-10" {
		t.Fatalf("expected daily date in request, got %q", req.DailyDate)
	}
	if req.EpisodeTitle != "" {
		t.Fatalf("expected daily episode title omitted, got %q", req.EpisodeTitle)
	}
}

func TestRebuildReleaseNameDeduplicatesAutomaticEpisodeAgainstDisplayedTitles(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "TV", TVDBID: 2},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{TVDBID: 2, NameEnglish: "Signal: The Quiet Sky"},
		},
		Type:         "ENCODE",
		SeasonStr:    "S04",
		EpisodeStr:   "E11",
		EpisodeTitle: "Signal -The Quiet Sky-",
	}
	RebuildReleaseName(&meta, api.NopLogger{})
	if got, want := meta.ReleaseNameNoTag, "Signal: The Quiet Sky S04E11"; got != want {
		t.Fatalf("release name = %q, want %q", got, want)
	}
	meta.ProviderMetadata.TVDB.NameEnglish = "Blue Sky"
	meta.ProviderMetadata.TVDB.Name = "Sora no Ao"
	meta.ProviderMetadata.TVDB.EpisodeNameEnglish = "Sora no Ao"
	for _, test := range []struct {
		name      string
		alternate *string
		noAKA     *bool
		manual    *string
		want      string
	}{
		{name: "visible AKA with explicit false episode omission", want: "Blue Sky AKA Sora no Ao S04E11"},
		{
			name:  "hidden AKA",
			noAKA: new(true),
			want:  "Blue Sky S04E11 Sora no Ao",
		},
		{
			name:      "cleared AKA",
			alternate: new(""),
			want:      "Blue Sky S04E11 Sora no Ao",
		},
		{
			name:      "replaced AKA",
			alternate: new("Morning Blue"),
			want:      "Blue Sky AKA Morning Blue S04E11 Sora no Ao",
		},
		{
			name:   "manual episode",
			manual: new("Sora no Ao"),
			want:   "Blue Sky AKA Sora no Ao S04E11 Sora no Ao",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := meta
			meta.MetadataOverrides.AlternateTitle = test.alternate
			meta.ReleaseNameOverrides.NoAKA = test.noAKA
			meta.ReleaseNameOverrides.EpisodeTitle = test.manual
			meta.ReleaseNameOverrides.NoEpisodeTitle = new(false)
			captureAvailableGeneratedName(&meta, api.NopLogger{})
			RebuildReleaseName(&meta, api.NopLogger{})
			if meta.ReleaseName != test.want || meta.ResolvedNaming.EpisodeTitle != "Sora no Ao" {
				t.Errorf("name=%q episode fact=%q, want %q with resolved episode preserved", meta.ReleaseName, meta.ResolvedNaming.EpisodeTitle, test.want)
			}
			if episode, _ := meta.GeneratedName.Component(api.NameRoleEpisodeTitle); episode.Manual != (test.manual != nil) {
				t.Errorf("episode-title manual flag = %t with explicit episode title %v", episode.Manual, test.manual)
			}
			if variant := meta.GeneratedReleaseNames.IncludeEpisodeTitle.Name; variant != meta.ReleaseName {
				t.Errorf("include variant=%q, want %q", variant, meta.ReleaseName)
			}
			if variant := meta.GeneratedReleaseNames.OmitEpisodeTitle.Name; (variant != meta.ReleaseName) != strings.HasSuffix(test.want, "E11 Sora no Ao") && test.manual == nil {
				t.Errorf("omit variant=%q, include variant=%q", variant, meta.ReleaseName)
			}
		})
	}
}

func TestRebuildReleaseNameFormatsAndOmitsParsedAKA(t *testing.T) {
	for _, test := range []struct {
		marker    string
		alternate *string
		omit      bool
		want      string
	}{
		{marker: "AKA", want: "Blue Sky AKA Sora no Ao 2024 1080p"},
		{marker: "aKa", want: "Blue Sky AKA Sora no Ao 2024 1080p"},
		{marker: "AKA.AKA", want: "Blue Sky AKA AKA Sora no Ao 2024 1080p"},
		{
			marker: "aka",
			omit:   true,
			want:   "Blue Sky 2024 1080p",
		},
		{
			marker:    "AKA",
			alternate: new("Manual Sky"),
			want:      "Blue Sky AKA Manual Sky 2024 1080p",
		},
		{
			marker:    "AKA",
			alternate: new(""),
			want:      "Blue Sky 2024 1080p",
		},
	} {
		parsed := metautil.ParseRelease("Blue.Sky." + test.marker + ".Sora.no.Ao.2024.1080p.BluRay.x264-GRP.mkv")
		meta := preparationstate.State{
			Release: api.ReleaseInfo{
				Title:      parsed.Title,
				Alt:        parsed.Alt,
				Year:       parsed.Year,
				Category:   parsed.Category,
				Resolution: "1080p",
			},
			MetadataOverrides:    api.MetadataOverrides{AlternateTitle: test.alternate},
			ReleaseNameOverrides: api.ReleaseNameOverrides{NoAKA: new(test.omit)},
		}
		RebuildReleaseName(&meta, api.NopLogger{})
		if meta.ReleaseName != test.want {
			t.Errorf("marker %s, omit=%t -> %q, want %q", test.marker, test.omit, meta.ReleaseName, test.want)
		}
	}
}

func TestReleaseNameRequestFromMetaTVPackOmitsSeasonTitle(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "TV",
			TMDBID:   1,
			TVDBID:   2,
		},
		Release: api.ReleaseInfo{
			Title:      "Example Spy Show",
			Resolution: "2160p",
		},
		Type:         "WEBDL",
		Source:       "Web",
		Service:      "MGMP",
		Audio:        "DD+ 5.1",
		VideoEncode:  "H.265",
		SeasonStr:    "S01",
		TVPack:       true,
		EpisodeTitle: "Season 1",
		Tag:          "-XEBEC",
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.EpisodeTitle != "" {
		t.Fatalf("expected tv pack season title omitted from naming request, got %q", req.EpisodeTitle)
	}

	result := BuildReleaseName(req, api.NopLogger{})
	if strings.Contains(result.NameNoTag, "Season 1") {
		t.Fatalf("expected tv pack name to omit season title, got %q", result.NameNoTag)
	}
	if strings.Contains(result.NameNoTag, "2022") {
		t.Fatalf("expected tv pack name to omit ordinary tvdb year, got %q", result.NameNoTag)
	}
	if !containsAll(result.NameNoTag, []string{"Example Spy Show", "S01", "MGMP", "WEB-DL"}) {
		t.Fatalf("expected tv pack name to keep season and service tokens, got %q", result.NameNoTag)
	}
}

func TestBuildReleaseNameGeneratedEpisodeVariants(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:     "TV",
		Type:         "WEBDL",
		Title:        "Example Show",
		Season:       "S01",
		Episode:      "E02",
		EpisodeTitle: "Example Episode",
		Resolution:   "1080p",
		Service:      "EXM",
		Audio:        "AAC 2.0",
		VideoEncode:  "H.264",
		Tag:          "-GRP",
	}, api.NopLogger{})

	included := result.GeneratedVariants.IncludeEpisodeTitle
	omitted := result.GeneratedVariants.OmitEpisodeTitle
	if !strings.Contains(included.Name, "Example Episode") || strings.Contains(omitted.Name, "Example Episode") {
		t.Fatalf("generated episode variants = %#v", result.GeneratedVariants)
	}
	if result.Name != included.Name || included.Name == omitted.Name {
		t.Fatalf("canonical generated variant = %#v", result)
	}
}

func TestBuildReleaseNameManualEpisodeTitleOverridesRemainAuthoritative(t *testing.T) {
	t.Parallel()

	base := api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "WEBDL",
		Title:       "Example Show",
		Season:      "S01",
		Episode:     "E02",
		Resolution:  "1080p",
		Service:     "EXM",
		Audio:       "AAC 2.0",
		VideoEncode: "H.264",
		Tag:         "-GRP",
	}
	for _, test := range []struct {
		name     string
		override string
		want     string
	}{
		{
			name:     "blank",
			override: "",
			want:     "",
		},
		{
			name:     "nonblank",
			override: "Manual Episode",
			want:     "Manual Episode",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request := applyReleaseNameOverrides(
				base,
				api.ReleaseNameOverrides{EpisodeTitle: &test.override},
				api.NopLogger{},
			)
			result := BuildReleaseName(request, api.NopLogger{})
			included := result.GeneratedVariants.IncludeEpisodeTitle.Name
			omitted := result.GeneratedVariants.OmitEpisodeTitle.Name
			if included != omitted {
				t.Fatalf("manual override variants differ: %#v", result.GeneratedVariants)
			}
			if test.want == "" && strings.Contains(included, "Manual Episode") {
				t.Fatalf("blank manual override rendered a title: %q", included)
			}
			if test.want != "" && !strings.Contains(included, test.want) {
				t.Fatalf("manual override missing from %q", included)
			}
		})
	}
}

func TestReleaseNameRequestFromMetaPrefersPreparedEnglishEpisodeTitle(t *testing.T) {
	t.Parallel()

	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "TV", TVDBID: 22},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{
				TVDBID:             22,
				NameEnglish:        "Example Show",
				OriginalLanguage:   "ja",
				EpisodeSeason:      1,
				EpisodeNumber:      2,
				EpisodeName:        "Original Episode",
				EpisodeNameEnglish: "English Episode",
			},
		},
		Release:      api.ReleaseInfo{Title: "Parsed Show"},
		Type:         "WEBDL",
		SeasonInt:    1,
		EpisodeInt:   2,
		SeasonStr:    "S01",
		EpisodeStr:   "E02",
		EpisodeTitle: "Parsed Episode",
	}
	request := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if request.EpisodeTitle != "English Episode" {
		t.Fatalf("episode title = %q, want prepared English title", request.EpisodeTitle)
	}

	meta.ProviderMetadata.TVDB.EpisodeNameEnglish = ""
	request = releaseNameRequestFromMeta(meta, api.NopLogger{})
	if request.EpisodeTitle != "Parsed Episode" {
		t.Fatalf("non-English original replaced parsed title: %q", request.EpisodeTitle)
	}

	meta.ProviderMetadata.TVDB.OriginalLanguage = "en"
	request = releaseNameRequestFromMeta(meta, api.NopLogger{})
	if request.EpisodeTitle != "Original Episode" {
		t.Fatalf("accepted original episode title = %q", request.EpisodeTitle)
	}
}

func TestBuildReleaseNameDailyDateAppearsOnce(t *testing.T) {
	t.Parallel()

	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:     "TV",
		Type:         "WEBDL",
		Title:        "Example Daily Show",
		EpisodeTitle: "2026-07-27",
		DailyDate:    "2026-07-27",
		ManualDate:   true,
		Resolution:   "1080p",
		Service:      "EXM",
		Audio:        "AAC 2.0",
		VideoEncode:  "H.264",
	}, api.NopLogger{})
	if strings.Count(result.Name, "2026-07-27") != 1 {
		t.Fatalf("daily date duplicated in %q", result.Name)
	}
	if result.GeneratedVariants.IncludeEpisodeTitle != result.GeneratedVariants.OmitEpisodeTitle {
		t.Fatalf("daily generated variants differ: %#v", result.GeneratedVariants)
	}
}

func TestReleaseNameRequestFromMetaFallsBackMovieCategory(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Movies\2026 - Example Movie [DVD9.PAL]`,
		DiscType:   "DVD",
		Type:       "DISC",
		Source:     "DVD",
		Release: api.ReleaseInfo{
			Title: "Example Movie",
			Year:  1982,
			Size:  "DVD9",
		},
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.Category != "MOVIE" {
		t.Fatalf("expected MOVIE category fallback, got %q", req.Category)
	}

	result := BuildReleaseName(req, api.NopLogger{})
	if result.NameNoTag == "" {
		t.Fatalf("expected release name to be built")
	}
}

func TestReleaseNameRequestFromMetaIgnoresUnsupportedReleaseCategory(t *testing.T) {
	testCases := []struct {
		category string
	}{
		{"MUSIC"},
		{"AUDIO"},
		{"EBOOK"},
	}

	for _, tc := range testCases {
		t.Run(tc.category, func(t *testing.T) {
			meta := preparationstate.State{
				SourcePath: `D:\Movies\2026 - Example Movie [DVD9.PAL]`,
				DiscType:   "DVD",
				Type:       "DISC",
				Source:     "DVD",
				Release: api.ReleaseInfo{
					Category: tc.category,
					Title:    "Example Movie",
					Year:     1982,
					Size:     "DVD9",
				},
			}

			req := releaseNameRequestFromMeta(meta, api.NopLogger{})
			if req.Category != "MOVIE" {
				t.Fatalf("expected unsupported release category to fall back to MOVIE, got %q", req.Category)
			}

			result := BuildReleaseName(req, api.NopLogger{})
			if result.NameNoTag == "" {
				t.Fatalf("expected release name to be built after category fallback")
			}
		})
	}
}

func TestReleaseNameRequestFromMetaInfersTVFromPath(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Shows\Example.Show.S01E01.1080p.WEB-DL`,
		Type:       "ENCODE",
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.Category != "TV" {
		t.Fatalf("expected TV category fallback, got %q", req.Category)
	}
}

func TestBuildReleaseNameTVEpisodeAliasUsesSourceType(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "EPISODE",
		Title:       "Australian Survivor",
		Season:      "S14",
		Episode:     "E01",
		Resolution:  "1080p",
		Source:      "WEB-DL",
		Audio:       "AAC 2.0",
		VideoEncode: "H.264",
	}, api.NopLogger{})

	if result.NameNoTag == "" {
		t.Fatalf("expected release name for TV EPISODE alias")
	}
	if result.Name == "" {
		t.Fatalf("expected release name with tag handling")
	}
	if got := result.NameNoTag; !containsAll(got, []string{"Australian Survivor", "S14E01", "WEB-DL"}) {
		t.Fatalf("expected TV episode-style name, got %q", got)
	}
}

func TestBuildReleaseNameTVSeriesAliasFallsBackEncode(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "SERIES",
		Title:       "Example Show",
		Season:      "S02",
		Resolution:  "1080p",
		Source:      "Unknown",
		Audio:       "AAC",
		VideoEncode: "x264",
	}, api.NopLogger{})

	if result.NameNoTag == "" {
		t.Fatalf("expected fallback TV name for SERIES alias")
	}
	if got := result.NameNoTag; !containsAll(got, []string{"Example Show", "S02", "1080p", "x264"}) {
		t.Fatalf("expected fallback encode-style TV name, got %q", got)
	}
}

func TestResolveReleaseNameTitleTVDBEnglishWinsForTV(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "TV",
			TMDBID:   1,
			TVDBID:   2,
		},
		Release: api.ReleaseInfo{Title: "Release Name", Year: 2001},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID:        1,
				Title:         "TMDB Name",
				OriginalTitle: "TMDB Original",
				Year:          2010,
			},
			TVDB: &api.TVDBMetadata{
				TVDBID:        2,
				Name:          "TVDB Native",
				NameEnglish:   "TVDB English",
				Year:          2012,
				YearFromAlias: true,
			},
		},
	}

	title, altTitle, year := resolveReleaseNameTitle("TV", meta)
	if title != "TVDB English" {
		t.Fatalf("expected english tvdb title, got %q", title)
	}
	if year != 2012 {
		t.Fatalf("expected tvdb year, got %d", year)
	}
	if altTitle != "AKA TVDB Native" {
		t.Fatalf("expected native TVDB alternate title, got %q", altTitle)
	}
}

func TestResolveReleaseNameTitleTVDBFallsBackToOriginalWhenEnglishMissing(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "TV",
			TMDBID:   1,
			TVDBID:   2,
		},
		Release: api.ReleaseInfo{Title: "Release Name", Year: 2001},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID:        1,
				Title:         "TMDB Name",
				OriginalTitle: "TMDB Original",
				Year:          2010,
			},
			TVDB: &api.TVDBMetadata{
				TVDBID: 2,
				Name:   "TVDB Native",
				Year:   2012,
			},
		},
	}

	title, altTitle, year := resolveReleaseNameTitle("TV", meta)
	if title != "TVDB Native" {
		t.Fatalf("expected original tvdb title fallback, got %q", title)
	}
	if year != 0 {
		t.Fatalf("expected tv year omitted when not alias-derived, got %d", year)
	}
	if altTitle != "" {
		t.Fatalf("expected no tmdb aka when tvdb precedence is active, got %q", altTitle)
	}
}

func TestReleaseNameRequestFromMetaMovieUsesIMDbWithoutTMDB(t *testing.T) {
	meta := preparationstate.State{
		SourcePath:  `D:\Movies\Parsed.Title.2026.1080p.BluRay.x264-GRP.mkv`,
		Identity:    api.ExternalIdentity{Category: "MOVIE", IMDBID: 1234567},
		Type:        "ENCODE",
		Source:      "BluRay",
		Audio:       "AAC 2.0",
		VideoEncode: "x264",
		Tag:         "-GRP",
		Release:     api.ReleaseInfo{Title: "Parsed Title", Resolution: "1080p"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "IMDb Title",
				AKA:    "Original Title",
				Year:   2026,
			},
		},
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.Title != "IMDb Title" || req.AltTitle != "AKA Original Title" || req.Year != 2026 {
		t.Fatalf("unexpected IMDb naming fields: title=%q alt=%q year=%d", req.Title, req.AltTitle, req.Year)
	}
	result := BuildReleaseName(req, api.NopLogger{})
	if !containsAll(result.NameNoTag, []string{"IMDb Title", "AKA Original Title", "2026"}) {
		t.Fatalf("expected rebuilt IMDb-only name, got %q", result.NameNoTag)
	}
}

func TestResolveReleaseNameTitleProviderAlternateRules(t *testing.T) {
	tests := []struct {
		name       string
		releaseAlt string
		imdbAKA    string
		wantAlt    string
	}{
		{name: "same as title", imdbAKA: "IMDb Title"},
		{
			name:    "preserves a literal AKA in a raw IMDb title",
			imdbAKA: "AKA Original Title",
			wantAlt: "AKA AKA Original Title",
		},
		{
			name:       "adds prefix to parsed alternate",
			releaseAlt: "Parsed Alternate",
			imdbAKA:    "Original Title",
			wantAlt:    "AKA Parsed Alternate",
		},
		{
			name:       "preserves a literal AKA in a parsed alternate",
			releaseAlt: "AKA Parsed Alternate",
			imdbAKA:    "Original Title",
			wantAlt:    "AKA AKA Parsed Alternate",
		},
		{
			name:       "duplicate parsed alternate uses provider fallback",
			releaseAlt: "IMDb Title",
			imdbAKA:    "Original Title",
			wantAlt:    "AKA Original Title",
		},
		{name: "punctuation-equivalent alternate", imdbAKA: "IMDb: Title"},
		{name: "closely resembling alternate", imdbAKA: "The IMDb Title"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			meta := preparationstate.State{
				Identity: api.ExternalIdentity{Category: "MOVIE", IMDBID: 1234567},
				Release:  api.ReleaseInfo{Title: "Parsed Title", Alt: tc.releaseAlt},
				ProviderMetadata: api.SourceScopedMetadata{
					IMDB: &api.IMDBMetadata{
						IMDBID: 1234567,
						Title:  "IMDb Title",
						AKA:    tc.imdbAKA,
					},
				},
			}
			_, got, _ := resolveReleaseNameTitle("MOVIE", meta)
			if got != tc.wantAlt {
				t.Fatalf("alternate=%q, want %q", got, tc.wantAlt)
			}
		})
	}
}

func TestResolveReleaseNameTitleTVPrefersMatchingIMDbAKA(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "TV",
			TVDBID:   2,
			IMDBID:   1234567,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{
				TVDBID:      2,
				Name:        "例のシリーズ",
				NameEnglish: "Example Series",
			},
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "Example Series",
				AKA:    "Rei no Shirizu",
			},
		},
	}

	title, alt, _ := resolveReleaseNameTitle("TV", meta)
	if title != "Example Series" || alt != "AKA Rei no Shirizu" {
		t.Fatalf("unexpected TV naming fields: title=%q alt=%q", title, alt)
	}

	meta.ProviderMetadata.IMDB.AKA = "The Example Series"
	_, alt, _ = resolveReleaseNameTitle("TV", meta)
	if alt != "AKA 例のシリーズ" {
		t.Fatalf("close IMDb alternate was not rejected: %q", alt)
	}
}

func TestResolveReleaseNameTitlePrefersTMDBForMovie(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "MOVIE",
			TMDBID:   1,
			IMDBID:   1234567,
			MALID:    10,
		},
		Release: api.ReleaseInfo{Title: "Parsed Title"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID:        1,
				Category:      "MOVIE",
				Title:         "TMDB Title",
				OriginalTitle: "TMDB Original",
				MALID:         10,
				RetrievedAKA:  "AKA Rei No Sakuhin",
				Year:          2025,
			},
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "IMDb Title",
				AKA:    "IMDb Original",
				Year:   2026,
			},
		},
	}
	title, alt, year := resolveReleaseNameTitle("MOVIE", meta)
	if title != "TMDB Title" || alt != "AKA Rei No Sakuhin" || year != 2025 {
		t.Fatalf("unexpected TMDB-preferred fields: title=%q alt=%q year=%d", title, alt, year)
	}
}

func TestResolveReleaseNameTitleTMDBUsesMatchingIMDbAKA(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "MOVIE",
			TMDBID:   1,
			IMDBID:   1234567,
		},
		Release: api.ReleaseInfo{Alt: "TMDB Title"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID:        1,
				Title:         "TMDB Title",
				OriginalTitle: "TMDB Original",
			},
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "IMDb Title",
				AKA:    "Rei No Sakuhin",
			},
		},
	}
	_, alt, _ := resolveReleaseNameTitle("MOVIE", meta)
	if alt != "AKA Rei No Sakuhin" {
		t.Fatalf("matching IMDb alternate=%q", alt)
	}

	meta.ProviderMetadata.IMDB.IMDBID = 7654321
	_, alt, _ = resolveReleaseNameTitle("MOVIE", meta)
	if alt != "AKA TMDB Original" {
		t.Fatalf("mismatched IMDb alternate=%q", alt)
	}
}

func TestResolveMovieAnimeAlternateWithTitleYear(t *testing.T) {
	for _, test := range []struct {
		name, retained, romaji, want string
	}{
		{
			name:   "detail repeats title",
			romaji: "Ox (2024)",
			want:   "AKA Original Signal",
		},
		{
			name:     "retained title was already stripped",
			retained: "AKA Ox",
			want:     "AKA Original Signal",
		},
		{
			name:   "distinct detail cleans release year",
			romaji: "Forest Signal (2024)",
			want:   "AKA Forest Signal",
		},
		{
			name:     "distinct retained title",
			retained: "AKA Forest Signal",
			want:     "AKA Forest Signal",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := preparationstate.State{
				Identity: api.ExternalIdentity{
					Category: api.CanonicalCategoryMovie,
					TMDBID:   1,
					MALID:    10,
				},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{
						TMDBID:        1,
						Category:      "MOVIE",
						Title:         "Ox (2024)",
						OriginalTitle: "Original Signal",
						Year:          2024,
						Anime:         true,
						MALID:         10,
						RetrievedAKA:  test.retained,
					},
					AniList: &api.AniListMetadata{MALID: 10, TitleRomaji: test.romaji},
				},
			}
			title, aka, year := resolveReleaseNameTitle("MOVIE", meta)
			if title != "Ox (2024)" || aka != test.want || year != 2024 {
				t.Fatalf("title=%q AKA=%q year=%d, want literal title, AKA %q and 2024", title, aka, year, test.want)
			}
		})
	}
}

func TestResolveReleaseNameTitleTVFallsBackFromUnusableTVDBToIMDb(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{
			Category: "TV",
			IMDBID:   1234567,
			TVDBID:   2,
		},
		Release: api.ReleaseInfo{Title: "Parsed Series"},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "IMDb Series",
				AKA:    "Original Series",
				Year:   2026,
			},
			TVDB: &api.TVDBMetadata{TVDBID: 3, NameEnglish: "Wrong Series"},
		},
	}
	title, alt, year := resolveReleaseNameTitle("TV", meta)
	if title != "IMDb Series" || alt != "AKA Original Series" || year != 0 {
		t.Fatalf("unexpected IMDb fallback fields: title=%q alt=%q year=%d", title, alt, year)
	}
}

func TestReleaseNameRequestFromMetaTVAllowsYearFallbackWithoutTVDB(t *testing.T) {
	meta := preparationstate.State{
		SourcePath:           `D:\Shows\Parsed.Series.S01E01.1080p.WEB-DL.x264-GRP.mkv`,
		Identity:             api.ExternalIdentity{Category: "TV", IMDBID: 1234567},
		Type:                 "WEBDL",
		Source:               "Web",
		Audio:                "AAC 2.0",
		VideoEncode:          "x264",
		SeasonStr:            "S01",
		EpisodeStr:           "E01",
		Tag:                  "-GRP",
		Release:              api.ReleaseInfo{Title: "Parsed Series", Resolution: "1080p"},
		ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(2030)},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "IMDb Series",
				AKA:    "Original Series",
				Year:   2026,
			},
		},
	}
	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.TVDBNamingAvailable || req.Year != 2030 || req.SearchYear != "2030" {
		t.Fatalf("TV request lost manual year fallback: year=%d search_year=%q", req.Year, req.SearchYear)
	}
	result := BuildReleaseName(req, api.NopLogger{})
	if !containsAll(result.NameNoTag, []string{"IMDb Series", "2030", "AKA Original Series", "S01E01"}) || strings.Contains(result.NameNoTag, "2026") {
		t.Fatalf("expected TV name without non-TVDB year, got %q", result.NameNoTag)
	}
}

func TestResolveReleaseNameTitleIgnoresTVmazeOnlyMetadata(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: "TV", TVmazeID: 3},
		Release:  api.ReleaseInfo{Title: "Parsed Series", Year: 2025},
		ProviderMetadata: api.SourceScopedMetadata{
			TVmaze: &api.TVmazeMetadata{
				TVmazeID:  3,
				Name:      "TVmaze Series",
				Premiered: "2026-01-01",
			},
		},
	}
	title, alt, year := resolveReleaseNameTitle("TV", meta)
	if title != "Parsed Series" || alt != "" || year != 0 {
		t.Fatalf("TVmaze changed shared naming: title=%q alt=%q year=%d", title, alt, year)
	}
}

func TestResolveReleaseNameTitleIgnoresStaleProviderMetadata(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: "current-source",
		Identity: api.ExternalIdentity{
			SourcePath: "current-source",
			Category:   "MOVIE",
			IMDBID:     1234567,
		},
		Release: api.ReleaseInfo{Title: "Parsed Title", Year: 2025},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "stale-source",
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "Stale IMDb Title",
				AKA:    "Stale Original",
				Year:   2026,
			},
		},
	}
	title, alt, year := resolveReleaseNameTitle("MOVIE", meta)
	if title != "Parsed Title" || alt != "" || year != 2025 {
		t.Fatalf("stale metadata changed naming: title=%q alt=%q year=%d", title, alt, year)
	}
}

func TestReleaseNameRequestFromMetaTVSearchYearComesFromTVDB(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Shows\Example.Show.S01E01.1080p.BluRay.x264`,
		Identity: api.ExternalIdentity{
			Category: "TV",
			TMDBID:   1,
			TVDBID:   2,
		},
		Type:        "ENCODE",
		Source:      "BluRay",
		Audio:       "AAC 2.0",
		VideoEncode: "x264",
		Release:     api.ReleaseInfo{Title: "Example Show", Resolution: "1080p"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID: 1,
				Title:  "TMDB Name",
				Year:   2010,
			},
			TVDB: &api.TVDBMetadata{
				TVDBID:        2,
				Name:          "TVDB Name",
				Year:          2024,
				YearFromAlias: true,
			},
		},
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.SearchYear != "2024" {
		t.Fatalf("expected tv search year from tvdb, got %q", req.SearchYear)
	}
	result := BuildReleaseName(req, api.NopLogger{})
	if !strings.Contains(result.NameNoTag, "2024") {
		t.Fatalf("expected tv release name to include tvdb year, got %q", result.NameNoTag)
	}
}

func TestReleaseNameRequestFromMetaTVStripsBracketedTVDBYear(t *testing.T) {
	sourceName := "Example.Show.2024.S01.720p.NF.WEB-DL.DDP5.1.x264-GRP"
	meta := preparationstate.State{
		SourcePath:  sourceName,
		Identity:    api.ExternalIdentity{Category: "TV", TVDBID: 2},
		Type:        "WEBDL",
		Source:      "Web",
		Audio:       "DD+ 5.1 Atmos",
		VideoEncode: "H.264",
		Service:     "NF",
		SeasonStr:   "S01",
		TVPack:      true,
		Release: api.ReleaseInfo{
			Title:      "Example Show",
			Year:       2024,
			Resolution: "720p",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{
				TVDBID:        2,
				NameEnglish:   "Example Show (2024)",
				Year:          2024,
				YearFromAlias: true,
			},
		},
		Tag: "-GRP",
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.Title != "Example Show" {
		t.Fatalf("expected bracketed year stripped from tvdb title, got %q", req.Title)
	}
	if req.SearchYear != "2024" {
		t.Fatalf("expected tv search year, got %q", req.SearchYear)
	}
	result := BuildReleaseName(req, api.NopLogger{})
	expected := "Example Show 2024 S01 720p NF WEB-DL DD+ 5.1 Atmos H.264-GRP"
	if result.Name != expected {
		t.Fatalf("expected release name %q, got %q", expected, result.Name)
	}
}

func TestReleaseNameRequestFromMetaTVOmitsSearchYearWhenTVDBYearNotAliasDerived(t *testing.T) {
	meta := preparationstate.State{
		SourcePath:  `D:\Shows\Example.Show.S01E01.1080p.BluRay.x264`,
		Identity:    api.ExternalIdentity{Category: "TV", TVDBID: 2},
		Type:        "ENCODE",
		Source:      "BluRay",
		Audio:       "AAC 2.0",
		VideoEncode: "x264",
		Release:     api.ReleaseInfo{Title: "Example Show", Resolution: "1080p"},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{
				TVDBID: 2,
				Name:   "TVDB Name",
				Year:   2024,
			},
		},
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.SearchYear != "" {
		t.Fatalf("expected empty tv search year when tvdb year is not alias-derived, got %q", req.SearchYear)
	}
}

func TestReleaseNameRequestFromMetaLogsTVDBYearSource(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Shows\Example.Show.S01E01.1080p.BluRay.x264`,
		Identity:   api.ExternalIdentity{Category: "TV", TVDBID: 2},
		Type:       "ENCODE",
		Source:     "BluRay",
		Release:    api.ReleaseInfo{Title: "Example Show", Resolution: "1080p"},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{
				TVDBID:     2,
				Name:       "TVDB Name",
				Year:       2024,
				YearSource: "first_aired",
			},
		},
	}
	logger := &captureLogger{}

	req := releaseNameRequestFromMeta(meta, logger)
	if req.SearchYear != "" {
		t.Fatalf("expected empty tv search year, got %q", req.SearchYear)
	}
	if !logger.contains(`year_source="first_aired"`) {
		t.Fatalf("expected year source in trace logs, got %#v", logger.lines)
	}
	if !logger.contains(`tvdb_year_from_alias=false`) {
		t.Fatalf("expected tvdb_year_from_alias=false in trace logs, got %#v", logger.lines)
	}
}

func TestBuildReleaseNameTVUsesSearchYearOverRequestYear(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "ENCODE",
		Title:       "Example Show",
		Year:        1999,
		SearchYear:  "2024",
		Season:      "S01",
		Episode:     "E01",
		Resolution:  "1080p",
		Source:      "BluRay",
		Audio:       "AAC",
		VideoEncode: "x264",
	}, api.NopLogger{})

	if !strings.Contains(result.NameNoTag, "2024") {
		t.Fatalf("expected tv release name to include search year, got %q", result.NameNoTag)
	}
	if strings.Contains(result.NameNoTag, "1999") {
		t.Fatalf("expected tv release name to ignore request year when search year is set, got %q", result.NameNoTag)
	}
}

func TestBuildReleaseNameTVStripsDuplicateParentheticalSearchYear(t *testing.T) {
	result := BuildReleaseName(api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "WEBDL",
		Title:       "Example Show (2024)",
		SearchYear:  "2024",
		Season:      "S01",
		Resolution:  "1080p",
		Service:     "NF",
		Audio:       "AAC 2.0",
		VideoEncode: "H.264",
		Tag:         "-GRP",
	}, api.NopLogger{})

	expected := "Example Show 2024 S01 1080p NF WEB-DL AAC 2.0 H.264-GRP"
	if result.Name != expected {
		t.Fatalf("expected release name %q, got %q", expected, result.Name)
	}
}

func TestReleaseNameRequestFromMetaUsesManualTVYearForAKAComparison(t *testing.T) {
	meta := preparationstate.State{
		Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryTV, TMDBID: 1},
		ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(2024)},
		Release:              api.ReleaseInfo{Category: "TV", Title: "Parsed Ox"},
		ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{
			TMDBID:        1,
			Category:      "TV",
			Title:         "Ox (2024)",
			OriginalTitle: "Ox",
		}},
	}
	request := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if request.Title != "Ox" || request.AltTitle != "" || request.SearchYear != "2024" {
		t.Fatalf("manual year naming fields = %q / %q / %q", request.Title, request.AltTitle, request.SearchYear)
	}
}

func TestReleaseNameRequestFromMetaMovieKeepsParsedYearWhenTVDBMetadataPresent(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Movies\Example.Movie.2026.720p.BluRay.x264-GRP.mkv`,
		Identity:   api.ExternalIdentity{Category: "MOVIE", TMDBID: 1},
		Type:       "ENCODE",
		Source:     "BluRay",
		Audio:      "DD 5.1",
		VideoCodec: "AVC",
		Release: api.ReleaseInfo{
			Title:      "Example Movie",
			Year:       2026,
			Resolution: "720p",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				TMDBID: 1,
				Title:  "Example Movie",
				Year:   2026,
			},
			TVDB: &api.TVDBMetadata{},
		},
	}

	req := releaseNameRequestFromMeta(meta, api.NopLogger{})
	if req.Year != 2026 {
		t.Fatalf("expected movie request year to remain parsed year, got %d", req.Year)
	}

	result := BuildReleaseName(req, api.NopLogger{})
	if !strings.Contains(result.NameNoTag, "2026") {
		t.Fatalf("expected movie release name to include parsed year, got %q", result.NameNoTag)
	}
}

func TestApplyReleaseNameOverridesUseSeasonEpisodeFallsBackToDailyWhenTMDBMissing(t *testing.T) {
	base := api.ReleaseNameRequest{
		Category:      "TV",
		DailyDate:     "2025-11-10",
		ManualDate:    true,
		TMDBDateMatch: false,
	}
	updated := applyReleaseNameOverrides(base, api.ReleaseNameOverrides{UseSeasonEpisode: new(true)}, api.NopLogger{})
	if !updated.ManualDate {
		t.Fatalf("expected daily-date mode to remain enabled when tmdb mapping is unavailable")
	}
}

func TestApplyReleaseNameOverridesUseSeasonEpisodeUsesTMDBMatch(t *testing.T) {
	base := api.ReleaseNameRequest{
		Category:      "TV",
		DailyDate:     "2025-11-10",
		ManualDate:    true,
		TMDBDateMatch: true,
	}
	updated := applyReleaseNameOverrides(base, api.ReleaseNameOverrides{UseSeasonEpisode: new(true)}, api.NopLogger{})
	if updated.ManualDate {
		t.Fatalf("expected season/episode mode when tmdb mapping is available")
	}
}

func containsAll(value string, parts []string) bool {
	for _, part := range parts {
		if part == "" {
			continue
		}
		if !strings.Contains(value, part) {
			return false
		}
	}
	return true
}

type captureLogger struct {
	lines []string
}

func (l *captureLogger) Tracef(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *captureLogger) Debugf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *captureLogger) Infof(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *captureLogger) Warnf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *captureLogger) Errorf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *captureLogger) contains(value string) bool {
	for _, line := range l.lines {
		if strings.Contains(line, value) {
			return true
		}
	}
	return false
}

func TestYearNumberedSeasonCategoryHints(t *testing.T) {
	for _, path := range []string{"Example.Show.S2026E03.1080p.mkv", "Example.Show.S2026.1080p"} {
		meta := preparationstate.State{SourcePath: path}
		if !isLikelyTV(meta) || inferCategoryFromMetadata(meta) != "TV" {
			t.Errorf("year-numbered season %q was not classified as TV", path)
		}
	}
}

func TestReleaseVersionOverrideKeepsEditionIndependent(t *testing.T) {
	for _, value := range []string{"", "PROPER", "REPACK", "REPACK2", "REPACK3", "PROPER2", "PROPER3", "RERIP"} {
		t.Run(value, func(t *testing.T) {
			meta := preparationstate.State{
				Edition:              "Uncut",
				Repack:               "REPACK",
				ReleaseNameOverrides: api.ReleaseNameOverrides{Repack: new(value)},
			}
			if err := validateReleaseNameFactInstructions(meta.ReleaseNameOverrides); err != nil {
				t.Fatal(err)
			}
			applyReleaseNameValueOverrides(&meta)
			if meta.Repack != value || meta.Edition != "Uncut" {
				t.Fatalf("repack=%q edition=%q", meta.Repack, meta.Edition)
			}
		})
	}
	meta := preparationstate.State{
		Edition: "Uncut",
		Repack:  "REPACK",
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			Edition:   new(""),
			Repack:    new(" proper "),
			NoEdition: new(true),
		},
	}
	applyReleaseNameValueOverrides(&meta)
	if meta.Repack != "PROPER" || meta.Edition != "" {
		t.Fatalf("explicit override lost: %#v", meta)
	}
	if err := validateReleaseNameFactInstructions(api.ReleaseNameOverrides{Repack: new("unrecognized")}); !errors.Is(err, internalerrors.ErrInvalidInput) {
		t.Fatalf("invalid repack error=%v", err)
	}
}

func TestDVDReleaseVersionPrecedesResolution(t *testing.T) {
	t.Parallel()
	for _, category := range []string{"MOVIE", "TV"} {
		t.Run(category, func(t *testing.T) {
			result := BuildReleaseName(api.ReleaseNameRequest{
				Category:    category,
				Type:        "DVDRIP",
				Title:       "PROPER 2001 Tales",
				Year:        2026,
				SearchYear:  "2026",
				Season:      "S01",
				Source:      "DVD",
				Resolution:  "480p",
				Repack:      "REPACK2",
				VideoEncode: "x264",
				Audio:       "DD 2.0",
				Tag:         "-GRP",
			}, api.NopLogger{})
			if !strings.Contains(result.Name, "REPACK2 480p DVDRip") || !strings.HasPrefix(result.Name, "PROPER 2001 Tales 2026") {
				t.Fatalf("name=%q", result.Name)
			}
		})
	}
}

func TestSeasonCategoryHintTokenWidths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		token string
		tv    bool
	}{
		{"768x576", false}, {"1920x800", false}, {"1x05", false}, {"2026x03", false},
		{"S1E03", false}, {"S123E03", false}, {"S12345E03", false}, {"S1", false}, {"S123", false}, {"Season 1", false}, {"Series 123", false},
		{"S01E03", true}, {"S00E03", true}, {"S01", true}, {"Season 01", true}, {"Series 2026", true}, {"2026.03.04", true},
	} {
		t.Run(tc.token, func(t *testing.T) {
			meta := preparationstate.State{SourcePath: "Example.Show." + tc.token + ".1080p.mkv"}
			if got := isLikelyTV(meta); got != tc.tv {
				t.Errorf("isLikelyTV = %t, want %t", got, tc.tv)
			}
			if got := inferCategoryFromMetadata(meta); (got == "TV") != tc.tv {
				t.Errorf("inferred category = %s, want TV=%t", got, tc.tv)
			}
		})
	}
}

func TestSpecialNameRejectsUnmatchedTVDBEpisodeText(t *testing.T) {
	for _, test := range []struct {
		name                string
		season, episode, id int
		known               bool
		want                string
	}{
		{
			name:    "exact special",
			known:   true,
			episode: 1,
			id:      123456,
			want:    "Matched special",
		},
		{
			name:    "legacy unproven special",
			episode: 1,
			id:      123456,
			want:    "Finalized title",
		},
		{
			name:    "ordinary season",
			season:  1,
			episode: 1,
			id:      123456,
			want:    "Finalized title",
		},
		{
			name:    "different special",
			episode: 2,
			id:      123456,
			want:    "Finalized title",
		},
		{
			name: "missing episode",
			id:   123456,
			want: "Finalized title",
		},
		{
			name:    "wrong series",
			episode: 1,
			id:      654321,
			want:    "Finalized title",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := preparationstate.State{
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 123456},
				ProviderMetadata: api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{
					TVDBID:             test.id,
					EpisodeSeason:      test.season,
					EpisodeSeasonKnown: test.known,
					EpisodeNumber:      test.episode,
					EpisodeNameEnglish: "Matched special",
				}},
				SeasonStr:        "S00",
				EpisodeInt:       1,
				EpisodeStr:       "E01",
				EpisodeTitle:     "Finalized title",
				DailyEpisodeDate: "2026-01-01",
			}
			request := releaseNameRequestFromMeta(meta, api.NopLogger{})
			if request.EpisodeTitle != test.want || request.Season != "S00" || request.Episode != "E01" || request.ManualDate || request.DailyDate != "" {
				t.Fatalf("special naming facts changed: %+v", request)
			}
		})
	}
}

func TestTVNamingComparesAlternatesAgainstYearTrimmedPrimary(t *testing.T) {
	meta := preparationstate.State{
		Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 2},
		ProviderMetadata: api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{
			TVDBID:        2,
			NameEnglish:   "Ox (2024)",
			Name:          "Ox",
			Year:          2024,
			YearFromAlias: true,
		}},
		Type:      "ENCODE",
		SeasonStr: "S01",
	}
	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ReleaseName != "Ox 2024 S01" {
		t.Fatalf("name = %q, want the TV title once", meta.ReleaseName)
	}

	meta.Release.Alt = "Ox"
	meta.ProviderMetadata.TVDB.Name = "The Long Road"
	RebuildReleaseName(&meta, api.NopLogger{})
	if meta.ReleaseName != "Ox 2024 AKA The Long Road S01" {
		t.Fatalf("name = %q, want the later distinct AKA", meta.ReleaseName)
	}
}
