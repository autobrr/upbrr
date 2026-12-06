// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/pkg/api"
)

type cliWorkflowCoreFake struct {
	searchFn               func(context.Context, api.ProviderSearchRequest) (api.ProviderSearchResult, error)
	liveTest               bool
	liveStarts             int
	current                releaseworkflow.CommandResult
	commands               []releaseworkflow.Command
	continuations          []api.ContinueReleaseWorkflowRequest
	continueFn             func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error)
	uploadRequests         []api.CreateReleaseWorkflowUploadRequest
	uploadFeedback         []api.ReleaseWorkflowUploadFeedback
	startUploadFn          func(api.CreateReleaseWorkflowUploadRequest) (releaseworkflow.CommandResult, error)
	startProgress          []api.DupeProgressUpdate
	feedbackFn             func(api.ReleaseWorkflowUploadFeedback) (releaseworkflow.CommandResult, error)
	operation              api.WorkflowOperationStatus
	events                 []api.WorkflowEvent
	eventBatches           [][]api.WorkflowEvent
	eventBatch             int
	eventAfters            []uint64
	queueOperation         bool
	cancelCalls            int
	inputHistory           api.InputHistory
	inputHistoryErr        error
	activeInput            api.ActiveInputSnapshot
	sourceRecoveryInputs   map[string]api.ActiveInputSnapshot
	recoverySourceQueries  []string
	releaseRequests        []api.ReleaseActiveInputRequest
	cleanupContextErr      error
	activeInputContextErr  error
	activeInputHasDeadline bool
	recoveryInput          api.ActiveInputSnapshot
	recoverCalls           int
	reconcileRequests      []api.ReconcileActiveInputRequest
	reconcileError         error
	audioResult            *api.AudioAnalysisResult
}

func (f *cliWorkflowCoreFake) SearchProviderCandidates(ctx context.Context, request api.ProviderSearchRequest) (api.ProviderSearchResult, error) {
	if f.searchFn != nil {
		return f.searchFn(ctx, request)
	}
	return api.ProviderSearchResult{Query: request.Query, Category: request.Category}, nil
}

type cliWorkflowActiveInputCore struct {
	*cliWorkflowCoreFake
	module *releaseworkflow.Module
}

func (c *cliWorkflowActiveInputCore) GetActiveInput(ctx context.Context, ownerID string) (api.ActiveInputSnapshot, error) {
	record, err := c.module.ActiveInput(ctx, ownerID)
	if err != nil {
		return api.ActiveInputSnapshot{}, fmt.Errorf("test active input: %w", err)
	}
	snapshot := api.ActiveInputSnapshot{
		State:         record.State,
		Revision:      record.Revision,
		InputID:       record.InputID,
		SourceVersion: record.SourceVersion,
	}
	if record.WorkflowID == "" {
		return snapshot, nil
	}
	current, err := c.module.Current(ctx, ownerID, record.WorkflowID)
	if err != nil {
		return api.ActiveInputSnapshot{}, fmt.Errorf("test current workflow: %w", err)
	}
	snapshot.Current = &current
	return snapshot, nil
}

func (c *cliWorkflowActiveInputCore) GetActiveInputForSource(ctx context.Context, owner, source string) (api.ActiveInputSnapshot, error) {
	active, err := c.GetActiveInput(ctx, owner)
	if err != nil || active.State != api.ActiveInputEmpty {
		return active, err
	}
	active.RecoveryWorkflowIDs, err = c.module.LegacyRecoveryWorkflowIDsForSource(ctx, owner, source)
	if err != nil {
		return active, fmt.Errorf("test source recovery: %w", err)
	}
	return active, nil
}

func (c *cliWorkflowActiveInputCore) ContinueReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
) (releaseworkflow.CommandResult, error) {
	current, err := c.module.Continue(ctx, ownerID, request)
	if err != nil {
		return releaseworkflow.CommandResult{}, fmt.Errorf("test continue workflow: %w", err)
	}
	return current, nil
}

func (f *cliWorkflowCoreFake) RecoverLegacyActiveInput(context.Context, string, api.RecoverLegacyActiveInputRequest) (api.ActiveInputSnapshot, error) {
	f.recoverCalls++
	f.activeInput = f.recoveryInput
	return f.recoveryInput, nil
}

func (f *cliWorkflowCoreFake) ReconcileActiveInput(_ context.Context, _ string, request api.ReconcileActiveInputRequest) (api.ActiveInputSnapshot, error) {
	f.reconcileRequests = append(f.reconcileRequests, request)
	if f.reconcileError != nil {
		return api.ActiveInputSnapshot{}, f.reconcileError
	}
	f.activeInput = api.ActiveInputSnapshot{State: api.ActiveInputEmpty}
	return f.activeInput, nil
}

func (f *cliWorkflowCoreFake) GetActiveInputForSource(ctx context.Context, owner, source string) (api.ActiveInputSnapshot, error) {
	f.recoverySourceQueries = append(f.recoverySourceQueries, source)
	if result, ok := f.sourceRecoveryInputs[source]; ok {
		return result, nil
	}
	return f.GetActiveInput(ctx, owner)
}

func (f *cliWorkflowCoreFake) GetActiveInput(ctx context.Context, _ string) (api.ActiveInputSnapshot, error) {
	f.activeInputContextErr = ctx.Err()
	_, f.activeInputHasDeadline = ctx.Deadline()
	return f.activeInput, nil
}

func (f *cliWorkflowCoreFake) ReleaseActiveInput(ctx context.Context, _ string, request api.ReleaseActiveInputRequest) (api.ActiveInputSnapshot, error) {
	f.cleanupContextErr = ctx.Err()
	f.releaseRequests = append(f.releaseRequests, request)
	f.activeInput = api.ActiveInputSnapshot{State: api.ActiveInputEmpty, Revision: request.ExpectedRevision + 1}
	return f.activeInput, nil
}

func TestCLIReleasesOnlyOwnedInputWithFreshCleanupContext(t *testing.T) {
	t.Parallel()
	current := releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow-owned"}}
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{
		State:    api.ActiveInputActive,
		Revision: 7,
		Current:  &api.ReleaseWorkflowCurrent{Workflow: current.Workflow},
	}}
	session := &cliWorkflowSession{
		core:       core,
		current:    current,
		logger:     api.NopLogger{},
		inputClaim: cliInputSlotClaim{workflowID: current.Workflow.ID, revision: 7},
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	session.releaseActiveInput(ctx)
	if core.cleanupContextErr != nil || len(core.releaseRequests) != 1 || core.releaseRequests[0].ExpectedRevision != 7 {
		t.Fatalf("cleanup requests = %#v, context = %v", core.releaseRequests, core.cleanupContextErr)
	}
	core.activeInput = api.ActiveInputSnapshot{
		State:    api.ActiveInputActive,
		Revision: 8,
		Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-other"}},
	}
	session.releaseActiveInput(ctx)
	if len(core.releaseRequests) != 1 {
		t.Fatal("cleanup released a replacement input")
	}
}

func TestCLIInitialContinuationBindsPostDupeTrackerPolicy(t *testing.T) {
	t.Parallel()
	inputs, err := db.Open(filepath.Join(t.TempDir(), "input.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inputs.Close() })
	if err := inputs.Migrate(); err != nil {
		t.Fatal(err)
	}
	workflows := releaseworkflow.NewMemoryRepository()
	module, err := releaseworkflow.New(
		workflows,
		releaseworkflow.NewMemoryPrivateResourceStore(),
		releaseworkflow.ReleasePreparerFunc{},
		releaseworkflow.WithActiveInputs(inputs, func(_ context.Context, input api.PrepareInput) (api.InputRecord, error) {
			return api.InputRecord{
				CanonicalPath: input.SourcePath,
				SourceVersion: "verified",
				Manifest:      []byte(`{}`),
			}, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = module.SharedCoordinator().Shutdown(context.Background()) })
	coreSvc := &cliWorkflowActiveInputCore{cliWorkflowCoreFake: &cliWorkflowCoreFake{}, module: module}
	session := &cliWorkflowSession{core: coreSvc, logger: api.NopLogger{}}
	if err := session.executeContinuation(t.Context(), api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "cli-initial-tracker-policy",
		Goal:           api.WorkflowGoalInputReady,
		Intent:         api.WorkflowIntent{Preparation: &api.PrepareInput{SourcePath: filepath.Join(t.TempDir(), "source.mkv")}},
	}); err != nil {
		t.Fatalf("execute initial continuation: %v", err)
	}
	state, err := workflows.Load(t.Context(), cliWorkflowOwnerID, session.current.Workflow.ID)
	if err != nil {
		t.Fatalf("load CLI-created workflow: %v", err)
	}
	if state.TrackerDecisionMode != releaseworkflow.TrackerDecisionModePostDupeGate {
		t.Fatalf("CLI initial tracker decision mode = %q", state.TrackerDecisionMode)
	}
}

func TestCLIReleasesCommittedInitialInputAfterContinuationFailure(t *testing.T) {
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{State: api.ActiveInputEmpty, Revision: 5}}
	ctx, cancel := context.WithCancel(t.Context())
	core.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		core.activeInput = api.ActiveInputSnapshot{
			State:    api.ActiveInputActive,
			Revision: 7,
			Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-committed"}},
		}
		cancel()
		return releaseworkflow.CommandResult{}, errors.New("synthetic post-open failure")
	}
	session := &cliWorkflowSession{core: core, logger: api.NopLogger{}}
	if err := session.executeContinuation(ctx, api.ContinueReleaseWorkflowRequest{IdempotencyKey: "initial", Goal: api.WorkflowGoalPrepared}); err == nil {
		t.Fatal("expected post-open continuation failure")
	}
	if session.current.Workflow.ID != "" {
		t.Fatalf("failed continuation retained current workflow %#v", session.current.Workflow)
	}
	if session.inputClaim.workflowID != "workflow-committed" || session.inputClaim.revision != 7 {
		t.Fatalf("failed continuation cleanup claim = %#v", session.inputClaim)
	}
	if core.activeInputContextErr != nil || !core.activeInputHasDeadline {
		t.Fatalf("post-open resync context err=%v deadline=%t", core.activeInputContextErr, core.activeInputHasDeadline)
	}
	session.releaseActiveInput(ctx)
	if core.cleanupContextErr != nil || len(core.releaseRequests) != 1 || core.releaseRequests[0].ExpectedRevision != 7 {
		t.Fatalf("failed continuation cleanup = %#v context=%v", core.releaseRequests, core.cleanupContextErr)
	}

	core.activeInput = api.ActiveInputSnapshot{
		State:    api.ActiveInputActive,
		Revision: 8,
		Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-newer"}},
	}
	session.releaseActiveInput(ctx)
	if len(core.releaseRequests) != 1 {
		t.Fatal("cleanup released a newer unrelated input")
	}
}

func TestCLIDoesNotReleasePreexistingInputAfterInitialContinuation(t *testing.T) {
	current := releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow-preexisting"}}
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{
		State:    api.ActiveInputActive,
		Revision: 7,
		Current:  &api.ReleaseWorkflowCurrent{Workflow: current.Workflow},
	}}
	core.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) { return current, nil }
	session := &cliWorkflowSession{core: core, logger: api.NopLogger{}}
	if err := session.executeContinuation(
		t.Context(),
		api.ContinueReleaseWorkflowRequest{IdempotencyKey: "initial", Goal: api.WorkflowGoalPrepared},
	); err != nil {
		t.Fatal(err)
	}
	if session.inputClaim.workflowID != "" {
		t.Fatalf("preexisting input became cleanup claim %#v", session.inputClaim)
	}
	session.releaseActiveInput(t.Context())
	if len(core.releaseRequests) != 0 {
		t.Fatal("cleanup released a preexisting input")
	}
}

func TestCLIClaimsFreshInputAfterPreviousProcessRecovery(t *testing.T) {
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{State: api.ActiveInputRecovering, Revision: 5}}
	core.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		core.activeInput = api.ActiveInputSnapshot{
			State:    api.ActiveInputActive,
			Revision: 9,
			Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-new"}},
		}
		return releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow-new"}}, nil
	}
	session := &cliWorkflowSession{core: core, logger: api.NopLogger{}}
	if err := session.executeContinuation(
		t.Context(),
		api.ContinueReleaseWorkflowRequest{IdempotencyKey: "initial", Goal: api.WorkflowGoalInputReady},
	); err != nil {
		t.Fatal(err)
	}
	if session.inputClaim.workflowID != "workflow-new" || session.inputClaim.revision != 9 {
		t.Fatalf("fresh input cleanup claim = %#v", session.inputClaim)
	}
	session.releaseActiveInput(t.Context())
	if len(core.releaseRequests) != 1 || core.releaseRequests[0].ExpectedRevision != 9 {
		t.Fatalf("fresh input cleanup = %#v", core.releaseRequests)
	}
}

func TestCLIDoesNotClaimRestoredPriorInputAfterFailedOpen(t *testing.T) {
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{State: api.ActiveInputRecovering, Revision: 5}}
	core.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		// Recovery advances the revision twice, and a failed reserved open can
		// roll back to the previous workflow at revision 9.
		core.activeInput = api.ActiveInputSnapshot{
			State:    api.ActiveInputActive,
			Revision: 9,
			Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-old"}},
		}
		return releaseworkflow.CommandResult{}, errors.New("synthetic verifier failure")
	}
	session := &cliWorkflowSession{core: core, logger: api.NopLogger{}}
	if err := session.executeContinuation(
		t.Context(),
		api.ContinueReleaseWorkflowRequest{IdempotencyKey: "initial", Goal: api.WorkflowGoalInputReady},
	); err == nil {
		t.Fatal("expected failed open")
	}
	if session.inputClaim.workflowID != "" {
		t.Fatalf("restored prior input became cleanup claim %#v", session.inputClaim)
	}
	session.releaseActiveInput(t.Context())
	if len(core.releaseRequests) != 0 {
		t.Fatalf("released restored prior input %#v", core.releaseRequests)
	}
}

