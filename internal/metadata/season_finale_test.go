// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/autobrr/upbrr/internal/metadata/tmdb"
	"github.com/autobrr/upbrr/internal/metadata/tvmaze"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestResolveSeasonFinaleEvidence(t *testing.T) {
	t.Parallel()

	baseSeason := func(episodes ...tmdb.SeasonEpisode) *tmdb.SeasonDetails {
		return &tmdb.SeasonDetails{SeasonNumber: 1, Episodes: episodes}
	}
	tvmazeOK := func(ep *tvmaze.EpisodeData) func(int) (*tvmaze.EpisodeData, error) {
		return func(int) (*tvmaze.EpisodeData, error) { return ep, nil }
	}

	cases := []struct {
		name             string
		season           *tmdb.SeasonDetails
		tvdb             []api.TVDBEpisodeMetadata
		tvmaze           func(int) (*tvmaze.EpisodeData, error)
		identityConflict bool
		wantStatus       api.MetadataEvidenceStatus
		wantEp           int
		wantAired        string
	}{
		{
			name: "confirmed finale with exact tvmaze airstamp",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 1,
					EpisodeType:   "standard",
					AirDate:       "2026-05-12",
				},
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 2,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvdb: []api.TVDBEpisodeMetadata{{
				SeasonNumber:  1,
				EpisodeNumber: 2,
				EpisodeAired:  "2026-05-19",
			}},
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 2,
				AirDate:       "2026-05-19",
				AirStamp:      "2026-05-19T21:00:00-04:00",
			}),
			wantStatus: api.MetadataEvidenceStatusComplete,
			wantEp:     2,
			wantAired:  "2026-05-20T01:00:00Z",
		},
		{
			name: "latest known standard episode is never inferred as finale",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 1,
					EpisodeType:   "standard",
					AirDate:       "2026-05-12",
				},
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 2,
					EpisodeType:   "standard",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 2,
				AirDate:       "2026-05-19",
				AirStamp:      "2026-05-20T01:00:00Z",
			}),
			wantStatus: api.MetadataEvidenceStatusPartial,
		},
		{
			name: "mid_season marker is not a season finale",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 1,
					EpisodeType:   "mid_season",
					AirDate:       "2026-05-19",
				},
			),
			wantStatus: api.MetadataEvidenceStatusPartial,
		},
		{
			name: "date-only TMDB finale without TVmaze does not invent exact air time",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			wantStatus: api.MetadataEvidenceStatusPartial,
			wantEp:     8,
		},
		{
			name: "TVmaze missing airstamp stays partial",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 8,
				AirDate:       "2026-05-19",
			}),
			wantStatus: api.MetadataEvidenceStatusPartial,
			wantEp:     8,
		},
		{
			name: "TVmaze lookup error stays partial",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze:     func(int) (*tvmaze.EpisodeData, error) { return nil, errors.New("not found") },
			wantStatus: api.MetadataEvidenceStatusPartial,
			wantEp:     8,
		},
		{
			name: "multiple episodes marked finale is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 7,
					EpisodeType:   "finale",
					AirDate:       "2026-05-12",
				},
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			wantStatus: api.MetadataEvidenceStatusContradictory,
		},
		{
			name: "episode listed after marked finale is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 9,
					EpisodeType:   "standard",
					AirDate:       "",
				},
			),
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "later air date on non-finale episode is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 7,
					EpisodeType:   "standard",
					AirDate:       "2026-05-26",
				},
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "TVDB date disagreement is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvdb: []api.TVDBEpisodeMetadata{{
				SeasonNumber:  1,
				EpisodeNumber: 8,
				EpisodeAired:  "2026-05-20",
			}},
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "TVDB episode after TMDB finale is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvdb: []api.TVDBEpisodeMetadata{{
				SeasonNumber:  1,
				EpisodeNumber: 9,
				EpisodeAired:  "2026-05-26",
			}},
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "TVmaze date disagreement is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 8,
				AirDate:       "2026-05-25",
				AirStamp:      "2026-05-26T01:00:00Z",
			}),
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "TVmaze airstamp far from air date is contradictory",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 8,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 8,
				AirDate:       "2026-05-19",
				AirStamp:      "2026-06-01T01:00:00Z",
			}),
			wantStatus: api.MetadataEvidenceStatusContradictory,
			wantEp:     8,
		},
		{
			name: "conflicting series provider identities do not certify complete",
			season: baseSeason(
				tmdb.SeasonEpisode{
					SeasonNumber:  1,
					EpisodeNumber: 10,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			),
			tvmaze: tvmazeOK(&tvmaze.EpisodeData{
				SeasonNumber:  1,
				EpisodeNumber: 10,
				AirDate:       "2026-05-19",
				AirStamp:      "2026-05-20T01:00:00Z",
			}),
			identityConflict: true,
			wantStatus:       api.MetadataEvidenceStatusContradictory,
		},
		{
			name:       "empty TMDB season episodes returns unavailable",
			season:     baseSeason(),
			wantStatus: api.MetadataEvidenceStatusUnavailable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := resolveSeasonFinaleEvidence(1, 0, tc.season, tc.tvdb, nil, tc.tvmaze, tc.identityConflict)
			if got.Status != tc.wantStatus || got.Episode != tc.wantEp || got.AiredAt != tc.wantAired {
				t.Fatalf("resolveSeasonFinaleEvidence = %+v, want status=%s ep=%d airedAt=%q", got, tc.wantStatus, tc.wantEp, tc.wantAired)
			}
		})
	}
}

