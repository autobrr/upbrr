// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestContinueBeginsAndAdvancesThroughCentralPlanner(t *testing.T) {
	t.Parallel()

	module, _ := newTestModule(t, testPreparer())
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-prepared",
		Goal:           api.WorkflowGoalPrepared,
		Intent: api.WorkflowIntent{
			Preparation: &api.PrepareInput{
				SourcePath: "C:\\releases\\Example.Release.2026.1080p-GRP",
				Instructions: api.ReleaseFactInstructions{
					SourceLookup: "Example Release 2026",
				},
			},
		},
	}
	created, err := module.Continue(context.Background(), testOwnerID, request)
	if err != nil {
		t.Fatalf("begin continuation: %v", err)
	}
	if created.Workflow.Revision != 1 || created.Release != nil || created.Continuation.Refs.Release != nil {
		t.Fatalf("created continuation = %#v", created)
	}

	request.Authority = &api.WorkflowAuthority{
		WorkflowID:       created.Workflow.ID,
		ExpectedRevision: created.Workflow.Revision,
	}
	advanced, err := module.Continue(context.Background(), testOwnerID, request)
	if err != nil {
		t.Fatalf("continue preparation: %v", err)
	}
	if advanced.Operation != nil && !isTerminalProgressStatus(advanced.Operation.Status) {
		waitForWorkflowOperation(t, module, created.Workflow.ID, advanced.Operation.ID, func(status api.WorkflowOperationStatus) bool {
			return isTerminalProgressStatus(status.Status)
		})
	}
	prepared, err := module.Current(context.Background(), testOwnerID, created.Workflow.ID)
	if err != nil {
		t.Fatalf("current prepared continuation: %v", err)
	}
	if prepared.Release == nil || prepared.Continuation.Refs.Release == nil ||
		*prepared.Continuation.Refs.Release != *prepared.Workflow.Release {
		t.Fatalf("prepared continuation = %#v", prepared)
	}

	if _, err := module.Continue(context.Background(), testOwnerID, request); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale continuation authority error = %v, want %v", err, ErrRevisionConflict)
	}
	request.Authority.ExpectedRevision = prepared.Workflow.Revision
	replayed, err := module.Continue(context.Background(), testOwnerID, request)
	if err != nil {
		t.Fatalf("continue satisfied goal: %v", err)
	}
	if replayed.Workflow.Revision != prepared.Workflow.Revision || replayed.Release == nil || replayed.Release.ID != prepared.Release.ID {
		t.Fatalf("satisfied continuation changed state: %#v", replayed)
	}
}

type failingAcceptedIntentRepository struct {
	DurabilityRepository
	err error
}

func (r failingAcceptedIntentRepository) AcceptIntent(context.Context, api.ReleaseWorkflowIntentRecord) (api.ReleaseWorkflowIntentRecord, bool, error) {
	return api.ReleaseWorkflowIntentRecord{}, false, r.err
}

func TestContinueReturnsCommittedWorkflowIDAfterAcceptedIntentFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	repo := openActiveInputRecoveryRepository(ctx, t)
	persistent, err := NewPersistentRepository(repo)
	if err != nil {
		t.Fatal(err)
	}
	module := newActiveInputRecoveryModule(t, persistent, repo, &hashingActiveInputVerifier{}, &mutableClock{now: time.Now().UTC()}, "planner-post-open")
	intentErr := errors.New("synthetic accepted-intent failure")
	module.durability = failingAcceptedIntentRepository{DurabilityRepository: module.durability, err: intentErr}
	source := writeActiveInputRecoverySource(t, "Example.Release.2026-GRP.mkv", "verified source")
	result, err := module.Continue(ctx, testOwnerID, api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "post-open-failure",
		Goal:           api.WorkflowGoalInputReady,
		Intent: api.WorkflowIntent{Preparation: &api.PrepareInput{
			SourcePath: source,
		}},
	})
	if !errors.Is(err, intentErr) || result.Workflow.ID == "" {
		t.Fatalf("post-open result = %#v, err=%v", result, err)
	}
	slot, err := module.ActiveInput(ctx, testOwnerID)
	if err != nil || slot.State != api.ActiveInputActive || slot.WorkflowID != result.Workflow.ID {
		t.Fatalf("committed input = %#v, err=%v", slot, err)
	}
}

func TestContinueHydratesPreparedGenerationBeforeRestartedMediaCapture(t *testing.T) {
	t.Parallel()

	forceRecheck := true
	preparation := api.PrepareInput{
		SourcePath: filepath.Join(t.TempDir(), "releases", "Example.Release.2026.1080p-GRP"),
		Instructions: api.ReleaseFactInstructions{
			SourceLookup: "Example Release 2026",
		},
		Controls: api.PreparationControls{
			ConfirmBDMVRescan: true,
			ForceRecheck:      &forceRecheck,
		},
		Force: true,
		MetadataRequirements: api.MetadataRequirementSet{
			Version: "restart-hydration-v1",
			Requirements: []api.MetadataRequirement{{
				Scope:       api.MetadataRequirementScopeAny,
				AnyOf:       []api.MetadataRequirementField{"original_title"},
				Disposition: api.RuleDispositionStrict,
			}},
		},
	}
	continuationPreparation := preparation
	continuationPreparation.MetadataRequirements = api.MetadataRequirementSet{}
	projector := trackerProjectionBuilderFunc(func(
		_ context.Context,
		_ api.ReleaseSnapshot,
		_ api.UploadSubject,
		trackerIDs []api.TrackerID,
		_ map[api.TrackerID]api.TrackerProjectionInstructions,
		_ map[api.TrackerID]api.WorkflowFingerprint,
		_ api.WorkflowExecutionMode,
	) (
		api.TrackerCatalogSnapshot,
		api.TrackerRuntimeSnapshot,
		api.TrackerSelection,
		api.TrackerReleaseProjectionSet,
		error,
	) {
		return testCatalog(t), testRuntime(t), api.TrackerSelection{TrackerIDs: trackerIDs}, testProjectionSet(t), nil
	})
	first, repository := newTestModule(
		t,
		testPreparer(),
		WithTrackerProjectionBuilder(projector),
		WithTrackerPreflightBuilder(readyPreflightBuilder(t)),
		WithDupeAssessmentBuilder(readyDupeBuilder(t)),
	)
	current := executeCommand(t, first, CreateWorkflowCommand{
		WorkflowID:          "workflow-continue-hydration",
		Instructions:        preparation.Instructions,
		TrackerDecisionMode: TrackerDecisionModeWebUIControls,
	})
	current = executeCommand(t, first, PrepareReleaseCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		Input:            preparation,
	})
	if current.Release == nil {
		t.Fatal("prepared release is unavailable")
	}
	preparedRelease := current.Release.Release
	current = executeCommand(t, first, ProjectTrackersCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
		TrackerIDs:       []api.TrackerID{"ALPHA", "BETA"},
		Instructions:     map[api.TrackerID]api.TrackerProjectionInstructions{},
	})
	current = executeCommand(t, first, PreflightTrackersCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
	})
	current = executeCommand(t, first, CheckDuplicatesCommand{
		WorkflowID:       current.Workflow.ID,
		ExpectedRevision: current.Workflow.Revision,
	})

	var prepareCalls atomic.Int32
	hydrationInputs := make(chan api.PrepareInput, 2)
	basePreparer := testPreparer()
	restartedPreparer := ReleasePreparerFunc{
		PrepareFunc: func(_ context.Context, input api.PrepareInput) (api.PrepareResult, error) {
			prepareCalls.Add(1)
			hydrationInputs <- input
			return api.PrepareResult{Release: preparedRelease}, nil
		},
		DisplayFunc: basePreparer.ResolveDisplay,
		SubjectFunc: func(_ context.Context, input api.UploadSubjectInput) (api.UploadSubject, error) {
			if prepareCalls.Load() == 0 {
				return api.UploadSubject{}, errors.New("stale_generation")
			}
			return api.UploadSubject{
				SourcePath: input.Release.SourcePath,
				Source:     "bluray",
				Type:       "movie",
			}, nil
		},
		DuplicateFunc: basePreparer.ResolveDuplicateSubject,
	}
	captureFingerprint := testFingerprint(t, "restart-capture")
	capturedReleases := make(chan api.ReleaseRef, 1)
	mediaBuilder := mediaArtifactBuilderFunc(func(
		ctx context.Context,
		release api.ReleaseRef,
		projections api.TrackerReleaseProjectionSet,
		_ api.MediaCaptureInstructions,
		_ time.Time,
	) (api.MediaArtifactSet, any, error) {
		if _, err := restartedPreparer.ResolveUploadSubject(ctx, api.UploadSubjectInput{Release: release}); err != nil {
			return api.MediaArtifactSet{}, nil, err
		}
		capturedReleases <- release
		requirements, err := mediaRequirementsFingerprint(projections.Projections)
		if err != nil {
			return api.MediaArtifactSet{}, nil, err
		}
		return api.MediaArtifactSet{
			CaptureFingerprint:      captureFingerprint,
			RequirementsFingerprint: requirements,
			Artifacts: []api.MediaArtifact{{
				ID:       "restart-artifact",
				Kind:     api.MediaArtifactScreenshot,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
			}},
			Status: api.StageStatusCompleted,
		}, nil, nil
	})
	restartClock := &mutableClock{now: time.Date(2026, time.July, 20, 12, 1, 0, 0, time.UTC)}
	restarted, err := New(
		repository,
		first.private,
		restartedPreparer,
		WithClock(restartClock),
		WithIDGenerator(&sequenceIDGenerator{next: 100}),
		WithProcessEpoch("restart-hydration"),
		WithMediaArtifactBuilder(mediaBuilder),
	)
	if err != nil {
		t.Fatalf("new restarted workflow module: %v", err)
	}
	resumed, err := restarted.Current(t.Context(), testOwnerID, current.Workflow.ID)
	if err != nil {
		t.Fatalf("load workflow after restart: %v", err)
	}
	if resumed.Projections == nil || resumed.Preflight == nil || resumed.Dupes == nil {
		t.Fatalf("restarted dependencies: projections=%#v preflight=%#v dupes=%#v", resumed.Projections, resumed.Preflight, resumed.Dupes)
	}

	continued, err := restarted.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
		Authority: &api.WorkflowAuthority{
			WorkflowID:       resumed.Workflow.ID,
			ExpectedRevision: resumed.Workflow.Revision,
		},
		IdempotencyKey: "continue-restarted-media",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			Preparation:            &continuationPreparation,
			TrackerIDs:             []api.TrackerID{"ALPHA", "BETA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				ScreenshotCount: 4,
				Purpose:         api.ScreenshotPurposeFinal,
			},
		},
	})
	if err != nil {
		t.Fatalf("continue restarted media: %v", err)
	}
	if continued.Operation == nil {
		t.Fatalf("restarted media operation = %#v", continued)
	}
	waitForWorkflowOperation(t, restarted, current.Workflow.ID, continued.Operation.ID, func(status api.WorkflowOperationStatus) bool {
		return isTerminalProgressStatus(status.Status)
	})
	readiness, err := restarted.Current(t.Context(), testOwnerID, current.Workflow.ID)
	if err != nil {
		t.Fatalf("load restarted input readiness: %v", err)
	}
	if readiness.InputReadiness == nil {
		t.Fatalf("restarted input readiness = %#v", readiness)
	}
	restartClock.now = restartClock.now.Add(time.Second)
	continued, err = restarted.Continue(t.Context(), testOwnerID, api.ContinueReleaseWorkflowRequest{
		Authority: &api.WorkflowAuthority{
			WorkflowID:       readiness.Workflow.ID,
			ExpectedRevision: readiness.Workflow.Revision,
		},
		IdempotencyKey: "continue-restarted-media-capture",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			Preparation:            &continuationPreparation,
			TrackerIDs:             []api.TrackerID{"ALPHA", "BETA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				ScreenshotCount: 4,
				Purpose:         api.ScreenshotPurposeFinal,
			},
		},
	})
	if err != nil {
		t.Fatalf("continue restarted media capture: %v", err)
	}
	if continued.Operation == nil {
		t.Fatalf("restarted media capture operation = %#v", continued)
	}
	waitForWorkflowOperation(t, restarted, current.Workflow.ID, continued.Operation.ID, func(status api.WorkflowOperationStatus) bool {
		return isTerminalProgressStatus(status.Status)
	})
	completed, err := restarted.Current(t.Context(), testOwnerID, current.Workflow.ID)
	if err != nil {
		t.Fatalf("load restarted media: %v", err)
	}
	if completed.Media == nil || completed.Media.Status != api.StageStatusCompleted {
		t.Fatalf("restarted media = %#v, operation = %#v", completed.Media, completed.Operation)
	}
	if prepareCalls.Load() != 2 {
		t.Fatalf("restart hydration calls = %d, want one for Input readiness and one for media", prepareCalls.Load())
	}
	for range 2 {
		hydrationInput := <-hydrationInputs
		if hydrationInput.SourcePath != preparedRelease.Source.SourcePath || hydrationInput.Force || !hydrationInput.RequirePrepared ||
			hydrationInput.Controls.ConfirmBDMVRescan || hydrationInput.Controls.ForceRecheck != nil {
			t.Fatalf("restart hydration input = %#v", hydrationInput)
		}
		if !reflect.DeepEqual(hydrationInput.MetadataRequirements, preparation.MetadataRequirements) {
			t.Fatalf("restart hydration metadata requirements = %#v, want %#v", hydrationInput.MetadataRequirements, preparation.MetadataRequirements)
		}
	}
	capturedRelease := <-capturedReleases
	if capturedRelease.SourcePath != preparedRelease.Source.SourcePath || capturedRelease.Generation != preparedRelease.Generation {
		t.Fatalf("captured release = %#v, want generation %d", capturedRelease, preparedRelease.Generation)
	}
}

