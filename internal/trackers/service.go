// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/pkg/api"
)

// Service coordinates tracker preparation, dry-run rendering, and uploads.
type Service struct {
	liveTest *api.LiveTestPolicy
	cfg      config.Config
	logger   api.Logger
	repo     UploadPersistence
	images   api.ImageHostingService
	banned   *BannedGroupChecker
	registry *Registry
}

const (
	defaultMaxConcurrentTrackerUploads = 4
	uploadRecordFinalizationTimeout    = 5 * time.Second
)

type imageHostPreflight map[string]descriptionImageHostResolution

// NewServiceWithRegistry returns a tracker service backed by registry.
func NewServiceWithRegistry(cfg config.Config, logger api.Logger, repo UploadPersistence, registry *Registry) *Service {
	return NewServiceWithRegistryAndImages(cfg, logger, repo, registry, nil)
}

// NewServiceWithRegistryAndImages substitutes a no-op logger and binds the
// registry to tracker, banned-group, and image-host preparation. A nil registry
// is retained so public operations can return their explicit configuration error.
// An optional live-test policy blocks submission through the service and its plans.
func NewServiceWithRegistryAndImages(
	cfg config.Config,
	logger api.Logger,
	repo UploadPersistence,
	registry *Registry,
	images api.ImageHostingService,
	liveTest ...*api.LiveTestPolicy,
) *Service {
	if logger == nil {
		logger = api.NopLogger{}
	}
	service := &Service{
		cfg:      cfg,
		logger:   logger,
		repo:     repo,
		images:   images,
		banned:   NewBannedGroupCheckerWithRegistry(cfg.MainSettings.DBPath, registry),
		registry: registry,
	}
	if len(liveTest) > 0 {
		service.liveTest = liveTest[0]
	}
	return service
}

func (s *Service) maxConcurrentTrackerUploads(total int) int {
	if total <= 0 {
		return 0
	}
	limit := s.cfg.PostUpload.MaxConcurrentTrackers
	if limit <= 0 {
		limit = defaultMaxConcurrentTrackerUploads
	}
	if limit > total {
		return total
	}
	return limit
}

// preflightDescriptionImageHosts resolves hosted screenshot URLs before upload
// workers run, using configured image-host preferences even for trackers without
// a restricted image-host policy.
func (s *Service) preflightDescriptionImageHosts(ctx context.Context, meta api.UploadSubject, trackers []string) imageHostPreflight {
	logger := logging.FromContext(ctx, s.logger)

	if meta.ExactMedia != nil && imageHostUploadSkipped(meta) {
		return nil
	}
	preferredImageHosts := preparationImageHostPreferences(s.cfg, meta, trackers, logger, s.registry)
	return s.preflightDescriptionImageHostsWithPreferences(ctx, meta, trackers, preferredImageHosts, nil, true)
}

func (s *Service) preflightDescriptionImageHostsWithPreferences(
	ctx context.Context,
	meta api.UploadSubject,
	trackers []string,
	preferredImageHosts map[string]string,
	preloaded *preloadedDescriptionAssetData,
	resolveAll bool,
) imageHostPreflight {
	logger := logging.FromContext(ctx, s.logger)

	if len(trackers) == 0 || s.registry == nil || hasExactScreenshotScope(meta, s.registry) {
		return nil
	}

	type preflightEntry struct {
		tracker    string
		trackerCfg config.TrackerConfig
		targetKey  string
	}

	entries := make([]preflightEntry, 0, len(trackers))
	representatives := make(map[string]preflightEntry)
	for _, tracker := range trackers {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		mode, ok := s.registry.LookupUploadContentModeForCategory(tracker, meta.Identity.Category)
		if !ok || !mode.UsesImages() {
			continue
		}
		trackerCfg := trackerConfigFor(s.cfg, tracker)
		trackerCfg = applyTrackerConfigOverrides(trackerCfg, meta.TrackerConfigOverrides)
		targetKey := ""
		policy, err := resolveImageHostPolicyForMetadataWithRegistry(s.registry, tracker, s.cfg, trackerCfg, meta.ImageHostOverrides)
		if err != nil {
			logger.Warnf("trackers: image host preflight failed for %s: %v", tracker, err)
			continue
		}
		if host := preferredHost(effectiveImageHostSelectionPolicy(policy, preferredImageHosts[strings.ToUpper(strings.TrimSpace(tracker))])); host != "" {
			targetKey = strings.ToLower(strings.TrimSpace(host)) + "\x00" + normalizeUsageScope(usageScopeForHost(s.registry, host))
		} else if host := preferredImageHosts[strings.ToUpper(strings.TrimSpace(tracker))]; strings.TrimSpace(host) != "" {
			targetKey = strings.ToLower(strings.TrimSpace(host)) + "\x00" + normalizeUsageScope(usageScopeForHost(s.registry, host))
		}
		entry := preflightEntry{
			tracker:    tracker,
			trackerCfg: trackerCfg,
			targetKey:  targetKey,
		}
		entries = append(entries, entry)
		if targetKey != "" {
			if _, ok := representatives[targetKey]; !ok {
				representatives[targetKey] = entry
			}
		}
	}

	if preloaded == nil && (len(representatives) > 0 || resolveAll) {
		var err error
		preloaded, err = preloadDescriptionAssetData(ctx, meta, s.repo, s.registry)
		if err != nil {
			logger.Warnf("trackers: image host preflight preload failed for %s: %v", meta.SourcePath, err)
			preloaded = nil
		}
	}

	resolutions := make(imageHostPreflight, len(entries))
	var (
		mu         sync.Mutex
		wg         sync.WaitGroup
		reuploaded bool
	)
	for _, entry := range representatives {
		preloadedCopy := clonePreloadedDescriptionAssetData(preloaded)
		wg.Add(1)
		go func(entry preflightEntry, preloadedCopy *preloadedDescriptionAssetData) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			resolution, err := ensureDescriptionImageHostWithDataAndRegistry(
				ctx,
				entry.tracker,
				meta,
				s.cfg,
				entry.trackerCfg,
				s.repo,
				s.images,
				logger,
				s.registry,
				preloadedCopy,
				preferredImageHosts[strings.ToUpper(strings.TrimSpace(entry.tracker))],
			)
			if err != nil {
				logger.Warnf("trackers: image host preflight failed for %s: %v", entry.tracker, err)
				return
			}
			mu.Lock()
			resolutions[strings.ToUpper(strings.TrimSpace(entry.tracker))] = resolution
			if resolution.feedback.Reuploaded {
				reuploaded = true
			}
			mu.Unlock()
		}(entry, preloadedCopy)
	}
	wg.Wait()

	if !resolveAll {
		return resolutions
	}

	if len(representatives) > 0 && reuploaded {
		refreshed, err := preloadDescriptionAssetData(ctx, meta, s.repo, s.registry)
		if err != nil {
			logger.Warnf("trackers: image host preflight reload failed for %s: %v", meta.SourcePath, err)
		} else {
			preloaded = refreshed
		}
	}

	for _, entry := range entries {
		key := strings.ToUpper(strings.TrimSpace(entry.tracker))
		if _, ok := resolutions[key]; ok {
			continue
		}
		resolution, err := ensureDescriptionImageHostWithDataAndRegistry(
			ctx,
			entry.tracker,
			meta,
			s.cfg,
			entry.trackerCfg,
			s.repo,
			s.images,
			logger,
			s.registry,
			preloaded,
			preferredImageHosts[strings.ToUpper(strings.TrimSpace(entry.tracker))],
		)
		if err != nil {
			logger.Warnf("trackers: image host preflight failed for %s: %v", entry.tracker, err)
			continue
		}
		resolutions[key] = resolution
	}
	return resolutions
}

