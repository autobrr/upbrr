// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/metadata/imdb"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/metadata/tmdb"
	"github.com/autobrr/upbrr/internal/metadata/tvdb"
	"github.com/autobrr/upbrr/internal/metadata/tvmaze"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone/asc"
	"github.com/autobrr/upbrr/pkg/api"
)

type localizedMetadataTestDefinition struct{}

func (localizedMetadataTestDefinition) Name() string { return "BJS" }

func (localizedMetadataTestDefinition) UploadContentMode() trackers.UploadContentMode {
	return trackers.UploadContentModeDescription
}

func (localizedMetadataTestDefinition) DefaultBaseURL() string {
	return "https://tracker.example.invalid"
}

func (localizedMetadataTestDefinition) LocalizedMetadataLocale() string { return "pt-BR" }

func (localizedMetadataTestDefinition) Prepare(context.Context, trackers.PreparationInput) (trackers.TrackerPlan, *trackers.PreparationFailure) {
	return trackers.TrackerPlan{}, nil
}

func localizedMetadataTestRegistry(t *testing.T) *trackers.Registry {
	t.Helper()
	registry := trackers.NewRegistry()
	if err := registry.Register(localizedMetadataTestDefinition{}); err != nil {
		t.Fatalf("register localized metadata test tracker: %v", err)
	}
	return registry
}

type fakeRepo struct {
	ids                 api.ExternalIdentity
	meta                api.SourceScopedMetadata
	fileMetadata        api.FileMetadata
	trackerMetadata     []api.TrackerMetadata
	trackerTimestamps   []api.TrackerTimestamp
	trackerRuleFailures []api.TrackerRuleFailure
	externalMetaSaves   int
}

type recordingEvidencePipeline struct {
	service *Service
	state   preparationstate.State
}

type staticCandidateSource struct {
	state preparationstate.State
}

func (s staticCandidateSource) ResolveIdentityCandidate(
	context.Context,
	externalidentity.Request,
) (externalidentity.CandidateEvidence, error) {
	return externalidentity.CandidateEvidence{
		Identity:   s.state.Identity,
		Metadata:   s.state.ProviderMetadata,
		Candidates: s.state.ExternalIdentityCandidates,
	}, nil
}

func (p *recordingEvidencePipeline) CollectPreparationEvidence(
	ctx context.Context,
	request preparationstate.Request,
) (preparationstate.State, error) {
	state, err := p.service.CollectPreparationEvidence(ctx, request)
	p.state = state
	return state, err
}

// resolveExternalIdentity keeps provider-adapter tests focused on the candidate
// returned to canonical preparation; production collection never publishes it.
func (s *Service) resolveExternalIdentity(ctx context.Context, meta preparationstate.State) (preparationstate.State, error) {
	// Provider-policy fixtures describe current evidence. Compatibility tests use
	// the production pipeline directly, including its persisted version checks.
	meta.Identity.Resolution.ContractVersion = externalidentity.ContractVersion
	return s.collectExternalIdentityEvidence(ctx, meta)
}

func (f *fakeRepo) GetByPath(_ context.Context, path string) (api.FileMetadata, error) {
	if strings.EqualFold(strings.TrimSpace(f.fileMetadata.Path), strings.TrimSpace(path)) {
		return f.fileMetadata, nil
	}
	return api.FileMetadata{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) Save(_ context.Context, metadata api.FileMetadata) error {
	f.fileMetadata = metadata
	return nil
}

func (f *fakeRepo) GetExternalIdentity(_ context.Context, path string) (api.ExternalIdentity, error) {
	if strings.EqualFold(strings.TrimSpace(f.ids.SourcePath), strings.TrimSpace(path)) {
		return f.ids, nil
	}
	return api.ExternalIdentity{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SaveExternalIdentity(_ context.Context, ids api.ExternalIdentity) error {
	f.ids = ids
	return nil
}

func TestResolveExternalIDsCandidateDoesNotPersist(t *testing.T) {
	repo := &fakeRepo{}
	svc := newTestService(t, repo, WithIMDBClient(&stubIMDB{}))
	tmdbID := 1234567

	result, err := svc.collectExternalIdentityEvidence(context.Background(), preparationstate.State{
		SourcePath: "/media/Example.Release.2026.1080p-GRP.mkv",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example Release",
			Year:     2026,
		},
		ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: &tmdbID},
	})
	if err != nil {
		t.Fatalf("collectExternalIdentityEvidence() error = %v", err)
	}
	if result.Identity.TMDBID != tmdbID {
		t.Fatalf("candidate TMDB ID = %d, want %d", result.Identity.TMDBID, tmdbID)
	}
	if repo.ids.TMDBID != 0 || repo.externalMetaSaves != 0 || repo.fileMetadata.Category != "" {
		t.Fatalf("candidate resolution persisted state ids=%#v metadata_saves=%d file=%#v", repo.ids, repo.externalMetaSaves, repo.fileMetadata)
	}
}

func (f *fakeRepo) GetExternalMetadata(_ context.Context, path string) (api.SourceScopedMetadata, error) {
	if strings.EqualFold(strings.TrimSpace(f.meta.SourcePath), strings.TrimSpace(path)) {
		return f.meta, nil
	}
	return api.SourceScopedMetadata{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SaveExternalMetadata(_ context.Context, metadata api.SourceScopedMetadata) error {
	f.externalMetaSaves++
	f.meta = metadata
	return nil
}

func (f *fakeRepo) GetDVDMediaInfo(_ context.Context, _ string) (api.DVDMediaInfo, error) {
	return api.DVDMediaInfo{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SaveDVDMediaInfo(_ context.Context, _ api.DVDMediaInfo) error {
	return nil
}

func (f *fakeRepo) GetReleaseNameOverrides(_ context.Context, _ string) (api.ReleaseNameOverrides, error) {
	return api.ReleaseNameOverrides{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SaveReleaseNameOverrides(_ context.Context, _ string, _ api.ReleaseNameOverrides) error {
	return nil
}

func (f *fakeRepo) DeleteReleaseNameOverrides(_ context.Context, _ string) error {
	return nil
}

func (f *fakeRepo) ListHistoryEntries(_ context.Context) ([]api.HistoryEntry, error) {
	return nil, nil
}

func (f *fakeRepo) ListUploadHistoryByPath(_ context.Context, _ string) ([]api.UploadRecord, error) {
	return nil, nil
}

func (f *fakeRepo) ListPendingUploads(_ context.Context) ([]api.UploadRecord, error) {
	return nil, nil
}

func (f *fakeRepo) CreateUploadRecord(_ context.Context, _ api.UploadRecord) error {
	return nil
}

func (f *fakeRepo) UpdateLatestUploadRecordStatus(_ context.Context, _ string, _ string, _ string) error {
	return nil
}

func (f *fakeRepo) SaveTrackerRuleFailures(_ context.Context, _ string, _ string, failures []api.TrackerRuleFailure) error {
	f.trackerRuleFailures = append([]api.TrackerRuleFailure{}, failures...)
	return nil
}

func (f *fakeRepo) ListTrackerRuleFailuresByPath(_ context.Context, _ string) ([]api.TrackerRuleFailure, error) {
	return nil, nil
}

func (f *fakeRepo) GetTrackerTimestamp(_ context.Context, tracker string) (time.Time, error) {
	for _, timestamp := range slices.Backward(f.trackerTimestamps) {
		if timestamp.Tracker == tracker {
			return timestamp.UpdatedAt, nil
		}
	}
	return time.Time{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SaveTrackerTimestamp(_ context.Context, timestamp api.TrackerTimestamp) error {
	f.trackerTimestamps = append(f.trackerTimestamps, timestamp)
	return nil
}

func (f *fakeRepo) SaveTrackerMetadata(_ context.Context, metadata api.TrackerMetadata) error {
	for index := range f.trackerMetadata {
		if f.trackerMetadata[index].SourcePath == metadata.SourcePath && f.trackerMetadata[index].Tracker == metadata.Tracker {
			f.trackerMetadata[index] = metadata
			return nil
		}
	}
	f.trackerMetadata = append(f.trackerMetadata, metadata)
	return nil
}

func (f *fakeRepo) ListTrackerMetadataByPath(_ context.Context, path string) ([]api.TrackerMetadata, error) {
	var records []api.TrackerMetadata
	for _, record := range f.trackerMetadata {
		if record.SourcePath == path {
			records = append(records, record)
		}
	}
	return records, nil
}

func (f *fakeRepo) SaveScreenshot(_ context.Context, _ api.Screenshot) error {
	return nil
}

func (f *fakeRepo) ListScreenshotsByPath(_ context.Context, _ string) ([]api.Screenshot, error) {
	return nil, nil
}

func (f *fakeRepo) DeleteScreenshot(_ context.Context, _ string) error {
	return nil
}

func (f *fakeRepo) SaveFinalSelections(_ context.Context, _ string, _ []api.ScreenshotFinalSelection) error {
	return nil
}

func (f *fakeRepo) ListFinalSelections(_ context.Context, _ string) ([]api.ScreenshotFinalSelection, error) {
	return nil, nil
}

func (f *fakeRepo) DeleteFinalSelection(_ context.Context, _ string) error {
	return nil
}
func (f *fakeRepo) ReplaceScreenshotSlots(_ context.Context, _ string, _ []api.ScreenshotSlot) error {
	return nil
}
func (f *fakeRepo) ListScreenshotSlotsByPath(_ context.Context, _ string) ([]api.ScreenshotSlot, error) {
	return nil, nil
}
func (f *fakeRepo) UpsertScreenshotSlotVariants(_ context.Context, _ string, _ []api.ScreenshotSlotVariant) error {
	return nil
}

func (f *fakeRepo) SaveUploadedImages(_ context.Context, _ string, _ string, _ []api.UploadedImageLink) error {
	return nil
}

func (f *fakeRepo) ListUploadedImagesByPath(_ context.Context, _ string) ([]api.UploadedImageLink, error) {
	return nil, nil
}

func (f *fakeRepo) DeleteUploadedImage(_ context.Context, _ string, _ string, _ string) error {
	return nil
}

func (f *fakeRepo) GetDescriptionOverride(_ context.Context, _ string, _ string) (api.DescriptionOverride, error) {
	return api.DescriptionOverride{}, internalerrors.ErrNotFound
}
func (f *fakeRepo) ListDescriptionOverridesByPath(_ context.Context, _ string) ([]api.DescriptionOverride, error) {
	return nil, nil
}

func (f *fakeRepo) SaveDescriptionOverride(_ context.Context, _ api.DescriptionOverride) error {
	return nil
}

func (f *fakeRepo) DeleteDescriptionOverride(_ context.Context, _ string, _ string) error {
	return nil
}

func (f *fakeRepo) GetPlaylistSelection(_ context.Context, _ string) (api.PlaylistSelection, error) {
	return api.PlaylistSelection{}, internalerrors.ErrNotFound
}

func (f *fakeRepo) SavePlaylistSelection(_ context.Context, _ string, _ string, _ []string, _ bool) error {
	return nil
}

func (f *fakeRepo) DeletePlaylistSelection(_ context.Context, _ string) error {
	return nil
}

func (f *fakeRepo) ListStoredReleasePaths(_ context.Context) ([]string, error) {
	return nil, nil
}

func (f *fakeRepo) PurgeContentData(_ context.Context, _ string) error {
	return nil
}

type stubTMDB struct {
	searchOutcome   tmdb.SearchOutcome
	findResult      tmdb.FindResult
	metadata        tmdb.MetadataResult
	anilistMetadata tmdb.AniListMetadataResult
	metadataErr     error
	anilistErr      error
	searchFn        func(tmdb.SearchInput) (tmdb.SearchOutcome, error)
	findFn          func(tmdb.FindInput) (tmdb.FindResult, error)
	metadataFn      func(tmdb.MetadataInput) (tmdb.MetadataResult, error)
	metadataCtxFn   func(context.Context, tmdb.MetadataInput) (tmdb.MetadataResult, error)
	dailySeason     int
	dailyEpisode    int
	dailyErr        error
	episodeDetails  tmdb.EpisodeDetails
	seasonDetails   tmdb.SeasonDetails
	localizedData   map[string]any
	localizedByType map[string]map[string]any
	localizedErr    error
	searchErr       error
	findErr         error
	searchCalls     int
	findCalls       int
	metaCalls       int
	anilistCalls    int
	dailyCalls      int
	episodeCalls    int
	seasonCalls     int
	localizedInputs []tmdb.LocalizedDataInput
	searchInputs    []tmdb.SearchInput
	findInputs      []tmdb.FindInput
	metaInputs      []tmdb.MetadataInput
	anilistInputs   []int
}

func (s *stubTMDB) FindByExternalID(_ context.Context, input tmdb.FindInput) (tmdb.FindResult, error) {
	s.findCalls++
	s.findInputs = append(s.findInputs, input)
	if s.findFn != nil {
		return s.findFn(input)
	}
	if s.findErr != nil {
		return tmdb.FindResult{}, s.findErr
	}
	return s.findResult, nil
}

func (s *stubTMDB) SearchID(_ context.Context, input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
	s.searchCalls++
	s.searchInputs = append(s.searchInputs, input)
	if s.searchFn != nil {
		return s.searchFn(input)
	}
	if s.searchErr != nil {
		return tmdb.SearchOutcome{}, s.searchErr
	}
	return s.searchOutcome, nil
}

func (s *stubTMDB) FetchMetadata(ctx context.Context, input tmdb.MetadataInput) (tmdb.MetadataResult, error) {
	s.metaCalls++
	s.metaInputs = append(s.metaInputs, input)
	if s.metadataCtxFn != nil {
		return s.metadataCtxFn(ctx, input)
	}
	if s.metadataFn != nil {
		return s.metadataFn(input)
	}
	if s.metadataErr != nil {
		return tmdb.MetadataResult{}, s.metadataErr
	}
	return s.metadata, nil
}

func (s *stubTMDB) FetchAniListMetadata(_ context.Context, malID int) (tmdb.AniListMetadataResult, error) {
	s.anilistCalls++
	s.anilistInputs = append(s.anilistInputs, malID)
	if s.anilistErr != nil {
		return tmdb.AniListMetadataResult{}, s.anilistErr
	}
	return s.anilistMetadata, nil
}

type stubDeferredAnimeTMDB struct {
	stubTMDB
	anime         tmdb.AnimeResult
	animeBySeason map[string]tmdb.AnimeResult
	seasons       []string
}

func (s *stubDeferredAnimeTMDB) ResolveAnime(_ context.Context, _ string, input tmdb.MetadataInput) (tmdb.AnimeLookupResult, error) {
	s.seasons = append(s.seasons, input.Season)
	if s.animeBySeason != nil {
		return tmdb.AnimeLookupResult{AnimeResult: s.animeBySeason[input.Season]}, nil
	}
	return tmdb.AnimeLookupResult{AnimeResult: s.anime}, nil
}

func (s *stubTMDB) GetEpisodeDetails(_ context.Context, _, _, _ int) (tmdb.EpisodeDetails, error) {
	s.episodeCalls++
	return s.episodeDetails, nil
}

func (s *stubTMDB) GetSeasonDetails(_ context.Context, _, _ int) (tmdb.SeasonDetails, error) {
	s.seasonCalls++
	return s.seasonDetails, nil
}

func (s *stubTMDB) DailyToSeasonEpisode(_ context.Context, _ int, _ time.Time) (int, int, error) {
	s.dailyCalls++
	return s.dailySeason, s.dailyEpisode, s.dailyErr
}

func (s *stubTMDB) GetLocalizedData(_ context.Context, input tmdb.LocalizedDataInput) (map[string]any, error) {
	s.localizedInputs = append(s.localizedInputs, input)
	if s.localizedByType != nil {
		return s.localizedByType[input.DataType], s.localizedErr
	}
	return s.localizedData, s.localizedErr
}

type stubIMDB struct {
	searchResult       imdb.SearchResult
	searchFn           func(imdb.SearchInput) (imdb.SearchResult, error)
	info               imdb.Info
	infoErr            error
	infoFn             func(string) imdb.Info
	episodeLookup      imdb.EpisodeLookup
	episodeLookupCalls int
	searchCalls        int
	infoCalls          int
	searchInputs       []imdb.SearchInput
	lastManualLanguage string
}

func (s *stubIMDB) Search(_ context.Context, input imdb.SearchInput) (imdb.SearchResult, error) {
	s.searchCalls++
	s.searchInputs = append(s.searchInputs, input)
	if s.searchFn != nil {
		return s.searchFn(input)
	}
	return s.searchResult, nil
}

func (s *stubIMDB) GetInfo(_ context.Context, imdbID string, manualLanguage string, _ bool) (imdb.Info, error) {
	s.infoCalls++
	s.lastManualLanguage = manualLanguage
	if s.infoFn != nil {
		return s.infoFn(imdbID), nil
	}
	return s.info, s.infoErr
}

func (s *stubIMDB) GetEpisodeInfo(_ context.Context, _ string, _ bool) (imdb.EpisodeLookup, error) {
	s.episodeLookupCalls++
	return s.episodeLookup, nil
}

type stubTVDB struct {
	externalFn               func(imdbID string) (int, string, error)
	searchResults            []tvdb.SeriesSearchResult
	searchID                 int
	searchTitles             []string
	externalIMDbIDs          []string
	externalTMDBIDs          []string
	id                       int
	name                     string
	calls                    int
	tvMovieCalls             []bool
	idWhenTVMovie            int
	nameWhenTVMovie          string
	episodes                 tvdb.EpisodesData
	specificAlias            string
	episodeErr               error
	episodeTranslate         tvdb.EpisodeTranslation
	episodeTransErr          error
	seriesMetadata           tvdb.SeriesMetadata
	seriesMetadataErr        error
	remoteLinksErr           error
	nameDisambiguation       tvdb.NameDisambiguation
	episodeCalls             int
	seriesMetadataCalls      int
	seriesLangCalls          []string
	nameDisambiguationInputs []tvdb.NameDisambiguationInput
	episodeLangCalls         []string
	episodeTransCalls        []int
	lastEpisodeQuery         tvdb.EpisodeQuery
}

func (s *stubTVDB) GetSeriesRemoteLinks(_ context.Context, _ int) (api.TVDBRemoteLinks, error) {
	return s.seriesMetadata.RemoteLinks, s.remoteLinksErr
}

func (s *stubTVDB) SearchSeries(_ context.Context, filename, _ string) ([]tvdb.SeriesSearchResult, int, error) {
	s.searchTitles = append(s.searchTitles, filename)
	return s.searchResults, s.searchID, nil
}

func (s *stubTVDB) GetByExternalID(_ context.Context, imdbID, tmdbID string, tvMovie bool) (int, string, error) {
	s.calls++
	s.externalIMDbIDs = append(s.externalIMDbIDs, imdbID)
	s.externalTMDBIDs = append(s.externalTMDBIDs, tmdbID)
	s.tvMovieCalls = append(s.tvMovieCalls, tvMovie)
	if s.externalFn != nil {
		return s.externalFn(imdbID)
	}
	if tvMovie && s.idWhenTVMovie != 0 {
		return s.idWhenTVMovie, s.nameWhenTVMovie, nil
	}
	return s.id, s.name, nil
}

func (s *stubTVDB) GetSeriesMetadata(_ context.Context, seriesID int) (tvdb.SeriesMetadata, error) {
	s.seriesMetadataCalls++
	if s.seriesMetadataErr != nil {
		return tvdb.SeriesMetadata{}, s.seriesMetadataErr
	}
	result := s.seriesMetadata
	if s.seriesMetadata.TVDBID != 0 || s.seriesMetadata.Name != "" {
		if result.NameDisambiguation.Status == "" {
			seriesYear := result.Year
			if seriesYear == 0 {
				seriesYear = result.SeriesYear
			}
			result.NameDisambiguation = tvdb.NameDisambiguation{
				CanonicalName: result.NameEnglish,
				SeriesYear:    seriesYear,
				Status:        api.MetadataEvidenceStatusUnavailable,
				Source:        "test",
			}
		}
		return result, nil
	}
	return tvdb.SeriesMetadata{
		TVDBID: seriesID,
		Name:   s.name,
		NameDisambiguation: tvdb.NameDisambiguation{
			CanonicalName: s.name,
			Status:        api.MetadataEvidenceStatusUnavailable,
			Source:        "test",
		},
	}, nil
}

func (s *stubTVDB) GetSeriesMetadataWithLanguage(ctx context.Context, seriesID int, language string) (tvdb.SeriesMetadata, error) {
	s.seriesLangCalls = append(s.seriesLangCalls, language)
	return s.GetSeriesMetadata(ctx, seriesID)
}

func (s *stubTVDB) GetNameDisambiguation(_ context.Context, input tvdb.NameDisambiguationInput) tvdb.NameDisambiguation {
	s.nameDisambiguationInputs = append(s.nameDisambiguationInputs, input)
	return s.nameDisambiguation
}

func (s *stubTVDB) GetEpisodes(_ context.Context, _ int, query tvdb.EpisodeQuery) (tvdb.EpisodesData, string, error) {
	s.episodeCalls++
	s.lastEpisodeQuery = query
	if s.episodeErr != nil {
		return tvdb.EpisodesData{}, "", s.episodeErr
	}
	return s.episodes, s.specificAlias, nil
}

func (s *stubTVDB) GetEpisodesWithLanguage(ctx context.Context, seriesID int, query tvdb.EpisodeQuery, language string) (tvdb.EpisodesData, string, error) {
	s.episodeLangCalls = append(s.episodeLangCalls, language)
	return s.GetEpisodes(ctx, seriesID, query)
}

func (s *stubTVDB) GetEpisodeTranslation(_ context.Context, episodeID int, _ string) (tvdb.EpisodeTranslation, error) {
	s.episodeTransCalls = append(s.episodeTransCalls, episodeID)
	if s.episodeTransErr != nil {
		return tvdb.EpisodeTranslation{}, s.episodeTransErr
	}
	return s.episodeTranslate, nil
}

type stubTVmaze struct {
	searchFn           func(tvmaze.SearchInput) tvmaze.SearchResult
	result             tvmaze.SearchResult
	episodeData        *tvmaze.EpisodeData
	calls              int
	episodeNumberCalls int
	episodeDateCalls   int
	inputs             []tvmaze.SearchInput
	lastSeason         int
	lastEpisode        int
}

func (s *stubTVmaze) Search(_ context.Context, input tvmaze.SearchInput) (tvmaze.SearchResult, error) {
	s.calls++
	s.inputs = append(s.inputs, input)
	if s.searchFn != nil {
		return s.searchFn(input), nil
	}
	return s.result, nil
}

func (s *stubTVmaze) GetEpisodeByNumber(_ context.Context, _, season, episode int, _ tvmaze.EpisodeLookupContext) (*tvmaze.EpisodeData, error) {
	s.episodeNumberCalls++
	s.lastSeason = season
	s.lastEpisode = episode
	return s.episodeData, nil
}

func (s *stubTVmaze) GetEpisodeByDate(_ context.Context, _ int, _ string) (*tvmaze.EpisodeData, error) {
	s.episodeDateCalls++
	return nil, nil
}

func TestResolveExternalIDsExplicitRefreshReconcilesProvidersWithoutRetainedAuthority(t *testing.T) {
	const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv"
	cachedIdentity := api.ExternalIdentity{
		SourcePath: sourcePath,
		TMDBID:     10,
		IMDBID:     20,
		Category:   api.CanonicalCategoryMovie,
		Provenance: api.IdentityProvenanceSet{
			TMDB: api.IdentityProvenancePersisted,
			IMDB: api.IdentityProvenancePersisted,
		},
	}
	cachedMetadata := api.SourceScopedMetadata{
		SourcePath: sourcePath,
		TMDB: &api.TMDBMetadata{
			TMDBID:              10,
			Category:            "MOVIE",
			Title:               "Retained title",
			LogoLookupAttempted: true,
		},
		IMDB: &api.IMDBMetadata{IMDBID: 20, Title: "Retained title"},
	}
	base := preparationstate.State{
		SourcePath:        sourcePath,
		StoredDataFresh:   true,
		Identity:          cachedIdentity,
		ProviderMetadata:  cachedMetadata,
		MediaInfoTMDBID:   10,
		MediaInfoIMDBID:   20,
		MediaInfoCategory: "MOVIE",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example Movie",
			Year:     2026,
		},
	}

	retainedTMDB := &stubTMDB{}
	retainedIMDB := &stubIMDB{}
	retained, err := newTestService(t, &fakeRepo{}, WithTMDBClient(retainedTMDB), WithIMDBClient(retainedIMDB)).resolveExternalIdentity(t.Context(), base)
	if err != nil {
		t.Fatalf("resolve retained data: %v", err)
	}
	if retainedTMDB.metaCalls != 0 || retainedIMDB.infoCalls != 0 || retained.ProviderMetadata.TMDB == nil || retained.ProviderMetadata.TMDB.Title != "Retained title" {
		t.Fatalf("ordinary collection unexpectedly refreshed retained providers: tmdb=%d imdb=%d metadata=%#v", retainedTMDB.metaCalls, retainedIMDB.infoCalls, retained.ProviderMetadata)
	}

	refreshedTMDB := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:    "Current title",
		Year:     2026,
		TMDBType: "Movie",
	}}
	refreshedIMDB := &stubIMDB{info: imdb.Info{
		IMDbID: "tt0000020",
		Title:  "Current title",
		Year:   2026,
	}}
	service := newTestService(t, &fakeRepo{}, WithTMDBClient(refreshedTMDB), WithIMDBClient(refreshedIMDB))
	base.ExternalFreshness = api.ExternalFreshnessRefresh

	for refresh := 1; refresh <= 2; refresh++ {
		result, resolveErr := service.resolveExternalIdentity(t.Context(), base)
		if resolveErr != nil {
			t.Fatalf("refresh %d: %v", refresh, resolveErr)
		}
		if refreshedTMDB.metaCalls != refresh || refreshedIMDB.infoCalls != refresh {
			t.Fatalf("refresh %d provider calls tmdb=%d imdb=%d", refresh, refreshedTMDB.metaCalls, refreshedIMDB.infoCalls)
		}
		if result.Identity.Provenance.TMDB != api.IdentityProvenanceMediaInfo || result.Identity.Provenance.IMDB != api.IdentityProvenanceMediaInfo {
			t.Fatalf("refresh %d retained persisted provider identity: %#v", refresh, result.Identity.Provenance)
		}
		if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.Title != "Current title" ||
			result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.IMDB.Title != "Current title" {
			t.Fatalf("refresh %d provider metadata = %#v", refresh, result.ProviderMetadata)
		}
	}
}

func TestResolveExternalIDsExplicitRefreshDoesNotRetainFailedProviderAuthority(t *testing.T) {
	const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv"
	tmdbClient := &stubTMDB{metadataErr: errors.New("provider unavailable")}
	result, err := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(&stubIMDB{}), WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{})).resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:        sourcePath,
		ExternalFreshness: api.ExternalFreshnessRefresh,
		StoredDataFresh:   true,
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			TMDBID:     10,
			Category:   api.CanonicalCategoryMovie,
			Provenance: api.IdentityProvenanceSet{TMDB: api.IdentityProvenancePersisted},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			TMDB: &api.TMDBMetadata{
				TMDBID:   10,
				Category: "MOVIE",
				Title:    "Retained title",
			},
		},
		MediaInfoTMDBID:   10,
		MediaInfoCategory: "MOVIE",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example Movie",
			Year:     2026,
		},
	})
	if err != nil {
		t.Fatalf("refresh outage: %v", err)
	}
	if tmdbClient.metaCalls != 1 {
		t.Fatalf("tmdb refresh calls = %d, want 1", tmdbClient.metaCalls)
	}
	if result.Identity.TMDBID != 0 || result.ProviderMetadata.TMDB != nil {
		t.Fatalf("failed refresh retained TMDB authority: identity=%#v metadata=%#v", result.Identity, result.ProviderMetadata.TMDB)
	}
	if !slices.Contains(result.LookupWarnings, "TMDB refresh failed; dependent metadata is unavailable until it succeeds.") {
		t.Fatalf("refresh outage warnings = %#v", result.LookupWarnings)
	}
}

func TestResolveExternalIDsExplicitRefreshPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tmdbClient := &stubTMDB{metadataCtxFn: func(_ context.Context, _ tmdb.MetadataInput) (tmdb.MetadataResult, error) {
		cancel()
		return tmdb.MetadataResult{}, context.Canceled
	}}
	_, err := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(&stubIMDB{}), WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{})).resolveExternalIdentity(ctx, preparationstate.State{
		SourcePath:        "/media/Example.Movie.2026.1080p-GRP.mkv",
		ExternalFreshness: api.ExternalFreshnessRefresh,
		MediaInfoTMDBID:   10,
		MediaInfoCategory: "MOVIE",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example Movie",
			Year:     2026,
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("refresh cancellation error = %v, want context canceled", err)
	}
}

func TestResolveExternalIDsPrecedence(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example", Year: 2024}}
	imdbClient := &stubIMDB{info: imdb.Info{
		IMDbID: "tt0000001",
		Title:  "Example",
		Year:   2024,
	}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:      "/media/file.mkv",
		MediaInfoTMDBID: 999,
		MediaInfoIMDBID: 888,
		MediaInfoTVDBID: 777,
		SceneIMDB:       666,
		TrackerData: []api.TrackerMetadata{{
			TMDBID: 1,
			IMDBID: 2,
			TVDBID: 3,
		}},
		MediaInfoCategory: "TV",
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 1 || result.Identity.IMDBID != 2 || result.Identity.TVDBID != 3 {
		t.Fatalf("unexpected resolved ids: %#v", result.Identity)
	}
	if result.Identity.Provenance.TMDB != "tracker" || result.Identity.Provenance.IMDB != "tracker" || result.Identity.Provenance.TVDB != "tracker" {
		t.Fatalf("unexpected sources: %#v", result.Identity)
	}
	if repo.ids.SourcePath != "" || repo.externalMetaSaves != 0 {
		t.Fatal("provider candidate must not publish identity or metadata")
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil {
		t.Fatalf("expected metadata results")
	}
}

func TestResolveExternalIDsWithoutTMDBAPIKey(t *testing.T) {
	repo := &fakeRepo{}
	svc := newTestService(t, repo,
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Release.2026.1080p-GRP.mkv",
		MediaInfoCategory: "MOVIE",
		TrackerData:       []api.TrackerMetadata{{TMDBID: 123456}},
	})
	if err != nil {
		t.Fatalf("resolve without TMDB API key: %v", err)
	}
	if result.Identity.TMDBID != 123456 || result.Identity.Provenance.TMDB != "tracker" {
		t.Fatalf("expected tracker TMDB ID without enrichment, got %#v", result.Identity)
	}
	if result.ProviderMetadata.TMDB != nil {
		t.Fatalf("expected TMDB enrichment to remain unavailable, got %#v", result.ProviderMetadata.TMDB)
	}
}

func TestResolveExternalIDsPreservesExplicitEpisodeIMDbID(t *testing.T) {
	repo := &fakeRepo{}
	imdbClient := &stubIMDB{
		infoFn: func(imdbID string) imdb.Info {
			if imdbID == "tt7654321" {
				return imdb.Info{
					IMDbID: imdbID,
					Title:  "Example Episode",
					Type:   "tvEpisode",
				}
			}
			return imdb.Info{
				IMDbID: imdbID,
				Title:  "Example Series",
				Type:   "tvSeries",
			}
		},
		episodeLookup: imdb.EpisodeLookup{Series: imdb.SeriesInfo{SeriesID: "tt1234567", SeriesTitle: "Example Series"}},
	}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		IMDBID:     1234567,
		Candidates: []tvmaze.Candidate{{
			ID:        55,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt1234567"},
		}},
	}}
	imdbOverride := 7654321
	svc := newTestService(t, repo,
		WithIMDBClient(imdbClient),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Series.-.02.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			IMDBID: &imdbOverride,
		},
	})
	if err != nil {
		t.Fatalf("resolve episode IMDb ID: %v", err)
	}

	if result.Identity.IMDBID != 7654321 || result.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit {
		t.Fatalf("expected explicit episode IMDb ID, got %#v", result.Identity)
	}
	if result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.IMDB.Title != "Example Episode" || result.ProviderMetadata.IMDB.Type != "tvEpisode" {
		t.Fatalf("expected explicit episode IMDb metadata, got %#v", result.ProviderMetadata.IMDB)
	}
	if imdbClient.episodeLookupCalls != 0 || imdbClient.infoCalls != 1 {
		t.Fatalf("explicit IMDb ID was rewritten: lookups=%d info=%d", imdbClient.episodeLookupCalls, imdbClient.infoCalls)
	}
}

func TestEnsureExternalClientsInitializesKeylessAniListWithoutTMDBAPIKey(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})

	tmdbClient, anilistClient, _, _, _ := svc.ensureExternalClients(t.Context())
	if tmdbClient != nil {
		t.Fatal("expected TMDB client to remain unavailable without API key")
	}
	if anilistClient == nil {
		t.Fatal("expected keyless AniList client without TMDB API key")
	}
}

func TestResolveExternalIDsRefreshesAniListWithoutTMDBAPIKey(t *testing.T) {
	sourcePath := "Example.Anime.S01E01.2026.1080p-GRP.mkv"
	repo := &fakeRepo{
		meta: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			AniList: &api.AniListMetadata{
				AniListID:   100,
				MALID:       200,
				TitleRomaji: "Stale Anime",
			},
		},
	}
	anilistClient := &stubTMDB{
		anilistMetadata: tmdb.AniListMetadataResult{
			AniListID:   300,
			MALID:       400,
			TitleRomaji: "Current Anime",
		},
	}
	svc := newTestService(t, repo,
		WithAniListClient(anilistClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: sourcePath,
		MALID:      400,
	})
	if err != nil {
		t.Fatalf("resolve without TMDB API key: %v", err)
	}
	if svc.tmdb != nil {
		t.Fatal("expected TMDB client to remain unavailable without API key")
	}
	if anilistClient.anilistCalls != 1 || len(anilistClient.anilistInputs) != 1 || anilistClient.anilistInputs[0] != 400 {
		t.Fatalf("expected one keyless AniList fetch for MAL 400, got calls=%d inputs=%v", anilistClient.anilistCalls, anilistClient.anilistInputs)
	}
	if result.ProviderMetadata.TMDB != nil {
		t.Fatalf("expected TMDB enrichment to remain unavailable, got %#v", result.ProviderMetadata.TMDB)
	}
	if result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.MALID != 400 || result.ProviderMetadata.AniList.TitleRomaji != "Current Anime" {
		t.Fatalf("expected refreshed AniList metadata, got %#v", result.ProviderMetadata.AniList)
	}
	if repo.externalMetaSaves != 0 {
		t.Fatal("provider candidate must not publish refreshed AniList metadata")
	}
}

func TestResolveExternalIDsDoesNotCreateTVmazePlaceholder(t *testing.T) {
	repo := &fakeRepo{}
	tvmazeClient := &stubTVmaze{}
	svc := newTestService(t, repo,
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Release.2026.S01.1080p.WEB-DL-GRP",
		MediaInfoCategory: "TV",
		SceneTVmazeID:     55,
	})
	if err != nil {
		t.Fatalf("resolve unresolved TVmaze ID: %v", err)
	}
	if result.Identity.TVmazeID != 55 {
		t.Fatalf("expected canonical TVmaze ID to remain, got %#v", result.Identity)
	}
	if result.ProviderMetadata.TVmaze != nil {
		t.Fatalf("expected no placeholder TVmaze snapshot, got %#v", result.ProviderMetadata.TVmaze)
	}
	if tvmazeClient.calls == 0 {
		t.Fatal("expected TVmaze fetch attempt")
	}
}

