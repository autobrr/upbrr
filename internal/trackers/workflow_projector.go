// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/pkg/api"
)

// WorkflowProjector adapts registry-owned tracker definitions and runtime
// config to immutable workflow catalog, runtime, selection, and projection snapshots.
type WorkflowProjector struct {
	registry *Registry
	config   config.Config
	logger   api.Logger
}

// NewWorkflowProjector constructs the tracker workflow projection adapter.
func NewWorkflowProjector(registry *Registry, cfg config.Config, logger api.Logger) (*WorkflowProjector, error) {
	if registry == nil {
		return nil, errors.New("trackers: workflow projector requires registry")
	}
	if logger == nil {
		logger = api.NopLogger{}
	}
	return &WorkflowProjector{
		registry: registry,
		config:   cfg,
		logger:   logger,
	}, nil
}

// Build creates unstamped snapshot content; the workflow module owns IDs,
// revisions, lineage refs, timestamps, and publication. Rule authorizations are
// tracker-scoped server authority and apply only to an identical freshly
// evaluated waivable-failure fingerprint.
func (p *WorkflowProjector) Build(
	ctx context.Context,
	release api.ReleaseSnapshot,
	subject api.UploadSubject,
	trackerIDs []api.TrackerID,
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
	ruleAuthorizations map[api.TrackerID]api.WorkflowFingerprint,
	executionMode api.WorkflowExecutionMode,
) (
	api.TrackerCatalogSnapshot,
	api.TrackerRuntimeSnapshot,
	api.TrackerSelection,
	api.TrackerReleaseProjectionSet,
	error,
) {
	if err := ctx.Err(); err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{},
			fmt.Errorf("trackers: build workflow projections: %w", err)
	}
	catalog, err := p.catalogSnapshot()
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{}, err
	}

	selected, err := p.resolveTrackerIDs(trackerIDs)
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{}, err
	}
	runtime, configFingerprints, err := p.runtimeSnapshot(catalog, catalog.Trackers)
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{}, err
	}
	selection, err := (api.TrackerSelection{TrackerIDs: selected}).WithFingerprint()
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{},
			fmt.Errorf("trackers: selection fingerprint: %w", err)
	}
	inputFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Release              api.WorkflowFingerprint
		TrackerIDs           []api.TrackerID
		QuestionnaireAnswers map[string]map[string]string
		Instructions         map[api.TrackerID]api.TrackerProjectionInstructions
		RuleAuthorizations   map[api.TrackerID]api.WorkflowFingerprint
		ExecutionMode        api.WorkflowExecutionMode
	}{
		release.Fingerprint,
		selected,
		selectedTrackerQuestionnaireAnswers(subject, selected),
		instructions,
		ruleAuthorizations,
		api.NormalizeWorkflowExecutionMode(executionMode),
	})
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{},
			fmt.Errorf("trackers: projection input fingerprint: %w", err)
	}
	projections, failures := p.projectSelected(
		ctx,
		subject,
		selected,
		instructions,
		ruleAuthorizations,
		inputFingerprint,
		catalog.Fingerprint,
		configFingerprints,
		executionMode,
	)
	policyFingerprint, err := projectionPolicyFingerprint(projections)
	if err != nil {
		return api.TrackerCatalogSnapshot{}, api.TrackerRuntimeSnapshot{}, api.TrackerSelection{}, api.TrackerReleaseProjectionSet{}, err
	}
	actions := make([]api.RequiredAction, 0)
	readyCount := 0
	for _, projection := range projections {
		actions = append(actions, projection.RequiredActions...)
		failures = append(failures, projection.Failures...)
		if projection.Readiness == api.ReadinessStatusReady && projection.DupeReady {
			readyCount++
		}
	}
	status := api.StageStatusReady
	if readyCount == 0 {
		status = api.StageStatusFailed
		if len(actions) > 0 {
			status = api.StageStatusBlocked
		}
	}
	return catalog, runtime, selection, api.TrackerReleaseProjectionSet{
		InputFingerprint:  inputFingerprint,
		PolicyFingerprint: policyFingerprint,
		ExecutionMode:     api.NormalizeWorkflowExecutionMode(executionMode),
		Projections:       projections,
		Status:            status,
		RequiredActions:   actions,
		Failures:          failures,
	}, nil
}

