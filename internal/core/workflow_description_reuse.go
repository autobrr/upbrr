// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/comparisons"
	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func loadLegacyDescriptionDefaults(ctx context.Context, repo api.DescriptionReuseRepository, logger api.Logger) (*config.DescriptionSettingsConfig, error) {
	loader, ok := repo.(interface {
		LoadLegacyDescriptionDefaults(context.Context) ([]byte, error)
	})
	if !ok {
		return nil, nil
	}
	payload, err := loader.LoadLegacyDescriptionDefaults(ctx)
	if err != nil {
		return nil, fmt.Errorf("workflow reusable descriptions: load legacy defaults: %w", err)
	}
	if len(payload) == 0 {
		return nil, nil
	}
	defaults, err := config.LoadEmbeddedDefaultConfig()
	if err != nil {
		return nil, fmt.Errorf("workflow reusable descriptions: load embedded defaults: %w", err)
	}
	if err := json.Unmarshal(payload, &defaults.Description); err != nil {
		logger.Warnf("workflow reusable descriptions: legacy defaults snapshot is unreadable")
		return nil, nil
	}
	return &defaults.Description, nil
}

// PrepareReusableDescriptions returns fully successful public output for the
// workflow repository to commit atomically with its owning snapshot.
func (b workflowDescriptionBuilder) PrepareReusableDescriptions(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	privateMedia any,
	instructions api.DescriptionInstructions,
	snapshot api.DescriptionSet,
) (*api.ReusableDescriptionRecord, error) {
	if b.reuse == nil || !workflowDescriptionSnapshotFullyCompleted(projections, snapshot) {
		return nil, nil
	}
	sourcePath, compatibilityFingerprint, _, available, err := b.reusableDescriptionInputs(
		ctx, release, projections, media, privateMedia, instructions,
	)
	if err != nil {
		return nil, fmt.Errorf("workflow reusable descriptions: fingerprint: %w", err)
	}
	if !available {
		return nil, nil
	}
	renderer, err := b.rendererVersion(projections)
	if err != nil {
		return nil, err
	}
	reusable := api.ReusableDescription{
		RendererVersion:          renderer,
		CompatibilityFingerprint: compatibilityFingerprint,
		Descriptions:             cloneWorkflowRenderedDescriptions(snapshot.Descriptions),
		TrackerResults:           slices.Clone(snapshot.TrackerResults),
		Overrides:                slices.Clone(instructions.Overrides),
	}
	if !reusable.Valid() {
		return nil, nil
	}
	return &api.ReusableDescriptionRecord{SourcePath: sourcePath, Description: reusable}, nil
}