func TestMapTMDBMetadataClonesLocalizedTitles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		localizedTitles map[string]string
		want            map[string]string
	}{
		{
			name: "nil",
			want: map[string]string{},
		},
		{
			name:            "empty",
			localizedTitles: map[string]string{},
			want:            map[string]string{},
		},
		{
			name:            "preserves keys",
			localizedTitles: map[string]string{"de": "Titel"},
			want:            map[string]string{"de": "Titel"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tmdb.MetadataResult{LocalizedTitles: tt.localizedTitles}

			mapped := mapTMDBMetadata(api.ExternalIdentity{TMDBID: 123}, result)
			if mapped == nil {
				t.Fatal("expected mapped metadata")
			}
			if mapped.LocalizedTitles == nil {
				t.Fatal("expected nonnil localized titles")
			}
			if len(mapped.LocalizedTitles) != len(tt.want) {
				t.Fatalf("localized titles len = %d, want %d", len(mapped.LocalizedTitles), len(tt.want))
			}
			for key, want := range tt.want {
				if got := mapped.LocalizedTitles[key]; got != want {
					t.Fatalf("localized title %q = %q, want %q", key, got, want)
				}
			}

			mapped.LocalizedTitles["fr"] = "Titre"
			if tt.localizedTitles != nil {
				if _, ok := tt.localizedTitles["fr"]; ok {
					t.Fatalf("expected cloned localized titles to ignore mapped mutation, got %#v", tt.localizedTitles)
				}
				tt.localizedTitles["de"] = "Changed"
				if got, ok := mapped.LocalizedTitles["de"]; ok && got == "Changed" {
					t.Fatalf("expected cloned localized title to ignore source mutation, got %#v", mapped.LocalizedTitles)
				}
			}
		})
	}
}

func TestCloneStringMapReturnsDetachedEmptyMapForNil(t *testing.T) {
	t.Parallel()

	cloned := cloneStringMap(nil)
	if cloned == nil {
		t.Fatal("expected nonnil empty map")
	}
	cloned["de"] = "Titel"
	if got := cloned["de"]; got != "Titel" {
		t.Fatalf("localized title = %q, want Titel", got)
	}
}

func TestResolveExternalIDsPreservesCanonicalTrackerIdentity(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example", Year: 2024}}
	imdbClient := &stubIMDB{info: imdb.Info{
		IMDbID: "tt0000002",
		Title:  "Example",
		Year:   2024,
	}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:      "/media/file.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/file.mkv",
			TMDBID:     1,
			IMDBID:     2,
			TVDBID:     3,
			Category:   api.CanonicalCategoryMovie,
			Provenance: api.IdentityProvenanceSet{
				TMDB: api.IdentityProvenanceTracker,
				IMDB: api.IdentityProvenanceTracker,
				TVDB: api.IdentityProvenanceTracker,
			},
		},
		MediaInfoTMDBID:   999,
		MediaInfoIMDBID:   888,
		MediaInfoTVDBID:   777,
		MediaInfoCategory: "movie",
		TrackerData: []api.TrackerMetadata{{
			TMDBID: 4,
			IMDBID: 5,
			TVDBID: 6,
		}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 1 || result.Identity.Provenance.TMDB != api.IdentityProvenanceTracker {
		t.Fatalf("expected canonical tracker tmdb identity, got %#v", result.Identity)
	}
	if result.Identity.IMDBID != 2 || result.Identity.Provenance.IMDB != api.IdentityProvenanceTracker {
		t.Fatalf("expected canonical tracker imdb identity, got %#v", result.Identity)
	}
	if result.Identity.TVDBID != 0 || result.Identity.Provenance.TVDB != "" {
		t.Fatalf("expected tvdb cleared for movie category, got %#v", result.Identity)
	}
	if tmdbClient.findCalls != 0 || tmdbClient.searchCalls != 0 || tmdbClient.metaCalls != 1 {
		t.Fatalf("expected one tmdb metadata fetch only, got find=%d search=%d metadata=%d", tmdbClient.findCalls, tmdbClient.searchCalls, tmdbClient.metaCalls)
	}
	if imdbClient.searchCalls != 0 || imdbClient.infoCalls != 1 {
		t.Fatalf("expected one imdb info fetch only, got search=%d info=%d", imdbClient.searchCalls, imdbClient.infoCalls)
	}
	if tvdbClient.calls != 0 {
		t.Fatalf("expected tvdb external lookup skipped, got %d", tvdbClient.calls)
	}
	if len(tvdbClient.seriesLangCalls) != 0 {
		t.Fatalf("expected tvdb metadata fetch skipped for movie category, got %d", len(tvdbClient.seriesLangCalls))
	}
	if tvmazeClient.calls != 0 {
		t.Fatalf("expected tvmaze lookup skipped, got %d", tvmazeClient.calls)
	}

	reuseTMDBClient := &stubTMDB{}
	reuseIMDBClient := &stubIMDB{}
	reuseTVDBClient := &stubTVDB{}
	reuseTVmazeClient := &stubTVmaze{}
	reuseSvc := newTestService(t, repo,
		WithTMDBClient(reuseTMDBClient),
		WithIMDBClient(reuseIMDBClient),
		WithTVDBClient(reuseTVDBClient),
		WithTVmazeClient(reuseTVmazeClient),
	)

	reused, err := reuseSvc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:      "/media/file.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/file.mkv",
			TMDBID:     1,
			IMDBID:     2,
			TVDBID:     3,
			Category:   api.CanonicalCategoryMovie,
			Provenance: api.IdentityProvenanceSet{
				TMDB: api.IdentityProvenanceTracker,
				IMDB: api.IdentityProvenanceTracker,
				TVDB: api.IdentityProvenanceTracker,
			},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/file.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:              1,
				Category:            "movie",
				Title:               "Stored TMDB",
				LogoLookupAttempted: true,
			},
			IMDB: &api.IMDBMetadata{IMDBID: 2, Title: "Stored IMDb"},
			TVDB: &api.TVDBMetadata{
				TVDBID:      3,
				Name:        "Stored TVDB",
				RemoteLinks: api.TVDBRemoteLinks{Status: api.MetadataEvidenceStatusUnavailable},
			},
		},
		MediaInfoTMDBID:   999,
		MediaInfoIMDBID:   888,
		MediaInfoTVDBID:   777,
		MediaInfoCategory: "movie",
		TrackerData: []api.TrackerMetadata{{
			TMDBID: 4,
			IMDBID: 5,
			TVDBID: 6,
		}},
	})
	if err != nil {
		t.Fatalf("resolve reused metadata: %v", err)
	}
	if reused.ProviderMetadata.TMDB == nil || reused.ProviderMetadata.TMDB.Title != "Stored TMDB" {
		t.Fatalf("expected stored tmdb metadata reused, got %#v", reused.ProviderMetadata.TMDB)
	}
	if reused.ProviderMetadata.IMDB == nil || reused.ProviderMetadata.IMDB.Title != "Stored IMDb" {
		t.Fatalf("expected stored imdb metadata reused, got %#v", reused.ProviderMetadata.IMDB)
	}
	if reused.ProviderMetadata.TVDB != nil {
		t.Fatalf("expected stored tvdb metadata cleared for movie category, got %#v", reused.ProviderMetadata.TVDB)
	}
	for _, warning := range reused.LookupWarnings {
		if strings.Contains(warning, "TVDB series remote links are unavailable") {
			t.Fatal("discarded TVDB metadata left a recovery warning on a movie")
		}
	}
	if reuseTMDBClient.findCalls != 0 || reuseTMDBClient.searchCalls != 0 || reuseTMDBClient.metaCalls != 0 {
		t.Fatalf("expected tmdb calls skipped for stored metadata, got find=%d search=%d metadata=%d", reuseTMDBClient.findCalls, reuseTMDBClient.searchCalls, reuseTMDBClient.metaCalls)
	}
	if reuseIMDBClient.searchCalls != 0 || reuseIMDBClient.infoCalls != 0 {
		t.Fatalf("expected imdb calls skipped for stored metadata, got search=%d info=%d", reuseIMDBClient.searchCalls, reuseIMDBClient.infoCalls)
	}
	if reuseTVDBClient.calls != 0 || len(reuseTVDBClient.seriesLangCalls) != 0 {
		t.Fatalf("expected tvdb calls skipped for stored metadata, got external=%d metadata=%d", reuseTVDBClient.calls, len(reuseTVDBClient.seriesLangCalls))
	}
	if reuseTVmazeClient.calls != 0 {
		t.Fatalf("expected tvmaze calls skipped for stored metadata, got %d", reuseTVmazeClient.calls)
	}
}

func TestResolveExternalIDsExplicitMovieCategoryVetoesEarlierTVCandidate(t *testing.T) {
	repo := &fakeRepo{
		fileMetadata: api.FileMetadata{
			Path:     "/media/file.mkv",
			Category: "MOVIE",
			Title:    "Example",
			Year:     2024,
		},
	}
	tmdbClient := &stubTMDB{searchFn: func(input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
		if !input.DontSwitch {
			t.Error("explicit Movie category permitted a TV search fallback")
		}
		return tmdb.SearchOutcome{}, nil
	}}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: "/media/file.mkv",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example",
			Year:     2024,
		},
		ReleaseNameOverrides: api.ReleaseNameOverrides{Category: new("MOVIE")},
		TrackerData:          []api.TrackerMetadata{{Category: "TV", TVDBID: 12345}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.Category != api.CanonicalCategoryMovie {
		t.Fatalf("expected external IDs category MOVIE, got %q", result.Identity.Category)
	}
	if result.Identity.TVDBID != 0 {
		t.Fatalf("expected tvdb cleared for movie category, got %d", result.Identity.TVDBID)
	}
	if result.Release.Category != "MOVIE" {
		t.Fatalf("expected release category MOVIE, got %q", result.Release.Category)
	}
	if repo.fileMetadata.Category != "MOVIE" || repo.ids.SourcePath != "" {
		t.Fatal("provider candidate must not publish category state")
	}
	if len(tmdbClient.searchInputs) == 0 || tmdbClient.searchInputs[0].Category != "MOVIE" {
		t.Fatalf("expected MOVIE to be passed as TMDB preference, got %#v", tmdbClient.searchInputs)
	}
}

func TestResolveExternalIDsIgnoresUnsupportedTrackerCategory(t *testing.T) {
	repo := &fakeRepo{
		fileMetadata: api.FileMetadata{
			Path:     "/media/file.mkv",
			Category: "MOVIE",
			Title:    "Example",
			Year:     2024,
		},
	}
	tmdbClient := &stubTMDB{}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: "/media/file.mkv",
		Release: api.ReleaseInfo{
			Category: "MOVIE",
			Title:    "Example",
			Year:     2024,
		},
		TrackerData: []api.TrackerMetadata{{Category: "Music"}},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.Category != api.CanonicalCategoryMovie {
		t.Fatalf("expected external IDs category MOVIE, got %q", result.Identity.Category)
	}
	if result.Release.Category != "MOVIE" {
		t.Fatalf("expected release category MOVIE, got %q", result.Release.Category)
	}
	if repo.fileMetadata.Category != "MOVIE" || repo.ids.SourcePath != "" {
		t.Fatal("provider candidate must not publish category state")
	}
}

func TestResolveExternalIDsSearchAndMetadata(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "MOVIE"},
		metadata: tmdb.MetadataResult{
			Title:    "Example",
			Year:     2024,
			TMDBType: "Movie",
		},
	}
	imdbClient := &stubIMDB{searchResult: imdb.SearchResult{IMDbID: 24}, info: imdb.Info{IMDbID: "tt0000024", Title: "Example"}}
	tvdbClient := &stubTVDB{id: 12, name: "Example"}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		IMDBID:     24,
		TVDBID:     12,
	}}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath: "/media/file.mkv",
		Release:    api.ReleaseInfo{Title: "Example", Year: 2024},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 42 || result.Identity.IMDBID != 24 {
		t.Fatalf("unexpected resolved ids: %#v", result.Identity)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil {
		t.Fatalf("expected metadata results")
	}
	if tmdbClient.searchCalls == 0 || imdbClient.searchCalls == 0 {
		t.Fatalf("expected search calls to run")
	}
}

func TestResolveExternalIDsTMDBCategorySwitchReplacesEarlierIMDbSearch(t *testing.T) {
	for _, test := range []struct{ selectedIMDb, externalMatch, cachedIMDb bool }{{}, {selectedIMDb: true}, {selectedIMDb: true, externalMatch: true}, {cachedIMDb: true}} {
		t.Run(fmt.Sprintf("selected IMDb=%t external match=%t cached IMDb=%t", test.selectedIMDb, test.externalMatch, test.cachedIMDb), func(t *testing.T) {
			t.Parallel()
			tmdbClient := &stubTMDB{
				searchFn: func(input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
					if input.SearchYear == 2026 || test.externalMatch {
						return tmdb.SearchOutcome{}, nil
					}
					return tmdb.SearchOutcome{TMDBID: 555001, Category: "TV"}, nil
				},
				metadata: tmdb.MetadataResult{
					Title:    "Example Series",
					TMDBType: "Scripted",
					TVDBID:   555003,
				},
			}
			if test.externalMatch {
				tmdbClient.findResult = tmdb.FindResult{TMDBID: 555001, Category: "TV"}
			}
			imdbClient := &stubIMDB{
				searchFn: func(input imdb.SearchInput) (imdb.SearchResult, error) {
					if input.Category == "tv" {
						return imdb.SearchResult{
							IMDbID: 555002,
							Candidates: []imdb.Candidate{{
								IMDbID: 555002,
								Title:  "Example Series",
								Type:   "TV Series",
							}},
						}, nil
					}
					result := imdb.SearchResult{Candidates: []imdb.Candidate{{
						IMDbID: 555099,
						Title:  "Example Movie",
						Type:   "Movie",
					}}}
					if test.selectedIMDb {
						result.IMDbID = 555099
					}
					return result, nil
				},
				info: imdb.Info{
					IMDbID: "tt0555002",
					Title:  "Example Series",
					Type:   "tvSeries",
				},
			}
			tvdbClient := &stubTVDB{name: "Example Series"}
			tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
				SelectedID: 555004,
				TVDBID:     555003,
				Candidates: []tvmaze.Candidate{{ID: 555004, Name: "Example Series"}},
			}}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
				WithTVDBClient(tvdbClient), WithTVmazeClient(tvmazeClient))
			sourcePath := filepath.Join(t.TempDir(), "Example.Series.2026.1080p-GRP.mkv")
			state := preparationstate.State{
				SourcePath: sourcePath,
				Release: api.ReleaseInfo{
					Title:    "Example Series",
					Year:     2026,
					Category: "MOVIE",
				},
				MediaInfoCategory: "MOVIE",
			}
			if test.cachedIMDb {
				state.StoredDataFresh = true
				state.Identity = api.ExternalIdentity{
					SourcePath: sourcePath,
					Category:   api.CanonicalCategoryMovie,
					IMDBID:     555099,
					Provenance: api.IdentityProvenanceSet{IMDB: api.IdentityProvenanceProvider},
				}
				state.ProviderMetadata = api.SourceScopedMetadata{
					SourcePath: sourcePath,
					IMDB: &api.IMDBMetadata{
						IMDBID: 555099,
						Title:  "Cached Movie",
						Type:   "movie",
					},
				}
			}
			result, err := svc.resolveExternalIdentity(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			if result.Identity.Category != api.CanonicalCategoryTV || result.Identity.TMDBID != 555001 || result.Identity.IMDBID != 555002 ||
				result.Identity.TVDBID != 555003 || result.Identity.TVmazeID != 555004 {
				t.Fatalf("switched identity = %+v", result.Identity)
			}
			if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.TVDB == nil || result.ProviderMetadata.TVmaze == nil {
				t.Fatalf("category switch lost provider metadata: %+v", result.ProviderMetadata)
			}
			if len(tmdbClient.metaInputs) == 0 || tmdbClient.metaInputs[0].Category != "tv" || imdbClient.infoCalls != 1 {
				t.Fatal("category switch fetched incorrect or stale provider metadata")
			}
			wantSearches := 2
			if test.cachedIMDb {
				wantSearches = 1
			}
			if len(imdbClient.searchInputs) != wantSearches || imdbClient.searchInputs[wantSearches-1].Category != "tv" {
				t.Fatalf("IMDb did not search the corrected category: %+v", imdbClient.searchInputs)
			}
			for _, candidate := range result.ExternalIdentityCandidates {
				if candidate.Provider == api.IdentityProviderIMDB && candidate.ID != 555002 {
					t.Fatalf("retained previous-category IMDb candidate: %+v", candidate)
				}
			}
		})
	}
}

func TestResolveExternalIDsUsesTMDBExternalMatchCategory(t *testing.T) {
	for _, test := range []struct {
		name, parsed, matched string
		wantTV                bool
	}{
		{
			name:    "Movie to TV",
			parsed:  "MOVIE",
			matched: "TV",
			wantTV:  true,
		},
		{
			name:    "TV to Movie",
			parsed:  "TV",
			matched: "MOVIE",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tmdbClient := &stubTMDB{
				findResult: tmdb.FindResult{TMDBID: 555001, Category: test.matched},
				metadata:   tmdb.MetadataResult{Title: "Example Title", TMDBType: test.matched},
			}
			tvdbClient := &stubTVDB{id: 555003, name: "Example Title"}
			tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
				SelectedID: 555004,
				Candidates: []tvmaze.Candidate{{ID: 555004, Name: "Example Title"}},
			}}
			imdbClient := &stubIMDB{
				info:         imdb.Info{IMDbID: "tt0555002", Title: "Example Title"},
				searchResult: imdb.SearchResult{Candidates: []imdb.Candidate{{IMDbID: 555099, Title: "Unrelated Title"}}, Tentative: true},
			}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient),
				WithIMDBClient(imdbClient), WithTVDBClient(tvdbClient), WithTVmazeClient(tvmazeClient))
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Title.2026.1080p-GRP.mkv"),
				Release:           api.ReleaseInfo{Title: "Example Title", Category: test.parsed},
				MediaInfoCategory: test.parsed,
				MediaInfoIMDBID:   555002,
				MediaInfoTVDBID:   555003,
				SceneTVmazeID:     555004,
				SeasonInt:         1,
				EpisodeInt:        1,
				DailyEpisodeDate:  "2026-01-01",
			})
			if err != nil {
				t.Fatal(err)
			}
			if string(result.Identity.Category) != strings.ToLower(test.matched) || result.Identity.TMDBID != 555001 ||
				result.ProviderMetadata.TMDB == nil || tmdbClient.metaInputs[0].Category != strings.ToLower(test.matched) {
				t.Fatalf("external match lost selected category or metadata: %+v", result.Identity)
			}
			if result.Identity.IMDBID != 555002 || result.Identity.Provenance.IMDB != api.IdentityProvenanceMediaInfo ||
				result.ProviderMetadata.IMDB == nil || result.Identity.Dependencies.TMDB.IMDBID != 555002 {
				t.Fatalf("external match discarded current IMDb evidence: %+v", result.Identity)
			}
			if imdbClient.searchCalls != 0 || len(result.ExternalIdentityCandidates) != 0 {
				t.Fatalf("resolved IMDb acquired search calls or candidates after category change: %v, %v", imdbClient.searchInputs, result.ExternalIdentityCandidates)
			}
			if test.wantTV {
				if result.Identity.TVDBID != 555003 || result.Identity.TVmazeID != 555004 || result.ProviderMetadata.TVDB == nil || result.ProviderMetadata.TVmaze == nil {
					t.Fatalf("TV match did not acquire TV providers: %+v", result.Identity)
				}
			} else if result.Identity.TVDBID != 0 || result.Identity.TVmazeID != 0 || result.ProviderMetadata.TVDB != nil || result.ProviderMetadata.TVmaze != nil ||
				tvdbClient.calls != 0 || tvdbClient.seriesMetadataCalls != 0 || tvmazeClient.calls != 0 || tmdbClient.episodeCalls != 0 || tmdbClient.seasonCalls != 0 || tmdbClient.dailyCalls != 0 {
				t.Fatalf("Movie match retained or fetched TV provider IDs or metadata: %+v", result.Identity)
			}
		})
	}
}

func TestResolveExternalIDsRetriesIMDbAfterTVmazeChangesTMDBCategory(t *testing.T) {
	tmdbClient := &stubTMDB{
		findFn: func(input tmdb.FindInput) (tmdb.FindResult, error) {
			if input.IMDbID != "" {
				return tmdb.FindResult{TMDBID: 555001, Category: "MOVIE"}, nil
			}
			return tmdb.FindResult{}, nil
		},
		metadata: tmdb.MetadataResult{Title: "Example Movie", TMDBType: "Movie"},
	}
	imdbClient := &stubIMDB{
		searchFn: func(input imdb.SearchInput) (imdb.SearchResult, error) {
			if input.Category == "movie" {
				return imdb.SearchResult{IMDbID: 555002}, nil
			}
			return imdb.SearchResult{Candidates: []imdb.Candidate{{IMDbID: 555099, Title: "Old Series"}}}, nil
		},
		info: imdb.Info{
			IMDbID: "tt0555002",
			Title:  "Example Movie",
			Type:   "movie",
		},
	}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 555004,
		IMDBID:     555099,
		Candidates: []tvmaze.Candidate{{ID: 555004, Name: "Old Series"}},
	}}
	svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
		WithTVDBClient(&stubTVDB{}), WithTVmazeClient(tvmazeClient))
	result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:        filepath.Join(t.TempDir(), "Example.Title.S01E01.1080p-GRP.mkv"),
		MediaInfoCategory: "TV",
		MediaInfoTVDBID:   555003,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Identity.Category != api.CanonicalCategoryMovie || result.Identity.TMDBID != 555001 || result.Identity.IMDBID != 555002 ||
		result.Identity.TVDBID != 0 || result.Identity.TVmazeID != 0 || result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil ||
		result.ProviderMetadata.TVDB != nil || result.ProviderMetadata.TVmaze != nil {
		t.Fatalf("late category resolution retained old identities or lost metadata: %+v", result.Identity)
	}
	for _, candidate := range result.ExternalIdentityCandidates {
		if candidate.Provider == api.IdentityProviderIMDB && candidate.ID == 555099 {
			t.Fatal("late category change retained earlier TV IMDb candidate")
		}
	}
}

func TestResolveExternalIDsCategoryCorrectionPreservesCurrentDirectEvidence(t *testing.T) {
	for _, test := range []struct {
		name  string
		apply func(*preparationstate.State)
	}{
		{name: "tracker", apply: func(state *preparationstate.State) {
			state.TrackerData = []api.TrackerMetadata{{
				TMDBID:   555001,
				IMDBID:   555002,
				Category: "MOVIE",
			}}
		}},
		{name: "MediaInfo", apply: func(state *preparationstate.State) {
			state.MediaInfoTMDBID, state.MediaInfoIMDBID = 555001, 555002
		}},
		{name: "scene", apply: func(state *preparationstate.State) {
			state.SceneTMDBID, state.SceneIMDB = 555001, 555002
		}},
		{name: "Arr", apply: func(state *preparationstate.State) {
			state.ArrTMDBID, state.ArrIMDBID, state.ArrSource = 555001, 555002, "radarr"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p-GRP.mkv")
			state := preparationstate.State{
				SourcePath:      source,
				StoredDataFresh: true,
				Identity: api.ExternalIdentity{
					SourcePath: source,
					Category:   api.CanonicalCategoryTV,
					MALID:      555099,
				},
				MALID:                555099,
				MediaInfoCategory:    "MOVIE",
				ReleaseNameOverrides: api.ReleaseNameOverrides{Category: new("MOVIE")},
			}
			test.apply(&state)
			tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example Movie", TMDBType: "Movie"}}
			imdbClient := &stubIMDB{info: imdb.Info{
				IMDbID: "tt0555002",
				Title:  "Example Movie",
				Type:   "movie",
			}}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
				WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
			result, err := svc.resolveExternalIdentity(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			if result.Identity.Category != api.CanonicalCategoryMovie || result.Identity.TMDBID != 555001 || result.Identity.IMDBID != 555002 ||
				result.Identity.MALID != 0 || result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil ||
				tmdbClient.searchCalls != 0 || imdbClient.searchCalls != 0 {
				t.Fatalf("category correction discarded current direct evidence or restored an old guess: %+v", result.Identity)
			}
		})
	}
}

func TestResolveExternalIDsFetchesPreviewLogoWithoutDescriptionLogo(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "MOVIE"},
		metadata: tmdb.MetadataResult{
			Title:    "Example",
			Year:     2024,
			TMDBType: "Movie",
		},
	}
	svc := newTestService(t, repo,
		WithConfig(config.Config{Description: config.DescriptionSettingsConfig{AddLogo: false, LogoLanguage: "ja,en"}}),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	_, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: "/media/file.mkv",
		Release:    api.ReleaseInfo{Title: "Example", Year: 2024},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(tmdbClient.metaInputs) != 1 {
		t.Fatalf("expected one metadata fetch, got %d", len(tmdbClient.metaInputs))
	}
	input := tmdbClient.metaInputs[0]
	if !input.AddLogo {
		t.Fatalf("expected title logo lookup for metadata preview")
	}
	if strings.Join(input.LogoLanguages, ",") != "ja,en" {
		t.Fatalf("expected logo languages ja,en, got %#v", input.LogoLanguages)
	}
}

func TestResolveExternalIDsRefetchesMissingTMDBLogo(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		metadata: tmdb.MetadataResult{
			Title:               "Example",
			Year:                2024,
			TMDBType:            "Movie",
			Logo:                "https://image.tmdb.org/t/p/original/logo.png",
			TMDBLogo:            "logo.png",
			LogoLookupAttempted: true,
		},
	}
	svc := newTestService(t, repo,
		WithConfig(config.Config{Description: config.DescriptionSettingsConfig{AddLogo: false, LogoLanguage: "en"}}),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:      "/media/file.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/file.mkv",
			TMDBID:     42,
			Category:   "MOVIE",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/file.mkv",
			TMDB:       &api.TMDBMetadata{TMDBID: 42, Title: "Cached without logo"},
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tmdbClient.metaCalls != 1 {
		t.Fatalf("expected one metadata refetch for logo, got %d", tmdbClient.metaCalls)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.Logo == "" || !result.ProviderMetadata.TMDB.LogoLookupAttempted {
		t.Fatalf("expected logo to be refreshed, got %#v", result.ProviderMetadata.TMDB)
	}
}

func TestResolveExternalIDsUsesSceneTVmazeToResolveIMDb(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example Show", Year: 2026}}
	imdbClient := &stubIMDB{info: imdb.Info{
		IMDbID: "tt1234567",
		Title:  "Example Show",
		Year:   2026,
	}}
	tvdbClient := &stubTVDB{id: 456789, name: "Example Show"}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 12345,
		IMDBID:     1234567,
		TVDBID:     456789,
	}}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "/media/Example.Show.S04E01.2160p.WEB.h265-GRP.mkv",
		SceneTVmazeID:     12345,
		Release:           api.ReleaseInfo{Category: "TV", Title: "Example Show"},
		MediaInfoCategory: "TV",
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TVmazeID != 12345 || result.Identity.Provenance.TVmaze != "scene" {
		t.Fatalf("expected scene tvmaze id, got %#v", result.Identity)
	}
	if result.Identity.IMDBID != 1234567 || result.Identity.Provenance.IMDB != api.IdentityProvenanceProvider {
		t.Fatalf("expected imdb from tvmaze, got %#v", result.Identity)
	}
	if tvmazeClient.calls == 0 || len(tvmazeClient.inputs) == 0 || tvmazeClient.inputs[0].ManualID != 12345 {
		t.Fatalf("expected tvmaze manual lookup, got calls=%d inputs=%#v", tvmazeClient.calls, tvmazeClient.inputs)
	}
	if repo.ids.SourcePath != "" {
		t.Fatal("provider candidate must not publish TVmaze identity")
	}
}

func TestResolveExternalIDsUsesSceneNFOIDs(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:    "Example",
		Year:     2024,
		TMDBType: "TV",
		MALID:    999,
	}}
	imdbClient := &stubIMDB{info: imdb.Info{
		IMDbID: "tt0123456",
		Title:  "Example",
		Year:   2024,
	}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:    "/media/example.mkv",
		SceneTMDBID:   42,
		SceneIMDB:     123456,
		SceneTVDBID:   333,
		SceneTVmazeID: 444,
		SceneMALID:    555,
		Release:       api.ReleaseInfo{Category: "TV", Title: "Example"},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 42 || result.Identity.Provenance.TMDB != "scene" {
		t.Fatalf("expected scene tmdb id, got %#v", result.Identity)
	}
	if result.Identity.IMDBID != 123456 || result.Identity.Provenance.IMDB != "scene" {
		t.Fatalf("expected scene imdb id, got %#v", result.Identity)
	}
	if result.Identity.TVDBID != 333 || result.Identity.Provenance.TVDB != "scene" {
		t.Fatalf("expected scene tvdb id, got %#v", result.Identity)
	}
	if result.Identity.TVmazeID != 444 || result.Identity.Provenance.TVmaze != "scene" {
		t.Fatalf("expected scene tvmaze id, got %#v", result.Identity)
	}
	if result.Identity.MALID != 555 || result.Identity.Provenance.MAL != "scene" {
		t.Fatalf("expected scene mal id, got %#v", result.Identity)
	}
	if result.MALID != 555 {
		t.Fatalf("expected canonical scene mal mirror, got %d", result.MALID)
	}
	if repo.ids.SourcePath != "" {
		t.Fatal("provider candidate must not publish scene identity")
	}
}

func TestResolveExternalIDsUsesStoredFreshData(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:      "/media/file.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/file.mkv",
			TMDBID:     42,
			IMDBID:     24,
			TVDBID:     12,
			TVmazeID:   55,
			Category:   api.CanonicalCategoryTV,
			Provenance: api.IdentityProvenanceSet{
				TMDB:   api.IdentityProvenanceLegacy,
				IMDB:   api.IdentityProvenanceLegacy,
				TVDB:   api.IdentityProvenanceLegacy,
				TVmaze: api.IdentityProvenanceLegacy,
			},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/file.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:              42,
				Category:            "tv",
				Title:               "Example",
				LogoLookupAttempted: true,
			},
			IMDB: &api.IMDBMetadata{IMDBID: 24, Title: "Example"},
			TVDB: &api.TVDBMetadata{
				TVDBID:                         12,
				Name:                           "Example",
				PosterThumbnailLookupAttempted: true,
				NameDisambiguation: api.TVDBNameDisambiguation{
					CanonicalName: "Example",
					Status:        api.MetadataEvidenceStatusPartial,
					Source:        "test",
				},
			},
			TVmaze: &api.TVmazeMetadata{
				TVmazeID:                55,
				Name:                    "Example",
				BackdropLookupAttempted: true,
			},
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 42 || result.Identity.IMDBID != 24 || result.Identity.TVDBID != 12 || result.Identity.TVmazeID != 55 {
		t.Fatalf("unexpected resolved ids: %#v", result.Identity)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.TVDB == nil || result.ProviderMetadata.TVmaze == nil {
		t.Fatalf("expected stored metadata to be reused")
	}
	if tmdbClient.findCalls != 0 || tmdbClient.searchCalls != 0 || tmdbClient.metaCalls != 0 {
		t.Fatalf("expected tmdb lookups skipped, got find=%d search=%d metadata=%d", tmdbClient.findCalls, tmdbClient.searchCalls, tmdbClient.metaCalls)
	}
	if imdbClient.searchCalls != 0 || imdbClient.infoCalls != 0 {
		t.Fatalf("expected imdb lookups skipped, got search=%d info=%d", imdbClient.searchCalls, imdbClient.infoCalls)
	}
	if tvdbClient.calls != 0 {
		t.Fatalf("expected tvdb external lookup skipped, got %d", tvdbClient.calls)
	}
	if tvmazeClient.calls != 0 {
		t.Fatalf("expected tvmaze lookup skipped, got %d", tvmazeClient.calls)
	}
}

func TestResolveExternalIDsRefreshesCachedTVDBPosterThumbnail(t *testing.T) {
	const sourcePath = "/media/Example.Show.S01E01.1080p-GRP.mkv"
	tvdbClient := &stubTVDB{seriesMetadata: tvdb.SeriesMetadata{
		TVDBID:                         12,
		Name:                           "Example Show",
		Poster:                         "https://artworks.thetvdb.com/original.jpg",
		PosterThumbnail:                "https://artworks.thetvdb.com/thumbnail.jpg",
		PosterThumbnailLookupAttempted: true,
	}}
	svc := newTestService(t, &fakeRepo{}, WithTVDBClient(tvdbClient), WithIMDBClient(&stubIMDB{}), WithTVmazeClient(&stubTVmaze{}))
	state := preparationstate.State{
		SourcePath:      sourcePath,
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			TVDBID:     12,
			Category:   api.CanonicalCategoryTV,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			TVDB: &api.TVDBMetadata{
				TVDBID: 12,
				Name:   "Example Show",
				Poster: "https://artworks.thetvdb.com/original.jpg",
			},
		},
	}

	result, err := svc.resolveExternalIdentity(t.Context(), state)
	if err != nil {
		t.Fatalf("refresh cached TVDB metadata: %v", err)
	}
	if tvdbClient.seriesMetadataCalls != 1 || result.ProviderMetadata.TVDB == nil ||
		result.ProviderMetadata.TVDB.PosterThumbnail != "https://artworks.thetvdb.com/thumbnail.jpg" ||
		!result.ProviderMetadata.TVDB.PosterThumbnailLookupAttempted {
		t.Fatalf("expected one thumbnail refresh, calls=%d metadata=%#v", tvdbClient.seriesMetadataCalls, result.ProviderMetadata.TVDB)
	}
	state.ProviderMetadata = result.ProviderMetadata
	if _, err := svc.resolveExternalIdentity(t.Context(), state); err != nil {
		t.Fatalf("reuse refreshed TVDB metadata: %v", err)
	}
	if tvdbClient.seriesMetadataCalls != 1 {
		t.Fatalf("expected refreshed TVDB metadata to be reused, got %d calls", tvdbClient.seriesMetadataCalls)
	}
}

func TestResolveExternalIDsRefreshesCachedTVmazeBackdrop(t *testing.T) {
	const sourcePath = "/media/Example.Show.S01E01.1080p-GRP.mkv"
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		Candidates: []tvmaze.Candidate{{
			ID:                      55,
			Name:                    "Example Show",
			Image:                   tvmaze.Image{Original: "https://static.tvmaze.com/poster.jpg"},
			Backdrop:                tvmaze.Image{Original: "https://static.tvmaze.com/background.jpg"},
			BackdropLookupAttempted: true,
		}},
	}}
	svc := newTestService(t, &fakeRepo{}, WithTVmazeClient(tvmazeClient), WithIMDBClient(&stubIMDB{}), WithTVDBClient(&stubTVDB{}))
	state := preparationstate.State{
		SourcePath:      sourcePath,
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			TVmazeID:   55,
			Category:   api.CanonicalCategoryTV,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			TVmaze: &api.TVmazeMetadata{
				TVmazeID: 55,
				Name:     "Example Show",
				Poster:   "https://static.tvmaze.com/poster.jpg",
				Backdrop: "https://static.tvmaze.com/poster.jpg",
			},
		},
	}

	result, err := svc.resolveExternalIdentity(t.Context(), state)
	if err != nil {
		t.Fatalf("refresh cached TVmaze metadata: %v", err)
	}
	if tvmazeClient.calls != 1 || result.ProviderMetadata.TVmaze == nil ||
		result.ProviderMetadata.TVmaze.Backdrop != "https://static.tvmaze.com/background.jpg" ||
		!result.ProviderMetadata.TVmaze.BackdropLookupAttempted {
		t.Fatalf("expected one backdrop refresh, calls=%d metadata=%#v", tvmazeClient.calls, result.ProviderMetadata.TVmaze)
	}
	state.ProviderMetadata = result.ProviderMetadata
	if _, err := svc.resolveExternalIdentity(t.Context(), state); err != nil {
		t.Fatalf("reuse refreshed TVmaze metadata: %v", err)
	}
	if tvmazeClient.calls != 1 {
		t.Fatalf("expected refreshed TVmaze metadata to be reused, got %d calls", tvmazeClient.calls)
	}
}

