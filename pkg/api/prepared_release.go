// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PreparedGeneration identifies one immutable prepared-release generation for
// a normalized source path.
type PreparedGeneration uint64

// PreparationCompatibility records the four exact keys that permit reuse of a
// prepared-release generation.
type PreparationCompatibility struct {
	SourceFingerprint          string
	FactInstructionFingerprint string
	PolicyFingerprint          string
	ContractVersion            string
}

// PreparedRelease is the immutable, source-scoped read model of finalized
// release facts. Workflow choices, diagnostics, resources, and outcomes are
// intentionally excluded.
type PreparedRelease struct {
	Generation       PreparedGeneration
	Compatibility    PreparationCompatibility
	Source           SourceManifest
	SourceIdentity   SourceContentIdentity `json:"-"`
	Naming           NamingFacts
	Episode          EpisodeFacts
	Media            MediaFacts
	Disc             DiscFacts
	Identity         ExternalIdentity
	ProviderMetadata SourceScopedMetadata
	Assessments      ReleaseAssessments
	PreparedAt       time.Time `ts_type:"string"`
}

// PrepareResult returns one immutable release projection plus non-canonical
// preparation diagnostics.
type PrepareResult struct {
	// EquivalentPreviousRelease identifies the atomically checked predecessor whose
	// finalized facts and verified source identity are unchanged. It does not renew
	// workflow evidence, expiry, or approval authority.
	EquivalentPreviousRelease *ReleaseRef
	Release                   PreparedRelease
	Diagnostics               []PreparationDiagnostic
	// EffectiveInstructions and Corrections retain accepted intent outside the
	// immutable facts so workflow snapshots use the same preparation authority.
	EffectiveInstructions ReleaseFactInstructions
	Corrections           ReleaseCorrectionsSnapshot
}

// ReleaseRef identifies one exact prepared generation without exposing its
// facts or private preparation resources.
type ReleaseRef struct {
	SourcePath string
	Generation PreparedGeneration
}

// SourceEntryType classifies one normalized source-manifest entry.
type SourceEntryType string

const (
	// SourceEntryTypeUnknown marks an entry whose type could not be classified.
	SourceEntryTypeUnknown SourceEntryType = "unknown"
	// SourceEntryTypeFile marks a regular file.
	SourceEntryTypeFile SourceEntryType = "file"
	// SourceEntryTypeDirectory marks a directory.
	SourceEntryTypeDirectory SourceEntryType = "directory"
	// SourceEntryTypePlaylist marks a resolved disc playlist.
	SourceEntryTypePlaylist SourceEntryType = "playlist"
)

// SourceManifest is the finalized source inventory and measurement set for one
// prepared release.
type SourceManifest struct {
	PackageInventory  PackageInventory
	SourcePath        string
	Size              int64
	Entries           []SourceManifestEntry
	SelectedPlaylists []PlaylistInfo
	Classification    SourceClassification
}

// SourceManifestEntry is one stable inventory item used by preparation and
// source fingerprinting.
type SourceManifestEntry struct {
	Path       string
	Type       SourceEntryType
	Size       int64
	ModifiedAt time.Time `ts_type:"string"`
	Disc       string
	DiscID     string
	Playlist   string
}

// SourceClassification records finalized source structure without exposing
// preparation-resource paths.
type SourceClassification struct {
	DiscType  string
	DiscCount int
	Container string
	MediaType string
}

// NamingFacts contains finalized reusable naming facts rather than raw parser
// output or workflow-specific name overrides. AlternateTitle is resolved before
// presentation omissions are applied.
type NamingFacts struct {
	Filename         string
	ReleaseName      string
	NameWithoutTag   string
	CleanName        string
	NamePresentation ReleaseNamePresentation
	// GeneratedName preserves the canonical semantic layout for automatic naming.
	GeneratedName *ReleaseNameDocument
	// GeneratedReleaseNames contains safe canonical structural alternatives.
	// Empty variants mean ReleaseName must remain exact.
	GeneratedReleaseNames    GeneratedReleaseNameVariants
	Tag                      string
	Type                     string
	Artist                   string
	Title                    string
	Subtitle                 string
	AlternateTitle           string
	OriginalTitle            string
	Genres                   []string
	TitleProvenance          FactProvenance
	AlternateTitleProvenance FactProvenance
	OriginalTitleProvenance  FactProvenance
	GenresProvenance         FactProvenance
	YearProvenance           FactProvenance
	Year                     int
	Month                    int
	Day                      int
	Version                  string
	Source                   string
	Resolution               string
	Codecs                   []string
	Audio                    []string
	HDR                      []string
	Extension                string
	Languages                []string
	Site                     string
	Genre                    string
	Channels                 string
	Collection               string
	Region                   string
	Size                     string
	Group                    string
	Disc                     string
	// EditionSet is the finalized multi-edition naming label; category facts remain separate.
	EditionSet    string
	Cuts          []string
	Presentations []string
	Editions      []string
	Other         []string
	Scene         bool
	SceneName     string
	Personal      bool
}

