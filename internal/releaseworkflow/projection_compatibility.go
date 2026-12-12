// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

func (m *Module) staleTrackerPolicies(state State) ([]api.TrackerID, error) {
	// Confirmed/uncertain external outcomes retain their existing reconciliation
	// authority. The submission preparation fence still rejects obsolete names.
	if configImpactCompletedWorkflow(&state) || state.Workflow.Status == api.WorkflowStatusCanceled ||
		state.Workflow.UploadResult != nil || state.Workflow.TrackerProjections == nil ||
		slices.ContainsFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionReconcileSubmission && action.Status == api.RequiredActionStatusPending
		}) {
		return nil, nil
	}
	checker, ok := m.trackerProjector.(TrackerProjectionPolicyChecker)
	if !ok {
		return nil, nil
	}
	projection := currentSnapshot(state.Projections, state.Workflow.TrackerProjections.ID)
	if projection == nil {
		return nil, nil
	}
	selected := make([]api.TrackerID, 0, len(projection.Projections))
	for _, lane := range projection.Projections {
		selected = append(selected, lane.TrackerID)
	}
	var catalog api.TrackerCatalogSnapshot
	if ref := state.Workflow.TrackerCatalog; ref != nil {
		if retained := currentSnapshot(state.Catalogs, ref.ID); retained != nil {
			catalog = *retained
		}
	}
	stale, err := checker.StaleTrackerPolicies(catalog, withoutConfirmedSubmissions(selected, state.Workflow.SubmissionExclusions))
	if err != nil {
		return nil, fmt.Errorf("release workflow check retained tracker policies: %w", err)
	}
	return stale, nil
}

func (m *Module) recheckReconciledTrackerPolicies(state *State, revision api.WorkflowRevision, now time.Time) error {
	stale, err := m.staleTrackerPolicies(*state)
	if err != nil {
		return err
	}
	if len(stale) > 0 {
		invalidateStaleTrackerPolicies(state, stale, revision, now)
	}
	return nil
}

func invalidateStaleTrackerPolicies(state *State, stale []api.TrackerID, revision api.WorkflowRevision, now time.Time) {
	markStaleTrackerProjections(state, stale, revision, now, true)
}

func markStaleTrackerProjections(
	state *State,
	stale []api.TrackerID,
	revision api.WorkflowRevision,
	now time.Time,
	invalidateDownstream bool,
) *api.TrackerReleaseProjectionSet {
	if state == nil || state.Workflow.TrackerProjections == nil || len(stale) == 0 {
		return nil
	}
	previous, ok := state.Projections[state.Workflow.TrackerProjections.ID]
	if !ok {
		return nil
	}
	if !invalidateDownstream && previous.Status == api.StageStatusStale &&
		!slices.ContainsFunc(previous.Projections, func(lane api.TrackerReleaseProjection) bool {
			return slices.Contains(stale, lane.TrackerID) && lane.Readiness != api.ReadinessStatusStale
		}) {
		return &previous
	}
	next := previous
	next.ID = api.TrackerReleaseProjectionSetID(fmt.Sprintf("policy-projections-%s-%d", previous.ID, revision))
	next.Revision, next.CreatedAt = revision, now
	next.Projections = slices.Clone(previous.Projections)
	for index := range next.Projections {
		lane := &next.Projections[index]
		if slices.Contains(stale, lane.TrackerID) {
			lane.Readiness = api.ReadinessStatusStale
			lane.DupeReady, lane.UploadReady = false, false
		}
	}
	next.Status, next.Preflight = api.StageStatusStale, nil
	next.RequiredActions = filterConfigImpactActions(next.RequiredActions, stale)
	next.Failures = filterConfigImpactFailures(next.Failures, stale)
	state.Projections[next.ID] = next
	state.Workflow.TrackerProjections = &api.TrackerReleaseProjectionSetRef{ID: next.ID, Revision: revision}
	state.Workflow.RequiredActions = filterConfigImpactActions(state.Workflow.RequiredActions, stale)
	if invalidateDownstream {
		invalidatePreflightAndDownstream(&state.Workflow)
	}
	return &next
}

func isExpiredRuleFailure(failure api.WorkflowFailure) bool {
	return failure.Failure.Code == api.OperationFailureConfirmationRequired &&
		failure.Failure.Recovery == api.OperationRecoveryReviewAgain
}

func isExpiredRuleError(err error) bool {
	if !errors.Is(err, ErrInvalidTransition) {
		return false
	}
	failure, ok := api.AsOperationFailure(err)
	return ok && failure.Code == api.OperationFailureConfirmationRequired &&
		failure.Recovery == api.OperationRecoveryReviewAgain
}

func dryRunHasExpiredRuleFailure(snapshot api.UploadDryRunResult) bool {
	return slices.ContainsFunc(snapshot.Reports, func(report api.TrackerDryRunReport) bool {
		return slices.ContainsFunc(report.Failures, isExpiredRuleFailure)
	})
}

func expiredRuleFailureForTracker(trackers []api.UploadPlanTracker, trackerID api.TrackerID) (api.OperationFailure, bool) {
	for _, tracker := range trackers {
		if tracker.TrackerID != trackerID {
			continue
		}
		for _, failure := range tracker.Failures {
			if isExpiredRuleFailure(failure) {
				return failure.Failure, true
			}
		}
	}
	return api.OperationFailure{}, false
}

func appendExpiredRuleFailures(
	expired []api.TrackerID,
	failures []api.WorkflowFailure,
	trackerID api.TrackerID,
	candidate []api.WorkflowFailure,
) ([]api.TrackerID, []api.WorkflowFailure) {
	for _, failure := range candidate {
		if !isExpiredRuleFailure(failure) {
			continue
		}
		failures = append(failures, failure)
		if !slices.Contains(expired, trackerID) {
			expired = append(expired, trackerID)
		}
	}
	return expired, failures
}
