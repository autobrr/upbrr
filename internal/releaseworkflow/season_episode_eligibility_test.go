// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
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
				torrent, ok := authority.Torrents[id]
				if !ok {
					return nil, fmt.Errorf("missing retained registered torrent for %s", id)
				}
				if id == "BETA" && torrent.Path != betaTorrentPath {
					return nil, fmt.Errorf("retained registered torrent path for %s = %q, want %q", id, torrent.Path, betaTorrentPath)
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

func approveGatedTrackers(t *testing.T, module *Module, current CommandResult, trackerIDs []api.TrackerID) CommandResult {
	t.Helper()
	actionIdx := slices.IndexFunc(current.Continuation.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionApproveTrackers && action.Status == api.RequiredActionStatusPending
	})
	if actionIdx < 0 {
		t.Fatalf("expected pending approve_trackers action, got %#v", current.Continuation.RequiredActions)
	}
	return executeCommand(t, module, ApproveTrackersCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Approval: api.TrackerApproval{
			ActionID:         current.Continuation.RequiredActions[actionIdx].ID,
			Dupes:            *current.Workflow.Dupes,
			InputFingerprint: current.Dupes.InputFingerprint,
			TrackerIDs:       trackerIDs,
		},
	})
}

func TestGatedUploadExpiryPreservesApprovalUnrelatedRetryAndClientRecoveryAfterReprojection(t *testing.T) {
	t.Parallel()
	t.Run("reconcile before waiver", func(t *testing.T) {
		t.Parallel()
		testGatedUploadExpiryClientRecovery(t, false, false)
	})
	t.Run("reconcile before reprojection", func(t *testing.T) {
		t.Parallel()
		testGatedUploadExpiryClientRecovery(t, false, true)
	})
	t.Run("waiver and restart before reconcile then new source generation", func(t *testing.T) {
		t.Parallel()
		testGatedUploadExpiryClientRecovery(t, true, false)
	})
}

