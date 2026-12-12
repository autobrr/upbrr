// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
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
	var clientRetries int
	failFirstExecute := true
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")
	betaTorrentPath := filepath.Join(t.TempDir(), "Example.Show.S01E03.BETA.torrent")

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

	dupeBuilder := seasonEligibilityDupeBuilder(t)
	mediaBuilder := seasonEligibilityMediaBuilder(t)

	uploadPlans := &uploadPlanBuilderStub{
		retryClientFn: func(_ context.Context, authority RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
			clientRetries++
			results := make([]api.UploadTrackerResult, 0, len(targets))
			for _, id := range targets {
				if _, ok := authority.Torrents[id]; !ok {
					return nil, fmt.Errorf("missing retained registered torrent for %s", id)
				}
				results = append(results, api.UploadTrackerResult{
					TrackerID:             id,
					Status:                api.StageStatusCompleted,
					SubmissionStatus:      api.StageStatusCompleted,
					ClientInjectionStatus: api.StageStatusCompleted,
					ClientInjected:        true,
				})
			}
			return results, nil
		},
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
			var exec *clockCheckingExecution
			exec = &clockCheckingExecution{
				authority: RegisteredArtifactAuthority{
					ClientSubject: api.ClientSubject{SourcePath: sourcePath},
				},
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
						case id == "BETA":
							exec.authority.Torrents = map[api.TrackerID]api.TorrentResult{id: {Tracker: string(id), Path: betaTorrentPath}}
							results = append(results, api.UploadTrackerResult{
								TrackerID:              id,
								Status:                 api.StageStatusPartial,
								SubmissionStatus:       api.StageStatusCompleted,
								ClientInjectionStatus:  api.StageStatusFailed,
								ClientFailureCode:      api.OperationFailureClientInjection,
								ClientInjectionMessage: "client offline",
								Failures: []api.WorkflowFailure{{
									TrackerID: id,
									Failure: api.OperationFailure{
										Code:      api.OperationFailureClientInjection,
										Operation: api.OperationKindClientInjection,
										Message:   "client offline",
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
		Input:            api.PrepareInput{SourcePath: sourcePath},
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
	})

	// First execute before cutoff: ALPHA fails transiently, BETA uploads with failed client injection.
	executed := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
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
	if retried.Projections == nil || retried.Projections.Status != api.StageStatusStale {
		t.Fatalf("expired retry did not mark projections stale: %#v", retried.Projections)
	}

	// Expired submission retry must still require a fresh projection.
	if _, err := module.Execute(t.Context(), testOwnerID, RetryFailedUploadsCommand{
		WorkflowID:       retried.Workflow.ID,
		ExpectedRevision: retried.Workflow.Revision,
		NoSeed:           true,
		Retry: api.FailedTrackerRetryRef{
			Result:     *retried.Workflow.UploadResult,
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
	}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("retrying expired ALPHA without reprojection err = %v, want ErrInvalidTransition", err)
	}

	// Already-accepted BETA must still recover its retained torrent via client-only retry without resubmitting.
	buildsBeforeClientRetry := len(buildTimes)
	executesBeforeClientRetry := len(executedTimes)
	injected := executeCommand(t, module, RetryClientInjectionsCommand{
		WorkflowID:       retried.Workflow.ID,
		ExpectedRevision: retried.Workflow.Revision,
		Retry: api.ClientInjectionRetryRef{
			Result:     *retried.Workflow.UploadResult,
			TrackerIDs: []api.TrackerID{"BETA"},
		},
	})
	if clientRetries != 1 || len(buildTimes) != buildsBeforeClientRetry || len(executedTimes) != executesBeforeClientRetry {
		t.Fatalf("client retry mutated upload builds/executes: retries=%d builds=%d->%d executes=%d->%d",
			clientRetries, buildsBeforeClientRetry, len(buildTimes), executesBeforeClientRetry, len(executedTimes))
	}
	betaIdx := slices.IndexFunc(injected.UploadResult.Results, func(r api.UploadTrackerResult) bool { return r.TrackerID == "BETA" })
	if betaIdx < 0 || injected.UploadResult.Results[betaIdx].ClientInjectionStatus != api.StageStatusCompleted ||
		!injected.UploadResult.Results[betaIdx].ClientInjected {
		t.Fatalf("BETA client injection retry result = %#v", injected.UploadResult.Results)
	}
	if injected.Projections == nil || injected.Projections.Status != api.StageStatusStale {
		t.Fatalf("projections after BETA client retry = %#v, want stale for ALPHA waiver recovery", injected.Projections)
	}
	current, err := module.Current(t.Context(), testOwnerID, injected.Workflow.ID)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	cmd, _ := module.planContinuationCommand(api.ContinueReleaseWorkflowRequest{
		Goal: api.WorkflowGoalTrackersProjected,
		Intent: api.WorkflowIntent{
			Preparation: &api.PrepareInput{SourcePath: sourcePath},
			TrackerIDs:  []api.TrackerID{"ALPHA", "BETA"},
		},
	}, current, clock.now, 0)
	if _, ok := cmd.(ProjectTrackersCommand); !ok {
		t.Fatalf("unchanged-input continuation after BETA client retry planned %T, want ProjectTrackersCommand", cmd)
	}
}

func TestExpiredRuleReviewMarksProjectionStaleForUnchangedInputWaiverRecovery(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
	waiverFP := testFingerprint(t, "season-episode-ineligible-waiver")

	projector := trackerProjectionBuilderFunc(func(
		ctx context.Context,
		_ api.ReleaseSnapshot,
		_ api.UploadSubject,
		trackerIDs []api.TrackerID,
		_ map[api.TrackerID]api.TrackerProjectionInstructions,
		authorizations map[api.TrackerID]api.WorkflowFingerprint,
		executionMode api.WorkflowExecutionMode,
	) (
		api.TrackerCatalogSnapshot,
		api.TrackerRuntimeSnapshot,
		api.TrackerSelection,
		api.TrackerReleaseProjectionSet,
		error,
	) {
		evalNow := api.EvaluationTimeFromContext(ctx)
		projections := make([]api.TrackerReleaseProjection, 0, len(trackerIDs))
		var actions []api.RequiredAction
		status := api.StageStatusReady
		for _, trackerID := range trackerIDs {
			proj := testProjection(t, trackerID, "Example.Show.S01E03."+string(trackerID)+"-GRP")
			if trackerID == "ALPHA" && !evalNow.Before(cutoff) {
				proj.WaivableRuleFingerprint = waiverFP
				action := api.RequiredAction{
					Kind:      api.RequiredActionAuthorizeRules,
					TrackerID: trackerID,
					Prompt:    "Individual episode upload is ineligible after the 2-hour post-finale window.",
				}
				if authorizations[trackerID] == waiverFP {
					proj.RuleAuthorizationFingerprint = waiverFP
					proj.PolicyDecisions = []api.TrackerPolicyDecision{{
						Code:           "season_episode_ineligible",
						Decision:       "authorized",
						Blocking:       false,
						Disposition:    api.RuleDispositionWaivable,
						EvidenceStatus: api.MetadataEvidenceStatusComplete,
						Message:        "Individual episode upload is ineligible after the 2-hour post-finale window.",
					}}
					action.Status = api.RequiredActionStatusResolved
				} else {
					proj.Readiness = api.ReadinessStatusBlocked
					proj.DupeReady = false
					proj.UploadReady = false
					proj.PolicyDecisions = []api.TrackerPolicyDecision{{
						Code:           "season_episode_ineligible",
						Decision:       "authorization_required",
						Blocking:       true,
						Disposition:    api.RuleDispositionWaivable,
						EvidenceStatus: api.MetadataEvidenceStatusComplete,
						Message:        "Individual episode upload is ineligible after the 2-hour post-finale window.",
					}}
					action.Status = api.RequiredActionStatusPending
					actions = append(actions, action)
					status = api.StageStatusBlocked
				}
				proj.RequiredActions = []api.RequiredAction{action}
			}
			projections = append(projections, proj)
		}
		return testCatalog(t), testRuntime(t), api.TrackerSelection{TrackerIDs: trackerIDs}, api.TrackerReleaseProjectionSet{
			InputFingerprint:  testFingerprint(t, "season-recover-proj-input"),
			PolicyFingerprint: testFingerprint(t, "season-recover-proj-policy"),
			ExecutionMode:     api.NormalizeWorkflowExecutionMode(executionMode),
			Projections:       projections,
			RequiredActions:   actions,
			Status:            status,
		}, nil
	})

	dupeBuilder := seasonEligibilityDupeBuilder(t)
	mediaBuilder := seasonEligibilityMediaBuilder(t)

	uploadPlans := &uploadPlanBuilderStub{
		buildFn: func(
			_ context.Context,
			projections api.TrackerReleaseProjectionSet,
			dupes api.DupeAssessment,
			media api.MediaArtifactSet,
			descriptions api.DescriptionSet,
			options UploadPlanBuildOptions,
			now time.Time,
		) (api.UploadPlan, RetainedUploadExecution, error) {
			inputFP, err := api.CanonicalWorkflowFingerprint(options.AuthorityFingerprint)
			if err != nil {
				return api.UploadPlan{}, nil, fmt.Errorf("fingerprint upload plan: %w", err)
			}
			trackers := make([]api.UploadPlanTracker, 0, len(projections.Projections))
			for _, p := range projections.Projections {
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
				if p.TrackerID == "ALPHA" && !now.Before(cutoff) && p.RuleAuthorizationFingerprint != waiverFP {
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
			return api.UploadPlan{
					InputFingerprint: inputFP,
					ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision},
					Dupes:            api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
					Media:            &api.MediaArtifactSetRef{ID: media.ID, Revision: media.Revision},
					Descriptions:     &api.DescriptionSetRef{ID: descriptions.ID, Revision: descriptions.Revision},
					Trackers:         trackers,
					ExpiresAt:        now.Add(15 * time.Minute),
				}, &clockCheckingExecution{
					onExecute: func(_ context.Context, ids []api.TrackerID) ([]api.UploadTrackerResult, error) {
						results := make([]api.UploadTrackerResult, 0, len(ids))
						for _, id := range ids {
							results = append(results, api.UploadTrackerResult{
								TrackerID:             id,
								Status:                api.StageStatusCompleted,
								SubmissionStatus:      api.StageStatusCompleted,
								ClientInjectionStatus: api.StageStatusSkipped,
							})
						}
						return results, nil
					},
				}, nil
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

	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")
	result := executeCommand(t, module, CreateWorkflowCommand{WorkflowID: "wf-season-recovery"})
	result = executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		Input:            api.PrepareInput{SourcePath: sourcePath},
	})
	result = executeCommand(t, module, EvaluateInputReadinessCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA"},
	})
	result = executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA"},
	})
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

	// Cutoff passes after grace-period projection; upload review fails with rule_expired
	// and marks the affected projection stale.
	clock.now = cutoff.Add(5 * time.Minute)
	reviewed := executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       result.Workflow.ID,
		ExpectedRevision: result.Workflow.Revision,
		ReviewOnly:       true,
		NoSeed:           true,
	})
	if reviewed.Projections == nil || reviewed.Projections.Status != api.StageStatusStale ||
		len(reviewed.Projections.Projections) != 1 || reviewed.Projections.Projections[0].Readiness != api.ReadinessStatusStale {
		t.Fatalf("expected stale projection after rule expiry, got %#v", reviewed.Projections)
	}

	current, err := module.Current(t.Context(), testOwnerID, reviewed.Workflow.ID)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	// Both refreshing tracker questions and rerunning duplicate checks with unchanged inputs
	// must schedule a fresh tracker projection instead of reusing the grace-period projection.
	unchangedIntent := api.WorkflowIntent{
		Preparation: &api.PrepareInput{SourcePath: sourcePath},
		TrackerIDs:  []api.TrackerID{"ALPHA"},
	}
	for _, goal := range []api.WorkflowGoal{api.WorkflowGoalTrackersProjected, api.WorkflowGoalDuplicatesDecided} {
		req := api.ContinueReleaseWorkflowRequest{Goal: goal, Intent: unchangedIntent}
		if continuationGoalReached(current, req) {
			t.Fatalf("goal %s unexpectedly satisfied by stale expired projection", goal)
		}
		cmd, _ := module.planContinuationCommand(req, current, clock.now, 0)
		if _, ok := cmd.(ProjectTrackersCommand); !ok {
			t.Fatalf("goal %s planned %T, want ProjectTrackersCommand", goal, cmd)
		}
	}

	// Continue with unchanged inputs rebuilds projections and surfaces an authorize_rules waiver.
	continued, err := module.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
		Authority:      &api.WorkflowAuthority{WorkflowID: current.Workflow.ID, ExpectedRevision: current.Workflow.Revision},
		Goal:           api.WorkflowGoalTrackersProjected,
		IdempotencyKey: "recover-unchanged-inputs",
		Intent:         unchangedIntent,
	})
	if err != nil {
		t.Fatalf("Continue after rule expiry: %v", err)
	}
	if continued.Operation != nil {
		op := waitForWorkflowOperation(t, module, continued.Workflow.ID, continued.Operation.ID, func(op api.WorkflowOperationStatus) bool {
			return isTerminalProgressStatus(op.Status)
		})
		if op.Status == api.StageStatusFailed {
			t.Fatalf("reproject operation failed: %#v", op)
		}
		continued, err = module.Current(t.Context(), testOwnerID, continued.Workflow.ID)
		if err != nil {
			t.Fatalf("Current after reproject: %v", err)
		}
	}
	actionIdx := slices.IndexFunc(continued.Workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionAuthorizeRules && action.TrackerID == "ALPHA" && action.Status == api.RequiredActionStatusPending
	})
	if actionIdx < 0 {
		t.Fatalf("expected pending authorize_rules action after unchanged-input reprojection, got actions=%#v projections=%#v op=%#v", continued.Workflow.RequiredActions, continued.Projections, continued.Operation)
	}

	// Waiving the newly surfaced rule restores readiness and allows dry-run and upload to succeed.
	confirmed := true
	waived := executeCommand(t, module, ResolveActionCommand{
		WorkflowID:       continued.Workflow.ID,
		ExpectedRevision: continued.Workflow.Revision,
		Answer: api.RequiredActionAnswer{
			ActionID:         continued.Workflow.RequiredActions[actionIdx].ID,
			WorkflowRevision: continued.Workflow.Revision,
			Confirmed:        &confirmed,
		},
	})
	if waived.Projections == nil || len(waived.Projections.Projections) != 1 ||
		waived.Projections.Projections[0].RuleAuthorizationFingerprint != waiverFP ||
		waived.Projections.Projections[0].Readiness != api.ReadinessStatusReady {
		t.Fatalf("waived projection = %#v", waived.Projections)
	}
	waived = executeCommand(t, module, PreflightTrackersCommand{WorkflowID: waived.Workflow.ID, ExpectedRevision: waived.Workflow.Revision})
	waived = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: waived.Workflow.ID, ExpectedRevision: waived.Workflow.Revision})
	waived = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       waived.Workflow.ID,
		ExpectedRevision: waived.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	waived = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       waived.Workflow.ID,
		ExpectedRevision: waived.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	waived = executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       waived.Workflow.ID,
		ExpectedRevision: waived.Workflow.Revision,
		NoSeed:           true,
	})
	uploaded := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       waived.Workflow.ID,
		ExpectedRevision: waived.Workflow.Revision,
		NoSeed:           true,
	})
	if uploaded.UploadResult == nil || uploaded.UploadResult.Status != api.StageStatusCompleted {
		t.Fatalf("waived upload result = %#v", uploaded.UploadResult)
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
	retryClientFn func(context.Context, RegisteredArtifactAuthority, []api.TrackerID) ([]api.UploadTrackerResult, error)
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

func (s *uploadPlanBuilderStub) RetryClientInjections(ctx context.Context, authority RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
	if s.retryClientFn != nil {
		return s.retryClientFn(ctx, authority, targets)
	}
	return nil, nil
}

type clockCheckingExecution struct {
	onExecute func(context.Context, []api.TrackerID) ([]api.UploadTrackerResult, error)
	authority RegisteredArtifactAuthority
}

func (e *clockCheckingExecution) Execute(ctx context.Context, trackerIDs []api.TrackerID) ([]api.UploadTrackerResult, error) {
	return e.onExecute(ctx, trackerIDs)
}

func (*clockCheckingExecution) ResolveAction(context.Context, api.TrackerID, api.RequiredActionKind, bool) (api.UploadPlanTracker, error) {
	return api.UploadPlanTracker{}, ErrInvalidTransition
}

func (e *clockCheckingExecution) RegisteredArtifactAuthority() RegisteredArtifactAuthority {
	return e.authority
}

func (*clockCheckingExecution) Release() error { return nil }

func seasonEligibilityDupeBuilder(t *testing.T) DupeAssessmentBuilder {
	t.Helper()
	return dupeAssessmentBuilderFunc(func(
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
}

func seasonEligibilityMediaBuilder(t *testing.T) MediaArtifactBuilder {
	t.Helper()
	return mediaArtifactBuilderFunc(func(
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
}
