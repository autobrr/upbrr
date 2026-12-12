// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestModuleThreadsEvaluationClockAcrossProjectionApprovalDryRunExecuteAndRetry(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}

	var projectedTimes []time.Time
	var executedTimes []time.Time
	var buildTimes []time.Time
	failFirstExecute := true

	projector := trackerProjectionBuilderFunc(func(
		ctx context.Context,
		_ api.ReleaseSnapshot,
		_ api.UploadSubject,
		trackerIDs []api.TrackerID,
		_ map[api.TrackerID]api.TrackerProjectionInstructions,
		_ map[api.TrackerID]api.WorkflowFingerprint,
		executionMode api.WorkflowExecutionMode,
	) (
		api.TrackerCatalogSnapshot,
		api.TrackerRuntimeSnapshot,
		api.TrackerSelection,
		api.TrackerReleaseProjectionSet,
		error,
	) {
		projectedTimes = append(projectedTimes, api.EvaluationTimeFromContext(ctx))
		projections := make([]api.TrackerReleaseProjection, 0, len(trackerIDs))
		for _, trackerID := range trackerIDs {
			projections = append(projections, testProjection(t, trackerID, "Example.Show.S01E03."+string(trackerID)+"-GRP"))
		}
		return testCatalog(t), testRuntime(t), api.TrackerSelection{TrackerIDs: trackerIDs}, api.TrackerReleaseProjectionSet{
			InputFingerprint:  testFingerprint(t, "season-clock-proj-input"),
			PolicyFingerprint: testFingerprint(t, "season-clock-proj-policy"),
			ExecutionMode:     api.NormalizeWorkflowExecutionMode(executionMode),
			Projections:       projections,
			Status:            api.StageStatusReady,
		}, nil
	})

	dupeBuilder := dupeAssessmentBuilderFunc(func(
		_ context.Context,
		_ api.DuplicateSubject,
		projections api.TrackerReleaseProjectionSet,
		_ api.TrackerPreflightAssessment,
		now time.Time,
		_ bool,
	) (api.DupeAssessment, any, error) {
		results := make([]api.TrackerDupeAssessment, 0, len(projections.Projections))
		for _, projection := range projections.Projections {
			fp, err := api.CanonicalWorkflowFingerprint(projection)
			if err != nil {
				return api.DupeAssessment{}, nil, fmt.Errorf("fingerprint dupe projection: %w", err)
			}
			results = append(results, api.TrackerDupeAssessment{
				TrackerID:             projection.TrackerID,
				UploadReleaseName:     projection.UploadReleaseName,
				ProjectionFingerprint: fp,
				CriteriaFingerprint:   projection.CriteriaFingerprint,
				Criteria:              projection.DuplicateCriteria,
				Decision:              api.DupeDecisionNoMatch,
				Status:                api.StageStatusCompleted,
				CheckedAt:             now,
				FreshUntil:            now.Add(time.Hour),
			})
		}
		return api.DupeAssessment{
			InputFingerprint: testFingerprint(t, "season-clock-dupes"),
			Results:          results,
			ExpiresAt:        now.Add(time.Hour),
		}, struct{}{}, nil
	})

	mediaBuilder := mediaArtifactBuilderFunc(func(
		_ context.Context,
		_ api.ReleaseRef,
		projections api.TrackerReleaseProjectionSet,
		_ api.MediaCaptureInstructions,
		_ time.Time,
	) (api.MediaArtifactSet, any, error) {
		requirements, err := mediaRequirementsFingerprint(projections.Projections)
		if err != nil {
			return api.MediaArtifactSet{}, nil, err
		}
		return api.MediaArtifactSet{
			CaptureFingerprint:      testFingerprint(t, "season-clock-media"),
			RequirementsFingerprint: requirements,
			Artifacts: []api.MediaArtifact{{
				ID:       "artifact-1",
				Kind:     api.MediaArtifactScreenshot,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
			}},
			Status: api.StageStatusCompleted,
		}, struct{}{}, nil
	})

	uploadPlans := &uploadPlanBuilderStub{
		buildFn: func(
			ctx context.Context,
			projections api.TrackerReleaseProjectionSet,
			dupes api.DupeAssessment,
			media api.MediaArtifactSet,
			descriptions api.DescriptionSet,
			options UploadPlanBuildOptions,
			now time.Time,
		) (api.UploadPlan, RetainedUploadExecution, error) {
			buildTimes = append(buildTimes, api.EvaluationTimeFromContext(ctx))
			inputFP, err := api.CanonicalWorkflowFingerprint(options.AuthorityFingerprint)
			if err != nil {
				return api.UploadPlan{}, nil, fmt.Errorf("fingerprint upload plan: %w", err)
			}
			trackers := make([]api.UploadPlanTracker, 0, len(projections.Projections))
			for _, p := range projections.Projections {
				if len(options.TrackerIDs) > 0 && !uploadTrackerSelected(p.TrackerID, options.TrackerIDs) {
					continue
				}
				tr := api.UploadPlanTracker{
					TrackerID:             p.TrackerID,
					DisplayName:           p.DisplayName,
					UploadReleaseName:     p.UploadReleaseName,
					PreparedOperationID:   api.PublicResourceID("op-" + string(p.TrackerID)),
					TorrentArtifactID:     api.PublicResourceID("art-" + string(p.TrackerID)),
					TorrentFingerprint:    testFingerprint(t, string(p.TrackerID)+"-torrent"),
					SemanticFingerprint:   testFingerprint(t, string(p.TrackerID)+"-semantic"),
					Eligible:              true,
					Status:                api.StageStatusReady,
					ClientInjectionStatus: api.StageStatusSkipped,
				}
				if p.TrackerID == "ALPHA" && !now.Before(cutoff) {
					tr.Eligible = false
					tr.Status = api.StageStatusFailed
					tr.Failures = []api.WorkflowFailure{{
						TrackerID: p.TrackerID,
						Failure: api.OperationFailure{
							Code:      api.OperationFailureConfirmationRequired,
							Operation: api.OperationKindUploadDryRun,
							Message:   "Individual episode upload is ineligible after the 2-hour post-finale window.",
							Recovery:  api.OperationRecoveryReviewAgain,
						},
					}}
				}
				trackers = append(trackers, tr)
			}
			plan := api.UploadPlan{
				InputFingerprint: inputFP,
				ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision},
				Dupes:            api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
				Media:            &api.MediaArtifactSetRef{ID: media.ID, Revision: media.Revision},
				Descriptions:     &api.DescriptionSetRef{ID: descriptions.ID, Revision: descriptions.Revision},
				Trackers:         trackers,
				ExpiresAt:        now.Add(15 * time.Minute),
			}
			exec := &clockCheckingExecution{
				onExecute: func(execCtx context.Context, ids []api.TrackerID) ([]api.UploadTrackerResult, error) {
					evalNow := api.EvaluationTimeFromContext(execCtx)
					executedTimes = append(executedTimes, evalNow)
					results := make([]api.UploadTrackerResult, 0, len(ids))
					for _, id := range ids {
						switch {
						case id == "ALPHA" && !evalNow.Before(cutoff):
							results = append(results, api.UploadTrackerResult{
								TrackerID:        id,
								Status:           api.StageStatusFailed,
								SubmissionStatus: api.StageStatusFailed,
								Failures: []api.WorkflowFailure{{
									TrackerID: id,
									Failure: api.OperationFailure{
										Code:      api.OperationFailureConfirmationRequired,
										Operation: api.OperationKindUploadExecute,
										Message:   "Individual episode upload is ineligible after the 2-hour post-finale window.",
										Recovery:  api.OperationRecoveryReviewAgain,
									},
								}},
							})
						case id == "ALPHA" && failFirstExecute:
							failFirstExecute = false
							results = append(results, api.UploadTrackerResult{
								TrackerID:        id,
								Status:           api.StageStatusFailed,
								SubmissionStatus: api.StageStatusFailed,
								Failures: []api.WorkflowFailure{{
									TrackerID: id,
									Failure: api.OperationFailure{
										Code:      api.OperationFailureInternal,
										Operation: api.OperationKindUploadExecute,
										Message:   "transient network error",
										Recovery:  api.OperationRecoveryRetry,
									},
								}},
							})
						default:
							results = append(results, api.UploadTrackerResult{
								TrackerID:             id,
								Status:                api.StageStatusCompleted,
								SubmissionStatus:      api.StageStatusCompleted,
								ClientInjectionStatus: api.StageStatusSkipped,
							})
						}
					}
					return results, nil
				},
			}
			return plan, exec, nil
		},
	}

	module, _ := newTestModule(
		t,
		testPreparer(),
		WithClock(clock),
		WithTrackerProjectionBuilder(projector),
		WithTrackerPreflightBuilder(readyPreflightBuilder(t)),
		WithDupeAssessmentBuilder(dupeBuilder),
		WithMediaArtifactBuilder(mediaBuilder),
		WithDescriptionBuilder(&descriptionBuilderFake{testing: t}),
		WithUploadPlanBuilder(uploadPlans),
	)

	// Project, preflight, dupe check, media, descriptions, dry-run, and first execute before cutoff.
	result := executeCommand(t, module, CreateWorkflowCommand{WorkflowID: "wf-season-clock"})
	result = executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		Input:            api.PrepareInput{SourcePath: "C:\\releases\\Example.Show.S01E03.1080p-GRP.mkv"},
	})
	result = executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})
	if len(projectedTimes) != 1 || !projectedTimes[0].Equal(clock.now) {
		t.Fatalf("projection evaluation times = %v, want [%s]", projectedTimes, clock.now)
	}
	result = executeCommand(t, module, PreflightTrackersCommand{WorkflowID: result.Workflow.ID, ExpectedRevision: result.Workflow.Revision})
	result = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: result.Workflow.ID, ExpectedRevision: result.Workflow.Revision})
	result = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	result = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	result = executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		NoSeed:           true,
	})

	// First execute before cutoff: ALPHA fails transiently, BETA succeeds.
	executed := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		NoSeed:           true,
	})
	if len(executedTimes) != 1 || !executedTimes[0].Equal(clock.now) {
		t.Fatalf("execute evaluation times = %v, want [%s]", executedTimes, clock.now)
	}

	// Advance clock past the 2-hour cutoff, then retry failed ALPHA upload.
	clock.now = cutoff.Add(5 * time.Minute)
	retried := executeCommand(t, module, RetryFailedUploadsCommand{
		WorkflowID:       executed.Workflow.ID,
		ExpectedRevision: executed.Workflow.Revision,
		NoSeed:           true,
		Retry: api.FailedTrackerRetryRef{
			Result:     *executed.Workflow.UploadResult,
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
	})
	if len(buildTimes) < 2 || !buildTimes[len(buildTimes)-1].Equal(clock.now) {
		t.Fatalf("retry build times = %v, want last=%s", buildTimes, clock.now)
	}
	if retried.UploadResult == nil {
		t.Fatal("expected upload result after retry")
	}
	alphaIdx := -1
	for i, r := range retried.UploadResult.Results {
		if r.TrackerID == "ALPHA" {
			alphaIdx = i
			break
		}
	}
	if alphaIdx < 0 || retried.UploadResult.Results[alphaIdx].SubmissionStatus != api.StageStatusFailed ||
		len(retried.UploadResult.Results[alphaIdx].Failures) == 0 ||
		retried.UploadResult.Results[alphaIdx].Failures[0].Failure.Code != api.OperationFailureConfirmationRequired {
		t.Fatalf("expired retry result = %#v", retried.UploadResult.Results)
	}
}