func testGatedUploadExpiryClientRecovery(t *testing.T, waiveAndReset, reconcileFirst bool) {
	t.Helper()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
	waiverFP := testFingerprint(t, "gated-season-waiver")

	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")
	betaTorrentPath := filepath.Join(t.TempDir(), "Example.Show.S01E03.BETA.torrent")

	var generation api.PreparedGeneration = 1
	preparer := testPreparer()
	basePrepare := preparer.PrepareFunc
	preparer.PrepareFunc = func(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
		res, err := basePrepare(ctx, input)
		if err != nil {
			return res, err
		}
		res.Release.Generation = generation
		return res, nil
	}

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
			if trackerID == "ALPHA" && !evalNow.Before(cutoff) && authorizations[trackerID] != waiverFP {
				proj.WaivableRuleFingerprint = waiverFP
				proj.Readiness = api.ReadinessStatusBlocked
				proj.DupeReady, proj.UploadReady = false, false
				proj.PolicyDecisions = []api.TrackerPolicyDecision{{
					Code:           "season_episode_ineligible",
					Decision:       "authorization_required",
					Blocking:       true,
					Disposition:    api.RuleDispositionWaivable,
					EvidenceStatus: api.MetadataEvidenceStatusComplete,
					Message:        "Individual episode upload is ineligible after the 2-hour post-finale window.",
				}}
				action := api.RequiredAction{
					Kind:      api.RequiredActionAuthorizeRules,
					TrackerID: trackerID,
					Status:    api.RequiredActionStatusPending,
					Prompt:    "Individual episode upload is ineligible after the 2-hour post-finale window.",
				}
				proj.RequiredActions = []api.RequiredAction{action}
				actions = append(actions, action)
				status = api.StageStatusBlocked
			}
			projections = append(projections, proj)
		}
		return testCatalog(t), testRuntime(t), api.TrackerSelection{TrackerIDs: trackerIDs}, api.TrackerReleaseProjectionSet{
			InputFingerprint:  testFingerprint(t, "gated-season-proj-input"),
			PolicyFingerprint: testFingerprint(t, "gated-season-proj-policy"),
			ExecutionMode:     api.NormalizeWorkflowExecutionMode(executionMode),
			Projections:       projections,
			RequiredActions:   actions,
			Status:            status,
		}, nil
	})

	failFirstTL := true
	var clientRetries int
	var executeCalls int
	uploadPlans := &uploadPlanBuilderStub{
		retryClientFn: func(ctx context.Context, authority RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
			clientRetries++
			results := make([]api.UploadTrackerResult, 0, len(targets))
			for _, id := range targets {
				torrent, ok := authority.Torrents[id]
				if !ok || torrent.Path != betaTorrentPath {
					return nil, fmt.Errorf("registered torrent for %s = %#v, want path %q", id, torrent, betaTorrentPath)
				}
				receipt, err := api.BeginWorkflowExternalEffect(ctx, api.WorkflowExternalEffect{
					Kind:                api.WorkflowExternalEffectClientInjection,
					ScopeID:             "upload:" + string(id),
					SemanticFingerprint: testFingerprint(t, string(id)+"-client"),
				})
				if err != nil {
					return nil, fmt.Errorf("begin client injection: %w", err)
				}
				if clientRetries == 1 {
					// Leave the durable effect open, as an inconclusive client check does.
					results = append(results, api.UploadTrackerResult{
						TrackerID:              id,
						Status:                 api.StageStatusPartial,
						SubmissionStatus:       api.StageStatusCompleted,
						ClientInjectionStatus:  api.StageStatusFailed,
						ClientFailureCode:      api.OperationFailureUnknownOutcome,
						ClientInjectionMessage: "verify the client",
						Failures: []api.WorkflowFailure{{
							TrackerID: id,
							Resource:  "upload:" + string(id),
							Failure: api.OperationFailure{
								Code:      api.OperationFailureUnknownOutcome,
								Operation: api.OperationKindClientInjection,
								Message:   "verify the client",
								Recovery:  api.OperationRecoveryConfirm,
							},
						}},
					})
					continue
				}
				if err := api.CompleteWorkflowExternalEffect(ctx, receipt, true); err != nil {
					return nil, fmt.Errorf("complete client injection: %w", err)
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
				if len(options.TrackerIDs) > 0 && !uploadTrackerSelected(p.TrackerID, options.TrackerIDs) {
					continue
				}
				trackers = append(trackers, api.UploadPlanTracker{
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
				})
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
				authority: RegisteredArtifactAuthority{ClientSubject: api.ClientSubject{SourcePath: sourcePath}},
				onExecute: func(_ context.Context, ids []api.TrackerID) ([]api.UploadTrackerResult, error) {
					executeCalls++
					results := make([]api.UploadTrackerResult, 0, len(ids))
					for _, id := range ids {
						switch id {
						case "ALPHA":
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
						case "BETA":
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
						case "TL":
							if failFirstTL {
								failFirstTL = false
								results = append(results, api.UploadTrackerResult{
									TrackerID:        id,
									Status:           api.StageStatusFailed,
									SubmissionStatus: api.StageStatusFailed,
									Failures: []api.WorkflowFailure{{
										TrackerID: id,
										Failure: api.OperationFailure{
											Code:      api.OperationFailureInternal,
											Operation: api.OperationKindUploadExecute,
											Message:   "transient 502",
											Recovery:  api.OperationRecoveryRetry,
										},
									}},
								})
							} else {
								results = append(results, api.UploadTrackerResult{
									TrackerID:             id,
									Status:                api.StageStatusCompleted,
									SubmissionStatus:      api.StageStatusCompleted,
									ClientInjectionStatus: api.StageStatusSkipped,
								})
							}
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
		preparer,
		WithClock(clock),
		WithTrackerProjectionBuilder(projector),
		WithTrackerPreflightBuilder(readyPreflightBuilder(t)),
		WithDupeAssessmentBuilder(seasonEligibilityDupeBuilder(t)),
		WithMediaArtifactBuilder(seasonEligibilityMediaBuilder(t)),
		WithDescriptionBuilder(&descriptionBuilderFake{testing: t}),
		WithUploadPlanBuilder(uploadPlans),
	)

	// Gated workflow: post-dupe approval selects ALPHA, BETA, TL.
	res := executeCommand(t, module, CreateWorkflowCommand{
		WorkflowID:          "wf-gated-expiry",
		TrackerDecisionMode: TrackerDecisionModePostDupeGate,
	})
	res = executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Input:            api.PrepareInput{SourcePath: sourcePath},
	})
	res = executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA", "TL"},
	})
	res = executeCommand(t, module, PreflightTrackersCommand{WorkflowID: res.Workflow.ID, ExpectedRevision: res.Workflow.Revision})
	res = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: res.Workflow.ID, ExpectedRevision: res.Workflow.Revision})
	current, err := module.Current(t.Context(), testOwnerID, res.Workflow.ID)
	if err != nil {
		t.Fatalf("Current before approval: %v", err)
	}
	res = approveGatedTrackers(t, module, current, []api.TrackerID{"ALPHA", "BETA", "TL"})
	res = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	res = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	res = executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
	})

	// Cutoff passes before execute: ALPHA expires, BETA succeeds with failed client injection, TL fails transiently.
	// Gated approval + preflight lineage must stay valid so BETA's accepted submission is saved durably.
	clock.now = cutoff.Add(2 * time.Minute)
	executed := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
	})
	if executed.UploadResult == nil || executed.Workflow.TrackerApproval == nil || executed.Workflow.TrackerPreflight == nil {
		t.Fatalf("expected valid approval+preflight+upload lineage, got workflow=%#v", executed.Workflow)
	}
	if executed.Projections == nil || executed.Projections.Status != api.StageStatusStale {
		t.Fatalf("expected stale projection for ALPHA, got %#v", executed.Projections)
	}

	// Expired ALPHA must stay blocked from direct submission retry.
	if _, err := module.Execute(t.Context(), testOwnerID, RetryFailedUploadsCommand{
		WorkflowID:       executed.Workflow.ID,
		ExpectedRevision: executed.Workflow.Revision,
		NoSeed:           true,
		Retry: api.FailedTrackerRetryRef{
			Result:     *executed.Workflow.UploadResult,
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
	}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("retrying expired ALPHA err = %v, want ErrInvalidTransition", err)
	}

	// Unchanged failed tracker TL must remain retryable under the preserved gated approval authority.
	retriedTL := executeCommand(t, module, RetryFailedUploadsCommand{
		WorkflowID:       executed.Workflow.ID,
		ExpectedRevision: executed.Workflow.Revision,
		NoSeed:           true,
		Retry: api.FailedTrackerRetryRef{
			Result:     *executed.Workflow.UploadResult,
			TrackerIDs: []api.TrackerID{"TL"},
		},
	})
	tlIdx := slices.IndexFunc(retriedTL.UploadResult.Results, func(r api.UploadTrackerResult) bool { return r.TrackerID == "TL" })
	if tlIdx < 0 || retriedTL.UploadResult.Results[tlIdx].SubmissionStatus != api.StageStatusCompleted {
		t.Fatalf("TL retry result = %#v", retriedTL.UploadResult.Results)
	}
	if retriedTL.Projections == nil || retriedTL.Projections.Status != api.StageStatusStale {
		t.Fatalf("projections after TL retry = %#v, want stale for ALPHA", retriedTL.Projections)
	}
	retryBeta := func(workflow api.ReleaseWorkflow, result api.UploadResultRef, key string) RetryClientInjectionsCommand {
		return RetryClientInjectionsCommand{
			WorkflowID:       workflow.ID,
			ExpectedRevision: workflow.Revision,
			IdempotencyKey:   key,
			Retry:            api.ClientInjectionRetryRef{Result: result, TrackerIDs: []api.TrackerID{"BETA"}},
		}
	}
	// The HTTP route only has the accepted operation and Current to learn the outcome from.
	startRetry := func(command RetryClientInjectionsCommand) (api.WorkflowOperationStatus, CommandResult) {
		t.Helper()
		started, err := module.Start(t.Context(), testOwnerID, command)
		if err != nil {
			t.Fatalf("start client retry: %v", err)
		}
		operation := waitForWorkflowOperation(t, module, command.WorkflowID, started.ID, func(status api.WorkflowOperationStatus) bool {
			return isTerminalProgressStatus(status.Status)
		})
		readback, err := module.Current(t.Context(), testOwnerID, command.WorkflowID)
		if err != nil {
			t.Fatalf("Current after client retry: %v", err)
		}
		if operation.Result == nil || operation.Result.Kind != api.WorkflowOperationResultUpload ||
			readback.Operation == nil || readback.Operation.Status != operation.Status || readback.Operation.Result == nil ||
			*readback.Operation.Result != *operation.Result {
			t.Fatalf("client retry readback operation=%#v current=%#v", operation, readback.Operation)
		}
		return operation, readback
	}
	beforeReprojection := retriedTL.Workflow
	if reconcileFirst {
		_, unknown := startRetry(retryBeta(beforeReprojection, *beforeReprojection.UploadResult, "beta-unknown"))
		reconcile := pendingAction(unknown.Workflow, api.RequiredActionReconcileSubmission, "BETA")
		if reconcile == nil {
			t.Fatalf("inconclusive BETA retry offered no reconciliation: %#v", unknown.Workflow)
		}
		executeCommand(t, module, ResolveActionCommand{
			WorkflowID:       unknown.Workflow.ID,
			ExpectedRevision: unknown.Workflow.Revision,
			Answer: api.RequiredActionAnswer{
				ActionID:         reconcile.ID,
				WorkflowRevision: unknown.Workflow.Revision,
				SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
			},
		})
		current, err = module.Current(t.Context(), testOwnerID, unknown.Workflow.ID)
		if err != nil {
			t.Fatal(err)
		}
		assessment := findGoalAvailability(t, projectWorkflowContinuation(current).AvailableGoals, api.WorkflowGoalTrackersAssessed)
		if current.Workflow.Status != api.WorkflowStatusActive || !assessment.Available {
			t.Fatalf("workflow after BETA reconciliation = (%s, assessment %#v), want active with assessment available", current.Workflow.Status, assessment)
		}
		beforeReprojection = current.Workflow
	}
	retainedUploadRef := *beforeReprojection.UploadResult

	// Reprojecting ALPHA in the same generation clears downstream refs and surfaces its waiver.
	reprojected := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       beforeReprojection.ID,
		ExpectedRevision: beforeReprojection.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA", "TL"},
	})
	if reprojected.Workflow.UploadResult != nil || reprojected.Workflow.Status != api.WorkflowStatusBlocked {
		t.Fatalf("expected blocked reprojected workflow awaiting ALPHA waiver, got %#v", reprojected.Workflow)
	}
	if pendingAction(reprojected.Workflow, api.RequiredActionAuthorizeRules, "ALPHA") == nil {
		t.Fatalf("expected ALPHA authorize_rules action after reprojection, got %#v", reprojected.Workflow.RequiredActions)
	}
	if reconcileFirst {
		executes := executeCalls
		retried := executeCommand(t, module, retryBeta(reprojected.Workflow, retainedUploadRef, "beta-confirmed"))
		if clientRetries != 2 || executeCalls != executes || len(retried.UploadResult.Results) != 1 ||
			!retried.UploadResult.Results[0].ClientInjected ||
			pendingAction(retried.Workflow, api.RequiredActionAuthorizeRules, "ALPHA") == nil {
			t.Fatalf("BETA client retry after reprojection = %#v", retried)
		}
		return
	}

	// BETA's client-only retry must not resubmit, and an inconclusive outcome must stay
	// visible and reconcilable beside ALPHA's waiver.
	executesBeforeClientRetry := executeCalls
	operation, current := startRetry(retryBeta(reprojected.Workflow, retainedUploadRef, "beta-unknown"))
	if operation.Status != api.StageStatusPartial || len(operation.Failures) != 1 ||
		operation.Failures[0].TrackerID != "BETA" || operation.Failures[0].Failure.Code != api.OperationFailureUnknownOutcome {
		t.Fatalf("inconclusive client retry operation = %#v", operation)
	}
	waiver := pendingAction(current.Workflow, api.RequiredActionAuthorizeRules, "ALPHA")
	if current.Workflow.Status != api.WorkflowStatusBlocked || current.Workflow.UploadResult != nil || waiver == nil ||
		pendingAction(current.Workflow, api.RequiredActionReconcileSubmission, "BETA") == nil {
		t.Fatalf("workflow after inconclusive client retry = %#v", current.Workflow)
	}

	if waiveAndReset {
		confirmed := true
		executeCommand(t, module, ResolveActionCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Answer: api.RequiredActionAnswer{
				ActionID:         waiver.ID,
				WorkflowRevision: current.Workflow.Revision,
				Confirmed:        &confirmed,
			},
		})
		state, err := module.repository.Load(t.Context(), testOwnerID, current.Workflow.ID)
		if err != nil {
			t.Fatal(err)
		}
		state.ProcessEpoch = "previous-process"
		if err := module.recoverAfterRestart(t.Context(), testOwnerID, &state); err != nil {
			t.Fatalf("recover after restart: %v", err)
		}
		current, err = module.Current(t.Context(), testOwnerID, current.Workflow.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	reconcile := pendingAction(current.Workflow, api.RequiredActionReconcileSubmission, "BETA")
	if reconcile == nil {
		t.Fatalf("BETA reconciliation was lost: %#v", current.Workflow)
	}
	if len(current.ClientRetryResults) != 0 {
		t.Fatalf("unresolved client injection is retryable: %#v", current.ClientRetryResults)
	}
	answer := api.RequiredActionAnswer{
		ActionID:         reconcile.ID,
		WorkflowRevision: current.Workflow.Revision,
		SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
	}
	// Both public paths drop the command result, so only the readback can supply the retry reference.
	var reconciled CommandResult
	if waiveAndReset {
		executeCommand(t, module, ResolveActionCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Answer:           answer,
		})
		reconciled, err = module.Current(t.Context(), testOwnerID, current.Workflow.ID)
	} else {
		reconciled, err = module.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
			Authority:      &api.WorkflowAuthority{WorkflowID: current.Workflow.ID, ExpectedRevision: current.Workflow.Revision},
			Goal:           api.WorkflowGoalUploaded,
			Intent:         api.WorkflowIntent{Interaction: api.InteractionModeInteractive},
			Answers:        []api.RequiredActionAnswer{answer},
			IdempotencyKey: "reconcile-beta",
		})
	}
	if err != nil {
		t.Fatalf("reconcile client retry: %v", err)
	}
	if len(reconciled.ClientRetryResults) != 1 || len(reconciled.ClientRetryResults[0].Results) != 1 ||
		reconciled.ClientRetryResults[0].Results[0].TrackerID != "BETA" ||
		!reconciled.ClientRetryResults[0].Results[0].ClientInjectionRetryable() ||
		reconciled.UploadResult != nil || reconciled.Workflow.UploadResult != nil ||
		pendingAction(reconciled.Workflow, api.RequiredActionReconcileSubmission, "BETA") != nil ||
		(pendingAction(reconciled.Workflow, api.RequiredActionAuthorizeRules, "ALPHA") == nil) != waiveAndReset {
		t.Fatalf("reconciled client retry = %#v", reconciled)
	}
	retryResult := reconciled.ClientRetryResults[0]
	reconciledRef := api.UploadResultRef{ID: retryResult.ID, Revision: retryResult.Revision}

	if waiveAndReset {
		// The reference is still retryable, so only the new source generation can reject it.
		generation = 2
		reset := executeCommand(t, module, ResetReleaseCommand{
			WorkflowID:       reconciled.Workflow.ID,
			ExpectedRevision: reconciled.Workflow.Revision,
			Input:            api.PrepareInput{SourcePath: sourcePath, Force: true},
		})
		if _, err := module.Execute(t.Context(), testOwnerID, retryBeta(reset.Workflow, reconciledRef, "")); !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("client retry across source generation change err = %v, want ErrInvalidTransition", err)
		}
		afterReset, err := module.Current(t.Context(), testOwnerID, reset.Workflow.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(afterReset.ClientRetryResults) != 0 {
			t.Fatalf("client retry crossed source generations: %#v", afterReset.ClientRetryResults)
		}
		if clientRetries != 1 {
			t.Fatalf("client retries after source generation change = %d, want 1", clientRetries)
		}
		return
	}

	clock.now = clock.now.Add(time.Second) // Current reports the most recently started operation.
	operation, current = startRetry(retryBeta(reconciled.Workflow, reconciledRef, "beta-confirmed"))
	if operation.Status != api.StageStatusCompleted || len(operation.Failures) != 0 ||
		clientRetries != 2 || executeCalls != executesBeforeClientRetry {
		t.Fatalf("confirmed client retry retries=%d executes=%d->%d operation=%#v", clientRetries, executesBeforeClientRetry, executeCalls, operation)
	}
	if current.Workflow.Status != api.WorkflowStatusBlocked || current.Workflow.UploadResult != nil || len(current.ClientRetryResults) != 0 ||
		pendingAction(current.Workflow, api.RequiredActionAuthorizeRules, "ALPHA") == nil {
		t.Fatalf("client retry clobbered ALPHA recovery state: %#v", current.Workflow)
	}
	// Replaying the superseded UploadResult ref for BETA must be rejected.
	if _, err := module.Execute(t.Context(), testOwnerID, retryBeta(current.Workflow, reconciledRef, "")); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("replaying superseded client retry ref err = %v, want ErrInvalidTransition", err)
	}
}