// EpisodeCoverage retains explicit pack identity and filename membership.
// Complete means every supplied media member is identified, not that the season
// is complete. Partial/unavailable membership cannot prove disjoint coverage;
// contradictory evidence must be reviewed. Part retains a source part or explicit
// episode expression; a part number never implies episode numbers.
type EpisodeCoverage struct {
	// SeasonKnown distinguishes explicit season zero from an unspecified season.
	SeasonKnown bool
	// CompleteSeason retains an explicit complete-season source assertion, never a file-count inference.
	CompleteSeason bool
	Part           string
	Episodes       []int
	Status         MetadataEvidenceStatus
}

// NamingPart retains explicit part labels while omitting episode expressions
// that conflict with the inventory or the caller's season/episode omission.
func (c EpisodeCoverage) NamingPart(omitSeasonEpisode bool) string {
	part := strings.TrimSpace(c.Part)
	if strings.HasPrefix(part, "E") && (omitSeasonEpisode || c.Status == MetadataEvidenceStatusContradictory) {
		return ""
	}
	return part
}

// SeasonFinaleEvidence retains confirmed season-finale air evidence collected
// from metadata providers without inferring finales or inventing air times.
type SeasonFinaleEvidence struct {
	Status  MetadataEvidenceStatus
	Season  int
	Episode int
	AirDate string
	// AiredAt is the exact provider-supplied RFC3339 UTC timestamp when confirmed.
	AiredAt string
	Source  string
	Reason  string
}

// EpisodeFacts contains canonical reusable episodic identity and schedule
// facts, independent of tracker policy.
type EpisodeFacts struct {
	Season  int
	Episode int
	// MultipleEpisodes retains known combined or conflicting source episode membership.
	MultipleEpisodes  bool
	Coverage          EpisodeCoverage
	SeasonLabel       string
	EpisodeLabel      string
	DailyDate         string
	Pack              bool
	Title             string
	Overview          string
	Year              int
	AiredDate         string
	AirDays           []string
	AirTime           string
	AirTimezone       string
	AirTimezoneSource string
	DateMatched       bool
	SeasonFinale      SeasonFinaleEvidence
}

// SubtitleCoverage records explicitly supplied dialogue coverage; empty retains
// an unqualified language without guessing full or forced coverage.
type SubtitleCoverage string

const (
	SubtitleCoverageUnspecified SubtitleCoverage = ""
	SubtitleCoverageFull        SubtitleCoverage = "full"
	SubtitleCoverageForced      SubtitleCoverage = "forced"
)

// SubtitleLanguageCoverage preserves coverage without changing base-language lists.
type SubtitleLanguageCoverage struct {
	Language string
	Coverage SubtitleCoverage
}

// EditionDisplayPart retains one ordered fragment of previously rendered
// automatic edition wording. Feature references an independently classified
// release feature; an empty reference is display text, not edition evidence.
// Only naming and feature-review presentation consume this projection.
type EditionDisplayPart struct {
	Text    string
	Feature ReleaseFeature `json:",omitempty"`
}

// ReleaseFeature identifies a prepared annotation that does not establish a cut or edition.
type ReleaseFeature string

const (
	// ReleaseFeatureHybrid describes mixed release sources, never an editorial cut.
	ReleaseFeatureHybrid        ReleaseFeature = "hybrid"
	ReleaseFeatureRestoration   ReleaseFeature = "restoration"
	ReleaseFeatureRemaster      ReleaseFeature = "remaster"
	ReleaseFeatureTwoDiscSet    ReleaseFeature = "two_disc_set"
	ReleaseFeature4KRestoration ReleaseFeature = "4k_restoration"
	ReleaseFeature4KRemaster    ReleaseFeature = "4k_remaster"
	ReleaseFeatureExtras        ReleaseFeature = "extras"
	ReleaseFeature2D3DEdition   ReleaseFeature = "2d_3d_edition"
	ReleaseFeature3DAnaglyph    ReleaseFeature = "3d_anaglyph"
	ReleaseFeature3DFullSBS     ReleaseFeature = "3d_full_sbs"
	ReleaseFeature3DHalfOU      ReleaseFeature = "3d_half_ou"
	ReleaseFeature3DHalfSBS     ReleaseFeature = "3d_half_sbs"
)