// RestoreCompatibleDescriptions materializes a fresh description snapshot
// only from current dependencies. A current explicit override must rebuild so
// its text cannot be replaced by cached rendered output.
func (b workflowDescriptionBuilder) RestoreCompatibleDescriptions(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	privateMedia any,
	instructions api.DescriptionInstructions,
) (api.DescriptionSet, api.DescriptionInstructions, error) {
	if resources, wrapped := privateMedia.(releaseworkflow.DescriptionResources); wrapped &&
		(resources.AudioAnalysis.ID != "" || resources.AudioPaths != nil || resources.HDR != nil || len(resources.HDRArtifacts) > 0) {
		return api.DescriptionSet{}, instructions, nil
	}
	if err := ctx.Err(); err != nil {
		return api.DescriptionSet{}, instructions, fmt.Errorf("workflow reusable descriptions: %w", err)
	}
	if b.reuse == nil || len(instructions.Overrides) > 0 {
		return api.DescriptionSet{}, instructions, nil
	}
	sourcePath, compatibilityFingerprint, legacyFingerprints, available, err := b.reusableDescriptionInputs(
		ctx, release, projections, media, privateMedia, instructions,
	)
	if err != nil {
		return api.DescriptionSet{}, instructions, fmt.Errorf("workflow reusable descriptions: fingerprint: %w", err)
	}
	if !available {
		return api.DescriptionSet{}, instructions, nil
	}
	reusable, found, err := b.reuse.LoadReusableDescription(ctx, sourcePath)
	if err != nil {
		return api.DescriptionSet{}, instructions, fmt.Errorf("workflow reusable descriptions: load: %w", err)
	}
	if !found || !reusable.Valid() ||
		reusable.CompatibilityFingerprint != compatibilityFingerprint && !slices.Contains(legacyFingerprints, reusable.CompatibilityFingerprint) {
		return api.DescriptionSet{}, instructions, nil
	}

	renderer, err := b.rendererVersion(projections)
	if err != nil {
		return api.DescriptionSet{}, instructions, err
	}
	restoredInstructions := instructions
	restoredInstructions.Overrides = slices.Clone(reusable.Overrides)
	reusableSnapshot := api.DescriptionSet{
		Descriptions:   cloneWorkflowRenderedDescriptions(reusable.Descriptions),
		TrackerResults: slices.Clone(reusable.TrackerResults),
		Status:         api.StageStatusCompleted,
	}
	reusableValidForProjections := workflowDescriptionSnapshotFullyCompleted(projections, reusableSnapshot)
	needsGroupMigration := reusable.CompatibilityFingerprint != compatibilityFingerprint && !reusableValidForProjections
	if needsGroupMigration {
		restoredInstructions.Overrides = resolveRestoredOverrideTrackers(reusable.Overrides, reusable.Descriptions)
	}
	if reusable.RendererVersion != renderer || needsGroupMigration {
		// Keep compatible explicit edits while rebuilding output for the active renderer.
		snapshot, buildErr := b.Build(ctx, release, projections, media, privateMedia, restoredInstructions, time.Time{})
		if buildErr != nil {
			return snapshot, restoredInstructions, buildErr
		}
		if needsGroupMigration && len(restoredInstructions.Overrides) > 0 {
			restoredInstructions.Overrides = alignRestoredOverridesToSnapshot(restoredInstructions.Overrides, snapshot.Descriptions)
			inputFingerprint, templateFingerprint, fpErr := b.Fingerprints(
				ctx, release, projections, media, privateMedia, restoredInstructions,
			)
			if fpErr != nil {
				return api.DescriptionSet{}, instructions, fmt.Errorf("workflow reusable descriptions: current fingerprints: %w", fpErr)
			}
			snapshot.InputFingerprint = inputFingerprint
			snapshot.TemplateFingerprint = templateFingerprint
		}
		return snapshot, restoredInstructions, nil
	}
	if !reusableValidForProjections {
		return api.DescriptionSet{}, instructions, nil
	}
	inputFingerprint, templateFingerprint, err := b.Fingerprints(
		ctx, release, projections, media, privateMedia, restoredInstructions,
	)
	if err != nil {
		return api.DescriptionSet{}, instructions, fmt.Errorf("workflow reusable descriptions: current fingerprints: %w", err)
	}
	reusableSnapshot.InputFingerprint = inputFingerprint
	reusableSnapshot.TemplateFingerprint = templateFingerprint
	return reusableSnapshot, restoredInstructions, nil
}

func (b workflowDescriptionBuilder) reusableDescriptionInputs(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	privateMedia any,
	instructions api.DescriptionInstructions,
) (string, api.WorkflowFingerprint, []api.WorkflowFingerprint, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", "", nil, false, fmt.Errorf("workflow reusable descriptions: %w", err)
	}
	compatibilityInstructions := instructions
	compatibilityInstructions.Overrides = nil
	subject, err := b.resolveSubject(ctx, release, projections, compatibilityInstructions)
	if err != nil {
		return "", "", nil, false, err
	}
	retainWorkflowScreenshotSelection(&subject, privateMedia)
	binding := subject.MediaBinding
	if !binding.Valid() || !binding.CompatibilityKey.Valid() {
		return "", "", nil, false, nil
	}
	resourceSubject := subject
	if len(instructions.Overrides) > 0 {
		resourceSubject, err = b.resolveSubject(ctx, release, projections, instructions)
		if err != nil {
			return "", "", nil, false, err
		}
	}
	exactMedia, err := b.resolveWorkflowDescriptionMedia(ctx, resourceSubject, privateMedia, media)
	if err != nil {
		return "", "", nil, false, err
	}
	descriptionSubject := api.NewDescriptionSubject(subject)
	descriptionSubject.ExactMedia = exactMedia
	if resources, wrapped := privateMedia.(releaseworkflow.DescriptionResources); wrapped {
		privateMedia = resources.Media
	}
	retained, _ := privateMedia.(workflowMediaPrivateArtifacts)
	fingerprint, legacyFingerprints, available, err := workflowReusableDescriptionFingerprint(
		ctx, b.config, b.legacyDefaults, binding.CompatibilityKey, projections, compatibilityInstructions, descriptionSubject, retained.legacyImageFormats,
	)
	if err != nil {
		return "", "", nil, false, err
	}
	return binding.SourcePath, fingerprint, legacyFingerprints, available, nil
}

type workflowReusableDescriptionImage struct {
	ContentSHA256 string
	Image         api.ScreenshotImage
}

type workflowReusableDescriptionDVDMenu struct {
	ContentSHA256 string
	Image         api.DVDMenuCaptureImage
}