func requireUploadPlanBuilderStub(t *testing.T, module *Module) *uploadPlanBuilderStub {
	t.Helper()
	stub, ok := module.uploadPlanBuilder.(*uploadPlanBuilderStub)
	if !ok {
		t.Fatalf("uploadPlanBuilder = %T, want *uploadPlanBuilderStub", module.uploadPlanBuilder)
	}
	return stub
}

func clientFailedResult(trackerID api.TrackerID, message string) api.UploadTrackerResult {
	return api.UploadTrackerResult{
		TrackerID:              trackerID,
		Status:                 api.StageStatusPartial,
		SubmissionStatus:       api.StageStatusCompleted,
		ClientInjectionStatus:  api.StageStatusFailed,
		ClientFailureCode:      api.OperationFailureClientInjection,
		ClientInjectionMessage: message,
		Failures: []api.WorkflowFailure{{
			TrackerID: trackerID,
			Failure: api.OperationFailure{
				Code:      api.OperationFailureClientInjection,
				Operation: api.OperationKindClientInjection,
				Message:   message,
				Recovery:  api.OperationRecoveryRetry,
			},
		}},
	}
}

func pendingAction(workflow api.ReleaseWorkflow, kind api.RequiredActionKind, trackerID api.TrackerID) *api.RequiredAction {
	for _, action := range workflow.RequiredActions {
		if action.Kind == kind && action.TrackerID == trackerID && action.Status == api.RequiredActionStatusPending {
			return &action
		}
	}
	return nil
}

func TestUnresolvedDryRunInjectionStaysActionableUntilReconciled(t *testing.T) {
	t.Parallel()

	cutoff := time.Date(2026, 5, 20, 3, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		expired bool
		upload  bool
	}{
		{name: "expired dry run then reprojection", expired: true},
		{name: "unexpired dry run then newer review"},
		{name: "unexpired dry run then sibling upload", upload: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			clock := &mutableClock{now: cutoff.Add(-10 * time.Minute)}
			module, res := newSeasonEligibilityReadyWorkflow(
				t,
				"wf-dry-run-reconcile",
				clock,
				cutoff,
				filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv"),
				[]api.TrackerID{"ALPHA", "BETA"},
				func(context.Context, []api.TrackerID) ([]api.UploadTrackerResult, error) {
					return []api.UploadTrackerResult{{
						TrackerID:             "ALPHA",
						Status:                api.StageStatusCompleted,
						SubmissionStatus:      api.StageStatusCompleted,
						ClientInjectionStatus: api.StageStatusSkipped,
					}}, nil
				},
			)
			builder := requireUploadPlanBuilderStub(t, module)
			build := builder.buildFn
			builder.buildFn = func(
				ctx context.Context,
				projections api.TrackerReleaseProjectionSet,
				dupes api.DupeAssessment,
				media api.MediaArtifactSet,
				descriptions api.DescriptionSet,
				options UploadPlanBuildOptions,
				now time.Time,
			) (api.UploadPlan, RetainedUploadExecution, error) {
				plan, exec, err := build(ctx, projections, dupes, media, descriptions, options, now)
				for i := range plan.Trackers {
					if plan.Trackers[i].TrackerID == "BETA" && !options.NoSeed {
						plan.Trackers[i].ClientInjectionStatus = api.StageStatusFailed
						plan.Trackers[i].ClientFailureCode = api.OperationFailureUnknownOutcome
						plan.Trackers[i].Eligible = false
						plan.Trackers[i].Status = api.StageStatusFailed
						plan.Trackers[i].Failures = []api.WorkflowFailure{{
							TrackerID: "BETA",
							Resource:  "dry-run:BETA",
							Failure: api.OperationFailure{
								Code:      api.OperationFailureUnknownOutcome,
								Operation: api.OperationKindClientInjection,
								Message:   "Client injection could not be verified.",
								Recovery:  api.OperationRecoveryConfirm,
							},
						}}
					}
				}
				return plan, exec, err
			}
			effect, _, err := module.durability.BeginEffect(t.Context(), api.ReleaseWorkflowEffectRecord{
				OwnerID:             testOwnerID,
				WorkflowID:          res.Workflow.ID,
				OperationID:         "op-dry-run-beta",
				EffectID:            "eff-dry-run-beta",
				Kind:                string(api.WorkflowExternalEffectClientInjection),
				ScopeID:             "dry-run:BETA",
				SemanticFingerprint: testFingerprint(t, "dry-run-beta"),
				Status:              api.WorkflowEffectStatusStarted,
				StartedAt:           clock.now,
				UpdatedAt:           clock.now,
			})
			if err != nil {
				t.Fatalf("BeginEffect: %v", err)
			}
			if err := module.durability.MarkOperationEffectsUnknown(t.Context(), testOwnerID, res.Workflow.ID, effect.OperationID, clock.now); err != nil {
				t.Fatalf("MarkOperationEffectsUnknown: %v", err)
			}
			if tc.expired {
				clock.now = cutoff.Add(5 * time.Minute)
			}
			res = executeCommand(t, module, DryRunUploadsCommand{WorkflowID: res.Workflow.ID, ExpectedRevision: res.Workflow.Revision})
			reproject := func() {
				t.Helper()
				res = executeCommand(t, module, ProjectTrackersCommand{
					WorkflowID:       res.Workflow.ID,
					ExpectedRevision: res.Workflow.Revision,
					TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
				})
			}
			switch {
			case tc.expired:
				reproject()
			case tc.upload:
				res = executeCommand(t, module, ExecuteUploadsCommand{
					WorkflowID:       res.Workflow.ID,
					ExpectedRevision: res.Workflow.Revision,
					TrackerIDs:       []api.TrackerID{"ALPHA"},
				})
			default:
				res = executeCommand(t, module, DryRunUploadsCommand{
					WorkflowID:       res.Workflow.ID,
					ExpectedRevision: res.Workflow.Revision,
					ReviewOnly:       true,
					NoSeed:           true,
				})
			}
			review := res.Workflow.DryRun
			upload := res.Workflow.UploadResult
			reconcile := pendingAction(res.Workflow, api.RequiredActionReconcileSubmission, "BETA")
			if reconcile == nil || res.Workflow.Status != api.WorkflowStatusBlocked || (review == nil) != tc.expired || (upload != nil) != tc.upload {
				t.Fatalf("workflow = (%s, review %#v, upload %#v, actions %#v), want blocked on BETA reconciliation", res.Workflow.Status, review, upload, res.Workflow.RequiredActions)
			}

			res = executeCommand(t, module, ResolveActionCommand{
				WorkflowID:       res.Workflow.ID,
				ExpectedRevision: res.Workflow.Revision,
				Answer: api.RequiredActionAnswer{
					ActionID:         reconcile.ID,
					WorkflowRevision: res.Workflow.Revision,
					SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
				},
			})
			if review != nil && (res.Workflow.DryRun == nil || *res.Workflow.DryRun != *review) {
				t.Fatalf("review after reconciliation = %#v, want %#v", res.Workflow.DryRun, review)
			}
			if upload != nil && (res.Workflow.UploadResult == nil || *res.Workflow.UploadResult != *upload || res.Workflow.Status != api.WorkflowStatusCompleted) {
				t.Fatalf("workflow after reconciliation = (%s, upload %#v), want completed with %#v", res.Workflow.Status, res.Workflow.UploadResult, upload)
			}
			latest, err := module.durability.LoadLatestEffect(t.Context(), testOwnerID, res.Workflow.ID, api.WorkflowExternalEffectClientInjection, "dry-run:BETA", "")
			if err != nil || latest.Status != api.WorkflowEffectStatusFailed {
				t.Fatalf("BETA receipt after resolve = (%s, %v), want failed", latest.Status, err)
			}
			reproject()
			if action := pendingAction(res.Workflow, api.RequiredActionReconcileSubmission, "BETA"); action != nil {
				t.Fatalf("resolved BETA reconciliation was re-added: %#v", action)
			}
		})
	}
}

