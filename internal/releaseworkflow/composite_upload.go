// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/comparisons"
	"github.com/autobrr/upbrr/internal/logging"

	"github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	compositeUploadSessionVersion  = 2
	compositeUploadTransitionLimit = 64
	deprecatedAuthFeedbackMessage  = "Tracker authentication must be resolved outside the upload workflow. Start a fresh attempt."
)

type compositeUploadSession struct {
	ComparisonSelection *api.HDRComparisonSelection `json:"comparisonSelection,omitempty"`
	Version             int                         `json:"version"`
	RequestFingerprint  api.WorkflowFingerprint     `json:"requestFingerprint"`
	// StartedRevision separates a new upload attempt from retained preflight history.
	StartedRevision                   api.WorkflowRevision                        `json:"startedRevision,omitempty"`
	Intent                            api.WorkflowIntent                          `json:"intent"`
	Goal                              api.WorkflowGoal                            `json:"goal"`
	Confirm                           bool                                        `json:"confirm"`
	PreparedRelease                   api.ReleaseWorkflowPreparedReleaseMode      `json:"preparedRelease,omitempty"`
	DuplicateDisposition              api.ReleaseWorkflowDuplicateDisposition     `json:"duplicateDisposition"`
	RemoveTrackers                    []api.TrackerID                             `json:"removeTrackers,omitempty"`
	DefaultProjection                 *api.ReleaseWorkflowUploadTrackerProjection `json:"defaultProjection,omitempty"`
	RequestedScreenshotCount          *int                                        `json:"requestedScreenshotCount,omitempty"`
	RequestedScreenshotCountIsDefault bool                                        `json:"requestedScreenshotCountIsDefault,omitempty"`
	ManualMedia                       compositeUploadManualMedia                  `json:"manualMedia,omitempty"`
	ActiveOperationID                 api.WorkflowOperationID                     `json:"activeOperationId,omitempty"`
	LastOperationID                   api.WorkflowOperationID                     `json:"lastOperationId,omitempty"`
	LastCommittedRevision             api.WorkflowRevision                        `json:"lastCommittedRevision"`
	Cursor                            string                                      `json:"cursor,omitempty"`
	ApprovedDryRun                    *api.UploadDryRunResultRef                  `json:"approvedDryRun,omitempty"`
	ApprovedFingerprint               api.WorkflowFingerprint                     `json:"approvedFingerprint,omitempty"`
	ApprovedTrackerIDs                []api.TrackerID                             `json:"approvedTrackerIds,omitempty"`
	FeedbackSequence                  uint64                                      `json:"feedbackSequence,omitempty"`
	FeedbackReceipts                  map[string]compositeUploadFeedbackReceipt   `json:"feedbackReceipts,omitempty"`
	TerminalReason                    string                                      `json:"terminalReason,omitempty"`
	// DuplicateAllowUpload retains request-level policy across evidence refreshes.
	DuplicateAllowUpload []api.TrackerID `json:"duplicateAllowUpload,omitempty"`
}

type compositeUploadManualMedia struct {
	Attachments           []api.MediaAttachment       `json:"attachments,omitempty"`
	Attached              bool                        `json:"attached,omitempty"`
	Comparisons           *api.ComparisonInstructions `json:"comparisons,omitempty"`
	ComparisonsConfigured bool                        `json:"comparisonsConfigured,omitempty"`
}

type compositeUploadFeedbackReceipt struct {
	Fingerprint api.WorkflowFingerprint `json:"fingerprint"`
	Revision    api.WorkflowRevision    `json:"revision"`
	Sequence    uint64                  `json:"sequence"`
}

type compositeUploadMediaInputsContextKey struct{}

// CompositeUploadMediaInputs contains adapter-resolved local image bytes.
// Values live only in the request context until they are staged in the private vault.
type CompositeUploadMediaInputs struct {
	Comparisons []StagedMediaContent
	DVDMenus    []StagedMediaContent
}

// WithCompositeUploadMediaInputs supplies private adapter-resolved media to StartUpload.
func WithCompositeUploadMediaInputs(ctx context.Context, inputs CompositeUploadMediaInputs) context.Context {
	return context.WithValue(ctx, compositeUploadMediaInputsContextKey{}, inputs)
}

func compositeUploadMediaInputsFromContext(ctx context.Context) CompositeUploadMediaInputs {
	inputs, _ := ctx.Value(compositeUploadMediaInputsContextKey{}).(CompositeUploadMediaInputs)
	return inputs
}

// CompositeUploadCommand resumes retained workflow intent from its durable
// checkpoint and drives it to the upload or debug goal.
type CompositeUploadCommand struct {
	WorkflowID          api.WorkflowID
	ExpectedRevision    api.WorkflowRevision
	SessionFingerprint  api.WorkflowFingerprint
	Goal                api.WorkflowGoal
	IdempotencyKey      string
	PreparationDecision *applyCompositeUploadFeedbackCommand `json:",omitempty"`
}

func (CompositeUploadCommand) commandName() string { return "composite_upload" }
func (CompositeUploadCommand) userIntent()         {}
func (c CompositeUploadCommand) operationKind() api.OperationKind {
	if c.Goal == api.WorkflowGoalDryRun {
		return api.OperationKindUploadDryRun
	}
	if c.Goal == api.WorkflowGoalUploaded {
		return api.OperationKindUploadExecute
	}
	return api.OperationKindUnknown
}
func (c CompositeUploadCommand) commandFingerprint() (api.WorkflowFingerprint, error) {
	return canonicalCommandFingerprint(struct {
		SessionFingerprint  api.WorkflowFingerprint
		Goal                api.WorkflowGoal
		PreparationDecision *applyCompositeUploadFeedbackCommand `json:",omitempty"`
	}{
		SessionFingerprint:  c.SessionFingerprint,
		Goal:                c.Goal,
		PreparationDecision: c.PreparationDecision,
	})
}

type applyCompositeUploadFeedbackCommand struct {
	WorkflowID       api.WorkflowID
	ExpectedRevision api.WorkflowRevision
	ActionID         api.RequiredActionID
	Response         compositeUploadFeedbackResponse
	IdempotencyKey   string
}

func (applyCompositeUploadFeedbackCommand) commandName() string {
	return "apply_composite_upload_feedback"
}
func (c applyCompositeUploadFeedbackCommand) commandFingerprint() (api.WorkflowFingerprint, error) {
	return canonicalCommandFingerprint(struct {
		ActionID api.RequiredActionID
		Response compositeUploadFeedbackResponse
	}{
		ActionID: c.ActionID,
		Response: c.Response,
	})
}

type compositeUploadFeedbackResponse struct {
	Kind                api.ReleaseWorkflowUploadFeedbackKind
	SelectedValues      []string
	Confirmed           bool
	UseAll              bool
	TrackerID           api.TrackerID
	Projection          *api.ReleaseWorkflowUploadTrackerProjection
	Questionnaire       map[string]*string
	DuplicateDecision   api.DupeDecision
	TrackerIDs          []api.TrackerID
	Facts               *api.ReleaseWorkflowUploadFacts
	Preparation         *api.ReleaseWorkflowUploadPreparation
	Reconciliation      string
	ExpectedFingerprint api.WorkflowFingerprint
}

// StartUpload validates and normalizes one owner-scoped request, idempotently
// creates its workflow, stages private media, and starts the durable composite
// operation unless the same request is already active or terminal.
func (m *Module) StartUpload(
	ctx context.Context,
	ownerID string,
	request api.CreateReleaseWorkflowUploadRequest,
) (CommandResult, error) {
	if m.liveTest != nil && request.Execution.Mode != api.ReleaseWorkflowUploadModeDebug {
		logging.FromContext(ctx, m.logger).Warnf("workflow: operation=upload_execute state=blocked reason=live_test")
		return CommandResult{}, fmt.Errorf("live-test composite upload: %w", m.liveTest.RejectRequest(api.OperationKindUploadExecute))
	}
	return m.startUpload(ctx, ownerID, request, false)
}

// StartLiveTestUpload drives the requested execution mode to a dry-run. Its
// effective goal and no-seed policy are bound into the durable session receipt.
// It requires a live-test policy and never permits tracker or client writes.
func (m *Module) StartLiveTestUpload(
	ctx context.Context,
	ownerID string,
	request api.CreateReleaseWorkflowUploadRequest,
) (CommandResult, error) {
	if m.liveTest == nil {
		return CommandResult{}, errors.New("release workflow: live-test policy is required")
	}
	return m.startUpload(ctx, ownerID, request, true)
}

func (m *Module) startUpload(
	ctx context.Context,
	ownerID string,
	request api.CreateReleaseWorkflowUploadRequest,
	liveTestDryRun bool,
) (CommandResult, error) {
	if err := request.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow start upload: %w", err)
	}
	session, instructions, err := normalizeCompositeUploadRequest(request)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow normalize upload: %w", err)
	}
	ctx, err = m.withRunLogLevel(ctx, descriptionRunLogLevel(session.Intent.Descriptions))
	if err != nil {
		return CommandResult{}, err
	}
	if m.liveTest != nil {
		session.Intent.NoSeed = true
		if liveTestDryRun {
			session.Goal = api.WorkflowGoalDryRun
		}
		session.RequestFingerprint, err = api.CanonicalWorkflowFingerprint(struct {
			Request api.WorkflowFingerprint
			RunID   string
			Goal    api.WorkflowGoal
		}{
			Request: session.RequestFingerprint,
			RunID:   m.liveTest.RunID(),
			Goal:    session.Goal,
		})
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow live-test fingerprint: %w", err)
		}
	}
	var created CommandResult
	openedFresh := false
	switch {
	case request.Authority != nil:
		ctx, err = m.activeMutationContext(ctx, ownerID, request.Authority.WorkflowID)
		if err != nil {
			return CommandResult{}, err
		}
		created, openedFresh, err = m.adoptCompositeInput(ctx, ownerID, *request.Authority, session)
	case m.activeInputs != nil:
		if session.Intent.Preparation == nil {
			return CommandResult{}, api.ErrPreparationSourceRequired
		}
		slot, loadErr := m.ActiveInput(ctx, ownerID)
		if loadErr != nil {
			return CommandResult{}, loadErr
		}
		input, prepareErr := m.PreparationForInputOpen(ctx, slot, *session.Intent.Preparation)
		if prepareErr != nil {
			return CommandResult{}, prepareErr
		}
		session.Intent.Preparation = &input
		opened, openErr := m.OpenInput(ctx, ownerID, OpenInputRequest{
			ExpectedRevision:    slot.Revision,
			Input:               *session.Intent.Preparation,
			IdempotencyKey:      request.IdempotencyKey,
			TrackerDecisionMode: TrackerDecisionModePostDupeGate,
			Composite:           session,
			RequestFingerprint:  session.RequestFingerprint,
		})
		if openErr != nil {
			return CommandResult{}, openErr
		}
		openedFresh = opened.Revision != slot.Revision
		ctx, err = m.activeMutationContext(ctx, ownerID, opened.WorkflowID)
		if err != nil {
			return CommandResult{}, err
		}
		created, err = m.Current(ctx, ownerID, opened.WorkflowID)
	default:
		created, err = m.Execute(ctx, ownerID, CreateWorkflowCommand{
			Instructions:        instructions,
			IdempotencyKey:      request.IdempotencyKey,
			RequestFingerprint:  session.RequestFingerprint,
			TrackerDecisionMode: TrackerDecisionModePostDupeGate,
			Composite:           session,
		})
	}
	if err != nil {
		return CommandResult{}, err
	}
	current, err := m.Current(ctx, ownerID, created.Workflow.ID)
	if err != nil {
		return CommandResult{}, err
	}
	if current.Operation != nil && current.Operation.Command == (CompositeUploadCommand{}).commandName() &&
		(!openedFresh || current.Operation.CompletedAt == nil) {
		return current, nil
	}
	if current.Workflow.Status == api.WorkflowStatusCompleted || current.UploadResult != nil ||
		(session.Goal == api.WorkflowGoalDryRun &&
			dryRunGoalSatisfied(current.DryRun, session.Goal, session.Intent.NoSeed, session.Intent.UploadTrackerIDs)) {
		return current, nil
	}
	if err := m.ensureCompositeUploadMediaInputs(
		ctx,
		ownerID,
		current.Workflow.ID,
		current.Workflow.Revision,
		request,
		compositeUploadMediaInputsFromContext(ctx),
	); err != nil {
		return CommandResult{}, err
	}
	current, err = m.Current(ctx, ownerID, created.Workflow.ID)
	if err != nil {
		return CommandResult{}, err
	}
	operation, err := m.Start(ctx, ownerID, CompositeUploadCommand{
		WorkflowID:         current.Workflow.ID,
		ExpectedRevision:   current.Workflow.Revision,
		SessionFingerprint: session.RequestFingerprint,
		Goal:               session.Goal,
		IdempotencyKey:     compositeUploadOperationKey(request.IdempotencyKey, 0),
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow start composite upload: %w", err)
	}
	current, err = m.Current(ctx, ownerID, operation.WorkflowID)
	if err != nil {
		return CommandResult{}, err
	}
	current.Operation = &operation
	return current, nil
}

func (m *Module) adoptCompositeInput(
	ctx context.Context,
	owner string,
	authority api.WorkflowAuthority,
	session *compositeUploadSession,
) (CommandResult, bool, error) {
	if err := m.requireActiveConfig(ctx); err != nil {
		return CommandResult{}, false, err
	}
	lock := m.commandLock(owner + "\x00" + string(authority.WorkflowID))
	lock.Lock()
	defer lock.Unlock()
	if err := m.requireOperationOwnership(ctx, owner, authority.WorkflowID); err != nil {
		return CommandResult{}, false, err
	}
	state, err := m.repository.Load(ctx, owner, authority.WorkflowID)
	if err != nil {
		return CommandResult{}, false, fmt.Errorf("release workflow load composite input: %w", err)
	}
	if state.Composite != nil && state.Composite.RequestFingerprint == session.RequestFingerprint {
		current, err := m.Current(ctx, owner, authority.WorkflowID)
		return current, false, err
	}
	if state.Workflow.Revision != authority.ExpectedRevision {
		return CommandResult{}, false, ErrRevisionConflict
	}
	if state.Workflow.Release == nil || session.Intent.Preparation == nil {
		return CommandResult{}, false, ErrInvalidTransition
	}
	prepared, ok := state.Releases[state.Workflow.Release.ID]
	if !ok || !pathing.SamePath(prepared.Release.Source.SourcePath, session.Intent.Preparation.SourcePath) {
		return CommandResult{}, false, api.ErrActiveInputChanged
	}
	if session.Intent.Preparation.Force {
		return CommandResult{}, false, fmt.Errorf("%w: forced preparation must complete before composite adoption", ErrInvalidTransition)
	}
	if err := m.reconcileReusableMedia(ctx, owner, authority.WorkflowID); err != nil {
		return CommandResult{}, false, err
	}
	state.Composite = session
	state.Workflow.Revision++
	state.Composite.StartedRevision = state.Workflow.Revision
	state.Workflow.UpdatedAt = m.clock.Now()
	state.Workflow.Status = api.WorkflowStatusActive
	state.Workflow.RequiredActions, state.Workflow.Failures, state.Workflow.SubmissionExclusions = nil, nil, nil
	invalidateTrackerAndDownstream(&state.Workflow)
	state.Composite.LastCommittedRevision = state.Workflow.Revision
	if err := m.repository.Save(ctx, owner, authority.ExpectedRevision, state); err != nil {
		return CommandResult{}, false, fmt.Errorf("release workflow adopt composite input: %w", err)
	}
	current, err := m.Current(ctx, owner, authority.WorkflowID)
	return current, true, err
}

