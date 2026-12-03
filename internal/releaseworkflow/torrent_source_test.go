// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

const (
	torrentSourceMatchedHash    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	torrentSourceMismatchedHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	torrentSourceRenamedHash    = "cccccccccccccccccccccccccccccccccccccccc"
)

func torrentSourceTestSources() api.ClientTorrentSources {
	return api.GroupClientTorrents([]api.TorrentSourceSizeEvidence{
		{
			Client:   "client-one",
			Name:     "Example.mkv",
			InfoHash: torrentSourceMatchedHash,
			SavePath: "/data/one",
			Status:   api.TorrentSourceSizeMatched,
		},
		{
			Client:   "client-two",
			Name:     "Example.mkv",
			InfoHash: torrentSourceMismatchedHash,
			SavePath: "/data/two",
			Status:   api.TorrentSourceSizeMismatched,
			Differences: []api.TorrentSourceSizeDifference{{
				Path:         "Example.mkv",
				LocalBytes:   3,
				TorrentBytes: 4,
			}},
		},
		{
			Client:   "client-two",
			Name:     "Renamed.mkv",
			InfoHash: torrentSourceRenamedHash,
			SavePath: "/data/renamed",
			Status:   api.TorrentSourceSizeMatched,
		},
	}, []api.ClientTorrentCandidate{{
		Client:   "client-one",
		InfoHash: torrentSourceMatchedHash,
	}, {
		Client:            "client-two",
		InfoHash:          torrentSourceRenamedHash,
		AlternativeLayout: true,
	}}, "", "", false)
}

// torrentSourceTestPreparer blocks until preparation is pinned or told to ignore clients.
func torrentSourceTestPreparer(record func(api.PrepareInput)) ReleasePreparerFunc {
	preparer := testPreparer()
	base := preparer.PrepareFunc
	preparer.PrepareFunc = func(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
		record(input)
		if input.Search.InfoHash == "" && !input.Search.IgnoreSource {
			return api.PrepareResult{}, &api.TorrentSourceSelectionRequiredError{SourcePath: input.SourcePath, Sources: torrentSourceTestSources()}
		}
		return base(ctx, input)
	}
	return preparer
}