func TestCLIRetainsOwnedHDRWorkflowAfterInitialInvocation(t *testing.T) {
	for _, status := range []api.StageStatus{api.StageStatusCompleted, api.StageStatusFailed, api.StageStatusCanceled, api.StageStatusInterrupted} {
		t.Run(string(status), func(t *testing.T) {
			core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{
				State:    api.ActiveInputActive,
				Revision: 9,
				Current: &api.ReleaseWorkflowCurrent{
					Workflow:    api.ReleaseWorkflow{ID: "retained-hdr"},
					HDRAnalysis: &api.HDRAnalysisResult{Status: status},
				},
			}}
			if status == api.StageStatusInterrupted {
				core.activeInput.Current.HDRAnalysis = nil
				core.activeInput.Current.HDRPendingRequest = &api.HDRAnalysisInstructions{}
			}
			session := &cliWorkflowSession{
				core:       core,
				logger:     api.NopLogger{},
				inputClaim: cliInputSlotClaim{workflowID: "retained-hdr", revision: 9},
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			session.releaseActiveInput(ctx)
			if len(core.releaseRequests) != 0 {
				t.Fatal("initial CLI cleanup closed the resumable HDR workflow")
			}
		})
	}
}

func TestCLIReleasesCommittedInputAfterPreviousProcessPostOpenFailure(t *testing.T) {
	core := &cliWorkflowCoreFake{activeInput: api.ActiveInputSnapshot{State: api.ActiveInputRecovering, Revision: 5}}
	core.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		core.activeInput = api.ActiveInputSnapshot{
			State:    api.ActiveInputActive,
			Revision: 9,
			Current:  &api.ReleaseWorkflowCurrent{Workflow: api.ReleaseWorkflow{ID: "workflow-new"}},
		}
		return releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow-new"}}, errors.New("synthetic post-open failure")
	}
	session := &cliWorkflowSession{core: core, logger: api.NopLogger{}}
	if err := session.executeContinuation(
		t.Context(),
		api.ContinueReleaseWorkflowRequest{IdempotencyKey: "initial", Goal: api.WorkflowGoalInputReady},
	); err == nil {
		t.Fatal("expected post-open failure")
	}
	if session.inputClaim.workflowID != "workflow-new" || session.inputClaim.revision != 9 {
		t.Fatalf("post-open cleanup claim = %#v", session.inputClaim)
	}
	session.releaseActiveInput(t.Context())
	if len(core.releaseRequests) != 1 || core.releaseRequests[0].ExpectedRevision != 9 {
		t.Fatalf("post-open cleanup = %#v", core.releaseRequests)
	}
}

func (f *cliWorkflowCoreFake) LiveTestEnabled() bool { return f.liveTest }

func (f *cliWorkflowCoreFake) GetInputHistory(context.Context, string) (api.InputHistory, error) {
	return f.inputHistory, f.inputHistoryErr
}

func (f *cliWorkflowCoreFake) StartLiveTestReleaseWorkflowUpload(
	ctx context.Context,
	owner string,
	request api.CreateReleaseWorkflowUploadRequest,
) (releaseworkflow.CommandResult, error) {
	f.liveStarts++
	return f.StartReleaseWorkflowUpload(ctx, owner, request)
}

func captureWriter(fn func(io.Writer)) string {
	var output strings.Builder
	fn(&output)
	return output.String()
}

func (f *cliWorkflowCoreFake) StartReleaseWorkflowUpload(
	ctx context.Context,
	_ string,
	request api.CreateReleaseWorkflowUploadRequest,
) (releaseworkflow.CommandResult, error) {
	f.uploadRequests = append(f.uploadRequests, request)
	for _, update := range f.startProgress {
		api.EmitDupeProgress(ctx, update)
	}
	if f.startUploadFn != nil {
		return f.startUploadFn(request)
	}
	return f.current, nil
}

func (f *cliWorkflowCoreFake) SubmitReleaseWorkflowUploadFeedback(
	_ context.Context,
	_ string,
	_ api.WorkflowID,
	feedback api.ReleaseWorkflowUploadFeedback,
) (releaseworkflow.CommandResult, error) {
	f.uploadFeedback = append(f.uploadFeedback, feedback)
	if f.feedbackFn != nil {
		return f.feedbackFn(feedback)
	}
	return f.current, nil
}

func (f *cliWorkflowCoreFake) ContinueReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	request api.ContinueReleaseWorkflowRequest,
) (releaseworkflow.CommandResult, error) {
	f.continuations = append(f.continuations, request)
	if f.continueFn != nil {
		return f.continueFn(request)
	}
	if request.Authority == nil {
		instructions := api.ReleaseFactInstructions{}
		if request.Intent.FactInstructions != nil {
			instructions = *request.Intent.FactInstructions
		}
		return f.ExecuteReleaseWorkflow(ctx, ownerID, releaseworkflow.CreateWorkflowCommand{
			Instructions:   instructions,
			IdempotencyKey: request.IdempotencyKey,
		})
	}
	if request.Intent.FactInstructions != nil {
		factsMatch := false
		if f.current.FactInstructions != nil {
			currentFingerprint, currentErr := api.CanonicalWorkflowFingerprint(f.current.FactInstructions.Instructions)
			desiredFingerprint, desiredErr := api.CanonicalWorkflowFingerprint(*request.Intent.FactInstructions)
			if currentErr == nil && desiredErr == nil && currentFingerprint == desiredFingerprint {
				factsMatch = true
			}
		}
		if !factsMatch {
			return f.ExecuteReleaseWorkflow(ctx, ownerID, releaseworkflow.ReplaceFactInstructionsCommand{
				WorkflowID:       request.Authority.WorkflowID,
				ExpectedRevision: request.Authority.ExpectedRevision,
				Instructions:     *request.Intent.FactInstructions,
				IdempotencyKey:   request.IdempotencyKey,
			})
		}
	}
	if request.Intent.Preparation != nil {
		if f.current.Release != nil {
			return f.current, nil
		}
		command := releaseworkflow.PrepareReleaseCommand{
			WorkflowID:       request.Authority.WorkflowID,
			ExpectedRevision: request.Authority.ExpectedRevision,
			Input:            *request.Intent.Preparation,
			IdempotencyKey:   request.IdempotencyKey,
		}
		if f.queueOperation {
			operation, err := f.StartReleaseWorkflow(ctx, ownerID, command)
			if err != nil {
				return releaseworkflow.CommandResult{}, err
			}
			current := f.current
			current.Operation = &operation
			return current, nil
		}
		return f.ExecuteReleaseWorkflow(ctx, ownerID, command)
	}
	return releaseworkflow.CommandResult{}, errors.New("unexpected continuation")
}

func TestPrintCLIWorkflowDryRunIncludesClientOutcome(t *testing.T) {
	encodedAttachment := base64.StdEncoding.EncodeToString([]byte("https://tracker.example/announce?passkey=never-print-this"))
	output := captureWriter(func(output io.Writer) {
		printCLIWorkflowDryRun(output, api.UploadDryRunResult{Reports: []api.TrackerDryRunReport{
			{
				TrackerID:         "BETA",
				DisplayName:       "Beta",
				UploadReleaseName: "Example.Release.2026.BETA-GRP",
				Status:            api.StageStatusCompleted,
				ClientInjection: api.ClientInjectionOutcome{
					Status:  api.StageStatusCompleted,
					Message: "Client injection completed with passkey=never-print-this.",
				},
				Warnings: []string{"Synthetic warning api_token=never-print-this."},
				Endpoint: "https://example.invalid/upload?api_token=never-print-this",
				Fields: []api.UploadPlanField{
					{Key: "name", Value: "Example.Release.2026.BETA-GRP"},
					{Key: "description", Value: "Synthetic description\npasskey=never-print-this"},
					{Key: "api_token", Value: "never-print-this"},
					{Key: "username", Value: "never-print-this"},
					{Key: "file", Value: encodedAttachment},
				},
				Files: []api.UploadPlanFile{{Field: "torrent", Present: true}, {Field: "nfo", Present: false}, {Field: "file", Present: true}},
			},
		}}, false, nil)
	})
	if !strings.Contains(output, "status=completed") ||
		!strings.Contains(output, "see each tracker's client injection outcome below") ||
		!strings.Contains(output, "client injection: completed: Client injection completed with passkey=[REDACTED]") ||
		!strings.Contains(output, "warning: Synthetic warning api_token=[REDACTED]") ||
		!strings.Contains(output, "endpoint: https://example.invalid/upload") ||
		!strings.Contains(output, `"name": "Example.Release.2026.BETA-GRP"`) ||
		!strings.Contains(output, `"description": "Synthetic description`) ||
		!strings.Contains(output, `"file": "[attachment]"`) ||
		!strings.Contains(output, "attachment: torrent present=true") ||
		!strings.Contains(output, "attachment: nfo present=false") ||
		strings.Contains(output, encodedAttachment) ||
		strings.Contains(output, "never-print-this") {
		t.Fatalf("upload dry-run output = %q", output)
	}
}

func TestPrintCLIWorkflowUploadResultIncludesRedactedTrackerFailure(t *testing.T) {
	var (
		uploaded  int
		resultErr error
	)
	output := captureWriter(func(output io.Writer) {
		uploaded, resultErr = printCLIWorkflowUploadResult(output, &api.UploadResult{Results: []api.UploadTrackerResult{{
			TrackerID:             "EXAMPLE",
			Status:                api.StageStatusFailed,
			SubmissionStatus:      api.StageStatusFailed,
			ClientInjectionStatus: api.StageStatusPending,
			Failures: []api.WorkflowFailure{{Failure: api.OperationFailure{
				Code:      api.OperationFailureInternal,
				Operation: api.OperationKindUploadExecute,
				Message:   "Tracker rejected payload passkey=never-print-this.",
				Recovery:  api.OperationRecoveryRetry,
			}}},
		}}})
	})
	if uploaded != 0 || resultErr == nil || !strings.Contains(resultErr.Error(), "1 tracker upload(s) failed") {
		t.Fatalf("upload result = %d, %v", uploaded, resultErr)
	}
	if !strings.Contains(output, "failure: Tracker rejected payload passkey=[REDACTED]") || strings.Contains(output, "never-print-this") {
		t.Fatal("upload output did not retain a safely redacted tracker failure")
	}
}

func TestPrintCLIWorkflowDryRunSeparatesTrackersAndHighlightsRenames(t *testing.T) {
	output := captureWriter(func(output io.Writer) {
		printCLIWorkflowDryRun(
			output,
			api.UploadDryRunResult{Reports: []api.TrackerDryRunReport{
				{
					TrackerID:         "ALPHA",
					DisplayName:       "Alpha",
					UploadReleaseName: "Example.Release.2026-GRP",
					Status:            api.StageStatusCompleted,
				},
				{
					TrackerID:         "BETA",
					DisplayName:       "Beta",
					UploadReleaseName: "Example.Release.2026.RENAMED-GRP",
					Status:            api.StageStatusCompleted,
				},
			}},
			true,
			&api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{
				{
					TrackerID:            "ALPHA",
					CanonicalReleaseName: "Example.Release.2026-GRP",
					UploadReleaseName:    "Example.Release.2026-GRP",
				},
				{
					TrackerID:            "BETA",
					CanonicalReleaseName: "Example.Release.2026-GRP",
					UploadReleaseName:    "Example.Release.2026.RENAMED-GRP",
				},
			}},
		)
	})
	for _, expected := range []string{
		"- Alpha: Example.Release.2026-GRP status=completed\n\n- Beta: RENAMED status=completed",
		"  original: Example.Release.2026-GRP",
		"  upload:   Example.Release.2026.RENAMED-GRP",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("upload dry-run output missing %q: %q", expected, output)
		}
	}
}

func TestPrintCLIWorkflowProjectionsShowsPassiveWarningsWithoutDetailedOutput(t *testing.T) {
	for _, readiness := range []api.ReadinessStatus{api.ReadinessStatusReady, api.ReadinessStatusIneligible} {
		output := captureWriter(func(output io.Writer) {
			printCLIWorkflowProjections(output, &api.TrackerReleaseProjectionSet{
				Projections: []api.TrackerReleaseProjection{{
					DisplayName: "Example",
					Readiness:   readiness,
					PolicyDecisions: []api.TrackerPolicyDecision{{
						Code:        "source_history",
						Decision:    "advisory",
						Disposition: api.RuleDispositionAdvisory,
						Message:     "Check the source history when relevant.",
					}},
				}},
			}, nil, false)
		})
		if !strings.Contains(output, "Example warning: Check the source history when relevant.") || strings.Contains(output, "acknowledge") {
			t.Fatalf("passive warning output = %q", output)
		}
	}
}

