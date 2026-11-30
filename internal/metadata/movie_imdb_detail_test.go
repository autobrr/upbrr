// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"path/filepath"
	"testing"

	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/metadata/imdb"
	"github.com/autobrr/upbrr/internal/metadata/tmdb"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestMovieIMDbAutomaticMatchVerifiesDetailType(t *testing.T) {
	for _, tc := range []struct {
		name          string
		kind          string
		alternate     float64
		alternateKind string
		tmdbOrigin    string
		manual        bool
		uncategorized bool
		tentative     bool
		storedEpisode bool
		wantIMDb      int
		wantTMDB      int
	}{
		{
			name:     "matching movie",
			kind:     "movie",
			wantIMDb: 9876,
		},
		{name: "episode", kind: "tvEpisode"},
		{
			name:       "corroborated episode is not offered",
			kind:       "tvEpisode",
			tentative:  true,
			tmdbOrigin: "title",
			wantTMDB:   7890,
		},
		{
			name:       "corroborated movie is accepted",
			kind:       "movie",
			tentative:  true,
			tmdbOrigin: "title",
			wantIMDb:   9876,
			wantTMDB:   7890,
		},
		{
			name:       "unverified corroborated suggestion stays advisory",
			tentative:  true,
			tmdbOrigin: "title",
			wantTMDB:   7890,
		},
		{
			name:          "episode before movie default",
			kind:          "tvEpisode",
			uncategorized: true,
		},
		{
			name:          "confident movie after the default rejects an episode",
			kind:          "tvEpisode",
			uncategorized: true,
			alternate:     0.90,
			wantIMDb:      555001,
		},
		{
			name:          "confirmed alternate episode is not offered",
			kind:          "tvEpisode",
			uncategorized: true,
			alternate:     0.90,
			alternateKind: "tvEpisode",
		},
		{
			name:          "unverified alternate remains advisory",
			kind:          "tvEpisode",
			uncategorized: true,
			alternate:     0.90,
			alternateKind: " ",
		},
		{
			name:          "movie before movie default",
			kind:          "movie",
			uncategorized: true,
			wantIMDb:      9876,
		},
		{
			name:          "known episode no longer makes the movie tentative",
			kind:          "tvEpisode",
			storedEpisode: true,
			alternate:     0.90,
			wantIMDb:      555001,
		},
		{
			name:      "confident alternate",
			kind:      "tvEpisode",
			alternate: 0.90,
			wantIMDb:  555001,
		},
		{
			name:      "weak alternate",
			kind:      "tvEpisode",
			alternate: 0.70,
		},
		{
			name:       "independent TMDB cannot replay episode",
			kind:       "tvEpisode",
			tmdbOrigin: "title",
			wantTMDB:   7890,
		},
		{
			name:       "dependent TMDB is withdrawn",
			kind:       "tvEpisode",
			tmdbOrigin: "reverse",
		},
		{
			name:     "manual episode remains authoritative",
			kind:     "tvEpisode",
			manual:   true,
			wantIMDb: 9876,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &stubIMDB{
				searchResult: imdb.SearchResult{IMDbID: 9876},
				infoFn: func(id string) imdb.Info {
					kind := tc.kind
					if id == "tt0555001" {
						kind = "movie"
						if tc.alternateKind != "" {
							kind = tc.alternateKind
						}
					}
					return imdb.Info{
						IMDbID: id,
						Title:  "Example Movie",
						Type:   kind,
					}
				},
			}
			if tc.alternate > 0 {
				client.searchResult.Candidates = []imdb.Candidate{
					{
						IMDbID:     9876,
						Title:      "Example Movie",
						Confidence: 1,
					},
					{
						IMDbID:     555001,
						Title:      "Example Movie",
						Confidence: tc.alternate,
					},
				}
			}
			if tc.tentative {
				client.searchResult = imdb.SearchResult{
					Tentative: true,
					Candidates: []imdb.Candidate{{
						IMDbID:     9876,
						Title:      "Example Movie",
						Confidence: 0.70,
					}},
				}
			}
			tmdbClient := &stubTMDB{}
			switch tc.tmdbOrigin {
			case "title":
				tmdbClient.searchOutcome = tmdb.SearchOutcome{TMDBID: 7890, Category: "MOVIE"}
			case "reverse":
				tmdbClient.findFn = func(input tmdb.FindInput) (tmdb.FindResult, error) {
					if input.IMDbID == "tt0009876" {
						return tmdb.FindResult{TMDBID: 7890, Category: "MOVIE"}, nil
					}
					return tmdb.FindResult{}, nil
				}
			}
			tmdbClient.metadata = tmdb.MetadataResult{
				Title:          "Example Movie",
				TMDBType:       "MOVIE",
				IMDbID:         9876,
				ExternalIMDbID: 9876,
			}
			service := newTestService(t, &fakeRepo{}, WithIMDBClient(client),
				WithTMDBClient(tmdbClient), WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
			input := preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Movie.2026.1080p-GRP.mkv"),
				MediaInfoCategory: "MOVIE",
				Release: api.ReleaseInfo{
					Category: "MOVIE",
					Title:    "Example Movie",
					Year:     2026,
				},
			}
			if tc.uncategorized {
				input.MediaInfoCategory, input.Release.Category = "", ""
			}
			if tc.storedEpisode {
				client.searchResult.IMDbID = 0
				client.searchResult.Tentative = true
				client.searchResult.Candidates[0].Confidence = 0.95
				input.StoredDataFresh = true
				input.SourceFingerprint = "one"
				input.Identity = api.ExternalIdentity{
					SourcePath: input.SourcePath,
					IMDBID:     9876,
					Category:   api.CanonicalCategoryMovie,
					Resolution: api.IdentityResolutionKey{
						SourceFingerprint: input.SourceFingerprint,
						ContractVersion:   externalidentity.ContractVersion,
					},
				}
				input.ProviderMetadata = api.SourceScopedMetadata{
					SourcePath: input.SourcePath,
					IMDB:       &api.IMDBMetadata{IMDBID: 9876, Type: "tvEpisode"},
				}
			}
			if tc.manual {
				input.ExternalIDOverrides.IMDBID = new(9876)
			}
			result, err := service.resolveExternalIdentity(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if client.infoCalls == 0 || !tc.manual && client.searchCalls == 0 {
				t.Fatalf("expected detail verification and automatic search when applicable; got %d detail and %d search calls", client.infoCalls, client.searchCalls)
			}
			if tc.uncategorized && tc.alternate > 0 && client.infoCalls != 2 {
				t.Errorf("IMDb detail lookups = %d, want one for the episode and one for the alternate", client.infoCalls)
			}
			if result.Identity.Category != api.CanonicalCategoryMovie {
				t.Errorf("category = %s, want movie", result.Identity.Category)
			}
			if result.Identity.IMDBID != tc.wantIMDb || result.Identity.TMDBID != tc.wantTMDB {
				t.Errorf("IMDb/TMDB identity = %d/%d, want %d/%d", result.Identity.IMDBID, result.Identity.TMDBID, tc.wantIMDb, tc.wantTMDB)
			}
			got := result.ProviderMetadata.IMDB
			if tc.wantIMDb == 0 && got != nil || tc.wantIMDb != 0 && (got == nil || got.IMDBID != tc.wantIMDb) {
				t.Errorf("IMDb metadata = %#v for wanted ID %d", got, tc.wantIMDb)
			}
			var originalOffered, alternateOffered bool
			for _, candidate := range result.ExternalIdentityCandidates {
				if candidate.Provider != api.IdentityProviderIMDB {
					continue
				}
				if tc.kind == "tvEpisode" && !tc.manual && candidate.ID == 9876 {
					t.Error("rejected episode remains available as an IMDb candidate")
				}
				originalOffered = originalOffered || candidate.ID == 9876
				alternateOffered = alternateOffered || candidate.ID == 555001
			}
			if tc.tentative && tc.kind == "" && !originalOffered {
				t.Error("unverified IMDb suggestion should remain advisory")
			}
			if tc.alternate > 0 && alternateOffered != (tc.alternateKind != "tvEpisode") {
				t.Errorf("alternate offered = %v for IMDb detail type %q", alternateOffered, tc.alternateKind)
			}
		})
	}
}