// normalizeCompositeUploadRequest resolves upload choices into retained continuation
// intent and release facts. An absent image-host skip choice defaults to hosting.
func normalizeCompositeUploadRequest(
	request api.CreateReleaseWorkflowUploadRequest,
) (*compositeUploadSession, api.ReleaseFactInstructions, error) {
	sourcePath := filepath.FromSlash(strings.TrimSpace(request.Source.Path))
	sourcePath = filepath.Clean(sourcePath)
	if sourcePath == "." || sourcePath == "" {
		return nil, api.ReleaseFactInstructions{}, errors.New("source path is required")
	}
	instructions, err := compositeUploadFactInstructions(request.Preparation.Facts, request.Trackers.SourceIDs)
	if err != nil {
		return nil, api.ReleaseFactInstructions{}, err
	}
	interaction := api.InteractionModeUnattended
	if request.Unattended.Confirm {
		interaction = api.InteractionModeUnattendedConfirm
	}
	mode := api.WorkflowExecutionModeNormal
	goal := api.WorkflowGoalUploaded
	if request.Execution.Mode == api.ReleaseWorkflowUploadModeDebug {
		mode = api.WorkflowExecutionModeDebug
		goal = api.WorkflowGoalDryRun
	}
	prepareInput := api.PrepareInput{
		SourcePath:   sourcePath,
		Intent:       api.PreparationIntentUpload,
		Instructions: instructions,
		Policy: api.PreparationPolicy{
			KeepFolder: optionalBool(request.Preparation.Policy.KeepFolder),
			KeepImages: optionalBool(request.Preparation.Policy.KeepImages),
			OnlyID:     optionalBool(request.Preparation.Policy.OnlyID),
		},
		Search: api.ClientSearchPolicy{
			Skip:   optionalBool(request.Preparation.ClientSearch.Skip),
			Client: cloneStringPointer(request.Preparation.ClientSearch.Client),
		},
		Controls: api.PreparationControls{
			CaptureHDRMetadata: request.HDRAnalysis != nil,
			Interaction:        interaction,
			ConfirmBDMVRescan:  request.Preparation.ConfirmRescan,
			ForceRecheck:       cloneBoolPointer(request.Client.ForceRecheck),
		},
		Force: request.Preparation.Force,
	}
	if request.Execution.PreparedRelease == api.ReleaseWorkflowPreparedReleaseRequire {
		prepareInput.RequirePrepared = true
	}
	if request.Torrent.InfoHash != nil {
		prepareInput.Search.InfoHash = *request.Torrent.InfoHash
	}
	projections := compositeUploadProjectionInstructions(request.Trackers.Projection)
	trackerIDs := normalizeCompositeTrackerIDs(request.Trackers.Include)
	if len(trackerIDs) > 0 {
		trackerIDs = slices.DeleteFunc(trackerIDs, func(id api.TrackerID) bool {
			return slices.Contains(normalizeCompositeTrackerIDs(request.Trackers.Remove), id)
		})
	}
	projections = compositeUploadScreenshotCountInstructions(projections, trackerIDs, request.Media.Screenshots.Count, request.Media.Screenshots.CountIsDefault)
	checkCount := uint8(1)
	if request.Duplicates.CheckCount != nil && *request.Duplicates.CheckCount == 2 {
		checkCount = 2
	}
	allowUpload := normalizeCompositeTrackerIDs(request.Duplicates.AllowUpload)
	decisions := make(map[api.TrackerID]api.DupeDecision)
	for _, trackerID := range allowUpload {
		decisions[trackerID] = api.DupeDecisionIgnored
	}
	media, selection := compositeUploadMediaIntent(request.Media)
	descriptions, err := compositeUploadDescriptionIntent(request, interaction)
	if err != nil {
		return nil, api.ReleaseFactInstructions{}, err
	}
	intent := api.WorkflowIntent{
		HDRAnalysis:            request.HDRAnalysis,
		FactInstructions:       &instructions,
		Preparation:            &prepareInput,
		Interaction:            interaction,
		ExecutionMode:          mode,
		TrackerIDs:             trackerIDs,
		ProjectionInstructions: projections,
		SkipRemoteDuplicates:   request.Duplicates.RemoteCheck != nil && !*request.Duplicates.RemoteCheck,
		DuplicateCheckCount:    checkCount,
		DuplicateDecisions:     decisions,
		Media:                  &media,
		MediaSelection:         selection,
		SkipImageHostUpload:    optionalBool(request.ImageHosting.SkipUpload),
		Descriptions:           &descriptions,
		NoSeed:                 optionalBool(request.Client.NoSeed),
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(requestFingerprintPayload(request))
	if err != nil {
		return nil, api.ReleaseFactInstructions{}, fmt.Errorf("fingerprint upload request: %w", err)
	}
	onEvidence := request.Duplicates.OnEvidence
	if onEvidence == "" {
		if request.Unattended.Confirm {
			onEvidence = api.ReleaseWorkflowDuplicateAsk
		} else {
			onEvidence = api.ReleaseWorkflowDuplicateBlock
		}
	}
	session := &compositeUploadSession{
		ComparisonSelection:               request.HDRComparisonSelection,
		Version:                           compositeUploadSessionVersion,
		RequestFingerprint:                fingerprint,
		Intent:                            intent,
		Goal:                              goal,
		Confirm:                           request.Unattended.Confirm,
		PreparedRelease:                   request.Execution.PreparedRelease,
		DuplicateDisposition:              onEvidence,
		DuplicateAllowUpload:              allowUpload,
		RemoveTrackers:                    normalizeCompositeTrackerIDs(request.Trackers.Remove),
		DefaultProjection:                 cloneCompositeUploadProjection(request.Trackers.DefaultProjection),
		RequestedScreenshotCount:          cloneIntPointer(request.Media.Screenshots.Count),
		RequestedScreenshotCountIsDefault: request.Media.Screenshots.CountIsDefault,
		FeedbackReceipts:                  make(map[string]compositeUploadFeedbackReceipt),
	}
	return session, instructions, nil
}

func cloneCompositeUploadProjection(
	value *api.ReleaseWorkflowUploadTrackerProjection,
) *api.ReleaseWorkflowUploadTrackerProjection {
	if value == nil {
		return nil
	}
	cloned := *value
	cloned.AdditionalNames = cloneStringPointerMap(value.AdditionalNames)
	cloned.Questionnaire = cloneStringPointerMap(value.Questionnaire)
	return &cloned
}

func (m *Module) ensureCompositeUploadMediaInputs(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expectedRevision api.WorkflowRevision,
	request api.CreateReleaseWorkflowUploadRequest,
	inputs CompositeUploadMediaInputs,
) error {
	requiresComparisons := len(request.Media.Screenshots.ComparisonPaths) > 0
	requiresMenus := len(request.Media.DVDMenus.MenuPaths) > 0
	if !requiresComparisons && !requiresMenus {
		return nil
	}
	if requiresComparisons && len(inputs.Comparisons) == 0 {
		return errors.New("release workflow start upload: comparison paths were not resolved by the input adapter")
	}
	if requiresMenus && len(inputs.DVDMenus) == 0 {
		return errors.New("release workflow start upload: DVD menu paths were not resolved by the input adapter")
	}
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return fmt.Errorf("release workflow load staged upload media: %w", err)
	}
	if state.Composite == nil {
		return fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
	}
	if err := rejectLegacyCompositeComparisons(state.Composite); err != nil {
		return err
	}
	if len(state.Composite.ManualMedia.Attachments) > 0 || state.Composite.ManualMedia.Comparisons != nil {
		return nil
	}
	attachments := make([]api.MediaAttachment, 0, len(inputs.Comparisons)+len(inputs.DVDMenus))
	var imported *api.ComparisonInstructions
	var comparisonImages []comparisons.ImportedImage
	stage := func(content StagedMediaContent, kind api.MediaArtifactKind, purpose api.ScreenshotPurpose) error {
		resource, stageErr := m.StageMediaResource(ctx, ownerID, workflowID, expectedRevision, content)
		if stageErr != nil {
			return stageErr
		}
		attachments = append(attachments, api.MediaAttachment{
			Resource: resource,
			Kind:     kind,
			Purpose:  purpose,
			Order:    len(attachments),
		})
		return nil
	}
	for _, content := range inputs.Comparisons {
		if err := stage(content, api.MediaArtifactComparison, api.ScreenshotPurposeComparison); err != nil {
			return fmt.Errorf("release workflow stage comparison image: %w", err)
		}
		comparisonImages = append(comparisonImages, comparisons.ImportedImage{
			ID:    string(attachments[len(attachments)-1].Resource.ID),
			Name:  content.Name,
			Bytes: content.Bytes,
		})
	}
	if requiresComparisons {
		if request.Media.Screenshots.ComparisonPrimaryIndex == nil {
			return errors.New("comparison import requires the main source group number before starting upload")
		}
		plan, problems := comparisons.Import(comparisonImages, strconv.Itoa(*request.Media.Screenshots.ComparisonPrimaryIndex))
		if len(problems) > 0 {
			return fmt.Errorf("comparison row %q source %q: %s", problems[0].RowID, problems[0].SourceID, problems[0].Message)
		}
		plan.ReuseMainScreenshots = request.Media.Screenshots.ComparisonReuseMain
		imported = &api.ComparisonInstructions{
			Action:      "configure",
			Plan:        plan,
			Attachments: attachments,
		}
		attachments = nil
	}
	for _, content := range inputs.DVDMenus {
		if err := stage(content, api.MediaArtifactDVDMenu, api.ScreenshotPurposeMenu); err != nil {
			return fmt.Errorf("release workflow stage DVD menu image: %w", err)
		}
	}
	lock := m.commandLock(strings.TrimSpace(ownerID) + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err = m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return fmt.Errorf("release workflow reload staged upload media: %w", err)
	}
	if state.Workflow.Revision != expectedRevision || state.Composite == nil {
		return ErrRevisionConflict
	}
	if len(state.Composite.ManualMedia.Attachments) == 0 && state.Composite.ManualMedia.Comparisons == nil {
		state.Composite.ManualMedia.Attachments = attachments
		state.Composite.ManualMedia.Comparisons = imported
		if err := m.saveCompositeMetadata(ctx, ownerID, &state); err != nil {
			return fmt.Errorf("release workflow retain staged upload media: %w", err)
		}
	}
	return nil
}

func requestFingerprintPayload(request api.CreateReleaseWorkflowUploadRequest) api.CreateReleaseWorkflowUploadRequest {
	request.IdempotencyKey = ""
	return request
}

func compositeUploadFactInstructions(
	facts api.ReleaseWorkflowUploadFacts,
	sourceIDs map[api.TrackerID]string,
) (api.ReleaseFactInstructions, error) {
	identity := api.ExternalIDOverrides{}
	if facts.ExternalIDs.TMDB != nil {
		identity.TMDBID = cloneIntPointer(facts.ExternalIDs.TMDB.Value)
	}
	if facts.ExternalIDs.TVDB != nil {
		identity.TVDBID = cloneIntPointer(facts.ExternalIDs.TVDB.Value)
	}
	if facts.ExternalIDs.TVmaze != nil {
		identity.TVmazeID = cloneIntPointer(facts.ExternalIDs.TVmaze.Value)
	}
	if facts.ExternalIDs.MAL != nil {
		identity.MALID = cloneIntPointer(facts.ExternalIDs.MAL.Value)
	}
	if facts.ExternalIDs.IMDB != nil && facts.ExternalIDs.IMDB.Value != nil {
		value := strings.TrimSpace(*facts.ExternalIDs.IMDB.Value)
		id := 0
		if value != "" {
			parsed, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(value), "tt"))
			if err != nil {
				return api.ReleaseFactInstructions{}, errors.New("IMDb ID is invalid")
			}
			id = parsed
		}
		identity.IMDBID = &id
	}
	var trackerIDs map[string]string
	if len(sourceIDs) > 0 {
		trackerIDs = make(map[string]string, len(sourceIDs))
		for trackerID, sourceID := range sourceIDs {
			normalized := strings.ToUpper(strings.TrimSpace(string(trackerID)))
			if normalized != "" {
				trackerIDs[normalized] = strings.TrimSpace(sourceID)
			}
		}
		if len(trackerIDs) == 0 {
			trackerIDs = nil
		}
	}
	releaseName := facts.ReleaseName
	instructions := api.ReleaseFactInstructions{
		Identity: identity,
		Category: facts.Category,
		ReleaseName: api.ReleaseNameOverrides{
			Category:         cloneStringPointer(releaseName.Category),
			Type:             cloneStringPointer(releaseName.Type),
			Source:           cloneStringPointer(releaseName.Source),
			Resolution:       cloneStringPointer(releaseName.Resolution),
			Tag:              cloneStringPointer(releaseName.Tag),
			Service:          cloneStringPointer(releaseName.Service),
			Edition:          cloneStringPointer(releaseName.Edition),
			Repack:           cloneStringPointer(releaseName.Repack),
			ThreeD:           cloneBoolPointer(releaseName.ThreeD),
			Season:           cloneStringPointer(releaseName.Season),
			Episode:          cloneStringPointer(releaseName.Episode),
			EpisodeTitle:     cloneStringPointer(releaseName.EpisodeTitle),
			ManualYear:       cloneIntPointer(releaseName.ManualYear),
			ManualDate:       cloneStringPointer(releaseName.Daily),
			UseSeasonEpisode: cloneBoolPointer(releaseName.UseSeasonEpisode),
			NoSeason:         cloneBoolPointer(releaseName.NoSeason),
			NoYear:           cloneBoolPointer(releaseName.NoYear),
			NoAKA:            cloneBoolPointer(releaseName.NoAKA),
			NoTag:            cloneBoolPointer(releaseName.NoTag),
			NoEpisodeTitle:   cloneBoolPointer(releaseName.NoEpisodeTitle),
			NoDistributor:    cloneBoolPointer(releaseName.NoDistributor),
			NoEdition:        cloneBoolPointer(releaseName.NoEdition),
			NoDub:            cloneBoolPointer(releaseName.NoDub),
			NoDual:           cloneBoolPointer(releaseName.NoDual),
			DualAudio:        cloneBoolPointer(releaseName.DualAudio),
			Region:           cloneStringPointer(releaseName.Region),
		},
		Metadata: api.MetadataOverrides{
			Distributor:      cloneStringPointer(facts.Metadata.Distributor),
			OriginalLanguage: cloneStringPointer(facts.Metadata.OriginalLanguage),
			PersonalRelease:  cloneBoolPointer(facts.Metadata.PersonalRelease),
			Commentary:       cloneBoolPointer(facts.Metadata.Commentary),
			WebDV:            cloneBoolPointer(facts.Metadata.WebDV),
			StreamOptimized:  cloneBoolPointer(facts.Metadata.StreamOptimized),
			Anime:            cloneBoolPointer(facts.Metadata.Anime),
		},
		TrackerIDs: trackerIDs,
	}
	instructions.Bluray = facts.Bluray
	if facts.SourceLookup != nil {
		instructions.SourceLookup = strings.TrimSpace(*facts.SourceLookup)
	}
	if facts.Playlist != nil {
		instructions.Playlist = api.PlaylistInstruction{
			Set:      true,
			Selected: cloneTrimmedStrings(facts.Playlist.Selected),
			UseAll:   facts.Playlist.UseAll,
		}
	}
	return instructions, nil
}

