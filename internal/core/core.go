// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/internal/clientdiscovery"
	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/cookies"
	"github.com/autobrr/upbrr/internal/description"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/filesystem"
	"github.com/autobrr/upbrr/internal/imagehosting"
	"github.com/autobrr/upbrr/internal/metadata"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/services/audioanalysis"
	"github.com/autobrr/upbrr/internal/services/bdinfo"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/services/dvdmenus"
	"github.com/autobrr/upbrr/internal/services/hdranalysis"
	"github.com/autobrr/upbrr/internal/services/screenshots"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/internal/torrentclient"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerauth "github.com/autobrr/upbrr/internal/trackers/auth"
	dupechecking "github.com/autobrr/upbrr/internal/trackers/dupe"
	trackerimpl "github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/pkg/api"
)

const workflowPrivateVaultCleanupInterval = time.Hour

// Core composes the upload, prepared-release, duplicate-check, media,
// description, and history capabilities over one dependency snapshot. It owns
// the repository only when construction opened that repository internally.
// Input verification cancellation is retained only until admission completes.
type Core struct {
	liveTest         *api.LiveTestPolicy
	logger           api.Logger
	metadataDefaults config.MetadataConfig
	repoOwner        api.RepositoryOwner
	ownsRepo         bool
	maintenance      *RuntimeMaintenance
	ownsMaintenance  bool

	history                  *historyModule
	preparedFacts            *preparedrelease.Module
	workflow                 *releaseworkflow.Module
	media                    *mediaModule
	searchProviderCandidates func(context.Context, api.ProviderSearchRequest) (api.ProviderSearchResult, error)
	inputOpenMu              sync.Mutex
	inputOpens               map[inputOpenKey]map[*pendingInputOpen]struct{}
}

func applyMetadataDefaults(input api.PrepareInput, configured config.MetadataConfig) api.PrepareInput {
	input.Search.Skip = input.Search.Skip || configured.SkipAutoTorrent
	if strings.TrimSpace(input.Search.InfoHash) != "" {
		input.Search.IgnoreSource = false
	}
	input.Policy.KeepImages = input.Policy.KeepImages || configured.KeepImages
	input.Policy.OnlyID = input.Policy.OnlyID || configured.OnlyID
	return input
}

func applyContinuationPreparationDefaults(
	request api.ContinueReleaseWorkflowRequest,
	configured config.MetadataConfig,
) api.ContinueReleaseWorkflowRequest {
	if request.Intent.Preparation == nil {
		return request
	}
	input := applyMetadataDefaults(*request.Intent.Preparation, configured)
	request.Intent.Preparation = &input
	return request
}

// NewWithContext constructs a Core and applies ctx to initialization work such
// as opening and migrating an internally created repository. The context is not
// retained after construction.
func NewWithContext(ctx context.Context, deps api.CoreDependencies) (*Core, error) {
	return NewWithContextAndCoordinator(ctx, deps, nil)
}

// NewWithContextAndCoordinator constructs a config-scoped Core that shares the
// supplied process-lifetime workflow coordinator. A nil coordinator creates a
// standalone coordinator for callers that do not replace runtime config.
// Optional shared maintenance keeps startup cleanup and expiry work outside
// config generations; its caller must close it after the last Core retires.
func NewWithContextAndCoordinator(
	ctx context.Context,
	deps api.CoreDependencies,
	coordinator *releaseworkflow.Coordinator,
	maintenance ...*RuntimeMaintenance,
) (*Core, error) {
	if ctx == nil {
		return nil, errors.New("core: context is required")
	}
	if len(maintenance) > 1 {
		return nil, errors.New("core: at most one runtime maintenance owner is allowed")
	}
	var shared *RuntimeMaintenance
	if len(maintenance) == 1 {
		shared = maintenance[0]
	}
	return newCoreWithHooks(ctx, deps, coordinator, coreConstructionHooks{maintenance: shared})
}

type coreConstructionHooks struct {
	closeRepository func(api.RepositoryOwner) error
	maintenance     *RuntimeMaintenance
}

// RuntimeMaintenance owns startup cleanup and one expiry worker across config
// generations. Its zero value is ready for use. The caller closes shared
// maintenance before closing its repository and logger; Core closes an owner it
// creates itself. Failed construction leaves startup maintenance retryable.
type RuntimeMaintenance struct {
	mu              sync.Mutex
	startupComplete bool
	stop            context.CancelFunc
	done            <-chan struct{}
	resourcesMu     sync.Mutex
	logger          api.Logger
	vault           *releaseworkflow.PrivateArtifactVault
}

// ActivateMaintenance binds expiry cleanup to this installed generation's vault
// and logger without another startup scan or worker. Runtime replacement calls
// this before retiring the prior generation; failed candidates never call it.
func (c *Core) ActivateMaintenance() {
	c.maintenance.resourcesMu.Lock()
	defer c.maintenance.resourcesMu.Unlock()
	c.maintenance.logger = c.logger
	c.maintenance.vault = c.history.privateVault
}

func (m *RuntimeMaintenance) warnf(format string, args ...any) {
	m.resourcesMu.Lock()
	defer m.resourcesMu.Unlock()
	if m.logger != nil {
		m.logger.Warnf(format, args...)
	}
}

func (m *RuntimeMaintenance) cleanupExpired(now time.Time) error {
	m.resourcesMu.Lock()
	defer m.resourcesMu.Unlock()
	if m.vault == nil {
		// The first candidate may still be awaiting installation, or may have
		// failed activation. No config-scoped resources belong to the worker yet.
		return nil
	}
	if err := m.vault.CleanupExpired(now); err != nil {
		return fmt.Errorf("clean expired runtime resources: %w", err)
	}
	return nil
}

// Close stops the expiry worker and waits for its current cleanup to finish.
func (m *RuntimeMaintenance) Close() {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stop != nil {
		m.stop()
		<-m.done
		m.stop, m.done = nil, nil
	}
}

type metadataRepositoryView struct {
	api.MetadataEvidenceRepository
	api.ReleaseStateRepository
	api.ReleaseSelectionRepository
	api.TrackerStateRepository
}