// CatalogCurrent checks tracker-owned contract versions before reusing a
// retained projection, including questionnaire schemas changed by an upgrade.
func (p *WorkflowProjector) CatalogCurrent(retained api.TrackerCatalogSnapshot) (bool, error) {
	current, err := p.catalogSnapshot()
	if err != nil {
		return false, err
	}
	return retained.Fingerprint == current.Fingerprint, nil
}

// StaleTrackerPolicies identifies selected lanes whose tracker-owned policy
// changed without invalidating unrelated catalog entries.
func (p *WorkflowProjector) StaleTrackerPolicies(retained api.TrackerCatalogSnapshot, selected []api.TrackerID) ([]api.TrackerID, error) {
	current, err := p.catalogSnapshot()
	if err != nil {
		return nil, err
	}
	previous := make(map[api.TrackerID]api.WorkflowFingerprint, len(retained.Trackers))
	for _, descriptor := range retained.Trackers {
		previous[descriptor.TrackerID] = descriptor.PolicyFingerprint
	}
	policies := make(map[api.TrackerID]api.WorkflowFingerprint, len(current.Trackers))
	for _, descriptor := range current.Trackers {
		policies[descriptor.TrackerID] = descriptor.PolicyFingerprint
	}
	var stale []api.TrackerID
	for _, trackerID := range selected {
		if fingerprint := policies[trackerID]; fingerprint == "" || retained.CatalogVersion != current.CatalogVersion || fingerprint != previous[trackerID] {
			stale = append(stale, trackerID)
		}
	}
	return stale, nil
}

func (p *WorkflowProjector) catalogSnapshot() (api.TrackerCatalogSnapshot, error) {
	descriptors, err := p.registry.CatalogDescriptors()
	if err != nil {
		return api.TrackerCatalogSnapshot{}, err
	}
	catalog, err := (api.TrackerCatalogSnapshot{CatalogVersion: "tracker-projection-v2", Trackers: descriptors}).WithFingerprint()
	if err != nil {
		return api.TrackerCatalogSnapshot{}, fmt.Errorf("trackers: catalog fingerprint: %w", err)
	}
	return catalog, nil
}

func selectedTrackerQuestionnaireAnswers(subject api.UploadSubject, selected []api.TrackerID) map[string]map[string]string {
	answers := make(map[string]map[string]string, len(selected))
	for _, trackerID := range selected {
		values := subject.TrackerQuestionnaireAnswers[string(trackerID)]
		if len(values) != 0 {
			answers[string(trackerID)] = maps.Clone(values)
		}
	}
	return answers
}

func (p *WorkflowProjector) resolveTrackerIDs(requested []api.TrackerID) ([]api.TrackerID, error) {
	usingConfiguredDefaults := len(requested) == 0
	if usingConfiguredDefaults {
		requested = make([]api.TrackerID, 0, len(p.config.Trackers.DefaultTrackers))
		for _, trackerID := range p.config.Trackers.DefaultTrackers {
			requested = append(requested, api.TrackerID(trackerID))
		}
	}
	selected := make([]api.TrackerID, 0, len(requested))
	seen := make(map[api.TrackerID]struct{}, len(requested))
	for _, requestedID := range requested {
		descriptor, ok := p.registry.LookupDescriptor(string(requestedID))
		if !ok {
			if usingConfiguredDefaults {
				p.logger.Warnf("trackers: projection tracker=%s state=unregistered decision=skip count=1", requestedID)
				continue
			}
			return nil, fmt.Errorf("trackers: tracker %s is not registered", requestedID)
		}
		trackerID := api.TrackerID(descriptor.Name)
		if _, ok := seen[trackerID]; ok {
			continue
		}
		seen[trackerID] = struct{}{}
		selected = append(selected, trackerID)
	}
	if len(selected) == 0 {
		return nil, errors.New("trackers: projection requires at least one tracker")
	}
	return selected, nil
}