func compositeUploadProjectionInstructions(
	input map[api.TrackerID]api.ReleaseWorkflowUploadTrackerProjection,
) map[api.TrackerID]api.TrackerProjectionInstructions {
	if input == nil {
		return nil
	}
	result := make(map[api.TrackerID]api.TrackerProjectionInstructions, len(input))
	for trackerID, projection := range input {
		normalized := api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		if normalized == "" {
			continue
		}
		result[normalized] = api.TrackerProjectionInstructions{
			UploadReleaseName: projection.UploadReleaseName,
			AdditionalNames:   cloneStringPointerMap(projection.AdditionalNames),
			Questionnaire:     cloneStringPointerMap(projection.Questionnaire),
			TrackerConfig: api.TrackerConfigOverrides{
				Anon:    cloneBoolPointer(projection.Config.Anon),
				Draft:   cloneBoolPointer(projection.Config.Draft),
				ModQ:    cloneBoolPointer(projection.Config.ModQ),
				Channel: cloneStringPointer(projection.Config.Channel),
			},
			TrackerSite: api.TrackerSiteOverrides{
				TIK: api.TIKOverrides{
					Foreign:  cloneBoolPointer(projection.Site.TIK.Foreign),
					Opera:    cloneBoolPointer(projection.Site.TIK.Opera),
					Asian:    cloneBoolPointer(projection.Site.TIK.Asian),
					DiscType: cloneStringPointer(projection.Site.TIK.DiscType),
				},
			},
		}
	}
	return result
}

func compositeUploadScreenshotCountInstructions(
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
	trackerIDs []api.TrackerID,
	count *int,
	countIsDefault bool,
) map[api.TrackerID]api.TrackerProjectionInstructions {
	if count == nil || len(trackerIDs) == 0 {
		return instructions
	}
	if instructions == nil {
		instructions = make(map[api.TrackerID]api.TrackerProjectionInstructions, len(trackerIDs))
	}
	for _, trackerID := range trackerIDs {
		instruction := instructions[trackerID]
		instruction.ScreenshotCount = cloneIntPointer(count)
		instruction.ScreenshotCountIsDefault = countIsDefault
		instructions[trackerID] = instruction
	}
	return instructions
}

func compositeUploadMediaIntent(
	input api.ReleaseWorkflowUploadMedia,
) (api.MediaCaptureInstructions, *api.WorkflowMediaSelection) {
	media := api.MediaCaptureInstructions{
		Purpose:         api.ScreenshotPurposeFinal,
		ManualFrames:    append([]int(nil), input.Screenshots.Frames...),
		CaptureDVDMenus: optionalBool(input.DVDMenus.Capture),
	}
	if input.DVDMenus.MaxItems != nil {
		media.MaxDVDMenuItems = *input.DVDMenus.MaxItems
	}
	var selection *api.WorkflowMediaSelection
	if input.Screenshots.ArtifactIDs != nil {
		selection = &api.WorkflowMediaSelection{ArtifactIDs: append([]api.PublicResourceID(nil), input.Screenshots.ArtifactIDs...)}
	}
	return media, selection
}

func compositeUploadDescriptionIntent(
	request api.CreateReleaseWorkflowUploadRequest,
	interaction api.InteractionMode,
) (api.DescriptionInstructions, error) {
	overrides := make([]api.DescriptionOverrideInput, 0, len(request.Descriptions.Overrides))
	for _, override := range request.Descriptions.Overrides {
		if override.Inline == nil {
			return api.DescriptionInstructions{}, errors.New("description file and URL inputs must be resolved by the input adapter")
		}
		overrides = append(overrides, api.DescriptionOverrideInput{
			GroupKey: strings.TrimSpace(override.GroupKey),
			Source:   *override.Inline,
		})
	}
	options := api.UploadOptions{
		InteractionMode: interaction,
		NoSeed:          optionalBool(request.Client.NoSeed),
		SkipAutoTorrent: optionalBool(request.Client.SkipAutoDiscovery),
	}
	if request.Media.Screenshots.Count != nil {
		options.Screens = *request.Media.Screenshots.Count
	}
	if request.Execution.RunLogLevel != nil {
		options.RunLogLevel = *request.Execution.RunLogLevel
	}
	templateVersion := ""
	if request.Descriptions.TemplateVersion != nil {
		templateVersion = *request.Descriptions.TemplateVersion
	}
	return api.DescriptionInstructions{
		Overrides: overrides,
		Options:   options,
		ImageHost: api.ImageHostOverrides{
			PreferredHost: cloneStringPointer(request.ImageHosting.PreferredHost),
			SkipUpload:    cloneBoolPointer(request.ImageHosting.SkipUpload),
		},
		Client: api.ClientOverrides{
			Client:       cloneStringPointer(request.Client.Selected),
			QbitCategory: cloneStringPointer(request.Client.QbitCategory),
			QbitTag:      cloneStringPointer(request.Client.QbitTag),
			ForceRecheck: cloneBoolPointer(request.Client.ForceRecheck),
		},
		Torrent: api.TorrentOverrides{
			InfoHash:        cloneStringPointer(request.Torrent.InfoHash),
			MaxPieceSizeMiB: cloneIntPointer(request.Torrent.MaxPieceSizeMiB),
			NoHash:          cloneBoolPointer(request.Torrent.NoHash),
			Rehash:          cloneBoolPointer(request.Torrent.Rehash),
		},
		TemplateVersion: templateVersion,
	}, nil
}

func normalizeCompositeTrackerIDs(values []api.TrackerID) []api.TrackerID {
	result := make([]api.TrackerID, 0, len(values))
	for _, value := range values {
		normalized := api.TrackerID(strings.ToUpper(strings.TrimSpace(string(value))))
		if normalized != "" && !slices.Contains(result, normalized) {
			result = append(result, normalized)
		}
	}
	slices.Sort(result)
	return result
}

func optionalBool(value *bool) bool {
	return value != nil && *value
}

func cloneBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneIntPointer(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneTrimmedStrings(values []string) []string {
	if values == nil {
		return nil
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

func cloneStringPointerMap(values map[string]*string) map[string]*string {
	if values == nil {
		return nil
	}
	result := make(map[string]*string, len(values))
	for key, value := range values {
		result[key] = cloneStringPointer(value)
	}
	return result
}

func compositeUploadOperationKey(base string, sequence uint64) string {
	return fmt.Sprintf("%s:composite:%d", strings.TrimSpace(base), sequence)
}

func (m *Module) checkpointCompositeStage(
	state *State,
	operationID api.WorkflowOperationID,
	command mutation,
	nextRevision api.WorkflowRevision,
) {
	if state.Composite == nil || state.Composite.ActiveOperationID != operationID {
		return
	}
	state.Composite.Cursor = command.commandName()
	state.Composite.LastCommittedRevision = nextRevision
	state.Composite.ApprovedDryRun = clearStaleCompositeApproval(state.Composite, state.Workflow)
	switch command.(type) {
	case PrepareReleaseCommand, ResetReleaseCommand:
		if state.Composite.Intent.Preparation != nil {
			state.Composite.Intent.Preparation.Controls.ConfirmBDMVRescan = false
		}
	}
	if _, attached := command.(AttachMediaArtifactsCommand); attached {
		state.Composite.ManualMedia.Attached = true
	}
	if comparison, configured := command.(EditComparisonsCommand); configured && comparison.Instructions.Action == "configure" {
		state.Composite.ManualMedia.ComparisonsConfigured = true
	}
}

func clearStaleCompositeApproval(
	session *compositeUploadSession,
	workflow api.ReleaseWorkflow,
) *api.UploadDryRunResultRef {
	if session.ApprovedDryRun == nil || workflow.DryRun == nil || *session.ApprovedDryRun != *workflow.DryRun {
		session.ApprovedFingerprint = ""
		session.ApprovedTrackerIDs = nil
		return nil
	}
	return session.ApprovedDryRun
}

func (m *Module) saveCompositeMetadata(
	ctx context.Context,
	ownerID string,
	state *State,
) error {
	if state == nil || state.Composite == nil {
		return fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
	}
	expected := state.Workflow.Revision
	nextRevision := expected + 1
	state.Workflow.Revision = nextRevision
	state.Workflow.UpdatedAt = m.clock.Now().UTC()
	for index := range state.Workflow.RequiredActions {
		state.Workflow.RequiredActions[index].WorkflowRevision = nextRevision
	}
	state.Composite.LastCommittedRevision = nextRevision
	if err := state.Workflow.Validate(); err != nil {
		return fmt.Errorf("validate composite metadata checkpoint: %w", err)
	}
	if err := m.repository.Save(ctx, ownerID, expected, *state); err != nil {
		return fmt.Errorf("save composite metadata checkpoint: %w", err)
	}
	return nil
}

func (m *Module) finishCompositeSession(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	reason string,
) error {
	return m.checkpointCompositeTerminalSession(ctx, ownerID, workflowID, operationID, reason, nil)
}

func (m *Module) failCompositeSession(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	reason string,
	failure api.OperationFailure,
) error {
	return m.checkpointCompositeTerminalSession(ctx, ownerID, workflowID, operationID, reason, &failure)
}

func (m *Module) checkpointCompositeTerminalSession(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	reason string,
	failure *api.OperationFailure,
) error {
	lock := m.commandLock(strings.TrimSpace(ownerID) + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(context.WithoutCancel(ctx), ownerID, workflowID)
	if err != nil {
		return fmt.Errorf("release workflow finish composite session: %w", err)
	}
	if state.Composite == nil || state.Composite.ActiveOperationID != operationID {
		return nil
	}
	state.Composite.ActiveOperationID = ""
	state.Composite.LastOperationID = operationID
	state.Composite.TerminalReason = strings.TrimSpace(reason)
	if failure != nil {
		state.Workflow.Status = api.WorkflowStatusFailed
		state.Workflow.RequiredActions = nil
		state.Workflow.Failures = []api.WorkflowFailure{{Failure: *failure}}
	}
	if err := m.saveCompositeMetadata(context.WithoutCancel(ctx), ownerID, &state); err != nil {
		return fmt.Errorf("release workflow save composite terminal checkpoint: %w", err)
	}
	return nil
}

func (m *Module) runCompositeUpload(
	ctx context.Context,
	ownerID string,
	command CompositeUploadCommand,
) (CommandResult, error) {
	operationID, _ := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID)
	initial, session, state, err := m.currentCompositeUpload(ctx, ownerID, command, operationID)
	if err != nil {
		return CommandResult{}, err
	}
	if command.PreparationDecision != nil {
		decision := *command.PreparationDecision
		if pending := state.PendingDryRunInjection; pending != nil {
			if pending.OperationID != operationID {
				return CommandResult{}, ErrOperationConflict
			}
			if _, err := m.settleDryRunDecision(ctx, ownerID, command.WorkflowID, pending); err != nil {
				return CommandResult{}, err
			}
			return m.finishCompositePreparationRecovery(ctx, ownerID, command.WorkflowID, operationID)
		}
		if _, answered := session.FeedbackReceipts[decision.IdempotencyKey]; !answered {
			// Binding the worker is itself a new revision. The accepted decision
			// must still identify the action retained across that one write.
			if state.Workflow.Revision != command.ExpectedRevision+1 ||
				decision.ExpectedRevision != command.ExpectedRevision {
				finishErr := m.finishCompositeSession(context.WithoutCancel(ctx), ownerID, command.WorkflowID, operationID, "preparation_stale")
				return CommandResult{}, errors.Join(ErrRevisionConflict, finishErr)
			}
			decision.ExpectedRevision = state.Workflow.Revision
			resolved, err := m.execute(ctx, ownerID, decision)
			if err != nil {
				finishErr := m.finishCompositeSession(context.WithoutCancel(ctx), ownerID, command.WorkflowID, operationID, "preparation_failed")
				return CommandResult{}, errors.Join(fmt.Errorf("release workflow apply tracker preparation decision: %w", err), finishErr)
			}
			if resolved.DryRun == nil && hasPendingRequiredAction(resolved.Workflow.RequiredActions) {
				return m.finishCompositePreparationRecovery(ctx, ownerID, command.WorkflowID, operationID)
			}
		}
	}
	if err := m.hydrateCompositePreparedRelease(ctx, ownerID, initial, session, state.PreparationDemand); err != nil {
		return CommandResult{}, err
	}
	for range compositeUploadTransitionLimit {
		if err := ctx.Err(); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow composite upload: %w", err)
		}
		current, session, state, err := m.currentCompositeUpload(ctx, ownerID, command, operationID)
		if err != nil {
			return CommandResult{}, err
		}
		intent := compositeContinuationIntent(initial, session)
		intent.TrackerIDs = workflowTrackerScope(state, intent.TrackerIDs)
		request := api.ContinueReleaseWorkflowRequest{
			Authority: &api.WorkflowAuthority{
				WorkflowID:       current.Workflow.ID,
				ExpectedRevision: current.Workflow.Revision,
			},
			IdempotencyKey: compositeUploadOperationKey(string(session.RequestFingerprint), uint64(current.Workflow.Revision)),
			Goal:           session.Goal,
			Intent:         intent,
		}
		if !compositeUploadAllTrackersRemoved(current, session) {
			if refresh, refreshErr := m.planCatalogRefresh(request, current, m.clock.Now().UTC()); refreshErr != nil {
				return CommandResult{}, refreshErr
			} else if refresh != nil {
				if _, err := m.execute(ctx, ownerID, refresh); err != nil {
					return CommandResult{}, fmt.Errorf("release workflow composite refresh projection catalog: %w", err)
				}
				continue
			}
		}
		if compositeUploadGoalReached(current, session, command.ExpectedRevision) {
			if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "goal_reached"); err != nil {
				return CommandResult{}, err
			}
			return m.Current(ctx, ownerID, command.WorkflowID)
		}
		if session.Goal == api.WorkflowGoalUploaded && current.DryRun != nil &&
			!duplicateSearchModeChanged(current.Dupes, session.Intent.SkipRemoteDuplicates) &&
			current.DryRun.Revision > command.ExpectedRevision && current.DryRun.Status == api.StageStatusFailed &&
			dryRunMatchesIntent(current.DryRun, session.Intent.NoSeed, session.Intent.UploadTrackerIDs) {
			if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "dry_run_failed"); err != nil {
				return CommandResult{}, err
			}
			return CommandResult{}, api.NewOperationError(api.OperationFailure{
				Code:      api.OperationFailureMissingPreparedTracker,
				Operation: api.OperationKindUploadExecute,
				Message:   "The dry run did not prepare any tracker for upload. Review its failures and retry.",
				Recovery:  api.OperationRecoveryReviewAgain,
			}, ErrInvalidTransition)
		}
		if compositeUploadAllTrackersRemoved(current, session) {
			if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "no_trackers_remaining"); err != nil {
				return CommandResult{}, err
			}
			return CommandResult{}, api.NewOperationError(api.OperationFailure{
				Code:      api.OperationFailureNoEligibleTrackers,
				Operation: command.operationKind(),
				Message:   "No trackers remain after unavailable trackers were skipped.",
				Recovery:  api.OperationRecoverySelectTrackers,
			}, errors.New("release workflow composite upload has no remaining trackers"))
		}

		_, recovered, plannerTransition, recoveryErr := m.recoverPersistedMediaForContinuation(
			ctx,
			ownerID,
			request,
			current,
			m.clock.Now().UTC(),
		)
		if recoveryErr != nil {
			return CommandResult{}, recoveryErr
		} else if recovered {
			continue
		}
		if blocked := compositeUploadPendingAction(current, session); blocked != nil && !plannerTransition {
			if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "feedback_required"); err != nil {
				return CommandResult{}, err
			}
			return m.Current(ctx, ownerID, command.WorkflowID)
		}
		if changed, updateErr := m.applyCompositeAutomaticPolicy(ctx, ownerID, current, session, operationID); updateErr != nil {
			return CommandResult{}, updateErr
		} else if changed {
			continue
		}
		if !plannerTransition && current.Projections != nil && current.Dupes != nil && dupesAllowContinuation(current.Projections, current.Dupes) &&
			session.ManualMedia.Comparisons != nil && !session.ManualMedia.ComparisonsConfigured {
			if _, err := m.execute(ctx, ownerID, EditComparisonsCommand{
				WorkflowID:       current.Workflow.ID,
				ExpectedRevision: current.Workflow.Revision,
				Media:            current.Workflow.Media,
				Instructions:     *session.ManualMedia.Comparisons,
				IdempotencyKey:   compositeUploadOperationKey(string(session.RequestFingerprint)+":import-comparisons", uint64(current.Workflow.Revision)),
			}); err != nil {
				return CommandResult{}, fmt.Errorf("release workflow import comparisons: %w", err)
			}
			continue
		}
		if !plannerTransition && current.Media != nil && len(session.ManualMedia.Attachments) > 0 && !session.ManualMedia.Attached {
			m.reportCompositeStage(
				ctx,
				ownerID,
				command.WorkflowID,
				operationID,
				current,
				"capture-media",
				api.StageStatusRunning,
				0,
			)
			if _, err := m.execute(ctx, ownerID, AttachMediaArtifactsCommand{
				WorkflowID:       current.Workflow.ID,
				ExpectedRevision: current.Workflow.Revision,
				Media:            current.Workflow.Media,
				Attachments:      append([]api.MediaAttachment(nil), session.ManualMedia.Attachments...),
				IdempotencyKey: compositeUploadOperationKey(
					string(session.RequestFingerprint)+":attach-media",
					uint64(current.Workflow.Revision),
				),
			}); err != nil {
				return CommandResult{}, fmt.Errorf("release workflow composite attach media: %w", err)
			}
			continue
		}
		next, stage := m.planContinuationCommand(request, current, m.clock.Now().UTC(), command.ExpectedRevision+1)
		if session.ComparisonSelection != nil && current.Release != nil && stage == "hdr-selection-required" {
			release := current.Release.Release
			if _, err := m.execute(ctx, ownerID, SelectHDRComparisonCommand{
				WorkflowID:       current.Workflow.ID,
				ExpectedRevision: current.Workflow.Revision,
				Release:          api.ReleaseRef{SourcePath: release.Source.SourcePath, Generation: release.Generation},
				SourcePath:       session.ComparisonSelection.Path,
				ForComposite:     true,
				IdempotencyKey:   compositeUploadOperationKey(string(session.RequestFingerprint)+":comparison", uint64(current.Workflow.Revision)),
			}); err != nil {
				return CommandResult{}, fmt.Errorf("select composite HDR comparison: %w", err)
			}
			continue
		}
		if next == nil {
			if stage == "hdr-selection-required" || stage == "hdr-analysis-failed" {
				if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "hdr_requirement_unmet"); err != nil {
					return CommandResult{}, err
				}
				return CommandResult{}, requestedHDRFailure(stage, current, request.Intent.HDRAnalysis)
			}
			if stage == "no-eligible-trackers" {
				failure := compositeNoEligibleTrackersFailure(current, command.operationKind())
				if err := m.failCompositeSession(
					ctx,
					ownerID,
					command.WorkflowID,
					operationID,
					"no_eligible_trackers",
					failure,
				); err != nil {
					return CommandResult{}, err
				}
				return CommandResult{}, api.NewOperationError(
					failure,
					errors.New("release workflow composite upload has no eligible tracker lanes"),
				)
			}
			if stage == "input-not-ready" {
				failure := api.OperationFailure{
					Code:      api.OperationFailureInvalidInput,
					Operation: command.operationKind(),
					Message:   compositeMissingGlobalInputMessage(current.InputReadiness),
					Recovery:  api.OperationRecoveryEditInput,
				}
				if err := m.failCompositeSession(ctx, ownerID, command.WorkflowID, operationID, stage, failure); err != nil {
					return CommandResult{}, err
				}
				return CommandResult{}, api.NewOperationError(failure, ErrInvalidTransition)
			}
			if stage == "" && compositeUploadTerminalDuplicateResult(current) {
				if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "terminal_duplicate"); err != nil {
					return CommandResult{}, err
				}
				return m.Current(ctx, ownerID, command.WorkflowID)
			}
			reason := stage
			if reason == "" {
				reason = "no_viable_transition"
			}
			failure := api.OperationFailure{
				Code:      api.OperationFailureMissingPrerequisite,
				Operation: command.operationKind(),
				Message:   "Upload stopped before completion at " + reason + ". Review the workflow state and retry.",
				Recovery:  api.OperationRecoveryReviewAgain,
			}
			if err := m.failCompositeSession(ctx, ownerID, command.WorkflowID, operationID, reason, failure); err != nil {
				return CommandResult{}, err
			}
			return CommandResult{}, api.NewOperationError(failure, ErrInvalidTransition)
		}
		m.reportCompositeStage(ctx, ownerID, command.WorkflowID, operationID, current, stage, api.StageStatusRunning, 0)
		if _, err := m.execute(ctx, ownerID, next); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow composite %s: %w", stage, err)
		}
		updated, err := m.Current(ctx, ownerID, command.WorkflowID)
		if err != nil {
			return CommandResult{}, err
		}
		m.reportCompositeStage(ctx, ownerID, command.WorkflowID, operationID, updated, stage, api.StageStatusCompleted, 100)
	}
	if err := m.finishCompositeSession(ctx, ownerID, command.WorkflowID, operationID, "transition_limit"); err != nil {
		return CommandResult{}, err
	}
	return CommandResult{}, api.NewOperationError(api.OperationFailure{
		Code:      api.OperationFailureInternal,
		Operation: command.operationKind(),
		Message:   "The upload exceeded its defensive transition limit.",
		Recovery:  api.OperationRecoveryRetry,
	}, errors.New("release workflow composite upload transition limit exceeded"))
}

func (m *Module) finishCompositePreparationRecovery(
	ctx context.Context, ownerID string, workflowID api.WorkflowID, operationID api.WorkflowOperationID,
) (CommandResult, error) {
	ctx = context.WithoutCancel(ctx)
	if err := m.finishCompositeSession(ctx, ownerID, workflowID, operationID, "preparation_recovery"); err != nil {
		return CommandResult{}, err
	}
	return m.Current(ctx, ownerID, workflowID)
}

func compositeMissingGlobalInputMessage(snapshot *api.InputReadinessSnapshot) string {
	var missing []string
	if snapshot != nil {
		for _, field := range snapshot.Fields {
			if len(field.TrackerIDs) != 0 ||
				(field.Status != api.InputReadinessFieldMissing && field.Status != api.InputReadinessFieldInvalid) ||
				api.NormalizeRuleDisposition(field.Disposition) == api.RuleDispositionAdvisory {
				continue
			}
			switch field.Key {
			case "source":
				missing = append(missing, "Release source")
			case "type":
				missing = append(missing, "Release type")
			}
		}
	}
	if len(missing) == 0 {
		return "Required release input is missing or invalid. Edit the input and retry."
	}
	return "Required input is missing or invalid: " + strings.Join(missing, ", ") + ". Edit the input and retry."
}

func compositeContinuationIntent(initial CommandResult, session *compositeUploadSession) api.WorkflowIntent {
	intent := session.Intent
	if initial.Release != nil && intent.Preparation != nil && !intent.Preparation.Force {
		// hydrateCompositePreparedRelease already required this exact prepared
		// generation. Downstream planning only needs the retained generation;
		// applying the broader request-lineage predicate again would turn a
		// compatible hydrated release into an unnecessary reset. Feedback that
		// explicitly requests Force must still reach the planner and reset.
		intent.Preparation = nil
	}
	return intent
}

func compositeNoEligibleTrackersFailure(current CommandResult, operation api.OperationKind) api.OperationFailure {
	failure := api.OperationFailure{
		Code:      api.OperationFailureNoEligibleTrackers,
		Operation: operation,
		Message:   "No selected trackers are eligible for this upload attempt.",
		Recovery:  api.OperationRecoverySelectTrackers,
	}
	if compositeAllTrackerLanesAuthBlocked(current) {
		failure.Message = "No selected trackers are eligible because tracker authentication is not ready. Resolve authentication, then restart the upload workflow."
		failure.Recovery = api.OperationRecoveryAuthenticateTrackers
	}
	return failure
}

func compositeAllTrackerLanesAuthBlocked(current CommandResult) bool {
	if current.Projections == nil || current.Preflight == nil || len(current.Projections.Projections) == 0 {
		return false
	}
	authBlocked := make(map[api.TrackerID]struct{}, len(current.Preflight.Results))
	for _, result := range current.Preflight.Results {
		if slices.ContainsFunc(result.Failures, func(failure api.WorkflowFailure) bool {
			return failure.Failure.Code == api.OperationFailureTrackerAuthRequired
		}) {
			authBlocked[result.TrackerID] = struct{}{}
		}
	}
	for _, projection := range current.Projections.Projections {
		if projection.Readiness == api.ReadinessStatusReady && projection.DupeReady {
			return false
		}
		if _, ok := authBlocked[projection.TrackerID]; !ok {
			return false
		}
	}
	return true
}

func (m *Module) hydrateCompositePreparedRelease(
	ctx context.Context,
	ownerID string,
	current CommandResult,
	session *compositeUploadSession,
	requirements api.MetadataRequirementSet,
) error {
	if err := requireCompatibleContinuationPreparation(current.Release); err != nil {
		return err
	}
	if current.Release == nil {
		return nil
	}
	if session == nil || session.Intent.Preparation == nil {
		return fmt.Errorf("%w: composite preparation intent is unavailable", ErrInvalidTransition)
	}
	input := *session.Intent.Preparation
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
		return fmt.Errorf("release workflow hydrate composite prepared release: %w", err)
	}
	if prepared.Release.Generation != current.Release.Release.Generation ||
		prepared.Release.Compatibility != current.Release.Release.Compatibility {
		return fmt.Errorf("%w: persisted prepared generation changed", ErrInvalidTransition)
	}
	return nil
}

func (m *Module) currentCompositeUpload(
	ctx context.Context,
	ownerID string,
	command CompositeUploadCommand,
	operationID api.WorkflowOperationID,
) (CommandResult, *compositeUploadSession, *State, error) {
	current, err := m.Current(ctx, ownerID, command.WorkflowID)
	if err != nil {
		return CommandResult{}, nil, nil, err
	}
	state, err := m.repository.Load(ctx, ownerID, command.WorkflowID)
	if err != nil {
		return CommandResult{}, nil, nil, fmt.Errorf("release workflow load composite session: %w", err)
	}
	if state.Composite == nil || state.Composite.Version != compositeUploadSessionVersion ||
		state.Composite.RequestFingerprint != command.SessionFingerprint ||
		state.Composite.ActiveOperationID != operationID {
		return CommandResult{}, nil, nil, fmt.Errorf("%w: composite upload session failed integrity validation", ErrInvalidTransition)
	}
	if err := rejectLegacyCompositeComparisons(state.Composite); err != nil {
		return CommandResult{}, nil, nil, err
	}
	return current, state.Composite, &state, nil
}

