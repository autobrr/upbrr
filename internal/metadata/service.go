// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/internal/logging"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	"github.com/autobrr/upbrr/internal/clientdiscovery"
	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/filesystem"
	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/internal/metadata/bluraycom"
	"github.com/autobrr/upbrr/internal/metadata/discparse"
	"github.com/autobrr/upbrr/internal/metadata/mediainfo"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/metadata/progress"
	"github.com/autobrr/upbrr/internal/metadata/seasonep"
	paths "github.com/autobrr/upbrr/internal/pathing/layout"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/services/bdinfo"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerdata "github.com/autobrr/upbrr/internal/trackers/data"
	"github.com/autobrr/upbrr/pkg/api"
)

// Service collects source-scoped metadata evidence for canonical preparation.
// Optional providers and client discovery are installed through [Option] values.
type Service struct {
	repo                repository
	tagsPath            string
	scene               SceneDetector
	mi                  mediainfo.Exporter
	bdinfo              *bdinfo.Service
	logger              api.Logger
	cacheDir            string
	nfoDir              string
	cfg                 config.Config
	tmdb                TMDBClient
	anilist             AniListClient
	imdb                IMDBClient
	tvdb                TVDBClient
	tvmaze              TVmazeClient
	sonarr              ArrLookupClient
	radarr              ArrLookupClient
	tracker             TrackerDataLookup
	bluray              *bluraycom.Client
	registry            *trackers.Registry
	clients             *clientdiscovery.Module
	clientsMu           sync.Mutex
	providerSearchInit  sync.Once
	providerSearchGate  chan struct{}
	providerSearchCache map[api.ProviderSearchRequest]providerSearchCacheEntry
}

type repository interface {
	GetByPath(context.Context, string) (api.FileMetadata, error)
	Save(context.Context, api.FileMetadata) error
	GetExternalIdentity(context.Context, string) (api.ExternalIdentity, error)
	GetExternalMetadata(context.Context, string) (api.SourceScopedMetadata, error)
	SaveDVDMediaInfo(context.Context, api.DVDMediaInfo) error
	GetPlaylistSelection(context.Context, string) (api.PlaylistSelection, error)
	SavePlaylistSelection(context.Context, string, string, []string, bool) error
	GetTrackerTimestamp(context.Context, string) (time.Time, error)
	SaveTrackerTimestamp(context.Context, api.TrackerTimestamp) error
	SaveTrackerMetadata(context.Context, api.TrackerMetadata) error
	ListTrackerMetadataByPath(context.Context, string) ([]api.TrackerMetadata, error)
	SaveTrackerRuleFailures(context.Context, string, string, []api.TrackerRuleFailure) error
}

type cachedBDMVSummary struct {
	Playlist    string
	Summary     string
	ExtSummary  string
	FullSummary string
	SummaryPath string
	ExtPath     string
	FullPath    string
}

type bdmvSummaryCache struct {
	Entries map[string]cachedBDMVSummary
}

var bdmvSummaryPlaylistPattern = regexp.MustCompile(`(?mi)^Playlist:\s*(.+?)\s*$`)

var (
	discoverBDMVPlaylists = filesystem.DiscoverPlaylists
	parseBDMVPlaylist     = filesystem.ParseMPLS
	executePlaylistBDInfo = func(svc *bdinfo.Service, ctx context.Context, bdmvPath string, playlistFile string, outputPath string, summaryOnly bool) (string, error) {
		return svc.ExecuteForPlaylist(ctx, bdmvPath, playlistFile, outputPath, summaryOnly)
	}
	executeFullBDInfoScan = func(svc *bdinfo.Service, ctx context.Context, bdmvPath string, outputDir string, selected ...string) (bdinfo.ScanResult, error) {
		return svc.ExecuteFullScan(ctx, bdmvPath, outputDir, selected...)
	}
	parseBDInfoOutput = func(svc *bdinfo.Service, ctx context.Context, filePath string) (map[string]any, error) {
		return svc.ParseOutput(ctx, filePath)
	}
)

// TrackerDataLookup provides optional remote enrichment for one tracker
// candidate. Implementations receive the operation's ID-only and image-retention
// policy; persistence and cross-tracker selection remain owned by [Service].
type TrackerDataLookup interface {
	CacheKey(tracker, trackerID string, subject api.UploadSubject, searchFileName string, onlyID, keepImages bool) any
	Lookup(
		ctx context.Context,
		tracker string,
		trackerID string,
		subject api.UploadSubject,
		searchFileName string,
		onlyID bool,
		keepImages bool,
	) (trackerdata.Result, error)
}

// ArrLookupClient returns non-authoritative source-path evidence from an Arr
// service. An empty result means the source was not matched.
type ArrLookupClient interface {
	Lookup(ctx context.Context, meta preparationstate.State) (ArrLookupResult, error)
}

// Option configures a Service during construction. Options run in caller order;
// later options may replace earlier dependencies.
type Option func(*Service)

// WithTagsPathFromDB derives the optional tag-override file from dbPath.
func WithTagsPathFromDB(dbPath string) Option {
	return func(s *Service) {
		s.tagsPath = resolveTagsPath(dbPath)
	}
}

// WithSceneDetector installs an explicit detector. A non-nil detector is used
// even when configured scene detection is disabled; nil permits the
// config-gated default.
func WithSceneDetector(detector SceneDetector) Option {
	return func(s *Service) {
		s.scene = detector
	}
}

// WithLogger installs the service logger; nil is normalized to [api.NopLogger].
func WithLogger(logger api.Logger) Option {
	return func(s *Service) {
		s.logger = logger
	}
}

// WithMediaInfoExporter installs the MediaInfo exporter; nil permits the
// construction-time default.
func WithMediaInfoExporter(exporter mediainfo.Exporter) Option {
	return func(s *Service) {
		s.mi = exporter
	}
}

// WithConfig copies cfg for provider, path, and policy decisions.
func WithConfig(cfg config.Config) Option {
	return func(s *Service) {
		s.cfg = cfg
	}
}

// WithTrackerRegistry supplies tracker policies and factories and enables the
// default tracker-data client when no explicit lookup is installed.
func WithTrackerRegistry(registry *trackers.Registry) Option {
	return func(s *Service) { s.registry = registry }
}

// WithClientDiscovery installs canonical preparation-time client discovery.
func WithClientDiscovery(discovery *clientdiscovery.Module) Option {
	return func(s *Service) { s.clients = discovery }
}

// WithTMDBClient also installs client as the AniList provider when it implements
// [AniListClient] and no earlier option supplied one.
func WithTMDBClient(client TMDBClient) Option {
	return func(s *Service) {
		s.tmdb = client
		if anilistClient, ok := client.(AniListClient); ok && s.anilist == nil {
			s.anilist = anilistClient
		}
	}
}

// WithAniListClient explicitly replaces the current AniList provider, including
// one inferred by an earlier [WithTMDBClient] option.
func WithAniListClient(client AniListClient) Option {
	return func(s *Service) {
		s.anilist = client
	}
}

func WithIMDBClient(client IMDBClient) Option {
	return func(s *Service) {
		s.imdb = client
	}
}

func WithTVDBClient(client TVDBClient) Option {
	return func(s *Service) {
		s.tvdb = client
	}
}

func WithTVmazeClient(client TVmazeClient) Option {
	return func(s *Service) {
		s.tvmaze = client
	}
}

func WithSonarrClient(client ArrLookupClient) Option {
	return func(s *Service) {
		s.sonarr = client
	}
}

