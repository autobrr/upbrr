// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	imagehost "github.com/autobrr/upbrr/internal/imagehosting/host"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

// workflowDescriptionRendererVersion invalidates generated output when composition or preview rendering changes.
const workflowDescriptionRendererVersion = "description-renderer-v24-ptp-fonts-unit3d-full-size"

type workflowDescriptionSubjectResolver interface {
	ResolveUploadSubject(context.Context, api.UploadSubjectInput) (api.UploadSubject, error)
}

type workflowDescriptionTrackerService interface {
	BuildPreparation(context.Context, api.DescriptionSubject, []string) (api.PreparationPreview, error)
}

type workflowDescriptionBuilder struct {
	config         config.Config
	legacyDefaults *config.DescriptionSettingsConfig
	registry       *trackers.Registry
	resolver       workflowDescriptionSubjectResolver
	trackers       workflowDescriptionTrackerService
	reuse          api.DescriptionReuseRepository
	media          *mediaModule
}

func (b workflowDescriptionBuilder) Fingerprints(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	privateMedia any,
	instructions api.DescriptionInstructions,
) (api.WorkflowFingerprint, api.WorkflowFingerprint, error) {
	subject, err := b.resolveSubject(ctx, release, projections, instructions)
	if err != nil {
		return "", "", err
	}
	retainWorkflowScreenshotSelection(&subject, privateMedia)
	retainWorkflowHDRDescriptionEvidence(&subject, privateMedia)
	exactMedia, err := b.resolveWorkflowDescriptionMedia(ctx, subject, privateMedia, media)
	if err != nil {
		return "", "", err
	}
	return b.workflowDescriptionFingerprints(release, projections, media, instructions, subject, exactMedia)
}

// rendererVersion separates generated output from retained input and manual edits.
func (b workflowDescriptionBuilder) rendererVersion(projections api.TrackerReleaseProjectionSet) (string, error) {
	settings, err := api.CanonicalWorkflowFingerprint(b.config.Description)
	if err != nil {
		return "", fmt.Errorf("workflow description settings fingerprint: %w", err)
	}
	version := workflowDescriptionRendererVersion + "-" + string(settings)
	ptp, _ := config.TrackerConfigByName(b.config.Trackers.Trackers, "PTP")
	if ptp.ScreenshotBlankLineEnabled() {
		return version, nil
	}
	targets := workflowDescriptionTargets(projections.Projections)
	if slices.ContainsFunc(targets, func(target api.TrackerReleaseProjection) bool {
		return strings.EqualFold(string(target.TrackerID), "PTP")
	}) {
		return version + "-compact-ptp-screenshots", nil
	}
	return version, nil
}

func (b workflowDescriptionBuilder) workflowDescriptionFingerprints(
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	instructions api.DescriptionInstructions,
	subject api.UploadSubject,
	exactMedia *api.ExactMediaAssets,
) (api.WorkflowFingerprint, api.WorkflowFingerprint, error) {
	renderer, err := b.rendererVersion(projections)
	if err != nil {
		return "", "", err
	}
	templateFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Template        string
		Version         string
		RendererVersion string
	}{subject.DescriptionTemplate, strings.TrimSpace(instructions.TemplateVersion), renderer})
	if err != nil {
		return "", "", fmt.Errorf("workflow description template fingerprint: %w", err)
	}
	inputFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Release                              api.ReleaseRef
		ProjectionID                         api.TrackerReleaseProjectionSetID
		ProjectionRevision                   api.WorkflowRevision
		ProjectionInput                      api.WorkflowFingerprint
		ProjectionPolicy                     api.WorkflowFingerprint
		MediaID                              api.MediaArtifactSetID
		MediaRevision                        api.WorkflowRevision
		MediaCapture                         api.WorkflowFingerprint
		MediaRequirements                    api.WorkflowFingerprint
		Artifacts                            []api.MediaArtifact
		ExactMedia                           *api.ExactMediaAssets
		RetainedHDRArtifacts                 map[string][]api.HDRArtifactEvidence
		SuppressImportedScreenshotReferences map[string]bool
		TargetTrackerIDs                     []string
		Instructions                         api.DescriptionInstructions
		TemplateFingerprint                  api.WorkflowFingerprint
	}{
		Release:                              release,
		ProjectionID:                         projections.ID,
		ProjectionRevision:                   projections.Revision,
		ProjectionInput:                      projections.InputFingerprint,
		ProjectionPolicy:                     projections.PolicyFingerprint,
		MediaID:                              media.ID,
		MediaRevision:                        media.Revision,
		MediaCapture:                         media.CaptureFingerprint,
		MediaRequirements:                    media.RequirementsFingerprint,
		Artifacts:                            media.Artifacts,
		ExactMedia:                           exactMedia,
		RetainedHDRArtifacts:                 subject.TrackerHDRArtifacts,
		SuppressImportedScreenshotReferences: subject.SuppressImportedScreenshotReferences,
		TargetTrackerIDs:                     workflowProjectionTrackerNames(workflowDescriptionTargets(projections.Projections)),
		Instructions:                         instructions,
		TemplateFingerprint:                  templateFingerprint,
	})
	if err != nil {
		return "", "", fmt.Errorf("workflow description input fingerprint: %w", err)
	}
	return inputFingerprint, templateFingerprint, nil
}

