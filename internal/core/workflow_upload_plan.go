// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/internal/clientdiscovery"
	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

const workflowUploadPlanTTL = 15 * time.Minute

type workflowRetainedUploadService interface {
	PrepareRetainedUploadPlan(context.Context, api.UploadSubject, []api.TrackerReleaseProjection, api.WorkflowExecutionMode) (workflowRetainedUploadPlan, error)
}

type workflowRetainedUploadPlan interface {
	Preparations() []trackers.RetainedTrackerPreparation
	ResolveAction(context.Context, string, api.RequiredActionKind, bool) (trackers.RetainedTrackerPreparation, error)
	Execute(context.Context) ([]trackers.RetainedTrackerResult, error)
	ExecuteSelected(context.Context, []string) ([]trackers.RetainedTrackerResult, error)
	Release() error
}

type workflowTrackerServiceAdapter struct {
	service *trackers.Service
}

func (a workflowTrackerServiceAdapter) PrepareRetainedUploadPlan(
	ctx context.Context,
	subject api.UploadSubject,
	projections []api.TrackerReleaseProjection,
	mode api.WorkflowExecutionMode,
) (workflowRetainedUploadPlan, error) {
	plan, err := a.service.PrepareRetainedUploadPlan(ctx, subject, projections, mode)
	if err != nil {
		return nil, fmt.Errorf("core: prepare retained workflow upload plan: %w", err)
	}
	return plan, nil
}

type workflowUploadPlanBuilder struct {
	liveTest *api.LiveTestPolicy
	config   config.Config
	resolver workflowDescriptionSubjectResolver
	trackers workflowRetainedUploadService
	torrents api.TorrentService
	clients  api.ClientService
}

type workflowUploadExecution struct {
	verifyTorrentSource   func(context.Context) error
	diagnostic            bool
	dupes                 map[api.TrackerID]api.TrackerDupeAssessment
	sourceManifest        *api.SourceManifest
	plan                  workflowRetainedUploadPlan
	clients               api.ClientService
	clientSubject         api.ClientSubject
	noSeed                bool
	injectPreparedTorrent bool
	registeredArtifacts   map[api.TrackerID]api.TorrentResult
	crossSeeds            []api.UploadedTorrent
	projections           map[api.TrackerID]api.TrackerReleaseProjection
	inputFingerprint      api.WorkflowFingerprint
	trackers              []api.UploadPlanTracker
	resolvedInjection     struct {
		tracker api.TrackerID
		path    string
		effect  api.WorkflowExternalEffect
	}
}

func newWorkflowUploadPlanBuilder(
	cfg config.Config,
	resolver workflowDescriptionSubjectResolver,
	service api.TrackerService,
	torrents api.TorrentService,
	clients api.ClientService,
	liveTest ...*api.LiveTestPolicy,
) workflowUploadPlanBuilder {
	retained, _ := service.(workflowRetainedUploadService)
	if concrete, ok := service.(*trackers.Service); ok {
		retained = workflowTrackerServiceAdapter{service: concrete}
	}
	builder := workflowUploadPlanBuilder{
		config:   cfg,
		resolver: resolver,
		trackers: retained,
		torrents: torrents,
		clients:  clients,
	}
	if len(liveTest) > 0 {
		builder.liveTest = liveTest[0]
	}
	return builder
}

func (b workflowUploadPlanBuilder) Fingerprint(
	_ context.Context,
	projections api.TrackerReleaseProjectionSet,
	dupes api.DupeAssessment,
	media api.MediaArtifactSet,
	descriptions api.DescriptionSet,
	options releaseworkflow.UploadPlanBuildOptions,
) (api.WorkflowFingerprint, error) {
	if b.liveTest != nil {
		options.NoSeed = true
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		ProjectionSet    api.TrackerReleaseProjectionSetRef
		Projection       api.WorkflowFingerprint
		ProjectionPolicy api.WorkflowFingerprint
		ExecutionMode    api.WorkflowExecutionMode
		Dupes            api.DupeAssessmentRef
		DupeInput        api.WorkflowFingerprint
		Media            api.MediaArtifactSetRef
		MediaCapture     api.WorkflowFingerprint
		Descriptions     api.DescriptionSetRef
		Description      api.WorkflowFingerprint
		NoSeed           bool
		RehashCooldown   int
		TrackerIDs       []api.TrackerID
		TrackerApproval  *api.TrackerApprovalSnapshotRef
		Authority        api.WorkflowFingerprint
	}{
		ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision},
		Projection:       projections.InputFingerprint,
		ProjectionPolicy: projections.PolicyFingerprint,
		ExecutionMode:    api.NormalizeWorkflowExecutionMode(projections.ExecutionMode),
		Dupes:            api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
		DupeInput:        dupes.InputFingerprint,
		Media:            api.MediaArtifactSetRef{ID: media.ID, Revision: media.Revision},
		MediaCapture:     media.CaptureFingerprint,
		Descriptions:     api.DescriptionSetRef{ID: descriptions.ID, Revision: descriptions.Revision},
		Description:      descriptions.InputFingerprint,
		NoSeed:           options.NoSeed,
		RehashCooldown:   b.config.TorrentCreation.RehashCooldown,
		TrackerIDs:       append([]api.TrackerID(nil), options.TrackerIDs...),
		TrackerApproval:  options.TrackerApproval,
		Authority:        options.AuthorityFingerprint,
	})
	if err != nil {
		return "", fmt.Errorf("workflow upload plan fingerprint: %w", err)
	}
	return fingerprint, nil
}