type trackerRepositoryView struct {
	api.ReleaseSelectionRepository
	api.UploadLedgerRepository
	api.TrackerStateRepository
	api.MediaAssetRepository
}

type mediaRepositoryView struct {
	api.TrackerStateRepository
	api.MediaAssetRepository
}

// newCoreWithHooks constructs the runtime graph and closes only repositories it
// opened itself when construction fails. Hooks expose that cleanup to tests.
func newCoreWithHooks(
	ctx context.Context,
	deps api.CoreDependencies,
	coordinator *releaseworkflow.Coordinator,
	hooks coreConstructionHooks,
) (*Core, error) {
	if ctx == nil {
		return nil, errors.New("core: context is required")
	}
	maintenance := hooks.maintenance
	if maintenance == nil {
		maintenance = &RuntimeMaintenance{}
	}
	maintenance.mu.Lock()
	defer maintenance.mu.Unlock()
	startup := !maintenance.startupComplete
	logger := deps.Logger
	if logger == nil {
		logger = api.NopLogger{}
	}
	logger.Infof("core: initializing")

	var cfg config.Config
	switch typed := deps.Config.(type) {
	case nil:
		return nil, errors.New("core: config is required")
	case config.Config:
		cfg = typed
	case *config.Config:
		if typed == nil {
			return nil, errors.New("core: config is required")
		}
		cfg = *typed
	default:
		return nil, fmt.Errorf("core: unsupported config type %T", deps.Config)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("core: %w", err)
	}

	repositories := deps.Repository
	repoOwner := deps.RepositoryOwner
	ownsRepo := false
	constructionSucceeded := false
	defer func() {
		if constructionSucceeded || !ownsRepo || repoOwner == nil {
			return
		}
		if hooks.closeRepository != nil {
			_ = hooks.closeRepository(repoOwner)
			return
		}
		_ = repoOwner.Close()
	}()
	if repositories.IsZero() {
		logger.Debugf("core: opening repository")
		sqliteRepo, err := db.OpenWithLoggerContext(ctx, cfg.MainSettings.DBPath, logger)
		if err != nil {
			return nil, fmt.Errorf("core: %w", err)
		}
		repositories = sqliteRepo.RepositoryCapabilities()
		repoOwner = sqliteRepo
		ownsRepo = true
		if err := sqliteRepo.MigrateContext(ctx); err != nil {
			return nil, fmt.Errorf("core: %w", err)
		}
	}
	if err := repositories.Validate(); err != nil {
		return nil, fmt.Errorf("core: repository capabilities: %w", err)
	}
	if sqliteRepo, ok := repoOwner.(*db.SQLiteRepository); ok && !deps.SkipCookieMigration {
		if err := migrateLegacyCookies(ctx, sqliteRepo.RawDB(), cfg.MainSettings.DBPath, logger); err != nil {
			logger.Warnf("core: cookie migration failed: %v (continuing)", err)
		}
	}

	services := deps.Services
	registry, err := trackerimpl.NewRegistry()
	if err != nil {
		return nil, fmt.Errorf("core: tracker registry: %w", err)
	}
	registry, err = maybeApplyE2ENamingRegistry(registry)
	if err != nil {
		return nil, fmt.Errorf("core: e2e naming registry: %w", err)
	}
	if err := maybeApplyE2EServices(ctx, &services, cfg, repositories, registry, logger); err != nil {
		return nil, err
	}
	if services.Clients == nil {
		services.Clients = torrentclient.NewServiceWithRegistry(cfg, logger, registry, deps.LiveTest)
	}
	if deps.LiveTest != nil {
		services.Clients = clientdiscovery.WithLiveTestPolicy(services.Clients, deps.LiveTest)
	}
	hdrService := hdranalysis.New(hdranalysis.ProcessAdmission(), logger)
	clientDiscovery := clientdiscovery.New(services.Clients, logger)
	if services.Metadata == nil {
		if startup {
			count, err := metadata.CleanupProvisionalHDR(ctx, cfg.MainSettings.DBPath)
			if err != nil {
				return nil, fmt.Errorf("core: clean provisional HDR metadata: %w", err)
			}
			if count > 0 {
				logger.Infof("metadata: provisional HDR cleanup state=complete count=%d", count)
			}
		}
		if _, err := metadata.EnsureDefaultTagOverrides(cfg.MainSettings.DBPath); err != nil {
			return nil, fmt.Errorf("core: default tag overrides: %w", err)
		}
		bdinfoService := bdinfo.New(logger)
		bdinfoService.SetHDRService(hdrService)

		services.Metadata = metadata.NewService(
			metadataRepositoryView{
				MetadataEvidenceRepository: repositories.MetadataEvidence(),
				ReleaseStateRepository:     repositories.ReleaseState(),
				ReleaseSelectionRepository: repositories.Selections(),
				TrackerStateRepository:     repositories.Trackers(),
			},
			metadata.WithTagsPathFromDB(cfg.MainSettings.DBPath),
			metadata.WithLogger(logger),
			metadata.WithSRRDBPaths(cfg.MainSettings.DBPath),
			metadata.WithConfig(cfg),
			metadata.WithBDInfoService(bdinfoService),
			metadata.WithTrackerRegistry(registry),
			metadata.WithClientDiscovery(clientDiscovery),
		)
	}
	if services.Torrents == nil {
		tmpDir, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			return nil, fmt.Errorf("core: tmp dir: %w", err)
		}
		services.Torrents = torrent.NewServiceWithRegistry(logger, tmpDir, registry)
	}
	if services.Screenshots == nil {
		tmpDir, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			return nil, fmt.Errorf("core: tmp dir: %w", err)
		}
		services.Screenshots = screenshots.NewServiceWithRepo(
			cfg,
			logger,
			tmpDir,
			nil,
			mediaRepositoryView{TrackerStateRepository: repositories.Trackers(), MediaAssetRepository: repositories.Media()},
			registry,
		)
	}
	if services.DVDMenus == nil {
		tmpDir, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			return nil, fmt.Errorf("core: tmp dir: %w", err)
		}
		services.DVDMenus = dvdmenus.NewService(logger, tmpDir, repositories.Media())
	}
	if services.Images == nil {
		if deps.LiveTest != nil {
			images, err := imagehosting.NewLiveTestServiceWithRegistry(
				cfg, logger, repositories.Media(), registry, deps.LiveTest.RunID(), deps.LiveTest.ImageJournalPath(), deps.LiveTest.ImageUploadLimit(),
			)
			if err != nil {
				return nil, fmt.Errorf("core: live-test image hosting: %w", err)
			}
			services.Images = images
		} else {
			services.Images = imagehosting.NewServiceWithRegistry(cfg, logger, repositories.Media(), registry)
		}
	}
	if services.Trackers == nil {
		services.Trackers = trackers.NewServiceWithRegistryAndImages(
			cfg,
			logger,
			trackerRepositoryView{
				ReleaseSelectionRepository: repositories.Selections(),
				UploadLedgerRepository:     repositories.Uploads(),
				TrackerStateRepository:     repositories.Trackers(),
				MediaAssetRepository:       repositories.Media(),
			},
			registry,
			services.Images,
			deps.LiveTest,
		)
	}
	if services.Filesystem == nil {
		services.Filesystem = filesystem.NewValidatorWithLogger(logger)
	}
	if services.Dupes == nil {
		services.Dupes = dupechecking.NewServiceWithRegistry(cfg, logger, registry, deps.LiveTest)
	}
	if services.TrackerAuth == nil {
		services.TrackerAuth = trackerauth.NewServiceWithRegistryAndLogger(cfg, registry, logger)
	}
	logger.Infof("core: initialized services")
	evidencePipeline, ok := services.Metadata.(preparedrelease.EvidencePipeline)
	if !ok {
		return nil, errors.New("core: metadata service does not implement canonical evidence collection")
	}
	collector, err := preparedrelease.NewEvidenceCollector(evidencePipeline)
	if err != nil {
		return nil, fmt.Errorf("core: canonical preparation collector: %w", err)
	}
	identityResolver, err := externalidentity.NewWithCandidateSource(repositories.ReleaseState(), collector)
	if err != nil {
		return nil, fmt.Errorf("core: canonical identity resolver: %w", err)
	}
	preparedFacts, err := preparedrelease.New(repositories.Prepared(), identityResolver, collector, logger)
	if err != nil {
		return nil, fmt.Errorf("core: canonical preparation: %w", err)
	}
	trackerWorkflowProjector, err := trackers.NewWorkflowProjector(registry, cfg, logger)
	if err != nil {
		return nil, fmt.Errorf("core: tracker workflow projector: %w", err)
	}
	workflowRepository, err := releaseworkflow.NewPersistentRepository(repositories.Workflows())
	if err != nil {
		return nil, fmt.Errorf("core: release workflow repository: %w", err)
	}
	logoLanguages, _ := config.ParseLogoLanguages(cfg.Description.LogoLanguage)
	prepareDefaults := func(input api.PrepareInput) api.PrepareInput {
		input = applyMetadataDefaults(input, cfg.Metadata)
		input.LogoLanguagePreference = strings.Join(logoLanguages, ",")
		return input
	}
	workflowPreparer := releaseworkflow.ReleasePreparerFunc{
		ResolveInputFunc: func(ctx context.Context, input api.PrepareInput, update api.ReleaseCorrectionUpdate) (api.ResolvedPreparationInput, error) {
			return preparedFacts.ResolveInput(ctx, prepareDefaults(input), update)
		},
		PrepareResolvedFunc: func(ctx context.Context, resolved api.ResolvedPreparationInput) (api.PrepareResult, error) {
			resolved.Input = prepareDefaults(resolved.Input)
			return preparedFacts.PrepareResolved(ctx, resolved)
		},
		PrepareFunc: func(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
			return preparedFacts.Prepare(ctx, prepareDefaults(input))
		},
		DisplayFunc: func(ctx context.Context, ref api.ReleaseRef) (api.PreparedReleaseDisplay, error) {
			display, displayErr := preparedFacts.ResolveDisplay(ctx, ref)
			if displayErr != nil {
				return api.PreparedReleaseDisplay{}, fmt.Errorf("workflow resolve prepared release display: %w", displayErr)
			}
			records, loadErr := repositories.Trackers().ListTrackerMetadataByPath(ctx, ref.SourcePath)
			if loadErr != nil && !errors.Is(loadErr, internalerrors.ErrNotFound) {
				return api.PreparedReleaseDisplay{}, fmt.Errorf("workflow display tracker data: %w", loadErr)
			}
			records = trackers.FilterUnverifiedTrackerImages(ctx, repositories.Trackers(), registry, records, logger)
			for index := range records {
				records[index].ImageURLs = trackers.ComparisonSafeTrackerImageURLs(records[index], registry)
			}
			display.TrackerData = buildTrackerPreview(records, registry)
			return display, nil
		},
		SubjectFunc:   preparedFacts.ResolveUploadSubject,
		DuplicateFunc: preparedFacts.ResolveDuplicateSubject,
	}
	workflowMedia := newMediaModule(
		cfg,
		logger,
		services,
		mediaRepositoryView{TrackerStateRepository: repositories.Trackers(), MediaAssetRepository: repositories.Media()},
		repositories.MediaReuse(),
		registry,
		preparedFacts,
	)
	workflowMediaArtifacts := workflowMediaBuilder{
		config:      cfg,
		resolver:    preparedFacts,
		screenshots: services.Screenshots,
		dvdMenus:    services.DVDMenus,
		media:       workflowMedia,
	}
	audioTmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		return nil, fmt.Errorf("core: audio analysis tmp dir: %w", err)
	}
	workflowAudioAnalysis := newWorkflowAudioAnalysisBuilder(
		preparedFacts,
		audioanalysis.NewService(logger),
		repositories.Media(),
		audioTmpRoot,
	)
	workflowHDRAnalysis := workflowHDRAnalysisBuilder{
		uploads:  repositories.Media(),
		resolver: preparedFacts,
		service:  hdrService,
		root:     audioTmpRoot,
	}
	descriptionReuse, _ := repoOwner.(api.DescriptionReuseRepository)
	if descriptionReuse == nil {
		descriptionReuse = repositories.DescriptionReuse()
	}
	legacyDescriptionDefaults, err := loadLegacyDescriptionDefaults(ctx, descriptionReuse, logger)
	if err != nil {
		return nil, err
	}
	var workflowPrivateResources releaseworkflow.PrivateResourceStore = releaseworkflow.NewMemoryPrivateResourceStore()
	var workflowPrivateVault *releaseworkflow.PrivateArtifactVault
	if sqliteRepo, ok := repoOwner.(*db.SQLiteRepository); ok && strings.TrimSpace(sqliteRepo.DBPath()) != "" {
		vault, vaultErr := newWorkflowPrivateArtifactVault(sqliteRepo.DBPath(), workflowMediaArtifacts, workflowAudioAnalysis)
		if vaultErr != nil {
			return nil, fmt.Errorf("core: release workflow private artifact vault: %w", vaultErr)
		}
		workflowPrivateResources = vault
		workflowPrivateVault = vault
	}
	e2eOptions := e2eReleaseWorkflowOptions(repoOwner)
	var reusableImageInventory workflowReusableTrackerImageInventory
	if inventory, ok := services.Screenshots.(workflowReusableTrackerImageInventory); ok {
		reusableImageInventory = inventory
	}
	workflowOptions := make([]releaseworkflow.Option, 0, 9+len(e2eOptions))
	workflowOptions = append(
		workflowOptions,
		releaseworkflow.WithLiveTestPolicy(deps.LiveTest),
		releaseworkflow.WithTrackerProjectionBuilder(trackerWorkflowProjector),
		releaseworkflow.WithInputReadinessEvaluator(workflowInputReadiness{registry: registry}),
		releaseworkflow.WithTrackerPreflightBuilder(workflowPreflightBuilder{
			auth:     services.TrackerAuth,
			config:   cfg,
			registry: registry,
			logger:   logger,
			banned:   trackers.NewBannedGroupCheckerWithRegistry(cfg.MainSettings.DBPath, registry),
			images:   reusableImageInventory,
		}),
		releaseworkflow.WithDupeAssessmentBuilder(workflowDupeBuilder{service: services.Dupes, logger: logger}),
		releaseworkflow.WithMediaArtifactBuilder(workflowMediaArtifacts),
		releaseworkflow.WithAudioAnalysisBuilder(workflowAudioAnalysis),
		releaseworkflow.WithHDRAnalysisBuilder(workflowHDRAnalysis),
		releaseworkflow.WithDescriptionBuilder(workflowDescriptionBuilder{
			config:         cfg,
			legacyDefaults: legacyDescriptionDefaults,
			resolver:       preparedFacts,
			trackers:       services.Trackers,
			reuse:          descriptionReuse,
			media:          workflowMedia,
		}),
		releaseworkflow.WithUploadPlanBuilder(
			newWorkflowUploadPlanBuilder(cfg, preparedFacts, services.Trackers, services.Torrents, services.Clients, deps.LiveTest),
		),
		releaseworkflow.WithOperationErrorClassifier(classifyOperationError),
		releaseworkflow.WithLogger(logger),
	)
	if inspector, ok := services.Metadata.(interface {
		InspectHDRComparison(context.Context, api.ReleaseRef, string, string) (api.HDRSourceEvidence, error)
	}); ok {
		workflowOptions = append(workflowOptions, releaseworkflow.WithHDRComparisonInspector(inspector.InspectHDRComparison))
	}
	if activeInputs, ok := repoOwner.(api.ActiveInputRepository); ok {
		workflowOptions = append(workflowOptions, releaseworkflow.WithActiveInputs(activeInputs, verifyWorkflowInput))
	}
	if fences, ok := repoOwner.(api.SubmissionFenceRepository); ok {
		workflowOptions = append(workflowOptions, releaseworkflow.WithSubmissionHistoryFilter(workflowSubmissionHistoryFilter{
			fences: fences, registry: registry,
		}))
	}
	if coordinator != nil {
		workflowOptions = append(workflowOptions, releaseworkflow.WithCoordinator(coordinator))
	}
	if deps.EnforceConfigActivationGeneration {
		sqliteRepo, ok := repoOwner.(*db.SQLiteRepository)
		if !ok {
			return nil, errors.New("core: config activation generation requires sqlite repository")
		}
		if deps.ConfigActivationFingerprint == "" {
			return nil, errors.New("core: config activation fingerprint is required")
		}
		workflowOptions = append(workflowOptions, releaseworkflow.WithConfigActivationGuard(configActivationGenerationGuard(
			sqliteRepo, deps.ConfigActivationGeneration, deps.ConfigActivationFingerprint,
		)))
		workflowOptions = append(workflowOptions, releaseworkflow.WithConfigActivationAuthority(api.ConfigActivationAuthority{
			Generation: deps.ConfigActivationGeneration, Fingerprint: deps.ConfigActivationFingerprint,
		}))
	}
	workflowOptions = append(workflowOptions, e2eOptions...)
	workflow, err := releaseworkflow.New(
		workflowRepository,
		workflowPrivateResources,
		workflowPreparer,
		workflowOptions...,
	)
	if err != nil {
		return nil, fmt.Errorf("core: release workflow: %w", err)
	}

	core := &Core{
		liveTest:         deps.LiveTest,
		logger:           logger,
		metadataDefaults: cfg.Metadata,
		repoOwner:        repoOwner,
		ownsRepo:         ownsRepo,
		preparedFacts:    preparedFacts,
		workflow:         workflow,
		maintenance:      maintenance,
		ownsMaintenance:  hooks.maintenance == nil,
	}
	core.history = newHistoryModule(repositories.History(), cfg.MainSettings.DBPath, logger)
	if searcher, ok := services.Metadata.(interface {
		SearchProviderCandidates(context.Context, api.ProviderSearchRequest) (api.ProviderSearchResult, error)
	}); ok {
		core.searchProviderCandidates = searcher.SearchProviderCandidates
	}
	core.history.preparedFacts = core.preparedFacts
	if activeInputs, ok := repoOwner.(api.ActiveInputRepository); ok {
		core.history.activeInputs = activeInputs
	}
	core.history.privateVault = workflowPrivateVault
	if startup {
		if err := workflow.ResetIdleInputOnStartup(ctx); err != nil {
			return nil, fmt.Errorf("core: clear previous idle input: %w", err)
		}
		if sqliteRepo, ok := repoOwner.(*db.SQLiteRepository); ok {
			if err := core.history.cleanupOrphanedHistory(ctx, sqliteRepo); err != nil {
				return nil, fmt.Errorf("core: clean orphaned history: %w", err)
			}
		}
	}
	if startup && workflowPrivateVault != nil {
		if err := workflowPrivateVault.CleanupExpired(time.Now().UTC()); err != nil {
			return nil, fmt.Errorf("core: clean expired workflow private artifacts: %w", err)
		}
		cleanupStop, cleanupDone, cleanupErr := startWorkflowPrivateVaultCleanupLoop(
			ctx,
			maintenance.cleanupExpired,
			workflowPrivateVaultCleanupInterval,
			maintenance.warnf,
		)
		if cleanupErr != nil {
			return nil, fmt.Errorf("core: clean expired workflow private artifacts: %w", cleanupErr)
		}
		maintenance.stop = cleanupStop
		maintenance.done = cleanupDone
	}
	maintenance.startupComplete = true
	core.media = workflowMedia
	if core.ownsMaintenance {
		core.ActivateMaintenance()
	}
	constructionSucceeded = true
	return core, nil
}