func (b workflowDescriptionBuilder) Build(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	media api.MediaArtifactSet,
	privateMedia any,
	instructions api.DescriptionInstructions,
	_ time.Time,
) (api.DescriptionSet, error) {
	if err := ctx.Err(); err != nil {
		return api.DescriptionSet{}, fmt.Errorf("workflow descriptions: %w", err)
	}
	if b.trackers == nil {
		return api.DescriptionSet{}, errors.New("workflow descriptions: tracker service is required")
	}
	subject, err := b.resolveSubject(ctx, release, projections, instructions)
	if err != nil {
		return api.DescriptionSet{}, err
	}
	retainWorkflowScreenshotSelection(&subject, privateMedia)
	retainWorkflowHDRDescriptionEvidence(&subject, privateMedia)
	exactMedia, err := b.resolveWorkflowDescriptionMedia(ctx, subject, privateMedia, media)
	if err != nil {
		return api.DescriptionSet{}, err
	}
	inputFingerprint, templateFingerprint, err := b.workflowDescriptionFingerprints(
		release,
		projections,
		media,
		instructions,
		subject,
		exactMedia,
	)
	if err != nil {
		return api.DescriptionSet{}, err
	}
	subject.ExactMedia = exactMedia
	subject.ImageHostOverrides.FailedHosts = slices.Concat(subject.ImageHostOverrides.FailedHosts, media.FailedHosts)
	skipUpload := true
	subject.ImageHostOverrides.SkipUpload = &skipUpload
	descriptionTargets := workflowDescriptionTargets(projections.Projections)
	trackerNames := workflowProjectionTrackerNames(descriptionTargets)
	if len(descriptionTargets) == 0 {
		return api.DescriptionSet{
			InputFingerprint:    inputFingerprint,
			TemplateFingerprint: templateFingerprint,
			Descriptions:        []api.RenderedDescription{},
			Status:              api.StageStatusSkipped,
		}, nil
	}
	hostedImageTargets := slices.DeleteFunc(slices.Clone(descriptionTargets), func(projection api.TrackerReleaseProjection) bool {
		return projection.Artifacts.LocalScreenshotsOnly
	})
	hostedImageTrackers := workflowProjectionTrackerNames(hostedImageTargets)
	if err := b.uploadAudioDescriptionImages(ctx, subject, hostedImageTrackers); err != nil {
		return api.DescriptionSet{}, fmt.Errorf("workflow descriptions: upload audio analysis images: %w", err)
	}
	if err := b.uploadHDRDescriptionImages(ctx, subject, hostedImageTrackers); err != nil {
		return api.DescriptionSet{}, fmt.Errorf("workflow descriptions: upload HDR analysis images: %w", err)
	}
	for _, projection := range descriptionTargets {
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:   "descriptions",
			ItemID:  string(projection.TrackerID),
			Kind:    "description_group",
			Label:   projection.DescriptionGroup,
			Status:  api.StageStatusQueued,
			Total:   len(descriptionTargets),
			Message: "Description generation queued.",
		})
	}
	preview, err := b.trackers.BuildPreparation(ctx, api.NewDescriptionSubject(subject), trackerNames)
	if err != nil {
		return api.DescriptionSet{}, fmt.Errorf("workflow descriptions: build tracker preparation: %w", err)
	}
	snapshot := api.DescriptionSet{
		InputFingerprint:    inputFingerprint,
		TemplateFingerprint: templateFingerprint,
		Descriptions:        make([]api.RenderedDescription, 0, len(preview.Descriptions)),
		Status:              api.StageStatusCompleted,
	}
	projectionByName := workflowProjectionByName(descriptionTargets)
	allowEmpty := make(map[api.TrackerID]bool, len(descriptionTargets))
	for _, projection := range descriptionTargets {
		allowEmpty[projection.TrackerID] = projection.Artifacts.AllowEmptyDescription
	}
	trackerResults := make(map[api.TrackerID]api.DescriptionTrackerResult, len(descriptionTargets))
	terminalTrackers := 0
	recordTrackerResult := func(
		trackerID api.TrackerID,
		label string,
		status api.StageStatus,
		message string,
		failure bool,
	) {
		if trackerID == "" {
			return
		}
		if _, exists := trackerResults[trackerID]; exists {
			return
		}
		message = strings.TrimSpace(message)
		trackerResults[trackerID] = api.DescriptionTrackerResult{
			TrackerID: trackerID,
			Status:    status,
			Message:   message,
		}
		if failure {
			snapshot.Failures = append(snapshot.Failures, workflowDescriptionFailure(message, trackerID, label))
		}
		terminalTrackers++
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:     "descriptions",
			ItemID:    string(trackerID),
			Kind:      "description_group",
			Label:     strings.TrimSpace(label),
			Status:    status,
			Completed: terminalTrackers,
			Total:     len(descriptionTargets),
			Message:   message,
		})
	}
	for _, entry := range preview.Descriptions {
		trackerIDs := workflowDescriptionTrackerIDs(entry, descriptionTargets, projectionByName)
		source := strings.TrimSpace(entry.RawDescription)
		if source == "" {
			source = strings.TrimSpace(entry.Description)
		}
		if source == "" {
			message := "Generated description was empty. Review description inputs and retry."
			if len(trackerIDs) == 0 {
				snapshot.Failures = append(snapshot.Failures, workflowDescriptionFailure(message, "", entry.GroupKey))
			}
			trackerIDs = slices.DeleteFunc(trackerIDs, func(trackerID api.TrackerID) bool {
				if allowEmpty[trackerID] {
					return false
				}
				recordTrackerResult(trackerID, entry.GroupKey, api.StageStatusFailed, message, true)
				return true
			})
			if len(trackerIDs) == 0 {
				continue
			}
		}
		rendered := strings.TrimSpace(entry.RawDescriptionHTML)
		if rendered == "" {
			rendered = strings.TrimSpace(entry.DescriptionHTML)
		}
		if rendered == "" {
			rendered = description.RenderWithImagePreviews(source, entry.ImagePreviews)
		}
		contentFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
			GroupKey      string
			TrackerIDs    []api.TrackerID
			Source        string
			Rendered      string
			ImagePreviews map[string]string
			ImageHost     api.ImageHostFeedback
		}{entry.GroupKey, trackerIDs, source, rendered, entry.ImagePreviews, entry.ImageHost})
		if err != nil {
			return api.DescriptionSet{}, fmt.Errorf("workflow descriptions: content fingerprint: %w", err)
		}
		snapshot.Descriptions = append(snapshot.Descriptions, api.RenderedDescription{
			GroupKey:           strings.TrimSpace(entry.GroupKey),
			TrackerIDs:         trackerIDs,
			Source:             source,
			Rendered:           rendered,
			ImagePreviews:      entry.ImagePreviews,
			ContentFingerprint: contentFingerprint,
		})
		for _, trackerID := range trackerIDs {
			if artifacts := subject.HDRArtifactEvidence(string(trackerID)); len(artifacts) > 0 {
				if snapshot.HDRArtifacts == nil {
					snapshot.HDRArtifacts = make(map[api.TrackerID][]api.HDRArtifactEvidence)
				}
				snapshot.HDRArtifacts[trackerID] = artifacts
			}
			recordTrackerResult(trackerID, entry.GroupKey, api.StageStatusCompleted, "Description generated.", false)
		}
	}
	for _, failure := range preview.ContentFailures {
		trackerID := workflowTrackerIDForName(failure.Tracker, projectionByName)
		if failure.Code == api.TrackerContentFailureImageHostUnavailable {
			recordTrackerResult(trackerID, failure.Tracker, api.StageStatusFailed, failure.Message, true)
			continue
		}
		if trackerID == "" {
			snapshot.Failures = append(snapshot.Failures, workflowDescriptionFailure(failure.Message, "", failure.Tracker))
			continue
		}
		recordTrackerResult(trackerID, failure.Tracker, api.StageStatusFailed, failure.Message, true)
	}
	for _, projection := range descriptionTargets {
		if result, ok := trackerResults[projection.TrackerID]; ok {
			snapshot.TrackerResults = append(snapshot.TrackerResults, result)
		}
	}
	switch {
	case len(snapshot.Descriptions) == 0 && len(snapshot.Failures) > 0:
		snapshot.Status = api.StageStatusFailed
	case len(snapshot.Descriptions) == 0:
		snapshot.Status = api.StageStatusSkipped
	}
	return snapshot, nil
}