func TestMixedUploadReportsAndRetriesTrackerPreparationFailure(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 8, 12, 0, 0, 0, time.UTC)
	var submissions [][]api.TrackerID
	module, res := newSeasonEligibilityReadyWorkflow(
		t, "wf-retry-preparation", &mutableClock{now: now}, now.Add(time.Hour),
		filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv"),
		[]api.TrackerID{"ALPHA", "BETA", "GAMMA"},
		func(_ context.Context, ids []api.TrackerID) ([]api.UploadTrackerResult, error) {
			submissions = append(submissions, slices.Clone(ids))
			return []api.UploadTrackerResult{{
				TrackerID:             ids[0],
				Status:                api.StageStatusCompleted,
				SubmissionStatus:      api.StageStatusCompleted,
				ClientInjectionStatus: api.StageStatusSkipped,
			}}, nil
		},
	)
	failure := api.WorkflowFailure{TrackerID: "BETA", Failure: api.OperationFailure{
		Code:      api.OperationFailureMissingExactTorrent,
		Operation: api.OperationKindUploadDryRun,
		Message:   "No exact prepared tracker torrent is available.",
		Recovery:  api.OperationRecoveryReprepare,
	}}
	prepareBeta := false
	builder := requireUploadPlanBuilderStub(t, module)
	build := builder.buildFn
	builder.buildFn = func(ctx context.Context, projections api.TrackerReleaseProjectionSet, dupes api.DupeAssessment,
		media api.MediaArtifactSet, descriptions api.DescriptionSet, options UploadPlanBuildOptions, now time.Time,
	) (api.UploadPlan, RetainedUploadExecution, error) {
		plan, execution, err := build(ctx, projections, dupes, media, descriptions, options, now)
		for i := range plan.Trackers {
			tracker := &plan.Trackers[i]
			if tracker.TrackerID == "BETA" && !prepareBeta {
				tracker.Eligible, tracker.Status = false, api.StageStatusFailed
				tracker.TorrentArtifactID, tracker.TorrentFingerprint = "", ""
				tracker.Failures = []api.WorkflowFailure{failure}
			}
			if tracker.TrackerID == "GAMMA" && options.DryRun {
				tracker.Eligible, tracker.Status = false, api.StageStatusFailed
				tracker.ClientInjectionStatus = api.StageStatusFailed
				tracker.ClientFailureCode = api.OperationFailureDryRunClientInjection
				tracker.ClientInjectionMessage = "Client injection failed. Review client settings and retry."
				tracker.Failures = []api.WorkflowFailure{{TrackerID: tracker.TrackerID, Failure: api.OperationFailure{
					Code:      tracker.ClientFailureCode,
					Operation: api.OperationKindUploadDryRun,
					Message:   tracker.ClientInjectionMessage,
					Recovery:  api.OperationRecoveryRetry,
				}}}
			}
		}
		return plan, execution, err
	}
	res = executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
	})
	res = executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		NoSeed:           true,
	})
	for attempt := range 2 {
		if res.UploadResult == nil || res.UploadResult.Status != api.StageStatusFailed || len(res.UploadResult.Results) != 2 ||
			res.UploadResult.Results[0].TrackerID != "ALPHA" || res.UploadResult.Results[0].EffectiveSubmissionStatus() != api.StageStatusCompleted ||
			res.UploadResult.Results[1].TrackerID != "BETA" || !res.UploadResult.Results[1].SubmissionRetryable() ||
			!slices.Equal(res.UploadResult.Results[1].Failures, []api.WorkflowFailure{failure}) ||
			len(submissions) != 1 || !slices.Equal(submissions[0], []api.TrackerID{"ALPHA"}) {
			t.Fatalf("attempt %d: upload result = %#v, submissions = %v", attempt, res.UploadResult, submissions)
		}
		prepareBeta = attempt == 1
		var retryTargets []api.TrackerID
		for _, result := range res.UploadResult.Results {
			if result.SubmissionRetryable() {
				retryTargets = append(retryTargets, result.TrackerID)
			}
		}
		res = executeCommand(t, module, RetryFailedUploadsCommand{
			WorkflowID:       res.Workflow.ID,
			ExpectedRevision: res.Workflow.Revision,
			NoSeed:           true,
			Retry:            api.FailedTrackerRetryRef{Result: *res.Workflow.UploadResult, TrackerIDs: retryTargets},
		})
	}
	if res.UploadResult == nil || res.UploadResult.Status != api.StageStatusCompleted || len(res.UploadResult.Results) != 2 ||
		len(submissions) != 2 || !slices.Equal(submissions[1], []api.TrackerID{"BETA"}) {
		t.Fatalf("recovered upload result = %#v, submissions = %v", res.UploadResult, submissions)
	}
}

func newSeasonEligibilityReadyWorkflow(
	t *testing.T,
	wfID api.WorkflowID,
	clock *mutableClock,
	cutoff time.Time,
	sourcePath string,
	trackerIDs []api.TrackerID,
	onExecute func(context.Context, []api.TrackerID) ([]api.UploadTrackerResult, error),
) (*Module, CommandResult) {
	t.Helper()
	projector := trackerProjectionBuilderFunc(func(
		_ context.Context,
		_ api.ReleaseSnapshot,
		_ api.UploadSubject,
		ids []api.TrackerID,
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
		projections := make([]api.TrackerReleaseProjection, 0, len(ids))
		for _, id := range ids {
			projections = append(projections, testProjection(t, id, "Example.Show.S01E03."+string(id)+"-GRP"))
		}
		return testCatalog(t), testRuntime(t), api.TrackerSelection{TrackerIDs: ids}, api.TrackerReleaseProjectionSet{
			InputFingerprint:  testFingerprint(t, string(wfID)+"-input"),
			PolicyFingerprint: testFingerprint(t, string(wfID)+"-policy"),
			ExecutionMode:     api.NormalizeWorkflowExecutionMode(executionMode),
			Projections:       projections,
			Status:            api.StageStatusReady,
		}, nil
	})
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
			return api.UploadPlan{
				InputFingerprint: inputFP,
				ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision},
				Dupes:            api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
				Media:            &api.MediaArtifactSetRef{ID: media.ID, Revision: media.Revision},
				Descriptions:     &api.DescriptionSetRef{ID: descriptions.ID, Revision: descriptions.Revision},
				Trackers:         trackers,
				ExpiresAt:        now.Add(15 * time.Minute),
			}, &clockCheckingExecution{onExecute: onExecute}, nil
		},
	}
	module, _ := newTestModule(
		t,
		testPreparer(),
		WithClock(clock),
		WithTrackerProjectionBuilder(projector),
		WithTrackerPreflightBuilder(readyPreflightBuilder(t)),
		WithDupeAssessmentBuilder(seasonEligibilityDupeBuilder(t)),
		WithMediaArtifactBuilder(seasonEligibilityMediaBuilder(t)),
		WithDescriptionBuilder(&descriptionBuilderFake{testing: t}),
		WithUploadPlanBuilder(uploadPlans),
	)
	res := executeCommand(t, module, CreateWorkflowCommand{WorkflowID: wfID})
	res = executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Input:            api.PrepareInput{SourcePath: sourcePath},
	})
	res = executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		TrackerIDs:       trackerIDs,
	})
	res = executeCommand(t, module, PreflightTrackersCommand{WorkflowID: res.Workflow.ID, ExpectedRevision: res.Workflow.Revision})
	res = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: res.Workflow.ID, ExpectedRevision: res.Workflow.Revision})
	res = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	res = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	return module, res
}

func TestExpiredDryRunReadbackReplayUnexecutableAndPriorRefReplacement(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")

	var executeCalls int
	onExecute := func(_ context.Context, ids []api.TrackerID) ([]api.UploadTrackerResult, error) {
		executeCalls++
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
	}

	// Subcase 1 (DOehn): Partial expired dry-run (ALPHA expires, BETA passes) is readable via Current,
	// stays current on idempotent Start replay, and its released plan is NOT executable.
	module, res := newSeasonEligibilityReadyWorkflow(t, "wf-partial-expired-dryrun", clock, cutoff, sourcePath, []api.TrackerID{"ALPHA", "BETA"}, onExecute)
	clock.now = cutoff.Add(5 * time.Minute)
	dryRunCmd := DryRunUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		NoSeed:           true,
		IdempotencyKey:   "partial-expired-dryrun-key",
	}
	started, err := module.Start(t.Context(), testOwnerID, dryRunCmd)
	if err != nil {
		t.Fatalf("Start(DryRunUploadsCommand): %v", err)
	}
	op := waitForWorkflowOperation(t, module, res.Workflow.ID, started.ID, func(s api.WorkflowOperationStatus) bool {
		return isTerminalProgressStatus(s.Status)
	})
	if op.Status != api.StageStatusPartial || op.Result == nil || op.Result.Kind != api.WorkflowOperationResultDryRun {
		t.Fatalf("expired partial dry-run op = %#v, want partial dry-run result", op)
	}
	current, err := module.Current(t.Context(), testOwnerID, res.Workflow.ID)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if current.DryRun == nil || string(current.DryRun.ID) != op.Result.RefID || current.DryRun.Status != api.StageStatusPartial {
		t.Fatalf("Current().DryRun = %#v, want partial report %s", current.DryRun, op.Result.RefID)
	}
	betaReportIdx := slices.IndexFunc(current.DryRun.Reports, func(r api.TrackerDryRunReport) bool {
		return r.TrackerID == "BETA" && r.Status == api.StageStatusCompleted
	})
	if betaReportIdx < 0 {
		t.Fatalf("expected BETA completed review in Current().DryRun, got %#v", current.DryRun.Reports)
	}
	if current.Projections == nil || current.Projections.Status != api.StageStatusStale {
		t.Fatalf("Current().Projections = %#v, want stale", current.Projections)
	}
	replayed, err := module.Start(t.Context(), testOwnerID, dryRunCmd)
	if err != nil {
		t.Fatalf("idempotent replay Start(DryRunUploadsCommand): %v", err)
	}
	if replayed.ID != op.ID || replayed.Status != api.StageStatusPartial {
		t.Fatalf("replayed op = %#v, want partial (not stale)", replayed)
	}
	// Released plan must NOT be executable.
	if _, err := module.Execute(t.Context(), testOwnerID, ExecuteUploadsCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		NoSeed:           true,
	}); err == nil {
		t.Fatal("expected ExecuteUploadsCommand to reject expired diagnostic dry-run")
	} else if opErr, ok := errors.AsType[*api.OperationError](err); !ok || opErr.Failure().Code != api.OperationFailureStaleReview {
		t.Fatalf("ExecuteUploadsCommand err = %v, want OperationFailureStaleReview", err)
	}
	if executeCalls != 0 {
		t.Fatalf("expired diagnostic dry-run executed %d times, want 0", executeCalls)
	}

	// Subcase 2 (DOehl): Workflow with retained UploadResult creates fresh dry-run before cutoff,
	// then a second dry-run after cutoff detects expiry: prior dry-run ref must be replaced (not stale readback)
	// while retaining UploadResult.
	clock.now = finaleAired.Add(110 * time.Minute)
	module2, res2 := newSeasonEligibilityReadyWorkflow(t, "wf-retained-upload-dryrun", clock, cutoff, sourcePath, []api.TrackerID{"ALPHA", "BETA"}, onExecute)
	res2 = executeCommand(t, module2, DryRunUploadsCommand{
		WorkflowID:       res2.Workflow.ID,
		ExpectedRevision: res2.Workflow.Revision,
		NoSeed:           true,
	})
	res2 = executeCommand(t, module2, ExecuteUploadsCommand{
		WorkflowID:       res2.Workflow.ID,
		ExpectedRevision: res2.Workflow.Revision,
		NoSeed:           true,
	})
	retainedUploadID := res2.UploadResult.ID
	priorDryRun := executeCommand(t, module2, DryRunUploadsCommand{
		WorkflowID:       res2.Workflow.ID,
		ExpectedRevision: res2.Workflow.Revision,
		NoSeed:           true,
	})
	priorDryRunID := priorDryRun.DryRun.ID

	clock.now = cutoff.Add(5 * time.Minute)
	expiredDryRun := executeCommand(t, module2, DryRunUploadsCommand{
		WorkflowID:       priorDryRun.Workflow.ID,
		ExpectedRevision: priorDryRun.Workflow.Revision,
		NoSeed:           true,
	})
	current2, err := module2.Current(t.Context(), testOwnerID, expiredDryRun.Workflow.ID)
	if err != nil {
		t.Fatalf("Current after retained-upload dry-run expiry: %v", err)
	}
	if current2.UploadResult == nil || current2.UploadResult.ID != retainedUploadID {
		t.Fatalf("retained UploadResult lost: got %#v, want %s", current2.UploadResult, retainedUploadID)
	}
	if current2.DryRun == nil || current2.DryRun.ID == priorDryRunID || current2.DryRun.ID != expiredDryRun.DryRun.ID {
		t.Fatalf("Current().DryRun = %#v, want replacement %s (not obsolete %s)", current2.DryRun, expiredDryRun.DryRun.ID, priorDryRunID)
	}
	if _, err := module2.private.Get(testOwnerID, current2.Workflow.ID, uploadPlanPrivateResourceID(priorDryRunID), clock.now); err == nil {
		t.Fatal("prior dry-run private plan was not deleted")
	}
}