type workflowReusableDescriptionHostedImage struct {
	Tonemapping  api.ScreenshotTonemapping `json:",omitempty"`
	ImageSHA256  string
	Host         string
	UsageScope   string
	AccountScope string
	ImgURL       string
	RawURL       string
	WebURL       string
	SizeBytes    int64
}

type workflowReusableDescriptionMedia struct {
	ComparisonFingerprint api.WorkflowFingerprint
	ComparisonUploads     [][]workflowReusableDescriptionHostedImage
	Screenshots           []workflowReusableDescriptionImage
	DVDMenus              []workflowReusableDescriptionDVDMenu
	ScreenshotUploads     []workflowReusableDescriptionHostedImage
	DVDMenuUploads        []workflowReusableDescriptionHostedImage
}

type workflowReusableDescriptionReportResources struct {
	SummarySHA256     string
	ExtSummarySHA256  string
	FullSummarySHA256 string
}

type workflowReusableDescriptionDiscResources struct {
	MediaInfoTextSHA256 string
	Reports             []workflowReusableDescriptionReportResources
}

type workflowReusableDescriptionLocalResources struct {
	MediaInfoTextSHA256 string
	Discs               []workflowReusableDescriptionDiscResources
}

func workflowReusableDescriptionFingerprint(
	ctx context.Context,
	cfg config.Config,
	legacyDefaults *config.DescriptionSettingsConfig,
	compatibilityKey api.MediaCompatibilityKey,
	projections api.TrackerReleaseProjectionSet,
	instructions api.DescriptionInstructions,
	subject api.DescriptionSubject,
	legacyFormats map[string]workflowLegacyImageFormat,
) (api.WorkflowFingerprint, []api.WorkflowFingerprint, bool, error) {
	normalizedSubject, localResources, available, err := normalizeReusableDescriptionSubject(ctx, subject)
	if err != nil || !available {
		return "", nil, available, err
	}
	normalizedMedia, available, err := normalizeReusableDescriptionMedia(ctx, subject.ExactMedia)
	if err != nil || !available {
		return "", nil, available, err
	}
	cfg.Trackers = cfg.Trackers.WithoutScreenshotSpacing()
	// v4 included the original presentation settings in source compatibility.
	previousSettings := []config.DescriptionSettingsConfig{cfg.Description}
	if legacyDefaults != nil {
		previousSettings = append(previousSettings, *legacyDefaults)
	}
	cfg.Description = config.DescriptionSettingsConfig{}
	currentProjections := reusableDescriptionProjections(projections.Projections)
	computeFingerprints := func(targetProjections []api.TrackerReleaseProjection) (api.WorkflowFingerprint, []api.WorkflowFingerprint, error) {
		mediaCopy := normalizedMedia
		mediaCopy.Screenshots = slices.Clone(normalizedMedia.Screenshots)
		mediaCopy.DVDMenus = slices.Clone(normalizedMedia.DVDMenus)
		payload := struct {
			Version                              string
			Config                               config.Config
			CompatibilityKey                     api.MediaCompatibilityKey
			Projections                          []api.TrackerReleaseProjection
			Instructions                         api.DescriptionInstructions
			Subject                              api.DescriptionSubject
			SuppressImportedScreenshotReferences map[string]bool
			LocalResources                       workflowReusableDescriptionLocalResources
			ExactMedia                           workflowReusableDescriptionMedia
		}{
			Version:                              "description-reuse-v5",
			Config:                               cfg,
			CompatibilityKey:                     compatibilityKey,
			Projections:                          targetProjections,
			Instructions:                         instructions,
			Subject:                              normalizedSubject,
			SuppressImportedScreenshotReferences: subject.SuppressImportedScreenshotReferences,
			LocalResources:                       localResources,
			ExactMedia:                           mediaCopy,
		}
		legacyAvailable := true
		for index := range payload.ExactMedia.Screenshots {
			if original, exists := legacyFormats[subject.ExactMedia.Screenshots[index].Path]; exists {
				legacyAvailable = legacyAvailable && !original.Conflicting
				payload.ExactMedia.Screenshots[index].Image.Format = original.Format
			}
		}
		for index := range payload.ExactMedia.DVDMenus {
			if original, exists := legacyFormats[subject.ExactMedia.DVDMenus[index].Path]; exists {
				legacyAvailable = legacyAvailable && !original.Conflicting
				payload.ExactMedia.DVDMenus[index].Image.Format = original.Format
			}
		}
		legacyFingerprints := make([]api.WorkflowFingerprint, 0, 2*len(previousSettings)+1)
		legacyTMDB := payload.Subject.ProviderMetadata.TMDB
		if legacyTMDB != nil && len(legacyTMDB.PTBRSeasons) > 0 {
			retained := *legacyTMDB
			retained.PTBRSeasons = nil
			legacyTMDB = &retained
		}
		appendPreviousFingerprints := func() error {
			previous := payload
			previous.Version = "description-reuse-v4"
			previous.Subject.EpisodeTitle = ""
			previous.Subject.TVPack = false
			previous.Subject.HDRFacts = api.HDRFacts{}
			previous.Subject.ReleaseFeatures = nil
			appendFingerprint := func() error {
				fingerprint, err := api.CanonicalWorkflowFingerprint(previous)
				if err != nil {
					return fmt.Errorf("workflow reusable descriptions: canonical fingerprint: %w", err)
				}
				legacyFingerprints = append(legacyFingerprints, fingerprint)
				return nil
			}
			for _, settings := range previousSettings {
				settings.SectionOrder = nil
				settings.TrackerSectionOrders = nil
				settings.AudioPlotsLabel = ""
				settings.HDRPlotsLabel = ""
				settings.VOBReportLabel = ""
				settings.ScreenshotLabel = ""
				settings.Labels = nil
				settings.ItemOptions = nil
				previous.Config.Description = settings
				tmdb := legacyTMDB
				previous.Subject.ProviderMetadata.TMDB = tmdb
				if err := appendFingerprint(); err != nil {
					return err
				}
				if tmdb != nil && tmdb.LogoLookupAttempted && !tmdb.LogoLookupPending {
					languages, _ := config.ParseLogoLanguages(settings.LogoLanguage)
					if preference := strings.Join(languages, ","); preference != tmdb.LogoLanguagePreference {
						// Compare against the known prior preference with the artwork still bound.
						retained := *tmdb
						retained.LogoLanguagePreference = preference
						previous.Subject.ProviderMetadata.TMDB = &retained
						if err := appendFingerprint(); err != nil {
							return err
						}
					}
				}
			}
			return nil
		}
		if legacyAvailable {
			if err := appendPreviousFingerprints(); err != nil {
				return "", nil, err
			}
		}
		// Older records included the format label. Accept that exact dependency hash,
		// but store byte-bound compatibility so later format inspection preserves edits.
		for index := range payload.ExactMedia.Screenshots {
			payload.ExactMedia.Screenshots[index].Image.Format = ""
		}
		for index := range payload.ExactMedia.DVDMenus {
			payload.ExactMedia.DVDMenus[index].Image.Format = ""
		}
		previous := payload
		previous.Subject.ProviderMetadata.TMDB = legacyTMDB
		previousFingerprint, err := api.CanonicalWorkflowFingerprint(previous)
		if err != nil {
			return "", nil, fmt.Errorf("workflow reusable descriptions: canonical fingerprint: %w", err)
		}
		legacyFingerprints = append(legacyFingerprints, previousFingerprint)
		if err := appendPreviousFingerprints(); err != nil {
			return "", nil, err
		}
		payload.Version = "description-reuse-v6"
		if tmdb := payload.Subject.ProviderMetadata.TMDB; tmdb != nil {
			// Lookup provenance can change while the selected artwork stays the same.
			retained := *tmdb
			retained.LogoLanguagePreference = ""
			retained.LogoLookupAttempted = false
			retained.LogoLookupPending = false
			payload.Subject.ProviderMetadata.TMDB = &retained
		}
		fingerprint, err := api.CanonicalWorkflowFingerprint(payload)
		if err != nil {
			return "", nil, fmt.Errorf("workflow reusable descriptions: canonical fingerprint: %w", err)
		}
		return fingerprint, legacyFingerprints, nil
	}
	fingerprint, legacyFingerprints, err := computeFingerprints(currentProjections)
	if err != nil {
		return "", nil, false, err
	}
	// DP previously had no dedicated description group; accept its exact prior
	// projection fingerprint so saved edits migrate instead of being discarded.
	var legacyDPProjections []api.TrackerReleaseProjection
	for index := range currentProjections {
		if strings.EqualFold(string(currentProjections[index].TrackerID), "DP") &&
			strings.TrimSpace(currentProjections[index].DescriptionGroup) != "" {
			if legacyDPProjections == nil {
				legacyDPProjections = slices.Clone(currentProjections)
			}
			legacyDPProjections[index].DescriptionGroup = ""
		}
	}
	if legacyDPProjections != nil {
		dpCurrent, dpLegacy, err := computeFingerprints(legacyDPProjections)
		if err != nil {
			return "", nil, false, err
		}
		legacyFingerprints = append(legacyFingerprints, dpCurrent)
		legacyFingerprints = append(legacyFingerprints, dpLegacy...)
	}
	return fingerprint, legacyFingerprints, true, nil
}