// MediaFacts contains finalized reusable media characteristics.
type MediaFacts struct {
	MediaFileFacts                       MediaFileFacts
	AudioAbsent                          bool
	LanguageFacts                        LanguageFacts
	AudioLanguages                       []string
	SubtitleLanguages                    []string
	TrackAudioLanguages                  []string
	TrackSubtitleLanguages               []string
	Tracks                               []MediaTrackFacts
	PrimaryAudioTrackID                  string
	TrackCoverageComplete                bool
	AudioLanguagesProvenance             FactProvenance
	SubtitleLanguagesProvenance          FactProvenance
	HardcodedSubs                        bool
	HardcodedSubtitleLanguages           []string
	HardcodedSubtitleCoverage            []SubtitleLanguageCoverage `json:"HardcodedSubtitleCoverage,omitempty"`
	HardcodedSubsProvenance              FactProvenance
	HardcodedSubtitleLanguagesProvenance FactProvenance
	OriginalLanguage                     string
	OriginalLanguageProvenance           FactProvenance
	DistributorProvenance                FactProvenance
	Container                            string
	Audio                                string
	Channels                             string
	Commentary                           bool
	ThreeD                               string
	Source                               string
	Type                                 string
	UHD                                  string
	HDR                                  string
	HDRFacts                             HDRFacts
	Distributor                          string
	Region                               string
	VideoCodec                           string
	VideoEncoder                         string
	VideoEncode                          string
	HasEncodeSettings                    bool
	BitDepth                             string
	// ReleaseFeatures are source-backed annotations, separate from naming components.
	ReleaseFeatures []ReleaseFeature `json:",omitempty"`
	// EditionDisplay preserves previously rendered automatic annotation wording for display only.
	// Never use it for edition identity, validation mappings, or duplicate comparison.
	EditionDisplay []EditionDisplayPart
	// Cut, Edition, and Presentation are independently addressable naming facts.
	EditionSet        string
	Cut               string
	Presentation      string
	Edition           string
	Repack            string
	WebDV             bool
	StreamOptimized   int
	Service           string
	ServiceLongName   string
	MediaInfoUniqueID string
	Anime             bool
	AnimeKnown        bool

	// TitleLanguages retains automatic TMDB spoken-language evidence. Rule consumers
	// use LanguageFacts, which preserves OriginalLanguage corrections and clears.
	// These values never populate inspected soundtrack languages.
	TitleLanguages []string `json:",omitempty"`
	// EditionRuntimeSeconds is the measured runtime of one presentation, or zero if unavailable.
	EditionRuntimeSeconds float64 `json:",omitempty"`
	// EditionFrameRate is the measured fixed cadence for that presentation.
	EditionFrameRate float64 `json:",omitempty"`
	// EditionOriginalFrameRate is the original cadence when the source reports it.
	EditionOriginalFrameRate float64 `json:",omitempty"`
}

// DiscFacts contains typed disc measurements that are safe to publish as
// reusable facts. Local report and media paths remain preparation resources.
type DiscFacts struct {
	Type            string
	Summary         string
	DurationSeconds float64
	PlaylistCount   int
	DVDVOBSet       string
	PrimaryDiscID   string
	PrimaryReportID string
	Items           []DiscItemFacts
}

// DiscItemFacts contains canonical public facts for one ordered source disc.
type DiscItemFacts struct {
	ID              string
	Name            string
	Type            string
	Reports         []DiscReportFacts
	DurationSeconds float64
	DVDVOBSet       string
}

// DiscReportFacts contains canonical facts for one selected BDMV report.
type DiscReportFacts struct {
	Playlist PlaylistInfo
	Summary  string
	// HDR10PlusConfirmed records native HDR10+ confirmation for this selected timeline.
	HDR10PlusConfirmed bool
}

// SelectedPlaylists returns all canonical selected playlists in disc/report order.
func (d DiscFacts) SelectedPlaylists() []PlaylistInfo {
	playlists := make([]PlaylistInfo, 0, d.PlaylistCount)
	for _, disc := range d.Items {
		for _, report := range disc.Reports {
			playlists = append(playlists, report.Playlist)
		}
	}
	if len(playlists) == 0 {
		return nil
	}
	return playlists
}

// AggregateSummary returns deterministic plain-text BDMV evidence in disc and report order.
// One disc with one report remains unchanged after trimming; larger sets receive safe headings.
func (d DiscFacts) AggregateSummary() string {
	reportCount := 0
	for _, disc := range d.Items {
		reportCount += len(disc.Reports)
	}
	if len(d.Items) == 1 && reportCount == 1 {
		return strings.TrimSpace(d.Items[0].Reports[0].Summary)
	}

	blocks := make([]string, 0, reportCount)
	for _, disc := range d.Items {
		for _, report := range disc.Reports {
			heading := safeDiscHeading(disc.Name)
			file := safeDiscHeading(report.Playlist.File)
			if file != "" {
				heading = strings.TrimSpace(heading + " — " + file)
			}
			if summary := strings.TrimSpace(report.Summary); summary != "" {
				blocks = append(blocks, strings.TrimSpace(heading+"\n"+summary))
			}
		}
	}
	return strings.Join(blocks, "\n\n")
}

// AggregateDVDVOBMediaInfo returns deterministic plain-text DVD evidence in
// disc order. One prepared DVD remains unchanged after trimming; collections
// receive safe disc headings.
func AggregateDVDVOBMediaInfo(discs []DiscEvidenceResource, fallback string) string {
	blocks := make([]string, 0, len(discs))
	for _, disc := range discs {
		if !strings.EqualFold(strings.TrimSpace(disc.Type), "DVD") {
			continue
		}
		text := strings.TrimSpace(disc.DVDVOBMediaInfoText)
		if text == "" {
			continue
		}
		blocks = append(blocks, strings.TrimSpace(safeDiscHeading(disc.Name)+"\n"+text))
	}
	if len(blocks) == 1 {
		for _, disc := range discs {
			if strings.EqualFold(strings.TrimSpace(disc.Type), "DVD") && strings.TrimSpace(disc.DVDVOBMediaInfoText) != "" {
				return strings.TrimSpace(disc.DVDVOBMediaInfoText)
			}
		}
	}
	if len(blocks) > 1 {
		return strings.Join(blocks, "\n\n")
	}
	return strings.TrimSpace(fallback)
}