func (s *Service) preloadUploadContentData(
	ctx context.Context,
	meta api.UploadSubject,
	trackerNames []string,
) (*preloadedDescriptionAssetData, error, error) {
	needsImages := false
	needsDescription := false
	for _, tracker := range trackerNames {
		mode, ok := s.registry.LookupUploadContentModeForCategory(tracker, meta.Identity.Category)
		if !ok {
			continue
		}
		needsImages = needsImages || mode.UsesImages()
		needsDescription = needsDescription || mode.UsesDescription()
	}
	if !needsImages {
		return nil, nil, nil
	}
	preloaded, err := preloadUploadAssetData(ctx, meta, s.repo, s.registry)
	if err != nil {
		return nil, err, err
	}
	if !needsDescription {
		return preloaded, nil, nil
	}
	if err := preloadDescriptionFields(ctx, meta, s.repo, preloaded); err != nil {
		return preloaded, nil, err
	}
	return preloaded, nil, nil
}

// BuildPreparation resolves tracker descriptions and image requirements without
// tracker submission. It may rehost screenshots and persist reusable slot
// variants; tracker-local content failures are returned in the preview while
// cancellation and invalid top-level selection return errors.
func (s *Service) BuildPreparation(ctx context.Context, subject api.DescriptionSubject, trackersList []string) (api.PreparationPreview, error) {
	logger := logging.FromContext(ctx, s.logger)

	meta := uploadSubjectForDescription(subject)
	select {
	case <-ctx.Done():
		return api.PreparationPreview{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	resolved := trackersList
	if len(resolved) == 0 {
		resolved = ResolveTrackersWithDefaultsAndRegistry(s.cfg, meta.Trackers, meta.TrackersRemove, logger, s.registry)
	}
	resolved = filterTrackersByBlocks(resolved, meta.BlockedTrackers, logger)
	if len(resolved) == 0 {
		return api.PreparationPreview{}, errors.New("trackers: no trackers configured")
	}
	if s.registry == nil {
		return api.PreparationPreview{}, errors.New("trackers: registry not configured")
	}
	contentFailures := make([]api.TrackerContentFailure, 0)
	descriptionTrackers := make([]string, 0, len(resolved))
	for _, tracker := range resolved {
		mode, ok := s.registry.LookupUploadContentModeForCategory(tracker, meta.Identity.Category)
		if !ok {
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, errors.New("tracker upload content capability is unavailable"))
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		if mode.UsesDescription() {
			descriptionTrackers = append(descriptionTrackers, tracker)
		}
	}
	resolved = descriptionTrackers
	if len(resolved) == 0 {
		return api.PreparationPreview{SourcePath: meta.SourcePath, ContentFailures: contentFailures}, nil
	}

	logger.Debugf("trackers: preparation decision=build trackers=%d", len(resolved))

	preloaded, err := preloadDescriptionAssetData(ctx, meta, s.repo, s.registry)
	if err != nil {
		logger.Warnf("trackers: preparation preload failed source=%s err=%s", meta.SourcePath, redaction.RedactValue(err.Error(), nil))
		for _, tracker := range resolved {
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, err)
			contentFailures = append(contentFailures, *failed.Failure)
		}
		return api.PreparationPreview{SourcePath: meta.SourcePath, ContentFailures: contentFailures}, nil
	}
	preferredImageHosts := preparationImageHostPreferences(s.cfg, meta, resolved, logger, s.registry)
	scopeExactReuse := meta.ExactMedia != nil && (imageHostUploadSkipped(meta) || hasExactScreenshotScope(meta, s.registry))
	var preflight imageHostPreflight
	if !scopeExactReuse {
		preflight = s.preflightDescriptionImageHostsWithPreferences(ctx, meta, resolved, preferredImageHosts, preloaded, false)
		mergePreflightImageHostFailures(&meta.ImageHostOverrides, preflight)
	}
	preflightUploaded := false
	for _, resolution := range preflight {
		if resolution.feedback.Reuploaded {
			preflightUploaded = true
			break
		}
	}
	if preflightUploaded {
		refreshed, reloadErr := preloadDescriptionAssetData(ctx, meta, s.repo, s.registry)
		if reloadErr != nil {
			logger.Warnf("trackers: preparation preload reload failed source=%s err=%s", meta.SourcePath, redaction.RedactValue(reloadErr.Error(), nil))
			for _, tracker := range resolved {
				failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, reloadErr)
				contentFailures = append(contentFailures, *failed.Failure)
			}
			return api.PreparationPreview{SourcePath: meta.SourcePath, ContentFailures: contentFailures}, nil
		}
		preloaded = refreshed
	}

	grouped := make(map[string]*api.PreparationDescription)
	order := make([]string, 0, len(resolved))
	placeholderCount := 0

	for _, tracker := range resolved {
		select {
		case <-ctx.Done():
			return api.PreparationPreview{}, fmt.Errorf("context canceled: %w", ctx.Err())
		default:
		}

		definition, ok := s.registry.Lookup(tracker)
		if !ok {
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, errors.New("tracker is not registered"))
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		trackerCfg := trackerConfigFor(s.cfg, tracker)
		trackerCfg = applyTrackerConfigOverrides(trackerCfg, meta.TrackerConfigOverrides)
		key := strings.ToUpper(strings.TrimSpace(tracker))
		trackerMeta := meta
		trackerPreloaded := preloaded
		if scopeExactReuse {
			trackerMeta = scopeExactScreenshotMedia(trackerMeta, tracker, s.registry)
			trackerMeta.ExactMedia, err = exactMediaForTrackerHost(tracker, trackerMeta, s.cfg, trackerCfg, s.registry, preferredImageHosts[key])
			if err == nil {
				trackerPreloaded, err = preloadDescriptionAssetData(ctx, trackerMeta, s.repo, s.registry)
			}
			if err != nil {
				failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, err)
				contentFailures = append(contentFailures, *failed.Failure)
				continue
			}
		}
		resolution, ok := preflight[key]
		if !ok {
			var err error
			resolution, err = ensureDescriptionImageHostWithDataAndRegistry(
				ctx,
				tracker,
				trackerMeta,
				s.cfg,
				trackerCfg,
				s.repo,
				s.images,
				logger,
				s.registry,
				trackerPreloaded,
				preferredImageHosts[key],
			)
			if err != nil {
				logger.Warnf("trackers: preparation image host resolution failed tracker=%s err=%s", tracker, redaction.RedactValue(err.Error(), nil))
				failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, err)
				contentFailures = append(contentFailures, *failed.Failure)
				continue
			}
		}
		mergeImageHostFeedbackFailures(&meta.ImageHostOverrides, resolution.feedback)
		if resolution.blocking {
			failed := unavailableImageHostPreparedUploadContent(tracker, UploadContentModeDescription, resolution.feedback)
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		assets, err := resolveDescriptionAssets(ctx, tracker, trackerMeta, s.repo, logger, trackerPreloaded)
		if err != nil {
			logger.Warnf("trackers: preparation assets failed tracker=%s err=%s", tracker, redaction.RedactValue(err.Error(), nil))
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, err)
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		applyResolvedDescriptionScreenshots(ctx, tracker, trackerMeta, s.repo, trackerPreloaded, &assets, resolution.uploads, resolution.screenshots)
		if err := s.rehostSourceOnlyDescriptionImages(ctx, tracker, trackerMeta, trackerCfg, &assets, trackerPreloaded); err != nil {
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, err)
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		// Only an exact per-file pack preview uses the prepared file inventory.
		// Ordinary previews keep their capture count independent of stream files.
		if trackerMeta.ExactMedia == nil || !RequiresPackScreenshots(s.registry, tracker, trackerMeta) {
			trackerMeta.FileList = nil
		}
		plan, failure := definition.Prepare(ctx, s.preparationInput(ctx, PreparationIntentDescriptionPreview, tracker, trackerMeta, trackerCfg, &assets))
		if failure != nil {
			logger.Errorf("trackers: preparation failed for %s: %v", tracker, failure)
			failed := failedPreparedUploadContent(tracker, UploadContentModeDescription, failure)
			contentFailures = append(contentFailures, *failed.Failure)
			continue
		}
		result := plan.Description()
		if err := plan.Release(); err != nil {
			logger.Warnf("trackers: plan release failed tracker=%s err=%s", tracker, redaction.RedactValue(err.Error(), nil))
		}

		descriptionText := strings.TrimSpace(result.Description)
		if descriptionText == "" {
			logger.Infof("trackers: preparation empty description for %s", tracker)
		}
		groupKey := strings.TrimSpace(result.Group)
		if groupKey == "" {
			groupKey = tracker
		}
		groupKey = preparationGroupKey(groupKey, resolution.feedback.SelectedHost, resolution.usageScope)

		imagePreviews := make(map[string]string)
		for _, image := range append(append([]api.ScreenshotImage{}, assets.Screenshots...), assets.MenuImages...) {
			if image.RawURL != "" && image.ImgURL != "" && image.RawURL != image.ImgURL {
				imagePreviews[image.RawURL] = image.ImgURL
			}
		}
		if trackerPreloaded != nil {
			for _, record := range trackerPreloaded.trackerRecords {
				maps.Copy(imagePreviews, record.ImagePreviews)
			}
		}
		for _, record := range trackerMeta.TrackerData {
			maps.Copy(imagePreviews, record.ImagePreviews)
		}
		if trackerMeta.ExactMedia != nil {
			for _, image := range slices.Concat(trackerMeta.ExactMedia.AudioUploads, trackerMeta.ExactMedia.HDRUploads) {
				full := strings.TrimSpace(image.RawURL)
				if full == "" {
					full = strings.TrimSpace(image.ImgURL)
				}
				if full != "" {
					preview := strings.TrimSpace(image.ImgURL)
					if preview == "" {
						preview = full
					}
					imagePreviews[full] = preview
				}
			}
		}
		descriptionHTML := description.RenderWithImagePreviews(descriptionText, imagePreviews)
		candidate := api.PreparationDescription{
			RawDescription:     descriptionText,
			RawDescriptionHTML: descriptionHTML,
			Description:        descriptionText,
			DescriptionHTML:    descriptionHTML,
			ImagePreviews:      imagePreviews,
			HasOverride:        assets.Override,
			ImageHost:          resolution.feedback,
		}
		entry := preparationDescriptionGroup(grouped, &order, groupKey, candidate)

		entry.Trackers = append(entry.Trackers, tracker)
		entry.ImageHost = mergePreparationImageHostFeedback(entry.ImageHost, resolution.feedback)
		if descriptionText == "" {
			placeholderCount++
		} else {
			logger.Debugf("trackers: preparation built description for %s", tracker)
		}
	}

	if placeholderCount > 0 {
		logger.Infof("trackers: preparation placeholders created for %d trackers", placeholderCount)
	}

	results := make([]api.PreparationDescription, 0, len(order))
	for _, key := range order {
		entry := grouped[key]
		if entry == nil {
			continue
		}
		results = append(results, *entry)
	}

	results = stabilizePreparationDescriptionGroupKeys(results)

	return api.PreparationPreview{
		SourcePath:      meta.SourcePath,
		Descriptions:    results,
		ContentFailures: contentFailures,
	}, nil
}

