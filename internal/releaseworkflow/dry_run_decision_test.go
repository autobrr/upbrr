// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

type decisionInjectionFake struct {
	retainedUploadExecutionFake
	tracker        api.UploadPlanTracker
	fingerprint    api.WorkflowFingerprint
	dispatches     int
	unknown        bool
	beforeDispatch func(context.Context) error
}

func (f *decisionInjectionFake) ResolveAction(context.Context, api.TrackerID, api.RequiredActionKind, bool) (api.UploadPlanTracker, error) {
	pending := f.tracker
	pending.ClientInjectionStatus = api.StageStatusPending
	return pending, nil
}

func (f *decisionInjectionFake) DryRunInjectionEffect(api.TrackerID) (api.WorkflowExternalEffect, bool) {
	return api.WorkflowExternalEffect{
		Kind:                api.WorkflowExternalEffectClientInjection,
		ScopeID:             "dry-run:BTN",
		SemanticFingerprint: f.fingerprint,
	}, true
}

func (f *decisionInjectionFake) CompleteDryRunInjection(ctx context.Context, _ api.TrackerID, effect api.WorkflowExternalEffect) (api.UploadPlanTracker, error) {
	if err := f.beforeDispatch(ctx); err != nil {
		return api.UploadPlanTracker{}, err
	}
	receipt, err := api.BeginWorkflowExternalEffect(ctx, effect)
	if err != nil {
		return api.UploadPlanTracker{}, fmt.Errorf("admit simulated injection: %w", err)
	}
	if !receipt.AlreadySucceeded {
		f.dispatches++
	}
	if f.unknown {
		return api.UploadPlanTracker{}, api.ErrReleaseWorkflowEffectOutcomeUnknown
	}
	if err := api.CompleteWorkflowExternalEffect(ctx, receipt, true); err != nil {
		return api.UploadPlanTracker{}, fmt.Errorf("complete simulated injection: %w", err)
	}
	return f.tracker, nil
}

type failDecisionResultSave struct {
	Repository
	failures atomic.Int32
	revision api.WorkflowRevision
	limit    int32
}

func (f *failDecisionResultSave) Save(ctx context.Context, ownerID string, expected api.WorkflowRevision, state State) error {
	if expected == f.revision && f.failures.Add(1) <= f.limit {
		return errors.New("synthetic continued result save failure")
	}
	if err := f.Repository.Save(ctx, ownerID, expected, state); err != nil {
		return fmt.Errorf("delegate workflow save: %w", err)
	}
	return nil
}

type expireDecisionPlan struct {
	Repository
	expired atomic.Bool
	start   time.Time
}

func (f *expireDecisionPlan) Now() time.Time {
	if f.expired.Load() {
		return f.start.Add(2 * time.Hour)
	}
	return f.start
}

func (f *expireDecisionPlan) Save(ctx context.Context, ownerID string, expected api.WorkflowRevision, state State) error {
	if err := f.Repository.Save(ctx, ownerID, expected, state); err != nil {
		return fmt.Errorf("delegate workflow save: %w", err)
	}
	if state.PendingDryRunInjection != nil {
		f.expired.Store(true)
	}
	return nil
}

type failDecisionPlanRetention struct {
	PrivateResourceStore
}

func (f failDecisionPlanRetention) Put(owner string, workflow api.WorkflowID, resource string, value any, expires time.Time) error {
	if _, plan := value.(*preparedUploads); plan {
		return errors.New("synthetic replacement plan retention failure")
	}
	if err := f.PrivateResourceStore.Put(owner, workflow, resource, value, expires); err != nil {
		return fmt.Errorf("delegate private resource retention: %w", err)
	}
	return nil
}

func TestDryRunDecisionPublishesBeforeClientInjection(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{
		"success", "save", "retain", "expires-at-checkpoint", "terminal-save", "before-admission", "unknown",
		"composite", "composite-retain", "composite-terminal-save",
	} {
		t.Run(boundary, func(t *testing.T) {
			testSQLiteDryRunDecision(t, boundary)
		})
	}
}

