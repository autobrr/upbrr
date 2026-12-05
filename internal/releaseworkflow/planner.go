// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/metadata"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/pkg/api"
)

// Continue advances at most one backend-owned transition toward a desired goal.
// Repeated calls plus Current polling are the complete adapter orchestration contract.
// Matching preparation inputs restore the persisted generation before downstream work.
// Incompatible retained contracts require explicit preparation before continuation;
// continuation never rebuilds them or authorizes external effects implicitly.
// New workflows default to post-dupe-gate tracker decisions unless the context
// supplies an explicit tracker decision mode.
func (m *Module) Continue(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
) (CommandResult, error) {
	if m.liveTest != nil {
		if request.Goal == api.WorkflowGoalUploaded {
			m.logger.Warnf("workflow: operation=upload_execute state=blocked reason=live_test")
			return CommandResult{}, fmt.Errorf("live-test workflow goal: %w", m.liveTest.RejectRequest(api.OperationKindUploadExecute))
		}
		request.Intent.NoSeed = true
	}
	if err := request.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow continue: %w", err)
	}
	if request.Intent.Descriptions != nil {
		var err error
		ctx, err = m.withRunLogLevel(ctx, request.Intent.Descriptions.Options.RunLogLevel)
		if err != nil {
			return CommandResult{}, err
		}
	}
	if request.Authority == nil && hasConfirmedNameProjectionInstruction(request.Intent.ProjectionInstructions) {
		return CommandResult{}, fmt.Errorf("%w: confirmed tracker name authority is server-owned", ErrInvalidTransition)
	}
	trackerAnswers, err := normalizeTrackerInputAnswers(request.Intent.TrackerInputAnswers)
	if err != nil {
		return CommandResult{}, err
	}
	request.Intent.TrackerInputAnswers = trackerAnswers
	if request.Authority == nil {
		if m.activeInputs != nil {
			if request.Intent.Preparation == nil {
				return CommandResult{}, api.ErrPreparationSourceRequired
			}
			slot, err := m.ActiveInput(ctx, ownerID)
			if err != nil {
				return CommandResult{}, err
			}
			input, err := m.PreparationForInputOpen(ctx, slot, *request.Intent.Preparation)
			if err != nil {
				return CommandResult{}, err
			}
			opened, err := m.OpenInput(ctx, ownerID, OpenInputRequest{
				ExpectedRevision:    slot.Revision,
				Input:               input,
				CorrectionPatch:     request.Intent.CorrectionPatch,
				IdempotencyKey:      request.IdempotencyKey,
				TrackerDecisionMode: trackerDecisionModeFromContext(ctx, TrackerDecisionModePostDupeGate),
			})
			if err != nil {
				return CommandResult{}, err
			}
			openedResult := CommandResult{Workflow: api.ReleaseWorkflow{ID: opened.WorkflowID}}
			ctx, err = m.activeMutationContext(ctx, ownerID, opened.WorkflowID)
			if err != nil {
				return openedResult, err
			}
			if err := m.acceptContinuationIntent(ctx, ownerID, opened.WorkflowID, request); err != nil {
				return openedResult, err
			}
			current, err := m.Current(ctx, ownerID, opened.WorkflowID)
			if err != nil {
				return openedResult, err
			}
			return current, nil
		}
		instructions := request.Intent.FactInstructions
		sourcePath := ""
		if instructions == nil && request.Intent.Preparation != nil {
			instructions = &request.Intent.Preparation.Instructions
		}
		if request.Intent.Preparation != nil {
			sourcePath = request.Intent.Preparation.SourcePath
		}
		created, err := m.Execute(ctx, ownerID, CreateWorkflowCommand{
			SourcePath:          sourcePath,
			Instructions:        *instructions,
			IdempotencyKey:      continuationIdempotencyKey(request.IdempotencyKey, "create", 0),
			TrackerDecisionMode: trackerDecisionModeFromContext(ctx, TrackerDecisionModePostDupeGate),
		})
		if err != nil {
			return CommandResult{}, err
		}
		if err := m.acceptContinuationIntent(ctx, ownerID, created.Workflow.ID, request); err != nil {
			return CommandResult{}, err
		}
		return m.Current(ctx, ownerID, created.Workflow.ID)
	}

	authority := *request.Authority
	ctx, err = m.activeMutationContext(ctx, ownerID, authority.WorkflowID)
	if err != nil {
		return CommandResult{}, err
	}
	current, err := m.Current(ctx, ownerID, authority.WorkflowID)
	if err != nil {
		return CommandResult{}, err
	}
	if current.Workflow.Revision != authority.ExpectedRevision {
		return CommandResult{}, ErrRevisionConflict
	}
	state, err := m.repository.Load(ctx, ownerID, authority.WorkflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow continue load tracker decision policy: %w", err)
	}
	// The first continuation admits the input before a later request collects
	// it. Carry that admission's one-shot freshness across the transport boundary.
	if m.activeInputs != nil && current.Release == nil && state.PreparationInput != nil && request.Intent.Preparation != nil &&
		!request.Intent.Preparation.ExternalFreshness.RequiresRefresh() {
		input := *request.Intent.Preparation
		input.ExternalFreshness = state.PreparationInput.ExternalFreshness
		request.Intent.Preparation = &input
	}
	if err := validateConfirmedNameProjectionInstructions(&state, request.Intent.ProjectionInstructions); err != nil {
		return CommandResult{}, err
	}
	if err := consumeAcceptedCorrectionPatch(&request, current, state); err != nil {
		return CommandResult{}, err
	}
	if !trackerInputAnswersChanged(state.TrackerInputAnswers, request.Intent.TrackerInputAnswers) {
		request.Intent.TrackerInputAnswers = nil
	}
	trackerDecisionMode := normalizeTrackerDecisionMode(state.TrackerDecisionMode)
	if err := m.acceptContinuationIntent(ctx, ownerID, authority.WorkflowID, request); err != nil {
		return CommandResult{}, err
	}
	request.Intent.TrackerIDs = workflowTrackerScope(&state, request.Intent.TrackerIDs)
	if request.Approval != nil { //nolint:staticcheck // Reject retained v1 authority explicitly.
		return CommandResult{}, fmt.Errorf("%w: final upload approval is no longer accepted", ErrInvalidTransition)
	}
	if current.Operation != nil && !isTerminalProgressStatus(current.Operation.Status) {
		return current, nil
	}
	if current.Workflow.Status == api.WorkflowStatusCanceled {
		return current, nil
	}
	if request.Goal == api.WorkflowGoalTrackersProjected {
		return m.continueTrackerProjection(ctx, ownerID, request, current)
	}
	if request.Intent.Preparation != nil && request.Intent.Preparation.Force && current.Release != nil &&
		(!continuationPreparationSatisfied(current.Release, request.Intent.Preparation) || requireCompatibleContinuationPreparation(current.Release) != nil) {
		operation, startErr := m.Start(ctx, ownerID, ResetReleaseCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Input:            *request.Intent.Preparation,
			IdempotencyKey: continuationIdempotencyKey(
				request.IdempotencyKey,
				"reprepare",
				current.Workflow.Revision,
			),
		})
		if startErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow continue reprepare: %w", startErr)
		}
		accepted, currentErr := m.Current(ctx, ownerID, operation.WorkflowID)
		accepted.PreparationOperationID = operation.ID
		return accepted, currentErr
	}
	if err := requireCompatibleContinuationPreparation(current.Release); err != nil {
		return CommandResult{}, err
	}

	if updated, handled, factsErr := m.reconcileContinuationFacts(ctx, ownerID, request, current); handled || factsErr != nil {
		return updated, factsErr
	}
	if updated, handled, answerErr := m.resolveContinuationAnswer(
		ctx,
		ownerID,
		request,
		current,
		trackerDecisionMode,
	); handled || answerErr != nil {
		return updated, answerErr
	}
	if current.Release != nil && current.FactInstructions != nil {
		correctionsCurrent, correctionErr := m.preparer.CorrectionsCurrent(
			ctx,
			current.Release.Release.Source.SourcePath,
			current.FactInstructions.CorrectionRevision,
		)
		if correctionErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow check current corrections: %w", correctionErr)
		}
		if !correctionsCurrent {
			input := request.Intent.Preparation
			if input == nil {
				input = state.PreparationInput
			}
			if input == nil {
				return CommandResult{}, fmt.Errorf("%w: preparation input unavailable for changed corrections", ErrInvalidTransition)
			}
			operation, startErr := m.Start(ctx, ownerID, PrepareReleaseCommand{
				WorkflowID:       current.Workflow.ID,
				ExpectedRevision: current.Workflow.Revision,
				Input:            *input,
				TrackerIDs:       request.Intent.TrackerIDs,
				IdempotencyKey:   continuationIdempotencyKey(request.IdempotencyKey, "refresh-corrections", current.Workflow.Revision),
			})
			if startErr != nil {
				return CommandResult{}, fmt.Errorf("release workflow refresh changed corrections: %w", startErr)
			}
			accepted, currentErr := m.Current(ctx, ownerID, operation.WorkflowID)
			accepted.PreparationOperationID = operation.ID
			return accepted, currentErr
		}
	}
	if command, stage, required, enrichmentErr := m.planSelectionDemandRefresh(ctx, state, request, current); enrichmentErr != nil {
		return CommandResult{}, enrichmentErr
	} else if required {
		operation, startErr := m.Start(ctx, ownerID, command)
		if startErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow continue %s: %w", stage, startErr)
		}
		accepted, currentErr := m.Current(ctx, ownerID, operation.WorkflowID)
		accepted.PreparationOperationID = operation.ID
		return accepted, currentErr
	}
	if command, refreshErr := m.planCatalogRefresh(request, current, m.clock.Now().UTC()); refreshErr != nil {
		return CommandResult{}, refreshErr
	} else if command != nil {
		// Match the original optional request before selecting saved inputs, which
		// can contain effective facts resolved after the request was fingerprinted.
		if continuationPreparationSatisfied(current.Release, request.Intent.Preparation) {
			input := request.Intent.Preparation
			if input == nil {
				input = state.PreparationInput
			}
			if input != nil {
				effective := *input
				applyTorrentSourceSelection(&state, &effective)
				if err := m.hydrateContinuationPreparedRelease(ctx, ownerID, current, effective, state.PreparationDemand); err != nil {
					return CommandResult{}, err
				}
			}
		}
		operation, startErr := m.Start(ctx, ownerID, command)
		if startErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow refresh projection catalog: %w", startErr)
		}
		return m.Current(ctx, ownerID, operation.WorkflowID)
	}
	if request.TrackerApproval != nil && !duplicateSearchModeChanged(current.Dupes, request.Intent.SkipRemoteDuplicates) {
		result, approveErr := m.Execute(ctx, ownerID, ApproveTrackersCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Approval:         *request.TrackerApproval,
			IdempotencyKey: continuationIdempotencyKey(
				request.IdempotencyKey,
				"approve-trackers",
				current.Workflow.Revision,
			),
		})
		if approveErr != nil {
			return CommandResult{}, approveErr
		}
		return m.Current(ctx, ownerID, result.Workflow.ID)
	}
	assessmentsCurrent := continuationAssessmentGoalCurrent(current, request.Goal, m.clock.Now().UTC())
	if assessmentsCurrent && !duplicateSearchModeChanged(current.Dupes, request.Intent.SkipRemoteDuplicates) &&
		slices.ContainsFunc(current.Continuation.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionApproveTrackers && action.Status == api.RequiredActionStatusPending
		}) {
		return current, nil
	}
	if assessmentsCurrent && continuationGoalReached(current, request) {
		return current, nil
	}
	if refreshed, handled, _, refreshErr := m.recoverPersistedMediaForContinuation(
		ctx,
		ownerID,
		request,
		current,
		m.clock.Now().UTC(),
	); handled || refreshErr != nil {
		return refreshed, refreshErr
	}
	command, stage := m.planContinuationCommand(request, current, m.clock.Now().UTC(), 0)
	if command == nil {
		if stage == "hdr-selection-required" || stage == "hdr-analysis-failed" {
			return CommandResult{}, requestedHDRFailure(stage, current, request.Intent.HDRAnalysis)
		}
		return current, nil
	}
	if current.Release != nil && request.Intent.Preparation != nil &&
		continuationPreparationSatisfied(current.Release, request.Intent.Preparation) {
		effective := *request.Intent.Preparation
		applyTorrentSourceSelection(&state, &effective)
		if err := m.hydrateContinuationPreparedRelease(ctx, ownerID, current, effective, state.PreparationDemand); err != nil {
			return CommandResult{}, err
		}
	}
	if decision, ok := command.(DecideDuplicatesCommand); ok {
		result, executeErr := m.Execute(ctx, ownerID, decision)
		if executeErr != nil {
			return CommandResult{}, executeErr
		}
		return m.Current(ctx, ownerID, result.Workflow.ID)
	}
	operation, err := m.Start(ctx, ownerID, command)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow continue %s: %w", stage, err)
	}
	accepted, currentErr := m.Current(ctx, ownerID, operation.WorkflowID)
	if operation.Operation == api.OperationKindPreparation {
		accepted.PreparationOperationID = operation.ID
	}
	return accepted, currentErr
}