func TestPreparationPinsChosenClientTorrent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name         string
		choice       string
		restateInput bool
		wantHash     string
		wantClient   string
		wantIgnore   bool
	}{
		{
			name:         "torrent",
			choice:       api.TorrentSourceOptionValue("client-one", torrentSourceMatchedHash),
			restateInput: true,
			wantHash:     torrentSourceMatchedHash,
			wantClient:   "client-one",
		},
		{
			name:       "ignore clients",
			choice:     api.TorrentSourceIgnoreClients,
			wantIgnore: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var inputs []api.PrepareInput
			module, _ := newTestModule(t, torrentSourceTestPreparer(func(input api.PrepareInput) {
				mu.Lock()
				defer mu.Unlock()
				inputs = append(inputs, input)
			}))
			input := api.PrepareInput{SourcePath: `C:\releases\Example.mkv`}
			created := executeCommand(t, module, CreateWorkflowCommand{})
			blocked := executeCommand(t, module, PrepareReleaseCommand{
				WorkflowID:       created.Workflow.ID,
				ExpectedRevision: created.Workflow.Revision,
				Input:            input,
			})
			if blocked.Workflow.Status != api.WorkflowStatusBlocked || len(blocked.Workflow.RequiredActions) != 1 {
				t.Fatalf("size disagreement did not block preparation: %#v", blocked.Workflow)
			}
			action := blocked.Workflow.RequiredActions[0]
			values := make([]string, 0, len(action.Options))
			for _, option := range action.Options {
				values = append(values, option.Value)
			}
			wantValues := []string{
				api.TorrentSourceOptionValue("client-one", torrentSourceMatchedHash), api.TorrentSourceIgnoreClients, api.TorrentSourceConflictCancel,
			}
			if action.Kind != api.RequiredActionSelectTorrentSource || action.TorrentSources == nil || len(action.TorrentSources.Groups) != 3 ||
				!action.TorrentSources.Groups[0].Reusable || action.TorrentSources.Groups[1].Reusable ||
				!slices.Equal(values, wantValues) {
				t.Fatalf("torrent source action = %#v options=%v", action, values)
			}

			request := api.ContinueReleaseWorkflowRequest{
				Authority:      &api.WorkflowAuthority{WorkflowID: blocked.Workflow.ID, ExpectedRevision: blocked.Workflow.Revision},
				IdempotencyKey: "choose-torrent-source",
				Goal:           api.WorkflowGoalPrepared,
				Answers: []api.RequiredActionAnswer{{
					ActionID:         action.ID,
					WorkflowRevision: action.WorkflowRevision,
					SelectedValues:   []string{test.choice},
				}},
			}
			if test.restateInput {
				request.Intent.Preparation = &input
			}
			accepted, err := module.Continue(t.Context(), testOwnerID, request)
			if err != nil {
				t.Fatal(err)
			}
			if accepted.Operation == nil || accepted.PreparationOperationID != accepted.Operation.ID {
				t.Fatalf("choice did not resume preparation: %#v", accepted.Operation)
			}
			waitForWorkflowOperation(t, module, accepted.Workflow.ID, accepted.Operation.ID,
				func(status api.WorkflowOperationStatus) bool { return isTerminalProgressStatus(status.Status) })
			prepared, err := module.Current(t.Context(), testOwnerID, accepted.Workflow.ID)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			last := inputs[len(inputs)-1]
			mu.Unlock()
			if prepared.Release == nil || prepared.Workflow.Status != api.WorkflowStatusActive ||
				last.Search.InfoHash != test.wantHash || last.Search.SourceClient != test.wantClient || last.Search.IgnoreSource != test.wantIgnore ||
				last.Search.Client != nil {
				t.Fatalf("prepared status=%s release=%t search=%#v", prepared.Workflow.Status, prepared.Release != nil, last.Search)
			}

			// The caller's unchanged request remains satisfied by the pinned preparation.
			repeated, err := module.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
				Authority:      &api.WorkflowAuthority{WorkflowID: prepared.Workflow.ID, ExpectedRevision: prepared.Workflow.Revision},
				IdempotencyKey: "repeat-prepared",
				Goal:           api.WorkflowGoalPrepared,
				Intent:         api.WorkflowIntent{Preparation: &input},
			})
			if err != nil || repeated.Workflow.Revision != prepared.Workflow.Revision {
				t.Fatalf("pinned preparation was not stable: revision %d -> %d err=%v", prepared.Workflow.Revision, repeated.Workflow.Revision, err)
			}
			if _, err := module.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
				Authority:      &api.WorkflowAuthority{WorkflowID: prepared.Workflow.ID, ExpectedRevision: prepared.Workflow.Revision},
				IdempotencyKey: "assess-prepared-source",
				Goal:           api.WorkflowGoalTrackersAssessed,
				Intent:         api.WorkflowIntent{Preparation: &input},
			}); err != nil {
				t.Fatalf("continuation lost the accepted search policy: %v", err)
			}
		})
	}
}