func (p *WorkflowProjector) runtimeSnapshot(
	catalog api.TrackerCatalogSnapshot,
	descriptors []api.TrackerCatalogDescriptor,
) (api.TrackerRuntimeSnapshot, map[api.TrackerID]api.WorkflowFingerprint, error) {
	entries := make([]api.TrackerRuntimeEntry, 0, len(descriptors))
	fingerprints := make(map[api.TrackerID]api.WorkflowFingerprint, len(descriptors))
	for _, descriptor := range descriptors {
		trackerConfig := trackerConfigFor(p.config, string(descriptor.TrackerID))
		fingerprint, err := safeTrackerConfigFingerprint(trackerConfig)
		if err != nil {
			return api.TrackerRuntimeSnapshot{}, nil, err
		}
		fingerprints[descriptor.TrackerID] = fingerprint
		entries = append(entries, api.TrackerRuntimeEntry{
			TrackerID:            descriptor.TrackerID,
			Configured:           trackerConfigConfigured(trackerConfig),
			Default:              trackerIDInConfigList(descriptor.TrackerID, p.config.Trackers.DefaultTrackers),
			ConfigurationVersion: "tracker-config-v1",
			ConfigFingerprint:    fingerprint,
		})
	}
	runtime, err := (api.TrackerRuntimeSnapshot{
		Catalog:           api.TrackerCatalogSnapshotRef{ID: catalog.ID, Revision: catalog.Revision},
		RuntimeGeneration: "process-config-v1",
		Trackers:          entries,
	}).WithFingerprint()
	if err != nil {
		return api.TrackerRuntimeSnapshot{}, nil, fmt.Errorf("trackers: runtime fingerprint: %w", err)
	}
	return runtime, fingerprints, nil
}

func trackerIDInConfigList(trackerID api.TrackerID, values config.CSVList) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), string(trackerID)) {
			return true
		}
	}
	return false
}

