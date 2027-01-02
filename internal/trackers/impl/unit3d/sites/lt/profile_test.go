// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"path/filepath"
	"slices"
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
			name: "stale TMDB origin country is ignored for asian drama",
			meta: api.UploadSubject{
				SourcePath: filepath.Join(t.TempDir(), "current.mkv"),
				Type:       "WEBDL",
				Identity: api.ExternalIdentity{
					SourcePath: "current.mkv",
					Generation: 2,
					Category:   api.CanonicalCategoryTV,
				},
				EffectiveMetadata: api.EffectiveMetadata{
					Genres:           []string{"Drama"},
					GenresProvenance: api.FactProvenanceManual,
				},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: "stale.mkv",
					Generation: 1,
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

func newLTMovieSubject(t *testing.T, title, tag string) api.UploadSubject {
	t.Helper()
	sourcePath := filepath.Join(t.TempDir(), "example.mkv")
	result := metadata.BuildReleaseName(api.ReleaseNameRequest{
		Category:   "MOVIE",
		Type:       "WEBDL",
		Title:      title,
		Year:       2026,
		Resolution: "1080p",
		Source:     "Web",
		Tag:        tag,
	}, api.NopLogger{})
	return api.UploadSubject{
		SourcePath:       sourcePath,
		ReleaseName:      result.Name,
		ReleaseNameNoTag: result.NameNoTag,
		GeneratedName:    result.GeneratedName,
		Tag:              tag,
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			Generation: 1,
			TMDBID:     1,
			Category:   api.CanonicalCategoryMovie,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			Generation: 1,
			TMDB: &api.TMDBMetadata{
				TMDBID:   1,
				Category: "MOVIE",
				Title:    title,
			},
		},
	}
}