func TestTorrentSourceChoiceRejectsUnofferedTorrentAndCancels(t *testing.T) {
	t.Parallel()
	module, repository := newTestModule(t, torrentSourceTestPreparer(func(api.PrepareInput) {}))
	created := executeCommand(t, module, CreateWorkflowCommand{})
	blocked := executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       created.Workflow.ID,
		ExpectedRevision: created.Workflow.Revision,
		Input:            api.PrepareInput{SourcePath: `C:\releases\Example.mkv`},
	})
	action := blocked.Workflow.RequiredActions[0]
	resolve := func(value string) (CommandResult, error) {
		return module.Execute(t.Context(), testOwnerID, ResolveActionCommand{
			WorkflowID:       blocked.Workflow.ID,
			ExpectedRevision: blocked.Workflow.Revision,
			Answer: api.RequiredActionAnswer{
				ActionID:         action.ID,
				WorkflowRevision: action.WorkflowRevision,
				SelectedValues:   []string{value},
			},
			IdempotencyKey: "resolve-" + value,
		})
	}
	if _, err := resolve(api.TorrentSourceOptionValue("client-two", torrentSourceMismatchedHash)); err == nil {
		t.Fatal("a torrent with other file sizes was accepted as the source")
	}
	// A same-sized torrent without a reusable export would only fail its pin.
	if _, err := resolve(api.TorrentSourceOptionValue("client-two", torrentSourceRenamedHash)); err == nil {
		t.Fatal("a torrent without a reusable export was offered as the source")
	}
	canceled, err := resolve(api.TorrentSourceConflictCancel)
	if err != nil || canceled.Workflow.Status != api.WorkflowStatusCanceled {
		t.Fatalf("cancel status=%s err=%v", canceled.Workflow.Status, err)
	}
	state, err := repository.Load(t.Context(), testOwnerID, blocked.Workflow.ID)
	if err != nil || state.TorrentSourceSelection != nil {
		t.Fatalf("cancellation retained the torrent choice: %#v err=%v", state.TorrentSourceSelection, err)
	}
}

func TestChosenTorrentThatCannotBeUsedIsAskedAgain(t *testing.T) {
	t.Parallel()
	preparer := testPreparer()
	base := preparer.PrepareFunc
	sawPin := false
	preparer.PrepareFunc = func(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
		if input.Search.InfoHash != "" {
			sawPin = true
			return api.PrepareResult{}, &api.ClientTorrentPinError{InfoHash: input.Search.InfoHash, Reason: "it was not found in the searched clients"}
		}
		if sawPin && !input.Controls.RequireTorrentSourceChoice {
			return base(ctx, input)
		}
		return api.PrepareResult{}, &api.TorrentSourceSelectionRequiredError{SourcePath: input.SourcePath, Sources: torrentSourceTestSources()}
	}
	module, repository := newTestModule(t, preparer)
	input := api.PrepareInput{SourcePath: `C:\releases\Example.mkv`}
	created := executeCommand(t, module, CreateWorkflowCommand{})
	blocked := executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       created.Workflow.ID,
		ExpectedRevision: created.Workflow.Revision,
		Input:            input,
	})
	action := blocked.Workflow.RequiredActions[0]
	answered := executeCommand(t, module, ResolveActionCommand{
		WorkflowID:       blocked.Workflow.ID,
		ExpectedRevision: blocked.Workflow.Revision,
		Answer: api.RequiredActionAnswer{
			ActionID:         action.ID,
			WorkflowRevision: action.WorkflowRevision,
			SelectedValues:   []string{api.TorrentSourceOptionValue("client-one", torrentSourceMatchedHash)},
		},
	})
	reblocked := executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       answered.Workflow.ID,
		ExpectedRevision: answered.Workflow.Revision,
		Input:            input,
	})
	if reblocked.Workflow.Status != api.WorkflowStatusBlocked || len(reblocked.Workflow.RequiredActions) != 1 ||
		reblocked.Workflow.RequiredActions[0].Kind != api.RequiredActionSelectTorrentSource || reblocked.Workflow.RequiredActions[0].ID == action.ID {
		t.Fatalf("unusable choice was not asked again: %#v", reblocked.Workflow)
	}
	state, err := repository.Load(t.Context(), testOwnerID, answered.Workflow.ID)
	if err != nil || state.TorrentSourceSelection == nil || state.TorrentSourceSelection.Answered {
		t.Fatalf("unusable choice was retained: %#v err=%v", state.TorrentSourceSelection, err)
	}
}