func (b workflowUploadPlanBuilder) Build(
	ctx context.Context,
	projections api.TrackerReleaseProjectionSet,
	dupes api.DupeAssessment,
	privateDupes any,
	media api.MediaArtifactSet,
	privateMedia any,
	descriptions api.DescriptionSet,
	privateDescriptions any,
	options releaseworkflow.UploadPlanBuildOptions,
	now time.Time,
) (api.UploadPlan, releaseworkflow.RetainedUploadExecution, error) {
	if projections.ExecutionMode == api.WorkflowExecutionModeDebug {
		options.DryRun = true
	}
	if b.liveTest != nil {
		options.NoSeed = true
		if !options.DryRun {
			return api.UploadPlan{}, nil, fmt.Errorf("live-test upload plan: %w", b.liveTest.RejectRequest(api.OperationKindUploadExecute))
		}
	}
	if err := ctx.Err(); err != nil {
		return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: %w", err)
	}
	if b.resolver == nil || b.trackers == nil {
		return api.UploadPlan{}, nil, errors.New("workflow upload plan: retained tracker preparation is unavailable")
	}
	if !api.HasEvaluationClock(ctx) && !now.IsZero() {
		fixedNow := now.UTC()
		ctx = api.WithEvaluationClock(ctx, func() time.Time { return fixedNow })
	}
	dupeEvidence, ok := privateDupes.(workflowDupePrivateEvidence)
	if !ok {
		return api.UploadPlan{}, nil, errors.New("workflow upload plan: duplicate evidence is incompatible")
	}
	exactMedia, err := resolveWorkflowExactMedia(ctx, privateMedia, media, b.config.ScreenshotHandling)
	if err != nil {
		return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: %w", err)
	}
	descriptionInstructions, ok := privateDescriptions.(api.DescriptionInstructions)
	if !ok {
		return api.UploadPlan{}, nil, errors.New("workflow upload plan: description inputs are incompatible")
	}
	descriptionInstructions.Options.NoSeed = options.NoSeed
	inputFingerprint, err := b.Fingerprint(ctx, projections, dupes, media, descriptions, options)
	if err != nil {
		return api.UploadPlan{}, nil, err
	}
	dupeByTracker := make(map[api.TrackerID]api.TrackerDupeAssessment, len(dupes.Results))
	for _, result := range dupes.Results {
		dupeByTracker[result.TrackerID] = result
	}
	descriptionByTracker := releaseworkflow.DescriptionResultsByTracker(descriptions)
	eligible := make([]api.TrackerReleaseProjection, 0, len(projections.Projections))
	planProjections := make([]api.TrackerReleaseProjection, 0, len(projections.Projections))
	trackerStatuses := make(map[api.TrackerID]api.StageStatus, len(projections.Projections))
	trackerReasons := make(map[api.TrackerID]string, len(projections.Projections))
	trackerFailures := make(map[api.TrackerID][]api.WorkflowFailure, len(projections.Projections))
	targets := make(map[api.TrackerID]struct{}, len(options.TrackerIDs))
	for _, trackerID := range options.TrackerIDs {
		targets[api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))] = struct{}{}
	}
	for _, projection := range projections.Projections {
		if len(targets) > 0 {
			if _, selected := targets[projection.TrackerID]; !selected {
				continue
			}
		}
		dupe, exists := dupeByTracker[projection.TrackerID]
		if !releaseworkflow.ProjectionEligibleForPreparation(projection, dupe, exists, projections.ExecutionMode) {
			continue
		}
		if failure, failed := releaseworkflow.ProjectionImageHostFailure(media, projection); failed {
			trackerStatuses[projection.TrackerID] = api.StageStatusFailed
			trackerReasons[projection.TrackerID] = strings.TrimSpace(failure.Failure.Message)
			if trackerReasons[projection.TrackerID] == "" {
				trackerReasons[projection.TrackerID] = "Required image hosting failed."
			}
			trackerFailures[projection.TrackerID] = []api.WorkflowFailure{failure}
			planProjections = append(planProjections, projection)
			continue
		}
		if projection.Artifacts.Description {
			result, hasResult := descriptionByTracker[projection.TrackerID]
			// The lane projection renders the same decision, so both read one helper.
			eligibility, reason := releaseworkflow.TrackerDescriptionEligibility(projection, result, hasResult)
			if eligibility != api.UploadEligibilityEligible {
				if reason == api.UploadSkipReasonDescriptionSkipped {
					continue
				}
				message := "Tracker description could not be prepared."
				if !hasResult {
					message = "Tracker description outcome is unavailable."
				}
				trackerStatuses[projection.TrackerID] = api.StageStatusBlocked
				trackerReasons[projection.TrackerID] = message
				planProjections = append(planProjections, projection)
				continue
			}
		}
		eligible = append(eligible, projection)
		planProjections = append(planProjections, projection)
	}
	for _, projection := range planProjections {
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:     "upload_plan",
			ItemID:    string(projection.TrackerID),
			Kind:      "tracker",
			Label:     projection.DisplayName,
			Status:    api.StageStatusQueued,
			Completed: 0,
			Total:     len(planProjections),
			Message:   "Tracker upload-plan preparation queued.",
		})
	}
	plan := api.UploadPlan{
		InputFingerprint: inputFingerprint,
		ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision},
		Dupes:            api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
		TrackerApproval:  options.TrackerApproval,
		Media:            &api.MediaArtifactSetRef{ID: media.ID, Revision: media.Revision},
		Descriptions:     &api.DescriptionSetRef{ID: descriptions.ID, Revision: descriptions.Revision},
		Status:           api.StageStatusSkipped,
		ExpiresAt:        now.Add(workflowUploadPlanTTL),
	}
	if len(planProjections) == 0 {
		return plan, &workflowUploadExecution{noSeed: options.NoSeed}, nil
	}
	plan.Status = api.StageStatusBlocked
	descriptionGroups := workflowUploadDescriptionGroups(descriptions, eligible)
	questionnaire := workflowQuestionnaireAnswers(descriptionInstructions.QuestionnaireAnswers, eligible)
	subject, err := b.resolver.ResolveUploadSubject(ctx, api.UploadSubjectInput{
		Release:                projections.ReleaseRef,
		Trackers:               workflowProjectionTrackerNames(eligible),
		QuestionnaireAnswers:   questionnaire,
		DescriptionGroups:      descriptionGroups,
		DescriptionGroupsFinal: true,
		TrackerConfigOverrides: descriptionInstructions.TrackerConfig,
		TrackerSiteOverrides:   descriptionInstructions.TrackerSite,
		ClientOverrides:        descriptionInstructions.Client,
		ImageHostOverrides:     descriptionInstructions.ImageHost,
		TorrentOverrides:       descriptionInstructions.Torrent,
		Options:                descriptionInstructions.Options,
	})
	if err != nil {
		return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: resolve subject: %w", err)
	}
	retainWorkflowScreenshotSelection(&subject, privateMedia)
	subject.TrackerTitleSearchEvidence = make(map[string]api.TrackerTitleSearchEvidence)
	for _, projection := range eligible {
		if evidence := projection.TitleSearchEvidence; evidence != nil && evidence.Current(subject.Identity) &&
			evidence.ConfigFingerprint == projection.ConfigFingerprint &&
			evidence.FreshUntil.After(now) {
			subject.TrackerTitleSearchEvidence[string(projection.TrackerID)] = *evidence
			if evidence.FreshUntil.Before(plan.ExpiresAt) {
				plan.ExpiresAt = evidence.FreshUntil
			}
		}
	}
	subject.ExactMedia = exactMedia
	subject.TrackerHDRArtifacts = make(map[string][]api.HDRArtifactEvidence, len(eligible))
	for _, projection := range eligible {
		tracker := string(projection.TrackerID)
		retained := api.UploadSubject{TrackerHDRArtifacts: map[string][]api.HDRArtifactEvidence{tracker: descriptions.HDRArtifacts[projection.TrackerID]}}
		subject.TrackerHDRArtifacts[tracker] = retained.HDRArtifactEvidence(tracker)
	}
	subject.ImageHostOverrides.FailedHosts = slices.Concat(subject.ImageHostOverrides.FailedHosts, media.FailedHosts)
	skipImageUpload := true
	subject.ImageHostOverrides.SkipUpload = &skipImageUpload
	applyWorkflowCrossSeeds(&subject, dupeEvidence, dupes)
	torrentSubject := workflowSubmissionTorrentSubject(subject)
	torrentSubject.ForceRecheck = descriptionInstructions.Client.ForceRecheck != nil && *descriptionInstructions.Client.ForceRecheck
	torrentSubject.Trackers = workflowProjectionTrackerNames(eligible)
	torrentSubject.SkipIfRehashTrackers = workflowSkipIfRehashTrackers(b.config, eligible)
	torrentSubject.TorrentOverrides = descriptionInstructions.Torrent
	var sourceManifest *api.SourceManifest
	if _, active := api.ActiveInputAuthorityFromContext(ctx); active {
		if err := preparedrelease.VerifySourceManifestStability(ctx, subject.SourceManifest); err != nil {
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: source stability: %w", err)
		}
		sourceManifest = &subject.SourceManifest
		torrentSubject.DeferGenerationPublication = true
		identity, identityErr := workflowSubmissionContentIdentity(torrentSubject, subject.SourceIdentity)
		if identityErr != nil {
			return api.UploadPlan{}, nil, identityErr
		}
		subject.SubmissionContentIdentity = identity
	}
	var pendingTorrent api.TorrentPublication
	var pendingTorrentScopes []string
	if len(eligible) > 0 && b.torrents != nil {
		selected, sourceScan, err := b.verifyWorkflowTorrentSource(ctx, subject, torrentSubject)
		if err != nil {
			return api.UploadPlan{}, nil, err
		}
		// A forced rehash still verifies the pin but generates a fresh torrent.
		if rehash := torrentSubject.TorrentOverrides.Rehash; rehash == nil || !*rehash {
			torrentSubject.ConfirmedClientTorrent = selected
		}
		torrentResult, err := b.prepareWorkflowTorrent(ctx, subject, torrentSubject, sourceScan)
		if err != nil {
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: prepare torrent: %w", err)
		}
		subject.TorrentPath = torrentResult.Path
		subject.TrackerTorrentArtifacts = torrentResult.TrackerArtifacts
		pendingTorrent = torrentResult.PendingPublication
		if pendingTorrent != nil {
			pendingTorrentScopes = torrent.PendingPreparationScopes(torrentSubject, torrentResult)
			defer func() {
				if err := pendingTorrent.Discard(); err != nil {
					logging.FromContext(ctx, api.NopLogger{}).Warnf("workflow: discard pending torrent failed err=%s", redaction.RedactValue(err.Error(), nil))
				}
			}()
		}
		skipped := make(map[api.TrackerID]struct{}, len(torrentResult.SkippedTrackers))
		for _, tracker := range torrentResult.SkippedTrackers {
			trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(tracker)))
			if trackerID != "" {
				skipped[trackerID] = struct{}{}
			}
		}
		if len(skipped) > 0 {
			remaining := make([]api.TrackerReleaseProjection, 0, len(eligible))
			for _, projection := range eligible {
				if _, ok := skipped[projection.TrackerID]; ok {
					trackerStatuses[projection.TrackerID] = api.StageStatusSkipped
					trackerReasons[projection.TrackerID] = "Tracker skipped because its torrent would require rehashing."
					if selected != nil {
						trackerReasons[projection.TrackerID] = "The selected existing torrent cannot satisfy this tracker's torrent requirements without rehashing."
					}
					continue
				}
				remaining = append(remaining, projection)
			}
			eligible = remaining
		}
		subject.Trackers = workflowProjectionTrackerNames(eligible)
		subject.RehashedTrackers = append([]string(nil), torrentResult.RehashedTrackers...)
	}
	if sourceManifest != nil {
		err := preparedrelease.VerifySourceManifestStability(ctx, *sourceManifest)
		if cancelErr := ctx.Err(); cancelErr != nil {
			if pendingTorrent != nil {
				emitWorkflowTorrentScopes(ctx, torrentSubject.SourcePath, pendingTorrentScopes, "canceled", "Torrent preparation canceled")
			}
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: torrent preparation canceled during source stability check: %w", cancelErr)
		}
		if err != nil {
			if pendingTorrent != nil {
				emitWorkflowTorrentScopes(ctx, torrentSubject.SourcePath, pendingTorrentScopes, "failed", "Source changed during torrent generation")
			}
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: source changed during torrent preparation: %w", err)
		}
	}
	if pendingTorrent != nil {
		var path string
		err := ctx.Err()
		if err == nil {
			path, err = pendingTorrent.Publish()
		}
		if err != nil {
			if cancelErr := ctx.Err(); cancelErr != nil {
				emitWorkflowTorrentScopes(ctx, torrentSubject.SourcePath, pendingTorrentScopes, "canceled", "Torrent preparation canceled")
				return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: torrent preparation canceled during publication: %w", cancelErr)
			}
			emitWorkflowTorrentScopes(ctx, torrentSubject.SourcePath, pendingTorrentScopes, "failed", "Torrent publication failed")
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: publish generated torrent: %w", err)
		}
		subject.TorrentPath = path
		emitWorkflowTorrentScopes(ctx, torrentSubject.SourcePath, pendingTorrentScopes, "completed", "Torrent ready")
	}
	var retained workflowRetainedUploadPlan
	if len(eligible) > 0 {
		retained, err = b.trackers.PrepareRetainedUploadPlan(ctx, subject, eligible, projections.ExecutionMode)
		if err != nil {
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: prepare retained operations: %w", err)
		}
	}
	preparationByTracker := make(map[api.TrackerID]trackers.RetainedTrackerPreparation, len(eligible))
	if retained != nil {
		for _, preparation := range retained.Preparations() {
			preparationByTracker[api.TrackerID(strings.ToUpper(strings.TrimSpace(preparation.Tracker)))] = preparation
		}
	}
	clientSubject := api.ClientSubject{
		SourcePath:      subject.SourcePath,
		FileList:        append([]string(nil), subject.FileList...),
		DiscType:        subject.DiscType,
		KeepFolder:      subject.KeepFolder,
		ClientOverrides: descriptionInstructions.Client,
	}
	execution := &workflowUploadExecution{
		diagnostic:            projections.ExecutionMode == api.WorkflowExecutionModeDebug,
		dupes:                 dupeByTracker,
		sourceManifest:        sourceManifest,
		plan:                  retained,
		clients:               b.clients,
		clientSubject:         clientSubject,
		noSeed:                options.NoSeed,
		injectPreparedTorrent: options.DryRun && !options.ReviewOnly,
		crossSeeds:            append([]api.UploadedTorrent(nil), subject.CrossSeedTorrents...),
		projections:           workflowProjectionMap(planProjections),
		inputFingerprint:      inputFingerprint,
	}
	if options.DryRun && subject.ClientSearchPerformed && len(eligible) > 0 && b.torrents != nil {
		search := api.UploadSubject{ClientSearchPerformed: true, ClientSearchPolicy: subject.ClientSearchPolicy}
		torrentSubject.ForceRecheck = false
		execution.verifyTorrentSource = func(ctx context.Context) error {
			_, _, err := b.verifyWorkflowTorrentSource(ctx, search, torrentSubject)
			return err
		}
	}
	readyCount := 0
	skippedCount := 0
	for index, projection := range planProjections {
		preparation, hasPreparation := preparationByTracker[projection.TrackerID]
		tracker := api.UploadPlanTracker{
			TrackerID:         projection.TrackerID,
			DisplayName:       projection.DisplayName,
			UploadReleaseName: projection.UploadReleaseName,
			Taxonomy:          projection.Taxonomy,
			DescriptionGroup:  projection.DescriptionGroup,
			Status:            trackerStatuses[projection.TrackerID],
			Failures:          append([]api.WorkflowFailure(nil), trackerFailures[projection.TrackerID]...),
		}
		tracker.Questionnaire = sanitizeWorkflowQuestionnaire(preparation.Preview.Questionnaire)
		tracker.RequiredActions = append([]api.RequiredAction(nil), preparation.Preview.RequiredActions...)
		switch reason := trackerReasons[projection.TrackerID]; {
		case reason != "":
			tracker.Warnings = []string{reason}
		case !hasPreparation:
			tracker.Status = api.StageStatusFailed
			tracker.Warnings = []string{"Retained tracker preparation returned no operation."}
			tracker.Failures = []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureMissingPreparedTracker,
					Operation: api.OperationKindUploadDryRun,
					Message:   "No exact prepared tracker operation is available. Prepare the tracker again.",
					Recovery:  api.OperationRecoveryReprepare,
				},
				TrackerID: projection.TrackerID,
			}}
		case preparation.Failure != nil && preparation.Failure.Code == trackers.PreparationFailureCodeSkipped:
			tracker.Status = api.StageStatusSkipped
			message := strings.TrimSpace(logging.SanitizeMessage(preparation.Failure.Message))
			if message == "" {
				message = "Tracker skipped during preparation."
			}
			tracker.Warnings = []string{message}
		case preparation.Failure != nil:
			tracker.Status = api.StageStatusFailed
			message := strings.TrimSpace(logging.SanitizeMessage(preparation.Failure.Message))
			if message == "" {
				message = "Tracker operation could not be prepared. Review prerequisites and retry."
			}
			failureCode := api.OperationFailureMissingPreparedTracker
			recovery := api.OperationRecoveryReprepare
			if preparation.Failure.Code == trackers.SubmissionFailureCodeRuleExpired {
				failureCode = api.OperationFailureConfirmationRequired
				recovery = api.OperationRecoveryReviewAgain
			}
			tracker.Warnings = []string{message}
			tracker.Failures = []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:      failureCode,
					Operation: api.OperationKindUploadDryRun,
					Message:   message,
					Recovery:  recovery,
				},
				TrackerID: projection.TrackerID,
			}}
		default:
			preparedOperationID, torrentArtifactID, torrentFingerprint, identityErr := workflowTrackerArtifactIdentity(
				projection.TrackerID,
				preparation.TorrentPath,
				inputFingerprint,
			)
			tracker.PreparedOperationID = preparedOperationID
			tracker.TorrentArtifactID = torrentArtifactID
			tracker.TorrentFingerprint = torrentFingerprint
			tracker.Endpoint, tracker.Fields, tracker.Files = sanitizeWorkflowUploadPreview(preparation.Preview)
			if options.DryRun {
				logWorkflowUploadPayload(ctx, tracker)
			}
			tracker.EditionFeatures = slices.Clone(preparation.Preview.EditionFeatures)
			execution.retainDiagnosticOutcomes(&tracker, projection, preparation.Preview)
			if identityErr != nil || torrentArtifactID == "" {
				markWorkflowUploadTrackerMissingExactTorrent(&tracker, projection.TrackerID)
				break
			}
			tracker.Eligible = true
			tracker.Status = api.StageStatusReady
		}
		if options.DryRun {
			if err := execution.prepareClientInjection(ctx, &tracker, projection, preparation.TorrentPath, index, len(planProjections), ""); err != nil {
				if retained != nil {
					_ = retained.Release()
				}
				return api.UploadPlan{}, nil, err
			}
		}
		if tracker.Eligible && tracker.Status == api.StageStatusReady {
			readyCount++
		}
		semanticFingerprint, err := workflowUploadTrackerSemanticFingerprint(projection, tracker)
		if err != nil {
			if retained != nil {
				_ = retained.Release()
			}
			return api.UploadPlan{}, nil, fmt.Errorf("workflow upload plan: semantic fingerprint %s: %w", projection.TrackerID, err)
		}
		tracker.SemanticFingerprint = semanticFingerprint
		plan.Trackers = append(plan.Trackers, tracker)
		if tracker.Status == api.StageStatusSkipped {
			skippedCount++
		}
		itemStatus := tracker.Status
		message := "Tracker upload operation prepared."
		if slices.ContainsFunc(tracker.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionResolveTrackerPreparation
		}) {
			itemStatus = api.StageStatusBlocked
			message = "Tracker preparation is waiting for a decision."
		}
		switch tracker.Status {
		case api.StageStatusSkipped:
			message = "Tracker upload skipped."
		case api.StageStatusBlocked:
			message = "Tracker upload preparation blocked."
		case api.StageStatusFailed:
			message = uploadPreparationProgressMessage(tracker)
		case api.StageStatusReady:
		case api.StageStatusPending, api.StageStatusQueued, api.StageStatusStale, api.StageStatusPartial, api.StageStatusRunning,
			api.StageStatusCompleted, api.StageStatusExecuted, api.StageStatusInterrupted, api.StageStatusCanceled, api.StageStatusUnavailable, "":
		}
		api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
			Phase:     "upload_plan",
			ItemID:    string(projection.TrackerID),
			Kind:      "tracker",
			Label:     projection.DisplayName,
			Status:    itemStatus,
			Completed: index + 1,
			Total:     len(planProjections),
			Message:   message,
		})
	}
	if readyCount > 0 {
		plan.Status = api.StageStatusReady
	} else if len(plan.Trackers) > 0 && skippedCount == len(plan.Trackers) {
		plan.Status = api.StageStatusSkipped
	}
	execution.trackers = append([]api.UploadPlanTracker(nil), plan.Trackers...)
	return plan, execution, nil
}

