// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"bytes"
	"mime"
	"mime/multipart"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestResolveOverviewUsesScopedTVOverviewOnlyForEpisodeOrSeasonPack(t *testing.T) {
	t.Parallel()

	ptBR := api.TMDBLocalizedData{
		Overview:        "Series Overview",
		EpisodeOverview: "Episode Overview",
	}

	tests := []struct {
		name string
		meta api.UploadSubject
		want string
	}{
		{
			name: "episode upload uses episode overview",
			meta: api.UploadSubject{
				Identity:   api.ExternalIdentity{Category: "TV"},
				SeasonInt:  1,
				EpisodeInt: 2,
			},
			want: "Episode Overview",
		},
		{
			name: "lowercase episode upload uses episode overview",
			meta: api.UploadSubject{
				Identity:   api.ExternalIdentity{Category: "tv"},
				SeasonInt:  1,
				EpisodeInt: 2,
			},
			want: "Episode Overview",
		},
		{
			name: "season pack uses season overview from episode field",
			meta: api.UploadSubject{
				Identity:  api.ExternalIdentity{Category: "TV"},
				SeasonInt: 1,
				TVPack:    true,
			},
			want: "Episode Overview",
		},
		{
			name: "series upload uses title overview",
			meta: api.UploadSubject{
				Identity: api.ExternalIdentity{Category: "TV"},
			},
			want: "Series Overview",
		},
		{
			name: "movie ignores episode overview",
			meta: api.UploadSubject{
				Identity:   api.ExternalIdentity{Category: "MOVIE"},
				SeasonInt:  1,
				EpisodeInt: 2,
			},
			want: "Series Overview",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := resolveOverview(tc.meta, ptBR); got != tc.want {
				t.Fatalf("expected overview %q, got %q", tc.want, got)
			}
		})
	}
}

func TestResolveTagsPreservesUnknownGenres(t *testing.T) {
	t.Parallel()

	meta := api.UploadSubject{
		Release: api.ReleaseInfo{
			Genre: "Sci-Fi,MyCustomGenre",
		},
	}
	ptBR := api.TMDBLocalizedData{}

	// Sci-Fi maps to "ficção científica", MyCustomGenre does not map but should be preserved
	got := resolveTags(meta, ptBR)
	expected := "ficcao.cientifica, mycustomgenre"
	if got != expected {
		t.Fatalf("expected tags %q, got %q", expected, got)
	}
}

func TestResolveTagsManualCorrectionBeatsLocalizedGenres(t *testing.T) {
	t.Parallel()

	localized := api.TMDBLocalizedData{Genres: "Ação"}
	meta := api.UploadSubject{}
	if got := resolveTags(meta, localized); got != "acao" {
		t.Fatalf("automatic localized tags = %q", got)
	}
	meta.EffectiveMetadata = api.EffectiveMetadata{Genres: []string{"Drama"}, GenresProvenance: api.FactProvenanceManual}
	if got := resolveTags(meta, localized); got != "drama" {
		t.Fatalf("manual tags = %q", got)
	}
	meta.EffectiveMetadata = api.EffectiveMetadata{GenresProvenance: api.FactProvenanceManualEmpty}
	if got := resolveTags(meta, localized); got != "" {
		t.Fatalf("manual empty tags = %q", got)
	}
}

func TestResolveLanguageUsesResolvedAudioFacts(t *testing.T) {
	t.Parallel()

	meta := api.UploadSubject{AudioLanguages: []string{"Portuguese"}, Release: api.ReleaseInfo{Language: []string{"English"}}}
	if got := resolveLanguage(meta); got != "Português" {
		t.Fatalf("resolved language = %q", got)
	}
	if got := resolveLanguage(api.UploadSubject{Release: api.ReleaseInfo{Language: []string{"English"}}}); got != "" {
		t.Fatalf("raw language fallback = %q", got)
	}
}

func TestBuildFieldsYearLabelsPreserveManualAuthority(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		meta api.UploadSubject
		want string
	}{
		{
			name: "manual empty suppresses provider year",
			meta: api.UploadSubject{
				Anime:             true,
				EffectiveMetadata: api.EffectiveMetadata{YearProvenance: api.FactProvenanceManualEmpty},
				ProviderMetadata:  api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Year: 2026}},
			},
			want: "",
		},
		{
			name: "manual year overrides provider year",
			meta: api.UploadSubject{
				Anime:             true,
				EffectiveMetadata: api.EffectiveMetadata{Year: 2024, YearProvenance: api.FactProvenanceManual},
				ProviderMetadata:  api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Year: 2026}},
			},
			want: "2024",
		},
		{
			name: "provider year remains available",
			meta: api.UploadSubject{
				Anime:            true,
				ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Year: 2026}},
			},
			want: "2026",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fields := buildFields(trackers.PreparationInput{Meta: tc.meta}, "description", "auth", config.TrackerConfig{}, trackers.DescriptionAssets{})
			if got := fields["year"]; len(got) != 1 || got[0] != tc.want {
				t.Fatalf("year = %#v, want %q", got, tc.want)
			}
			if got := fields["releasedate"]; len(got) != 1 || got[0] != tc.want {
				t.Fatalf("releasedate = %#v, want %q", got, tc.want)
			}
		})
	}
}