// uploadAudioDescriptionImages fills exact audio uploads and per-tracker host
// choices. Explicit skip permits missing hosts and reuses compatible cached links
// without uploading; textual statistics remain available independently.
func (b workflowDescriptionBuilder) uploadAudioDescriptionImages(ctx context.Context, subject api.UploadSubject, trackerNames []string) error {
	if len(trackerNames) == 0 || subject.ExactMedia == nil {
		return nil
	}
	images := make([]api.ScreenshotImage, 0)
	for _, track := range subject.ExactMedia.AudioTracks {
		images = append(images, track.Images...)
	}
	if len(images) == 0 {
		return nil
	}
	if b.media == nil {
		if subject.ExactMedia.ImageHostUploadSkipped {
			return nil
		}
		return errors.New("image hosting service is unavailable")
	}
	targets, err := b.media.resolveImageUploadTargets(ctx, trackerNames, subject, "", nil)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		if subject.ExactMedia.ImageHostUploadSkipped {
			return nil
		}
		return errors.New("no image host is available for audio analysis")
	}
	result, err := b.media.uploadImagesToTargetsWithFallback(ctx, subject, "", nil, targets, images, nil, nil)
	if err != nil {
		return err
	}
	subject.ExactMedia.AudioUploads = result.Links
	hosts := make(map[string]string, len(trackerNames))
	for _, attempt := range result.Attempts {
		if attempt.Failure != nil || len(attempt.Links) == 0 {
			continue
		}
		for _, tracker := range attempt.Trackers {
			hosts[strings.ToUpper(strings.TrimSpace(tracker))] = strings.ToLower(strings.TrimSpace(attempt.Host))
		}
	}
	for _, tracker := range trackerNames {
		if hosts[strings.ToUpper(strings.TrimSpace(tracker))] == "" && !subject.ExactMedia.ImageHostUploadSkipped {
			return fmt.Errorf("audio analysis image host is unavailable for %s", tracker)
		}
	}
	subject.ExactMedia.AudioUploadHosts = hosts
	if err := subject.ExactMedia.Validate(); err != nil {
		return fmt.Errorf("workflow descriptions: validate hosted audio analysis: %w", err)
	}
	return nil
}