// PrimaryReport returns the canonical primary BDMV report when one exists.
func (d DiscFacts) PrimaryReport() (DiscItemFacts, DiscReportFacts, bool) {
	for _, item := range d.Items {
		if item.ID != d.PrimaryDiscID {
			continue
		}
		for _, report := range item.Reports {
			if report.Playlist.ID == d.PrimaryReportID {
				return item, report, true
			}
		}
		return DiscItemFacts{}, DiscReportFacts{}, false
	}
	return DiscItemFacts{}, DiscReportFacts{}, false
}

// CanonicalPrimary returns the first disc with a usable title. BDMV reports use
// highest score with report-order ties; DVD titles use the selected VOB set.
func (d DiscFacts) CanonicalPrimary() (discID string, reportID string, durationSeconds float64, dvdVOBSet string) {
	for _, item := range d.Items {
		if len(item.Reports) > 0 {
			primary := 0
			for index := 1; index < len(item.Reports); index++ {
				if item.Reports[index].Playlist.Score > item.Reports[primary].Playlist.Score {
					primary = index
				}
			}
			return item.ID, item.Reports[primary].Playlist.ID, item.Reports[primary].Playlist.Duration, ""
		}
		if item.Type == "DVD" && strings.TrimSpace(item.DVDVOBSet) != "" {
			return item.ID, "", item.DurationSeconds, item.DVDVOBSet
		}
	}
	return "", "", 0, ""
}

func safeDiscHeading(value string) string {
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.Join(strings.Fields(value), " ")
}

// UniqueIDStatus records the concrete MediaInfo unique-ID assessment.
type UniqueIDStatus string

const (
	// UniqueIDStatusUnknown means preparation has not established the fact.
	UniqueIDStatusUnknown UniqueIDStatus = "unknown"
	// UniqueIDStatusNotApplicable means the source does not require this evidence.
	UniqueIDStatusNotApplicable UniqueIDStatus = "not_applicable"
	// UniqueIDStatusPresent means required unique-ID evidence is present.
	UniqueIDStatusPresent UniqueIDStatus = "present"
	// UniqueIDStatusMissing means required unique-ID evidence is absent.
	UniqueIDStatusMissing UniqueIDStatus = "missing"
)

// EncodeSettingsStatus records the concrete MediaInfo encode-settings
// assessment.
type EncodeSettingsStatus string

const (
	// EncodeSettingsStatusUnknown means preparation has not established the fact.
	EncodeSettingsStatusUnknown EncodeSettingsStatus = "unknown"
	// EncodeSettingsStatusNotApplicable means the source does not require encode settings.
	EncodeSettingsStatusNotApplicable EncodeSettingsStatus = "not_applicable"
	// EncodeSettingsStatusPresent means required encode settings are present.
	EncodeSettingsStatusPresent EncodeSettingsStatus = "present"
	// EncodeSettingsStatusMissing means required encode settings are absent.
	EncodeSettingsStatusMissing EncodeSettingsStatus = "missing"
)

// NamingStatus records whether finalized naming facts are complete.
type NamingStatus string

const (
	// NamingStatusUnknown means preparation has not assessed naming completeness.
	NamingStatusUnknown NamingStatus = "unknown"
	// NamingStatusComplete means all required naming facts are present.
	NamingStatusComplete NamingStatus = "complete"
	// NamingStatusIncomplete means one or more required naming facts are missing.
	NamingStatusIncomplete NamingStatus = "incomplete"
)

// NamingAssessment records concrete naming completeness and typed missing fact
// labels without turning tracker policy into prepared truth.
type NamingAssessment struct {
	Status  NamingStatus
	Missing []NamingRequirement
}

// NamingRequirement identifies one missing finalized naming fact.
type NamingRequirement string

// ReleaseAssessments contains concrete source-derived assessments. Operations
// decide whether these facts block work.
type ReleaseAssessments struct {
	MediaInfoUniqueID       UniqueIDStatus
	MediaInfoEncodeSettings EncodeSettingsStatus
	VideoBitrate            VideoBitrateAssessment
	Naming                  NamingAssessment
}

// VideoBitrateStatus records whether a usable video bitrate was derived from
// the prepared MediaInfo facts.
type VideoBitrateStatus string

const (
	VideoBitrateStatusUnknown     VideoBitrateStatus = "unknown"
	VideoBitrateStatusPresent     VideoBitrateStatus = "present"
	VideoBitrateStatusUnavailable VideoBitrateStatus = "unavailable"
	VideoBitrateStatusInvalid     VideoBitrateStatus = "invalid"
)