func (p *WorkflowProjector) projectSelected(
	ctx context.Context,
	subject api.UploadSubject,
	selected []api.TrackerID,
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
	ruleAuthorizations map[api.TrackerID]api.WorkflowFingerprint,
	inputFingerprint api.WorkflowFingerprint,
	catalogFingerprint api.WorkflowFingerprint,
	configFingerprints map[api.TrackerID]api.WorkflowFingerprint,
	executionMode api.WorkflowExecutionMode,
) ([]api.TrackerReleaseProjection, []api.WorkflowFailure) {
	projections := make([]api.TrackerReleaseProjection, 0, len(selected))
	failures := make([]api.WorkflowFailure, 0)
	logger := logging.FromContext(ctx, p.logger)
	for _, trackerID := range selected {
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:   "projection",
			ItemID:  string(trackerID),
			Kind:    "tracker",
			Label:   string(trackerID),
			Status:  api.StageStatusQueued,
			Total:   len(selected),
			Message: "Tracker projection queued.",
		})
	}
	for index, trackerID := range selected {
		trackerSubject := subject
		trackerSubject.Trackers = []string{string(trackerID)}
		instruction := instructions[trackerID]
		trackerSubject.TrackerConfigOverrides = instruction.TrackerConfig
		trackerSubject.TrackerSiteOverrides = instruction.TrackerSite
		if instruction.ScreenshotCount != nil && !instruction.ScreenshotCountIsDefault {
			trackerSubject.ProviderMetadata.ImportedScreenshotEvidence = nil
		}
		trackerSubject = FilterImportedScreenshotEvidenceForTrackerWithRegistry(p.registry, p.config, string(trackerID), trackerSubject)
		trackerConfig := applyTrackerConfigOverrides(trackerConfigFor(p.config, string(trackerID)), instruction.TrackerConfig)
		var groupPolicy GroupPolicyDecision
		trackerSubject, groupPolicy = ApplyGroupPolicy(trackerConfig, trackerSubject)
		runtime := PreparationRuntimeFromConfig(p.config)
		runtime.Internal = groupPolicy.Internal
		if schema := p.registry.InputSchema(string(trackerID), trackerSubject); schema != nil {
			instruction.Questionnaire = maps.Clone(instruction.Questionnaire)
			for _, field := range schema.Fields {
				delete(instruction.Questionnaire, field.Key)
			}
		}
		applyQuestionnaireInstruction(&trackerSubject, trackerID, instruction)
		requestedName := projectionRequestedUploadName(instruction)
		projection, failure := p.registry.ProjectRelease(ctx, PreparationInput{
			ExecutionMode:             executionMode,
			Tracker:                   string(trackerID),
			Meta:                      trackerSubject,
			RequestedUploadName:       requestedName,
			ConfirmedNameFingerprint:  instruction.ConfirmedNameFingerprint,
			AdditionalReleaseNames:    projectionAdditionalNames(instruction),
			AuthorizedRuleFingerprint: ruleAuthorizations[trackerID],
			TrackerConfig:             trackerConfig,
			Runtime:                   runtime,
			Logger:                    logger,
		}, inputFingerprint, catalogFingerprint, configFingerprints[trackerID])
		if descriptor, ok := p.registry.LookupDescriptor(string(trackerID)); ok {
			applyWorkflowProjectionRequirements(
				&projection,
				descriptor,
				instruction.ScreenshotCount,
				instruction.ScreenshotCountIsDefault,
				p.config,
				trackerSubject,
			)
		}
		if failure != nil {
			failures = append(failures, api.WorkflowFailure{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureMissingPrerequisite,
					Operation: api.OperationKindUploadDryRun,
					Message:   failure.Message(),
					Recovery:  api.OperationRecoveryCompletePrerequisite,
				},
				TrackerID: trackerID,
			})
		}
		projections = append(projections, projection)
		itemStatus := api.StageStatusCompleted
		message := "Tracker projection complete."
		if actionIndex := slices.IndexFunc(projection.RequiredActions, func(action api.RequiredAction) bool {
			return action.Status == "" || action.Status == api.RequiredActionStatusPending
		}); actionIndex >= 0 {
			itemStatus = api.StageStatusBlocked
			message = strings.TrimSpace(projection.RequiredActions[actionIndex].Prompt)
		} else if projection.Readiness != api.ReadinessStatusReady || !projection.DupeReady {
			itemStatus = api.StageStatusSkipped
			message = projectionIneligibleProgressMessage(projection)
		}
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:     "projection",
			ItemID:    string(trackerID),
			Kind:      "tracker",
			Label:     string(trackerID),
			Status:    itemStatus,
			Completed: index + 1,
			Total:     len(selected),
			Message:   message,
		})
	}
	return projections, failures
}

func projectionIneligibleProgressMessage(projection api.TrackerReleaseProjection) string {
	const fallback = "Tracker is not eligible for duplicate checking."
	for _, decision := range projection.PolicyDecisions {
		if !decision.Blocking && !strings.EqualFold(strings.TrimSpace(decision.Decision), "ineligible") {
			continue
		}
		code := strings.TrimSpace(decision.Code)
		reason := strings.TrimSpace(decision.Message)
		if code == "" || reason == "" {
			continue
		}
		return fmt.Sprintf("%s code=%s reason=%s", fallback, code, reason)
	}
	return fallback
}

