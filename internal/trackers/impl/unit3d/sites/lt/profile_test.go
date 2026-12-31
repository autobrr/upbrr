// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestProfileResolveCategoryID(t *testing.T) {
	profile := Profile().Site

	cases := []struct {
		name string
		meta api.UploadSubject
		want string
	}{
		{
			name: "movie default",
			meta: api.UploadSubject{
				Type:     "ENCODE",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			},
			want: "1",
		},
		{
			name: "tv default",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
			},
			want: "2",
		},
		{
			name: "anime",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Anime:    true,
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
			},
			want: "5",
		},
		{
			name: "telenovela keyword",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{Keywords: "telenovela"},
				},
			},
			want: "8",
		},
		{
			name: "overview word soap does not trigger telenovela",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{
						Genres:   "Comedy",
						Overview: "A mystery set inside a soap factory.",
					},
				},
			},
			want: "2",
		},
		{
			name: "manual genre override takes precedence over TMDB drama",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
				EffectiveMetadata: api.EffectiveMetadata{
					Genres:           []string{"Comedy"},
					GenresProvenance: api.FactProvenanceManual,
				},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{
						Genres:        "Drama",
						OriginCountry: []string{"KR"},
					},
				},
			},
			want: "2",
		},
		{
			name: "asian drama",
			meta: api.UploadSubject{
				Type:     "WEBDL",
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV},
				ProviderMetadata: api.SourceScopedMetadata{
					TMDB: &api.TMDBMetadata{
						Genres:        "drama",
						OriginCountry: []string{"TR"},
					},
				},
			},
			want: "20",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := profile.ResolveCategoryID(tc.meta); got != tc.want {
				t.Fatalf("ResolveCategoryID() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProfileBuildName(t *testing.T) {
	profile := Profile().Site

	t.Run("strips episode title and dub markers", func(t *testing.T) {
		meta := api.UploadSubject{
			ReleaseName:  "Example.Series.S01E04.Pilot.Part.One.Dual-Audio.Dubbed.1080p.WEB-DL-GRP",
			Tag:          "GRP",
			Identity:     api.ExternalIdentity{Category: api.CanonicalCategoryTV},
			EpisodeTitle: "Pilot Part One",
		}
		got := profile.BuildName(meta, config.TrackerConfig{})
		want := "Example.Series.S01E04.1080p.WEB-DL [SUBS]-GRP"
		if got != want {
			t.Fatalf("BuildName() = %q, want %q", got, want)
		}
	})

	t.Run("removes AKA and replaces with TMDB title", func(t *testing.T) {
		meta := api.UploadSubject{
			ReleaseName:    "Example.Title.AKA.Other.Name.2026.1080p.WEB-DL-GRP",
			Tag:            "GRP",
			Identity:       api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			AudioLanguages: []string{"Spanish"},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{Title: "Example Title"},
			},
		}
		got := profile.BuildName(meta, config.TrackerConfig{})
		if strings.Contains(strings.ToUpper(got), "AKA") {
			t.Fatalf("expected AKA to be removed, got %q", got)
		}
		if got != "Example.Title.2026.1080p.WEB-DL-GRP" {
			t.Fatalf("BuildName() = %q, want %q", got, "Example.Title.2026.1080p.WEB-DL-GRP")
		}
	})

	t.Run("keeps original Spanish title", func(t *testing.T) {
		meta := api.UploadSubject{
			ReleaseName:    "Serie.de.Ejemplo.S01E01.1080p.WEBDL-GRP",
			Tag:            "GRP",
			Identity:       api.ExternalIdentity{Category: api.CanonicalCategoryTV},
			AudioLanguages: []string{"Spanish"},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					Title:            "Example Series",
					OriginalTitle:    "Serie de Ejemplo",
					OriginalLanguage: "es",
				},
			},
		}
		got := profile.BuildName(meta, config.TrackerConfig{})
		want := "Serie.de.Ejemplo.S01E01.1080p.WEBDL-GRP"
		if got != want {
			t.Fatalf("BuildName() = %q, want %q", got, want)
		}
	})

	t.Run("tags CAST and SUBS from MediaInfo JSON", func(t *testing.T) {
		tmpDir := t.TempDir()

		castPath := filepath.Join(tmpDir, "cast.json")
		castJSON := `{"media":{"track":[{"@type":"Audio","Language":"es-ES","Title":"Castellano"}]}}`
		if err := os.WriteFile(castPath, []byte(castJSON), 0o600); err != nil {
			t.Fatalf("write cast mediainfo: %v", err)
		}

		castMeta := api.UploadSubject{
			ReleaseName:       "Example.Movie.2026.1080p.WEB-DL-GRP",
			Tag:               "GRP",
			Identity:          api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			MediaInfoJSONPath: castPath,
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{Title: "Example Movie"},
			},
		}
		if got, want := profile.BuildName(castMeta, config.TrackerConfig{}), "Example.Movie.2026.1080p.WEB-DL [CAST]-GRP"; got != want {
			t.Fatalf("CAST BuildName() = %q, want %q", got, want)
		}

		subsPath := filepath.Join(tmpDir, "subs.json")
		subsJSON := `{"media":{"track":[{"@type":"Audio","Language":"en","Title":"English"}]}}`
		if err := os.WriteFile(subsPath, []byte(subsJSON), 0o600); err != nil {
			t.Fatalf("write subs mediainfo: %v", err)
		}

		subsMeta := api.UploadSubject{
			ReleaseName:       "Example.Movie.2026.1080p.WEB-DL-GRP",
			Tag:               "GRP",
			Identity:          api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			MediaInfoJSONPath: subsPath,
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{Title: "Example Movie"},
			},
		}
		if got, want := profile.BuildName(subsMeta, config.TrackerConfig{}), "Example.Movie.2026.1080p.WEB-DL [SUBS]-GRP"; got != want {
			t.Fatalf("SUBS BuildName() = %q, want %q", got, want)
		}
	})
}