func TestPrintCLIWorkflowProjectionsIncludesAuditablePolicyDetails(t *testing.T) {
	output := captureWriter(func(output io.Writer) {
		printCLIWorkflowProjections(output, &api.TrackerReleaseProjectionSet{
			Projections: []api.TrackerReleaseProjection{{
				DisplayName:       "Example",
				UploadReleaseName: "Example.Release.2026-GRP",
				Readiness:         api.ReadinessStatusIneligible,
				PolicyDecisions: []api.TrackerPolicyDecision{
					{Code: "release_name_policy", Decision: "standalone/example/v1"},
					{
						Code:           "unsupported_source",
						Decision:       "ineligible",
						Blocking:       true,
						Message:        "Example does not support the release source.",
						Disposition:    api.RuleDispositionStrict,
						EvidenceStatus: api.MetadataEvidenceStatusComplete,
					},
					{
						Code:     "banned_group",
						Decision: "bypassed",
						Message:  "Debug mode bypassed tracker banned-group policy.",
					},
					{
						Code:           "metadata_poster",
						Decision:       "advisory",
						Message:        "Poster metadata is unavailable.",
						Disposition:    api.RuleDispositionAdvisory,
						EvidenceStatus: api.MetadataEvidenceStatusUnavailable,
					},
				},
			}},
		}, nil, true)
	})
	for _, expected := range []string{
		"code=unsupported_source decision=ineligible blocking=true disposition=strict evidence=complete reason=Example does not support the release source.",
		"code=banned_group decision=bypassed blocking=false disposition=unspecified evidence=unspecified reason=Debug mode bypassed tracker banned-group policy.",
		"code=metadata_poster decision=advisory blocking=false disposition=advisory evidence=unavailable reason=Poster metadata is unavailable.",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("tracker projection output missing %q: %q", expected, output)
		}
	}
	if strings.Contains(output, "release_name_policy") {
		t.Fatalf("tracker projection output included non-diagnostic policy provenance: %q", output)
	}
}

func TestPrintCLIWorkflowProjectionsSeparatesTrackersAndHighlightsRenames(t *testing.T) {
	output := captureWriter(func(output io.Writer) {
		printCLIWorkflowProjections(output, &api.TrackerReleaseProjectionSet{
			Projections: []api.TrackerReleaseProjection{
				{
					DisplayName:          "Alpha",
					CanonicalReleaseName: "Example.Release.2026-GRP",
					UploadReleaseName:    "Example.Release.2026-GRP",
					Readiness:            api.ReadinessStatusReady,
				},
				{
					DisplayName:          "Beta",
					CanonicalReleaseName: "Example.Release.2026-GRP",
					UploadReleaseName:    "Example.Release.2026.RENAMED-GRP",
					Readiness:            api.ReadinessStatusReady,
				},
			},
		}, nil, false)
	})
	for _, expected := range []string{
		"- Alpha: Example.Release.2026-GRP (readiness=ready)\n\n- Beta: RENAMED (readiness=ready)",
		"  original: Example.Release.2026-GRP",
		"  upload:   Example.Release.2026.RENAMED-GRP",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("tracker projection output missing %q: %q", expected, output)
		}
	}
}

func TestPrintCLIWorkflowProjectionsGroupsBlockedAndIneligibleAtInfo(t *testing.T) {
	output := captureWriter(func(output io.Writer) {
		printCLIWorkflowProjections(
			output,
			&api.TrackerReleaseProjectionSet{
				Projections: []api.TrackerReleaseProjection{
					{
						TrackerID:         "ALPHA",
						DisplayName:       "Alpha",
						UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
						Readiness:         api.ReadinessStatusReady,
					},
					{
						TrackerID:         "BETA",
						DisplayName:       "Beta",
						UploadReleaseName: "Example.Release.2026.BETA-GRP",
						Readiness:         api.ReadinessStatusReady,
					},
					{
						TrackerID:         "GAMMA",
						DisplayName:       "Gamma",
						UploadReleaseName: "Example.Release.2026.GAMMA-GRP",
						Readiness:         api.ReadinessStatusIneligible,
					},
				},
			},
			&api.DupeAssessment{Results: []api.TrackerDupeAssessment{
				{
					TrackerID: "BETA",
					Matches: []api.DupeMatchProjection{{
						Name:   "Example.Release.2026.BETA-GRP",
						Reason: "in_client",
					}},
				},
			}},
			false,
		)
	})
	if !strings.Contains(output, "Blocked/ineligible: Beta, Gamma") ||
		!strings.Contains(output, "- Alpha: Example.Release.2026.ALPHA-GRP (readiness=ready)") {
		t.Fatalf("post-dupe tracker projection readiness output = %q", output)
	}
	if strings.Contains(output, "Example.Release.2026.BETA-GRP") || strings.Contains(output, "Example.Release.2026.GAMMA-GRP") {
		t.Fatalf("blocked tracker projection output included release names: %q", output)
	}
}

func (f *cliWorkflowCoreFake) ExecuteReleaseWorkflow(
	_ context.Context,
	ownerID string,
	command releaseworkflow.Command,
) (releaseworkflow.CommandResult, error) {
	if ownerID != cliWorkflowOwnerID {
		return releaseworkflow.CommandResult{}, errors.New("unexpected owner")
	}
	f.commands = append(f.commands, command)
	switch value := command.(type) {
	case releaseworkflow.CreateWorkflowCommand:
		f.current = releaseworkflow.CommandResult{
			Workflow:         api.ReleaseWorkflow{ID: "workflow_cli", Revision: 1},
			FactInstructions: &api.ReleaseFactInstructionSnapshot{Instructions: value.Instructions},
		}
	case releaseworkflow.ReplaceFactInstructionsCommand:
		f.current.Workflow.Revision++
		f.current.Workflow.RequiredActions = nil
		f.current.Release = nil
		f.current.FactInstructions = &api.ReleaseFactInstructionSnapshot{Instructions: value.Instructions}
	case releaseworkflow.PrepareReleaseCommand:
		f.current.Workflow.Revision++
		f.current.Release = &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 1,
			Source: api.SourceManifest{
				SourcePath: value.Input.SourcePath,
			},
			Naming: api.NamingFacts{ReleaseName: "Example.Release.2026.1080p-GRP"},
		}}
		if !value.Input.Instructions.Playlist.Set {
			f.current.Workflow.RequiredActions = []api.RequiredAction{{
				ID:               "action_playlist",
				Kind:             api.RequiredActionSelectPlaylist,
				Status:           api.RequiredActionStatusPending,
				WorkflowRevision: f.current.Workflow.Revision,
				Prompt:           "Select playlist",
				Options: []api.RequiredActionOption{
					{
						Value: "disc-one:00001.mpls",
						Label: "Disc 1 — 00001.mpls",
						Playlist: &api.PlaylistInfo{
							ID:       "disc-one:00001.mpls",
							DiscID:   "disc-one",
							DiscName: "Disc 1",
							File:     "00001.mpls",
							Duration: 3600,
							Score:    90,
						},
					},
					{
						Value: "disc-one:00002.mpls",
						Label: "Disc 1 — 00002.mpls",
						Playlist: &api.PlaylistInfo{
							ID:       "disc-one:00002.mpls",
							DiscID:   "disc-one",
							DiscName: "Disc 1",
							File:     "00002.mpls",
							Duration: 7200,
							Score:    40,
						},
					},
					{
						Value: "disc-two:00001.mpls",
						Label: "Disc 2 — 00001.mpls",
						Playlist: &api.PlaylistInfo{
							ID:       "disc-two:00001.mpls",
							DiscID:   "disc-two",
							DiscName: "Disc 2",
							File:     "00001.mpls",
						},
					},
				},
			}}
		} else {
			f.current.Workflow.RequiredActions = nil
		}
	case releaseworkflow.AnalyzeAudioCommand:
		if f.audioResult == nil {
			return releaseworkflow.CommandResult{}, errors.New("missing synthetic audio result")
		}
		f.current.Workflow.Revision++
		result := *f.audioResult
		result.WorkflowID = f.current.Workflow.ID
		result.Revision = f.current.Workflow.Revision
		result.Release = value.Instructions.Release
		result.ResourceID = value.Instructions.ResourceID
		result.Selection = value.Instructions.Selection
		result.TrackIDs = append([]string(nil), value.Instructions.TrackIDs...)
		result.Variants = append([]api.AudioAnalysisVariant(nil), value.Instructions.Variants...)
		result.ProfileVersion = value.Instructions.ProfileVersion
		f.current.AudioAnalysis = &result
		f.current.Workflow.AudioAnalysisEnabled = true
		f.current.Workflow.AudioAnalysis = &api.AudioAnalysisRef{ID: result.ID, Revision: result.Revision}
	default:
		return releaseworkflow.CommandResult{}, errors.New("unexpected command")
	}
	return f.current, nil
}

func (f *cliWorkflowCoreFake) StartReleaseWorkflow(
	ctx context.Context,
	ownerID string,
	command releaseworkflow.Command,
) (api.WorkflowOperationStatus, error) {
	if f.queueOperation {
		f.commands = append(f.commands, command)
		f.operation = api.WorkflowOperationStatus{
			ID:         "operation_cli",
			WorkflowID: f.current.Workflow.ID,
			Revision:   f.current.Workflow.Revision,
			Sequence:   1,
			Command:    "test",
			Operation:  api.OperationKindPreparation,
			Status:     api.StageStatusQueued,
			StartedAt:  time.Now(),
			UpdatedAt:  time.Now(),
		}
		return f.operation, nil
	}
	result, err := f.ExecuteReleaseWorkflow(ctx, ownerID, command)
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	f.operation = api.WorkflowOperationStatus{
		ID:             "operation_cli",
		WorkflowID:     result.Workflow.ID,
		Revision:       max(1, result.Workflow.Revision-1),
		ResultRevision: result.Workflow.Revision,
		Sequence:       2,
		Command:        "test",
		Operation:      api.OperationKindPreparation,
		Status:         api.StageStatusCompleted,
		Progress:       100,
		StartedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
	completedAt := f.operation.UpdatedAt
	f.operation.CompletedAt = &completedAt
	return f.operation, nil
}

func (f *cliWorkflowCoreFake) CurrentReleaseWorkflow(
	context.Context,
	string,
	api.WorkflowID,
) (releaseworkflow.CommandResult, error) {
	return f.current, nil
}

func (f *cliWorkflowCoreFake) ReleaseWorkflowOperation(
	context.Context,
	string,
	api.WorkflowID,
	api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	return f.operation, nil
}

func (f *cliWorkflowCoreFake) ReleaseWorkflowOperationEvents(
	_ context.Context,
	_ string,
	_ api.WorkflowID,
	operationID api.WorkflowOperationID,
	after uint64,
	limit int,
) ([]api.WorkflowEvent, error) {
	f.eventAfters = append(f.eventAfters, after)
	available := f.events
	if f.eventBatch < len(f.eventBatches) {
		available = f.eventBatches[f.eventBatch]
		f.eventBatch++
	}
	events := make([]api.WorkflowEvent, 0, len(available))
	for _, event := range available {
		if event.OperationID != operationID || event.Sequence <= after {
			continue
		}
		events = append(events, event)
		if limit > 0 && len(events) == limit {
			break
		}
	}
	return events, nil
}

func (f *cliWorkflowCoreFake) CancelReleaseWorkflowOperation(
	context.Context,
	string,
	api.WorkflowID,
	api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	f.cancelCalls++
	f.operation.Status = api.StageStatusCanceled
	return f.operation, nil
}

func (f *cliWorkflowCoreFake) ReleaseWorkflowAudioAnalysisArtifactPath(
	_ context.Context,
	_ string,
	_ api.WorkflowID,
	_ api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (string, error) {
	if artifactID == "stats-cli" {
		return filepath.Join("test-output", "stats-cli.txt"), nil
	}
	return filepath.Join("test-output", string(artifactID)+".png"), nil
}

func (*cliWorkflowCoreFake) ReleaseWorkflowMediaArtifactPath(_ context.Context, _ string, _ api.WorkflowID,
	_ api.MediaArtifactSetRef, artifactID api.PublicResourceID) (string, error) {
	return filepath.Join("test-output", string(artifactID)+".png"), nil
}

func TestCLIWorkflowBlockedOperationPublishesResult(t *testing.T) {
	session := &cliWorkflowSession{core: &cliWorkflowCoreFake{}}
	operation := api.WorkflowOperationStatus{
		ID:         "operation_cli_blocked",
		WorkflowID: "workflow_cli_blocked",
		Status:     api.StageStatusBlocked,
		Message:    "Input required.",
	}
	completed, err := session.waitForOperation(context.Background(), operation)
	if err != nil {
		t.Fatalf("wait for blocked operation: %v", err)
	}
	if completed.Status != api.StageStatusBlocked {
		t.Fatalf("operation status = %q, want %q", completed.Status, api.StageStatusBlocked)
	}
}

func TestCLIContinuationRejectsRetainedTerminalFailure(t *testing.T) {
	t.Parallel()
	failure := api.OperationFailure{
		Code:      api.OperationFailureInvalidInput,
		Operation: api.OperationKindPreparation,
		Message:   "Required release input is missing or invalid. Edit the input and retry.",
		Recovery:  api.OperationRecoveryEditInput,
	}
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-invalid-input",
			Revision: 2,
			Status:   api.WorkflowStatusFailed,
		},
		Operation: &api.WorkflowOperationStatus{
			ID:         "operation-invalid-input",
			WorkflowID: "workflow-invalid-input",
			Operation:  api.OperationKindPreparation,
			Status:     api.StageStatusFailed,
			Failures:   []api.WorkflowFailure{{Failure: failure}},
		},
	}
	coreSvc := &cliWorkflowCoreFake{
		continueFn: func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) { return current, nil },
	}
	session := &cliWorkflowSession{core: coreSvc}
	err := session.executeContinuation(t.Context(), api.ContinueReleaseWorkflowRequest{
		Authority: &api.WorkflowAuthority{WorkflowID: current.Workflow.ID, ExpectedRevision: 1},
		Goal:      api.WorkflowGoalPrepared,
	})
	if got, ok := api.AsOperationFailure(err); !ok || got != failure {
		t.Fatalf("terminal continuation failure = %#v, err=%v", got, err)
	}
}