// VideoBitrateAssessment contains the prepared video bitrate and its evidence
// status. BitsPerSecond is populated only when Status is Present.
type VideoBitrateAssessment struct {
	Status        VideoBitrateStatus
	BitsPerSecond int64
}

// UniqueIDRequirementSatisfied reports whether the concrete assessment permits
// work that requires a MediaInfo unique ID.
func (a ReleaseAssessments) UniqueIDRequirementSatisfied() bool {
	return a.MediaInfoUniqueID == UniqueIDStatusPresent || a.MediaInfoUniqueID == UniqueIDStatusNotApplicable
}

// EncodeSettingsRequirementSatisfied reports whether the concrete assessment
// permits work that requires MediaInfo encode settings.
func (a ReleaseAssessments) EncodeSettingsRequirementSatisfied() bool {
	return a.MediaInfoEncodeSettings == EncodeSettingsStatusPresent ||
		a.MediaInfoEncodeSettings == EncodeSettingsStatusNotApplicable
}

// CanonicalCategory is the finalized top-level movie-or-TV classification.
type CanonicalCategory string

const (
	// CanonicalCategoryUnknown represents an intentionally or currently unknown category.
	CanonicalCategoryUnknown CanonicalCategory = "unknown"
	// CanonicalCategoryMovie identifies movie releases.
	CanonicalCategoryMovie CanonicalCategory = "movie"
	// CanonicalCategoryTV identifies television releases.
	CanonicalCategoryTV CanonicalCategory = "tv"
)

// IdentityProvider identifies one explicit external-ID provider.
type IdentityProvider string

const (
	// IdentityProviderTMDB identifies The Movie Database.
	IdentityProviderTMDB IdentityProvider = "tmdb"
	// IdentityProviderIMDB identifies IMDb.
	IdentityProviderIMDB IdentityProvider = "imdb"
	// IdentityProviderTVDB identifies TheTVDB.
	IdentityProviderTVDB IdentityProvider = "tvdb"
	// IdentityProviderTVmaze identifies TVmaze.
	IdentityProviderTVmaze IdentityProvider = "tvmaze"
	// IdentityProviderMAL identifies MyAnimeList/AniList-compatible identity.
	IdentityProviderMAL IdentityProvider = "mal"
)

// IdentityProvenance identifies the origin of one canonical identity fact.
type IdentityProvenance string

const (
	// IdentityProvenanceUnknown means no canonical fact has been resolved.
	IdentityProvenanceUnknown IdentityProvenance = "unknown"
	// IdentityProvenanceExplicit identifies a caller-locked fact.
	IdentityProvenanceExplicit IdentityProvenance = "explicit"
	// IdentityProvenanceRetained identifies an automatic match the caller chose to keep.
	IdentityProvenanceRetained IdentityProvenance = "retained"
	// IdentityProvenancePersisted identifies reusable source-scoped state.
	IdentityProvenancePersisted IdentityProvenance = "persisted"
	// IdentityProvenanceMediaInfo identifies embedded MediaInfo evidence.
	IdentityProvenanceMediaInfo IdentityProvenance = "mediainfo"
	// IdentityProvenanceScene identifies scene/NFO evidence.
	IdentityProvenanceScene IdentityProvenance = "scene"
	// IdentityProvenanceArr identifies Sonarr or Radarr evidence.
	IdentityProvenanceArr IdentityProvenance = "arr"
	// IdentityProvenanceTracker identifies tracker evidence.
	IdentityProvenanceTracker IdentityProvenance = "tracker"
	// IdentityProvenanceProvider identifies provider-derived evidence.
	IdentityProvenanceProvider IdentityProvenance = "provider"
	// IdentityProvenanceLegacy identifies migrated pre-contract evidence.
	IdentityProvenanceLegacy IdentityProvenance = "legacy"
)

// IdentityProvenanceSet records provenance for every canonical provider and
// category fact.
type IdentityProvenanceSet struct {
	TMDB     IdentityProvenance
	IMDB     IdentityProvenance
	TVDB     IdentityProvenance
	TVmaze   IdentityProvenance
	MAL      IdentityProvenance
	Category IdentityProvenance
}

// OverrideState records tri-state caller intent.
type OverrideState string

const (
	// OverrideStateUnset means automatic resolution may supply a fact.
	OverrideStateUnset OverrideState = "unset"
	// OverrideStateValue means a caller locked an explicit non-empty value.
	OverrideStateValue OverrideState = "value"
	// OverrideStateClear means a caller locked the fact as unknown.
	OverrideStateClear OverrideState = "clear"
)

// IdentityOverrideState records tri-state override intent for every canonical
// provider and the category.
type IdentityOverrideState struct {
	TMDB     OverrideState
	IMDB     OverrideState
	TVDB     OverrideState
	TVmaze   OverrideState
	MAL      OverrideState
	Category OverrideState
}