func reusableDescriptionProjections(projections []api.TrackerReleaseProjection) []api.TrackerReleaseProjection {
	targets := workflowDescriptionTargets(projections)
	result := slices.Clone(targets)
	for index := range result {
		projection := &result[index]
		projection.DuplicatePolicyFingerprint = ""
		projection.DuplicateTargetFingerprint = ""
		projection.DuplicateSearchFingerprint = ""
		projection.NamingFingerprint = ""
		projection.WaivableRuleFingerprint = ""
		projection.RuleAuthorizationFingerprint = ""
		projection.InputFingerprint = ""
		projection.CatalogFingerprint = ""
		projection.ConfigFingerprint = ""
		projection.ProjectorFingerprint = ""
		projection.CriteriaFingerprint = ""
		projection.PreparedResourceFingerprint = ""
	}
	return result
}

func normalizeReusableDescriptionSubject(
	ctx context.Context,
	subject api.DescriptionSubject,
) (api.DescriptionSubject, workflowReusableDescriptionLocalResources, bool, error) {
	resources := workflowReusableDescriptionLocalResources{
		Discs: make([]workflowReusableDescriptionDiscResources, 0, len(subject.Discs)),
	}
	var available bool
	var err error
	resources.MediaInfoTextSHA256, available, err = reusableDescriptionFileDigest(ctx, subject.MediaInfoTextPath)
	if err != nil || !available {
		return api.DescriptionSubject{}, workflowReusableDescriptionLocalResources{}, available, err
	}
	subject.MediaInfoTextPath = ""
	subject.MediaBinding.PreparedMediaFingerprint = ""
	subject.MediaBinding.PreparedGeneration = 0
	subject.Identity.Generation = 0
	subject.Identity.ResolvedAt = time.Time{}
	subject.Identity.Resolution = api.IdentityResolutionKey{}
	subject.Identity.Dependencies = api.IdentityDependencySet{}
	subject.ProviderMetadata.Generation = 0
	subject.ProviderMetadata.UpdatedAt = time.Time{}
	for trackerIndex := range subject.TrackerData {
		subject.TrackerData[trackerIndex].UpdatedAt = time.Time{}
	}
	for discIndex := range subject.Discs {
		disc := &subject.Discs[discIndex]
		discResources := workflowReusableDescriptionDiscResources{
			Reports: make([]workflowReusableDescriptionReportResources, 0, len(disc.Reports)),
		}
		discResources.MediaInfoTextSHA256, available, err = reusableDescriptionFileDigest(ctx, disc.MediaInfoTextPath)
		if err != nil || !available {
			return api.DescriptionSubject{}, workflowReusableDescriptionLocalResources{}, available, err
		}
		disc.Root = ""
		disc.VideoPath = ""
		disc.FileList = nil
		disc.MediaInfoJSONPath = ""
		disc.MediaInfoTextPath = ""
		disc.DVDIFOPath = ""
		disc.DVDVOBPath = ""
		for reportIndex := range disc.Reports {
			report := &disc.Reports[reportIndex]
			resourcesForReport := workflowReusableDescriptionReportResources{}
			resourcesForReport.SummarySHA256, available, err = reusableDescriptionFileDigest(ctx, report.SummaryPath)
			if err != nil || !available {
				return api.DescriptionSubject{}, workflowReusableDescriptionLocalResources{}, available, err
			}
			resourcesForReport.ExtSummarySHA256, available, err = reusableDescriptionFileDigest(ctx, report.ExtSummaryPath)
			if err != nil || !available {
				return api.DescriptionSubject{}, workflowReusableDescriptionLocalResources{}, available, err
			}
			resourcesForReport.FullSummarySHA256, available, err = reusableDescriptionFileDigest(ctx, report.FullSummaryPath)
			if err != nil || !available {
				return api.DescriptionSubject{}, workflowReusableDescriptionLocalResources{}, available, err
			}
			report.SummaryPath = ""
			report.ExtSummaryPath = ""
			report.FullSummaryPath = ""
			discResources.Reports = append(discResources.Reports, resourcesForReport)
		}
		resources.Discs = append(resources.Discs, discResources)
	}
	subject.ExactMedia = nil
	return subject, resources, true, nil
}