func startWorkflowPrivateVaultCleanupLoop(
	ctx context.Context,
	cleanup func(time.Time) error,
	interval time.Duration,
	warnf func(string, ...any),
) (context.CancelFunc, <-chan struct{}, error) {
	if ctx == nil {
		return nil, nil, errors.New("private artifact cleanup context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("private artifact cleanup context: %w", err)
	}
	if interval <= 0 {
		return nil, nil, errors.New("private artifact cleanup interval must be positive")
	}
	if err := cleanup(time.Now().UTC()); err != nil {
		return nil, nil, fmt.Errorf("clean expired private artifacts at startup: %w", err)
	}
	cleanupCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-cleanupCtx.Done():
				return
			case now := <-ticker.C:
				if err := cleanup(now.UTC()); err != nil {
					warnf("core: expired workflow private artifact cleanup failed: %v", err)
				}
			}
		}
	}()
	return cancel, done, nil
}

func configActivationGenerationGuard(
	repo *db.SQLiteRepository, expectedGeneration uint64, expectedFingerprint api.WorkflowFingerprint,
) releaseworkflow.ConfigActivationGuard {
	return func(ctx context.Context) error {
		activation, err := repo.LoadConfigActivation(ctx)
		if err != nil {
			return fmt.Errorf("load active config generation: %w", err)
		}
		if activation.ActiveGeneration != expectedGeneration || activation.Fingerprint != expectedFingerprint {
			return api.ErrConfigActivationChanged
		}
		return nil
	}
}