func TestCLIWorkflowLoadsEveryRetainedOperationEventDelta(t *testing.T) {
	logger := &cliProgressTestLogger{}
	operation := api.WorkflowOperationStatus{
		ID:         "operation_cli_events",
		WorkflowID: "workflow_cli_events",
	}
	coreSvc := &cliWorkflowCoreFake{events: []api.WorkflowEvent{
		{
			Sequence:    101,
			WorkflowID:  operation.WorkflowID,
			OperationID: operation.ID,
			Command:     "check_duplicates",
			Phase:       "duplicate_check",
			Scope:       api.WorkflowEventScopeTracker,
			ScopeID:     "ALPHA",
			Lifecycle:   api.OperationLifecycleTerminal,
			State:       api.StageStatusCompleted,
			Disposition: api.WorkflowDispositionSucceeded,
			Severity:    api.WorkflowEventSeverityInfo,
			Message:     "No duplicate found.",
		},
		{
			Sequence:    102,
			WorkflowID:  operation.WorkflowID,
			OperationID: operation.ID,
			Command:     "check_duplicates",
			Phase:       "duplicate_check",
			Scope:       api.WorkflowEventScopeTracker,
			ScopeID:     "BETA",
			Lifecycle:   api.OperationLifecycleTerminal,
			State:       api.StageStatusCompleted,
			Disposition: api.WorkflowDispositionSucceeded,
			Severity:    api.WorkflowEventSeverityInfo,
			Message:     "No duplicate found.",
		},
	}}
	session := &cliWorkflowSession{core: coreSvc, logger: logger}
	state := cliWorkflowEventLogState{workflowID: operation.WorkflowID, lastSequence: 100}

	if err := session.logNewOperationEvents(context.Background(), operation, &state); err != nil {
		t.Fatalf("load retained operation events: %v", err)
	}
	entries := logger.snapshot()
	if len(entries) != 2 || !strings.Contains(entries[0], "scope_id=ALPHA") || !strings.Contains(entries[1], "scope_id=BETA") {
		t.Fatalf("retained operation event logs = %#v", entries)
	}
}

func TestCLIWorkflowResetsRetainedEventCursorForNewWorkflow(t *testing.T) {
	operation := api.WorkflowOperationStatus{
		ID:         "operation_new",
		WorkflowID: "workflow_new",
	}
	coreSvc := &cliWorkflowCoreFake{events: []api.WorkflowEvent{{
		Sequence:    1,
		WorkflowID:  operation.WorkflowID,
		OperationID: operation.ID,
		Command:     "composite_upload",
		Phase:       "duplicate_check",
		Scope:       api.WorkflowEventScopeTracker,
		ScopeID:     "ALPHA",
		Lifecycle:   api.OperationLifecycleTerminal,
		State:       api.StageStatusCompleted,
		Disposition: api.WorkflowDispositionSucceeded,
	}}}
	logger := &cliProgressTestLogger{}
	session := &cliWorkflowSession{
		core:   coreSvc,
		logger: logger,
	}
	state := cliWorkflowEventLogState{
		workflowID:   "workflow_previous",
		lastSequence: 100,
	}

	if err := session.logNewOperationEvents(context.Background(), operation, &state); err != nil {
		t.Fatalf("load new workflow events: %v", err)
	}
	entries := logger.snapshot()
	if len(entries) != 1 || !strings.Contains(entries[0], "scope_id=ALPHA") {
		t.Fatalf("new workflow event logs = %#v", entries)
	}
}

func TestCLIWorkflowPollingDoesNotMixSnapshotAndRetainedEventSequences(t *testing.T) {
	logger := &cliProgressTestLogger{}
	initial := api.WorkflowOperationStatus{
		ID:         "operation_cli_event_domains",
		WorkflowID: "workflow_cli_event_domains",
		Status:     api.StageStatusQueued,
		Events: []api.WorkflowEvent{{
			Sequence: 2000,
			State:    api.StageStatusQueued,
		}},
	}
	terminal := initial
	terminal.Status = api.StageStatusCompleted
	terminal.Events = []api.WorkflowEvent{{
		Sequence: 5000,
		State:    api.StageStatusCompleted,
	}}
	event := func(sequence uint64, scope api.WorkflowEventScope, scopeID string, state api.StageStatus) api.WorkflowEvent {
		return api.WorkflowEvent{
			Sequence:    sequence,
			WorkflowID:  initial.WorkflowID,
			OperationID: initial.ID,
			Command:     "check_duplicates",
			Phase:       "duplicate_check",
			Scope:       scope,
			ScopeID:     scopeID,
			Lifecycle:   api.OperationLifecycleRunning,
			State:       state,
			Disposition: api.WorkflowDispositionNone,
			Severity:    api.WorkflowEventSeverityDebug,
			Message:     string(state),
		}
	}
	queued := event(1, api.WorkflowEventScopeWorkflow, string(initial.WorkflowID), api.StageStatusQueued)
	queued.Lifecycle = api.OperationLifecycleQueued
	running := event(2, api.WorkflowEventScopeWorkflow, string(initial.WorkflowID), api.StageStatusRunning)
	alpha := event(3, api.WorkflowEventScopeTracker, "ALPHA", api.StageStatusCompleted)
	alpha.Lifecycle = api.OperationLifecycleTerminal
	alpha.Disposition = api.WorkflowDispositionSucceeded
	alpha.Severity = api.WorkflowEventSeverityInfo
	beta := event(4, api.WorkflowEventScopeTracker, "BETA", api.StageStatusCompleted)
	beta.Lifecycle = api.OperationLifecycleTerminal
	beta.Disposition = api.WorkflowDispositionSucceeded
	beta.Severity = api.WorkflowEventSeverityInfo
	completed := event(5, api.WorkflowEventScopeWorkflow, string(initial.WorkflowID), api.StageStatusCompleted)
	completed.Lifecycle = api.OperationLifecycleTerminal
	completed.Disposition = api.WorkflowDispositionSucceeded
	completed.Severity = api.WorkflowEventSeverityInfo

	coreSvc := &cliWorkflowCoreFake{
		operation: terminal,
		eventBatches: [][]api.WorkflowEvent{
			{queued, running},
			{alpha, beta, completed},
		},
	}
	session := &cliWorkflowSession{core: coreSvc, logger: logger}

	result, err := session.waitForOperation(context.Background(), initial)
	if err != nil {
		t.Fatalf("wait for operation: %v", err)
	}
	if result.Status != api.StageStatusCompleted {
		t.Fatalf("operation status = %s, want completed", result.Status)
	}
	entries := logger.snapshot()
	if len(entries) != 5 {
		t.Fatalf("retained event logs = %#v", entries)
	}
	for index, expected := range []string{
		"lifecycle=queued state=queued",
		"lifecycle=running state=running",
		"scope_id=ALPHA lifecycle=terminal",
		"scope_id=BETA lifecycle=terminal",
		"scope=workflow",
	} {
		if !strings.Contains(entries[index], expected) {
			t.Fatalf("retained event log %d = %q, want %q", index, entries[index], expected)
		}
	}
}

func TestCLIWorkflowUnattendedPlaylistActionDoesNotPrompt(t *testing.T) {
	t.Parallel()

	coreSvc := &cliWorkflowCoreFake{}
	_, err := newCLIWorkflowSession(
		context.Background(),
		coreSvc,
		api.Request{
			SourcePath: "Example.Release.2026.1080p-GRP",
			Options:    api.UploadOptions{InteractionMode: api.InteractionModeUnattended},
		},
		api.PreparationIntentUpload,
		bufio.NewReader(strings.NewReader("1\n")),
		config.Config{},
		cliIO{},
		api.NopLogger{},
	)
	if err == nil || !strings.Contains(err.Error(), "unattended") {
		t.Fatalf("error = %v, want unattended playlist block", err)
	}
	if len(coreSvc.commands) != 2 {
		t.Fatalf("commands = %d, want create and prepare only", len(coreSvc.commands))
	}
}

func TestCLIWorkflowBestPlaylistUsesTypedFactReplacement(t *testing.T) {
	t.Parallel()

	coreSvc := &cliWorkflowCoreFake{}
	session, err := newCLIWorkflowSession(
		context.Background(),
		coreSvc,
		api.Request{
			SourcePath: "Example.Release.2026.1080p-GRP",
			Options: api.UploadOptions{
				InteractionMode: api.InteractionModeUnattended,
				KeepFolder:      true,
				SkipAutoTorrent: true,
			},
			ClientOverrides: api.ClientOverrides{Client: new("example-client")},
		},
		api.PreparationIntentUpload,
		nil,
		config.Config{Metadata: config.MetadataConfig{UseLargestPlaylist: true}},
		cliIO{},
		api.NopLogger{},
	)
	if err != nil {
		t.Fatalf("new workflow session: %v", err)
	}
	if !session.preparationPolicy.KeepFolder || !session.clientSearch.Skip || session.clientSearch.Client == nil || *session.clientSearch.Client != "example-client" {
		t.Fatal("session lost mapped preparation and client-search options")
	}
	if len(coreSvc.commands) != 4 {
		t.Fatalf("commands = %d, want create, prepare, replace, prepare", len(coreSvc.commands))
	}
	replace, ok := coreSvc.commands[2].(releaseworkflow.ReplaceFactInstructionsCommand)
	if !ok {
		t.Fatalf("third command = %T", coreSvc.commands[2])
	}
	if !replace.Instructions.Playlist.Set ||
		!slices.Equal(replace.Instructions.Playlist.Selected, []string{"disc-one:00001.mpls", "disc-two:00001.mpls"}) {
		t.Fatalf("playlist instructions = %#v", replace.Instructions.Playlist)
	}
	if !session.uploadRequest.PlaylistInstruction.Set ||
		!slices.Equal(session.uploadRequest.PlaylistInstruction.Selected, []string{"disc-one:00001.mpls", "disc-two:00001.mpls"}) {
		t.Fatalf("composite playlist instruction = %#v", session.uploadRequest.PlaylistInstruction)
	}
}

func TestCLIWorkflowTorrentSourceChoiceKeepsSelectedPlaylist(t *testing.T) {
	t.Parallel()

	const selectedPlaylist = "disc-one:00002.mpls"
	playlist := api.RequiredAction{
		ID:               "choose-playlist",
		Kind:             api.RequiredActionSelectPlaylist,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: 1,
		Options: []api.RequiredActionOption{
			{Value: "disc-one:00001.mpls", Label: "00001.mpls"},
			{Value: selectedPlaylist, Label: "00002.mpls"},
		},
	}
	torrent := cliTorrentChoiceTestAction()
	current := releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow_cli"}}
	coreSvc := &cliWorkflowCoreFake{
		continueFn: func(request api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
			switch {
			case request.Authority == nil:
				current.Workflow.Revision = playlist.WorkflowRevision
				current.Workflow.RequiredActions = []api.RequiredAction{playlist}
			case len(request.Answers) == 0:
				current.Workflow.Revision = torrent.WorkflowRevision
				current.Workflow.RequiredActions = []api.RequiredAction{torrent}
			default:
				answer := request.Answers[0]
				if answer.ActionID != torrent.ID || !slices.Equal(answer.SelectedValues, []string{api.TorrentSourceOptionValue("local", cliTorrentMatchingHash)}) {
					t.Fatalf("torrent source answer = %#v", answer)
				}
				if input := request.Intent.Preparation; input == nil || !input.Instructions.Playlist.Set ||
					!slices.Equal(input.Instructions.Playlist.Selected, []string{selectedPlaylist}) {
					t.Fatalf("torrent source continuation lost selected playlist %q", selectedPlaylist)
				}
				current.Workflow.RequiredActions = nil
				current.Release = &api.ReleaseSnapshot{}
			}
			return current, nil
		},
	}
	_, err := newCLIWorkflowSession(t.Context(), coreSvc, api.Request{SourcePath: "Example.Release.2026.BluRay-GRP"},
		api.PreparationIntentUpload, bufio.NewReader(strings.NewReader("2\n2\n")), config.Config{}, cliIO{}, api.NopLogger{})
	if err != nil {
		t.Fatalf("new workflow session: %v", err)
	}
}

func TestSelectCLIWorkflowPlaylistsRequiresEveryDisc(t *testing.T) {
	t.Parallel()

	action := api.RequiredAction{Prompt: "Select playlist", Options: []api.RequiredActionOption{
		{
			Value: "disc-one:00001.mpls",
			Label: "Disc 1 — 00001.mpls",
			Playlist: &api.PlaylistInfo{
				DiscID:   "disc-one",
				Duration: 7290.75,
				Items: []api.PlaylistItem{
					{File: "00001.m2ts", Size: 20 << 30},
					{File: "00002.m2ts", Size: 19 << 30},
					{File: "00003.m2ts", Size: 768 << 20},
				},
				Score: 32.125,
			},
		},
		{
			Value: "disc-one:00002.mpls",
			Label: "Disc 1 — 00002.mpls",
			Playlist: &api.PlaylistInfo{
				DiscID:   "disc-one",
				Duration: 135.5,
				Items:    []api.PlaylistItem{{File: "00004.m2ts", Size: 512 << 10}},
				Score:    20.5,
			},
		},
		{
			Value: "disc-two:00001.mpls",
			Label: "Disc 2 — 00001.mpls",
			Playlist: &api.PlaylistInfo{
				DiscID:   "disc-two",
				Duration: 45.9,
				Score:    71,
			},
		},
	}}
	for _, terminal := range []bool{false, true} {
		t.Run(fmt.Sprintf("terminal=%t", terminal), func(t *testing.T) {
			var transcript bytes.Buffer
			var output io.Writer = &transcript
			presenter := &modelPresenter{
				model:   newCLITUIModel(t.Context(), newCLITUIBridge(), func() {}, nil, nil, false, false, true),
				answers: []string{"1,2,3"},
			}
			if terminal {
				presenter.model.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
				output = &cliPresentationWriter{
					Writer:    &transcript,
					presenter: presenter,
					ctx:       t.Context(),
					terminal:  true,
				}
			}
			selected, err := selectCLIWorkflowPlaylists(bufio.NewReader(strings.NewReader("1,2,3\n")), output, action, false)
			if err != nil {
				t.Fatalf("select playlists: %v", err)
			}
			if !slices.Equal(selected, []string{"disc-one:00001.mpls", "disc-one:00002.mpls", "disc-two:00001.mpls"}) {
				t.Fatalf("selected playlists = %v", selected)
			}
			display := transcript.String()
			if terminal {
				display = presenter.prompts[0].Evidence
			}
			for _, label := range []string{
				"1. Disc 1 — 00001.mpls | 2h 1m 30s | 3 files | 39.75 GB | Score: 32.13",
				"2. Disc 1 — 00002.mpls | 2m 15s | 1 files | 512 KB | Score: 20.50",
				"3. Disc 2 — 00001.mpls | 45s | 0 files | 0 B | Score: 71.00",
			} {
				if !strings.Contains(display, label) {
					t.Errorf("playlist prompt %q does not contain %q", display, label)
				}
			}
		})
	}
	if _, err := selectCLIWorkflowPlaylists(bufio.NewReader(strings.NewReader("1\n")), io.Discard, action, false); err == nil ||
		!strings.Contains(err.Error(), "each disc") {
		t.Fatalf("partial selection error = %v", err)
	}
}