func TestValidateUploadExecutionSurfacesRuleExpiryFailure(t *testing.T) {
	t.Parallel()

	_, err := validateUploadExecutionTrackerIDs([]api.UploadPlanTracker{{
		TrackerID: "BLU",
		Eligible:  false,
		Status:    api.StageStatusFailed,
		Failures: []api.WorkflowFailure{{
			TrackerID: "BLU",
			Failure: api.OperationFailure{
				Code:      api.OperationFailureConfirmationRequired,
				Operation: api.OperationKindUploadDryRun,
				Message:   "Individual episode upload is ineligible after the 2-hour post-finale window.",
				Recovery:  api.OperationRecoveryReviewAgain,
			},
		}},
	}}, nil)
	if !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("error = %v, want ErrInvalidTransition", err)
	}
	opErr, ok := errors.AsType[*api.OperationError](err)
	if !ok || opErr.Failure().Code != api.OperationFailureConfirmationRequired || opErr.Failure().Recovery != api.OperationRecoveryReviewAgain {
		t.Fatalf("expected OperationFailureConfirmationRequired, got %#v", err)
	}
}

func TestDuplicateWaiverDoesNotConferSeasonRuleAuthorization(t *testing.T) {
	t.Parallel()

	// Unwaived season_episode_ineligible keeps UploadReady=false / Readiness=blocked,
	// so ignoring a duplicate finding cannot make the tracker eligible for upload.
	blockedProjection := api.TrackerReleaseProjection{
		TrackerID:               "BLU",
		Readiness:               api.ReadinessStatusBlocked,
		UploadReady:             false,
		WaivableRuleFingerprint: testFingerprint(t, "season-episode-ineligible"),
		PolicyDecisions: []api.TrackerPolicyDecision{{
			Code:           "season_episode_ineligible",
			Decision:       "authorization_required",
			Blocking:       true,
			Disposition:    api.RuleDispositionWaivable,
			EvidenceStatus: api.MetadataEvidenceStatusComplete,
			Message:        "Individual episode upload is ineligible after the 2-hour post-finale window.",
		}},
	}
	ignoredDupe := api.TrackerDupeAssessment{
		TrackerID: "BLU",
		Status:    api.StageStatusCompleted,
		Decision:  api.DupeDecisionIgnored,
	}
	eligibility, reason := ProjectionDownstreamEligibility(blockedProjection, ignoredDupe, true)
	if eligibility != api.UploadEligibilitySkipped || reason != api.UploadSkipReasonNotReady {
		t.Fatalf("eligibility=%s reason=%s, want skipped/not_ready", eligibility, reason)
	}

	// Conversely, an authorized rule projection is still blocked by an existing same-season pack duplicate.
	readyProjection := blockedProjection
	readyProjection.Readiness = api.ReadinessStatusReady
	readyProjection.UploadReady = true
	readyProjection.RuleAuthorizationFingerprint = readyProjection.WaivableRuleFingerprint
	acceptedPackDupe := api.TrackerDupeAssessment{
		TrackerID: "BLU",
		Status:    api.StageStatusCompleted,
		Decision:  api.DupeDecisionAccepted,
	}
	eligibility, reason = ProjectionDownstreamEligibility(readyProjection, acceptedPackDupe, true)
	if eligibility != api.UploadEligibilitySkipped || reason != api.UploadSkipReasonDuplicateFound {
		t.Fatalf("existing pack eligibility=%s reason=%s, want skipped/duplicate_found", eligibility, reason)
	}
}