func WithRadarrClient(client ArrLookupClient) Option {
	return func(s *Service) {
		s.radarr = client
	}
}

func WithBDInfoService(bi *bdinfo.Service) Option {
	return func(s *Service) {
		s.bdinfo = bi
	}
}

func WithTrackerDataLookup(lookup TrackerDataLookup) Option {
	return func(s *Service) {
		s.tracker = lookup
	}
}

func WithBlurayClient(client *bluraycom.Client) Option {
	return func(s *Service) {
		s.bluray = client
	}
}

// WithSRRDBPaths derives the scene cache and NFO directories from dbPath and may
// create the private cache directory during construction.
func WithSRRDBPaths(dbPath string) Option {
	return func(s *Service) {
		cacheDir, nfoDir := resolveSRRDBPaths(dbPath)
		s.cacheDir = cacheDir
		s.nfoDir = nfoDir
	}
}

// NewService applies non-nil options in order, then installs default logging,
// MediaInfo, configured scene detection, tracker lookup, and Blu-ray providers.
// Resolving default scene paths may create private cache directories.
func NewService(repo repository, opts ...Option) *Service {
	service := &Service{repo: repo, logger: api.NopLogger{}}
	for _, opt := range opts {
		if opt != nil {
			opt(service)
		}
	}
	if service.logger == nil {
		service.logger = api.NopLogger{}
	}
	if service.mi == nil {
		service.mi = mediainfo.NewService(service.logger, nil)
	}
	if service.tagsPath == "" {
		service.tagsPath = resolveTagsPath("")
	}
	if service.cacheDir == "" || service.nfoDir == "" {
		cacheDir, nfoDir := resolveSRRDBPaths("")
		service.cacheDir = cacheDir
		service.nfoDir = nfoDir
	}
	// Scene detection adds srrdb network fan-out to every prepared item, so it is
	// gated by config (default on). Disabling it makes zero srrdb requests; an
	// explicitly injected detector (WithSceneDetector) is always honored.
	if service.scene == nil && service.cfg.MainSettings.SceneDetection {
		detector := newSRRDBDetector(nil, "", service.cacheDir, service.nfoDir)
		detector.logger = service.logger
		service.scene = detector
	}
	if service.tracker == nil && service.registry != nil {
		service.tracker = trackerdata.NewClientWithRegistry(service.cfg, service.logger, nil, service.registry)
	}
	if service.bluray == nil {
		service.bluray = bluraycom.NewClient(nil, service.logger)
	}
	return service
}

func resolveTagsPath(dbPath string) string {
	path, err := tagOverridesPath(dbPath)
	if err != nil {
		return ""
	}
	return path
}

func tagOverridesPath(dbPath string) (string, error) {
	root, err := db.RootDir(dbPath)
	if err != nil {
		return "", fmt.Errorf("metadata: resolve tag overrides root: %w", err)
	}
	return filepath.Join(root, "tags.json"), nil
}

func resolveSRRDBPaths(dbPath string) (string, string) {
	cacheRoot, err := db.Subdir(dbPath, "cache")
	if err != nil {
		return "", ""
	}
	nfoRoot, err := db.Subdir(dbPath, "nfo")
	if err != nil {
		return cacheRoot, ""
	}
	cacheDir := filepath.Join(cacheRoot, "srrdb")
	_ = os.MkdirAll(cacheDir, 0o700)
	return cacheDir, nfoRoot
}

func cloneTrackerIDs(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		normalizedKey := strings.ToLower(strings.TrimSpace(key))
		normalizedValue := strings.TrimSpace(value)
		if normalizedKey == "" || normalizedValue == "" {
			continue
		}
		cloned[normalizedKey] = normalizedValue
	}
	if len(cloned) == 0 {
		return nil
	}
	return cloned
}