func emitWorkflowTorrentScopes(ctx context.Context, sourcePath string, scopes []string, status, message string) {
	timestamp := time.Now().UTC().Format(time.RFC3339)
	for _, tracker := range scopes {
		api.EmitUploadProgress(ctx, api.UploadProgressUpdate{
			SourcePath: sourcePath,
			Tracker:    tracker,
			Task:       "torrent",
			Status:     status,
			Message:    message,
			Timestamp:  timestamp,
		})
	}
}

// prepareWorkflowTorrent searches further only after current artifacts fail the
// requested policy. The probe never generates and does not apply skip-if-rehash.
// Skipping preparation discovery does not disable this final chance to reuse pieces.
func (b workflowUploadPlanBuilder) prepareWorkflowTorrent(
	ctx context.Context,
	subject api.UploadSubject,
	input api.TorrentSubject,
	sourceScan *clientdiscovery.Evidence,
) (result api.TorrentResult, err error) {
	var mu sync.Mutex
	openScopes := make(map[string]struct{})
	createCtx := api.WithUploadProgressReporter(ctx, func(update api.UploadProgressUpdate) {
		if update.Task == "torrent" {
			scope := strings.ToUpper(strings.TrimSpace(update.Tracker))
			mu.Lock()
			switch update.Status {
			case "running":
				openScopes[scope] = struct{}{}
			case "completed", "failed", "canceled", "skipped":
				delete(openScopes, scope)
			}
			mu.Unlock()
		}
		api.EmitUploadProgress(ctx, update)
	})
	failMessage := "Torrent preparation failed"
	defer func() {
		pendingScopes := torrent.PendingPreparationScopes(input, result)
		mu.Lock()
		scopes := slices.Sorted(maps.Keys(openScopes))
		mu.Unlock()
		scopes = slices.DeleteFunc(scopes, func(scope string) bool { return slices.Contains(pendingScopes, scope) })
		if len(scopes) == 0 {
			return
		}
		switch {
		case ctx.Err() != nil:
			emitWorkflowTorrentScopes(ctx, input.SourcePath, scopes, "canceled", "Torrent preparation canceled")
		case err != nil:
			emitWorkflowTorrentScopes(ctx, input.SourcePath, scopes, "failed", failMessage)
		default:
			for _, scope := range scopes {
				status, message := torrent.PreparationProgressOutcome(result, scope)
				emitWorkflowTorrentScopes(ctx, input.SourcePath, []string{scope}, status, message)
			}
		}
	}()

	forcedRehash := input.TorrentOverrides.Rehash != nil && *input.TorrentOverrides.Rehash
	if sourceScan != nil {
		// Reuse the current validated snapshots, including their captured metainfo identities.
		input.ClientTorrentPath = ""
		input.ClientTorrentCandidates = sourceScan.TorrentCandidates
	}
	if b.clients != nil && !forcedRehash && input.ConfirmedClientTorrent == nil && sourceScan == nil {
		probe := input
		probe.TorrentOverrides.NoHash = new(true)
		probe.SkipIfRehashTrackers = nil
		probe.DeferWrapperConversion = true
		result, err := b.torrents.Create(createCtx, probe)
		if err == nil {
			return result, nil
		}
		if cancelErr := ctx.Err(); cancelErr != nil {
			err = cancelErr
		}
		if !errors.Is(err, internalerrors.ErrNotFound) {
			return api.TorrentResult{}, fmt.Errorf("probe reusable torrent: %w", err)
		}
		policy := subject.ClientSearchPolicy
		policy.Skip = false
		mu.Lock()
		needsDiscoveryScope := len(openScopes) == 0
		mu.Unlock()
		if needsDiscoveryScope {
			scope := ""
			if len(input.Trackers) == 1 {
				scope = strings.ToUpper(strings.TrimSpace(input.Trackers[0]))
			}
			emitWorkflowTorrentScopes(createCtx, input.SourcePath, []string{scope}, "running", "Searching for reusable torrents")
		}
		found, searchErr := clientdiscovery.New(b.clients, api.NopLogger{}).Discover(ctx, clientdiscovery.SearchInput{
			SourcePath:        input.SourcePath,
			FileList:          append([]string(nil), input.FileList...),
			DiscType:          input.DiscType,
			KeepFolder:        input.KeepFolder,
			Policy:            policy,
			ForceRecheck:      new(input.ForceRecheck),
			FindAllCandidates: true,
		})
		if cancelErr := ctx.Err(); cancelErr != nil {
			return api.TorrentResult{}, fmt.Errorf("workflow torrent search canceled: %w", cancelErr)
		}
		if errors.Is(searchErr, internalerrors.ErrClientRecheckFailed) {
			failMessage = "Torrent search failed"
			return api.TorrentResult{}, fmt.Errorf("workflow torrent search: %w", searchErr)
		}
		if searchErr == nil {
			input.ClientTorrentCandidates = append(input.ClientTorrentCandidates, found.TorrentCandidates...)
		}
	}
	if input.TorrentOverrides.NoHash != nil && *input.TorrentOverrides.NoHash && !forcedRehash {
		input.SkipIfRehashTrackers = append([]string(nil), input.Trackers...)
	}
	result, err = b.torrents.Create(createCtx, input)
	if err != nil {
		if cancelErr := ctx.Err(); cancelErr != nil {
			err = cancelErr
		}
		return api.TorrentResult{}, fmt.Errorf("prepare torrent: %w", err)
	}
	return result, nil
}

func workflowSubmissionContentIdentity(
	torrentSubject api.TorrentSubject,
	verified api.SourceContentIdentity,
) (api.SubmissionContentIdentity, error) {
	inventory, ok, err := torrent.ResolveSubmissionContentInventory(torrentSubject)
	if err != nil {
		return api.SubmissionContentIdentity{}, fmt.Errorf("workflow upload plan: resolve submitted content scope: %w", err)
	}
	if !ok {
		return api.SubmissionContentIdentity{}, errors.New("workflow upload plan: submitted content scope is unavailable")
	}
	identity, err := torrent.SubmissionContentIdentity(inventory, verified)
	if err != nil {
		return api.SubmissionContentIdentity{}, fmt.Errorf("workflow upload plan: verify submitted content scope: %w", err)
	}
	return identity, nil
}