func TestHydrateContinuationPreparedReleaseRejectsChangedOrMismatchedGeneration(t *testing.T) {
	t.Parallel()

	errSourceChanged := errors.New("prepared source changed")
	compatibility := api.PreparationCompatibility{
		SourceFingerprint:          "source-v1",
		FactInstructionFingerprint: "facts-v1",
		PolicyFingerprint:          "policy-v1",
		ContractVersion:            "contract-v1",
	}
	current := CommandResult{Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
		Generation:    7,
		Compatibility: compatibility,
		Source:        api.SourceManifest{SourcePath: filepath.Join(t.TempDir(), "releases", "retained")},
	}}}
	forceRecheck := true
	input := api.PrepareInput{
		SourcePath: filepath.Join(t.TempDir(), "releases", "caller-supplied"),
		Controls: api.PreparationControls{
			ConfirmBDMVRescan: true,
			ForceRecheck:      &forceRecheck,
		},
		Force:             true,
		ExternalFreshness: api.ExternalFreshnessRefresh,
	}
	requirements := api.MetadataRequirementSet{
		Version: "hydrate-requirements-v1",
		Requirements: []api.MetadataRequirement{{
			Scope:       api.MetadataRequirementScopeAny,
			AnyOf:       []api.MetadataRequirementField{"original_title"},
			Disposition: api.RuleDispositionStrict,
		}},
	}
	tests := []struct {
		name      string
		prepare   func(api.PreparedRelease) (api.PrepareResult, error)
		wantError error
	}{
		{
			name: "changed source",
			prepare: func(api.PreparedRelease) (api.PrepareResult, error) {
				return api.PrepareResult{}, errSourceChanged
			},
			wantError: errSourceChanged,
		},
		{
			name: "generation mismatch",
			prepare: func(release api.PreparedRelease) (api.PrepareResult, error) {
				release.Generation++
				return api.PrepareResult{Release: release}, nil
			},
			wantError: ErrInvalidTransition,
		},
		{
			name: "compatibility mismatch",
			prepare: func(release api.PreparedRelease) (api.PrepareResult, error) {
				release.Compatibility.SourceFingerprint = "source-v2"
				return api.PrepareResult{Release: release}, nil
			},
			wantError: ErrInvalidTransition,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var preparedInput api.PrepareInput
			module := &Module{preparer: ReleasePreparerFunc{PrepareFunc: func(
				_ context.Context,
				candidate api.PrepareInput,
			) (api.PrepareResult, error) {
				preparedInput = candidate
				return test.prepare(current.Release.Release)
			}}}
			err := module.hydrateContinuationPreparedRelease(t.Context(), testOwnerID, current, input, requirements)
			if !errors.Is(err, test.wantError) {
				t.Fatalf("hydrate error = %v, want %v", err, test.wantError)
			}
			if preparedInput.SourcePath != current.Release.Release.Source.SourcePath || preparedInput.Force ||
				preparedInput.ExternalFreshness != api.ExternalFreshnessReuse ||
				!preparedInput.RequirePrepared || preparedInput.Controls.ConfirmBDMVRescan || preparedInput.Controls.ForceRecheck != nil {
				t.Fatalf("hydration input = %#v", preparedInput)
			}
			if !reflect.DeepEqual(preparedInput.MetadataRequirements, requirements) {
				t.Fatalf("hydration metadata requirements = %#v, want %#v", preparedInput.MetadataRequirements, requirements)
			}
		})
	}
}

func TestContinueCreationPersistsTrustedTrackerDecisionMode(t *testing.T) {
	t.Parallel()

	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-mode",
		Goal:           api.WorkflowGoalPrepared,
		Intent: api.WorkflowIntent{
			Preparation: &api.PrepareInput{
				SourcePath: "C:\\releases\\Example.Release.2026.1080p-GRP",
				Instructions: api.ReleaseFactInstructions{
					SourceLookup: "Example Release 2026",
				},
			},
		},
	}
	publicModule, publicRepository := newTestModule(t, testPreparer())
	publicCurrent, err := publicModule.Continue(context.Background(), testOwnerID, request)
	if err != nil {
		t.Fatalf("create public continuation: %v", err)
	}
	publicState, err := publicRepository.Load(context.Background(), testOwnerID, publicCurrent.Workflow.ID)
	if err != nil {
		t.Fatalf("load public continuation: %v", err)
	}
	if publicState.TrackerDecisionMode != TrackerDecisionModePostDupeGate {
		t.Fatalf("public continuation tracker mode = %q", publicState.TrackerDecisionMode)
	}
	if publicState.SourcePath != request.Intent.Preparation.SourcePath {
		t.Fatalf("public continuation source path = %q, want %q", publicState.SourcePath, request.Intent.Preparation.SourcePath)
	}

	appModule, appRepository := newTestModule(t, testPreparer())
	appCurrent, err := appModule.Continue(
		WithTrackerDecisionMode(context.Background(), TrackerDecisionModeWebUIControls),
		testOwnerID,
		request,
	)
	if err != nil {
		t.Fatalf("create app continuation: %v", err)
	}
	appState, err := appRepository.Load(context.Background(), testOwnerID, appCurrent.Workflow.ID)
	if err != nil {
		t.Fatalf("load app continuation: %v", err)
	}
	if appState.TrackerDecisionMode != TrackerDecisionModeWebUIControls {
		t.Fatalf("app continuation tracker mode = %q", appState.TrackerDecisionMode)
	}
}

func TestContinueActiveInputCreationPersistsTrackerDecisionMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		mode TrackerDecisionMode
		want TrackerDecisionMode
	}{
		{name: "default", want: TrackerDecisionModePostDupeGate},
		{
			name: "webui",
			mode: TrackerDecisionModeWebUIControls,
			want: TrackerDecisionModeWebUIControls,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			if test.mode != "" {
				ctx = WithTrackerDecisionMode(ctx, test.mode)
			}
			clock := &mutableClock{now: time.Now().UTC()}
			repository := openActiveInputRecoveryRepository(ctx, t)
			persistent, err := NewPersistentRepository(repository)
			if err != nil {
				t.Fatal(err)
			}
			module := newActiveInputRecoveryModule(t, persistent, repository, &hashingActiveInputVerifier{}, clock, "planner-mode")
			current, err := module.Continue(ctx, testOwnerID, api.ContinueReleaseWorkflowRequest{
				IdempotencyKey: "continue-active-input-mode-" + test.name,
				Goal:           api.WorkflowGoalInputReady,
				Intent: api.WorkflowIntent{Preparation: &api.PrepareInput{
					SourcePath: writeActiveInputRecoverySource(t, test.name+".mkv", test.name),
				}},
			})
			if err != nil {
				t.Fatalf("continue active input: %v", err)
			}
			state, err := persistent.Load(ctx, testOwnerID, current.Workflow.ID)
			if err != nil {
				t.Fatalf("load active-input continuation: %v", err)
			}
			if state.TrackerDecisionMode != test.want {
				t.Fatalf("active-input continuation tracker mode = %q, want %q", state.TrackerDecisionMode, test.want)
			}
		})
	}
}

func TestContinueRefreshesOnlyRecoverablePersistedMediaBlockForWebUIControls(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		failures         []api.WorkflowFailure
		additionalAction *api.RequiredAction
		wantDescriptions bool
	}{
		{
			name:             "surviving tracker reaches descriptions",
			failures:         []api.WorkflowFailure{compositeImageHostFailure("BETA")},
			wantDescriptions: true,
		},
		{
			name:     "genuine tracker action remains blocked",
			failures: []api.WorkflowFailure{compositeImageHostFailure("BETA")},
			additionalAction: &api.RequiredAction{
				ID:             "action-webui-tracker-input",
				Kind:           api.RequiredActionProvideTrackerInput,
				Status:         api.RequiredActionStatusPending,
				TrackerID:      "ALPHA",
				Prompt:         "Provide the required tracker value.",
				AllowsFreeText: true,
			},
		},
		{
			name: "all tracker hosts failed",
			failures: []api.WorkflowFailure{
				compositeImageHostFailure("ALPHA"),
				compositeImageHostFailure("BETA"),
			},
		},
		{
			name:     "unscoped host failure remains blocked",
			failures: []api.WorkflowFailure{compositeImageHostFailure("")},
		},
		{
			name:     "unknown tracker host failure remains blocked",
			failures: []api.WorkflowFailure{compositeImageHostFailure("GAMMA")},
		},
	}
	fixture := prepareCompletedCompositeUploadFixture(t)
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			module, repository, request, initialRevision, initialMediaCount := preparePersistedWebUIMediaContinuation(
				t,
				fixture,
				test.failures,
				test.additionalAction,
			)
			first, err := module.Continue(t.Context(), testOwnerID, request)
			if err != nil {
				t.Fatalf("continue persisted media: %v", err)
			}
			if !test.wantDescriptions {
				state, loadErr := repository.Load(t.Context(), testOwnerID, first.Workflow.ID)
				if loadErr != nil {
					t.Fatalf("load blocked continuation: %v", loadErr)
				}
				if first.Media == nil || first.Media.Status != api.StageStatusBlocked || first.Descriptions != nil {
					t.Fatalf("blocked WebUI continuation = %#v", first)
				}
				if state.Workflow.TrackerApproval != nil || state.Workflow.Revision != initialRevision || len(state.Media) != initialMediaCount {
					t.Fatalf("blocked WebUI continuation churned state: workflow=%#v media=%d", state.Workflow, len(state.Media))
				}
				return
			}
			if first.Media == nil || first.Media.Status != api.StageStatusCompleted || first.Descriptions != nil {
				t.Fatalf("first recovered WebUI transition = %#v", first)
			}
			request.Authority.ExpectedRevision = first.Workflow.Revision
			describing, err := module.Continue(t.Context(), testOwnerID, request)
			if err != nil {
				t.Fatalf("continue recovered media to descriptions: %v", err)
			}
			if describing.Operation != nil && !isTerminalProgressStatus(describing.Operation.Status) {
				waitForWorkflowOperation(t, module, first.Workflow.ID, describing.Operation.ID, func(status api.WorkflowOperationStatus) bool {
					return isTerminalProgressStatus(status.Status)
				})
			}
			active, activeErr := repository.ListActiveOperations(t.Context())
			if activeErr != nil {
				t.Fatalf("list active description operations: %v", activeErr)
			}
			for _, record := range active {
				if record.WorkflowID != first.Workflow.ID {
					continue
				}
				waitForWorkflowOperation(t, module, first.Workflow.ID, record.OperationID, func(status api.WorkflowOperationStatus) bool {
					return isTerminalProgressStatus(status.Status)
				})
			}
			current, err := module.Current(t.Context(), testOwnerID, first.Workflow.ID)
			if err != nil {
				t.Fatalf("load described WebUI continuation: %v", err)
			}
			if current.Descriptions == nil || len(current.Descriptions.Descriptions) != 1 ||
				!slices.Equal(current.Descriptions.Descriptions[0].TrackerIDs, []api.TrackerID{"ALPHA"}) {
				t.Fatalf("recovered WebUI descriptions retained failed lane: %#v", current.Descriptions)
			}
			if current.TrackerApproval != nil || current.Media == nil {
				t.Fatalf("WebUI recovery unexpectedly required approval: approval=%#v media=%#v", current.TrackerApproval, current.Media)
			}
			if _, failed := TrackerImageHostFailure(*current.Media, "BETA"); !failed {
				t.Fatalf("recovered WebUI media lost scoped failure: %#v", current.Media.Failures)
			}
		})
	}
}

