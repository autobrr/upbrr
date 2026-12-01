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

type torrentSourceDecision struct {
	Release api.ReleaseSnapshotRef
	Action  api.RequiredActionID
	Choice  TorrentSourceChoice
}

// blockForTorrentSourceConflict exposes a comparison as a global required
// action rather than permitting any lane to execute or create a fallback.
func (m *Module) blockForTorrentSourceConflict(state *State, revision api.WorkflowRevision, now time.Time, cause error) (CommandResult, error) {
	var conflict *TorrentSourceConflictError
	if !errors.As(cause, &conflict) || state.Workflow.Release == nil {
		return CommandResult{}, cause
	}
	id, err := m.newID("torrent-source")
	if err != nil {
		return CommandResult{}, err
	}
	prompt := "Compare the torrent source sizes below, then select a matching reusable torrent or cancel."
	if len(conflict.Options) == 1 {
		prompt = "No matching torrent can be reused. Check the source sizes below, then cancel."
	}
	action := api.RequiredAction{
		ID:                    api.RequiredActionID(id),
		Kind:                  api.RequiredActionSelectTorrentSource,
		Status:                api.RequiredActionStatusPending,
		WorkflowRevision:      revision,
		CreatedAt:             now,
		Prompt:                prompt,
		TorrentSourceConflict: &conflict.Conflict,
		Options:               conflict.Options,
	}
	state.TorrentSourceDecision = &torrentSourceDecision{
		Release: *state.Workflow.Release,
		Action:  action.ID,
		Choice:  TorrentSourceChoice{Fingerprint: conflict.Fingerprint},
	}
	state.Workflow.DryRun = nil
	state.Workflow.RequiredActions = slices.DeleteFunc(state.Workflow.RequiredActions, func(a api.RequiredAction) bool {
		return a.Kind == api.RequiredActionSelectTorrentSource
	})
	state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, action)
	state.Workflow.Status = api.WorkflowStatusBlocked
	return CommandResult{}, nil
}

func (m *Module) resolveTorrentSourceAction(
	ctx context.Context,
	ownerID string,
	state *State,
	index int,
	answer api.RequiredActionAnswer,
) (CommandResult, error) {
	action := state.Workflow.RequiredActions[index]
	decision := state.TorrentSourceDecision
	if decision == nil || decision.Action != action.ID || decision.Choice.Value != "" ||
		state.Workflow.Release == nil || decision.Release != *state.Workflow.Release ||
		answer.WorkflowRevision != action.WorkflowRevision || len(answer.SelectedValues) != 1 ||
		answer.TextValue != nil || answer.Confirmed != nil {
		return CommandResult{}, fmt.Errorf("%w: torrent source requires a current explicit choice", ErrInvalidTransition)
	}
	value := answer.SelectedValues[0]
	if !slices.ContainsFunc(action.Options, func(option api.RequiredActionOption) bool { return option.Value == value }) {
		return CommandResult{}, fmt.Errorf("%w: torrent source choice is not available", ErrInvalidTransition)
	}
	if value == api.TorrentSourceConflictCancel {
		// Cancellation clears the current result reference with its dependencies.
		// The prior immutable upload result remains in state.UploadResults.
		return m.cancelWorkflow(ctx, ownerID, state)
	}
	decision.Choice.Value = value
	state.Workflow.RequiredActions = slices.Delete(state.Workflow.RequiredActions, index, index+1)
	if !hasPendingRequiredAction(state.Workflow.RequiredActions) {
		state.Workflow.Status = api.WorkflowStatusActive
		if state.Workflow.UploadResult != nil {
			state.Workflow.Status = api.WorkflowStatusCompleted
		}
	}
	return CommandResult{}, nil
}