func TestExplicitInfoHashOverridesRecordedTorrentChoice(t *testing.T) {
	t.Parallel()
	state := &State{TorrentSourceSelection: &torrentSourceSelection{
		SourcePath: `C:\releases\Example.mkv`,
		Answered:   true,
		Client:     "client-one",
		InfoHash:   torrentSourceMatchedHash,
	}}
	explicit := api.PrepareInput{SourcePath: `C:\releases\Example.mkv`, Search: api.ClientSearchPolicy{InfoHash: torrentSourceMismatchedHash}}
	if applyTorrentSourceSelection(state, &explicit) || explicit.Search.InfoHash != torrentSourceMismatchedHash || explicit.Search.Client != nil {
		t.Fatalf("recorded choice replaced --infohash: %#v", explicit.Search)
	}
	other := api.PrepareInput{SourcePath: `C:\releases\Other.mkv`}
	if applyTorrentSourceSelection(state, &other) || other.Search.InfoHash != "" {
		t.Fatalf("recorded choice leaked to another source: %#v", other.Search)
	}
}

func TestRecordedTorrentChoiceAppliesToAbsoluteSource(t *testing.T) {
	t.Parallel()
	relative := filepath.Join("releases", "Example.mkv")
	absolute, err := filepath.Abs(relative)
	if err != nil {
		t.Fatal(err)
	}
	state := &State{TorrentSourceSelection: &torrentSourceSelection{
		SourcePath: relative,
		Answered:   true,
		Client:     "client-one",
		InfoHash:   torrentSourceMatchedHash,
	}}
	input := api.PrepareInput{SourcePath: absolute}
	if !applyTorrentSourceSelection(state, &input) || input.Search.InfoHash != torrentSourceMatchedHash || input.Search.SourceClient != "client-one" {
		t.Fatalf("choice for %q was not applied to %q: %#v", relative, absolute, input.Search)
	}
}

func TestCompositeTorrentSourceFeedbackResumesPreparation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	module, repository, uploads := newCompositeUploadTestModule(t)
	var mu sync.Mutex
	var pinned []api.ClientSearchPolicy
	module.preparer = torrentSourceTestPreparer(func(input api.PrepareInput) {
		mu.Lock()
		defer mu.Unlock()
		pinned = append(pinned, input.Search)
	})
	started, err := module.StartUpload(ctx, testOwnerID, compositeUploadTestRequest(false, api.ReleaseWorkflowUploadModeUpload, "composite-torrent-source"))
	if err != nil {
		t.Fatal(err)
	}
	blocked := waitCompositeUploadTestOperation(t, module, started)
	index := slices.IndexFunc(blocked.Continuation.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionSelectTorrentSource
	})
	if index < 0 || blocked.Release != nil || uploads.execution != nil {
		t.Fatalf("composite preparation did not stop for a torrent choice: %#v", blocked.Continuation.RequiredActions)
	}
	action := blocked.Continuation.RequiredActions[index]
	resumed, err := module.SubmitUploadFeedback(ctx, testOwnerID, blocked.Workflow.ID, api.ReleaseWorkflowUploadFeedback{
		Action: api.ReleaseWorkflowUploadActionIdentity{ID: action.ID, WorkflowRevision: action.WorkflowRevision},
		Response: api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection,
			TorrentSourceSelection: &api.ReleaseWorkflowUploadTorrentSourceSelection{
				Selection: api.TorrentSourceOptionValue("client-one", torrentSourceMatchedHash),
			},
		},
		IdempotencyKey: "select-composite-torrent-source",
	})
	if err != nil {
		t.Fatal(err)
	}
	prepared := waitCompositeUploadTestOperation(t, module, resumed)
	mu.Lock()
	last := pinned[len(pinned)-1]
	mu.Unlock()
	if prepared.Release == nil || last.InfoHash != torrentSourceMatchedHash || last.SourceClient != "client-one" || last.Client != nil {
		t.Fatalf("composite did not prepare with the chosen torrent: release=%t search=%#v", prepared.Release != nil, last)
	}
	state, err := repository.Load(ctx, testOwnerID, prepared.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := module.hydrateCompositePreparedRelease(ctx, testOwnerID, prepared, &state); err != nil {
		t.Fatalf("composite worker could not hydrate the selected source: %v", err)
	}
}