// uploadSubjectForDescription is private tracker implementation plumbing.
// Callers provide only the description-owned contract.
func uploadSubjectForDescription(subject api.DescriptionSubject) api.UploadSubject {
	return api.UploadSubject{
		SuppressImportedScreenshotReferences: maps.Clone(subject.SuppressImportedScreenshotReferences),
		TrackerHDRArtifacts:                  subject.TrackerHDRArtifacts,
		VideoCodec:                           subject.VideoCodec,
		HasEncodeSettings:                    subject.HasEncodeSettings,
		TrackerQuestionnaireAnswers:          subject.TrackerQuestionnaireAnswers,
		EffectiveMetadata:                    subject.EffectiveMetadata,
		ManualLanguages:                      subject.ManualLanguages,
		HardcodedSubs:                        subject.HardcodedSubs,
		HardcodedSubtitleLanguages:           append([]string(nil), subject.HardcodedSubtitleLanguages...),
		HardcodedSubtitleCoverage:            append([]api.SubtitleLanguageCoverage(nil), subject.HardcodedSubtitleCoverage...),
		MediaBinding:                         subject.MediaBinding,
		SourcePath:                           subject.SourcePath,
		FileList:                             slices.Clone(subject.FileList),
		DiscType:                             subject.DiscType,
		MediaInfoTextPath:                    subject.MediaInfoTextPath,
		DVDVOBMediaInfoText:                  subject.DVDVOBMediaInfoText,
		DescriptionTemplate:                  subject.DescriptionTemplate,
		DescriptionGroups:                    api.CloneDescriptionBuilderGroups(subject.DescriptionGroups),
		EpisodeOverview:                      subject.EpisodeOverview,
		EpisodeTitle:                         subject.EpisodeTitle,
		TVPack:                               subject.TVPack,
		HDRFacts:                             subject.HDRFacts,
		ReleaseFeatures:                      slices.Clone(subject.ReleaseFeatures),
		Options:                              subject.Options,
		Release:                              subject.Release,
		SelectedBDMVPlaylists:                append([]api.PlaylistInfo(nil), subject.SelectedBDMVPlaylists...),
		Disc:                                 subject.Disc,
		Discs:                                append([]api.DiscEvidenceResource(nil), subject.Discs...),
		Tag:                                  subject.Tag,
		Identity:                             subject.Identity,
		ProviderMetadata:                     subject.ProviderMetadata,
		SeasonInt:                            subject.SeasonInt,
		EpisodeInt:                           subject.EpisodeInt,
		Filename:                             subject.Filename,
		ReleaseName:                          subject.ReleaseName,
		ReleaseNameNoTag:                     subject.ReleaseNameNoTag,
		ServiceLongName:                      subject.ServiceLongName,
		Type:                                 subject.Type,
		HDR:                                  subject.HDR,
		ArrReleaseGroup:                      subject.ArrReleaseGroup,
		Trackers:                             append([]string(nil), subject.Trackers...),
		TrackerConfigOverrides:               subject.TrackerConfig,
		TrackerSiteOverrides:                 subject.TrackerSite,
		ImageHostOverrides:                   subject.ImageHost,
		ExactMedia:                           subject.ExactMedia.Clone(),
		TrackerData:                          append([]api.TrackerMetadata(nil), subject.TrackerData...),
	}
}