func TestCLIWorkflowSessionsUseDistinctDurableIdempotencyKeys(t *testing.T) {
	t.Parallel()

	request := api.Request{
		SourcePath: "Example.Release.2026.1080p-GRP",
		PlaylistInstruction: api.PlaylistInstruction{
			Set:      true,
			Selected: []string{"00001.mpls"},
		},
	}
	firstCore := &cliWorkflowCoreFake{}
	if _, err := newCLIWorkflowSession(
		context.Background(),
		firstCore,
		request,
		api.PreparationIntentUpload,
		nil,
		config.Config{},
		cliIO{},
		api.NopLogger{},
	); err != nil {
		t.Fatalf("create first workflow session: %v", err)
	}
	secondCore := &cliWorkflowCoreFake{}
	if _, err := newCLIWorkflowSession(
		context.Background(),
		secondCore,
		request,
		api.PreparationIntentUpload,
		nil,
		config.Config{},
		cliIO{},
		api.NopLogger{},
	); err != nil {
		t.Fatalf("create second workflow session: %v", err)
	}
	firstCreate, ok := firstCore.commands[0].(releaseworkflow.CreateWorkflowCommand)
	if !ok {
		t.Fatalf("first command = %T, want create", firstCore.commands[0])
	}
	secondCreate, ok := secondCore.commands[0].(releaseworkflow.CreateWorkflowCommand)
	if !ok {
		t.Fatalf("second command = %T, want create", secondCore.commands[0])
	}
	if firstCreate.IdempotencyKey == "" || secondCreate.IdempotencyKey == "" || firstCreate.IdempotencyKey == secondCreate.IdempotencyKey {
		t.Fatalf("creation idempotency keys must be non-empty and run-scoped: first=%q second=%q", firstCreate.IdempotencyKey, secondCreate.IdempotencyKey)
	}
	firstPrepare, ok := firstCore.commands[1].(releaseworkflow.PrepareReleaseCommand)
	if !ok {
		t.Fatalf("second first-session command = %T, want prepare", firstCore.commands[1])
	}
	secondPrepare, ok := secondCore.commands[1].(releaseworkflow.PrepareReleaseCommand)
	if !ok {
		t.Fatalf("second second-session command = %T, want prepare", secondCore.commands[1])
	}
	if firstPrepare.IdempotencyKey == "" || secondPrepare.IdempotencyKey == "" || firstPrepare.IdempotencyKey == secondPrepare.IdempotencyKey {
		t.Fatalf("preparation idempotency keys must be non-empty and run-scoped: first=%q second=%q", firstPrepare.IdempotencyKey, secondPrepare.IdempotencyKey)
	}
}

func TestCLIWorkflowMapsProjectionAndExecutionInstructions(t *testing.T) {
	t.Parallel()

	anon := false
	discType := "UHD"
	client := "example-client"
	maxPieceSize := 16
	request := api.Request{
		SourcePath: `C:\releases\Example.Release.2026.1080p-GRP`,
		Trackers:   []string{"btn"},
		TrackerQuestionnaireAnswers: map[string]map[string]string{
			"btn": {"source": "web"},
		},
		TrackerConfigOverrides: api.TrackerConfigOverrides{Anon: &anon},
		TrackerSiteOverrides: api.TrackerSiteOverrides{TIK: api.TIKOverrides{
			DiscType: &discType,
		}},
		ClientOverrides:  api.ClientOverrides{Client: &client},
		TorrentOverrides: api.TorrentOverrides{MaxPieceSizeMiB: &maxPieceSize},
		Options: api.UploadOptions{
			Screens:         0,
			NoSeed:          true,
			InteractionMode: api.InteractionModeUnattended,
		},
	}
	mapped, err := mapCLICompositeUploadRequest(request, false, "projection-execution", false)
	if err != nil {
		t.Fatalf("map composite request: %v", err)
	}
	projection := mapped.Trackers.Projection[api.TrackerID("BTN")]
	if projection.Questionnaire["source"] == nil || *projection.Questionnaire["source"] != "web" ||
		mapped.Trackers.DefaultProjection == nil ||
		mapped.Trackers.DefaultProjection.Config.Anon == nil || *mapped.Trackers.DefaultProjection.Config.Anon ||
		mapped.Trackers.DefaultProjection.Site.TIK.DiscType == nil ||
		*mapped.Trackers.DefaultProjection.Site.TIK.DiscType != discType {
		t.Fatalf("projection instructions = %#v / %#v", projection, mapped.Trackers.DefaultProjection)
	}
	if mapped.Client.Selected == nil || *mapped.Client.Selected != client ||
		mapped.Torrent.MaxPieceSizeMiB == nil || *mapped.Torrent.MaxPieceSizeMiB != maxPieceSize ||
		mapped.Client.NoSeed == nil || !*mapped.Client.NoSeed {
		t.Fatalf("execution instructions = %#v / %#v", mapped.Client, mapped.Torrent)
	}
}

func TestCLIWorkflowCompletionUsesOneCompositeDebugRequest(t *testing.T) {
	t.Parallel()

	coreSvc := &cliWorkflowCoreFake{}
	coreSvc.startUploadFn = func(_ api.CreateReleaseWorkflowUploadRequest) (releaseworkflow.CommandResult, error) {
		return releaseworkflow.CommandResult{
			Workflow: api.ReleaseWorkflow{
				ID:       "workflow-centralized",
				Revision: 10,
				Status:   api.WorkflowStatusCompleted,
			},
			DryRun: &api.UploadDryRunResult{
				ID:       "dry-run-centralized",
				Revision: 10,
				Status:   api.StageStatusCompleted,
			},
		}, nil
	}
	session := &cliWorkflowSession{
		core:           coreSvc,
		idempotencyRun: "centralized",
		intent: cliWorkflowIntent{
			sourcePath:  "Example.Release.2026.1080p-GRP",
			interaction: api.InteractionModeUnattended,
			noSeed:      true,
		},
		uploadRequest: api.Request{
			SourcePath: "Example.Release.2026.1080p-GRP",
			Trackers:   []string{"ALPHA"},
			Options: api.UploadOptions{
				Screens:         2,
				NoSeed:          true,
				InteractionMode: api.InteractionModeUnattended,
			},
		},
	}
	if err := session.complete(
		context.Background(),
		true,
		nil,
		config.Config{},
		api.NopLogger{},
	); err != nil {
		t.Fatalf("complete centralized workflow: %v", err)
	}
	if len(coreSvc.uploadRequests) != 1 || len(coreSvc.continuations) != 0 {
		t.Fatalf("composite starts=%d granular continuations=%d", len(coreSvc.uploadRequests), len(coreSvc.continuations))
	}
	request := coreSvc.uploadRequests[0]
	if request.Execution.Mode != api.ReleaseWorkflowUploadModeDebug ||
		request.Duplicates.CheckCount != nil ||
		request.Client.NoSeed == nil || !*request.Client.NoSeed ||
		!slices.Equal(request.Trackers.Include, []api.TrackerID{"ALPHA"}) {
		t.Fatalf("composite request = %#v", request)
	}
}

func TestCLIWorkflowUnattendedDefersQuestionnaireToCentralPolicy(t *testing.T) {
	t.Parallel()

	instructions := make(map[api.TrackerID]api.TrackerProjectionInstructions)
	changed, err := collectCLIWorkflowQuestionnaires(
		nil,
		io.Discard,
		api.InteractionModeUnattended,
		&api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
			TrackerID: "ALPHA",
			Questionnaire: []api.TrackerQuestionnaireRequirement{{
				Key:      "edition",
				Kind:     "select",
				Options:  []string{"yes", "no"},
				Required: true,
			}},
		}}},
		instructions,
	)
	if err != nil {
		t.Fatalf("collect unattended questionnaire: %v", err)
	}
	if changed || len(instructions) != 0 {
		t.Fatalf("unattended questionnaire changed instructions = %#v", instructions)
	}
}

func TestCLIWorkflowContinuationErrorIncludesInteractionMode(t *testing.T) {
	t.Parallel()

	for _, interaction := range []api.InteractionMode{
		api.InteractionModeUnattended,
		api.InteractionModeUnattendedConfirm,
	} {
		t.Run(string(interaction), func(t *testing.T) {
			t.Parallel()

			actionErr := cliWorkflowContinuationError(releaseworkflow.CommandResult{
				Continuation: api.WorkflowContinuation{RequiredActions: []api.RequiredAction{{
					Kind:   api.RequiredActionReviewDuplicates,
					Prompt: "Review duplicate evidence.",
				}}},
			}, interaction)
			if !strings.Contains(actionErr.Error(), "interaction="+string(interaction)) ||
				!strings.Contains(actionErr.Error(), string(api.RequiredActionReviewDuplicates)) ||
				!strings.Contains(actionErr.Error(), "Review duplicate evidence.") {
				t.Fatalf("action continuation error = %v", actionErr)
			}

			progressErr := cliWorkflowContinuationError(releaseworkflow.CommandResult{
				Continuation: api.WorkflowContinuation{
					Lifecycle:   api.OperationLifecycleWaiting,
					Disposition: api.WorkflowDispositionNeedsAction,
				},
			}, interaction)
			if !strings.Contains(progressErr.Error(), "interaction="+string(interaction)) ||
				!strings.Contains(progressErr.Error(), "made no progress") ||
				!strings.Contains(progressErr.Error(), "lifecycle=waiting") {
				t.Fatalf("no-progress continuation error = %v", progressErr)
			}
		})
	}
}

func TestCLIWorkflowLegacyAuthActionsRequireFreshAttempt(t *testing.T) {
	t.Parallel()

	for _, interaction := range []api.InteractionMode{
		api.InteractionModeInteractive,
		api.InteractionModeUnattended,
		api.InteractionModeUnattendedConfirm,
	} {
		session := cliWorkflowSession{
			intent: cliWorkflowIntent{interaction: interaction},
			current: releaseworkflow.CommandResult{
				Workflow: api.ReleaseWorkflow{Revision: 3},
				Continuation: api.WorkflowContinuation{RequiredActions: []api.RequiredAction{{
					ID:        "authenticate-alpha",
					Kind:      legacyTrackerAuthActionKind,
					Status:    api.RequiredActionStatusPending,
					TrackerID: "ALPHA",
				}}},
			},
		}
		answers, declined, err := session.collectContinuationActionAnswers(
			context.Background(),
			nil,
			config.Config{},
			api.NopLogger{},
		)
		if err == nil ||
			!strings.Contains(err.Error(), "outside the upload workflow") ||
			!strings.Contains(err.Error(), "fresh attempt") {
			t.Fatalf("interaction %s legacy auth error = %v", interaction, err)
		}
		if declined || len(answers) != 0 {
			t.Fatalf("interaction %s legacy auth answers = %#v declined=%t", interaction, answers, declined)
		}
	}
}

func TestCLIWorkflowMediaInstructionsPreserveExplicitFrames(t *testing.T) {
	t.Parallel()

	instructions := cliWorkflowMediaInstructions(api.Request{
		Options:             api.UploadOptions{Screens: 0, CaptureDVDMenus: true},
		ScreenshotOverrides: api.ScreenshotOverrides{ManualFrames: []int{0, 42}},
	})
	if instructions.ScreenshotCount != 0 || !instructions.CaptureDVDMenus || instructions.Selections != nil ||
		!slices.Equal(instructions.ManualFrames, []int{0, 42}) {
		t.Fatalf("media instructions = %#v", instructions)
	}
}

func TestCLIWorkflowMediaInstructionsUseAutomaticFramesWhenOverridesAbsent(t *testing.T) {
	t.Parallel()

	instructions := cliWorkflowMediaInstructions(api.Request{Options: api.UploadOptions{Screens: 0}})
	if instructions.Selections != nil {
		t.Fatalf("media selections = %#v, want nil automatic selection", instructions.Selections)
	}
}

func TestCLIWorkflowMediaInstructionsKeepDVDMenuCaptureIndependent(t *testing.T) {
	t.Parallel()

	normalOnly := cliWorkflowMediaInstructions(api.Request{
		Options: api.UploadOptions{Screens: 4, CaptureDVDMenus: false},
	})
	if normalOnly.ScreenshotCount != 4 || normalOnly.CaptureDVDMenus ||
		normalOnly.MaxDVDMenuItems != 0 || normalOnly.Selections != nil {
		t.Fatalf("normal-only DVD media instructions = %#v", normalOnly)
	}

	withMenus := cliWorkflowMediaInstructions(api.Request{
		Options: api.UploadOptions{Screens: 4, CaptureDVDMenus: true},
	})
	if withMenus.ScreenshotCount != 4 || !withMenus.CaptureDVDMenus ||
		withMenus.MaxDVDMenuItems != 0 || withMenus.Selections != nil {
		t.Fatalf("explicit DVD menu media instructions = %#v", withMenus)
	}
}