// collectSourceEvidence validates source resources, resolves Blu-ray selection,
// and gathers filesystem evidence before provider and client enrichment.
func (s *Service) collectSourceEvidence(ctx context.Context, request preparationstate.Request) (result preparationstate.State, err error) {
	var meta preparationstate.State
	logger := logging.FromContext(ctx, s.logger)

	reportBDInfo := func(status api.PreparationProgressStatus, message string) {
		api.EmitPreparationProgress(ctx, api.NewPreparationProgressUpdate(api.PreparationPhaseBDInfo, status, message))
	}
	defer func() {
		if err != nil {
			for _, disc := range meta.Discs {
				preparationstate.ReleaseHDRCaptures(disc.HDRCaptures)
			}
			logger.Warnf("metadata: preparation blocked err=%s", redaction.RedactValue(err.Error(), nil))
		}
	}()

	select {
	case <-ctx.Done():
		return preparationstate.State{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	logger.Debugf("metadata: preparing source")
	if s.repo == nil {
		return preparationstate.State{}, errors.New("metadata: repository not configured")
	}

	input := request.Input
	primary := strings.TrimSpace(request.Layout.SourcePath)
	if primary == "" {
		return preparationstate.State{}, fmt.Errorf("metadata: empty primary path: %w", internalerrors.ErrInvalidInput)
	}

	absPath, err := filepath.Abs(primary)
	if err != nil {
		return preparationstate.State{}, fmt.Errorf("metadata: resolve path: %w", err)
	}
	primary = absPath
	logger.Debugf("metadata: primary path resolved to %s", primary)

	normalizedPaths := []string{primary}
	logger.Tracef("metadata: normalized path %s", primary)

	meta = preparationstate.State{
		MetadataRequirements:      input.MetadataRequirements,
		ExternalFreshness:         input.ExternalFreshness,
		SourceFingerprint:         request.SourceFingerprint,
		IdentitySourceFingerprint: request.IdentitySourceFingerprint,
		SourcePath:                primary,
		SourceLookupURL:           strings.TrimSpace(input.Instructions.SourceLookup),
		Bluray:                    input.Instructions.Bluray,
		BlurayDetails:             input.Controls.BlurayDetails,
		Paths:                     normalizedPaths,
		Policy: preparationstate.CollectionPolicy{
			OnlyID:          input.Policy.OnlyID,
			KeepFolder:      input.Policy.KeepFolder,
			KeepImages:      input.Policy.KeepImages,
			InteractionMode: input.Controls.Interaction,
		},
		TrackerIDs:           cloneTrackerIDs(input.Instructions.TrackerIDs),
		IdentityResetFields:  slices.Clone(request.IdentityResetFields),
		MetadataOverrides:    input.Instructions.Metadata,
		ExternalIDOverrides:  input.Instructions.Identity,
		ReleaseNameOverrides: input.Instructions.ReleaseName,
	}
	lookupURL, _ := url.Parse(meta.SourceLookupURL)
	if raw := meta.SourceLookupURL; lookupURL != nil &&
		(strings.EqualFold(lookupURL.Hostname(), "www.blu-ray.com") || strings.EqualFold(lookupURL.Hostname(), "blu-ray.com")) {
		if _, _, parseErr := providerid.ParseBlurayRelease(raw); parseErr != nil {
			return preparationstate.State{}, fmt.Errorf("metadata: parse Blu-ray source URL: %w", parseErr)
		}
		if meta.Bluray == nil {
			meta.Bluray = &api.BluraySelection{Mode: "manual", Release: raw}
		}
		meta.SourceLookupURL = ""
	}
	applySourceLookupOverrideWithRegistry(&meta, s.registry)
	meta.Release = ParseReleaseInfo(primary)
	if err := validateReleaseNameFactInstructions(input.Instructions.ReleaseName); err != nil {
		return preparationstate.State{}, err
	}

	discType := request.Layout.DiscType
	meta.DiscType = discType
	if discType != "" {
		logger.Debugf("metadata: detected disc type %s", discType)
	}

	if discType != "" {
		if discType == "BDMV" && s.bdinfo != nil {
			reportBDInfo(api.PreparationProgressRunning, "Analyzing selected Blu-ray playlists.")
		}
		if derr := s.collectDiscEvidence(ctx, request, &meta); derr != nil {
			if discType == "BDMV" && s.bdinfo != nil {
				if errors.Is(derr, context.Canceled) || errors.Is(derr, context.DeadlineExceeded) {
					reportBDInfo(api.PreparationProgressCanceled, "Blu-ray analysis canceled.")
				} else {
					reportBDInfo(api.PreparationProgressFailed, "Blu-ray analysis failed.")
				}
			}
			return preparationstate.State{}, derr
		}
		if discType == "BDMV" {
			if s.bdinfo == nil {
				api.SkipPreparationProgress(ctx, api.PreparationPhaseBDInfo, "Blu-ray analysis is unavailable.")
			} else {
				reportBDInfo(api.PreparationProgressCompleted, "Blu-ray analysis complete.")
			}
		}
	}

	if discType == "" {
		video, filelist, err := filesystem.CollectVideoFiles(ctx, primary, false)
		if err != nil {
			return preparationstate.State{}, fmt.Errorf("metadata: collect video files: %w", err)
		}
		meta.VideoPath = video
		meta.FileList = filelist
		logger.Debugf("metadata: collected %d video files", len(filelist))
	}

	applySeasonEpisodeMetadata(&meta, seasonep.Extract(primary, meta), logger)
	if discType == "" && meta.TVPack {
		// Select before MediaInfo so timing and all screenshot paths use the
		// same first episode, even with unpadded numbers or differing prefixes.
		var first api.ReleaseInfo
		for _, file := range meta.FileList {
			candidate := ParseReleaseInfo(file)
			if candidate.Episode <= 0 || meta.SeasonInt > 0 && candidate.Season != meta.SeasonInt {
				continue
			}
			if first.Episode == 0 || candidate.Season < first.Season || candidate.Season == first.Season && candidate.Episode < first.Episode {
				first = candidate
				meta.VideoPath = file
			}
		}
		logger.Debugf("metadata: TV pack media source selected path=%s season=%d episode=%d", meta.VideoPath, first.Season, first.Episode)
	}
	release := ParseReleaseInfo(primary)
	meta.Release = release

	packageFiles := meta.FileList
	if request.Input.Policy.IncludeSRT {
		selection, err := filesWithSRT(request.Manifest, meta.FileList, discType != "" || meta.TVPack)
		if err != nil {
			return preparationstate.State{}, err
		}
		packageFiles = selection.files
		meta.ExternalSubtitleLanguages = selection.languages
		meta.UnknownExternalSubtitleLanguage = selection.unknownLanguages
	}
	size, err := filesystem.SourceSize(ctx, primary, meta.DiscType, packageFiles, meta.VideoPath)
	if err != nil {
		return preparationstate.State{}, fmt.Errorf("metadata: source size: %w", err)
	}
	meta.SourceSize = size
	meta.PackageInventory, err = torrent.ResolvePackageInventory(api.TorrentSubject{
		SourcePath: primary,
		DiscType:   meta.DiscType,
		FileList:   packageFiles,
		KeepFolder: request.Input.Policy.KeepFolder && !meta.TVPack,
	})
	if err != nil {
		return preparationstate.State{}, fmt.Errorf("metadata: package inventory: %w", err)
	}
	if meta.TVPack {
		meta.EpisodeCoverage = seasonep.Coverage(
			meta.SeasonInt,
			meta.SeasonInt > 0 || meta.HasExplicitSeasonZero(),
			primary,
			meta.PackageInventory.Files,
			meta.PackageInventory.Status,
		)
	}
	applyDVDCapacity(&meta)
	logger.Debugf("metadata: source size %d bytes", size)

	storedInfoHash := ""
	if existing, err := s.repo.GetByPath(ctx, primary); err == nil {
		meta.StoredUpdatedAt = existing.UpdatedAt
		if metadataFingerprintMatches(primary, meta, existing) {
			meta.StoredDataFresh = true
			meta.StoredInfoHash = strings.TrimSpace(existing.InfoHash)
			storedInfoHash = meta.StoredInfoHash
			logger.Debugf("metadata: reusing stored metadata snapshot for %s", primary)
		} else {
			logger.Debugf("metadata: stored metadata stale for %s; recomputing", primary)
		}
	} else if !errors.Is(err, internalerrors.ErrNotFound) {
		return preparationstate.State{}, fmt.Errorf("metadata: lookup: %w", err)
	}

	if meta.StoredDataFresh {
		fingerprint := cmp.Or(meta.IdentitySourceFingerprint, meta.SourceFingerprint)
		var storedIdentity api.ExternalIdentity
		if storedIDs, err := s.repo.GetExternalIdentity(ctx, primary); err == nil {
			storedIdentity = storedIDs
			meta.Identity = externalidentity.StoredIdentityForSource(
				storedIDs.WithoutResetPins(meta.IdentityResetFields), primary, fingerprint, meta.ExternalIDOverrides,
			)
		} else if !errors.Is(err, internalerrors.ErrNotFound) {
			return preparationstate.State{}, fmt.Errorf("metadata: external ids lookup: %w", err)
		}
		if storedMeta, err := s.repo.GetExternalMetadata(ctx, primary); err == nil {
			meta.ProviderMetadata = externalidentity.StoredMetadataForSource(storedMeta, storedIdentity, primary, fingerprint)
		} else if !errors.Is(err, internalerrors.ErrNotFound) {
			return preparationstate.State{}, fmt.Errorf("metadata: external metadata lookup: %w", err)
		}
	}

	// Scene detection runs during fact derivation after provider evidence and
	// rebuilt naming are available. Running it here would miss renamed releases.
	if release.Title != "" || release.Alt != "" || release.Subtitle != "" || release.Artist != "" || release.Year != 0 || release.Month != 0 ||
		release.Day != 0 ||
		release.Source != "" ||
		release.Resolution != "" ||
		release.Ext != "" ||
		release.Site != "" ||
		release.Genre != "" ||
		release.Channels != "" ||
		release.Collection != "" ||
		release.Region != "" ||
		release.Size != "" ||
		release.Group != "" ||
		release.Disc != "" ||
		release.Type != "" ||
		release.Category != "" ||
		len(release.Codec) > 0 ||
		len(release.Audio) > 0 ||
		len(release.HDR) > 0 ||
		len(release.Language) > 0 {
		logger.Tracef(
			"metadata: release parsed category=%q type=%q artist=%q title=%q subtitle=%q alt=%q year=%d month=%d day=%d source=%q resolution=%q codec=%v audio=%v hdr=%v ext=%q language=%v site=%q genre=%q channels=%q collection=%q region=%q size=%q group=%q disc=%q",
			release.Category,
			release.Type,
			release.Artist,
			release.Title,
			release.Subtitle,
			release.Alt,
			release.Year,
			release.Month,
			release.Day,
			release.Source,
			release.Resolution,
			release.Codec,
			release.Audio,
			release.HDR,
			release.Ext,
			release.Language,
			release.Site,
			release.Genre,
			release.Channels,
			release.Collection,
			release.Region,
			release.Size,
			release.Group,
			release.Disc,
		)
	}
	if len(release.Edition) > 0 || len(release.Other) > 0 {
		logger.Tracef("metadata: release editions=%v other=%v", release.Edition, release.Other)
	}
	if release.Group != "" {
		meta.Tag = "-" + release.Group
	}

	select {
	case <-ctx.Done():
		return preparationstate.State{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	if s.tagsPath != "" {
		if tag, override, err := ApplyTagOverrides(primary, meta.Tag, s.tagsPath); err == nil {
			meta.Tag = tag
			meta.TagOverride = override
			if override != nil {
				logger.Debugf("metadata: tag override applied")
				if strings.TrimSpace(override.Source) != "" {
					meta.Release.Source = override.Source
				}
				if strings.TrimSpace(override.Type) != "" {
					meta.Release.Type = override.Type
				}
				if strings.TrimSpace(override.Template) != "" {
					meta.DescriptionTemplate = override.Template
				}
				if override.PersonalRelease {
					meta.PersonalRelease = true
				}
			}
		}
	}

	if s.mi != nil && discType == "" {
		tmpRoot, err := db.Subdir(s.cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			return preparationstate.State{}, fmt.Errorf("metadata: tmp dir: %w", err)
		}
		// Share the primary report with explicit inspection, bound to this source version.
		fingerprint := request.SourceFingerprint
		if request.Input.VerifiedSource != nil {
			fingerprint += ":" + request.Input.VerifiedSource.Identity.Digest
		}
		meta.MediaInspectionFingerprint = fingerprint
		miProgress := progress.Begin(ctx, "Inspect primary MediaInfo reports")
		miResult, err := s.mi.Export(ctx, mediainfo.Request{
			SourcePath:        meta.SourcePath,
			DiscType:          meta.DiscType,
			VideoPath:         meta.VideoPath,
			TempRoot:          tmpRoot,
			SourceFingerprint: fingerprint,
			Release:           meta.Release,
		})
		miMessage := "MediaInfo reports ready (retained or inspected)."
		if err != nil {
			miMessage = "MediaInfo inspection failed."
		}
		miProgress.Finish(miMessage, err != nil)
		if err != nil {
			return preparationstate.State{}, fmt.Errorf("metadata: mediainfo: %w", err)
		}
		meta.MediaInfoJSONPath = miResult.JSONPath
		doc, err := loadMediaInfoDoc(miResult.JSONPath)
		if err != nil {
			return preparationstate.State{}, err
		}
		// The selected episode is authoritative; siblings have no inspection evidence.
		evidence := mediafacts.HDRSourceFromMediaInfo(doc)
		meta.HDRFileEligibility = map[string]bool{meta.VideoPath: evidence.UniqueHEVC && evidence.HDR10Plus}
		meta.HDRFileEvidence = map[string]api.HDRSourceEvidence{meta.VideoPath: evidence}
		meta.MediaInfoTextPath = miResult.TextPath
		meta.DVDIFOPath = miResult.IFOPath
		meta.DVDVOBPath = miResult.VOBPath
		meta.DVDVOBSet = miResult.VOBSet
		meta.DVDVOBMediaInfoJSON = miResult.VOBJSON
		meta.DVDVOBMediaInfoText = miResult.VOBText
		if strings.EqualFold(meta.DiscType, "DVD") {
			dvdDetails := extractDVDMediaInfo(meta)
			dvdDetails.SourcePath = meta.SourcePath
			dvdDetails.IFOPath = miResult.IFOPath
			dvdDetails.VOBPath = miResult.VOBPath
			dvdDetails.VOBSet = miResult.VOBSet
			dvdDetails.MediaInfoJSON = meta.MediaInfoJSONPath
			dvdDetails.MediaInfoText = meta.MediaInfoTextPath
			dvdDetails.VOBMediaInfoRaw = metautil.FirstNonEmptyTrimmed(strings.TrimSpace(miResult.VOBText), strings.TrimSpace(miResult.VOBJSON))
			dvdDetails.UpdatedAt = time.Now().UTC()
			if err := s.repo.SaveDVDMediaInfo(ctx, dvdDetails); err != nil {
				return preparationstate.State{}, fmt.Errorf("metadata: persist dvd mediainfo: %w", err)
			}
		}
	}

	select {
	case <-ctx.Done():
		return preparationstate.State{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	select {
	case <-ctx.Done():
		return preparationstate.State{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}
	if err := s.repo.Save(ctx, db.FileMetadata{
		Path:       primary,
		InfoHash:   storedInfoHash,
		UpdatedAt:  time.Now().UTC(),
		DiscType:   meta.DiscType,
		VideoPath:  meta.VideoPath,
		FileList:   meta.FileList,
		SourceSize: meta.SourceSize,
		Category:   api.NormalizeCategory(meta.Release.Category),
		Type:       meta.Release.Type,
		Artist:     meta.Release.Artist,
		Title:      meta.Release.Title,
		Subtitle:   meta.Release.Subtitle,
		Alt:        meta.Release.Alt,
		Year:       meta.Release.Year,
		Month:      meta.Release.Month,
		Day:        meta.Release.Day,
		Source:     meta.Release.Source,
		Resolution: meta.Release.Resolution,
		Codec:      meta.Release.Codec,
		Audio:      meta.Release.Audio,
		HDR:        meta.Release.HDR,
		Ext:        meta.Release.Ext,
		Language:   meta.Release.Language,
		Site:       meta.Release.Site,
		Genre:      meta.Release.Genre,
		Channels:   meta.Release.Channels,
		Collection: meta.Release.Collection,
		Region:     meta.Release.Region,
		Size:       meta.Release.Size,
		Group:      meta.Release.Group,
		Disc:       meta.Release.Disc,
		Cut:        meta.Release.Cut,
		Edition:    meta.Release.Edition,
		Other:      meta.Release.Other,
	}); err != nil {
		return preparationstate.State{}, fmt.Errorf("metadata: persist: %w", err)
	}
	logger.Debugf("metadata: persisted metadata for %s", primary)

	return meta, nil
}

func (s *Service) collectDiscEvidence(
	ctx context.Context,
	request preparationstate.Request,
	meta *preparationstate.State,
) (resultErr error) {
	logger := logging.FromContext(ctx, s.logger)

	if meta == nil || len(request.Layout.Discs) == 0 {
		return fmt.Errorf("metadata: disc resources are unavailable: %w", internalerrors.ErrInvalidInput)
	}

	selectedByDisc := map[string][]api.PlaylistInfo{}
	if request.Layout.DiscType == "BDMV" {
		selected, err := s.resolveBDMVPlaylistSelection(ctx, request)
		if err != nil {
			return err
		}
		meta.SelectedBDMVPlaylists = selected
		for _, playlist := range selected {
			selectedByDisc[playlist.DiscID] = append(selectedByDisc[playlist.DiscID], playlist)
		}
	}

	var tmpRoot string
	var releaseTemp string
	if s.bdinfo != nil || s.mi != nil {
		var err error
		tmpRoot, err = db.Subdir(s.cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			return fmt.Errorf("metadata: resolve tmp root: %w", err)
		}
		releaseTemp, _, err = paths.ReleaseTempDir(tmpRoot, *meta, meta.SourcePath)
		if err != nil {
			return fmt.Errorf("metadata: resolve release temp dir: %w", err)
		}
	}

	resources := make([]preparationstate.DiscResource, 0, len(request.Layout.Discs))
	var dvdPrimarySelected bool
	for discIndex, disc := range request.Layout.Discs {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("metadata: disc analysis canceled: %w", err)
		}
		resource := preparationstate.DiscResource{
			BluRayISO: disc.Image,
			ID:        disc.ID,
			Name:      disc.Name,
			Type:      disc.Type,
			Root:      disc.Root,
		}
		defer func() {
			if resultErr != nil {
				preparationstate.ReleaseHDRCaptures(resource.HDRCaptures)
			}
		}()
		artifactDir := ""
		if releaseTemp != "" {
			var err error
			artifactDir, err = paths.DiscTempDir(releaseTemp, disc.ID)
			if err != nil {
				return fmt.Errorf("metadata: resolve disc artifact directory: %w", err)
			}
			if disc.Image {
				if strings.TrimSpace(request.SourceFingerprint) == "" {
					return errors.New("metadata: ISO reports require a verified source fingerprint")
				}
				// Legacy caches are not source-bound. Keep ISO reports in an exact
				// fingerprint namespace so restarts reuse unchanged evidence only.
				fingerprint := sha256.Sum256([]byte(request.SourceFingerprint))
				artifactDir = filepath.Join(artifactDir, fmt.Sprintf("iso-%x", fingerprint))
			}
			if err := os.MkdirAll(artifactDir, 0o700); err != nil {
				return fmt.Errorf("metadata: create disc artifact directory: %w", err)
			}
		}

		if disc.Type == "BDMV" {
			resource.SelectedPlaylists = append([]api.PlaylistInfo(nil), selectedByDisc[disc.ID]...)
			if len(resource.SelectedPlaylists) == 0 {
				return &api.InvalidPlaylistSelectionError{Reason: "at least one playlist must be selected for every disc"}
			}
			playlistFiles := playlistNames(resource.SelectedPlaylists)
			if disc.Image {
				if s.bdinfo == nil {
					return errors.New("metadata: BDInfo is required to validate a decrypted 3D Blu-ray ISO")
				}
				resource.FileList = []string{disc.Root}
				resource.VideoPath = disc.Root
			} else {
				files, video, err := s.extractM2TSFromPlaylist(ctx, disc.Root, playlistFiles)
				if err != nil {
					logger.Debugf("metadata: failed to extract selected streams disc=%s err=%s", disc.Name, redaction.RedactValue(err.Error(), nil))
				} else {
					resource.FileList = files
					resource.VideoPath = video
				}
			}

			if s.bdinfo != nil {
				substep := fmt.Sprintf("Disc %d of %d (%d selected playlists)", discIndex+1, len(request.Layout.Discs), len(playlistFiles))
				reportDisc := func(completed int, message string) {
					update := api.NewPreparationProgressUpdate(api.PreparationPhaseBDInfo, api.PreparationProgressRunning, message)
					update.Substep = substep
					update.CompletedItems, update.TotalItems = completed, len(request.Layout.Discs)
					api.EmitPreparationProgress(ctx, update)
				}
				reportDisc(discIndex, "Checking retained reports.")
				analysisCtx := bdinfo.WithProgressReporter(ctx, func(message string) { reportDisc(discIndex, message) })
				if request.Input.Controls.CaptureHDRMetadata {
					analysisCtx = bdinfo.WithHDRCapture(
						analysisCtx,
						capturePreparedHDR(analysisCtx, &resource, artifactDir, request.SourceFingerprint),
						playlistFiles...)
				}
				outputPath, scanned, err := s.resolveOrCreateBDMVSummaries(analysisCtx, request.Input, artifactDir, disc.Root, playlistFiles)
				if err != nil {
					return fmt.Errorf("metadata: analyze BDMV disc %s: %w", disc.Name, err)
				}
				resource.Reports, err = loadBDMVDiscReports(artifactDir, resource.SelectedPlaylists)
				if err != nil {
					return err
				}
				if disc.Image {
					if err := validateISOReports(resource.Reports); err != nil {
						return err
					}
				}
				if meta.BDInfo == nil && strings.TrimSpace(outputPath) != "" {
					parsed, err := parseBDInfoOutput(s.bdinfo, ctx, outputPath)
					if err != nil {
						return fmt.Errorf("metadata: parse BDInfo: %w", err)
					}
					meta.BDInfo = parsed
				}
				message := "Selected playlist reports ready from cache."
				if scanned {
					message = "Selected playlist reports generated."
				}
				reportDisc(discIndex+1, message)
			}
		}

		if s.mi != nil && !disc.Image {
			fingerprint := request.SourceFingerprint
			if request.Input.VerifiedSource != nil {
				fingerprint += ":" + request.Input.VerifiedSource.Identity.Digest
			}
			reportDir := artifactDir
			if disc.Type != "DVD" && len(resources) == 0 {
				reportDir = releaseTemp
			}
			miProgress := progress.Begin(ctx, "Inspect disc MediaInfo reports")
			miProgress.Update(len(resources), len(request.Layout.Discs), "Reports may be retained or newly inspected.")
			result, err := s.mi.Export(ctx, mediainfo.Request{
				SourcePath:           disc.Root,
				OwnerSource:          meta.SourcePath,
				SourceFingerprint:    fingerprint,
				DiscType:             disc.Type,
				VideoPath:            resource.VideoPath,
				TempRoot:             tmpRoot,
				ArtifactDir:          reportDir,
				PreferDVDPrimaryRoot: disc.Type == "DVD" && !dvdPrimarySelected,
				Release:              meta.Release,
			})
			miMessage := "Disc MediaInfo reports ready (retained or inspected)."
			if err != nil {
				miMessage = "Disc MediaInfo inspection failed."
			} else {
				miProgress.Update(len(resources)+1, len(request.Layout.Discs), miMessage)
			}
			miProgress.Finish(miMessage, err != nil)
			if err != nil {
				return fmt.Errorf("metadata: disc MediaInfo: %w", err)
			}
			resource.MediaInfoJSONPath = result.JSONPath
			resource.MediaInfoTextPath = result.TextPath
			resource.DVDIFOPath = result.IFOPath
			resource.DVDVOBPath = result.VOBPath
			resource.DVDVOBSet = result.VOBSet
			resource.DVDVOBMediaInfoJSON = result.VOBJSON
			resource.DVDVOBMediaInfoText = result.VOBText
			if disc.Type == "DVD" {
				dvdPrimarySelected = dvdPrimarySelected || result.VOBSet != ""
				doc, err := loadMediaInfoDocFromJSONPayload(result.VOBJSON)
				if err != nil {
					return fmt.Errorf("metadata: parse DVD title MediaInfo: %w", err)
				}
				resource.DurationSeconds = mediaDurationSeconds(doc)
				if err := s.persistDiscDVDMediaInfo(ctx, *meta, resource, len(request.Layout.Discs) == 1); err != nil {
					return err
				}
			}
		}
		resources = append(resources, resource)
	}

	if request.Layout.DiscType == "DVD" && s.mi != nil && !dvdPrimarySelected {
		if err := mediainfo.WithdrawPrimaryReports(ctx, releaseTemp); err != nil {
			return fmt.Errorf("metadata: withdraw unusable DVD primary reports: %w", err)
		}
	}
	meta.Discs = resources
	applyPrimaryDiscCompatibility(meta)
	return nil
}

func loadBDMVDiscReports(dir string, playlists []api.PlaylistInfo) ([]preparationstate.DiscReportResource, error) {
	reports := make([]preparationstate.DiscReportResource, 0, len(playlists))
	for _, playlist := range playlists {
		summaryPath := paths.BDMVSummaryPath(dir, playlist.File)
		extPath := paths.BDMVExtSummaryPath(dir, playlist.File)
		fullPath := paths.BDMVFullSummaryPath(dir, playlist.File)
		summary, err := os.ReadFile(summaryPath)
		if err != nil {
			return nil, fmt.Errorf("metadata: read selected BDInfo summary: %w", err)
		}
		extended, err := os.ReadFile(extPath)
		if err != nil {
			return nil, fmt.Errorf("metadata: read selected extended BDInfo summary: %w", err)
		}
		full, err := os.ReadFile(fullPath)
		if err != nil {
			return nil, fmt.Errorf("metadata: read selected full BDInfo summary: %w", err)
		}
		reports = append(reports, preparationstate.DiscReportResource{
			Playlist:        playlist,
			Summary:         strings.TrimSpace(string(summary)),
			ExtSummary:      strings.TrimSpace(string(extended)),
			FullSummary:     strings.TrimSpace(string(full)),
			SummaryPath:     summaryPath,
			ExtSummaryPath:  extPath,
			FullSummaryPath: fullPath,
		})
	}
	return reports, nil
}

func (s *Service) persistDiscDVDMediaInfo(
	ctx context.Context,
	meta preparationstate.State,
	disc preparationstate.DiscResource,
	singleDisc bool,
) error {
	primarySourcePath := meta.SourcePath
	meta.SourcePath = disc.Root
	meta.MediaInfoJSONPath = disc.MediaInfoJSONPath
	meta.MediaInfoTextPath = disc.MediaInfoTextPath
	meta.DVDIFOPath = disc.DVDIFOPath
	meta.DVDVOBPath = disc.DVDVOBPath
	meta.DVDVOBSet = disc.DVDVOBSet
	meta.DVDVOBMediaInfoJSON = disc.DVDVOBMediaInfoJSON
	meta.DVDVOBMediaInfoText = disc.DVDVOBMediaInfoText
	details := extractDVDMediaInfo(meta)
	if singleDisc {
		details.SourcePath = primarySourcePath
	} else {
		details.SourcePath = disc.Root
	}
	details.IFOPath = disc.DVDIFOPath
	details.VOBPath = disc.DVDVOBPath
	details.VOBSet = disc.DVDVOBSet
	details.MediaInfoJSON = disc.MediaInfoJSONPath
	details.MediaInfoText = disc.MediaInfoTextPath
	details.VOBMediaInfoRaw = metautil.FirstNonEmptyTrimmed(disc.DVDVOBMediaInfoText, disc.DVDVOBMediaInfoJSON)
	details.UpdatedAt = time.Now().UTC()
	if err := s.repo.SaveDVDMediaInfo(ctx, details); err != nil {
		return fmt.Errorf("metadata: persist DVD MediaInfo: %w", err)
	}
	return nil
}

func applyPrimaryDiscCompatibility(meta *preparationstate.State) {
	if meta == nil {
		return
	}
	meta.FileList = nil
	for _, disc := range meta.Discs {
		meta.FileList = append(meta.FileList, disc.FileList...)
	}
	for _, disc := range meta.Discs {
		if disc.Type == "DVD" && strings.TrimSpace(disc.DVDVOBSet) == "" {
			continue
		}
		if len(disc.SelectedPlaylists) == 0 && strings.TrimSpace(disc.DVDVOBSet) == "" &&
			strings.TrimSpace(disc.VideoPath) == "" && strings.TrimSpace(disc.DVDIFOPath) == "" && strings.TrimSpace(disc.MediaInfoJSONPath) == "" {
			continue
		}
		meta.VideoPath = disc.VideoPath
		meta.MediaInfoJSONPath = disc.MediaInfoJSONPath
		meta.MediaInfoTextPath = disc.MediaInfoTextPath
		meta.DVDIFOPath = disc.DVDIFOPath
		meta.DVDVOBPath = disc.DVDVOBPath
		meta.DVDVOBSet = disc.DVDVOBSet
		meta.DVDVOBMediaInfoJSON = disc.DVDVOBMediaInfoJSON
		meta.DVDVOBMediaInfoText = disc.DVDVOBMediaInfoText
		return
	}
}

// dvd5CapacityThreshold is the established 4.37 GiB DVD5 boundary, in bytes.
const dvd5CapacityThreshold = 437 * (1 << 30) / 100

func applyDVDCapacity(meta *preparationstate.State) {
	if !strings.EqualFold(meta.DiscType, "DVD") || meta.SourceSize <= 0 {
		return
	}
	meta.Release.Size = "DVD9"
	if meta.SourceSize <= dvd5CapacityThreshold {
		meta.Release.Size = "DVD5"
	}
}

// sceneResultHasData reports whether a scene detector returned metadata worth
// applying even when a recoverable side-effect error was also returned.
func sceneResultHasData(result SceneResult) bool {
	return result.IsScene ||
		strings.TrimSpace(result.SceneName) != "" ||
		result.TMDBID > 0 ||
		result.IMDBID > 0 ||
		result.TVDBID > 0 ||
		result.TVmazeID > 0 ||
		result.MALID > 0 ||
		strings.TrimSpace(result.Service) != "" ||
		strings.TrimSpace(result.ServiceLongName) != "" ||
		strings.TrimSpace(result.NFOPath) != ""
}

// applySceneResult copies detector scene metadata into prepared metadata,
// preserving existing service labels unless the detector supplied them first.
func applySceneResult(meta *preparationstate.State, result SceneResult) {
	meta.Scene = result.IsScene
	meta.SceneName = result.SceneName
	applySceneGroupCasing(meta)
	meta.SceneTMDBID = result.TMDBID
	meta.SceneIMDB = result.IMDBID
	meta.SceneTVDBID = result.TVDBID
	meta.SceneTVmazeID = result.TVmazeID
	meta.SceneMALID = result.MALID
	if meta.Service == "" {
		meta.Service = strings.TrimSpace(result.Service)
	}
	if meta.ServiceLongName == "" {
		meta.ServiceLongName = strings.TrimSpace(result.ServiceLongName)
	}
	meta.SceneNFOPath = result.NFOPath
	meta.SceneNFONew = result.NFONew
	meta.SceneRenamed = result.Renamed
	meta.SceneRenamedReason = result.RenamedReason
}

// extractM2TSFromPlaylist parses selected playlist files and extracts m2ts file references.
// Returns all m2ts files and the largest one to use as VideoPath.
func (s *Service) extractM2TSFromPlaylist(ctx context.Context, bdmvPath string, playlistFiles []string) ([]string, string, error) {
	logger := logging.FromContext(ctx, s.logger)

	playlistDir := filepath.Join(bdmvPath, "PLAYLIST")
	if _, err := os.Stat(playlistDir); err != nil {
		return nil, "", fmt.Errorf("playlist directory not found: %w", err)
	}

	// Collect all m2ts files from selected playlists
	allM2TS := make(map[string]struct{})
	var largestFile string
	var largestSize int64

	for _, playlistFile := range playlistFiles {
		playlistPath := filepath.Join(playlistDir, playlistFile)
		if !strings.HasSuffix(playlistPath, ".MPLS") && !strings.HasSuffix(playlistPath, ".mpls") {
			playlistPath += ".MPLS"
		}

		// Parse the playlist file
		duration, items, err := parseBDMVPlaylist(playlistPath)
		if err != nil {
			logger.Debugf("metadata: failed to parse playlist %s: %v", playlistFile, err)
			continue
		}
		logger.Debugf("metadata: parsed playlist %s (duration=%.1fs, items=%d)", playlistFile, duration, len(items))

		// Collect m2ts files from this playlist
		for _, item := range items {
			if item.File != "" {
				allM2TS[item.File] = struct{}{}
				// Track the largest file
				if item.Size > largestSize {
					largestSize = item.Size
					largestFile = filepath.Join(bdmvPath, "STREAM", item.File)
				}
			}
		}
	}

	if len(allM2TS) == 0 {
		return nil, "", errors.New("no m2ts files found in selected playlists")
	}

	// Build full paths for all m2ts files
	m2tsFiles := make([]string, 0, len(allM2TS))
	streamDir := filepath.Join(bdmvPath, "STREAM")
	for file := range allM2TS {
		fullPath := filepath.Join(streamDir, file)
		m2tsFiles = append(m2tsFiles, fullPath)
	}

	logger.Debugf("metadata: extracted %d m2ts files from playlists, largest is %s (%d bytes)", len(m2tsFiles), filepath.Base(largestFile), largestSize)
	return m2tsFiles, largestFile, nil
}

func playlistNames(playlists []api.PlaylistInfo) []string {
	names := make([]string, 0, len(playlists))
	for _, playlist := range playlists {
		normalized := discparse.NormalizePlaylistName(playlist.File)
		if normalized == "" {
			continue
		}
		names = append(names, normalized)
	}
	return names
}

func writeSelectedPlaylistSummaries(tmpDir string, fullReport string, selected []string) (string, error) {
	reports, err := discparse.ExtractPlaylistReports(fullReport, selected)
	if err != nil {
		return "", fmt.Errorf("metadata: %w", err)
	}
	if len(reports) == 0 {
		return "", errors.New("no selected playlist reports extracted")
	}

	rawPath := filepath.Join(tmpDir, "BD_FULL.txt")
	if err := safeWriteFile(tmpDir, rawPath, []byte(fullReport)); err != nil {
		return "", fmt.Errorf("write full report: %w", err)
	}

	for _, report := range reports {
		summaryPath := paths.BDMVSummaryPath(tmpDir, report.Playlist)
		if err := safeWriteFile(tmpDir, summaryPath, []byte(strings.TrimSpace(report.Summary)+"\n")); err != nil {
			return "", fmt.Errorf("write summary %s: %w", report.Playlist, err)
		}

		extSidecarPath := paths.BDMVExtSummaryPath(tmpDir, report.Playlist)
		if err := safeWriteFile(tmpDir, extSidecarPath, []byte(strings.TrimSpace(report.ExtSummary)+"\n")); err != nil {
			return "", fmt.Errorf("write extended summary %s: %w", report.Playlist, err)
		}

		fullPath := paths.BDMVFullSummaryPath(tmpDir, report.Playlist)
		if err := safeWriteFile(tmpDir, fullPath, []byte(strings.TrimSpace(report.Raw)+"\n")); err != nil {
			return "", fmt.Errorf("write full summary %s: %w", report.Playlist, err)
		}
	}

	return paths.BDMVSummaryPath(tmpDir, reports[0].Playlist), nil
}

func writePlaylistSummaries(tmpDir string, fullReport string, playlistName string) (string, error) {
	normalized := discparse.NormalizePlaylistName(playlistName)
	if normalized == "" {
		return "", errors.New("invalid playlist name")
	}

	summary, _, extSummary := discparse.SplitBDInfoReport(fullReport)
	if strings.TrimSpace(summary) == "" {
		return "", fmt.Errorf("playlist %s did not contain a quick summary", normalized)
	}

	summaryPath := paths.BDMVSummaryPath(tmpDir, normalized)
	if err := safeWriteFile(tmpDir, summaryPath, []byte(strings.TrimSpace(summary)+"\n")); err != nil {
		return "", fmt.Errorf("write summary %s: %w", normalized, err)
	}

	extPath := paths.BDMVExtSummaryPath(tmpDir, normalized)
	if err := safeWriteFile(tmpDir, extPath, []byte(strings.TrimSpace(extSummary)+"\n")); err != nil {
		return "", fmt.Errorf("write extended summary %s: %w", normalized, err)
	}

	fullPath := paths.BDMVFullSummaryPath(tmpDir, normalized)
	if err := safeWriteFile(tmpDir, fullPath, []byte(strings.TrimSpace(fullReport)+"\n")); err != nil {
		return "", fmt.Errorf("write full summary %s: %w", normalized, err)
	}

	return summaryPath, nil
}

func writeCachedSelectedPlaylistSummaries(cache bdmvSummaryCache, selected []string) (string, error) {
	if len(selected) == 0 {
		return "", errors.New("no selected playlists")
	}
	entry, ok := cache.Entries[discparse.NormalizePlaylistName(selected[0])]
	if !ok {
		return "", fmt.Errorf("cached summary for %s not found", selected[0])
	}
	return entry.SummaryPath, nil
}

func discoverBDMVSummaryCache(tmpDir string) (bdmvSummaryCache, error) {
	cache := bdmvSummaryCache{Entries: map[string]cachedBDMVSummary{}}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		if os.IsNotExist(err) {
			return cache, nil
		}
		return cache, fmt.Errorf("read tmp dir: %w", err)
	}

	// Sidecars are optional; an unavailable root leaves their payloads empty.
	root, _ := os.OpenRoot(tmpDir)
	if root != nil {
		defer root.Close()
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "BD_SUMMARY_") || strings.HasPrefix(name, "BD_SUMMARY_EXT_") || strings.HasPrefix(name, "BD_SUMMARY_FULL_") ||
			!strings.HasSuffix(name, ".txt") {
			continue
		}
		playlistFromName := paths.BDMVPlaylistKey(strings.TrimSuffix(strings.TrimPrefix(name, "BD_SUMMARY_"), ".txt"))
		if playlistFromName == "" {
			continue
		}
		summaryPath := filepath.Join(tmpDir, name)
		summaryPayload, err := os.ReadFile(summaryPath)
		if err != nil {
			return bdmvSummaryCache{}, fmt.Errorf("read cached summary %s: %w", name, err)
		}
		playlist := parsePlaylistFromSummaryText(string(summaryPayload))
		if playlist == "" {
			continue
		}
		if playlist != playlistFromName {
			return bdmvSummaryCache{}, fmt.Errorf("cached summary filename %s does not match playlist %s", name, playlist)
		}
		if _, exists := cache.Entries[playlist]; exists {
			return bdmvSummaryCache{}, fmt.Errorf("duplicate cached playlist summary for %s", playlist)
		}
		extPath := paths.BDMVExtSummaryPath(tmpDir, playlist)
		extPayload := ""
		if extPath != "" && root != nil {
			if name, err := filepath.Rel(filepath.Clean(tmpDir), filepath.Clean(extPath)); err == nil {
				if rawExt, err := root.ReadFile(name); err == nil {
					extPayload = string(rawExt)
				}
			}
		}
		fullPath := paths.BDMVFullSummaryPath(tmpDir, playlist)
		fullPayload := ""
		if fullPath != "" && root != nil {
			if name, err := filepath.Rel(filepath.Clean(tmpDir), filepath.Clean(fullPath)); err == nil {
				if rawFull, err := root.ReadFile(name); err == nil {
					fullPayload = string(rawFull)
				}
			}
		}
		cache.Entries[playlist] = cachedBDMVSummary{
			Playlist:    playlist,
			Summary:     string(summaryPayload),
			ExtSummary:  extPayload,
			FullSummary: fullPayload,
			SummaryPath: summaryPath,
			ExtPath:     extPath,
			FullPath:    fullPath,
		}
	}

	return cache, nil
}

func parsePlaylistFromSummaryText(summary string) string {
	matches := bdmvSummaryPlaylistPattern.FindStringSubmatch(summary)
	if len(matches) != 2 {
		return ""
	}
	return discparse.NormalizePlaylistName(matches[1])
}

func missingCachedPlaylists(cache bdmvSummaryCache, selected []string) []string {
	var missing []string
	for _, playlist := range selected {
		normalized := discparse.NormalizePlaylistName(playlist)
		if normalized == "" {
			continue
		}
		if _, ok := cache.Entries[normalized]; !ok {
			missing = append(missing, normalized)
		}
	}
	return missing
}

func cachedPlaylistNames(cache bdmvSummaryCache) []string {
	names := make([]string, 0, len(cache.Entries))
	for name := range cache.Entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// resolveOrCreateBDMVSummaries reuses complete cached playlist reports or runs
// the minimum permitted BDInfo scan, requiring confirmation for partial caches.
func (s *Service) resolveOrCreateBDMVSummaries(
	ctx context.Context,
	input api.PrepareInput,
	tmpDir string,
	playlistPath string,
	selected []string,
) (string, bool, error) {
	cache, err := discoverBDMVSummaryCache(tmpDir)
	if err != nil {
		return "", false, fmt.Errorf("metadata: discover bdmv tmp cache: %w", err)
	}

	missing := missingCachedPlaylists(cache, selected)
	switch {
	case len(selected) > 0 && len(missing) == 0 && !input.Controls.CaptureHDRMetadata:
		outputPath, err := writeCachedSelectedPlaylistSummaries(cache, selected)
		if err != nil {
			return "", false, fmt.Errorf("metadata: refresh cached bdmv summaries: %w", err)
		}
		return outputPath, false, nil
	case len(missing) > 0 && len(missing) < len(selected):
		if input.Controls.Interaction != api.InteractionModeUnattended && !input.Controls.ConfirmBDMVRescan {
			return "", false, &api.BDMVRescanRequiredError{
				SourcePath:        input.SourcePath,
				SelectedPlaylists: append([]string(nil), selected...),
				CachedPlaylists:   cachedPlaylistNames(cache),
				MissingPlaylists:  missing,
			}
		}
	case len(selected) > 0 && len(missing) == len(selected):
		// No selected playlists are cached, so we need a fresh scan.
	}

	logger := logging.FromContext(ctx, s.logger)

	if len(selected) > 1 {
		logger.Debugf("metadata: executing full-disc bdinfo for %d selected playlists", len(selected))
		scanResult, berr := executeFullBDInfoScan(s.bdinfo, ctx, playlistPath, tmpDir, selected...)
		if berr != nil {
			return "", false, fmt.Errorf("metadata: bdinfo full scan failed: %w", berr)
		}
		outputPath, werr := writeSelectedPlaylistSummaries(tmpDir, scanResult.ReportText, selected)
		if werr != nil {
			return "", false, fmt.Errorf("metadata: derive playlist summaries: %w", werr)
		}
		return outputPath, true, nil
	}

	playlistName := selected[0]
	logger.Debugf("metadata: executing bdinfo for playlist %s in path %s", playlistName, playlistPath)
	fullPath := paths.BDMVFullSummaryPath(tmpDir, playlistName)
	_, berr := executePlaylistBDInfo(s.bdinfo, ctx, playlistPath, playlistName, fullPath, false)
	if berr != nil {
		return "", false, fmt.Errorf("metadata: bdinfo execution failed: %w", berr)
	}
	fullReportBytes, rerr := os.ReadFile(fullPath)
	if rerr != nil {
		return "", false, fmt.Errorf("metadata: read full bdinfo report: %w", rerr)
	}
	outputPath, werr := writePlaylistSummaries(tmpDir, string(fullReportBytes), playlistName)
	if werr != nil {
		return "", false, fmt.Errorf("metadata: write playlist summaries: %w", werr)
	}
	return outputPath, true, nil
}

func metadataFingerprintMatches(primary string, current preparationstate.State, stored db.FileMetadata) bool {
	if !pathEqualForFingerprint(primary, stored.Path) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(current.DiscType), strings.TrimSpace(stored.DiscType)) {
		return false
	}
	if current.SourceSize != 0 && stored.SourceSize != 0 && current.SourceSize != stored.SourceSize {
		return false
	}
	if strings.TrimSpace(current.VideoPath) != "" && strings.TrimSpace(stored.VideoPath) != "" &&
		!pathEqualForFingerprint(current.VideoPath, stored.VideoPath) {
		return false
	}
	if len(current.FileList) > 0 && len(stored.FileList) > 0 {
		if len(current.FileList) != len(stored.FileList) {
			return false
		}
		currentFiles := normalizePathListForFingerprint(current.FileList)
		storedFiles := normalizePathListForFingerprint(stored.FileList)
		for index := range currentFiles {
			if currentFiles[index] != storedFiles[index] {
				return false
			}
		}
	}
	return true
}

func normalizePathListForFingerprint(paths []string) []string {
	normalized := make([]string, 0, len(paths))
	for _, value := range paths {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		normalized = append(normalized, normalizePathForFingerprint(trimmed))
	}
	sort.Strings(normalized)
	return normalized
}

func pathEqualForFingerprint(left string, right string) bool {
	return normalizePathForFingerprint(left) == normalizePathForFingerprint(right)
}

func normalizePathForFingerprint(path string) string {
	normalized := filepath.ToSlash(filepath.Clean(path))
	if runtime.GOOS == "windows" {
		return strings.ToLower(normalized)
	}
	return normalized
}

func applySeasonEpisodeMetadata(meta *preparationstate.State, result seasonep.Result, logger api.Logger) {
	if meta == nil {
		return
	}

	if result.Season > 0 || result.SeasonKnown {
		meta.SeasonInt = result.Season
		meta.SeasonStr = seasonep.FormatSeason(result.Season)
		if result.Season == 0 {
			meta.SeasonStr = "S00"
		}
		if meta.Release.Season == 0 {
			meta.Release.Season = result.Season
		}
	}
	if result.Episode > 0 {
		meta.EpisodeInt = result.Episode
		meta.EpisodeStr = seasonep.FormatEpisode(result.Episode)
		if meta.Release.Episode == 0 {
			meta.Release.Episode = result.Episode
		}
	}
	if result.DailyDate != "" {
		meta.DailyEpisodeDate = result.DailyDate
	}
	meta.TVPack = result.TVPack
	meta.MultipleEpisodes = result.MultipleEpisodes

	if logger != nil && (meta.SeasonStr != "" || meta.EpisodeStr != "" || meta.DailyEpisodeDate != "" || meta.TVPack) {
		logger.Debugf(
			"metadata: parsed season/episode season=%q episode=%q daily_date=%q tv_pack=%t",
			meta.SeasonStr,
			meta.EpisodeStr,
			meta.DailyEpisodeDate,
			meta.TVPack,
		)
	}
}

func safeWriteFile(dir string, path string, data []byte) error {
	cleanDir := filepath.Clean(dir)
	cleanPath := filepath.Clean(path)
	rel, err := filepath.Rel(cleanDir, cleanPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("path traversal detected: %s is not within %s", path, dir)
	}
	//nolint:gosec // Path is validated against path traversal using filepath.Rel.
	if err := os.WriteFile(cleanPath, data, 0o600); err != nil {
		return fmt.Errorf("write file: %w", err)
	}
	return nil
}