// IdentityConflictStatus records whether accepted evidence contains an
// unverified inconsistency. Proven locked conflicts are fatal and unpublished.
type IdentityConflictStatus string

const (
	// IdentityConflictNone means no inconsistency was found.
	IdentityConflictNone IdentityConflictStatus = "none"
	// IdentityConflictUnverified means evidence may conflict but cannot be proven inconsistent.
	IdentityConflictUnverified IdentityConflictStatus = "unverified"
)

// IdentityResolutionKey records non-secret fingerprints controlling canonical
// identity reuse.
type IdentityResolutionKey struct {
	SourceFingerprint string
	IntentFingerprint string
	ContractVersion   string
}

// IdentityDependency records provider IDs supplied to the lookup that produced
// ID. Zero ID means the derivation was not recorded; a positive ID with no
// provider inputs records an independently resolved fact.
// Inputs conservatively include every supplied provider ID, even when a lookup
// uses only one. They describe invalidation dependencies, not the winning provider.
type IdentityDependency struct {
	ID       int
	TMDBID   int
	IMDBID   int
	TVDBID   int
	TVmazeID int
	MALID    int
}

// IdentityDependencySet records derivation inputs for each canonical provider ID.
// Each entry applies only while its ID matches that provider's canonical ID.
type IdentityDependencySet struct {
	TMDB   IdentityDependency
	IMDB   IdentityDependency
	TVDB   IdentityDependency
	TVmaze IdentityDependency
	MAL    IdentityDependency
}

// ExternalIdentity is the only prepared-release source for provider IDs and
// top-level movie-or-TV classification.
type ExternalIdentity struct {
	SourcePath   string
	Generation   PreparedGeneration
	TMDBID       int
	IMDBID       int
	TVDBID       int
	TVmazeID     int
	MALID        int
	Category     CanonicalCategory
	Provenance   IdentityProvenanceSet
	Overrides    IdentityOverrideState
	Conflict     IdentityConflictStatus
	Resolution   IdentityResolutionKey
	Dependencies IdentityDependencySet
	ResolvedAt   time.Time `ts_type:"string"`
}

// ProviderID returns the canonical ID for provider without applying fallbacks.
func (i ExternalIdentity) ProviderID(provider IdentityProvider) (int, bool) {
	var id int
	switch provider {
	case IdentityProviderTMDB:
		id = i.TMDBID
	case IdentityProviderIMDB:
		id = i.IMDBID
	case IdentityProviderTVDB:
		id = i.TVDBID
	case IdentityProviderTVmaze:
		id = i.TVmazeID
	case IdentityProviderMAL:
		id = i.MALID
	default:
		return 0, false
	}
	return id, id > 0
}

// WithProviderRetention applies saved Keep choices without converting automatic
// matches into manual ID overrides. Dependencies survive so turning Keep off
// restores automatic invalidation; manual pins remain intact.
func (i ExternalIdentity) WithProviderRetention(overrides ExternalIDOverrides) ExternalIdentity {
	for _, provider := range []struct {
		keep       *bool
		id         int
		provenance *IdentityProvenance
		override   OverrideState
	}{
		{overrides.KeepTMDB, i.TMDBID, &i.Provenance.TMDB, i.Overrides.TMDB},
		{overrides.KeepIMDB, i.IMDBID, &i.Provenance.IMDB, i.Overrides.IMDB},
		{overrides.KeepTVDB, i.TVDBID, &i.Provenance.TVDB, i.Overrides.TVDB},
		{overrides.KeepTVmaze, i.TVmazeID, &i.Provenance.TVmaze, i.Overrides.TVmaze},
		{overrides.KeepMAL, i.MALID, &i.Provenance.MAL, i.Overrides.MAL},
	} {
		if *provider.provenance == IdentityProvenanceExplicit || provider.override == OverrideStateValue || provider.override == OverrideStateClear {
			continue
		}
		if provider.keep != nil && *provider.keep && provider.id > 0 {
			*provider.provenance = IdentityProvenanceRetained
		} else if *provider.provenance == IdentityProvenanceRetained {
			*provider.provenance = IdentityProvenancePersisted
		}
	}
	return i
}

// HasRetainedProvider reports whether a saved Keep choice protects a provider match.
func (i ExternalIdentity) HasRetainedProvider() bool {
	return i.Provenance.TMDB == IdentityProvenanceRetained || i.Provenance.IMDB == IdentityProvenanceRetained ||
		i.Provenance.TVDB == IdentityProvenanceRetained || i.Provenance.TVmaze == IdentityProvenanceRetained || i.Provenance.MAL == IdentityProvenanceRetained
}

// RequirementKind identifies a canonical prerequisite required by an operation.
type RequirementKind string

const (
	// RequirementKindProviderID identifies a missing provider ID.
	RequirementKindProviderID RequirementKind = "provider_id"
	// RequirementKindCategory identifies a missing canonical category.
	RequirementKindCategory RequirementKind = "category"
)

// MissingRequirementError reports one absent canonical prerequisite.
type MissingRequirementError struct {
	Requirement RequirementKind
	Provider    IdentityProvider
}