func TestResolveExternalIDsClearsNonExplicitSiblingBeforeAnchoredResolution(t *testing.T) {
	for _, tc := range []struct {
		name       string
		provenance api.IdentityProvenance
		source     string
	}{
		{name: "fresh stored blank provenance", source: "stored"},
		{
			name:       "fresh stored tracker provenance",
			provenance: api.IdentityProvenanceTracker,
			source:     "stored",
		},
		{name: "tracker evidence", source: "tracker"},
		{name: "MediaInfo evidence", source: "mediainfo"},
		{name: "scene evidence", source: "scene"},
		{name: "Arr evidence", source: "arr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imdbID := 1234567
			state := preparationstate.State{
				SourcePath:        "/media/Example.Movie.2026.1080p-GRP.mkv",
				MediaInfoCategory: "MOVIE",
				ExternalIDOverrides: api.ExternalIDOverrides{
					IMDBID: &imdbID,
				},
			}
			switch tc.source {
			case "stored":
				state.StoredDataFresh = true
				state.Identity = api.ExternalIdentity{
					SourcePath: state.SourcePath,
					TMDBID:     999888,
					Provenance: api.IdentityProvenanceSet{TMDB: tc.provenance},
				}
				state.ProviderMetadata = api.SourceScopedMetadata{
					SourcePath: state.SourcePath,
					TMDB:       &api.TMDBMetadata{TMDBID: 999888, Title: "Stale Metadata"},
				}
			case "tracker":
				state.TrackerData = []api.TrackerMetadata{{TMDBID: 999888}}
			case "mediainfo":
				state.MediaInfoTMDBID = 999888
			case "scene":
				state.SceneTMDBID = 999888
			case "arr":
				state.ArrTMDBID = 999888
			}

			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(&stubTMDB{}),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example Movie",
					Type:   "movie",
				}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			result, err := svc.resolveExternalIdentity(context.Background(), state)
			if err != nil {
				t.Fatalf("resolve anchored identity: %v", err)
			}
			if result.Identity.IMDBID != imdbID || result.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit {
				t.Fatalf("explicit IMDb identity = %#v", result.Identity)
			}
			if result.Identity.TMDBID != 0 || result.Identity.Provenance.TMDB != api.IdentityProvenanceUnknown {
				t.Fatalf("non-explicit TMDB sibling retained: %#v", result.Identity)
			}
			if result.ProviderMetadata.TMDB != nil {
				t.Fatalf("dependent cached TMDB metadata retained: %#v", result.ProviderMetadata.TMDB)
			}
		})
	}
}

func TestResolveExternalIDsRefreshesTVDBDisambiguationWithoutRefetchingSeries(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "Example.Series.S01E01.mkv")
	tvdbClient := &stubTVDB{
		nameDisambiguation: tvdb.NameDisambiguation{
			CanonicalName:  "Example Series",
			SeriesYear:     2026,
			SameNameSeries: 1,
			IncludeYear:    true,
			Status:         api.MetadataEvidenceStatusPartial,
			Source:         "tvdb_v4_search_unpaged",
		},
	}
	svc := newTestService(t, &fakeRepo{},
		WithTVDBClient(tvdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:      sourcePath,
		StoredDataFresh: true,
		Release:         api.ReleaseInfo{Category: "TV", Title: "Example Series"},
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			TVDBID:     987650001,
			TVmazeID:   987650002,
			Category:   api.CanonicalCategoryTV,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			TVDB: &api.TVDBMetadata{
				TVDBID:                         987650001,
				Name:                           "Example Native Series",
				NameEnglish:                    "Example Series",
				Year:                           2026,
				OriginalCountry:                "jpn",
				PosterThumbnailLookupAttempted: true,
				NameDisambiguation: api.TVDBNameDisambiguation{
					CanonicalName: "Example Series",
					SeriesYear:    2026,
					Status:        api.MetadataEvidenceStatusUnavailable,
					Source:        "tvdb_v4_search_unpaged",
				},
			},
			TVmaze: &api.TVmazeMetadata{
				TVmazeID:                987650002,
				Name:                    "Example Series",
				BackdropLookupAttempted: true,
			},
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tvdbClient.seriesMetadataCalls != 0 || len(tvdbClient.seriesLangCalls) != 0 {
		t.Fatalf(
			"selected series metadata was refetched: metadata=%d language_calls=%d",
			tvdbClient.seriesMetadataCalls,
			len(tvdbClient.seriesLangCalls),
		)
	}
	if len(tvdbClient.nameDisambiguationInputs) != 1 {
		t.Fatalf("name disambiguation calls = %d, want 1", len(tvdbClient.nameDisambiguationInputs))
	}
	input := tvdbClient.nameDisambiguationInputs[0]
	if input.TVDBID != 987650001 || input.NameEnglish != "Example Series" ||
		input.SeriesYear != 2026 || input.OriginalCountry != "jpn" || input.ExplicitNamingYear {
		t.Fatalf("name disambiguation input = %+v", input)
	}
	if result.ProviderMetadata.TVDB == nil ||
		result.ProviderMetadata.TVDB.NameDisambiguation.Status != api.MetadataEvidenceStatusPartial ||
		!result.ProviderMetadata.TVDB.NameDisambiguation.IncludeYear {
		t.Fatalf("refreshed TVDB disambiguation = %+v", result.ProviderMetadata.TVDB)
	}
}

func TestResolveExternalIDsPrefersTMDBFromIMDbBeforeSearch(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 765432, Category: "TV"},
		findResult:    tmdb.FindResult{TMDBID: 456789, Category: "TV"},
		metadata:      tmdb.MetadataResult{Title: "Example Quiz", TMDBType: "Scripted"},
	}
	imdbClient := &stubIMDB{info: imdb.Info{
		IMDbID: "tt1234567",
		Title:  "Example Quiz",
		Type:   "tvSeries",
		Year:   2026,
	}}
	tvdbClient := &stubTVDB{seriesMetadata: tvdb.SeriesMetadata{
		TVDBID:     456789,
		Name:       "Example Quiz",
		FirstAired: "2026-09-10",
	}}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:        `D:\temp\Example.Quiz.2026.11.10.1080p.WEB-DL.AAC2.0.H.264-GRP.mkv`,
		MediaInfoCategory: "TV",
		Release: api.ReleaseInfo{
			Title: "Example Quiz",
			Year:  2026,
			Type:  "episode",
		},
		TrackerData: []api.TrackerMetadata{{
			IMDBID:   1234567,
			TVDBID:   456789,
			Category: "TV",
		}},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 456789 {
		t.Fatalf("expected tmdb id from imdb external lookup, got %d", result.Identity.TMDBID)
	}
	if result.Identity.Provenance.TMDB != api.IdentityProvenanceProvider {
		t.Fatalf("expected tmdb source tmdb_external, got %q", result.Identity.Provenance.TMDB)
	}
	if tmdbClient.findCalls != 1 {
		t.Fatalf("expected one tmdb external lookup call, got %d", tmdbClient.findCalls)
	}
	if tmdbClient.searchCalls != 0 {
		t.Fatalf("expected no tmdb filename search when imdb lookup resolves tmdb, got %d", tmdbClient.searchCalls)
	}
	if len(tmdbClient.findInputs) != 1 || tmdbClient.findInputs[0].CategoryPreference != "TV" || !tmdbClient.findInputs[0].RequireExternalIDAgreement {
		t.Fatalf("expected tmdb external lookup category preference TV, got %#v", tmdbClient.findInputs)
	}
}

func TestResolveExternalIDsKeepsAnchoredFilenameMatchAsCandidate(t *testing.T) {
	imdbID := 1234567
	tmdbClient := &stubTMDB{
		findResult: tmdb.FindResult{
			TMDBID:         253,
			Category:       "TV",
			FilenameSearch: true,
			Candidates: []tmdb.Candidate{{
				TMDBID:     253,
				Title:      "Example Candidate",
				Year:       2026,
				PosterPath: "/example-poster.jpg",
			}},
		},
		searchOutcome: tmdb.SearchOutcome{TMDBID: 253, Category: "TV"},
	}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Anchor",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Anchor.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			IMDBID: &imdbID,
		},
	})
	if err != nil {
		t.Fatalf("resolve anchored identity: %v", err)
	}
	if result.Identity.IMDBID != imdbID || result.Identity.TMDBID != 0 || result.ProviderMetadata.TMDB != nil {
		t.Fatalf("filename match became canonical: identity=%#v metadata=%#v", result.Identity, result.ProviderMetadata.TMDB)
	}
	if tmdbClient.searchCalls != 0 || tmdbClient.metaCalls != 0 {
		t.Fatalf("anchored filename match triggered automatic TMDB selection: search=%d metadata=%d", tmdbClient.searchCalls, tmdbClient.metaCalls)
	}
	if len(result.ExternalIdentityCandidates) != 1 || result.ExternalIdentityCandidates[0].ID != 253 {
		t.Fatalf("filename candidates = %#v", result.ExternalIdentityCandidates)
	}
	if got := result.ExternalIdentityCandidates[0].PosterURL; got != "https://image.tmdb.org/t/p/w342/example-poster.jpg" {
		t.Fatalf("candidate poster = %q, want TMDB preview image", got)
	}
}

func TestResolveExternalIDsReconcilesTMDBMetadataWithExplicitSelections(t *testing.T) {
	for _, tc := range []struct {
		name         string
		explicitTMDB bool
		trackerTMDB  bool
		wantTMDB     int
	}{
		{name: "clear inferred TMDB", wantTMDB: 0},
		{
			name:        "clear conflicting tracker TMDB",
			trackerTMDB: true,
			wantTMDB:    0,
		},
		{
			name:         "preserve explicit TMDB",
			explicitTMDB: true,
			wantTMDB:     456789,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imdbID := 1234567
			tmdbID := 456789
			overrides := api.ExternalIDOverrides{IMDBID: &imdbID}
			if tc.explicitTMDB {
				overrides.TMDBID = &tmdbID
			}
			tmdbClient := &stubTMDB{
				findResult: tmdb.FindResult{TMDBID: tmdbID, Category: "MOVIE"},
				metadata: tmdb.MetadataResult{
					Title:          "Conflicting Metadata",
					TMDBType:       "Movie",
					IMDbID:         imdbID,
					ExternalIMDbID: 7654321,
				},
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{info: imdb.Info{IMDbID: "tt1234567", Title: "Example Anchor"}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)

			state := preparationstate.State{
				SourcePath:          "Example.Anchor.2026.1080p-GRP.mkv",
				MediaInfoCategory:   "MOVIE",
				ExternalIDOverrides: overrides,
			}
			if tc.trackerTMDB {
				state.TrackerData = []api.TrackerMetadata{{TMDBID: tmdbID}}
			}
			result, err := svc.resolveExternalIdentity(context.Background(), state)
			if err != nil {
				t.Fatalf("resolve conflicting identity: %v", err)
			}
			if result.Identity.IMDBID != imdbID || result.Identity.TMDBID != tc.wantTMDB {
				t.Fatalf("explicit identity changed: %#v", result.Identity)
			}
			if (result.ProviderMetadata.TMDB != nil) != tc.explicitTMDB {
				t.Fatalf("TMDB metadata authority = %#v", result.ProviderMetadata.TMDB)
			}
			if tc.explicitTMDB && len(result.LookupWarnings) != 0 || !tc.explicitTMDB && len(result.LookupWarnings) != 1 {
				t.Fatalf("correction warnings = %#v", result.LookupWarnings)
			}
		})
	}
}

func TestResolveExternalIDsUsesExplicitTMDBForDownstreamMetadata(t *testing.T) {
	for _, tc := range []struct {
		name               string
		tmdbIMDbID         int
		tvPack             bool
		dailyDate          string
		season             int
		wantDailyCalls     int
		wantEpisodeCalls   int
		wantSeasonCalls    int
		wantLocalizedCalls int
		wantSeason         int
		wantEpisode        int
		wantEpisodeTitle   string
	}{
		{
			name:               "conflicting explicit IDs daily episode",
			tmdbIMDbID:         7654321,
			dailyDate:          "2026-09-08",
			wantDailyCalls:     1,
			wantEpisodeCalls:   1,
			wantSeasonCalls:    1,
			wantLocalizedCalls: 3,
			wantSeason:         2,
			wantEpisode:        7,
			wantEpisodeTitle:   "Matched Episode",
		},
		{
			name:               "matching explicit IDs daily episode",
			tmdbIMDbID:         1234567,
			dailyDate:          "2026-09-08",
			wantDailyCalls:     1,
			wantEpisodeCalls:   1,
			wantSeasonCalls:    1,
			wantLocalizedCalls: 3,
			wantSeason:         2,
			wantEpisode:        7,
			wantEpisodeTitle:   "Matched Episode",
		},
		{
			name:               "conflicting explicit IDs season pack",
			tmdbIMDbID:         7654321,
			tvPack:             true,
			season:             3,
			wantSeasonCalls:    1,
			wantLocalizedCalls: 2,
			wantSeason:         3,
			wantEpisodeTitle:   "Matched Season",
		},
		{
			name:               "matching explicit IDs season pack",
			tmdbIMDbID:         1234567,
			tvPack:             true,
			season:             3,
			wantSeasonCalls:    1,
			wantLocalizedCalls: 2,
			wantSeason:         3,
			wantEpisodeTitle:   "Matched Season",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imdbID := 1234567
			tmdbID := 456789
			tmdbClient := &stubTMDB{
				metadata: tmdb.MetadataResult{
					Title:          "Example Series",
					TMDBType:       "Scripted",
					IMDbID:         imdbID,
					ExternalIMDbID: tc.tmdbIMDbID,
				},
				dailySeason:  2,
				dailyEpisode: 7,
				episodeDetails: tmdb.EpisodeDetails{
					Name:          "Matched Episode",
					SeasonNumber:  2,
					EpisodeNumber: 7,
				},
				seasonDetails: tmdb.SeasonDetails{Name: "Matched Season", SeasonNumber: 3},
				localizedByType: map[string]map[string]any{
					"main":    {"name": "Série Localizada", "overview": "Sinopse localizada"},
					"season":  {"name": "Temporada Localizada", "overview": "Sinopse da temporada"},
					"episode": {"name": "Episódio Localizado", "overview": "Sinopse do episódio"},
				},
			}
			svc := newTestService(t, &fakeRepo{},
				WithTrackerRegistry(localizedMetadataTestRegistry(t)),
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example Series",
					Type:   "tvSeries",
				}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)

			result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
				SourcePath:          "/media/Example.Series.2026-09-08.1080p-GRP.mkv",
				MediaInfoCategory:   "TV",
				DailyEpisodeDate:    tc.dailyDate,
				SeasonInt:           tc.season,
				TVPack:              tc.tvPack,
				EvidenceTrackers:    []string{"BJS"},
				ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: &tmdbID, IMDBID: &imdbID},
			})
			if err != nil {
				t.Fatalf("resolve downstream TMDB metadata: %v", err)
			}
			if result.Identity.TMDBID != tmdbID || result.Identity.IMDBID != imdbID {
				t.Fatalf("explicit identity changed: %#v", result.Identity)
			}
			if tmdbClient.dailyCalls != tc.wantDailyCalls || tmdbClient.episodeCalls != tc.wantEpisodeCalls ||
				len(tmdbClient.localizedInputs) != tc.wantLocalizedCalls {
				t.Fatalf(
					"downstream TMDB calls = daily:%d episode:%d localized:%d",
					tmdbClient.dailyCalls,
					tmdbClient.episodeCalls,
					len(tmdbClient.localizedInputs),
				)
			}
			if tmdbClient.seasonCalls != tc.wantSeasonCalls {
				t.Fatalf("TMDB season calls = %d, want %d", tmdbClient.seasonCalls, tc.wantSeasonCalls)
			}
			if result.SeasonInt != tc.wantSeason || result.EpisodeInt != tc.wantEpisode || result.EpisodeTitle != tc.wantEpisodeTitle {
				t.Fatalf("episode metadata = season:%d episode:%d title:%q", result.SeasonInt, result.EpisodeInt, result.EpisodeTitle)
			}
			if result.ProviderMetadata.TMDB == nil {
				t.Fatalf("TMDB metadata = %#v", result.ProviderMetadata.TMDB)
			}
		})
	}
}

func TestResolveExternalIDsGatesRejectedTVDBFromEpisodeMetadata(t *testing.T) {
	for _, tc := range []struct {
		name             string
		metadataTVDBID   int
		wantEpisodeCalls int
		wantEpisodeTitle string
		wantMetadata     bool
	}{
		{name: "conflicting explicit TVDB", metadataTVDBID: 999},
		{
			name:             "matching explicit TVDB",
			metadataTVDBID:   200,
			wantEpisodeCalls: 1,
			wantEpisodeTitle: "Matched TVDB Episode",
			wantMetadata:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tvdbID := 200
			tvdbClient := &stubTVDB{
				seriesMetadata: tvdb.SeriesMetadata{TVDBID: tc.metadataTVDBID, Name: "Example Series"},
				episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
					ID:           201,
					SeasonNumber: 1,
					Number:       1,
					Name:         "Matched TVDB Episode",
				}}},
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(&stubTMDB{}),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(tvdbClient),
				WithTVmazeClient(&stubTVmaze{}),
			)

			result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
				SourcePath:        "/media/Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory: "TV",
				SeasonInt:         1,
				EpisodeInt:        1,
				ExternalIDOverrides: api.ExternalIDOverrides{
					TVDBID: &tvdbID,
				},
			})
			if err != nil {
				t.Fatalf("resolve TVDB identity: %v", err)
			}
			if result.Identity.TVDBID != tvdbID || result.Identity.Provenance.TVDB != api.IdentityProvenanceExplicit {
				t.Fatalf("explicit TVDB identity changed: %#v", result.Identity)
			}
			if tvdbClient.episodeCalls != tc.wantEpisodeCalls || result.EpisodeTitle != tc.wantEpisodeTitle {
				t.Fatalf("TVDB downstream metadata = calls:%d title:%q", tvdbClient.episodeCalls, result.EpisodeTitle)
			}
			if (result.ProviderMetadata.TVDB != nil) != tc.wantMetadata {
				t.Fatalf("TVDB metadata = %#v", result.ProviderMetadata.TVDB)
			}
		})
	}
}

func TestResolveExternalIDsUsesStaleStoredExplicitPinBeforeProviderFacts(t *testing.T) {
	const sourcePath = "/media/Example.Series.2026-09-08.1080p-GRP.mkv"
	const storedIMDBID = 1234567
	tmdbID := 456789
	repo := &fakeRepo{ids: api.ExternalIdentity{
		SourcePath: sourcePath,
		IMDBID:     storedIMDBID,
		Provenance: api.IdentityProvenanceSet{IMDB: api.IdentityProvenanceExplicit},
	}}
	tmdbClient := &stubTMDB{
		metadata: tmdb.MetadataResult{
			Title:          "Conflicting Series",
			TMDBType:       "Scripted",
			IMDbID:         7654321,
			ExternalIMDbID: 7654321,
		},
		dailySeason:  2,
		dailyEpisode: 7,
		episodeDetails: tmdb.EpisodeDetails{
			Name:          "Conflicting Episode",
			SeasonNumber:  2,
			EpisodeNumber: 7,
		},
		localizedData: map[string]any{"name": "Conflicting Localized Series"},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Stored Pin Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        sourcePath,
		StoredDataFresh:   false,
		MediaInfoCategory: "TV",
		DailyEpisodeDate:  "2026-09-08",
		EvidenceTrackers:  []string{"BJS"},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: &tmdbID,
		},
	})
	if err != nil {
		t.Fatalf("resolve stale stored pin: %v", err)
	}
	if result.Identity.IMDBID != storedIMDBID || result.Identity.Overrides.IMDB != api.OverrideStateValue || result.Identity.TMDBID != tmdbID {
		t.Fatalf("stored pin identity = %#v", result.Identity)
	}
	if result.ProviderMetadata.TMDB == nil {
		t.Fatalf("explicit TMDB metadata discarded: %#v", result.ProviderMetadata.TMDB)
	}
	if tmdbClient.dailyCalls != 1 || tmdbClient.episodeCalls != 1 || tmdbClient.seasonCalls != 1 || len(tmdbClient.localizedInputs) != 3 {
		t.Fatalf("explicit TMDB downstream calls: daily=%d episode=%d season=%d localized=%d", tmdbClient.dailyCalls, tmdbClient.episodeCalls, tmdbClient.seasonCalls, len(tmdbClient.localizedInputs))
	}
	if result.SeasonInt != 2 || result.EpisodeInt != 7 || result.EpisodeTitle != "Conflicting Episode" {
		t.Fatalf("explicit TMDB episode facts: season=%d episode=%d title=%q", result.SeasonInt, result.EpisodeInt, result.EpisodeTitle)
	}
}

func TestResolveExternalIDsResetStoredTMDBPinAllowsAutomaticLookup(t *testing.T) {
	const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv"
	const storedTMDBID = 111
	const storedIMDBID = 222
	const resolvedTMDBID = 333

	for _, test := range []struct {
		name            string
		storedDataFresh bool
		storedOverride  api.OverrideState
		storedTMDBID    int
	}{
		{
			name:            "fresh stored value",
			storedDataFresh: true,
			storedOverride:  api.OverrideStateValue,
			storedTMDBID:    storedTMDBID,
		},
		{
			name:            "stale stored value",
			storedDataFresh: false,
			storedOverride:  api.OverrideStateValue,
			storedTMDBID:    storedTMDBID,
		},
		{
			name:            "fresh stored clear",
			storedDataFresh: true,
			storedOverride:  api.OverrideStateClear,
		},
		{
			name:            "stale stored clear",
			storedDataFresh: false,
			storedOverride:  api.OverrideStateClear,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stored := api.ExternalIdentity{
				SourcePath: sourcePath,
				Category:   api.CanonicalCategoryMovie,
				TMDBID:     test.storedTMDBID,
				IMDBID:     storedIMDBID,
				Provenance: api.IdentityProvenanceSet{
					Category: api.IdentityProvenanceExplicit,
					TMDB:     api.IdentityProvenanceExplicit,
					IMDB:     api.IdentityProvenanceExplicit,
				},
				Overrides: api.IdentityOverrideState{
					Category: api.OverrideStateValue,
					TMDB:     test.storedOverride,
					IMDB:     api.OverrideStateValue,
				},
			}
			tmdbClient := &stubTMDB{
				findResult: tmdb.FindResult{TMDBID: resolvedTMDBID, Category: "MOVIE"},
				metadata: tmdb.MetadataResult{
					TMDBType:       "Movie",
					Title:          "Current Movie",
					IMDbID:         storedIMDBID,
					ExternalIMDbID: storedIMDBID,
				},
			}
			repo := &fakeRepo{
				ids: stored,
				meta: api.SourceScopedMetadata{
					SourcePath: sourcePath,
					TMDB: &api.TMDBMetadata{
						TMDBID:   storedTMDBID,
						Category: "movie",
						Title:    "Stored Movie",
					},
				},
			}
			svc := newTestService(t, repo,
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: formatIMDbID(storedIMDBID),
					Title:  "Current Movie",
					Type:   "movie",
				}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			state := preparationstate.State{
				SourcePath:          sourcePath,
				StoredDataFresh:     test.storedDataFresh,
				Release:             api.ReleaseInfo{Title: "Example Movie", Category: "MOVIE"},
				IdentityResetFields: []api.CorrectionField{api.CorrectionFieldIdentityTMDB},
			}
			if test.storedDataFresh {
				state.Identity = stored
				state.ProviderMetadata = repo.meta
			}
			result, err := svc.resolveExternalIdentity(t.Context(), state)
			if err != nil {
				t.Fatalf("resolve reset identity: %v", err)
			}
			if result.Identity.TMDBID != resolvedTMDBID || result.Identity.Provenance.TMDB == api.IdentityProvenanceExplicit ||
				result.Identity.Overrides.TMDB == api.OverrideStateValue || result.Identity.Overrides.TMDB == api.OverrideStateClear {
				t.Fatalf("reset TMDB identity = %#v", result.Identity)
			}
			if result.Identity.IMDBID != storedIMDBID || result.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit ||
				result.Identity.Overrides.IMDB != api.OverrideStateValue || result.Identity.Category != api.CanonicalCategoryMovie {
				t.Fatalf("unreset stored identity changed: %#v", result.Identity)
			}
			if tmdbClient.findCalls != 1 || tmdbClient.metaCalls != 1 || result.ProviderMetadata.TMDB == nil ||
				result.ProviderMetadata.TMDB.TMDBID != resolvedTMDBID {
				t.Fatalf("reset TMDB lookup = calls:%d/%d metadata:%#v", tmdbClient.findCalls, tmdbClient.metaCalls, result.ProviderMetadata.TMDB)
			}
		})
	}
}

func TestResolveExternalIDsCategoryResetUsesParsedMovieCategory(t *testing.T) {
	sourcePath := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p-GRP.mkv")

	for _, test := range []struct {
		name                    string
		resetCategory           bool
		wantCategory            api.CanonicalCategory
		wantCandidateProvenance api.IdentityProvenance
		wantCanonicalProvenance api.IdentityProvenance
	}{
		{
			name:                    "reset stored category",
			resetCategory:           true,
			wantCategory:            api.CanonicalCategoryMovie,
			wantCandidateProvenance: api.IdentityProvenanceUnknown,
			wantCanonicalProvenance: api.IdentityProvenanceProvider,
		},
		{
			name:                    "preserves unmarked category",
			wantCategory:            api.CanonicalCategoryTV,
			wantCandidateProvenance: api.IdentityProvenanceExplicit,
			wantCanonicalProvenance: api.IdentityProvenanceExplicit,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stored := api.ExternalIdentity{
				SourcePath: sourcePath,
				Category:   api.CanonicalCategoryTV,
				Provenance: api.IdentityProvenanceSet{Category: api.IdentityProvenanceExplicit},
				Overrides:  api.IdentityOverrideState{Category: api.OverrideStateValue},
			}
			tmdbClient := &stubTMDB{
				searchFn: func(input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
					return tmdb.SearchOutcome{TMDBID: 333, Category: input.Category}, nil
				},
				metadata: tmdb.MetadataResult{TMDBType: string(test.wantCategory), Title: "Example Title"},
			}
			repo := &fakeRepo{ids: stored}
			service := newTestService(t, repo,
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			state := preparationstate.State{
				SourcePath:      sourcePath,
				StoredDataFresh: true,
				Identity:        stored,
				Release:         api.ReleaseInfo{Title: "Example Movie", Category: "MOVIE"},
			}
			if test.resetCategory {
				state.IdentityResetFields = []api.CorrectionField{api.CorrectionFieldReleaseNameCategory}
			}

			candidate, err := service.resolveExternalIdentity(t.Context(), state)
			if err != nil {
				t.Fatalf("resolve provider candidate: %v", err)
			}
			if len(tmdbClient.searchInputs) != 1 || tmdbClient.searchInputs[0].Category != strings.ToUpper(string(test.wantCategory)) {
				t.Fatalf("TMDB search inputs = %#v", tmdbClient.searchInputs)
			}
			if candidate.Identity.Category != test.wantCategory ||
				candidate.Identity.Provenance.Category != test.wantCandidateProvenance {
				t.Fatalf("provider candidate category = %#v", candidate.Identity)
			}

			resolver, err := externalidentity.NewWithCandidateSource(repo, staticCandidateSource{state: candidate})
			if err != nil {
				t.Fatalf("new identity resolver: %v", err)
			}
			resolved, err := resolver.Resolve(t.Context(), externalidentity.Request{
				SourcePath:        sourcePath,
				SourceFingerprint: "category-reset-source",
				Generation:        1,
				Intent: externalidentity.ResolutionIntent{
					IdentityResetFields: state.IdentityResetFields,
				},
			})
			if err != nil {
				t.Fatalf("resolve canonical identity: %v", err)
			}
			if resolved.Identity.Category != test.wantCategory ||
				resolved.Identity.Provenance.Category != test.wantCanonicalProvenance {
				t.Fatalf("canonical category = %#v", resolved.Identity)
			}
		})
	}
}

func TestResolveExternalIDsUsesExplicitTVmazeForEpisodeMetadata(t *testing.T) {
	for _, tc := range []struct {
		name             string
		metadataIMDbID   int
		selectedID       int
		wantEpisodeCalls int
		wantEpisodeTitle string
		wantMetadata     bool
	}{
		{
			name:             "conflicting explicit TVmaze links",
			metadataIMDbID:   7654321,
			wantEpisodeCalls: 1,
			wantEpisodeTitle: "Matched TVmaze Episode",
			wantMetadata:     true,
		},
		{
			name:           "wrong requested TVmaze resource",
			selectedID:     999,
			metadataIMDbID: 1234567,
		},
		{
			name:             "matching explicit TVmaze",
			metadataIMDbID:   1234567,
			wantEpisodeCalls: 1,
			wantEpisodeTitle: "Matched TVmaze Episode",
			wantMetadata:     true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imdbID := 1234567
			tvmazeID := 55
			selectedID := tc.selectedID
			if selectedID == 0 {
				selectedID = tvmazeID
			}
			tvmazeClient := &stubTVmaze{
				result: tvmaze.SearchResult{
					SelectedID: selectedID,
					Candidates: []tvmaze.Candidate{{
						ID:        selectedID,
						Name:      "Example Series",
						Externals: tvmaze.Externals{IMDB: formatIMDbID(tc.metadataIMDbID)},
					}},
				},
				episodeData: &tvmaze.EpisodeData{
					EpisodeName:   "Matched TVmaze Episode",
					SeasonNumber:  1,
					EpisodeNumber: 1,
				},
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(&stubTMDB{}),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example Series",
					Type:   "tvSeries",
				}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(tvmazeClient),
			)

			result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
				SourcePath:        "/media/Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory: "TV",
				SeasonInt:         1,
				EpisodeInt:        1,
				ExternalIDOverrides: api.ExternalIDOverrides{
					IMDBID:   &imdbID,
					TVmazeID: &tvmazeID,
				},
			})
			if err != nil {
				t.Fatalf("resolve TVmaze identity: %v", err)
			}
			if result.Identity.TVmazeID != tvmazeID || result.Identity.Provenance.TVmaze != api.IdentityProvenanceExplicit {
				t.Fatalf("explicit TVmaze identity changed: %#v", result.Identity)
			}
			if tvmazeClient.episodeNumberCalls != tc.wantEpisodeCalls || result.EpisodeTitle != tc.wantEpisodeTitle {
				t.Fatalf("TVmaze downstream metadata = calls:%d title:%q", tvmazeClient.episodeNumberCalls, result.EpisodeTitle)
			}
			if (result.ProviderMetadata.TVmaze != nil) != tc.wantMetadata {
				t.Fatalf("TVmaze metadata = %#v", result.ProviderMetadata.TVmaze)
			}
		})
	}
}

func TestResolveExternalIDsAllowsDownstreamTMDBAfterConflictingInferredIDIsReplaced(t *testing.T) {
	imdbID := 1234567
	tmdbClient := &stubTMDB{
		findResult: tmdb.FindResult{TMDBID: 222, Category: "TV"},
		metadataFn: func(input tmdb.MetadataInput) (tmdb.MetadataResult, error) {
			if input.TMDBID != 222 {
				t.Errorf("metadata lookup TMDB ID = %d, want replacement 222", input.TMDBID)
			}
			return tmdb.MetadataResult{}, errors.New("replacement metadata unavailable")
		},
		dailySeason:  2,
		dailyEpisode: 7,
		localizedData: map[string]any{
			"name":     "Série Localizada",
			"overview": "Sinopse localizada",
		},
	}
	svc := newTestService(t, &fakeRepo{},
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "/media/Example.Series.2026-09-08.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		DailyEpisodeDate:  "2026-09-08",
		EvidenceTrackers:  []string{"BJS"},
		TrackerData:       []api.TrackerMetadata{{TMDBID: 111}},
		ExternalIDOverrides: api.ExternalIDOverrides{
			IMDBID: &imdbID,
		},
	})
	if err != nil {
		t.Fatalf("resolve replacement TMDB identity: %v", err)
	}
	if result.Identity.TMDBID != 222 || result.Identity.Provenance.TMDB != api.IdentityProvenanceProvider {
		t.Fatalf("replacement TMDB identity = %#v", result.Identity)
	}
	if tmdbClient.dailyCalls != 1 || tmdbClient.episodeCalls != 1 || len(tmdbClient.localizedInputs) != 3 {
		t.Fatalf(
			"replacement downstream calls = daily:%d episode:%d localized:%d",
			tmdbClient.dailyCalls,
			tmdbClient.episodeCalls,
			len(tmdbClient.localizedInputs),
		)
	}
}

func TestResolveExternalIDsKeepsManualMetadataWithoutInferringConflictingSibling(t *testing.T) {
	for _, provider := range []string{"TMDB", "TVmaze"} {
		t.Run(provider, func(t *testing.T) {
			overrides := api.ExternalIDOverrides{
				TMDBID:   new(0),
				IMDBID:   new(1234567),
				TVmazeID: new(0),
			}
			if provider == "TMDB" {
				overrides.TMDBID = new(444555)
			} else {
				overrides.TVmazeID = new(55)
			}
			tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
				Title:          "Example Selected Series",
				TMDBType:       "Scripted",
				IMDbID:         1234567,
				TVDBID:         222333,
				ExternalIMDbID: 7654321,
				ExternalTVDBID: 222333,
				MALID:          444,
			}, anilistMetadata: tmdb.AniListMetadataResult{MALID: 444, TitleRomaji: "Example Selected Series"}}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithTVmazeClient(&stubTVmaze{result: tvmaze.SearchResult{
					SelectedID: 55,
					IMDBID:     7654321,
					TVDBID:     222333,
					Candidates: []tvmaze.Candidate{{
						ID:        55,
						Name:      "Example Selected Series",
						Externals: tvmaze.Externals{IMDB: "tt7654321", TVDB: 222333},
					}},
				}}),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example IMDb Selection",
					Type:   "tvSeries",
				}}),
				WithTVDBClient(&stubTVDB{
					id:             222333,
					name:           "Unverified Sibling",
					seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Unverified Sibling"},
				}),
			)
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:          "Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory:   "TV",
				ExternalIDOverrides: overrides,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Identity.IMDBID != 1234567 || result.Identity.TVDBID != 0 || result.ProviderMetadata.TVDB != nil {
				t.Fatalf("contradictory manual-provider links inferred a sibling: %#v", result.Identity)
			}
			if provider == "TMDB" && result.ProviderMetadata.TMDB == nil || provider == "TVmaze" && result.ProviderMetadata.TVmaze == nil {
				t.Fatal("cross-link disagreement discarded manual provider metadata")
			}
			if provider == "TMDB" {
				if result.Identity.MALID != 444 || result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.MALID != 444 {
					t.Fatal("selected TMDB did not supply MAL independently of the conflicting IMDb link")
				}
				before := tmdbClient.metaCalls
				result.StoredDataFresh = true
				result.ExternalIDOverrides.KeepTMDB = new(true)
				kept, err := svc.resolveExternalIdentity(t.Context(), result)
				if err != nil {
					t.Fatal(err)
				}
				if kept.Identity.MALID != 444 || kept.ProviderMetadata.AniList == nil || kept.ProviderMetadata.TMDB == nil || tmdbClient.metaCalls != before {
					t.Fatal("kept TMDB lost MAL recovery or fetched its metadata again")
				}
			}
			if len(result.LookupWarnings) != 0 {
				t.Fatalf("manual selection blocked: %v", result.LookupWarnings)
			}
		})
	}
	for _, test := range []struct {
		name      string
		tvdbIMDb  int
		wantTMDB  int
		wantMaze  int
		clearTMDB bool
	}{
		{
			name:      "TVDB disagrees with IMDb before TVmaze reverse lookup",
			tvdbIMDb:  7654321,
			clearTMDB: true,
		},
		{name: "TVDB disagrees with IMDb before TMDB reverse lookup", tvdbIMDb: 7654321},
		{
			name:     "TVDB agrees with IMDb",
			tvdbIMDb: 1234567,
			wantTMDB: 444555,
			wantMaze: 55,
		},
		{
			name:     "TVDB has no IMDb link",
			wantTMDB: 444555,
			wantMaze: 55,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			overrides := api.ExternalIDOverrides{IMDBID: new(1234567), TVDBID: new(222333)}
			if test.clearTMDB {
				overrides.TMDBID = new(0)
			}
			links := api.TVDBRemoteLinks{Status: api.MetadataEvidenceStatusComplete}
			if test.tvdbIMDb > 0 {
				links.Links = []api.TVDBRemoteLink{{
					Provider: api.IdentityProviderIMDB,
					ID:       test.tvdbIMDb,
					State:    "valid",
				}}
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(&stubTMDB{
					findResult: tmdb.FindResult{TMDBID: 444555, Category: "TV"},
					metadata: tmdb.MetadataResult{
						Title:          "Example Sibling",
						TMDBType:       "Scripted",
						ExternalIMDbID: 1234567,
						ExternalTVDBID: 222333,
					},
				}),
				WithTVmazeClient(&stubTVmaze{result: tvmaze.SearchResult{
					SelectedID:       55,
					LookupDependency: api.IdentityDependency{TVDBID: 222333},
					Candidates: []tvmaze.Candidate{{
						ID:        55,
						Name:      "Example Sibling",
						Externals: tvmaze.Externals{IMDB: "tt1234567", TVDB: 222333},
					}},
				}}),
				WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{
					TVDBID:      222333,
					Name:        "Example TVDB Selection",
					RemoteLinks: links,
				}}),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example IMDb Selection",
					Type:   "tvSeries",
				}}),
			)
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:          "Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory:   "TV",
				ExternalIDOverrides: overrides,
			})
			if err != nil {
				t.Fatal(err)
			}
			ids, metadata := result.Identity, result.ProviderMetadata
			if ids.IMDBID != 1234567 || ids.TVDBID != 222333 || metadata.IMDB == nil || metadata.TVDB == nil ||
				ids.TMDBID != test.wantTMDB || (metadata.TMDB != nil) != (test.wantTMDB > 0) ||
				ids.TVmazeID != test.wantMaze || (metadata.TVmaze != nil) != (test.wantMaze > 0) {
				t.Fatalf("unexpected sibling admission or loss of selected metadata: identity=%+v", ids)
			}
		})
	}
}

