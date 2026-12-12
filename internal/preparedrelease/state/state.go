// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package preparationstate contains mutable evidence while a prepared release
// is being collected. State is private to preparation and must never cross a
// transport, operation-module, or persistence boundary.
package preparationstate

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/pkg/api"
)

// Request is the complete preparation-only handoff to the evidence pipeline.
// It contains no workflow request or tracker selection.
type Request struct {
	// Input contains normalized preparation choices for this evidence pass.
	Input api.PrepareInput
	// Manifest is the validated source snapshot bound to the request.
	Manifest api.SourceManifest
	// Layout exposes preparation-only derived resource roots for the same source.
	Layout sourcelayout.Layout
	// SourceFingerprint binds repository-backed selection to the inspected inventory.
	SourceFingerprint string
	// IdentitySourceFingerprint also binds the inventory to any verified content.
	IdentitySourceFingerprint string
	// IdentityResetFields suppresses legacy explicit pins after a persisted Auto reset.
	IdentityResetFields []api.CorrectionField
	// RetainedClientEvidence is compatible evidence from this process's current
	// generation. Local corrections and provider enrichment reuse it when the
	// source resources and client-search policy remain compatible.
	RetainedClientEvidence *ClientEvidenceSnapshot
}

// DiscReportResource contains private paths and text for one selected BDMV report.
type DiscReportResource struct {
	Playlist        api.PlaylistInfo
	Summary         string
	ExtSummary      string
	FullSummary     string
	SummaryPath     string
	ExtSummaryPath  string
	FullSummaryPath string
}

// DiscResource contains all preparation-private evidence for one source disc.
type DiscResource struct {
	// BluRayISO keeps virtual disc resources separate from extracted stream paths.
	BluRayISO           bool
	HDRCaptures         map[string]HDRCaptureResource
	ID                  string
	Name                string
	Type                string
	Root                string
	SelectedPlaylists   []api.PlaylistInfo
	VideoPath           string
	FileList            []string
	Reports             []DiscReportResource
	MediaInfoJSONPath   string
	MediaInfoTextPath   string
	DVDIFOPath          string
	DVDVOBPath          string
	DVDVOBSet           string
	DurationSeconds     float64
	DVDVOBMediaInfoJSON string
	DVDVOBMediaInfoText string
}

// HDRCaptureResource is preparation-owned provisional metadata awaiting exact-generation adoption.
type HDRCaptureResource struct {
	NativePath        string
	NativeSize        int64
	NativeSHA256      string
	Failure           *api.HDRAnalysisFailure
	Lease             *HDRCaptureLease `json:"-"`
	Directory         string
	Path              string
	SourceFingerprint string
	Size              int64
	SHA256            string
	TrackID           uint64
	Absent            bool
}

// ResolvedNaming contains the naming fields selected from canonical provider,
// media, and parser evidence before presentation-only omissions are applied.
// EpisodeTitle honors explicit title and omission controls, including clearing.
type ResolvedNaming struct {
	// Category records the naming decision before final identity resolution.
	Category       api.CanonicalCategory
	Type           string
	Title          string
	AlternateTitle string
	OriginalTitle  string
	Year           int
	Source         string
	Resolution     string
	Genre          string
	EpisodeTitle   string
}

// ReleaseAssessments projects concrete source-derived validation facts from
// private collection state into their canonical typed form.
func (s State) ReleaseAssessments() api.ReleaseAssessments {
	uniqueID := api.UniqueIDStatusMissing
	if !s.requiresMediaInfoUniqueID() {
		uniqueID = api.UniqueIDStatusNotApplicable
	} else if s.MediaInfoUniqueIDPresent {
		uniqueID = api.UniqueIDStatusPresent
	}

	encodeSettings := api.EncodeSettingsStatusMissing
	if strings.EqualFold(s.DiscType, "BDMV") || !strings.EqualFold(s.Type, "ENCODE") || strings.EqualFold(s.VideoCodec, "AV1") {
		encodeSettings = api.EncodeSettingsStatusNotApplicable
	} else if s.MediaInfoEncodeSettingsPresent {
		encodeSettings = api.EncodeSettingsStatusPresent
	}

	return api.ReleaseAssessments{
		MediaInfoUniqueID:       uniqueID,
		MediaInfoEncodeSettings: encodeSettings,
		VideoBitrate:            s.VideoBitrate,
	}
}

func (s State) requiresMediaInfoUniqueID() bool {
	if strings.TrimSpace(s.DiscType) != "" {
		return false
	}
	if len(s.FileList) == 0 {
		return strings.EqualFold(filepath.Ext(s.SourcePath), ".mkv")
	}
	for _, path := range s.FileList {
		if strings.EqualFold(filepath.Ext(path), ".mkv") {
			return true
		}
	}
	return false
}