func compositeUploadGoalReached(current CommandResult, session *compositeUploadSession, startedAt api.WorkflowRevision) bool {
	if current.Workflow.AllSelectedTrackersAlreadyUploaded() &&
		len(withoutConfirmedSubmissions(session.Intent.TrackerIDs, current.Workflow.SubmissionExclusions)) == 0 {
		return true
	}
	if duplicateSearchModeChanged(current.Dupes, session.Intent.SkipRemoteDuplicates) {
		return false
	}
	switch session.Goal {
	case api.WorkflowGoalDryRun:
		return current.DryRun != nil && current.DryRun.Revision > startedAt &&
			dryRunMatchesIntent(current.DryRun, session.Intent.NoSeed, session.Intent.UploadTrackerIDs)
	case api.WorkflowGoalUploaded:
		return current.UploadResult != nil
	case api.WorkflowGoalPrepared,
		api.WorkflowGoalInputReady,
		api.WorkflowGoalTrackersProjected,
		api.WorkflowGoalTrackersAssessed,
		api.WorkflowGoalDuplicatesDecided,
		api.WorkflowGoalMediaReady,
		api.WorkflowGoalDescriptionsReady,
		api.WorkflowGoalUploadReviewed:
		return continuationGoalReached(current, api.ContinueReleaseWorkflowRequest{
			Goal:   session.Goal,
			Intent: session.Intent,
		})
	}
	return false
}

func compositeUploadAllTrackersRemoved(current CommandResult, session *compositeUploadSession) bool {
	if current.Selection == nil || len(current.Selection.TrackerIDs) == 0 || len(session.RemoveTrackers) == 0 {
		return false
	}
	return !slices.ContainsFunc(current.Selection.TrackerIDs, func(id api.TrackerID) bool {
		return !slices.Contains(session.RemoveTrackers, id)
	})
}

// compositeUploadPendingAction returns the first action that pauses all remaining lanes.
// Name review waits for duplicate evidence; accepted in-client matches supersede tracker actions.
func compositeUploadPendingAction(
	current CommandResult,
	session *compositeUploadSession,
) *api.RequiredAction {
	for index := range current.Continuation.RequiredActions {
		action := &current.Continuation.RequiredActions[index]
		if action.Status != api.RequiredActionStatusPending {
			continue
		}
		if action.Kind == api.RequiredActionProvideTrackerInput && action.TrackerID == "" &&
			continuationIntentResolvesAction(session.Intent, current, *action) &&
			!continuationMediaCaptureSatisfied(current, session.Intent.Media) {
			continue
		}
		if (action.Kind == api.RequiredActionReviewDuplicates || action.Kind == api.RequiredActionApproveTrackers) &&
			duplicateSearchModeChanged(current.Dupes, session.Intent.SkipRemoteDuplicates) {
			continue
		}
		if action.Kind == api.RequiredActionApproveTrackers && session.Intent.ExecutionMode == api.WorkflowExecutionModeDebug &&
			current.Dupes != nil && slices.ContainsFunc(current.Dupes.Results, func(result api.TrackerDupeAssessment) bool {
			if strictDupeResult(result) {
				return false
			}
			decision, decided := session.Intent.DuplicateDecisions[result.TrackerID]
			if decided {
				return decision != result.Decision
			}
			return result.Decision == api.DupeDecisionAccepted && session.DuplicateDisposition != api.ReleaseWorkflowDuplicateBlock
		}) {
			// Finish duplicate choices before binding the explicit preparation subset.
			continue
		}
		if strictDuplicateForTracker(current.Dupes, action.TrackerID) {
			continue
		}
		if !session.Confirm && continuationUnattendedSkipsTrackerAction(session.Intent, *action) {
			continue
		}
		if current.Dupes == nil {
			if _, releaseNameReview := releaseNameConfirmationAction(current.Projections, action.ID); releaseNameReview {
				continue
			}
		}
		if action.Kind == api.RequiredActionReviewDuplicates {
			decision, decided := session.Intent.DuplicateDecisions[action.TrackerID]
			if !decided && session.DuplicateDisposition == api.ReleaseWorkflowDuplicateBlock {
				continue
			}
			if decided && !compositeDuplicateReviewRemaining(current.Dupes, session, action.TrackerID, decision) {
				continue
			}
		}
		if action.TrackerID != "" &&
			!continuationActionBlocksAllLanesForMode(current, *action, TrackerDecisionModePostDupeGate) {
			continue
		}
		return action
	}
	return nil
}

func compositeDuplicateReviewRemaining(dupes *api.DupeAssessment, session *compositeUploadSession, trackerID api.TrackerID, decision api.DupeDecision) bool {
	if dupes == nil || decision != api.DupeDecisionIgnored {
		return false
	}
	for _, result := range dupes.Results {
		if result.TrackerID != trackerID {
			continue
		}
		if session.Intent.ExecutionMode != api.WorkflowExecutionModeDebug && result.RequiresStaffToken && !result.StaffTokenConfirmed &&
			session.Intent.StaffTokenConfirmations[trackerID] != dupes.ID {
			return true
		}
		return session.Confirm && slices.ContainsFunc(result.Questionnaire, func(field api.TrackerQuestionnaireRequirement) bool {
			return field.DuplicateOverrideInput && field.Kind == "text" && field.NeedsReview
		})
	}
	return false
}

func (m *Module) applyCompositeAutomaticPolicy(
	ctx context.Context,
	ownerID string,
	current CommandResult,
	session *compositeUploadSession,
	operationID api.WorkflowOperationID,
) (bool, error) {
	if trackerIDs, changed := compositeUploadTrackerRemovalUpdate(current, session); changed {
		return true, m.updateCompositeIntent(ctx, ownerID, current.Workflow.ID, current.Workflow.Revision, operationID, func(intent *api.WorkflowIntent) {
			intent.TrackerIDs = trackerIDs
		})
	}
	if current.Selection != nil && (session.DefaultProjection != nil || session.RequestedScreenshotCount != nil) {
		next := make(map[api.TrackerID]api.TrackerProjectionInstructions, len(session.Intent.ProjectionInstructions))
		maps.Copy(next, session.Intent.ProjectionInstructions)
		changed := false
		for _, trackerID := range current.Selection.TrackerIDs {
			merged := next[trackerID]
			before, fingerprintErr := api.CanonicalWorkflowFingerprint(next[trackerID])
			if fingerprintErr != nil {
				return false, fmt.Errorf("release workflow fingerprint current tracker defaults: %w", fingerprintErr)
			}
			if session.DefaultProjection != nil {
				merged = mergeCompositeProjectionDefaults(merged, *session.DefaultProjection)
			}
			if session.RequestedScreenshotCount != nil {
				merged.ScreenshotCount = cloneIntPointer(session.RequestedScreenshotCount)
				merged.ScreenshotCountIsDefault = session.RequestedScreenshotCountIsDefault
			}
			after, fingerprintErr := api.CanonicalWorkflowFingerprint(merged)
			if fingerprintErr != nil {
				return false, fmt.Errorf("release workflow fingerprint merged tracker defaults: %w", fingerprintErr)
			}
			if before != after {
				next[trackerID] = merged
				changed = true
			}
		}
		if changed {
			return true, m.updateCompositeIntent(
				ctx,
				ownerID,
				current.Workflow.ID,
				current.Workflow.Revision,
				operationID,
				func(intent *api.WorkflowIntent) {
					intent.ProjectionInstructions = next
				},
			)
		}
	}
	if artifactIDs, err := m.compositeUploadExcessScreenshotIDs(ctx, ownerID, current, session, operationID); err != nil {
		return false, err
	} else if len(artifactIDs) > 0 {
		if _, err := m.execute(ctx, ownerID, SetMediaSelectionCommand{
			preserveAutomaticScreenshotSelection: session.RequestedScreenshotCountIsDefault,
			WorkflowID:                           current.Workflow.ID,
			ExpectedRevision:                     current.Workflow.Revision,
			Media:                                *current.Workflow.Media,
			ArtifactIDs:                          artifactIDs,
			Selected:                             false,
			IdempotencyKey: compositeUploadOperationKey(
				string(session.RequestFingerprint)+":trim-screenshots",
				uint64(current.Workflow.Revision),
			),
		}); err != nil {
			return false, fmt.Errorf("release workflow trim composite screenshots: %w", err)
		}
		return true, nil
	}
	if current.Dupes == nil || duplicateSearchModeChanged(current.Dupes, session.Intent.SkipRemoteDuplicates) {
		return false, nil
	}
	decisions := make(map[api.TrackerID]api.DupeDecision)
	onEvidence := session.DuplicateDisposition
	if onEvidence == api.ReleaseWorkflowDuplicateAsk {
		changed, err := m.ensureCompositeDuplicateReviewActions(ctx, ownerID, current, session, operationID)
		if err != nil || changed {
			return changed, err
		}
	}
	for _, result := range current.Dupes.Results {
		if result.Decision != api.DupeDecisionPending && result.Decision != api.DupeDecisionAccepted {
			continue
		}
		if _, exists := session.Intent.DuplicateDecisions[result.TrackerID]; exists {
			continue
		}
		if result.Decision == api.DupeDecisionAccepted && strictDupeResult(result) {
			continue
		}
		switch onEvidence {
		case api.ReleaseWorkflowDuplicateUpload:
			if result.RequiresStaffToken && session.Intent.ExecutionMode != api.WorkflowExecutionModeDebug {
				continue
			}
			decisions[result.TrackerID] = api.DupeDecisionIgnored
		case api.ReleaseWorkflowDuplicateBlock:
			decisions[result.TrackerID] = api.DupeDecisionAccepted
		case api.ReleaseWorkflowDuplicateAsk:
		}
	}
	if len(decisions) == 0 {
		return false, nil
	}
	return true, m.updateCompositeIntent(ctx, ownerID, current.Workflow.ID, current.Workflow.Revision, operationID, func(intent *api.WorkflowIntent) {
		if intent.DuplicateDecisions == nil {
			intent.DuplicateDecisions = make(map[api.TrackerID]api.DupeDecision)
		}
		maps.Copy(intent.DuplicateDecisions, decisions)
	})
}

func (m *Module) compositeUploadExcessScreenshotIDs(
	ctx context.Context,
	ownerID string,
	current CommandResult,
	session *compositeUploadSession,
	operationID api.WorkflowOperationID,
) ([]api.PublicResourceID, error) {
	if session.RequestedScreenshotCount == nil || current.Media == nil || current.Workflow.Media == nil ||
		session.Intent.Media == nil || session.Intent.Media.Selections != nil || len(session.Intent.Media.ManualFrames) > 0 ||
		session.Intent.MediaSelection != nil {
		return nil, nil
	}
	state, err := m.repository.Load(ctx, ownerID, current.Workflow.ID)
	if err != nil {
		return nil, fmt.Errorf("release workflow load composite media selection: %w", err)
	}
	if state.Workflow.Revision != current.Workflow.Revision || state.Composite == nil || state.Composite.ActiveOperationID != operationID {
		return nil, ErrRevisionConflict
	}
	targets, err := resolveDownstreamTrackerSet(&state, nil, downstreamStageMedia, m.clock.Now().UTC())
	if err != nil {
		if errors.Is(err, ErrInvalidTransition) {
			return nil, nil
		}
		return nil, err
	}
	return compositeUploadSelectedScreenshotExcess(current.Media.Artifacts, targets.Projections().Projections), nil
}

func compositeUploadSelectedScreenshotExcess(artifacts []api.MediaArtifact, projections []api.TrackerReleaseProjection) []api.PublicResourceID {
	required := 0
	var discLimits map[string]int
	var primaryDisc string
	for _, projection := range projections {
		required = max(required, projection.Artifacts.ScreenshotCount)
		if discs := projection.Artifacts.DiscScreenshots; discs != nil && len(discs.DiscIDs) > 1 {
			if discLimits == nil {
				discLimits = make(map[string]int, len(discs.DiscIDs))
				primaryDisc = discs.DiscIDs[0]
			}
			for _, discID := range discs.DiscIDs[1:] {
				discLimits[discID] = max(discLimits[discID], discs.AdditionalCount)
			}
		}
	}
	if discLimits != nil {
		discLimits[primaryDisc] = required
	}
	ordered := append([]api.MediaArtifact(nil), artifacts...)
	slices.SortStableFunc(ordered, func(left, right api.MediaArtifact) int {
		return cmp.Compare(left.Order, right.Order)
	})
	selected := make(map[string]int, len(discLimits))
	excess := make([]api.PublicResourceID, 0)
	for _, artifact := range ordered {
		if !artifact.Selected || artifact.Kind != api.MediaArtifactScreenshot ||
			artifact.Purpose != api.ScreenshotPurposeFinal || artifact.Source == "comparison" || artifact.PackMemberID != "" {
			continue
		}
		if discLimits == nil && artifact.AdditionalDisc {
			continue
		}
		lane, limit := "", required
		if len(discLimits) > 0 {
			lane, limit = artifact.DiscID, discLimits[artifact.DiscID]
		}
		selected[lane]++
		if selected[lane] > limit {
			excess = append(excess, artifact.ID)
		}
	}
	return excess
}

func compositeUploadTrackerRemovalUpdate(
	current CommandResult,
	session *compositeUploadSession,
) ([]api.TrackerID, bool) {
	if current.Selection == nil || len(session.RemoveTrackers) == 0 {
		return nil, false
	}
	trackerIDs := slices.DeleteFunc(append([]api.TrackerID(nil), current.Selection.TrackerIDs...), func(id api.TrackerID) bool {
		return slices.Contains(session.RemoveTrackers, id)
	})
	if len(trackerIDs) == len(current.Selection.TrackerIDs) ||
		slices.Equal(normalizeContinuationTrackerIDs(session.Intent.TrackerIDs), normalizeContinuationTrackerIDs(trackerIDs)) {
		return nil, false
	}
	return trackerIDs, true
}

