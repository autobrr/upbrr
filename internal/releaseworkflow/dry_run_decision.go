// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

// committedDryRunReporter permits only the effect bound into the saved decision.
type committedDryRunReporter struct {
	api.WorkflowExternalEffectReporter
	effect api.WorkflowExternalEffect
}

func (r committedDryRunReporter) Begin(ctx context.Context, effect api.WorkflowExternalEffect) (api.WorkflowExternalEffectReceipt, error) {
	if effect != r.effect {
		return api.WorkflowExternalEffectReceipt{}, fmt.Errorf("%w: client injection authority changed after the preparation decision", ErrInvalidTransition)
	}
	receipt, err := r.WorkflowExternalEffectReporter.Begin(ctx, effect)
	if err != nil {
		return receipt, fmt.Errorf("admit committed dry-run injection: %w", err)
	}
	return receipt, nil
}

// continueDryRunDecision runs only after the answered checkpoint has committed.
// It publishes a new report instead of mutating the committed checkpoint.
func (m *Module) continueDryRunDecision(
	ctx context.Context,
	ownerID string,
	state *State,
	pending *pendingDryRunInjection,
	now time.Time,
) (CommandResult, error) {
	ref := state.Workflow.DryRun
	receipt, hasReceipt := state.Receipts[pending.ReceiptKey]
	captured, ok := state.DryRuns[pending.Ref.ID]
	if !hasReceipt || !ok || ref == nil || *ref != pending.Ref || state.Workflow.Revision != ref.Revision || captured.Revision != ref.Revision {
		return CommandResult{}, fmt.Errorf("%w: committed dry-run decision authority is stale", ErrInvalidTransition)
	}
	reporter, ok := api.WorkflowExternalEffectReporterFromContext(ctx)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: committed dry-run decision requires a durable workflow operation", ErrInvalidTransition)
	}
	resourceID := uploadPlanPrivateResourceID(ref.ID)
	value, err := m.private.Consume(ownerID, state.Workflow.ID, resourceID, now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow continue committed dry-run decision: %w", err)
	}
	prepared, ok := value.(*preparedUploads)
	if !ok || prepared == nil || !prepared.dryRun || prepared.execution == nil || !prepared.plan.ExpiresAt.After(now) {
		releasePrivateResource(value)
		return CommandResult{}, fmt.Errorf("%w: committed dry-run decision requires a fresh exact plan", ErrInvalidTransition)
	}
	continuation, ok := prepared.execution.(ResolvedDryRunClientInjection)
	if !ok {
		releasePrivateResource(prepared)
		return CommandResult{}, fmt.Errorf("%w: retained plan cannot continue client injection", ErrInvalidTransition)
	}
	retained := false
	defer func() {
		if !retained {
			_ = prepared.Release()
		}
	}()
	index := slices.IndexFunc(prepared.plan.Trackers, func(candidate api.UploadPlanTracker) bool {
		return candidate.TrackerID == pending.TrackerID
	})
	if index < 0 {
		return CommandResult{}, fmt.Errorf("%w: committed dry-run decision no longer matches its tracker", ErrInvalidTransition)
	}
	ctx = api.WithWorkflowExternalEffectReporter(ctx, committedDryRunReporter{reporter, pending.Effect})
	tracker, err := continuation.CompleteDryRunInjection(ctx, pending.TrackerID, pending.Effect)
	if err != nil {
		return CommandResult{}, fmt.Errorf("continue committed dry-run injection: %w", err)
	}
	if tracker.TrackerID != pending.TrackerID {
		return CommandResult{}, errors.New("release workflow continued dry-run tracker does not match committed decision")
	}
	prepared.plan.Trackers[index] = tracker
	refreshDecisionPlanStatus(&prepared.plan)
	revision := state.Workflow.Revision + 1
	prepared.plan.Revision = revision
	id, err := m.newID("upload_dry_run")
	if err != nil {
		return CommandResult{}, err
	}
	captured.ID = api.UploadDryRunResultID(id)
	captured.Revision = revision
	captured.CreatedAt = now
	captured.Reports = uploadDryRunReports(prepared.plan.Trackers)
	captured.SucceededCount, captured.FailedCount, captured.SkippedCount, captured.Status = reduceUploadDryRunReports(captured.Reports)
	if err := captured.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish continued dry run: %w", err)
	}
	actions, err := m.stampUploadPlanActions(prepared.plan, revision, now)
	if err != nil {
		return CommandResult{}, err
	}
	reconcile, failures, err := m.reconcileActionsForDryRun(captured, revision, now)
	if err != nil {
		return CommandResult{}, err
	}
	setWorkflowStageStatus(&state.Workflow, captured.Status, slices.Concat(actions, reconcile), failures)
	state.Workflow.Revision = revision
	state.Workflow.UpdatedAt = now
	state.Workflow.DryRun = &api.UploadDryRunResultRef{ID: captured.ID, Revision: revision}
	if state.Composite != nil && state.Composite.ActiveOperationID == pending.OperationID {
		state.Composite.LastCommittedRevision = revision
	}
	state.DryRuns[captured.ID] = captured
	state.PendingDryRunInjection = nil
	result := CommandResult{
		Workflow:    state.Workflow,
		DryRun:      &captured,
		InputReview: inputReviewContext(state),
	}
	state.Receipts[pending.ReceiptKey] = commandReceipt{Fingerprint: receipt.Fingerprint, Result: result}
	if err := state.Workflow.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow validate continued dry run: %w", err)
	}
	finishedResourceID := uploadPlanPrivateResourceID(captured.ID)
	if err := m.private.Put(ownerID, state.Workflow.ID, finishedResourceID, prepared, prepared.plan.ExpiresAt); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow retain continued dry-run plan: %w", err)
	}
	retained = true
	if err := m.repository.Save(context.WithoutCancel(ctx), ownerID, ref.Revision, *state); err != nil {
		// Leave the exact plan until its TTL: the terminal write may have
		// committed even if the caller did not receive confirmation.
		return CommandResult{}, fmt.Errorf("release workflow save continued dry run: %w", err)
	}
	return cloneCommandResult(result)
}