func TestContinueExpiredDupesReplansBeforePersistedMediaRecovery(t *testing.T) {
	t.Parallel()

	fixture := prepareCompletedCompositeUploadFixture(t)
	module, repository, request, initialRevision, initialMediaCount := preparePersistedWebUIMediaContinuation(
		t,
		fixture,
		[]api.WorkflowFailure{compositeImageHostFailure("BETA")},
		nil,
	)
	state, err := repository.Load(t.Context(), testOwnerID, request.Authority.WorkflowID)
	if err != nil {
		t.Fatalf("load persisted media state: %v", err)
	}
	dupes := state.Dupes[state.Workflow.Dupes.ID]
	dupes.ExpiresAt = module.clock.Now().UTC().Add(-time.Minute)
	repository.mu.Lock()
	state.Dupes[dupes.ID] = dupes
	repository.states[state.Workflow.ID] = &memoryState{State: state}
	repository.mu.Unlock()

	expired, err := module.Current(t.Context(), testOwnerID, state.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := findGoalAvailability(t, expired.Continuation.AvailableGoals, api.WorkflowGoalMediaReady); got.Available {
		t.Fatalf("expired duplicate evidence allowed media navigation: %#v", got)
	}

	base := module.dupeBuilder
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	module.dupeBuilder = dupeAssessmentBuilderFunc(func(
		ctx context.Context,
		subject api.DuplicateSubject,
		projections api.TrackerReleaseProjectionSet,
		preflight api.TrackerPreflightAssessment,
		now time.Time,
		skipRemote bool,
	) (api.DupeAssessment, any, error) {
		enteredOnce.Do(func() { close(entered) })
		<-release
		return base.Build(ctx, subject, projections, preflight, now, skipRemote)
	})

	replanning, err := module.Continue(t.Context(), testOwnerID, request)
	if err != nil {
		t.Fatalf("continue expired duplicate evidence: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("duplicate replanning did not start")
	}
	active, err := repository.ListActiveOperations(t.Context())
	if err != nil {
		t.Fatalf("list duplicate replanning operations: %v", err)
	}
	operationIndex := slices.IndexFunc(active, func(record api.ReleaseWorkflowOperationRecord) bool {
		return record.WorkflowID == request.Authority.WorkflowID && record.Status.Command == (CheckDuplicatesCommand{}).commandName()
	})
	if operationIndex < 0 {
		t.Fatalf("expired duplicate continuation = %#v", replanning.Operation)
	}
	replanningOperation := active[operationIndex]
	retained, err := repository.Load(t.Context(), testOwnerID, request.Authority.WorkflowID)
	if err != nil {
		t.Fatalf("load duplicate replanning state: %v", err)
	}
	if retained.Workflow.Revision != initialRevision || retained.Workflow.Media == nil ||
		*retained.Workflow.Media != *state.Workflow.Media || len(retained.Media) != initialMediaCount {
		t.Fatalf("expired duplicate evidence refreshed stale media: workflow=%#v media=%d", retained.Workflow, len(retained.Media))
	}
	releaseOnce.Do(func() { close(release) })
	waitForWorkflowOperation(t, module, retained.Workflow.ID, replanningOperation.OperationID, func(status api.WorkflowOperationStatus) bool {
		return isTerminalProgressStatus(status.Status)
	})
}

func TestRefreshPersistedMediaStatusRejectsEmptyApprovedTrackerSet(t *testing.T) {
	t.Parallel()

	fixture := prepareCompletedCompositeUploadFixture(t)
	module, repository, request, initialRevision, initialMediaCount := preparePersistedWebUIMediaContinuation(
		t,
		fixture,
		[]api.WorkflowFailure{compositeImageHostFailure("BETA")},
		nil,
	)
	state, err := repository.Load(t.Context(), testOwnerID, request.Authority.WorkflowID)
	if err != nil {
		t.Fatalf("load persisted media state: %v", err)
	}
	state.TrackerDecisionMode = TrackerDecisionModePostDupeGate
	now := module.clock.Now().UTC()
	_, dupes, candidateIDs, err := trackerApprovalCandidates(&state, now)
	if err != nil {
		t.Fatalf("resolve tracker approval candidates: %v", err)
	}
	if !slices.Equal(candidateIDs, []api.TrackerID{"ALPHA", "BETA"}) {
		t.Fatalf("tracker approval candidates = %#v", candidateIDs)
	}
	actionInput, err := trackerApprovalActionInput(&state, dupes, candidateIDs)
	if err != nil {
		t.Fatalf("fingerprint tracker approval action: %v", err)
	}
	approvedIDs := []api.TrackerID{}
	approvalFingerprint, err := trackerApprovalFingerprint(actionInput, candidateIDs, approvedIDs)
	if err != nil {
		t.Fatalf("fingerprint empty tracker approval: %v", err)
	}
	// Simulate legacy persisted authority with current lineage but no approved
	// trackers. New approval commands reject this state; reads must not advance it.
	approval := api.TrackerApprovalSnapshot{
		ID:                  "tracker-approval-empty",
		WorkflowID:          state.Workflow.ID,
		Revision:            state.Workflow.Revision,
		Release:             *state.Workflow.Release,
		Selection:           *state.Workflow.Selection,
		ProjectionSet:       *state.Workflow.TrackerProjections,
		Preflight:           *state.Workflow.TrackerPreflight,
		Dupes:               *state.Workflow.Dupes,
		CandidateTrackerIDs: append([]api.TrackerID(nil), candidateIDs...),
		ApprovedTrackerIDs:  approvedIDs,
		InputFingerprint:    approvalFingerprint,
		CreatedAt:           now,
	}
	approvalRef := api.TrackerApprovalSnapshotRef{ID: approval.ID, Revision: approval.Revision}
	media := state.Media[state.Workflow.Media.ID]
	media.TrackerApproval = &approvalRef
	media.Failures = nil
	state.Media[media.ID] = media
	state.TrackerApprovals[approval.ID] = approval
	state.Workflow.TrackerApproval = &approvalRef
	state.Workflow.Failures = nil
	repository.mu.Lock()
	repository.states[state.Workflow.ID] = &memoryState{State: state}
	repository.mu.Unlock()

	withoutGuard := media
	refreshMutatedMediaStatus(&withoutGuard, nil, nil)
	if withoutGuard.Status != api.StageStatusCompleted {
		t.Fatalf("empty tracker fixture remains blocked without guard: %#v", withoutGuard)
	}
	_, err = module.execute(t.Context(), testOwnerID, refreshPersistedMediaStatusCommand{
		WorkflowID:       state.Workflow.ID,
		ExpectedRevision: state.Workflow.Revision,
		Media:            *state.Workflow.Media,
		IdempotencyKey:   "refresh-empty-approved-trackers",
	})
	if !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("refresh persisted media error = %v, want %v", err, ErrInvalidTransition)
	}
	retained, err := repository.Load(t.Context(), testOwnerID, state.Workflow.ID)
	if err != nil {
		t.Fatalf("reload persisted media state: %v", err)
	}
	if retained.Workflow.Revision != initialRevision || len(retained.Media) != initialMediaCount {
		t.Fatalf("rejected persisted media refresh churned state: workflow=%#v media=%d", retained.Workflow, len(retained.Media))
	}
}

func preparePersistedWebUIMediaContinuation(
	t *testing.T,
	fixture completedCompositeUploadFixture,
	failures []api.WorkflowFailure,
	additionalAction *api.RequiredAction,
) (*Module, *MemoryRepository, api.ContinueReleaseWorkflowRequest, api.WorkflowRevision, int) {
	t.Helper()
	module, repository, workflowID := newPersistedCompositeMediaFixture(t, fixture)
	requestID := "webui-persisted-media-" + string(failures[0].TrackerID)
	_, _, initialRevision, initialMediaCount := seedPersistedCompositeMediaBlock(
		t,
		repository,
		workflowID,
		failures,
		additionalAction,
	)
	repository.mu.Lock()
	state := repository.states[workflowID].State
	state.TrackerDecisionMode = TrackerDecisionModeWebUIControls
	state.Workflow.TrackerApproval = nil
	media := state.Media[state.Workflow.Media.ID]
	media.TrackerApproval = nil
	state.Media[media.ID] = media
	state.Composite.ActiveOperationID = ""
	intent := state.Composite.Intent
	repository.states[workflowID] = &memoryState{State: state}
	repository.mu.Unlock()
	return module, repository, api.ContinueReleaseWorkflowRequest{
		Authority: &api.WorkflowAuthority{
			WorkflowID:       workflowID,
			ExpectedRevision: initialRevision,
		},
		IdempotencyKey: requestID + "-continue",
		Goal:           api.WorkflowGoalDescriptionsReady,
		Intent:         intent,
	}, initialRevision, initialMediaCount
}

func TestContinuationNameReviewBlocksUploadButNotDuplicateChecking(t *testing.T) {
	t.Parallel()

	action := api.RequiredAction{
		ID:        "action-name-review",
		Kind:      api.RequiredActionProvideTrackerInput,
		Status:    api.RequiredActionStatusPending,
		TrackerID: "ALPHA",
	}
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:              "workflow-name-review",
			Revision:        4,
			RequiredActions: []api.RequiredAction{action},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			Projections: []api.TrackerReleaseProjection{{
				TrackerID:   "ALPHA",
				Readiness:   api.ReadinessStatusReady,
				DupeReady:   true,
				UploadReady: false,
			}},
		},
	}
	module := &Module{}
	request := api.ContinueReleaseWorkflowRequest{
		Goal: api.WorkflowGoalDuplicatesDecided,
	}
	_, handled, err := module.resolveContinuationAnswer(
		context.Background(),
		testOwnerID,
		request,
		current,
		TrackerDecisionModeWebUIControls,
	)
	if err != nil || handled {
		t.Fatalf("duplicate continuation blocked by name review: handled=%t err=%v", handled, err)
	}

	request.Goal = api.WorkflowGoalMediaReady
	blocked, handled, err := module.resolveContinuationAnswer(
		context.Background(),
		testOwnerID,
		request,
		current,
		TrackerDecisionModeWebUIControls,
	)
	if err != nil || !handled || blocked.Workflow.ID != current.Workflow.ID {
		t.Fatalf("downstream continuation was not blocked by name review: handled=%t err=%v", handled, err)
	}
}