// requireCompatibleContinuationPreparation rejects stale contracts before goal
// completion or hydration can select them, preserving the retained workflow for
// explicit preparation and any outstanding external-effect reconciliation.
func requireCompatibleContinuationPreparation(current *api.ReleaseSnapshot) error {
	if current == nil || current.Release.Compatibility.ContractVersion == preparedrelease.ContractVersion {
		return nil
	}
	return api.NewOperationError(api.OperationFailure{
		Code:      api.OperationFailureIncompatibleGeneration,
		Operation: api.OperationKindPreparation,
		Message:   "The retained prepared release is incompatible. Prepare the input again before continuing.",
		Recovery:  api.OperationRecoveryReprepare,
	}, ErrInvalidTransition)
}

// workflowTrackerScope resolves omitted IDs without reviving invalidated evidence.
// Older persisted workflows recover their scope from the current selection.
func workflowTrackerScope(state *State, requested []api.TrackerID) []api.TrackerID {
	if len(requested) > 0 {
		return slices.Clone(requested)
	}
	if len(state.TrackerScope) > 0 {
		return slices.Clone(state.TrackerScope)
	}
	if ref := state.Workflow.Selection; ref != nil {
		if selection, ok := state.Selections[ref.ID]; ok && selection.Revision == ref.Revision {
			return slices.Clone(selection.TrackerIDs)
		}
	}
	return nil
}

func (m *Module) planSelectionDemandRefresh(
	ctx context.Context,
	state State,
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
) (PrepareReleaseCommand, string, bool, error) {
	if current.Release == nil || workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalPrepared) || m.inputReadiness == nil {
		return PrepareReleaseCommand{}, "", false, nil
	}
	trackerIDs := append([]api.TrackerID(nil), request.Intent.TrackerIDs...)
	if len(trackerIDs) == 0 && current.Selection != nil {
		trackerIDs = append(trackerIDs, current.Selection.TrackerIDs...)
	}
	requirements := api.MetadataRequirementSet{}
	if len(trackerIDs) > 0 {
		var err error
		requirements, err = m.inputReadiness.Requirements(ctx, normalizeContinuationTrackerIDs(trackerIDs))
		if err != nil {
			return PrepareReleaseCommand{}, "", false, fmt.Errorf("release workflow collect selected input requirements: %w", err)
		}
	}
	normalized, err := requirements.Normalize()
	if err != nil {
		return PrepareReleaseCommand{}, "", false, fmt.Errorf("release workflow normalize selected input requirements: %w", err)
	}
	if state.PreparationDemand.Version == normalized.Version &&
		slices.EqualFunc(state.PreparationDemand.Requirements, normalized.Requirements, func(left, right api.MetadataRequirement) bool {
			return left.Scope == right.Scope && left.Disposition == right.Disposition && slices.Equal(left.AnyOf, right.AnyOf)
		}) {
		return PrepareReleaseCommand{}, "", false, nil
	}
	if current.FactInstructions != nil && metadata.PreparedRequirementsSatisfied(normalized, current.Release.Release, current.FactInstructions.Instructions) {
		// Keep the original demand for exact-generation hydration. A selection
		// change alone must not replace sufficient facts or their rule authority.
		return PrepareReleaseCommand{}, "", false, nil
	}
	input := request.Intent.Preparation
	if input == nil {
		input = state.PreparationInput
	}
	if input == nil {
		return PrepareReleaseCommand{}, "", false, nil
	}
	selectionInput := *input
	selectionInput.ExternalFreshness = api.ExternalFreshnessReuse
	return PrepareReleaseCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Input:            selectionInput,
		TrackerIDs:       trackerIDs,
		IdempotencyKey: continuationIdempotencyKey(
			request.IdempotencyKey,
			"refresh-selection-demands",
			current.Workflow.Revision,
		),
	}, "refresh-selection-demands", true, nil
}

func (m *Module) recoverPersistedMediaForContinuation(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
	now time.Time,
) (CommandResult, bool, bool, error) {
	if !persistedMediaRecoveryCandidate(current) {
		return current, false, false, nil
	}
	command, stage := planContinuationCommand(request, current, now)
	if command != nil || stage != "capture-media" {
		return current, false, command != nil, nil
	}
	state, err := m.repository.Load(ctx, ownerID, current.Workflow.ID)
	if err != nil {
		return CommandResult{}, true, false, fmt.Errorf("release workflow load persisted media recovery: %w", err)
	}
	if state.Workflow.Revision != current.Workflow.Revision {
		return CommandResult{}, true, false, ErrRevisionConflict
	}
	targets, err := resolveDownstreamTrackerSet(&state, nil, downstreamStageMedia, now)
	if err != nil {
		if errors.Is(err, ErrInvalidTransition) {
			return current, false, false, nil
		}
		return CommandResult{}, true, false, err
	}
	projections := targets.Projections().Projections
	if len(projections) == 0 {
		return current, false, false, nil
	}
	refreshed := *current.Media
	refreshMutatedMediaStatus(&refreshed, projections, state.Projections[state.Workflow.TrackerProjections.ID].Projections)
	if refreshed.Status != api.StageStatusCompleted {
		return current, false, false, nil
	}
	result, err := m.execute(ctx, ownerID, refreshPersistedMediaStatusCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Media:            *current.Workflow.Media,
		IdempotencyKey: continuationIdempotencyKey(
			request.IdempotencyKey,
			"refresh-persisted-media",
			current.Workflow.Revision,
		),
	})
	if err != nil {
		return CommandResult{}, true, false, fmt.Errorf("release workflow refresh persisted media: %w", err)
	}
	updated, err := m.Current(ctx, ownerID, result.Workflow.ID)
	return updated, true, false, err
}