func refreshDecisionPlanStatus(plan *api.UploadPlan) {
	skipped := 0
	for _, candidate := range plan.Trackers {
		if candidate.Eligible && candidate.Status == api.StageStatusReady {
			plan.Status = api.StageStatusReady
			return
		}
		if candidate.Status == api.StageStatusSkipped {
			skipped++
		}
	}
	plan.Status = api.StageStatusBlocked
	if skipped > 0 && skipped == len(plan.Trackers) {
		plan.Status = api.StageStatusSkipped
	}
}

// settleDryRunDecision reconciles a phase the caller owns after dispatch has
// returned. Reloading also handles an ambiguous error on the terminal save.
func (m *Module) settleDryRunDecision(
	ctx context.Context, ownerID string, workflowID api.WorkflowID, pending *pendingDryRunInjection,
) (CommandResult, error) {
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow reload preparation decision: %w", err)
	}
	if state.PendingDryRunInjection != nil {
		if *state.PendingDryRunInjection != *pending {
			return CommandResult{}, ErrRevisionConflict
		}
		expected := state.Workflow.Revision
		recovered, err := m.recoverDryRunDecision(ctx, ownerID, &state, expected+1, m.clock.Now().UTC(), pending.OperationID)
		if err != nil {
			return CommandResult{}, err
		}
		if !recovered {
			return CommandResult{}, ErrOperationConflict
		}
		if err := m.repository.Save(ctx, ownerID, expected, state); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow save preparation recovery: %w", err)
		}
	}
	receipt, ok := state.Receipts[pending.ReceiptKey]
	if !ok {
		return CommandResult{}, ErrInvalidTransition
	}
	return cloneCommandResult(receipt.Result)
}