type workflowExactLocalMedia struct {
	artifact   api.MediaArtifact
	screenshot api.ScreenshotImage
	menu       api.DVDMenuCaptureImage
}

// resolveWorkflowExactMedia binds selected public artifacts to retained local paths
// and hosted variants, preserving order and the hosting opt-out. Inconsistent
// retained resources or purpose boundaries return an error; completed audio
// analysis resources are included when supplied through DescriptionResources.
func resolveWorkflowExactMedia(
	ctx context.Context,
	privateMedia any,
	media api.MediaArtifactSet,
	settings config.ScreenshotHandlingConfig,
) (*api.ExactMediaAssets, error) {
	var audio *releaseworkflow.DescriptionResources
	if resources, ok := privateMedia.(releaseworkflow.DescriptionResources); ok {
		audio = &resources
		privateMedia = resources.Media
	}
	privateArtifacts, ok := privateMedia.(workflowMediaPrivateArtifacts)
	if !ok {
		return nil, errors.New("workflow exact media: retained artifacts are incompatible")
	}
	if err := verifyWorkflowComparisons(ctx, media, privateArtifacts, &settings); err != nil {
		return nil, fmt.Errorf("workflow exact media: comparison review: %w", err)
	}
	screenshots := make([]workflowExactLocalMedia, 0, len(privateArtifacts.Screenshots))
	menus := make([]workflowExactLocalMedia, 0, len(privateArtifacts.DVDMenus))
	sourceKinds := make(map[api.PublicResourceID]api.MediaArtifactKind)
	sourceOrders := make(map[api.PublicResourceID]int)
	selectedSources := make(map[api.PublicResourceID]struct{})
	unavailableComparisonImages := make(map[api.PublicResourceID]bool)
	screenshotIndex, menuIndex := 0, 0
	for _, artifact := range media.Artifacts {
		switch artifact.Kind {
		case api.MediaArtifactScreenshot:
			if screenshotIndex >= len(privateArtifacts.Screenshots) {
				return nil, errors.New("workflow exact media: retained screenshots do not match public media")
			}
			image := privateArtifacts.Screenshots[screenshotIndex]
			screenshotIndex++
			if artifact.Purpose != api.ScreenshotPurposeFinal || image.Purpose != api.ScreenshotPurposeFinal {
				return nil, errors.New("workflow exact media: normal screenshot has invalid purpose")
			}
			sourceKinds[artifact.ID] = artifact.Kind
			sourceOrders[artifact.ID] = artifact.Order
			if artifact.Selected {
				selectedSources[artifact.ID] = struct{}{}
				screenshots = append(screenshots, workflowExactLocalMedia{artifact: artifact, screenshot: image})
			}
		case api.MediaArtifactDVDMenu:
			if menuIndex >= len(privateArtifacts.DVDMenus) {
				return nil, errors.New("workflow exact media: retained DVD menus do not match public media")
			}
			menu := privateArtifacts.DVDMenus[menuIndex]
			menuIndex++
			if artifact.Purpose != api.ScreenshotPurposeMenu || menu.Purpose != api.ScreenshotPurposeMenu {
				return nil, errors.New("workflow exact media: DVD menu has invalid purpose")
			}
			sourceKinds[artifact.ID] = artifact.Kind
			sourceOrders[artifact.ID] = artifact.Order
			if artifact.Selected {
				selectedSources[artifact.ID] = struct{}{}
				menus = append(menus, workflowExactLocalMedia{artifact: artifact, menu: menu})
			}
		case api.MediaArtifactComparison:
			image, exists := privateArtifacts.ArtifactImages[artifact.ID]
			if !exists || artifact.Purpose != api.ScreenshotPurposeComparison || image.Purpose != api.ScreenshotPurposeComparison {
				return nil, errors.New("workflow exact media: comparison image has invalid purpose or content")
			}
			if artifact.SourceUnavailable {
				unavailableComparisonImages[artifact.ID] = true
			}
			sourceKinds[artifact.ID] = artifact.Kind
			sourceOrders[artifact.ID] = artifact.Order
			if artifact.Selected {
				selectedSources[artifact.ID] = struct{}{}
			}
		case api.MediaArtifactHostedImage:
		}
	}
	if screenshotIndex != len(privateArtifacts.Screenshots) || menuIndex != len(privateArtifacts.DVDMenus) {
		return nil, errors.New("workflow exact media: retained artifacts do not match public media")
	}
	slices.SortStableFunc(screenshots, compareLocalMediaOrder)
	slices.SortStableFunc(menus, compareLocalMediaOrder)
	exact := &api.ExactMediaAssets{
		ImageHostUploadSkipped: media.ImageHostUploadSkipped,
		Comparisons:            media.Comparisons,
		Screenshots:            make([]api.ScreenshotImage, 0, len(screenshots)),
		DVDMenus:               make([]api.DVDMenuCaptureImage, 0, len(menus)),
	}
	mainComparisonImages := make(map[api.PublicResourceID]bool)
	if media.Comparisons != nil {
		exact.ComparisonImages = make(map[api.PublicResourceID]api.ScreenshotImage)
		exact.ComparisonUploads = make(map[api.PublicResourceID][]api.UploadedImageLink)
		for _, row := range media.Comparisons.Rows {
			if row.Excluded {
				continue
			}
			for _, cell := range row.Cells {
				image := privateArtifacts.ArtifactImages[cell.ArtifactID]
				exact.ComparisonImages[cell.ArtifactID] = image
				if media.Comparisons.ReuseMainScreenshots && cell.SourceID == media.Comparisons.MainSourceID {
					mainComparisonImages[cell.ArtifactID] = true
					image.Purpose = api.ScreenshotPurposeFinal
					image.SourceUnavailable = unavailableComparisonImages[cell.ArtifactID]
					exact.Screenshots = append(exact.Screenshots, image)
				}
			}
		}
	}
	for _, item := range screenshots {
		image := item.screenshot
		image.SourceUnavailable = item.artifact.SourceUnavailable
		exact.Screenshots = append(exact.Screenshots, image)
	}
	for _, item := range menus {
		menu := item.menu
		if sourceOnlyScreenshotImage(menu.ScreenshotImage) {
			menu.Host, menu.ImgURL, menu.RawURL, menu.WebURL = "", "", "", ""
		}
		exact.DVDMenus = append(exact.DVDMenus, menu)
	}

	type hostedMedia struct {
		artifact    api.MediaArtifact
		sourceOrder int
		upload      api.UploadedImageLink
		kind        api.MediaArtifactKind
	}
	hosted := make([]hostedMedia, 0, len(privateArtifacts.HostedImages))
	for _, artifact := range media.Artifacts {
		if artifact.Kind != api.MediaArtifactHostedImage || !artifact.Selected {
			continue
		}
		upload, exists := privateArtifacts.HostedImages[artifact.ID]
		if !exists {
			return nil, errors.New("workflow exact media: hosted artifact content is unavailable")
		}
		if sourceOnlyHostedImageLink(upload) {
			continue
		}
		sourceID, exists := privateArtifacts.HostedSources[artifact.ID]
		if !exists {
			return nil, errors.New("workflow exact media: hosted artifact source is unavailable")
		}
		if _, selected := selectedSources[sourceID]; !selected {
			continue
		}
		kind, exists := sourceKinds[sourceID]
		if !exists {
			return nil, errors.New("workflow exact media: hosted artifact source is not local media")
		}
		expectedPurpose := api.ScreenshotPurposeFinal
		switch kind {
		case api.MediaArtifactDVDMenu:
			expectedPurpose = api.ScreenshotPurposeMenu
		case api.MediaArtifactComparison:
			expectedPurpose = api.ScreenshotPurposeComparison
		case api.MediaArtifactScreenshot, api.MediaArtifactHostedImage:
		}
		if artifact.Purpose != expectedPurpose {
			return nil, errors.New("workflow exact media: hosted artifact purpose does not match its source channel")
		}
		hosted = append(hosted, hostedMedia{
			artifact:    artifact,
			sourceOrder: sourceOrders[sourceID],
			upload:      upload,
			kind:        kind,
		})
	}
	slices.SortStableFunc(hosted, func(left, right hostedMedia) int {
		if left.sourceOrder != right.sourceOrder {
			return left.sourceOrder - right.sourceOrder
		}
		if left.artifact.Order != right.artifact.Order {
			return left.artifact.Order - right.artifact.Order
		}
		return strings.Compare(string(left.artifact.ID), string(right.artifact.ID))
	})
	for _, item := range hosted {
		switch item.kind {
		case api.MediaArtifactScreenshot:
			exact.ScreenshotUploads = append(exact.ScreenshotUploads, item.upload)
		case api.MediaArtifactDVDMenu:
			exact.DVDMenuUploads = append(exact.DVDMenuUploads, item.upload)
		case api.MediaArtifactComparison:
			id := privateArtifacts.HostedSources[item.artifact.ID]
			if _, exists := exact.ComparisonImages[id]; !exists {
				continue
			}
			exact.ComparisonUploads[id] = append(exact.ComparisonUploads[id], item.upload)
			if mainComparisonImages[id] {
				item.upload.Purpose = api.ScreenshotPurposeFinal
				exact.ScreenshotUploads = append(exact.ScreenshotUploads, item.upload)
			}
		case api.MediaArtifactHostedImage:
			return nil, errors.New("workflow exact media: hosted artifact cannot source another hosted artifact")
		}
	}
	if audio != nil && audio.AudioAnalysis.ID != "" {
		ref := api.AudioAnalysisRef{ID: audio.AudioAnalysis.ID, Revision: audio.AudioAnalysis.Revision}
		exact.AudioAnalysis = &ref
		for _, track := range audio.AudioAnalysis.Tracks {
			entry := api.AudioDescriptionTrack{Ordinal: track.Ordinal}
			for _, artifact := range track.Artifacts {
				if artifact.Status != api.StageStatusCompleted {
					continue
				}
				if artifact.Variant == api.AudioAnalysisStats {
					entry.Stats = artifact.Text
					continue
				}
				if audio.AudioPaths == nil {
					return nil, errors.New("workflow exact media: audio analysis paths are unavailable")
				}
				pathValue, err := audio.AudioPaths.LocalArtifactPath(audio.AudioAnalysis, artifact.ID)
				if err != nil {
					return nil, fmt.Errorf("workflow exact media: audio analysis image: %w", err)
				}
				entry.Images = append(entry.Images, api.ScreenshotImage{
					Path:    pathValue,
					Purpose: api.ScreenshotPurposeAudioAnalysis,
					Width:   artifact.Width,
					Height:  artifact.Height,
				})
			}
			if len(entry.Images) > 0 || strings.TrimSpace(entry.Stats) != "" {
				exact.AudioTracks = append(exact.AudioTracks, entry)
			}
		}
	}
	if err := exact.Validate(); err != nil {
		return nil, fmt.Errorf("workflow exact media: %w", err)
	}
	return exact.Clone(), nil
}