func persistedMediaRecoveryCandidate(current CommandResult) bool {
	if current.Media == nil || current.Workflow.Media == nil || current.Media.Status != api.StageStatusBlocked ||
		!current.Media.ImageRequirementsPrepared {
		return false
	}
	mediaActionIDs := make(map[api.RequiredActionID]struct{})
	for _, action := range current.Media.RequiredActions {
		if action.Status != api.RequiredActionStatusPending {
			continue
		}
		if action.Kind != api.RequiredActionProvideTrackerInput || action.TrackerID != "" {
			return false
		}
		mediaActionIDs[action.ID] = struct{}{}
	}
	if len(mediaActionIDs) != 1 {
		return false
	}
	for _, action := range current.Continuation.RequiredActions {
		if action.Status != api.RequiredActionStatusPending {
			continue
		}
		if _, mediaAction := mediaActionIDs[action.ID]; !mediaAction {
			return false
		}
	}
	return true
}

func (m *Module) hydrateContinuationPreparedRelease(
	ctx context.Context,
	ownerID string,
	current CommandResult,
	input api.PrepareInput,
	requirements api.MetadataRequirementSet,
) error {
	input.SourcePath = current.Release.Release.Source.SourcePath
	input.MetadataRequirements = requirements
	input.Force = false
	input.ExternalFreshness = api.ExternalFreshnessReuse
	input.RequirePrepared = true
	input.Controls.BlurayDetails = nil
	input.Controls.ConfirmBDMVRescan = false
	input.Controls.ForceRecheck = nil
	input.Controls.CaptureHDRMetadata = false
	if err := m.attachVerifiedInput(ctx, ownerID, current.Workflow.ID, &input); err != nil {
		return err
	}
	prepared, err := m.preparer.Prepare(ctx, input)
	if err != nil {
		return fmt.Errorf("release workflow hydrate continuation prepared release: %w", err)
	}
	if prepared.Release.Generation != current.Release.Release.Generation ||
		prepared.Release.Compatibility != current.Release.Release.Compatibility {
		return fmt.Errorf("%w: persisted prepared generation changed", ErrInvalidTransition)
	}
	return nil
}

func (m *Module) acceptContinuationIntent(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	request api.ContinueReleaseWorkflowRequest,
) error {
	fingerprint, err := api.CanonicalWorkflowFingerprint(request)
	if err != nil {
		return fmt.Errorf("release workflow continue fingerprint accepted intent: %w", err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("release workflow continue encode accepted intent: %w", err)
	}
	acceptedRevision := api.WorkflowRevision(0)
	if request.Authority != nil {
		acceptedRevision = request.Authority.ExpectedRevision
	}
	_, _, err = m.durability.AcceptIntent(ctx, api.ReleaseWorkflowIntentRecord{
		OwnerID:            strings.TrimSpace(ownerID),
		WorkflowID:         workflowID,
		IdempotencyKey:     continuationIdempotencyKey(request.IdempotencyKey, "intent", acceptedRevision),
		RequestFingerprint: fingerprint,
		Goal:               request.Goal,
		IntentPayload:      payload,
		AcceptedAt:         m.clock.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("release workflow continue persist accepted intent: %w", err)
	}
	return nil
}

func (m *Module) resolveContinuationAnswer(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
	trackerDecisionMode TrackerDecisionMode,
) (CommandResult, bool, error) {
	for _, answer := range request.Answers {
		_, nameReview := releaseNameConfirmationAction(current.Projections, answer.ActionID)
		_, ruleAction, ruleReview := projectionRuleAuthorizationAction(current.Projections, answer.ActionID)
		if !nameReview && (!ruleReview || ruleAction.Status != api.RequiredActionStatusResolved) {
			continue
		}
		result, err := m.Execute(ctx, ownerID, ResolveActionCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Answer:           answer,
			IdempotencyKey: continuationIdempotencyKey(
				request.IdempotencyKey,
				"answer-"+string(answer.ActionID),
				current.Workflow.Revision,
			),
		})
		if err != nil {
			return CommandResult{}, true, err
		}
		updated, err := m.Current(ctx, ownerID, result.Workflow.ID)
		return updated, true, err
	}
	for _, action := range current.Workflow.RequiredActions {
		if action.Status != api.RequiredActionStatusPending {
			continue
		}
		if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalDuplicatesDecided) &&
			(action.Kind == api.RequiredActionReviewComparisons || isMediaPreparationAction(current.Media, action)) {
			// Earlier stages can refresh their evidence while media still needs work.
			continue
		}
		if action.Kind == api.RequiredActionReviewDuplicates && duplicateSearchModeChanged(current.Dupes, request.Intent.SkipRemoteDuplicates) {
			continue
		}
		if continuationUnattendedSkipsTrackerAction(request.Intent, action) {
			continue
		}
		if action.Kind == api.RequiredActionReprepare && request.Intent.Preparation != nil {
			continue
		}
		if continuationIntentResolvesAction(request.Intent, current, action) {
			continue
		}
		answerIndex := slices.IndexFunc(request.Answers, func(answer api.RequiredActionAnswer) bool {
			return answer.ActionID == action.ID
		})
		if answerIndex < 0 {
			if request.Goal == api.WorkflowGoalDuplicatesDecided &&
				action.Kind == api.RequiredActionProvideTrackerInput &&
				trackerDupeReady(current.Projections, action.TrackerID) {
				continue
			}
			if action.Kind == api.RequiredActionReviewDuplicates &&
				(continuationHasDupeDecisionUpdate(request.Intent, current.Dupes) || !trackerIntentMatches(request.Intent, current)) {
				// Apply changed tracker inputs before requiring review of their resulting evidence.
				continue
			}
			if action.Kind == api.RequiredActionAnswerQuestionnaire {
				stale, err := m.projectionCatalogStale(current)
				if err != nil {
					return CommandResult{}, true, err
				}
				if stale {
					// Resolve supplied answers before rebuilding obsolete questions.
					continue
				}
			}
			if continuationActionBlocksAllLanesForMode(current, action, trackerDecisionMode) {
				return current, true, nil
			}
			continue
		}
		command := ResolveActionCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Answer:           request.Answers[answerIndex],
			IdempotencyKey: continuationIdempotencyKey(
				request.IdempotencyKey,
				"answer-"+string(action.ID),
				current.Workflow.Revision,
			),
		}
		if action.Kind == api.RequiredActionResolveTrackerPreparation {
			operation, err := m.Start(ctx, ownerID, resolveTrackerPreparationCommand{command})
			if err != nil {
				return CommandResult{}, true, err
			}
			updated, err := m.Current(ctx, ownerID, operation.WorkflowID)
			return updated, true, err
		}
		result, err := m.Execute(ctx, ownerID, command)
		if err != nil {
			return CommandResult{}, true, err
		}
		if action.Kind == api.RequiredActionSelectTorrentSource {
			return m.resumeTorrentSourcePreparation(ctx, ownerID, request, result.Workflow.ID)
		}
		updated, err := m.Current(ctx, ownerID, result.Workflow.ID)
		return updated, true, err
	}
	return CommandResult{}, false, nil
}

// resumeTorrentSourcePreparation restarts the blocked preparation with the
// recorded torrent choice, so every entrypoint continues the same way.
func (m *Module) resumeTorrentSourcePreparation(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
	workflowID api.WorkflowID,
) (CommandResult, bool, error) {
	current, err := m.Current(ctx, ownerID, workflowID)
	if err != nil || current.Workflow.Status == api.WorkflowStatusCanceled || hasPendingRequiredAction(current.Workflow.RequiredActions) {
		return current, true, err
	}
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, true, fmt.Errorf("release workflow load torrent source preparation: %w", err)
	}
	input := request.Intent.Preparation
	if input == nil {
		input = state.PreparationInput
	}
	if input == nil {
		return current, true, nil
	}
	operation, err := m.Start(ctx, ownerID, PrepareReleaseCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Input:            *input,
		TrackerIDs:       request.Intent.TrackerIDs,
		IdempotencyKey:   continuationIdempotencyKey(request.IdempotencyKey, "prepare-torrent-source", current.Workflow.Revision),
	})
	if err != nil {
		return CommandResult{}, true, fmt.Errorf("release workflow resume torrent source preparation: %w", err)
	}
	accepted, err := m.Current(ctx, ownerID, operation.WorkflowID)
	accepted.PreparationOperationID = operation.ID
	return accepted, true, err
}

func trackerDupeReady(projections *api.TrackerReleaseProjectionSet, trackerID api.TrackerID) bool {
	return projections != nil && slices.ContainsFunc(projections.Projections, func(projection api.TrackerReleaseProjection) bool {
		return projection.TrackerID == trackerID &&
			projectionReadyForChecks(projection, projections.ExecutionMode)
	})
}