func workflowProjectionMap(projections []api.TrackerReleaseProjection) map[api.TrackerID]api.TrackerReleaseProjection {
	result := make(map[api.TrackerID]api.TrackerReleaseProjection, len(projections))
	for _, projection := range projections {
		result[projection.TrackerID] = projection
	}
	return result
}

func workflowUploadTrackerSemanticFingerprint(
	projection api.TrackerReleaseProjection,
	tracker api.UploadPlanTracker,
) (api.WorkflowFingerprint, error) {
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Projection          api.TrackerReleaseProjection
		Endpoint            string
		EditionFeatures     []api.TrackerEditionFeature `json:",omitempty"`
		Fields              []api.UploadPlanField
		Files               []api.UploadPlanFile
		Eligible            bool
		Status              api.StageStatus
		Warnings            []string
		RequiredActions     []api.RequiredAction
		Questionnaire       []api.TrackerQuestionnaireRequirement
		PreparedOperationID api.PublicResourceID
		TorrentArtifactID   api.PublicResourceID
		TorrentFingerprint  api.WorkflowFingerprint
	}{
		projection,
		tracker.Endpoint,
		tracker.EditionFeatures,
		tracker.Fields,
		tracker.Files,
		tracker.Eligible,
		tracker.Status,
		tracker.Warnings,
		tracker.RequiredActions,
		tracker.Questionnaire,
		tracker.PreparedOperationID,
		tracker.TorrentArtifactID,
		tracker.TorrentFingerprint,
	})
	if err != nil {
		return "", fmt.Errorf("workflow upload tracker semantic fingerprint: %w", err)
	}
	return fingerprint, nil
}

// workflowSkipIfRehashTrackers returns eligible tracker names whose config
// enables rehash skipping. Exact config keys win over deterministic case-folded aliases.
func workflowSkipIfRehashTrackers(cfg config.Config, projections []api.TrackerReleaseProjection) []string {
	result := make([]string, 0, len(projections))
	for _, projection := range projections {
		name := strings.ToUpper(strings.TrimSpace(string(projection.TrackerID)))
		trackerConfig, ok := cfg.Trackers.Trackers[name]
		if !ok {
			for _, configuredName := range slices.Sorted(maps.Keys(cfg.Trackers.Trackers)) {
				if strings.EqualFold(strings.TrimSpace(configuredName), name) {
					trackerConfig, ok = cfg.Trackers.Trackers[configuredName], true
					break
				}
			}
		}
		if ok && trackerConfig.SkipIfRehash {
			result = append(result, name)
		}
	}
	return result
}

func (b workflowUploadPlanBuilder) RetryClientInjections(
	ctx context.Context,
	authority releaseworkflow.RegisteredArtifactAuthority,
	trackerIDs []api.TrackerID,
) ([]api.UploadTrackerResult, error) {
	results := make([]api.UploadTrackerResult, 0, len(trackerIDs))
	for _, trackerID := range trackerIDs {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		torrent, ok := authority.Torrents[trackerID]
		if !ok {
			results = append(results, workflowClientInjectionFailure(
				trackerID,
				api.OperationFailureMissingExactTorrent,
				"Tracker upload completed, but no registered tracker artifact is retained for client injection.",
			))
			continue
		}
		results = append(results, executeWorkflowClientInjection(
			ctx,
			b.clients,
			authority.ClientSubject,
			trackerID,
			torrent,
		))
	}
	return results, nil
}

// workflowDryRunClientFailure preserves client-effect identity when an unknown
// injection outcome requires explicit reconciliation.
func workflowDryRunClientFailure(
	trackerID api.TrackerID,
	code api.OperationFailureCode,
	message string,
) api.WorkflowFailure {
	operation := api.OperationKindUploadDryRun
	recovery := api.OperationRecoveryRetry
	resource := ""
	switch code {
	case api.OperationFailureLiveTestMutationDisabled:
		operation = api.OperationKindClientInjection
		recovery = api.OperationRecoveryNone
	case api.OperationFailureMissingExactTorrent, api.OperationFailureStaleGeneration:
		recovery = api.OperationRecoveryReprepare
	case api.OperationFailureUnknownOutcome:
		operation = api.OperationKindClientInjection
		recovery = api.OperationRecoveryConfirm
		resource = "dry-run:" + string(trackerID)
	case api.OperationFailureInvalidInput,
		api.OperationFailureActiveInputBusy,
		api.OperationFailureInvalidSource,
		api.OperationFailureConfirmationRequired,
		api.OperationFailureIncompatibleGeneration,
		api.OperationFailureMissingPrerequisite,
		api.OperationFailureTrackerAuthRequired,
		api.OperationFailureTrackerAuthUnavailable,
		api.OperationFailureNoEligibleTrackers,
		api.OperationFailureStaleReview,
		api.OperationFailureStaleResult,
		api.OperationFailureMissingReview,
		api.OperationFailureMissingPreparedTracker,
		api.OperationFailureDryRunClientInjection,
		api.OperationFailureClientInjection,
		api.OperationFailureImageHostUnavailable,
		api.OperationFailureAudioAnalysis,
		api.OperationFailureHDRAnalysis,
		api.OperationFailureReceiptRetention,
		api.OperationFailureInternal:
	}
	return api.WorkflowFailure{
		Failure: api.OperationFailure{
			Code:      code,
			Operation: operation,
			Message:   message,
			Recovery:  recovery,
		},
		TrackerID: trackerID,
		Resource:  resource,
	}
}

func uploadPreparationProgressMessage(tracker api.UploadPlanTracker) string {
	for _, warning := range tracker.Warnings {
		if message := strings.TrimSpace(logging.SanitizeMessage(warning)); message != "" {
			return message
		}
	}
	return "Tracker upload preparation failed."
}

func markWorkflowUploadTrackerMissingExactTorrent(tracker *api.UploadPlanTracker, trackerID api.TrackerID) {
	const message = "No exact prepared tracker torrent is available. Prepare the tracker again."

	tracker.TorrentArtifactID, tracker.TorrentFingerprint = "", ""
	tracker.Eligible = false
	tracker.Status = api.StageStatusFailed
	tracker.Warnings = []string{message}
	tracker.Failures = []api.WorkflowFailure{{
		Failure: api.OperationFailure{
			Code:      api.OperationFailureMissingExactTorrent,
			Operation: api.OperationKindUploadDryRun,
			Message:   message,
			Recovery:  api.OperationRecoveryReprepare,
		},
		TrackerID: trackerID,
	}}
}

// prepareClientInjection continues only the explicit dry run's captured authority.
// Preparation decisions and source verification precede the durable client fence.
func (e *workflowUploadExecution) prepareClientInjection(
	ctx context.Context,
	tracker *api.UploadPlanTracker,
	projection api.TrackerReleaseProjection,
	torrentPath string,
	processedBefore, total int,
	expectedEffect api.WorkflowFingerprint,
) error {
	projectDeferredWorkflowClientInjection(tracker, e.noSeed)
	if !e.injectPreparedTorrent || e.noSeed {
		return nil
	}
	if slices.ContainsFunc(tracker.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionResolveTrackerPreparation
	}) {
		tracker.ClientInjectionStatus = api.StageStatusPending
		tracker.ClientInjectionMessage = "Client injection is waiting for the preparation decision."
		return nil
	}
	if tracker.Status != api.StageStatusReady {
		return nil
	}
	if err := e.verifyDryRunInjectionSource(ctx, tracker); err != nil || tracker.Status != api.StageStatusReady {
		return err
	}
	status, message, code, err := injectWorkflowDryRunClient(
		ctx, e.clients, e.clientSubject, projection, torrentPath, processedBefore, total, tracker.TorrentFingerprint, expectedEffect,
	)
	if err != nil {
		return err
	}
	tracker.ClientInjectionStatus, tracker.ClientInjectionMessage, tracker.ClientFailureCode = status, message, code
	if code != "" {
		tracker.Failures = append(tracker.Failures, workflowDryRunClientFailure(tracker.TrackerID, code, message))
	}
	if status == api.StageStatusFailed {
		tracker.Eligible, tracker.Status = false, api.StageStatusFailed
	}
	return nil
}

// verifyDryRunInjectionSource marks a captured source stale without admitting a client effect.
func (e *workflowUploadExecution) verifyDryRunInjectionSource(ctx context.Context, tracker *api.UploadPlanTracker) error {
	if e.sourceManifest == nil {
		return nil
	}
	if err := preparedrelease.VerifySourceManifestStability(ctx, *e.sourceManifest); err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return fmt.Errorf("workflow dry-run source verification: %w", contextErr)
		}
		tracker.ClientInjectionStatus = api.StageStatusFailed
		tracker.ClientInjectionMessage = "Source changed since preparation. Prepare the release again before client injection."
		tracker.ClientFailureCode = api.OperationFailureStaleGeneration
		tracker.Eligible, tracker.Status = false, api.StageStatusFailed
		tracker.Failures = append(
			tracker.Failures,
			workflowDryRunClientFailure(tracker.TrackerID, tracker.ClientFailureCode, tracker.ClientInjectionMessage),
		)
	}
	return nil
}

func projectDeferredWorkflowClientInjection(tracker *api.UploadPlanTracker, noSeed bool) {
	tracker.ClientInjectionStatus = api.StageStatusSkipped
	tracker.ClientFailureCode = ""
	switch {
	case noSeed:
		tracker.ClientInjectionMessage = "Client injection disabled by the skip option."
	case tracker.Status == api.StageStatusReady:
		tracker.ClientInjectionMessage = "Client injection deferred until tracker submission completes."
	default:
		tracker.ClientInjectionMessage = "Client injection skipped because the tracker upload was not ready."
	}
}

func workflowTrackerArtifactIdentity(
	trackerID api.TrackerID,
	torrentPath string,
	planFingerprint api.WorkflowFingerprint,
) (api.PublicResourceID, api.PublicResourceID, api.WorkflowFingerprint, error) {
	operationFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		TrackerID api.TrackerID
		Plan      api.WorkflowFingerprint
	}{trackerID, planFingerprint})
	if err != nil {
		return "", "", "", fmt.Errorf("workflow upload plan: fingerprint prepared operation %s: %w", trackerID, err)
	}
	preparedOperationID := api.PublicResourceID("prepared-operation-" + string(operationFingerprint)[:24])
	torrentPath = strings.TrimSpace(torrentPath)
	if torrentPath == "" {
		return preparedOperationID, "", "", nil
	}
	payload, err := os.ReadFile(torrentPath)
	if err != nil {
		return preparedOperationID, "", "", fmt.Errorf("workflow upload plan: read exact tracker torrent %s: %w", trackerID, err)
	}
	sum := sha256.Sum256(payload)
	torrentFingerprint := api.WorkflowFingerprint(hex.EncodeToString(sum[:]))
	artifactFingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		TrackerID api.TrackerID
		Plan      api.WorkflowFingerprint
		Torrent   api.WorkflowFingerprint
	}{trackerID, planFingerprint, torrentFingerprint})
	if err != nil {
		return "", "", "", fmt.Errorf("workflow upload plan: fingerprint exact torrent %s: %w", trackerID, err)
	}
	torrentArtifactID := api.PublicResourceID("tracker-torrent-" + string(artifactFingerprint)[:24])
	return preparedOperationID, torrentArtifactID, torrentFingerprint, nil
}