// WorkflowCoordinator returns the process-lifetime coordinator used by Core.
func (c *Core) WorkflowCoordinator() *releaseworkflow.Coordinator {
	if c == nil || c.workflow == nil {
		return nil
	}
	return c.workflow.SharedCoordinator()
}

// ShutdownWorkflowCoordinator stops local workflow work and relinquishes the
// active-input lease during process shutdown.
func (c *Core) ShutdownWorkflowCoordinator(ctx context.Context) error {
	if c == nil || c.workflow == nil {
		return nil
	}
	if err := c.workflow.Shutdown(ctx); err != nil {
		return fmt.Errorf("core: shutdown workflow coordinator: %w", err)
	}
	return nil
}

// SetOperationLifetime binds one host-owned immutable runtime bundle before
// Core is published. The bundle remains borrowed through worker cleanup.
func (c *Core) SetOperationLifetime(lifetime releaseworkflow.OperationLifetime) {
	if c != nil && c.workflow != nil {
		c.workflow.SetOperationLifetime(lifetime)
	}
}

func verifyWorkflowInput(ctx context.Context, input api.PrepareInput) (api.InputRecord, error) {
	finish := api.BeginPreparationProgress(ctx, api.PreparationPhaseSourceInspection, "Verifying source content.")
	verified, err := preparedrelease.VerifyInputSourceWithProgress(ctx, input, sourceVerificationProgressReporter(ctx))
	if err != nil {
		finish(err)
		return api.InputRecord{}, fmt.Errorf("core: verify workflow input: %w", err)
	}
	payload, err := json.Marshal(verified)
	if err != nil {
		err = fmt.Errorf("core: marshal verified source input: %w", err)
		finish(err)
		return api.InputRecord{}, err
	}
	result := api.InputRecord{
		CanonicalPath: preparedrelease.CanonicalSourceKey(verified.Manifest.SourcePath),
		SourceVersion: verified.Identity.Digest,
		Manifest:      payload,
	}
	finish(nil)
	return result, nil
}