func continuationHasDupeDecisionUpdate(intent api.WorkflowIntent, dupes *api.DupeAssessment) bool {
	if dupes == nil || intent.SkipRemoteDuplicates {
		return false
	}
	return slices.ContainsFunc(dupes.Results, func(result api.TrackerDupeAssessment) bool {
		decision, exists := intent.DuplicateDecisions[result.TrackerID]
		return exists &&
			(decision == api.DupeDecisionAccepted || decision == api.DupeDecisionIgnored) &&
			decision != result.Decision
	})
}

func continuationIntentResolvesAction(intent api.WorkflowIntent, current CommandResult, action api.RequiredAction) bool {
	switch action.Kind {
	case api.RequiredActionReviewDuplicates:
		decision, ok := intent.DuplicateDecisions[action.TrackerID]
		return ok && decision != "" && decision != api.DupeDecisionPending
	case api.RequiredActionProvideTrackerInput:
		if len(intent.TrackerInputAnswers[action.TrackerID]) > 0 {
			return true
		}
		if intent.Media != nil && isMediaPreparationAction(current.Media, action) {
			return true
		}
		_, ok := intent.ProjectionInstructions[action.TrackerID]
		return ok
	case api.RequiredActionAnswerQuestionnaire:
		instruction, ok := intent.ProjectionInstructions[action.TrackerID]
		return ok && len(instruction.Questionnaire) > 0
	case api.RequiredActionSelectTorrentSource,
		api.RequiredActionSelectPlaylist, api.RequiredActionSelectMetadata, api.RequiredActionConfirmRescan,
		api.RequiredActionConfirmCorrections,
		legacyTrackerAuthActionKind, legacyTrackerTwoFactorActionKind, api.RequiredActionAuthorizeRules,
		api.RequiredActionResolveTrackerPreparation,
		api.RequiredActionApproveTrackers,
		api.RequiredActionReviewComparisons,
		api.RequiredActionApproveUpload, //nolint:staticcheck // Retained v1 actions cannot be satisfied by desired intent.
		api.RequiredActionReprepare,
		api.RequiredActionReconcileSubmission:
		return false
	}
	return false
}

func continuationActionBlocksAllLanes(current CommandResult, action api.RequiredAction) bool {
	if action.TrackerID == "" {
		return true
	}
	return !slices.ContainsFunc(projectTrackerLaneOutcomes(current), func(lane api.TrackerLaneOutcome) bool {
		return lane.TrackerID != action.TrackerID && laneCanAdvance(lane)
	})
}

func continuationActionBlocksAllLanesForMode(
	current CommandResult,
	action api.RequiredAction,
	mode TrackerDecisionMode,
) bool {
	if _, _, projectionAuthorization := projectionRuleAuthorizationAction(current.Projections, action.ID); projectionAuthorization {
		return normalizeTrackerDecisionMode(mode) == TrackerDecisionModePostDupeGate
	}
	if normalizeTrackerDecisionMode(mode) == TrackerDecisionModePostDupeGate &&
		action.Kind == api.RequiredActionReviewDuplicates {
		return true
	}
	return continuationActionBlocksAllLanes(current, action)
}

// consumeAcceptedCorrectionPatch advances a repeated desired-goal request past
// its already committed correction, using the workflow's existing command receipt.
func consumeAcceptedCorrectionPatch(request *api.ContinueReleaseWorkflowRequest, current CommandResult, state State) error {
	if request.Intent.CorrectionPatch == nil {
		return nil
	}
	command := ReplaceFactInstructionsCommand{
		WorkflowID:      current.Workflow.ID,
		CorrectionPatch: request.Intent.CorrectionPatch,
		IdempotencyKey:  continuationIdempotencyKey(request.IdempotencyKey, "correction-patch", 0),
	}
	if request.Intent.Preparation != nil {
		command.SourcePath = request.Intent.Preparation.SourcePath
	}
	key := commandReceiptKey(command.commandName(), command.IdempotencyKey, "")
	receipt, ok := state.Receipts[key]
	if !ok {
		return nil
	}
	if receipt.Result.Workflow.Revision == 0 {
		return ErrIdempotencyConflict
	}
	command.ExpectedRevision = receipt.Result.Workflow.Revision - 1
	fingerprint, err := acceptedCommandFingerprint(command)
	if err != nil {
		return err
	}
	if fingerprint != receipt.Fingerprint {
		return ErrIdempotencyConflict
	}
	request.Intent.CorrectionPatch = nil
	if request.Intent.Preparation == nil {
		request.Intent.Preparation = state.PreparationInput
	}
	// A no-op receipt may retain a generation prepared from correction-free input.
	// Keep that matching lineage rather than replacing it with effective saved facts.
	if current.FactInstructions != nil && request.Intent.Preparation != nil &&
		!continuationPreparationSatisfied(current.Release, request.Intent.Preparation) {
		input, matches := unchangedCorrectionPreparation(current.Release, *request.Intent.Preparation, current.FactInstructions.Instructions)
		if !matches {
			input.Instructions = current.FactInstructions.Instructions
		}
		request.Intent.Preparation = &input
	}
	return nil
}

func (m *Module) reconcileContinuationFacts(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
) (CommandResult, bool, error) {
	if patch := request.Intent.CorrectionPatch; patch != nil {
		instructions := api.ReleaseFactInstructions{}
		if current.FactInstructions != nil {
			instructions = current.FactInstructions.Instructions
		}
		sourcePath := ""
		if request.Intent.Preparation != nil {
			sourcePath = request.Intent.Preparation.SourcePath
		}
		result, err := m.Execute(ctx, ownerID, ReplaceFactInstructionsCommand{
			WorkflowID:       current.Workflow.ID,
			ExpectedRevision: current.Workflow.Revision,
			Instructions:     instructions,
			CorrectionPatch:  patch,
			SourcePath:       sourcePath,
			IdempotencyKey:   continuationIdempotencyKey(request.IdempotencyKey, "correction-patch", 0),
		})
		if err != nil {
			return CommandResult{}, true, err
		}
		updated, err := m.Current(ctx, ownerID, result.Workflow.ID)
		return updated, true, err
	}
	desired := request.Intent.FactInstructions
	if desired == nil && request.Intent.Preparation != nil {
		desired = &request.Intent.Preparation.Instructions
	}
	if desired == nil || current.FactInstructions == nil {
		return CommandResult{}, false, nil
	}
	if request.Intent.Preparation != nil && continuationPreparationSatisfied(current.Release, request.Intent.Preparation) {
		preparationFacts, err := api.CanonicalWorkflowFingerprint(request.Intent.Preparation.Instructions)
		if err != nil {
			return CommandResult{}, true, fmt.Errorf("release workflow fingerprint preparation facts: %w", err)
		}
		desiredFacts, err := api.CanonicalWorkflowFingerprint(*desired)
		if err != nil {
			return CommandResult{}, true, fmt.Errorf("release workflow fingerprint desired facts: %w", err)
		}
		if preparationFacts == desiredFacts {
			return CommandResult{}, false, nil
		}
	}
	desiredFingerprint, err := api.CanonicalWorkflowFingerprint(*desired)
	if err != nil {
		return CommandResult{}, true, fmt.Errorf("release workflow continue fingerprint facts: %w", err)
	}
	currentFingerprint, err := api.CanonicalWorkflowFingerprint(current.FactInstructions.Instructions)
	if err != nil {
		return CommandResult{}, true, fmt.Errorf("release workflow fingerprint current facts: %w", err)
	}
	if desiredFingerprint == currentFingerprint {
		return CommandResult{}, false, nil
	}
	result, err := m.Execute(ctx, ownerID, ReplaceFactInstructionsCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Instructions:     *desired,
		IdempotencyKey: continuationIdempotencyKey(
			request.IdempotencyKey,
			"replace-facts",
			current.Workflow.Revision,
		),
	})
	if err != nil {
		return CommandResult{}, true, err
	}
	updated, err := m.Current(ctx, ownerID, result.Workflow.ID)
	return updated, true, err
}

func planContinuationCommand(
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
	now time.Time,
) (Command, string) {
	return planContinuationCommandWithReadiness(request, current, now, false, 0)
}

func (m *Module) planContinuationCommand(
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
	now time.Time,
	attemptRevision api.WorkflowRevision,
) (Command, string) {
	return planContinuationCommandWithReadiness(request, current, now, true, attemptRevision)
}