func TestResolveExternalIDsChecksSelectedTVDBDuringTVDBOutage(t *testing.T) {
	for _, test := range []struct {
		name       string
		linkedTVDB int
		wantTMDB   int
	}{
		{name: "conflicting link", linkedTVDB: 909},
		{
			name:       "agreeing link",
			linkedTVDB: 303,
			wantTMDB:   101,
		},
		{name: "unknown link", wantTMDB: 101},
	} {
		t.Run(test.name, func(t *testing.T) {
			outage := errors.New("synthetic TVDB outage")
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(&stubTMDB{
					findResult: tmdb.FindResult{TMDBID: 101, Category: "TV"},
					metadata:   tmdb.MetadataResult{Title: "Example Reverse Match", TMDBType: "Scripted"},
				}),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{seriesMetadataErr: outage, remoteLinksErr: outage}),
				WithTVmazeClient(&stubTVmaze{result: tvmaze.SearchResult{
					SelectedID: 404,
					TVDBID:     test.linkedTVDB,
					Candidates: []tvmaze.Candidate{{
						ID:        404,
						Name:      "Example Selected Series",
						Externals: tvmaze.Externals{TVDB: test.linkedTVDB},
					}},
				}}),
			)
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:          "Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory:   "TV",
				ExternalIDOverrides: api.ExternalIDOverrides{TVDBID: new(303), TVmazeID: new(404)},
			})
			if err != nil {
				t.Fatal(err)
			}
			ids, metadata := result.Identity, result.ProviderMetadata
			if ids.TVDBID != 303 || ids.TVmazeID != 404 || metadata.TVmaze == nil || ids.TMDBID != test.wantTMDB ||
				(metadata.TVDB != nil && metadata.TVDB.DisplayName() != "") || (metadata.TMDB != nil) != (test.wantTMDB > 0) {
				t.Fatalf("TVDB outage changed manual authority or allowed an inferred sibling: identity=%+v TMDB=%+v", ids, metadata.TMDB)
			}
		})
	}
}

func TestResolveExternalIDsReconcilesExplicitTMDBAndTVmazeLinks(t *testing.T) {
	for _, tc := range []struct {
		name           string
		tvmazeIMDBID   int
		tvmazeTVDBID   int
		wantSiblingIDs bool
	}{
		{
			name:         "conflicting links",
			tvmazeIMDBID: 7654321,
			tvmazeTVDBID: 999888,
		},
		{
			name:           "matching links",
			tvmazeIMDBID:   1234567,
			tvmazeTVDBID:   222333,
			wantSiblingIDs: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmdbID := 444555
			tvmazeID := 55
			tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
				Title:          "Example Series",
				TMDBType:       "Scripted",
				IMDbID:         1234567,
				TVDBID:         222333,
				ExternalIMDbID: 1234567,
				ExternalTVDBID: 222333,
				MALID:          444,
			}}
			tvmazeClient := &keptTVmazeClient{
				result: tvmaze.SearchResult{
					SelectedID: tvmazeID,
					IMDBID:     tc.tvmazeIMDBID,
					TVDBID:     tc.tvmazeTVDBID,
					Candidates: []tvmaze.Candidate{{
						ID:        tvmazeID,
						Name:      "Example Series",
						Externals: tvmaze.Externals{IMDB: formatIMDbID(tc.tvmazeIMDBID), TVDB: tc.tvmazeTVDBID},
					}},
				},
				read: func(context.Context, int) (int, int, error) {
					return tc.tvmazeIMDBID, tc.tvmazeTVDBID, nil
				},
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{info: imdb.Info{
					IMDbID: "tt1234567",
					Title:  "Example Series",
					Type:   "tvSeries",
				}}),
				WithTVDBClient(&stubTVDB{id: 222333, seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
				WithTVmazeClient(tvmazeClient),
			)

			result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
				SourcePath:        "Example.Series.S01E01.1080p-GRP.mkv",
				MediaInfoCategory: "TV",
				ExternalIDOverrides: api.ExternalIDOverrides{
					TMDBID:   &tmdbID,
					TVmazeID: &tvmazeID,
				},
			})
			if err != nil {
				t.Fatalf("resolve explicit anchors: %v", err)
			}
			if result.Identity.TMDBID != tmdbID || result.Identity.TVmazeID != tvmazeID {
				t.Fatalf("explicit anchors changed: %#v", result.Identity)
			}
			wantIMDBID, wantTVDBID := 0, 0
			if tc.wantSiblingIDs {
				wantIMDBID, wantTVDBID = 1234567, 222333
			}
			if result.Identity.IMDBID != wantIMDBID || result.Identity.TVDBID != wantTVDBID {
				t.Fatalf("sibling identity = %#v", result.Identity)
			}
			wantMALID := 444
			if result.Identity.MALID != wantMALID {
				t.Fatalf("selected TMDB supplied MAL %d, want %d", result.Identity.MALID, wantMALID)
			}
			if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TVmaze == nil {
				t.Fatalf("provider metadata = %#v", result.ProviderMetadata)
			}
			result.StoredDataFresh = true
			result.ExternalFreshness = api.ExternalFreshnessReuse
			result.ExternalIDOverrides.KeepTVmaze = new(true)
			reused, err := svc.resolveExternalIdentity(t.Context(), result)
			if err != nil {
				t.Fatal(err)
			}
			if reused.Identity.IMDBID != wantIMDBID || reused.Identity.TVDBID != wantTVDBID ||
				reused.ProviderMetadata.TMDB == nil || reused.ProviderMetadata.TVmaze == nil {
				t.Fatalf("reused pins and siblings = %+v, metadata = %+v", reused.Identity, reused.ProviderMetadata)
			}
			beforeTMDB, beforeTVmaze := tmdbClient.metaCalls, tvmazeClient.calls
			result.ExternalIDOverrides.KeepTMDB, result.ExternalIDOverrides.KeepTVmaze = new(true), new(true)
			kept, err := svc.resolveExternalIdentity(t.Context(), result)
			if err != nil {
				t.Fatal(err)
			}
			if kept.Identity.MALID != wantMALID || tmdbClient.metaCalls != beforeTMDB || tvmazeClient.calls != beforeTVmaze {
				t.Fatal("kept TMDB lost MAL recovery or repeated provider lookups")
			}
			if len(result.LookupWarnings) != 0 {
				t.Fatalf("lookup warnings = %#v", result.LookupWarnings)
			}
		})
	}
}

func TestResolveExternalIDsReusePinnedTMDBRejectsUnverifiedMediaInfoIMDb(t *testing.T) {
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example Movie", TMDBType: "Movie"}}
	svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
	input := preparationstate.State{
		SourcePath:          "Example.Movie.2024.1080p-GRP.mkv",
		MediaInfoCategory:   "MOVIE",
		MediaInfoIMDBID:     7654321,
		ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: new(444555)},
	}
	for _, freshness := range []api.ExternalFreshness{api.ExternalFreshnessLoad, api.ExternalFreshnessReuse} {
		input.ExternalFreshness = freshness
		result, err := svc.resolveExternalIdentity(t.Context(), input)
		if err != nil || result.Identity.IMDBID != 0 || result.ProviderMetadata.IMDB != nil || result.ProviderMetadata.TMDB == nil {
			t.Fatalf("freshness %q retained unrelated MediaInfo IMDb ID: identity=%+v metadata=%+v err=%v", freshness,
				result.Identity, result.ProviderMetadata, err)
		}
		input.Identity, input.ProviderMetadata, input.StoredDataFresh = result.Identity, result.ProviderMetadata, true
	}
}

func TestResolveExternalIDsReverifiesFreshStoredExplicitTMDBAnchor(t *testing.T) {
	const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv"
	tmdbID := 444555
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Movie",
		TMDBType:       "Movie",
		IMDbID:         1234567,
		ExternalIMDbID: 1234567,
	}}
	repo := &fakeRepo{}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Movie",
			Type:   "movie",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	first, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        sourcePath,
		MediaInfoCategory: "MOVIE",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: &tmdbID,
		},
	})
	if err != nil {
		t.Fatalf("resolve first preparation: %v", err)
	}
	if first.Identity.IMDBID != 1234567 || first.Identity.Provenance.TMDB != api.IdentityProvenanceExplicit ||
		first.Identity.Overrides.TMDB != api.OverrideStateValue || first.ProviderMetadata.TMDB == nil {
		t.Fatalf("first preparation did not resolve TMDB siblings: identity=%#v metadata=%#v", first.Identity, first.ProviderMetadata.TMDB)
	}

	repo.ids = first.Identity
	repo.meta = first.ProviderMetadata
	fresh := preparationstate.State{
		SourcePath:       sourcePath,
		StoredDataFresh:  true,
		Identity:         repo.ids,
		ProviderMetadata: repo.meta,
	}
	second, err := svc.resolveExternalIdentity(context.Background(), fresh)
	if err != nil {
		t.Fatalf("resolve fresh preparation: %v", err)
	}
	if tmdbClient.metaCalls != 2 {
		t.Fatalf("TMDB metadata calls = %d, want one per preparation", tmdbClient.metaCalls)
	}
	if second.Identity.TMDBID != tmdbID || second.Identity.IMDBID != 1234567 {
		t.Fatalf("fresh preparation identity = %#v", second.Identity)
	}
	if second.ProviderMetadata.TMDB == nil || second.ProviderMetadata.TMDB.TMDBID != tmdbID {
		t.Fatalf("fresh TMDB metadata = %#v", second.ProviderMetadata.TMDB)
	}
}

func TestResolveExternalIDsReverifiesFreshStoredExplicitTVmazeAnchor(t *testing.T) {
	const sourcePath = "/media/Example.Series.S01E01.1080p-GRP.mkv"
	tvmazeID := 55
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: tvmazeID,
		IMDBID:     1234567,
		Candidates: []tvmaze.Candidate{{
			ID:        tvmazeID,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt1234567"},
		}},
	}}
	repo := &fakeRepo{}
	svc := newTestService(t, repo,
		WithTMDBClient(&stubTMDB{}),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(tvmazeClient),
	)

	first, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        sourcePath,
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVmazeID: &tvmazeID,
		},
	})
	if err != nil {
		t.Fatalf("resolve first preparation: %v", err)
	}
	if first.Identity.IMDBID != 1234567 || first.Identity.Provenance.TVmaze != api.IdentityProvenanceExplicit ||
		first.Identity.Overrides.TVmaze != api.OverrideStateValue || first.ProviderMetadata.TVmaze == nil {
		t.Fatalf("first preparation did not resolve TVmaze siblings: identity=%#v metadata=%#v", first.Identity, first.ProviderMetadata.TVmaze)
	}

	repo.ids = first.Identity
	repo.meta = first.ProviderMetadata
	fresh := preparationstate.State{
		SourcePath:       sourcePath,
		StoredDataFresh:  true,
		Identity:         repo.ids,
		ProviderMetadata: repo.meta,
	}
	second, err := svc.resolveExternalIdentity(context.Background(), fresh)
	if err != nil {
		t.Fatalf("resolve fresh preparation: %v", err)
	}
	if tvmazeClient.calls != 2 {
		t.Fatalf("TVmaze metadata calls = %d, want one per preparation", tvmazeClient.calls)
	}
	if second.Identity.TVmazeID != tvmazeID || second.Identity.IMDBID != 1234567 {
		t.Fatalf("fresh preparation identity = %#v", second.Identity)
	}
	if second.ProviderMetadata.TVmaze == nil || second.ProviderMetadata.TVmaze.TVmazeID != tvmazeID {
		t.Fatalf("fresh TVmaze metadata = %#v", second.ProviderMetadata.TVmaze)
	}
}

func TestResolveExternalIDsReconcilesFreshStoredExplicitAnchorLinks(t *testing.T) {
	const sourcePath = "/media/Example.Series.S01E01.1080p-GRP.mkv"
	tmdbID := 444555
	tvmazeID := 55
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Series",
		TMDBType:       "Scripted",
		IMDbID:         1234567,
		TVDBID:         222333,
		ExternalIMDbID: 1234567,
		ExternalTVDBID: 222333,
	}}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: tvmazeID,
		IMDBID:     1234567,
		TVDBID:     222333,
		Candidates: []tvmaze.Candidate{{
			ID:        tvmazeID,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt1234567", TVDB: 222333},
		}},
	}}
	repo := &fakeRepo{}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
		WithTVmazeClient(tvmazeClient),
	)

	first, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        sourcePath,
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID:   &tmdbID,
			TVmazeID: &tvmazeID,
		},
	})
	if err != nil {
		t.Fatalf("resolve first preparation: %v", err)
	}
	if first.ProviderMetadata.TMDB == nil || first.ProviderMetadata.TVmaze == nil {
		t.Fatalf("first preparation metadata = %#v", first.ProviderMetadata)
	}

	tvmazeClient.result.IMDBID = 7654321
	tvmazeClient.result.TVDBID = 999888
	tvmazeClient.result.Candidates[0].Externals = tvmaze.Externals{IMDB: "tt7654321", TVDB: 999888}
	repo.ids = first.Identity
	repo.meta = first.ProviderMetadata
	fresh := preparationstate.State{
		SourcePath:       sourcePath,
		StoredDataFresh:  true,
		Identity:         repo.ids,
		ProviderMetadata: repo.meta,
	}
	second, err := svc.resolveExternalIdentity(context.Background(), fresh)
	if err != nil {
		t.Fatalf("resolve fresh preparation: %v", err)
	}
	if tmdbClient.metaCalls != 2 || tvmazeClient.calls != 2 {
		t.Fatalf("fresh anchor verification calls = TMDB:%d TVmaze:%d", tmdbClient.metaCalls, tvmazeClient.calls)
	}
	if second.Identity.TMDBID != tmdbID || second.Identity.TVmazeID != tvmazeID || second.Identity.IMDBID != 0 || second.Identity.TVDBID != 0 {
		t.Fatalf("reconciled fresh identity = %#v", second.Identity)
	}
	if second.ProviderMetadata.TMDB == nil || second.ProviderMetadata.TVmaze == nil || len(second.LookupWarnings) != 0 {
		t.Fatalf("reconciled fresh metadata=%#v warnings=%#v", second.ProviderMetadata, second.LookupWarnings)
	}
}

func TestResolveExternalIDsPreservesUnanchoredProviderResultsWithConflictingLinks(t *testing.T) {
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Series",
		TMDBType:       "Scripted",
		IMDbID:         1234567,
		TVDBID:         222333,
		ExternalIMDbID: 1234567,
		ExternalTVDBID: 222333,
	}}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		IMDBID:     7654321,
		TVDBID:     999888,
		Candidates: []tvmaze.Candidate{{
			ID:        55,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt7654321", TVDB: 999888},
		}},
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "/media/Example.Series.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		TrackerData: []api.TrackerMetadata{{
			TMDBID: 444555,
			IMDBID: 1234567,
			TVDBID: 222333,
		}},
		SceneTVmazeID: 55,
	})
	if err != nil {
		t.Fatalf("resolve unanchored identity: %v", err)
	}
	if result.Identity.TMDBID != 444555 || result.Identity.TVmazeID != 55 || result.Identity.IMDBID != 1234567 || result.Identity.TVDBID != 222333 {
		t.Fatalf("unanchored identity = %#v", result.Identity)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TVmaze == nil || len(result.LookupWarnings) != 0 {
		t.Fatalf("unanchored metadata=%#v warnings=%#v", result.ProviderMetadata, result.LookupWarnings)
	}
}

func TestResolveExternalIDsReplacesTVDBLookupStubWithTMDBLinkedSeriesMetadata(t *testing.T) {
	const (
		tmdbID            = 401001
		imdbID            = 401002
		lookupTVDBID      = 401003
		canonicalTVDBID   = 401004
		canonicalTVDBName = "Canonical Series B"
	)
	sourcePath := filepath.Join(t.TempDir(), "Canonical.Series.B.S01E01.1080p-GRP.mkv")
	tvdbClient := &stubTVDB{
		id:   lookupTVDBID,
		name: "Lookup Series A",
		seriesMetadata: tvdb.SeriesMetadata{
			TVDBID:          canonicalTVDBID,
			Name:            canonicalTVDBName,
			Overview:        "Canonical overview B",
			NameEnglish:     "Canonical English B",
			FirstAired:      "2024-02-03",
			Type:            "Scripted",
			OriginalCountry: "AU",
			Genres:          []string{"Drama", "Mystery"},
		},
	}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(&stubTMDB{metadata: tmdb.MetadataResult{
			TMDBType:       "TV",
			TVDBID:         canonicalTVDBID,
			ExternalTVDBID: canonicalTVDBID,
		}}),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt401002",
			Title:  "Canonical Series B",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:        sourcePath,
		MediaInfoCategory: "TV",
		SceneTMDBID:       tmdbID,
		SceneIMDB:         imdbID,
	})
	if err != nil {
		t.Fatalf("resolve TVDB link conflict: %v", err)
	}
	if result.Identity.TVDBID != canonicalTVDBID {
		t.Fatalf("TVDB identity = %d, want canonical %d", result.Identity.TVDBID, canonicalTVDBID)
	}
	if result.Identity.Dependencies.TVDB != (api.IdentityDependency{ID: canonicalTVDBID, TMDBID: tmdbID}) {
		t.Fatalf("TVDB dependency = %#v", result.Identity.Dependencies.TVDB)
	}
	if tvdbClient.seriesMetadataCalls != 1 {
		t.Fatalf("TVDB series metadata calls = %d, want 1", tvdbClient.seriesMetadataCalls)
	}
	if result.ProviderMetadata.TVDB == nil {
		t.Fatal("expected canonical TVDB metadata")
	}
	if result.ProviderMetadata.TVDB.TVDBID != canonicalTVDBID ||
		result.ProviderMetadata.TVDB.Name != canonicalTVDBName ||
		result.ProviderMetadata.TVDB.Overview != "Canonical overview B" ||
		result.ProviderMetadata.TVDB.Genres != "Drama, Mystery" {
		t.Fatalf("TVDB metadata = %#v", result.ProviderMetadata.TVDB)
	}
	if result.ProviderMetadata.TVDB.TVDBID == lookupTVDBID || result.ProviderMetadata.TVDB.Name == "Lookup Series A" {
		t.Fatalf("TVDB lookup stub leaked into canonical metadata: %#v", result.ProviderMetadata.TVDB)
	}

	display, err := preparedrelease.ProjectDisplay(api.PreparedRelease{
		Identity:         result.Identity,
		ProviderMetadata: result.ProviderMetadata,
	})
	if err != nil {
		t.Fatalf("project display: %v", err)
	}
	for _, provider := range display.Providers {
		if provider.Provider == api.IdentityProviderTVDB && provider.ID == canonicalTVDBID {
			if provider.Summary.Title != canonicalTVDBName {
				t.Fatalf("TVDB display title = %q, want %q", provider.Summary.Title, canonicalTVDBName)
			}
			return
		}
	}
	t.Fatalf("display omitted canonical TVDB provider: %#v", display.Providers)
}

func TestResolveExternalIDsSQLiteFreshProvenanceOnlyAnchorClearsStoredGuess(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	sourcePath := filepath.Join(base, "Example.Movie.2026.1080p-GRP.mkv")
	if err := os.WriteFile(sourcePath, []byte("video"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	dbPath := filepath.Join(base, "metadata.sqlite")
	repo, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if err := repo.Migrate(); err != nil {
		t.Fatalf("migrate repository: %v", err)
	}

	service := newTestService(t, repo,
		WithConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: dbPath}}),
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithTMDBClient(&stubTMDB{}),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	request := testCollectionRequest(t, api.Request{SourcePath: sourcePath})
	request.Manifest.SourcePath = sourcePath
	if _, err := service.CollectPreparationEvidence(ctx, request); err != nil {
		t.Fatalf("seed source fingerprint: %v", err)
	}
	if err := repo.SaveExternalIdentity(ctx, api.ExternalIdentity{
		SourcePath: sourcePath,
		TMDBID:     999888,
		IMDBID:     1234567,
		Category:   api.CanonicalCategoryMovie,
		Provenance: api.IdentityProvenanceSet{
			TMDB:     api.IdentityProvenanceProvider,
			IMDB:     api.IdentityProvenanceExplicit,
			Category: api.IdentityProvenanceProvider,
		},
	}); err != nil {
		t.Fatalf("save stored identity: %v", err)
	}
	if err := repo.SaveExternalMetadata(ctx, api.SourceScopedMetadata{
		SourcePath: sourcePath,
		TMDB:       &api.TMDBMetadata{TMDBID: 999888, Title: "Stale Provider Guess"},
	}); err != nil {
		t.Fatalf("save stored metadata: %v", err)
	}
	loaded, err := repo.GetExternalIdentity(ctx, sourcePath)
	if err != nil {
		t.Fatalf("load stored identity: %v", err)
	}
	if loaded.Provenance.IMDB != api.IdentityProvenanceExplicit || loaded.Overrides != (api.IdentityOverrideState{}) {
		t.Fatalf("SQLite identity shape = %#v", loaded)
	}

	pipeline := &recordingEvidencePipeline{service: service}
	collector, err := preparedrelease.NewEvidenceCollector(pipeline)
	if err != nil {
		t.Fatalf("new evidence collector: %v", err)
	}
	if _, err := collector.Collect(ctx, request); err != nil {
		t.Fatalf("collect fresh preparation: %v", err)
	}
	if !pipeline.state.StoredDataFresh {
		t.Fatal("expected SQLite-backed source metadata to load as fresh")
	}
	if pipeline.state.Identity.IMDBID != 1234567 || pipeline.state.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit ||
		pipeline.state.Identity.Overrides != (api.IdentityOverrideState{}) || pipeline.state.Identity.TMDBID != 0 || pipeline.state.ProviderMetadata.TMDB != nil {
		t.Fatalf("collector candidate retained stored guess: identity=%#v metadata=%#v", pipeline.state.Identity, pipeline.state.ProviderMetadata)
	}

	resolver, err := externalidentity.NewWithCandidateSource(repo, collector)
	if err != nil {
		t.Fatalf("new identity resolver: %v", err)
	}
	resolved, err := resolver.Resolve(ctx, externalidentity.Request{
		SourcePath:        sourcePath,
		SourceFingerprint: "sqlite-fresh-source",
		Generation:        1,
	})
	if err != nil {
		t.Fatalf("resolve fresh identity: %v", err)
	}
	if resolved.Identity.IMDBID != 1234567 || resolved.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit || resolved.Identity.TMDBID != 0 {
		t.Fatalf("resolved identity restored stored guess: %#v", resolved.Identity)
	}
	if resolved.ProviderMetadata.TMDB != nil {
		t.Fatalf("resolved metadata restored rejected snapshot: %#v", resolved.ProviderMetadata)
	}
}

func TestResolveExternalIDsSQLiteDiscardsObsoleteAutomaticTVBeforeMovieDefault(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	sourcePath := filepath.Join(base, "unknown")
	if err := os.Mkdir(sourcePath, 0o755); err != nil {
		t.Fatalf("create source: %v", err)
	}
	videoPath := filepath.Join(sourcePath, "untitled.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if parsed := ParseReleaseInfo(sourcePath); parsed.Category != "" || parsed.Season != 0 || parsed.Episode != 0 {
		t.Fatalf("ambiguous source unexpectedly supplied category evidence: %#v", parsed)
	}
	dbPath := filepath.Join(base, "metadata.sqlite")
	repo, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if err := repo.Migrate(); err != nil {
		t.Fatalf("migrate repository: %v", err)
	}

	tmdbClient := &stubTMDB{searchErr: errors.New("tmdb unavailable")}
	imdbClient := &stubIMDB{searchFn: func(imdb.SearchInput) (imdb.SearchResult, error) {
		return imdb.SearchResult{}, errors.New("imdb unavailable")
	}}
	service := newTestService(t, repo,
		WithConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: dbPath}}),
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	request := testCollectionRequest(t, api.Request{SourcePath: sourcePath})
	request.Manifest.SourcePath = sourcePath
	if _, err := service.CollectPreparationEvidence(ctx, request); err != nil {
		t.Fatalf("seed source fingerprint: %v", err)
	}
	if err := repo.SaveExternalIdentity(ctx, api.ExternalIdentity{
		SourcePath: sourcePath,
		TVDBID:     123456,
		Category:   api.CanonicalCategoryTV,
		Provenance: api.IdentityProvenanceSet{
			TVDB:     api.IdentityProvenanceProvider,
			Category: api.IdentityProvenanceProvider,
		},
	}); err != nil {
		t.Fatalf("save stale identity: %v", err)
	}
	if err := os.WriteFile(videoPath, []byte("updated video"), 0o600); err != nil {
		t.Fatalf("stale source fingerprint: %v", err)
	}

	pipeline := &recordingEvidencePipeline{service: service}
	collector, err := preparedrelease.NewEvidenceCollector(pipeline)
	if err != nil {
		t.Fatalf("new evidence collector: %v", err)
	}
	facts, err := collector.Collect(ctx, request)
	if err != nil {
		t.Fatalf("collect stale preparation: %v", err)
	}
	if pipeline.state.StoredDataFresh {
		t.Fatal("expected changed source to invalidate stored metadata")
	}
	if tmdbClient.searchCalls == 0 || imdbClient.searchCalls == 0 {
		t.Fatalf("expected failed provider lookups, tmdb=%d imdb=%d", tmdbClient.searchCalls, imdbClient.searchCalls)
	}
	if facts.NamingCategory != api.CanonicalCategoryMovie || pipeline.state.Identity.Category != api.CanonicalCategoryMovie {
		t.Fatalf("collected naming category = %q, candidate category = %q, want movie", facts.NamingCategory, pipeline.state.Identity.Category)
	}

	resolver, err := externalidentity.NewWithCandidateSource(repo, collector)
	if err != nil {
		t.Fatalf("new identity resolver: %v", err)
	}
	resolved, err := resolver.Resolve(ctx, externalidentity.Request{
		SourcePath:        sourcePath,
		SourceFingerprint: "sqlite-stale-source",
		Generation:        1,
	})
	if err != nil {
		t.Fatalf("resolve stale identity: %v", err)
	}
	if resolved.Identity.Category != api.CanonicalCategoryMovie || resolved.Identity.TVDBID != 0 || resolved.ProviderMetadata.TVDB != nil {
		t.Fatalf("resolved identity = %+v, want movie without obsolete TVDB evidence", resolved.Identity)
	}
}

func TestResolveExternalIDsSQLiteStaleProvenanceOnlyClearBlocksSiblingPromotion(t *testing.T) {
	ctx := context.Background()
	repo, err := db.Open(filepath.Join(t.TempDir(), "metadata.sqlite"))
	if err != nil {
		t.Fatalf("open repository: %v", err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if err := repo.Migrate(); err != nil {
		t.Fatalf("migrate repository: %v", err)
	}
	const sourcePath = "/media/Example.Movie.2026.1080p-GRP.mkv"
	if err := repo.SaveExternalIdentity(ctx, api.ExternalIdentity{
		SourcePath: sourcePath,
		TMDBID:     444555,
		Category:   api.CanonicalCategoryMovie,
		Provenance: api.IdentityProvenanceSet{
			TMDB: api.IdentityProvenanceExplicit,
			IMDB: api.IdentityProvenanceExplicit,
		},
	}); err != nil {
		t.Fatalf("save stored identity: %v", err)
	}
	loaded, err := repo.GetExternalIdentity(ctx, sourcePath)
	if err != nil {
		t.Fatalf("load stored identity: %v", err)
	}
	if loaded.IMDBID != 0 || loaded.Provenance.IMDB != api.IdentityProvenanceExplicit || loaded.Overrides != (api.IdentityOverrideState{}) {
		t.Fatalf("SQLite clear shape = %#v", loaded)
	}

	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Movie",
		TMDBType:       "Movie",
		IMDbID:         7654321,
		ExternalIMDbID: 7654321,
	}}
	imdbClient := &stubIMDB{}
	service := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	result, err := service.collectExternalIdentityEvidence(ctx, preparationstate.State{SourcePath: sourcePath})
	if err != nil {
		t.Fatalf("collect stale identity: %v", err)
	}
	if result.Identity.TMDBID != 444555 || result.Identity.IMDBID != 0 || result.Identity.Overrides.IMDB != api.OverrideStateClear {
		t.Fatalf("stored clear was not preserved: %#v", result.Identity)
	}
	if imdbClient.searchCalls != 0 || imdbClient.infoCalls != 0 {
		t.Fatalf("stored clear triggered IMDb lookup: search=%d info=%d", imdbClient.searchCalls, imdbClient.infoCalls)
	}
	if tmdbClient.metaCalls != 1 || result.ProviderMetadata.TMDB == nil {
		t.Fatalf("TMDB anchor metadata = calls:%d metadata:%#v", tmdbClient.metaCalls, result.ProviderMetadata.TMDB)
	}
}

func TestResolveExternalIDsRejectsInferredTVmazeConflictingWithExplicitTMDB(t *testing.T) {
	tmdbID := 444555
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Series",
		TMDBType:       "Scripted",
		IMDbID:         1234567,
		TVDBID:         222333,
		ExternalIMDbID: 1234567,
		ExternalTVDBID: 222333,
	}}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		Candidates: []tvmaze.Candidate{{
			ID:        55,
			Name:      "Conflicting Series",
			Externals: tvmaze.Externals{IMDB: "tt7654321", TVDB: 999888},
		}},
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
		WithTVmazeClient(tvmazeClient),
	)

	input := preparationstate.State{
		SourcePath:        "Example.Series.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: &tmdbID,
		},
	}
	for _, freshness := range []api.ExternalFreshness{api.ExternalFreshnessLoad, api.ExternalFreshnessReuse} {
		input.ExternalFreshness = freshness
		result, err := svc.resolveExternalIdentity(t.Context(), input)
		if err != nil {
			t.Fatalf("resolve explicit TMDB anchor: %v", err)
		}
		if result.Identity.TMDBID != tmdbID || result.Identity.IMDBID != 1234567 || result.Identity.TVDBID != 222333 || result.Identity.TVmazeID != 0 {
			t.Fatalf("freshness %q reconciled identity = %#v", freshness, result.Identity)
		}
		if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TVmaze != nil || len(result.LookupWarnings) == 0 {
			t.Fatalf("freshness %q reconciled metadata=%#v warnings=%#v", freshness, result.ProviderMetadata, result.LookupWarnings)
		}
		input.Identity, input.ProviderMetadata, input.StoredDataFresh = result.Identity, result.ProviderMetadata, true
	}
}

func TestResolveExternalIDsUsesExplicitTVmazeCrossReferences(t *testing.T) {
	tvmazeID := 55
	tmdbClient := &stubTMDB{
		findFn: func(input tmdb.FindInput) (tmdb.FindResult, error) {
			if input.IMDbID != "tt1234567" || input.TVDBID != 222333 {
				return tmdb.FindResult{}, nil
			}
			return tmdb.FindResult{TMDBID: 444555, Category: "TV"}, nil
		},
		metadata: tmdb.MetadataResult{
			Title:          "Example Series",
			TMDBType:       "Scripted",
			IMDbID:         1234567,
			TVDBID:         222333,
			ExternalIMDbID: 1234567,
			ExternalTVDBID: 222333,
		},
	}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		IMDBID:     1234567,
		TVDBID:     222333,
		Candidates: []tvmaze.Candidate{{
			ID:        55,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt1234567", TVDB: 222333},
		}},
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Series.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVmazeID: &tvmazeID,
		},
	})
	if err != nil {
		t.Fatalf("resolve TVmaze identity: %v", err)
	}
	if result.Identity.TVmazeID != 55 || result.Identity.IMDBID != 1234567 || result.Identity.TVDBID != 222333 || result.Identity.TMDBID != 444555 {
		t.Fatalf("TVmaze cross-reference identity = %#v", result.Identity)
	}
	if tmdbClient.findCalls != 1 || tmdbClient.searchCalls != 0 || tmdbClient.metaCalls != 1 {
		t.Fatalf("TMDB calls = find:%d search:%d metadata:%d", tmdbClient.findCalls, tmdbClient.searchCalls, tmdbClient.metaCalls)
	}
	if len(tmdbClient.findInputs) != 1 || !tmdbClient.findInputs[0].RequireExternalIDAgreement {
		t.Fatalf("anchored TMDB lookup did not require external ID agreement: %#v", tmdbClient.findInputs)
	}
}

func TestResolveExternalIDsRejectsInferredTMDBConflictingWithExplicitTVmaze(t *testing.T) {
	tvmazeID := 55
	tmdbClient := &stubTMDB{
		findResult: tmdb.FindResult{TMDBID: 444555, Category: "TV"},
		metadata: tmdb.MetadataResult{
			Title:          "Conflicting Series",
			TMDBType:       "Scripted",
			IMDbID:         7654321,
			TVDBID:         222333,
			ExternalIMDbID: 7654321,
			ExternalTVDBID: 222333,
		},
	}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: tvmazeID,
		IMDBID:     1234567,
		TVDBID:     222333,
		Candidates: []tvmaze.Candidate{{
			ID:        tvmazeID,
			Name:      "Example Series",
			Externals: tvmaze.Externals{IMDB: "tt1234567", TVDB: 222333},
		}},
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Series",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 222333, Name: "Example Series"}}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Series.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVmazeID: &tvmazeID,
		},
	})
	if err != nil {
		t.Fatalf("resolve explicit TVmaze anchor: %v", err)
	}
	if result.Identity.TVmazeID != tvmazeID || result.Identity.IMDBID != 1234567 || result.Identity.TVDBID != 222333 || result.Identity.TMDBID != 0 {
		t.Fatalf("reconciled identity = %#v", result.Identity)
	}
	if result.ProviderMetadata.TVmaze == nil || result.ProviderMetadata.TMDB != nil || len(result.LookupWarnings) == 0 {
		t.Fatalf("reconciled metadata=%#v warnings=%#v", result.ProviderMetadata, result.LookupWarnings)
	}
}