func TestBuildFieldsMarksResolvedInternalRelease(t *testing.T) {
	t.Parallel()

	fields := buildFields(
		trackers.PreparationInput{Meta: api.UploadSubject{}, Runtime: trackers.PreparationRuntime{Internal: true}},
		"description",
		"auth",
		config.TrackerConfig{},
		trackers.DescriptionAssets{},
	)
	if got := fields["internal"]; len(got) != 1 || got[0] != "1" {
		t.Fatalf("internal = %#v", got)
	}
}

func TestBuildDescriptionOmitsBlankLocalizedEpisodeTitleRow(t *testing.T) {
	t.Parallel()

	description := buildDescription(trackers.PreparationInput{
		Meta: api.UploadSubject{
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					Localized: map[string]api.TMDBLocalizedData{
						"pt-BR": {EpisodeOverview: "Resumo do episodio"},
					},
				},
			},
		},
	}, trackers.DescriptionAssets{})

	if strings.Contains(description, "[center][/center]") {
		t.Fatalf("expected no blank centered title row, got %q", description)
	}
	if !strings.Contains(description, "[center]Resumo do episodio[/center]") {
		t.Fatalf("expected localized episode overview, got %q", description)
	}
}

func TestBuildDescriptionKeepsLocalizedEpisodeTitleWhenPresent(t *testing.T) {
	t.Parallel()

	description := buildDescription(trackers.PreparationInput{
		Meta: api.UploadSubject{
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					Localized: map[string]api.TMDBLocalizedData{
						"pt-BR": {
							EpisodeTitle:    "Titulo do episodio",
							EpisodeOverview: "Resumo do episodio",
						},
					},
				},
			},
		},
	}, trackers.DescriptionAssets{})

	if !strings.Contains(description, "[center]Titulo do episodio[/center]") {
		t.Fatalf("expected localized episode title, got %q", description)
	}
	if !strings.Contains(description, "[center]Resumo do episodio[/center]") {
		t.Fatalf("expected localized episode overview, got %q", description)
	}
}

func TestBuildDescriptionTreatsWhitespaceLocalizedEpisodeTitleAsEmpty(t *testing.T) {
	t.Parallel()

	description := buildDescription(trackers.PreparationInput{
		Meta: api.UploadSubject{
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					Localized: map[string]api.TMDBLocalizedData{
						"pt-BR": {
							EpisodeTitle:    " \t ",
							EpisodeOverview: "Resumo do episodio",
						},
					},
				},
			},
		},
	}, trackers.DescriptionAssets{})

	if strings.Contains(description, "[center][/center]") {
		t.Fatalf("expected no blank centered title row, got %q", description)
	}
	if !strings.Contains(description, "[center]Resumo do episodio[/center]") {
		t.Fatalf("expected localized episode overview, got %q", description)
	}
}

func TestResolveVideoCodecMapsH264H265(t *testing.T) {
	t.Parallel()

	tests := []struct {
		codec    string
		isHDR    bool
		expected string
	}{
		{
			codec:    "H264",
			isHDR:    false,
			expected: "x264",
		},
		{
			codec:    "H265",
			isHDR:    false,
			expected: "x265",
		},
		{
			codec:    "H265",
			isHDR:    true,
			expected: "x265 HDR",
		},
		{
			codec:    "hevc",
			isHDR:    false,
			expected: "x265",
		},
		{
			codec:    "avc",
			isHDR:    false,
			expected: "x264",
		},
		{
			codec:    "OtherCodec",
			isHDR:    false,
			expected: "OtherCodec",
		},
	}

	for _, tc := range tests {
		t.Run(tc.codec, func(t *testing.T) {
			meta := api.UploadSubject{
				VideoCodec: tc.codec,
			}
			if tc.isHDR {
				meta.HDR = "HDR10"
			}
			got := resolveVideoCodec(meta)
			if got != tc.expected {
				t.Fatalf("expected %q for codec %q (HDR=%t), got %q", tc.expected, tc.codec, tc.isHDR, got)
			}
		})
	}
}