// preparationImageHostPreferences returns the first upload host each tracker
// should prefer when generated screenshots need hosted URLs.
func preparationImageHostPreferences(
	appCfg config.Config,
	meta api.UploadSubject,
	trackers []string,
	logger api.Logger,
	registry *Registry,
) map[string]string {
	if meta.ImageHostOverrides.PreferredHost != nil {
		return nil
	}
	targets, err := NeededImageUploadTargetsForMetadataWithRegistry(registry, appCfg, trackers, "", meta)
	if err != nil {
		if logger != nil {
			logger.Warnf("trackers: preparation image host target resolution failed: %v", err)
		}
		return nil
	}
	if len(targets) == 0 {
		return nil
	}
	preferred := make(map[string]string, len(trackers))
	for _, target := range targets {
		host := strings.ToLower(strings.TrimSpace(target.Host))
		if host == "" || hostInList(host, meta.ImageHostOverrides.FailedHosts) {
			continue
		}
		for _, tracker := range target.Trackers {
			name := strings.ToUpper(strings.TrimSpace(tracker))
			if name == "" {
				continue
			}
			if _, exists := preferred[name]; !exists {
				preferred[name] = host
			}
		}
	}
	return preferred
}

func blockedPreparationImageHostFeedback(feedback api.ImageHostFeedback) api.ImageHostFeedback {
	feedback.Status = "blocked"
	if strings.TrimSpace(feedback.Message) == "" {
		feedback.Message = "image-host requirements could not be met"
	}
	if len(feedback.Warnings) == 0 {
		feedback.Warnings = []api.ImageHostWarning{{Message: feedback.Message}}
	}
	return feedback
}