func injectWorkflowDryRunClient(
	ctx context.Context,
	clients api.ClientService,
	subject api.ClientSubject,
	projection api.TrackerReleaseProjection,
	torrentPath string,
	processedBefore int,
	total int,
	expectedTorrent, expectedEffect api.WorkflowFingerprint,
) (api.StageStatus, string, api.OperationFailureCode, error) {
	if err := ctx.Err(); err != nil {
		return "", "", "", fmt.Errorf("workflow dry-run client injection: %w", err)
	}
	trackerID := projection.TrackerID
	total = max(1, total)
	processedBefore = max(0, min(processedBefore, total))
	processedAfter := min(total, processedBefore+1)
	if clients == nil {
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection failed.",
		)
		return api.StageStatusFailed, "Client injection failed because no client service is configured.", api.OperationFailureDryRunClientInjection, nil
	}
	torrentPath = strings.TrimSpace(torrentPath)
	if torrentPath == "" {
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection failed.",
		)
		return api.StageStatusFailed, "Client injection failed because no prepared tracker torrent is available.", api.OperationFailureMissingExactTorrent, nil
	}
	effectFingerprint, torrentDigest, err := workflowClientInjectionFingerprint(clients, subject, trackerID, torrentPath, expectedTorrent)
	if contextErr := ctx.Err(); contextErr != nil {
		return "", "", "", fmt.Errorf("workflow dry-run client injection: %w", contextErr)
	}
	if expectedEffect != "" && (err != nil || effectFingerprint != expectedEffect) {
		return "", "", "", errors.New("workflow dry-run torrent or client destination changed")
	}
	if err != nil {
		if errors.Is(err, api.ErrNoClientInjectionDestination) {
			emitWorkflowClientInjectionProgress(
				ctx,
				projection,
				api.StageStatusSkipped,
				processedAfter,
				total,
				"Dry-run client injection has no enabled destination.",
			)
			return api.StageStatusSkipped, "Client injection skipped because no enabled client destination is selected.", "", nil
		}
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection preparation failed.",
		)
		return "", "", "", err
	}
	effectReceipt, err := api.BeginWorkflowExternalEffect(ctx, api.WorkflowExternalEffect{
		Kind:                api.WorkflowExternalEffectClientInjection,
		ScopeID:             "dry-run:" + string(trackerID),
		SemanticFingerprint: effectFingerprint,
	})
	if err != nil {
		if errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
			emitWorkflowClientInjectionProgress(
				ctx,
				projection,
				api.StageStatusFailed,
				processedAfter,
				total,
				"Dry-run client injection outcome is unknown.",
			)
			return api.StageStatusFailed,
				"Client injection may have succeeded before interruption. Verify the client before retrying.",
				api.OperationFailureUnknownOutcome,
				nil
		}
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection could not start.",
		)
		return "", "", "", fmt.Errorf("workflow dry-run client injection fence: %w", err)
	}
	if effectReceipt.AlreadySucceeded {
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusCompleted,
			processedAfter,
			total,
			"Prior dry-run client injection receipt retained.",
		)
		return api.StageStatusCompleted, "Prior client injection receipt retained.", "", nil
	}
	emitWorkflowClientInjectionProgress(
		ctx,
		projection,
		api.StageStatusRunning,
		processedBefore,
		total,
		"Injecting dry-run torrent into the client.",
	)
	injectErr := clients.Inject(ctx, subject, api.TorrentResult{
		Path:                  torrentPath,
		Tracker:               string(trackerID),
		VerifyInjection:       true,
		ExpectedContentSHA256: torrentDigest,
	})
	if errors.Is(injectErr, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
		emitWorkflowClientInjectionProgress(ctx, projection, api.StageStatusFailed, processedAfter, total, "Dry-run client injection outcome is unknown.")
		return api.StageStatusFailed,
			"Client injection could not verify the required torrent trackers. Verify the client before retrying.",
			api.OperationFailureUnknownOutcome,
			nil
	}
	receiptErr := api.CompleteWorkflowExternalEffect(ctx, effectReceipt, injectErr == nil)
	if receiptErr != nil {
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection receipt could not be retained.",
		)
		return api.StageStatusFailed,
			"Client injection may have succeeded, but its terminal receipt could not be retained. Verify the client before retrying.",
			api.OperationFailureUnknownOutcome,
			nil
	}
	if injectErr != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return "", "", "", fmt.Errorf("workflow dry-run client injection: %w", contextErr)
		}
		emitWorkflowClientInjectionProgress(
			ctx,
			projection,
			api.StageStatusFailed,
			processedAfter,
			total,
			"Dry-run client injection failed.",
		)
		if errors.Is(injectErr, api.ErrClientInjectionArtifactChanged) {
			return api.StageStatusFailed, "The prepared torrent is no longer available unchanged. Prepare the tracker again.", api.OperationFailureMissingExactTorrent, nil
		}
		if errors.Is(injectErr, api.ErrLiveTestMutationDisabled) {
			return api.StageStatusFailed, "Live testing prohibits torrent-client writes.", api.OperationFailureLiveTestMutationDisabled, nil
		}
		return api.StageStatusFailed, "Client injection failed. Review client settings and retry.", api.OperationFailureDryRunClientInjection, nil
	}
	emitWorkflowClientInjectionProgress(
		ctx,
		projection,
		api.StageStatusCompleted,
		processedAfter,
		total,
		"Dry-run client injection completed.",
	)
	return api.StageStatusCompleted, "Client injection completed.", "", nil
}

func emitWorkflowClientInjectionProgress(
	ctx context.Context,
	projection api.TrackerReleaseProjection,
	status api.StageStatus,
	completed int,
	total int,
	message string,
) {
	total = max(1, total)
	api.EmitWorkflowProgress(ctx, api.WorkflowProgressUpdate{
		Phase:     "client_injection",
		ItemID:    string(projection.TrackerID),
		Kind:      "tracker",
		Label:     projection.DisplayName,
		Status:    status,
		Completed: max(0, min(completed, total)),
		Total:     total,
		Message:   message,
	})
}

func workflowClientInjectionFingerprint(
	clients api.ClientService,
	subject api.ClientSubject,
	trackerID api.TrackerID,
	torrentPath string,
	expectedTorrent api.WorkflowFingerprint,
) (api.WorkflowFingerprint, string, error) {
	destination, err := clients.InjectionDestinationFingerprint(subject, api.TorrentResult{Path: torrentPath, Tracker: string(trackerID)})
	if err != nil {
		return "", "", fmt.Errorf("workflow client injection destination: %w", err)
	}
	payload, err := os.ReadFile(strings.TrimSpace(torrentPath))
	if err != nil {
		return "", "", fmt.Errorf("workflow client injection read exact torrent: %w", err)
	}
	sum := sha256.Sum256(payload)
	torrent := hex.EncodeToString(sum[:])
	if expectedTorrent != "" && api.WorkflowFingerprint(torrent) != expectedTorrent {
		return "", "", errors.New("workflow client injection torrent no longer matches the prepared artifact")
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Tracker         api.TrackerID
		Torrent         string
		CrossSeed       bool
		Destination     api.WorkflowFingerprint
		VerifyInjection bool
	}{
		Tracker:         trackerID,
		Torrent:         torrent,
		CrossSeed:       false,
		Destination:     destination,
		VerifyInjection: true,
	})
	if err != nil {
		return "", "", fmt.Errorf("workflow client injection fingerprint: %w", err)
	}
	return fingerprint, torrent, nil
}

// retainDiagnosticOutcomes separates successful payload construction from failed live checks.
// Rebuild these outcomes from retained evidence and the current preview after every resolution.
func (e *workflowUploadExecution) retainDiagnosticOutcomes(
	tracker *api.UploadPlanTracker,
	projection api.TrackerReleaseProjection,
	preview api.TrackerDryRunEntry,
) {
	if !e.diagnostic {
		return
	}
	dupe, hasDupe := e.dupes[projection.TrackerID]
	failures := append([]api.WorkflowFailure(nil), projection.Failures...)
	failures = append(failures, dupe.Failures...)
	if !releaseworkflow.ProjectionEligibleForDownstream(projection, dupe, hasDupe) && len(failures) == 0 {
		failures = append(failures, api.WorkflowFailure{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureNoEligibleTrackers,
				Operation: api.OperationKindUploadDryRun,
				Message:   fmt.Sprintf("Normal upload remains blocked (projection=%s, duplicate=%s).", projection.Readiness, dupe.Decision),
				Recovery:  api.OperationRecoveryReviewAgain,
			},
			TrackerID: projection.TrackerID,
		})
	}
	if preview.Status == "blocked" {
		message := strings.TrimSpace(preview.Message)
		if message == "" {
			message = "Tracker payload validation blocked normal upload."
		}
		failures = append(failures, api.WorkflowFailure{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureInvalidInput,
				Operation: api.OperationKindUploadDryRun,
				Message:   message,
				Recovery:  api.OperationRecoveryEditInput,
			},
			TrackerID: projection.TrackerID,
		})
	}
	for _, failure := range failures {
		failure.Failure.Message = logging.SanitizeMessage(failure.Failure.Message)
		tracker.Failures = append(tracker.Failures, failure)
		tracker.Warnings = append(tracker.Warnings, "Diagnostic payload only: "+failure.Failure.Message)
	}
}