func TestContinuationPlannerInsertsExactImageRequirementBarrier(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-plan", Revision: 7},
		Release:  &api.ReleaseSnapshot{ID: "release-plan", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{}},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-plan",
			Revision:         3,
			InputFingerprint: testFingerprint(t, "projection-input"),
			Projections: []api.TrackerReleaseProjection{{
				TrackerID:   "ALPHA",
				Readiness:   api.ReadinessStatusReady,
				DupeReady:   true,
				UploadReady: true,
			}},
		},
		Preflight: &api.TrackerPreflightAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-plan", Revision: 3},
			ExpiresAt:     now.Add(time.Hour),
		},
		Dupes: &api.DupeAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-plan", Revision: 3},
			Status:        api.StageStatusCompleted,
			ExpiresAt:     now.Add(time.Hour),
			Results: []api.TrackerDupeAssessment{{
				TrackerID: "ALPHA",
				Status:    api.StageStatusCompleted,
				Decision:  api.DupeDecisionNoMatch,
			}},
		},
		Media: &api.MediaArtifactSet{
			ID:       "media-plan",
			Revision: 6,
			Status:   api.StageStatusCompleted,
			Artifacts: []api.MediaArtifact{{
				ID:       "screen-plan",
				Kind:     api.MediaArtifactScreenshot,
				Selected: true,
			}},
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-descriptions",
		Goal:           api.WorkflowGoalDescriptionsReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			SkipImageHostUpload:    true,
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	upload, ok := command.(UploadMediaImagesCommand)
	if !ok || stage != "prepare-image-requirements" || upload.Host != "" || upload.Media.ID != current.Media.ID || !upload.SkipUpload {
		t.Fatalf("planned image barrier: stage=%q command=%#v", stage, command)
	}

	current.Media.ImageRequirementsPrepared = true
	current.Media.ImageHostUploadSkipped = true
	current.Media.Artifacts = append(current.Media.Artifacts, api.MediaArtifact{
		ID:       "hosted-screen-plan",
		Kind:     api.MediaArtifactHostedImage,
		Purpose:  api.ScreenshotPurposeFinal,
		Selected: true,
		Source:   "screen-plan",
	})
	request.Intent.SkipImageHostUpload = false
	command, stage = planContinuationCommand(request, current, now)
	upload, ok = command.(UploadMediaImagesCommand)
	if !ok || stage != "prepare-image-requirements" || upload.SkipUpload {
		t.Fatalf("planned image hosting after skip mode changed: stage=%q command=%#v", stage, command)
	}
	current.Media.ImageHostUploadSkipped = false
	request.Intent.Descriptions = &api.DescriptionInstructions{TemplateVersion: "workflow-v1"}
	command, stage = planContinuationCommand(request, current, now)
	if _, ok := command.(GenerateDescriptionsCommand); !ok || stage != "generate-descriptions" {
		t.Fatalf("planned descriptions after image hosting: stage=%q command=%#v", stage, command)
	}
	if slices.ContainsFunc(current.Media.Artifacts, func(artifact api.MediaArtifact) bool {
		return artifact.Kind == api.MediaArtifactDVDMenu
	}) {
		t.Fatalf("optional DVD menu unexpectedly entered continuation media: %#v", current.Media.Artifacts)
	}

	request.Goal = api.WorkflowGoalMediaReady
	request.Intent.Descriptions = nil
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "" {
		t.Fatalf("media-ready capture scheduled image hosting: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationGoalReachedReconcilesImageHostSkipMode(t *testing.T) {
	t.Parallel()

	current := CommandResult{
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
			Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:       "projections-goal",
			Revision: 1,
		},
		Media: &api.MediaArtifactSet{
			ID:                        "media-goal",
			Revision:                  4,
			Status:                    api.StageStatusCompleted,
			ImageRequirementsPrepared: true,
			ImageHostUploadSkipped:    true,
			Artifacts: []api.MediaArtifact{{
				ID:       "screen-goal",
				Kind:     api.MediaArtifactScreenshot,
				Selected: true,
			}},
		},
		Descriptions: &api.DescriptionSet{
			ID:     "descriptions-goal",
			Status: api.StageStatusCompleted,
			Descriptions: []api.RenderedDescription{{
				GroupKey: "alpha",
				Source:   "synthetic description",
			}},
		},
		DryRun: &api.UploadDryRunResult{
			Status:                   api.StageStatusCompleted,
			ClientInjectionRequested: true,
		},
	}
	for _, goal := range []api.WorkflowGoal{
		api.WorkflowGoalDescriptionsReady,
		api.WorkflowGoalDryRun,
		api.WorkflowGoalUploadReviewed,
	} {
		request := api.ContinueReleaseWorkflowRequest{
			Goal: goal,
			Intent: api.WorkflowIntent{
				SkipImageHostUpload: false,
			},
		}
		if continuationGoalReached(current, request) {
			t.Fatalf("goal %s reached with mismatched image-host skip mode", goal)
		}
		request.Intent.SkipImageHostUpload = true
		if !continuationGoalReached(current, request) {
			t.Fatalf("goal %s not reached when skip mode matches", goal)
		}
	}
}

func TestMediaRequirementsPreparedForIntentKeepsZeroImageCache(t *testing.T) {
	t.Parallel()

	media := &api.MediaArtifactSet{
		ID:                        "media-zero",
		Revision:                  2,
		Status:                    api.StageStatusCompleted,
		ImageRequirementsPrepared: true,
		ImageHostUploadSkipped:    false,
	}
	if !mediaRequirementsPreparedForIntent(media, true) {
		t.Fatal("zero-image prepared media should stay prepared when skip is requested")
	}
	if !mediaRequirementsPreparedForIntent(media, false) {
		t.Fatal("zero-image prepared media should stay prepared for default hosting")
	}

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-zero", Revision: 3},
		Release:  &api.ReleaseSnapshot{ID: "release-zero", Revision: 1},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
			Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:       "projections-zero",
			Revision: 1,
			Projections: []api.TrackerReleaseProjection{{
				TrackerID:   "ALPHA",
				Readiness:   api.ReadinessStatusReady,
				DupeReady:   true,
				UploadReady: true,
			}},
		},
		Preflight: &api.TrackerPreflightAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-zero", Revision: 1},
			ExpiresAt:     now.Add(time.Hour),
		},
		Dupes: &api.DupeAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-zero", Revision: 1},
			Status:        api.StageStatusCompleted,
			ExpiresAt:     now.Add(time.Hour),
			Results: []api.TrackerDupeAssessment{{
				TrackerID: "ALPHA",
				Status:    api.StageStatusCompleted,
				Decision:  api.DupeDecisionNoMatch,
			}},
		},
		Media: media,
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-zero-skip",
		Goal:           api.WorkflowGoalDescriptionsReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			SkipImageHostUpload:    true,
			Descriptions:           &api.DescriptionInstructions{TemplateVersion: "workflow-v1"},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(GenerateDescriptionsCommand); !ok || stage != "generate-descriptions" {
		t.Fatalf("zero-image skip scheduled barrier instead of descriptions: stage=%q command=%#v", stage, command)
	}
}

func TestUploadMediaImagesCommandFingerprintOmitsDefaultSkip(t *testing.T) {
	t.Parallel()

	base := UploadMediaImagesCommand{
		ExpectedRevision: 9,
		Media:            api.MediaArtifactSetRef{ID: "media-fp", Revision: 3},
		ArtifactIDs:      []api.PublicResourceID{"screen-fp"},
		Host:             "imgbox",
		Retry:            true,
	}
	defaultFP, err := base.commandFingerprint()
	if err != nil {
		t.Fatalf("default fingerprint: %v", err)
	}
	legacyFP, err := canonicalCommandFingerprint(struct {
		ExpectedRevision api.WorkflowRevision
		Media            api.MediaArtifactSetRef
		ArtifactIDs      []api.PublicResourceID
		Host             string
		Retry            bool
	}{base.ExpectedRevision, base.Media, base.ArtifactIDs, base.Host, base.Retry})
	if err != nil {
		t.Fatalf("legacy fingerprint: %v", err)
	}
	if defaultFP != legacyFP {
		t.Fatalf("SkipUpload=false changed default hosting fingerprint: got %s want %s", defaultFP, legacyFP)
	}

	skipped := base
	skipped.SkipUpload = true
	skippedFP, err := skipped.commandFingerprint()
	if err != nil {
		t.Fatalf("skip fingerprint: %v", err)
	}
	if skippedFP == defaultFP {
		t.Fatal("SkipUpload=true must change the command fingerprint")
	}
}

func TestContinuationPlannerAcceptsFinalizedProjectionSetBoundToPreflight(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	preflightRef := api.TrackerPreflightAssessmentRef{ID: "preflight-final", Revision: 5}
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:               "workflow-final",
			Revision:         7,
			TrackerPreflight: &preflightRef,
		},
		Release: &api.ReleaseSnapshot{ID: "release-final", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{}},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-final",
			Revision:         6,
			Preflight:        &preflightRef,
			InputFingerprint: testFingerprint(t, "projection-final"),
			Projections: []api.TrackerReleaseProjection{{
				TrackerID: "ALPHA",
				Readiness: api.ReadinessStatusReady,
				DupeReady: true,
			}},
		},
		Preflight: &api.TrackerPreflightAssessment{
			ID:            preflightRef.ID,
			Revision:      preflightRef.Revision,
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-initial", Revision: 3},
			ExpiresAt:     now.Add(time.Hour),
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-finalized-preflight",
		Goal:           api.WorkflowGoalDuplicatesDecided,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CheckDuplicatesCommand); !ok || stage != "check-duplicates" {
		t.Fatalf("finalized preflight plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerIgnoresSemanticallyEmptyProjectionInstructions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-empty-instructions", Revision: 7},
		Release:  &api.ReleaseSnapshot{ID: "release-empty-instructions", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA", "BETA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
			Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-empty-instructions",
			Revision:         3,
			InputFingerprint: testFingerprint(t, "projection-empty-instructions"),
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-empty-instructions",
		Goal:           api.WorkflowGoalTrackersAssessed,
		Intent: api.WorkflowIntent{
			TrackerIDs: []api.TrackerID{"ALPHA", "BETA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{
				"ALPHA": {},
				"BETA":  {Questionnaire: map[string]*string{}},
			},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	preflight, ok := command.(PreflightTrackersCommand)
	if !ok || stage != "preflight-trackers" {
		t.Fatalf("empty-instruction plan: stage=%q command=%#v", stage, command)
	}
	if preflight.Interaction != api.InteractionModeInteractive {
		t.Fatalf("preflight interaction = %q, want interactive default", preflight.Interaction)
	}
}

func TestContinuationPlannerIgnoresServerOwnedNameConfirmation(t *testing.T) {
	t.Parallel()

	fingerprint := testFingerprint(t, "confirmed-generated-name")
	for _, tt := range []struct {
		name          string
		instruction   api.TrackerProjectionInstructions
		questionnaire map[string]*string
		wantStage     string
	}{
		{name: "omitted marker", wantStage: "preflight-trackers"},
		{
			name:        "echoed marker",
			instruction: api.TrackerProjectionInstructions{ConfirmedNameFingerprint: fingerprint},
			wantStage:   "preflight-trackers",
		},
		{
			name:          "unchanged questionnaire without marker",
			instruction:   api.TrackerProjectionInstructions{Questionnaire: map[string]*string{"format": new("disc")}},
			questionnaire: map[string]*string{"format": new("disc")},
			wantStage:     "preflight-trackers",
		},
		{
			name:        "changed questionnaire",
			instruction: api.TrackerProjectionInstructions{Questionnaire: map[string]*string{"format": new("disc")}},
			wantStage:   "project-trackers",
		},
		{
			name:        "explicit name override",
			instruction: api.TrackerProjectionInstructions{UploadReleaseName: api.WorkflowPatch[string]{Present: true, Value: "Reviewed Name-GRP"}},
			wantStage:   "project-trackers",
		},
		{
			name:        "explicit name reset",
			instruction: api.TrackerProjectionInstructions{UploadReleaseName: api.WorkflowPatch[string]{Present: true, Reset: true}},
			wantStage:   "project-trackers",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
			current := CommandResult{
				Workflow:  api.ReleaseWorkflow{ID: "workflow-confirmed-name", Revision: 7},
				Release:   &api.ReleaseSnapshot{ID: "release-confirmed-name", Revision: 2},
				Selection: &api.TrackerSelection{TrackerIDs: []api.TrackerID{"ALPHA"}},
				ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
					Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{
						"ALPHA": {ConfirmedNameFingerprint: fingerprint, Questionnaire: tt.questionnaire},
					},
				},
				Projections: &api.TrackerReleaseProjectionSet{},
			}
			request := api.ContinueReleaseWorkflowRequest{
				IdempotencyKey: "continue-confirmed-name",
				Goal:           api.WorkflowGoalDuplicatesDecided,
				Intent: api.WorkflowIntent{
					TrackerIDs:             []api.TrackerID{"ALPHA"},
					ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{"ALPHA": tt.instruction},
				},
			}
			command, stage := planContinuationCommand(request, current, now)
			if stage != tt.wantStage {
				t.Fatalf("continuation plan: stage=%q command=%#v, want %q", stage, command, tt.wantStage)
			}
			if current.ProjectionInstructions.Instructions["ALPHA"].ConfirmedNameFingerprint != fingerprint {
				t.Fatal("intent comparison mutated retained confirmation authority")
			}
		})
	}
}