type finaleTVmazeStub struct {
	stubTVmaze
	byNumber map[int]*tvmaze.EpisodeData
}

func (s *finaleTVmazeStub) GetEpisodeByNumber(_ context.Context, _ int, _, episode int, _ tvmaze.EpisodeLookupContext) (*tvmaze.EpisodeData, error) {
	if ep, ok := s.byNumber[episode]; ok {
		return ep, nil
	}
	return nil, errors.New("not found")
}

func TestApplyTVEpisodeMetadataCollectsSeasonFinaleForSingleEpisodeOnly(t *testing.T) {
	t.Parallel()

	tmdbClient := &stubTMDB{
		episodeDetails: tmdb.EpisodeDetails{
			SeasonNumber:  1,
			EpisodeNumber: 3,
			Name:          "Third Episode",
			AirDate:       "2026-05-05",
		},
		seasonDetails: tmdb.SeasonDetails{
			SeasonNumber: 1,
			Episodes: []tmdb.SeasonEpisode{
				{
					SeasonNumber:  1,
					EpisodeNumber: 3,
					EpisodeType:   "standard",
					AirDate:       "2026-05-05",
				},
				{
					SeasonNumber:  1,
					EpisodeNumber: 10,
					EpisodeType:   "finale",
					AirDate:       "2026-05-19",
				},
			},
		},
	}
	tvmazeClient := &finaleTVmazeStub{
		byNumber: map[int]*tvmaze.EpisodeData{
			3: {
				SeasonNumber:  1,
				EpisodeNumber: 3,
				AirDate:       "2026-05-05",
				AirStamp:      "2026-05-06T01:00:00Z",
			},
			10: {
				SeasonNumber:  1,
				EpisodeNumber: 10,
				AirDate:       "2026-05-19",
				AirStamp:      "2026-05-20T01:00:00Z",
			},
		},
	}
	root := t.TempDir()
	svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithTVmazeClient(tvmazeClient))
	ids := &api.ExternalIdentity{
		Category: api.CanonicalCategoryTV,
		TMDBID:   123,
		TVmazeID: 456,
	}
	got := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01E03.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        3,
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)

	if got.SeasonFinale.Status != api.MetadataEvidenceStatusComplete ||
		got.SeasonFinale.Season != 1 ||
		got.SeasonFinale.Episode != 10 ||
		got.SeasonFinale.AiredAt != "2026-05-20T01:00:00Z" {
		t.Fatalf("single episode SeasonFinale = %+v", got.SeasonFinale)
	}

	// Whole season packs and season-0 specials must not attach post-finale episode holds.
	pack := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01.1080p-GRP"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		TVPack:            true,
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if pack.SeasonFinale.Status != "" {
		t.Fatalf("season pack populated SeasonFinale = %+v", pack.SeasonFinale)
	}

	// Explicit partial-season folders retain season-level finale timing evidence.
	partial := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01.Part.1.1080p-GRP"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		TVPack:            true,
		EpisodeCoverage: api.EpisodeCoverage{
			Status:      api.MetadataEvidenceStatusComplete,
			Part:        "Part.1",
			Episodes:    []int{1, 2, 3, 4},
			SeasonKnown: true,
		},
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if partial.SeasonFinale.Status != api.MetadataEvidenceStatusComplete ||
		partial.SeasonFinale.Season != 1 ||
		partial.SeasonFinale.Episode != 10 ||
		partial.SeasonFinale.AiredAt != "2026-05-20T01:00:00Z" {
		t.Fatalf("partial season SeasonFinale = %+v", partial.SeasonFinale)
	}

	partialPastFinale := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01.Part.2.1080p-GRP"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		TVPack:            true,
		EpisodeCoverage: api.EpisodeCoverage{
			Status:      api.MetadataEvidenceStatusComplete,
			Part:        "Part.2",
			Episodes:    []int{9, 10, 11},
			SeasonKnown: true,
		},
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if partialPastFinale.SeasonFinale.Status != api.MetadataEvidenceStatusContradictory {
		t.Fatalf("partial season past finale SeasonFinale = %+v, want contradictory", partialPastFinale.SeasonFinale)
	}

	special := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S00E01.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         0,
		SeasonStr:         "S00",
		EpisodeInt:        1,
		EpisodeCoverage:   api.EpisodeCoverage{SeasonKnown: true},
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if special.SeasonFinale.Status != "" {
		t.Fatalf("special populated SeasonFinale = %+v", special.SeasonFinale)
	}

	// TVmaze S01E11 match conflicts with TMDB E10 finale even without TVDB.
	tvmazeClient.byNumber[11] = &tvmaze.EpisodeData{
		SeasonNumber:  1,
		EpisodeNumber: 11,
		AirDate:       "2026-05-26",
		AirStamp:      "2026-05-27T01:00:00Z",
	}
	afterFinale := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01E11.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        11,
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if afterFinale.SeasonFinale.Status != api.MetadataEvidenceStatusContradictory {
		t.Fatalf("S01E11 vs TMDB E10 finale SeasonFinale = %+v, want contradictory", afterFinale.SeasonFinale)
	}

	// Same-season TVDB E09 airing after TMDB E10 finale is contradictory.
	tvdbLate := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01E03.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        3,
	}, ids, &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{
			Episodes: []api.TVDBEpisodeMetadata{{
				SeasonNumber:  1,
				EpisodeNumber: 9,
				EpisodeAired:  "2026-05-26",
			}},
		},
	}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if tvdbLate.SeasonFinale.Status != api.MetadataEvidenceStatusContradictory {
		t.Fatalf("TVDB E09 airing after E10 SeasonFinale = %+v, want contradictory", tvdbLate.SeasonFinale)
	}

	// Same-day TVmaze E09 airstamp strictly after E10 finale airstamp is contradictory.
	tvmazeClient.byNumber[9] = &tvmaze.EpisodeData{
		SeasonNumber:  1,
		EpisodeNumber: 9,
		AirDate:       "2026-05-19",
		AirStamp:      "2026-05-20T04:00:00Z",
	}
	sameDayLate := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01E09.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        9,
	}, ids, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if sameDayLate.SeasonFinale.Status != api.MetadataEvidenceStatusContradictory {
		t.Fatalf("same-day TVmaze E09 after E10 finale SeasonFinale = %+v, want contradictory", sameDayLate.SeasonFinale)
	}

	// Missing TMDB ID marks single-episode finale evidence unavailable rather than silently empty.
	noTMDB := svc.applyTVEpisodeMetadata(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(root, "Example.Series.S01E03.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        3,
	}, &api.ExternalIdentity{Category: api.CanonicalCategoryTV}, &api.SourceScopedMetadata{}, tmdbClient, &stubTVDB{}, tvmazeClient)
	if noTMDB.SeasonFinale.Status != api.MetadataEvidenceStatusUnavailable {
		t.Fatalf("missing TMDB SeasonFinale = %+v, want unavailable", noTMDB.SeasonFinale)
	}
}

