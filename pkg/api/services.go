// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type ServiceSet struct {
	// Metadata is an internal preparation collector override. Core validates the
	// private contract before use; no mutable preparation type is exported here.
	Metadata   any
	Trackers   TrackerService
	Torrents   TorrentService
	Clients    ClientService
	Filesystem FilesystemService
	Dupes      ProjectionDupeService
	// TrackerAuth validates tracker readiness at the shared upload-preflight boundary.
	TrackerAuth TrackerAuthService
	Screenshots ScreenshotService
	// DVDMenus handles automatic capture and persisted disc-menu lifecycle operations.
	DVDMenus DVDMenuService
	Images   ImageHostingService
}

type TrackerService interface {
	Upload(ctx context.Context, subject UploadSubject) (UploadSummary, error)
	BuildPreparation(ctx context.Context, subject DescriptionSubject, trackers []string) (PreparationPreview, error)
	BuildUploadDryRun(ctx context.Context, subject UploadSubject, trackers []string) ([]TrackerDryRunEntry, error)
}

type TorrentService interface {
	Create(ctx context.Context, subject TorrentSubject) (TorrentResult, error)
}

// ErrNoClientInjectionDestination reports that selection resolved no enabled
// clients. Explicit dry runs must not retain a successful injection receipt.
var ErrNoClientInjectionDestination = errors.New("api: no enabled client injection destination")

// ErrClientInjectionArtifactChanged means the admitted local torrent can no longer be read unchanged.
var ErrClientInjectionArtifactChanged = errors.New("api: admitted client injection torrent is unavailable or changed")

type ClientService interface {
	// InjectionDestinationFingerprint identifies the effective selected clients
	// without performing client I/O. Only the digest may enter workflow receipts;
	// resolved client configuration can contain credentials and private endpoints.
	// ErrNoClientInjectionDestination distinguishes an empty or disabled selection.
	InjectionDestinationFingerprint(subject ClientSubject, torrent TorrentResult) (WorkflowFingerprint, error)
	Inject(ctx context.Context, subject ClientSubject, torrent TorrentResult) error
	SearchPathedTorrents(ctx context.Context, subject ClientSubject) (ClientSearchResult, error)
}

type FilesystemService interface {
	ValidatePaths(ctx context.Context, paths []string) ([]string, error)
}

// ProjectionDupeCheckOptions controls projection-bound duplicate execution.
type ProjectionDupeCheckOptions struct {
	// SkipRemote limits evaluation to local/client evidence when true.
	SkipRemote bool
	// Diagnostic permits independent searches after policy failures without waiving them.
	Diagnostic bool
}

// DupeAssessmentEvidence is private retained duplicate authority. Public
// workflow state receives only sanitized candidate projections.
type DupeAssessmentEvidence interface {
	Apply(*DuplicateSubject)
	MarshalBinary() ([]byte, error)
}

// ProjectionDupeService checks one exact tracker projection set and returns
// private retained evidence separately from its safe public summary.
type ProjectionDupeService interface {
	CheckProjectionSet(
		context.Context,
		DuplicateSubject,
		TrackerReleaseProjectionSet,
		ProjectionDupeCheckOptions,
	) (DupeCheckSummary, DupeAssessmentEvidence, error)
}

// DuplicateSubject is the duplicate module's source-scoped read model. It
// contains only facts, instructions, and prior workflow outcomes that affect
// duplicate search or authorization.
type DuplicateSubject struct {
	EffectiveMetadata    EffectiveMetadata
	SourcePath           string
	SourceSize           int64
	VideoPath            string
	FileList             []string
	Filename             string
	SceneName            string
	ReleaseName          string
	Release              ReleaseInfo
	ReleaseNameOverrides ReleaseNameOverrides
	Identity             ExternalIdentity
	ProviderMetadata     SourceScopedMetadata
	TrackerIDs           map[string]string
	DiscType             string
	Disc                 DiscFacts
	Type                 string
	Source               string
	Tag                  string
	HDR                  string
	HDRFacts             HDRFacts
	UHD                  string
	VideoEncode          string
	VideoCodec           string
	HasEncodeSettings    bool
	EpisodeCoverage      EpisodeCoverage
	SeasonInt            int
	EpisodeInt           int
	SeasonStr            string
	EpisodeStr           string
	DailyEpisodeDate     string
	TVPack               bool
	Anime                bool
	MatchedTrackers      []string
	TrackerRuleFailures  map[string][]RuleFailure
	BlockedTrackers      map[string][]TrackerBlockReason
	CrossSeedTorrents    []UploadedTorrent
	// Projection is the exact safe tracker-local interpretation used for this search.
	Projection *TrackerReleaseProjection
}

// CanonicalSeasonEpisode returns the prepared TV season and episode.
func (s DuplicateSubject) CanonicalSeasonEpisode() (int, int) {
	return s.SeasonInt, s.EpisodeInt
}

// TrackerAuthService exposes the batch auth operations needed by shared upload
// preflight. Interactive auth changes remain outside release workflows.
type TrackerAuthService interface {
	// Capabilities returns the configured trackers whose auth workflows the
	// service can classify.
	Capabilities(ctx context.Context) ([]TrackerAuthCapability, error)
	// ValidateMany returns one status per tracker in input order. An error means
	// the batch has no usable status result.
	ValidateMany(ctx context.Context, trackerIDs []string) ([]TrackerAuthStatus, error)
}

type ScreenshotService interface {
	Plan(ctx context.Context, subject ScreenshotSubject, count int) (ScreenshotPlan, error)
	Capture(ctx context.Context, subject ScreenshotSubject, selections []ScreenshotSelection, purpose ScreenshotPurpose) (ScreenshotResult, error)
	PreviewFrame(ctx context.Context, subject ScreenshotSubject, discID string, timestampSeconds float64) (ScreenshotPreview, error)
	Delete(ctx context.Context, subject ScreenshotSubject, imagePath string) error
	SaveFinalSelections(ctx context.Context, subject ScreenshotSubject, images []ScreenshotImage) error
}

// DVDMenuService captures and manages persisted menu images for prepared DVD metadata.
type DVDMenuService interface {
	// Capture replaces automatic captures up to maxItems while preserving manual menus.
	Capture(ctx context.Context, subject DVDMenuSubject, maxItems int) (DVDMenuCaptureResult, error)
	// List returns persisted manual and automatic menu images in selection order.
	List(ctx context.Context, subject DVDMenuSubject) ([]ScreenshotImage, error)
	// Delete removes one managed menu image and its local repository references.
	Delete(ctx context.Context, subject DVDMenuSubject, imagePath string) error
	// Capability reports path-free engine and FFmpeg dvdvideo support.
	Capability(ctx context.Context) (DVDMenuEngineInfo, error)
}

type ImageHostingService interface {
	ListCandidates(ctx context.Context, subject ImageHostingSubject) ([]ScreenshotImage, error)
	Upload(ctx context.Context, subject ImageHostingSubject, host string, usageScope string, images []ScreenshotImage) ([]UploadedImageLink, error)
}

// DiscReportResource contains one selected BDMV report and its private artifacts.
type DiscReportResource struct {
	Playlist        PlaylistInfo
	Summary         string
	ExtSummary      string
	FullSummary     string
	SummaryPath     string
	ExtSummaryPath  string
	FullSummaryPath string
}