// ContinueReleaseWorkflow reconciles typed desired state through the central planner.
func (c *Core) ContinueReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
) (releaseworkflow.CommandResult, error) {
	request = applyContinuationPreparationDefaults(request, c.metadataDefaults)
	result, err := c.workflow.Continue(ctx, ownerID, request)
	return result, classifyOperationError(api.OperationKindUnknown, err)
}

// StartReleaseWorkflowUpload starts or idempotently replays one owner-scoped
// durable composite upload.
func (c *Core) StartReleaseWorkflowUpload(
	ctx context.Context,
	ownerID string,
	request api.CreateReleaseWorkflowUploadRequest,
) (releaseworkflow.CommandResult, error) {
	result, err := c.workflow.StartUpload(ctx, ownerID, request)
	return result, classifyOperationError(api.OperationKindUploadExecute, err)
}

// SubmitReleaseWorkflowUploadFeedback applies one exact required-action response
// and starts the resumed composite operation.
func (c *Core) SubmitReleaseWorkflowUploadFeedback(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	feedback api.ReleaseWorkflowUploadFeedback,
) (releaseworkflow.CommandResult, error) {
	result, err := c.workflow.SubmitUploadFeedback(ctx, ownerID, workflowID, feedback)
	return result, classifyOperationError(api.OperationKindUploadExecute, err)
}