func normalizeReusableDescriptionMedia(
	ctx context.Context,
	exact *api.ExactMediaAssets,
) (workflowReusableDescriptionMedia, bool, error) {
	if exact == nil {
		return workflowReusableDescriptionMedia{}, true, nil
	}
	// Automatic HDR output must rebuild against its current exact authority.
	// All-final editor text resolves no HDR assets and remains reusable.
	if exact.HDRAnalysis != nil || len(exact.HDRPlots) > 0 {
		return workflowReusableDescriptionMedia{}, false, nil
	}
	normalized := workflowReusableDescriptionMedia{
		Screenshots: make([]workflowReusableDescriptionImage, 0, len(exact.Screenshots)),
		DVDMenus:    make([]workflowReusableDescriptionDVDMenu, 0, len(exact.DVDMenus)),
	}
	digestsByPath := make(map[string]string, len(exact.Screenshots)+len(exact.DVDMenus))
	for _, image := range exact.Screenshots {
		if strings.TrimSpace(image.Path) == "" {
			return workflowReusableDescriptionMedia{}, false, nil
		}
		digest, available, err := reusableDescriptionFileDigest(ctx, image.Path)
		if err != nil || !available {
			return workflowReusableDescriptionMedia{}, available, err
		}
		digestsByPath[image.Path] = digest
		image.Path = ""
		// Actual bytes are already bound below; optional provenance enrichment is not a content change.
		image.ContentSHA256 = ""
		image.UploadedAt = time.Time{}
		normalized.Screenshots = append(normalized.Screenshots, workflowReusableDescriptionImage{
			ContentSHA256: digest,
			Image:         image,
		})
	}
	for _, menu := range exact.DVDMenus {
		if strings.TrimSpace(menu.Path) == "" {
			return workflowReusableDescriptionMedia{}, false, nil
		}
		digest, available, err := reusableDescriptionFileDigest(ctx, menu.Path)
		if err != nil || !available {
			return workflowReusableDescriptionMedia{}, available, err
		}
		digestsByPath[menu.Path] = digest
		menu.Path = ""
		menu.ContentSHA256 = ""
		menu.UploadedAt = time.Time{}
		normalized.DVDMenus = append(normalized.DVDMenus, workflowReusableDescriptionDVDMenu{
			ContentSHA256: digest,
			Image:         menu,
		})
	}
	var err error
	if exact.Comparisons != nil {
		normalized.ComparisonFingerprint, err = comparisons.ReviewFingerprint(*exact.Comparisons)
		if err != nil {
			return workflowReusableDescriptionMedia{}, false, fmt.Errorf("workflow reusable descriptions: fingerprint comparisons: %w", err)
		}
		for _, row := range exact.Comparisons.Rows {
			if row.Excluded {
				continue
			}
			for _, cell := range row.Cells {
				image := exact.ComparisonImages[cell.ArtifactID]
				digest, available, err := reusableDescriptionFileDigest(ctx, image.Path)
				if err != nil || !available || digest == "" || digest != cell.ContentSHA256 {
					return workflowReusableDescriptionMedia{}, false, err
				}
				digestsByPath[image.Path] = digest
				links, err := normalizeReusableDescriptionHostedImages(exact.ComparisonUploads[cell.ArtifactID], digestsByPath)
				if err != nil {
					return workflowReusableDescriptionMedia{}, false, err
				}
				// The review fingerprint binds cell order. Retain one list per cell,
				// including empty lists, so equal-content cells keep separate links.
				normalized.ComparisonUploads = append(normalized.ComparisonUploads, links)
			}
		}
	}
	normalized.ScreenshotUploads, err = normalizeReusableDescriptionHostedImages(exact.ScreenshotUploads, digestsByPath)
	if err != nil {
		return workflowReusableDescriptionMedia{}, false, err
	}
	normalized.DVDMenuUploads, err = normalizeReusableDescriptionHostedImages(exact.DVDMenuUploads, digestsByPath)
	if err != nil {
		return workflowReusableDescriptionMedia{}, false, err
	}
	return normalized, true, nil
}