func TestStructuredReleaseNamePolicy(t *testing.T) {
	t.Run("omits episode title without touching matching group tag", func(t *testing.T) {
		sourcePath := filepath.Join(t.TempDir(), "episode.mkv")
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
			SourcePath:       sourcePath,
			ReleaseName:      result.Name,
			ReleaseNameNoTag: result.NameNoTag,
			GeneratedName:    result.GeneratedName,
			Tag:              "-PilotGRP",
			Identity: api.ExternalIdentity{
				SourcePath: sourcePath,
				Generation: 1,
				TMDBID:     1,
				Category:   api.CanonicalCategoryTV,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: sourcePath,
				Generation: 1,
				TMDB: &api.TMDBMetadata{
					TMDBID:   1,
					Category: "TV",
					Title:    "Example Series",
				},
			},
			LanguageFacts: api.LanguageFacts{
				Tracks: []api.MediaTrackFacts{
					{
						Kind:                 api.MediaTrackAudio,
						MediaInfoLanguageTag: "en",
						Languages:            []string{"English"},
					},
				},
			},
		}
		got := ltReviewedName(t, subject)
		want := "Example Series S01E01 1080p WEB-DL [SUBS]-PilotGRP"
		if got != want {
			t.Fatalf("name = %q, want %q", got, want)
		}
	})

	t.Run("removes automatic AKA and preserves manual title", func(t *testing.T) {
		sourcePath := filepath.Join(t.TempDir(), "example.mkv")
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
			SourcePath:       sourcePath,
			ReleaseName:      result.GeneratedName.Render().Name,
			ReleaseNameNoTag: result.NameNoTag,
			GeneratedName:    result.GeneratedName,
			Tag:              "-GRP",
			Identity: api.ExternalIdentity{
				SourcePath: sourcePath,
				Generation: 1,
				TMDBID:     1,
				Category:   api.CanonicalCategoryMovie,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: sourcePath,
				Generation: 1,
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
			subject := newLTMovieSubject(t, title, "-GRP")
			subject.AudioLanguages = []string{"Spanish"}
			got := ltReviewedName(t, subject)
			want := title + " 2026 1080p WEB-DL-GRP"
			if got != want {
				t.Fatalf("title %q: name = %q, want %q", title, got, want)
			}
		}
	})

	t.Run("uses LanguageFacts tracks for CAST, SUBS, and untitled es audio", func(t *testing.T) {
		castSubject := newLTMovieSubject(t, "Example Movie", "-GRP")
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

		subsSubject := newLTMovieSubject(t, "Example Movie", "-GRP")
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

		untitledES := newLTMovieSubject(t, "Example Movie", "-GRP")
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

	t.Run("inserts language marker when group tag is empty", func(t *testing.T) {
		subject := newLTMovieSubject(t, "Example Movie", "")
		subject.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish [es-ES]"},
					Title:                "Castellano",
				},
			},
		}
		if got, want := ltReviewedName(t, subject), "Example Movie 2026 1080p WEB-DL [CAST]"; got != want {
			t.Fatalf("untagged CAST name = %q, want %q", got, want)
		}
	})

	t.Run("omits SUBS when audio language is unknown and adds it when audio is absent", func(t *testing.T) {
		untaggedTrack := newLTMovieSubject(t, "Example Movie", "-GRP")
		untaggedTrack.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind: api.MediaTrackAudio,
				},
			},
		}
		if got, want := ltReviewedName(t, untaggedTrack), "Example Movie 2026 1080p WEB-DL-GRP"; got != want {
			t.Fatalf("untagged audio track name = %q, want %q", got, want)
		}

		noEvidence := newLTMovieSubject(t, "Example Movie", "-GRP")
		if got, want := ltReviewedName(t, noEvidence), "Example Movie 2026 1080p WEB-DL-GRP"; got != want {
			t.Fatalf("no audio evidence name = %q, want %q", got, want)
		}

		audioAbsent := newLTMovieSubject(t, "Example Movie", "-GRP")
		audioAbsent.LanguageFacts = api.LanguageFacts{AudioAbsent: true}
		if got, want := ltReviewedName(t, audioAbsent), "Example Movie 2026 1080p WEB-DL [SUBS]-GRP"; got != want {
			t.Fatalf("audio absent name = %q, want %q", got, want)
		}
	})

	t.Run("respects manual track language corrections", func(t *testing.T) {
		correctedToEnglish := newLTMovieSubject(t, "Example Movie", "-GRP")
		correctedToEnglish.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					DetectedLanguages:    []string{"es-ES"},
					Languages:            []string{"English"},
					LanguageProvenance:   api.FactProvenanceManual,
				},
			},
		}
		if got, want := ltReviewedName(t, correctedToEnglish), "Example Movie 2026 1080p WEB-DL [SUBS]-GRP"; got != want {
			t.Fatalf("manual English correction name = %q, want %q", got, want)
		}

		correctedToCast := newLTMovieSubject(t, "Example Movie", "-GRP")
		correctedToCast.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "en",
					Languages:            []string{"Spanish [es-ES]"},
					LanguageProvenance:   api.FactProvenanceManual,
				},
			},
		}
		if got, want := ltReviewedName(t, correctedToCast), "Example Movie 2026 1080p WEB-DL [CAST]-GRP"; got != want {
			t.Fatalf("manual Castilian correction name = %q, want %q", got, want)
		}
	})

	t.Run("handles regional tags, latin code, and word boundaries", func(t *testing.T) {
		esESAndAR := newLTMovieSubject(t, "Example Movie", "-GRP")
		esESAndAR.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish [es-ES]"},
				},
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-AR",
					Languages:            []string{"Spanish [es-AR]"},
				},
			},
		}
		if got, want := ltReviewedName(t, esESAndAR), "Example Movie 2026 1080p WEB-DL-GRP"; got != want {
			t.Fatalf("es-ES + es-AR name = %q, want %q", got, want)
		}

		latinAudio := newLTMovieSubject(t, "Example Movie", "-GRP")
		latinAudio.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "lat",
					Languages:            []string{"Latin"},
				},
			},
		}
		if got, want := ltReviewedName(t, latinAudio), "Example Movie 2026 1080p WEB-DL [SUBS]-GRP"; got != want {
			t.Fatalf("latin audio name = %q, want %q", got, want)
		}

		translationTitle := newLTMovieSubject(t, "Example Movie", "-GRP")
		translationTitle.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish [es-ES]"},
					Title:                "Castellano - Translation",
				},
			},
		}
		if got, want := ltReviewedName(t, translationTitle), "Example Movie 2026 1080p WEB-DL [CAST]-GRP"; got != want {
			t.Fatalf("translation title name = %q, want %q", got, want)
		}
	})

	t.Run("handles Spanish-original works and manual original-language clear", func(t *testing.T) {
		spanishOriginal := newLTMovieSubject(t, "Example Movie", "-GRP")
		spanishOriginal.ProviderMetadata.TMDB.OriginalLanguage = "es"
		spanishOriginal.ProviderMetadata.TMDB.OriginalTitle = "Pelicula de Ejemplo"
		spanishOriginal.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish [es-ES]"},
					Title:                "Castellano",
				},
			},
		}
		if got, want := ltReviewedName(t, spanishOriginal), "Pelicula de Ejemplo 2026 1080p WEB-DL-GRP"; got != want {
			t.Fatalf("Spanish original name = %q, want %q", got, want)
		}

		clearedOriginalLang := newLTMovieSubject(t, "Example Movie", "-GRP")
		clearedOriginalLang.ProviderMetadata.TMDB.OriginalLanguage = "es"
		clearedOriginalLang.ProviderMetadata.TMDB.OriginalTitle = "Pelicula de Ejemplo"
		clearedOriginalLang.EffectiveMetadata.OriginalLanguageProvenance = api.FactProvenanceManualEmpty
		clearedOriginalLang.LanguageFacts = api.LanguageFacts{
			Tracks: []api.MediaTrackFacts{
				{
					Kind:                 api.MediaTrackAudio,
					MediaInfoLanguageTag: "es-ES",
					Languages:            []string{"Spanish [es-ES]"},
					Title:                "Castellano",
				},
			},
		}
		if got, want := ltReviewedName(t, clearedOriginalLang), "Example Movie 2026 1080p WEB-DL [CAST]-GRP"; got != want {
			t.Fatalf("cleared original language name = %q, want %q", got, want)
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
				IMDBID:   1234567,
				TVDBID:   10,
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
			MediaInfoTextReady: true,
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
		failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), reg, "LT", subject, nil)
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
		failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), reg, "LT", subject, nil)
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
		failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), reg, "LT", subject, nil)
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