// planContinuationCommandWithReadiness chooses the next command or reports the
// stage needing input. Goals after local capture prepare images for the requested
// hosting mode before reusing downstream descriptions or upload reviews.
func planContinuationCommandWithReadiness(
	request api.ContinueReleaseWorkflowRequest,
	current CommandResult,
	now time.Time,
	includeInputReadiness bool,
	attemptRevision api.WorkflowRevision,
) (Command, string) {
	workflowID := current.Workflow.ID
	revision := current.Workflow.Revision
	key := func(stage string) string {
		return continuationIdempotencyKey(request.IdempotencyKey, stage, revision)
	}
	if request.Goal == api.WorkflowGoalTrackersProjected &&
		(current.Release == nil || !continuationPreparationSatisfied(current.Release, request.Intent.Preparation)) {
		return nil, "preparation-required"
	}
	if current.Release == nil {
		if request.Intent.Preparation == nil {
			return nil, "prepare"
		}
		return PrepareReleaseCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			Input:            *request.Intent.Preparation,
			TrackerIDs:       append([]api.TrackerID(nil), request.Intent.TrackerIDs...),
			IdempotencyKey:   key("prepare"),
		}, "prepare"
	}
	if request.Intent.Preparation != nil && !continuationPreparationSatisfied(current.Release, request.Intent.Preparation) {
		return ResetReleaseCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			Input:            *request.Intent.Preparation,
			TrackerIDs:       append([]api.TrackerID(nil), request.Intent.TrackerIDs...),
			IdempotencyKey:   key("reprepare"),
		}, "reprepare"
	}
	if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalPrepared) {
		return nil, ""
	}
	trackerIDs := append([]api.TrackerID(nil), request.Intent.TrackerIDs...)
	if len(trackerIDs) == 0 && current.Selection != nil {
		trackerIDs = append(trackerIDs, current.Selection.TrackerIDs...)
	}
	if includeInputReadiness && request.Goal != api.WorkflowGoalTrackersProjected &&
		(len(request.Intent.TrackerInputAnswers) > 0 || !inputReadinessMatches(current.InputReadiness, current, trackerIDs)) {
		if inputReadinessBlocked(current.InputReadiness) && len(request.Intent.TrackerInputAnswers) == 0 {
			return nil, "input-not-ready"
		}
		return EvaluateInputReadinessCommand{
			WorkflowID:          workflowID,
			ExpectedRevision:    revision,
			TrackerIDs:          trackerIDs,
			TrackerInputAnswers: request.Intent.TrackerInputAnswers,
			IdempotencyKey:      key("evaluate-input-readiness"),
		}, "evaluate-input-readiness"
	}
	if includeInputReadiness && workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalInputReady) {
		if !inputReadinessGoalSatisfied(current.InputReadiness, current, trackerIDs) {
			return nil, "input-not-ready"
		}
		return nil, ""
	}
	if current.Projections == nil || current.Projections.Status == api.StageStatusStale || !trackerIntentMatches(request.Intent, current) ||
		(request.Goal == api.WorkflowGoalTrackersProjected && !trackerProjectionGoalSatisfied(current)) {
		instructions := request.Intent.ProjectionInstructions
		// Omission retains saved choices; an explicit empty map clears them.
		if instructions == nil && current.ProjectionInstructions != nil {
			instructions = current.ProjectionInstructions.Instructions
		}
		return ProjectTrackersCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			TrackerIDs:       trackerIDs,
			Instructions:     instructions,
			ExecutionMode:    request.Intent.ExecutionMode,
			IdempotencyKey:   key("project-trackers"),
		}, "project-trackers"
	}
	if request.Goal == api.WorkflowGoalTrackersProjected {
		return nil, ""
	}
	interaction := continuationInteractionMode(request.Intent)
	if !continuationPreflightCurrent(current, now) ||
		(interaction == api.InteractionModeUnattended &&
			preflightRequiresManualAction(current.Preflight, current.Projections)) {
		return PreflightTrackersCommand{
			SkipRemoteDuplicates: request.Intent.SkipRemoteDuplicates,
			DuplicateCheckCount:  request.Intent.DuplicateCheckCount,
			WorkflowID:           workflowID,
			ExpectedRevision:     revision,
			InputFingerprint:     current.Projections.InputFingerprint,
			Interaction:          interaction,
			ExecutionMode:        request.Intent.ExecutionMode,
			IdempotencyKey:       key("preflight-trackers"),
		}, "preflight-trackers"
	}
	if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalTrackersAssessed) {
		return nil, ""
	}
	if !slices.ContainsFunc(current.Projections.Projections, func(projection api.TrackerReleaseProjection) bool {
		return projectionReadyForChecks(projection, current.Projections.ExecutionMode)
	}) {
		return nil, "no-eligible-trackers"
	}
	requiredDuplicateChecks := normalizedDuplicateCheckOrdinal(request.Intent.DuplicateCheckCount)
	dupesCurrent := current.Dupes != nil && !duplicateSearchModeChanged(current.Dupes, request.Intent.SkipRemoteDuplicates) &&
		current.Dupes.ProjectionSet.ID == current.Projections.ID &&
		current.Dupes.ProjectionSet.Revision == current.Projections.Revision && current.Dupes.ExpiresAt.After(now)
	if !dupesCurrent || normalizedDuplicateCheckOrdinal(current.Dupes.CheckOrdinal) < requiredDuplicateChecks {
		checkOrdinal := uint8(1)
		if dupesCurrent {
			checkOrdinal = normalizedDuplicateCheckOrdinal(current.Dupes.CheckOrdinal) + 1
		}
		return CheckDuplicatesCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			SkipRemote:       request.Intent.SkipRemoteDuplicates,
			CheckOrdinal:     checkOrdinal,
			IdempotencyKey:   key("check-duplicates"),
		}, "check-duplicates"
	}
	decisions := make(map[api.TrackerID]api.DupeDecision)
	for _, result := range current.Dupes.Results {
		decision, ok := request.Intent.DuplicateDecisions[result.TrackerID]
		if request.Intent.SkipRemoteDuplicates || !ok || decision == api.DupeDecisionPending || decision == "" || decision == result.Decision {
			continue
		}
		decisions[result.TrackerID] = decision
	}
	if len(decisions) > 0 {
		return DecideDuplicatesCommand{
			StaffTokenConfirmations: request.Intent.StaffTokenConfirmations,
			WorkflowID:              workflowID,
			ExpectedRevision:        revision,
			Decisions:               decisions,
			IdempotencyKey:          key("decide-duplicates"),
		}, "decide-duplicates"
	}
	if !duplicateDecisionsComplete(current.Dupes) {
		if !dupesAllowContinuation(current.Projections, current.Dupes) {
			return nil, "decide-duplicates"
		}
	}
	if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalDuplicatesDecided) {
		return nil, ""
	}
	if !dupesAllowContinuation(current.Projections, current.Dupes) {
		return nil, ""
	}
	if current.Media == nil && current.Continuation.ComparisonRestorePending {
		return RestoreComparisonsCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			IdempotencyKey:   key("restore-comparisons"),
		}, "restore-comparisons"
	}
	if current.Media != nil && !ComparisonMediaReviewSatisfied(*current.Media) {
		return nil, "comparison-review-required"
	}
	if current.Media == nil || !continuationMediaCaptureSatisfied(current, request.Intent.Media) {
		if request.Intent.Media == nil {
			return nil, "capture-media"
		}
		return CaptureMediaCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			Instructions:     *request.Intent.Media,
			IdempotencyKey:   key("capture-media"),
		}, "capture-media"
	}
	if !stageSucceeded(current.Media.Status) {
		return nil, "capture-media"
	}
	if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalMediaReady) {
		return nil, ""
	}
	if request.Intent.HDRAnalysis != nil {
		instructions, err := requestedHDRInstructions(current, request.Intent.HDRAnalysis)
		if err != nil {
			return nil, "hdr-selection-required"
		}
		if !requestedHDRMatches(current, instructions) {
			return AnalyzeHDRCommand{
				WorkflowID:       workflowID,
				ExpectedRevision: revision,
				Instructions:     instructions,
				IdempotencyKey:   key("analyze-hdr"),
			}, "analyze-hdr"
		}
		if !requestedHDRUsable(current.HDRAnalysis) || !current.Workflow.HDRAnalysisEnabled {
			return nil, "hdr-analysis-failed"
		}
	}
	if !mediaRequirementsPreparedForImagePolicy(current.Media, request.Intent) {
		var artifactIDs []api.PublicResourceID
		if request.Intent.MediaSelection != nil {
			artifactIDs = append(artifactIDs, request.Intent.MediaSelection.ArtifactIDs...)
		}
		return UploadMediaImagesCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			Media:            api.MediaArtifactSetRef{ID: current.Media.ID, Revision: current.Media.Revision},
			ArtifactIDs:      artifactIDs,
			SkipUpload:       request.Intent.SkipImageHostUpload,
			PreferredHost:    cloneStringPointer(preferredImageHost(request.Intent)),
			IdempotencyKey:   key("prepare-image-requirements"),
		}, "prepare-image-requirements"
	}
	if !descriptionsHaveViableTracker(current.Descriptions) {
		if request.Intent.Descriptions == nil {
			return nil, "generate-descriptions"
		}
		return GenerateDescriptionsCommand{
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			Instructions:     *request.Intent.Descriptions,
			IdempotencyKey:   key("generate-descriptions"),
		}, "generate-descriptions"
	}
	if workflowGoalRank(request.Goal) <= workflowGoalRank(api.WorkflowGoalDescriptionsReady) {
		return nil, ""
	}
	dryRun := current.DryRun
	if dryRun != nil && dryRun.Revision < attemptRevision {
		dryRun = nil
	}
	partialReadyIDs := []api.TrackerID(nil)
	if request.Goal == api.WorkflowGoalUploaded {
		partialReadyIDs = partialDryRunReadyTrackerIDs(dryRun, request.Intent.NoSeed, request.Intent.UploadTrackerIDs)
	}
	if !dryRunGoalSatisfied(dryRun, request.Goal, request.Intent.NoSeed, request.Intent.UploadTrackerIDs) && len(partialReadyIDs) == 0 {
		return DryRunUploadsCommand{
			ReviewOnly:       request.Goal != api.WorkflowGoalDryRun,
			WorkflowID:       workflowID,
			ExpectedRevision: revision,
			NoSeed:           request.Intent.NoSeed,
			TrackerIDs:       append([]api.TrackerID(nil), request.Intent.UploadTrackerIDs...),
			IdempotencyKey:   key("review-uploads"),
		}, "review-uploads"
	}
	if request.Goal != api.WorkflowGoalUploaded {
		return nil, ""
	}
	uploadTrackerIDs := request.Intent.UploadTrackerIDs
	if len(partialReadyIDs) > 0 {
		uploadTrackerIDs = partialReadyIDs
	}
	return ExecuteUploadsCommand{
		WorkflowID:       workflowID,
		ExpectedRevision: revision,
		NoSeed:           request.Intent.NoSeed,
		TrackerIDs:       append([]api.TrackerID(nil), uploadTrackerIDs...),
		Interaction:      continuationInteractionMode(request.Intent),
		IdempotencyKey:   key("execute-uploads"),
	}, "execute-uploads"
}