func normalizeReusableDescriptionHostedImages(
	links []api.UploadedImageLink,
	digestsByPath map[string]string,
) ([]workflowReusableDescriptionHostedImage, error) {
	if links == nil {
		return nil, nil
	}
	result := make([]workflowReusableDescriptionHostedImage, 0, len(links))
	for _, link := range links {
		digest, exists := digestsByPath[link.ImagePath]
		if !exists {
			return nil, errors.New("workflow reusable descriptions: hosted image source is unavailable")
		}
		result = append(result, workflowReusableDescriptionHostedImage{
			Tonemapping:  link.Tonemapping,
			ImageSHA256:  digest,
			Host:         link.Host,
			UsageScope:   link.UsageScope,
			AccountScope: link.AccountScope,
			ImgURL:       link.ImgURL,
			RawURL:       link.RawURL,
			WebURL:       link.WebURL,
			SizeBytes:    link.SizeBytes,
		})
	}
	return result, nil
}

func reusableDescriptionFileDigest(ctx context.Context, pathValue string) (string, bool, error) {
	pathValue = strings.TrimSpace(pathValue)
	if pathValue == "" {
		return "", true, nil
	}
	digest, err := workflowMediaContentSHA256(ctx, pathValue)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("workflow reusable descriptions: hash resource: %w", err)
	}
	return digest, true, nil
}