func TestBannedGroupsIncludesWikiBlacklist(t *testing.T) {
	groups := BannedGroups()
	for _, want := range []string{"BTM", "EVO", "ZAX"} {
		if !slices.Contains(groups, want) {
			t.Fatalf("BannedGroups() = %v, missing %q", groups, want)
		}
	}
}

func TestMetadataPolicyAndExternalSubsRules(t *testing.T) {
	reg := trackers.NewRegistry()
	if err := reg.Register(unit3d.NewWithProfile(Profile())); err != nil {
		t.Fatalf("register: %v", err)
	}

	hasRule := func(failures []api.RuleFailure, rule string, disposition api.RuleDisposition) bool {
		for _, f := range failures {
			if f.Rule == rule && (disposition == "" || f.Disposition == disposition) {
				return true
			}
		}
		return false
	}

	t.Run("movie requires TMDB and IMDb ID", func(t *testing.T) {
		noTMDB := api.NewTrackerValidationSubject(api.UploadSubject{
			Type:           "WEBDL",
			Release:        api.ReleaseInfo{Type: "WEBDL", Resolution: "1080p"},
			Identity:       api.ExternalIdentity{IMDBID: 1234567, Category: api.CanonicalCategoryMovie},
			AudioLanguages: []string{"Spanish"},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable,
			},
		}, "LT")
		failures, err := trackers.EvaluateTrackerValidationWithRegistry(t.Context(), reg, "LT", noTMDB, api.NopLogger{})
		if err != nil {
			t.Fatalf("evaluate without TMDB: %v", err)
		}
		if !hasRule(failures, "require_metadata_id", api.RuleDispositionStrict) {
			t.Fatalf("expected strict require_metadata_id for missing TMDB, got %+v", failures)
		}

		uploadSubject := api.UploadSubject{
			Type:              "WEBDL",
			MediaInfoTextPath: filepath.Join(t.TempDir(), "mediainfo.txt"),
			Release:           api.ReleaseInfo{Type: "WEBDL", Resolution: "1080p"},
			Identity:          api.ExternalIdentity{TMDBID: 1, Category: api.CanonicalCategoryMovie},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{TMDBID: 1, Title: "Example Movie"},
			},
			AudioLanguages: []string{"Spanish"},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable,
			},
		}
		subject := api.NewTrackerValidationSubject(uploadSubject, "LT")
		failures, err = trackers.EvaluateTrackerValidationWithRegistry(t.Context(), reg, "LT", subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		if !hasRule(failures, "lt_imdb_id", api.RuleDispositionWaivable) {
			t.Fatalf("expected waivable lt_imdb_id for missing IMDb ID, got %+v", failures)
		}

		blocking, err := trackers.FirstBlockingRuleFailure("LT", failures, api.WorkflowExecutionModeNormal, nil)
		if err != nil {
			t.Fatalf("first blocking without approval: %v", err)
		}
		if blocking == nil || blocking.Rule != "lt_imdb_id" {
			t.Fatalf("expected unapproved missing IMDb ID to block on lt_imdb_id, got %+v", blocking)
		}

		fp, err := trackers.WaivableRuleFailureFingerprint("LT", failures)
		if err != nil {
			t.Fatalf("fingerprint waivable failures: %v", err)
		}
		projection := &api.TrackerReleaseProjection{
			WaivableRuleFingerprint:      fp,
			RuleAuthorizationFingerprint: fp,
		}
		blocking, err = trackers.FirstBlockingRuleFailure("LT", failures, api.WorkflowExecutionModeNormal, projection)
		if err != nil {
			t.Fatalf("first blocking with approval: %v", err)
		}
		if blocking != nil {
			t.Fatalf("expected authorized missing IMDb ID to pass, got %+v", blocking)
		}

		uploadSubject.Identity.IMDBID = 1234567
		subject = api.NewTrackerValidationSubject(uploadSubject, "LT")
		failures, err = trackers.EvaluateTrackerValidationWithRegistry(t.Context(), reg, "LT", subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("evaluate with IMDb: %v", err)
		}
		if hasRule(failures, "lt_imdb_id", "") {
			t.Fatalf("unexpected lt_imdb_id failure for movie with TMDB+IMDb: %+v", failures)
		}
	})

	t.Run("TV requires TMDB, IMDb ID, and TVDB ID", func(t *testing.T) {
		uploadSubject := api.UploadSubject{
			Type:              "WEBDL",
			MediaInfoTextPath: filepath.Join(t.TempDir(), "mediainfo.txt"),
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
				IMDBID:   1234567,
				Category: api.CanonicalCategoryTV,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{TMDBID: 1, Title: "Example Series"},
			},
			AudioLanguages: []string{"Spanish"},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable,
			},
		}
		subject := api.NewTrackerValidationSubject(uploadSubject, "LT")
		failures, err := trackers.EvaluateTrackerValidationWithRegistry(t.Context(), reg, "LT", subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		if !hasRule(failures, "lt_tvdb_id", api.RuleDispositionWaivable) {
			t.Fatalf("expected waivable lt_tvdb_id for missing TVDB ID, got %+v", failures)
		}

		blocking, err := trackers.FirstBlockingRuleFailure("LT", failures, api.WorkflowExecutionModeNormal, nil)
		if err != nil {
			t.Fatalf("first blocking without approval: %v", err)
		}
		if blocking == nil || blocking.Rule != "lt_tvdb_id" {
			t.Fatalf("expected unapproved missing TVDB ID to block on lt_tvdb_id, got %+v", blocking)
		}

		fp, err := trackers.WaivableRuleFailureFingerprint("LT", failures)
		if err != nil {
			t.Fatalf("fingerprint waivable failures: %v", err)
		}
		projection := &api.TrackerReleaseProjection{
			WaivableRuleFingerprint:      fp,
			RuleAuthorizationFingerprint: fp,
		}
		blocking, err = trackers.FirstBlockingRuleFailure("LT", failures, api.WorkflowExecutionModeNormal, projection)
		if err != nil {
			t.Fatalf("first blocking with approval: %v", err)
		}
		if blocking != nil {
			t.Fatalf("expected authorized missing TVDB ID to pass, got %+v", blocking)
		}

		uploadSubject.Identity.TVDBID = 10
		subject = api.NewTrackerValidationSubject(uploadSubject, "LT")
		failures, err = trackers.EvaluateTrackerValidationWithRegistry(t.Context(), reg, "LT", subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("evaluate with TVDB: %v", err)
		}
		if hasRule(failures, "lt_tvdb_id", "") {
			t.Fatalf("unexpected lt_tvdb_id failure for TV with TMDB+IMDb+TVDB: %+v", failures)
		}
	})

	t.Run("external subtitles are blocked", func(t *testing.T) {
		subject := api.RuleSubject{
			ReleaseName: "Example.Movie.2026.1080p.WEB-DL.extsub-GRP",
			Type:        "WEBDL",
			Release:     api.ReleaseInfo{Type: "WEBDL", Resolution: "1080p"},
			Identity: api.ExternalIdentity{
				TMDBID:   1,
				IMDBID:   1234567,
				Category: api.CanonicalCategoryMovie,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{TMDBID: 1, Title: "Example Movie"},
			},
			AudioLanguages: []string{"Spanish"},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable,
			},
			MediaInfoTextReady: true,
		}
		failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), reg, "LT", subject, nil)
		if err != nil {
			t.Fatalf("evaluate: %v", err)
		}
		if !hasRule(failures, "block_external_subs", "") {
			t.Fatalf("expected block_external_subs failure, got %+v", failures)
		}
	})
}