// ExecuteReleaseWorkflow applies one owner-scoped typed workflow command.
func (c *Core) ExecuteReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	command releaseworkflow.Command,
) (releaseworkflow.CommandResult, error) {
	result, err := c.workflow.Execute(ctx, ownerID, command)
	return result, classifyOperationError(releaseWorkflowOperation(command), err)
}

// StartReleaseWorkflow durably accepts one long-running workflow command.
func (c *Core) StartReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	command releaseworkflow.Command,
) (api.WorkflowOperationStatus, error) {
	operation, err := c.workflow.Start(ctx, ownerID, command)
	if err != nil {
		return api.WorkflowOperationStatus{}, classifyOperationError(releaseWorkflowOperation(command), err)
	}
	return operation, nil
}

func releaseWorkflowOperation(command releaseworkflow.Command) api.OperationKind {
	switch command.(type) {
	case releaseworkflow.CreateWorkflowCommand,
		releaseworkflow.ReplaceFactInstructionsCommand,
		releaseworkflow.PrepareReleaseCommand:
		return api.OperationKindPreparation
	case releaseworkflow.CheckDuplicatesCommand,
		releaseworkflow.DecideDuplicatesCommand:
		return api.OperationKindDuplicateCheck
	case releaseworkflow.CaptureMediaCommand,
		releaseworkflow.SetMediaSelectionCommand,
		releaseworkflow.DeleteMediaArtifactsCommand,
		releaseworkflow.ReorderMediaArtifactsCommand,
		releaseworkflow.AttachMediaArtifactsCommand,
		releaseworkflow.RemoveHostedImagesCommand:
		return api.OperationKindMedia
	case releaseworkflow.AnalyzeHDRCommand:
		return api.OperationKindHDRAnalysis
	case releaseworkflow.AnalyzeAudioCommand:
		return api.OperationKindAudioAnalysis
	case releaseworkflow.UploadMediaImagesCommand:
		return api.OperationKindImageHosting
	case releaseworkflow.GenerateDescriptionsCommand:
		return api.OperationKindDescription
	case releaseworkflow.ExecuteUploadsCommand, releaseworkflow.RetryFailedUploadsCommand:
		return api.OperationKindUploadExecute
	case releaseworkflow.RetryClientInjectionsCommand:
		return api.OperationKindClientInjection
	case releaseworkflow.ApproveTrackersCommand,
		releaseworkflow.CancelWorkflowCommand:
		return api.OperationKindUnknown
	default:
		return api.OperationKindUploadDryRun
	}
}

// OpenReleaseWorkflowMediaArtifact returns one owner-scoped opaque workflow
// media resource without exposing its retained filesystem path.
func (c *Core) OpenReleaseWorkflowMediaArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	media api.MediaArtifactSetRef,
	artifactID api.PublicResourceID,
) (releaseworkflow.MediaArtifactContent, error) {
	content, err := c.workflow.MediaArtifact(ctx, ownerID, workflowID, media, artifactID)
	if err != nil {
		return releaseworkflow.MediaArtifactContent{}, classifyOperationError(api.OperationKindMedia, err)
	}
	return content, nil
}

// OpenReleaseWorkflowAudioAnalysisArtifact returns one owner-scoped analysis
// image without exposing its retained filesystem path.
func (c *Core) OpenReleaseWorkflowAudioAnalysisArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysis api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (releaseworkflow.MediaArtifactContent, error) {
	content, err := c.workflow.AudioAnalysisArtifact(ctx, ownerID, workflowID, analysis, artifactID)
	if err != nil {
		return releaseworkflow.MediaArtifactContent{}, classifyOperationError(api.OperationKindAudioAnalysis, err)
	}
	return content, nil
}

// ReleaseWorkflowAudioAnalysisArtifactPath returns the local path for the CLI
// after owner and exact-revision validation. It is never exposed by HTTP.
func (c *Core) ReleaseWorkflowAudioAnalysisArtifactPath(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysis api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (string, error) {
	pathValue, err := c.workflow.AudioAnalysisArtifactPath(ctx, ownerID, workflowID, analysis, artifactID)
	if err != nil {
		return "", classifyOperationError(api.OperationKindAudioAnalysis, err)
	}
	return pathValue, nil
}

// ReleaseWorkflowMediaPlan returns the safe media plan for the workflow's
// current exact release and tracker projections.
func (c *Core) ReleaseWorkflowMediaPlan(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
) (api.MediaPlan, error) {
	plan, err := c.workflow.MediaPlan(ctx, ownerID, workflowID)
	if err != nil {
		return api.MediaPlan{}, classifyOperationError(api.OperationKindMedia, err)
	}
	return plan, nil
}

// PreviewReleaseWorkflowFrame creates one owner-scoped non-authoritative frame preview.
func (c *Core) PreviewReleaseWorkflowFrame(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expectedRevision api.WorkflowRevision,
	discID string,
	timestampSeconds float64,
) (api.FramePreview, error) {
	preview, err := c.workflow.PreviewFrame(ctx, ownerID, workflowID, expectedRevision, discID, timestampSeconds)
	if err != nil {
		return api.FramePreview{}, classifyOperationError(api.OperationKindMedia, err)
	}
	return preview, nil
}

// OpenReleaseWorkflowPreview returns one owner-scoped opaque transient preview.
func (c *Core) OpenReleaseWorkflowPreview(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	previewID api.PublicResourceID,
) (releaseworkflow.MediaArtifactContent, error) {
	content, err := c.workflow.PreviewArtifact(ctx, ownerID, workflowID, previewID)
	if err != nil {
		return releaseworkflow.MediaArtifactContent{}, classifyOperationError(api.OperationKindMedia, err)
	}
	return content, nil
}

// StageReleaseWorkflowMediaResource retains private image bytes for a later
// exact workflow attachment command.
func (c *Core) StageReleaseWorkflowMediaResource(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expectedRevision api.WorkflowRevision,
	content releaseworkflow.StagedMediaContent,
) (api.WorkflowResourceRef, error) {
	resource, err := c.workflow.StageMediaResource(ctx, ownerID, workflowID, expectedRevision, content)
	if err != nil {
		return api.WorkflowResourceRef{}, classifyOperationError(api.OperationKindMedia, err)
	}
	return resource, nil
}

// CurrentReleaseWorkflow returns the current aggregate and immutable stage projections.
func (c *Core) CurrentReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
) (releaseworkflow.CommandResult, error) {
	result, err := c.workflow.Current(ctx, ownerID, workflowID)
	if err != nil {
		return releaseworkflow.CommandResult{}, fmt.Errorf("core: current release workflow: %w", err)
	}
	return result, nil
}