func TestResolveExternalIdentityConflictingManualTMDBAndTVmazeLeavesFinaleUncertain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		tvmazeIMDb    string
		tvmazeTVDB    int
		wantStatus    api.MetadataEvidenceStatus
		wantFinaleAir string
	}{
		{
			name:       "conflicting external links keep both manual selections but mark finale contradictory",
			tvmazeIMDb: "tt0000200",
			tvmazeTVDB: 2000,
			wantStatus: api.MetadataEvidenceStatusContradictory,
		},
		{
			name:          "agreeing external links certify complete finale evidence",
			tvmazeIMDb:    "tt0000100",
			tvmazeTVDB:    1000,
			wantStatus:    api.MetadataEvidenceStatusComplete,
			wantFinaleAir: "2026-05-20T01:00:00Z",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			tmdbID := 101
			tvmazeID := 202
			tmdbClient := &stubTMDB{
				metadata: tmdb.MetadataResult{
					Title:          "Series Alpha",
					Year:           2026,
					TMDBType:       "TV",
					IMDbID:         100,
					TVDBID:         1000,
					ExternalIMDbID: 100,
					ExternalTVDBID: 1000,
				},
				episodeDetails: tmdb.EpisodeDetails{
					SeasonNumber:  1,
					EpisodeNumber: 3,
					Name:          "Third Episode",
					AirDate:       "2026-05-05",
				},
				seasonDetails: tmdb.SeasonDetails{
					SeasonNumber: 1,
					Episodes: []tmdb.SeasonEpisode{
						{
							SeasonNumber:  1,
							EpisodeNumber: 3,
							EpisodeType:   "standard",
							AirDate:       "2026-05-05",
						},
						{
							SeasonNumber:  1,
							EpisodeNumber: 10,
							EpisodeType:   "finale",
							AirDate:       "2026-05-19",
						},
					},
				},
			}
			tvmazeClient := &finaleTVmazeStub{
				result: tvmaze.SearchResult{
					SelectedID: tvmazeID,
					Candidates: []tvmaze.Candidate{{
						ID:   tvmazeID,
						Name: "Series Beta",
						Externals: tvmaze.Externals{
							IMDB: tc.tvmazeIMDb,
							TVDB: tc.tvmazeTVDB,
						},
					}},
				},
				byNumber: map[int]*tvmaze.EpisodeData{
					3: {
						SeasonNumber:  1,
						EpisodeNumber: 3,
						AirDate:       "2026-05-05",
						AirStamp:      "2026-05-06T01:00:00Z",
					},
					10: {
						SeasonNumber:  1,
						EpisodeNumber: 10,
						AirDate:       "2026-05-19",
						AirStamp:      "2026-05-20T01:00:00Z",
					},
				},
			}
			svc := newTestService(
				t,
				&fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(tvmazeClient),
			)
			sourcePath := filepath.Join(t.TempDir(), "Example.Series.S01E03.1080p-GRP.mkv")
			got, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:        sourcePath,
				MediaInfoCategory: "TV",
				SeasonInt:         1,
				EpisodeInt:        3,
				Release: api.ReleaseInfo{
					Category: "TV",
					Title:    "Example Series",
					Season:   1,
					Episode:  3,
				},
				ExternalIDOverrides: api.ExternalIDOverrides{
					TMDBID:   &tmdbID,
					TVmazeID: &tvmazeID,
				},
			})
			if err != nil {
				t.Fatalf("resolveExternalIdentity: %v", err)
			}
			if got.Identity.TMDBID != tmdbID || got.Identity.TVmazeID != tvmazeID {
				t.Fatalf("manual IDs lost: tmdb=%d tvmaze=%d", got.Identity.TMDBID, got.Identity.TVmazeID)
			}
			if got.ProviderMetadata.TMDB == nil || got.ProviderMetadata.TMDB.TMDBID != tmdbID ||
				got.ProviderMetadata.TVmaze == nil || got.ProviderMetadata.TVmaze.TVmazeID != tvmazeID {
				t.Fatalf("independent manual provider metadata lost: tmdb=%#v tvmaze=%#v", got.ProviderMetadata.TMDB, got.ProviderMetadata.TVmaze)
			}
			if got.SeasonFinale.Status != tc.wantStatus || got.SeasonFinale.AiredAt != tc.wantFinaleAir {
				t.Fatalf("SeasonFinale = %+v, want status=%s airedAt=%q", got.SeasonFinale, tc.wantStatus, tc.wantFinaleAir)
			}
		})
	}
}