func TestCLIWorkflowAudioAnalysisUsesPreparedStableTrackSelectionAndPrintsArtifacts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.September, 21, 2, 0, 0, 0, time.UTC)
	completed := now.Add(time.Second)
	coreSvc := &cliWorkflowCoreFake{
		current: cliAudioAnalysisCurrentForTest(),
		audioResult: &api.AudioAnalysisResult{
			ID:                  "analysis-cli",
			ManifestFingerprint: "manifest-1",
			AttemptID:           "attempt-cli",
			Status:              api.StageStatusCompleted,
			Tracks: []api.AudioAnalysisTrackResult{{
				TrackID:      "track-2",
				Ordinal:      2,
				Channels:     2,
				SampleRate:   48_000,
				SampleFrames: 96_000,
				Duration:     2,
				Status:       api.StageStatusCompleted,
				Artifacts: []api.AudioAnalysisArtifact{
					{
						ID:      "waveform-cli",
						Variant: api.AudioAnalysisWaveform,
						Status:  api.StageStatusCompleted,
						Width:   1812,
						Height:  340,
					},
					{
						ID:      "stats-cli",
						Variant: api.AudioAnalysisStats,
						Status:  api.StageStatusCompleted,
						Text:    "DC offset   0.000000\n",
					},
				},
			}},
			CreatedAt:   now,
			CompletedAt: &completed,
		},
	}
	var output bytes.Buffer
	var errorOutput bytes.Buffer
	session := &cliWorkflowSession{
		core:    coreSvc,
		current: coreSvc.current,
		uploadRequest: api.Request{Options: api.UploadOptions{
			AudioAnalysis: true,
			AudioTracks:   "2,2",
			AudioImages:   "waveform",
		}},
		streams: cliIO{out: &output, errOut: &errorOutput},
	}
	if err := session.completeAudioAnalysis(t.Context()); err != nil {
		t.Fatal(err)
	}
	command, ok := coreSvc.commands[0].(releaseworkflow.AnalyzeAudioCommand)
	if !ok || command.Instructions.Selection != api.AudioAnalysisSelectionSelected ||
		!slices.Equal(command.Instructions.TrackIDs, []string{"track-2"}) ||
		!slices.Equal(command.Instructions.Variants, []api.AudioAnalysisVariant{api.AudioAnalysisWaveform, api.AudioAnalysisStats}) {
		t.Fatalf("audio analysis command = %#v", coreSvc.commands)
	}
	if !strings.Contains(output.String(), "resource 1 track 2 waveform") ||
		!strings.Contains(output.String(), "waveform-cli.png") || strings.Contains(output.String(), "retained locally until") ||
		!strings.Contains(output.String(), "resource 1 track 2 stats") || !strings.Contains(output.String(), "stats-cli.txt") ||
		errorOutput.Len() != 0 {
		t.Fatalf("stdout=%q stderr=%q", output.String(), errorOutput.String())
	}
}

func TestCLIWorkflowAudioAnalysisPartialStopsBeforeUploadSideEffects(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.September, 21, 2, 0, 0, 0, time.UTC)
	completed := now.Add(time.Second)
	failure := api.AudioAnalysisFailure{Code: api.AudioAnalysisFailureOutput, Message: "could not publish analysis image"}
	coreSvc := &cliWorkflowCoreFake{
		current: cliAudioAnalysisCurrentForTest(),
		audioResult: &api.AudioAnalysisResult{
			ID:                  "analysis-cli-partial",
			ManifestFingerprint: "manifest-1",
			AttemptID:           "attempt-cli",
			Status:              api.StageStatusPartial,
			Tracks: []api.AudioAnalysisTrackResult{{
				TrackID:      "track-1",
				Ordinal:      1,
				Channels:     6,
				SampleRate:   48_000,
				SampleFrames: 96_000,
				Duration:     2,
				Status:       api.StageStatusPartial,
				Artifacts: []api.AudioAnalysisArtifact{
					{
						ID:      "waveform-cli",
						Variant: api.AudioAnalysisWaveform,
						Status:  api.StageStatusCompleted,
						Width:   1812,
						Height:  980,
					},
					{
						Variant: api.AudioAnalysisSpectrogram,
						Status:  api.StageStatusFailed,
						Failure: &failure,
					},
				},
			}},
			CreatedAt:   now,
			CompletedAt: &completed,
		},
	}
	var output bytes.Buffer
	var errorOutput bytes.Buffer
	session := &cliWorkflowSession{
		core:    coreSvc,
		current: coreSvc.current,
		uploadRequest: api.Request{
			SourcePath: "Example.Release.2026.mkv",
			Options: api.UploadOptions{
				AudioAnalysis: true,
				AudioTracks:   "primary",
				AudioImages:   "both",
			},
		},
		streams: cliIO{out: &output, errOut: &errorOutput},
	}
	err := session.complete(t.Context(), false, nil, config.Config{}, api.NopLogger{})
	if err == nil || !strings.Contains(err.Error(), "status partial") {
		t.Fatalf("partial analysis error = %v", err)
	}
	if len(coreSvc.continuations) != 0 || len(coreSvc.uploadRequests) != 0 {
		t.Fatalf("upload side effects continued: continuations=%d uploads=%d", len(coreSvc.continuations), len(coreSvc.uploadRequests))
	}
	if !strings.Contains(output.String(), "waveform-cli.png") || !strings.Contains(errorOutput.String(), "spectrogram failed") {
		t.Fatalf("stdout=%q stderr=%q", output.String(), errorOutput.String())
	}
}

func cliAudioAnalysisCurrentForTest() releaseworkflow.CommandResult {
	return releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-cli-audio",
			Revision: 7,
			Status:   api.WorkflowStatusActive,
		},
		Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 4,
			Source:     api.SourceManifest{SourcePath: "Example.Release.2026.mkv"},
			Media: api.MediaFacts{
				PrimaryAudioTrackID:   "track-1",
				TrackCoverageComplete: true,
				Tracks: []api.MediaTrackFacts{
					{
						ID:                  "track-1",
						Kind:                api.MediaTrackAudio,
						ResourceID:          "resource-1",
						ManifestFingerprint: "manifest-1",
						Ordinal:             1,
						Channels:            6,
						SampleRate:          48_000,
					},
					{
						ID:                  "track-2",
						Kind:                api.MediaTrackAudio,
						ResourceID:          "resource-1",
						ManifestFingerprint: "manifest-1",
						Ordinal:             2,
						Channels:            2,
						SampleRate:          48_000,
					},
				},
			},
		}},
	}
}

func TestCLIInputOnlyReportsReadiness(t *testing.T) {
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-1", Revision: 1},
		Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 1,
			Source:     api.SourceManifest{SourcePath: "Example.Release.2026.1080p-GRP.mkv"},
			Identity:   api.ExternalIdentity{TMDBID: 12345},
			Naming: api.NamingFacts{
				Title:  "Example Release",
				Genres: []string{"Drama"},
				Tag:    "GRP",
			},
			Media: api.MediaFacts{
				Source:         "WEB",
				AudioLanguages: []string{"English"},
				Commentary:     false,
				Tracks: []api.MediaTrackFacts{{
					ID:                  "audio-1",
					Kind:                api.MediaTrackAudio,
					Languages:           []string{"English"},
					ManifestFingerprint: "manifest-1",
				}},
			},
		}},
		InputReadiness: &api.InputReadinessSnapshot{Fields: []api.InputReadinessFieldOutcome{{Key: "title", Status: api.InputReadinessFieldReady}}},
	}
	coreSvc := &cliWorkflowCoreFake{current: current}
	coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		return coreSvc.current, nil
	}
	session := &cliWorkflowSession{
		core:           coreSvc,
		current:        current,
		idempotencyRun: "input-only",
	}
	var output strings.Builder
	if err := completeCLIInputOnly(t.Context(), session, &output); err != nil {
		t.Fatalf("complete input only: %v", err)
	}
	if len(coreSvc.uploadRequests) != 0 || !strings.Contains(output.String(), "Track audio-1: kind=audio languages=English manifest=manifest-1") {
		t.Fatalf("input-only result = uploads=%d output=%q", len(coreSvc.uploadRequests), output.String())
	}
	firstLine, _, _ := strings.Cut(output.String(), "\n")
	var facts struct {
		Identity api.ExternalIdentity `json:"identity"`
		Naming   api.NamingFacts      `json:"naming"`
		Media    struct {
			Source         string
			AudioLanguages []string
			Commentary     *bool
		} `json:"media"`
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(firstLine, "Input facts: ")), &facts); err != nil {
		t.Fatalf("decode effective input facts: %v", err)
	}
	if facts.Identity.TMDBID != 12345 || facts.Naming.Tag != "GRP" || !slices.Equal(facts.Naming.Genres, []string{"Drama"}) ||
		facts.Media.Source != "WEB" || !slices.Equal(facts.Media.AudioLanguages, []string{"English"}) ||
		facts.Media.Commentary == nil || *facts.Media.Commentary {
		t.Fatalf("effective input facts omitted corrections: %s", firstLine)
	}
}

func TestCLIInputOnlyExplainsLocalReadiness(t *testing.T) {
	for _, test := range []struct {
		name     string
		fields   []api.InputReadinessFieldOutcome
		blocked  bool
		want     []string
		unwanted []string
	}{
		{
			name:     "ready",
			fields:   []api.InputReadinessFieldOutcome{{Key: "metadata.title", Status: api.InputReadinessFieldReady}},
			want:     []string{"Local input readiness: ready."},
			unwanted: []string{"Required evidence to review:", "Advisory evidence"},
		},
		{
			name: "global category",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "category",
				Status:          api.InputReadinessFieldMissing,
				CorrectionField: new(api.CorrectionFieldReleaseNameCategory),
				Disposition:     api.RuleDispositionStrict,
				Message:         "Release category is required.",
			}},
			blocked: true,
			want:    []string{"category (missing", "Release category is required.", "--category CATEGORY"},
		},
		{
			name: "tracker category",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "metadata.category",
				Status:          api.InputReadinessFieldMissing,
				CorrectionField: new(api.CorrectionFieldReleaseNameCategory),
				TrackerIDs:      []api.TrackerID{"AITHER"},
				Disposition:     api.RuleDispositionStrict,
				Message:         "missing category required to select tracker metadata requirements",
			}},
			blocked: true,
			want:    []string{"metadata.category (missing", "AITHER", "--category CATEGORY"},
		},
		{
			name: "missing provider fact",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "metadata.title",
				Status:          api.InputReadinessFieldMissing,
				CorrectionField: new(api.CorrectionFieldMetadataTitle),
				TrackerIDs:      []api.TrackerID{"AITHER", "BHD"},
				Message:         "missing required title",
			}},
			blocked:  true,
			want:     []string{"Required evidence to review:", "metadata.title (missing", "AITHER, BHD", "missing required title", "Review the source and metadata selection"},
			unwanted: []string{"--title", "Advisory evidence"},
		},
		{
			name: "invalid correction",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "metadata.genres",
				Status:          api.InputReadinessFieldInvalid,
				CorrectionField: new(api.CorrectionFieldMetadataGenres),
				TrackerIDs:      []api.TrackerID{"AITHER"},
				Disposition:     api.RuleDispositionWaivable,
				Message:         "genre evidence is invalid",
			}},
			blocked: true,
			want:    []string{"Required evidence to review:", "metadata.genres (invalid", "genre evidence is invalid", "--genres"},
		},
		{
			name: "advisory only",
			fields: []api.InputReadinessFieldOutcome{{
				Key:         "metadata.original_language",
				Status:      api.InputReadinessFieldMissing,
				Disposition: "warning",
				Message:     "original language unavailable",
			}},
			want:     []string{"Local input readiness: ready.", "Advisory evidence (does not block local readiness):", "original language unavailable"},
			unwanted: []string{"Required evidence to review:"},
		},
		{
			name: "mixed track evidence",
			fields: []api.InputReadinessFieldOutcome{
				{Key: "metadata.title", Status: api.InputReadinessFieldReady},
				{
					Key:             "track.languages",
					TrackID:         "audio-1",
					Status:          api.InputReadinessFieldMissing,
					CorrectionField: new(api.CorrectionFieldMetadataTrackLanguages),
					TrackerIDs:      []api.TrackerID{"AITHER", "BHD"},
					Message:         "identify this programme track's languages",
				},
				{
					Key:             "track.origin",
					TrackID:         "audio-2",
					Status:          api.InputReadinessFieldInvalid,
					CorrectionField: new(api.CorrectionFieldMetadataTrackAudioOrigins),
					TrackerIDs:      []api.TrackerID{"BHD"},
					Disposition:     api.RuleDispositionAdvisory,
					Message:         "review soundtrack origin",
				},
			},
			blocked: true,
			want: []string{"Required evidence to review:", "track: audio-1", "AITHER, BHD", "--track-languages", `"audio-1=LANGUAGE"`,
				"Advisory evidence (does not block local readiness):", "track: audio-2", "--track-audio-origin", `"audio-2=original"`, "dubbed", "unresolved"},
			unwanted: []string{"metadata.title (ready"},
		},
		{
			name: "unknown field with unsafe diagnostics",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "future.evidence",
				TrackID:         "audio-1\u202e",
				Status:          api.InputReadinessFieldMissing,
				CorrectionField: new(api.CorrectionField("metadata.future")),
				TrackerIDs:      []api.TrackerID{"AITHER\x1b[2J"},
				Message:         "inspect evidence password=SECRET_SENTINEL \x1b]52;c;CLIPBOARD\a\x1b[2J\u202e日本語",
			}},
			blocked:  true,
			want:     []string{"inspect evidence", "日本語", "track: audio-1", "trackers: AITHER", "Review the source and metadata selection"},
			unwanted: []string{"SECRET_SENTINEL", "CLIPBOARD", "\x1b", "\u202e", "--future", "--metadata.future"},
		},
		{
			name: "missing message and track binding",
			fields: []api.InputReadinessFieldOutcome{{
				Key:             "track.languages",
				Status:          api.InputReadinessFieldInvalid,
				CorrectionField: new(api.CorrectionFieldMetadataTrackLanguages),
				Disposition:     "unknown",
			}},
			blocked:  true,
			want:     []string{"Review this input evidence.", "Review the source and metadata selection"},
			unwanted: []string{"--track-languages"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := releaseworkflow.CommandResult{
				Workflow:       api.ReleaseWorkflow{ID: "workflow-1", Revision: 1},
				InputReadiness: &api.InputReadinessSnapshot{Fields: test.fields},
			}
			coreSvc := &cliWorkflowCoreFake{current: current}
			coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) { return current, nil }
			session := &cliWorkflowSession{core: coreSvc, current: current}
			var plain strings.Builder
			redirected, err := os.CreateTemp(t.TempDir(), "transcript")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = redirected.Close() })
			bridge := newCLITUIBridge()
			err = completeCLIInputOnly(t.Context(), session, io.MultiWriter(&plain, redirected, &cliTUILogWriter{bridge: bridge}))
			if test.blocked {
				exitErr, ok := errors.AsType[*cliExitError](err)
				if !ok || exitErr.code != 2 || exitErr.Error() != "required input is missing or invalid" {
					t.Fatalf("blocked readiness error = %v", err)
				}
			} else if err != nil {
				t.Fatalf("ready input failed: %v", err)
			}
			legacy, summary, found := strings.Cut(plain.String(), "Local input readiness:")
			if !found {
				t.Fatal("local readiness explanation missing")
			}
			var expectedLegacy strings.Builder
			for _, field := range test.fields {
				fmt.Fprintf(&expectedLegacy, "Input %s: %s\n", field.Key, field.Status)
			}
			if legacy != expectedLegacy.String() {
				t.Fatal("existing Input lines changed or explanation preceded them")
			}
			for _, want := range append(test.want, "tracker authentication", "duplicate checks", "upload acceptance", "client injection") {
				if !strings.Contains(plain.String()[len(legacy):], want) {
					t.Errorf("local readiness explanation missing %q", want)
				}
			}
			for _, unwanted := range test.unwanted {
				if strings.Contains(summary, unwanted) {
					t.Errorf("local readiness explanation contains unwanted %q", unwanted)
				}
			}
			contents, err := os.ReadFile(redirected.Name())
			if err != nil || string(contents) != plain.String() {
				t.Fatal("redirected transcript differs from plain output")
			}
			var tui strings.Builder
			for _, line := range bridge.drain().logs {
				fmt.Fprintln(&tui, line.Text)
			}
			if tui.String() != plain.String() {
				t.Fatal("TUI presentation sink lost readiness evidence")
			}
			if len(coreSvc.continuations) != 1 || coreSvc.continuations[0].Goal != api.WorkflowGoalInputReady ||
				len(coreSvc.commands) != 0 || len(coreSvc.uploadRequests) != 0 || len(coreSvc.uploadFeedback) != 0 {
				t.Fatal("readiness explanation added workflow operations")
			}
			t.Log(plain.String())
		})
	}
}