func (m *Module) ensureCompositeDuplicateReviewActions(
	ctx context.Context,
	ownerID string,
	current CommandResult,
	session *compositeUploadSession,
	operationID api.WorkflowOperationID,
) (bool, error) {
	if current.Dupes == nil {
		return false, nil
	}
	trackerIDs := make([]api.TrackerID, 0)
	expiresAt := make(map[api.TrackerID]time.Time)
	for _, result := range current.Dupes.Results {
		if result.Decision != api.DupeDecisionAccepted || strictDupeResult(result) {
			continue
		}
		if _, decided := session.Intent.DuplicateDecisions[result.TrackerID]; decided {
			continue
		}
		if slices.ContainsFunc(current.Workflow.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionReviewDuplicates &&
				action.TrackerID == result.TrackerID &&
				action.Status == api.RequiredActionStatusPending
		}) {
			continue
		}
		trackerIDs = append(trackerIDs, result.TrackerID)
		expiresAt[result.TrackerID] = result.FreshUntil
	}
	if len(trackerIDs) == 0 {
		return false, nil
	}

	lock := m.commandLock(strings.TrimSpace(ownerID) + "\x00" + string(current.Workflow.ID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, current.Workflow.ID)
	if err != nil {
		return false, fmt.Errorf("release workflow load duplicate review actions: %w", err)
	}
	if state.Workflow.Revision != current.Workflow.Revision || state.Composite == nil ||
		state.Composite.ActiveOperationID != operationID {
		return false, ErrRevisionConflict
	}
	now := m.clock.Now().UTC()
	for _, trackerID := range trackerIDs {
		id, idErr := m.newID("action")
		if idErr != nil {
			return false, idErr
		}
		expiry := expiresAt[trackerID]
		state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, api.RequiredAction{
			ID:        api.RequiredActionID(id),
			Kind:      api.RequiredActionReviewDuplicates,
			Status:    api.RequiredActionStatusPending,
			TrackerID: trackerID,
			Prompt:    "Review duplicate evidence before continuing this tracker.",
			CreatedAt: now,
			ExpiresAt: &expiry,
		})
	}
	state.Workflow.Status = api.WorkflowStatusBlocked
	if err := m.saveCompositeMetadata(ctx, ownerID, &state); err != nil {
		return false, fmt.Errorf("release workflow save duplicate review actions: %w", err)
	}
	return true, nil
}

func mergeCompositeProjectionDefaults(
	current api.TrackerProjectionInstructions,
	defaults api.ReleaseWorkflowUploadTrackerProjection,
) api.TrackerProjectionInstructions {
	if defaults.UploadReleaseName.Present && !current.UploadReleaseName.Present {
		current.UploadReleaseName = defaults.UploadReleaseName
	}
	if defaults.AdditionalNames != nil {
		if current.AdditionalNames == nil {
			current.AdditionalNames = make(map[string]*string)
		}
		for key, value := range defaults.AdditionalNames {
			if _, exists := current.AdditionalNames[key]; !exists {
				current.AdditionalNames[key] = cloneStringPointer(value)
			}
		}
	}
	if defaults.Questionnaire != nil {
		if current.Questionnaire == nil {
			current.Questionnaire = make(map[string]*string)
		}
		for key, value := range defaults.Questionnaire {
			if _, exists := current.Questionnaire[key]; !exists {
				current.Questionnaire[key] = cloneStringPointer(value)
			}
		}
	}
	if defaults.Config.Anon != nil && current.TrackerConfig.Anon == nil {
		current.TrackerConfig.Anon = cloneBoolPointer(defaults.Config.Anon)
	}
	if defaults.Config.Draft != nil && current.TrackerConfig.Draft == nil {
		current.TrackerConfig.Draft = cloneBoolPointer(defaults.Config.Draft)
	}
	if defaults.Config.ModQ != nil && current.TrackerConfig.ModQ == nil {
		current.TrackerConfig.ModQ = cloneBoolPointer(defaults.Config.ModQ)
	}
	if defaults.Config.Channel != nil && current.TrackerConfig.Channel == nil {
		current.TrackerConfig.Channel = cloneStringPointer(defaults.Config.Channel)
	}
	if defaults.Site.TIK.Foreign != nil && current.TrackerSite.TIK.Foreign == nil {
		current.TrackerSite.TIK.Foreign = cloneBoolPointer(defaults.Site.TIK.Foreign)
	}
	if defaults.Site.TIK.Opera != nil && current.TrackerSite.TIK.Opera == nil {
		current.TrackerSite.TIK.Opera = cloneBoolPointer(defaults.Site.TIK.Opera)
	}
	if defaults.Site.TIK.Asian != nil && current.TrackerSite.TIK.Asian == nil {
		current.TrackerSite.TIK.Asian = cloneBoolPointer(defaults.Site.TIK.Asian)
	}
	if defaults.Site.TIK.DiscType != nil && current.TrackerSite.TIK.DiscType == nil {
		current.TrackerSite.TIK.DiscType = cloneStringPointer(defaults.Site.TIK.DiscType)
	}
	return current
}

func (m *Module) updateCompositeIntent(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expected api.WorkflowRevision,
	operationID api.WorkflowOperationID,
	update func(*api.WorkflowIntent),
) error {
	lock := m.commandLock(strings.TrimSpace(ownerID) + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return fmt.Errorf("release workflow load composite intent: %w", err)
	}
	if state.Workflow.Revision != expected || state.Composite == nil || state.Composite.ActiveOperationID != operationID {
		return ErrRevisionConflict
	}
	update(&state.Composite.Intent)
	if err := m.saveCompositeMetadata(ctx, ownerID, &state); err != nil {
		return fmt.Errorf("release workflow save composite intent: %w", err)
	}
	return nil
}

var compositeUploadStages = []struct {
	ID    string
	Label string
}{
	{ID: "prepare", Label: "Prepare release"},
	{ID: "project-trackers", Label: "Project trackers"},
	{ID: "preflight-trackers", Label: "Preflight trackers"},
	{ID: "check-duplicates", Label: "Check duplicates"},
	{ID: "decide-duplicates", Label: "Resolve duplicate decisions"},
	{ID: "capture-media", Label: "Capture or select media"},
	{ID: "analyze-hdr", Label: "Analyze HDR10+ when requested"},
	{ID: "prepare-image-requirements", Label: "Host images"},
	{ID: "generate-descriptions", Label: "Generate descriptions"},
	{ID: "review-uploads", Label: "Prepare upload review"},
	{ID: "execute-uploads", Label: "Execute upload or finish dry-run"},
}

func (m *Module) reportCompositeStage(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	current CommandResult,
	stage string,
	status api.StageStatus,
	stageProgress int,
) {
	_, _ = m.mutateOperation(ctx, ownerID, workflowID, operationID, func(operation *api.WorkflowOperationStatus) {
		items, completedUnits := compositeUploadProgressItems(current, stage, status, stageProgress)
		operation.Items = items
		operation.Phase = stage
		operation.Total = len(compositeUploadStages) * 100
		operation.Completed = min(operation.Total, completedUnits)
		operation.Progress = operation.Completed * 100 / operation.Total
		operation.Message = compositeUploadStageLabel(stage)
	})
}

func compositeUploadProgressItems(
	current CommandResult,
	active string,
	activeStatus api.StageStatus,
	activeProgress int,
) ([]api.WorkflowOperationItem, int) {
	completed := compositeCompletedStageCount(current)
	items := make([]api.WorkflowOperationItem, 0, len(compositeUploadStages))
	completedUnits := 0
	for index, stage := range compositeUploadStages {
		status := api.StageStatusPending
		progress := 0
		switch {
		case index < completed:
			status = api.StageStatusCompleted
			progress = 100
		case stage.ID == active:
			status = activeStatus
			progress = min(100, max(0, activeProgress))
		}
		items = append(items, api.WorkflowOperationItem{
			ID:        stage.ID,
			Kind:      "upload_stage",
			Label:     stage.Label,
			Phase:     stage.ID,
			Status:    status,
			Completed: progress,
			Total:     100,
		})
		completedUnits += progress
	}
	return items, completedUnits
}

func compositeCompletedStageCount(current CommandResult) int {
	switch {
	case current.UploadResult != nil || current.DryRun != nil:
		return 11
	case current.Descriptions != nil:
		return 9
	case current.Media != nil && mediaRequirementsPrepared(current.Media):
		return 8
	case current.HDRAnalysis != nil && current.HDRAnalysis.Status == api.StageStatusCompleted:
		return 7
	case current.Media != nil:
		return 6
	case current.Dupes != nil && duplicateDecisionsComplete(current.Dupes):
		return 5
	case current.Dupes != nil:
		return 4
	case current.Preflight != nil:
		return 3
	case current.Projections != nil:
		return 2
	case current.Release != nil:
		return 1
	default:
		return 0
	}
}

func compositeUploadStageLabel(stage string) string {
	for _, candidate := range compositeUploadStages {
		if candidate.ID == stage {
			return candidate.Label
		}
	}
	return "Upload"
}

func compositeUploadInitialItems() []api.WorkflowOperationItem {
	items, _ := compositeUploadProgressItems(CommandResult{}, "", api.StageStatusPending, 0)
	return items
}

// compositeUploadTerminalStatus maps the continuation outcome to the retained operation status.
// Superseded actions for accepted in-client matches do not block that operation.
func compositeUploadTerminalStatus(result CommandResult) api.StageStatus {
	if slices.ContainsFunc(result.Continuation.RequiredActions, func(action api.RequiredAction) bool {
		return action.Status == api.RequiredActionStatusPending && !strictDuplicateForTracker(result.Dupes, action.TrackerID)
	}) {
		return api.StageStatusBlocked
	}
	if result.UploadResult != nil {
		return api.StageStatusExecuted
	}
	if result.DryRun != nil {
		return api.StageStatusCompleted
	}
	if compositeUploadTerminalDuplicateResult(result) {
		return api.StageStatusCompleted
	}
	terminalProjection := result
	terminalProjection.Operation = nil
	disposition := projectWorkflowContinuation(terminalProjection).Disposition
	switch disposition {
	case api.WorkflowDispositionNeedsAction:
		return api.StageStatusBlocked
	case api.WorkflowDispositionPartial:
		return api.StageStatusPartial
	case api.WorkflowDispositionFailed:
		return api.StageStatusFailed
	case api.WorkflowDispositionCanceled:
		return api.StageStatusCanceled
	case api.WorkflowDispositionSucceeded, api.WorkflowDispositionNone:
		if result.Workflow.AllSelectedTrackersAlreadyUploaded() {
			return api.StageStatusCompleted
		}
		return api.StageStatusFailed
	}
	return api.StageStatusFailed
}

// compositeUploadTerminalDuplicateResult recognizes accepted duplicates as a completed
// composite outcome, although the lane reducer marks non-uploadable duplicate lanes failed.
// Completion records the duplicate decision; it does not claim a tracker upload.
func compositeUploadTerminalDuplicateResult(result CommandResult) bool {
	if result.Selection == nil || result.Dupes == nil || len(result.Selection.TrackerIDs) == 0 {
		return false
	}
	descriptor := compositeUploadResult(result)
	if descriptor == nil || descriptor.Kind != api.WorkflowOperationResultDupes {
		return false
	}
	return !slices.ContainsFunc(result.Selection.TrackerIDs, func(trackerID api.TrackerID) bool {
		return !slices.ContainsFunc(result.Dupes.Results, func(assessment api.TrackerDupeAssessment) bool {
			return assessment.TrackerID == trackerID && assessment.Decision == api.DupeDecisionAccepted
		})
	})
}

// compositeUploadResult identifies a completed upload or dry run, an already-uploaded
// workflow, or duplicate evidence without pending actions. It returns nil when no
// terminal result is available.
func compositeUploadResult(result CommandResult) *api.WorkflowOperationResult {
	switch {
	case result.Workflow.AllSelectedTrackersAlreadyUploaded():
		return &api.WorkflowOperationResult{
			Kind:             api.WorkflowOperationResultAlreadyUploaded,
			WorkflowRevision: result.Workflow.Revision,
			RefID:            string(result.Workflow.ID),
			RefRevision:      result.Workflow.Revision,
		}
	case result.UploadResult != nil:
		return &api.WorkflowOperationResult{
			Kind:             api.WorkflowOperationResultUpload,
			WorkflowRevision: result.Workflow.Revision,
			RefID:            string(result.UploadResult.ID),
			RefRevision:      result.UploadResult.Revision,
		}
	case result.DryRun != nil:
		return &api.WorkflowOperationResult{
			Kind:             api.WorkflowOperationResultDryRun,
			WorkflowRevision: result.Workflow.Revision,
			RefID:            string(result.DryRun.ID),
			RefRevision:      result.DryRun.Revision,
		}
	case result.Dupes != nil && !slices.ContainsFunc(result.Continuation.RequiredActions, func(action api.RequiredAction) bool {
		return (action.Status == "" || action.Status == api.RequiredActionStatusPending) &&
			!strictDuplicateForTracker(result.Dupes, action.TrackerID)
	}):
		return &api.WorkflowOperationResult{
			Kind:             api.WorkflowOperationResultDupes,
			WorkflowRevision: result.Workflow.Revision,
			RefID:            string(result.Dupes.ID),
			RefRevision:      result.Dupes.Revision,
		}
	default:
		return nil
	}
}

func compositeUploadFeedbackActionKind(kind api.ReleaseWorkflowUploadFeedbackKind) api.RequiredActionKind {
	switch kind {
	case api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection:
		return api.RequiredActionSelectTorrentSource
	case api.ReleaseWorkflowUploadFeedbackPlaylistSelection:
		return api.RequiredActionSelectPlaylist
	case api.ReleaseWorkflowUploadFeedbackMetadataSelection:
		return api.RequiredActionSelectMetadata
	case api.ReleaseWorkflowUploadFeedbackRescanConfirmation:
		return api.RequiredActionConfirmRescan
	case legacyTrackerAuthFeedbackKind:
		return legacyTrackerAuthActionKind
	case legacyTrackerTwoFactorFeedbackKind:
		return legacyTrackerTwoFactorActionKind
	case api.ReleaseWorkflowUploadFeedbackTrackerInput:
		return api.RequiredActionProvideTrackerInput
	case api.ReleaseWorkflowUploadFeedbackQuestionnaire:
		return api.RequiredActionAnswerQuestionnaire
	case api.ReleaseWorkflowUploadFeedbackRuleAuthorization:
		return api.RequiredActionAuthorizeRules
	case api.ReleaseWorkflowUploadFeedbackTrackerPreparation:
		return api.RequiredActionResolveTrackerPreparation
	case api.ReleaseWorkflowUploadFeedbackDuplicateReview:
		return api.RequiredActionReviewDuplicates
	case api.ReleaseWorkflowUploadFeedbackTrackerApproval:
		return api.RequiredActionApproveTrackers
	case api.ReleaseWorkflowUploadFeedbackComparisonApproval:
		return api.RequiredActionReviewComparisons
	case api.ReleaseWorkflowUploadFeedbackUploadApproval: //nolint:staticcheck // Map retained v1 feedback for explicit rejection.
		return api.RequiredActionApproveUpload //nolint:staticcheck // Retained v1 action mapping.
	case api.ReleaseWorkflowUploadFeedbackReprepare:
		return api.RequiredActionReprepare
	case api.ReleaseWorkflowUploadFeedbackReconciliation:
		return api.RequiredActionReconcileSubmission
	}
	return ""
}