func mergePreflightImageHostFailures(overrides *api.ImageHostOverrides, preflight imageHostPreflight) {
	for _, resolution := range preflight {
		mergeImageHostFeedbackFailures(overrides, resolution.feedback)
	}
}

func mergeImageHostFeedbackFailures(overrides *api.ImageHostOverrides, feedback api.ImageHostFeedback) {
	if overrides == nil {
		return
	}
	failedHosts := failedImageHostNames(feedback.Warnings)
	if len(failedHosts) == 0 {
		return
	}
	overrides.FailedHosts = normalizeImageHostNames(append(overrides.FailedHosts, failedHosts...))
}

// BuildUploadDryRun builds explicit payload previews without tracker submission.
// Shared preparation may still write local torrent artifacts, rehost images,
// and persist reusable image-slot state.
func (s *Service) BuildUploadDryRun(ctx context.Context, meta api.UploadSubject, trackersList []string) ([]api.TrackerDryRunEntry, error) {
	return s.buildUploadPreview(ctx, meta, trackersList, PreparationIntentDryRun)
}

// buildUploadPreview evaluates every resolved tracker builder and banned-group state.
func (s *Service) buildUploadPreview(
	ctx context.Context,
	meta api.UploadSubject,
	trackersList []string,
	intent PreparationIntent,
) ([]api.TrackerDryRunEntry, error) {
	logger := logging.FromContext(ctx, s.logger)
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	resolved := trackersList
	if len(resolved) == 0 {
		resolved = ResolveTrackersWithDefaultsAndRegistry(s.cfg, meta.Trackers, meta.TrackersRemove, logger, s.registry)
	}
	resolved = filterKnownTrackersWithRegistry(resolved, logger, s.registry)
	if len(resolved) == 0 {
		return nil, errors.New("trackers: no trackers configured")
	}
	if s.registry == nil {
		return nil, errors.New("trackers: registry not configured")
	}

	logger.Debugf("trackers: payload preview decision=build intent=%s trackers=%d", intent, len(resolved))
	bannedResults := s.dryRunBannedGroupResults(ctx, meta, resolved)

	preloaded, screenshotPreloadErr, descriptionPreloadErr := s.preloadUploadContentData(ctx, meta, resolved)
	if screenshotPreloadErr != nil {
		logger.Warnf(
			"trackers: payload preview screenshot preload failed intent=%s source=%s err=%s",
			intent,
			meta.SourcePath,
			redaction.RedactValue(screenshotPreloadErr.Error(), nil),
		)
	}
	if descriptionPreloadErr != nil && !errors.Is(descriptionPreloadErr, screenshotPreloadErr) {
		logger.Warnf(
			"trackers: payload preview description preload failed intent=%s source=%s err=%s",
			intent,
			meta.SourcePath,
			redaction.RedactValue(descriptionPreloadErr.Error(), nil),
		)
	}
	preflight := imageHostPreflight(nil)
	if screenshotPreloadErr == nil && (meta.ExactMedia == nil || !imageHostUploadSkipped(meta)) {
		preferredImageHosts := preparationImageHostPreferences(s.cfg, meta, resolved, logger, s.registry)
		preflight = s.preflightDescriptionImageHostsWithPreferences(ctx, meta, resolved, preferredImageHosts, preloaded, false)
		mergePreflightImageHostFailures(&meta.ImageHostOverrides, preflight)
	}

	results := make([]api.TrackerDryRunEntry, 0, len(resolved))
	for _, tracker := range resolved {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("context canceled: %w", ctx.Err())
		default:
		}

		entry := api.TrackerDryRunEntry{Tracker: tracker}
		definition, ok := s.registry.Lookup(tracker)
		if !ok {
			entry.Status = "not_supported"
			entry.Message = "tracker not registered"
			applyDryRunBannedGroupResult(&entry, bannedResults)
			results = append(results, entry)
			continue
		}
		trackerCfg := trackerConfigFor(s.cfg, tracker)
		trackerCfg = applyTrackerConfigOverrides(trackerCfg, meta.TrackerConfigOverrides)
		trackerMeta, err := prepareTrackerUploadTorrentWithRegistry(meta, s.cfg.MainSettings.DBPath, tracker, trackerCfg, s.registry)
		if err != nil {
			entry.Status = "error"
			entry.Message = safeTrackerMessage(err)
			applyDryRunBannedGroupResult(&entry, bannedResults)
			results = append(results, entry)
			continue
		}
		mode, _ := s.registry.LookupUploadContentModeForCategory(tracker, meta.Identity.Category)
		contentPreloadErr := screenshotPreloadErr
		if contentPreloadErr == nil && mode.UsesDescription() {
			contentPreloadErr = descriptionPreloadErr
		}
		if contentPreloadErr != nil && mode.UsesImages() {
			content := failedPreparedUploadContent(tracker, mode, contentPreloadErr)
			entry.Status = "blocked"
			entry.Message = content.Failure.Message
			entry.ContentFailure = content.Failure
			applyDryRunBannedGroupResult(&entry, bannedResults)
			results = append(results, entry)
			continue
		}
		content := s.prepareUploadContent(ctx, tracker, trackerMeta, trackerCfg, preloaded, preflight)
		mergeImageHostFeedbackFailures(&meta.ImageHostOverrides, content.ImageHost)
		if content.State == preparedUploadContentFailed {
			entry.Status = "blocked"
			entry.Message = content.Failure.Message
			entry.ContentFailure = content.Failure
			entry.ImageHost = content.ImageHost
			applyDryRunBannedGroupResult(&entry, bannedResults)
			results = append(results, entry)
			continue
		}
		plan, failure := definition.Prepare(ctx, s.preparationInput(ctx, intent, tracker, trackerMeta, trackerCfg, content.Assets))
		if failure != nil {
			entry.Status = "error"
			entry.Message = failure.Message()
			applyDryRunBannedGroupResult(&entry, bannedResults)
			results = append(results, entry)
			continue
		}
		preview := plan.DryRun()
		if err := plan.Release(); err != nil {
			logger.Warnf("trackers: plan release failed tracker=%s err=%s", tracker, redaction.RedactValue(err.Error(), nil))
		}
		if strings.TrimSpace(preview.Tracker) == "" {
			preview.Tracker = tracker
		}
		if strings.TrimSpace(preview.Status) == "" {
			preview.Status = "ready"
		}
		preview.ImageHost = content.ImageHost
		applyDryRunBannedGroupResult(&preview, bannedResults)
		results = append(results, preview)
	}

	return results, nil
}

