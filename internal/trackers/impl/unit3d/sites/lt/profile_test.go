// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"context"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/metadata"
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

func ltReviewedName(t *testing.T, subject api.UploadSubject) string {
	t.Helper()
	prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{
		Tracker: "LT",
		Meta:    subject,
	}, unit3d.NewWithProfile(Profile()).ReleaseNamePolicy())
	if failure != nil {
		t.Fatalf("PrepareInputWithReleaseNamePolicy failed: %#v (cause=%v)", failure, failure.Unwrap())
	}
	name, err := prepared.ReviewedUploadName()
	if err != nil {
		t.Fatalf("ReviewedUploadName failed: %v", err)
	}
	return name
}

func markLTManual(t *testing.T, document *api.ReleaseNameDocument, role api.ReleaseNameRole) {
	t.Helper()
	for i := range document.Components {
		if document.Components[i].Role == role {
			document.Components[i].Manual = true
			return
		}
	}
	t.Fatalf("generated document missing %s", role)
}

func TestStructuredReleaseNamePolicy(t *testing.T) {
	t.Run("omits episode title without touching matching group tag", func(t *testing.T) {
		result := metadata.BuildReleaseName(api.ReleaseNameRequest{
			Category:     "TV",
			Type:         "WEBDL",
			Title:        "Example Series",
			Season:       "S01",
			Episode:      "E01",
			EpisodeTitle: "Pilot",
			Resolution:   "1080p",
			Source:       "Web",
			Tag:          "-PilotGRP",
		}, api.NopLogger{})
		subject := api.UploadSubject{
			SourcePath:       "lt-source",
			ReleaseName:      result.Name,
			ReleaseNameNoTag: result.NameNoTag,
			GeneratedName:    result.GeneratedName,
			Tag:              "-PilotGRP",
			Identity:         api.ExternalIdentity{SourcePath: "lt-source", Generation: 1, TMDBID: 1, Category: api.CanonicalCategoryTV},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: "lt-source",
				Generation: 1,
				TMDB:       &api.TMDBMetadata{TMDBID: 1, Category: "TV", Title: "Example Series"},
			},
		}
		got := ltReviewedName(t, subject)
		want := "Example Series S01E01 1080p WEB-DL [SUBS]-PilotGRP"
		if got != want {
			t.Fatalf("name = %q, want %q", got, want)
		}
	})

	t.Run("removes automatic AKA and preserves manual title", func(t *testing.T) {
		result := metadata.BuildReleaseName(api.ReleaseNameRequest{
			Category:   "MOVIE",
			Type:       "WEBDL",
			Title:      "Manual Title",
			AltTitle:   "AKA Alt Name",
			Year:       2026,
			Resolution: "1080p",
			Source:     "Web",
			Tag:        "-GRP",
		}, api.NopLogger{})
		markLTManual(t, result.GeneratedName, api.NameRoleTitle)
		subject := api.UploadSubject{
			SourcePath:       "/media/example.mkv",
			ReleaseName:      result.GeneratedName.Render().Name,
			ReleaseNameNoTag: result.NameNoTag,
			GeneratedName:    result.GeneratedName,
			Tag:              "-GRP",
			Identity:         api.ExternalIdentity{SourcePath: "/media/example.mkv", Category: api.CanonicalCategoryMovie, TMDBID: 1},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: "/media/example.mkv",
				TMDB: &api.TMDBMetadata{
					TMDBID:           1,
					Title:            "Provider Title",
					OriginalTitle:    "Titulo Original",
					OriginalLanguage: "es",
				},
			},
			AudioLanguages: []string{"Spanish"},
		}
		got := ltReviewedName(t, subject)
		if strings.Contains(strings.ToUpper(got), "AKA") {
			t.Fatalf("expected AKA to be removed, got %q", got)
		}
		want := "Manual Title 2026 1080p WEB-DL-GRP"
		if got != want {
			t.Fatalf("name = %q, want %q", got, want)
		}
	})

	t.Run("preserves numeric and keyword titles without duplication", func(t *testing.T) {
		for _, title := range []string{"1917", "French Example"} {
			result := metadata.BuildReleaseName(api.ReleaseNameRequest{
				Category:   "MOVIE",
				Type:       "WEBDL",
				Title:      title,
				Year:       2026,
				Resolution: "1080p",
				Source:     "Web",
				Tag:        "-GRP",
			}, api.NopLogger{})
			subject := api.UploadSubject{
				SourcePath:       "lt-source",
				ReleaseName:      result.Name,
				ReleaseNameNoTag: result.NameNoTag,
				GeneratedName:    result.GeneratedName,
				Tag:              "-GRP",
				Identity:         api.ExternalIdentity{SourcePath: "lt-source", Generation: 1, TMDBID: 1, Category: api.CanonicalCategoryMovie},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: "lt-source",
					Generation: 1,
					TMDB:       &api.TMDBMetadata{TMDBID: 1, Category: "MOVIE", Title: title},
				},
				AudioLanguages: []string{"Spanish"},
			}
			got := ltReviewedName(t, subject)
			want := title + " 2026 1080p WEB-DL-GRP"
			if got != want {
				t.Fatalf("title %q: name = %q, want %q", title, got, want)
			}
		}
	})

	t.Run("uses LanguageFacts tracks for CAST, SUBS, and untitled es audio", func(t *testing.T) {
		newMovie := func() api.UploadSubject {
			result := metadata.BuildReleaseName(api.ReleaseNameRequest{
				Category:   "MOVIE",
				Type:       "WEBDL",
				Title:      "Example Movie",
				Year:       2026,
				Resolution: "1080p",
				Source:     "Web",
				Tag:        "-GRP",
			}, api.NopLogger{})
			return api.UploadSubject{
				SourcePath:       "lt-source",
				ReleaseName:      result.Name,
				ReleaseNameNoTag: result.NameNoTag,
				GeneratedName:    result.GeneratedName,
				Tag:              "-GRP",
				Identity:         api.ExternalIdentity{SourcePath: "lt-source", Generation: 1, TMDBID: 1, Category: api.CanonicalCategoryMovie},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: "lt-source",
					Generation: 1,
					TMDB:       &api.TMDBMetadata{TMDBID: 1, Category: "MOVIE", Title: "Example Movie"},
				},
			}
		}

		castSubject := newMovie()
		castSubject.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish"},
					Title:                "Castellano",
				},
			},
		}
		if got, want := ltReviewedName(t, castSubject), "Example Movie 2026 1080p WEB-DL [CAST]-GRP"; got != want {
			t.Fatalf("CAST name = %q, want %q", got, want)
		}

		subsSubject := newMovie()
		subsSubject.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "en",
					Languages:            []string{"English"},
				},
			},
		}
		if got, want := ltReviewedName(t, subsSubject), "Example Movie 2026 1080p WEB-DL [SUBS]-GRP"; got != want {
			t.Fatalf("SUBS name = %q, want %q", got, want)
		}

		untitledES := newMovie()
		untitledES.AudioLanguages = []string{"Spanish"}
		untitledES.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es",
					Languages:            []string{"es"},
				},
			},
		}
		if got, want := ltReviewedName(t, untitledES), "Example Movie 2026 1080p WEB-DL-GRP"; got != want {
			t.Fatalf("untitled es name = %q, want %q", got, want)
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