func normalizedCompositeFeedback(feedback api.ReleaseWorkflowUploadFeedback) compositeUploadFeedbackResponse {
	response := compositeUploadFeedbackResponse{Kind: feedback.Response.Kind}
	switch feedback.Response.Kind {
	case api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection:
		response.SelectedValues = []string{feedback.Response.TorrentSourceSelection.Selection}
	case api.ReleaseWorkflowUploadFeedbackPlaylistSelection:
		response.SelectedValues = cloneTrimmedStrings(feedback.Response.PlaylistSelection.Selected)
		response.UseAll = feedback.Response.PlaylistSelection.UseAll
	case api.ReleaseWorkflowUploadFeedbackMetadataSelection:
		response.SelectedValues = cloneTrimmedStrings(feedback.Response.MetadataSelection.SelectedValues)
		response.Facts = feedback.Response.MetadataSelection.Facts
	case api.ReleaseWorkflowUploadFeedbackRescanConfirmation:
		response.Confirmed = feedback.Response.RescanConfirmation.Confirmed
	case legacyTrackerAuthFeedbackKind,
		legacyTrackerTwoFactorFeedbackKind:
		// Deprecated auth feedback is rejected before durable normalization.
	case api.ReleaseWorkflowUploadFeedbackTrackerInput:
		response.TrackerID = normalizeCompositeTrackerID(feedback.Response.TrackerInput.TrackerID)
		projection := feedback.Response.TrackerInput.Projection
		response.Projection = &projection
	case api.ReleaseWorkflowUploadFeedbackQuestionnaire:
		response.TrackerID = normalizeCompositeTrackerID(feedback.Response.Questionnaire.TrackerID)
		response.Questionnaire = cloneStringPointerMap(feedback.Response.Questionnaire.Answers)
	case api.ReleaseWorkflowUploadFeedbackRuleAuthorization:
		response.Confirmed = feedback.Response.RuleAuthorization.Confirmed
	case api.ReleaseWorkflowUploadFeedbackTrackerPreparation:
		response.Confirmed = feedback.Response.TrackerPreparation.Confirmed
	case api.ReleaseWorkflowUploadFeedbackDuplicateReview:
		response.TrackerID = normalizeCompositeTrackerID(feedback.Response.DuplicateReview.TrackerID)
		response.DuplicateDecision = feedback.Response.DuplicateReview.Decision
		response.Confirmed = feedback.Response.DuplicateReview.StaffTokenConfirmed
	case api.ReleaseWorkflowUploadFeedbackTrackerApproval:
		response.Confirmed = feedback.Response.TrackerApproval.Confirmed
		response.TrackerIDs = normalizeContinuationTrackerIDs(feedback.Response.TrackerApproval.TrackerIDs)
	case api.ReleaseWorkflowUploadFeedbackComparisonApproval:
		response.Confirmed = feedback.Response.ComparisonApproval.Confirmed
		response.ExpectedFingerprint = feedback.Response.ComparisonApproval.ExpectedFingerprint
	case api.ReleaseWorkflowUploadFeedbackUploadApproval: //nolint:staticcheck // Normalize retained v1 feedback before explicit rejection.
		response.Confirmed = feedback.Response.UploadApproval.Confirmed //nolint:staticcheck // Retained v1 decoding compatibility.
		response.TrackerIDs = normalizeContinuationTrackerIDs(
			feedback.Response.UploadApproval.TrackerIDs, //nolint:staticcheck // Retained v1 decoding compatibility.
		)
	case api.ReleaseWorkflowUploadFeedbackReprepare:
		response.Confirmed = feedback.Response.Reprepare.Confirmed
		response.Preparation = feedback.Response.Reprepare.Preparation
	case api.ReleaseWorkflowUploadFeedbackReconciliation:
		response.Reconciliation = feedback.Response.Reconciliation.Selection
	}
	return response
}

func normalizeCompositeTrackerID(value api.TrackerID) api.TrackerID {
	return api.TrackerID(strings.ToUpper(strings.TrimSpace(string(value))))
}

// SubmitUploadFeedback validates exact action authority, idempotently applies
// one response, and starts the resumed composite operation.
func (m *Module) SubmitUploadFeedback(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	feedback api.ReleaseWorkflowUploadFeedback,
) (CommandResult, error) {
	if feedback.Response.Kind == legacyTrackerAuthFeedbackKind ||
		feedback.Response.Kind == legacyTrackerTwoFactorFeedbackKind {
		return CommandResult{}, deprecatedAuthFeedbackError()
	}
	if err := feedback.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow upload feedback: %w", err)
	}
	if feedback.Action.WorkflowRevision == 0 {
		return CommandResult{}, ErrRevisionConflict
	}
	response := normalizedCompositeFeedback(feedback)
	feedbackCommand := applyCompositeUploadFeedbackCommand{
		WorkflowID:       workflowID,
		ExpectedRevision: feedback.Action.WorkflowRevision,
		ActionID:         feedback.Action.ID,
		Response:         response,
		IdempotencyKey:   feedback.IdempotencyKey,
	}
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow load upload feedback receipt: %w", err)
	}
	fingerprint, err := acceptedCommandFingerprint(feedbackCommand)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint upload feedback: %w", err)
	}
	receiptKey := commandReceiptKey(feedbackCommand.commandName(), feedback.IdempotencyKey, fingerprint)
	receipt, retained := state.Receipts[receiptKey]
	// Older synchronous answers used the request revision; the worker's
	// internal receipt uses its bound revision and is replayed via Start.
	if response.Kind == api.ReleaseWorkflowUploadFeedbackTrackerPreparation && (!retained || receipt.Fingerprint != fingerprint) {
		return m.startCompositePreparationDecision(ctx, ownerID, state, feedbackCommand)
	}
	if retained {
		if receipt.Fingerprint != fingerprint {
			return CommandResult{}, ErrIdempotencyConflict
		}
		if state.Composite == nil {
			return CommandResult{}, fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
		}
		if state.Workflow.Status == api.WorkflowStatusCanceled {
			return m.Current(ctx, ownerID, workflowID)
		}
		compositeReceipt, retained := state.Composite.FeedbackReceipts[feedback.IdempotencyKey]
		if !retained {
			return m.Current(ctx, ownerID, workflowID)
		}
		operation, startErr := m.Start(ctx, ownerID, CompositeUploadCommand{
			WorkflowID:         workflowID,
			ExpectedRevision:   compositeReceipt.Revision,
			SessionFingerprint: state.Composite.RequestFingerprint,
			Goal:               state.Composite.Goal,
			IdempotencyKey:     compositeUploadOperationKey(feedback.IdempotencyKey, compositeReceipt.Sequence),
		})
		if startErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow replay composite upload feedback: %w", startErr)
		}
		current, currentErr := m.Current(ctx, ownerID, workflowID)
		if currentErr != nil {
			return CommandResult{}, currentErr
		}
		current.Operation = &operation
		return current, nil
	}
	if err := m.requireOperationOwnership(ctx, ownerID, workflowID); err != nil {
		return CommandResult{}, err
	}
	current, err := m.Current(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, err
	}
	if current.Workflow.Revision != feedback.Action.WorkflowRevision {
		return CommandResult{}, ErrRevisionConflict
	}
	actionIndex := slices.IndexFunc(current.Continuation.RequiredActions, func(action api.RequiredAction) bool {
		return action.ID == feedback.Action.ID && action.Status == api.RequiredActionStatusPending
	})
	if actionIndex < 0 {
		return CommandResult{}, fmt.Errorf("%w: upload feedback action is stale", ErrRevisionConflict)
	}
	action := current.Continuation.RequiredActions[actionIndex]
	if action.WorkflowRevision != current.Workflow.Revision {
		return CommandResult{}, fmt.Errorf("%w: upload feedback action revision is stale", ErrRevisionConflict)
	}
	if action.ExpiresAt != nil && !action.ExpiresAt.After(m.clock.Now().UTC()) {
		return CommandResult{}, fmt.Errorf("%w: upload feedback action expired", ErrRevisionConflict)
	}
	if action.Kind != compositeUploadFeedbackActionKind(feedback.Response.Kind) && !duplicateQuestionnaireFeedbackAllowed(current, action, response) {
		return CommandResult{}, fmt.Errorf("%w: upload feedback kind does not match action", ErrInvalidTransition)
	}
	if err := validateCompositeFeedbackAction(action, response); err != nil {
		return CommandResult{}, err
	}
	feedbackCommand.ExpectedRevision = current.Workflow.Revision
	result, err := m.execute(ctx, ownerID, feedbackCommand)
	if err != nil {
		return CommandResult{}, err
	}
	if result.Workflow.Status == api.WorkflowStatusCanceled {
		return m.Current(ctx, ownerID, workflowID)
	}
	state, err = m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow reload feedback session: %w", err)
	}
	if state.Composite == nil {
		return CommandResult{}, fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
	}
	operation, err := m.Start(ctx, ownerID, CompositeUploadCommand{
		WorkflowID:         workflowID,
		ExpectedRevision:   result.Workflow.Revision,
		SessionFingerprint: state.Composite.RequestFingerprint,
		Goal:               state.Composite.Goal,
		IdempotencyKey:     compositeUploadOperationKey(feedback.IdempotencyKey, state.Composite.FeedbackSequence),
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resume composite upload: %w", err)
	}
	current, err = m.Current(ctx, ownerID, operation.WorkflowID)
	if err != nil {
		return CommandResult{}, err
	}
	current.Operation = &operation
	return current, nil
}

// startCompositePreparationDecision gives the answer a durable operation before
// it consumes the old private plan or admits any client effect.
func (m *Module) startCompositePreparationDecision(
	ctx context.Context, ownerID string, state State, decision applyCompositeUploadFeedbackCommand,
) (CommandResult, error) {
	if state.Composite == nil {
		return CommandResult{}, fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
	}
	command := CompositeUploadCommand{
		WorkflowID:          decision.WorkflowID,
		ExpectedRevision:    decision.ExpectedRevision,
		SessionFingerprint:  state.Composite.RequestFingerprint,
		Goal:                state.Composite.Goal,
		IdempotencyKey:      compositeUploadOperationKey(decision.IdempotencyKey+":preparation", 0),
		PreparationDecision: &decision,
	}
	operation, err := m.Start(ctx, ownerID, command)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow start tracker preparation decision: %w", err)
	}
	current, err := m.Current(ctx, ownerID, operation.WorkflowID)
	if err != nil {
		return CommandResult{}, err
	}
	current.Operation = &operation
	return current, nil
}

func validateCompositeFeedbackAction(action api.RequiredAction, response compositeUploadFeedbackResponse) error {
	if response.TrackerID != "" && action.TrackerID != "" && response.TrackerID != action.TrackerID {
		return fmt.Errorf("%w: feedback tracker does not match action", ErrInvalidTransition)
	}
	if len(response.SelectedValues) > 0 && len(action.Options) > 0 {
		for _, selected := range response.SelectedValues {
			if !slices.ContainsFunc(action.Options, func(option api.RequiredActionOption) bool {
				return option.Value == selected
			}) {
				return fmt.Errorf("%w: feedback option is not available", ErrInvalidTransition)
			}
		}
	}
	if len(response.TrackerIDs) > 0 && len(action.Options) > 0 {
		for _, trackerID := range response.TrackerIDs {
			if !slices.ContainsFunc(action.Options, func(option api.RequiredActionOption) bool {
				return option.Value == string(trackerID)
			}) {
				return fmt.Errorf("%w: feedback tracker %s is not available", ErrInvalidTransition, trackerID)
			}
		}
	}
	return nil
}