func (e *workflowUploadExecution) ResolveAction(
	ctx context.Context,
	trackerID api.TrackerID,
	kind api.RequiredActionKind,
	confirmed bool,
) (api.UploadPlanTracker, error) {
	if e == nil || e.plan == nil {
		return api.UploadPlanTracker{}, trackers.ErrPlanNotSubmittable
	}
	trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
	index := slices.IndexFunc(e.trackers, func(tracker api.UploadPlanTracker) bool {
		return tracker.TrackerID == trackerID
	})
	projection, hasProjection := e.projections[trackerID]
	if index < 0 || !hasProjection {
		return api.UploadPlanTracker{}, fmt.Errorf("workflow upload action: tracker %s is unavailable", trackerID)
	}
	preparation, err := e.plan.ResolveAction(ctx, string(trackerID), kind, confirmed)
	if err != nil {
		return api.UploadPlanTracker{}, fmt.Errorf("workflow upload action: %w", err)
	}
	updated := e.trackers[index]
	updated.RequiredActions = append([]api.RequiredAction(nil), preparation.Preview.RequiredActions...)
	updated.Questionnaire = sanitizeWorkflowQuestionnaire(preparation.Preview.Questionnaire)
	updated.Warnings = nil
	updated.Failures = nil
	if preparation.Failure != nil {
		updated.Endpoint = ""
		updated.Fields = nil
		updated.EditionFeatures = nil
		updated.Files = nil
		updated.Eligible = false
		updated.PreparedOperationID = ""
		updated.TorrentArtifactID = ""
		updated.TorrentFingerprint = ""
		message := strings.TrimSpace(logging.SanitizeMessage(preparation.Failure.Message))
		if message == "" {
			if preparation.Failure.Code == trackers.PreparationFailureCodeSkipped {
				message = "Tracker skipped during preparation."
			} else {
				message = "Tracker operation could not be prepared. Review prerequisites and retry."
			}
		}
		updated.Warnings = []string{message}
		if preparation.Failure.Code == trackers.PreparationFailureCodeSkipped {
			updated.Status = api.StageStatusSkipped
		} else {
			updated.Status = api.StageStatusFailed
			updated.Failures = []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureMissingPreparedTracker,
					Operation: api.OperationKindUploadDryRun,
					Message:   message,
					Recovery:  api.OperationRecoveryReprepare,
				},
				TrackerID: trackerID,
			}}
		}
	} else {
		updated.Endpoint, updated.Fields, updated.Files = sanitizeWorkflowUploadPreview(preparation.Preview)
		logWorkflowUploadPayload(ctx, updated)
		updated.EditionFeatures = slices.Clone(preparation.Preview.EditionFeatures)
		e.retainDiagnosticOutcomes(&updated, projection, preparation.Preview)
		updated.PreparedOperationID, updated.TorrentArtifactID, updated.TorrentFingerprint, err = workflowTrackerArtifactIdentity(
			trackerID,
			preparation.TorrentPath,
			e.inputFingerprint,
		)
		if contextErr := ctx.Err(); err != nil && contextErr != nil {
			return api.UploadPlanTracker{}, fmt.Errorf("workflow upload action: %w", contextErr)
		}
		if err != nil || updated.TorrentArtifactID == "" {
			markWorkflowUploadTrackerMissingExactTorrent(&updated, trackerID)
		} else {
			updated.Eligible = true
			updated.Status = api.StageStatusReady
		}
	}
	e.resolvedInjection.tracker = ""
	projectDeferredWorkflowClientInjection(&updated, e.noSeed)
	if e.injectPreparedTorrent && !e.noSeed {
		switch {
		case slices.ContainsFunc(updated.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionResolveTrackerPreparation
		}):
			updated.ClientInjectionStatus = api.StageStatusPending
			updated.ClientInjectionMessage = "Client injection is waiting for the preparation decision."
		case updated.Status == api.StageStatusReady:
			if e.clients == nil {
				return api.UploadPlanTracker{}, errors.New("workflow dry-run client service is missing")
			}
			fingerprint, _, err := workflowClientInjectionFingerprint(
				e.clients,
				e.clientSubject,
				trackerID,
				preparation.TorrentPath,
				updated.TorrentFingerprint,
			)
			switch {
			case errors.Is(err, api.ErrNoClientInjectionDestination):
				if err := e.verifyDryRunInjectionSource(ctx, &updated); err != nil {
					return api.UploadPlanTracker{}, err
				}
				if updated.Status == api.StageStatusReady {
					updated.ClientInjectionMessage = "Client injection skipped because no enabled client destination is selected."
				}
			case err != nil:
				if contextErr := ctx.Err(); contextErr != nil {
					return api.UploadPlanTracker{}, fmt.Errorf("workflow upload action: %w", contextErr)
				}
				markWorkflowUploadTrackerMissingExactTorrent(&updated, trackerID)
				projectDeferredWorkflowClientInjection(&updated, e.noSeed)
			default:
				e.resolvedInjection.tracker = trackerID
				e.resolvedInjection.path = preparation.TorrentPath
				e.resolvedInjection.effect = api.WorkflowExternalEffect{
					Kind:                api.WorkflowExternalEffectClientInjection,
					ScopeID:             "dry-run:" + string(trackerID),
					SemanticFingerprint: fingerprint,
				}
				updated.ClientInjectionStatus = api.StageStatusPending
				updated.ClientInjectionMessage = "Client injection is pending publication of the preparation decision."
			}
		}
	}
	updated.SemanticFingerprint, err = workflowUploadTrackerSemanticFingerprint(projection, updated)
	if err != nil {
		return api.UploadPlanTracker{}, fmt.Errorf("workflow upload action fingerprint %s: %w", trackerID, err)
	}
	e.trackers[index] = updated
	return updated, nil
}

// DryRunInjectionEffect returns the exact client authority captured for the resolved decision.
func (e *workflowUploadExecution) DryRunInjectionEffect(trackerID api.TrackerID) (api.WorkflowExternalEffect, bool) {
	if trackerID == "" || e.resolvedInjection.tracker != trackerID {
		return api.WorkflowExternalEffect{}, false
	}
	return e.resolvedInjection.effect, true
}

// CompleteDryRunInjection dispatches only the captured torrent and destination.
// The retained plan must still match the effect the workflow committed.
func (e *workflowUploadExecution) CompleteDryRunInjection(
	ctx context.Context,
	trackerID api.TrackerID,
	expected api.WorkflowExternalEffect,
) (api.UploadPlanTracker, error) {
	if err := ctx.Err(); err != nil {
		return api.UploadPlanTracker{}, fmt.Errorf("workflow dry-run client injection: %w", err)
	}
	effect, ok := e.DryRunInjectionEffect(trackerID)
	if !ok || effect != expected {
		return api.UploadPlanTracker{}, errors.New("workflow dry-run injection authority is stale")
	}
	index := slices.IndexFunc(e.trackers, func(tracker api.UploadPlanTracker) bool {
		return tracker.TrackerID == trackerID
	})
	projection, ok := e.projections[trackerID]
	if index < 0 || !ok {
		return api.UploadPlanTracker{}, errors.New("workflow dry-run injection tracker is unavailable")
	}
	torrentPath := e.resolvedInjection.path
	updated := e.trackers[index]
	if err := e.prepareClientInjection(ctx, &updated, projection, torrentPath, index, len(e.trackers), expected.SemanticFingerprint); err != nil {
		return api.UploadPlanTracker{}, err
	}
	fingerprint, err := workflowUploadTrackerSemanticFingerprint(projection, updated)
	if err != nil {
		return api.UploadPlanTracker{}, err
	}
	updated.SemanticFingerprint = fingerprint
	e.trackers[index] = updated
	return updated, nil
}

func (e *workflowUploadExecution) VerifyTorrentSource(ctx context.Context) error {
	if e.verifyTorrentSource == nil {
		return nil
	}
	return e.verifyTorrentSource(ctx)
}