func TestContinuationPlannerReprojectsWhenExecutionModeChanges(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-mode", Revision: 7},
		Release:  &api.ReleaseSnapshot{ID: "release-mode", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
			Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-mode",
			Revision:         3,
			ExecutionMode:    api.WorkflowExecutionModeNormal,
			InputFingerprint: testFingerprint(t, "projection-mode"),
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-debug-mode",
		Goal:           api.WorkflowGoalTrackersAssessed,
		Intent: api.WorkflowIntent{
			ExecutionMode:          api.WorkflowExecutionModeDebug,
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
	}

	command, stage := planContinuationCommand(request, current, now)
	projection, ok := command.(ProjectTrackersCommand)
	if !ok || stage != "project-trackers" || projection.ExecutionMode != api.WorkflowExecutionModeDebug {
		t.Fatalf("execution-mode reproject: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerReappliesPreflightForUnattendedManualActions(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	preflightRef := api.TrackerPreflightAssessmentRef{ID: "preflight-action", Revision: 5}
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{
			ID:               "workflow-action",
			Revision:         7,
			TrackerPreflight: &preflightRef,
		},
		Release: &api.ReleaseSnapshot{ID: "release-action", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{
			Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-action",
			Revision:         6,
			Preflight:        &preflightRef,
			InputFingerprint: testFingerprint(t, "projection-action"),
		},
		Preflight: &api.TrackerPreflightAssessment{
			ID:            preflightRef.ID,
			Revision:      preflightRef.Revision,
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-initial", Revision: 3},
			ExpiresAt:     now.Add(time.Hour),
			Results: []api.TrackerPreflightResult{{
				TrackerID: "ALPHA",
				State:     api.TrackerPreflightStateActionRequired,
				RequiredActions: []api.RequiredAction{{
					Kind: legacyTrackerAuthActionKind,
				}},
			}},
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-unattended-action",
		Goal:           api.WorkflowGoalDuplicatesDecided,
		Intent: api.WorkflowIntent{
			Interaction:            api.InteractionModeUnattended,
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
	}
	if continuationGoalReached(current, request) {
		t.Fatal("unattended manual action incorrectly satisfied continuation goal")
	}
	command, stage := planContinuationCommand(request, current, now)
	preflight, ok := command.(PreflightTrackersCommand)
	if !ok || stage != "preflight-trackers" || preflight.Interaction != api.InteractionModeUnattended {
		t.Fatalf("unattended action plan: stage=%q command=%#v", stage, command)
	}
}

func TestUnattendedPreflightPolicySkipsOnlyManualTrackerLane(t *testing.T) {
	t.Parallel()

	assessment := api.TrackerPreflightAssessment{Results: []api.TrackerPreflightResult{
		{
			TrackerID: "ALPHA",
			State:     api.TrackerPreflightStateActionRequired,
			RequiredActions: []api.RequiredAction{{
				Kind: legacyTrackerTwoFactorActionKind,
			}},
		},
		{
			TrackerID: "BETA",
			State:     api.TrackerPreflightStateReady,
		},
	}}
	finalized := []api.TrackerReleaseProjection{
		{
			TrackerID:   "ALPHA",
			Readiness:   api.ReadinessStatusBlocked,
			DupeReady:   false,
			UploadReady: false,
			RequiredActions: []api.RequiredAction{{
				Kind: legacyTrackerTwoFactorActionKind,
			}},
		},
		{
			TrackerID:   "BETA",
			Readiness:   api.ReadinessStatusReady,
			DupeReady:   true,
			UploadReady: true,
		},
	}

	applyPreflightInteractionPolicy(api.InteractionModeUnattended, &assessment, finalized)

	if assessment.Results[0].State != api.TrackerPreflightStateFailed || len(assessment.Results[0].RequiredActions) != 0 ||
		len(assessment.Results[0].Failures) != 1 {
		t.Fatalf("unattended ALPHA result = %#v", assessment.Results[0])
	}
	if finalized[0].Readiness != api.ReadinessStatusIneligible || finalized[0].DupeReady || finalized[0].UploadReady ||
		len(finalized[0].RequiredActions) != 0 {
		t.Fatalf("unattended ALPHA projection = %#v", finalized[0])
	}
	if assessment.Results[1].State != api.TrackerPreflightStateReady || finalized[1].Readiness != api.ReadinessStatusReady ||
		!finalized[1].DupeReady || !finalized[1].UploadReady {
		t.Fatalf("unattended BETA lane changed = %#v/%#v", assessment.Results[1], finalized[1])
	}
}

func TestPreflightInteractionPolicyPreservesBlockingRuleReasons(t *testing.T) {
	t.Parallel()

	const genericMessage = "Tracker requires manual input and was skipped in unattended mode."
	for _, tc := range []struct {
		name            string
		interaction     api.InteractionMode
		actionKind      api.RequiredActionKind
		existingFailure bool
		wantMessage     string
	}{
		{
			name:        "blocking authorization reasons are sanitized",
			interaction: api.InteractionModeUnattended,
			actionKind:  api.RequiredActionAuthorizeRules,
			wantMessage: genericMessage + " missing language data; missing source data api_token=[REDACTED]",
		},
		{
			name:        "other manual action keeps generic message",
			interaction: api.InteractionModeUnattended,
			actionKind:  legacyTrackerTwoFactorActionKind,
			wantMessage: genericMessage,
		},
		{
			name:            "existing failure is preserved",
			interaction:     api.InteractionModeUnattended,
			actionKind:      api.RequiredActionAuthorizeRules,
			existingFailure: true,
			wantMessage:     "Existing prerequisite failure.",
		},
		{
			name:        "interactive action is preserved",
			interaction: api.InteractionModeInteractive,
			actionKind:  api.RequiredActionAuthorizeRules,
		},
		{
			name:        "unattended confirm action is preserved",
			interaction: api.InteractionModeUnattendedConfirm,
			actionKind:  api.RequiredActionAuthorizeRules,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			actions := []api.RequiredAction{{
				Kind:   tc.actionKind,
				Prompt: "Private prompt must not become the skip reason.",
			}}
			decisions := []api.TrackerPolicyDecision{
				{
					Code:     "strict_rule",
					Decision: "ineligible",
					Blocking: true,
					Message:  "unrelated strict blocker",
				},
				{
					Code:     "language_rule",
					Decision: "authorization_required",
					Blocking: true,
					Message:  " missing language data ",
				},
				{
					Code:     "allowed_rule",
					Decision: "authorization_required",
					Message:  "nonblocking reason",
				},
				{
					Code:     "empty_rule",
					Decision: "authorization_required",
					Blocking: true,
					Message:  " ",
				},
				{
					Code:     "source_rule",
					Decision: "authorization_required",
					Blocking: true,
					Message:  "missing source data api_token=synthetic-secret",
				},
			}
			assessment := api.TrackerPreflightAssessment{Results: []api.TrackerPreflightResult{{
				TrackerID:       "ALPHA",
				State:           api.TrackerPreflightStateActionRequired,
				RequiredActions: actions,
			}}}
			finalized := []api.TrackerReleaseProjection{{
				TrackerID:       "ALPHA",
				Readiness:       api.ReadinessStatusBlocked,
				RequiredActions: actions,
				PolicyDecisions: slices.Clone(decisions),
			}}
			wantFailure := api.WorkflowFailure{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureMissingPrerequisite,
					Operation: api.OperationKindDuplicateCheck,
					Message:   tc.wantMessage,
					Recovery:  api.OperationRecoveryCompletePrerequisite,
				},
				TrackerID: "ALPHA",
			}
			if tc.existingFailure {
				wantFailure.Failure.Code = api.OperationFailureTrackerAuthRequired
				wantFailure.Failure.Recovery = api.OperationRecoveryAuthenticateTrackers
				assessment.Results[0].Failures = []api.WorkflowFailure{wantFailure}
				finalized[0].Failures = []api.WorkflowFailure{wantFailure}
			}
			originalResult, originalProjection := assessment.Results[0], finalized[0]

			applyPreflightInteractionPolicy(tc.interaction, &assessment, finalized)

			result, projection := assessment.Results[0], finalized[0]
			if tc.interaction != api.InteractionModeUnattended {
				if !reflect.DeepEqual(result, originalResult) || !reflect.DeepEqual(projection, originalProjection) {
					t.Fatalf("manual interaction changed lane: %#v/%#v", result, projection)
				}
				return
			}
			if !reflect.DeepEqual(result.Failures, []api.WorkflowFailure{wantFailure}) || !reflect.DeepEqual(projection.Failures, result.Failures) {
				t.Fatalf("unattended failures = %#v/%#v, want %#v", result.Failures, projection.Failures, wantFailure)
			}
			wantDecisions := append(slices.Clone(decisions), api.TrackerPolicyDecision{
				Code:     string(wantFailure.Failure.Code),
				Decision: "ineligible",
				Blocking: true,
				Message:  tc.wantMessage,
			})
			if !slices.Equal(projection.PolicyDecisions, wantDecisions) {
				t.Fatalf("unattended decisions = %#v, want %#v", projection.PolicyDecisions, wantDecisions)
			}
			if result.State != api.TrackerPreflightStateFailed || len(result.RequiredActions) != 0 ||
				projection.Readiness != api.ReadinessStatusIneligible || projection.DupeReady || projection.UploadReady || len(projection.RequiredActions) != 0 {
				t.Fatalf("unattended lane = %#v/%#v", result, projection)
			}
		})
	}
}

func TestPreflightInteractionPolicyPreservesAuthBlockedLane(t *testing.T) {
	t.Parallel()

	for _, interaction := range []api.InteractionMode{
		api.InteractionModeInteractive,
		api.InteractionModeUnattended,
		api.InteractionModeUnattendedConfirm,
	} {
		t.Run(string(interaction), func(t *testing.T) {
			t.Parallel()
			assessment := api.TrackerPreflightAssessment{Results: []api.TrackerPreflightResult{{
				TrackerID: "ALPHA",
				State:     api.TrackerPreflightStateRetryable,
				Failures: []api.WorkflowFailure{{
					Failure: api.OperationFailure{
						Code:     api.OperationFailureTrackerAuthRequired,
						Recovery: api.OperationRecoveryAuthenticateTrackers,
					},
				}},
			}}}
			finalized := []api.TrackerReleaseProjection{{
				TrackerID:   "ALPHA",
				Readiness:   api.ReadinessStatusBlocked,
				DupeReady:   false,
				UploadReady: false,
			}}

			applyPreflightInteractionPolicy(interaction, &assessment, finalized)

			if assessment.Results[0].State != api.TrackerPreflightStateRetryable ||
				len(assessment.Results[0].RequiredActions) != 0 ||
				len(assessment.Results[0].Failures) != 1 ||
				assessment.Results[0].Failures[0].Failure.Code != api.OperationFailureTrackerAuthRequired ||
				finalized[0].Readiness != api.ReadinessStatusBlocked ||
				finalized[0].DupeReady ||
				finalized[0].UploadReady {
				t.Fatalf("interaction %q changed auth lane: %#v/%#v", interaction, assessment.Results[0], finalized[0])
			}
		})
	}
}

func TestContinuationPlannerReconcilesChangedDuplicateDecision(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Dupes.Results[0].Decision = api.DupeDecisionAccepted
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-change-dupe",
		Goal:           api.WorkflowGoalDuplicatesDecided,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			DuplicateDecisions: map[api.TrackerID]api.DupeDecision{
				"ALPHA": api.DupeDecisionIgnored,
			},
		},
	}
	if continuationGoalReached(current, request) {
		t.Fatal("changed duplicate decision incorrectly satisfied continuation goal")
	}
	command, stage := planContinuationCommand(request, current, now)
	decision, ok := command.(DecideDuplicatesCommand)
	if !ok || stage != "decide-duplicates" || decision.Decisions["ALPHA"] != api.DupeDecisionIgnored {
		t.Fatalf("changed duplicate plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerRunsRequestedSecondDuplicateCheck(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Dupes.CheckOrdinal = 1
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-double-dupe",
		Goal:           api.WorkflowGoalDuplicatesDecided,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			DuplicateCheckCount:    2,
		},
	}
	if continuationGoalReached(current, request) {
		t.Fatal("first duplicate assessment incorrectly satisfied requested second check")
	}
	command, stage := planContinuationCommand(request, current, now)
	check, ok := command.(CheckDuplicatesCommand)
	if !ok || stage != "check-duplicates" || check.CheckOrdinal != 2 {
		t.Fatalf("second duplicate check plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerForceReprepareIsSatisfiedByRetainedInputLineage(t *testing.T) {
	t.Parallel()

	input := api.PrepareInput{
		SourcePath: "C:\\releases\\Example.Release.2026.1080p-GRP",
		Instructions: api.ReleaseFactInstructions{
			SourceLookup: "Example Release 2026",
		},
		Force: true,
	}
	fingerprint, err := preparationLineageFingerprint(input)
	if err != nil {
		t.Fatalf("fingerprint preparation input: %v", err)
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-reprepare",
		Goal:           api.WorkflowGoalPrepared,
		Intent:         api.WorkflowIntent{Preparation: &input},
	}
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-reprepare", Revision: 4},
		Release: &api.ReleaseSnapshot{
			ID:                     "release-reprepare",
			Revision:               4,
			PreparationFingerprint: fingerprint,
		},
	}
	if !continuationGoalReached(current, request) {
		t.Fatal("retained exact force-preparation input did not satisfy prepared goal")
	}
	command, stage := planContinuationCommand(request, current, time.Now())
	if command != nil || stage != "" {
		t.Fatalf("satisfied preparation planned stage=%q command=%#v", stage, command)
	}

	current.Release.PreparationFingerprint = ""
	command, stage = planContinuationCommand(request, current, time.Now())
	if _, ok := command.(ResetReleaseCommand); !ok || stage != "reprepare" {
		t.Fatalf("stale preparation planned stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPreparationSatisfiedAfterFreshOpen(t *testing.T) {
	t.Parallel()

	forceRecheck := true
	opened := api.PrepareInput{
		SourcePath:        `C:\releases\Example.Release.2026.1080p-GRP`,
		Intent:            api.PreparationIntentDryRun,
		ExternalFreshness: api.ExternalFreshnessRefresh,
		RequirePrepared:   false,
		Instructions:      api.ReleaseFactInstructions{SourceLookup: "Example Release 2026"},
		Controls: api.PreparationControls{
			Interaction:        api.InteractionModeInteractive,
			ConfirmBDMVRescan:  true,
			ForceRecheck:       &forceRecheck,
			CaptureHDRMetadata: true,
		},
	}
	fingerprint, err := preparationLineageFingerprint(opened)
	if err != nil {
		t.Fatalf("fingerprint fresh preparation input: %v", err)
	}
	current := &api.ReleaseSnapshot{PreparationFingerprint: fingerprint}
	continued := opened
	continued.Intent = api.PreparationIntentUpload
	continued.ExternalFreshness = api.ExternalFreshnessReuse
	continued.RequirePrepared = true
	continued.Controls.Interaction = api.InteractionModeUnattendedConfirm
	continued.Controls.ConfirmBDMVRescan = false
	continued.Controls.ForceRecheck = nil
	continued.Controls.CaptureHDRMetadata = false
	continued.Instructions.SourceLookup = "  " + opened.Instructions.SourceLookup + "  "
	continued.Instructions.TrackerIDs = map[string]string{}
	if !continuationPreparationSatisfied(current, &continued) {
		t.Fatal("fresh prepared generation was not retained for continuation")
	}

	changed := continued
	changed.Force = true
	if continuationPreparationSatisfied(current, &changed) {
		t.Fatal("forced preparation was incorrectly satisfied by retained generation")
	}

	changed = continued
	changed.Instructions.SourceLookup = "Changed Example Release 2026"
	if continuationPreparationSatisfied(current, &changed) {
		t.Fatal("changed fact instructions were incorrectly satisfied by retained generation")
	}

	changed = continued
	changed.Instructions.TrackerIDs = map[string]string{"BTN": "123"}
	if continuationPreparationSatisfied(current, &changed) {
		t.Fatal("changed tracker source IDs were incorrectly satisfied by retained generation")
	}
}

func readyContinuationPlannerResult(t *testing.T, now time.Time) CommandResult {
	t.Helper()
	return CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-ready", Revision: 7},
		Release:  &api.ReleaseSnapshot{ID: "release-ready", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{}},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-ready",
			Revision:         3,
			InputFingerprint: testFingerprint(t, "projection-ready"),
			Projections: []api.TrackerReleaseProjection{{
				TrackerID:   "ALPHA",
				Readiness:   api.ReadinessStatusReady,
				DupeReady:   true,
				UploadReady: true,
			}},
		},
		Preflight: &api.TrackerPreflightAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-ready", Revision: 3},
			ExpiresAt:     now.Add(time.Hour),
		},
		Dupes: &api.DupeAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-ready", Revision: 3},
			Status:        api.StageStatusCompleted,
			ExpiresAt:     now.Add(time.Hour),
			Results: []api.TrackerDupeAssessment{{
				TrackerID: "ALPHA",
				Status:    api.StageStatusCompleted,
				Decision:  api.DupeDecisionNoMatch,
			}},
		},
	}
}