// ReleaseWorkflowOperation returns one pollable workflow operation.
func (c *Core) ReleaseWorkflowOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	operation, err := c.workflow.Operation(ctx, ownerID, workflowID, operationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("core: release workflow operation: %w", err)
	}
	return operation, nil
}

// ReleaseWorkflowOperationEvents returns retained operation events after one workflow-global cursor.
func (c *Core) ReleaseWorkflowOperationEvents(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	after uint64,
	limit int,
) ([]api.WorkflowEvent, error) {
	events, err := c.workflow.OperationEvents(ctx, ownerID, workflowID, operationID, after, limit)
	if err != nil {
		return nil, fmt.Errorf("core: release workflow operation events: %w", err)
	}
	return events, nil
}

// CancelReleaseWorkflowOperation requests cancellation of one active operation.
func (c *Core) CancelReleaseWorkflowOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	operation, err := c.workflow.CancelOperation(ctx, ownerID, workflowID, operationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("core: cancel release workflow operation: %w", err)
	}
	return operation, nil
}

// DiscoverPlaylists scans the local source for Blu-ray playlists and returns
// them by descending score. Durations are seconds and item sizes are bytes.
func (c *Core) DiscoverPlaylists(ctx context.Context, sourcePath string) ([]api.PlaylistInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("core: discover playlists canceled: %w", err)
	}
	if strings.TrimSpace(sourcePath) == "" {
		return nil, internalerrors.ErrInvalidInput
	}

	c.logger.Debugf("core: discovering playlists in %q", sourcePath)
	layout, err := sourcelayout.Resolve(ctx, sourcePath)
	if err != nil {
		return nil, classifyOperationError(api.OperationKindPreparation, fmt.Errorf("core: resolve playlist source: %w", err))
	}
	if layout.DiscType != "BDMV" || len(layout.Discs) == 0 {
		return nil, classifyOperationError(api.OperationKindPreparation, &api.InvalidPlaylistSelectionError{
			SourcePath: layout.SourcePath,
			Reason:     "source is not a Blu-ray disc",
		})
	}

	var result []api.PlaylistInfo
	for _, disc := range layout.Discs {
		playlists, err := filesystem.DiscoverPlaylists(ctx, disc.Root)
		if err != nil {
			c.logger.Warnf("core: discover playlists failed: %v", err)
			return nil, classifyOperationError(api.OperationKindPreparation, fmt.Errorf("core: discover playlists: %w", err))
		}
		for _, playlist := range playlists {
			items := make([]api.PlaylistItem, 0, len(playlist.Items))
			for _, item := range playlist.Items {
				items = append(items, api.PlaylistItem{File: item.File, Size: item.Size})
			}
			file := strings.ToUpper(filepath.Base(strings.TrimSpace(playlist.File)))
			id := file
			if len(layout.Discs) > 1 {
				id = disc.ID + ":" + file
			}
			result = append(result, api.PlaylistInfo{
				ID:       id,
				DiscID:   disc.ID,
				DiscName: disc.Name,
				File:     file,
				Duration: playlist.Duration,
				Items:    items,
				Score:    playlist.Score,
				Edition:  playlist.Edition,
			})
		}
	}

	c.logger.Infof("core: discovered %d playlists", len(result))
	return result, nil
}

// ListHistory returns stored releases with their latest display status.
func (c *Core) ListHistory(ctx context.Context) ([]api.HistoryEntry, error) {
	return c.history.List(ctx)
}

// GetHistoryOverview assembles persisted metadata, overrides, media, tracker
// state, and upload history for one source path.
func (c *Core) GetHistoryOverview(ctx context.Context, sourcePath string) (api.HistoryOverview, error) {
	return c.history.Overview(ctx, sourcePath)
}

// DeleteHistoryRelease purges a stored source and related stored child paths,
// removing only artifacts validated beneath the configured tmp, cache, or nfo
// roots.
func (c *Core) DeleteHistoryRelease(ctx context.Context, sourcePath string) error {
	if err := c.releaseHistoryInput(ctx, sourcePath); err != nil {
		return err
	}
	return c.history.Delete(ctx, sourcePath)
}

// DeleteAllHistoryReleases deletes stored releases sequentially. On cancellation
// or failure, the returned count includes releases deleted before the error.
func (c *Core) DeleteAllHistoryReleases(ctx context.Context) (int, error) {
	if c.workflow != nil && c.history != nil && c.history.repo != nil {
		paths, err := c.history.repo.ListStoredReleasePaths(ctx)
		if err != nil {
			return 0, fmt.Errorf("core: list history inputs to close: %w", err)
		}
		for _, path := range paths {
			if err := c.releaseHistoryInput(ctx, path); err != nil {
				return 0, err
			}
		}
	}
	return c.history.DeleteAll(ctx)
}

// Close stops Core-owned background work and closes the repository only when
// this Core opened and owns it.
func (c *Core) Close() error {
	if c == nil {
		return nil
	}
	if c.ownsMaintenance {
		c.maintenance.Close()
	}
	if c.repoOwner == nil || !c.ownsRepo {
		return nil
	}
	return wrapCoreError(c.repoOwner.Close())
}

// RenderDescription renders raw BBCode after rejecting a pre-canceled context.
func (c *Core) RenderDescription(ctx context.Context, raw string, previews map[string]string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", classifyOperationError(api.OperationKindDescription, fmt.Errorf("core: render description canceled: %w", err))
	}
	return description.RenderWithImagePreviews(raw, previews), nil
}