func TestResolveExternalIDsRejectsUnverifiedTVmazeTitleMatch(t *testing.T) {
	imdbID := 1234567
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{
		SelectedID: 55,
		Candidates: []tvmaze.Candidate{{ID: 55, Name: "Unrelated Title Match"}},
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(&stubTMDB{findResult: tmdb.FindResult{FilenameSearch: true}}),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt1234567",
			Title:  "Example Anchor",
			Type:   "tvSeries",
		}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Anchor.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			IMDBID: &imdbID,
		},
	})
	if err != nil {
		t.Fatalf("resolve TVmaze title match: %v", err)
	}
	if result.Identity.TVmazeID != 0 || result.ProviderMetadata.TVmaze != nil {
		t.Fatalf("unverified TVmaze title match became canonical: identity=%#v metadata=%#v", result.Identity, result.ProviderMetadata.TVmaze)
	}
	if len(result.LookupWarnings) != 1 || !strings.Contains(result.LookupWarnings[0], "did not verify the supplied IMDb ID") {
		t.Fatalf("verification warnings = %#v", result.LookupWarnings)
	}
}

func TestResolveExternalIDsTMDBAnchorSuppressesTVmazeNameFallback(t *testing.T) {
	tmdbID := 123
	tvmazeClient := &stubTVmaze{}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(&stubTMDB{metadata: tmdb.MetadataResult{
			Title:          "Example Anchor",
			TMDBType:       "TV",
			IMDbID:         1234567,
			ExternalIMDbID: 1234567,
		}}),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(tvmazeClient),
	)
	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:          "Example.Anchor.S01E01.1080p-GRP.mkv",
		MediaInfoCategory:   "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: &tmdbID},
	})
	if err != nil {
		t.Fatalf("resolve TMDB anchor: %v", err)
	}
	if len(tvmazeClient.inputs) == 0 {
		t.Fatal("expected TVmaze lookup attempts")
	}
	for _, input := range tvmazeClient.inputs {
		if input.AllowNameFallback || !input.StrictIDOnly {
			t.Fatalf("anchored TVmaze lookup permits title fallback: %#v", input)
		}
	}
	if result.Identity.TVmazeID != 0 || result.ProviderMetadata.TVmaze != nil {
		t.Fatalf("unverified TVmaze identity: %#v", result.Identity)
	}
}

func TestResolveExternalIDsMALOnlySuppressesTitleSelection(t *testing.T) {
	malID := 999
	tmdbClient := &stubTMDB{
		searchOutcome:   tmdb.SearchOutcome{TMDBID: 123, Category: "TV"},
		anilistMetadata: tmdb.AniListMetadataResult{MALID: malID, TitleRomaji: "Example Anime"},
	}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{searchResult: imdb.SearchResult{IMDbID: 1234567}}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Anime.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			MALID: &malID,
		},
	})
	if err != nil {
		t.Fatalf("resolve MAL identity: %v", err)
	}
	if result.Identity.MALID != malID || result.Identity.TMDBID != 0 || result.Identity.IMDBID != 0 {
		t.Fatalf("MAL-only identity = %#v", result.Identity)
	}
	if tmdbClient.searchCalls != 0 || tmdbClient.anilistCalls != 1 {
		t.Fatalf("provider calls = search:%d anilist:%d", tmdbClient.searchCalls, tmdbClient.anilistCalls)
	}
}

func TestResolveExternalIDsEpisodeTypeForcesTVTMDBSearchCategory(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 224372, Category: "TV"},
		metadata:      tmdb.MetadataResult{Title: "Example Show", TMDBType: "Scripted"},
	}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath: `/media/Example.Show.2025.11.10.1080p.WEB-DL.mkv`,
		Release: api.ReleaseInfo{
			Title:    "Example Show",
			Year:     2025,
			Category: "TV",
			Type:     "WEB-DL",
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.Category != api.CanonicalCategoryTV {
		t.Fatalf("expected category TV from release type episode, got %q", result.Identity.Category)
	}
	if tmdbClient.searchCalls != 1 {
		t.Fatalf("expected one tmdb search call, got %d", tmdbClient.searchCalls)
	}
	if len(tmdbClient.searchInputs) != 1 {
		t.Fatalf("expected one tmdb search input, got %d", len(tmdbClient.searchInputs))
	}
	if tmdbClient.searchInputs[0].Category != "TV" {
		t.Fatalf("expected tmdb search category TV, got %q", tmdbClient.searchInputs[0].Category)
	}
	if !tmdbClient.searchInputs[0].DontSwitch {
		t.Fatalf("expected tmdb tv search to disable category switching")
	}
}

func TestResolveExternalIDsSearchStagesPreserveConfidentUnattendedMatches(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{searchFn: func(input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
		switch input.SearchYear {
		case 2025, 2026:
			return tmdb.SearchOutcome{}, nil
		case 2024:
			return tmdb.SearchOutcome{TMDBID: 4242, Category: "TV"}, nil
		default:
			return tmdb.SearchOutcome{}, nil
		}
	}}
	imdbClient := &stubIMDB{searchFn: func(input imdb.SearchInput) (imdb.SearchResult, error) {
		if input.SearchYear == 2024 {
			return imdb.SearchResult{IMDbID: 2424}, nil
		}
		return imdb.SearchResult{}, nil
	}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath: "/media/Example.Series.2025.1080p.WEB-DL.mkv",
		Policy:     preparationstate.CollectionPolicy{InteractionMode: api.InteractionModeUnattended},
		Release: api.ReleaseInfo{
			Title: "Example Series",
			Year:  2025,
			Type:  "episode",
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 4242 {
		t.Fatalf("expected staged tmdb id 4242, got %d", result.Identity.TMDBID)
	}
	if result.Identity.IMDBID != 2424 {
		t.Fatalf("expected staged imdb id 2424, got %d", result.Identity.IMDBID)
	}

	if len(tmdbClient.searchInputs) < 3 {
		t.Fatalf("expected staged tmdb searches, got %d", len(tmdbClient.searchInputs))
	}
	if tmdbClient.searchInputs[0].SearchYear != 2025 || tmdbClient.searchInputs[1].SearchYear != 2026 || tmdbClient.searchInputs[2].SearchYear != 2024 {
		t.Fatalf("unexpected tmdb stage years: %#v", tmdbClient.searchInputs)
	}
	for _, input := range tmdbClient.searchInputs {
		if input.Unattended {
			t.Fatalf("unattended CLI must retain ambiguous tmdb candidates")
		}
	}

	if len(imdbClient.searchInputs) < 3 {
		t.Fatalf("expected staged imdb searches, got %d", len(imdbClient.searchInputs))
	}
	if imdbClient.searchInputs[0].SearchYear != 2025 || imdbClient.searchInputs[1].SearchYear != 2026 || imdbClient.searchInputs[2].SearchYear != 2024 {
		t.Fatalf("unexpected imdb stage years: %#v", imdbClient.searchInputs)
	}
}

func TestResolveExternalIDsInteractiveCLIDoesNotForceUnattendedSearch(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{searchFn: func(_ tmdb.SearchInput) (tmdb.SearchOutcome, error) {
		return tmdb.SearchOutcome{TMDBID: 4242}, nil
	}}
	imdbClient := &stubIMDB{searchFn: func(_ imdb.SearchInput) (imdb.SearchResult, error) {
		return imdb.SearchResult{IMDbID: 2424}, nil
	}}
	svc := newTestService(t, repo, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient), WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))

	_, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: "/media/Example.Series.2025.1080p.WEB-DL.mkv",
		Policy:     preparationstate.CollectionPolicy{InteractionMode: api.InteractionModeInteractive},
		Release: api.ReleaseInfo{
			Title: "Example Series",
			Year:  2025,
			Type:  "episode",
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	for _, input := range tmdbClient.searchInputs {
		if input.Unattended {
			t.Fatalf("expected interactive tmdb search")
		}
	}
}

func TestResolveExternalIDsDailyDateSkipsParsedYearInSearch(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{searchFn: func(input tmdb.SearchInput) (tmdb.SearchOutcome, error) {
		if input.SearchYear != 0 {
			t.Fatalf("expected tmdb search year 0 for daily-date lookup, got %d", input.SearchYear)
		}
		return tmdb.SearchOutcome{TMDBID: 4242, Category: "TV"}, nil
	}}
	imdbClient := &stubIMDB{searchFn: func(input imdb.SearchInput) (imdb.SearchResult, error) {
		if input.SearchYear != 0 {
			t.Fatalf("expected imdb search year 0 for daily-date lookup, got %d", input.SearchYear)
		}
		return imdb.SearchResult{IMDbID: 2424}, nil
	}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:       "/media/Example.Quiz.2026.01.12.720p.HDTV.x264.mkv",
		DailyEpisodeDate: "2026-01-12",
		Release: api.ReleaseInfo{
			Title: "Example Quiz",
			Year:  2026,
			Type:  "episode",
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 4242 || result.Identity.IMDBID != 2424 {
		t.Fatalf("unexpected resolved ids: %#v", result.Identity)
	}
	if len(tmdbClient.searchInputs) != 1 {
		t.Fatalf("expected single tmdb search stage with year 0, got %d", len(tmdbClient.searchInputs))
	}
	if len(imdbClient.searchInputs) != 1 {
		t.Fatalf("expected single imdb search stage with year 0, got %d", len(imdbClient.searchInputs))
	}
}

func TestResolveExternalIDsFetchesIMDBAfterTMDBResolvesIt(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 224372, Category: "TV"},
		metadata: tmdb.MetadataResult{
			Title:    "Example Show",
			TMDBType: "Scripted",
			IMDbID:   1234567,
		},
	}
	imdbClient := &stubIMDB{info: imdb.Info{IMDbID: "tt1234567", Title: "Example Show"}}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Example.Show.S01E01.2160p.WEB-DL.mkv",
		MediaInfoCategory: "TV",
		Release:           api.ReleaseInfo{Title: "Example Show"},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.IMDBID != 1234567 {
		t.Fatalf("expected imdb id resolved from tmdb metadata, got %d", result.Identity.IMDBID)
	}
	if imdbClient.infoCalls == 0 {
		t.Fatalf("expected imdb metadata fetch after tmdb-imdb enrichment")
	}
	if result.ProviderMetadata.IMDB == nil {
		t.Fatalf("expected imdb metadata after enrichment")
	}
}

func TestResolveExternalIDsDoesNotTreatTMDBMovieWithoutIMDbAsTVMovie(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 1234, Category: "Movie"},
		metadata:      tmdb.MetadataResult{Title: "Example Movie", TMDBType: "Movie"},
	}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{idWhenTVMovie: 55, nameWhenTVMovie: "Example TV Movie"}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Example.Movie.2024.2160p.WEB-DL.mkv",
		MediaInfoCategory: "movie",
		Release:           api.ReleaseInfo{Title: "Example Movie", Year: 2024},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TVDBID != 0 {
		t.Fatalf("expected no tvdb id without imdb tv movie metadata, got %d", result.Identity.TVDBID)
	}
	if len(tvdbClient.tvMovieCalls) != 0 {
		t.Fatalf("expected no tvdb lookup for movie category, got calls %#v", tvdbClient.tvMovieCalls)
	}
}

func TestResolveExternalIDsDoesNotApplyTVDBForMovieCategory(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 1234, Category: "Movie"},
		metadata: tmdb.MetadataResult{
			Title:    "Example TV Movie",
			TMDBType: "Movie",
			TVDBID:   55,
		},
	}
	imdbClient := &stubIMDB{
		searchResult: imdb.SearchResult{IMDbID: 9876},
		info: imdb.Info{
			IMDbID: "tt0009876",
			Title:  "Example TV Movie",
			Type:   "tvMovie",
		},
	}
	tvdbClient := &stubTVDB{idWhenTVMovie: 55, nameWhenTVMovie: "Example TV Movie"}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	source := filepath.Join(t.TempDir(), "Example.TV.Movie.2024.1080p.WEB-DL.mkv")
	meta := preparationstate.State{
		SourcePath:        source,
		MediaInfoCategory: "movie",
		Release:           api.ReleaseInfo{Title: "Example TV Movie", Year: 2024},
		StoredDataFresh:   true,
		Identity: api.ExternalIdentity{
			SourcePath: source,
			TVDBID:     55,
			TVmazeID:   66,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: source,
			TVDB:       &api.TVDBMetadata{TVDBID: 55, Name: "Previous Series"},
			TVmaze:     &api.TVmazeMetadata{TVmazeID: 66, Name: "Previous Series"},
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TVDBID != 0 {
		t.Fatalf("expected no tvdb id for movie category, got %d", result.Identity.TVDBID)
	}
	if result.ProviderMetadata.TVDB != nil {
		t.Fatalf("expected no tvdb metadata for movie category, got %#v", result.ProviderMetadata.TVDB)
	}
	if len(tvdbClient.tvMovieCalls) != 0 {
		t.Fatalf("expected no tvdb lookup for movie category, got %#v", tvdbClient.tvMovieCalls)
	}
	if result.Identity.TVmazeID != 0 || result.ProviderMetadata.TVmaze != nil || tvmazeClient.calls != 0 {
		t.Fatalf("movie retained or fetched TVmaze results: identity=%+v metadata=%+v calls=%d", result.Identity, result.ProviderMetadata.TVmaze, tvmazeClient.calls)
	}
}

func TestResolveExternalIDsTVmazeWaitsForIDThenFallsBack(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 224372, Category: "TV"},
		metadata: tmdb.MetadataResult{
			Title:    "Example Show",
			TMDBType: "Scripted",
			TVDBID:   433631,
		},
	}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{SelectedID: 55, TVDBID: 433631}}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Example.Show.S01E01.2160p.WEB-DL.mkv",
		MediaInfoCategory: "TV",
		Release:           api.ReleaseInfo{Title: "Example Show"},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if tvmazeClient.calls != 1 {
		t.Fatalf("expected one tvmaze lookup after id enrichment, got %d", tvmazeClient.calls)
	}
	if len(tvmazeClient.inputs) != 1 {
		t.Fatalf("expected one tvmaze input")
	}
	if tvmazeClient.inputs[0].TVDBID == "" {
		t.Fatalf("expected tvmaze lookup to include tvdb id after enrichment")
	}
	if tvmazeClient.inputs[0].StrictIDOnly {
		t.Fatalf("expected second-pass tvmaze lookup to allow strict fallback")
	}
	if result.ProviderMetadata.TVmaze == nil || result.ProviderMetadata.TVmaze.TVmazeID != 55 {
		t.Fatalf("expected tvmaze metadata result")
	}
}

func TestResolveExternalIDsOverride(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Example", Year: 2024}}
	imdbClient := &stubIMDB{info: imdb.Info{IMDbID: "tt0000009", Title: "Override"}}
	tvdbClient := &stubTVDB{id: 55, name: "Tracker"}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath: "/media/file.mkv",
		TrackerData: []api.TrackerMetadata{{
			TMDBID: 1,
			IMDBID: 2,
			TVDBID: 3,
		}},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(999),
			IMDBID: new(111),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 999 || result.Identity.IMDBID != 111 {
		t.Fatalf("unexpected override ids: %#v", result.Identity)
	}
	if result.Identity.Provenance.TMDB != api.IdentityProvenanceExplicit || result.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit ||
		result.Identity.Overrides.TMDB != api.OverrideStateValue || result.Identity.Overrides.IMDB != api.OverrideStateValue {
		t.Fatalf("unexpected override sources: %#v", result.Identity)
	}
}

func TestResolveExternalIDsPreservesExplicitTVDBIDForMovieConflict(t *testing.T) {
	tvdbID := 345678
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(&stubTMDB{}),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "Example.Movie.2026.1080p-GRP.mkv",
		MediaInfoCategory: "MOVIE",
		SeasonInt:         1,
		EpisodeInt:        1,
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVDBID:   &tvdbID,
			TVmazeID: new(555004),
		},
	})
	if err != nil {
		t.Fatalf("resolve movie conflict: %v", err)
	}
	if result.Identity.TVDBID != tvdbID || result.Identity.Provenance.TVDB != api.IdentityProvenanceExplicit {
		t.Fatalf("explicit TVDB ID changed: %#v", result.Identity)
	}
	if result.Identity.TVmazeID != 555004 || result.ProviderMetadata.TVDB != nil || result.ProviderMetadata.TVmaze != nil ||
		tvdbClient.episodeCalls != 0 || tvmazeClient.episodeNumberCalls != 0 {
		t.Fatalf("movie used pinned TV providers despite its category: %+v", result.ProviderMetadata)
	}
	if len(result.LookupWarnings) != 1 || !strings.Contains(result.LookupWarnings[0], "Correct the TVDB ID or category") {
		t.Fatalf("correction warnings = %#v", result.LookupWarnings)
	}
}

func TestResolveExternalIDsRefetchesProviderSnapshotsAfterIDOverride(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Current TMDB", TMDBType: "Movie"}}
	imdbClient := &stubIMDB{info: imdb.Info{IMDbID: "tt0000111", Title: "Current IMDb"}}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:      "Example.Release.2026.1080p-GRP.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "Example.Release.2026.1080p-GRP.mkv",
			Category:   "movie",
			TMDBID:     1,
			IMDBID:     2,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "Example.Release.2026.1080p-GRP.mkv",
			TMDB:       &api.TMDBMetadata{TMDBID: 1, Title: "Stale TMDB"},
			IMDB:       &api.IMDBMetadata{IMDBID: 2, Title: "Stale IMDb"},
		},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(999),
			IMDBID: new(111),
		},
	})
	if err != nil {
		t.Fatalf("resolve changed provider IDs: %v", err)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.TMDBID != 999 || result.ProviderMetadata.TMDB.Title != "Current TMDB" {
		t.Fatalf("expected refetched TMDB snapshot, got %#v", result.ProviderMetadata.TMDB)
	}
	if result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.IMDB.IMDBID != 111 || result.ProviderMetadata.IMDB.Title != "Current IMDb" {
		t.Fatalf("expected refetched IMDb snapshot, got %#v", result.ProviderMetadata.IMDB)
	}
	if tmdbClient.metaCalls != 1 || imdbClient.infoCalls != 1 {
		t.Fatalf("expected one provider refetch each, got tmdb=%d imdb=%d", tmdbClient.metaCalls, imdbClient.infoCalls)
	}
}

func TestResolveExternalIDsRefetchesTMDBMetadataWhenCategoryChangesWithSameID(t *testing.T) {
	for _, test := range []struct {
		name              string
		storedCategory    api.CanonicalCategory
		requestedCategory string
		freshTitle        string
		freshGenres       string
		freshType         string
	}{
		{
			name:              "movie to tv",
			storedCategory:    api.CanonicalCategoryMovie,
			requestedCategory: "TV",
			freshTitle:        "Current Series",
			freshGenres:       "Science Fiction",
			freshType:         "Scripted",
		},
		{
			name:              "tv to movie",
			storedCategory:    api.CanonicalCategoryTV,
			requestedCategory: "MOVIE",
			freshTitle:        "Current Film",
			freshGenres:       "Thriller",
			freshType:         "Movie",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			category := test.requestedCategory
			tmdbClient := &stubTMDB{metadataFn: func(input tmdb.MetadataInput) (tmdb.MetadataResult, error) {
				if input.Category != strings.ToLower(test.requestedCategory) {
					t.Errorf("TMDB category = %q, want %q", input.Category, test.requestedCategory)
				}
				return tmdb.MetadataResult{
					Title:    test.freshTitle,
					Genres:   test.freshGenres,
					TMDBType: test.freshType,
				}, nil
			}}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)

			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:      "/media/Example.Release.2026.1080p-GRP.mkv",
				StoredDataFresh: true,
				Identity: api.ExternalIdentity{
					SourcePath: "/media/Example.Release.2026.1080p-GRP.mkv",
					Category:   test.storedCategory,
					TMDBID:     12345,
				},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: "/media/Example.Release.2026.1080p-GRP.mkv",
					TMDB: &api.TMDBMetadata{
						TMDBID:   12345,
						Category: string(test.storedCategory),
						Title:    "Stale title",
						Genres:   "Stale genre",
					},
				},
				ReleaseNameOverrides: api.ReleaseNameOverrides{Category: &category},
				ExternalIDOverrides:  api.ExternalIDOverrides{TMDBID: new(12345)},
			})
			if err != nil {
				t.Fatalf("resolve external identity: %v", err)
			}
			if tmdbClient.metaCalls != 1 {
				t.Fatalf("TMDB metadata calls = %d, want 1", tmdbClient.metaCalls)
			}
			if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.Title != test.freshTitle ||
				result.ProviderMetadata.TMDB.Genres != test.freshGenres || result.ProviderMetadata.TMDB.Category != strings.ToLower(test.requestedCategory) {
				t.Fatalf("TMDB metadata = %#v", result.ProviderMetadata.TMDB)
			}
		})
	}
}

func TestResolveExternalIDsClearIMDBSuppressesTMDBSiblingEnrichment(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		IMDbID:   777,
		TMDBType: "Movie",
		Title:    "Example",
	}}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:  "/media/file.mkv",
		TrackerData: []api.TrackerMetadata{{IMDBID: 2}},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(999),
			IMDBID: new(0),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.Identity.TMDBID != 999 {
		t.Fatalf("expected tmdb override 999, got %d", result.Identity.TMDBID)
	}
	if result.Identity.IMDBID != 0 || result.Identity.Overrides.IMDB != api.OverrideStateClear {
		t.Fatalf("expected imdb clear to remain authoritative, got %#v", result.Identity)
	}
	if imdbClient.infoCalls != 0 {
		t.Fatalf("expected imdb lookup suppressed, got %d calls", imdbClient.infoCalls)
	}
}

func TestResolveExternalIDsClearTMDBRefreshesDerivedTVDB(t *testing.T) {
	for _, found := range []bool{true, false} {
		t.Run(fmt.Sprintf("found=%t", found), func(t *testing.T) {
			sourcePath := filepath.Join(t.TempDir(), "Example.Series.S01E01.mkv")
			tmdbClient := &stubTMDB{}
			imdbClient := &stubIMDB{}
			tvdbClient := &stubTVDB{}
			if found {
				tvdbClient.id = 401003
				tvdbClient.name = "Example Series"
			}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
				WithTVDBClient(tvdbClient), WithTVmazeClient(&stubTVmaze{}))
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:        sourcePath,
				StoredDataFresh:   true,
				MediaInfoCategory: "TV",
				Identity: api.ExternalIdentity{
					SourcePath: sourcePath,
					TMDBID:     401001,
					IMDBID:     401002,
					TVDBID:     401004,
					Dependencies: api.IdentityDependencySet{
						TMDB: api.IdentityDependency{ID: 401001},
						IMDB: api.IdentityDependency{ID: 401002},
						TVDB: api.IdentityDependency{ID: 401004, TMDBID: 401001},
					},
					Provenance: api.IdentityProvenanceSet{
						TMDB: api.IdentityProvenanceProvider,
						IMDB: api.IdentityProvenanceProvider,
						TVDB: api.IdentityProvenanceProvider,
					},
				},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: sourcePath,
					TMDB: &api.TMDBMetadata{
						TMDBID:   401001,
						TVDBID:   401004,
						Title:    "Different Series",
						Category: "TV",
					},
					IMDB: &api.IMDBMetadata{
						IMDBID: 401002,
						Title:  "Example Series",
						Type:   "tvSeries",
					},
					TVDB: &api.TVDBMetadata{TVDBID: 401004, Name: "Different Series"},
				},
				ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: new(0)},
			})
			if err != nil {
				t.Fatalf("resolve after removal: %v", err)
			}
			if result.Identity.TMDBID != 0 || result.Identity.IMDBID != 401002 || result.Identity.TVDBID != tvdbClient.id {
				t.Fatalf("refreshed identity = %#v", result.Identity)
			}
			if len(tvdbClient.externalIMDbIDs) == 0 || tvdbClient.externalIMDbIDs[0] != "tt0401002" || tvdbClient.externalTMDBIDs[0] != "" {
				t.Fatalf("TVDB lookup anchors = IMDb:%v TMDB:%v", tvdbClient.externalIMDbIDs, tvdbClient.externalTMDBIDs)
			}
			if tmdbClient.findCalls+tmdbClient.searchCalls+tmdbClient.metaCalls != 0 || imdbClient.searchCalls != 0 {
				t.Fatal("removed TMDB or retained IMDb triggered a search")
			}
			if found {
				if result.ProviderMetadata.TVDB == nil || result.ProviderMetadata.TVDB.TVDBID != 401003 || result.ProviderMetadata.TVDB.Name != "Example Series" {
					t.Fatalf("refreshed TVDB metadata = %#v", result.ProviderMetadata.TVDB)
				}
			} else if result.ProviderMetadata.TVDB != nil {
				t.Fatalf("retained stale TVDB metadata = %#v", result.ProviderMetadata.TVDB)
			}
		})
	}
}

func TestResolveExternalIDsClearTMDBSuppressesRetainedIMDBLookup(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{findResult: tmdb.FindResult{TMDBID: 77075, Category: "TV"}}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}
	tvmazeClient := &stubTVmaze{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	meta := preparationstate.State{
		SourcePath:  "/media/file.mkv",
		TrackerData: []api.TrackerMetadata{{IMDBID: 159881, TMDBID: 1}},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(0),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if tmdbClient.findCalls != 0 || tmdbClient.searchCalls != 0 || tmdbClient.metaCalls != 0 {
		t.Fatalf("expected tmdb lookups suppressed, got find=%d search=%d metadata=%d", tmdbClient.findCalls, tmdbClient.searchCalls, tmdbClient.metaCalls)
	}
	if result.Identity.TMDBID != 0 || result.Identity.Overrides.TMDB != api.OverrideStateClear {
		t.Fatalf("expected tmdb clear to remain authoritative, got %#v", result.Identity)
	}
}

func TestResolveExternalIDsClearTVDBAndTVmazeSuppressesSiblingResolution(t *testing.T) {
	tmdbID := 999
	clearedID := 0
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:          "Example Series",
		TMDBType:       "TV",
		IMDbID:         777,
		TVDBID:         888,
		ExternalIMDbID: 777,
		ExternalTVDBID: 888,
	}}
	tvdbClient := &stubTVDB{id: 888}
	tvmazeClient := &stubTVmaze{result: tvmaze.SearchResult{SelectedID: 55}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(tvmazeClient),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "/media/Example.Series.S01E01.1080p-GRP.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID:   &tmdbID,
			TVDBID:   &clearedID,
			TVmazeID: &clearedID,
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.Identity.IMDBID != 777 {
		t.Fatalf("expected uncleared imdb sibling enrichment, got %#v", result.Identity)
	}
	if result.Identity.TVDBID != 0 || result.Identity.Overrides.TVDB != api.OverrideStateClear ||
		result.Identity.TVmazeID != 0 || result.Identity.Overrides.TVmaze != api.OverrideStateClear {
		t.Fatalf("expected tvdb and tvmaze clears to remain authoritative, got %#v", result.Identity)
	}
	if tvdbClient.calls != 0 || tvmazeClient.calls != 0 {
		t.Fatalf("expected cleared provider lookups suppressed, got tvdb=%d tvmaze=%d", tvdbClient.calls, tvmazeClient.calls)
	}
}

func TestResolveExternalIDsMissingRepo(t *testing.T) {
	svc := newTestService(t, nil)
	_, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{SourcePath: "/media/file.mkv"})
	if err == nil {
		t.Fatalf("expected error")
	}
	if !errors.Is(err, internalerrors.ErrInvalidInput) {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestResolveSearchTitleYearFromPathFallback(t *testing.T) {
	meta := preparationstate.State{
		SourcePath: `D:\Movies\2026 - Example Movie [DVD9.PAL]`,
	}

	title, secondary := resolveSearchTitles(meta)
	year := resolveSearchYear(meta)

	if title != "Example Movie" {
		t.Fatalf("expected normalized title, got %q", title)
	}
	if secondary != "" {
		t.Fatalf("expected empty secondary title, got %q", secondary)
	}
	if year != 2026 {
		t.Fatalf("expected inferred year 2026, got %d", year)
	}
}

func TestResolveSearchYearIgnoresManualYearForKnownTV(t *testing.T) {
	for _, tc := range []struct {
		name string
		meta preparationstate.State
		want int
	}{
		{
			name: "missing TVDB manual clear",
			meta: preparationstate.State{
				Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryTV},
				Release:              api.ReleaseInfo{Year: 2024},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(0)},
			},
			want: 0,
		},
		{
			name: "missing TVDB manual value",
			meta: preparationstate.State{
				Release:              api.ReleaseInfo{Category: "TV", Year: 2024},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(2030)},
			},
			want: 2030,
		},
		{
			name: "available TVDB ignores manual value",
			meta: preparationstate.State{
				Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryTV, TVDBID: 123},
				Release:              api.ReleaseInfo{Year: 2024},
				ProviderMetadata:     api.SourceScopedMetadata{TVDB: &api.TVDBMetadata{TVDBID: 123, Name: "Example Series"}},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(2030)},
			},
			want: 2024,
		},
		{
			name: "movie manual value",
			meta: preparationstate.State{
				Identity:             api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
				Release:              api.ReleaseInfo{Year: 2024},
				ReleaseNameOverrides: api.ReleaseNameOverrides{ManualYear: new(2030)},
			},
			want: 2030,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveSearchYear(tc.meta); got != tc.want {
				t.Fatalf("resolveSearchYear() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestApplyTVEpisodeMetadataDailyMappingMatch(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{dailySeason: 2, dailyEpisode: 7}

	meta := preparationstate.State{
		SourcePath:       "/media/Show.2024-01-15.mkv",
		DailyEpisodeDate: "2024-01-15",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, &stubTVmaze{})
	if updated.SeasonInt != 2 || updated.EpisodeInt != 7 {
		t.Fatalf("expected mapped season/episode 2/7, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
	}
	if updated.SeasonStr != "S02" || updated.EpisodeStr != "E07" {
		t.Fatalf("expected formatted season/episode S02/E07, got %q/%q", updated.SeasonStr, updated.EpisodeStr)
	}
}

func TestApplyTVEpisodeMetadataDailyMappingNoMatchDoesNotCoerceEpisode(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}

	meta := preparationstate.State{
		SourcePath:       "/media/Show.2024-01-15.mkv",
		DailyEpisodeDate: "2024-01-15",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, &stubTVmaze{})
	if updated.SeasonInt != 0 || updated.EpisodeInt != 0 {
		t.Fatalf("expected no mapped season/episode on non-match, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
	}
	if updated.SeasonStr != "" || updated.EpisodeStr != "" {
		t.Fatalf("expected empty formatted season/episode, got %q/%q", updated.SeasonStr, updated.EpisodeStr)
	}
}

func TestApplyTVEpisodeMetadataDailyMappingNoMatchDoesNotPersistParsedFallback(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}

	meta := preparationstate.State{
		SourcePath:       "/media/Daily.Show.2024-01-15.mkv",
		DailyEpisodeDate: "2024-01-15",
		Release: api.ReleaseInfo{
			Category: "TV",
			Season:   2024,
			Episode:  115,
		},
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, &stubTVmaze{})
	if updated.SeasonInt != 0 || updated.EpisodeInt != 0 {
		t.Fatalf("expected parsed fallback not to persist as canonical season/episode, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
	}
	if updated.SeasonStr != "" || updated.EpisodeStr != "" {
		t.Fatalf("expected empty formatted season/episode, got %q/%q", updated.SeasonStr, updated.EpisodeStr)
	}
	fallbackSeason, fallbackEpisode := updated.SeasonEpisodeWithParsedFallback()
	if fallbackSeason != 2024 || fallbackEpisode != 115 {
		t.Fatalf("expected parsed fallback 2024/115 to remain available, got %d/%d", fallbackSeason, fallbackEpisode)
	}
}

func TestApplyTVEpisodeMetadataUseSeasonEpisodePrefersTMDBDateMapping(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{dailySeason: 2, dailyEpisode: 7}
	useSeasonEpisode := true

	meta := preparationstate.State{
		SourcePath:       "/media/Show.2024-01-15.mkv",
		SeasonInt:        9,
		EpisodeInt:       99,
		SeasonStr:        "S09",
		EpisodeStr:       "E99",
		DailyEpisodeDate: "2024-01-15",
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			UseSeasonEpisode: &useSeasonEpisode,
		},
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, &stubTVmaze{})
	if updated.SeasonInt != 2 || updated.EpisodeInt != 7 {
		t.Fatalf("expected tmdb mapped season/episode 2/7, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
	}
	if !updated.TMDBDateMatch {
		t.Fatalf("expected tmdb date match to be recorded")
	}
}

func TestApplyTVEpisodeMetadataManualSeasonEpisodeInstructionsBecomeCanonical(t *testing.T) {
	for _, season := range []int{2, 2026} {
		seasonLabel := fmt.Sprintf("S%02d", season)
		t.Run(seasonLabel, func(t *testing.T) {
			svc := newTestService(t, &fakeRepo{})
			tmdbClient := &stubTMDB{dailySeason: 9, dailyEpisode: 9}
			tvmazeClient := &stubTVmaze{episodeData: &tvmaze.EpisodeData{SeasonNumber: 7, EpisodeNumber: 8}}

			meta := preparationstate.State{
				SourcePath:       "/media/Show.2024-01-15.mkv",
				DailyEpisodeDate: "2024-01-15",
				ReleaseNameOverrides: api.ReleaseNameOverrides{
					Season:  new(seasonLabel),
					Episode: new("5"),
				},
			}
			ids := &api.ExternalIdentity{
				TMDBID:   100,
				TVmazeID: 200,
				Category: "TV",
			}

			updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, tvmazeClient)
			if updated.SeasonInt != season || updated.EpisodeInt != 5 {
				t.Fatalf("expected manual season/episode to stay canonical over date mapping, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
			}
			if updated.SeasonStr != seasonLabel || updated.EpisodeStr != "E05" {
				t.Fatalf("expected formatted manual season/episode, got %q/%q", updated.SeasonStr, updated.EpisodeStr)
			}
		})
	}
}

func TestApplyTVEpisodeMetadataManualDateInstructionWinsOverParsedDate(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{dailySeason: 2, dailyEpisode: 7}

	meta := preparationstate.State{
		SourcePath:       "/media/Show.2024-01-15.mkv",
		DailyEpisodeDate: "2024-01-15",
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			ManualDate: new("2024-02-20"),
		},
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, &stubTVDB{}, &stubTVmaze{})
	if updated.DailyEpisodeDate != "2024-02-20" {
		t.Fatalf("expected manual daily date to become canonical, got %q", updated.DailyEpisodeDate)
	}
	if updated.SeasonInt != 2 || updated.EpisodeInt != 7 {
		t.Fatalf("expected date-mapped season/episode 2/7, got %d/%d", updated.SeasonInt, updated.EpisodeInt)
	}
}

func TestMapTVmazeMetadataIncludesRichFields(t *testing.T) {
	result := tvmaze.SearchResult{
		SelectedID: 88,
		Candidates: []tvmaze.Candidate{{
			ID:             88,
			Name:           "Example Show",
			Premiered:      "2019-01-01",
			Ended:          "2021-02-02",
			Summary:        "Example summary",
			Status:         "Ended",
			Type:           "Scripted",
			Language:       "English",
			Genres:         []string{"Drama", "Mystery"},
			Runtime:        60,
			AverageRuntime: 58,
			Rating:         8.3,
			Weight:         92,
			OfficialSite:   "https://example.test",
			Country:        "United States",
			Network: tvmaze.TVNetwork{
				Name:      "HBO",
				Country:   "United States",
				Logo:      "https://img.example/network.png",
				LogoSmall: "https://img.example/network-small.png",
			},
			WebChannel: tvmaze.TVNetwork{
				Name:      "Max",
				Country:   "United States",
				Logo:      "https://img.example/web.png",
				LogoSmall: "https://img.example/web-small.png",
			},
			Image: tvmaze.Image{
				Original: "https://img.example/poster.jpg",
				Medium:   "https://img.example/poster-medium.jpg",
			},
			Backdrop: tvmaze.Image{
				Original: "https://img.example/backdrop.jpg",
			},
			BackdropLookupAttempted: true,
			Externals:               tvmaze.Externals{IMDB: "tt1234567", TVDB: 9988},
		}},
	}

	mapped := mapTVmazeMetadata(result)
	if mapped == nil {
		t.Fatalf("expected mapped metadata")
	}
	if mapped.Name != "Example Show" || mapped.Type != "Scripted" || mapped.Status != "Ended" {
		t.Fatalf("unexpected identity fields: %#v", mapped)
	}
	if mapped.IMDBID != 1234567 || mapped.TVDBID != 9988 {
		t.Fatalf("expected imdb/tvdb fallback mapping, got imdb=%d tvdb=%d", mapped.IMDBID, mapped.TVDBID)
	}
	if mapped.Genres != "Drama, Mystery" {
		t.Fatalf("expected joined genres, got %q", mapped.Genres)
	}
	if mapped.Poster != "https://img.example/poster.jpg" || mapped.PosterMedium != "https://img.example/poster-medium.jpg" ||
		mapped.Backdrop != "https://img.example/backdrop.jpg" || mapped.BackdropMedium != "https://img.example/backdrop.jpg" ||
		!mapped.BackdropLookupAttempted || mapped.NetworkLogo == "" || mapped.WebLogo == "" {
		t.Fatalf("expected media/logo fields populated: %#v", mapped)
	}
	if mapped.Runtime != 60 || mapped.AverageRuntime != 58 || mapped.Rating != 8.3 || mapped.Weight != 92 {
		t.Fatalf("unexpected runtime/rating fields: %#v", mapped)
	}
}

func TestApplyTVEpisodeMetadataTVDBAliasYearApplied(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{specificAlias: "Le Bureau (2018)"}

	meta := preparationstate.State{
		SourcePath: "/media/Le.Bureau.S01E01.mkv",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TMDB: &api.TMDBMetadata{OriginalLanguage: "fr"},
		TVDB: &api.TVDBMetadata{TVDBID: 200},
	}

	_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if external.TVDB.DisplayName() != "Le Bureau" || external.TVDB.Name != "" {
		t.Fatalf("expected cleaned display alias with no original title, got %q and %q", external.TVDB.DisplayName(), external.TVDB.Name)
	}
	if external.TVDB.Year != 2018 {
		t.Fatalf("expected alias year 2018, got %d", external.TVDB.Year)
	}
}

func TestApplyTVEpisodeMetadataTVDBAliasYearUsesLastYear(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{specificAlias: "Hunter x Hunter (1999) (2011)"}

	meta := preparationstate.State{
		SourcePath: "/media/Hunter.x.Hunter.S01E01.mkv",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		TVDB: &api.TVDBMetadata{TVDBID: 200},
	}

	_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if external.TVDB.DisplayName() != "Hunter x Hunter" {
		t.Fatalf("expected cleaned alias title, got %q", external.TVDB.DisplayName())
	}
	if external.TVDB.Year != 2011 {
		t.Fatalf("expected last alias year 2011, got %d", external.TVDB.Year)
	}
	if !external.TVDB.YearFromAlias {
		t.Fatal("expected multi-year alias to mark YearFromAlias")
	}
}

func TestApplyTVEpisodeMetadataTVDBAliasYearPreservesSource(t *testing.T) {
	tests := []struct {
		name       string
		yearSource string
		confidence string
	}{
		{
			name:       "translation name",
			yearSource: "translation_name",
			confidence: "high",
		},
		{
			name:       "translation alias",
			yearSource: "translation_alias",
			confidence: "high",
		},
		{
			name:       "extended alias",
			yearSource: "extended_alias",
			confidence: "high",
		},
		{
			name:       "slug",
			yearSource: "slug",
			confidence: "low",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newTestService(t, &fakeRepo{})
			tmdbClient := &stubTMDB{}
			tvdbClient := &stubTVDB{
				episodes: tvdb.EpisodesData{
					SeriesYear:           2011,
					SeriesYearSource:     tt.yearSource,
					SeriesYearConfidence: tt.confidence,
				},
				specificAlias: "Hunter x Hunter (2011)",
			}

			meta := preparationstate.State{
				SourcePath: "/media/Hunter.x.Hunter.S01E01.mkv",
			}
			ids := &api.ExternalIdentity{
				TMDBID:   100,
				TVDBID:   200,
				Category: "TV",
			}
			external := &api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
				TVDB: &api.TVDBMetadata{TVDBID: 200},
			}

			_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

			if external.TVDB.Year != 2011 {
				t.Fatalf("expected alias year 2011, got %d", external.TVDB.Year)
			}
			if external.TVDB.YearSource != tt.yearSource {
				t.Fatalf("expected preserved year source %q, got %q", tt.yearSource, external.TVDB.YearSource)
			}
			if external.TVDB.YearConfidence != tt.confidence {
				t.Fatalf("expected preserved year confidence %q, got %q", tt.confidence, external.TVDB.YearConfidence)
			}
		})
	}
}