func TestDirectUploadExpiryPreservesTypedFailureAndMarksProjectionStale(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")

	for _, tc := range []struct {
		name     string
		trackers []api.TrackerID
	}{
		{name: "single expired lane", trackers: []api.TrackerID{"ALPHA"}},
		{name: "mixed explicit selection", trackers: []api.TrackerID{"ALPHA", "BETA"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localClock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
			var executeCalls int
			module, res := newSeasonEligibilityReadyWorkflow(
				t,
				api.WorkflowID("wf-direct-expiry-"+tc.name),
				localClock,
				cutoff,
				sourcePath,
				tc.trackers,
				func(_ context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
					executeCalls++
					return nil, errors.New("plan must not execute")
				},
			)

			// Cutoff passes; direct upload (no prior dry-run) must return typed confirmation_required/review_again,
			// NOT execute, and persist stale projection so unchanged-input continuation reprojects for waiver.
			localClock.now = cutoff.Add(5 * time.Minute)
			_, err := module.Execute(t.Context(), testOwnerID, ExecuteUploadsCommand{
				WorkflowID:       res.Workflow.ID,
				ExpectedRevision: res.Workflow.Revision,
				NoSeed:           true,
				TrackerIDs:       tc.trackers,
			})
			if !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("direct expired upload err = %v, want ErrInvalidTransition", err)
			}
			opErr, ok := errors.AsType[*api.OperationError](err)
			if !ok || opErr.Failure().Code != api.OperationFailureConfirmationRequired || opErr.Failure().Recovery != api.OperationRecoveryReviewAgain ||
				opErr.Failure().Operation != api.OperationKindUploadExecute {
				t.Fatalf("direct expired upload failure = %#v, want upload_execute confirmation_required/review_again", err)
			}
			if executeCalls != 0 {
				t.Fatalf("direct expired upload executed %d times, want 0", executeCalls)
			}
			current, err := module.Current(t.Context(), testOwnerID, res.Workflow.ID)
			if err != nil {
				t.Fatalf("Current after direct expired upload: %v", err)
			}
			if current.Projections == nil || current.Projections.Status != api.StageStatusStale {
				t.Fatalf("Current().Projections = %#v, want stale", current.Projections)
			}
			req := api.ContinueReleaseWorkflowRequest{
				Goal: api.WorkflowGoalTrackersProjected,
				Intent: api.WorkflowIntent{
					Preparation: &api.PrepareInput{SourcePath: sourcePath},
					TrackerIDs:  tc.trackers,
				},
			}
			if continuationGoalReached(current, req) {
				t.Fatal("stale direct-upload expiry projection unexpectedly satisfied TrackersProjected goal")
			}
			if cmd, _ := module.planContinuationCommand(req, current, localClock.now, 0); cmd == nil {
				t.Fatal("expected ProjectTrackersCommand after direct upload expiry")
			} else if _, ok := cmd.(ProjectTrackersCommand); !ok {
				t.Fatalf("planned %T, want ProjectTrackersCommand", cmd)
			}
		})
	}
}

func TestDirectUploadExpiryPersistsRegardlessOfTrackerOrder(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p-GRP.mkv")

	for _, tc := range []struct {
		name      string
		requested []api.TrackerID
	}{
		{name: "ordinary failure before expired lane", requested: []api.TrackerID{"BETA", "ALPHA", "GAMMA"}},
		{name: "expired lane before ordinary failure", requested: []api.TrackerID{"ALPHA", "BETA", "GAMMA"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localClock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
			var executeCalls int
			module, res := newSeasonEligibilityReadyWorkflow(
				t,
				api.WorkflowID("wf-order-expiry-"+tc.name),
				localClock,
				cutoff,
				sourcePath,
				[]api.TrackerID{"ALPHA", "BETA", "GAMMA"},
				func(_ context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
					executeCalls++
					return nil, errors.New("plan must not execute")
				},
			)
			// Replace upload plan builder so BETA fails ordinary preparation while ALPHA expires after cutoff.
			baseBuilder := requireUploadPlanBuilderStub(t, module)
			origBuild := baseBuilder.buildFn
			baseBuilder.buildFn = func(
				ctx context.Context,
				projections api.TrackerReleaseProjectionSet,
				dupes api.DupeAssessment,
				media api.MediaArtifactSet,
				descriptions api.DescriptionSet,
				options UploadPlanBuildOptions,
				now time.Time,
			) (api.UploadPlan, RetainedUploadExecution, error) {
				plan, exec, err := origBuild(ctx, projections, dupes, media, descriptions, options, now)
				if err != nil {
					return plan, exec, err
				}
				for i := range plan.Trackers {
					if plan.Trackers[i].TrackerID == "BETA" {
						plan.Trackers[i].Eligible = false
						plan.Trackers[i].Status = api.StageStatusFailed
						plan.Trackers[i].Failures = []api.WorkflowFailure{{
							TrackerID: "BETA",
							Failure: api.OperationFailure{
								Code:      api.OperationFailureMissingPreparedTracker,
								Operation: api.OperationKindUploadDryRun,
								Message:   "BETA preparation failed.",
								Recovery:  api.OperationRecoveryRetry,
							},
						}}
					}
				}
				return plan, exec, nil
			}

			localClock.now = cutoff.Add(5 * time.Minute)
			_, err := module.Execute(t.Context(), testOwnerID, ExecuteUploadsCommand{
				WorkflowID:       res.Workflow.ID,
				ExpectedRevision: res.Workflow.Revision,
				NoSeed:           true,
				TrackerIDs:       tc.requested,
			})
			if !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("ExecuteUploadsCommand err = %v, want ErrInvalidTransition", err)
			}
			failure, ok := api.AsOperationFailure(err)
			if !ok || failure.Code != api.OperationFailureConfirmationRequired || failure.Recovery != api.OperationRecoveryReviewAgain ||
				failure.Operation != api.OperationKindUploadExecute {
				t.Fatalf("ExecuteUploadsCommand failure = (%#v, %v), want upload_execute confirmation_required/review_again", failure, ok)
			}
			if tc.requested[0] == "BETA" && !strings.Contains(errors.Unwrap(err).Error(), "BETA") {
				t.Fatalf("unwrapped cause = %v, want original BETA selection error", errors.Unwrap(err))
			}
			if executeCalls != 0 {
				t.Fatalf("plan executed %d times, want 0", executeCalls)
			}
			current, err := module.Current(t.Context(), testOwnerID, res.Workflow.ID)
			if err != nil {
				t.Fatalf("Current: %v", err)
			}
			if current.Projections == nil || current.Projections.Status != api.StageStatusStale {
				t.Fatalf("Current().Projections = %#v, want stale", current.Projections)
			}
			alphaIdx := slices.IndexFunc(current.Projections.Projections, func(p api.TrackerReleaseProjection) bool {
				return p.TrackerID == "ALPHA"
			})
			if alphaIdx < 0 || current.Projections.Projections[alphaIdx].Readiness != api.ReadinessStatusStale {
				t.Fatalf("ALPHA projection not marked stale: %#v", current.Projections.Projections)
			}
		})
	}
}