func TestCLIInputOnlyRequiresReadiness(t *testing.T) {
	coreSvc := &cliWorkflowCoreFake{}
	coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		return coreSvc.current, nil
	}
	var output strings.Builder
	err := completeCLIInputOnly(t.Context(), &cliWorkflowSession{core: coreSvc}, &output)
	if err == nil || err.Error() != "upbrr: input readiness was not produced" || strings.Contains(output.String(), "Local input readiness:") {
		t.Fatalf("nil readiness result = %v", err)
	}
}

func TestCLITrackerInputPreservesSetAndAutoIntent(t *testing.T) {
	for _, test := range []struct{ tracker, field, value string }{
		{"PTP", "no_english_subtitles", "yes"}, {"PTP", "no_english_subtitles", "no"}, {"PTP", "no_english_subtitles", "auto"},
		{"OE", "source_notes", "Source: Example WEB-DL; HDR10"}, {"OE", "encoding_settings", "SVT-AV1 preset=4 crf=20"}, {"OE", "source_notes", "auto"},
	} {
		t.Run(test.tracker+"/"+test.field+"/"+test.value, func(t *testing.T) {
			opts, visited, _, err := parseCLIOptions([]string{"--tracker-input", test.tracker + ":" + test.field + "=" + test.value, "example.mkv"})
			if err != nil {
				t.Fatal(err)
			}
			uploadRequest, err := buildCLIRequest(opts, visited, []string{"example.mkv"}, 0)
			if err != nil {
				t.Fatal(err)
			}
			projected, exists := cliProjectionInstructions(uploadRequest)[api.TrackerID(test.tracker)].Questionnaire[test.field]
			if (test.value == "auto" && exists) || (test.value != "auto" && (!exists || projected == nil || *projected != test.value)) {
				t.Fatalf("downstream CLI answer/reset=%+v", cliProjectionInstructions(uploadRequest))
			}
			current := releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{ID: "workflow-1", Revision: 1}}
			coreSvc := &cliWorkflowCoreFake{current: current}
			coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) { return current, nil }
			session := &cliWorkflowSession{
				core:          coreSvc,
				current:       current,
				uploadRequest: api.Request{Trackers: []string{test.tracker}},
			}
			if err := applyCLITrackerInput(t.Context(), session, []string{test.tracker + ":" + test.field + "=" + test.value}); err != nil {
				t.Fatal(err)
			}
			if len(coreSvc.continuations) != 1 {
				t.Fatalf("continuations=%d", len(coreSvc.continuations))
			}
			request := coreSvc.continuations[0]
			answer, exists := request.Intent.TrackerInputAnswers[api.TrackerID(test.tracker)][test.field]
			if !exists || (test.value == "auto" && answer != nil) || (test.value != "auto" && (answer == nil || *answer != test.value)) {
				t.Fatalf("staged answer=%+v", request.Intent.TrackerInputAnswers)
			}
			if request.Goal != api.WorkflowGoalInputReady || request.Intent.CorrectionPatch != nil || request.Intent.FactInstructions != nil {
				t.Fatalf("staging crossed canonical boundary: %+v", request)
			}
		})
	}
}

func TestCLITrackCorrectionsRequireRetainedHistory(t *testing.T) {
	for _, correction := range []struct {
		flag, value string
	}{
		{"--track-languages", "audio=Japanese"},
		{"--track-audio-origin", "audio=original"},
	} {
		for _, history := range []struct {
			name string
			err  error
		}{
			{name: "missing tracks"},
			{name: "history failure", err: errors.New("history unavailable")},
		} {
			t.Run(correction.flag+"/"+history.name, func(t *testing.T) {
				args := []string{correction.flag, correction.value, "example.mkv"}
				opts, visited, _, err := parseCLIOptions(args)
				if err != nil {
					t.Fatal(err)
				}
				coreSvc := &cliWorkflowCoreFake{inputHistoryErr: history.err}
				_, err = runCLIWorkflowInteractive(
					t.Context(), coreSvc, args, opts, visited, "example.mkv", api.PlaylistInstruction{}, 0,
					config.Config{}, cliIO{
						in:     strings.NewReader(""),
						out:    io.Discard,
						errOut: io.Discard,
					}, api.NopLogger{},
				)
				if err == nil || !strings.Contains(err.Error(), "track corrections require retained input history; run --input-only first") {
					t.Fatalf("missing track correction guidance: %v", err)
				}
				if history.err != nil && !errors.Is(err, history.err) {
					t.Fatalf("history error was not preserved: %v", err)
				}
				if len(coreSvc.commands) != 0 || len(coreSvc.continuations) != 0 || len(coreSvc.uploadRequests) != 0 {
					t.Fatal("workflow started without retained track history")
				}
			})
		}
	}
}

func TestCLIInputOnlyDoesNotStartCompositeUpload(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--input-only", "--tracker-input", "OE:source_notes=Example source", "example.mkv"})
	if err != nil {
		t.Fatalf("parse input-only: %v", err)
	}
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-1", Revision: 1},
		Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 1,
			Source:     api.SourceManifest{SourcePath: "example.mkv"},
			Naming: api.NamingFacts{
				Title:      "Example",
				Type:       "ENCODE",
				Source:     "BluRay",
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
		}},
		InputReadiness: &api.InputReadinessSnapshot{Fields: []api.InputReadinessFieldOutcome{{Key: "title", Status: api.InputReadinessFieldReady}}},
	}
	coreSvc := &cliWorkflowCoreFake{current: current}
	coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		return coreSvc.current, nil
	}
	var output strings.Builder
	if _, err := runCLIWorkflowInteractive(
		t.Context(),
		coreSvc,
		[]string{"--input-only", "--tracker-input", "OE:source_notes=Example source", "example.mkv"},
		opts,
		visited,
		"example.mkv",
		api.PlaylistInstruction{},
		0,
		config.Config{},
		cliIO{in: strings.NewReader(""), out: &output},
		api.NopLogger{},
	); err != nil {
		t.Fatalf("run input-only workflow: %v", err)
	}
	if !slices.ContainsFunc(coreSvc.continuations, func(request api.ContinueReleaseWorkflowRequest) bool {
		answer := request.Intent.TrackerInputAnswers["OE"]["source_notes"]
		return answer != nil && *answer == "Example source"
	}) {
		t.Fatalf("input-only dropped explicit tracker answers: %+v", coreSvc.continuations)
	}
	if len(coreSvc.uploadRequests) != 0 {
		t.Fatalf("input-only started composite upload: %#v", coreSvc.uploadRequests)
	}
	if len(coreSvc.continuations) < 2 || coreSvc.continuations[0].Goal != api.WorkflowGoalPrepared ||
		coreSvc.continuations[len(coreSvc.continuations)-1].Goal != api.WorkflowGoalInputReady {
		t.Fatalf("input-only continuations = %#v", coreSvc.continuations)
	}
}

func TestCLIInteractiveCorrectionTransfersActiveInputClaim(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"example.mkv"})
	if err != nil {
		t.Fatalf("parse options: %v", err)
	}
	initial := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-owned", Revision: 1},
		Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 1,
			Source:     api.SourceManifest{SourcePath: "example.mkv"},
			Naming: api.NamingFacts{
				Title:      "Example",
				Type:       "ENCODE",
				Source:     "BluRay",
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			Media:    api.MediaFacts{Type: "ENCODE", Source: "BluRay"},
		}},
		FactInstructions: &api.ReleaseFactInstructionSnapshot{CorrectionRevision: 1},
	}
	corrected := initial
	corrected.Workflow.Revision = 2
	corrected.Selection = &api.TrackerSelection{}
	coreSvc := &cliWorkflowCoreFake{
		current:     initial,
		activeInput: api.ActiveInputSnapshot{State: api.ActiveInputEmpty, Revision: 5},
	}
	coreSvc.continueFn = func(request api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		if request.Intent.CorrectionPatch != nil {
			coreSvc.current = corrected
			return corrected, nil
		}
		if coreSvc.activeInput.State == api.ActiveInputEmpty {
			coreSvc.activeInput = api.ActiveInputSnapshot{
				State:    api.ActiveInputActive,
				Revision: 7,
				Current:  &api.ReleaseWorkflowCurrent{Workflow: initial.Workflow},
			}
		}
		return coreSvc.current, nil
	}

	var output strings.Builder
	_, err = runCLIWorkflowInteractive(
		t.Context(),
		coreSvc,
		[]string{"example.mkv"},
		opts,
		visited,
		"example.mkv",
		api.PlaylistInstruction{},
		0,
		config.Config{},
		cliIO{in: strings.NewReader("n\n--reset-input metadata.title\ny\n"), out: &output},
		api.NopLogger{},
	)
	if err != nil {
		t.Fatalf("run corrected workflow: %v", err)
	}
	if len(coreSvc.releaseRequests) != 1 || coreSvc.releaseRequests[0].ExpectedRevision != 7 {
		t.Fatalf("active input release requests = %#v", coreSvc.releaseRequests)
	}
}

func TestCLIInputCorrectionUsesCurrentRevision(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--reset-input", "metadata.title", "example.mkv"})
	if err != nil {
		t.Fatalf("parse correction: %v", err)
	}
	current := releaseworkflow.CommandResult{
		Workflow:         api.ReleaseWorkflow{ID: "workflow-1", Revision: 1},
		FactInstructions: &api.ReleaseFactInstructionSnapshot{CorrectionRevision: 7},
	}
	coreSvc := &cliWorkflowCoreFake{current: current}
	coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		return current, nil
	}
	session := &cliWorkflowSession{
		core:           coreSvc,
		current:        current,
		uploadRequest:  api.Request{SourcePath: "example.mkv"},
		idempotencyRun: "correction",
	}
	if err := applyCLIInputCorrections(t.Context(), session, opts, visited, nil); err != nil {
		t.Fatalf("apply correction: %v", err)
	}
	if len(coreSvc.continuations) != 1 {
		t.Fatalf("continuations = %#v", coreSvc.continuations)
	}
	request := coreSvc.continuations[0]
	if request.Goal != api.WorkflowGoalPrepared || request.Intent.CorrectionPatch == nil || request.Intent.CorrectionPatch.ExpectedRevision == nil ||
		*request.Intent.CorrectionPatch.ExpectedRevision != 7 {
		t.Fatalf("correction continuation = %#v", request)
	}
	if request.Intent.Preparation != nil {
		t.Fatalf("correction replaced retained preparation controls: %#v", request.Intent.Preparation)
	}
}