func TestApplyTVEpisodeMetadataTVDBTitleOnlyAliasAppliedWithoutYear(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{specificAlias: "Cats Eye"}

	meta := preparationstate.State{
		SourcePath: "/media/Cats.Eye.S01E01.mkv",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TMDB: &api.TMDBMetadata{OriginalLanguage: "ja"},
		TVDB: &api.TVDBMetadata{TVDBID: 200},
	}

	_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if external.TVDB.DisplayName() != "Cats Eye" {
		t.Fatalf("expected title-only alias, got %q", external.TVDB.DisplayName())
	}
	if external.TVDB.Year != 0 {
		t.Fatalf("expected no alias year, got %d", external.TVDB.Year)
	}
	if external.TVDB.YearFromAlias {
		t.Fatalf("expected title-only alias not to mark YearFromAlias")
	}
}

func TestApplyTVEpisodeMetadataTVDBAliasPreservesNativeTitle(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{specificAlias: "English Show (2021)"}

	meta := preparationstate.State{
		SourcePath: "/media/English.Show.S01E01.mkv",
	}
	ids := &api.ExternalIdentity{
		TMDBID:   100,
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TMDB: &api.TMDBMetadata{OriginalLanguage: "en"},
		TVDB: &api.TVDBMetadata{
			TVDBID:      200,
			Name:        "Native Name",
			NameEnglish: "Earlier English Name",
			Year:        2015,
		},
	}

	_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if external.TVDB.Name != "Native Name" {
		t.Fatalf("expected native title preserved, got %q", external.TVDB.Name)
	}
	if external.TVDB.NameEnglish != "English Show" {
		t.Fatalf("expected English title preserved, got %q", external.TVDB.NameEnglish)
	}
	if external.TVDB.Year != 2021 {
		t.Fatalf("expected alias-based year override, got %d", external.TVDB.Year)
	}
}

func TestApplyTVEpisodeMetadataTVDBEpisodeTranslationApplied(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{
		episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
			ID:           101,
			SeasonNumber: 1,
			Number:       2,
			Name:         "第2話 / Episode 2",
			Overview:     "日本語概要",
			Aired:        "2026-01-02",
			Image:        "https://img.example/tvdb-episode-2.jpg",
		}}},
		episodeTranslate: tvdb.EpisodeTranslation{
			Name:     "Episode 2",
			Overview: "English episode overview",
		},
	}

	meta := preparationstate.State{
		SourcePath: "/media/Example.Show.S01E02.mkv",
		SeasonInt:  1,
		EpisodeInt: 2,
	}
	ids := &api.ExternalIdentity{
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{TVDBID: 200, OriginalLanguage: "jpn"},
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if len(tvdbClient.episodeTransCalls) != 1 || tvdbClient.episodeTransCalls[0] != 101 {
		t.Fatalf("expected one episode translation call for episode id 101, got %v", tvdbClient.episodeTransCalls)
	}
	if external.TVDB.EpisodeNameEnglish != "Episode 2" {
		t.Fatalf("expected english episode name from translation, got %q", external.TVDB.EpisodeNameEnglish)
	}
	if external.TVDB.EpisodeOverviewEnglish != "English episode overview" {
		t.Fatalf("expected english episode overview from translation, got %q", external.TVDB.EpisodeOverviewEnglish)
	}
	if external.TVDB.EpisodeImage != "https://img.example/tvdb-episode-2.jpg" {
		t.Fatalf("expected episode image from TVDB, got %q", external.TVDB.EpisodeImage)
	}
	if len(external.TVDB.Episodes) != 1 {
		t.Fatalf("expected one stored TVDB episode, got %#v", external.TVDB.Episodes)
	}
	storedEpisode := external.TVDB.Episodes[0]
	if storedEpisode.EpisodeNameEnglish != "Episode 2" || storedEpisode.EpisodeOverviewEnglish != "English episode overview" || storedEpisode.EpisodeImage != "https://img.example/tvdb-episode-2.jpg" {
		t.Fatalf("expected stored TVDB episode to include translated text and image, got %#v", storedEpisode)
	}
	if !external.TVDB.HasEnglish {
		t.Fatalf("expected HasEnglish true when english episode fields are populated")
	}
	if updated.EpisodeTitle != "" {
		t.Fatalf("expected episode title blanked when title contains episode/tba, got %q", updated.EpisodeTitle)
	}
	if updated.EpisodeOverview != "English episode overview" {
		t.Fatalf("expected english episode overview, got %q", updated.EpisodeOverview)
	}
}

func TestApplyTVEpisodeMetadataTVDBMapsSeasonlessAbsoluteWithoutTMDB(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tvdbClient := &stubTVDB{
		episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
			ID:             112,
			SeasonNumber:   1,
			Number:         12,
			AbsoluteNumber: 12,
			Name:           "第12話",
		}}},
		episodeTranslate: tvdb.EpisodeTranslation{Name: "Take the Example Path"},
	}
	meta := preparationstate.State{
		SourcePath: "Example.Release.-.12.1080p-GRP.mkv",
		EpisodeInt: 12,
	}
	ids := &api.ExternalIdentity{TVDBID: 200, Category: "TV"}
	external := &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{TVDBID: 200, OriginalLanguage: "jpn"},
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, nil, tvdbClient, &stubTVmaze{})

	if updated.SeasonInt != 1 || updated.EpisodeInt != 12 || updated.SeasonStr != "S01" || updated.EpisodeStr != "E12" {
		t.Fatalf("expected TVDB absolute mapping to S01E12, got season=%d episode=%d strings=%q/%q", updated.SeasonInt, updated.EpisodeInt, updated.SeasonStr, updated.EpisodeStr)
	}
	if updated.EpisodeTitle != "Take the Example Path" {
		t.Fatalf("expected translated TVDB episode title, got %q", updated.EpisodeTitle)
	}
	if tvdbClient.lastEpisodeQuery.Season != 0 || tvdbClient.lastEpisodeQuery.Episode != 12 || tvdbClient.lastEpisodeQuery.Absolute != 0 {
		t.Fatalf("expected seasonless TVDB query independent of TMDB anime metadata, got %#v", tvdbClient.lastEpisodeQuery)
	}
}

func TestApplyTVEpisodeMetadataIMDbMapsSeasonlessAbsoluteThenUsesTVmaze(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tvmazeClient := &stubTVmaze{episodeData: &tvmaze.EpisodeData{
		EpisodeName:   "TVmaze Episode Three",
		Overview:      "TVmaze overview.",
		SeasonNumber:  2,
		EpisodeNumber: 1,
		AirDate:       "2026-04-24",
	}}
	meta := preparationstate.State{
		SourcePath: "Example.Series.-.03.1080p-GRP.mkv",
		EpisodeInt: 3,
	}
	ids := &api.ExternalIdentity{
		IMDBID:   1234567,
		TVmazeID: 55,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{IMDB: &api.IMDBMetadata{
		IMDBID: 1234567,
		Title:  "Example Series",
		Type:   "tvSeries",
		Episodes: []api.IMDBEpisode{
			{
				ID:          "tt1000001",
				Title:       "Episode One",
				Season:      1,
				EpisodeText: "1",
			},
			{
				ID:          "tt1000002",
				Title:       "Episode Two",
				Season:      1,
				EpisodeText: "2",
			},
			{
				ID:          "tt1000003",
				Title:       "IMDb Episode Three",
				Season:      2,
				EpisodeText: "1",
				ReleaseYear: 2026,
			},
		},
	}}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, nil, &stubTVDB{}, tvmazeClient)

	if updated.SeasonInt != 2 || updated.EpisodeInt != 1 || updated.SeasonStr != "S02" || updated.EpisodeStr != "E01" {
		t.Fatalf("expected IMDb absolute mapping to S02E01, got season=%d episode=%d strings=%q/%q", updated.SeasonInt, updated.EpisodeInt, updated.SeasonStr, updated.EpisodeStr)
	}
	if tvmazeClient.lastSeason != 2 || tvmazeClient.lastEpisode != 1 {
		t.Fatalf("expected mapped S02E01 TVmaze lookup, got S%02dE%02d", tvmazeClient.lastSeason, tvmazeClient.lastEpisode)
	}
	if updated.EpisodeTitle != "TVmaze Episode Three" || updated.EpisodeOverview != "TVmaze overview." || updated.EpisodeYear != 2026 {
		t.Fatalf("expected TVmaze details with IMDb year fallback, got title=%q overview=%q year=%d", updated.EpisodeTitle, updated.EpisodeOverview, updated.EpisodeYear)
	}
}

func TestApplyTVEpisodeMetadataIMDbTitleFallbackWithoutTVmaze(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	meta := preparationstate.State{
		SourcePath: "Example.Series.S01E02.1080p-GRP.mkv",
		SeasonInt:  1,
		EpisodeInt: 2,
	}
	ids := &api.ExternalIdentity{IMDBID: 1234567, Category: "TV"}
	external := &api.SourceScopedMetadata{IMDB: &api.IMDBMetadata{
		IMDBID: 1234567,
		Title:  "Example Series",
		Episodes: []api.IMDBEpisode{{
			ID:          "tt1000002",
			Title:       "The Example Path",
			Season:      1,
			EpisodeText: "2",
			ReleaseYear: 2026,
		}},
	}}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, nil, &stubTVDB{}, &stubTVmaze{})

	if updated.EpisodeTitle != "The Example Path" || updated.EpisodeYear != 2026 {
		t.Fatalf("expected IMDb episode fallback, got title=%q year=%d", updated.EpisodeTitle, updated.EpisodeYear)
	}
}

func TestApplyTVEpisodeMetadataAnimeTVPackKeepsEpisodeEmpty(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	meta := preparationstate.State{
		SourcePath: "[GRP] Example Release - Season 1 (BD 1080p x265 10-bit)",
		VideoPath:  "[GRP] Example Release - S01E01 (BD 1080p x265 10-bit).mkv",
		FileList: []string{
			"[GRP] Example Release - S01E01 (BD 1080p x265 10-bit).mkv",
			"[GRP] Example Release - S01E02 (BD 1080p x265 10-bit).mkv",
		},
		SeasonInt: 1,
		SeasonStr: "S01",
		TVPack:    true,
		Anime:     true,
	}
	ids := &api.ExternalIdentity{TVDBID: 200, Category: "TV"}

	updated := svc.applyTVEpisodeMetadata(ctx, meta, ids, nil, nil, &stubTVDB{}, &stubTVmaze{})

	if updated.SeasonInt != 1 || updated.SeasonStr != "S01" || updated.EpisodeInt != 0 || updated.EpisodeStr != "" {
		t.Fatalf("expected anime TV pack to remain S01, got season=%d/%q episode=%d/%q", updated.SeasonInt, updated.SeasonStr, updated.EpisodeInt, updated.EpisodeStr)
	}
}

func TestApplyTVEpisodeMetadataStoresTVDBSeasonEpisodesForPack(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{
		episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{
			{
				ID:           201,
				SeasonNumber: 2,
				Number:       1,
				Name:         "Example Episode One",
				Overview:     "Example overview one.",
				Aired:        "2026-04-23",
				Image:        "https://img.example/tvdb-episode-1.jpg",
			},
			{
				ID:           202,
				SeasonNumber: 2,
				Number:       2,
				Name:         "Example Episode Two",
				Overview:     "Example overview two.",
				Aired:        "2026-04-30",
				Image:        "https://img.example/tvdb-episode-2.jpg",
			},
		}},
	}

	meta := preparationstate.State{
		SourcePath: "/media/Example.Show.S02.mkv",
		SeasonInt:  2,
		TVPack:     true,
	}
	ids := &api.ExternalIdentity{
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{TVDBID: 200, OriginalLanguage: "eng"},
	}

	_ = svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if len(external.TVDB.Episodes) != 2 {
		t.Fatalf("expected stored TVDB season episodes, got %#v", external.TVDB.Episodes)
	}
	if external.TVDB.Episodes[0].EpisodeImage != "https://img.example/tvdb-episode-1.jpg" || external.TVDB.Episodes[1].EpisodeAired != "2026-04-30" {
		t.Fatalf("unexpected stored TVDB season episodes: %#v", external.TVDB.Episodes)
	}
}

func TestApplyTVEpisodeMetadataTVDBEpisodeTitleSkipsOriginalWhenEnglishMissing(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{
		episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
			ID:           102,
			SeasonNumber: 1,
			Number:       3,
			Name:         "Native Title 3",
			Overview:     "Native overview",
		}}},
		episodeTransErr: errors.New("no english translation"),
	}

	meta := preparationstate.State{
		SourcePath: "/media/Example.Show.S01E03.mkv",
		SeasonInt:  1,
		EpisodeInt: 3,
	}
	ids := &api.ExternalIdentity{
		TVDBID:   200,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{TVDBID: 200, OriginalLanguage: "jpn"},
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, tvdbClient, &stubTVmaze{})

	if updated.EpisodeTitle != "" {
		t.Fatalf("expected non-english original episode title to be skipped, got %q", updated.EpisodeTitle)
	}
	if updated.EpisodeOverview != "" {
		t.Fatalf("expected non-english original episode overview to be skipped, got %q", updated.EpisodeOverview)
	}
}

func TestApplyTVEpisodeMetadataDiscardsSeriesTitleAsEpisodeTitle(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvmazeClient := &stubTVmaze{
		episodeData: &tvmaze.EpisodeData{
			EpisodeName:   "The Long Road",
			SeasonNumber:  4,
			EpisodeNumber: 11,
		},
	}

	meta := preparationstate.State{
		SourcePath:   "/media/Re.ZERO.S04E11.mkv",
		SeasonInt:    4,
		EpisodeInt:   11,
		EpisodeTitle: "Re:ZERO -Starting Life in Another World-",
		Identity:     api.ExternalIdentity{Category: "TV"},
		ProviderMetadata: api.SourceScopedMetadata{
			TVDB: &api.TVDBMetadata{NameEnglish: "Re: ZERO, Starting Life in Another World"},
		},
	}
	ids := &api.ExternalIdentity{
		TVDBID:   200,
		TVmazeID: 300,
		Category: "TV",
	}
	external := &api.SourceScopedMetadata{
		TVDB: &api.TVDBMetadata{TVDBID: 200, NameEnglish: "Re: ZERO, Starting Life in Another World"},
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, external, tmdbClient, &stubTVDB{}, tvmazeClient)

	if updated.EpisodeTitle != "The Long Road" {
		t.Fatalf("expected provider episode title to replace duplicate series title, got %q", updated.EpisodeTitle)
	}
}

func TestApplyTVEpisodeMetadataEpisodeTitleBlankedWhenTBA(t *testing.T) {
	svc := newTestService(t, &fakeRepo{})
	tmdbClient := &stubTMDB{}
	tvdbClient := &stubTVDB{
		episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
			ID:           103,
			SeasonNumber: 1,
			Number:       4,
			Name:         "TBA",
			Overview:     "Overview",
		}}},
	}

	meta := preparationstate.State{
		SourcePath: "/media/Example.Show.S01E04.mkv",
		SeasonInt:  1,
		EpisodeInt: 4,
	}
	ids := &api.ExternalIdentity{
		TVDBID:   200,
		Category: "TV",
	}

	updated := svc.applyTVEpisodeMetadata(context.Background(), meta, ids, nil, tmdbClient, tvdbClient, &stubTVmaze{})

	if updated.EpisodeTitle != "" {
		t.Fatalf("expected episode title blank when tba, got %q", updated.EpisodeTitle)
	}
}

func TestSanitizeEpisodeTitleSkipsGenericAndPlaceholderTitles(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "numeric episode",
			input: "Episode 1",
			want:  "",
		},
		{
			name:  "hash episode",
			input: "Episode #12",
			want:  "",
		},
		{
			name:  "word episode",
			input: "Episode One",
			want:  "",
		},
		{
			name:  "tba",
			input: "TBA",
			want:  "",
		},
		{
			name:  "tbd",
			input: "TBD",
			want:  "",
		},
		{
			name:  "tbc",
			input: "TBC",
			want:  "",
		},
		{
			name:  "tdc",
			input: "TDC",
			want:  "",
		},
		{
			name:  "real title containing episode",
			input: "The Episode Problem",
			want:  "The Episode Problem",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeEpisodeTitle(tt.input); got != tt.want {
				t.Fatalf("sanitizeEpisodeTitle(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveExternalIDsTVDBNoEnglishRefetch(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{
		seriesMetadata: tvdb.SeriesMetadata{
			TVDBID:           200,
			Name:             "アークナイツ",
			NameEnglish:      "Arknights: Prelude to Dawn",
			OriginalLanguage: "jpn",
			HasEnglish:       true,
		},
		episodes: tvdb.EpisodesData{
			Episodes: []tvdb.Episode{{
				ID:           1,
				SeasonNumber: 1,
				Number:       1,
				Name:         "黎明",
				Overview:     "日本語概要",
			}},
		},
	}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Arknights.S01E01.mkv",
		MediaInfoCategory: "TV",
		SeasonInt:         1,
		EpisodeInt:        1,
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVDBID: new(200),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if containsString(tvdbClient.seriesLangCalls, "eng") {
		t.Fatalf("expected no eng series refetch, calls=%v", tvdbClient.seriesLangCalls)
	}
	if containsString(tvdbClient.episodeLangCalls, "eng") {
		t.Fatalf("expected no eng episode refetch, calls=%v", tvdbClient.episodeLangCalls)
	}
	if len(tvdbClient.nameDisambiguationInputs) != 0 {
		t.Fatalf("expected direct metadata fetch to own disambiguation, calls=%v", tvdbClient.nameDisambiguationInputs)
	}
	if result.ProviderMetadata.TVDB == nil {
		t.Fatalf("expected tvdb metadata")
	}
	if !result.ProviderMetadata.TVDB.HasEnglish {
		t.Fatalf("expected HasEnglish true when english fields are populated")
	}
}

func TestResolveExternalIDsTVDBSlugYearNotUsedForNamingYear(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{
		seriesMetadata: tvdb.SeriesMetadata{
			TVDBID:           200,
			Name:             "Cats Eye",
			NameEnglish:      "Cats Eye",
			Slug:             "cats-eye-2025",
			FirstAired:       "2010-10-01",
			OriginalLanguage: "jpn",
			HasEnglish:       true,
		},
	}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Cats.Eye.S01E01.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVDBID: new(200),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.ProviderMetadata.TVDB == nil {
		t.Fatalf("expected tvdb metadata")
	}
	if result.ProviderMetadata.TVDB.Year != 2010 {
		t.Fatalf("expected first-aired tvdb year 2010, got %d", result.ProviderMetadata.TVDB.Year)
	}
	if result.ProviderMetadata.TVDB.YearFromAlias {
		t.Fatalf("expected slug-derived year not to mark YearFromAlias")
	}
}

func TestMapTVDBMetadataAPIYearDoesNotBecomeNamingYear(t *testing.T) {
	mapped := mapTVDBMetadata(402296, "", tvdb.SeriesMetadata{
		TVDBID:           402296,
		Name:             "Example Spy Show",
		NameEnglish:      "Example Spy Show",
		SeriesYear:       2026,
		FirstAired:       "2026-12-08",
		OriginalLanguage: "eng",
		HasEnglish:       true,
	})

	if mapped == nil {
		t.Fatalf("expected mapped metadata")
	}
	if mapped.Year != 2026 {
		t.Fatalf("expected first-aired tvdb year 2026, got %d", mapped.Year)
	}
	if mapped.YearFromAlias {
		t.Fatalf("expected api year not to mark YearFromAlias")
	}
	if mapped.YearSource != "first_aired" {
		t.Fatalf("expected first_aired year source, got %q", mapped.YearSource)
	}
}

func TestMapTVDBMetadataCarriesNameDisambiguation(t *testing.T) {
	mapped := mapTVDBMetadata(987650001, "", tvdb.SeriesMetadata{
		TVDBID:      987650001,
		Name:        "Example Series",
		NameEnglish: "Example Series",
		Year:        2026,
		NameDisambiguation: tvdb.NameDisambiguation{
			CanonicalName:         "Example Series",
			SeriesYear:            2026,
			Locale:                "US",
			SameNameSeries:        2,
			SameNameAndYearSeries: 1,
			IncludeYear:           true,
			IncludeLocale:         true,
			Status:                api.MetadataEvidenceStatusPartial,
			Source:                "tvdb_v4_search_unpaged",
		},
	})

	if mapped == nil {
		t.Fatal("expected mapped metadata")
	}
	if mapped.Year != 2026 || mapped.YearFromAlias {
		t.Fatalf("year compatibility = year=%d alias=%t", mapped.Year, mapped.YearFromAlias)
	}
	if mapped.NameDisambiguation.Status != api.MetadataEvidenceStatusPartial ||
		mapped.NameDisambiguation.SameNameSeries != 2 ||
		mapped.NameDisambiguation.SameNameAndYearSeries != 1 ||
		!mapped.NameDisambiguation.IncludeYear ||
		!mapped.NameDisambiguation.IncludeLocale ||
		mapped.NameDisambiguation.Locale != "US" {
		t.Fatalf("unexpected mapped disambiguation: %+v", mapped.NameDisambiguation)
	}
}

func TestMergeTVDBMetadataDoesNotInventLegacyDisambiguation(t *testing.T) {
	target := &api.TVDBMetadata{
		TVDBID: 987650001,
		Name:   "Stored Example Series",
		Year:   2026,
	}
	incoming := &api.TVDBMetadata{
		TVDBID:      987650001,
		NameEnglish: "Example Series",
		Year:        2026,
	}

	mergeTVDBMetadata(target, incoming)

	if target.NameDisambiguation.Status != "" ||
		target.NameDisambiguation.IncludeYear ||
		target.NameDisambiguation.IncludeLocale {
		t.Fatalf("legacy merge invented disambiguation: %+v", target.NameDisambiguation)
	}
	if !usableTVDBMetadata(target, 987650001) {
		t.Fatal("direct TVDB metadata should remain reusable without collision evidence")
	}
	if reusableTVDBNameDisambiguation(target) {
		t.Fatal("legacy metadata without explicit evidence should refresh only collision evidence")
	}
}

func TestMergeTVDBMetadataReplacesDisambiguationAtomically(t *testing.T) {
	target := &api.TVDBMetadata{
		TVDBID: 987650001,
		Name:   "Example Series",
		NameDisambiguation: api.TVDBNameDisambiguation{
			CanonicalName: "Old Example",
			IncludeYear:   true,
			Status:        api.MetadataEvidenceStatusUnavailable,
			Source:        "old",
		},
	}
	incoming := &api.TVDBMetadata{
		TVDBID: 987650001,
		NameDisambiguation: api.TVDBNameDisambiguation{
			CanonicalName:         "Example Series",
			SeriesYear:            2026,
			Locale:                "JP",
			SameNameSeries:        1,
			SameNameAndYearSeries: 1,
			IncludeYear:           true,
			IncludeLocale:         true,
			Status:                api.MetadataEvidenceStatusPartial,
			Source:                "tvdb_v4_search_unpaged",
		},
	}

	mergeTVDBMetadata(target, incoming)

	if target.NameDisambiguation != incoming.NameDisambiguation {
		t.Fatalf("disambiguation = %+v, want %+v", target.NameDisambiguation, incoming.NameDisambiguation)
	}
	if !usableTVDBMetadata(target, 987650001) {
		t.Fatal("direct metadata should be reusable")
	}
	if !reusableTVDBNameDisambiguation(target) {
		t.Fatal("explicit collision evidence should be reusable")
	}
}

func TestTVDBMetadataAndDisambiguationReuseAreIndependent(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		status             api.MetadataEvidenceStatus
		yearSource         string
		includeYear        bool
		wantDisambiguation bool
	}{
		{status: api.MetadataEvidenceStatusComplete, wantDisambiguation: true},
		{status: api.MetadataEvidenceStatusPartial, wantDisambiguation: true},
		{status: api.MetadataEvidenceStatusUnavailable},
		{status: api.MetadataEvidenceStatusContradictory},
		{status: api.MetadataEvidenceStatusPartial, yearSource: "translation_name"},
		{status: api.MetadataEvidenceStatusPartial, yearSource: "translation_alias"},
		{status: api.MetadataEvidenceStatusPartial, yearSource: "extended_alias"},
		{
			status:             api.MetadataEvidenceStatusPartial,
			yearSource:         "translation_alias",
			includeYear:        true,
			wantDisambiguation: true,
		},
		{
			status:             api.MetadataEvidenceStatusPartial,
			yearSource:         "slug",
			wantDisambiguation: true,
		},
		{},
	} {
		metadata := &api.TVDBMetadata{
			TVDBID:        987650001,
			NameEnglish:   "Example Series",
			Year:          2026,
			YearFromAlias: test.yearSource != "",
			YearSource:    test.yearSource,
			NameDisambiguation: api.TVDBNameDisambiguation{
				Status:      test.status,
				IncludeYear: test.includeYear,
			},
		}
		if !usableTVDBMetadata(metadata, metadata.TVDBID) {
			t.Fatalf("direct metadata unexpectedly unusable for evidence status %q", test.status)
		}
		if got := reusableTVDBNameDisambiguation(metadata); got != test.wantDisambiguation {
			t.Fatalf("reusable disambiguation status=%q source=%q included=%t = %t, want %t", test.status, test.yearSource, test.includeYear, got, test.wantDisambiguation)
		}
	}
}

func TestMergeTVDBMetadataClearsStaleAliasYear(t *testing.T) {
	target := &api.TVDBMetadata{
		TVDBID:         402296,
		Name:           "Example Spy Show",
		Year:           2025,
		YearFromAlias:  true,
		YearSource:     "translation_alias",
		YearConfidence: "high",
	}
	incoming := &api.TVDBMetadata{
		TVDBID:     402296,
		Name:       "Example Spy Show",
		FirstAired: "2026-12-08",
		Year:       2026,
		YearSource: "first_aired",
	}

	mergeTVDBMetadata(target, incoming)

	if target.Year != 2026 {
		t.Fatalf("expected stale alias year replaced with incoming first-aired year, got %d", target.Year)
	}
	if target.YearFromAlias {
		t.Fatalf("expected incoming non-alias metadata to clear YearFromAlias")
	}
	if target.YearSource != "first_aired" {
		t.Fatalf("expected incoming non-alias year source, got %q", target.YearSource)
	}
	if target.YearConfidence != "" {
		t.Fatalf("expected alias confidence cleared, got %q", target.YearConfidence)
	}
}

func TestMergeTVDBMetadataPreservesAliasYearWhenIncomingHasNoYearSource(t *testing.T) {
	target := &api.TVDBMetadata{
		TVDBID:         200,
		Name:           "Cats Eye",
		Year:           2025,
		YearFromAlias:  true,
		YearSource:     "translation_alias",
		YearConfidence: "high",
	}
	incoming := &api.TVDBMetadata{
		TVDBID:      200,
		NameEnglish: "Cat's Eye",
	}

	mergeTVDBMetadata(target, incoming)

	if target.Year != 2025 {
		t.Fatalf("expected alias year preserved, got %d", target.Year)
	}
	if !target.YearFromAlias {
		t.Fatal("expected YearFromAlias preserved")
	}
	if target.YearSource != "translation_alias" {
		t.Fatalf("expected alias year source preserved, got %q", target.YearSource)
	}
	if target.YearConfidence != "high" {
		t.Fatalf("expected alias confidence preserved, got %q", target.YearConfidence)
	}
	if target.NameEnglish != "Cat's Eye" {
		t.Fatalf("expected unrelated missing fields to merge, got %q", target.NameEnglish)
	}
}

func TestMergeTVDBMetadataRefreshesAliasYear(t *testing.T) {
	target := &api.TVDBMetadata{
		TVDBID:         200,
		Name:           "Cats Eye",
		Year:           2024,
		YearFromAlias:  true,
		YearSource:     "extended_alias",
		YearConfidence: "medium",
	}
	incoming := &api.TVDBMetadata{
		TVDBID:         200,
		Name:           "Cats Eye",
		Year:           2025,
		YearFromAlias:  true,
		YearSource:     "translation_alias",
		YearConfidence: "high",
	}

	mergeTVDBMetadata(target, incoming)

	if target.Year != 2025 {
		t.Fatalf("expected alias-derived year refreshed from incoming metadata, got %d", target.Year)
	}
	if !target.YearFromAlias {
		t.Fatalf("expected alias-derived year provenance to remain set")
	}
	if target.YearSource != "translation_alias" {
		t.Fatalf("expected incoming alias year source, got %q", target.YearSource)
	}
	if target.YearConfidence != "high" {
		t.Fatalf("expected incoming alias confidence, got %q", target.YearConfidence)
	}
}

func TestResolveExternalIDsTVDBExplicitSeriesYearUsedForNamingYear(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{
		seriesMetadata: tvdb.SeriesMetadata{
			TVDBID:               200,
			Name:                 "Cats Eye",
			NameEnglish:          "Cats Eye",
			SeriesYear:           2025,
			SeriesYearSource:     "translation_alias",
			SeriesYearConfidence: "high",
			Slug:                 "cats-eye-2025",
			FirstAired:           "2010-10-01",
			OriginalLanguage:     "jpn",
			HasEnglish:           true,
		},
	}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Cats.Eye.S01E01.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TVDBID: new(200),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.ProviderMetadata.TVDB == nil {
		t.Fatalf("expected tvdb metadata")
	}
	if result.ProviderMetadata.TVDB.Year != 2025 {
		t.Fatalf("expected explicit tvdb series year 2025, got %d", result.ProviderMetadata.TVDB.Year)
	}
	if !result.ProviderMetadata.TVDB.YearFromAlias {
		t.Fatalf("expected explicit series year to mark YearFromAlias")
	}
	if result.ProviderMetadata.TVDB.YearSource != "translation_alias" {
		t.Fatalf("expected translation alias year source, got %q", result.ProviderMetadata.TVDB.YearSource)
	}
}

func TestResolveExternalIDsAppliesMALOverride(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		metadata: tmdb.MetadataResult{
			TMDBType: "tv",
			MALID:    111,
			Anime:    true,
		},
		anilistMetadata: tmdb.AniListMetadataResult{MALID: 999, AniListID: 998},
	}
	imdbClient := &stubIMDB{}
	tvdbClient := &stubTVDB{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Example.Anime.S01E01.mkv",
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(101),
			MALID:  new(999),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.MALID != 999 {
		t.Fatalf("expected mal override 999, got %d", result.MALID)
	}
	if result.Identity.MALID != 999 || result.Identity.Provenance.MAL != api.IdentityProvenanceExplicit || result.Identity.Overrides.MAL != api.OverrideStateValue {
		t.Fatalf("expected canonical mal override, got %#v", result.Identity)
	}
	if result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.MALID != 999 {
		t.Fatalf("expected metadata for the manual MAL selection, got %#v", result.ProviderMetadata.AniList)
	}
	for _, input := range tmdbClient.metaInputs {
		if !input.SkipAnimeLookup {
			t.Fatal("manual MAL selection triggered automatic anime discovery")
		}
	}
}

