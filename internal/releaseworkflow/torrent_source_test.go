// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"errors"
	"slices"
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestCompositeTorrentSourceConflictRequiresAnExplicitChoice(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"confirmed-source", api.TorrentSourceConflictCancel} {
		t.Run(choice, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			module, repository, uploads := newCompositeUploadTestModule(t)
			uploads.torrentConflict = &TorrentSourceConflictError{
				Fingerprint: testFingerprint(t, "two-client-candidates"),
				Conflict: api.TorrentSourceConflict{
					Candidates: []api.TorrentSourceSizeEvidence{
						{
							Client:   "client-one",
							Name:     "Example good",
							InfoHash: "good",
							Status:   api.TorrentSourceSizeMatched,
						},
						{
							Client:   "client-two",
							Name:     "Example bad",
							InfoHash: "bad",
							Status:   api.TorrentSourceSizeMismatched,
							Differences: []api.TorrentSourceSizeDifference{{
								Path:         "Example.mkv",
								LocalBytes:   3,
								TorrentBytes: 4,
							}},
						},
					},
				},
				Options: []api.RequiredActionOption{
					{Value: "confirmed-source", Label: "Use Example good"},
					{Value: api.TorrentSourceConflictCancel, Label: "Cancel"},
				},
			}
			started, err := module.StartUpload(ctx, testOwnerID, compositeUploadTestRequest(false, api.ReleaseWorkflowUploadModeUpload, "torrent-source"))
			if err != nil {
				t.Fatal(err)
			}
			approval := waitCompositeUploadTestOperation(t, module, started)
			blocked := approveCompositeUploadTrackers(t, module, approval, []api.TrackerID{"ALPHA"}, "approve-torrent-source-trackers")
			index := slices.IndexFunc(blocked.Continuation.RequiredActions, func(action api.RequiredAction) bool {
				return action.Kind == api.RequiredActionSelectTorrentSource
			})
			if blocked.Operation.Status != api.StageStatusBlocked || index < 0 || uploads.execution != nil {
				t.Fatalf("conflict did not block execution: operation=%+v actions=%+v execution=%v", blocked.Operation, blocked.Continuation.RequiredActions, uploads.execution)
			}
			action := blocked.Continuation.RequiredActions[index]
			if action.TorrentSourceConflict == nil || len(action.TorrentSourceConflict.Candidates) != 2 ||
				action.TorrentSourceConflict.Candidates[1].Differences[0].TorrentBytes != 4 {
				t.Fatalf("conflict lost candidate evidence: %+v", action)
			}
			selection := &api.ReleaseWorkflowUploadTorrentSourceSelection{Selection: "bad"}
			feedback := api.ReleaseWorkflowUploadFeedback{
				Action: api.ReleaseWorkflowUploadActionIdentity{ID: action.ID, WorkflowRevision: action.WorkflowRevision},
				Response: api.ReleaseWorkflowUploadFeedbackResponse{
					Kind: api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection, TorrentSourceSelection: selection,
				},
				IdempotencyKey: "select-torrent-source",
			}
			if _, err := module.SubmitUploadFeedback(ctx, testOwnerID, blocked.Workflow.ID, feedback); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("ineligible selection error = %v", err)
			}
			selection.Selection = choice
			resumed, err := module.SubmitUploadFeedback(ctx, testOwnerID, blocked.Workflow.ID, feedback)
			if err != nil {
				t.Fatal(err)
			}
			if choice == api.TorrentSourceConflictCancel {
				beforeReplay := compositeUploadTestOperationCount(repository, blocked.Workflow.ID)
				replayed, err := module.SubmitUploadFeedback(ctx, testOwnerID, blocked.Workflow.ID, feedback)
				if err != nil || resumed.Workflow.Status != api.WorkflowStatusCanceled || replayed.Workflow.Status != api.WorkflowStatusCanceled ||
					beforeReplay != compositeUploadTestOperationCount(repository, blocked.Workflow.ID) || uploads.execution != nil {
					t.Fatalf("cancellation was not terminal: initial=%s replay=%s execution=%v err=%v",
						resumed.Workflow.Status, replayed.Workflow.Status, uploads.execution, err)
				}
				return
			}
			completed := waitCompositeUploadTestOperation(t, module, resumed)
			if completed.UploadResult == nil || uploads.execution == nil || uploads.execution.executions != 1 {
				t.Fatalf("eligible selection did not resume exact upload: operation=%+v execution=%v", completed.Operation, uploads.execution)
			}
		})
	}
}

func TestCancelTorrentSourceConflictDuringFailedUploadRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	module, repository, uploads := newCompositeUploadTestModule(t)
	uploads.failed = map[api.TrackerID]bool{"ALPHA": true}
	started, err := module.StartUpload(ctx, testOwnerID, compositeUploadTestRequest(false, api.ReleaseWorkflowUploadModeUpload, "retry-source"))
	if err != nil {
		t.Fatal(err)
	}
	approval := waitCompositeUploadTestOperation(t, module, started)
	failed := approveCompositeUploadTrackers(t, module, approval, []api.TrackerID{"ALPHA"}, "approve-retry-source")
	if failed.UploadResult == nil || failed.UploadResult.Status != api.StageStatusFailed {
		t.Fatalf("expected retained failed upload, got %+v", failed.UploadResult)
	}
	uploads.torrentConflict = &TorrentSourceConflictError{
		Fingerprint: testFingerprint(t, "retry-conflict"),
		Conflict: api.TorrentSourceConflict{Candidates: []api.TorrentSourceSizeEvidence{{
			Client:   "client",
			Name:     "Example",
			InfoHash: "old",
			Status:   api.TorrentSourceSizeMismatched,
			Differences: []api.TorrentSourceSizeDifference{{
				Path:         "Example.mkv",
				LocalBytes:   3,
				TorrentBytes: 4,
			}},
		}}},
		Options: []api.RequiredActionOption{{Value: api.TorrentSourceConflictCancel, Label: "Cancel"}},
	}
	blocked := executeCommand(t, module, RetryFailedUploadsCommand{
		WorkflowID:       failed.Workflow.ID,
		ExpectedRevision: failed.Workflow.Revision,
		IdempotencyKey:   "retry-source-conflict",
		Retry:            api.FailedTrackerRetryRef{Result: *failed.Workflow.UploadResult, TrackerIDs: []api.TrackerID{"ALPHA"}},
	})
	index := slices.IndexFunc(blocked.Workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionSelectTorrentSource
	})
	if index < 0 || blocked.Workflow.Status != api.WorkflowStatusBlocked {
		t.Fatalf("retry did not pause on conflict: %+v", blocked.Workflow)
	}
	action := blocked.Workflow.RequiredActions[index]
	canceled := executeCommand(t, module, ResolveActionCommand{
		WorkflowID:       blocked.Workflow.ID,
		ExpectedRevision: blocked.Workflow.Revision,
		IdempotencyKey:   "cancel-retry-source",
		Answer: api.RequiredActionAnswer{
			ActionID:         action.ID,
			WorkflowRevision: action.WorkflowRevision,
			SelectedValues:   []string{api.TorrentSourceConflictCancel},
		},
	})
	retained, err := repository.Load(ctx, testOwnerID, failed.Workflow.ID)
	if err != nil || canceled.Workflow.Status != api.WorkflowStatusCanceled || canceled.Workflow.UploadResult != nil ||
		retained.UploadResults[failed.UploadResult.ID].Status != api.StageStatusFailed {
		t.Fatalf("retry cancellation damaged upload history: status=%s current=%v err=%v", canceled.Workflow.Status, canceled.Workflow.UploadResult, err)
	}
}