func applyWorkflowProjectionRequirements(
	projection *api.TrackerReleaseProjection,
	descriptor Descriptor,
	screenshotCount *int,
	screenshotCountIsDefault bool,
	cfg config.Config,
	subject api.UploadSubject,
) {
	descriptor = descriptor.ForCategory(subject.Identity.Category)
	if descriptor.UploadContentMode.UsesImages() {
		trackerScreenshotCount := trackerConfigFor(cfg, descriptor.Name).ImageCount
		switch {
		case (screenshotCount == nil || screenshotCountIsDefault) && descriptor.WorkflowMedia != nil &&
			descriptor.WorkflowMedia.AllowImportedScreenshotReferences &&
			subject.CurrentImportedScreenshotEvidence() != nil:
			projection.Artifacts.ScreenshotCount = 0
		case screenshotCount != nil:
			projection.Artifacts.ScreenshotCount = max(trackerScreenshotCount, *screenshotCount)
		default:
			projection.Artifacts.ScreenshotCount = trackerScreenshotCount
			if projection.Artifacts.ScreenshotCount <= 0 {
				projection.Artifacts.ScreenshotCount = cfg.ScreenshotHandling.Screens
			}
		}
	}
	if descriptor.WorkflowMedia != nil {
		projection.Artifacts.DVDMenuCount = max(projection.Artifacts.DVDMenuCount, descriptor.WorkflowMedia.DVDMenuCount)
		if count := descriptor.WorkflowMedia.AdditionalDiscScreenshots; count > 0 && len(subject.Discs) > 1 &&
			projection.Artifacts.ScreenshotCount > 0 {
			ids := make([]string, len(subject.Discs))
			for index, disc := range subject.Discs {
				ids[index] = disc.ID
			}
			projection.Artifacts.DiscScreenshots = &api.DiscScreenshotRequirement{DiscIDs: ids, AdditionalCount: count}
		}
		if count := descriptor.WorkflowMedia.PackScreenshotsPerMember; count > 0 && strings.TrimSpace(subject.DiscType) == "" {
			members := mediafacts.PackScreenshotMembers(subject.FileList)
			if len(members) > 1 {
				ids := make([]string, len(members))
				for i, member := range members {
					ids[i] = member.ID
				}
				projection.Artifacts.ScreenshotCount = 0
				projection.Artifacts.PackScreenshots = &api.PackScreenshotRequirement{
					MemberIDs:      ids,
					CountPerMember: count,
				}
			}
		}
		if minimum := descriptor.WorkflowMedia.LocalScreenshotCount; minimum > 0 {
			projection.Artifacts.LocalScreenshotsOnly = true
			projection.Artifacts.ScreenshotCount = max(projection.Artifacts.ScreenshotCount, minimum)
		}
	}
	projection.Artifacts.Description = descriptor.UploadContentMode.UsesDescription()
	projection.Artifacts.AllowEmptyDescription = descriptor.UploadContentMode == UploadContentModeOptionalDescription
	projection.Artifacts.ImageHosting = projection.Artifacts.ImageHosting ||
		(descriptor.ImageHost != nil && !projection.Artifacts.LocalScreenshotsOnly) || len(projection.Artifacts.AllowedImageHosts) > 0
	projection.Artifacts.Torrent = true
}

func applyQuestionnaireInstruction(subject *api.UploadSubject, trackerID api.TrackerID, instruction api.TrackerProjectionInstructions) {
	if len(instruction.Questionnaire) == 0 {
		return
	}
	if subject.TrackerQuestionnaireAnswers == nil {
		subject.TrackerQuestionnaireAnswers = make(map[string]map[string]string)
	} else {
		subject.TrackerQuestionnaireAnswers = maps.Clone(subject.TrackerQuestionnaireAnswers)
	}
	answers := maps.Clone(subject.TrackerQuestionnaireAnswers[string(trackerID)])
	if answers == nil {
		answers = make(map[string]string, len(instruction.Questionnaire))
	}
	for key, value := range instruction.Questionnaire {
		if value == nil {
			delete(answers, key)
			continue
		}
		answers[key] = *value
	}
	if len(answers) == 0 {
		delete(subject.TrackerQuestionnaireAnswers, string(trackerID))
		return
	}
	subject.TrackerQuestionnaireAnswers[string(trackerID)] = answers
}

func projectionRequestedUploadName(instruction api.TrackerProjectionInstructions) *string {
	if !instruction.UploadReleaseName.Present || instruction.UploadReleaseName.Reset {
		return nil
	}
	value := instruction.UploadReleaseName.Value
	return &value
}

func projectionAdditionalNames(instruction api.TrackerProjectionInstructions) []api.TrackerReleaseName {
	values := make([]api.TrackerReleaseName, 0, len(instruction.AdditionalNames))
	for role, value := range instruction.AdditionalNames {
		if value == nil {
			continue
		}
		values = append(values, api.TrackerReleaseName{
			Role:  api.TrackerReleaseNameRole(strings.TrimSpace(role)),
			Value: strings.TrimSpace(*value),
		})
	}
	return values
}