type dryRunBannedGroupResult struct {
	banned bool
	reason string
	err    string
}

// dryRunBannedGroupResults refreshes and checks banned groups for dry-run
// annotations. A banned group marks the entry but does not suppress payload
// generation; refresh or cache errors are reported per tracker for diagnostics.
func (s *Service) dryRunBannedGroupResults(ctx context.Context, meta api.UploadSubject, trackers []string) map[string]dryRunBannedGroupResult {
	logger := logging.FromContext(ctx, s.logger)
	group := NormalizeBannedReleaseGroup(meta.Tag)
	if group == "" || len(trackers) == 0 || s.banned == nil {
		return nil
	}

	results := make(map[string]dryRunBannedGroupResult, len(trackers))
	for _, tracker := range trackers {
		name := strings.ToUpper(strings.TrimSpace(tracker))
		if name == "" {
			continue
		}
		if err := s.banned.RefreshDynamic(ctx, s.cfg, []string{name}, logger); err != nil {
			results[name] = dryRunBannedGroupResult{err: "banned group check failed: " + redaction.RedactValue(err.Error(), nil)}
			continue
		}
		banned, err := s.banned.IsBanned(name, group)
		if err != nil {
			results[name] = dryRunBannedGroupResult{err: "banned group check failed: " + redaction.RedactValue(err.Error(), nil)}
			continue
		}
		if banned {
			results[name] = dryRunBannedGroupResult{
				banned: true,
				reason: fmt.Sprintf("group %s is banned on %s", group, name),
			}
		}
	}
	return results
}

// NormalizeBannedReleaseGroup returns the canonical release group key used by
// upload, review, dry-run, and dupe-check banned-group decisions.
func NormalizeBannedReleaseGroup(tag string) string {
	return normalizeBannedGroupKey(tag)
}

func normalizeBannedGroupKey(group string) string {
	group = strings.Trim(strings.TrimSpace(group), "-")
	return strings.ToLower(strings.TrimSpace(group))
}

func applyDryRunBannedGroupResult(entry *api.TrackerDryRunEntry, results map[string]dryRunBannedGroupResult) {
	if entry == nil || len(results) == 0 {
		return
	}
	result, ok := results[strings.ToUpper(strings.TrimSpace(entry.Tracker))]
	if !ok {
		return
	}
	entry.Banned = result.banned
	entry.BannedReason = result.reason
	entry.BannedCheckError = result.err
}

func filterTrackersByBlocks(trackers []string, blocked map[string][]api.TrackerBlockReason, logger api.Logger) []string {
	if len(trackers) == 0 || len(blocked) == 0 {
		return trackers
	}

	filtered := make([]string, 0, len(trackers))
	for _, tracker := range trackers {
		name := strings.ToUpper(strings.TrimSpace(tracker))
		if name == "" {
			continue
		}

		reasons := blocked[name]
		if len(reasons) == 0 {
			filtered = append(filtered, tracker)
			continue
		}

		if logger != nil {
			logger.Warnf("trackers: skipping %s due to blocked state (%s)", name, formatTrackerBlockReasons(reasons))
		}
	}

	return filtered
}