func TestRulesSpanishRequirements(t *testing.T) {
	reg := trackers.NewRegistry()
	if err := reg.Register(unit3d.NewWithProfile(Profile())); err != nil {
		t.Fatalf("register: %v", err)
	}

	newRuleSubject := func() api.RuleSubject {
		return api.RuleSubject{
			Type: "WEBDL",
			Release: api.ReleaseInfo{
				Type:       "WEBDL",
				Resolution: "1080p",
				Season:     1,
				Episode:    1,
			},
			SeasonInt:  1,
			EpisodeInt: 1,
			Identity: api.ExternalIdentity{
				TMDBID:   1,
				Category: api.CanonicalCategoryTV,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					TMDBID: 1,
					Title:  "Example Series",
				},
			},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable,
			},
		}
	}

	nonAdvisory := func(failures []api.RuleFailure) []api.RuleFailure {
		var blocking []api.RuleFailure
		for _, f := range failures {
			if f.Disposition != api.RuleDispositionAdvisory {
				blocking = append(blocking, f)
			}
		}
		return blocking
	}

	t.Run("spanish audio only passes", func(t *testing.T) {
		subject := newRuleSubject()
		subject.AudioLanguages = []string{"Spanish"}
		failures, err := trackers.EvaluateRulesWithRegistry(context.Background(), reg, "LT", subject, nil)
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		if blocking := nonAdvisory(failures); len(blocking) > 0 {
			t.Fatalf("expected pass, got blocking failures: %+v", blocking)
		}
	})

	t.Run("spanish subtitle only passes", func(t *testing.T) {
		subject := newRuleSubject()
		subject.SubtitleLanguages = []string{"es"}
		failures, err := trackers.EvaluateRulesWithRegistry(context.Background(), reg, "LT", subject, nil)
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		if blocking := nonAdvisory(failures); len(blocking) > 0 {
			t.Fatalf("expected pass, got blocking failures: %+v", blocking)
		}
	})

	t.Run("neither spanish audio nor subtitles fails", func(t *testing.T) {
		subject := newRuleSubject()
		subject.AudioLanguages = []string{"English"}
		subject.SubtitleLanguages = []string{"French"}
		failures, err := trackers.EvaluateRulesWithRegistry(context.Background(), reg, "LT", subject, nil)
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		hasLanguageRuleFailure := false
		for _, f := range failures {
			if f.Rule == "language_rule" {
				hasLanguageRuleFailure = true
				break
			}
		}
		if !hasLanguageRuleFailure {
			t.Fatalf("expected language_rule failure, got: %+v", failures)
		}
	})
}