func continuationPreflightCurrent(current CommandResult, now time.Time) bool {
	if current.Preflight == nil || current.Projections == nil || !current.Preflight.ExpiresAt.After(now) {
		return false
	}
	if current.Projections.Preflight != nil {
		return current.Workflow.TrackerPreflight != nil &&
			*current.Projections.Preflight == *current.Workflow.TrackerPreflight &&
			current.Preflight.ID == current.Workflow.TrackerPreflight.ID &&
			current.Preflight.Revision == current.Workflow.TrackerPreflight.Revision
	}
	return current.Preflight.ProjectionSet.ID == current.Projections.ID &&
		current.Preflight.ProjectionSet.Revision == current.Projections.Revision
}

// continuationAssessmentGoalCurrent lets explicit check requests reach the
// refresh planner instead of treating expired completed assessments as success.
// Later submission goals keep their separate exact-authority validation.
func continuationAssessmentGoalCurrent(current CommandResult, goal api.WorkflowGoal, now time.Time) bool {
	if goal != api.WorkflowGoalTrackersAssessed && goal != api.WorkflowGoalDuplicatesDecided {
		return true
	}
	if !continuationPreflightCurrent(current, now) {
		return false
	}
	return goal != api.WorkflowGoalDuplicatesDecided || current.Dupes != nil &&
		current.Dupes.ProjectionSet.ID == current.Projections.ID && current.Dupes.ProjectionSet.Revision == current.Projections.Revision &&
		current.Dupes.ExpiresAt.After(now)
}

// continuationMediaProjections applies the same duplicate and approval scope as
// the capture command when checking whether retained media is sufficient.
func continuationMediaProjections(current CommandResult) []api.TrackerReleaseProjection {
	projections := *current.Projections
	if current.Dupes == nil {
		return projections.Projections
	}
	eligible := DownstreamEligibleProjections(projections, *current.Dupes)
	if approval := current.TrackerApproval; approval != nil && current.Workflow.TrackerApproval != nil &&
		approval.ID == current.Workflow.TrackerApproval.ID && approval.Revision == current.Workflow.TrackerApproval.Revision &&
		approval.ProjectionSet == current.Dupes.ProjectionSet && approval.Dupes.ID == current.Dupes.ID &&
		approval.Dupes.Revision == current.Dupes.Revision {
		eligible.Projections = slices.DeleteFunc(eligible.Projections, func(p api.TrackerReleaseProjection) bool {
			return !slices.Contains(approval.ApprovedTrackerIDs, p.TrackerID)
		})
	}
	return eligible.Projections
}

// continuationMediaCaptureSatisfied recognizes retained capture results and
// completed imports. Overall media readiness is checked separately by the planner.
func continuationMediaCaptureSatisfied(current CommandResult, desired *api.MediaCaptureInstructions) bool {
	if desired == nil || current.Media == nil {
		return desired == nil && current.Media != nil
	}
	expected, err := api.CanonicalWorkflowFingerprint(struct {
		Release      api.ReleaseRef
		ProjectionID api.TrackerReleaseProjectionSetID
		Revision     api.WorkflowRevision
		Instructions api.MediaCaptureInstructions
		Requirements api.WorkflowFingerprint
	}{
		Release:      current.Projections.ReleaseRef,
		ProjectionID: current.Projections.ID,
		Revision:     current.Projections.Revision,
		Instructions: *desired,
		Requirements: current.Media.RequirementsFingerprint,
	})
	if (desired.Purpose == "" || desired.Purpose == api.ScreenshotPurposeFinal) && desired.SavedImagePlanID != "" &&
		desired.ScreenshotCount == 0 && len(desired.Selections) == 0 && len(desired.ManualFrames) == 0 {
		// Adoption can be complete while media minimums or deselection still block readiness.
		// Requested menus still need an exact attempt or a retained automatic capture.
		menusSatisfied := !desired.CaptureDVDMenus ||
			(err == nil && current.Media.CaptureFingerprint == expected) ||
			slices.ContainsFunc(current.Media.Artifacts, func(artifact api.MediaArtifact) bool {
				return artifact.Kind == api.MediaArtifactDVDMenu && artifact.Selected &&
					artifact.Source == api.ScreenshotSelectionSourceDVDMenu
			})
		return menusSatisfied && (stageSucceeded(current.Media.Status) || current.Media.Status == api.StageStatusBlocked) &&
			current.Media.SavedImagePlanID == desired.SavedImagePlanID &&
			slices.ContainsFunc(current.Media.Artifacts, func(artifact api.MediaArtifact) bool {
				if artifact.Kind == api.MediaArtifactScreenshot && artifact.Source == "tracker" {
					return true
				}
				return artifact.Kind == api.MediaArtifactHostedImage && slices.ContainsFunc(current.Media.Artifacts, func(source api.MediaArtifact) bool {
					return source.Kind == api.MediaArtifactScreenshot && string(source.ID) == artifact.Source
				})
			})
	}
	if (desired.Purpose == "" || desired.Purpose == api.ScreenshotPurposeFinal) && desired.Selections != nil && len(desired.Selections) == 0 {
		return stageSucceeded(current.Media.Status) && err == nil && current.Media.CaptureFingerprint == expected
	}
	if (desired.Purpose == "" || desired.Purpose == api.ScreenshotPurposeFinal) && desired.Selections != nil {
		if !LocalScreenshotSourceRequirementsMet(current.Media.Artifacts, continuationMediaProjections(current)) {
			return false
		}
		type discFrame struct {
			disc  string
			index int
		}
		retained := make(map[discFrame]struct{}, len(current.Media.Artifacts))
		for _, artifact := range current.Media.Artifacts {
			if artifact.Kind == api.MediaArtifactScreenshot && artifact.PackMemberID == "" && artifact.Source != "tracker" {
				retained[discFrame{artifact.DiscID, artifact.Index}] = struct{}{}
				retained[discFrame{index: artifact.Index}] = struct{}{}
			}
		}
		var discs *api.DiscScreenshotRequirement
		for _, projection := range continuationMediaProjections(current) {
			if projection.Artifacts.DiscScreenshots != nil {
				discs = projection.Artifacts.DiscScreenshots
				break
			}
		}
		perDisc := make(map[string]int)
		seen := make(map[discFrame]bool)
		for _, selection := range desired.Selections {
			key := discFrame{selection.DiscID, selection.Index}
			if discs != nil && len(discs.DiscIDs) > 1 && slices.Contains(discs.DiscIDs[1:], selection.DiscID) {
				if seen[key] || perDisc[key.disc] >= discs.AdditionalCount {
					continue
				}
				seen[key] = true
				perDisc[key.disc]++
			}
			if _, ok := retained[key]; !ok {
				return false
			}
		}
		return true
	}
	if err == nil && current.Media.CaptureFingerprint == expected {
		return true
	}
	var screenshots, automaticMenus int
	comparisonScreenshots := ComparisonMainScreenshotIDs(current.Media.Comparisons)
	for _, artifact := range current.Media.Artifacts {
		if !artifact.Selected {
			continue
		}
		switch artifact.Kind {
		case api.MediaArtifactScreenshot:
			if artifact.PackMemberID == "" {
				screenshots++
			}
		case api.MediaArtifactComparison:
			if _, reused := comparisonScreenshots[artifact.ID]; reused {
				screenshots++
			}
		case api.MediaArtifactDVDMenu:
			if artifact.Source == api.ScreenshotSelectionSourceDVDMenu {
				automaticMenus++
			}
		case api.MediaArtifactHostedImage:
		}
	}
	switch desired.Purpose {
	case api.ScreenshotPurposeMenu:
		if !desired.CaptureDVDMenus {
			return true
		}
		return automaticMenus > 0 && stageSucceeded(current.Media.Status)
	case "", api.ScreenshotPurposeFinal:
		if !LocalScreenshotSourceRequirementsMet(current.Media.Artifacts, continuationMediaProjections(current)) {
			return false
		}
		required := desired.ScreenshotCount
		if desired.Selections != nil {
			required = len(desired.Selections)
		}
		if required > 0 {
			return screenshots >= required
		}
		return stageSucceeded(current.Media.Status)
	case api.ScreenshotPurposePreview:
		return false
	case api.ScreenshotPurposeAudioAnalysis, api.ScreenshotPurposeHDRAnalysis, api.ScreenshotPurposeComparison:
		return false
	}
	return false
}