func testSQLiteDryRunDecision(t *testing.T, boundary string) {
	t.Parallel()

	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	db := openActiveInputRecoveryRepository(t.Context(), t)
	repo, err := NewPersistentRepository(db)
	if err != nil {
		t.Fatal(err)
	}
	module, err := New(repo, NewMemoryPrivateResourceStore(), testPreparer(), WithClock(fixedClock{now: now}))
	if err != nil {
		t.Fatal(err)
	}
	action := api.RequiredAction{
		ID:               "action-btn-autofill",
		Kind:             api.RequiredActionResolveTrackerPreparation,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: 2,
		TrackerID:        "BTN",
		Prompt:           "Continue with BTN's TVDB autofill result?",
		CreatedAt:        now,
	}
	initialTracker := api.UploadPlanTracker{
		TrackerID:             "BTN",
		DisplayName:           "BTN",
		UploadReleaseName:     "Example.Release.2026.1080p-GRP",
		Eligible:              true,
		Status:                api.StageStatusReady,
		ClientInjectionStatus: api.StageStatusPending,
		RequiredActions: []api.RequiredAction{{
			Kind:   api.RequiredActionResolveTrackerPreparation,
			Prompt: action.Prompt,
		}},
		SemanticFingerprint: testFingerprint(t, "btn-initial-plan"),
	}
	fallbackTracker := initialTracker
	fallbackTracker.SemanticFingerprint = testFingerprint(t, "btn-fallback-plan")
	fallbackTracker.RequiredActions = nil
	fallbackTracker.ClientInjectionStatus = api.StageStatusCompleted
	fallbackTracker.ClientInjectionMessage = ""
	execution := &decisionInjectionFake{
		tracker:     fallbackTracker,
		fingerprint: testFingerprint(t, "probe-client-effect"),
		unknown:     boundary == "unknown",
	}
	prepared := &preparedUploads{
		trackerIDs: []api.TrackerID{"BTN"},
		plan: api.UploadPlan{
			Revision:  2,
			Trackers:  []api.UploadPlanTracker{initialTracker},
			Status:    api.StageStatusReady,
			ExpiresAt: now.Add(time.Hour),
		},
		execution: execution,
		dryRun:    true,
	}
	prior := api.UploadDryRunResult{
		ID:                       "dry-run-btn-initial",
		ExplicitDryRun:           true,
		WorkflowID:               "workflow-btn-autofill",
		Revision:                 2,
		ProjectionSet:            api.TrackerReleaseProjectionSetRef{ID: "projections-btn", Revision: 1},
		Dupes:                    api.DupeAssessmentRef{ID: "dupes-btn", Revision: 1},
		Media:                    api.MediaArtifactSetRef{ID: "media-btn", Revision: 1},
		Descriptions:             api.DescriptionSetRef{ID: "descriptions-btn", Revision: 1},
		InputFingerprint:         testFingerprint(t, "btn-upload-input"),
		ClientInjectionRequested: true,
		TrackerIDs:               []api.TrackerID{"BTN"},
		Reports:                  uploadDryRunReports([]api.UploadPlanTracker{initialTracker}),
		Status:                   api.StageStatusBlocked,
		CreatedAt:                now,
	}
	state := State{
		OwnerID: testOwnerID,
		Workflow: api.ReleaseWorkflow{
			ID:                 prior.WorkflowID,
			FactInstructions:   api.ReleaseFactInstructionSnapshotRef{ID: "instructions", Revision: 1},
			Release:            &api.ReleaseSnapshotRef{ID: "release", Revision: 1},
			TrackerCatalog:     &api.TrackerCatalogSnapshotRef{ID: "catalog", Revision: 1},
			TrackerRuntime:     &api.TrackerRuntimeSnapshotRef{ID: "runtime", Revision: 1},
			Selection:          &api.TrackerSelectionRef{ID: "selection", Revision: 1},
			TrackerProjections: &prior.ProjectionSet,
			Dupes:              &prior.Dupes,
			Media:              &prior.Media,
			Descriptions:       &prior.Descriptions,
			Revision:           2,
			CreatedAt:          now,
			UpdatedAt:          now,
			Status:             api.WorkflowStatusBlocked,
			DryRun:             &api.UploadDryRunResultRef{ID: prior.ID, Revision: prior.Revision},
			RequiredActions:    []api.RequiredAction{action},
		},
		DryRuns:      map[api.UploadDryRunResultID]api.UploadDryRunResult{prior.ID: prior},
		ProcessEpoch: module.processEpoch,
	}
	if err := module.private.Put(
		testOwnerID,
		state.Workflow.ID,
		uploadPlanPrivateResourceID(prior.ID),
		prepared,
		prepared.plan.ExpiresAt,
	); err != nil {
		t.Fatalf("retain upload plan: %v", err)
	}
	ctx := t.Context()
	committedRevision := api.WorkflowRevision(3)
	composite := strings.HasPrefix(boundary, "composite")
	if composite {
		state.Composite = &compositeUploadSession{
			Version:               compositeUploadSessionVersion,
			RequestFingerprint:    testFingerprint(t, "composite-dry-run-decision"),
			Goal:                  api.WorkflowGoalDryRun,
			LastCommittedRevision: state.Workflow.Revision,
			Intent:                api.WorkflowIntent{UploadTrackerIDs: []api.TrackerID{"BTN"}},
		}
		committedRevision++ // The composite operation first binds its worker.
	}
	if _, _, err := repo.Create(ctx, testOwnerID, "", "", state); err != nil {
		t.Fatal(err)
	}
	execution.beforeDispatch = func(ctx context.Context) error {
		committed, loadErr := repo.Load(ctx, testOwnerID, prior.WorkflowID)
		if loadErr != nil {
			return loadErr
		}
		if committed.Workflow.Revision != committedRevision || committed.PendingDryRunInjection == nil ||
			committed.PendingDryRunInjection.OperationID == "" ||
			committed.PendingDryRunInjection.Effect.SemanticFingerprint != execution.fingerprint || slices.ContainsFunc(committed.Workflow.RequiredActions, func(candidate api.RequiredAction) bool {
			return candidate.ID == action.ID
		}) {
			return errors.New("SQLite decision not durably committed before dispatch")
		}
		current, err := module.Current(ctx, testOwnerID, prior.WorkflowID)
		if err != nil || current.Workflow.Revision != committedRevision || current.Operation == nil ||
			current.Operation.Status != api.StageStatusRunning {
			return errors.New("a query could not observe the committed phase without interrupting its active worker")
		}
		if boundary == "before-admission" {
			return errors.New("synthetic interruption after committing the decision")
		}
		return nil
	}
	switch boundary {
	case "retain", "composite-retain":
		module.private = failDecisionPlanRetention{module.private}
	case "expires-at-checkpoint":
		expiring := &expireDecisionPlan{Repository: repo, start: now}
		module.repository, module.clock = expiring, expiring
	case "save":
		module.repository = &failOnceSaveRepository{Repository: repo}
	case "terminal-save":
		module.repository = &failDecisionResultSave{
			Repository: repo,
			revision:   committedRevision,
			limit:      2,
		}
	case "composite-terminal-save", "before-admission":
		module.repository = &failDecisionResultSave{
			Repository: repo,
			revision:   committedRevision,
			limit:      1,
		}
	}
	cmd := resolveTrackerPreparationCommand{ResolveActionCommand{
		WorkflowID:       state.Workflow.ID,
		ExpectedRevision: 2,
		IdempotencyKey:   "answer",
		Answer: api.RequiredActionAnswer{
			ActionID:         action.ID,
			WorkflowRevision: 2,
			Confirmed:        new(true),
		},
	}}
	var operation api.WorkflowOperationStatus
	var feedback api.ReleaseWorkflowUploadFeedback
	if composite {
		feedback = api.ReleaseWorkflowUploadFeedback{
			Action:         api.ReleaseWorkflowUploadActionIdentity{ID: action.ID, WorkflowRevision: 2},
			IdempotencyKey: "answer",
			Response: api.ReleaseWorkflowUploadFeedbackResponse{
				Kind:               api.ReleaseWorkflowUploadFeedbackTrackerPreparation,
				TrackerPreparation: &api.ReleaseWorkflowUploadConfirmation{Confirmed: true},
			},
		}
		started, submitErr := module.SubmitUploadFeedback(ctx, testOwnerID, state.Workflow.ID, feedback)
		if submitErr != nil || started.Operation == nil {
			t.Fatalf("submit preparation feedback: %v", submitErr)
		}
		operation = *started.Operation
	} else {
		operation, err = module.Start(ctx, testOwnerID, cmd)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := module.waitForOperationCleanup(ctx, operation.ID); err != nil {
		t.Fatal(err)
	}
	if boundary == "success" || boundary == "composite" {
		result, err := module.Current(ctx, testOwnerID, state.Workflow.ID)
		if err != nil || execution.dispatches != 1 || result.DryRun == nil ||
			result.DryRun.Reports[0].ClientInjection.Status != api.StageStatusCompleted ||
			result.Operation == nil || result.Operation.Status != api.StageStatusCompleted {
			t.Fatalf("expected one successful injection after publication: err=%v dispatches=%d operation=%#v", err, execution.dispatches, result.Operation)
		}
		if boundary == "composite" {
			replayed, err := module.SubmitUploadFeedback(ctx, testOwnerID, state.Workflow.ID, feedback)
			if err != nil || replayed.Operation == nil || replayed.Operation.ID != operation.ID || execution.dispatches != 1 {
				t.Fatalf("replaying feedback dispatched again or lost its operation: %v", err)
			}
			feedback.Response.TrackerPreparation.Confirmed = false
			if _, err := module.SubmitUploadFeedback(ctx, testOwnerID, state.Workflow.ID, feedback); !errors.Is(err, ErrOperationConflict) {
				t.Fatalf("conflicting feedback reused committed operation: %v", err)
			}
		}
		return
	}
	if boundary == "before-admission" {
		committed, err := repo.Load(ctx, testOwnerID, state.Workflow.ID)
		if err != nil || committed.PendingDryRunInjection == nil {
			t.Fatalf("interruption lost the answered checkpoint before admission: %v", err)
		}
		_, err = repo.LoadLatestEffect(ctx, testOwnerID, state.Workflow.ID, api.WorkflowExternalEffectClientInjection, "dry-run:BTN", "")
		if !errors.Is(err, ErrWorkflowNotFound) || execution.dispatches != 0 {
			t.Fatalf("interruption before admission produced a receipt or dispatch: %v", err)
		}
		restarted, err := New(repo, NewMemoryPrivateResourceStore(), testPreparer(), WithClock(fixedClock{now: now.Add(time.Second)}))
		if err != nil {
			t.Fatal(err)
		}
		final, err := restarted.Current(ctx, testOwnerID, state.Workflow.ID)
		if err != nil || final.DryRun != nil || len(final.Workflow.RequiredActions) != 1 ||
			final.Workflow.RequiredActions[0].Kind != api.RequiredActionReprepare ||
			!strings.Contains(final.Workflow.RequiredActions[0].Prompt, "no completed client injection") {
			t.Fatalf("restart did not expose the interrupted decision safely: %v / %#v", err, final.Workflow.RequiredActions)
		}
		return
	}
	if boundary == "terminal-save" || boundary == "unknown" || boundary == "composite-terminal-save" {
		if execution.dispatches != 1 {
			t.Fatalf("expected one dispatch before fault, got %d", execution.dispatches)
		}
		committed, loadErr := repo.Load(ctx, testOwnerID, state.Workflow.ID)
		record, effectErr := repo.LoadLatestEffect(ctx, testOwnerID, state.Workflow.ID, api.WorkflowExternalEffectClientInjection, "dry-run:BTN", "")
		wantEffectStatus := api.WorkflowEffectStatusSucceeded
		if boundary == "unknown" {
			wantEffectStatus = api.WorkflowEffectStatusUnknown
		}
		if loadErr != nil || effectErr != nil || (committed.PendingDryRunInjection != nil) != (boundary == "terminal-save") ||
			record.OperationID != operation.ID || record.Status != wantEffectStatus || record.SemanticFingerprint != execution.fingerprint {
			t.Fatalf("answered checkpoint or client receipt lost: %v / %v / %s", loadErr, effectErr, record.Status)
		}
		reader := module
		if !composite {
			reader, err = New(repo, NewMemoryPrivateResourceStore(), testPreparer(), WithClock(fixedClock{now: now.Add(time.Second)}))
			if err != nil {
				t.Fatal(err)
			}
		}
		final, err := reader.Current(ctx, testOwnerID, state.Workflow.ID)
		if err != nil || final.DryRun != nil || len(final.Workflow.RequiredActions) != 1 || execution.dispatches != 1 {
			t.Fatalf("restart lost recovery or reused private plan: %v / %#v / %d", err, final.Workflow.RequiredActions, execution.dispatches)
		}
		action := final.Workflow.RequiredActions[0]
		if boundary != "unknown" {
			if action.Kind != api.RequiredActionReprepare || !strings.Contains(action.Prompt, "client injection completed") {
				t.Fatalf("restart lost completed injection outcome: %#v", action)
			}
		} else if action.Kind != api.RequiredActionReconcileSubmission || action.EffectID != record.EffectID ||
			action.EffectOperationID != record.OperationID {
			t.Fatalf("restart lost unknown outcome's exact reconciliation fence: %#v", action)
		}
		if composite && (final.Operation == nil || final.Operation.Status != api.StageStatusBlocked ||
			committed.Composite.ActiveOperationID != "") {
			t.Fatalf("composite recovery did not surface a usable blocked result: %#v", final.Operation)
		}
		persisted, err := repo.Load(ctx, testOwnerID, state.Workflow.ID)
		if err != nil || persisted.PendingDryRunInjection != nil || persisted.Workflow.Revision != final.Workflow.Revision {
			t.Fatalf("restart recovery was not retained: %v", err)
		}
		return
	}
	if execution.dispatches != 0 {
		t.Fatalf("workflow dispatched before the decision committed: %d", execution.dispatches)
	}
	stored, err := repo.Load(ctx, testOwnerID, state.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.LoadLatestEffect(ctx, testOwnerID, state.Workflow.ID, api.WorkflowExternalEffectClientInjection, "dry-run:BTN", "")
	if !errors.Is(err, ErrWorkflowNotFound) || execution.dispatches != 0 {
		t.Fatalf("execution attempted a client effect before committing: %v", err)
	}
	if boundary == "retain" || boundary == "composite-retain" || boundary == "expires-at-checkpoint" {
		if stored.Workflow.DryRun != nil || len(stored.Workflow.RequiredActions) != 1 ||
			stored.Workflow.RequiredActions[0].Kind != api.RequiredActionReprepare {
			t.Fatalf("lost private plan left no preparation recovery: %#v", stored.Workflow.RequiredActions)
		}
		return
	}
	if !slices.ContainsFunc(stored.Workflow.RequiredActions, func(current api.RequiredAction) bool {
		return current.ID == action.ID && current.Status == api.RequiredActionStatusPending
	}) {
		t.Fatal("uncommitted selection was shown as resolved")
	}
}

// Equal timestamps cannot let a known failure hide unresolved client authority.
func TestDryRunReceiptSelectionPreservesFenceAndExactSuccess(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"memory", "SQLite"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			type effectRepository interface {
				Repository
				DurabilityRepository
			}
			var repo effectRepository = NewMemoryRepository()
			ctx := t.Context()
			if name == "SQLite" {
				persistent, err := NewPersistentRepository(openActiveInputRecoveryRepository(ctx, t))
				if err != nil {
					t.Fatal(err)
				}
				repo = persistent
			}
			now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
			failed := api.ReleaseWorkflowEffectRecord{
				OwnerID:             testOwnerID,
				WorkflowID:          "tied-client-receipts",
				OperationID:         "first-operation",
				EffectID:            "effect-z",
				Kind:                string(api.WorkflowExternalEffectClientInjection),
				ScopeID:             "dry-run:BTN",
				SemanticFingerprint: testFingerprint(t, "tied receipt"),
				StartedAt:           now,
				UpdatedAt:           now,
				Status:              api.WorkflowEffectStatusStarted,
			}
			if _, _, err := repo.Create(ctx, testOwnerID, "", testFingerprint(t, "create tied receipts"), State{
				OwnerID: testOwnerID,
				Workflow: api.ReleaseWorkflow{
					ID:        failed.WorkflowID,
					Revision:  1,
					Status:    api.WorkflowStatusActive,
					CreatedAt: now,
					UpdatedAt: now,
				},
			}); err != nil {
				t.Fatal(err)
			}
			if _, _, err := repo.BeginEffect(ctx, failed); err != nil {
				t.Fatal(err)
			}
			completed := failed
			completed.CompletedAt = &now
			if err := repo.CompleteEffect(ctx, api.WorkflowEffectStatusFailed, completed); err != nil {
				t.Fatal(err)
			}
			originalCompletion := now
			loaded, err := repo.LoadLatestEffect(ctx, failed.OwnerID, failed.WorkflowID, api.WorkflowExternalEffectClientInjection, failed.ScopeID, failed.SemanticFingerprint)
			if err != nil || loaded.CompletedAt == nil || !loaded.CompletedAt.Equal(originalCompletion) {
				t.Fatalf("load completed receipt: %#v, %v", loaded, err)
			}
			*loaded.CompletedAt = now.Add(time.Second)
			loaded, err = repo.LoadLatestEffect(ctx, failed.OwnerID, failed.WorkflowID, api.WorkflowExternalEffectClientInjection, failed.ScopeID, failed.SemanticFingerprint)
			if err != nil || loaded.CompletedAt == nil || !loaded.CompletedAt.Equal(originalCompletion) {
				t.Fatalf("editing the loaded receipt changed stored completion time: %#v, %v", loaded, err)
			}
			active := failed
			active.OperationID, active.EffectID = "second-operation", "effect-a"
			if _, _, err := repo.BeginEffect(ctx, active); err != nil {
				t.Fatal(err)
			}
			retry := failed
			retry.OperationID, retry.EffectID = "third-operation", "effect-retry"
			for _, status := range []api.WorkflowEffectStatus{api.WorkflowEffectStatusStarted, api.WorkflowEffectStatusUnknown} {
				if status == api.WorkflowEffectStatusUnknown {
					if err := repo.MarkOperationEffectsUnknown(ctx, active.OwnerID, active.WorkflowID, active.OperationID, now); err != nil {
						t.Fatal(err)
					}
				}
				blocking, _, err := repo.BeginEffect(ctx, retry)
				if !errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) || blocking.EffectID != active.EffectID || blocking.Status != status {
					t.Fatalf("%s receipt did not block another attempt: %#v, %v", status, blocking, err)
				}
			}
			receipt := api.WorkflowExternalEffectReceipt{EffectID: active.EffectID, OperationID: active.OperationID}
			if err := repo.ResolveEffectUnknown(ctx, active.OwnerID, active.WorkflowID, api.WorkflowExternalEffectClientInjection, active.ScopeID, now, receipt); err != nil {
				t.Fatal(err)
			}
			if _, reused, err := repo.BeginEffect(ctx, retry); err != nil || reused {
				t.Fatalf("exact reconciliation did not release the scope: reused=%v err=%v", reused, err)
			}
			retry.CompletedAt = &now
			if err := repo.CompleteEffect(ctx, api.WorkflowEffectStatusSucceeded, retry); err != nil {
				t.Fatal(err)
			}
			loaded, err = repo.LoadLatestEffect(ctx, failed.OwnerID, failed.WorkflowID, api.WorkflowExternalEffectClientInjection, failed.ScopeID, failed.SemanticFingerprint)
			if err != nil || loaded.EffectID != retry.EffectID || loaded.Status != api.WorkflowEffectStatusSucceeded {
				t.Fatalf("recovery lost the tied matching success: %#v, %v", loaded, err)
			}
			different := failed
			different.OperationID, different.EffectID = "different-operation", "effect-different"
			if got, reused, err := repo.BeginEffect(ctx, different); err != nil || !reused || got.EffectID != retry.EffectID {
				t.Fatalf("admission lost the tied matching success: %#v, reused=%t, %v", got, reused, err)
			}
			different.SemanticFingerprint = testFingerprint(t, "different identity")
			different.StartedAt = now.Add(time.Second)
			different.UpdatedAt = different.StartedAt
			if _, reused, err := repo.BeginEffect(ctx, different); err != nil || reused {
				t.Fatalf("unrelated success prevented fresh admission: reused=%t, %v", reused, err)
			}
			request := failed
			request.OperationID, request.EffectID = "fourth-operation", "effect-fourth"
			if got, _, err := repo.BeginEffect(ctx, request); !errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) || got.EffectID != different.EffectID {
				t.Fatalf("exact success hid unresolved different authority: %#v, %v", got, err)
			}
			different.CompletedAt = new(different.UpdatedAt)
			if err := repo.CompleteEffect(ctx, api.WorkflowEffectStatusFailed, different); err != nil {
				t.Fatal(err)
			}
			loaded, err = repo.LoadLatestEffect(ctx, request.OwnerID, request.WorkflowID,
				api.WorkflowExternalEffectClientInjection, request.ScopeID, request.SemanticFingerprint)
			if err != nil || loaded.EffectID != retry.EffectID || loaded.Status != api.WorkflowEffectStatusSucceeded {
				t.Errorf("recovery lost matching success behind later unrelated failure: %#v, %v", loaded, err)
			}
			if got, reused, err := repo.BeginEffect(ctx, request); err != nil || !reused || got.EffectID != retry.EffectID {
				t.Errorf("admission lost matching success behind later unrelated failure: %#v, reused=%t, %v", got, reused, err)
			}
		})
	}
}