// SceneResult captures scene metadata from external sources. NFO fields are
// best-effort side-effect outputs and may be empty on an otherwise valid match.
type SceneResult struct {
	IsScene   bool
	SceneName string
	TMDBID    int
	IMDBID    int
	TVDBID    int
	TVmazeID  int
	MALID     int
	// Service is the normalized service code parsed from a saved scene NFO.
	Service string
	// ServiceLongName is the display name matching Service when one is known.
	ServiceLongName string
	// NFOPath is the local filesystem path to a saved scene NFO.
	NFOPath string
	// NFONew reports whether NFOPath was downloaded during this detection run.
	NFONew bool
	// Renamed reports a mismatch between the local and canonical scene media filename.
	Renamed bool
	// RenamedReason is an operator-facing explanation set when Renamed is true.
	RenamedReason string
}

// State is mutable, source-scoped collection evidence used only during
// preparation. Release remains detached parser evidence; ResolvedNaming is
// rebuilt from Release and current canonical evidence whenever the release name
// changes. State contains no upload outcome, tracker-selection result, client
// instruction, or transport state. Callers must project it into canonical fact
// groups or operation-owned subjects before it leaves this boundary.
type State struct {
	PackageInventory           api.PackageInventory
	VideoEncoder               string
	MediaInspectionFingerprint string
	MetadataRequirements       api.MetadataRequirementSet
	ExternalFreshness          api.ExternalFreshness
	SourceFingerprint          string
	IdentitySourceFingerprint  string
	SourcePath                 string
	SourceLookupURL            string
	SourceLookupActive         bool
	SourceLookupMode           string
	SourceLookupTracker        string
	SourceLookupTrackerID      string
	Bluray                     *api.BluraySelection
	BlurayDetails              *api.BlurayDetailRequest
	LookupWarnings             []string
	EditionRuntimeSeconds      float64
	EditionFrameRate           float64
	EditionOriginalFrameRate   float64
	Paths                      []string
	DiscType                   string
	Discs                      []DiscResource
	VideoPath                  string
	FileList                   []string
	SourceSize                 int64
	MediaInfoJSONPath          string
	HDRFileEligibility         map[string]bool
	HDRFileEvidence            map[string]api.HDRSourceEvidence
	MediaInfoTextPath          string
	DVDIFOPath                 string
	DVDVOBPath                 string
	DVDVOBSet                  string
	DVDVOBMediaInfoJSON        string
	DVDVOBMediaInfoText        string
	MediaInfoUniqueID          string
	Scene                      bool
	SceneName                  string
	SceneTMDBID                int
	SceneIMDB                  int
	SceneTVDBID                int
	SceneTVmazeID              int
	SceneMALID                 int
	SceneNFOPath               string
	SceneNFONew                bool
	SceneRenamed               bool
	SceneRenamedReason         string
	EvidenceTrackers           []string
	Policy                     CollectionPolicy
	MatchedEvidenceTrackers    []string
	Tag                        string
	Release                    api.ReleaseInfo
	ResolvedNaming             ResolvedNaming
	TagOverride                *api.TagOverride
	MetadataOverrides          api.MetadataOverrides
	EffectiveMetadata          api.EffectiveMetadata
	PersonalRelease            bool
	InfoHash                   string
	// CollectedScene holds the early, IMDb-independent scene check for tentative matches.
	CollectedScene *SceneResult
	// ClientEvidence retains the complete detached preparation-owned client snapshot.
	ClientEvidence ClientEvidenceSnapshot
	// DiscoveredTorrentPath is a reusable local metainfo path found during client discovery.
	DiscoveredTorrentPath                string
	TrackerIDs                           map[string]string
	FoundTrackerMatch                    bool
	TorrentComments                      []api.TorrentMatch
	DescriptionTemplate                  string
	PieceSizeConstraint                  string
	FoundPreferredPiece                  string
	StoredInfoHash                       string
	StoredUpdatedAt                      time.Time
	StoredDataFresh                      bool
	TrackerData                          []api.TrackerMetadata
	MediaInfoCategory                    string
	MediaInfoTMDBID                      int
	MediaInfoIMDBID                      int
	MediaInfoTVDBID                      int
	ArrSource                            string
	ArrTMDBID                            int
	ArrIMDBID                            int
	ArrTVDBID                            int
	ArrTVmazeID                          int
	ArrYear                              int
	ArrGenres                            []string
	ArrReleaseGroup                      string
	MismatchedMediaInfoTMDBID            int
	MismatchedMediaInfoIMDBID            int
	MismatchedMediaInfoTVDBID            int
	ExternalIDOverrides                  api.ExternalIDOverrides
	IdentityResetFields                  []api.CorrectionField
	ReleaseNameOverrides                 api.ReleaseNameOverrides
	SeasonInt                            int
	EpisodeInt                           int
	MultipleEpisodes                     bool
	EpisodeCoverage                      api.EpisodeCoverage
	SeasonStr                            string
	EpisodeStr                           string
	TVDBAiredDate                        string
	TVDBAirsDays                         []string
	TVDBAirsTime                         string
	TVDBAirsTimezone                     string
	TVDBAirsTimezoneSource               string
	TVPack                               bool
	DailyEpisodeDate                     string
	TMDBDateMatch                        bool
	Anime                                bool
	MALID                                int
	EpisodeTitle                         string
	EpisodeOverview                      string
	EpisodeYear                          int
	SelectedBDMVPlaylists                []api.PlaylistInfo
	Identity                             api.ExternalIdentity
	AuthoritativeIMDB                    bool
	AuthoritativeTVmaze                  bool
	AuthoritativeMAL                     bool
	WithdrawnStoredIDs                   map[api.IdentityProvider]int
	ExternalIdentityCandidates           []api.ExternalIdentityCandidate
	ProviderMetadata                     api.SourceScopedMetadata
	MediaFileFacts                       api.MediaFileFacts
	AudioLanguages                       []string
	SubtitleLanguages                    []string
	TrackAudioLanguages                  []string
	ExternalSubtitleLanguages            []string
	UnknownExternalSubtitleLanguage      bool
	TrackSubtitleLanguages               []string
	MediaTracks                          []api.MediaTrackFacts
	AudioAbsent                          bool
	PrimaryAudioTrackID                  string
	TrackCoverageComplete                bool
	AudioLanguagesProvenance             api.FactProvenance
	SubtitleLanguagesProvenance          api.FactProvenance
	HardcodedSubs                        bool
	HardcodedSubtitleLanguages           []string
	HardcodedSubtitleCoverage            []api.SubtitleLanguageCoverage
	HardcodedSubsProvenance              api.FactProvenance
	HardcodedSubtitleLanguagesProvenance api.FactProvenance
	Container                            string
	Audio                                string
	Channels                             string
	HasCommentary                        bool
	Is3D                                 string
	Source                               string
	Type                                 string
	UHD                                  string
	HDR                                  string
	HDRFacts                             api.HDRFacts
	Distributor                          string
	Region                               string
	VideoCodec                           string
	VideoEncode                          string
	HasEncodeSettings                    bool
	BitDepth                             string
	ReleaseFeatures                      []api.ReleaseFeature
	// EditionDisplay preserves previously rendered automatic annotation wording for display only.
	// Never use it for edition identity, validation mappings, or duplicate comparison.
	EditionDisplay                 []api.EditionDisplayPart
	EditionSet                     string
	Cut                            string
	Presentation                   string
	Edition                        string
	Repack                         string
	WebDV                          bool
	MediaInfoUniqueIDPresent       bool
	MediaInfoEncodeSettingsPresent bool
	VideoBitrate                   api.VideoBitrateAssessment
	StreamOptimized                int
	Service                        string
	ServiceLongName                string
	Filename                       string
	ReleaseName                    string
	ReleaseNameNoTag               string
	ReleaseNameClean               string
	AvailableGeneratedName         *api.ReleaseNameDocument
	GeneratedName                  *api.ReleaseNameDocument
	GeneratedReleaseNames          api.GeneratedReleaseNameVariants
	ReleaseNamePresentation        api.ReleaseNamePresentation
	ReleaseNameMissing             []string
	BDInfo                         map[string]any
}