func TestContinuationPlannerRetriesFailedDryRunAndAcceptsSkippedNoOp(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Media = &api.MediaArtifactSet{Status: api.StageStatusCompleted}
	current.Descriptions = &api.DescriptionSet{Status: api.StageStatusSkipped}
	current.DryRun = &api.UploadDryRunResult{
		NoSeed:     true,
		TrackerIDs: []api.TrackerID{"ALPHA"},
		Status:     api.StageStatusFailed,
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "retry-failed-dry-run",
		Goal:           api.WorkflowGoalDryRun,
		Intent: api.WorkflowIntent{
			NoSeed:           true,
			UploadTrackerIDs: []api.TrackerID{"ALPHA"},
		},
	}

	for _, status := range []api.StageStatus{api.StageStatusFailed, api.StageStatusPartial} {
		current.DryRun.Status = status
		if continuationGoalReached(current, request) {
			t.Fatalf("%s retained dry run incorrectly satisfied the dry-run goal", status)
		}
		command, stage := planContinuationCommand(request, current, now)
		if _, ok := command.(DryRunUploadsCommand); !ok || stage != "review-uploads" {
			t.Fatalf("%s dry-run retry plan: stage=%q command=%#v", status, stage, command)
		}
	}

	current.DryRun.Status = api.StageStatusSkipped
	if !continuationGoalReached(current, request) {
		t.Fatal("fully skipped retained dry run did not satisfy the dry-run goal")
	}
	command, stage := planContinuationCommand(request, current, now)
	if command != nil || stage != "" {
		t.Fatalf("skipped dry-run no-op planned stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerRequiresDryRunFromCurrentAttempt(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	for _, test := range []struct {
		name   string
		goal   api.WorkflowGoal
		status api.StageStatus
	}{
		{
			name:   "completed dry run",
			goal:   api.WorkflowGoalDryRun,
			status: api.StageStatusCompleted,
		},
		{
			name:   "skipped dry run",
			goal:   api.WorkflowGoalDryRun,
			status: api.StageStatusSkipped,
		},
		{
			name:   "completed upload review",
			goal:   api.WorkflowGoalUploaded,
			status: api.StageStatusCompleted,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			current := readyContinuationPlannerResult(t, now)
			current.Workflow.Revision = 11
			current.Media = &api.MediaArtifactSet{Status: api.StageStatusCompleted}
			current.Descriptions = &api.DescriptionSet{Status: api.StageStatusSkipped}
			current.DryRun = &api.UploadDryRunResult{
				Revision:   10,
				NoSeed:     true,
				TrackerIDs: []api.TrackerID{"ALPHA"},
				Reports:    []api.TrackerDryRunReport{{TrackerID: "ALPHA", Status: test.status}},
				Status:     test.status,
			}
			request := api.ContinueReleaseWorkflowRequest{
				Goal: test.goal,
				Intent: api.WorkflowIntent{
					NoSeed:           true,
					UploadTrackerIDs: []api.TrackerID{"ALPHA"},
				},
			}
			command, stage := planContinuationCommandWithReadiness(request, current, now, false, 11)
			if _, ok := command.(DryRunUploadsCommand); !ok || stage != "review-uploads" {
				t.Fatalf("stale review plan: stage=%q command=%#v", stage, command)
			}
			command, stage = planContinuationCommandWithReadiness(request, current, now, false, 10)
			if test.goal == api.WorkflowGoalUploaded {
				if _, ok := command.(ExecuteUploadsCommand); !ok || stage != "execute-uploads" {
					t.Fatalf("current upload review plan: stage=%q command=%#v", stage, command)
				}
			} else if command != nil || stage != "" {
				t.Fatalf("current dry-run plan: stage=%q command=%#v", stage, command)
			}
			request.Intent.NoSeed = false
			command, stage = planContinuationCommandWithReadiness(request, current, now, false, 10)
			if _, ok := command.(DryRunUploadsCommand); !ok || stage != "review-uploads" {
				t.Fatalf("mismatched review plan: stage=%q command=%#v", stage, command)
			}
		})
	}
}

func TestContinuationPlannerUploadsReadyLaneFromMixedDryRun(t *testing.T) {
	t.Parallel()

	for _, siblingStatus := range []api.StageStatus{api.StageStatusFailed, api.StageStatusBlocked} {
		t.Run(string(siblingStatus), func(t *testing.T) {
			status := api.StageStatusPartial
			if siblingStatus == api.StageStatusBlocked {
				status = api.StageStatusBlocked
			}
			now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
			current := readyContinuationPlannerResult(t, now)
			current.Selection.TrackerIDs = []api.TrackerID{"ALPHA", "BETA"}
			current.Projections.Projections = append(current.Projections.Projections, api.TrackerReleaseProjection{
				TrackerID:   "BETA",
				Readiness:   api.ReadinessStatusReady,
				DupeReady:   true,
				UploadReady: true,
			})
			current.Dupes.Results = append(current.Dupes.Results, api.TrackerDupeAssessment{
				TrackerID: "BETA",
				Status:    api.StageStatusCompleted,
				Decision:  api.DupeDecisionNoMatch,
			})
			current.Media = &api.MediaArtifactSet{Status: api.StageStatusCompleted}
			current.Descriptions = &api.DescriptionSet{Status: api.StageStatusSkipped}
			current.DryRun = &api.UploadDryRunResult{
				NoSeed:     true,
				TrackerIDs: []api.TrackerID{"ALPHA", "BETA"},
				Status:     status,
				Reports: []api.TrackerDryRunReport{
					{TrackerID: "ALPHA", Status: api.StageStatusCompleted},
					{TrackerID: "BETA", Status: siblingStatus},
				},
			}
			request := api.ContinueReleaseWorkflowRequest{
				Goal: api.WorkflowGoalUploaded,
				Intent: api.WorkflowIntent{
					NoSeed: true, UploadTrackerIDs: []api.TrackerID{"ALPHA", "BETA"},
				},
			}
			command, stage := planContinuationCommand(request, current, now)
			uploadCommand, ok := command.(ExecuteUploadsCommand)
			if !ok || stage != "execute-uploads" || !slices.Equal(uploadCommand.TrackerIDs, []api.TrackerID{"ALPHA"}) {
				t.Fatalf("partial dry run upload plan: stage=%q command=%#v", stage, command)
			}
			selected, err := validateUploadExecutionTrackerIDs([]api.UploadPlanTracker{
				{
					TrackerID: "ALPHA",
					Eligible:  true,
					Status:    api.StageStatusReady,
				},
				{TrackerID: "BETA", Status: siblingStatus},
			}, uploadCommand.TrackerIDs)
			if err != nil || !slices.Equal(selected, []api.TrackerID{"ALPHA"}) {
				t.Fatalf("partial dry run upload selection: selected=%v err=%v", selected, err)
			}

			request.Goal = api.WorkflowGoalDryRun
			command, stage = planContinuationCommand(request, current, now)
			if _, ok := command.(DryRunUploadsCommand); !ok || stage != "review-uploads" {
				t.Fatalf("explicit dry-run retry plan: stage=%q command=%#v", stage, command)
			}

			request.Goal = api.WorkflowGoalUploaded
			current.DryRun.Reports[0].Status = api.StageStatusFailed
			command, stage = planContinuationCommand(request, current, now)
			if _, ok := command.(DryRunUploadsCommand); !ok || stage != "review-uploads" {
				t.Fatalf("partial dry run without a ready lane: stage=%q command=%#v", stage, command)
			}
		})
	}
}

func TestContinuationPlannerAdvancesRunnableSiblingPastPendingDupe(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow-partial", Revision: 7},
		Release:  &api.ReleaseSnapshot{ID: "release-partial", Revision: 2},
		Selection: &api.TrackerSelection{
			TrackerIDs: []api.TrackerID{"ALPHA", "BETA"},
		},
		ProjectionInstructions: &api.TrackerProjectionInstructionSnapshot{Instructions: map[api.TrackerID]api.TrackerProjectionInstructions{}},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:               "projections-partial",
			Revision:         3,
			Status:           api.StageStatusReady,
			InputFingerprint: testFingerprint(t, "projection-partial"),
			Projections: []api.TrackerReleaseProjection{
				{
					TrackerID:   "ALPHA",
					Readiness:   api.ReadinessStatusReady,
					DupeReady:   true,
					UploadReady: true,
				},
				{
					TrackerID:   "BETA",
					Readiness:   api.ReadinessStatusReady,
					DupeReady:   true,
					UploadReady: true,
				},
			},
		},
		Preflight: &api.TrackerPreflightAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-partial", Revision: 3},
			Status:        api.StageStatusReady,
			ExpiresAt:     now.Add(time.Hour),
		},
		Dupes: &api.DupeAssessment{
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projections-partial", Revision: 3},
			Status:        api.StageStatusBlocked,
			ExpiresAt:     now.Add(time.Hour),
			Results: []api.TrackerDupeAssessment{
				{
					TrackerID: "ALPHA",
					Status:    api.StageStatusCompleted,
					Decision:  api.DupeDecisionNoMatch,
				},
				{
					TrackerID: "BETA",
					Status:    api.StageStatusBlocked,
					Decision:  api.DupeDecisionPending,
				},
			},
		},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-partial",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA", "BETA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media:                  &api.MediaCaptureInstructions{},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("partial-lane plan: stage=%q command=%#v", stage, command)
	}
	action := api.RequiredAction{TrackerID: "BETA"}
	if continuationActionBlocksAllLanes(current, action) {
		t.Fatal("pending BETA action blocked runnable ALPHA lane")
	}
	action.Kind = api.RequiredActionReviewDuplicates
	if !continuationActionBlocksAllLanesForMode(current, action, TrackerDecisionModePostDupeGate) {
		t.Fatal("gated duplicate review did not block all runnable lanes")
	}
	if continuationActionBlocksAllLanesForMode(current, action, TrackerDecisionModeWebUIControls) {
		t.Fatal("WebUI duplicate review blocked runnable sibling lane")
	}
	waivableFingerprint := testFingerprint(t, "planner-waivable-rule")
	ruleAction := api.RequiredAction{
		ID:        "authorize-beta-rules",
		Kind:      api.RequiredActionAuthorizeRules,
		TrackerID: "BETA",
		Status:    api.RequiredActionStatusPending,
	}
	current.Projections.Projections[1].WaivableRuleFingerprint = waivableFingerprint
	current.Projections.Projections[1].RequiredActions = []api.RequiredAction{ruleAction}
	if !continuationActionBlocksAllLanesForMode(current, ruleAction, TrackerDecisionModePostDupeGate) {
		t.Fatal("CLI tracker rule prompt did not retain its explicit gate")
	}
	if continuationActionBlocksAllLanesForMode(current, ruleAction, TrackerDecisionModeWebUIControls) {
		t.Fatal("WebUI tracker rule warning blocked runnable workflow lanes")
	}
	current.Projections.Projections = current.Projections.Projections[1:]
	if continuationActionBlocksAllLanesForMode(current, ruleAction, TrackerDecisionModeWebUIControls) {
		t.Fatal("WebUI tracker rule warning blocked its dupe-card workflow")
	}
}