func TestResolveExternalIDsCorrectsRetainedAnimeAKA(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "Example.Anime.2024.1080p-GRP.mkv")
	client := &stubTMDB{
		metadata: tmdb.MetadataResult{
			Title:         "The Grey Horizon",
			OriginalTitle: "青い海",
			TMDBType:      "movie",
			Anime:         true,
			Year:          2024,
			MALID:         100,
			RetrievedAKA:  "AKA Old Romaji",
		},
		anilistMetadata: tmdb.AniListMetadataResult{
			MALID:       100,
			AniListID:   101,
			TitleRomaji: "Old Romaji",
		},
	}
	svc := newTestService(t, &fakeRepo{}, WithTMDBClient(client), WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
	initial, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:          source,
		MediaInfoCategory:   "MOVIE",
		ExternalIDOverrides: api.ExternalIDOverrides{TMDBID: new(101)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, alternate, _ := resolveReleaseNameTitle("MOVIE", initial); initial.Identity.MALID != 100 || alternate != "AKA Old Romaji" {
		t.Fatalf("initial MAL %d and AKA %q", initial.Identity.MALID, alternate)
	}
	initial.StoredDataFresh = true
	// SQLite reloads the previous identity generation before binding the new metadata.
	initial.Identity.Generation = 3
	initial.ProviderMetadata.Generation = 3
	client.anilistMetadata = tmdb.AniListMetadataResult{
		MALID:       999,
		AniListID:   998,
		TitleRomaji: "Aoi Umi (2024)",
	}
	for _, test := range []struct {
		malID int
		want  string
	}{
		{malID: 999, want: "AKA Aoi Umi"},
		{want: "AKA 青い海"},
	} {
		initial.ExternalIDOverrides = api.ExternalIDOverrides{KeepTMDB: new(true), MALID: &test.malID}
		corrected, err := svc.resolveExternalIdentity(t.Context(), initial)
		if err != nil {
			t.Fatal(err)
		}
		_, alternate, _ := resolveReleaseNameTitle("MOVIE", corrected)
		tmdb := corrected.ProviderMetadata.TMDB
		if corrected.Identity.MALID != test.malID || alternate != test.want || tmdb.MALID != 100 || tmdb.RetrievedAKA != "" {
			t.Errorf("MAL %d -> resolved %d and AKA %q, retained TMDB MAL=%d and AKA=%q",
				test.malID, corrected.Identity.MALID, alternate, tmdb.MALID, tmdb.RetrievedAKA)
		}
	}
	if client.metaCalls != 1 || initial.ProviderMetadata.TMDB.RetrievedAKA != "AKA Old Romaji" {
		t.Fatalf("retained TMDB evidence refetched or changed: fetches=%d, retained AKA=%q", client.metaCalls, initial.ProviderMetadata.TMDB.RetrievedAKA)
	}
	initial.Identity.Resolution.ContractVersion = "external-identity-v17-tentative-imdb"
	initial.ExternalIDOverrides = api.ExternalIDOverrides{KeepTMDB: new(true)}
	legacy, err := svc.collectExternalIdentityEvidence(t.Context(), initial)
	if err != nil {
		t.Fatal(err)
	}
	if _, alternate, _ := resolveReleaseNameTitle("MOVIE", legacy); legacy.Identity.MALID != 0 || alternate != "AKA 青い海" || client.metaCalls != 1 {
		t.Fatalf("legacy TMDB generated MAL %d and AKA %q with %d fetches", legacy.Identity.MALID, alternate, client.metaCalls)
	}
}

func TestResolveExternalIDsKeepsLegacyDisplayTitlesWithoutClaimingOriginals(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "Daybreak.S01E02.mkv")
	ids := api.ExternalIdentity{
		SourcePath: source,
		Category:   api.CanonicalCategoryTV,
		TMDBID:     1,
		IMDBID:     2,
		TVDBID:     3,
		Provenance: api.IdentityProvenanceSet{
			TMDB: api.IdentityProvenanceExplicit,
			IMDB: api.IdentityProvenanceExplicit,
			TVDB: api.IdentityProvenanceExplicit,
		},
		Resolution: api.IdentityResolutionKey{ContractVersion: "legacy"},
	}
	previous := api.SourceScopedMetadata{
		SourcePath: source,
		TMDB: &api.TMDBMetadata{
			TMDBID:        1,
			Category:      "TV",
			Title:         "Morning Light",
			OriginalTitle: "Morning Light",
		},
		IMDB: &api.IMDBMetadata{
			IMDBID: 2,
			Title:  "Daybreak",
			AKA:    "Unverified alternate",
			Type:   "tvSeries",
		},
		TVDB: &api.TVDBMetadata{
			TVDBID:           3,
			Name:             "Dawn Over the Sea",
			OriginalLanguage: "jpn",
			RemoteLinks:      api.TVDBRemoteLinks{Status: api.MetadataEvidenceStatusComplete},
		},
	}
	tmdbClient, imdbClient, tvdbClient := &stubTMDB{}, &stubIMDB{}, &stubTVDB{}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient), WithTVDBClient(tvdbClient), WithTVmazeClient(&stubTVmaze{}))
	result, err := svc.collectExternalIdentityEvidence(t.Context(), preparationstate.State{
		SourcePath:        source,
		Identity:          ids,
		ProviderMetadata:  previous,
		StoredDataFresh:   true,
		MediaInfoCategory: "TV",
		ExternalIDOverrides: api.ExternalIDOverrides{
			KeepTMDB: new(true),
			KeepIMDB: new(true),
			KeepTVDB: new(true),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := result.ProviderMetadata
	if got.TMDB == nil || got.IMDB == nil || got.TVDB == nil {
		t.Fatalf("kept provider metadata missing: TMDB=%t IMDb=%t TVDB=%t", got.TMDB != nil, got.IMDB != nil, got.TVDB != nil)
	}
	if got.TMDB.Title != "Morning Light" || got.TMDB.OriginalTitle != "" || got.IMDB.Title != "Daybreak" || got.IMDB.AKA != "" ||
		got.TVDB.DisplayName() != "Dawn Over the Sea" || got.TVDB.Name != "" {
		t.Fatalf("legacy display/original titles = TMDB %q/%q, IMDb %q/%q, TVDB %q/%q", got.TMDB.Title, got.TMDB.OriginalTitle,
			got.IMDB.Title, got.IMDB.AKA, got.TVDB.DisplayName(), got.TVDB.Name)
	}
	if tmdbClient.metaCalls != 0 || imdbClient.infoCalls != 0 || tvdbClient.seriesMetadataCalls != 0 || previous.TVDB.Name == "" {
		t.Fatal("retained titles were refetched or the input evidence was changed")
	}

	previous.TMDB.LogoLookupAttempted = true
	previous.TVDB.PosterThumbnailLookupAttempted = true
	previous.TVDB.NameDisambiguation.Status = api.MetadataEvidenceStatusComplete
	for _, version := range []string{"legacy", "", externalidentity.ContractVersion} {
		testName := version
		if testName == "" {
			testName = "unversioned pins"
		}
		t.Run(testName, func(t *testing.T) {
			ids := ids
			ids.Resolution.ContractVersion = version
			tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
				Title:         "Morning Light",
				OriginalTitle: "Sunrise",
				TMDBType:      "Scripted",
			}}
			imdbClient := &stubIMDB{info: imdb.Info{
				IMDbID: "tt0000002",
				Title:  "Daybreak",
				AKA:    "The Dawn",
				Type:   "tvSeries",
			}}
			tvdbClient := &stubTVDB{seriesMetadata: tvdb.SeriesMetadata{TVDBID: 3, Name: "Verified Dawn"}}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
				WithTVDBClient(tvdbClient), WithTVmazeClient(&stubTVmaze{}))
			result, err := svc.collectExternalIdentityEvidence(t.Context(), preparationstate.State{
				SourcePath:        source,
				MediaInfoCategory: "TV",
				Identity:          ids,
				ProviderMetadata:  previous,
				StoredDataFresh:   true,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := result.ProviderMetadata
			if version == externalidentity.ContractVersion {
				if tmdbClient.metaCalls != 1 || got.TMDB == nil || got.TMDB.OriginalTitle != "Sunrise" {
					t.Fatalf("pinned TMDB anchor was not reverified: calls=%d metadata=%+v", tmdbClient.metaCalls, got.TMDB)
				}
				if imdbClient.infoCalls != 0 || tvdbClient.seriesMetadataCalls != 0 ||
					got.IMDB == nil || got.IMDB.AKA != previous.IMDB.AKA || got.TVDB == nil || got.TVDB.Name != previous.TVDB.Name {
					t.Fatalf("current pinned IMDb or TVDB evidence was fetched or changed: %+v", got)
				}
			} else if tmdbClient.metaCalls != 1 || imdbClient.infoCalls != 1 || tvdbClient.seriesMetadataCalls != 1 ||
				got.IMDB == nil || got.IMDB.AKA != "The Dawn" || got.TVDB == nil || got.TVDB.Name != "Verified Dawn" ||
				got.TMDB == nil || got.TMDB.OriginalTitle != "Sunrise" {
				t.Fatalf("legacy pinned evidence did not refresh: TMDB=%d IMDb=%d TVDB=%d, %+v",
					tmdbClient.metaCalls, imdbClient.infoCalls, tvdbClient.seriesMetadataCalls, got)
			}
		})
	}
}

func TestResolveExternalIDsProviderCorrectionsRediscoverMAL(t *testing.T) {
	for _, test := range []struct {
		name      string
		overrides api.ExternalIDOverrides
		keptTMDB  bool
	}{
		{name: "TMDB", overrides: api.ExternalIDOverrides{TMDBID: new(101)}},
		{name: "IMDb", overrides: api.ExternalIDOverrides{IMDBID: new(202)}},
		{name: "TMDB and IMDb", overrides: api.ExternalIDOverrides{TMDBID: new(101), IMDBID: new(202)}},
		{
			name:      "kept TMDB",
			overrides: api.ExternalIDOverrides{IMDBID: new(202), KeepTMDB: new(true)},
			keptTMDB:  true,
		},
		{
			name: "kept TMDB with MAL clear",
			overrides: api.ExternalIDOverrides{
				IMDBID:   new(202),
				MALID:    new(0),
				KeepTMDB: new(true),
			},
			keptTMDB: true,
		},
		{
			name: "kept TMDB with manual MAL",
			overrides: api.ExternalIDOverrides{
				IMDBID:   new(202),
				MALID:    new(999),
				KeepTMDB: new(true),
			},
			keptTMDB: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tmdbClient := &stubTMDB{
				findResult: tmdb.FindResult{TMDBID: 101, Category: "TV"},
				metadata: tmdb.MetadataResult{
					TMDBType: "tv",
					MALID:    444,
					Anime:    true,
				},
				anilistMetadata: tmdb.AniListMetadataResult{
					MALID:       444,
					AniListID:   445,
					TitleRomaji: "Example Anime",
				},
			}
			wantMAL, wantProvenance := 444, api.IdentityProvenanceProvider
			if test.overrides.MALID != nil {
				wantMAL, wantProvenance = *test.overrides.MALID, api.IdentityProvenanceExplicit
				tmdbClient.anilistMetadata.MALID = wantMAL
			}
			svc := newTestService(t, &fakeRepo{},
				WithTMDBClient(tmdbClient),
				WithIMDBClient(&stubIMDB{info: imdb.Info{IMDbID: "tt0000202"}}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			state := preparationstate.State{
				SourcePath:          "/media/Example.Anime.S01E01.mkv",
				MediaInfoCategory:   "TV",
				TrackerData:         []api.TrackerMetadata{{MALID: 111}},
				SceneMALID:          222,
				MALID:               333,
				ExternalIDOverrides: test.overrides,
			}
			if test.keptTMDB {
				state.StoredDataFresh = true
				state.Identity = api.ExternalIdentity{
					SourcePath: state.SourcePath,
					TMDBID:     101,
					Category:   api.CanonicalCategoryTV,
					Provenance: api.IdentityProvenanceSet{TMDB: api.IdentityProvenanceProvider},
					Resolution: api.IdentityResolutionKey{ContractVersion: externalidentity.ContractVersion},
				}
				state.ProviderMetadata = api.SourceScopedMetadata{SourcePath: state.SourcePath, TMDB: &api.TMDBMetadata{
					TMDBID:   101,
					Category: "tv",
					Title:    "Example Anime",
					MALID:    444,
				}}
			}
			result, err := svc.resolveExternalIdentity(t.Context(), state)
			if err != nil {
				t.Fatal(err)
			}
			if result.Identity.MALID != wantMAL || result.MALID != wantMAL || result.Identity.Provenance.MAL != wantProvenance ||
				wantMAL == 0 && result.ProviderMetadata.AniList != nil ||
				wantMAL != 0 && (result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.MALID != wantMAL) {
				t.Fatalf("provider correction did not rediscover MAL and its preview: identity=%#v metadata=%#v", result.Identity, result.ProviderMetadata.AniList)
			}
			if test.keptTMDB {
				if tmdbClient.metaCalls != 0 {
					t.Fatal("MAL recovery re-fetched the kept TMDB metadata")
				}
				return
			}
			if len(tmdbClient.metaInputs) == 0 {
				t.Fatal("provider correction did not fetch TMDB metadata")
			}
			for _, input := range tmdbClient.metaInputs {
				if input.SkipAnimeLookup {
					t.Fatalf("provider correction suppressed anime discovery: %#v", input)
				}
			}
		})
	}
}

func TestResolveExternalIDsKeepsProvidersIndependently(t *testing.T) {
	for _, provider := range []api.IdentityProvider{api.IdentityProviderTMDB, api.IdentityProviderIMDB, api.IdentityProviderTVDB, api.IdentityProviderTVmaze, api.IdentityProviderMAL} {
		for _, keep := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/keep=%t", provider, keep), func(t *testing.T) {
				source := filepath.Join(t.TempDir(), "Example.Series.S01E01.mkv")
				ids := api.ExternalIdentity{
					SourcePath: source,
					TMDBID:     101,
					IMDBID:     202,
					TVDBID:     303,
					TVmazeID:   404,
					MALID:      505,
					Category:   api.CanonicalCategoryTV,
					Provenance: api.IdentityProvenanceSet{
						TMDB:   api.IdentityProvenanceRetained,
						IMDB:   api.IdentityProvenanceRetained,
						TVDB:   api.IdentityProvenanceRetained,
						TVmaze: api.IdentityProvenanceRetained,
						MAL:    api.IdentityProvenanceRetained,
					},
					Resolution: api.IdentityResolutionKey{ContractVersion: externalidentity.ContractVersion},
				}
				previous := api.SourceScopedMetadata{
					SourcePath: source,
					TMDB: &api.TMDBMetadata{
						TMDBID:   101,
						Category: "tv",
						Title:    "Kept Series",
						IMDBID:   202,
					},
					IMDB: &api.IMDBMetadata{
						IMDBID: 202,
						Title:  "Kept Series",
						Type:   "tvSeries",
					},
					TVDB: &api.TVDBMetadata{TVDBID: 303, Name: "Kept Series"},
					TVmaze: &api.TVmazeMetadata{
						TVmazeID: 404,
						Name:     "Kept Series",
						IMDBID:   202,
					},
					AniList: &api.AniListMetadata{MALID: 505, TitleRomaji: "Kept Series"},
				}
				overrides := api.ExternalIDOverrides{IMDBID: new(999)}
				switch provider {
				case api.IdentityProviderTMDB:
					overrides.KeepTMDB = new(keep)
				case api.IdentityProviderIMDB:
					overrides.KeepIMDB, overrides.IMDBID, overrides.TMDBID = new(keep), nil, new(999)
				case api.IdentityProviderTVDB:
					overrides.KeepTVDB = new(keep)
				case api.IdentityProviderTVmaze:
					overrides.KeepTVmaze = new(keep)
				case api.IdentityProviderMAL:
					overrides.KeepMAL = new(keep)
				}
				tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Corrected Series", TMDBType: "tv"}}
				imdbClient := &stubIMDB{info: imdb.Info{
					IMDbID: "tt0000999",
					Title:  "Corrected Series",
					Type:   "tvSeries",
				}}
				tvdbClient, tvmazeClient := &stubTVDB{}, &stubTVmaze{}
				svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(imdbClient),
					WithTVDBClient(tvdbClient), WithTVmazeClient(tvmazeClient))
				result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
					SourcePath:          source,
					StoredDataFresh:     true,
					Identity:            ids,
					ProviderMetadata:    previous,
					ExternalIDOverrides: overrides,
				})
				if err != nil {
					t.Fatal(err)
				}
				got, found := result.Identity.ProviderID(provider)
				want, _ := ids.ProviderID(provider)
				if !keep {
					if found {
						t.Fatalf("Keep-off retained %s ID %d", provider, got)
					}
					return
				}
				if !found || got != want {
					t.Fatalf("kept %s ID = %d, want %d", provider, got, want)
				}
				var before, after any
				var fetches int
				switch provider {
				case api.IdentityProviderTMDB:
					before, after, fetches = previous.TMDB, result.ProviderMetadata.TMDB, tmdbClient.metaCalls
				case api.IdentityProviderIMDB:
					before, after, fetches = previous.IMDB, result.ProviderMetadata.IMDB, imdbClient.infoCalls
				case api.IdentityProviderTVDB:
					before, after, fetches = previous.TVDB, result.ProviderMetadata.TVDB, tvdbClient.seriesMetadataCalls
				case api.IdentityProviderTVmaze:
					before, after, fetches = previous.TVmaze, result.ProviderMetadata.TVmaze, tvmazeClient.calls
				case api.IdentityProviderMAL:
					before, after, fetches = previous.AniList, result.ProviderMetadata.AniList, tmdbClient.anilistCalls
				}
				if fetches != 0 || !reflect.DeepEqual(before, after) {
					t.Fatalf("kept %s metadata changed or was fetched again: fetches=%d metadata=%#v", provider, fetches, after)
				}
			})
		}
	}
}

func TestResolveExternalIDsPreservesStoredAniListForSameMALID(t *testing.T) {
	sourcePath := "/media/Example.Anime.S01E01.mkv"
	repo := &fakeRepo{
		meta: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			AniList: &api.AniListMetadata{
				AniListID:   100,
				MALID:       200,
				TitleRomaji: "Stored Anime",
			},
		},
	}
	tmdbClient := &stubTMDB{}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: sourcePath,
		MALID:      200,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tmdbClient.anilistCalls != 0 {
		t.Fatalf("expected stored anilist reuse without fetch, got %d calls", tmdbClient.anilistCalls)
	}
	if result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.TitleRomaji != "Stored Anime" {
		t.Fatalf("expected stored anilist metadata preserved, got %#v", result.ProviderMetadata.AniList)
	}
	if repo.meta.AniList == nil || repo.meta.AniList.MALID != 200 {
		t.Fatalf("expected persisted anilist metadata preserved, got %#v", repo.meta.AniList)
	}
}

func TestResolveExternalIDsRefetchesAniListWhenMALIDChanges(t *testing.T) {
	sourcePath := "/media/Example.Anime.S01E02.mkv"
	staleUpdatedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	repo := &fakeRepo{
		meta: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			AniList: &api.AniListMetadata{
				AniListID:   100,
				MALID:       200,
				TitleRomaji: "Stale Anime",
			},
			UpdatedAt: staleUpdatedAt,
		},
	}
	tmdbClient := &stubTMDB{
		anilistMetadata: tmdb.AniListMetadataResult{
			AniListID:   300,
			MALID:       400,
			TitleRomaji: "Current Anime",
		},
	}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: sourcePath,
		MALID:      400,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tmdbClient.anilistCalls != 1 || len(tmdbClient.anilistInputs) != 1 || tmdbClient.anilistInputs[0] != 400 {
		t.Fatalf("expected one anilist refetch for MAL 400, got calls=%d inputs=%v", tmdbClient.anilistCalls, tmdbClient.anilistInputs)
	}
	if result.ProviderMetadata.AniList == nil || result.ProviderMetadata.AniList.MALID != 400 || result.ProviderMetadata.AniList.TitleRomaji != "Current Anime" {
		t.Fatalf("expected current anilist metadata, got %#v", result.ProviderMetadata.AniList)
	}
	if repo.externalMetaSaves != 0 {
		t.Fatal("provider candidate must not publish current AniList metadata")
	}
	if !result.ProviderMetadata.UpdatedAt.After(staleUpdatedAt) {
		t.Fatalf("expected metadata timestamp refreshed after anilist side effect, got %s", result.ProviderMetadata.UpdatedAt)
	}
	if !result.ProviderMetadata.UpdatedAt.Equal(result.Identity.ResolvedAt) {
		t.Fatalf("expected metadata and id timestamps to match, got metadata=%s ids=%s", result.ProviderMetadata.UpdatedAt, result.Identity.ResolvedAt)
	}
}

func TestResolveExternalIDsClearsStaleAniListWhenChangedMALIDHasNoResult(t *testing.T) {
	sourcePath := "/media/Example.Anime.S01E03.mkv"
	repo := &fakeRepo{
		meta: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			AniList: &api.AniListMetadata{
				AniListID:   100,
				MALID:       200,
				TitleRomaji: "Stale Anime",
			},
		},
	}
	tmdbClient := &stubTMDB{}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: sourcePath,
		MALID:      400,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tmdbClient.anilistCalls != 1 || len(tmdbClient.anilistInputs) != 1 || tmdbClient.anilistInputs[0] != 400 {
		t.Fatalf("expected one anilist refetch for MAL 400, got calls=%d inputs=%v", tmdbClient.anilistCalls, tmdbClient.anilistInputs)
	}
	if result.ProviderMetadata.AniList != nil {
		t.Fatalf("expected stale anilist metadata cleared from result, got %#v", result.ProviderMetadata.AniList)
	}
	if repo.meta.AniList == nil || repo.meta.AniList.MALID != 200 || repo.externalMetaSaves != 0 {
		t.Fatal("provider candidate must leave stored AniList metadata unchanged")
	}
}

func TestResolveExternalIDsAniListFetchErrorDoesNotPersistEmptyMetadata(t *testing.T) {
	sourcePath := "/media/Example.Anime.S01E04.mkv"
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{anilistErr: errors.New("graphql metadata error")}
	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath: sourcePath,
		MALID:      400,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if tmdbClient.anilistCalls != 1 || len(tmdbClient.anilistInputs) != 1 || tmdbClient.anilistInputs[0] != 400 {
		t.Fatalf("expected one anilist fetch for MAL 400, got calls=%d inputs=%v", tmdbClient.anilistCalls, tmdbClient.anilistInputs)
	}
	if result.Identity.MALID != 400 || result.Identity.Provenance.MAL != api.IdentityProvenanceProvider {
		t.Fatalf("expected MAL ID retained after anilist fetch error, got %#v", result.Identity)
	}
	if result.ProviderMetadata.AniList != nil {
		t.Fatalf("expected no empty anilist metadata after fetch error, got %#v", result.ProviderMetadata.AniList)
	}
	if repo.externalMetaSaves != 0 {
		t.Fatalf("expected no empty external metadata persistence after anilist fetch error, got %d saves", repo.externalMetaSaves)
	}
}

func TestRefreshWithdrawsInferredMALAfterAniListDetailFailure(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		manualMAL    *int
		keepMAL      bool
		wantMAL      int
		wantAttempts int
	}{
		{name: "automatic", wantAttempts: 1},
		{
			name:         "explicit",
			manualMAL:    new(400),
			wantMAL:      400,
			wantAttempts: 1,
		},
		{
			name:         "retained",
			keepMAL:      true,
			wantMAL:      401,
			wantAttempts: 1,
		},
		{name: "cleared", manualMAL: new(0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := &stubDeferredAnimeTMDB{
				metadata: tmdb.MetadataResult{
					Title:    "Example Anime",
					TMDBType: "tv",
					Anime:    true,
				},
				anilistErr: errors.New("AniList detail lookup failed"),
				anime:      tmdb.AnimeResult{MALID: 400, Romaji: "Aoi Hoshi"},
			}
			service := newTestService(t, &fakeRepo{}, WithTMDBClient(client), WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
			input := preparationstate.State{
				SourcePath:          filepath.Join(t.TempDir(), "Example.Anime.S01E04.mkv"),
				MediaInfoTMDBID:     555001,
				MediaInfoCategory:   "TV",
				ExternalFreshness:   api.ExternalFreshnessRefresh,
				ExternalIDOverrides: api.ExternalIDOverrides{MALID: test.manualMAL},
			}
			if test.keepMAL {
				input.Identity = api.ExternalIdentity{
					SourcePath: input.SourcePath,
					MALID:      401,
					Provenance: api.IdentityProvenanceSet{MAL: api.IdentityProvenanceProvider},
				}
				input.ExternalIDOverrides.KeepMAL = new(true)
			}
			got, err := service.resolveExternalIdentity(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if got.Identity.MALID != test.wantMAL || got.MALID != test.wantMAL || got.ProviderMetadata.AniList != nil ||
				client.anilistCalls != test.wantAttempts {
				t.Fatalf("refresh MAL = %d / %d, AniList = %+v, lookups = %d, want MAL %d and %d lookups",
					got.Identity.MALID, got.MALID, got.ProviderMetadata.AniList, client.anilistCalls, test.wantMAL, test.wantAttempts)
			}
			if test.wantMAL == 0 && test.wantAttempts != 0 &&
				(got.Identity.Dependencies.MAL != (api.IdentityDependency{}) || got.ProviderMetadata.TMDB.RetrievedAKA != "") {
				t.Fatalf("refresh kept withdrawn MAL evidence: %+v, TMDB AKA %q", got.Identity.Dependencies.MAL, got.ProviderMetadata.TMDB.RetrievedAKA)
			}
		})
	}
}

func TestAnimeReconciliationUsesIndependentTVmazeEpisodeMapping(t *testing.T) {
	t.Parallel()
	const tmdbID, tvdbID, tvmazeID = 555001, 555003, 555004
	for _, test := range []struct {
		name                          string
		dependency                    api.IdentityDependency
		tvdbMAL                       int
		wantRankSeason, wantPubSeason string
		wantMAL, wantTVmaze           int
		dated                         bool
	}{
		{
			name:           "TVDB-dependent TVmaze cannot hide a conflict",
			dependency:     api.IdentityDependency{TVDBID: tvdbID},
			tvdbMAL:        445,
			wantRankSeason: "S01",
			wantPubSeason:  "S01",
		},
		{
			name:           "TVDB-dependent TVmaze can still supply published episode fields",
			dependency:     api.IdentityDependency{TVDBID: tvdbID},
			tvdbMAL:        444,
			wantRankSeason: "S01",
			wantPubSeason:  "S02",
			wantMAL:        444,
			wantTVmaze:     tvmazeID,
		},
		{
			name:           "independent TVmaze",
			tvdbMAL:        445,
			wantRankSeason: "S02",
			wantPubSeason:  "S02",
			wantMAL:        445,
			wantTVmaze:     tvmazeID,
		},
		{
			name:           "IMDb episode arrives after the first scoped mapping",
			dependency:     api.IdentityDependency{TVDBID: tvdbID},
			tvdbMAL:        444,
			wantRankSeason: "S02",
			wantPubSeason:  "S02",
			dated:          true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			client := &stubDeferredAnimeTMDB{
				metadata: tmdb.MetadataResult{
					Title:    "Example Series",
					TMDBType: "tv",
					Anime:    true,
				},
				animeBySeason: map[string]tmdb.AnimeResult{
					"S01": {MALID: 444},
					"S02": {MALID: 445},
				},
			}
			tvdbClient := &stubTVDB{seriesMetadata: tvdb.SeriesMetadata{
				TVDBID: tvdbID,
				Name:   "Example Series",
				RemoteLinks: api.TVDBRemoteLinks{
					Status: api.MetadataEvidenceStatusComplete,
					Links: []api.TVDBRemoteLink{{
						Provider: api.IdentityProviderMAL,
						ID:       test.tvdbMAL,
						State:    "valid",
					}},
				},
			}}
			tvmazeClient := &stubTVmaze{
				result: tvmaze.SearchResult{
					SelectedID:       tvmazeID,
					TVDBID:           tvdbID,
					LookupDependency: test.dependency,
				},
				episodeData: &tvmaze.EpisodeData{
					SeasonNumber:  2,
					EpisodeNumber: 1,
					EpisodeName:   "Returning Signal",
				},
			}
			imdbClient := &stubIMDB{}
			input := preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Series.S01E01.mkv"),
				MediaInfoTMDBID:   tmdbID,
				MediaInfoTVDBID:   tvdbID,
				MediaInfoCategory: "TV",
				SeasonInt:         1,
				EpisodeInt:        1,
			}
			wantScopes := []string{test.wantRankSeason}
			if test.dated {
				input.SourcePath = filepath.Join(t.TempDir(), "Example.Series.2026.02.11.mkv")
				input.SeasonInt, input.EpisodeInt, input.DailyEpisodeDate = 0, 0, "2026-02-11"
				client.metadata.IMDbID = 555002
				client.animeBySeason[""] = tmdb.AnimeResult{MALID: 444}
				imdbClient.info = imdb.Info{
					IMDbID: "tt0555002",
					Title:  "Example Series",
					Type:   "tvSeries",
					Episodes: []imdb.Episode{{
						Title:       "Independent IMDb Episode",
						Season:      2,
						EpisodeText: "1",
						ReleaseDate: imdb.ReleaseDate{
							Year:  2026,
							Month: 2,
							Day:   11,
						},
					}},
				}
				wantScopes = []string{"", test.wantRankSeason}
			}
			service := newTestService(t, &fakeRepo{}, WithTMDBClient(client), WithIMDBClient(imdbClient),
				WithTVDBClient(tvdbClient), WithTVmazeClient(tvmazeClient))
			got, err := service.resolveExternalIdentity(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(client.seasons, wantScopes) || got.SeasonStr != test.wantPubSeason ||
				got.Identity.MALID != test.wantMAL || got.Identity.TVmazeID != test.wantTVmaze {
				t.Fatalf("ranked scopes = %v, published season = %s, MAL = %d, TVmaze = %d, want %s, %s, %d, %d",
					client.seasons, got.SeasonStr, got.Identity.MALID, got.Identity.TVmazeID, wantScopes, test.wantPubSeason, test.wantMAL, test.wantTVmaze)
			}
			if test.dated && (got.Identity.IMDBID != 555002 || got.EpisodeTitle != "Independent IMDb Episode" || tvmazeClient.episodeDateCalls != 0 ||
				got.ProviderMetadata.TVmaze != nil ||
				!slices.ContainsFunc(got.LookupWarnings, func(warning string) bool {
					return strings.Contains(warning, "TMDB and TVDB reference different MAL IDs")
				})) {
				t.Fatalf("late IMDb evidence did not disqualify TVDB's TVmaze episode: identity=%+v title=%q warnings=%v", got.Identity, got.EpisodeTitle, got.LookupWarnings)
			}
			if conflict := got.ProviderMetadata.TVDB.RemoteLinks.Status == api.MetadataEvidenceStatusContradictory; conflict != (test.wantMAL == 0) {
				t.Fatalf("TVDB conflict = %t, want %t", conflict, test.wantMAL == 0)
			}
		})
	}
}

func TestAnimeReconciliationPrecedesTVDBIMDbEvidence(t *testing.T) {
	t.Parallel()
	const imdbID = 555002
	const episodeTitle = "The Returning Signal"
	for _, test := range []struct {
		name                        string
		tvdbMAL, tmdbIMDb, wantIMDb int
		direct, dateFallback        bool
	}{
		{
			name:     "TVDB agrees",
			tvdbMAL:  445,
			wantIMDb: imdbID,
		},
		{name: "TVDB contradicts AniList", tvdbMAL: 444},
		{
			name:     "independent TMDB vote survives unrelated conflict",
			tvdbMAL:  444,
			tmdbIMDb: imdbID,
			wantIMDb: imdbID,
		},
		{
			name:     "direct TVDB sibling agrees",
			direct:   true,
			tvdbMAL:  445,
			wantIMDb: imdbID,
		},
		{
			name:    "direct TVDB sibling conflicts",
			direct:  true,
			tvdbMAL: 444,
		},
		{
			name:         "TVDB date resolves an otherwise ambiguous season",
			direct:       true,
			dateFallback: true,
			tvdbMAL:      444,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			animeClient := &stubDeferredAnimeTMDB{
				metadata: tmdb.MetadataResult{
					Title:          "Example Series",
					TMDBType:       "tv",
					Anime:          true,
					ExternalIMDbID: test.tmdbIMDb,
				},
				anime: tmdb.AnimeResult{MALID: 445},
			}
			imdbClient := &stubIMDB{
				searchResult: imdb.SearchResult{Tentative: true, Candidates: []imdb.Candidate{{IMDbID: imdbID, Confidence: .3}}},
				info: imdb.Info{
					IMDbID: "tt0555002",
					Type:   "tvSeries",
					Title:  "Example Series",
					Episodes: []imdb.Episode{{
						Title:       episodeTitle,
						Season:      2,
						EpisodeText: "1",
					}},
				},
			}
			tvdbClient := &stubTVDB{
				searchResults: []tvdb.SeriesSearchResult{{TVDBID: 555003, Name: "Example Series"}},
				seriesMetadata: tvdb.SeriesMetadata{
					TVDBID: 555003,
					Name:   "Example Series",
					RemoteLinks: api.TVDBRemoteLinks{
						Status: api.MetadataEvidenceStatusComplete,
						Links: []api.TVDBRemoteLink{
							{
								Provider: api.IdentityProviderIMDB,
								ID:       imdbID,
								State:    "valid",
							},
							{
								Provider: api.IdentityProviderMAL,
								ID:       test.tvdbMAL,
								State:    "valid",
							},
						},
					},
				},
			}
			service := newTestService(t, &fakeRepo{}, WithTMDBClient(animeClient), WithTVDBClient(tvdbClient),
				WithIMDBClient(imdbClient), WithTVmazeClient(&stubTVmaze{}))
			input := preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Series.S02E01.mkv"),
				Release:           api.ReleaseInfo{Title: "Example Series"},
				SeasonInt:         2,
				EpisodeInt:        1,
				MediaInfoTMDBID:   555001,
				MediaInfoCategory: "TV",
			}
			if test.direct {
				input.MediaInfoTVDBID = 555003
				imdbClient.searchResult = imdb.SearchResult{}
			}
			if test.dateFallback {
				input.SourcePath = filepath.Join(t.TempDir(), "Example.Series.2026.02.01.mkv")
				input.SeasonInt, input.EpisodeInt, input.DailyEpisodeDate = 0, 0, "2026-02-01"
				animeClient.animeBySeason = map[string]tmdb.AnimeResult{"": {MALID: 444}, "S02": {MALID: 445}}
				tvdbClient.episodes = tvdb.EpisodesData{Episodes: []tvdb.Episode{{
					ID:           555301,
					SeasonNumber: 2,
					Number:       1,
					Name:         "Valley of Stars",
					Aired:        "2026-02-01",
				}}}
			}
			got, err := service.resolveExternalIdentity(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if got.Identity.Dependencies.TVDB != (api.IdentityDependency{ID: 555003}) || !slices.Equal(animeClient.seasons, []string{"S02"}) {
				t.Fatalf("expected independently matched TVDB and one S02 lookup, got %+v and %v", got.Identity.Dependencies.TVDB, animeClient.seasons)
			}
			warned := slices.ContainsFunc(got.LookupWarnings, func(warning string) bool { return strings.Contains(warning, "IMDb match remains tentative") })
			if got.Identity.IMDBID != test.wantIMDb || warned != (!test.direct && test.wantIMDb == 0) || (got.ProviderMetadata.IMDB != nil) != (test.wantIMDb != 0) {
				t.Fatalf("IMDb ID = %d, metadata = %+v, warnings = %v, want ID %d", got.Identity.IMDBID, got.ProviderMetadata.IMDB, got.LookupWarnings, test.wantIMDb)
			}
			if kept := got.EpisodeTitle == episodeTitle; kept != (test.wantIMDb != 0) {
				t.Fatalf("IMDb episode title %q followed the wrong vote outcome", got.EpisodeTitle)
			}
			if conflicting := got.ProviderMetadata.TVDB.RemoteLinks.Status == api.MetadataEvidenceStatusContradictory; conflicting != (test.tvdbMAL != 445) {
				t.Fatalf("TVDB MAL conflict = %t, want it when TVDB MAL %d differs from AniList 445", conflicting, test.tvdbMAL)
			}
			if test.wantIMDb == 0 && imdbClient.infoCalls != 0 {
				t.Fatalf("IMDb received %d lookups for an unadmitted TVDB link", imdbClient.infoCalls)
			}
		})
	}
}