func formatTrackerBlockReasons(reasons []api.TrackerBlockReason) string {
	if len(reasons) == 0 {
		return "blocked"
	}

	labels := make([]string, 0, len(reasons))
	seen := make(map[api.TrackerBlockReason]struct{}, len(reasons))
	for _, reason := range reasons {
		if _, ok := seen[reason]; ok {
			continue
		}
		seen[reason] = struct{}{}
		label := strings.TrimSpace(string(reason))
		if label != "" {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		return "blocked"
	}
	return strings.Join(labels, ", ")
}

func applyTrackerConfigOverrides(cfg config.TrackerConfig, overrides api.TrackerConfigOverrides) config.TrackerConfig {
	if overrides.Anon != nil {
		cfg.Anon = *overrides.Anon
	}
	if overrides.Draft != nil {
		cfg.Draft = *overrides.Draft
	}
	if overrides.ModQ != nil {
		cfg.ModQ = *overrides.ModQ
	}
	if overrides.Channel != nil {
		cfg.Channel = strings.TrimSpace(*overrides.Channel)
	}
	return cfg
}

func filterKnownTrackersWithRegistry(trackers []string, logger api.Logger, registry *Registry) []string {
	if len(trackers) == 0 {
		return trackers
	}

	filtered := make([]string, 0, len(trackers))
	for _, tracker := range trackers {
		upper := strings.ToUpper(strings.TrimSpace(tracker))
		if upper == "" {
			continue
		}
		_, registered := registry.LookupDescriptor(upper)
		if !registered {
			if logger != nil {
				logger.Infof("trackers: unknown tracker %q, skipping", tracker)
			}
			continue
		}
		filtered = append(filtered, upper)
	}

	return filtered
}

func resolveTrackers(cfg config.Config, override []string, remove []string) []string {
	trackers := []string{}
	if len(override) > 0 {
		trackers = normalizeTrackers(override)
	} else if len(cfg.Trackers.DefaultTrackers) > 0 {
		trackers = normalizeTrackers([]string(cfg.Trackers.DefaultTrackers))
	}

	if len(trackers) == 0 || len(remove) == 0 {
		return trackers
	}

	removeSet := make(map[string]struct{}, len(remove))
	for _, value := range normalizeTrackers(remove) {
		removeSet[value] = struct{}{}
	}

	filtered := trackers[:0]
	for _, tracker := range trackers {
		if _, found := removeSet[tracker]; !found {
			filtered = append(filtered, tracker)
		}
	}

	return filtered
}

func resolveTrackersWithDefaults(cfg config.Config, override []string, remove []string) []string {
	trackers := normalizeTrackers([]string(cfg.Trackers.DefaultTrackers))
	if len(override) > 0 {
		trackers = mergeTrackers(trackers, normalizeTrackers(override))
	}

	if len(trackers) == 0 || len(remove) == 0 {
		return trackers
	}

	removeSet := make(map[string]struct{}, len(remove))
	for _, value := range normalizeTrackers(remove) {
		removeSet[value] = struct{}{}
	}

	filtered := trackers[:0]
	for _, tracker := range trackers {
		if _, found := removeSet[tracker]; !found {
			filtered = append(filtered, tracker)
		}
	}

	return filtered
}

func mergeTrackers(base []string, extra []string) []string {
	if len(extra) == 0 {
		return base
	}

	seen := make(map[string]struct{}, len(base)+len(extra))
	merged := make([]string, 0, len(base)+len(extra))
	for _, tracker := range base {
		if tracker == "" {
			continue
		}
		if _, exists := seen[tracker]; exists {
			continue
		}
		seen[tracker] = struct{}{}
		merged = append(merged, tracker)
	}
	for _, tracker := range extra {
		if tracker == "" {
			continue
		}
		if _, exists := seen[tracker]; exists {
			continue
		}
		seen[tracker] = struct{}{}
		merged = append(merged, tracker)
	}
	return merged
}

func preparationGroupKey(group string, host string, usageScope string) string {
	trimmedGroup := strings.TrimSpace(group)
	trimmedHost := strings.ToLower(strings.TrimSpace(host))
	trimmedScope := normalizeUsageScope(usageScope)
	if trimmedHost == "" && trimmedScope == globalImageUsageScope {
		return trimmedGroup
	}
	return trimmedGroup + "|" + trimmedHost + "|" + trimmedScope
}

func preparationDescriptionGroup(
	grouped map[string]*api.PreparationDescription,
	order *[]string,
	groupKey string,
	candidate api.PreparationDescription,
) *api.PreparationDescription {
	baseKey := strings.TrimSpace(groupKey)
	if baseKey == "" {
		baseKey = "description"
	}
	if entry := matchingUnit3DPreparationDescriptionGroup(grouped, *order, baseKey, candidate); entry != nil {
		return entry
	}

	if entry, ok := grouped[baseKey]; ok && preparationDescriptionsMatch(*entry, candidate) {
		return entry
	}
	if _, ok := grouped[baseKey]; !ok {
		return addPreparationDescriptionGroup(grouped, order, baseKey, candidate)
	}

	for variant := 2; ; variant++ {
		key := preparationVariantGroupKey(baseKey, variant)
		if entry, ok := grouped[key]; ok && preparationDescriptionsMatch(*entry, candidate) {
			return entry
		}
		if _, ok := grouped[key]; !ok {
			return addPreparationDescriptionGroup(grouped, order, key, candidate)
		}
	}
}

func matchingUnit3DPreparationDescriptionGroup(
	grouped map[string]*api.PreparationDescription,
	order []string,
	groupKey string,
	candidate api.PreparationDescription,
) *api.PreparationDescription {
	if preparationDescriptionBaseGroup(groupKey) != "unit3d" {
		return nil
	}
	for _, key := range order {
		if preparationDescriptionBaseGroup(key) != "unit3d" {
			continue
		}
		entry := grouped[key]
		if entry == nil || !preparationDescriptionsMatch(*entry, candidate) {
			continue
		}
		return entry
	}
	return nil
}

func preparationDescriptionBaseGroup(groupKey string) string {
	baseGroup, _, _ := ParseDescriptionGroupKey(groupKey)
	if baseGroup == "" {
		baseGroup = strings.ToLower(strings.TrimSpace(groupKey))
	}
	return baseGroup
}

func addPreparationDescriptionGroup(
	grouped map[string]*api.PreparationDescription,
	order *[]string,
	groupKey string,
	candidate api.PreparationDescription,
) *api.PreparationDescription {
	entry := candidate
	entry.GroupKey = groupKey
	entry.Trackers = []string{}
	grouped[groupKey] = &entry
	*order = append(*order, groupKey)
	return &entry
}

func preparationDescriptionsMatch(left api.PreparationDescription, right api.PreparationDescription) bool {
	return left.RawDescription == right.RawDescription &&
		left.Description == right.Description &&
		left.HasOverride == right.HasOverride &&
		maps.Equal(left.ImagePreviews, right.ImagePreviews)
}

func mergePreparationImageHostFeedback(left api.ImageHostFeedback, right api.ImageHostFeedback) api.ImageHostFeedback {
	if left.Status == "" {
		return right
	}
	if right.Status == "" {
		return left
	}

	merged := left
	if imageHostStatusRank(right.Status) > imageHostStatusRank(merged.Status) {
		merged.Status = right.Status
	}
	if strings.TrimSpace(merged.SelectedHost) == "" {
		merged.SelectedHost = strings.TrimSpace(right.SelectedHost)
	} else if strings.TrimSpace(right.SelectedHost) != "" && !strings.EqualFold(strings.TrimSpace(merged.SelectedHost), strings.TrimSpace(right.SelectedHost)) {
		merged.SelectedHost = ""
	}
	merged.AllowedHosts = appendUniqueStrings(merged.AllowedHosts, right.AllowedHosts)
	merged.Warnings = appendUniqueImageHostWarnings(merged.Warnings, right.Warnings)
	merged.Reuploaded = merged.Reuploaded || right.Reuploaded

	leftMessage := strings.TrimSpace(merged.Message)
	rightMessage := strings.TrimSpace(right.Message)
	switch {
	case leftMessage == "":
		merged.Message = rightMessage
	case rightMessage == "" || leftMessage == rightMessage:
		merged.Message = leftMessage
	default:
		merged.Message = "Multiple image-host states apply to this description group."
	}

	return merged
}

func imageHostStatusRank(status string) int {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "blocked":
		return 4
	case "warning":
		return 3
	case "reuploaded":
		return 2
	case "reused":
		return 1
	default:
		return 0
	}
}