func TestParseMediaInfoDurationMinutes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		expected int
	}{
		{
			name:     "valid hours and minutes",
			content:  "duration : 2 h 15 m",
			expected: 135,
		},
		{
			name:     "duration string label",
			content:  "Duration/String : 2 h 5 min 2 s",
			expected: 125,
		},
		{
			name:     "duration string1 label",
			content:  "\tDuRaTiOn/String1   : 2 h 5 min 2 s",
			expected: 125,
		},
		{
			name:     "duration spaced slash label",
			content:  "Duration / String2 : 2 hrs 5 mins 2 secs",
			expected: 125,
		},
		{
			name:     "duration string3 colon label",
			content:  "Duration/String3 : 02:05:02.000",
			expected: 125,
		},
		{
			name:     "iso duration value",
			content:  "Duration/String : PT2H5M2S",
			expected: 125,
		},
		{
			name:     "valid milliseconds",
			content:  "duration : 120000",
			expected: 2,
		},
		{
			name:     "empty fields (potential panic)",
			content:  "duration :    ",
			expected: 0,
		},
		{
			name:     "invalid string1 skips to later duration",
			content:  "Duration/String1 : not a duration\nDuration/String2 : 01:30:00.000",
			expected: 90,
		},
		{
			name:     "duration string4 remains ignored",
			content:  "Duration/String4 : 01:30:00.000",
			expected: 0,
		},
		{
			name:     "adjacent duration fields remain ignored",
			content:  "Source_Duration : 01:30:00.000\nDuration_Start : 01:30:00.000",
			expected: 0,
		},
		{
			name:     "no duration keyword",
			content:  "something else",
			expected: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseMediaInfoDurationMinutes(tc.content)
			if got != tc.expected {
				t.Fatalf("expected %d, got %d", tc.expected, got)
			}
		})
	}
}

func TestResolveRuntimeFallsBackWhenMediaInfoDurationInvalid(t *testing.T) {
	t.Parallel()

	meta := api.UploadSubject{
		DVDVOBMediaInfoText: "Duration/String : not a duration",
		DiscType:            "BDMV",
		Disc:                api.DiscFacts{DurationSeconds: 5400},
	}

	if got := resolveRuntime(meta); got != 90 {
		t.Fatalf("expected BDInfo runtime fallback, got %d", got)
	}
}

func TestSubtitleProjectionKeepsExistingCantoneseScriptGrouping(t *testing.T) {
	_, ids := resolveSubtitle(api.UploadSubject{SubtitleLanguages: []string{"yue-Hant", "Cantonese [yue-Hans]"}})
	if !slices.Equal(ids, []string{"14"}) {
		t.Fatalf("Cantonese subtitle IDs = %v", ids)
	}
}

func TestSeriesMultipartUsesHostedScreenshots(t *testing.T) {
	t.Parallel()

	registry := trackers.NewRegistry()
	if err := registry.Register(New()); err != nil {
		t.Fatal(err)
	}
	descriptors, err := registry.CatalogDescriptors()
	if err != nil {
		t.Fatal(err)
	}
	if !descriptors[0].Capabilities.ImageHosting {
		t.Error("BrasilTracker does not advertise image hosting")
	}

	host := "pixhost"
	meta := api.UploadSubject{
		Identity:           api.ExternalIdentity{Category: "TV"},
		ImageHostOverrides: api.ImageHostOverrides{PreferredHost: &host},
		SeasonStr:          "03",
		TVPack:             true,
	}
	targets, err := trackers.NeededImageUploadTargetsForMetadataWithRegistry(registry, config.Config{}, []string{"BT"}, "", meta)
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Host != host || !slices.Equal(targets[0].Trackers, []string{"BT"}) {
		t.Errorf("image upload targets = %+v, want Pixhost for BT", targets)
	}
	if ready, err := trackers.ImageHostPolicySatisfiedWithRegistry(registry, config.Config{}, "BT", api.ImageHostOverrides{}); err != nil || !ready {
		t.Errorf("BT without an image-host override: ready=%t err=%v", ready, err)
	}

	want := []string{"https://images.example/first.png", "https://images.example/second.png"}
	assets := trackers.DescriptionAssets{Screenshots: []api.ScreenshotImage{
		{
			RawURL: want[0],
			ImgURL: "https://images.example/first-thumb.png",
			Host:   host,
			Format: "png",
		},
		{
			RawURL: want[1],
			ImgURL: "https://images.example/second-thumb.png",
			Host:   host,
			Format: "png",
		},
	}}
	fields := buildFields(trackers.PreparationInput{Meta: meta}, "Synthetic description", "synthetic-auth", config.TrackerConfig{}, assets)
	body, contentType, err := commonhttp.BuildMultipartPayloadMulti(fields, []commonhttp.FileField{
		{
			FieldName: "file_input",
			FileName:  "synthetic.torrent",
			Content:   []byte("synthetic"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		t.Fatal(err)
	}
	form, err := multipart.NewReader(bytes.NewReader(body), params["boundary"]).ReadForm(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = form.RemoveAll() })
	if got := form.Value["screen[]"]; !slices.Equal(got, want) {
		t.Errorf("screen[] values = %v, want %v", got, want)
	}
	if !slices.Equal(form.Value["type"], []string{"1"}) || !slices.Equal(form.Value["tipo"], []string{"completa"}) {
		t.Error("multipart did not select a TV season pack")
	}
	if len(form.File["file_input"]) != 1 {
		t.Fatal("multipart is missing the torrent file")
	}
}