func (e *MissingRequirementError) Error() string {
	if e == nil {
		return "missing canonical requirement"
	}
	if e.Requirement == RequirementKindProviderID {
		return fmt.Sprintf("missing canonical %s provider ID", e.Provider)
	}
	return "missing canonical category"
}

// RequireProviderID returns one canonical provider ID or a typed missing
// requirement error.
func (i ExternalIdentity) RequireProviderID(provider IdentityProvider) (int, error) {
	id, ok := i.ProviderID(provider)
	if !ok {
		return 0, &MissingRequirementError{Requirement: RequirementKindProviderID, Provider: provider}
	}
	return id, nil
}

// RequireCategory returns the canonical category or a typed missing
// requirement error.
func (i ExternalIdentity) RequireCategory() (CanonicalCategory, error) {
	category, err := NormalizeCanonicalCategory(string(i.Category))
	if err != nil {
		return CanonicalCategoryUnknown, &MissingRequirementError{Requirement: RequirementKindCategory}
	}
	switch category {
	case CanonicalCategoryMovie, CanonicalCategoryTV:
		return category, nil
	case CanonicalCategoryUnknown:
		return CanonicalCategoryUnknown, &MissingRequirementError{Requirement: RequirementKindCategory}
	}
	return CanonicalCategoryUnknown, &MissingRequirementError{Requirement: RequirementKindCategory}
}

// SourceScopedMetadata stores optional provider enrichment for one source and
// prepared generation.
type SourceScopedMetadata struct {
	// IdentityCandidates retain advisory provider matches for this generation.
	// They never select or replace a canonical provider ID.
	IdentityCandidates []ExternalIdentityCandidate `json:",omitempty"`
	// ImportedScreenshotEvidence is a receipt snapshot, not a local image asset.
	ImportedScreenshotEvidence *ImportedScreenshotEvidence `json:",omitempty"`
	SourcePath                 string
	Generation                 PreparedGeneration
	TMDB                       *TMDBMetadata
	IMDB                       *IMDBMetadata
	TVDB                       *TVDBMetadata
	TVmaze                     *TVmazeMetadata
	AniList                    *AniListMetadata
	Bluray                     *BlurayMetadata
	ProviderAvailability       []ProviderAvailabilityEvidence
	UpdatedAt                  time.Time `ts_type:"string"`
}

// IsCurrentFor reports whether provider metadata belongs to the current source
// and prepared generation. Blank source scopes preserve legacy metadata, but
// explicit source mismatches and generation mismatches are rejected.
func (m SourceScopedMetadata) IsCurrentFor(sourcePath string, identity ExternalIdentity) bool {
	return sourceScopedPathMatches(identity.SourcePath, sourcePath) &&
		sourceScopedPathMatches(m.SourcePath, sourcePath) &&
		preparedGenerationMatches(m.Generation, identity.Generation)
}

// TVDBNamingAvailable reports whether a source- and identity-matched TVDB
// snapshot supplies a series name. A zero year or no-qualifier decision is still
// available TVDB data; an ID without usable metadata is not.
func (m SourceScopedMetadata) TVDBNamingAvailable(source string, identity ExternalIdentity) bool {
	return sourceScopedPathMatches(identity.SourcePath, source) && sourceScopedPathMatches(m.SourcePath, source) &&
		m.TVDB != nil && identity.TVDBID > 0 && m.TVDB.TVDBID == identity.TVDBID && m.TVDB.DisplayName() != ""
}

// DisplayName falls back to an alias or English title when TVDB omits its primary name.
func (m TVDBMetadata) DisplayName() string {
	if name := strings.TrimSpace(m.Name); name != "" {
		return name
	}
	for _, alias := range m.Aliases {
		if name := strings.TrimSpace(alias); name != "" {
			return name
		}
	}
	return strings.TrimSpace(m.NameEnglish)
}

func sourceScopedPathMatches(scopedPath string, currentPath string) bool {
	scopedPath = strings.TrimSpace(scopedPath)
	return scopedPath == "" || strings.EqualFold(scopedPath, strings.TrimSpace(currentPath))
}

func preparedGenerationMatches(scoped PreparedGeneration, current PreparedGeneration) bool {
	if scoped == 0 && current == 0 {
		return true
	}
	return scoped > 0 && scoped == current
}

// ProviderAvailabilityStatus records the result of checking whether a provider
// has an entry for the current source. Missing evidence remains distinct from a
// completed lookup that found no entry.
type ProviderAvailabilityStatus string

const (
	// ProviderAvailabilityStatusAvailable means the provider returned a matching entry.
	ProviderAvailabilityStatusAvailable ProviderAvailabilityStatus = "available"
	// ProviderAvailabilityStatusNotFound means a completed lookup proved that the provider has no matching entry.
	ProviderAvailabilityStatusNotFound ProviderAvailabilityStatus = "not_found"
)