func TestResolveExternalIDsRanksAnimeWithImportedTrackerMAL(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, wantAKA, wantRomaji string
		malID                     int
	}{
		{
			name:       "tracker agrees with the anime search",
			malID:      444,
			wantAKA:    "AKA Aoi Hoshi",
			wantRomaji: "Aoi Hoshi",
		},
		{name: "tracker provides a different anime", malID: 999},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			romaji := "Aoi Hoshi"
			if test.malID == 999 {
				romaji = "Another Anime"
			}
			client := &stubDeferredAnimeTMDB{
				metadata: tmdb.MetadataResult{
					Title:    "Example Series",
					TMDBType: "tv",
					Anime:    true,
				},
				anilistMetadata: tmdb.AniListMetadataResult{MALID: test.malID, TitleRomaji: romaji},
				anime: tmdb.AnimeResult{
					MALID:       444,
					Romaji:      "Aoi Hoshi",
					Demographic: "Shounen",
				},
			}
			service := newTestService(t, &fakeRepo{}, WithTMDBClient(client), WithTVDBClient(&stubTVDB{}),
				WithIMDBClient(&stubIMDB{}), WithTVmazeClient(&stubTVmaze{}))
			got, err := service.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:        filepath.Join(t.TempDir(), "Example.Series.S01E01.mkv"),
				Release:           api.ReleaseInfo{Title: "Example Series"},
				SeasonInt:         1,
				EpisodeInt:        1,
				MediaInfoCategory: "TV",
				TrackerData:       []api.TrackerMetadata{{TMDBID: 555001, MALID: test.malID}},
			})
			if err != nil {
				t.Fatal(err)
			}
			metadata := got.ProviderMetadata
			if got.Identity.MALID != test.malID || got.Identity.Provenance.MAL != api.IdentityProvenanceTracker || got.AuthoritativeMAL ||
				metadata.AniList == nil || metadata.AniList.TitleRomaji != romaji || metadata.TMDB == nil ||
				metadata.TMDB.MALID != 444 || metadata.TMDB.RetrievedAKA != test.wantAKA || metadata.TMDB.Demographic != "Shounen" {
				t.Fatalf("tracker MAL or ranking evidence was lost: identity=%+v TMDB=%+v AniList=%+v", got.Identity, metadata.TMDB, metadata.AniList)
			}
			if title := metautil.AnimeRomanizedTitle(got.Identity, metadata); title != test.wantRomaji {
				t.Fatalf("romanized release title = %q, want %q", title, test.wantRomaji)
			}
		})
	}
}

func TestResolveExternalIDsMALFallbacksAndClear(t *testing.T) {
	tmdbID := 101
	clearMAL := 0
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		TMDBType: "tv",
		MALID:    444,
		Anime:    true,
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	cleared, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        "/media/Example.Anime.S01E03.mkv",
		MediaInfoCategory: "TV",
		TrackerData:       []api.TrackerMetadata{{MALID: 111}},
		SceneMALID:        222,
		MALID:             333,
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: &tmdbID,
			MALID:  &clearMAL,
		},
	})
	if err != nil {
		t.Fatalf("resolve clear: %v", err)
	}
	if cleared.Identity.MALID != 0 || cleared.Identity.Provenance.MAL != api.IdentityProvenanceExplicit || cleared.Identity.Overrides.MAL != api.OverrideStateClear {
		t.Fatalf("expected cleared mal lock, got %#v", cleared.Identity)
	}
	if cleared.MALID != 0 {
		t.Fatalf("expected prepared mal mirror cleared, got %d", cleared.MALID)
	}
	for _, input := range tmdbClient.metaInputs {
		if !input.SkipAnimeLookup {
			t.Fatalf("cleared MAL anime enrichment inputs = %#v", tmdbClient.metaInputs)
		}
	}
	clearedInputCount := len(tmdbClient.metaInputs)

	const animeSource = "/media/[SubsPlease] Example.Anime.S02E04.mkv"
	legacy, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:        animeSource,
		MediaInfoCategory: "TV",
		SeasonStr:         "S02",
		TrackerData:       []api.TrackerMetadata{{TMDBID: tmdbID}},
	})
	if err != nil {
		t.Fatalf("resolve legacy fallback: %v", err)
	}
	if legacy.Identity.MALID != 444 || legacy.Identity.Provenance.MAL != api.IdentityProvenanceProvider {
		t.Fatalf("legacy TMDB MAL enrichment = %#v", legacy.Identity)
	}
	for _, input := range tmdbClient.metaInputs[clearedInputCount:] {
		if input.SkipAnimeLookup || input.Filename != "[SubsPlease] Example.Anime.S02E04.mkv" || input.Season != "S02" || input.ManualSeason != "" {
			t.Fatalf("TMDB anime enrichment input did not retain the source and season: %#v", input)
		}
	}

	for _, test := range []struct {
		override string
		want     string
	}{
		{override: "S01", want: "S01"},
		{override: "0", want: "S00"},
	} {
		before := len(tmdbClient.metaInputs)
		_, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
			SourcePath:           animeSource,
			MediaInfoCategory:    "TV",
			SeasonStr:            "S02",
			TrackerData:          []api.TrackerMetadata{{TMDBID: tmdbID}},
			ReleaseNameOverrides: api.ReleaseNameOverrides{Season: new(test.override)},
		})
		if err != nil {
			t.Fatalf("resolve manual season %q: %v", test.override, err)
		}
		if len(tmdbClient.metaInputs) == before {
			t.Fatalf("manual season %q did not invoke TMDB metadata lookup", test.override)
		}
		for _, input := range tmdbClient.metaInputs[before:] {
			if input.SkipAnimeLookup || input.ManualSeason != test.want || input.Season != "S02" {
				t.Fatalf("manual season %q input = %#v, want ManualSeason=%q Season=S02", test.override, input, test.want)
			}
		}
	}
}

func TestResolveExternalIDsPreservesProviderEvidenceWithOriginalLanguageOverride(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		metadata: tmdb.MetadataResult{
			TMDBType:         "tv",
			OriginalLanguage: "en",
		},
	}
	imdbClient := &stubIMDB{
		info: imdb.Info{IMDbID: "tt0000202", OriginalLanguage: "en"},
	}
	tvdbClient := &stubTVDB{}

	svc := newTestService(t, repo,
		WithTMDBClient(tmdbClient),
		WithIMDBClient(imdbClient),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	meta := preparationstate.State{
		SourcePath:        "/media/Example.Show.S01E01.mkv",
		MediaInfoCategory: "TV",
		MetadataOverrides: api.MetadataOverrides{
			OriginalLanguage: new("ja"),
		},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: new(101),
			IMDBID: new(202),
		},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(tmdbClient.metaInputs) == 0 || tmdbClient.metaInputs[0].ManualLanguage != "" {
		t.Fatalf("manual correction changed TMDB evidence request: %#v", tmdbClient.metaInputs)
	}
	if imdbClient.lastManualLanguage != "" {
		t.Fatalf("manual correction changed IMDb evidence request: %q", imdbClient.lastManualLanguage)
	}
	if result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.OriginalLanguage != "en" {
		t.Fatalf("TMDB evidence changed: %#v", result.ProviderMetadata.TMDB)
	}
	if result.ProviderMetadata.IMDB == nil || result.ProviderMetadata.IMDB.OriginalLanguage != "en" {
		t.Fatalf("IMDb evidence changed: %#v", result.ProviderMetadata.IMDB)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func TestResolveExternalIDsSelectedDemandsShareLocalizedFetchWhenTMDBMetadataIsNil(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "MOVIE"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedData: map[string]any{
			"title":    "Título Localizado",
			"overview": "Sinopse Localizada",
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	// Multiple selected trackers demand the same provider fact without supplying
	// tracker evidence or leaking tracker selection into source instructions.
	meta := preparationstate.State{
		SourcePath: "/media/file.mkv",
		Release:    api.ReleaseInfo{Title: "Example", Year: 2024},
		MetadataRequirements: api.MetadataRequirementSet{Requirements: []api.MetadataRequirement{
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"tmdb_localized_pt_br"}},
			{Scope: api.MetadataRequirementScopeMovie, AnyOf: []api.MetadataRequirementField{"tmdb_localized_pt_br"}},
		}},
	}

	result, err := svc.resolveExternalIdentity(context.Background(), meta)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	if result.ProviderMetadata.TMDB == nil {
		t.Fatalf("expected TMDB metadata to be initialized with localized info")
	}
	if result.ProviderMetadata.TMDB.Localized == nil {
		t.Fatalf("expected Localized map to be populated")
	}
	ptBR, ok := result.ProviderMetadata.TMDB.Localized["pt-BR"]
	if !ok || ptBR.Title != "Título Localizado" {
		t.Fatalf("expected localized title, got %#v", ptBR)
	}
	if len(tmdbClient.localizedInputs) != 1 || tmdbClient.localizedInputs[0].AppendToResponse != "credits,videos,release_dates" {
		t.Fatalf("expected movie localized fetch to append release_dates, got %#v", tmdbClient.localizedInputs)
	}
}

func TestSelectedASCCollectsTVSeasonSummaries(t *testing.T) {
	registry := trackers.NewRegistry()
	if err := registry.Register(asc.New()); err != nil {
		t.Fatal(err)
	}
	demands, err := trackers.CollectMetadataRequirements(registry, []api.TrackerID{"ASC"})
	if err != nil {
		t.Fatal(err)
	}

	source := filepath.Join(t.TempDir(), "series.mkv")
	for _, test := range []struct {
		name       string
		category   api.CanonicalCategory
		cached     []api.TMDBSeasonSummary
		wantsFetch bool
	}{
		{
			name:       "TV with no matched tracker evidence",
			category:   api.CanonicalCategoryTV,
			wantsFetch: true,
		},
		{
			name:     "TV with retained summaries",
			category: api.CanonicalCategoryTV,
			cached:   []api.TMDBSeasonSummary{{SeasonNumber: 1, Name: "Retained season"}},
		},
		{name: "movie", category: api.CanonicalCategoryMovie},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &stubTMDB{
				metadataErr: errors.New("no new title metadata expected"),
				localizedData: map[string]any{
					"name":     "Localized series title",
					"overview": "Localized series overview",
					"seasons": []any{
						map[string]any{
							"season_number": float64(1),
							"name":          "First season",
							"episode_count": float64(8),
						},
					},
				},
			}
			service := newTestService(t, &fakeRepo{},
				WithTrackerRegistry(registry),
				WithTMDBClient(client),
				WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			localized := api.TMDBLocalizedData{
				Title:           "Retained title",
				Overview:        "Retained overview",
				EpisodeOverview: "Retained episode",
			}
			meta := preparationstate.State{
				SourcePath:           source,
				StoredDataFresh:      true,
				MetadataRequirements: demands,
				Release: api.ReleaseInfo{
					Title:    "Example",
					Year:     2026,
					Category: string(test.category),
				},
				Identity: api.ExternalIdentity{
					SourcePath: source,
					TMDBID:     42,
					Category:   test.category,
				},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: source,
					TMDB: &api.TMDBMetadata{
						TMDBID:      42,
						Category:    string(test.category),
						Genres:      "Drama",
						PTBRSeasons: test.cached,
						Localized:   map[string]api.TMDBLocalizedData{"pt-BR": localized},
					},
				},
			}
			if test.category == api.CanonicalCategoryTV {
				meta.SeasonInt, meta.EpisodeInt = 1, 2
			}
			if ready := PreparedRequirementsSatisfied(demands, api.PreparedRelease{
				Identity:         meta.Identity,
				ProviderMetadata: meta.ProviderMetadata,
			}, api.ReleaseFactInstructions{}); ready == test.wantsFetch {
				t.Fatalf("prepared demands satisfied=%t, want %t", ready, !test.wantsFetch)
			}
			resolved, err := service.resolveExternalIdentity(t.Context(), meta)
			if err != nil {
				t.Fatal(err)
			}
			retained := resolved.ProviderMetadata.TMDB
			if retained == nil || retained.Localized["pt-BR"] != localized {
				t.Fatal("season-only preparation must preserve existing localized title precedence")
			}
			if !test.wantsFetch {
				if len(client.localizedInputs) != 0 || !reflect.DeepEqual(retained.PTBRSeasons, test.cached) {
					t.Fatalf("unexpected localized request or changed seasons: inputs=%+v seasons=%+v", client.localizedInputs, retained.PTBRSeasons)
				}
				return
			}
			if len(client.localizedInputs) != 1 || client.localizedInputs[0].DataType != "main" ||
				client.localizedInputs[0].Language != "pt-BR" || client.localizedInputs[0].TMDBID != 42 {
				t.Fatalf("expected one localized request for the selected series: %+v", client.localizedInputs)
			}
			want := []api.TMDBSeasonSummary{{
				SeasonNumber: 1,
				Name:         "First season",
				EpisodeCount: new(8),
			}}
			if !reflect.DeepEqual(retained.PTBRSeasons, want) {
				t.Fatalf("retained season summaries = %#v, want %#v", retained.PTBRSeasons, want)
			}
		})
	}
}

func TestResolveExternalIDsRefreshesRetainedTMDBForSelectedDemands(t *testing.T) {
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{
		Title:            "Refreshed Example",
		TMDBType:         "Movie",
		OriginCountry:    []string{"US"},
		Genres:           "Drama",
		OriginalLanguage: "en",
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:      "/media/Example.Movie.2026.1080p-GRP.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/Example.Movie.2026.1080p-GRP.mkv",
			Category:   api.CanonicalCategoryMovie,
			TMDBID:     42,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/Example.Movie.2026.1080p-GRP.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:   42,
				Category: "movie",
				Title:    "Retained Example",
			},
		},
		MetadataRequirements: api.MetadataRequirementSet{Requirements: []api.MetadataRequirement{
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"tmdb_origin_countries"}},
			{Scope: api.MetadataRequirementScopeMovie, AnyOf: []api.MetadataRequirementField{"tmdb_origin_countries"}},
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"genres", "original_language"}},
		}},
	})
	if err != nil {
		t.Fatalf("resolve external identity: %v", err)
	}
	if tmdbClient.metaCalls != 1 {
		t.Fatalf("TMDB metadata calls = %d, want 1", tmdbClient.metaCalls)
	}
	if result.ProviderMetadata.TMDB == nil || !containsString(result.ProviderMetadata.TMDB.OriginCountry, "US") ||
		result.ProviderMetadata.TMDB.Genres != "Drama" || result.ProviderMetadata.TMDB.OriginalLanguage != "en" {
		t.Fatalf("refreshed TMDB metadata = %#v", result.ProviderMetadata.TMDB)
	}
}

func TestResolveExternalIDsRefreshesRetainedTVDBYearForSelectedDemand(t *testing.T) {
	tvdbClient := &stubTVDB{seriesMetadata: tvdb.SeriesMetadata{
		TVDBID: 7,
		Name:   "Refreshed Series",
		Year:   2024,
	}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(&stubTMDB{}),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(tvdbClient),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:        "/media/Example.Show.S01E01.1080p-GRP.mkv",
		StoredDataFresh:   true,
		MediaInfoCategory: "TV",
		Identity: api.ExternalIdentity{
			SourcePath: "/media/Example.Show.S01E01.1080p-GRP.mkv",
			Category:   api.CanonicalCategoryTV,
			TVDBID:     7,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/Example.Show.S01E01.1080p-GRP.mkv",
			TVDB:       &api.TVDBMetadata{TVDBID: 7, Name: "Retained Series"},
		},
		MetadataRequirements: api.MetadataRequirementSet{Requirements: []api.MetadataRequirement{{
			Scope: api.MetadataRequirementScopeTV,
			AnyOf: []api.MetadataRequirementField{"tvdb_year"},
		}}},
	})
	if err != nil {
		t.Fatalf("resolve external identity: %v", err)
	}
	if tvdbClient.seriesMetadataCalls != 1 {
		t.Fatalf("TVDB series metadata calls = %d, want 1", tvdbClient.seriesMetadataCalls)
	}
	if result.ProviderMetadata.TVDB == nil || result.ProviderMetadata.TVDB.Year != 2024 {
		t.Fatalf("refreshed TVDB metadata = %#v", result.ProviderMetadata.TVDB)
	}
}

func TestResolveExternalIDsSkipsSelectedDemandRefreshForCompleteOrManualFacts(t *testing.T) {
	genres := []string{"Drama"}
	originalLanguage := "ja"
	tmdbClient := &stubTMDB{metadata: tmdb.MetadataResult{Title: "Unexpected refresh", TMDBType: "Movie"}}
	svc := newTestService(t, &fakeRepo{},
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	_, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:      "/media/Example.Movie.2026.1080p-GRP.mkv",
		StoredDataFresh: true,
		Identity: api.ExternalIdentity{
			SourcePath: "/media/Example.Movie.2026.1080p-GRP.mkv",
			Category:   api.CanonicalCategoryMovie,
			TMDBID:     42,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/Example.Movie.2026.1080p-GRP.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:              42,
				Category:            "movie",
				Title:               "Retained Example",
				OriginCountry:       []string{"US"},
				OriginalLanguage:    "",
				LogoLookupAttempted: true,
			},
		},
		MetadataOverrides: api.MetadataOverrides{
			Genres:           &genres,
			OriginalLanguage: &originalLanguage,
		},
		MetadataRequirements: api.MetadataRequirementSet{Requirements: []api.MetadataRequirement{
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"tmdb_origin_countries"}},
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"genres"}},
			{Scope: api.MetadataRequirementScopeAny, AnyOf: []api.MetadataRequirementField{"original_language"}},
		}},
	})
	if err != nil {
		t.Fatalf("resolve external identity: %v", err)
	}
	if tmdbClient.metaCalls != 0 {
		t.Fatalf("TMDB metadata calls = %d, want 0", tmdbClient.metaCalls)
	}
}

func TestResolveExternalIDsSkipsIncompleteLocalizedPTBR(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "MOVIE"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedData: map[string]any{
			"overview": "Sinopse sem titulo",
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/file.mkv",
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		EvidenceTrackers: []string{"BJS"},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.ProviderMetadata.TMDB != nil && result.ProviderMetadata.TMDB.Localized != nil {
		if got, ok := result.ProviderMetadata.TMDB.Localized["pt-BR"]; ok {
			t.Fatalf("expected incomplete localized data to stay unstored, got %#v", got)
		}
	}
}

func TestResolveExternalIDsStoresEpisodeOverviewWithoutEpisodeTitle(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "TV"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedByType: map[string]map[string]any{
			"main": {
				"name": "Serie localizada",
				"genres": []any{
					map[string]any{"name": "Drama"},
				},
			},
			"episode": {
				"overview": "Resumo do episodio",
			},
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/show.s01e02.mkv",
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		SeasonInt:        1,
		EpisodeInt:       2,
		EvidenceTrackers: []string{"BJS"},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}

	got := result.ProviderMetadata.TMDB.Localized["pt-BR"]
	if got.Title != "Serie localizada" || got.EpisodeOverview != "Resumo do episodio" {
		t.Fatalf("expected localized episode overview to be stored, got %#v", got)
	}
	if got.EpisodeTitle != "" {
		t.Fatalf("expected blank episode title to stay blank, got %q", got.EpisodeTitle)
	}
}

func TestResolveExternalIDsSkipsEpisodeLocalizedPTBRWithoutScopedOverview(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "TV"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedByType: map[string]map[string]any{
			"main": {
				"name":     "Serie localizada",
				"overview": "Resumo da serie",
			},
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/show.s01e02.mkv",
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		SeasonInt:        1,
		EpisodeInt:       2,
		EvidenceTrackers: []string{"BJS"},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if result.ProviderMetadata.TMDB != nil && result.ProviderMetadata.TMDB.Localized != nil {
		if got, ok := result.ProviderMetadata.TMDB.Localized["pt-BR"]; ok {
			t.Fatalf("expected episode localized data without scoped overview to stay unstored, got %#v", got)
		}
	}
}

func TestResolveExternalIDsMergesLocalizedPTBRWithoutBlankOverwrite(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "MOVIE"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedData: map[string]any{
			"title": "Titulo novo",
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	existing := api.TMDBLocalizedData{
		Title:    "Titulo antigo",
		Overview: "Sinopse existente",
		Genres:   "Drama",
	}

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/file.mkv",
		StoredDataFresh:  true,
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		EvidenceTrackers: []string{"BJS"},
		Identity: api.ExternalIdentity{
			SourcePath: "/media/file.mkv",
			TMDBID:     42,
			Category:   "MOVIE",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/file.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:   42,
				Category: "movie",
				Localized: map[string]api.TMDBLocalizedData{
					"pt-BR": existing,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	got := result.ProviderMetadata.TMDB.Localized["pt-BR"]
	if got.Title != "Titulo novo" {
		t.Fatalf("expected new title merged, got %#v", got)
	}
	if got.Overview != existing.Overview || got.Genres != existing.Genres {
		t.Fatalf("expected existing fields preserved, got %#v", got)
	}
}

func TestResolveExternalIDsPreservesExistingLocalizedPTBRWhenEpisodeFetchFails(t *testing.T) {
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "TV"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedErr:  errors.New("localized fetch failed"),
		localizedByType: map[string]map[string]any{
			"main": {
				"name": "Serie nova",
				"genres": []any{
					map[string]any{"name": "Drama"},
				},
				"seasons": []any{
					map[string]any{
						"season_number": float64(1),
						"name":          "Primeira temporada",
						"overview":      "Resumo da temporada",
						"air_date":      "2026-03-14",
						"poster_path":   "/example.png",
						"episode_count": float64(8),
					},
				},
			},
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	existing := api.TMDBLocalizedData{
		Title:           "Serie antiga",
		Overview:        "Resumo antigo",
		EpisodeOverview: "Resumo antigo do episodio",
		Genres:          "Acao",
	}

	result, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/show.s01e02.mkv",
		StoredDataFresh:  true,
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		SeasonInt:        1,
		EpisodeInt:       2,
		EvidenceTrackers: []string{"BJS"},
		Identity: api.ExternalIdentity{
			SourcePath: "/media/show.s01e02.mkv",
			TMDBID:     42,
			Category:   "TV",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: "/media/show.s01e02.mkv",
			TMDB: &api.TMDBMetadata{
				TMDBID:   42,
				Category: "tv",
				Localized: map[string]api.TMDBLocalizedData{
					"pt-BR": existing,
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(tmdbClient.localizedInputs) != 3 {
		t.Fatalf("expected main, season, episode localized fetch attempts, got %#v", tmdbClient.localizedInputs)
	}
	got := result.ProviderMetadata.TMDB.Localized["pt-BR"]
	if got.Title != "Serie nova" || got.Genres != "Drama" {
		t.Fatalf("expected nonblank main localized fields to merge, got %#v", got)
	}
	if got.Overview != existing.Overview || got.EpisodeOverview != existing.EpisodeOverview {
		t.Fatalf("expected failed scoped fetch to preserve existing localized text, got %#v", got)
	}
	wantSeasons := []api.TMDBSeasonSummary{{
		SeasonNumber: 1,
		Name:         "Primeira temporada",
		Overview:     "Resumo da temporada",
		AirDate:      "2026-03-14",
		Poster:       "https://image.tmdb.org/t/p/original/example.png",
		EpisodeCount: new(8),
	}}
	if got := result.ProviderMetadata.TMDB.PTBRSeasons; !reflect.DeepEqual(got, wantSeasons) {
		t.Fatalf("season summaries = %#v, want %#v", got, wantSeasons)
	}
}

func TestResolveExternalIDsLocalizedFetchUsesVariantCachePaths(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "db.sqlite")
	repo := &fakeRepo{}
	tmdbClient := &stubTMDB{
		searchOutcome: tmdb.SearchOutcome{TMDBID: 42, Category: "TV"},
		metadataErr:   errors.New("tmdb metadata fetch failed"),
		localizedData: map[string]any{
			"name":     "Serie",
			"overview": "Sinopse",
		},
	}
	svc := newTestService(t, repo,
		WithTrackerRegistry(localizedMetadataTestRegistry(t)),
		WithConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: dbPath}}),
		WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)

	_, err := svc.resolveExternalIdentity(context.Background(), preparationstate.State{
		SourcePath:       "/media/show.mkv",
		Release:          api.ReleaseInfo{Title: "Example", Year: 2024},
		EvidenceTrackers: []string{"BJS"},
		SeasonInt:        1,
		EpisodeInt:       2,
	})
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if len(tmdbClient.localizedInputs) != 3 {
		t.Fatalf("expected main, season, episode localized fetches, got %#v", tmdbClient.localizedInputs)
	}
	seen := make(map[string]struct{}, len(tmdbClient.localizedInputs))
	for _, input := range tmdbClient.localizedInputs {
		if strings.TrimSpace(input.CachePath) == "" {
			t.Fatalf("expected cache path for input %#v", input)
		}
		if _, ok := seen[input.CachePath]; ok {
			t.Fatalf("expected distinct cache paths, got duplicate %q in %#v", input.CachePath, tmdbClient.localizedInputs)
		}
		seen[input.CachePath] = struct{}{}
	}
	if tmdbClient.localizedInputs[0].AppendToResponse != "credits,videos,content_ratings" {
		t.Fatalf("expected TV content_ratings append, got %q", tmdbClient.localizedInputs[0].AppendToResponse)
	}
}

func TestShouldUseTVDBHonorsExplicitCategoryBeforeParsedEvidence(t *testing.T) {
	for _, test := range []struct {
		name, parsed, resolved string
		explicit               *string
		want                   bool
	}{
		{
			name:     "explicit TV overrides parsed Movie",
			parsed:   "MOVIE",
			resolved: "TV",
			explicit: new("TV"),
			want:     true,
		},
		{
			name:     "explicit TV overrides retained Movie",
			parsed:   "MOVIE",
			resolved: "MOVIE",
			explicit: new(" tv "),
			want:     true,
		},
		{
			name:     "explicit Movie blocks TV hints",
			parsed:   "TV",
			resolved: "TV",
			explicit: new("MOVIE"),
		},
		{
			name:     "resolved TV overrides parsed Movie",
			parsed:   "MOVIE",
			resolved: "TV",
			want:     true,
		},
		{
			name:     "uncorrected TV still permits TVDB",
			parsed:   "TV",
			resolved: "TV",
			want:     true,
		},
		{
			name:     "blank correction permits resolved TV",
			parsed:   "MOVIE",
			resolved: "TV",
			explicit: new(""),
			want:     true,
		},
		{
			name:     "unsupported correction keeps existing TV behavior",
			parsed:   "TV",
			resolved: "TV",
			explicit: new("OTHER"),
			want:     true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := preparationstate.State{
				Release:              api.ReleaseInfo{Category: test.parsed},
				ReleaseNameOverrides: api.ReleaseNameOverrides{Category: test.explicit},
			}
			got := shouldUseTVDBForCategory(meta, api.ExternalIdentity{Category: api.CanonicalCategory(test.resolved)})
			if got != test.want {
				t.Fatalf("TVDB eligible = %t, want %t", got, test.want)
			}
		})
	}
}

func TestResolveExternalIDsKeepOffRestoresCrossLinkInvalidation(t *testing.T) {
	t.Run("unchanged source", func(t *testing.T) { assertKeepOffRestoresCrossLinkInvalidation(t, "initial-source") })
	t.Run("replaced source", func(t *testing.T) { assertKeepOffRestoresCrossLinkInvalidation(t, "replacement-source") })
}

func assertKeepOffRestoresCrossLinkInvalidation(t *testing.T, sourceFingerprint string) {
	t.Helper()
	tmdbClient := &stubTMDB{
		findResult: tmdb.FindResult{TMDBID: 101, Category: "MOVIE"},
		metadata: tmdb.MetadataResult{
			Title:               "Example Movie",
			TMDBType:            "Movie",
			IMDbID:              202,
			ExternalIMDbID:      202,
			LogoLookupAttempted: true,
		},
	}
	repo := &fakeRepo{}
	svc := newTestService(t, repo, WithTMDBClient(tmdbClient),
		WithIMDBClient(&stubIMDB{info: imdb.Info{
			IMDbID: "tt0000202",
			Title:  "Example Movie",
			Type:   "movie",
		}}),
		WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
	state := preparationstate.State{
		SourcePath:        filepath.Join(t.TempDir(), "Example.Movie.2026.1080p-GRP.mkv"),
		Release:           api.ReleaseInfo{Title: "Example Movie", Category: "MOVIE"},
		MediaInfoCategory: "MOVIE",
		MediaInfoIMDBID:   202,
	}
	automatic, err := svc.resolveExternalIdentity(t.Context(), state)
	if err != nil {
		t.Fatal(err)
	}
	if automatic.Identity.TMDBID != 101 || automatic.Identity.Dependencies.TMDB.IMDBID != 202 {
		t.Fatalf("initial automatic external-ID lookup did not record dependency: %+v", automatic.Identity)
	}
	control := automatic
	control.StoredDataFresh = true
	control.ExternalIDOverrides = api.ExternalIDOverrides{IMDBID: new(0)}
	withoutKeep, err := svc.resolveExternalIdentity(t.Context(), control)
	if err != nil {
		t.Fatal(err)
	}
	if withoutKeep.Identity.TMDBID != 0 || withoutKeep.ProviderMetadata.TMDB != nil {
		t.Fatalf("control did not invalidate dependent TMDB: %+v", withoutKeep.Identity)
	}
	automatic.StoredDataFresh = true
	automatic.ExternalIDOverrides = api.ExternalIDOverrides{KeepTMDB: new(true), KeepIMDB: new(true)}
	kept, err := svc.resolveExternalIdentity(t.Context(), automatic)
	if err != nil {
		t.Fatal(err)
	}
	if kept.Identity.TMDBID != 101 || kept.Identity.IMDBID != 202 || kept.Identity.Provenance.TMDB != api.IdentityProvenanceRetained {
		t.Fatalf("Keep setup failed: %+v", kept.Identity)
	}
	repo.ids, repo.meta = kept.Identity, kept.ProviderMetadata
	repo.ids.Resolution.SourceFingerprint = "initial-source"
	kept, err = svc.resolveExternalIdentity(t.Context(), preparationstate.State{
		SourcePath:                state.SourcePath,
		MediaInfoCategory:         "MOVIE",
		IdentitySourceFingerprint: sourceFingerprint,
		ExternalIDOverrides:       api.ExternalIDOverrides{KeepTMDB: new(true), KeepIMDB: new(true)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.Identity.TMDBID != 101 || kept.Identity.IMDBID != 202 || kept.Identity.Provenance.TMDB != api.IdentityProvenanceRetained {
		t.Fatalf("replacement did not keep chosen provider IDs: %+v", kept.Identity)
	}
	kept.Identity.Resolution.SourceFingerprint = sourceFingerprint
	kept.StoredDataFresh = true
	kept.ExternalIDOverrides = api.ExternalIDOverrides{
		KeepTMDB: new(false),
		KeepIMDB: new(false),
		IMDBID:   new(0),
	}
	cleared, err := svc.resolveExternalIdentity(t.Context(), kept)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.Identity.TMDBID != 0 || cleared.ProviderMetadata.TMDB != nil {
		t.Fatalf("Keep off plus explicit IMDb clear retained its stale dependent TMDB: identity=%+v metadata=%+v fetches=%d", cleared.Identity, cleared.ProviderMetadata.TMDB, tmdbClient.metaCalls)
	}
	if kept.Identity.Dependencies.TMDB.IMDBID != 202 {
		t.Fatal("stored Keep state discarded the original IMDb dependency")
	}
}

func TestCollectExternalIdentityRebuildsIncompatibleRetainedFacts(t *testing.T) {
	for _, loaded := range []bool{false, true} {
		for _, version := range []struct {
			name, contract string
			want           int
		}{
			{
				name:     "published Keep contract",
				contract: "external-identity-v8",
				want:     303,
			},
			{
				name:     "current contract",
				contract: externalidentity.ContractVersion,
				want:     101,
			},
		} {
			t.Run(fmt.Sprintf("%s/loaded=%t", version.name, loaded), func(t *testing.T) {
				source := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p-GRP.mkv")
				stored := api.ExternalIdentity{
					SourcePath:   source,
					TMDBID:       101,
					IMDBID:       202,
					Category:     api.CanonicalCategoryMovie,
					Provenance:   api.IdentityProvenanceSet{TMDB: api.IdentityProvenanceRetained, IMDB: api.IdentityProvenanceExplicit},
					Overrides:    api.IdentityOverrideState{IMDB: api.OverrideStateValue},
					Resolution:   api.IdentityResolutionKey{ContractVersion: version.contract},
					Dependencies: api.IdentityDependencySet{TMDB: api.IdentityDependency{ID: 101}},
				}
				metadata := api.SourceScopedMetadata{SourcePath: source, TMDB: &api.TMDBMetadata{
					TMDBID:              101,
					IMDBID:              202,
					Category:            "movie",
					Title:               "Saved Movie",
					LogoLookupAttempted: true,
				}}
				repo := &fakeRepo{ids: stored, meta: metadata}
				tmdbClient := &stubTMDB{
					findResult: tmdb.FindResult{TMDBID: 303, Category: "MOVIE"},
					metadata: tmdb.MetadataResult{
						Title:          "Current Movie",
						TMDBType:       "Movie",
						IMDbID:         202,
						ExternalIMDbID: 202,
					},
				}
				svc := newTestService(t, repo, WithTMDBClient(tmdbClient),
					WithIMDBClient(&stubIMDB{info: imdb.Info{IMDbID: "tt0000202", Title: "Example Movie"}}),
					WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
				state := preparationstate.State{
					SourcePath:          source,
					MediaInfoCategory:   "MOVIE",
					ExternalIDOverrides: api.ExternalIDOverrides{IMDBID: new(202), KeepTMDB: new(true)},
				}
				if loaded {
					state.StoredDataFresh, state.Identity, state.ProviderMetadata = true, stored, metadata
				}
				result, err := svc.collectExternalIdentityEvidence(t.Context(), state)
				if err != nil {
					t.Fatal(err)
				}
				if result.Identity.TMDBID != version.want || result.Identity.IMDBID != 202 ||
					result.Identity.Provenance.IMDB != api.IdentityProvenanceExplicit || result.ProviderMetadata.TMDB == nil ||
					result.Identity.Provenance.TMDB != api.IdentityProvenanceRetained {
					t.Fatalf("retained compatibility changed selection authority: %+v", result.Identity)
				}
				if version.want == 303 && (result.ProviderMetadata.TMDB.Title != "Current Movie" || result.Identity.Dependencies.TMDB.IMDBID != 202) {
					t.Fatal("incompatible retained facts were reused without rebuilding their dependency")
				}
				if version.want == 101 && tmdbClient.metaCalls != 0 {
					t.Fatal("compatible retained metadata was fetched again")
				}
			})
		}
	}
}

func TestResolveExternalIDsSeasonChangeReusesNonAnimeTVAndAnimeMovie(t *testing.T) {
	t.Parallel()
	for _, category := range []api.CanonicalCategory{api.CanonicalCategoryTV, api.CanonicalCategoryMovie} {
		t.Run(string(category), func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "Example.Title.mkv")
			tmdbClient := &stubTMDB{}
			svc := newTestService(t, &fakeRepo{}, WithTMDBClient(tmdbClient), WithIMDBClient(&stubIMDB{}),
				WithTVDBClient(&stubTVDB{}), WithTVmazeClient(&stubTVmaze{}))
			result, err := svc.resolveExternalIdentity(t.Context(), preparationstate.State{
				SourcePath:           source,
				MediaInfoCategory:    string(category),
				StoredDataFresh:      true,
				ReleaseNameOverrides: api.ReleaseNameOverrides{Season: new("S02")},
				Identity: api.ExternalIdentity{
					SourcePath: source,
					Category:   category,
					TMDBID:     1,
					Resolution: api.IdentityResolutionKey{ContractVersion: externalidentity.ContractVersion},
				},
				ProviderMetadata: api.SourceScopedMetadata{
					SourcePath: source,
					TMDB: &api.TMDBMetadata{
						TMDBID:              1,
						Category:            string(category),
						Title:               "Cached Title",
						Anime:               category == api.CanonicalCategoryMovie,
						AnimeSeason:         "S01",
						LogoLookupAttempted: true,
					},
				},
			})
			if err != nil || result.ProviderMetadata.TMDB == nil || result.ProviderMetadata.TMDB.Title != "Cached Title" || tmdbClient.metaCalls != 0 {
				t.Fatalf("season change repeated the TMDB lookup: metadata=%+v fetches=%d err=%v", result.ProviderMetadata.TMDB, tmdbClient.metaCalls, err)
			}
		})
	}
}