func (m *Module) applyCompositeUploadFeedback(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command applyCompositeUploadFeedbackCommand,
) (CommandResult, error) {
	if state.Composite == nil {
		return CommandResult{}, fmt.Errorf("%w: composite upload session is unavailable", ErrInvalidTransition)
	}
	index := slices.IndexFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.ID == command.ActionID && action.Status == api.RequiredActionStatusPending
	})
	var (
		action api.RequiredAction
	)
	switch {
	case index >= 0:
		action = state.Workflow.RequiredActions[index]
	case command.Response.Kind == api.ReleaseWorkflowUploadFeedbackTrackerApproval:
		projected, _, err := projectedTrackerApprovalAction(state, now)
		if err != nil {
			return CommandResult{}, err
		}
		if projected == nil || projected.ID != command.ActionID {
			return CommandResult{}, fmt.Errorf("%w: upload feedback action is stale", ErrRevisionConflict)
		}
		action = *projected
	default:
		return CommandResult{}, fmt.Errorf("%w: upload feedback action is stale", ErrRevisionConflict)
	}
	resolvedByCommand := false
	reproject := false
	var result CommandResult
	if action.Kind == api.RequiredActionReconcileSubmission {
		if _, err := m.resolveAction(ctx, ownerID, state, nextRevision, now, ResolveActionCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			Answer: api.RequiredActionAnswer{
				ActionID:         action.ID,
				WorkflowRevision: command.ExpectedRevision,
				SelectedValues:   []string{command.Response.Reconciliation},
			},
			IdempotencyKey: command.IdempotencyKey,
		}); err != nil {
			return CommandResult{}, err
		}
		resolvedByCommand = true
	}
	switch command.Response.Kind {
	case api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection:
		if action.Kind != api.RequiredActionSelectTorrentSource {
			return CommandResult{}, fmt.Errorf("%w: torrent source feedback does not match action", ErrInvalidTransition)
		}
		resolved, err := m.resolveAction(ctx, ownerID, state, nextRevision, now, ResolveActionCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			Answer: api.RequiredActionAnswer{
				ActionID:         action.ID,
				WorkflowRevision: command.ExpectedRevision,
				SelectedValues:   command.Response.SelectedValues,
			},
			IdempotencyKey: command.IdempotencyKey,
		})
		if err != nil {
			return CommandResult{}, err
		}
		result = resolved
		resolvedByCommand = true
	case api.ReleaseWorkflowUploadFeedbackComparisonApproval:
		if !command.Response.Confirmed || state.Workflow.Media == nil {
			return CommandResult{}, fmt.Errorf("%w: comparison approval requires retained media and explicit confirmation", ErrInvalidTransition)
		}
		approved, err := m.editComparisons(ctx, ownerID, state, nextRevision, now, EditComparisonsCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			Media:            state.Workflow.Media,
			Instructions:     api.ComparisonInstructions{Action: "approve", ExpectedFingerprint: command.Response.ExpectedFingerprint},
			IdempotencyKey:   command.IdempotencyKey,
		})
		if err != nil {
			return CommandResult{}, err
		}
		result = approved
		resolvedByCommand = true
	case api.ReleaseWorkflowUploadFeedbackPlaylistSelection:
		if state.Composite.Intent.Preparation == nil {
			return CommandResult{}, fmt.Errorf("%w: preparation intent is unavailable", ErrInvalidTransition)
		}
		state.Composite.Intent.Preparation.Instructions.Playlist = api.PlaylistInstruction{
			Set:      true,
			Selected: append([]string(nil), command.Response.SelectedValues...),
			UseAll:   command.Response.UseAll,
		}
		state.Composite.Intent.Preparation.Force = true
		instructions := state.Composite.Intent.Preparation.Instructions
		state.Composite.Intent.FactInstructions = &instructions
	case api.ReleaseWorkflowUploadFeedbackMetadataSelection:
		if command.Response.Facts != nil {
			instructions, err := compositeUploadFactInstructions(*command.Response.Facts, nil)
			if err != nil {
				return CommandResult{}, err
			}
			if state.Composite.Intent.Preparation == nil {
				return CommandResult{}, fmt.Errorf("%w: preparation intent is unavailable", ErrInvalidTransition)
			}
			state.Composite.Intent.Preparation.Instructions = instructions
			state.Composite.Intent.Preparation.Force = true
			state.Composite.Intent.FactInstructions = &instructions
		} else {
			if len(command.Response.SelectedValues) != 1 || state.Composite.Intent.Preparation == nil {
				return CommandResult{}, fmt.Errorf(
					"%w: metadata feedback requires one retained candidate or replacement facts",
					ErrInvalidTransition,
				)
			}
			state.Composite.Intent.Preparation.Instructions.Bluray = &api.BluraySelection{Mode: "manual", Release: command.Response.SelectedValues[0]}
			state.Composite.Intent.Preparation.Force = true
			instructions := state.Composite.Intent.Preparation.Instructions
			state.Composite.Intent.FactInstructions = &instructions
		}
	case api.ReleaseWorkflowUploadFeedbackRescanConfirmation:
		state.Composite.Intent.Preparation.Controls.ConfirmBDMVRescan = true
		state.Composite.Intent.Preparation.Force = true
	case legacyTrackerAuthFeedbackKind,
		legacyTrackerTwoFactorFeedbackKind:
		return CommandResult{}, deprecatedAuthFeedbackError()
	case api.ReleaseWorkflowUploadFeedbackTrackerInput:
		if command.Response.Projection != nil {
			if state.Composite.Intent.ProjectionInstructions == nil {
				state.Composite.Intent.ProjectionInstructions = make(map[api.TrackerID]api.TrackerProjectionInstructions)
			}
			mapped := compositeUploadProjectionInstructions(map[api.TrackerID]api.ReleaseWorkflowUploadTrackerProjection{
				command.Response.TrackerID: *command.Response.Projection,
			})
			instruction := mapped[command.Response.TrackerID]
			if state.Composite.RequestedScreenshotCount != nil {
				instruction.ScreenshotCount = cloneIntPointer(state.Composite.RequestedScreenshotCount)
				instruction.ScreenshotCountIsDefault = state.Composite.RequestedScreenshotCountIsDefault
			}
			state.Composite.Intent.ProjectionInstructions[command.Response.TrackerID] = instruction
			var projections *api.TrackerReleaseProjectionSet
			if state.Workflow.TrackerProjections != nil {
				projections = currentSnapshot(state.Projections, state.Workflow.TrackerProjections.ID)
			}
			if _, ok := releaseNameConfirmationAction(projections, action.ID); ok {
				confirmed := true
				reviewedName := instruction.UploadReleaseName.Value
				reviewed, err := m.resolveAction(ctx, ownerID, state, nextRevision, now, ResolveActionCommand{
					WorkflowID:       command.WorkflowID,
					ExpectedRevision: command.ExpectedRevision,
					Answer: api.RequiredActionAnswer{
						ActionID:         action.ID,
						WorkflowRevision: command.ExpectedRevision,
						TextValue:        &reviewedName,
						Confirmed:        &confirmed,
					},
					IdempotencyKey: command.IdempotencyKey,
				})
				if err != nil {
					return CommandResult{}, err
				}
				reviewedInstruction, ok := reviewed.ProjectionInstructions.Instructions[command.Response.TrackerID]
				if !ok {
					return CommandResult{}, fmt.Errorf("%w: reviewed tracker name instructions are unavailable", ErrInvalidTransition)
				}
				instruction.UploadReleaseName = reviewedInstruction.UploadReleaseName
				instruction.ConfirmedNameFingerprint = reviewedInstruction.ConfirmedNameFingerprint
				state.Composite.Intent.ProjectionInstructions[command.Response.TrackerID] = instruction
				resolvedByCommand = true
			} else {
				reproject = true
			}
		}
	case api.ReleaseWorkflowUploadFeedbackQuestionnaire:
		if state.Composite.Intent.ProjectionInstructions == nil {
			state.Composite.Intent.ProjectionInstructions = make(map[api.TrackerID]api.TrackerProjectionInstructions)
		}
		instruction := state.Composite.Intent.ProjectionInstructions[command.Response.TrackerID]
		instruction.Questionnaire = cloneStringPointerMap(command.Response.Questionnaire)
		state.Composite.Intent.ProjectionInstructions[command.Response.TrackerID] = instruction
		reproject = true
	case api.ReleaseWorkflowUploadFeedbackDuplicateReview:
		if state.Composite.Intent.DuplicateDecisions == nil {
			state.Composite.Intent.DuplicateDecisions = make(map[api.TrackerID]api.DupeDecision)
		}
		trackerID := command.Response.TrackerID
		if trackerID == "" {
			trackerID = action.TrackerID
		}
		state.Composite.Intent.DuplicateDecisions[trackerID] = command.Response.DuplicateDecision
		if state.Composite.Intent.StaffTokenConfirmations == nil {
			state.Composite.Intent.StaffTokenConfirmations = make(map[api.TrackerID]api.DupeAssessmentID)
		}
		delete(state.Composite.Intent.StaffTokenConfirmations, trackerID)
		if command.Response.Confirmed && state.Workflow.Dupes != nil {
			state.Composite.Intent.StaffTokenConfirmations[trackerID] = state.Workflow.Dupes.ID
		}
	case api.ReleaseWorkflowUploadFeedbackTrackerApproval:
		if state.Workflow.Dupes == nil {
			return CommandResult{}, fmt.Errorf("%w: duplicate assessment is unavailable", ErrRevisionConflict)
		}
		approved, err := m.approveTrackers(state, nextRevision, now, ApproveTrackersCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			Approval: api.TrackerApproval{
				ActionID:         action.ID,
				Dupes:            *state.Workflow.Dupes,
				InputFingerprint: state.Dupes[state.Workflow.Dupes.ID].InputFingerprint,
				TrackerIDs:       append([]api.TrackerID(nil), command.Response.TrackerIDs...),
			},
			IdempotencyKey: command.IdempotencyKey,
		})
		if err != nil {
			return CommandResult{}, err
		}
		result = approved
		resolvedByCommand = true
	case api.ReleaseWorkflowUploadFeedbackUploadApproval: //nolint:staticcheck // Reject retained v1 feedback explicitly.
		return CommandResult{}, fmt.Errorf("%w: final upload approval is no longer accepted", ErrInvalidTransition)
	case api.ReleaseWorkflowUploadFeedbackReprepare:
		if command.Response.Preparation != nil {
			instructions, err := compositeUploadFactInstructions(command.Response.Preparation.Facts, nil)
			if err != nil {
				return CommandResult{}, err
			}
			state.Composite.Intent.Preparation.Instructions = instructions
			state.Composite.Intent.Preparation.Policy = api.PreparationPolicy{
				KeepFolder: optionalBool(command.Response.Preparation.Policy.KeepFolder),
				KeepImages: optionalBool(command.Response.Preparation.Policy.KeepImages),
				OnlyID:     optionalBool(command.Response.Preparation.Policy.OnlyID),
			}
			state.Composite.Intent.FactInstructions = &instructions
		}
		state.Composite.Intent.Preparation.Force = true
	case api.ReleaseWorkflowUploadFeedbackRuleAuthorization:
		if command.Response.Confirmed || isModifiedReleaseAction(action) {
			confirmed := command.Response.Confirmed
			if _, err := m.resolveAction(ctx, ownerID, state, nextRevision, now, ResolveActionCommand{
				WorkflowID:       command.WorkflowID,
				ExpectedRevision: command.ExpectedRevision,
				Answer: api.RequiredActionAnswer{
					ActionID:         action.ID,
					WorkflowRevision: command.ExpectedRevision,
					Confirmed:        &confirmed,
				},
				IdempotencyKey: command.IdempotencyKey,
			}); err != nil {
				return CommandResult{}, err
			}
			resolvedByCommand = true
			break
		}
		trackerID := normalizeCompositeTrackerID(action.TrackerID)
		if trackerID == "" {
			return CommandResult{}, fmt.Errorf("%w: tracker rule rejection requires tracker ID", ErrInvalidTransition)
		}
		if !slices.Contains(state.Composite.RemoveTrackers, trackerID) {
			state.Composite.RemoveTrackers = append(state.Composite.RemoveTrackers, trackerID)
		}
		logging.FromContext(ctx, m.logger).Infof("release workflow: declined tracker rule override tracker=%s decision=skip", trackerID)
	case api.ReleaseWorkflowUploadFeedbackTrackerPreparation:
		if action.Kind != api.RequiredActionResolveTrackerPreparation || action.WorkflowRevision != state.Workflow.Revision ||
			(action.ExpiresAt != nil && !action.ExpiresAt.After(now)) {
			return CommandResult{}, fmt.Errorf("%w: upload preparation action is stale", ErrRevisionConflict)
		}
		confirmed := command.Response.Confirmed
		resolved, err := m.resolveAction(ctx, ownerID, state, nextRevision, now, ResolveActionCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			Answer: api.RequiredActionAnswer{
				ActionID:         action.ID,
				WorkflowRevision: command.ExpectedRevision,
				Confirmed:        &confirmed,
			},
			IdempotencyKey: command.IdempotencyKey,
		})
		if err != nil {
			return CommandResult{}, err
		}
		result = resolved
		resolvedByCommand = true
	case api.ReleaseWorkflowUploadFeedbackReconciliation:
	}
	if reproject {
		if state.Workflow.Selection == nil || state.Workflow.TrackerProjections == nil {
			return CommandResult{}, fmt.Errorf("%w: tracker feedback projection authority is unavailable", ErrInvalidTransition)
		}
		// Rebuild actions while the prior projection still owns name and rule
		// acknowledgements. Its duplicate and upload authority is invalidated.
		projections := state.Projections[state.Workflow.TrackerProjections.ID]
		state.PendingDuplicateReuse = nil
		if action.Kind == api.RequiredActionReviewDuplicates && command.Response.Kind == api.ReleaseWorkflowUploadFeedbackQuestionnaire &&
			state.Workflow.Dupes != nil {
			state.PendingDuplicateReuse = &PendingDuplicateReuse{Assessment: *state.Workflow.Dupes, QuestionnaireOnly: true}
		}
		state.Composite.Intent.StaffTokenConfirmations = nil
		state.Composite.Intent.DuplicateDecisions = make(map[api.TrackerID]api.DupeDecision, len(state.Composite.DuplicateAllowUpload))
		for _, trackerID := range state.Composite.DuplicateAllowUpload {
			state.Composite.Intent.DuplicateDecisions[trackerID] = api.DupeDecisionIgnored
		}
		if _, err := m.projectTrackersWithRuleAuthorizations(ctx, ownerID, state, nextRevision, now, ProjectTrackersCommand{
			WorkflowID:       command.WorkflowID,
			ExpectedRevision: command.ExpectedRevision,
			TrackerIDs:       state.Selections[state.Workflow.Selection.ID].TrackerIDs,
			Instructions:     state.Composite.Intent.ProjectionInstructions,
			ExecutionMode:    projections.ExecutionMode,
		}, projectionRuleAuthorizations(projections)); err != nil {
			return CommandResult{}, err
		}
	}
	if !resolvedByCommand {
		state.Workflow.RequiredActions = slices.DeleteFunc(state.Workflow.RequiredActions, func(candidate api.RequiredAction) bool {
			return candidate.ID == action.ID
		})
	}
	if !hasPendingRequiredAction(state.Workflow.RequiredActions) && state.Workflow.Status == api.WorkflowStatusBlocked {
		state.Workflow.Status = api.WorkflowStatusActive
	}
	if command.Response.Kind != api.ReleaseWorkflowUploadFeedbackTrackerPreparation {
		state.Composite.ActiveOperationID = ""
	}
	state.Composite.FeedbackSequence++
	state.Composite.LastCommittedRevision = nextRevision
	if state.Composite.FeedbackReceipts == nil {
		state.Composite.FeedbackReceipts = make(map[string]compositeUploadFeedbackReceipt)
	}
	fingerprint, err := command.commandFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint retained upload feedback: %w", err)
	}
	state.Composite.FeedbackReceipts[command.IdempotencyKey] = compositeUploadFeedbackReceipt{
		Fingerprint: fingerprint,
		Revision:    nextRevision,
		Sequence:    state.Composite.FeedbackSequence,
	}
	return result, nil
}

func deprecatedAuthFeedbackError() error {
	cause := fmt.Errorf("%w: %s", ErrInvalidTransition, deprecatedAuthFeedbackMessage)
	return api.NewOperationError(api.OperationFailure{
		Code:      api.OperationFailureTrackerAuthRequired,
		Operation: api.OperationKindUploadExecute,
		Message:   deprecatedAuthFeedbackMessage,
		Recovery:  api.OperationRecoveryAuthenticateTrackers,
	}, cause)
}

func compositeUploadRecoveryValid(
	command CompositeUploadCommand,
	operation api.ReleaseWorkflowOperationRecord,
	state State,
) bool {
	return state.Composite != nil &&
		state.Composite.Version == compositeUploadSessionVersion &&
		state.Composite.RequestFingerprint == command.SessionFingerprint &&
		state.Composite.ActiveOperationID == operation.OperationID &&
		state.Composite.LastCommittedRevision <= state.Workflow.Revision
}

func compositeUploadCommandTarget(command Command) (CompositeUploadCommand, bool) {
	switch typed := command.(type) {
	case CompositeUploadCommand:
		return typed, true
	case *CompositeUploadCommand:
		return *typed, true
	default:
		return CompositeUploadCommand{}, false
	}
}