// recoverDryRunDecision materializes recovery only after the deciding worker
// has stopped, or after the owning caller's dispatch has returned.
func (m *Module) recoverDryRunDecision(
	ctx context.Context,
	ownerID string,
	state *State,
	revision api.WorkflowRevision,
	now time.Time,
	settledOperation api.WorkflowOperationID,
) (bool, error) {
	pending := state.PendingDryRunInjection
	if pending == nil {
		return false, nil
	}
	workflow := &state.Workflow
	if settledOperation == "" || settledOperation != pending.OperationID {
		operation, err := m.operations.LoadOperation(ctx, ownerID, workflow.ID, pending.OperationID)
		if err != nil && !errors.Is(err, ErrWorkflowNotFound) {
			return false, fmt.Errorf("release workflow load preparation operation: %w", err)
		}
		if err == nil && !isTerminalProgressStatus(operation.Status.Status) {
			return false, nil
		}
	}
	receipt, ok := state.Receipts[pending.ReceiptKey]
	if !ok || receipt.Result.DryRun == nil ||
		receipt.Result.DryRun.ID != pending.Ref.ID || receipt.Result.DryRun.Revision != pending.Ref.Revision {
		return false, fmt.Errorf("%w: committed dry-run decision receipt is unavailable", ErrInvalidTransition)
	}
	record, err := m.durability.LoadLatestEffect(ctx, ownerID, workflow.ID, pending.Effect.Kind, pending.Effect.ScopeID, pending.Effect.SemanticFingerprint)
	if err != nil && !errors.Is(err, ErrWorkflowNotFound) {
		return false, fmt.Errorf("release workflow read preparation injection receipt: %w", err)
	}
	if record.Status == api.WorkflowEffectStatusStarted || record.Status == api.WorkflowEffectStatusUnknown {
		action, err := m.newReconcileAction(
			revision, now, pending.TrackerID, pending.Effect.Kind, pending.Effect.ScopeID,
			"The preparation decision was saved, but its client injection outcome is uncertain. Verify the client before retrying.",
		)
		if err != nil {
			return false, err
		}
		action.EffectID = record.EffectID
		action.EffectOperationID = record.OperationID
		workflow.RequiredActions = append(workflow.RequiredActions, action)
		workflow.Failures = append(workflow.Failures, api.WorkflowFailure{
			TrackerID: pending.TrackerID,
			Resource:  pending.Effect.ScopeID,
			Failure: api.OperationFailure{
				Code:      api.OperationFailureUnknownOutcome,
				Operation: api.OperationKindClientInjection,
				Message:   action.Prompt,
				Recovery:  api.OperationRecoveryReviewAgain,
			},
		})
	} else {
		message := "The preparation decision was saved, but no completed client injection was recorded. Prepare again to continue."
		if record.SemanticFingerprint == pending.Effect.SemanticFingerprint {
			switch {
			case record.Status == api.WorkflowEffectStatusSucceeded:
				message = "The preparation decision was saved and client injection completed. Prepare again to continue."
			case record.Status == api.WorkflowEffectStatusFailed && record.OperationID == pending.OperationID:
				message = "The preparation decision was saved, but client injection failed. Prepare again to continue."
			}
		}
		id, err := m.newID("action")
		if err != nil {
			return false, err
		}
		workflow.RequiredActions = append(workflow.RequiredActions, api.RequiredAction{
			ID:               api.RequiredActionID(id),
			Kind:             api.RequiredActionReprepare,
			Status:           api.RequiredActionStatusPending,
			WorkflowRevision: revision,
			Prompt:           message,
			CreatedAt:        now,
		})
	}
	workflow.RequiredActions = slices.DeleteFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionResolveTrackerPreparation
	})
	for index := range workflow.RequiredActions {
		workflow.RequiredActions[index].WorkflowRevision = revision
	}
	workflow.DryRun = nil
	workflow.Revision = revision
	workflow.UpdatedAt = now
	workflow.Status = api.WorkflowStatusBlocked
	if state.Composite != nil && state.Composite.ActiveOperationID == pending.OperationID {
		if settledOperation == "" {
			state.Composite.ActiveOperationID = ""
		}
		state.Composite.LastCommittedRevision = revision
	}
	state.PendingDryRunInjection = nil
	receipt.Result = CommandResult{Workflow: *workflow, InputReview: inputReviewContext(state)}
	state.Receipts[pending.ReceiptKey] = receipt
	if err := workflow.Validate(); err != nil {
		return false, fmt.Errorf("release workflow validate preparation recovery: %w", err)
	}
	return true, nil
}