func sourceOnlyScreenshotImage(image api.ScreenshotImage) bool {
	return imagehost.IsSourceOnlyURL(image.ImgURL) || imagehost.IsSourceOnlyURL(image.RawURL) || imagehost.IsSourceOnlyURL(image.WebURL)
}

func compareLocalMediaOrder(left, right workflowExactLocalMedia) int {
	if left.artifact.Order != right.artifact.Order {
		return left.artifact.Order - right.artifact.Order
	}
	return strings.Compare(string(left.artifact.ID), string(right.artifact.ID))
}

func (b workflowDescriptionBuilder) resolveSubject(
	ctx context.Context,
	release api.ReleaseRef,
	projections api.TrackerReleaseProjectionSet,
	instructions api.DescriptionInstructions,
) (api.UploadSubject, error) {
	if b.resolver == nil {
		return api.UploadSubject{}, errors.New("workflow descriptions: subject resolver is required")
	}
	descriptionTargets := workflowDescriptionTargets(projections.Projections)
	trackerNames := workflowProjectionTrackerNames(descriptionTargets)
	groups := make([]api.DescriptionBuilderGroup, 0, len(instructions.Overrides))
	for _, override := range instructions.Overrides {
		baseGroup := strings.TrimSpace(strings.SplitN(override.GroupKey, "|", 2)[0])
		trackersForGroup := make([]string, 0, len(descriptionTargets))
		for _, projection := range descriptionTargets {
			if len(override.TrackerIDs) > 0 && !slices.ContainsFunc(override.TrackerIDs, func(id api.TrackerID) bool {
				return strings.EqualFold(strings.TrimSpace(string(id)), string(projection.TrackerID))
			}) {
				continue
			}
			// Saved groups carry exact membership; the projection's optional group
			// can be empty when the tracker supplies its default during rendering.
			if len(override.TrackerIDs) > 0 || strings.EqualFold(baseGroup, "default") ||
				strings.EqualFold(strings.TrimSpace(projection.DescriptionGroup), baseGroup) {
				trackersForGroup = append(trackersForGroup, string(projection.TrackerID))
			}
		}
		if len(override.TrackerIDs) > 0 && len(trackersForGroup) == 0 {
			continue
		}
		groups = append(groups, api.DescriptionBuilderGroup{
			GroupKey:       strings.TrimSpace(override.GroupKey),
			Trackers:       trackersForGroup,
			Description:    strings.TrimSpace(override.Source),
			RawDescription: strings.TrimSpace(override.Source),
			HasOverride:    true,
			Final:          override.Final,
		})
	}
	questionnaire := workflowQuestionnaireAnswers(instructions.QuestionnaireAnswers, descriptionTargets)

	subject, err := b.resolver.ResolveUploadSubject(ctx, api.UploadSubjectInput{
		Release:                release,
		Trackers:               trackerNames,
		QuestionnaireAnswers:   questionnaire,
		DescriptionGroups:      groups,
		TrackerConfigOverrides: instructions.TrackerConfig,
		TrackerSiteOverrides:   instructions.TrackerSite,
		ClientOverrides:        instructions.Client,
		ImageHostOverrides:     instructions.ImageHost,
		TorrentOverrides:       instructions.Torrent,
		Options:                instructions.Options,
	})
	if err != nil {
		return api.UploadSubject{}, fmt.Errorf("workflow descriptions: resolve subject: %w", err)
	}
	subject.Trackers = trackerNames
	return subject, nil
}