func TestContinuationAcceptsTrackerEditsBeforeDuplicateReview(t *testing.T) {
	t.Parallel()

	for _, mode := range []TrackerDecisionMode{TrackerDecisionModePostDupeGate, TrackerDecisionModeWebUIControls} {
		t.Run(string(mode), func(t *testing.T) {
			current := readyContinuationPlannerResult(t, time.Now())
			current.Workflow.RequiredActions = []api.RequiredAction{{
				Kind:      api.RequiredActionReviewDuplicates,
				Status:    api.RequiredActionStatusPending,
				TrackerID: "ALPHA",
			}}
			current.Dupes.Status = api.StageStatusBlocked
			current.Dupes.Results[0].Status = api.StageStatusBlocked
			current.Dupes.Results[0].Decision = api.DupeDecisionPending
			request := api.ContinueReleaseWorkflowRequest{
				Goal: api.WorkflowGoalTrackersAssessed,
				Intent: api.WorkflowIntent{
					TrackerIDs: []api.TrackerID{"ALPHA"},
					ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{
						"ALPHA": {Questionnaire: map[string]*string{"upload_intent": new("yes")}},
					},
				},
			}
			module := &Module{}
			_, handled, err := module.resolveContinuationAnswer(t.Context(), testOwnerID, request, current, mode)
			if err != nil || handled {
				t.Fatalf("duplicate review blocked tracker edits: handled=%t err=%v", handled, err)
			}
			command, stage := planContinuationCommand(request, current, time.Now())
			if _, ok := command.(ProjectTrackersCommand); !ok || stage != "project-trackers" {
				t.Fatalf("tracker edits were not planned: stage=%q command=%#v", stage, command)
			}
			if current.Dupes.Results[0].Decision != api.DupeDecisionPending {
				t.Fatal("editing tracker inputs resolved duplicate review")
			}

			current.ProjectionInstructions.Instructions = request.Intent.ProjectionInstructions
			request.Goal = api.WorkflowGoalMediaReady
			_, handled, err = module.resolveContinuationAnswer(t.Context(), testOwnerID, request, current, mode)
			if err != nil || !handled {
				t.Fatalf("unchanged answers bypassed duplicate review: handled=%t err=%v", handled, err)
			}
		})
	}
}

func TestContinuationPlannerPreservesAuthBlockedLaneWhileCheckingReadySibling(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Selection.TrackerIDs = []api.TrackerID{"ALPHA", "BETA"}
	current.Projections.Projections = append(current.Projections.Projections, api.TrackerReleaseProjection{
		TrackerID:   "BETA",
		Readiness:   api.ReadinessStatusBlocked,
		DupeReady:   false,
		UploadReady: false,
	})
	current.Preflight.Status = api.StageStatusReady
	current.Preflight.Results = []api.TrackerPreflightResult{
		{
			TrackerID: "ALPHA",
			State:     api.TrackerPreflightStateReady,
		},
		{
			TrackerID: "BETA",
			State:     api.TrackerPreflightStateRetryable,
			Failures: []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:     api.OperationFailureTrackerAuthRequired,
					Recovery: api.OperationRecoveryAuthenticateTrackers,
				},
			}},
		},
	}
	current.Dupes = nil
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-auth-blocked-sibling",
		Goal:           api.WorkflowGoalUploaded,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA", "BETA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
	}

	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CheckDuplicatesCommand); !ok || stage != "check-duplicates" {
		t.Fatalf("mixed auth plan: stage=%q command=%#v", stage, command)
	}
	if !slices.Equal(current.Selection.TrackerIDs, []api.TrackerID{"ALPHA", "BETA"}) {
		t.Fatalf("selection changed: %v", current.Selection.TrackerIDs)
	}
}

func TestContinuationPlannerStopsWhenEveryTrackerIsAuthBlocked(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Projections.Status = api.StageStatusFailed
	current.Projections.Projections[0].Readiness = api.ReadinessStatusBlocked
	current.Projections.Projections[0].DupeReady = false
	current.Projections.Projections[0].UploadReady = false
	current.Preflight.Status = api.StageStatusFailed
	current.Preflight.Results = []api.TrackerPreflightResult{{
		TrackerID: "ALPHA",
		State:     api.TrackerPreflightStateRetryable,
		Failures: []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:     api.OperationFailureTrackerAuthRequired,
				Recovery: api.OperationRecoveryAuthenticateTrackers,
			},
		}},
	}}
	current.Dupes = nil
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-all-auth-blocked",
		Goal:           api.WorkflowGoalUploaded,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
		},
	}

	command, stage := planContinuationCommand(request, current, now)
	if command != nil || stage != "no-eligible-trackers" {
		t.Fatalf("all auth blocked plan: stage=%q command=%#v", stage, command)
	}
}

func TestDuplicateReviewBlocksWhenOtherLaneNeedsPreflightAction(t *testing.T) {
	t.Parallel()

	current := CommandResult{
		Projections: &api.TrackerReleaseProjectionSet{
			Projections: []api.TrackerReleaseProjection{
				{
					TrackerID:   "ALPHA",
					Readiness:   api.ReadinessStatusReady,
					DupeReady:   true,
					UploadReady: true,
				},
				{
					TrackerID:   "BETA",
					Readiness:   api.ReadinessStatusBlocked,
					DupeReady:   false,
					UploadReady: false,
				},
			},
		},
		Preflight: &api.TrackerPreflightAssessment{
			Results: []api.TrackerPreflightResult{
				{
					TrackerID: "ALPHA",
					State:     api.TrackerPreflightStateReady,
				},
				{
					TrackerID: "BETA",
					State:     api.TrackerPreflightStateActionRequired,
					RequiredActions: []api.RequiredAction{{
						Kind: legacyTrackerAuthActionKind,
					}},
				},
			},
		},
		Dupes: &api.DupeAssessment{
			Results: []api.TrackerDupeAssessment{
				{
					TrackerID: "ALPHA",
					Status:    api.StageStatusCompleted,
					Decision:  api.DupeDecisionAccepted,
				},
				{
					TrackerID: "BETA",
					Status:    api.StageStatusSkipped,
					Decision:  api.DupeDecisionSkipped,
				},
			},
		},
	}
	action := api.RequiredAction{
		Kind:      api.RequiredActionReviewDuplicates,
		TrackerID: "ALPHA",
	}
	if !continuationActionBlocksAllLanes(current, action) {
		t.Fatal("duplicate review did not block when every sibling lane was unavailable")
	}
	if dupesAllowContinuation(current.Projections, current.Dupes) {
		t.Fatal("blocked projection's skipped duplicate result allowed continuation")
	}
}

func TestContinuationPlannerRecapturesFailedMenuMediaWithoutExactOutcome(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Media = &api.MediaArtifactSet{
		ID:       "media-failed",
		Revision: 8,
		Status:   api.StageStatusFailed,
		Artifacts: []api.MediaArtifact{{
			ID:       "menu-retained",
			Kind:     api.MediaArtifactDVDMenu,
			Selected: true,
		}},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-failed-media",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				Purpose:         api.ScreenshotPurposeMenu,
				CaptureDVDMenus: true,
			},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("failed retained media plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationMenuFallbackRequiresPriorAutomaticCapture(t *testing.T) {
	t.Parallel()

	current := readyContinuationPlannerResult(t, time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC))
	current.Media = &api.MediaArtifactSet{
		Status: api.StageStatusCompleted,
		Artifacts: []api.MediaArtifact{{
			ID:       "menu-retained",
			Kind:     api.MediaArtifactDVDMenu,
			Selected: true,
			Source:   api.ScreenshotSelectionSourceDVDMenu,
		}},
	}
	desired := &api.MediaCaptureInstructions{
		Purpose:         api.ScreenshotPurposeMenu,
		CaptureDVDMenus: true,
		MaxDVDMenuItems: 6,
	}
	if !continuationMediaCaptureSatisfied(current, desired) {
		t.Fatal("completed automatic menu capture was not retained below its cap")
	}
	request := api.ContinueReleaseWorkflowRequest{
		Goal:   api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{Media: desired},
	}
	if !continuationGoalReached(current, request) {
		t.Fatal("completed automatic menu capture did not satisfy media goal")
	}

	current.Media.Artifacts[0].Source = api.ScreenshotSelectionSourceMenu
	if continuationMediaCaptureSatisfied(current, desired) {
		t.Fatal("manual menu incorrectly satisfied automatic menu capture intent")
	}
	if continuationGoalReached(current, request) {
		t.Fatal("manual menu incorrectly satisfied automatic menu capture goal")
	}
}