func (e *workflowUploadExecution) Execute(
	ctx context.Context,
	trackerIDs []api.TrackerID,
) ([]api.UploadTrackerResult, error) {
	if e == nil {
		return nil, nil
	}
	if e.sourceManifest != nil {
		reporter, ok := api.WorkflowExternalEffectReporterFromContext(ctx)
		if !ok {
			return nil, errors.New("workflow submission fence reporter is required")
		}
		ctx = api.WithWorkflowExternalEffectReporter(ctx, workflowSourceEffectReporter{reporter: reporter, manifest: *e.sourceManifest})
	}
	var (
		results []trackers.RetainedTrackerResult
		err     error
	)
	if e.plan != nil {
		if len(trackerIDs) == 0 {
			results, err = e.plan.Execute(ctx)
		} else {
			selected := make([]string, 0, len(trackerIDs))
			for _, trackerID := range trackerIDs {
				selected = append(selected, string(trackerID))
			}
			results, err = e.plan.ExecuteSelected(ctx, selected)
		}
	}
	public := make([]api.UploadTrackerResult, 0, len(results))
	for _, result := range results {
		trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(result.Tracker)))
		if result.ReceiptFailure != nil {
			outcome := api.UploadTrackerResult{
				TrackerID:             trackerID,
				SubmissionStatus:      api.StageStatusUnavailable,
				ClientInjectionStatus: api.StageStatusPending,
				SubmissionReceiptID:   result.SubmissionReceiptID,
				SubmissionOperationID: result.SubmissionOperationID,
				Failures: []api.WorkflowFailure{{
					TrackerID: trackerID,
					Resource:  result.SubmissionReceiptID,
					Failure: api.OperationFailure{
						Code:      api.OperationFailureReceiptRetention,
						Operation: api.OperationKindUploadExecute,
						Message: "The submission result is known, but its local receipt could not be retained. Retry remains blocked. " + logging.SanitizeMessage(
							result.ReceiptFailure.Message,
						),
						Recovery: api.OperationRecoveryNone,
					},
				}},
			}
			switch result.SubmissionOutcome {
			case submission.Accepted:
				outcome.SubmissionStatus = api.StageStatusCompleted
				outcome.ClientInjectionStatus = api.StageStatusUnavailable
				outcome.ClientInjectionMessage = "Client injection deferred because the submission receipt could not be retained."
				if e.noSeed {
					outcome.ClientInjectionStatus = api.StageStatusSkipped
					outcome.ClientInjectionMessage = "Client injection skipped by request."
				}
				if uploaded, ok := selectWorkflowRegisteredTorrent(trackerID, result.Summary.UploadedTorrents); ok {
					outcome.RemoteID = strings.TrimSpace(uploaded.TorrentID)
					outcome.RemoteURL = sanitizeWorkflowRemoteURL(uploaded.TorrentURL)
					if torrent, available := workflowRegisteredTorrentResult(trackerID, uploaded); available {
						if e.registeredArtifacts == nil {
							e.registeredArtifacts = make(map[api.TrackerID]api.TorrentResult)
						}
						torrent.UploadAcceptedAt = result.Summary.AcceptedAt
						e.registeredArtifacts[trackerID] = torrent
					}
				}
			case submission.NotSent, submission.Rejected:
				outcome.SubmissionStatus = api.StageStatusFailed
				if result.Failure != nil && result.Failure.Code == trackers.SubmissionFailureCodeRuleExpired {
					message := strings.TrimSpace(logging.SanitizeMessage(result.Failure.Message))
					if message == "" {
						message = "Tracker upload failed. Review the tracker result and retry after correcting the failure."
					}
					outcome.Failures = append(outcome.Failures, api.WorkflowFailure{
						TrackerID: trackerID,
						Failure: api.OperationFailure{
							Code:      api.OperationFailureConfirmationRequired,
							Operation: api.OperationKindUploadExecute,
							Message:   message,
							Recovery:  api.OperationRecoveryReviewAgain,
						},
					})
				} else if result.Failure != nil {
					outcome.Failures[0].Failure.Message += " " + logging.SanitizeMessage(result.Failure.Message)
				}
			case submission.Unknown:
				outcome.Failures[0].Failure.Message = "The submission outcome and its local receipt remain unresolved. Retry remains blocked."
			}
			outcome.Status = outcome.DerivedStatus()
			public = append(public, outcome)
			continue
		}
		if result.Failure != nil {
			failureCode := api.OperationFailureInternal
			recovery := api.OperationRecoveryRetry
			message := strings.TrimSpace(logging.SanitizeMessage(result.Failure.Message))
			submissionStatus := api.StageStatusFailed
			switch {
			case result.Failure.Code == trackers.SubmissionFailureCodeRuleExpired:
				failureCode = api.OperationFailureConfirmationRequired
				recovery = api.OperationRecoveryReviewAgain
			case result.Failure.Code == "unknown_outcome":
				failureCode = api.OperationFailureUnknownOutcome
				recovery = api.OperationRecoveryNone
				if result.SubmissionReceiptID != "" && result.SubmissionOperationID != "" {
					recovery = api.OperationRecoveryConfirm
				}
				warning := "Tracker submission may have succeeded, but no terminal receipt was retained. Verify the tracker before continuing."
				if message != "" {
					warning += " Reason: " + message
				}
				message = warning
				submissionStatus = api.StageStatusUnavailable
			case message == "":
				message = "Tracker upload failed. Review the tracker result and retry after correcting the failure."
			}
			public = append(public, api.UploadTrackerResult{
				TrackerID:             trackerID,
				SubmissionReceiptID:   result.SubmissionReceiptID,
				SubmissionOperationID: result.SubmissionOperationID,
				Status:                api.StageStatusFailed,
				SubmissionStatus:      submissionStatus,
				ClientInjectionStatus: api.StageStatusPending,
				Failures: []api.WorkflowFailure{{
					Failure: api.OperationFailure{
						Code:      failureCode,
						Operation: api.OperationKindUploadExecute,
						Message:   message,
						Recovery:  recovery,
					},
					TrackerID: trackerID,
				}},
			})
			continue
		}
		outcome := api.UploadTrackerResult{
			TrackerID:             trackerID,
			SubmissionReceiptID:   result.SubmissionReceiptID,
			SubmissionOperationID: result.SubmissionOperationID,
			SubmissionStatus:      api.StageStatusCompleted,
		}
		if result.AlreadySucceeded {
			outcome.ClientInjectionStatus = api.StageStatusSkipped
			outcome.ClientInjectionMessage = "Client injection skipped because the tracker submission was already completed."
			outcome.Status = outcome.DerivedStatus()
			public = append(public, outcome)
			continue
		}
		uploaded, hasUploaded := selectWorkflowRegisteredTorrent(trackerID, result.Summary.UploadedTorrents)
		if hasUploaded {
			outcome.RemoteID = strings.TrimSpace(uploaded.TorrentID)
			outcome.RemoteURL = sanitizeWorkflowRemoteURL(uploaded.TorrentURL)
		}
		identityOnly := outcome.RemoteID != "" && strings.TrimSpace(uploaded.TorrentPath) == "" && strings.TrimSpace(uploaded.DownloadURL) == ""
		switch {
		case result.Summary.PendingPublication && (!hasUploaded || identityOnly):
			outcome.ClientInjectionStatus = api.StageStatusSkipped
			outcome.ClientInjectionMessage = "Client injection skipped while tracker publication is pending."
		case e.noSeed:
			outcome.ClientInjectionStatus = api.StageStatusSkipped
		case !hasUploaded:
			outcome = workflowClientInjectionFailure(
				trackerID,
				api.OperationFailureMissingExactTorrent,
				"Tracker upload completed, but no registered tracker artifact was returned for client injection.",
			)
		default:
			torrent, ok := workflowRegisteredTorrentResult(trackerID, uploaded)
			if !ok {
				outcome = workflowClientInjectionFailure(
					trackerID,
					api.OperationFailureMissingExactTorrent,
					"Tracker upload completed, but its registered tracker artifact is unavailable for client injection.",
				)
				outcome.RemoteID = strings.TrimSpace(uploaded.TorrentID)
				outcome.RemoteURL = sanitizeWorkflowRemoteURL(uploaded.TorrentURL)
				break
			}
			if e.registeredArtifacts == nil {
				e.registeredArtifacts = make(map[api.TrackerID]api.TorrentResult)
			}
			torrent.UploadAcceptedAt = result.Summary.AcceptedAt
			e.registeredArtifacts[trackerID] = torrent
			injected := executeWorkflowClientInjection(ctx, e.clients, e.clientSubject, trackerID, torrent)
			injected.RemoteID = strings.TrimSpace(uploaded.TorrentID)
			injected.RemoteURL = sanitizeWorkflowRemoteURL(uploaded.TorrentURL)
			outcome = injected
		}
		outcome.SubmissionReceiptID = result.SubmissionReceiptID
		outcome.SubmissionOperationID = result.SubmissionOperationID
		outcome.Status = outcome.DerivedStatus()
		public = append(public, outcome)
	}
	if !e.noSeed && e.clients != nil {
		for _, crossSeed := range e.crossSeeds {
			trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(crossSeed.Tracker)))
			injected, failureCode, failureMessage, injectErr := injectWorkflowClientWithFence(
				ctx,
				e.clients,
				e.clientSubject,
				api.TorrentResult{
					Path:      strings.TrimSpace(crossSeed.TorrentPath),
					URL:       strings.TrimSpace(crossSeed.DownloadURL),
					Tracker:   string(trackerID),
					CrossSeed: true,
				},
				"cross-seed:"+string(trackerID),
				true,
			)
			if injectErr != nil {
				return public, injectErr
			}
			outcome := api.UploadTrackerResult{
				TrackerID:              trackerID,
				SubmissionStatus:       api.StageStatusSkipped,
				ClientInjectionStatus:  api.StageStatusCompleted,
				ClientInjectionMessage: failureMessage,
				CrossSeeded:            injected,
			}
			if !injected {
				outcome.ClientInjectionStatus = api.StageStatusSkipped
			}
			if failureCode != "" {
				outcome.ClientInjectionStatus = api.StageStatusFailed
				outcome.ClientFailureCode = failureCode
				outcome.Failures = []api.WorkflowFailure{{
					Failure: api.OperationFailure{
						Code:      failureCode,
						Operation: api.OperationKindClientInjection,
						Message:   failureMessage,
						Recovery:  workflowClientFailureRecovery(failureCode),
					},
					TrackerID: trackerID,
					Resource:  "cross-seed:" + string(trackerID),
				}}
			}
			outcome.Status = outcome.DerivedStatus()
			public = append(public, outcome)
		}
	}
	if err != nil {
		return public, fmt.Errorf("workflow upload execution: %w", err)
	}
	return public, nil
}

func (e *workflowUploadExecution) RegisteredArtifactAuthority() releaseworkflow.RegisteredArtifactAuthority {
	if e == nil || len(e.registeredArtifacts) == 0 {
		return releaseworkflow.RegisteredArtifactAuthority{}
	}
	torrents := make(map[api.TrackerID]api.TorrentResult, len(e.registeredArtifacts))
	maps.Copy(torrents, e.registeredArtifacts)
	subject := e.clientSubject
	subject.FileList = append([]string(nil), e.clientSubject.FileList...)
	return releaseworkflow.RegisteredArtifactAuthority{
		ClientSubject: subject,
		Torrents:      torrents,
	}
}

func selectWorkflowRegisteredTorrent(
	trackerID api.TrackerID,
	uploadedTorrents []api.UploadedTorrent,
) (api.UploadedTorrent, bool) {
	for _, uploaded := range uploadedTorrents {
		if strings.EqualFold(strings.TrimSpace(uploaded.Tracker), string(trackerID)) {
			return uploaded, true
		}
	}
	if len(uploadedTorrents) == 1 && strings.TrimSpace(uploadedTorrents[0].Tracker) == "" {
		return uploadedTorrents[0], true
	}
	return api.UploadedTorrent{}, false
}

func workflowRegisteredTorrentResult(
	trackerID api.TrackerID,
	uploaded api.UploadedTorrent,
) (api.TorrentResult, bool) {
	torrent := api.TorrentResult{Tracker: string(trackerID)}
	if torrentPath := strings.TrimSpace(uploaded.TorrentPath); torrentPath != "" {
		if _, err := trackers.ReadRegisteredTorrent(torrentPath); err == nil {
			torrent.Path = torrentPath
			return torrent, true
		}
	}
	if downloadURL := strings.TrimSpace(uploaded.DownloadURL); downloadURL != "" {
		torrent.URL = downloadURL
		return torrent, true
	}
	return api.TorrentResult{}, false
}

func executeWorkflowClientInjection(
	ctx context.Context,
	clients api.ClientService,
	subject api.ClientSubject,
	trackerID api.TrackerID,
	torrent api.TorrentResult,
) api.UploadTrackerResult {
	if clients == nil {
		return workflowClientInjectionFailure(
			trackerID,
			api.OperationFailureClientInjection,
			"Tracker upload completed, but no client service is configured.",
		)
	}
	injected, failureCode, message, err := injectWorkflowClientWithFence(
		ctx,
		clients,
		subject,
		torrent,
		"upload:"+string(trackerID),
		false,
	)
	if err != nil {
		return workflowClientInjectionFailure(
			trackerID,
			api.OperationFailureClientInjection,
			"Tracker upload completed, but client injection could not be started.",
		)
	}
	if failureCode != "" {
		return workflowClientInjectionFailure(trackerID, failureCode, message)
	}
	outcome := api.UploadTrackerResult{
		TrackerID:              trackerID,
		SubmissionStatus:       api.StageStatusCompleted,
		ClientInjectionStatus:  api.StageStatusCompleted,
		ClientInjectionMessage: message,
		ClientInjected:         injected,
	}
	if !injected {
		outcome.ClientInjectionStatus = api.StageStatusSkipped
	}
	outcome.Status = outcome.DerivedStatus()
	return outcome
}

func workflowClientInjectionFailure(
	trackerID api.TrackerID,
	code api.OperationFailureCode,
	message string,
) api.UploadTrackerResult {
	outcome := api.UploadTrackerResult{
		TrackerID:              trackerID,
		SubmissionStatus:       api.StageStatusCompleted,
		ClientInjectionStatus:  api.StageStatusFailed,
		ClientInjectionMessage: message,
		ClientFailureCode:      code,
		Failures: []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      code,
				Operation: api.OperationKindClientInjection,
				Message:   message,
				Recovery:  workflowClientFailureRecovery(code),
			},
			TrackerID: trackerID,
			Resource:  "upload:" + string(trackerID),
		}},
	}
	outcome.Status = outcome.DerivedStatus()
	return outcome
}