func workflowProjectionTrackerNames(projections []api.TrackerReleaseProjection) []string {
	result := make([]string, len(projections))
	for index, projection := range projections {
		result[index] = string(projection.TrackerID)
	}
	return result
}

func workflowDescriptionTargets(projections []api.TrackerReleaseProjection) []api.TrackerReleaseProjection {
	targets := make([]api.TrackerReleaseProjection, 0, len(projections))
	for _, projection := range projections {
		if projection.Artifacts.Description {
			targets = append(targets, projection)
		}
	}
	return targets
}

func workflowProjectionByName(projections []api.TrackerReleaseProjection) map[string]api.TrackerID {
	result := make(map[string]api.TrackerID, len(projections)*2)
	for _, projection := range projections {
		result[strings.ToUpper(strings.TrimSpace(string(projection.TrackerID)))] = projection.TrackerID
		result[strings.ToUpper(strings.TrimSpace(projection.DisplayName))] = projection.TrackerID
	}
	return result
}

func workflowDescriptionTrackerIDs(
	entry api.PreparationDescription,
	projections []api.TrackerReleaseProjection,
	projectionByName map[string]api.TrackerID,
) []api.TrackerID {
	result := make([]api.TrackerID, 0, len(entry.Trackers))
	for _, tracker := range entry.Trackers {
		if trackerID := workflowTrackerIDForName(tracker, projectionByName); trackerID != "" && !slices.Contains(result, trackerID) {
			result = append(result, trackerID)
		}
	}
	if len(result) > 0 {
		return result
	}
	baseGroup := strings.TrimSpace(strings.SplitN(entry.GroupKey, "|", 2)[0])
	for _, projection := range projections {
		if strings.EqualFold(baseGroup, "default") ||
			strings.EqualFold(strings.TrimSpace(projection.DescriptionGroup), baseGroup) {
			result = append(result, projection.TrackerID)
		}
	}
	return result
}

func workflowTrackerIDForName(name string, projectionByName map[string]api.TrackerID) api.TrackerID {
	return projectionByName[strings.ToUpper(strings.TrimSpace(name))]
}

func workflowDescriptionFailure(message string, trackerID api.TrackerID, resource string) api.WorkflowFailure {
	message = strings.TrimSpace(message)
	if message == "" {
		message = "Description generation failed. Review inputs and retry."
	}
	return api.WorkflowFailure{
		Failure: api.OperationFailure{
			Code:      api.OperationFailureMissingPrerequisite,
			Operation: api.OperationKindDescription,
			Message:   message,
			Recovery:  api.OperationRecoveryCompletePrerequisite,
		},
		TrackerID: trackerID,
		Resource:  strings.TrimSpace(resource),
	}
}

// retainWorkflowScreenshotSelection keeps selection intent operation-local and detached.
func retainWorkflowScreenshotSelection(subject *api.UploadSubject, privateMedia any) {
	subject.SuppressImportedScreenshotReferences = nil
	if resources, ok := privateMedia.(releaseworkflow.DescriptionResources); ok {
		subject.SuppressImportedScreenshotReferences = maps.Clone(resources.SuppressImportedScreenshotReferences)
	}
}