func TestDetachedClientRetryDoesNotSupersedeNewerTrackerUpload(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "Example.Show.S01E03.1080p-GRP.mkv")
	betaTorrentPath := filepath.Join(tmpDir, "beta-registered.torrent")
	alphaTorrentPath := filepath.Join(tmpDir, "alpha-registered.torrent")
	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}

	uploadAttempt := 0
	var retriedTorrents []string
	module, res := newSeasonEligibilityReadyWorkflow(
		t,
		"wf-detached-retry-no-supersede",
		clock,
		cutoff,
		sourcePath,
		[]api.TrackerID{"ALPHA", "BETA"},
		nil,
	)
	baseBuilder := requireUploadPlanBuilderStub(t, module)
	origBuild := baseBuilder.buildFn
	baseBuilder.buildFn = func(
		ctx context.Context,
		projections api.TrackerReleaseProjectionSet,
		dupes api.DupeAssessment,
		media api.MediaArtifactSet,
		descriptions api.DescriptionSet,
		options UploadPlanBuildOptions,
		now time.Time,
	) (api.UploadPlan, RetainedUploadExecution, error) {
		plan, _, err := origBuild(ctx, projections, dupes, media, descriptions, options, now)
		if err != nil {
			return plan, nil, err
		}
		exec := &clockCheckingExecution{}
		exec.onExecute = func(_ context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
			uploadAttempt++
			if uploadAttempt == 1 {
				exec.authority = RegisteredArtifactAuthority{
					Torrents: map[api.TrackerID]api.TorrentResult{
						"BETA": {Path: betaTorrentPath},
					},
				}
				return []api.UploadTrackerResult{
					{
						TrackerID:             "ALPHA",
						Status:                api.StageStatusFailed,
						SubmissionStatus:      api.StageStatusFailed,
						ClientInjectionStatus: api.StageStatusPending,
						Failures: []api.WorkflowFailure{{
							TrackerID: "ALPHA",
							Failure: api.OperationFailure{
								Code:      api.OperationFailureConfirmationRequired,
								Operation: api.OperationKindUploadExecute,
								Message:   "expired",
								Recovery:  api.OperationRecoveryReviewAgain,
							},
						}},
					},
					clientFailedResult("BETA", "beta client down"),
				}, nil
			}
			exec.authority = RegisteredArtifactAuthority{
				Torrents: map[api.TrackerID]api.TorrentResult{
					"ALPHA": {Path: alphaTorrentPath},
				},
			}
			return []api.UploadTrackerResult{clientFailedResult("ALPHA", "alpha client down")}, nil
		}
		return plan, exec, nil
	}
	baseBuilder.retryClientFn = func(_ context.Context, authority RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
		results := make([]api.UploadTrackerResult, 0, len(targets))
		for _, id := range targets {
			retriedTorrents = append(retriedTorrents, authority.Torrents[id].Path)
			results = append(results, api.UploadTrackerResult{
				TrackerID:             id,
				Status:                api.StageStatusCompleted,
				SubmissionStatus:      api.StageStatusCompleted,
				ClientInjectionStatus: api.StageStatusCompleted,
				ClientInjected:        true,
			})
		}
		return results, nil
	}

	// Attempt 1: ALPHA expires, BETA uploads with retryable client injection failure.
	firstUpload := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
	})
	firstRef := api.UploadResultRef{ID: firstUpload.UploadResult.ID, Revision: firstUpload.UploadResult.Revision}

	// Reproject and upload ALPHA (which also fails client injection).
	reproj := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       firstUpload.Workflow.ID,
		ExpectedRevision: firstUpload.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})
	reproj = executeCommand(t, module, PreflightTrackersCommand{WorkflowID: reproj.Workflow.ID, ExpectedRevision: reproj.Workflow.Revision})
	reproj = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: reproj.Workflow.ID, ExpectedRevision: reproj.Workflow.Revision})
	reproj = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       reproj.Workflow.ID,
		ExpectedRevision: reproj.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	reproj = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       reproj.Workflow.ID,
		ExpectedRevision: reproj.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	secondUpload := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       reproj.Workflow.ID,
		ExpectedRevision: reproj.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA"},
	})
	secondRef := api.UploadResultRef{ID: secondUpload.UploadResult.ID, Revision: secondUpload.UploadResult.Revision}

	// Current exposes both the failing current result (ALPHA) and the earlier detached result (BETA).
	withBoth, err := module.Current(t.Context(), testOwnerID, secondUpload.Workflow.ID)
	if err != nil {
		t.Fatalf("Current with current+detached retries: %v", err)
	}
	if withBoth.UploadResult == nil || withBoth.UploadResult.ID != secondRef.ID ||
		len(withBoth.ClientRetryResults) != 1 || withBoth.ClientRetryResults[0].ID != firstRef.ID ||
		len(withBoth.ClientRetryResults[0].Results) != 1 || withBoth.ClientRetryResults[0].Results[0].TrackerID != "BETA" {
		t.Fatalf("Current(current+detached) = upload:%#v detached:%#v", withBoth.UploadResult, withBoth.ClientRetryResults)
	}

	// Reprojecting before retrying either tracker detaches both results; Current must expose both newest-first.
	bothDetached := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       secondUpload.Workflow.ID,
		ExpectedRevision: secondUpload.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})
	currentDetached, err := module.Current(t.Context(), testOwnerID, bothDetached.Workflow.ID)
	if err != nil {
		t.Fatalf("Current with two detached retries: %v", err)
	}
	if currentDetached.UploadResult != nil || len(currentDetached.ClientRetryResults) != 2 ||
		currentDetached.ClientRetryResults[0].ID != secondRef.ID ||
		len(currentDetached.ClientRetryResults[0].Results) != 1 || currentDetached.ClientRetryResults[0].Results[0].TrackerID != "ALPHA" ||
		currentDetached.ClientRetryResults[1].ID != firstRef.ID ||
		len(currentDetached.ClientRetryResults[1].Results) != 1 || currentDetached.ClientRetryResults[1].Results[0].TrackerID != "BETA" {
		t.Fatalf("Current(two detached) = upload:%#v detached:%#v", currentDetached.UploadResult, currentDetached.ClientRetryResults)
	}

	// Detached retry of the older BETA result (firstRef) must only record BETA, never copying ALPHA's old expired outcome,
	// while ALPHA's newer detached result (secondRef) stays retryable.
	betaRetry := executeCommand(t, module, RetryClientInjectionsCommand{
		WorkflowID:       currentDetached.Workflow.ID,
		ExpectedRevision: currentDetached.Workflow.Revision,
		Retry:            api.ClientInjectionRetryRef{Result: firstRef, TrackerIDs: []api.TrackerID{"BETA"}},
	})
	if len(betaRetry.UploadResult.Results) != 1 || betaRetry.UploadResult.Results[0].TrackerID != "BETA" {
		t.Fatalf("detached retry saved unexpected outcomes: %#v", betaRetry.UploadResult.Results)
	}

	// A subsequent reprojection runs invalidateWorkflowPrivateResources; ALPHA's registered torrent from secondRef must survive.
	afterRefresh := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       betaRetry.Workflow.ID,
		ExpectedRevision: betaRetry.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})
	current, err := module.Current(t.Context(), testOwnerID, afterRefresh.Workflow.ID)
	if err != nil {
		t.Fatalf("Current: %v", err)
	}
	if len(current.ClientRetryResults) != 1 || current.ClientRetryResults[0].ID != secondRef.ID ||
		len(current.ClientRetryResults[0].Results) != 1 || current.ClientRetryResults[0].Results[0].TrackerID != "ALPHA" {
		t.Fatalf("ALPHA detached client retry was hidden/discarded: %#v", current.ClientRetryResults)
	}
	executeCommand(t, module, RetryClientInjectionsCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Retry:            api.ClientInjectionRetryRef{Result: secondRef, TrackerIDs: []api.TrackerID{"ALPHA"}},
	})
	if !slices.Equal(retriedTorrents, []string{betaTorrentPath, alphaTorrentPath}) {
		t.Fatalf("retried registered torrent paths = %v, want [%s %s]", retriedTorrents, betaTorrentPath, alphaTorrentPath)
	}

	t.Run("sibling_unknown_injection_reconciles_after_detached_retry", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		src := filepath.Join(dir, "Example.Show.S01E03.1080p-GRP.mkv")
		aTorrent := filepath.Join(dir, "a-registered.torrent")
		bTorrent := filepath.Join(dir, "b-registered.torrent")
		clk := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
		mod, ready := newSeasonEligibilityReadyWorkflow(
			t,
			"wf-detached-retry-sibling-reconcile",
			clk,
			cutoff,
			src,
			[]api.TrackerID{"ALPHA", "BETA"},
			nil,
		)
		builder := requireUploadPlanBuilderStub(t, mod)
		orig := builder.buildFn
		builder.buildFn = func(
			ctx context.Context,
			projections api.TrackerReleaseProjectionSet,
			dupes api.DupeAssessment,
			media api.MediaArtifactSet,
			descriptions api.DescriptionSet,
			options UploadPlanBuildOptions,
			now time.Time,
		) (api.UploadPlan, RetainedUploadExecution, error) {
			plan, _, err := orig(ctx, projections, dupes, media, descriptions, options, now)
			if err != nil {
				return plan, nil, err
			}
			exec := &clockCheckingExecution{
				authority: RegisteredArtifactAuthority{
					Torrents: map[api.TrackerID]api.TorrentResult{
						"ALPHA": {Path: aTorrent},
						"BETA":  {Path: bTorrent},
					},
				},
				onExecute: func(execCtx context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
					if _, err := api.BeginWorkflowExternalEffect(execCtx, api.WorkflowExternalEffect{
						Kind:                api.WorkflowExternalEffectClientInjection,
						ScopeID:             "upload:ALPHA",
						SemanticFingerprint: testFingerprint(t, "alpha-client"),
					}); err != nil {
						return nil, fmt.Errorf("begin ALPHA client injection: %w", err)
					}
					return []api.UploadTrackerResult{
						{
							TrackerID:              "ALPHA",
							Status:                 api.StageStatusPartial,
							SubmissionStatus:       api.StageStatusCompleted,
							ClientInjectionStatus:  api.StageStatusFailed,
							ClientFailureCode:      api.OperationFailureUnknownOutcome,
							ClientInjectionMessage: "verify the client",
							Failures: []api.WorkflowFailure{{
								TrackerID: "ALPHA",
								Resource:  "upload:ALPHA",
								Failure: api.OperationFailure{
									Code:      api.OperationFailureUnknownOutcome,
									Operation: api.OperationKindClientInjection,
									Message:   "verify the client",
									Recovery:  api.OperationRecoveryConfirm,
								},
							}},
						},
						clientFailedResult("BETA", "beta client down"),
					}, nil
				},
			}
			return plan, exec, nil
		}
		var retried []api.TrackerID
		builder.retryClientFn = func(_ context.Context, _ RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
			retried = append(retried, targets...)
			out := make([]api.UploadTrackerResult, 0, len(targets))
			for _, id := range targets {
				out = append(out, api.UploadTrackerResult{
					TrackerID:             id,
					Status:                api.StageStatusCompleted,
					SubmissionStatus:      api.StageStatusCompleted,
					ClientInjectionStatus: api.StageStatusCompleted,
					ClientInjected:        true,
				})
			}
			return out, nil
		}

		// Upload ALPHA (unknown injection) and BETA (definite injection failure), then reproject so the result is detached.
		started, err := mod.Start(t.Context(), testOwnerID, ExecuteUploadsCommand{
			WorkflowID:       ready.Workflow.ID,
			ExpectedRevision: ready.Workflow.Revision,
		})
		if err != nil {
			t.Fatalf("Start ExecuteUploadsCommand: %v", err)
		}
		waitForWorkflowOperation(t, mod, ready.Workflow.ID, started.ID, func(status api.WorkflowOperationStatus) bool {
			return isTerminalProgressStatus(status.Status)
		})
		uploaded, err := mod.Current(t.Context(), testOwnerID, ready.Workflow.ID)
		if err != nil {
			t.Fatalf("Current after upload: %v", err)
		}
		priorRef := api.UploadResultRef{ID: uploaded.UploadResult.ID, Revision: uploaded.UploadResult.Revision}
		reproj := executeCommand(t, mod, ProjectTrackersCommand{
			WorkflowID:       uploaded.Workflow.ID,
			ExpectedRevision: uploaded.Workflow.Revision,
			TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
		})

		// Retry BETA successfully from the detached result; prior result's Failures must not be corrupted.
		afterBeta := executeCommand(t, mod, RetryClientInjectionsCommand{
			WorkflowID:       reproj.Workflow.ID,
			ExpectedRevision: reproj.Workflow.Revision,
			Retry:            api.ClientInjectionRetryRef{Result: priorRef, TrackerIDs: []api.TrackerID{"BETA"}},
		})

		// Confirm ALPHA did not complete; reconciliation must succeed and only ALPHA should become retryable.
		reconcile := pendingAction(afterBeta.Workflow, api.RequiredActionReconcileSubmission, "ALPHA")
		if reconcile == nil {
			t.Fatalf("expected pending ALPHA reconcile action, got %#v", afterBeta.Workflow.RequiredActions)
		}
		resolved := executeCommand(t, mod, ResolveActionCommand{
			WorkflowID:       afterBeta.Workflow.ID,
			ExpectedRevision: afterBeta.Workflow.Revision,
			Answer: api.RequiredActionAnswer{
				ActionID:         reconcile.ID,
				WorkflowRevision: afterBeta.Workflow.Revision,
				SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
			},
		})
		if resolved.UploadResult == nil || len(resolved.UploadResult.Results) != 1 || resolved.UploadResult.Results[0].TrackerID != "ALPHA" {
			t.Fatalf("reconciled detached result = %#v, want only ALPHA", resolved.UploadResult)
		}
		cur, err := mod.Current(t.Context(), testOwnerID, resolved.Workflow.ID)
		if err != nil {
			t.Fatalf("Current: %v", err)
		}
		if len(cur.ClientRetryResults) != 1 || len(cur.ClientRetryResults[0].Results) != 1 ||
			cur.ClientRetryResults[0].Results[0].TrackerID != "ALPHA" || !cur.ClientRetryResults[0].Results[0].ClientInjectionRetryable() {
			t.Fatalf("ClientRetryResults after reconciling ALPHA = %#v, want only retryable ALPHA", cur.ClientRetryResults)
		}
		executeCommand(t, mod, RetryClientInjectionsCommand{
			WorkflowID:       cur.Workflow.ID,
			ExpectedRevision: cur.Workflow.Revision,
			Retry: api.ClientInjectionRetryRef{
				Result:     api.UploadResultRef{ID: cur.ClientRetryResults[0].ID, Revision: cur.ClientRetryResults[0].Revision},
				TrackerIDs: []api.TrackerID{"ALPHA"},
			},
		})
		if !slices.Equal(retried, []api.TrackerID{"BETA", "ALPHA"}) {
			t.Fatalf("retried trackers = %v, want [BETA ALPHA]", retried)
		}
	})

	t.Run("stale_prior_result_ref_cannot_regress_newer_sibling_retry", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		src := filepath.Join(dir, "Example.Show.S01E03.1080p-GRP.mkv")
		aTorrent := filepath.Join(dir, "a-registered.torrent")
		bTorrent := filepath.Join(dir, "b-registered.torrent")
		clk := &mutableClock{now: finaleAired.Add(110 * time.Minute)}
		mod, ready := newSeasonEligibilityReadyWorkflow(
			t,
			"wf-stale-client-retry-ref",
			clk,
			cutoff,
			src,
			[]api.TrackerID{"ALPHA", "BETA"},
			nil,
		)
		builder := requireUploadPlanBuilderStub(t, mod)
		orig := builder.buildFn
		builder.buildFn = func(
			ctx context.Context,
			projections api.TrackerReleaseProjectionSet,
			dupes api.DupeAssessment,
			media api.MediaArtifactSet,
			descriptions api.DescriptionSet,
			options UploadPlanBuildOptions,
			now time.Time,
		) (api.UploadPlan, RetainedUploadExecution, error) {
			plan, _, err := orig(ctx, projections, dupes, media, descriptions, options, now)
			if err != nil {
				return plan, nil, err
			}
			exec := &clockCheckingExecution{
				authority: RegisteredArtifactAuthority{
					Torrents: map[api.TrackerID]api.TorrentResult{
						"ALPHA": {Path: aTorrent},
						"BETA":  {Path: bTorrent},
					},
				},
				onExecute: func(_ context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
					return []api.UploadTrackerResult{
						clientFailedResult("ALPHA", "alpha client down"),
						clientFailedResult("BETA", "beta client down"),
					}, nil
				},
			}
			return plan, exec, nil
		}
		builder.retryClientFn = func(_ context.Context, _ RegisteredArtifactAuthority, targets []api.TrackerID) ([]api.UploadTrackerResult, error) {
			results := make([]api.UploadTrackerResult, 0, len(targets))
			for _, id := range targets {
				results = append(results, api.UploadTrackerResult{
					TrackerID:             id,
					Status:                api.StageStatusCompleted,
					SubmissionStatus:      api.StageStatusCompleted,
					ClientInjectionStatus: api.StageStatusCompleted,
					ClientInjected:        true,
				})
			}
			return results, nil
		}

		// Initial upload: both ALPHA and BETA fail client injection.
		initial := executeCommand(t, mod, ExecuteUploadsCommand{
			WorkflowID:       ready.Workflow.ID,
			ExpectedRevision: ready.Workflow.Revision,
		})
		olderRef := api.UploadResultRef{ID: initial.UploadResult.ID, Revision: initial.UploadResult.Revision}

		// Retry BETA successfully -> new current result retains ALPHA failed and BETA completed.
		afterBeta := executeCommand(t, mod, RetryClientInjectionsCommand{
			WorkflowID:       initial.Workflow.ID,
			ExpectedRevision: initial.Workflow.Revision,
			Retry:            api.ClientInjectionRetryRef{Result: olderRef, TrackerIDs: []api.TrackerID{"BETA"}},
		})
		currentRef := api.UploadResultRef{ID: afterBeta.UploadResult.ID, Revision: afterBeta.UploadResult.Revision}

		// Retrying ALPHA with the latest workflow revision but the older result ref must be rejected,
		// so BETA's completed outcome cannot be overwritten by the older aggregate.
		_, err := mod.Execute(t.Context(), testOwnerID, RetryClientInjectionsCommand{
			WorkflowID:       afterBeta.Workflow.ID,
			ExpectedRevision: afterBeta.Workflow.Revision,
			Retry:            api.ClientInjectionRetryRef{Result: olderRef, TrackerIDs: []api.TrackerID{"ALPHA"}},
		})
		if !errors.Is(err, ErrInvalidTransition) {
			t.Fatalf("stale result ref retry err = %v, want ErrInvalidTransition", err)
		}

		// Retrying ALPHA against the current result ref succeeds and preserves BETA completed.
		afterAlpha := executeCommand(t, mod, RetryClientInjectionsCommand{
			WorkflowID:       afterBeta.Workflow.ID,
			ExpectedRevision: afterBeta.Workflow.Revision,
			Retry:            api.ClientInjectionRetryRef{Result: currentRef, TrackerIDs: []api.TrackerID{"ALPHA"}},
		})
		for _, tracker := range afterAlpha.UploadResult.Results {
			if tracker.ClientInjectionStatus != api.StageStatusCompleted || !tracker.ClientInjected {
				t.Fatalf("tracker %s regressed after current retry: %#v", tracker.TrackerID, tracker)
			}
		}
	})
}