func workflowClientFailureRecovery(code api.OperationFailureCode) api.OperationRecovery {
	switch code {
	case api.OperationFailureClientInjection:
		return api.OperationRecoveryRetry
	case api.OperationFailureUnknownOutcome:
		return api.OperationRecoveryConfirm
	case api.OperationFailureMissingExactTorrent, api.OperationFailureLiveTestMutationDisabled:
		return api.OperationRecoveryNone
	case api.OperationFailureInvalidInput,
		api.OperationFailureActiveInputBusy,
		api.OperationFailureInvalidSource,
		api.OperationFailureConfirmationRequired,
		api.OperationFailureStaleGeneration,
		api.OperationFailureIncompatibleGeneration,
		api.OperationFailureMissingPrerequisite,
		api.OperationFailureTrackerAuthRequired,
		api.OperationFailureTrackerAuthUnavailable,
		api.OperationFailureNoEligibleTrackers,
		api.OperationFailureStaleReview,
		api.OperationFailureStaleResult,
		api.OperationFailureMissingReview,
		api.OperationFailureMissingPreparedTracker,
		api.OperationFailureDryRunClientInjection,
		api.OperationFailureImageHostUnavailable,
		api.OperationFailureAudioAnalysis,
		api.OperationFailureHDRAnalysis,
		api.OperationFailureReceiptRetention,
		api.OperationFailureInternal,
		"":
		return api.OperationRecoveryNone
	}
	return api.OperationRecoveryNone
}

func injectWorkflowClientWithFence(
	ctx context.Context,
	clients api.ClientService,
	subject api.ClientSubject,
	torrent api.TorrentResult,
	scopeID string,
	crossSeed bool,
) (bool, api.OperationFailureCode, string, error) {
	if _, err := clients.InjectionDestinationFingerprint(subject, torrent); err != nil {
		if errors.Is(err, api.ErrNoClientInjectionDestination) {
			return false, "", "Client injection skipped because no enabled client destination is selected.", nil
		}
		return false, "", "", fmt.Errorf("workflow client injection destination: %w", err)
	}
	trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(torrent.Tracker)))
	fingerprint, err := workflowClientEffectFingerprint(trackerID, torrent, crossSeed)
	if err != nil {
		return false, "", "", err
	}
	receipt, err := api.BeginWorkflowExternalEffect(ctx, api.WorkflowExternalEffect{
		Kind:                api.WorkflowExternalEffectClientInjection,
		ScopeID:             scopeID,
		SemanticFingerprint: fingerprint,
	})
	if err != nil {
		if errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
			return false,
				api.OperationFailureUnknownOutcome,
				"Client injection may have succeeded before interruption. Verify the client before retrying.",
				nil
		}
		return false, "", "", fmt.Errorf("workflow client injection fence: %w", err)
	}
	if receipt.AlreadySucceeded {
		return true, "", "", nil
	}
	torrent.VerifyInjection = true
	injectErr := clients.Inject(ctx, subject, torrent)
	if errors.Is(injectErr, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
		return false, api.OperationFailureUnknownOutcome,
			"Client injection could not verify the required torrent trackers. Verify the client before retrying.", nil
	}
	if err := api.CompleteWorkflowExternalEffect(ctx, receipt, injectErr == nil); err != nil {
		return false,
			api.OperationFailureUnknownOutcome,
			"Client injection may have succeeded, but its terminal receipt could not be retained. Verify the client before retrying.",
			nil
	}
	if injectErr != nil {
		if errors.Is(injectErr, api.ErrLiveTestMutationDisabled) {
			return false, api.OperationFailureLiveTestMutationDisabled, "Live testing prohibits torrent-client writes.", nil
		}
		return false,
			api.OperationFailureClientInjection,
			"Exact-torrent client injection failed. Review client settings before retrying.",
			nil
	}
	return true, "", "", nil
}

func workflowClientEffectFingerprint(
	trackerID api.TrackerID,
	torrent api.TorrentResult,
	crossSeed bool,
) (api.WorkflowFingerprint, error) {
	torrentIdentity := strings.TrimSpace(torrent.URL)
	if path := strings.TrimSpace(torrent.Path); path != "" {
		payload, err := trackers.ReadRegisteredTorrent(path)
		if err != nil {
			return "", fmt.Errorf("workflow client effect read exact torrent: %w", err)
		}
		sum := sha256.Sum256(payload)
		torrentIdentity = hex.EncodeToString(sum[:])
	}
	if torrentIdentity == "" {
		return "", errors.New("workflow client effect exact torrent identity is unavailable")
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Tracker         api.TrackerID
		Torrent         string
		CrossSeed       bool
		VerifyInjection bool
	}{
		Tracker:         trackerID,
		Torrent:         torrentIdentity,
		CrossSeed:       crossSeed,
		VerifyInjection: true,
	})
	if err != nil {
		return "", fmt.Errorf("workflow client effect fingerprint: %w", err)
	}
	return fingerprint, nil
}

func (e *workflowUploadExecution) Release() error {
	if e == nil || e.plan == nil {
		return nil
	}
	if err := e.plan.Release(); err != nil {
		return fmt.Errorf("workflow upload release: %w", err)
	}
	return nil
}

func workflowUploadDescriptionGroups(
	descriptions api.DescriptionSet,
	projections []api.TrackerReleaseProjection,
) []api.DescriptionBuilderGroup {
	displayByID := make(map[api.TrackerID]string, len(projections))
	for _, projection := range projections {
		displayByID[projection.TrackerID] = string(projection.TrackerID)
	}
	groups := make([]api.DescriptionBuilderGroup, 0, len(descriptions.Descriptions))
	for _, retained := range descriptions.Descriptions {
		trackerNames := make([]string, 0, len(retained.TrackerIDs))
		for _, trackerID := range retained.TrackerIDs {
			if name := displayByID[trackerID]; name != "" {
				trackerNames = append(trackerNames, name)
			}
		}
		groups = append(groups, api.DescriptionBuilderGroup{
			GroupKey:           retained.GroupKey,
			Trackers:           trackerNames,
			Description:        retained.Source,
			DescriptionHTML:    retained.Rendered,
			RawDescription:     retained.Source,
			RawDescriptionHTML: retained.Rendered,
			HasOverride:        true,
		})
	}
	return groups
}

// workflowQuestionnaireAnswers gives the exact reviewed projection precedence over
// retained description inputs, including clearing a previously supplied value.
func workflowQuestionnaireAnswers(input map[api.TrackerID]map[string]string, projections []api.TrackerReleaseProjection) map[string]map[string]string {
	result := make(map[string]map[string]string, len(input))
	for trackerID, answers := range input {
		cloned := make(map[string]string, len(answers))
		maps.Copy(cloned, answers)
		result[string(trackerID)] = cloned
	}
	for _, projection := range projections {
		if projection.QuestionnaireAnswers != nil {
			result[string(projection.TrackerID)] = maps.Clone(projection.QuestionnaireAnswers)
		}
	}

	return result
}

func applyWorkflowCrossSeeds(subject *api.UploadSubject, evidence workflowDupePrivateEvidence, dupes api.DupeAssessment) {
	if subject == nil || evidence.Assessment == nil {
		return
	}
	duplicateSubject := api.DuplicateSubject{}
	evidence.Assessment.Apply(&duplicateSubject)
	accepted := make(map[api.TrackerID]struct{}, len(dupes.Results))
	for _, result := range dupes.Results {
		if result.Decision == api.DupeDecisionAccepted {
			accepted[result.TrackerID] = struct{}{}
		}
	}
	for _, torrent := range duplicateSubject.CrossSeedTorrents {
		trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(torrent.Tracker)))
		if _, ok := accepted[trackerID]; ok {
			subject.CrossSeedTorrents = append(subject.CrossSeedTorrents, torrent)
		}
	}
}

func sanitizeWorkflowUploadPreview(preview api.TrackerDryRunEntry) (string, []api.UploadPlanField, []api.UploadPlanFile) {
	endpoint := sanitizeWorkflowRemoteURL(preview.Endpoint)
	keys := make([]string, 0, len(preview.Payload))
	for key := range preview.Payload {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	fields := make([]api.UploadPlanField, 0, len(keys))
	for _, key := range keys {
		// Encoded attachment bytes can contain announce credentials.
		value := "[attachment]"
		if !slices.ContainsFunc(preview.Files, func(file api.TrackerDryRunFile) bool {
			return strings.TrimSpace(file.Field) == key
		}) {
			value = sanitizeWorkflowFieldValue(key, preview.Payload[key])
		}
		fields = append(fields, api.UploadPlanField{Key: key, Value: value})
	}
	files := make([]api.UploadPlanFile, 0, len(preview.Files))
	for _, file := range preview.Files {
		files = append(files, api.UploadPlanFile{Field: strings.TrimSpace(file.Field), Present: file.Present})
	}
	slices.SortFunc(files, func(left api.UploadPlanFile, right api.UploadPlanFile) int {
		return strings.Compare(left.Field, right.Field)
	})
	return endpoint, fields, files
}

func logWorkflowUploadPayload(ctx context.Context, tracker api.UploadPlanTracker) {
	if len(tracker.Fields) == 0 && len(tracker.Files) == 0 {
		return
	}
	fields := make(map[string]string, len(tracker.Fields))
	for _, field := range tracker.Fields {
		fields[field.Key] = field.Value
	}
	files := make(map[string]bool, len(tracker.Files))
	for _, file := range tracker.Files {
		files[file.Field] = file.Present
	}
	payload, err := json.Marshal(struct {
		Fields map[string]string `json:"fields"`
		Files  map[string]bool   `json:"files"`
	}{Fields: fields, Files: files}, json.Deterministic(true))
	if err == nil {
		logging.FromContext(ctx, nil).Tracef("workflow: dry-run tracker payload tracker=%s payload=%s", tracker.TrackerID, payload)
	}
}

func sanitizeWorkflowQuestionnaire(questionnaire *api.TrackerQuestionnaire) []api.TrackerQuestionnaireRequirement {
	fields := trackers.ProjectQuestionnaire(questionnaire)
	for index := range fields {
		field := &fields[index]
		// Editable defaults must remain exact. Withhold secret-bearing values
		// instead of returning a truncated URL or a redaction marker as an answer.
		safe := sanitizeWorkflowFieldValue(field.Key, field.Value)
		if safe == "[redacted]" || safe == "[private path]" || strings.Contains(redaction.RedactValue(field.Value, nil), "[REDACTED]") {
			field.Value = ""
		}
	}
	return fields
}

func sanitizeWorkflowFieldValue(key string, value string) string {
	normalizedKey := strings.ToLower(strings.TrimSpace(key))
	for _, marker := range []string{"password", "passkey", "api_key", "apikey", "api_token", "token", "cookie", "auth", "secret"} {
		if strings.Contains(normalizedKey, marker) {
			return "[redacted]"
		}
	}
	trimmed := strings.TrimSpace(value)
	if parsed, err := url.Parse(trimmed); err == nil && parsed.IsAbs() && (parsed.Scheme == "http" || parsed.Scheme == "https") {
		parsed.RawQuery = ""
		parsed.Fragment = ""
		parsed.User = nil
		return parsed.String()
	}
	if filepath.IsAbs(trimmed) || strings.Contains(trimmed, ":\\") {
		return "[private path]"
	}
	return value
}

func sanitizeWorkflowRemoteURL(value string) string {
	return redaction.TrackerPageURL(value)
}