func workflowDescriptionSnapshotFullyCompleted(
	projections api.TrackerReleaseProjectionSet,
	snapshot api.DescriptionSet,
) bool {
	targets := workflowDescriptionTargets(projections.Projections)
	if snapshot.Status != api.StageStatusCompleted || len(targets) == 0 || len(snapshot.Descriptions) == 0 ||
		len(snapshot.Failures) > 0 || len(snapshot.RequiredActions) > 0 || len(snapshot.TrackerResults) != len(targets) {
		return false
	}
	covered := make(map[api.TrackerID]struct{}, len(targets))
	for _, description := range snapshot.Descriptions {
		baseGroup := strings.TrimSpace(strings.SplitN(description.GroupKey, "|", 2)[0])
		empty := strings.TrimSpace(description.Source) == ""
		if baseGroup == "" || empty != (strings.TrimSpace(description.Rendered) == "") {
			return false
		}
		for _, trackerID := range description.TrackerIDs {
			if _, exists := covered[trackerID]; exists {
				return false
			}
			matched := false
			for _, projection := range targets {
				if projection.TrackerID == trackerID &&
					(!empty || projection.Artifacts.AllowEmptyDescription) &&
					(projection.DescriptionGroup == "" || strings.EqualFold(strings.TrimSpace(projection.DescriptionGroup), baseGroup)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
			covered[trackerID] = struct{}{}
		}
	}
	completed := make(map[api.TrackerID]struct{}, len(snapshot.TrackerResults))
	for _, result := range snapshot.TrackerResults {
		if result.Status != api.StageStatusCompleted {
			return false
		}
		if _, exists := completed[result.TrackerID]; exists {
			return false
		}
		completed[result.TrackerID] = struct{}{}
	}
	for _, projection := range targets {
		if _, covered := covered[projection.TrackerID]; !covered {
			return false
		}
		if _, completed := completed[projection.TrackerID]; !completed {
			return false
		}
	}
	return true
}

func resolveRestoredOverrideTrackers(
	overrides []api.DescriptionOverrideInput,
	descriptions []api.RenderedDescription,
) []api.DescriptionOverrideInput {
	if len(overrides) == 0 {
		return nil
	}
	assigned := make([][]api.TrackerID, len(overrides))
	for _, desc := range descriptions {
		legacyBase, _, _ := trackers.ParseDescriptionGroupKey(desc.GroupKey)
		for _, trackerID := range desc.TrackerIDs {
			if idx, ok := selectLegacyOverrideForTracker(overrides, legacyBase, trackerID); ok {
				assigned[idx] = append(assigned[idx], trackerID)
			}
		}
	}
	resolved := make([]api.DescriptionOverrideInput, 0, len(overrides))
	for idx, override := range overrides {
		if len(assigned[idx]) == 0 {
			continue
		}
		override.TrackerIDs = assigned[idx]
		resolved = append(resolved, override)
	}
	return resolved
}

func selectLegacyOverrideForTracker(
	overrides []api.DescriptionOverrideInput,
	legacyBase string,
	trackerID api.TrackerID,
) (int, bool) {
	normalizedTracker := strings.ToUpper(strings.TrimSpace(string(trackerID)))
	if normalizedTracker == "" {
		return 0, false
	}
	trackerScope := "tracker:" + normalizedTracker
	trackerHost := strings.ToLower(normalizedTracker)

	bestIdx, bestScore := -1, -1
	fallbackIdx, ambiguous := -1, false
	for idx, override := range overrides {
		base, host, scope := trackers.ParseDescriptionGroupKey(override.GroupKey)
		explicit := slices.ContainsFunc(override.TrackerIDs, func(candidate api.TrackerID) bool {
			return strings.EqualFold(strings.TrimSpace(string(candidate)), normalizedTracker)
		})
		if (explicit || (len(override.TrackerIDs) == 0 && base == "default")) && !ambiguous {
			if fallbackIdx >= 0 && (!strings.EqualFold(strings.TrimSpace(overrides[fallbackIdx].Source), strings.TrimSpace(override.Source)) ||
				overrides[fallbackIdx].Final != override.Final) {
				fallbackIdx, ambiguous = -1, true
			} else {
				fallbackIdx = idx
			}
		}
		if len(override.TrackerIDs) > 0 && !explicit {
			continue
		}
		if legacyBase == "" || base != legacyBase {
			continue
		}
		score := 0
		switch scope {
		case trackerScope:
			score += 4
		case "global":
			score += 2
		}
		if host == trackerHost {
			score++
		}
		if score > bestScore {
			bestIdx, bestScore = idx, score
		}
	}
	if bestIdx >= 0 {
		return bestIdx, true
	}
	return fallbackIdx, fallbackIdx >= 0
}

func alignRestoredOverridesToSnapshot(
	overrides []api.DescriptionOverrideInput,
	descriptions []api.RenderedDescription,
) []api.DescriptionOverrideInput {
	if len(overrides) == 0 {
		return nil
	}
	type overrideSemantic struct {
		source string
		final  bool
	}
	type matchedGroup struct {
		override   api.DescriptionOverrideInput
		trackerIDs []api.TrackerID
	}
	aligned := make([]api.DescriptionOverrideInput, 0, len(descriptions))
	rendered := make(map[api.TrackerID]bool)
	for _, desc := range descriptions {
		var groups []matchedGroup
		groupBySemantic := make(map[overrideSemantic]int)
		for _, trackerID := range desc.TrackerIDs {
			rendered[trackerID] = true
			idx := slices.IndexFunc(overrides, func(override api.DescriptionOverrideInput) bool {
				return slices.ContainsFunc(override.TrackerIDs, func(candidate api.TrackerID) bool {
					return strings.EqualFold(strings.TrimSpace(string(candidate)), string(trackerID))
				})
			})
			if idx < 0 {
				continue
			}
			override := overrides[idx]
			sem := overrideSemantic{source: strings.TrimSpace(override.Source), final: override.Final}
			groupIdx, ok := groupBySemantic[sem]
			if !ok {
				groupIdx = len(groups)
				groupBySemantic[sem] = groupIdx
				groups = append(groups, matchedGroup{override: override})
			}
			groups[groupIdx].trackerIDs = append(groups[groupIdx].trackerIDs, trackerID)
		}
		if len(groups) == 0 {
			continue
		}
		base, _, _ := trackers.ParseDescriptionGroupKey(desc.GroupKey)
		if base == "" {
			base = strings.TrimSpace(desc.GroupKey)
		}
		for _, group := range groups {
			override := group.override
			override.GroupKey = desc.GroupKey
			override.TrackerIDs = group.trackerIDs
			if len(groups) > 1 {
				override.GroupKey = alignedDistinctOverrideGroupKey(base, group.trackerIDs)
			}
			aligned = append(aligned, override)
		}
	}
	for _, override := range overrides {
		override.TrackerIDs = slices.DeleteFunc(slices.Clone(override.TrackerIDs), func(trackerID api.TrackerID) bool {
			return rendered[trackerID]
		})
		if len(override.TrackerIDs) == 0 {
			continue
		}
		// A partial rebuild may give a previously shared key to the successful lanes.
		if slices.ContainsFunc(aligned, func(current api.DescriptionOverrideInput) bool {
			return strings.EqualFold(strings.TrimSpace(current.GroupKey), strings.TrimSpace(override.GroupKey))
		}) {
			base, _, _ := trackers.ParseDescriptionGroupKey(override.GroupKey)
			override.GroupKey = alignedDistinctOverrideGroupKey(base, override.TrackerIDs)
		}
		aligned = append(aligned, override)
	}
	return aligned
}

func alignedDistinctOverrideGroupKey(base string, trackerIDs []api.TrackerID) string {
	if len(trackerIDs) == 1 {
		id := strings.TrimSpace(string(trackerIDs[0]))
		return base + "|" + strings.ToLower(id) + "|tracker:" + strings.ToUpper(id)
	}
	names := make([]string, len(trackerIDs))
	for i, id := range trackerIDs {
		names[i] = strings.ToLower(strings.TrimSpace(string(id)))
	}
	return base + "|" + strings.Join(names, "+") + "|global"
}

func cloneWorkflowRenderedDescriptions(values []api.RenderedDescription) []api.RenderedDescription {
	if values == nil {
		return nil
	}
	cloned := make([]api.RenderedDescription, len(values))
	for index := range values {
		cloned[index] = values[index]
		cloned[index].TrackerIDs = slices.Clone(values[index].TrackerIDs)
	}
	return cloned
}