type uploadPlanBuilderStub struct {
	buildFn func(
		ctx context.Context,
		projections api.TrackerReleaseProjectionSet,
		dupes api.DupeAssessment,
		media api.MediaArtifactSet,
		descriptions api.DescriptionSet,
		options UploadPlanBuildOptions,
		now time.Time,
	) (api.UploadPlan, RetainedUploadExecution, error)
}

func (s *uploadPlanBuilderStub) Fingerprint(
	_ context.Context,
	_ api.TrackerReleaseProjectionSet,
	_ api.DupeAssessment,
	_ api.MediaArtifactSet,
	_ api.DescriptionSet,
	options UploadPlanBuildOptions,
) (api.WorkflowFingerprint, error) {
	fp, err := api.CanonicalWorkflowFingerprint(options.AuthorityFingerprint)
	if err != nil {
		return "", fmt.Errorf("fingerprint upload plan authority: %w", err)
	}
	return fp, nil
}

func (s *uploadPlanBuilderStub) Build(
	ctx context.Context,
	projections api.TrackerReleaseProjectionSet,
	dupes api.DupeAssessment,
	_ any,
	media api.MediaArtifactSet,
	_ any,
	descriptions api.DescriptionSet,
	_ any,
	options UploadPlanBuildOptions,
	now time.Time,
) (api.UploadPlan, RetainedUploadExecution, error) {
	return s.buildFn(ctx, projections, dupes, media, descriptions, options, now)
}

func (*uploadPlanBuilderStub) RetryClientInjections(context.Context, RegisteredArtifactAuthority, []api.TrackerID) ([]api.UploadTrackerResult, error) {
	return nil, nil
}

type clockCheckingExecution struct {
	onExecute func(context.Context, []api.TrackerID) ([]api.UploadTrackerResult, error)
}

func (e *clockCheckingExecution) Execute(ctx context.Context, trackerIDs []api.TrackerID) ([]api.UploadTrackerResult, error) {
	return e.onExecute(ctx, trackerIDs)
}

func (*clockCheckingExecution) ResolveAction(context.Context, api.TrackerID, api.RequiredActionKind, bool) (api.UploadPlanTracker, error) {
	return api.UploadPlanTracker{}, ErrInvalidTransition
}

func (*clockCheckingExecution) RegisteredArtifactAuthority() RegisteredArtifactAuthority {
	return RegisteredArtifactAuthority{}
}

func (*clockCheckingExecution) Release() error { return nil }