func workflowGoalRank(goal api.WorkflowGoal) int {
	switch goal {
	case api.WorkflowGoalPrepared:
		return 1
	case api.WorkflowGoalInputReady:
		return 2
	case api.WorkflowGoalTrackersProjected, api.WorkflowGoalTrackersAssessed:
		return 3
	case api.WorkflowGoalDuplicatesDecided:
		return 4
	case api.WorkflowGoalMediaReady:
		return 5
	case api.WorkflowGoalDescriptionsReady:
		return 6
	case api.WorkflowGoalUploadReviewed, api.WorkflowGoalDryRun:
		return 7
	case api.WorkflowGoalUploaded:
		return 8
	default:
		return 0
	}
}

func trackerIntentMatches(intent api.WorkflowIntent, current CommandResult) bool {
	if current.Selection == nil || current.ProjectionInstructions == nil {
		return false
	}
	if current.Projections == nil ||
		api.NormalizeWorkflowExecutionMode(current.Projections.ExecutionMode) != api.NormalizeWorkflowExecutionMode(intent.ExecutionMode) {
		return false
	}
	if len(intent.TrackerIDs) > 0 {
		desired := normalizeContinuationTrackerIDs(withoutConfirmedSubmissions(intent.TrackerIDs, current.Workflow.SubmissionExclusions))
		retained := normalizeContinuationTrackerIDs(current.Selection.TrackerIDs)
		if !slices.Equal(desired, retained) {
			return false
		}
	}
	if intent.ProjectionInstructions != nil {
		desired, desiredErr := api.CanonicalWorkflowFingerprint(effectiveProjectionInstructions(intent.ProjectionInstructions))
		retained, retainedErr := api.CanonicalWorkflowFingerprint(effectiveProjectionInstructions(current.ProjectionInstructions.Instructions))
		if desiredErr != nil || retainedErr != nil || desired != retained {
			return false
		}
	}
	return true
}

func effectiveProjectionInstructions(
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
) map[api.TrackerID]api.TrackerProjectionInstructions {
	effective := make(map[api.TrackerID]api.TrackerProjectionInstructions, len(instructions))
	for trackerID, instruction := range instructions {
		// Confirmation authority is validated separately and retained by the server;
		// omitting it from client intent must not trigger another projection.
		instruction.ConfirmedNameFingerprint = ""
		if projectionInstructionIsEmpty(instruction) {
			continue
		}
		effective[trackerID] = instruction
	}
	return effective
}

func projectionInstructionIsEmpty(instruction api.TrackerProjectionInstructions) bool {
	return instruction.UploadReleaseName.IsZero() &&
		instruction.ScreenshotCount == nil &&
		!instruction.ScreenshotCountIsDefault &&
		len(instruction.AdditionalNames) == 0 &&
		len(instruction.Questionnaire) == 0 &&
		instruction.TrackerConfig.Anon == nil &&
		instruction.TrackerConfig.Draft == nil &&
		instruction.TrackerConfig.ModQ == nil &&
		instruction.TrackerConfig.Channel == nil &&
		instruction.TrackerSite.TIK.Foreign == nil &&
		instruction.TrackerSite.TIK.Opera == nil &&
		instruction.TrackerSite.TIK.Asian == nil &&
		instruction.TrackerSite.TIK.DiscType == nil
}

func hasConfirmedNameProjectionInstruction(instructions map[api.TrackerID]api.TrackerProjectionInstructions) bool {
	for _, instruction := range instructions {
		if instruction.ConfirmedNameFingerprint != "" {
			return true
		}
	}
	return false
}

func continuationInteractionMode(intent api.WorkflowIntent) api.InteractionMode {
	if intent.Interaction != "" {
		return intent.Interaction
	}
	if intent.Preparation != nil && intent.Preparation.Controls.Interaction != "" {
		return intent.Preparation.Controls.Interaction
	}
	return api.InteractionModeInteractive
}

func continuationUnattendedSkipsTrackerAction(intent api.WorkflowIntent, action api.RequiredAction) bool {
	if continuationInteractionMode(intent) != api.InteractionModeUnattended || action.TrackerID == "" {
		return false
	}
	switch action.Kind {
	case legacyTrackerAuthActionKind,
		legacyTrackerTwoFactorActionKind,
		api.RequiredActionProvideTrackerInput,
		api.RequiredActionAnswerQuestionnaire,
		api.RequiredActionAuthorizeRules,
		api.RequiredActionResolveTrackerPreparation:
		return true
	case api.RequiredActionSelectTorrentSource,
		api.RequiredActionSelectPlaylist,
		api.RequiredActionSelectMetadata,
		api.RequiredActionConfirmRescan,
		api.RequiredActionConfirmCorrections,
		api.RequiredActionReviewDuplicates,
		api.RequiredActionReviewComparisons,
		api.RequiredActionApproveTrackers,
		api.RequiredActionApproveUpload, //nolint:staticcheck // Retained v1 action remains a global blocker.
		api.RequiredActionReprepare,
		api.RequiredActionReconcileSubmission:
		return false
	}
	return false
}

func preflightRequiresManualAction(
	preflight *api.TrackerPreflightAssessment,
	projections *api.TrackerReleaseProjectionSet,
) bool {
	return preflight != nil && slices.ContainsFunc(preflight.Results, func(result api.TrackerPreflightResult) bool {
		return slices.ContainsFunc(result.RequiredActions, func(action api.RequiredAction) bool {
			if action.Status != "" && action.Status != api.RequiredActionStatusPending {
				return false
			}
			return projections == nil || !slices.ContainsFunc(projections.Projections, func(projection api.TrackerReleaseProjection) bool {
				return slices.ContainsFunc(projection.RequiredActions, func(current api.RequiredAction) bool {
					return current.ID == action.ID && current.Status == api.RequiredActionStatusResolved
				})
			})
		})
	})
}

func normalizeContinuationTrackerIDs(values []api.TrackerID) []api.TrackerID {
	normalized := make([]api.TrackerID, 0, len(values))
	for _, value := range values {
		value = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(value))))
		if value != "" && !slices.Contains(normalized, value) {
			normalized = append(normalized, value)
		}
	}
	slices.Sort(normalized)
	return normalized
}

// continuationGoalReached checks retained results against the requested intent.
// Goals after media capture also require preparation for the requested hosting mode.
func continuationGoalReached(current CommandResult, request api.ContinueReleaseWorkflowRequest) bool {
	if workflowGoalRank(request.Goal) > workflowGoalRank(api.WorkflowGoalMediaReady) && current.Media != nil &&
		!ComparisonMediaReviewSatisfied(*current.Media) {
		return false
	}
	if request.Intent.HDRAnalysis != nil && workflowGoalRank(request.Goal) > workflowGoalRank(api.WorkflowGoalMediaReady) {
		instructions, err := requestedHDRInstructions(current, request.Intent.HDRAnalysis)
		if err != nil || !requestedHDRMatches(current, instructions) || !requestedHDRUsable(current.HDRAnalysis) ||
			!current.Workflow.HDRAnalysisEnabled {
			return false
		}
	}
	if current.Workflow.AllSelectedTrackersAlreadyUploaded() &&
		len(withoutConfirmedSubmissions(request.Intent.TrackerIDs, current.Workflow.SubmissionExclusions)) == 0 {
		return true
	}
	if len(request.Intent.TrackerInputAnswers) > 0 {
		return false
	}
	if continuationInteractionMode(request.Intent) == api.InteractionModeUnattended &&
		preflightRequiresManualAction(current.Preflight, current.Projections) {
		return false
	}

	if workflowGoalRank(request.Goal) >= workflowGoalRank(api.WorkflowGoalTrackersProjected) && !trackerIntentMatches(request.Intent, current) {
		return false
	}
	if workflowGoalRank(request.Goal) >= workflowGoalRank(api.WorkflowGoalDuplicatesDecided) &&
		duplicateSearchModeChanged(current.Dupes, request.Intent.SkipRemoteDuplicates) {
		return false
	}
	switch request.Goal {
	case api.WorkflowGoalPrepared:
		return current.Release != nil && continuationPreparationSatisfied(current.Release, request.Intent.Preparation)
	case api.WorkflowGoalInputReady:
		return inputReadinessGoalSatisfied(current.InputReadiness, current, request.Intent.TrackerIDs)
	case api.WorkflowGoalTrackersProjected:
		return trackerProjectionGoalSatisfied(current)
	case api.WorkflowGoalTrackersAssessed:
		return current.Preflight != nil && current.Projections != nil
	case api.WorkflowGoalDuplicatesDecided:
		return duplicateDecisionsComplete(current.Dupes) &&
			normalizedDuplicateCheckOrdinal(current.Dupes.CheckOrdinal) >= normalizedDuplicateCheckOrdinal(request.Intent.DuplicateCheckCount) &&
			duplicateIntentMatches(current.Dupes, request.Intent.DuplicateDecisions)
	case api.WorkflowGoalMediaReady:
		return current.Media != nil &&
			stageSucceeded(current.Media.Status) &&
			continuationMediaCaptureSatisfied(current, request.Intent.Media)
	case api.WorkflowGoalDescriptionsReady:
		return descriptionsHaveViableTracker(current.Descriptions) &&
			mediaRequirementsPreparedForImagePolicy(current.Media, request.Intent)
	case api.WorkflowGoalUploadReviewed, api.WorkflowGoalDryRun:
		return dryRunGoalSatisfied(current.DryRun, request.Goal, request.Intent.NoSeed, request.Intent.UploadTrackerIDs) &&
			mediaRequirementsPreparedForImagePolicy(current.Media, request.Intent)
	case api.WorkflowGoalUploaded:
		return current.UploadResult != nil &&
			mediaRequirementsPreparedForImagePolicy(current.Media, request.Intent)
	default:
		return false
	}
}