func TestContinuationPlannerRecapturesRequestedMediaAfterArtifactsDeleted(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Projections.ReleaseRef = api.ReleaseRef{SourcePath: "C:\\releases\\Example.Release.2026.1080p-GRP", Generation: 1}
	current.Media = &api.MediaArtifactSet{
		ID:                      "media-deleted",
		Revision:                8,
		Status:                  api.StageStatusBlocked,
		CaptureFingerprint:      testFingerprint(t, "deleted-media"),
		RequirementsFingerprint: testFingerprint(t, "media-requirements"),
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-recapture-media",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				ScreenshotCount: 1,
				Purpose:         api.ScreenshotPurposeFinal,
			},
		},
	}
	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("deleted media recapture plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationPlannerCapturesEachNewExplicitScreenshotIndex(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Media = &api.MediaArtifactSet{
		Status: api.StageStatusBlocked,
		Artifacts: []api.MediaArtifact{{
			ID:       "screen-3",
			Kind:     api.MediaArtifactScreenshot,
			Index:    3,
			Selected: true,
		}},
		RequiredActions: []api.RequiredAction{{
			ID:     "media-required",
			Kind:   api.RequiredActionProvideTrackerInput,
			Status: api.RequiredActionStatusPending,
		}},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-capture-explicit",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				Purpose: api.ScreenshotPurposeFinal,
				Selections: []api.ScreenshotSelection{{
					Index: 4,
				}},
			},
		},
	}

	command, stage := planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("new explicit screenshot plan: stage=%q command=%#v", stage, command)
	}

	request.Intent.Media.Selections[0].Index = 3
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "capture-media" {
		t.Fatalf("retained explicit screenshot plan: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationIgnoresPackCaptureForDuplicateExcludedTracker(t *testing.T) {
	current := readyContinuationPlannerResult(t, time.Now())
	current.Projections.Projections = append(current.Projections.Projections, api.TrackerReleaseProjection{
		TrackerID:   "PACK",
		Readiness:   api.ReadinessStatusReady,
		UploadReady: true,
		DupeReady:   true,
		Artifacts:   api.TrackerArtifactRequirements{PackScreenshots: &api.PackScreenshotRequirement{MemberIDs: []string{"member-a", "member-b"}, CountPerMember: 2}},
	})
	current.Dupes.Results = append(current.Dupes.Results, api.TrackerDupeAssessment{
		TrackerID: "PACK",
		Status:    api.StageStatusCompleted,
		Decision:  api.DupeDecisionAccepted,
	})
	current.Media = &api.MediaArtifactSet{
		Status: api.StageStatusCompleted,
		Artifacts: []api.MediaArtifact{{
			ID:       "ordinary",
			Kind:     api.MediaArtifactScreenshot,
			Selected: true,
			Index:    3,
		}},
	}
	explicit := &api.MediaCaptureInstructions{Purpose: api.ScreenshotPurposeFinal, Selections: []api.ScreenshotSelection{{Index: 3}}}
	if !continuationMediaCaptureSatisfied(current, explicit) {
		t.Fatal("duplicate-excluded pack tracker caused ordinary capture to repeat")
	}
	current.Dupes.Results[1].Decision = api.DupeDecisionNoMatch
	if continuationMediaCaptureSatisfied(current, explicit) {
		t.Fatal("eligible pack tracker was not checked for missing pack media")
	}
}

func TestContinuationPlannerImportsSavedImagesWithExistingMedia(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Media = &api.MediaArtifactSet{
		Status: api.StageStatusBlocked,
		Artifacts: []api.MediaArtifact{{
			ID:       "previous-screen",
			Kind:     api.MediaArtifactScreenshot,
			Index:    3,
			Selected: true,
		}},
	}
	request := api.ContinueReleaseWorkflowRequest{
		IdempotencyKey: "continue-import-saved",
		Goal:           api.WorkflowGoalMediaReady,
		Intent: api.WorkflowIntent{
			TrackerIDs:             []api.TrackerID{"ALPHA"},
			ProjectionInstructions: map[api.TrackerID]api.TrackerProjectionInstructions{},
			Media: &api.MediaCaptureInstructions{
				Purpose:          api.ScreenshotPurposeFinal,
				Selections:       []api.ScreenshotSelection{},
				SavedImagePlanID: "plan-first",
			},
		},
	}
	// Persisted workflow requests omit empty selection slices. Import authority
	// must survive that wire round trip instead of becoming automatic capture.
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	request = api.ContinueReleaseWorkflowRequest{}
	if err := json.Unmarshal(encoded, &request); err != nil {
		t.Fatal(err)
	}
	for _, status := range []api.StageStatus{api.StageStatusBlocked, api.StageStatusCompleted} {
		current.Media.Status = status
		command, stage := planContinuationCommand(request, current, now)
		if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
			t.Fatalf("%s existing media skipped saved image import: stage=%q command=%#v", status, stage, command)
		}
	}
	current.Media.Artifacts = append(current.Media.Artifacts, api.MediaArtifact{
		ID:       "saved-screen",
		Kind:     api.MediaArtifactScreenshot,
		Index:    0,
		Selected: true,
		Source:   "tracker",
	})
	current.Media.RequirementsFingerprint = testFingerprint(t, "saved-media-requirements")
	fingerprintInput := struct {
		Release      api.ReleaseRef
		ProjectionID api.TrackerReleaseProjectionSetID
		Revision     api.WorkflowRevision
		Instructions api.MediaCaptureInstructions
		Requirements api.WorkflowFingerprint
	}{
		Release:      current.Projections.ReleaseRef,
		ProjectionID: current.Projections.ID,
		Revision:     current.Projections.Revision,
		Instructions: *request.Intent.Media,
		Requirements: current.Media.RequirementsFingerprint,
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(fingerprintInput)
	if err != nil {
		t.Fatal(err)
	}
	current.Media.CaptureFingerprint = fingerprint
	current.Media.SavedImagePlanID = request.Intent.Media.SavedImagePlanID
	if !continuationGoalReached(current, request) {
		t.Fatal("imported saved image did not satisfy media goal")
	}
	command, stage := planContinuationCommand(request, current, now)
	if command != nil || stage != "" {
		t.Fatalf("completed saved image import planned another command: stage=%q command=%#v", stage, command)
	}
	current.Media.CaptureFingerprint = testFingerprint(t, "media-after-hosting")
	if !continuationGoalReached(current, request) {
		t.Fatal("image hosting made completed saved image import pending")
	}
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "" {
		t.Fatalf("hosted saved image import planned another capture: stage=%q command=%#v", stage, command)
	}
	current.Media.Status = api.StageStatusBlocked
	command, stage = planContinuationCommand(request, current, now)
	if continuationGoalReached(current, request) || command != nil || stage != "capture-media" {
		t.Fatalf("partial adoption did not stop for missing media: stage=%q command=%#v", stage, command)
	}
	request.Intent.Media.CaptureDVDMenus = true
	request.Intent.Media.MaxDVDMenuItems = 6
	for _, status := range []api.StageStatus{api.StageStatusBlocked, api.StageStatusCompleted} {
		current.Media.Status = status
		command, stage = planContinuationCommand(request, current, now)
		if capture, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" ||
			!capture.Instructions.CaptureDVDMenus || capture.Instructions.MaxDVDMenuItems != 6 {
			t.Fatalf("%s saved image import skipped requested menus: stage=%q command=%#v", status, stage, command)
		}
	}
	current.Media.Status = api.StageStatusBlocked
	fingerprintInput.Instructions = *request.Intent.Media
	current.Media.CaptureFingerprint, err = api.CanonicalWorkflowFingerprint(fingerprintInput)
	if err != nil {
		t.Fatal(err)
	}
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "capture-media" || continuationGoalReached(current, request) {
		t.Fatalf("exact menu attempt repeated or made partial media ready: stage=%q command=%#v", stage, command)
	}
	current.Media.CaptureFingerprint = testFingerprint(t, "media-after-hosting")
	current.Media.Artifacts = append(current.Media.Artifacts, api.MediaArtifact{
		ID:       "automatic-menu",
		Kind:     api.MediaArtifactDVDMenu,
		Selected: true,
		Source:   api.ScreenshotSelectionSourceDVDMenu,
	})
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "capture-media" {
		t.Fatalf("retained automatic menu was recaptured: stage=%q command=%#v", stage, command)
	}
	menu := &current.Media.Artifacts[len(current.Media.Artifacts)-1]
	for _, fallback := range []struct {
		source   string
		selected bool
	}{{"manual", true}, {api.ScreenshotSelectionSourceDVDMenu, false}} {
		menu.Source, menu.Selected = fallback.source, fallback.selected
		command, stage = planContinuationCommand(request, current, now)
		if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
			t.Fatalf("invalid menu fallback skipped capture: stage=%q command=%#v", stage, command)
		}
	}
	current.Media.Artifacts = current.Media.Artifacts[:len(current.Media.Artifacts)-1]
	request.Intent.Media.CaptureDVDMenus = false
	request.Intent.Media.MaxDVDMenuItems = 0
	for index := range current.Media.Artifacts {
		current.Media.Artifacts[index].Selected = false
	}
	if continuationGoalReached(current, request) {
		t.Fatal("unselected imported images satisfied media readiness")
	}
	command, stage = planContinuationCommand(request, current, now)
	if command != nil || stage != "capture-media" {
		t.Fatalf("unselected saved images planned another capture: stage=%q command=%#v", stage, command)
	}
	current.Media.Status = api.StageStatusFailed
	command, stage = planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("failed import did not retain its retry: stage=%q command=%#v", stage, command)
	}
	current.Media.Status = api.StageStatusCompleted
	originalArtifacts := current.Media.Artifacts
	current.Media.Artifacts = []api.MediaArtifact{
		{
			ID:       "local-screen",
			Kind:     api.MediaArtifactScreenshot,
			Selected: true,
			Source:   "final",
		},
		{
			ID:       "saved-link",
			Kind:     api.MediaArtifactHostedImage,
			Selected: true,
			Source:   "local-screen",
		},
	}
	if !continuationGoalReached(current, request) {
		t.Fatal("saved link attached to local screenshot did not satisfy media goal")
	}
	current.Media.Artifacts = current.Media.Artifacts[:1]
	if continuationGoalReached(current, request) {
		t.Fatal("local screenshot without saved hosted link satisfied import")
	}
	current.Media.Artifacts = originalArtifacts
	request.Intent.Media.SavedImagePlanID = "plan-with-new-image"
	command, stage = planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("new saved-image plan was skipped: stage=%q command=%#v", stage, command)
	}
	request.Intent.Media.Selections = []api.ScreenshotSelection{{Index: 0, TimestampSeconds: 60}}
	request.Intent.Media.SavedImagePlanID = ""
	command, stage = planContinuationCommand(request, current, now)
	if _, ok := command.(CaptureMediaCommand); !ok || stage != "capture-media" {
		t.Fatalf("imported image index blocked selected frame capture: stage=%q command=%#v", stage, command)
	}
}

func TestContinuationMediaIntentCanResolveItsPendingGlobalAction(t *testing.T) {
	t.Parallel()

	action := api.RequiredAction{
		ID:     "action-media",
		Kind:   api.RequiredActionProvideTrackerInput,
		Status: api.RequiredActionStatusPending,
	}
	current := CommandResult{
		Media: &api.MediaArtifactSet{RequiredActions: []api.RequiredAction{action}},
	}
	intent := api.WorkflowIntent{
		Media: &api.MediaCaptureInstructions{
			ScreenshotCount: 1,
			Purpose:         api.ScreenshotPurposeFinal,
		},
	}

	if !continuationIntentResolvesAction(intent, current, action) {
		t.Fatal("exact media intent did not resolve its pending media action")
	}
	unrelated := action
	unrelated.ID = "action-tracker"
	if continuationIntentResolvesAction(intent, current, unrelated) {
		t.Fatal("media intent resolved an unrelated global tracker action")
	}
}

func TestStrictUnattendedSkipsTrackerReleaseNameConfirmation(t *testing.T) {
	t.Parallel()

	action := api.RequiredAction{
		Kind:      api.RequiredActionProvideTrackerInput,
		TrackerID: "AR",
	}
	if !continuationUnattendedSkipsTrackerAction(api.WorkflowIntent{
		Interaction: api.InteractionModeUnattended,
	}, action) {
		t.Fatal("strict unattended mode did not skip tracker-scoped release-name confirmation")
	}
	if continuationUnattendedSkipsTrackerAction(api.WorkflowIntent{
		Interaction: api.InteractionModeUnattendedConfirm,
	}, action) {
		t.Fatal("unattended-confirm mode skipped interactive release-name confirmation")
	}
}

func TestContinuationSeparatesExplicitDryRunFromLiveReview(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.July, 23, 1, 2, 3, 0, time.UTC)
	current := readyContinuationPlannerResult(t, now)
	current.Media = &api.MediaArtifactSet{Status: api.StageStatusCompleted}
	current.Descriptions = &api.DescriptionSet{Status: api.StageStatusSkipped}

	for _, goal := range []api.WorkflowGoal{api.WorkflowGoalDryRun, api.WorkflowGoalUploadReviewed, api.WorkflowGoalUploaded} {
		t.Run(string(goal), func(t *testing.T) {
			var request api.ContinueReleaseWorkflowRequest
			// This is the normal-mode request sent by the WebUI, not CLI debug mode.
			if err := json.Unmarshal([]byte(`{"goal":"`+string(goal)+`","intent":{"noSeed":false}}`), &request); err != nil {
				t.Fatal(err)
			}
			command, stage := planContinuationCommand(request, current, now)
			dryRun, ok := command.(DryRunUploadsCommand)
			if !ok || stage != "review-uploads" || dryRun.NoSeed || dryRun.ReviewOnly != (goal != api.WorkflowGoalDryRun) {
				t.Fatalf("request planned stage=%q command=%#v", stage, command)
			}
		})
	}
	current.DryRun = &api.UploadDryRunResult{Status: api.StageStatusCompleted, TrackerIDs: []api.TrackerID{"ALPHA"}}
	request := api.ContinueReleaseWorkflowRequest{Goal: api.WorkflowGoalDryRun}
	if continuationGoalReached(current, request) {
		t.Fatal("live review incorrectly satisfied explicit client-injection request")
	}
	command, _ := planContinuationCommand(request, current, now)
	if dryRun, ok := command.(DryRunUploadsCommand); !ok || dryRun.ReviewOnly {
		t.Fatalf("explicit dry run after review = %#v", command)
	}
	current.DryRun.ClientInjectionRequested = true
	if !continuationGoalReached(current, request) {
		t.Fatal("completed explicit dry run was not reusable")
	}
	command, stage := planContinuationCommand(request, current, now)
	if command != nil || stage != "" {
		t.Fatalf("completed dry run repeated side effects: %q %#v", stage, command)
	}
}

func TestContinueReportsOnlyItsAcceptedForcedPreparationOperation(t *testing.T) {
	t.Parallel()
	base := testPreparer()
	release := make(chan struct{})
	started := make(chan struct{})
	preparer := base
	preparer.PrepareFunc = func(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
		if input.Controls.BlurayDetails != nil {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return api.PrepareResult{}, ctx.Err()
			}
		}
		return base.Prepare(ctx, input)
	}
	module, _ := newTestModule(t, preparer)
	t.Cleanup(func() { close(release) })
	input := api.PrepareInput{SourcePath: filepath.Join(t.TempDir(), "Example.Release.2026")}
	created := executeCommand(t, module, CreateWorkflowCommand{SourcePath: input.SourcePath, IdempotencyKey: "create-candidate"})
	prepared := executeCommand(t, module, PrepareReleaseCommand{
		WorkflowID:       created.Workflow.ID,
		ExpectedRevision: created.Workflow.Revision,
		Input:            input,
		IdempotencyKey:   "prepare-candidate",
	})
	input.Force = true
	input.Controls.BlurayDetails = &api.BlurayDetailRequest{All: true}
	request := api.ContinueReleaseWorkflowRequest{
		Authority:      &api.WorkflowAuthority{WorkflowID: prepared.Workflow.ID, ExpectedRevision: prepared.Workflow.Revision},
		Goal:           api.WorkflowGoalInputReady,
		Intent:         api.WorkflowIntent{Preparation: &input},
		IdempotencyKey: "candidate-inspection",
	}
	accepted, err := module.Continue(t.Context(), testOwnerID, request)
	if err != nil {
		t.Fatal(err)
	}
	if accepted.Operation == nil || accepted.PreparationOperationID == "" || accepted.PreparationOperationID != accepted.Operation.ID {
		t.Fatalf("candidate command did not identify its accepted preparation: %#v", accepted.Operation)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("candidate preparation did not start")
	}
	request.IdempotencyKey = "another-tab"
	busy, err := module.Continue(t.Context(), testOwnerID, request)
	if err != nil {
		t.Fatal(err)
	}
	if busy.Operation == nil || busy.Operation.ID != accepted.Operation.ID || busy.PreparationOperationID != "" {
		t.Fatal("busy continuation claimed another command's preparation")
	}
	passive, err := module.Current(t.Context(), testOwnerID, prepared.Workflow.ID)
	if err != nil {
		t.Fatal(err)
	}
	if passive.PreparationOperationID != "" {
		t.Fatal("passive projection claimed operation ownership")
	}
}