func buildTrackerPreview(records []api.TrackerMetadata, registry *trackers.Registry) []api.TrackerPreview {
	if len(records) == 0 {
		return nil
	}
	chooseBest := func(existing api.TrackerMetadata, candidate api.TrackerMetadata) api.TrackerMetadata {
		existingTime := existing.UpdatedAt
		candidateTime := candidate.UpdatedAt
		if !candidateTime.IsZero() && (existingTime.IsZero() || candidateTime.After(existingTime)) {
			return candidate
		}
		if existingTime.IsZero() && !candidateTime.IsZero() {
			return candidate
		}
		if len(candidate.ImageURLs) > len(existing.ImageURLs) {
			return candidate
		}
		if len(candidate.Description) > len(existing.Description) {
			return candidate
		}
		if candidate.Matched && !existing.Matched {
			return candidate
		}
		return existing
	}
	byTracker := make(map[string]api.TrackerMetadata, len(records))
	orderedKeys := make([]string, 0, len(records))
	for _, record := range records {
		key := strings.ToUpper(strings.TrimSpace(record.Tracker))
		if key == "" {
			key = fmt.Sprintf("unknown-%d", len(orderedKeys))
		}
		if existing, ok := byTracker[key]; ok {
			byTracker[key] = chooseBest(existing, record)
			continue
		}
		byTracker[key] = record
		orderedKeys = append(orderedKeys, key)
	}

	result := make([]api.TrackerPreview, 0, len(byTracker))
	for _, key := range orderedKeys {
		record := byTracker[key]
		imagePreviews := record.ImagePreviews
		preview := api.TrackerPreview{
			Tracker:         record.Tracker,
			TrackerID:       record.TrackerID,
			TorrentURL:      trackerPreviewURL(registry, record),
			InfoHash:        record.InfoHash,
			TMDBID:          record.TMDBID,
			IMDBID:          record.IMDBID,
			TVDBID:          record.TVDBID,
			MALID:           record.MALID,
			Category:        string(record.Category),
			Description:     record.Description,
			DescriptionHTML: description.RenderWithImagePreviews(record.Description, imagePreviews),
			ImageURLs:       append([]string{}, record.ImageURLs...),
			ImagePreviews:   imagePreviews,
			Filename:        record.Filename,
			Matched:         record.Matched,
		}
		if !record.UpdatedAt.IsZero() {
			preview.UpdatedAt = record.UpdatedAt.UTC().Format(time.RFC3339)
		}
		result = append(result, preview)
	}
	return result
}

func trackerPreviewURL(registry *trackers.Registry, record api.TrackerMetadata) string {
	if record.TorrentURL != "" {
		parsed, err := url.Parse(record.TorrentURL)
		if err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != "" && parsed.User == nil {
			return parsed.String()
		}
		return ""
	}
	tracker, trackerID := record.Tracker, record.TrackerID
	if strings.TrimSpace(tracker) == "" || strings.TrimSpace(trackerID) == "" {
		return ""
	}
	// Legacy Unit3D rows use the family URL shape. Other tracker rows need an
	// exact page retained from lookup.
	if family, ok := registry.LookupFamily(tracker); !ok || family != trackers.FamilyUnit3D {
		return ""
	}
	base, ok := registry.LookupBaseURL(tracker)
	if !ok {
		return ""
	}
	return strings.TrimRight(base, "/") + "/torrents/" + url.PathEscape(trackerID)
}

// migrateLegacyCookies performs automatic migration of cookies from file-based storage
// to the encrypted database. This is called during core initialization if needed.
func migrateLegacyCookies(ctx context.Context, sqliteDB *sql.DB, dbPath string, logger api.Logger) error {
	if sqliteDB == nil {
		return errors.New("database connection is required for cookie migration")
	}

	if err := cookies.SyncCookieEncryptionWithAuth(ctx, sqliteDB, dbPath); err != nil {
		if errors.Is(err, cookies.ErrAuthHelperUnavailable) {
			logger.Debugf("core: cookie encryption sync skipped: web auth helper unavailable")
		} else {
			return fmt.Errorf("cookies encryption sync: %w", err)
		}
	}

	cookiesDir, err := db.CookiePath(dbPath, "")
	if err != nil {
		logger.Debugf("core: failed to resolve cookies directory: %v", err)
		return nil // Non-fatal: directory path resolution failed
	}

	if err := cookies.EnsureCookieMigration(ctx, sqliteDB, dbPath, cookiesDir, logger); err != nil {
		if errors.Is(err, cookies.ErrAuthHelperUnavailable) {
			logger.Debugf("core: cookie migration skipped: web auth helper unavailable")
			return nil
		}
		return fmt.Errorf("cookies migration: %w", err)
	}

	return nil
}

// OpenReleaseWorkflowHDRAnalysisArtifact opens an artifact from the owner's current
// analysis revision and prepared generation. The caller must close the returned Body.
func (c *Core) OpenReleaseWorkflowHDRAnalysisArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysis api.HDRAnalysisRef,
	artifactID api.PublicResourceID,
) (releaseworkflow.MediaArtifactContent, error) {
	content, err := c.workflow.HDRAnalysisArtifact(ctx, ownerID, workflowID, analysis, artifactID)
	if err != nil {
		return releaseworkflow.MediaArtifactContent{}, classifyOperationError(api.OperationKindHDRAnalysis, err)
	}
	return content, nil
}

// ReleaseWorkflowHDRAnalysisArtifactPath resolves a verified private host path for
// the current analysis. The retained resource owns its lifetime; do not expose the path publicly.
func (c *Core) ReleaseWorkflowHDRAnalysisArtifactPath(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysis api.HDRAnalysisRef,
	artifactID api.PublicResourceID,
) (string, error) {
	pathValue, err := c.workflow.HDRAnalysisArtifactPath(ctx, ownerID, workflowID, analysis, artifactID)
	if err != nil {
		return "", classifyOperationError(api.OperationKindHDRAnalysis, err)
	}
	return pathValue, nil
}
