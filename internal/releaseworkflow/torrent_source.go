// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

// torrentSourceSelection records the preparation answer for one source. An
// answered selection pins InfoHash on Client, or Ignore excludes every client.
type torrentSourceSelection struct {
	SourcePath string
	Action     api.RequiredActionID
	Answered   bool
	Ignore     bool
	Client     string
	InfoHash   string
}

// applyTorrentSourceSelection pins an answered choice for the same source. An
// explicit infohash in the request remains authoritative.
func applyTorrentSourceSelection(state *State, input *api.PrepareInput) bool {
	selection := state.TorrentSourceSelection
	if selection == nil || !selection.Answered || strings.TrimSpace(input.Search.InfoHash) != "" ||
		strings.TrimSpace(selection.SourcePath) != strings.TrimSpace(input.SourcePath) {
		return false
	}
	if selection.Ignore {
		input.Search.Client = new("none")
		return true
	}
	input.Search.InfoHash = selection.InfoHash
	input.Search.Client = new(selection.Client)
	return true
}

// torrentSourceActionOptions offers only torrents whose sizes match the selected
// files, because a pinned torrent must be reusable for this source.
func torrentSourceActionOptions(sources api.ClientTorrentSources) []api.RequiredActionOption {
	var options []api.RequiredActionOption
	for _, group := range sources.Groups {
		if group.Status != api.TorrentSourceSizeMatched {
			continue
		}
		for _, torrent := range group.Torrents {
			// A torrent found only by size may name its files differently; its
			// export cannot supply this source, so choosing it would fail.
			if !torrent.Reusable {
				continue
			}
			label := fmt.Sprintf("Use %s on %s", torrent.Name, torrent.Client)
			if torrent.SavePath != "" {
				label += " at " + torrent.SavePath
			}
			options = append(options, api.RequiredActionOption{
				Value: api.TorrentSourceOptionValue(torrent.Client, torrent.InfoHash),
				Label: label + " (" + torrent.InfoHash + ")",
			})
		}
	}
	return append(options,
		api.RequiredActionOption{Value: api.TorrentSourceIgnoreClients, Label: "Don't use a client torrent; create a new torrent from the local files"},
		api.RequiredActionOption{Value: api.TorrentSourceConflictCancel, Label: "Cancel"},
	)
}

// blockForTorrentSourceSelection replaces workflow failures with one pending,
// revision-bound torrent choice and marks preparation blocked.
func (m *Module) blockForTorrentSourceSelection(
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	input api.PrepareInput,
	required *api.TorrentSourceSelectionRequiredError,
) error {
	actionID, err := m.newID("action")
	if err != nil {
		return err
	}
	sources := required.Sources
	state.TorrentSourceSelection = &torrentSourceSelection{SourcePath: strings.TrimSpace(input.SourcePath), Action: api.RequiredActionID(actionID)}
	retained := input
	state.PreparationInput = &retained
	state.Workflow.Status = api.WorkflowStatusBlocked
	state.Workflow.RequiredActions = []api.RequiredAction{{
		ID:               api.RequiredActionID(actionID),
		Kind:             api.RequiredActionSelectTorrentSource,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: nextRevision,
		Prompt: "Client torrents disagree with the selected files' sizes. " +
			"Choose the torrent to use; it is carried through upload and other torrents must match its sizes.",
		TorrentSources: &sources,
		Options:        torrentSourceActionOptions(sources),
		CreatedAt:      now,
	}}
	state.Workflow.Failures = nil
	return nil
}

// resolveTorrentSourceAction records the choice. The next preparation applies it.
func (m *Module) resolveTorrentSourceAction(
	ctx context.Context,
	ownerID string,
	state *State,
	index int,
	answer api.RequiredActionAnswer,
) (CommandResult, error) {
	action := state.Workflow.RequiredActions[index]
	selection := state.TorrentSourceSelection
	if selection == nil || selection.Action != action.ID || selection.Answered ||
		answer.WorkflowRevision != action.WorkflowRevision || len(answer.SelectedValues) != 1 ||
		answer.TextValue != nil || answer.Confirmed != nil {
		return CommandResult{}, fmt.Errorf("%w: torrent source requires a current explicit choice", ErrInvalidTransition)
	}
	value := answer.SelectedValues[0]
	if !slices.ContainsFunc(action.Options, func(option api.RequiredActionOption) bool { return option.Value == value }) {
		return CommandResult{}, fmt.Errorf("%w: torrent source choice is not available", ErrInvalidTransition)
	}
	switch value {
	case api.TorrentSourceConflictCancel:
		return m.cancelWorkflow(ctx, ownerID, state)
	case api.TorrentSourceIgnoreClients:
		selection.Ignore = true
	default:
		client, infoHash, ok := api.ParseTorrentSourceOptionValue(value)
		if !ok {
			return CommandResult{}, fmt.Errorf("%w: torrent source choice is malformed", ErrInvalidTransition)
		}
		selection.Client, selection.InfoHash = client, infoHash
	}
	selection.Answered = true
	state.Workflow.RequiredActions = slices.Delete(state.Workflow.RequiredActions, index, index+1)
	if !hasPendingRequiredAction(state.Workflow.RequiredActions) {
		state.Workflow.Status = api.WorkflowStatusActive
	}
	return CommandResult{}, nil
}