func TestRecoveredDetachedClientReconciliationSurvivesProjectionPublication(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	sourcePath := filepath.Join(tmpDir, "Example.Show.S01E03.1080p-GRP.mkv")
	betaTorrentPath := filepath.Join(tmpDir, "beta-registered.torrent")
	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	clock := &mutableClock{now: finaleAired.Add(110 * time.Minute)}

	module, res := newSeasonEligibilityReadyWorkflow(
		t,
		"wf-recovered-detached-reconcile",
		clock,
		cutoff,
		sourcePath,
		[]api.TrackerID{"ALPHA", "BETA"},
		nil,
	)
	baseBuilder := requireUploadPlanBuilderStub(t, module)
	origBuild := baseBuilder.buildFn
	baseBuilder.buildFn = func(
		ctx context.Context,
		projections api.TrackerReleaseProjectionSet,
		dupes api.DupeAssessment,
		media api.MediaArtifactSet,
		descriptions api.DescriptionSet,
		options UploadPlanBuildOptions,
		now time.Time,
	) (api.UploadPlan, RetainedUploadExecution, error) {
		plan, _, err := origBuild(ctx, projections, dupes, media, descriptions, options, now)
		if err != nil {
			return plan, nil, err
		}
		exec := &clockCheckingExecution{
			authority: RegisteredArtifactAuthority{
				Torrents: map[api.TrackerID]api.TorrentResult{
					"BETA": {Path: betaTorrentPath},
				},
			},
			onExecute: func(_ context.Context, _ []api.TrackerID) ([]api.UploadTrackerResult, error) {
				return []api.UploadTrackerResult{clientFailedResult("BETA", "definite client error")}, nil
			},
		}
		return plan, exec, nil
	}

	// Upload BETA with a definite ClientInjection failure (no UnknownOutcome on the upload result), then reproject so it is detached.
	uploaded := executeCommand(t, module, ExecuteUploadsCommand{
		WorkflowID:       res.Workflow.ID,
		ExpectedRevision: res.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"BETA"},
	})
	detachedRef := api.UploadResultRef{ID: uploaded.UploadResult.ID, Revision: uploaded.UploadResult.Revision}
	reprojected := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       uploaded.Workflow.ID,
		ExpectedRevision: uploaded.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})

	fenceInterruptedBetaRetry := func(wfID api.WorkflowID, suffix string) api.ReleaseWorkflowEffectRecord {
		t.Helper()
		rec, _, err := module.durability.BeginEffect(t.Context(), api.ReleaseWorkflowEffectRecord{
			OwnerID:             testOwnerID,
			WorkflowID:          wfID,
			OperationID:         api.WorkflowOperationID("op-interrupted-beta-retry" + suffix),
			EffectID:            "eff-interrupted-beta-retry" + suffix,
			Kind:                string(api.WorkflowExternalEffectClientInjection),
			ScopeID:             "upload:BETA",
			SemanticFingerprint: testFingerprint(t, "beta-detached-retry"+suffix),
			Status:              api.WorkflowEffectStatusStarted,
			StartedAt:           clock.now,
			UpdatedAt:           clock.now,
		})
		if err != nil {
			t.Fatalf("BeginEffect(%s): %v", suffix, err)
		}
		if err := module.durability.MarkOperationEffectsUnknown(t.Context(), testOwnerID, wfID, rec.OperationID, clock.now); err != nil {
			t.Fatalf("MarkOperationEffectsUnknown(%s): %v", suffix, err)
		}
		rec.Status = api.WorkflowEffectStatusUnknown
		if err := module.publishLegacyRecoveryActions(t.Context(), testOwnerID, wfID, []api.ReleaseWorkflowEffectRecord{rec}); err != nil {
			t.Fatalf("publishLegacyRecoveryActions(%s): %v", suffix, err)
		}
		return rec
	}

	// Simulate an interrupted detached client retry: ledger effect was admitted and fenced on restart,
	// producing a pending reconcile action without writing UnknownOutcome into any UploadResult.
	effect := fenceInterruptedBetaRetry(reprojected.Workflow.ID, "")

	recovered, err := module.Current(t.Context(), testOwnerID, reprojected.Workflow.ID)
	if err != nil {
		t.Fatalf("Current after recovery: %v", err)
	}
	if pendingAction(recovered.Workflow, api.RequiredActionReconcileSubmission, "BETA") == nil {
		t.Fatalf("expected pending BETA reconcile action after recovery, got %#v", recovered.Workflow.RequiredActions)
	}
	if len(recovered.ClientRetryResults) != 0 {
		t.Fatalf("BETA should not be retryable while ledger reconciliation is pending: %#v", recovered.ClientRetryResults)
	}

	// Publishing a fresh projection replaces Workflow.RequiredActions; BETA's ledger-backed reconcile action must survive.
	afterProj := executeCommand(t, module, ProjectTrackersCommand{
		WorkflowID:       recovered.Workflow.ID,
		ExpectedRevision: recovered.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
	})
	current, err := module.Current(t.Context(), testOwnerID, afterProj.Workflow.ID)
	if err != nil {
		t.Fatalf("Current after projection publication: %v", err)
	}
	reconcile := pendingAction(current.Workflow, api.RequiredActionReconcileSubmission, "BETA")
	if reconcile == nil || current.Workflow.Status != api.WorkflowStatusBlocked {
		t.Fatalf("BETA reconciliation dropped by projection publication: status=%s actions=%#v", current.Workflow.Status, current.Workflow.RequiredActions)
	}
	if len(current.ClientRetryResults) != 0 {
		t.Fatalf("BETA should stay hidden from ClientRetryResults while reconcile is pending: %#v", current.ClientRetryResults)
	}

	// A subsequent restart recovery while UploadResult and Media are nil must also retain the reconcile action.
	state, err := module.repository.Load(t.Context(), testOwnerID, current.Workflow.ID)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	state.ProcessEpoch = "previous-process"
	if err := module.recoverAfterRestart(t.Context(), testOwnerID, &state); err != nil {
		t.Fatalf("recoverAfterRestart: %v", err)
	}
	current, err = module.Current(t.Context(), testOwnerID, current.Workflow.ID)
	if err != nil {
		t.Fatalf("Current after second restart: %v", err)
	}
	reconcile = pendingAction(current.Workflow, api.RequiredActionReconcileSubmission, "BETA")
	if reconcile == nil {
		t.Fatalf("BETA reconciliation dropped by second restart recovery: %#v", current.Workflow.RequiredActions)
	}

	// Resolving the reconcile action clears the ledger fence and restores BETA's detached retry.
	resolved := executeCommand(t, module, ResolveActionCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Answer: api.RequiredActionAnswer{
			ActionID:         reconcile.ID,
			WorkflowRevision: current.Workflow.Revision,
			SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
		},
	})
	if pendingAction(resolved.Workflow, api.RequiredActionReconcileSubmission, "BETA") != nil {
		t.Fatalf("resolved BETA reconciliation was re-added: %#v", resolved.Workflow.RequiredActions)
	}
	latestEffect, err := module.durability.LoadLatestEffect(
		t.Context(),
		testOwnerID,
		resolved.Workflow.ID,
		api.WorkflowExternalEffectClientInjection,
		"upload:BETA",
		"",
	)
	if err != nil {
		t.Fatalf("LoadLatestEffect(upload:BETA): %v", err)
	}
	if latestEffect.EffectID != effect.EffectID || latestEffect.Status != api.WorkflowEffectStatusFailed {
		t.Fatalf("BETA receipt after resolve = (%s, %s), want (%s, failed)", latestEffect.EffectID, latestEffect.Status, effect.EffectID)
	}
	afterResolve, err := module.Current(t.Context(), testOwnerID, resolved.Workflow.ID)
	if err != nil {
		t.Fatalf("Current after resolve: %v", err)
	}
	if len(afterResolve.ClientRetryResults) != 1 || afterResolve.ClientRetryResults[0].ID != detachedRef.ID ||
		len(afterResolve.ClientRetryResults[0].Results) != 1 || afterResolve.ClientRetryResults[0].Results[0].TrackerID != "BETA" {
		t.Fatalf("BETA detached client retry not restored after resolve: %#v", afterResolve.ClientRetryResults)
	}

	// Prepare downstream stages, then simulate another ledger-only interrupted BETA retry while an unrelated ALPHA review is stored.
	step := executeCommand(t, module, PreflightTrackersCommand{WorkflowID: resolved.Workflow.ID, ExpectedRevision: resolved.Workflow.Revision})
	step = executeCommand(t, module, CheckDuplicatesCommand{WorkflowID: step.Workflow.ID, ExpectedRevision: step.Workflow.Revision})
	step = executeCommand(t, module, CaptureMediaCommand{
		WorkflowID:       step.Workflow.ID,
		ExpectedRevision: step.Workflow.Revision,
		Instructions:     api.MediaCaptureInstructions{ScreenshotCount: 1, Purpose: api.ScreenshotPurposeFinal},
	})
	step = executeCommand(t, module, GenerateDescriptionsCommand{
		WorkflowID:       step.Workflow.ID,
		ExpectedRevision: step.Workflow.Revision,
		Instructions:     api.DescriptionInstructions{TemplateVersion: "v1"},
	})
	fenceInterruptedBetaRetry(step.Workflow.ID, "-2")
	beforeReview, err := module.Current(t.Context(), testOwnerID, step.Workflow.ID)
	if err != nil {
		t.Fatalf("Current before ALPHA review: %v", err)
	}
	alphaReview := executeCommand(t, module, DryRunUploadsCommand{
		WorkflowID:       beforeReview.Workflow.ID,
		ExpectedRevision: beforeReview.Workflow.Revision,
		ReviewOnly:       true,
		NoSeed:           true,
		TrackerIDs:       []api.TrackerID{"ALPHA"},
	})
	if alphaReview.Workflow.DryRun == nil {
		t.Fatalf("expected ALPHA review to be stored, got %#v", alphaReview.Workflow)
	}
	reconcile = pendingAction(alphaReview.Workflow, api.RequiredActionReconcileSubmission, "BETA")
	if reconcile == nil {
		t.Fatalf("BETA reconciliation dropped by ALPHA review: %#v", alphaReview.Workflow.RequiredActions)
	}
	resolved2 := executeCommand(t, module, ResolveActionCommand{
		WorkflowID:       alphaReview.Workflow.ID,
		ExpectedRevision: alphaReview.Workflow.Revision,
		Answer: api.RequiredActionAnswer{
			ActionID:         reconcile.ID,
			WorkflowRevision: alphaReview.Workflow.Revision,
			SelectedValues:   []string{api.RequiredActionReconcileNotCompleted},
		},
	})
	if resolved2.Workflow.DryRun == nil || *resolved2.Workflow.DryRun != *alphaReview.Workflow.DryRun {
		t.Fatalf("ALPHA review was cleared by BETA reconcile: got %#v want %#v", resolved2.Workflow.DryRun, alphaReview.Workflow.DryRun)
	}
	if _, err := module.private.Get(testOwnerID, resolved2.Workflow.ID, uploadPlanPrivateResourceID(alphaReview.DryRun.ID), clock.now); err != nil {
		t.Fatalf("ALPHA review private plan was deleted by BETA reconcile: %v", err)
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