func TestValidationPolicyWikiConstraints(t *testing.T) {
	policy := ValidationPolicy()
	hasRule := func(failures []api.RuleFailure, rule string, disposition api.RuleDisposition) bool {
		for _, f := range failures {
			if f.Rule == rule && f.Disposition == disposition {
				return true
			}
		}
		return false
	}

	t.Run("staff LatTeam group warns unless internal", func(t *testing.T) {
		subject := api.TrackerValidationSubject{
			Tag: "-LatTeam",
		}
		failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		if !hasRule(failures, "lt_staff_group", api.RuleDispositionWaivable) {
			t.Fatalf("expected waivable lt_staff_group, got %+v", failures)
		}

		subject.Internal = true
		failures, err = policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check internal: %v", err)
		}
		if hasRule(failures, "lt_staff_group", api.RuleDispositionWaivable) {
			t.Fatalf("did not expect lt_staff_group for internal upload, got %+v", failures)
		}
	})

	t.Run("archives and separate extras fail strictly", func(t *testing.T) {
		subject := api.TrackerValidationSubject{
			PackageFacts: api.PackageFacts{
				Status:           api.MetadataEvidenceStatusComplete,
				ArchiveFileCount: 1,
				Extensions:       []string{".rar"},
			},
		}
		failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check archive: %v", err)
		}
		if !hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_package_files for archive, got %+v", failures)
		}

		subject.PackageFacts = api.PackageFacts{
			Status:     api.MetadataEvidenceStatusComplete,
			ExtraKinds: []api.PackageFileKind{api.PackageFileKindImage},
		}
		failures, err = policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check extra: %v", err)
		}
		if !hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_package_files for separate image, got %+v", failures)
		}
	})

	t.Run("allows selected media named Sample or Proof and blocks separate extras", func(t *testing.T) {
		for _, filename := range []string{
			"Sample.Title.2026.1080p.WEB-DL-GRP.mkv",
			"Proof.of.Concept.2026.1080p.WEB-DL-GRP.mkv",
		} {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, filename)
			uploadSubject := api.UploadSubject{
				SourcePath:  dir,
				VideoPath:   mainPath,
				ReleaseName: strings.TrimSuffix(filename, ".mkv"),
				FileList:    []string{mainPath},
				PackageInventory: api.PackageInventory{
					Status: api.MetadataEvidenceStatusComplete,
					Scope:  api.SubmissionContentScopeSingleFile,
					Files:  []string{mainPath},
				},
			}
			subject := api.NewTrackerValidationSubject(uploadSubject, "LT")
			failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check selected %s: %v", filename, err)
			}
			if hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
				t.Fatalf("did not expect strict lt_package_files for selected media %s, got %+v", filename, failures)
			}
		}

		for _, extra := range []struct {
			name    string
			relPath string
		}{
			{name: "separate sample video", relPath: filepath.Join("Sample", "sample.mkv")},
			{name: "separate proof image", relPath: filepath.Join("Proof", "proof.jpg")},
		} {
			dir := t.TempDir()
			mainPath := filepath.Join(dir, "Proof.of.Concept.2026.1080p.WEB-DL-GRP.mkv")
			extraPath := filepath.Join(dir, extra.relPath)
			uploadSubject := api.UploadSubject{
				SourcePath:  dir,
				VideoPath:   mainPath,
				ReleaseName: "Proof.of.Concept.2026.1080p.WEB-DL-GRP",
				FileList:    []string{mainPath, extraPath},
				PackageInventory: api.PackageInventory{
					Status: api.MetadataEvidenceStatusComplete,
					Scope:  api.SubmissionContentScopeFileSet,
					Files:  []string{mainPath, extraPath},
				},
			}
			subject := api.NewTrackerValidationSubject(uploadSubject, "LT")
			failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check %s: %v", extra.name, err)
			}
			if !hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
				t.Fatalf("expected strict lt_package_files for %s, got %+v", extra.name, failures)
			}
		}

		packDir := t.TempDir()
		ep1 := filepath.Join(packDir, "Example.Show.S01E01.1080p.WEB-DL-GRP.mkv")
		ep2 := filepath.Join(packDir, "Example.Show.S01E02.Proof.of.Love.1080p.WEB-DL-GRP.mkv")
		ep3 := filepath.Join(packDir, "Example.Show.S01E03.Sample.Title.1080p.WEB-DL-GRP.mkv")
		packFiles := []string{ep1, ep2, ep3}
		packSubject := api.NewTrackerValidationSubject(api.UploadSubject{
			SourcePath:  packDir,
			VideoPath:   ep1,
			TVPack:      true,
			ReleaseName: "Example.Show.S01.1080p.WEB-DL-GRP",
			FileList:    packFiles,
			MediaFileFacts: api.MediaFileFacts{
				Files: []api.MediaFileFact{
					{FileName: filepath.Base(ep1), Primary: true},
					{FileName: filepath.Base(ep2)},
					{FileName: filepath.Base(ep3)},
				},
			},
			PackageInventory: api.PackageInventory{
				Status: api.MetadataEvidenceStatusComplete,
				Scope:  api.SubmissionContentScopeFileSet,
				Files:  packFiles,
			},
		}, "LT")
		failures, err := policy.Check(t.Context(), packSubject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check TV pack episodes named Proof/Sample: %v", err)
		}
		if hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
			t.Fatalf("did not expect strict lt_package_files for selected episode files, got %+v", failures)
		}

		for _, extraName := range []string{
			"Example.Show.S01E02.sample.mkv",
			"Example.Show.S01E02.sample.1080p.mkv",
		} {
			epExtra := filepath.Join(packDir, extraName)
			packWithExtra := append(slices.Clone(packFiles), epExtra)
			packExtraSubject := api.NewTrackerValidationSubject(api.UploadSubject{
				SourcePath:  packDir,
				VideoPath:   ep1,
				TVPack:      true,
				ReleaseName: "Example.Show.S01.1080p.WEB-DL-GRP",
				FileList:    packWithExtra,
				MediaFileFacts: api.MediaFileFacts{
					Files: []api.MediaFileFact{
						{FileName: filepath.Base(ep1), Primary: true},
						{FileName: filepath.Base(ep2)},
						{FileName: filepath.Base(ep3)},
					},
				},
				PackageInventory: api.PackageInventory{
					Status: api.MetadataEvidenceStatusComplete,
					Scope:  api.SubmissionContentScopeFileSet,
					Files:  packWithExtra,
				},
			}, "LT")
			failures, err = policy.Check(t.Context(), packExtraSubject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check TV pack with extra %s: %v", extraName, err)
			}
			if !hasRule(failures, "lt_package_files", api.RuleDispositionStrict) {
				t.Fatalf("expected strict lt_package_files for TV pack extra %s, got %+v", extraName, failures)
			}
		}
	})

	t.Run("separate subtitle files fail without extsub name", func(t *testing.T) {
		dir := t.TempDir()
		uploadSubject := api.UploadSubject{
			SourcePath:  dir,
			ReleaseName: "Example.Movie.2026.1080p.WEB-DL-GRP",
			FileList: []string{
				filepath.Join(dir, "Example.Movie.2026.1080p.WEB-DL-GRP.mkv"),
				filepath.Join(dir, "Example.Movie.2026.1080p.WEB-DL-GRP.srt"),
			},
		}
		projected := api.NewTrackerValidationSubject(uploadSubject, "LT")
		failures, err := policy.Check(t.Context(), projected, api.NopLogger{})
		if err != nil {
			t.Fatalf("check projected subtitle: %v", err)
		}
		if !hasRule(failures, "lt_external_subtitles", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_external_subtitles for .srt file, got %+v", failures)
		}

		discSubject := api.TrackerValidationSubject{
			DiscType:    "BDMV",
			Type:        "DISC",
			ReleaseName: "Example.Movie.2026.COMPLETE.BLURAY-GRP",
			PackageFacts: api.PackageFacts{
				Status:                    api.MetadataEvidenceStatusComplete,
				ExternalSubtitleFileCount: 1,
			},
		}
		failures, err = policy.Check(t.Context(), discSubject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check disc subtitle: %v", err)
		}
		if !hasRule(failures, "lt_external_subtitles", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_external_subtitles for full-disc subtitle file, got %+v", failures)
		}
	})

	t.Run("multi-season pack fails strictly", func(t *testing.T) {
		subject := api.TrackerValidationSubject{
			TVPack: true,
			PackageFacts: api.PackageFacts{
				Status:          api.MetadataEvidenceStatusComplete,
				DetectedSeasons: []int{1, 2},
			},
		}
		failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		if !hasRule(failures, "lt_multi_season_pack", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_multi_season_pack, got %+v", failures)
		}
	})

	t.Run("non-ISO 3D full-disc fails strictly", func(t *testing.T) {
		subject := api.TrackerValidationSubject{
			DiscType: "BDMV",
			Type:     "DISC",
			Is3D:     "3D",
			PackageFacts: api.PackageFacts{
				Status:     api.MetadataEvidenceStatusComplete,
				Extensions: []string{".m2ts"},
			},
		}
		failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check: %v", err)
		}
		if !hasRule(failures, "lt_3d_disc_iso", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_3d_disc_iso, got %+v", failures)
		}

		subject.PackageFacts.Extensions = []string{".iso"}
		failures, err = policy.Check(t.Context(), subject, api.NopLogger{})
		if err != nil {
			t.Fatalf("check iso: %v", err)
		}
		if hasRule(failures, "lt_3d_disc_iso", api.RuleDispositionStrict) {
			t.Fatalf("did not expect lt_3d_disc_iso for ISO, got %+v", failures)
		}

		mixed := subject
		mixed.PackageFacts.Extensions = []string{".iso", ".m2ts"}
		failures, err = policy.Check(t.Context(), mixed, api.NopLogger{})
		if err != nil {
			t.Fatalf("check mixed iso and m2ts: %v", err)
		}
		if !hasRule(failures, "lt_3d_disc_iso", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_3d_disc_iso for ISO mixed with m2ts, got %+v", failures)
		}

		withMedia := subject
		withMedia.PackageFacts.MediaFileCount = 1
		failures, err = policy.Check(t.Context(), withMedia, api.NopLogger{})
		if err != nil {
			t.Fatalf("check iso with media count: %v", err)
		}
		if !hasRule(failures, "lt_3d_disc_iso", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_3d_disc_iso for ISO with extra media files, got %+v", failures)
		}

		incomplete := subject
		incomplete.PackageFacts.Status = api.MetadataEvidenceStatusPartial
		failures, err = policy.Check(t.Context(), incomplete, api.NopLogger{})
		if err != nil {
			t.Fatalf("check incomplete 3d disc: %v", err)
		}
		if !hasRule(failures, "lt_3d_disc_iso", api.RuleDispositionAdvisory) {
			t.Fatalf("expected advisory lt_3d_disc_iso for incomplete package evidence, got %+v", failures)
		}
	})

	t.Run("software requires staff authorization", func(t *testing.T) {
		for _, releaseType := range []string{"APP", "Application", "SOFTWARE"} {
			subject := api.TrackerValidationSubject{Type: releaseType}
			failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check %s: %v", releaseType, err)
			}
			if !hasRule(failures, "lt_block_software", api.RuleDispositionWaivable) {
				t.Fatalf("expected waivable lt_block_software for %s, got %+v", releaseType, failures)
			}

			staffSubject := api.TrackerValidationSubject{Type: releaseType, Internal: true}
			failures, err = policy.Check(t.Context(), staffSubject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check staff %s: %v", releaseType, err)
			}
			if hasRule(failures, "lt_block_software", api.RuleDispositionWaivable) {
				t.Fatalf("did not expect lt_block_software for staff %s, got %+v", releaseType, failures)
			}
		}

		fallback := api.TrackerValidationSubject{Release: api.ReleaseInfo{Type: "SOFTWARE"}}
		failures, err := policy.Check(t.Context(), fallback, api.NopLogger{})
		if err != nil {
			t.Fatalf("check Release.Type fallback: %v", err)
		}
		if !hasRule(failures, "lt_block_software", api.RuleDispositionWaivable) {
			t.Fatalf("expected waivable lt_block_software for Release.Type SOFTWARE, got %+v", failures)
		}
	})

	t.Run("non-disc requires three hosted screenshots and disc checks report kind", func(t *testing.T) {
		nonDisc := api.TrackerValidationSubject{
			Type: "WEBDL",
			AssetFacts: api.AssetFacts{
				MediaInfoText: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  true,
					Count:  1,
				},
				HostedScreenshots: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  true,
					Count:  2,
				},
			},
		}
		failures, err := policy.Check(t.Context(), nonDisc, api.NopLogger{})
		if err != nil {
			t.Fatalf("check 2 screenshots: %v", err)
		}
		if !hasRule(failures, "lt_required_assets_hosted_screenshot", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_required_assets_hosted_screenshot for 2 images, got %+v", failures)
		}

		nonDisc.AssetFacts.HostedScreenshots.Count = 3
		failures, err = policy.Check(t.Context(), nonDisc, api.NopLogger{})
		if err != nil {
			t.Fatalf("check 3 screenshots: %v", err)
		}
		if hasRule(failures, "lt_required_assets_hosted_screenshot", api.RuleDispositionStrict) ||
			hasRule(failures, "lt_required_assets_mediainfo_text", api.RuleDispositionStrict) {
			t.Fatalf("did not expect strict asset failures for complete non-disc assets, got %+v", failures)
		}

		fullDisc := api.TrackerValidationSubject{
			DiscType: "BDMV",
			Type:     "DISC",
			AssetFacts: api.AssetFacts{
				BDInfo: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  true,
					Count:  1,
				},
				HostedScreenshots: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  false,
					Count:  0,
				},
			},
		}
		failures, err = policy.Check(t.Context(), fullDisc, api.NopLogger{})
		if err != nil {
			t.Fatalf("check full-disc assets: %v", err)
		}
		if hasRule(failures, "lt_required_assets_hosted_screenshot", api.RuleDispositionStrict) ||
			hasRule(failures, "lt_required_assets_hosted_screenshot", api.RuleDispositionAdvisory) {
			t.Fatalf("did not expect hosted screenshot requirement for full-disc, got %+v", failures)
		}
		if hasRule(failures, "lt_required_assets_bdinfo", api.RuleDispositionStrict) {
			t.Fatalf("did not expect strict bdinfo failure when ready, got %+v", failures)
		}

		dvdDisc := api.TrackerValidationSubject{
			DiscType: "DVD",
			Type:     "DISC",
			AssetFacts: api.AssetFacts{
				MediaInfoText: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  true,
					Count:  1,
				},
				DVDVOBMediaInfo: api.AssetEvidence{
					Status: api.MetadataEvidenceStatusComplete,
					Ready:  false,
					Count:  0,
				},
			},
		}
		failures, err = policy.Check(t.Context(), dvdDisc, api.NopLogger{})
		if err != nil {
			t.Fatalf("check dvd assets: %v", err)
		}
		if !hasRule(failures, "lt_required_assets_dvd_vob_mediainfo", api.RuleDispositionStrict) {
			t.Fatalf("expected strict lt_required_assets_dvd_vob_mediainfo for missing DVD VOB MediaInfo, got %+v", failures)
		}
	})

	t.Run("prohibited sources fail strictly", func(t *testing.T) {
		for _, source := range []string{"HDRip", "CAM", "WEB-Scr", "HD-TC", "DVDSCRRiP", "WebHDRiP"} {
			subject := api.TrackerValidationSubject{
				Source: source,
			}
			failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check %s: %v", source, err)
			}
			if !hasRule(failures, "lt_prohibited_source", api.RuleDispositionStrict) {
				t.Fatalf("expected strict lt_prohibited_source for %s, got %+v", source, failures)
			}
		}

		for _, filename := range []string{
			"Example.Movie.2026.1080p.HDTC-GRP.mkv",
			"Example.Movie.2026.1080p.WEBSCR-GRP.mkv",
		} {
			parsed := metadata.ParseReleaseInfo(filepath.Join(t.TempDir(), filename))
			subject := api.NewTrackerValidationSubject(api.UploadSubject{
				Source:  parsed.Source,
				Type:    parsed.Type,
				Release: parsed,
			}, "LT")
			failures, err := policy.Check(t.Context(), subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("check %s: %v", filename, err)
			}
			if !hasRule(failures, "lt_prohibited_source", api.RuleDispositionStrict) {
				t.Fatalf("expected strict lt_prohibited_source for %s (parsed source=%q type=%q), got %+v", filename, parsed.Source, parsed.Type, failures)
			}
		}
	})
}