func appendUniqueStrings(values []string, additions []string) []string {
	if len(additions) == 0 {
		return values
	}
	seen := make(map[string]struct{}, len(values)+len(additions))
	out := make([]string, 0, len(values)+len(additions))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	for _, value := range additions {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func appendUniqueImageHostWarnings(values []api.ImageHostWarning, additions []api.ImageHostWarning) []api.ImageHostWarning {
	if len(additions) == 0 {
		return values
	}
	seen := make(map[string]struct{}, len(values)+len(additions))
	out := make([]api.ImageHostWarning, 0, len(values)+len(additions))
	for _, value := range values {
		host := strings.TrimSpace(value.Host)
		message := strings.TrimSpace(value.Message)
		if host == "" && message == "" {
			continue
		}
		key := strings.ToLower(host) + "\x00" + message
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, api.ImageHostWarning{Host: host, Message: message})
	}
	for _, value := range additions {
		host := strings.TrimSpace(value.Host)
		message := strings.TrimSpace(value.Message)
		if host == "" && message == "" {
			continue
		}
		key := strings.ToLower(host) + "\x00" + message
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, api.ImageHostWarning{Host: host, Message: message})
	}
	return out
}

func preparationVariantGroupKey(groupKey string, variant int) string {
	trimmed := strings.TrimSpace(groupKey)
	if variant <= 1 {
		return trimmed
	}
	parts := strings.SplitN(trimmed, "|", 3)
	if len(parts) == 3 {
		host := strings.TrimSpace(parts[1])
		if host == "" {
			host = "variant"
		}
		return fmt.Sprintf("%s|%s#%d|%s", strings.TrimSpace(parts[0]), host, variant, strings.TrimSpace(parts[2]))
	}
	return fmt.Sprintf("%s|variant:%d|%s", trimmed, variant, globalImageUsageScope)
}

func stabilizePreparationDescriptionGroupKeys(descriptions []api.PreparationDescription) []api.PreparationDescription {
	if len(descriptions) < 2 {
		return descriptions
	}

	countByBase := make(map[string]int, len(descriptions))
	for _, entry := range descriptions {
		baseGroup, _, _ := ParseDescriptionGroupKey(entry.GroupKey)
		if baseGroup == "" {
			baseGroup = strings.ToLower(strings.TrimSpace(entry.GroupKey))
		}
		if baseGroup == "" {
			continue
		}
		countByBase[baseGroup]++
	}

	for idx := range descriptions {
		baseGroup, _, _ := ParseDescriptionGroupKey(descriptions[idx].GroupKey)
		if baseGroup == "" {
			baseGroup = strings.ToLower(strings.TrimSpace(descriptions[idx].GroupKey))
		}
		if baseGroup == "" || countByBase[baseGroup] <= 1 {
			continue
		}
		descriptions[idx].GroupKey = stablePreparationDescriptionGroupKey(baseGroup, descriptions[idx].Trackers)
	}
	return descriptions
}

func stablePreparationDescriptionGroupKey(baseGroup string, trackers []string) string {
	base := strings.TrimSpace(baseGroup)
	normalized := normalizedPreparationGroupTrackers(trackers)
	if len(normalized) == 0 {
		return preparationGroupKey(base, "variant", globalImageUsageScope)
	}
	if len(normalized) == 1 {
		return preparationGroupKey(base, strings.ToLower(normalized[0]), trackerImageUsageScope(normalized[0]))
	}
	return preparationGroupKey(base, strings.ToLower(strings.Join(normalized, "+")), globalImageUsageScope)
}

func normalizedPreparationGroupTrackers(trackers []string) []string {
	if len(trackers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(trackers))
	normalized := make([]string, 0, len(trackers))
	for _, tracker := range trackers {
		value := strings.ToUpper(strings.TrimSpace(tracker))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	return normalized
}

func normalizeTrackers(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		upper := strings.ToUpper(trimmed)
		if _, exists := seen[upper]; exists {
			continue
		}
		seen[upper] = struct{}{}
		out = append(out, upper)
	}
	return out
}