// DiscEvidenceResource contains preparation-private evidence for one ordered disc.
type DiscEvidenceResource struct {
	ID                  string
	Name                string
	Type                string
	Root                string
	SelectedPlaylists   []PlaylistInfo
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

type TrackerBlockReason string

const (
	TrackerBlockReasonDupe  TrackerBlockReason = "dupe"
	TrackerBlockReasonClaim TrackerBlockReason = "claim"
	TrackerBlockReasonAudio TrackerBlockReason = "audio"
)

// ExactMediaAssets is one authoritative workflow-owned media revision.
// Screenshots, comparisons, DVD menus, and audio analysis are independent channels, as are
// their hosted variants. Audio tracks, uploads, and host choices require an
// AudioAnalysis reference to the exact revision used for a description.
type ExactMediaAssets struct {
	// ImageHostUploadSkipped preserves the workflow's explicit upload opt-out.
	// Compatible cached links remain usable, but missing variants must not trigger uploads.
	ImageHostUploadSkipped bool
	// Comparisons keeps reviewed rows separate from ordinary screenshots. Map
	// keys are the retained cell artifact identities, not slice positions.
	Comparisons       *ComparisonPlan
	ComparisonImages  map[PublicResourceID]ScreenshotImage
	ComparisonUploads map[PublicResourceID][]UploadedImageLink
	HDRAnalysis       *HDRAnalysisRef
	HDRPlots          []HDRDescriptionPlot
	HDRStats          []HDRDescriptionStats
	HDRUploads        []UploadedImageLink
	HDRUploadHosts    map[string]string
	Screenshots       []ScreenshotImage
	DVDMenus          []DVDMenuCaptureImage
	ScreenshotUploads []UploadedImageLink
	DVDMenuUploads    []UploadedImageLink
	AudioAnalysis     *AudioAnalysisRef
	AudioTracks       []AudioDescriptionTrack
	AudioUploads      []UploadedImageLink
	AudioUploadHosts  map[string]string
}

type HDRDescriptionPlot struct {
	GenerationComplete     bool
	AudioTrackID           string
	MeasurementFingerprint string
	RenderFingerprint      string
	ArtifactID             PublicResourceID
	Format                 HDRNativeFormat
	Kind                   HDRArtifactKind
	TargetID               string
	Label                  string
	Image                  ScreenshotImage
}

// HDRDescriptionStats carries one track's text owned by the exact HDR analysis.
type HDRDescriptionStats struct {
	AudioTrackID           string
	MeasurementFingerprint string
	RenderFingerprint      string
	ArtifactID             PublicResourceID
	TargetID               string
	Label                  string
	Text                   string
}

// AudioDescriptionTrack is a separate description channel for hosted analysis
// graphs and the textual statistics of one source audio track.
type AudioDescriptionTrack struct {
	Ordinal int
	Images  []ScreenshotImage
	Stats   string
}

// Clone returns a detached exact-media bundle while preserving nil slices.
// It retains the hosting opt-out and returns nil for a nil receiver.
func (a *ExactMediaAssets) Clone() *ExactMediaAssets {
	if a == nil {
		return nil
	}
	cloned := &ExactMediaAssets{
		ImageHostUploadSkipped: a.ImageHostUploadSkipped,
		Comparisons:            cloneTrackerValidationValue(a.Comparisons),
		ComparisonImages:       cloneTrackerValidationValue(a.ComparisonImages),
		HDRPlots:               cloneOptionalSlice(a.HDRPlots),
		HDRStats:               cloneOptionalSlice(a.HDRStats),
		HDRUploads:             cloneOptionalSlice(a.HDRUploads),
		HDRUploadHosts:         maps.Clone(a.HDRUploadHosts),
		Screenshots:            cloneOptionalSlice(a.Screenshots),
		DVDMenus:               cloneOptionalSlice(a.DVDMenus),
		ScreenshotUploads:      cloneOptionalSlice(a.ScreenshotUploads),
		DVDMenuUploads:         cloneOptionalSlice(a.DVDMenuUploads),
		AudioTracks:            cloneOptionalSlice(a.AudioTracks),
		AudioUploads:           cloneOptionalSlice(a.AudioUploads),
		AudioUploadHosts:       maps.Clone(a.AudioUploadHosts),
	}
	if a.ComparisonUploads != nil {
		cloned.ComparisonUploads = make(map[PublicResourceID][]UploadedImageLink, len(a.ComparisonUploads))
		for id, uploads := range a.ComparisonUploads {
			cloned.ComparisonUploads[id] = cloneOptionalSlice(uploads)
		}
	}
	if a.HDRAnalysis != nil {
		ref := *a.HDRAnalysis
		cloned.HDRAnalysis = &ref
	}
	if a.AudioAnalysis != nil {
		ref := *a.AudioAnalysis
		cloned.AudioAnalysis = &ref
	}
	for index := range cloned.AudioTracks {
		cloned.AudioTracks[index].Images = cloneOptionalSlice(a.AudioTracks[index].Images)
	}
	return cloned
}

// Validate enforces media channel boundaries and retained image/upload identity.
func (a *ExactMediaAssets) Validate() error {
	if a == nil {
		return nil
	}
	screenshotPaths := make(map[string]struct{}, len(a.Screenshots))
	for _, image := range a.Screenshots {
		if image.Purpose != ScreenshotPurposeFinal {
			return fmt.Errorf("exact media screenshot has invalid purpose %q", image.Purpose)
		}
		if imagePath := strings.TrimSpace(image.Path); imagePath != "" {
			screenshotPaths[imagePath] = struct{}{}
		}
	}
	menuPaths := make(map[string]struct{}, len(a.DVDMenus))
	for _, menu := range a.DVDMenus {
		if menu.Purpose != ScreenshotPurposeMenu {
			return fmt.Errorf("exact media DVD menu has invalid purpose %q", menu.Purpose)
		}
		if imagePath := strings.TrimSpace(menu.Path); imagePath != "" {
			menuPaths[imagePath] = struct{}{}
		}
	}
	if err := validateExactMediaUploads("screenshot", a.ScreenshotUploads, screenshotPaths); err != nil {
		return err
	}
	if err := validateExactMediaUploads("DVD menu", a.DVDMenuUploads, menuPaths); err != nil {
		return err
	}
	if a.AudioAnalysis == nil && (len(a.AudioTracks) > 0 || len(a.AudioUploads) > 0 || len(a.AudioUploadHosts) > 0) {
		return errors.New("exact media audio analysis reference is required")
	}
	if a.AudioAnalysis != nil && (a.AudioAnalysis.ID == "" || a.AudioAnalysis.Revision == 0) {
		return errors.New("exact media audio analysis reference is invalid")
	}
	audioPaths := make(map[string]struct{})
	ordinals := make(map[int]struct{}, len(a.AudioTracks))
	for _, track := range a.AudioTracks {
		if track.Ordinal < 1 {
			return errors.New("exact media audio track ordinal is invalid")
		}
		if _, duplicate := ordinals[track.Ordinal]; duplicate {
			return errors.New("exact media audio track ordinal is duplicated")
		}
		ordinals[track.Ordinal] = struct{}{}
		for _, image := range track.Images {
			if image.Purpose != ScreenshotPurposeAudioAnalysis || strings.TrimSpace(image.Path) == "" {
				return errors.New("exact media audio image has invalid purpose or path")
			}
			audioPaths[strings.TrimSpace(image.Path)] = struct{}{}
		}
	}
	for _, upload := range a.AudioUploads {
		if upload.Purpose != ScreenshotPurposeAudioAnalysis {
			return fmt.Errorf("exact media audio upload has invalid purpose %q", upload.Purpose)
		}
	}
	for tracker, host := range a.AudioUploadHosts {
		if strings.TrimSpace(tracker) == "" || strings.TrimSpace(host) == "" {
			return errors.New("exact media audio upload host mapping is invalid")
		}
	}
	if err := validateExactMediaUploads("audio analysis", a.AudioUploads, audioPaths); err != nil {
		return err
	}
	if err := a.validateComparisonAssets(); err != nil {
		return err
	}
	return a.validateHDRAssets()
}

func (a *ExactMediaAssets) validateComparisonAssets() error {
	if a.Comparisons == nil {
		if len(a.ComparisonImages) != 0 || len(a.ComparisonUploads) != 0 {
			return errors.New("exact media comparison images require their reviewed row mapping")
		}
		return nil
	}
	for id, image := range a.ComparisonImages {
		if id == "" || image.Purpose != ScreenshotPurposeComparison || strings.TrimSpace(image.Path) == "" {
			return errors.New("exact media comparison image has invalid identity, purpose or path")
		}
	}
	for _, row := range a.Comparisons.Rows {
		if row.Excluded {
			continue
		}
		for _, cell := range row.Cells {
			image, exists := a.ComparisonImages[cell.ArtifactID]
			if !exists || image.ContentSHA256 == "" || image.ContentSHA256 != cell.ContentSHA256 {
				return errors.New("exact media comparison cell does not match its retained image")
			}
		}
	}
	for id, uploads := range a.ComparisonUploads {
		image, exists := a.ComparisonImages[id]
		for _, upload := range uploads {
			if !exists || upload.Purpose != ScreenshotPurposeComparison || upload.ImagePath != image.Path ||
				upload.ContentSHA256 == "" || upload.ContentSHA256 != image.ContentSHA256 {
				return errors.New("exact media comparison upload does not match its retained cell")
			}
		}
	}
	return nil
}

func validateExactMediaUploads(channel string, uploads []UploadedImageLink, allowedPaths map[string]struct{}) error {
	for _, upload := range uploads {
		imagePath := strings.TrimSpace(upload.ImagePath)
		if imagePath == "" {
			return fmt.Errorf("exact media %s upload path is required", channel)
		}
		if _, ok := allowedPaths[imagePath]; !ok {
			return fmt.Errorf("exact media %s upload does not match its source channel", channel)
		}
	}
	return nil
}

// TrackerSubject is the tracker module's operation-owned source, resource,
// instruction, and prerequisite view. It excludes preparation diagnostics,
// resolver evidence, cache freshness, and client-search implementation state.
type UploadSubject struct {
	// ModifiedReleaseDecision is server-owned, exact-generation workflow authority.
	ModifiedReleaseDecision *bool `json:"-"`
	// SuppressImportedScreenshotReferences is operation-owned selection policy, never canonical metadata.
	SuppressImportedScreenshotReferences map[string]bool `json:"-"`

	// TrackerDuplicateReviewCandidates is server-owned, fresh assessment context for comparison questions.
	// It is never populated from public upload input or canonical prepared facts.
	TrackerDuplicateReviewCandidates map[string][]DupeMatchProjection `json:"-"`

	// TrackerHDRArtifacts retains server-owned selected image associations from the exact description snapshot.
	TrackerHDRArtifacts map[string][]HDRArtifactEvidence `json:"-"`

	VideoEncoder               string
	MediaFileFacts             MediaFileFacts
	StaffUploadTokens          map[string]StaffUploadToken `json:"-"`
	TrackerTitleSearchEvidence map[string]TrackerTitleSearchEvidence
	LanguageFacts              LanguageFacts
	// SourceIdentity is private verified source evidence used to derive exact
	// submission and media reuse identities. It must not enter transport JSON.
	SourceIdentity SourceContentIdentity `json:"-"`
	// SourceManifest retains the verified local state for final consumption checks.
	SourceManifest SourceManifest `json:"-"`
	// SubmissionContentIdentity is finalized from the exact torrent inclusion
	// scope and freshly verified local bytes before tracker submission.
	SubmissionContentIdentity  SubmissionContentIdentity `json:"-"`
	EffectiveMetadata          EffectiveMetadata
	ManualLanguages            ManualLanguageFacts
	HardcodedSubs              bool
	HardcodedSubtitleLanguages []string
	HardcodedSubtitleCoverage  []SubtitleLanguageCoverage
	MediaBinding               PreparedMediaBinding
	SourcePath                 string
	Paths                      []string
	DiscType                   string
	VideoPath                  string
	FileList                   []string
	PackageInventory           PackageInventory
	// KeepFolder retains the supplied root around one selected movie or episode video.
	KeepFolder          bool
	SourceSize          int64
	MediaInfoJSONPath   string
	MediaInfoTextPath   string
	DVDVOBMediaInfoText string
	Scene               bool
	SceneName           string
	SceneNFOPath        string
	SceneRenamed        bool
	SceneRenamedReason  string
	DescriptionGroups   []DescriptionBuilderGroup
	// DescriptionGroupsFinal distinguishes retained description output from
	// pre-description subjects whose content may still be generated.
	DescriptionGroupsFinal bool
	Trackers               []string
	Options                UploadOptions
	TrackersRemove         []string
	MatchedTrackers        []string
	Tag                    string
	Release                ReleaseInfo
	DescriptionOverride    string
	TrackerConfigOverrides TrackerConfigOverrides
	TrackerSiteOverrides   TrackerSiteOverrides
	ImageHostOverrides     ImageHostOverrides
	DescriptionTemplate    string
	PersonalRelease        bool
	// PersonalReleaseOverride retains an explicit per-upload choice so tracker
	// group defaults can distinguish Auto from an explicit true or false value.
	PersonalReleaseOverride *bool
	// Internal is assigned on the tracker-local copy by group policy.
	Internal          bool `json:"-"`
	InfoHash          string
	TrackerIDs        map[string]string
	TrackerData       []TrackerMetadata
	CrossSeedTorrents []UploadedTorrent
	ClientTorrentPath string
	// ClientTorrentCandidates are captured alternatives, each bound to its infohash.
	ClientTorrentCandidates []ClientTorrentCandidate `json:"-"`
	// ClientSearchPolicy retains the private discovery choice for a later policy-driven search.
	ClientSearchPolicy ClientSearchPolicy `json:"-"`
	// ClientSearchPerformed allows further client search only if preparation searched.
	ClientSearchPerformed bool `json:"-"`
	// ClientTorrentDataVerified reports that ClientTorrentPath and InfoHash came
	// from a complete client record bound to the prepared source path.
	ClientTorrentDataVerified bool
	TorrentPath               string
	// TrackerTorrentArtifacts binds each selected tracker to its validated base.
	// These private paths never replace registered post-upload artifacts.
	TrackerTorrentArtifacts map[string]TorrentArtifact `json:"-"`
	ArrReleaseGroup         string
	ReleaseNameOverrides    ReleaseNameOverrides
	NamePresentation        ReleaseNamePresentation
	// GeneratedName is the exact prepared generation's structured automatic name.
	GeneratedName               *ReleaseNameDocument
	TrackerQuestionnaireAnswers map[string]map[string]string
	SeasonInt                   int
	EpisodeInt                  int
	MultipleEpisodes            bool
	EpisodeCoverage             EpisodeCoverage
	SeasonFinale                SeasonFinaleEvidence
	SeasonStr                   string
	EpisodeStr                  string
	TVDBAiredDate               string
	TVDBAirsTime                string
	TVDBAirsTimezone            string
	TVPack                      bool
	DailyEpisodeDate            string
	AnimeKnown                  bool
	Anime                       bool
	EpisodeTitle                string
	EpisodeOverview             string
	SelectedBDMVPlaylists       []PlaylistInfo
	Identity                    ExternalIdentity
	ProviderMetadata            SourceScopedMetadata
	Disc                        DiscFacts
	Discs                       []DiscEvidenceResource
	AudioLanguages              []string
	SubtitleLanguages           []string
	Container                   string
	Audio                       string
	Channels                    string
	HasCommentary               bool
	Is3D                        string
	Source                      string
	Type                        string
	UHD                         string
	HDR                         string
	HDRFacts                    HDRFacts
	Distributor                 string
	Region                      string
	VideoCodec                  string
	VideoEncode                 string
	HasEncodeSettings           bool
	BitDepth                    string
	ReleaseFeatures             []ReleaseFeature
	// EditionDisplay preserves previously rendered automatic annotation wording for display only.
	// Never use it for edition identity, validation mappings, or duplicate comparison.
	EditionDisplay   []EditionDisplayPart
	EditionSet       string
	Cut              string
	Presentation     string
	Edition          string
	Repack           string
	WebDV            bool
	Assessments      ReleaseAssessments
	StreamOptimized  int
	Service          string
	ServiceLongName  string
	Filename         string
	ReleaseName      string
	ReleaseNameNoTag string
	ReleaseNameClean string
	// AlternateTitle is the finalized alternate from this subject's prepared naming facts.
	// It may include an "AKA " prefix.
	// Empty means no alternate was selected; NamePresentation controls omission.
	AlternateTitle string
	// GeneratedReleaseNames contains canonical structural alternatives. Empty
	// variants mean ReleaseName must remain exact.
	GeneratedReleaseNames GeneratedReleaseNameVariants
	BlockedTrackers       map[string][]TrackerBlockReason
	TrackerRuleFailures   map[string][]RuleFailure
	// RehashedTrackers identifies uploads whose selected base torrent required
	// regeneration so tracker execution can queue them after reusable artifacts.
	RehashedTrackers []string
	// ExactMedia, when non-nil, constrains description/image preparation to the
	// retained workflow-owned revision instead of repository discovery.
	ExactMedia *ExactMediaAssets
}

// NewImageHostingSubject projects upload state into the image-hosting
// operation's prepared-media identity and display model.
func NewImageHostingSubject(subject UploadSubject) ImageHostingSubject {
	galleryName := ""
	for _, candidate := range []string{
		subject.ReleaseName,
		subject.ReleaseNameNoTag,
		subject.Release.Title,
		subject.Filename,
		filepath.Base(subject.SourcePath),
	} {
		if trimmed := strings.TrimSpace(candidate); trimmed != "" {
			galleryName = trimmed
			break
		}
	}
	discs := make([]ImageHostingDiscSubject, 0, len(subject.Discs))
	for _, disc := range subject.Discs {
		discs = append(discs, ImageHostingDiscSubject{ID: disc.ID, Name: disc.Name})
	}
	return ImageHostingSubject{
		MediaBinding: subject.MediaBinding,
		SourcePath:   subject.SourcePath,
		GalleryName:  galleryName,
		Discs:        discs,
	}
}

// RuleSubject contains only stable facts used by generic and tracker-specific
// eligibility rules.
type RuleSubject struct {
	Internal         bool
	PackageInventory PackageInventory
	// CheckSourceFolder includes the retained folder in modified-release checks.
	CheckSourceFolder          bool
	MediaFileFacts             MediaFileFacts
	TitleSearchEvidence        TrackerTitleSearchEvidence
	LanguageFacts              LanguageFacts
	EffectiveMetadata          EffectiveMetadata
	ManualLanguages            ManualLanguageFacts
	HardcodedSubs              bool
	HardcodedSubtitleLanguages []string
	HardcodedSubtitleCoverage  []SubtitleLanguageCoverage
	SourcePath                 string
	VideoPath                  string
	FileList                   []string
	DiscType                   string
	Scene                      bool
	SceneNFOPath               string
	SceneRenamed               bool
	SceneRenamedReason         string
	PersonalRelease            bool
	Release                    ReleaseInfo
	ReleaseName                string
	ReleaseNameNoTag           string
	Tag                        string
	Identity                   ExternalIdentity
	ProviderMetadata           SourceScopedMetadata
	AudioLanguages             []string
	SubtitleLanguages          []string
	SeasonInt                  int
	EpisodeInt                 int
	MultipleEpisodes           bool
	EpisodeCoverage            EpisodeCoverage
	SeasonFinale               SeasonFinaleEvidence
	EvaluatedAt                time.Time
	TVPack                     bool
	Type                       string
	Source                     string
	Container                  string
	BitDepth                   string
	VideoCodec                 string
	VideoEncode                string
	HDR                        string
	Region                     string
	WebDV                      bool
	Anime                      bool
	Assessments                ReleaseAssessments
	DescriptionOverride        string
	Disc                       DiscFacts
	MediaInfoJSONReady         bool
	MediaInfoTextReady         bool
	DVDVOBMediaInfoReady       bool
}

// PackageFileKind classifies a known package entry without applying
// tracker-specific policy.
type PackageFileKind string

const (
	PackageFileKindMedia            PackageFileKind = "media"
	PackageFileKindArchive          PackageFileKind = "archive"
	PackageFileKindExternalSubtitle PackageFileKind = "external_subtitle"
	PackageFileKindSample           PackageFileKind = "sample"
	PackageFileKindProof            PackageFileKind = "proof"
	PackageFileKindNFO              PackageFileKind = "nfo"
	PackageFileKindChecksum         PackageFileKind = "checksum"
	PackageFileKindImage            PackageFileKind = "image"
	PackageFileKindText             PackageFileKind = "text"
	PackageFileKindExecutable       PackageFileKind = "executable"
	PackageFileKindOther            PackageFileKind = "other"
)

// SeasonEpisodeFacts records locally detected episode numbers for one season.
type SeasonEpisodeFacts struct {
	Season   int
	Episodes []int
}

// PackageInventory records the files selected by the torrent inclusion policy.
// Complete means enumeration succeeded, independently of episode or media coverage.
// Files are host paths; a filtered media list alone is not complete evidence.
// Scope preserves the effective torrent layout, including single-file collapse.
// Empty Files are omitted from JSON.
type PackageInventory struct {
	Status MetadataEvidenceStatus
	Scope  SubmissionContentScope
	Files  []string `json:",omitempty"`
}

// Clone detaches the inventory's file paths from the prepared generation.
func (i PackageInventory) Clone() PackageInventory {
	i.Files = slices.Clone(i.Files)
	return i
}

// PackageFacts contains source-layout facts derived without filesystem I/O.
// Status follows the authoritative inventory, or remains partial for a bare file list.
type PackageFacts struct {
	Status                    MetadataEvidenceStatus
	Scope                     SubmissionContentScope
	KnownFileCount            int
	MediaFileCount            int
	MediaFileNames            []string
	ArchiveFileCount          int
	ExternalSubtitleFileCount int
	ExternalFileCount         int
	NestedFileCount           int
	Extensions                []string
	DetectedSeasons           []int
	DetectedEpisodes          []SeasonEpisodeFacts
	ExtraKinds                []PackageFileKind
	SingleFileFolder          bool
}

// VideoRateControl identifies a mode explicitly reported by the video encoder.
// The zero value includes missing, unsupported and contradictory evidence.
type VideoRateControl string

const (
	VideoRateControlCRF          VideoRateControl = "crf"
	VideoRateControlTwoPassVBR   VideoRateControl = "two_pass_vbr"   // #nosec G101 -- public encoder rate-control enum, not a credential.
	VideoRateControlMultiPassVBR VideoRateControl = "multi_pass_vbr" // #nosec G101 -- public encoder rate-control enum, not a credential.
	VideoRateControlABR          VideoRateControl = "abr"
	VideoRateControlCBR          VideoRateControl = "cbr"
	VideoRateControlCQP          VideoRateControl = "cqp"
)

// MediaFileFact contains normalized technical and language facts for one
// media file. Empty values and zero track counts mean unknown.
type MediaFileFact struct {
	RateControl         VideoRateControl
	ResourceID          string
	HasEncodeSettings   bool
	EncodeSettingsKnown bool
	VideoEncoder        string
	HDRFacts            HDRFacts
	// Complete with an empty language list records inspected track absence;
	// partial or unavailable must never be interpreted as absence.
	AudioStatus       MetadataEvidenceStatus
	SubtitleStatus    MetadataEvidenceStatus
	FileName          string
	Primary           bool
	Container         string
	Source            string
	Resolution        string
	VideoCodec        string
	VideoEncode       string
	BitDepth          string
	VideoTrackCount   int
	AudioLanguages    []string
	SubtitleLanguages []string
	// Bitrate reporting is inspected against the per-resource MediaInfo text.
	BitrateReportStatus    MetadataEvidenceStatus `json:",omitempty"`
	MissingBitrateCount    int                    `json:",omitempty"`
	UnverifiedBitrateCount int                    `json:",omitempty"`
}

// MediaFileFacts contains all media facts available to shared validation.
// TechnicalStatus and LanguageStatus describe their respective projections.
type MediaFileFacts struct {
	Status            MetadataEvidenceStatus
	TechnicalStatus   MetadataEvidenceStatus
	LanguageStatus    MetadataEvidenceStatus
	ExpectedFileCount int
	OriginalLanguage  string
	Files             []MediaFileFact
}

// Clone detaches per-file language lists from their prepared generation.
func (f MediaFileFacts) Clone() MediaFileFacts {
	f.Files = slices.Clone(f.Files)
	for i := range f.Files {
		f.Files[i].HDRFacts = cloneTrackerValidationValue(f.Files[i].HDRFacts)
		f.Files[i].AudioLanguages = slices.Clone(f.Files[i].AudioLanguages)
		f.Files[i].SubtitleLanguages = slices.Clone(f.Files[i].SubtitleLanguages)
	}
	return f
}

// AssetEvidence records exact readiness for one prepared asset channel.
type AssetEvidence struct {
	// LosslessCount and InspectedFormatCount describe decoded image bytes.
	LosslessCount        int
	InspectedFormatCount int
	Status               MetadataEvidenceStatus
	Ready                bool
	Count                int
}

// HDRArtifactEvidence identifies a selected, source-bound analysis image without local paths.
// Hosted URLs establish description inclusion, not the quality of the underlying evidence.
type HDRArtifactEvidence struct {
	// GenerationComplete records completed extraction/measurement, never a quality verdict.
	GenerationComplete     bool             `json:"generationComplete"`
	Analysis               HDRAnalysisRef   `json:"analysis"`
	ArtifactID             PublicResourceID `json:"artifactId"`
	Kind                   HDRArtifactKind  `json:"kind"`
	TargetID               string           `json:"targetId"`
	MeasurementFingerprint string           `json:"measurementFingerprint,omitempty"`
	RenderFingerprint      string           `json:"renderFingerprint,omitempty"`
	ImageURLs              []string         `json:"imageUrls,omitempty"`
}

// ScreenshotReference binds a prepared image to its hosted representations.
// ID identifies a distinct selected image without exposing its materialized path.
type ScreenshotReference struct {
	ID     WorkflowFingerprint
	RawURL string
	ImgURL string
	WebURL string
}

// AssetFacts contains prepared-resource readiness without exposing local paths.
type AssetFacts struct {
	// ScreenshotFingerprint binds selected images and tracker-usable hosted variants.
	ScreenshotFingerprint WorkflowFingerprint
	ScreenshotReferences  []ScreenshotReference
	HDRArtifacts          []HDRArtifactEvidence
	EvidenceFingerprint   WorkflowFingerprint
	Status                MetadataEvidenceStatus
	MediaInfoJSON         AssetEvidence
	MediaInfoText         AssetEvidence
	DVDVOBMediaInfo       AssetEvidence
	BDInfo                AssetEvidence
	NFO                   AssetEvidence
	Screenshots           AssetEvidence
	HostedScreenshots     AssetEvidence
	DVDMenus              AssetEvidence
	HostedDVDMenus        AssetEvidence
}

// AvailabilityFacts contains provider-entry evidence available to validation.
// The aggregate status remains partial because the current contract does not
// declare the complete provider lookup scope.
type AvailabilityFacts struct {
	// Status describes the completeness of Providers as a set, not the result
	// of any one provider lookup.
	Status    MetadataEvidenceStatus
	Providers []ProviderAvailabilityEvidence
}

// ProvenanceFacts records source/generation authority for identity and provider
// metadata consumed by validation.
type ProvenanceFacts struct {
	Status             MetadataEvidenceStatus
	IdentitySourcePath string
	IdentityGeneration PreparedGeneration
	MetadataSourcePath string
	MetadataGeneration PreparedGeneration
	Identity           IdentityProvenanceSet
}

// TrackerValidationSubject contains only immutable canonical facts, projected
// tracker answers, and prepared-resource readiness used by side-effect-free
// pre-duplicate validation.
type TrackerValidationSubject struct {
	// Internal is the resolved status for this tracker, independent of PersonalRelease.
	Internal bool
	// APIUpload selects API payload constructibility without carrying credentials.
	APIUpload bool
	// HasAPIKey reports configured key presence without carrying the key.
	HasAPIKey bool
	// CheckSourceFolder includes the retained folder in modified-release checks.
	CheckSourceFolder bool
	// ImportedScreenshotEvidence contains only exact-generation accepted references.
	ImportedScreenshotEvidence *ImportedScreenshotEvidence `json:",omitempty"`
	// FinalizedUploadName is the resolved tracker-local name, separate from canonical naming facts.
	FinalizedUploadName        string
	VideoEncoder               string
	TitleSearchEvidence        TrackerTitleSearchEvidence
	LanguageFacts              LanguageFacts
	Tracker                    string
	EffectiveMetadata          EffectiveMetadata
	ManualLanguages            ManualLanguageFacts
	HardcodedSubs              bool
	HardcodedSubtitleLanguages []string
	HardcodedSubtitleCoverage  []SubtitleLanguageCoverage
	SourcePath                 string
	VideoPath                  string
	FileList                   []string
	SourceSize                 int64
	DiscType                   string
	Scene                      bool
	SceneNFOReady              bool
	SceneRenamed               bool
	SceneRenamedReason         string
	PersonalRelease            bool
	Release                    ReleaseInfo
	ReleaseName                string
	ReleaseNameNoTag           string
	Tag                        string
	Identity                   ExternalIdentity
	ProviderMetadata           SourceScopedMetadata
	AudioLanguages             []string
	SubtitleLanguages          []string
	SeasonInt                  int
	EpisodeInt                 int
	MultipleEpisodes           bool
	EpisodeCoverage            EpisodeCoverage
	SeasonFinale               SeasonFinaleEvidence
	EvaluatedAt                time.Time
	SeasonStr                  string
	EpisodeStr                 string
	TVPack                     bool
	DailyEpisodeDate           string
	AnimeKnown                 bool
	Anime                      bool
	EpisodeTitle               string
	EpisodeOverview            string
	Disc                       DiscFacts
	Type                       string
	Source                     string
	Container                  string
	Audio                      string
	Channels                   string
	HasCommentary              bool
	Is3D                       string
	BitDepth                   string
	VideoCodec                 string
	VideoEncode                string
	HasEncodeSettings          bool
	HDRFacts                   HDRFacts
	HDR                        string
	UHD                        string
	Distributor                string
	Region                     string
	ReleaseFeatures            []ReleaseFeature
	// EditionDisplay preserves previously rendered automatic annotation wording for display only.
	// Never use it for edition identity, validation mappings, or duplicate comparison.
	EditionDisplay         []EditionDisplayPart
	EditionSet             string
	Cut                    string
	Presentation           string
	Edition                string
	Repack                 string
	WebDV                  bool
	Service                string
	ServiceLongName        string
	StreamOptimized        int
	Assessments            ReleaseAssessments
	QuestionnaireAnswers   map[string]string
	TrackerConfigOverrides TrackerConfigOverrides
	TrackerSiteOverrides   TrackerSiteOverrides
	ReleaseNameOverrides   ReleaseNameOverrides
	// DescriptionOverride is the description selected for Tracker.
	DescriptionOverride string
	// DescriptionGroupsFinal distinguishes pending description work from final
	// evidence that required manual content is absent.
	DescriptionGroupsFinal      bool
	MediaInfoJSONReady          bool
	MediaInfoTextReady          bool
	DVDVOBMediaInfoReady        bool
	BDInfoReady                 bool
	PreparedResourceFingerprint string
	PackageFacts                PackageFacts
	MediaFileFacts              MediaFileFacts
	AssetFacts                  AssetFacts
	AvailabilityFacts           AvailabilityFacts
	ProvenanceFacts             ProvenanceFacts
}

// NewTrackerValidationSubject projects an upload subject into the detached
// pre-duplicate validation contract for one tracker.
func NewTrackerValidationSubject(subject UploadSubject, tracker string) TrackerValidationSubject {
	tracker = strings.ToUpper(strings.TrimSpace(tracker))
	answers := make(map[string]string)
	for configuredTracker, values := range subject.TrackerQuestionnaireAnswers {
		if !strings.EqualFold(strings.TrimSpace(configuredTracker), tracker) {
			continue
		}
		maps.Copy(answers, values)
		break
	}
	descriptionOverride, descriptionFinal := subject.TrackerDescriptionOverride(tracker)
	bdInfoEvidence := preparedBDInfoAssetEvidence(subject)
	dvdVOBMediaInfoEvidence := preparedDVDVOBMediaInfoAssetEvidence(subject)
	resourceFingerprint, _ := CanonicalWorkflowFingerprint(struct {
		MediaInfoJSON        bool
		MediaInfoText        bool
		DVDVOBMediaInfoReady bool
		DVDVOBMediaInfoCount int
		BDInfoReady          bool
		BDInfoCount          int
		SceneNFO             bool
	}{
		MediaInfoJSON:        strings.TrimSpace(subject.MediaInfoJSONPath) != "",
		MediaInfoText:        strings.TrimSpace(subject.MediaInfoTextPath) != "",
		DVDVOBMediaInfoReady: dvdVOBMediaInfoEvidence.Ready,
		DVDVOBMediaInfoCount: dvdVOBMediaInfoEvidence.Count,
		BDInfoReady:          bdInfoEvidence.Ready,
		BDInfoCount:          bdInfoEvidence.Count,
		SceneNFO:             strings.TrimSpace(subject.SceneNFOPath) != "",
	})
	packageFacts := deriveValidationPackageFacts(subject.SourcePath, subject.FileList, subject.PackageInventory)
	mediaFacts := deriveValidationMediaFileFacts(subject, packageFacts.MediaFileCount)
	assetFacts := deriveValidationAssetFacts(subject)
	assetFacts.HDRArtifacts = subject.HDRArtifactEvidence(tracker)
	assetFacts.ScreenshotFingerprint = validationScreenshotFingerprint(subject.ExactMedia, tracker)
	assetFacts.ScreenshotReferences = validationScreenshotReferences(subject.ExactMedia, tracker)
	if subject.ExactMedia != nil {
		count := CountDistinctScreenshotReferences(assetFacts.ScreenshotReferences, assetFacts.ScreenshotReferences)
		assetFacts.HostedScreenshots = completeAssetEvidence(count > 0, count)
	}
	availabilityFacts := deriveValidationAvailabilityFacts(subject.ProviderMetadata)
	provenanceFacts := deriveValidationProvenanceFacts(subject.Identity, subject.ProviderMetadata)
	return TrackerValidationSubject{
		CheckSourceFolder:           subject.Options.KeepFolder,
		ImportedScreenshotEvidence:  subject.CurrentImportedScreenshotEvidence(),
		TitleSearchEvidence:         subject.TrackerTitleSearchEvidence[tracker],
		Tracker:                     tracker,
		LanguageFacts:               subject.LanguageFacts.Clone(),
		EffectiveMetadata:           cloneTrackerValidationValue(subject.EffectiveMetadata),
		ManualLanguages:             cloneTrackerValidationValue(subject.ManualLanguages),
		HardcodedSubs:               subject.HardcodedSubs,
		HardcodedSubtitleLanguages:  slices.Clone(subject.HardcodedSubtitleLanguages),
		HardcodedSubtitleCoverage:   slices.Clone(subject.HardcodedSubtitleCoverage),
		SourcePath:                  subject.SourcePath,
		VideoPath:                   subject.VideoPath,
		FileList:                    validationPackageFiles(subject.FileList, subject.PackageInventory),
		SourceSize:                  subject.SourceSize,
		DiscType:                    subject.DiscType,
		Scene:                       subject.Scene,
		SceneNFOReady:               strings.TrimSpace(subject.SceneNFOPath) != "",
		SceneRenamed:                subject.SceneRenamed,
		SceneRenamedReason:          subject.SceneRenamedReason,
		PersonalRelease:             subject.PersonalRelease,
		Internal:                    subject.Internal,
		Release:                     cloneTrackerValidationValue(subject.Release),
		ReleaseName:                 subject.ReleaseName,
		ReleaseNameNoTag:            subject.ReleaseNameNoTag,
		Tag:                         subject.Tag,
		Identity:                    cloneTrackerValidationValue(subject.Identity),
		ProviderMetadata:            cloneTrackerValidationValue(subject.ProviderMetadata),
		AudioLanguages:              slices.Clone(subject.AudioLanguages),
		SubtitleLanguages:           slices.Clone(subject.SubtitleLanguages),
		SeasonInt:                   subject.SeasonInt,
		EpisodeInt:                  subject.EpisodeInt,
		MultipleEpisodes:            subject.MultipleEpisodes,
		EpisodeCoverage:             cloneTrackerValidationValue(subject.EpisodeCoverage),
		SeasonFinale:                subject.SeasonFinale,
		SeasonStr:                   subject.SeasonStr,
		EpisodeStr:                  subject.EpisodeStr,
		TVPack:                      subject.TVPack,
		DailyEpisodeDate:            subject.DailyEpisodeDate,
		AnimeKnown:                  subject.AnimeKnown,
		Anime:                       subject.Anime,
		EpisodeTitle:                subject.EpisodeTitle,
		EpisodeOverview:             subject.EpisodeOverview,
		Disc:                        cloneTrackerValidationValue(subject.Disc),
		Type:                        subject.Type,
		Source:                      subject.Source,
		Container:                   subject.Container,
		Audio:                       subject.Audio,
		Channels:                    subject.Channels,
		HasCommentary:               subject.HasCommentary,
		Is3D:                        subject.Is3D,
		BitDepth:                    subject.BitDepth,
		VideoCodec:                  subject.VideoCodec,
		VideoEncoder:                subject.VideoEncoder,
		VideoEncode:                 subject.VideoEncode,
		HasEncodeSettings:           subject.HasEncodeSettings,
		HDRFacts:                    cloneTrackerValidationValue(subject.HDRFacts),
		HDR:                         subject.HDR,
		UHD:                         subject.UHD,
		Distributor:                 subject.Distributor,
		Region:                      subject.Region,
		EditionSet:                  subject.EditionSet,
		Cut:                         subject.Cut,
		Presentation:                subject.Presentation,
		Edition:                     subject.Edition,
		ReleaseFeatures:             append([]ReleaseFeature(nil), subject.ReleaseFeatures...),
		EditionDisplay:              append([]EditionDisplayPart(nil), subject.EditionDisplay...),
		Repack:                      subject.Repack,
		WebDV:                       subject.WebDV,
		Service:                     subject.Service,
		ServiceLongName:             subject.ServiceLongName,
		StreamOptimized:             subject.StreamOptimized,
		Assessments:                 cloneTrackerValidationValue(subject.Assessments),
		QuestionnaireAnswers:        answers,
		TrackerConfigOverrides:      cloneTrackerValidationValue(subject.TrackerConfigOverrides),
		TrackerSiteOverrides:        cloneTrackerValidationValue(subject.TrackerSiteOverrides),
		ReleaseNameOverrides:        cloneTrackerValidationValue(subject.ReleaseNameOverrides),
		DescriptionOverride:         descriptionOverride,
		DescriptionGroupsFinal:      descriptionFinal,
		MediaInfoJSONReady:          strings.TrimSpace(subject.MediaInfoJSONPath) != "",
		MediaInfoTextReady:          strings.TrimSpace(subject.MediaInfoTextPath) != "",
		DVDVOBMediaInfoReady:        dvdVOBMediaInfoEvidence.Ready,
		BDInfoReady:                 bdInfoEvidence.Ready,
		PreparedResourceFingerprint: string(resourceFingerprint),
		PackageFacts:                packageFacts,
		MediaFileFacts:              mediaFacts,
		AssetFacts:                  assetFacts,
		AvailabilityFacts:           availabilityFacts,
		ProvenanceFacts:             provenanceFacts,
	}
}

// TrackerDescriptionOverride selects the editable group source and its finality
// before falling back to direct content, matching prepared upload selection.
func (s UploadSubject) TrackerDescriptionOverride(tracker string) (string, bool) {
	for _, group := range s.DescriptionGroups {
		matchesTracker := false
		for _, candidate := range group.Trackers {
			if strings.EqualFold(strings.TrimSpace(candidate), tracker) {
				matchesTracker = true
				break
			}
		}
		if !matchesTracker {
			continue
		}
		if description := strings.TrimSpace(group.Source()); description != "" || s.DescriptionGroupsFinal || group.Final {
			return description, s.DescriptionGroupsFinal || group.Final
		}
	}
	return strings.TrimSpace(s.DescriptionOverride), s.DescriptionGroupsFinal
}

func cloneTrackerValidationValue[T any](value T) T {
	cloned, err := clonePreparedValue(value)
	if err != nil {
		return value
	}
	return cloned
}

var (
	validationSeasonPattern  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])S(\d{2}|\d{4})(?:E|S\d|[^a-z0-9]|$)`)
	validationEpisodePattern = regexp.MustCompile(`(?i)E(\d{1,4})`)
	validationArchivePart    = regexp.MustCompile(`(?i)^\.r\d{2,3}$`)
)

var validationMediaExtensions = map[string]struct{}{
	".3gp":  {},
	".avi":  {},
	".flv":  {},
	".m2ts": {},
	".m2v":  {},
	".m4v":  {},
	".mkv":  {},
	".mov":  {},
	".mp4":  {},
	".mpeg": {},
	".mpg":  {},
	".mts":  {},
	".ts":   {},
	".vob":  {},
	".webm": {},
	".wmv":  {},
}

var validationArchiveExtensions = map[string]struct{}{
	".001": {},
	".7z":  {},
	".bz2": {},
	".gz":  {},
	".rar": {},
	".tar": {},
	".tbz": {},
	".tgz": {},
	".txz": {},
	".xz":  {},
	".zip": {},
}

var validationSubtitleExtensions = map[string]struct{}{
	".ass": {},
	".idx": {},
	".smi": {},
	".srt": {},
	".ssa": {},
	".sub": {},
	".sup": {},
	".vtt": {},
}

func validationPackageFiles(fileList []string, inventory PackageInventory) []string {
	if inventory.Status != "" {
		return slices.Clone(inventory.Files)
	}
	return slices.Clone(fileList)
}

func deriveValidationPackageFacts(sourcePath string, fileList []string, inventory PackageInventory) PackageFacts {
	facts := PackageFacts{Status: MetadataEvidenceStatusUnavailable}
	if inventory.Status != "" {
		fileList = inventory.Files
		facts.Status = inventory.Status
		facts.Scope = inventory.Scope
	}
	extensions := make(map[string]struct{})
	extraKinds := make(map[PackageFileKind]struct{})
	detectedEpisodes := make(map[int]map[int]struct{})
	seenFiles := make(map[string]struct{})
	sourcePath = strings.TrimSpace(sourcePath)
	folderCandidate := false

	for _, rawFile := range fileList {
		fileName := strings.TrimSpace(rawFile)
		if fileName == "" {
			continue
		}
		cleanFileName := filepath.Clean(fileName)
		if _, seen := seenFiles[cleanFileName]; seen {
			continue
		}
		seenFiles[cleanFileName] = struct{}{}
		facts.KnownFileCount++

		extension := strings.ToLower(filepath.Ext(cleanFileName))
		if extension != "" {
			extensions[extension] = struct{}{}
		}
		isMedia := validationPackageFileIsMedia(extension)
		if isMedia {
			facts.MediaFileCount++
			facts.MediaFileNames = append(facts.MediaFileNames, filepath.Base(cleanFileName))
		}
		kind := validationPackageFileKind(cleanFileName, extension, isMedia)
		switch kind {
		case PackageFileKindArchive:
			facts.ArchiveFileCount++
		case PackageFileKindExternalSubtitle:
			facts.ExternalSubtitleFileCount++
		case PackageFileKindMedia:
		case PackageFileKindSample, PackageFileKindProof, PackageFileKindNFO, PackageFileKindChecksum,
			PackageFileKindImage, PackageFileKindText, PackageFileKindExecutable, PackageFileKindOther:
			extraKinds[kind] = struct{}{}
		}

		nested, external, insideFolder := validationPackagePathFacts(sourcePath, cleanFileName)
		if nested {
			facts.NestedFileCount++
		}
		if external {
			facts.ExternalFileCount++
		}
		folderCandidate = folderCandidate || insideFolder
		collectValidationSeasonEpisodes(filepath.Base(cleanFileName), detectedEpisodes)
	}

	if facts.KnownFileCount == 0 {
		return facts
	}
	if inventory.Status == "" {
		facts.Status = MetadataEvidenceStatusPartial
	}
	facts.SingleFileFolder = facts.KnownFileCount == 1 && folderCandidate && inventory.Scope != SubmissionContentScopeSingleFile
	facts.Extensions = make([]string, 0, len(extensions))
	for extension := range extensions {
		facts.Extensions = append(facts.Extensions, extension)
	}
	slices.Sort(facts.Extensions)
	facts.ExtraKinds = make([]PackageFileKind, 0, len(extraKinds))
	for kind := range extraKinds {
		facts.ExtraKinds = append(facts.ExtraKinds, kind)
	}
	slices.Sort(facts.ExtraKinds)

	seasons := make([]int, 0, len(detectedEpisodes))
	for season := range detectedEpisodes {
		seasons = append(seasons, season)
	}
	slices.Sort(seasons)
	facts.DetectedSeasons = slices.Clone(seasons)
	facts.DetectedEpisodes = make([]SeasonEpisodeFacts, 0, len(seasons))
	for _, season := range seasons {
		episodeSet := detectedEpisodes[season]
		episodes := make([]int, 0, len(episodeSet))
		for episode := range episodeSet {
			episodes = append(episodes, episode)
		}
		slices.Sort(episodes)
		facts.DetectedEpisodes = append(facts.DetectedEpisodes, SeasonEpisodeFacts{
			Season:   season,
			Episodes: episodes,
		})
	}
	return facts
}

func validationPackageFileIsMedia(extension string) bool {
	_, ok := validationMediaExtensions[extension]
	return ok
}

func validationPackageFileKind(fileName string, extension string, media bool) PackageFileKind {
	base := strings.ToLower(filepath.Base(fileName))
	clean := strings.ToLower(filepath.Clean(fileName))
	switch {
	case validationArchivePart.MatchString(extension):
		return PackageFileKindArchive
	case hasValidationExtension(validationArchiveExtensions, extension):
		return PackageFileKindArchive
	case hasValidationExtension(validationSubtitleExtensions, extension):
		return PackageFileKindExternalSubtitle
	case strings.Contains(base, "sample"):
		return PackageFileKindSample
	case strings.Contains(clean, string(filepath.Separator)+"proof"+string(filepath.Separator)) || strings.Contains(base, "proof"):
		return PackageFileKindProof
	case extension == ".nfo":
		return PackageFileKindNFO
	case extension == ".sfv" || extension == ".md5" || extension == ".sha1" || extension == ".sha256":
		return PackageFileKindChecksum
	case extension == ".bmp" || extension == ".gif" || extension == ".jpeg" || extension == ".jpg" ||
		extension == ".png" || extension == ".webp":
		return PackageFileKindImage
	case extension == ".txt":
		return PackageFileKindText
	case extension == ".bat" || extension == ".cmd" || extension == ".com" || extension == ".exe" ||
		extension == ".msi" || extension == ".ps1" || extension == ".scr":
		return PackageFileKindExecutable
	case media:
		return PackageFileKindMedia
	default:
		return PackageFileKindOther
	}
}

func hasValidationExtension(values map[string]struct{}, extension string) bool {
	_, ok := values[extension]
	return ok
}

func validationPackagePathFacts(sourcePath string, fileName string) (nested bool, external bool, insideFolder bool) {
	if sourcePath == "" {
		return filepath.Dir(fileName) != ".", false, false
	}
	cleanSource := filepath.Clean(sourcePath)
	if validationLocalPathsEqual(cleanSource, fileName) {
		return false, false, false
	}
	relative, err := filepath.Rel(cleanSource, fileName)
	if err != nil {
		return false, true, false
	}
	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return false, true, false
	}
	return filepath.Dir(relative) != ".", false, relative != "."
}

func validationLocalPathsEqual(left string, right string) bool {
	return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
}

// DetectedFileSeason returns the first season token in a source file's basename.
// It shares tracker package validation semantics, including season zero; release
// titles and metadata overrides do not participate in this evidence.
func DetectedFileSeason(fileName string) (int, bool) {
	seasonMatch := validationSeasonPattern.FindStringSubmatch(filepath.Base(fileName))
	if len(seasonMatch) < 2 {
		return 0, false
	}
	season, err := strconv.Atoi(seasonMatch[1])
	return season, err == nil && season >= 0
}

func collectValidationSeasonEpisodes(fileName string, detected map[int]map[int]struct{}) {
	season, ok := DetectedFileSeason(fileName)
	if !ok {
		return
	}

	if detected[season] == nil {
		detected[season] = make(map[int]struct{})
	}
	for _, episodeMatch := range validationEpisodePattern.FindAllStringSubmatch(fileName, -1) {
		if len(episodeMatch) < 2 {
			continue
		}
		episode, parseErr := strconv.Atoi(episodeMatch[1])
		if parseErr == nil && episode >= 0 {
			detected[season][episode] = struct{}{}
		}
	}
}

func deriveValidationMediaFileFacts(subject UploadSubject, expectedFileCount int) MediaFileFacts {
	if len(subject.MediaFileFacts.Files) > 0 {
		return subject.MediaFileFacts.Clone()
	}
	facts := buildValidationMediaFileFacts(
		subject.VideoPath,
		subject.FileList,
		expectedFileCount,
		subject.Container,
		subject.Source,
		subject.Release.Resolution,
		subject.VideoCodec,
		subject.VideoEncode,
		subject.BitDepth,
		subject.AudioLanguages,
		subject.SubtitleLanguages,
		validationOriginalLanguage(subject.ProviderMetadata),
	)
	for i := range facts.Files {
		file := &facts.Files[i]
		if !file.Primary {
			continue
		}
		file.VideoEncoder = subject.VideoEncoder
		file.HDRFacts = cloneTrackerValidationValue(subject.HDRFacts)
		file.HasEncodeSettings = subject.HasEncodeSettings || subject.Assessments.MediaInfoEncodeSettings == EncodeSettingsStatusPresent
		file.EncodeSettingsKnown = file.HasEncodeSettings || subject.Assessments.MediaInfoEncodeSettings == EncodeSettingsStatusMissing
	}
	return facts
}

func deriveValidationRuleMediaFileFacts(subject RuleSubject, expectedFileCount int) MediaFileFacts {
	if len(subject.MediaFileFacts.Files) > 0 {
		return subject.MediaFileFacts.Clone()
	}
	return buildValidationMediaFileFacts(
		subject.VideoPath,
		subject.FileList,
		expectedFileCount,
		subject.Container,
		subject.Source,
		subject.Release.Resolution,
		subject.VideoCodec,
		subject.VideoEncode,
		subject.BitDepth,
		subject.AudioLanguages,
		subject.SubtitleLanguages,
		validationOriginalLanguage(subject.ProviderMetadata),
	)
}

func buildValidationMediaFileFacts(
	videoPath string,
	fileList []string,
	expectedFileCount int,
	container string,
	source string,
	resolution string,
	videoCodec string,
	videoEncode string,
	bitDepth string,
	audioLanguages []string,
	subtitleLanguages []string,
	originalLanguage string,
) MediaFileFacts {
	facts := MediaFileFacts{
		Status:            MetadataEvidenceStatusUnavailable,
		TechnicalStatus:   MetadataEvidenceStatusUnavailable,
		LanguageStatus:    MetadataEvidenceStatusUnavailable,
		ExpectedFileCount: expectedFileCount,
		OriginalLanguage:  strings.TrimSpace(originalLanguage),
	}
	primaryPath := strings.TrimSpace(videoPath)
	if primaryPath == "" && len(fileList) > 0 {
		primaryPath = strings.TrimSpace(fileList[0])
	}
	technicalKnown := primaryPath != "" || strings.TrimSpace(container) != "" || strings.TrimSpace(source) != "" ||
		strings.TrimSpace(resolution) != "" || strings.TrimSpace(videoCodec) != "" || strings.TrimSpace(videoEncode) != "" ||
		strings.TrimSpace(bitDepth) != ""
	languageKnown := len(audioLanguages) > 0 || len(subtitleLanguages) > 0 || facts.OriginalLanguage != ""
	if !technicalKnown && !languageKnown {
		return facts
	}
	fileName := ""
	if primaryPath != "" {
		fileName = filepath.Base(filepath.Clean(primaryPath))
	}
	facts.Files = []MediaFileFact{{
		FileName:          fileName,
		Primary:           true,
		Container:         strings.TrimSpace(container),
		Source:            strings.TrimSpace(source),
		Resolution:        strings.TrimSpace(resolution),
		VideoCodec:        strings.TrimSpace(videoCodec),
		VideoEncode:       strings.TrimSpace(videoEncode),
		BitDepth:          strings.TrimSpace(bitDepth),
		AudioLanguages:    slices.Clone(audioLanguages),
		SubtitleLanguages: slices.Clone(subtitleLanguages),
	}}
	facts.Status = MetadataEvidenceStatusPartial
	if technicalKnown {
		facts.TechnicalStatus = MetadataEvidenceStatusPartial
	}
	if languageKnown {
		facts.LanguageStatus = MetadataEvidenceStatusPartial
	}
	return facts
}

func validationOriginalLanguage(metadata SourceScopedMetadata) string {
	switch {
	case metadata.TMDB != nil && strings.TrimSpace(metadata.TMDB.OriginalLanguage) != "":
		return strings.TrimSpace(metadata.TMDB.OriginalLanguage)
	case metadata.TVDB != nil && strings.TrimSpace(metadata.TVDB.OriginalLanguage) != "":
		return strings.TrimSpace(metadata.TVDB.OriginalLanguage)
	case metadata.IMDB != nil && strings.TrimSpace(metadata.IMDB.OriginalLanguage) != "":
		return strings.TrimSpace(metadata.IMDB.OriginalLanguage)
	case metadata.TVmaze != nil && strings.TrimSpace(metadata.TVmaze.Language) != "":
		return strings.TrimSpace(metadata.TVmaze.Language)
	default:
		return ""
	}
}

func deriveValidationAssetFacts(subject UploadSubject) AssetFacts {
	mediaInfoJSONReady := strings.TrimSpace(subject.MediaInfoJSONPath) != ""
	mediaInfoTextReady := strings.TrimSpace(subject.MediaInfoTextPath) != ""
	facts := AssetFacts{
		Status:            MetadataEvidenceStatusPartial,
		MediaInfoJSON:     completeAssetEvidence(mediaInfoJSONReady, boolCount(mediaInfoJSONReady)),
		MediaInfoText:     completeAssetEvidence(mediaInfoTextReady, boolCount(mediaInfoTextReady)),
		DVDVOBMediaInfo:   preparedDVDVOBMediaInfoAssetEvidence(subject),
		BDInfo:            preparedBDInfoAssetEvidence(subject),
		NFO:               completeAssetEvidence(strings.TrimSpace(subject.SceneNFOPath) != "", boolCount(strings.TrimSpace(subject.SceneNFOPath) != "")),
		Screenshots:       unavailableAssetEvidence(),
		HostedScreenshots: unavailableAssetEvidence(),
		DVDMenus:          unavailableAssetEvidence(),
		HostedDVDMenus:    unavailableAssetEvidence(),
	}
	if subject.ExactMedia == nil {
		return facts
	}
	facts.EvidenceFingerprint, _ = CanonicalWorkflowFingerprint(subject.ExactMedia)
	menuCount := countValidationDVDMenus(subject.ExactMedia.DVDMenus)
	hostedScreenshotCount := countValidationImageLinks(subject.ExactMedia.ScreenshotUploads)
	hostedMenuCount := countValidationImageLinks(subject.ExactMedia.DVDMenuUploads)
	facts.Status = MetadataEvidenceStatusComplete
	facts.Screenshots = validationScreenshotEvidence(subject.ExactMedia.Screenshots)
	facts.HostedScreenshots = completeAssetEvidence(hostedScreenshotCount > 0, hostedScreenshotCount)
	facts.DVDMenus = completeAssetEvidence(menuCount > 0, menuCount)
	facts.HostedDVDMenus = completeAssetEvidence(hostedMenuCount > 0, hostedMenuCount)
	return facts
}

func deriveValidationRuleAssetFacts(subject RuleSubject) AssetFacts {
	bdInfo := discBDInfoAssetEvidence(subject.Disc, subject.DiscType)
	return AssetFacts{
		Status:            MetadataEvidenceStatusPartial,
		MediaInfoJSON:     completeAssetEvidence(subject.MediaInfoJSONReady, boolCount(subject.MediaInfoJSONReady)),
		MediaInfoText:     completeAssetEvidence(subject.MediaInfoTextReady, boolCount(subject.MediaInfoTextReady)),
		DVDVOBMediaInfo:   completeAssetEvidence(subject.DVDVOBMediaInfoReady, boolCount(subject.DVDVOBMediaInfoReady)),
		BDInfo:            bdInfo,
		NFO:               completeAssetEvidence(strings.TrimSpace(subject.SceneNFOPath) != "", boolCount(strings.TrimSpace(subject.SceneNFOPath) != "")),
		Screenshots:       unavailableAssetEvidence(),
		HostedScreenshots: unavailableAssetEvidence(),
		DVDMenus:          unavailableAssetEvidence(),
		HostedDVDMenus:    unavailableAssetEvidence(),
	}
}

func preparedBDInfoAssetEvidence(subject UploadSubject) AssetEvidence {
	return discBDInfoAssetEvidence(subject.Disc, subject.DiscType)
}

func discBDInfoAssetEvidence(facts DiscFacts, discType string) AssetEvidence {
	expected := 0
	ready := 0
	discsReady := true
	for _, disc := range facts.Items {
		if len(disc.Reports) == 0 {
			discsReady = false
		}
		for _, report := range disc.Reports {
			expected++
			if strings.TrimSpace(report.Summary) != "" {
				ready++
			}
		}
	}
	if !strings.EqualFold(strings.TrimSpace(discType), "BDMV") || len(facts.Items) == 0 {
		legacyReady := strings.TrimSpace(facts.Summary) != ""
		return completeAssetEvidence(legacyReady, boolCount(legacyReady))
	}
	return completeAssetEvidence(discsReady && expected > 0 && ready == expected, ready)
}

func preparedDVDVOBMediaInfoAssetEvidence(subject UploadSubject) AssetEvidence {
	expectedIDs := make(map[string]struct{})
	for _, disc := range subject.Disc.Items {
		if strings.EqualFold(strings.TrimSpace(disc.Type), "DVD") {
			expectedIDs[disc.ID] = struct{}{}
		}
	}
	if len(expectedIDs) == 0 {
		legacyReady := strings.TrimSpace(subject.DVDVOBMediaInfoText) != ""
		return completeAssetEvidence(legacyReady, boolCount(legacyReady))
	}
	readyIDs := make(map[string]struct{}, len(expectedIDs))
	for _, disc := range subject.Discs {
		if _, ok := expectedIDs[disc.ID]; !ok || strings.TrimSpace(disc.DVDVOBMediaInfoText) == "" {
			continue
		}
		readyIDs[disc.ID] = struct{}{}
	}
	return completeAssetEvidence(len(readyIDs) == len(expectedIDs), len(readyIDs))
}

func completeAssetEvidence(ready bool, count int) AssetEvidence {
	return AssetEvidence{
		Status: MetadataEvidenceStatusComplete,
		Ready:  ready,
		Count:  count,
	}
}

func unavailableAssetEvidence() AssetEvidence {
	return AssetEvidence{Status: MetadataEvidenceStatusUnavailable}
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

// validationScreenshotReferences detaches only hosted links for selected final images.
func validationScreenshotReferences(exact *ExactMediaAssets, tracker string) []ScreenshotReference {
	if exact == nil {
		return nil
	}
	selected := make(map[string]WorkflowFingerprint)
	for _, image := range exact.Screenshots {
		path := strings.TrimSpace(image.Path)
		if image.Purpose == ScreenshotPurposeFinal && path != "" {
			if _, exists := selected[path]; !exists {
				selected[path], _ = CanonicalWorkflowFingerprint(len(selected))
			}
		}
	}
	var references []ScreenshotReference
	seen := make(map[ScreenshotReference]bool)
	for _, link := range exact.ScreenshotUploads {
		scope := strings.TrimSpace(link.UsageScope)
		if strings.HasPrefix(strings.ToLower(scope), "tracker:") {
			owner := strings.TrimSpace(scope[len("tracker:"):])
			if owner == "" {
				scope = "global"
			} else {
				scope = "tracker:" + strings.ToUpper(owner)
			}
		}
		if scope != "" && !strings.EqualFold(scope, "global") && scope != "tracker:"+strings.ToUpper(strings.TrimSpace(tracker)) {
			continue
		}
		id, ok := selected[strings.TrimSpace(link.ImagePath)]
		if !ok || (strings.TrimSpace(link.RawURL) == "" && strings.TrimSpace(link.ImgURL) == "" && strings.TrimSpace(link.WebURL) == "") {
			continue
		}
		reference := ScreenshotReference{
			ID:     id,
			RawURL: strings.TrimSpace(link.RawURL),
			ImgURL: strings.TrimSpace(link.ImgURL),
			WebURL: strings.TrimSpace(link.WebURL),
		}
		if !seen[reference] {
			references = append(references, reference)
			seen[reference] = true
		}
	}
	return references
}

// validationScreenshotEvidence counts distinct finalized image identities, not
// repeated references. Conflicting inspection records cannot establish a format.
func validationScreenshotEvidence(images []ScreenshotImage) AssetEvidence {
	formats := make(map[string]string)
	for _, image := range images {
		path := strings.TrimSpace(image.Path)
		if image.Purpose != ScreenshotPurposeFinal || path == "" {
			continue
		}
		if previous, exists := formats[path]; exists && previous != image.Format {
			formats[path] = ""
		} else if !exists {
			formats[path] = image.Format
		}
	}
	evidence := completeAssetEvidence(len(formats) > 0, len(formats))
	for _, format := range formats {
		if format == "png" || format == "jpeg" {
			evidence.InspectedFormatCount++
		}
		if format == "png" {
			evidence.LosslessCount++
		}
	}
	return evidence
}

func countValidationDVDMenus(images []DVDMenuCaptureImage) int {
	count := 0
	for _, image := range images {
		if image.Purpose == ScreenshotPurposeMenu && strings.TrimSpace(image.Path) != "" {
			count++
		}
	}
	return count
}

func countValidationImageLinks(links []UploadedImageLink) int {
	seen := make(map[string]bool)
	for _, link := range links {
		path := strings.TrimSpace(link.ImagePath)
		if path != "" &&
			(strings.TrimSpace(link.ImgURL) != "" || strings.TrimSpace(link.RawURL) != "" || strings.TrimSpace(link.WebURL) != "") {
			seen[path] = true
		}
	}
	return len(seen)
}

func deriveValidationAvailabilityFacts(metadata SourceScopedMetadata) AvailabilityFacts {
	facts := AvailabilityFacts{
		Status:    MetadataEvidenceStatusUnavailable,
		Providers: slices.Clone(metadata.ProviderAvailability),
	}
	if len(facts.Providers) > 0 {
		facts.Status = MetadataEvidenceStatusPartial
	}
	return facts
}

func deriveValidationProvenanceFacts(identity ExternalIdentity, metadata SourceScopedMetadata) ProvenanceFacts {
	facts := ProvenanceFacts{
		Status:             MetadataEvidenceStatusUnavailable,
		IdentitySourcePath: strings.TrimSpace(identity.SourcePath),
		IdentityGeneration: identity.Generation,
		MetadataSourcePath: strings.TrimSpace(metadata.SourcePath),
		MetadataGeneration: metadata.Generation,
		Identity:           identity.Provenance,
	}
	identityKnown := facts.IdentitySourcePath != "" || facts.IdentityGeneration > 0 || validationIdentityProvenanceKnown(facts.Identity)
	metadataKnown := facts.MetadataSourcePath != "" || facts.MetadataGeneration > 0
	if !identityKnown && !metadataKnown {
		return facts
	}
	facts.Status = MetadataEvidenceStatusPartial
	if !identityKnown || !metadataKnown {
		return facts
	}
	if facts.IdentitySourcePath != "" && facts.MetadataSourcePath != "" &&
		!validationLocalPathsEqual(facts.IdentitySourcePath, facts.MetadataSourcePath) {
		facts.Status = MetadataEvidenceStatusContradictory
		return facts
	}
	if facts.IdentityGeneration > 0 && facts.MetadataGeneration > 0 &&
		facts.IdentityGeneration != facts.MetadataGeneration {
		facts.Status = MetadataEvidenceStatusContradictory
		return facts
	}
	if facts.IdentitySourcePath != "" && facts.MetadataSourcePath != "" &&
		facts.IdentityGeneration > 0 && facts.MetadataGeneration > 0 {
		facts.Status = MetadataEvidenceStatusComplete
	}
	return facts
}

func validationIdentityProvenanceKnown(provenance IdentityProvenanceSet) bool {
	return validationIdentityProvenanceValueKnown(provenance.TMDB) ||
		validationIdentityProvenanceValueKnown(provenance.IMDB) ||
		validationIdentityProvenanceValueKnown(provenance.TVDB) ||
		validationIdentityProvenanceValueKnown(provenance.TVmaze) ||
		validationIdentityProvenanceValueKnown(provenance.MAL) ||
		validationIdentityProvenanceValueKnown(provenance.Category)
}

func validationIdentityProvenanceValueKnown(provenance IdentityProvenance) bool {
	return provenance != "" && provenance != IdentityProvenanceUnknown
}

// NewTrackerValidationSubjectFromRuleSubject preserves the legacy generic-rule
// entry point while routing custom checks through the validation contract.
func NewTrackerValidationSubjectFromRuleSubject(subject RuleSubject, tracker string) TrackerValidationSubject {
	packageFacts := deriveValidationPackageFacts(subject.SourcePath, subject.FileList, subject.PackageInventory)
	mediaFacts := deriveValidationRuleMediaFileFacts(subject, packageFacts.MediaFileCount)
	return TrackerValidationSubject{
		CheckSourceFolder:          subject.CheckSourceFolder,
		TitleSearchEvidence:        subject.TitleSearchEvidence,
		Tracker:                    strings.ToUpper(strings.TrimSpace(tracker)),
		LanguageFacts:              subject.LanguageFacts.Clone(),
		EffectiveMetadata:          cloneTrackerValidationValue(subject.EffectiveMetadata),
		ManualLanguages:            cloneTrackerValidationValue(subject.ManualLanguages),
		HardcodedSubs:              subject.HardcodedSubs,
		HardcodedSubtitleLanguages: slices.Clone(subject.HardcodedSubtitleLanguages),
		HardcodedSubtitleCoverage:  slices.Clone(subject.HardcodedSubtitleCoverage),
		SourcePath:                 subject.SourcePath,
		VideoPath:                  subject.VideoPath,
		FileList:                   validationPackageFiles(subject.FileList, subject.PackageInventory),
		DiscType:                   subject.DiscType,
		Scene:                      subject.Scene,
		SceneNFOReady:              strings.TrimSpace(subject.SceneNFOPath) != "",
		SceneRenamed:               subject.SceneRenamed,
		SceneRenamedReason:         subject.SceneRenamedReason,
		PersonalRelease:            subject.PersonalRelease,
		Internal:                   subject.Internal,
		Release:                    cloneTrackerValidationValue(subject.Release),
		ReleaseName:                subject.ReleaseName,
		ReleaseNameNoTag:           subject.ReleaseNameNoTag,
		Tag:                        subject.Tag,
		Identity:                   cloneTrackerValidationValue(subject.Identity),
		ProviderMetadata:           cloneTrackerValidationValue(subject.ProviderMetadata),
		AudioLanguages:             slices.Clone(subject.AudioLanguages),
		SubtitleLanguages:          slices.Clone(subject.SubtitleLanguages),
		SeasonInt:                  subject.SeasonInt,
		EpisodeInt:                 subject.EpisodeInt,
		MultipleEpisodes:           subject.MultipleEpisodes,
		EpisodeCoverage:            cloneTrackerValidationValue(subject.EpisodeCoverage),
		SeasonFinale:               subject.SeasonFinale,
		EvaluatedAt:                subject.EvaluatedAt,
		TVPack:                     subject.TVPack,
		Type:                       subject.Type,
		Source:                     subject.Source,
		Container:                  subject.Container,
		BitDepth:                   subject.BitDepth,
		VideoCodec:                 subject.VideoCodec,
		VideoEncode:                subject.VideoEncode,
		HDR:                        subject.HDR,
		Region:                     subject.Region,
		WebDV:                      subject.WebDV,
		Anime:                      subject.Anime,
		Assessments:                cloneTrackerValidationValue(subject.Assessments),
		DescriptionOverride:        subject.DescriptionOverride,
		Disc:                       cloneTrackerValidationValue(subject.Disc),
		MediaInfoJSONReady:         subject.MediaInfoJSONReady,
		MediaInfoTextReady:         subject.MediaInfoTextReady,
		DVDVOBMediaInfoReady:       subject.DVDVOBMediaInfoReady,
		BDInfoReady:                discBDInfoAssetEvidence(subject.Disc, subject.DiscType).Ready,
		PackageFacts:               packageFacts,
		MediaFileFacts:             mediaFacts,
		AssetFacts:                 deriveValidationRuleAssetFacts(subject),
		AvailabilityFacts:          deriveValidationAvailabilityFacts(subject.ProviderMetadata),
		ProvenanceFacts:            deriveValidationProvenanceFacts(subject.Identity, subject.ProviderMetadata),
	}
}

// NewRuleSubject projects upload facts into the rule evaluator's read model.
func NewRuleSubject(subject UploadSubject) RuleSubject {
	dvdVOBMediaInfoReady := preparedDVDVOBMediaInfoAssetEvidence(subject).Ready
	return RuleSubject{
		CheckSourceFolder:          subject.Options.KeepFolder,
		MediaFileFacts:             subject.MediaFileFacts.Clone(),
		LanguageFacts:              subject.LanguageFacts.Clone(),
		EffectiveMetadata:          cloneTrackerValidationValue(subject.EffectiveMetadata),
		ManualLanguages:            cloneTrackerValidationValue(subject.ManualLanguages),
		HardcodedSubs:              subject.HardcodedSubs,
		HardcodedSubtitleLanguages: slices.Clone(subject.HardcodedSubtitleLanguages),
		HardcodedSubtitleCoverage:  slices.Clone(subject.HardcodedSubtitleCoverage),
		SourcePath:                 subject.SourcePath,
		VideoPath:                  subject.VideoPath,
		FileList:                   append([]string(nil), subject.FileList...),
		PackageInventory:           subject.PackageInventory.Clone(),
		DiscType:                   subject.DiscType,
		Scene:                      subject.Scene,
		SceneNFOPath:               subject.SceneNFOPath,
		SceneRenamed:               subject.SceneRenamed,
		SceneRenamedReason:         subject.SceneRenamedReason,
		PersonalRelease:            subject.PersonalRelease,
		Internal:                   subject.Internal,
		Release:                    subject.Release,
		ReleaseName:                subject.ReleaseName,
		ReleaseNameNoTag:           subject.ReleaseNameNoTag,
		Tag:                        subject.Tag,
		Identity:                   subject.Identity,
		ProviderMetadata:           subject.ProviderMetadata,
		AudioLanguages:             append([]string(nil), subject.AudioLanguages...),
		SubtitleLanguages:          append([]string(nil), subject.SubtitleLanguages...),
		TVPack:                     subject.TVPack,
		Type:                       subject.Type,
		Source:                     subject.Source,
		Container:                  subject.Container,
		BitDepth:                   subject.BitDepth,
		VideoCodec:                 subject.VideoCodec,
		VideoEncode:                subject.VideoEncode,
		HDR:                        subject.HDR,
		Region:                     subject.Region,
		WebDV:                      subject.WebDV,
		Anime:                      subject.Anime,
		Assessments:                subject.Assessments,
		DescriptionOverride:        subject.DescriptionOverride,
		Disc:                       subject.Disc,
		MediaInfoJSONReady:         strings.TrimSpace(subject.MediaInfoJSONPath) != "",
		MediaInfoTextReady:         strings.TrimSpace(subject.MediaInfoTextPath) != "",
		DVDVOBMediaInfoReady:       dvdVOBMediaInfoReady,
	}
}

// DescriptionSubject contains only facts, local resources, and rendering
// instructions consumed by tracker description builders.
// VideoCodec and HasEncodeSettings come from the prepared generation;
// TrackerQuestionnaireAnswers contains operation-local evidence keyed by tracker
// and field, rather than reusable media facts.
type DescriptionSubject struct {
	// SuppressImportedScreenshotReferences preserves exact user selections during composition.
	SuppressImportedScreenshotReferences map[string]bool `json:"-"`
	TrackerHDRArtifacts                  map[string][]HDRArtifactEvidence
	VideoCodec                           string
	HasEncodeSettings                    bool
	TrackerQuestionnaireAnswers          map[string]map[string]string
	EffectiveMetadata                    EffectiveMetadata
	ManualLanguages                      ManualLanguageFacts
	HardcodedSubs                        bool
	HardcodedSubtitleLanguages           []string
	HardcodedSubtitleCoverage            []SubtitleLanguageCoverage
	MediaBinding                         PreparedMediaBinding
	SourcePath                           string
	DiscType                             string
	MediaInfoTextPath                    string
	DVDVOBMediaInfoText                  string
	DescriptionTemplate                  string
	DescriptionGroups                    []DescriptionBuilderGroup
	EpisodeOverview                      string
	EpisodeTitle                         string           `json:",omitempty"`
	TVPack                               bool             `json:",omitempty"`
	HDRFacts                             HDRFacts         `json:",omitzero"`
	ReleaseFeatures                      []ReleaseFeature `json:",omitempty"`
	Options                              UploadOptions
	Release                              ReleaseInfo
	SelectedBDMVPlaylists                []PlaylistInfo
	Disc                                 DiscFacts
	Discs                                []DiscEvidenceResource
	Tag                                  string
	Identity                             ExternalIdentity
	ProviderMetadata                     SourceScopedMetadata
	SeasonInt                            int
	EpisodeInt                           int
	Filename                             string
	ReleaseName                          string
	ReleaseNameNoTag                     string
	ServiceLongName                      string
	Type                                 string
	HDR                                  string
	ArrReleaseGroup                      string
	Trackers                             []string
	TrackerConfig                        TrackerConfigOverrides
	TrackerSite                          TrackerSiteOverrides
	ImageHost                            ImageHostOverrides
	TrackerData                          []TrackerMetadata
	ExactMedia                           *ExactMediaAssets

	// FileList is the prepared file inventory used by per-file description rules.
	FileList []string `json:",omitempty"`
}

// NewDescriptionSubject projects upload state into the description builder's
// read model and detaches mutable collections.
func NewDescriptionSubject(subject UploadSubject) DescriptionSubject {
	projected := DescriptionSubject{
		TrackerHDRArtifacts:         cloneTrackerValidationValue(subject.TrackerHDRArtifacts),
		VideoCodec:                  subject.VideoCodec,
		HasEncodeSettings:           subject.HasEncodeSettings,
		TrackerQuestionnaireAnswers: subject.TrackerQuestionnaireAnswers,
		EffectiveMetadata:           cloneTrackerValidationValue(subject.EffectiveMetadata),
		ManualLanguages:             cloneTrackerValidationValue(subject.ManualLanguages),
		HardcodedSubs:               subject.HardcodedSubs,
		HardcodedSubtitleLanguages:  slices.Clone(subject.HardcodedSubtitleLanguages),
		HardcodedSubtitleCoverage:   slices.Clone(subject.HardcodedSubtitleCoverage),
		MediaBinding:                subject.MediaBinding,
		SourcePath:                  subject.SourcePath,
		FileList:                    slices.Clone(subject.FileList),
		DiscType:                    subject.DiscType,
		MediaInfoTextPath:           subject.MediaInfoTextPath,
		DVDVOBMediaInfoText:         subject.DVDVOBMediaInfoText,
		DescriptionTemplate:         subject.DescriptionTemplate,
		DescriptionGroups:           CloneDescriptionBuilderGroups(subject.DescriptionGroups),
		EpisodeOverview:             subject.EpisodeOverview,
		EpisodeTitle:                subject.EpisodeTitle,
		TVPack:                      subject.TVPack,
		HDRFacts:                    subject.HDRFacts,
		ReleaseFeatures:             subject.ReleaseFeatures,
		Options:                     subject.Options,
		Release:                     subject.Release,
		SelectedBDMVPlaylists:       append([]PlaylistInfo(nil), subject.SelectedBDMVPlaylists...),
		Disc:                        subject.Disc,
		Discs:                       append([]DiscEvidenceResource(nil), subject.Discs...),
		Tag:                         subject.Tag,
		Identity:                    subject.Identity,
		ProviderMetadata:            subject.ProviderMetadata,
		SeasonInt:                   subject.SeasonInt,
		EpisodeInt:                  subject.EpisodeInt,
		Filename:                    subject.Filename,
		ReleaseName:                 subject.ReleaseName,
		ReleaseNameNoTag:            subject.ReleaseNameNoTag,
		ServiceLongName:             subject.ServiceLongName,
		Type:                        subject.Type,
		HDR:                         subject.HDR,
		ArrReleaseGroup:             subject.ArrReleaseGroup,
		Trackers:                    append([]string(nil), subject.Trackers...),
		TrackerConfig:               subject.TrackerConfigOverrides,
		TrackerSite:                 subject.TrackerSiteOverrides,
		ImageHost:                   subject.ImageHostOverrides,
		TrackerData:                 append([]TrackerMetadata(nil), subject.TrackerData...),
		ExactMedia:                  subject.ExactMedia.Clone(),
	}
	if subject.DescriptionGroupsFinal {
		for index := range projected.DescriptionGroups {
			projected.DescriptionGroups[index].Final = true
		}
	}
	cloned, err := clonePreparedValue(projected)
	if err != nil {
		panic(fmt.Sprintf("clone description subject: %v", err))
	}
	cloned.SuppressImportedScreenshotReferences = cloneTrackerValidationValue(subject.SuppressImportedScreenshotReferences)
	return cloned
}

func cloneOptionalSlice[T any](values []T) []T {
	if values == nil {
		return nil
	}
	cloned := make([]T, len(values))
	copy(cloned, values)
	return cloned
}

// CanonicalSeasonEpisode returns the provider-resolved TV season/episode used
// by tracker operations.
func (s UploadSubject) CanonicalSeasonEpisode() (int, int) {
	return s.SeasonInt, s.EpisodeInt
}

type MetadataOverrides struct {
	Distributor                *string
	OriginalLanguage           *string
	PersonalRelease            *bool
	Commentary                 *bool
	WebDV                      *bool
	StreamOptimized            *bool
	Anime                      *bool
	Title                      *string
	AlternateTitle             *string
	OriginalTitle              *string
	Genres                     *[]string
	AudioLanguages             *[]string
	SubtitleLanguages          *[]string
	HardcodedSubs              *bool
	HardcodedSubtitleLanguages *[]string
	TrackLanguages             []TrackLanguageCorrection    `json:"TrackLanguages,omitempty"`
	TrackAudioOrigins          []TrackAudioOriginCorrection `json:"TrackAudioOrigins,omitempty"`
}

// TrackLanguageCorrection replaces the languages for one inspected track.
// ManifestFingerprint binds the correction to the exact scan that supplied
// TrackID; callers must not reuse a correction after that scan changes.
type TrackLanguageCorrection struct {
	TrackID             string   `json:"trackId"`
	Languages           []string `json:"languages"`
	ManifestFingerprint string   `json:"manifestFingerprint"`
}

// TrackAudioOriginCorrection classifies one inspected soundtrack independently
// from its language list, using the same source-manifest binding as track languages.
type TrackAudioOriginCorrection struct {
	TrackID             string           `json:"trackId"`
	Origin              TrackAudioOrigin `json:"origin"`
	ManifestFingerprint string           `json:"manifestFingerprint"`
}

type ClientOverrides struct {
	Client       *string
	QbitCategory *string
	QbitTag      *string
	ForceRecheck *bool
}

type ImageHostOverrides struct {
	PreferredHost *string
	SkipUpload    *bool
	// FailedHosts lists image hosts whose earlier attempt failed for this run.
	// Later stages must not reuse or retry them.
	FailedHosts []string
}

type TorrentOverrides struct {
	// InfoHash is a preparation-time client lookup hint, not a required output hash.
	InfoHash        *string
	MaxPieceSizeMiB *int
	NoHash          *bool
	Rehash          *bool
}

// TorrentSubject contains only facts and instructions required to create or
// validate a torrent artifact for one prepared source.
type TorrentSubject struct {
	SourcePath string
	SourceSize int64
	FileList   []string
	DiscType   string
	// KeepFolder preserves a selected single video's directory without adding sidecars.
	KeepFolder bool
	// ClientTorrentPath is reusable metainfo selected by client discovery.
	ClientTorrentPath string
	// ClientTorrentInfoHash is the infohash captured with ClientTorrentPath.
	ClientTorrentInfoHash string
	// ClientTorrentCandidates are captured client artifacts available for policy selection.
	ClientTorrentCandidates []ClientTorrentCandidate
	// ConfirmedClientTorrent limits reuse to the export pinned during preparation.
	ConfirmedClientTorrent *ClientTorrentCandidate
	// ClientTorrentDataVerified records complete, source-path-bound client evidence.
	// Ordinary artifact reuse does not require this evidence.
	ClientTorrentDataVerified bool
	// ForceRecheck requests a local piece check before reusing a candidate.
	ForceRecheck bool
	// DeferWrapperConversion searches for exact-layout alternatives when none are usable.
	// Known metadata-only conversions still compete with usable artifacts.
	DeferWrapperConversion bool
	// DeferGenerationPublication transfers a newly generated artifact to the caller
	// for publication after its source-stability fence succeeds.
	DeferGenerationPublication bool `json:"-"`
	Trackers                   []string
	// SkipIfRehashTrackers lists selected tracker names to omit when their
	// torrent policy would otherwise require regeneration. Names are case-insensitive.
	SkipIfRehashTrackers []string
	TorrentOverrides     TorrentOverrides
}

// ClientSubject contains prepared content source facts and caller instructions
// for torrent-client search, linking, and injection. [TorrentResult] paths and
// URLs identify torrent artifacts and do not replace these source facts.
type ClientSubject struct {
	// InfoHash optionally selects one client torrent; exports still require source validation.
	InfoHash        string
	SourcePath      string
	FileList        []string
	DiscType        string
	KeepFolder      bool
	ClientOverrides ClientOverrides
	// FindAllCandidates requests additional exports when current artifacts do not satisfy policy.
	FindAllCandidates bool
	// CompareSourceSizes checks all matching exports, including those rejected for reuse.
	CompareSourceSizes bool
}

// RuleDisposition identifies how a failed tracker rule affects live upload.
type RuleDisposition string

const (
	// RuleDispositionAdvisory reports guidance without blocking live upload.
	RuleDispositionAdvisory RuleDisposition = "advisory"
	// RuleDispositionWaivable requires exact user authorization before live upload.
	RuleDispositionWaivable RuleDisposition = "waivable"
	// RuleDispositionStrict blocks live upload and cannot be authorized.
	RuleDispositionStrict RuleDisposition = "strict"
)

// RuleFailure describes one stable tracker-rule result.
type RuleFailure struct {
	// LanguageCorrectionTrackIDs identifies inspected tracks whose unknown
	// languages are needed by this exact predicate, including resource scope.
	LanguageCorrectionTrackIDs []string `json:"languageCorrectionTrackIds,omitempty"`
	// AudioOriginCorrectionTrackIDs identifies source-level soundtrack classification review.
	AudioOriginCorrectionTrackIDs []string `json:"audioOriginCorrectionTrackIds,omitempty"`
	// QuestionnaireInput identifies a missing or invalid tracker answer.
	// Execution remains blocked while the corrective questionnaire stays available.
	QuestionnaireInput bool `json:"questionnaireInput,omitempty"`
	// DebugBypass retains an explicit tracker eligibility bypass for non-submitting debug execution.
	DebugBypass bool `json:"debugBypass,omitempty"`
	// EvidenceFingerprint invalidates acknowledgement when supporting evidence changes.
	EvidenceFingerprint WorkflowFingerprint `json:"evidenceFingerprint,omitempty"`
	Rule                string
	Reason              string
	Disposition         RuleDisposition
	// EvidenceStatus describes the completeness of the facts supporting this
	// result; an empty value denotes a legacy result.
	EvidenceStatus MetadataEvidenceStatus `json:"evidenceStatus,omitempty"`
}

// NormalizeRuleDisposition maps legacy persisted values and fails closed for
// unknown values. Empty and legacy blocking results remain user-waivable;
// unknown non-empty values become strict.
func NormalizeRuleDisposition(disposition RuleDisposition) RuleDisposition {
	switch disposition {
	case RuleDispositionAdvisory, RuleDispositionWaivable, RuleDispositionStrict:
		return disposition
	case "warning":
		return RuleDispositionAdvisory
	case "", "blocking":
		return RuleDispositionWaivable
	default:
		return RuleDispositionStrict
	}
}

// IsBlockingRuleFailure reports whether a rule result blocks tracker work.
func IsBlockingRuleFailure(failure RuleFailure) bool {
	return NormalizeRuleDisposition(failure.Disposition) != RuleDispositionAdvisory
}

// IsStrictRuleFailure reports whether a rule result can never be authorized.
func IsStrictRuleFailure(failure RuleFailure) bool {
	return NormalizeRuleDisposition(failure.Disposition) == RuleDispositionStrict
}

// IsWaivableRuleFailure reports whether exact authorization may unblock a result.
func IsWaivableRuleFailure(failure RuleFailure) bool {
	return NormalizeRuleDisposition(failure.Disposition) == RuleDispositionWaivable
}

// BlockingRuleFailures returns an independent slice containing only blocking
// results. Legacy and unrecognized dispositions are included.
func BlockingRuleFailures(failures []RuleFailure) []RuleFailure {
	return filterRuleFailures(failures, true)
}

// AdvisoryRuleFailures returns an independent slice containing only advisory results.
func AdvisoryRuleFailures(failures []RuleFailure) []RuleFailure {
	return filterRuleFailures(failures, false)
}

// HasBlockingRuleFailures reports whether any rule result blocks tracker work.
func HasBlockingRuleFailures(failures []RuleFailure) bool {
	return slices.ContainsFunc(failures, IsBlockingRuleFailure)
}

// CountBlockingRuleFailures returns the number of unresolved rule results that
// block tracker work. Authorized waivable results do not block.
func CountBlockingRuleFailures(failures []TrackerRuleFailure) int {
	count := 0
	for _, failure := range failures {
		disposition := NormalizeRuleDisposition(failure.Disposition)
		if disposition != RuleDispositionAdvisory && (disposition != RuleDispositionWaivable || !failure.Authorized) {
			count++
		}
	}
	return count
}

// filterRuleFailures copies results whose normalized blocking state matches the
// requested state.
func filterRuleFailures(failures []RuleFailure, blocking bool) []RuleFailure {
	filtered := make([]RuleFailure, 0, len(failures))
	for _, failure := range failures {
		if IsBlockingRuleFailure(failure) == blocking {
			filtered = append(filtered, failure)
		}
	}
	return filtered
}

// ExternalIDOverrides carries caller-supplied ID intent into metadata
// resolution. Nil means the resolver may fill the provider; a positive value
// locks that provider independently, even when provider cross-links disagree;
// zero locks an explicit clear for the
// current request.
type ExternalIDOverrides struct {
	TMDBID   *int
	IMDBID   *int
	TVDBID   *int
	TVmazeID *int
	// MALID carries caller intent for the canonical MAL/AniList-compatible
	// anime identifier. Nil leaves resolution unchanged; zero clears it.
	MALID *int
	// Keep* preserves an existing automatic provider match when another provider
	// changes. Explicit ID values and clears remain independent and take precedence.
	KeepTMDB   *bool `json:",omitempty"`
	KeepIMDB   *bool `json:",omitempty"`
	KeepTVDB   *bool `json:",omitempty"`
	KeepTVmaze *bool `json:",omitempty"`
	KeepMAL    *bool `json:",omitempty"`
}

// AniListMetadata is the AniList media snapshot used for MAL/AniList preview.
//
// Date fields keep AniList fuzzy-date precision, score fields are percentages
// from 0 to 100, and AiringAt fields are Unix timestamps in seconds. Tags keep
// adult/spoiler flags so consumers can filter them before display.
type AniListMetadata struct {
	// AniListID is the AniList media ID used in AniList URLs.
	AniListID int
	// MALID is the MyAnimeList media ID used as upbrr's canonical anime ID.
	MALID int
	// SiteURL is the canonical AniList media page URL.
	SiteURL string
	// Title* fields preserve AniList's localized title variants.
	TitleRomaji        string
	TitleEnglish       string
	TitleNative        string
	TitleUserPreferred string
	// Description is AniList's plain-text media description.
	Description string
	// Format, Status, Season, and Source are AniList enum values.
	Format string
	Status string
	// StartDate is formatted as YYYY, YYYY-MM, or YYYY-MM-DD depending on AniList precision.
	StartDate string
	// EndDate is formatted as YYYY, YYYY-MM, or YYYY-MM-DD depending on AniList precision.
	EndDate    string
	Season     string
	SeasonYear int
	Episodes   int
	// Duration is AniList's average episode duration in minutes.
	Duration        int
	CountryOfOrigin string
	Source          string
	// Cover* and BannerImage are AniList image URLs or color metadata used by previews.
	CoverExtraLarge string
	CoverLarge      string
	CoverMedium     string
	CoverColor      string
	BannerImage     string
	Genres          []string
	Synonyms        []string
	// AverageScore and MeanScore are AniList percentage scores from 0 to 100.
	AverageScore      int
	MeanScore         int
	Popularity        int
	Favourites        int
	IsAdult           bool
	Tags              []AniListTag
	Studios           []AniListStudio
	Trailer           AniListTrailer
	NextAiringEpisode AniListAiringEpisode
	ExternalLinks     []AniListExternalLink
}

// AniListTag is a media tag returned by AniList for the selected anime.
type AniListTag struct {
	Name string
	// Rank is AniList's tag relevance percentage from 0 to 100.
	Rank     int
	Category string
	// IsAdult and Is*Spoiler let UI consumers omit sensitive tag labels.
	IsAdult          bool
	IsGeneralSpoiler bool
	IsMediaSpoiler   bool
}

// AniListStudio is a studio attached to an AniList media entry.
type AniListStudio struct {
	ID   int
	Name string
	// SiteURL is the AniList studio page URL.
	SiteURL string
}

// AniListTrailer identifies a media trailer from AniList.
type AniListTrailer struct {
	ID   string
	Site string
	// Thumbnail is the provider thumbnail URL when AniList supplies one.
	Thumbnail string
}

// AniListAiringEpisode describes the next scheduled episode for an airing anime.
type AniListAiringEpisode struct {
	// AiringAt is a Unix timestamp in seconds.
	AiringAt int
	// TimeUntilAiring is seconds from AniList's response time until AiringAt.
	TimeUntilAiring int
	Episode         int
}

// AniListExternalLink is a public provider or official link attached to AniList media.
type AniListExternalLink struct {
	Site     string
	URL      string
	Type     string
	Language string
}

type BlurayMetadata struct {
	SourcePath string
	// Country limits Candidates to this recognized release country; empty means unrestricted.
	Country           string
	IMDBID            int
	SearchURL         string
	SelectedReleaseID string
	SelectedURL       string
	AutoSelected      bool
	SelectionReason   string
	BestScore         float64
	Threshold         float64
	Candidates        []BlurayReleaseCandidate
	UpdatedAt         time.Time `ts_type:"string"`
}

// BlurayReleaseCandidate describes one disc edition and its local match evidence.
type BlurayReleaseCandidate struct {
	// ReleaseDate is an edition-specific YYYY-MM-DD calendar date, or empty when unavailable.
	ReleaseDate string
	ReleaseID   string
	ProductID   string
	MovieTitle  string
	MovieYear   string
	Title       string
	URL         string
	Price       string
	Publisher   string
	Country     string
	// Region is the release-country code, distinct from Specs.Playback.Region (A/B/C).
	Region string
	// DetailsStatus is empty until requested, then complete or failed.
	DetailsStatus string
	// DetailsIdentityVersion records the identity-handling contract for complete or failed inspection outcomes.
	DetailsIdentityVersion string `json:",omitempty"`
	Score                  float64
	Accepted               bool
	Warnings               []string
	MatchNotes             []string
	Specs                  BluraySpecs
	CoverImages            []BlurayImage
	GenericDisc            bool
	SpecsMissing           bool
}

type BluraySpecs struct {
	Video     BlurayVideoSpec
	Audio     []string
	Subtitles []string
	Discs     BlurayDiscSpec
	Playback  BlurayPlaybackSpec
}

type BlurayVideoSpec struct {
	Codec      string
	Resolution string
}

type BlurayDiscSpec struct {
	Type   string
	Count  int
	Format string
}

type BlurayPlaybackSpec struct {
	Region      string
	RegionNotes string
}

type BlurayImage struct {
	Kind       string
	URL        string
	PreviewURL string
}

func (m *BlurayMetadata) CandidateByID(releaseID string) *BlurayReleaseCandidate {
	if m == nil {
		return nil
	}
	trimmedID := strings.TrimSpace(releaseID)
	if trimmedID == "" {
		return nil
	}
	for idx := range m.Candidates {
		if strings.EqualFold(strings.TrimSpace(m.Candidates[idx].ReleaseID), trimmedID) {
			return &m.Candidates[idx]
		}
	}
	return nil
}

func (m *BlurayMetadata) SelectedCandidate() *BlurayReleaseCandidate {
	if m == nil {
		return nil
	}
	return m.CandidateByID(m.SelectedReleaseID)
}

func (m *BlurayMetadata) SelectCandidate(releaseID string, auto bool, reason string) bool {
	if m == nil {
		return false
	}
	candidate := m.CandidateByID(releaseID)
	if candidate == nil {
		return false
	}
	m.SelectedReleaseID = strings.TrimSpace(candidate.ReleaseID)
	m.SelectedURL = strings.TrimSpace(candidate.URL)
	m.AutoSelected = auto
	m.SelectionReason = strings.TrimSpace(reason)
	for idx := range m.Candidates {
		trimmedCandidate := strings.TrimSpace(m.Candidates[idx].ReleaseID)
		m.Candidates[idx].Accepted = strings.EqualFold(trimmedCandidate, m.SelectedReleaseID)
	}
	return true
}

// TMDBMetadata is the shared TMDB metadata snapshot returned to CLI and WebUI
// callers during upload preparation and review.
type TMDBMetadata struct {
	TMDBID              int
	IMDBID              int
	TVDBID              int
	Category            string
	Title               string
	OriginalTitle       string
	Year                int
	ReleaseDate         string
	FirstAirDate        string
	LastAirDate         string
	OriginCountry       []string
	OriginalLanguage    string
	Overview            string
	Poster              string
	TMDBPosterPath      string
	Logo                string
	LogoLookupAttempted bool
	TMDBLogo            string
	Backdrop            string
	TMDBType            string
	Runtime             int
	Genres              string
	GenreIDs            string
	Creators            []string
	Directors           []string
	Cast                []string
	MALID               int
	Anime               bool
	Demographic         string
	RetrievedAKA        string
	Keywords            string
	// LocalizedTitles maps lowercase language codes and optional regional tags
	// such as "de" or "pt-BR" to TMDB translation titles. Nil values marshal as
	// an empty JSON object for WebUI callers.
	LocalizedTitles     map[string]string
	YouTube             string
	Certification       string
	ProductionCompanies []TMDBCompany
	ProductionCountries []TMDBCountry
	Networks            []TMDBNetwork
	IMDbMismatch        bool
	MismatchedIMDbID    int
	Localized           map[string]TMDBLocalizedData
	PTBRSeasons         []TMDBSeasonSummary `json:",omitempty"`

	// SpokenLanguages is the normalized automatic title-level dialogue-language set.
	// It does not identify release tracks or override explicit corrections.
	SpokenLanguages []string `json:",omitempty"`

	// AnimeSeason records the completed AniList ranking scope. It holds a TV season
	// label, "none" for seasonless TV, or "movie". An empty scope has no completed ranking.
	AnimeSeason string `json:",omitempty"`
	// AnimeLookupPending records a failed automatic anime search that ordinary preparation can retry.
	AnimeLookupPending bool `json:",omitempty"`

	// LogoLanguagePreference identifies the order used for the retained artwork.
	LogoLanguagePreference string `json:",omitempty"`
	// LogoLookupPending records a failed artwork lookup that ordinary preparation can retry.
	LogoLookupPending bool `json:",omitempty"`
}

type TMDBLocalizedData struct {
	Title           string
	Overview        string
	EpisodeTitle    string
	EpisodeOverview string
	TrailerURL      string
	Genres          string
	ContentRating   string
	Poster          string
}

// TMDBSeasonSummary is the localized season information used in tracker descriptions.
type TMDBSeasonSummary struct {
	Name         string
	Overview     string
	AirDate      string
	Poster       string
	SeasonNumber int
	EpisodeCount *int
}

// ExtractTrackerLocalizedPTBR returns pt-BR provider data from a tracker-owned
// operation subject.
func ExtractTrackerLocalizedPTBR(subject UploadSubject) TMDBLocalizedData {
	if subject.ProviderMetadata.TMDB != nil && subject.ProviderMetadata.TMDB.Localized != nil {
		if value, ok := subject.ProviderMetadata.TMDB.Localized["pt-BR"]; ok {
			return value
		}
	}
	return TMDBLocalizedData{}
}

// MarshalJSON preserves the shared TMDBMetadata shape while emitting
// LocalizedTitles as an object instead of null.
func (m TMDBMetadata) MarshalJSON() ([]byte, error) {
	type tmdbMetadata TMDBMetadata
	payload := tmdbMetadata(m)
	if payload.LocalizedTitles == nil {
		payload.LocalizedTitles = map[string]string{}
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("api: marshal TMDB metadata: %w", err)
	}
	return data, nil
}

type TMDBCompany struct {
	ID            int
	Name          string
	LogoPath      string
	OriginCountry string
}

type TMDBCountry struct {
	ISO3166 string
	Name    string
}

type TMDBNetwork struct {
	ID            int
	Name          string
	LogoPath      string
	OriginCountry string
}

type IMDBMetadata struct {
	IMDBID           int
	IMDbIDText       string
	IMDbURL          string
	Title            string
	Year             int
	EndYear          int
	AKA              string
	Type             string
	Plot             string
	Rating           float64
	RatingCount      int
	RatingText       string
	RuntimeMinutes   int
	RuntimeText      string
	Genres           string
	Country          string
	CountryList      string
	Cover            string
	Directors        []IMDBPerson
	Creators         []IMDBPerson
	Writers          []IMDBPerson
	Stars            []IMDBPerson
	Editions         []string
	EditionDetails   map[string]IMDBEditionDetail
	Akas             []IMDBAKA
	Episodes         []IMDBEpisode
	SeasonsSummary   []IMDBSeasonSummary
	SoundMixes       []string
	TVYear           int
	OriginalLanguage string
	// SpokenLanguages contains IMDb's title-level language names for provider display.
	SpokenLanguages []string `json:",omitempty"`
	// EditionRuntimes retains each comparison row, including multiple editions
	// in the same minute. Nil marks older snapshots; empty marks a title
	// fetched with the runtime query but without conclusive rows.
	EditionRuntimes []IMDBEditionDetail `json:",omitzero"`
}

type IMDBPerson struct {
	ID   string
	Name string
}

type IMDBEditionDetail struct {
	DisplayName string
	Seconds     int
	Minutes     int
	Attributes  []string
}

type IMDBAKA struct {
	Title      string
	Country    string
	Language   string
	Attributes []string
}

type IMDBEpisode struct {
	ID          string
	Title       string
	ReleaseYear int
	ReleaseDate IMDBReleaseDate
	Season      int
	// SeasonKnown retains provider presence; false cannot prove explicit season zero.
	SeasonKnown bool
	EpisodeText string
}

type IMDBReleaseDate struct {
	Year  int
	Month int
	Day   int
}

type IMDBSeasonSummary struct {
	Season    int
	Year      int
	YearRange string
}

// TVDBEpisodeMetadata stores one TVDB episode entry for tracker payloads that
// need single-episode or season-pack episode descriptions.
type TVDBEpisodeMetadata struct {
	ID                     int
	SeasonNumber           int
	EpisodeNumber          int
	EpisodeName            string
	EpisodeNameEnglish     string
	EpisodeOverview        string
	EpisodeOverviewEnglish string
	// EpisodeAired is the TVDB air date string used in tracker descriptions.
	EpisodeAired string
	// EpisodeImage is the TVDB episode image URL when the API returned one.
	EpisodeImage string
}

// TVDBNameDisambiguation records provider evidence used to decide whether a
// TV series name needs its TVDB year and country locale.
type TVDBNameDisambiguation struct {
	// CanonicalName is the selected English series name used for comparison.
	CanonicalName string
	// SeriesYear is the selected series year used for same-year comparison.
	SeriesYear int
	// Locale is the normalized country token emitted only when IncludeLocale
	// is true.
	Locale string
	// SameNameSeries counts distinct other TVDB IDs with the same normalized
	// English primary name or alias.
	SameNameSeries int
	// SameNameAndYearSeries counts SameNameSeries entries with a matching known
	// year.
	SameNameAndYearSeries int
	// IncludeYear and IncludeLocale are the prepared naming decisions consumed
	// by tracker policies without further provider I/O.
	IncludeYear   bool
	IncludeLocale bool
	// Status records whether the general-name search evidence is complete,
	// partial, unavailable, or contradictory.
	Status MetadataEvidenceStatus
	// Source identifies the versioned disambiguation algorithm.
	Source string
}

// TVDBMetadata stores TVDB series metadata plus the selected episode and any
// episode list fetched for the selected season.
type TVDBMetadata struct {
	RemoteLinks     TVDBRemoteLinks
	TVDBID          int
	Name            string // The title from the primary series record.
	NameEnglish     string
	Overview        string
	OverviewEnglish string
	FirstAired      string
	Year            int
	// YearFromAlias reports whether Year is naming-eligible for TV release names.
	YearFromAlias bool
	// YearSource identifies the TVDB source used for Year, such as first_aired, translation_name, translation_alias, extended_alias, or slug.
	YearSource string
	// YearConfidence is "high" for explicit TVDB title/alias years and "low" for guarded slug-derived naming years.
	YearConfidence                 string
	NameDisambiguation             TVDBNameDisambiguation
	Type                           string
	Status                         string
	Network                        string
	OriginalCountry                string
	OriginalLanguage               string
	HasEnglish                     bool
	Genres                         string
	Poster                         string
	PosterThumbnail                string
	PosterThumbnailLookupAttempted bool
	Aliases                        []string
	EpisodeSeason                  int
	// EpisodeSeasonKnown retains provider presence for selected text; false cannot prove season zero.
	EpisodeSeasonKnown     bool
	EpisodeNumber          int
	EpisodeName            string
	EpisodeNameEnglish     string
	EpisodeOverview        string
	EpisodeOverviewEnglish string
	EpisodeAired           string
	// EpisodeImage is the selected episode image URL when the API returned one.
	EpisodeImage string
	// Episodes contains fetched TVDB episode entries, usually the season needed
	// by a season-pack upload.
	Episodes []TVDBEpisodeMetadata
}

type TVmazeMetadata struct {
	TVmazeID                int
	Name                    string
	Premiered               string
	Ended                   string
	Summary                 string
	Status                  string
	Type                    string
	Language                string
	Genres                  string
	Runtime                 int
	AverageRuntime          int
	Rating                  float64
	Weight                  int
	OfficialSite            string
	Country                 string
	Network                 string
	NetworkCountry          string
	NetworkLogo             string
	WebChannel              string
	WebCountry              string
	WebLogo                 string
	Poster                  string
	PosterMedium            string
	Backdrop                string
	BackdropMedium          string
	BackdropLookupAttempted bool
	IMDBID                  int
	TVDBID                  int
}

type ClientSearchResult struct {
	SourceSizeInventory        WorkflowFingerprint
	TorrentSourceSizes         []TorrentSourceSizeEvidence
	SourceSizeSearchIncomplete bool
	InfoHash                   string
	TrackerIDs                 map[string]string
	FoundTrackerMatch          bool
	TorrentComments            []TorrentMatch
	PieceSizeConstraint        string
	FoundPreferredPiece        string
	MatchedTrackers            []string
	MetadataMatchedTrackers    []string
	TorrentPath                string
	// TorrentCandidates retains alternative captured exports for later policy selection.
	TorrentCandidates []ClientTorrentCandidate
	// TorrentDataVerified reports that TorrentPath was selected from a complete
	// client record whose content path exactly matched the searched source.
	TorrentDataVerified bool
}

// ClientTorrentCandidate binds a captured metainfo artifact to its client infohash and bytes.
type ClientTorrentCandidate struct {
	// Client identifies the exporting client when source-size comparison is requested.
	Client        string
	Path          string
	InfoHash      string
	ContentSHA256 string
	// AlternativeLayout retains an export for a layout other than the requested layout.
	AlternativeLayout bool
	// NeedsTailHash means file extraction needs a new final piece hash.
	NeedsTailHash bool
}

type TorrentMatch struct {
	Hash              string
	Name              string
	SavePath          string
	ContentPath       string
	Size              int64
	Category          string
	Seeders           int64
	Tracker           string
	HasWorkingTracker bool
	Comment           string
	TrackerURLsRaw    []string
	TrackerURLs       []TrackerMatch
	// MatchedTrackers identifies tracker URLs even when no tracker ID was extracted.
	MatchedTrackers []string
	HasTracker      bool
}

type TrackerMatch struct {
	ID        string
	TrackerID string
}

// ReleaseInfo carries canonical release fields to operations. Preparation also
// uses it privately for detached release-name parser evidence.
// Codec, Audio, HDR, Language, and Ext retain parser tokens for naming
// transformations; operations must use resolved media fields for technical facts.
type ReleaseInfo struct {
	Category     string
	Type         string
	Artist       string
	Title        string
	Subtitle     string
	Alt          string
	Year         int
	Month        int
	Day          int
	Version      string
	Source       string
	Resolution   string
	Codec        []string
	Audio        []string
	HDR          []string
	Ext          string
	Language     []string
	Site         string
	Genre        string
	Channels     string
	Collection   string
	Region       string
	Size         string
	Group        string
	Disc         string
	Season       int
	Episode      int
	Presentation []string
	Cut          []string
	Edition      []string
	Other        []string

	ReleaseFeatures []ReleaseFeature
}

type TagOverride struct {
	Type            string
	Source          string
	Template        string
	PersonalRelease bool
}

// UploadSummary records completed tracker submissions and any returned registered-torrent authority.
type UploadSummary struct {
	// AcceptedAt is when the adapter confirmed success, before post-acceptance work.
	AcceptedAt       time.Time `json:"-"`
	Uploaded         int
	UploadedTorrents []UploadedTorrent
	// PendingPublication reports a successful submission awaiting tracker publication.
	// UploadedTorrents may still authorize client injection before publication.
	PendingPublication bool
}

type UploadedTorrent struct {
	Tracker     string
	TorrentID   string
	DownloadURL string
	TorrentURL  string
	TorrentPath string
}

type TrackerQuestionnaire struct {
	Tracker string
	Fields  []TrackerQuestionnaireField
}

type TrackerQuestionnaireField struct {
	// HDRGradeComparison requests conditional guidance beside the HDR analysis controls.
	HDRGradeComparison bool `json:"HDRGradeComparison,omitempty"`
	// NeedsReview requests correction even when a previous answer is nonempty or optional.
	NeedsReview bool `json:"NeedsReview,omitempty"`
	Key         string
	Label       string
	Kind        string
	Options     []string
	Value       string
	Placeholder string
	Help        string
	Required    bool
	// DuplicateOverrideInput marks a confirmation or follow-up for an explicit duplicate override.
	DuplicateOverrideInput bool `json:"DuplicateOverrideInput,omitempty"`
}

// TorrentArtifact is an exact reusable base metainfo reference.
type TorrentArtifact struct {
	Path          string
	InfoHash      string
	ContentSHA256 string
}

// TorrentResult carries base-artifact selections or one registered torrent
// between creation, upload, and client-injection services.
type TorrentResult struct {
	// TrackerArtifacts contains an immutable compatible base for each retained tracker.
	TrackerArtifacts map[string]TorrentArtifact
	// BaseArtifacts retains unique compatible and general-purpose variants for later reuse.
	BaseArtifacts []TorrentArtifact
	Path          string
	InfoHash      string
	URL           string
	Tracker       string
	CrossSeed     bool
	// VerifyInjection requires proof that qBittorrent has the local artifact's
	// infohash and required announce URLs instead of trusting its add response.
	// URL-only qBittorrent adds cannot provide that proof. Workflow callers set
	// this explicitly; false preserves legacy qBittorrent add behavior.
	VerifyInjection bool
	// ExpectedContentSHA256 binds a dry-run injection to the admitted local metainfo bytes.
	ExpectedContentSHA256 string `json:"-"`
	// UploadAcceptedAt anchors the injection delay for a newly accepted upload.
	UploadAcceptedAt time.Time `json:"-"`
	// PendingPublication owns an unpublished generated file, never a reused artifact.
	PendingPublication TorrentPublication `json:"-"`
	// RehashedTrackers lists selected trackers whose preparation required the
	// created base torrent and should be scheduled after reusable uploads.
	RehashedTrackers []string
	// SkippedTrackers lists selected trackers omitted by SkipIfRehashTrackers.
	// Path can be empty when every selected tracker was skipped.
	SkippedTrackers []string
}

// TorrentPublication owns a generated artifact until it is published or discarded.
type TorrentPublication interface {
	Publish() (string, error)
	Discard() error
}