func dryRunGoalSatisfied(dryRun *api.UploadDryRunResult, goal api.WorkflowGoal, noSeed bool, trackerIDs []api.TrackerID) bool {
	return dryRun != nil &&
		(goal != api.WorkflowGoalDryRun || noSeed || dryRun.Status == api.StageStatusSkipped || dryRun.ClientInjectionRequested) &&
		(dryRun.Status == api.StageStatusCompleted || dryRun.Status == api.StageStatusSkipped) &&
		dryRunMatchesIntent(dryRun, noSeed, trackerIDs)
}

func partialDryRunReadyTrackerIDs(dryRun *api.UploadDryRunResult, noSeed bool, trackerIDs []api.TrackerID) []api.TrackerID {
	if dryRun == nil || (dryRun.Status != api.StageStatusPartial && dryRun.Status != api.StageStatusBlocked) ||
		!dryRunMatchesIntent(dryRun, noSeed, trackerIDs) {
		return nil
	}
	var ready []api.TrackerID
	for _, report := range dryRun.Reports {
		if report.Status == api.StageStatusCompleted {
			ready = append(ready, report.TrackerID)
		}
	}
	return ready
}

func dryRunMatchesIntent(dryRun *api.UploadDryRunResult, noSeed bool, trackerIDs []api.TrackerID) bool {
	return dryRun != nil &&
		dryRun.NoSeed == noSeed &&
		(len(trackerIDs) == 0 ||
			slices.Equal(
				normalizeContinuationTrackerIDs(dryRun.TrackerIDs),
				normalizeContinuationTrackerIDs(trackerIDs),
			))
}

// unchangedCorrectionPreparation restores only correction fields omitted by a
// patch adapter, and only when the resulting exact lineage matches the retained
// release. The caller must independently prove that the patch changes no facts.
func unchangedCorrectionPreparation(current *api.ReleaseSnapshot, input api.PrepareInput, facts api.ReleaseFactInstructions) (api.PrepareInput, bool) {
	if continuationPreparationSatisfied(current, &input) {
		return input, true
	}
	values := api.ReleaseCorrectionValues{
		Identity:    input.Instructions.Identity,
		ReleaseName: input.Instructions.ReleaseName,
		Metadata:    input.Instructions.Metadata,
	}
	if input.Instructions.Category != nil || len(values.Fields()) != 0 {
		return input, false
	}
	input.Instructions.Identity = facts.Identity
	input.Instructions.ReleaseName = facts.ReleaseName
	input.Instructions.Metadata = facts.Metadata
	input.Instructions.Category = facts.Category
	return input, continuationPreparationSatisfied(current, &input)
}

func continuationPreparationSatisfied(current *api.ReleaseSnapshot, desired *api.PrepareInput) bool {
	if current == nil {
		return false
	}
	if desired == nil {
		return true
	}
	fingerprint, err := preparationLineageFingerprint(*desired)
	return err == nil && current.PreparationFingerprint == fingerprint
}

// preparationLineageFingerprint identifies the facts that a retained prepared
// generation can satisfy. Intent, freshness, prepared-generation requirements,
// and controls are consumed while obtaining that generation; carrying them
// into a later continuation must not request another preparation. The requested
// Blu-ray detail target remains in this lineage so single/all enrichment requests
// are distinguishable while canonical preparation compatibility stays unchanged.
func preparationLineageFingerprint(input api.PrepareInput) (api.WorkflowFingerprint, error) {
	input.Intent = ""
	input.ExternalFreshness = api.ExternalFreshnessReuse
	input.RequirePrepared = false
	input.Controls.Interaction = ""
	input.Controls.ConfirmBDMVRescan = false
	input.Controls.ForceRecheck = nil
	input.Controls.CaptureHDRMetadata = false
	input.Instructions.SourceLookup = strings.TrimSpace(input.Instructions.SourceLookup)
	if hash, ok := providerid.ParseInfoHash(input.Instructions.SourceLookup); ok {
		input.Instructions.SourceLookup = hash
	}
	if len(input.Instructions.TrackerIDs) == 0 {
		input.Instructions.TrackerIDs = nil
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(input)
	if err != nil {
		return "", fmt.Errorf("canonicalize preparation lineage: %w", err)
	}
	return fingerprint, nil
}

func normalizedDuplicateCheckOrdinal(value uint8) uint8 {
	if value == 0 {
		return 1
	}
	return value
}

func duplicateSearchModeChanged(dupes *api.DupeAssessment, skipRemote bool) bool {
	return dupes != nil && dupes.SkipRemote != skipRemote
}

func duplicateIntentMatches(dupes *api.DupeAssessment, decisions map[api.TrackerID]api.DupeDecision) bool {
	if dupes.SkipRemote {
		return true
	}
	for trackerID, decision := range decisions {
		if decision == "" || decision == api.DupeDecisionPending {
			continue
		}
		index := slices.IndexFunc(dupes.Results, func(result api.TrackerDupeAssessment) bool {
			return result.TrackerID == trackerID
		})
		if index < 0 || dupes.Results[index].Decision != decision {
			return false
		}
	}
	return true
}

func continuationIdempotencyKey(base, stage string, revision api.WorkflowRevision) string {
	return fmt.Sprintf("%s:%s:%d", strings.TrimSpace(base), stage, revision)
}

func duplicateDecisionsComplete(dupes *api.DupeAssessment) bool {
	if dupes == nil || !stageSucceeded(dupes.Status) {
		return false
	}
	return !slices.ContainsFunc(dupes.Results, func(result api.TrackerDupeAssessment) bool {
		return result.Decision == api.DupeDecisionPending
	})
}

// preferredImageHost uses the same policy input as downstream descriptions.
func preferredImageHost(intent api.WorkflowIntent) *string {
	if intent.Descriptions == nil {
		return nil
	}
	return intent.Descriptions.ImageHost.PreferredHost
}

// mediaRequirementsPreparedForImagePolicy preserves completed default barriers,
// but re-evaluates changed host preferences through the normal saved-link policy.
func mediaRequirementsPreparedForImagePolicy(media *api.MediaArtifactSet, intent api.WorkflowIntent) bool {
	if !mediaRequirementsPreparedForIntent(media, intent.SkipImageHostUpload) {
		return false
	}
	if intent.SkipImageHostUpload || !mediaHasSelectedLocalImages(media) {
		return true
	}
	wanted := preferredImageHost(intent)
	if wanted == nil || media.ImageHostPreference == nil {
		return wanted == nil && media.ImageHostPreference == nil
	}
	return strings.EqualFold(strings.TrimSpace(*wanted), strings.TrimSpace(*media.ImageHostPreference))
}

// mediaRequirementsPreparedForIntent requires successful media preparation and
// matching hosting mode. Requesting skip on prepared media with no selected local
// images needs no new barrier; leaving skip mode still requires hosting preparation.
func mediaRequirementsPreparedForIntent(media *api.MediaArtifactSet, skipImageHostUpload bool) bool {
	if !mediaRequirementsPrepared(media) {
		return false
	}
	return !media.ImageRequirementsPrepared || media.ImageHostUploadSkipped == skipImageHostUpload ||
		(skipImageHostUpload && !mediaHasSelectedLocalImages(media))
}

// mediaHasSelectedLocalImages reports whether selected screenshots or DVD menus
// need image preparation; hosted variants do not count.
func mediaHasSelectedLocalImages(media *api.MediaArtifactSet) bool {
	return media != nil && slices.ContainsFunc(media.Artifacts, func(artifact api.MediaArtifact) bool {
		return artifact.Selected &&
			(artifact.Kind == api.MediaArtifactScreenshot || artifact.Kind == api.MediaArtifactDVDMenu || artifact.Kind == api.MediaArtifactComparison)
	})
}

// mediaRequirementsPrepared accepts successful media with a completed hosting
// barrier, including explicit skip, or with no selected local images to prepare.
func mediaRequirementsPrepared(media *api.MediaArtifactSet) bool {
	if media == nil || !stageSucceeded(media.Status) {
		return false
	}
	if media.ImageRequirementsPrepared {
		return true
	}
	return !mediaHasSelectedLocalImages(media)
}