func safeTrackerConfigFingerprint(trackerConfig config.TrackerConfig) (api.WorkflowFingerprint, error) {
	trackerConfig = config.TrackerConfigForComparison(trackerConfig)
	// Keep the existing hash shape so already-zero legacy controls do not
	// invalidate otherwise compatible tracker review snapshots.
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		HasAPIKey          bool
		HasLogin           bool
		HasPasskey         bool
		UploaderStatus     bool
		CustomLayout       string // Retain the legacy zero field for compatible review fingerprints.
		TagForCustom       string
		CheckForRules      bool
		ModQ               bool
		Draft              bool
		Anon               bool
		ShowGroupIfAnon    bool
		CheckRequests      bool
		FullMediaInfo      bool
		ImageRehost        bool
		ImageHost          string
		UseSpanishTitle    bool
		UseItalianTitle    bool
		SkipIfRehash       bool
		AddWebSourceToDesc bool
		UseMetadataName    bool
		ImageCount         int
		Channel            string
		APIUpload          bool
		Exclusive          bool
		DupeBypassGroups   config.CSVList
		PersonalGroups     config.CSVList
		InternalGroups     config.CSVList
	}{
		HasAPIKey:          strings.TrimSpace(trackerConfig.APIKey) != "" || strings.TrimSpace(trackerConfig.PTPAPIKey) != "",
		HasLogin:           strings.TrimSpace(trackerConfig.Username) != "" && strings.TrimSpace(trackerConfig.Password) != "",
		HasPasskey:         strings.TrimSpace(trackerConfig.Passkey) != "",
		UploaderStatus:     trackerConfig.UploaderStatus,
		TagForCustom:       trackerConfig.TagForCustomRelease,
		CheckForRules:      trackerConfig.CheckForRules,
		ModQ:               trackerConfig.ModQ,
		Draft:              trackerConfig.Draft,
		Anon:               trackerConfig.Anon,
		ShowGroupIfAnon:    trackerConfig.ShowGroupIfAnon,
		CheckRequests:      trackerConfig.CheckRequests,
		FullMediaInfo:      trackerConfig.FullMediainfo,
		ImageRehost:        trackerConfig.ImgRehost,
		ImageHost:          trackerConfig.ImageHost,
		UseSpanishTitle:    trackerConfig.UseSpanishTitle,
		UseItalianTitle:    trackerConfig.UseItalianTitle,
		SkipIfRehash:       trackerConfig.SkipIfRehash,
		AddWebSourceToDesc: trackerConfig.AddWebSourceToDesc,
		UseMetadataName:    trackerConfig.UseMetadataName,
		ImageCount:         trackerConfig.ImageCount,
		Channel:            trackerConfig.Channel,
		APIUpload:          trackerConfig.APIUpload,
		Exclusive:          trackerConfig.Exclusive,
		DupeBypassGroups:   trackerConfig.DupeBypassGroups,
		PersonalGroups:     trackerConfig.PersonalReleaseGroups,
		InternalGroups:     trackerConfig.InternalGroups,
	})
	if err != nil {
		return "", fmt.Errorf("trackers: safe config fingerprint: %w", err)
	}
	return fingerprint, nil
}

func trackerConfigConfigured(trackerConfig config.TrackerConfig) bool {
	return strings.TrimSpace(trackerConfig.APIKey) != "" || strings.TrimSpace(trackerConfig.Username) != "" ||
		strings.TrimSpace(trackerConfig.Passkey) != "" || strings.TrimSpace(trackerConfig.PTPAPIKey) != ""
}

func projectionPolicyFingerprint(projections []api.TrackerReleaseProjection) (api.WorkflowFingerprint, error) {
	values := make([]api.WorkflowFingerprint, len(projections))
	for index, projection := range projections {
		values[index] = projection.ProjectorFingerprint
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(values)
	if err != nil {
		return "", fmt.Errorf("trackers: projection policy fingerprint: %w", err)
	}
	return fingerprint, nil
}