// ProviderAvailabilityEvidence records one typed provider-entry lookup result.
// SourceScopedMetadata owns its exact source path and generation.
type ProviderAvailabilityEvidence struct {
	// Provider identifies the provider whose matching entry was checked.
	Provider IdentityProvider
	// Status is present only for a completed availability decision.
	Status ProviderAvailabilityStatus
	// Source identifies the evidence producer or lookup contract.
	Source string
}

// DiagnosticSeverity classifies preparation diagnostics without turning them
// into workflow outcomes.
type DiagnosticSeverity string

const (
	// DiagnosticSeverityInfo records explanatory evidence.
	DiagnosticSeverityInfo DiagnosticSeverity = "info"
	// DiagnosticSeverityWarning records a non-fatal preparation concern.
	DiagnosticSeverityWarning DiagnosticSeverity = "warning"
)

// PreparationDiagnostic is non-canonical evidence or warning returned beside
// a prepared release.
type PreparationDiagnostic struct {
	Code       string
	Severity   DiagnosticSeverity
	Message    string
	Candidates []ExternalIdentityCandidate
}

// ExternalIdentityCandidate is possible provider evidence exposed for review,
// never a canonical external-identity fact.
type ExternalIdentityCandidate struct {
	Provider      IdentityProvider
	ID            int
	Title         string
	OriginalTitle string
	Year          int
	Category      CanonicalCategory
	MediaType     string
	Overview      string
	PosterURL     string
	Similarity    float64
	// TentativeConfidence is the IMDb identity score of a weak suggestion.
	// It excludes ranking-only bonuses; nil denotes an ordinary candidate.
	TentativeConfidence *float64 `json:",omitempty"`
	Directors           []string
	Cast                []string
	// CastSource identifies verified billing order or the provider's curated principal credits.
	CastSource     string
	RuntimeMinutes int
	RuntimeKind    string
	// DetailsStatus may be partial while the search candidate remains selectable.
	DetailsStatus MetadataEvidenceStatus
}

// MarshalJSON keeps absent candidate credits as the arrays promised by the workflow schema.
func (candidate ExternalIdentityCandidate) MarshalJSON() ([]byte, error) {
	type identityCandidate ExternalIdentityCandidate
	payload := identityCandidate(candidate)
	if payload.Cast == nil {
		payload.Cast = []string{}
	}
	if payload.Directors == nil {
		payload.Directors = []string{}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("api: marshal identity candidate: %w", err)
	}
	return data, nil
}

// MetadataEvidenceStatus describes whether provider evidence can support both
// positive and negative metadata decisions.
type MetadataEvidenceStatus string

const (
	// MetadataEvidenceStatusComplete means the provider contract exposed all relevant evidence.
	MetadataEvidenceStatusComplete MetadataEvidenceStatus = "complete"
	// MetadataEvidenceStatusPartial means positive evidence is usable but negative evidence is incomplete.
	MetadataEvidenceStatusPartial MetadataEvidenceStatus = "partial"
	// MetadataEvidenceStatusUnavailable means the evidence lookup could not be performed.
	MetadataEvidenceStatusUnavailable MetadataEvidenceStatus = "unavailable"
	// MetadataEvidenceStatusContradictory means provider evidence disagreed about the same subject.
	MetadataEvidenceStatusContradictory MetadataEvidenceStatus = "contradictory"
)

// Clone returns a detached prepared-release projection.
func (r PreparedRelease) Clone() (PreparedRelease, error) {
	cloned, err := clonePreparedValue(r)
	if err != nil {
		return PreparedRelease{}, err
	}
	cloned.SourceIdentity = SourceContentIdentity{
		Version:             r.SourceIdentity.Version,
		Digest:              r.SourceIdentity.Digest,
		ManifestFingerprint: r.SourceIdentity.ManifestFingerprint,
		Files:               append([]VerifiedSourceFile(nil), r.SourceIdentity.Files...),
	}
	return cloned, nil
}

// Clone returns a detached result whose release and diagnostics can be mutated
// by the caller without affecting module-owned state.
func (r PrepareResult) Clone() (PrepareResult, error) {
	cloned, err := clonePreparedValue(r)
	if err != nil {
		return PrepareResult{}, err
	}
	cloned.Release, err = r.Release.Clone()
	if err != nil {
		return PrepareResult{}, err
	}
	return cloned, nil
}

func clonePreparedValue[T any](value T) (T, error) {
	var cloned T
	payload, err := json.Marshal(value)
	if err != nil {
		return cloned, fmt.Errorf("clone prepared value: marshal: %w", err)
	}
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return cloned, fmt.Errorf("clone prepared value: unmarshal: %w", err)
	}
	return cloned, nil
}

// NormalizeCanonicalCategory maps supported legacy/user labels to a canonical
// movie, TV, or explicit unknown value.
func NormalizeCanonicalCategory(value string) (CanonicalCategory, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "unknown":
		return CanonicalCategoryUnknown, nil
	case "movie", "film":
		return CanonicalCategoryMovie, nil
	case "tv", "television", "series", "episode":
		return CanonicalCategoryTV, nil
	default:
		return CanonicalCategoryUnknown, errors.New("unsupported canonical category")
	}
}