func TestCLIConfirmInputRequiresCurrentCorrectionAction(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--confirm-input", "metadata.title", "example.mkv"})
	if err != nil {
		t.Fatalf("parse confirmation: %v", err)
	}
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-1",
			Revision: 3,
			Status:   api.WorkflowStatusBlocked,
		},
		Corrections: &api.ReleaseCorrectionsSnapshot{Revision: 7},
	}
	for _, test := range []struct {
		name   string
		mutate func(*releaseworkflow.CommandResult)
		want   string
	}{
		{
			name: "without action",
			want: "requires the current saved input correction action",
		},
		{
			name: "wrong field",
			mutate: func(current *releaseworkflow.CommandResult) {
				current.Workflow.RequiredActions = []api.RequiredAction{{
					Kind:             api.RequiredActionConfirmCorrections,
					Status:           api.RequiredActionStatusPending,
					WorkflowRevision: current.Workflow.Revision,
					CorrectionConfirmation: &api.CorrectionConfirmation{
						Revision: current.Corrections.Revision,
						Fields:   []api.CorrectionField{api.CorrectionFieldMetadataAlternateTitle},
					},
				}}
			},
			want: "is not pending confirmation",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			caseCurrent := current
			if test.mutate != nil {
				test.mutate(&caseCurrent)
			}
			coreSvc := &cliWorkflowCoreFake{current: caseCurrent}
			session := &cliWorkflowSession{core: coreSvc, current: caseCurrent}
			err := applyCLIInputCorrections(t.Context(), session, opts, visited, nil)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("apply confirmation error = %v", err)
			}
			if len(coreSvc.continuations) != 0 {
				t.Fatalf("rejected confirmation continued workflow: %#v", coreSvc.continuations)
			}
		})
	}
}

func TestCLIConfirmInputUsesCurrentCorrectionAction(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--confirm-input", "metadata.title", "example.mkv"})
	if err != nil {
		t.Fatalf("parse confirmation: %v", err)
	}
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-1",
			Revision: 3,
			Status:   api.WorkflowStatusBlocked,
			RequiredActions: []api.RequiredAction{{
				Kind:             api.RequiredActionConfirmCorrections,
				Status:           api.RequiredActionStatusPending,
				WorkflowRevision: 3,
				CorrectionConfirmation: &api.CorrectionConfirmation{
					Revision: 7,
					Fields:   []api.CorrectionField{api.CorrectionFieldMetadataTitle, api.CorrectionFieldMetadataAlternateTitle},
				},
			}},
		},
		Corrections: &api.ReleaseCorrectionsSnapshot{Revision: 7},
	}
	coreSvc := &cliWorkflowCoreFake{current: current}
	coreSvc.continueFn = func(api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) { return current, nil }
	session := &cliWorkflowSession{core: coreSvc, current: current}
	if err := applyCLIInputCorrections(t.Context(), session, opts, visited, nil); err != nil {
		t.Fatalf("apply confirmation: %v", err)
	}
	if len(coreSvc.continuations) != 1 {
		t.Fatalf("confirmation continuations = %#v", coreSvc.continuations)
	}
	request := coreSvc.continuations[0]
	if request.Authority == nil || request.Authority.WorkflowID != current.Workflow.ID || request.Authority.ExpectedRevision != current.Workflow.Revision ||
		request.Intent.CorrectionPatch == nil || request.Intent.CorrectionPatch.ExpectedRevision == nil ||
		*request.Intent.CorrectionPatch.ExpectedRevision != current.Corrections.Revision ||
		!slices.Equal(request.Intent.CorrectionPatch.ConfirmFields, []api.CorrectionFieldRef{{Field: api.CorrectionFieldMetadataTitle}}) {
		t.Fatalf("confirmation continuation = %#v", request)
	}
}

func TestCLIConfirmInputUsesCanonicalSourceForNoTrackerCompletion(t *testing.T) {
	const (
		rawSource       = "raw-source.mkv"
		canonicalSource = "canonical-source.mkv"
	)
	opts, visited, _, err := parseCLIOptions([]string{"--confirm-input", "metadata.title", "--unattended", rawSource})
	if err != nil {
		t.Fatalf("parse confirmation: %v", err)
	}
	pending := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-1",
			Revision: 1,
			Status:   api.WorkflowStatusBlocked,
			RequiredActions: []api.RequiredAction{{
				Kind:             api.RequiredActionConfirmCorrections,
				Status:           api.RequiredActionStatusPending,
				WorkflowRevision: 1,
				CorrectionConfirmation: &api.CorrectionConfirmation{
					Revision: 7,
					Fields:   []api.CorrectionField{api.CorrectionFieldMetadataTitle},
				},
			}},
		},
		Corrections: &api.ReleaseCorrectionsSnapshot{Revision: 7},
	}
	resolved := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:       "workflow-1",
			Revision: 2,
			Status:   api.WorkflowStatusActive,
		},
		Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 1,
			Source:     api.SourceManifest{SourcePath: canonicalSource},
			Naming: api.NamingFacts{
				Title:      "Example",
				Type:       "ENCODE",
				Source:     "BluRay",
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			Media:    api.MediaFacts{Type: "ENCODE", Source: "BluRay"},
		}},
		Selection: &api.TrackerSelection{},
	}
	coreSvc := &cliWorkflowCoreFake{current: pending}
	coreSvc.continueFn = func(request api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		if request.Intent.CorrectionPatch != nil {
			coreSvc.current = resolved
			return resolved, nil
		}
		return coreSvc.current, nil
	}
	var output strings.Builder
	if _, err := runCLIWorkflowInteractive(
		t.Context(),
		coreSvc,
		[]string{"--confirm-input", "metadata.title", "--unattended", rawSource},
		opts,
		visited,
		rawSource,
		api.PlaylistInstruction{},
		0,
		config.Config{},
		cliIO{in: strings.NewReader(""), out: &output},
		api.NopLogger{},
	); err != nil {
		t.Fatalf("run confirmed workflow: %v", err)
	}
	if !strings.Contains(output.String(), "No trackers configured for "+formatPathLabel(canonicalSource)) {
		t.Fatalf("no-tracker completion = %q", output.String())
	}
	if len(coreSvc.uploadRequests) != 1 || coreSvc.uploadRequests[0].Source.Path != rawSource {
		t.Fatalf("composite source = %#v", coreSvc.uploadRequests)
	}
}

func TestCLIWorkflowCollectsBackendMultiselectAndRetainsPriorDecision(t *testing.T) {
	projections := &api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
		TrackerID:            "PTP",
		QuestionnaireAnswers: map[string]string{"review": "yes"},
		Questionnaire: []api.TrackerQuestionnaireRequirement{
			{
				Key:      "review",
				Label:    "Review",
				Required: true,
				Value:    "yes",
				Options:  []string{"yes", "no"},
			},
			{
				Key:      "choices",
				Label:    "Choices",
				Required: true,
				Kind:     "multiselect",
				Options:  []string{"First", "Second", "Third"},
			},
		},
	}}}
	instructions := make(map[api.TrackerID]api.TrackerProjectionInstructions)
	var output strings.Builder
	changed, err := collectCLIWorkflowQuestionnaires(
		bufio.NewReader(strings.NewReader("1,3,1\n")),
		&output,
		api.InteractionModeInteractive,
		projections,
		instructions,
	)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if got := instructions["PTP"].Questionnaire; got["review"] == nil || *got["review"] != "yes" || got["choices"] == nil || *got["choices"] != "First,Third" {
		t.Fatalf("answers=%#v", got)
	}
	if strings.Contains(output.String(), "PTP Review:") {
		t.Fatal("repeated saved decision")
	}
}

func TestCLIQuestionnaireDoesNotPromoteDisplayedDefaults(t *testing.T) {
	instructions := map[api.TrackerID]api.TrackerProjectionInstructions{}
	projections := &api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
		TrackerID:            "FL",
		QuestionnaireAnswers: map[string]string{},
		Questionnaire: []api.TrackerQuestionnaireRequirement{{
			Key:      "name",
			Kind:     "text",
			Value:    "Opaque.Scene.Name-GRP",
			Required: true,
		}},
	}}}
	var output bytes.Buffer
	changed, err := collectCLIWorkflowQuestionnaires(bufio.NewReader(strings.NewReader("")), &output, api.InteractionModeInteractive, projections, instructions)
	if err != nil || changed || len(instructions["FL"].Questionnaire) != 0 || output.Len() != 0 {
		t.Fatalf("displayed default became explicit or prompted: %+v changed=%t output=%q error=%v", instructions, changed, output.String(), err)
	}
}

func TestCLIQuestionnaireYesNoShorthand(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		answer  string
		options []string
		kind    string
		want    string
	}{
		{"yes shorthand", "y", []string{"yes", "no"}, "select", "yes"},
		{"no shorthand", "n", []string{"yes", "no"}, "select", "no"},
		{"yes word", "yes", []string{"yes", "no"}, "select", "yes"},
		{"no word", "no", []string{"yes", "no"}, "select", "no"},
		{"case and whitespace", " YEs ", []string{"no", "yes"}, "select", "yes"},
		{"uppercase shorthand", " N ", []string{"yes", "no"}, "select", "no"},
		{"invalid boolean", "maybe", []string{"yes", "no"}, "select", ""},
		{"required blank", "", []string{"yes", "no"}, "select", ""},
		{"unrelated select", "y", []string{"yellow", "blue"}, "select", ""},
		{"three options", "y", []string{"yes", "no", "auto"}, "select", ""},
		{"multiselect unchanged", "y", []string{"yes", "no"}, "multiselect", ""},
		{"text unchanged", "y", nil, "text", "y"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			instructions := make(map[api.TrackerID]api.TrackerProjectionInstructions)
			projections := &api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
				TrackerID: "PTP",
				Questionnaire: []api.TrackerQuestionnaireRequirement{{
					Key:      "trumpable_review",
					Kind:     test.kind,
					Options:  test.options,
					Required: true,
				}},
			}}}
			changed, err := collectCLIWorkflowQuestionnaires(
				bufio.NewReader(strings.NewReader(test.answer+"\n")),
				io.Discard,
				api.InteractionModeInteractive,
				projections,
				instructions,
			)
			if test.want == "" {
				if err == nil || changed || len(instructions) != 0 {
					t.Fatalf("invalid answer accepted: changed=%v err=%v instructions=%#v", changed, err, instructions)
				}
				return
			}
			if err != nil || !changed {
				t.Fatalf("answer rejected: changed=%v err=%v", changed, err)
			}
			got := instructions["PTP"].Questionnaire["trumpable_review"]
			if got == nil || *got != test.want {
				t.Fatalf("canonical answer = %v, want %q", got, test.want)
			}
		})
	}
}

func TestCLIInteractiveCommentaryCorrectionUsesExistingLoop(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"example.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	initial := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-commentary", Revision: 1},
		Release: &api.ReleaseSnapshot{
			Release: api.PreparedRelease{
				Generation: 1,
				Source:     api.SourceManifest{SourcePath: "example.mkv"},
				Media: api.MediaFacts{
					Commentary: true,
					Type:       "ENCODE",
					Source:     "BluRay",
				},
				Naming: api.NamingFacts{
					Type:       "ENCODE",
					Source:     "BluRay",
					Resolution: "1080p",
				},
				Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
			},
			Display: api.PreparedReleaseDisplay{Commentary: true},
		},
		FactInstructions: &api.ReleaseFactInstructionSnapshot{CorrectionRevision: 1},
	}
	corrected := initial
	corrected.Workflow.Revision = 2
	corrected.Release = &api.ReleaseSnapshot{
		Release: api.PreparedRelease{
			Generation: 2,
			Source:     api.SourceManifest{SourcePath: "example.mkv"},
			Media: api.MediaFacts{
				Commentary: false,
				Type:       "ENCODE",
				Source:     "BluRay",
			},
			Naming: api.NamingFacts{
				Type:       "ENCODE",
				Source:     "BluRay",
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
		},
		Display: api.PreparedReleaseDisplay{Commentary: false},
	}
	corrected.Selection = &api.TrackerSelection{}
	coreSvc := &cliWorkflowCoreFake{current: initial}
	corrections := 0
	coreSvc.continueFn = func(request api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
		if instructions := request.Intent.FactInstructions; instructions != nil && instructions.Metadata.Commentary != nil {
			if *instructions.Metadata.Commentary {
				t.Fatal("commentary=false correction was lost")
			}
			if coreSvc.current.Release.Release.Generation == 1 {
				corrections++
			}
			coreSvc.current = corrected
		}
		return coreSvc.current, nil
	}
	var output strings.Builder
	_, err = runCLIWorkflowInteractive(
		t.Context(),
		coreSvc,
		[]string{"example.mkv"},
		opts,
		visited,
		"example.mkv",
		api.PlaylistInstruction{},
		0,
		config.Config{},
		cliIO{in: strings.NewReader("n\n--commentary=false\ny\n"), out: &output},
		api.NopLogger{},
	)
	if err != nil {
		t.Fatalf("run correction: %v, corrections=%d output=%q", err, corrections, output.String())
	}
	if corrections != 1 || !strings.Contains(output.String(), "Commentary: true") || !strings.Contains(output.String(), "Commentary: false") {
		t.Fatalf("commentary correction loop = %d corrections, output %q", corrections, output.String())
	}
}