// CollectionPolicy contains preparation-only controls used while gathering
// evidence. It excludes upload, tracker-selection, and client instructions.
type CollectionPolicy struct {
	OnlyID          bool
	KeepFolder      bool
	KeepImages      bool
	InteractionMode api.InteractionMode
}

// CanonicalSeasonEpisode returns the provider-resolved TV season/episode.
func (s State) CanonicalSeasonEpisode() (int, int) {
	return s.SeasonInt, s.EpisodeInt
}

// HasExplicitSeasonZero distinguishes finalized specials from an unknown season.
func (s State) HasExplicitSeasonZero() bool {
	return s.SeasonInt == 0 && s.SeasonStr == "S00"
}

// SeasonEpisodeWithParsedFallback returns canonical values with independent
// parsed-name fallback for classification and evidence lookup only.
func (s State) SeasonEpisodeWithParsedFallback() (int, int) {
	season, episode := s.CanonicalSeasonEpisode()
	if season <= 0 && !s.HasExplicitSeasonZero() {
		season = s.Release.Season
	}
	if episode <= 0 {
		episode = s.Release.Episode
	}
	return season, episode
}

// HasTVSeasonEpisodeSignal reports whether canonical or parsed naming evidence
// carries a season or episode hint.
func (s State) HasTVSeasonEpisodeSignal() bool {
	season, episode := s.SeasonEpisodeWithParsedFallback()
	return season > 0 || episode > 0
}

// LocalizedPTBR returns source-scoped Brazilian Portuguese TMDB data.
func (s State) LocalizedPTBR() api.TMDBLocalizedData {
	if s.ProviderMetadata.TMDB != nil && s.ProviderMetadata.TMDB.Localized != nil {
		if value, ok := s.ProviderMetadata.TMDB.Localized["pt-BR"]; ok {
			return value
		}
	}
	return api.TMDBLocalizedData{}
}
