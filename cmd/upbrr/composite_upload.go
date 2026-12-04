// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/uploadinput"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	legacyTrackerAuthActionKind        = api.RequiredActionKind("authenticate_tracker")
	legacyTrackerTwoFactorActionKind   = api.RequiredActionKind("provide_two_factor")
	legacyTrackerAuthFeedbackKind      = api.ReleaseWorkflowUploadFeedbackKind("trackerAuthentication")
	legacyTrackerTwoFactorFeedbackKind = api.ReleaseWorkflowUploadFeedbackKind("twoFactor")
)

func (s *cliWorkflowSession) completeComposite(
	ctx context.Context,
	debug bool,
	reader *bufio.Reader,
	cfg config.Config,
	logger api.Logger,
) (int, error) {
	request, err := mapCLICompositeUploadRequest(s.uploadRequest, debug, s.nextIdempotencyKey("upload"), s.screenshotCountIsDefault)
	if err != nil {
		return 0, err
	}
	s.submissionSuppressed = request.Execution.Mode == api.ReleaseWorkflowUploadModeDebug || s.core.LiveTestEnabled()
	if s.current.Workflow.ID != "" {
		request.Authority = &api.WorkflowAuthority{WorkflowID: s.current.Workflow.ID, ExpectedRevision: s.current.Workflow.Revision}
		// The CLI prepared this exact workflow before starting the composite
		// upload. Its initial force has already been consumed; retaining it
		// would ask authority adoption to force a second generation.
		request.Preparation.Force = false
	}
	ctx, request, err = s.resolveCompositeUploadInputs(ctx, reader, request)
	if err != nil {
		return 0, err
	}
	if request.ImageHosting.SkipUpload != nil && *request.ImageHosting.SkipUpload {
		fmt.Fprintln(s.streams.out, "New image-host uploads are disabled for this run; existing hosted images must still meet tracker requirements.")
	}
	ctx = api.WithDupeProgressReporter(ctx, func(update api.DupeProgressUpdate) {
		printCLIWorkflowDupeProgress(s.streams.out, update)
	})
	ctx = s.presentationProgressContext(ctx)
	dupeQuestionnaireCtx := ctx
	if cliBridgeFromOutput(s.streams.out) == nil {
		dupeQuestionnaireCtx = api.WithDupeProgressReporter(ctx, func(api.DupeProgressUpdate) {})
	}
	startUpload := s.core.StartReleaseWorkflowUpload
	if s.core.LiveTestEnabled() {
		startUpload = s.core.StartLiveTestReleaseWorkflowUpload
	}
	current, err := startUpload(ctx, cliWorkflowOwnerID, request)
	if err != nil {
		return 0, fmt.Errorf("upbrr: start composite upload: %w", err)
	}
	s.current = current
	s.publishPresentation(ctx)
	current, err = s.waitForCompositeUpload(ctx, current)
	s.current = current
	if err != nil {
		return 0, err
	}
	s.publishPresentation(ctx)

	printProjections := cliWorkflowProjectionOutputEnabled(
		cfg.Logging.Level,
		s.uploadRequest.Options.RunLogLevel,
		debug,
	)
	for range 64 {
		if s.current.Workflow.Status == api.WorkflowStatusCanceled {
			fmt.Fprintln(s.streams.out, "Workflow canceled.")
			return 0, nil
		}
		if s.current.Workflow.AllSelectedTrackersAlreadyUploaded() {
			fmt.Fprintln(s.streams.out, "Already uploaded to all selected trackers.")
			return 0, nil
		}
		s.printCompositeProjectionsOnce(printProjections)
		if s.submissionSuppressed && s.current.DryRun != nil {
			printCLIWorkflowDryRun(s.streams.out, *s.current.DryRun, s.intent.noSeed, s.current.Projections, s.core.LiveTestEnabled())
			return 0, nil
		}
		if !s.submissionSuppressed && s.current.UploadResult != nil {
			return printCLIWorkflowUploadResult(s.streams.out, s.current.UploadResult)
		}
		if operation := s.current.Operation; operation != nil && operation.Status == api.StageStatusCompleted &&
			operation.Result != nil && operation.Result.Kind == api.WorkflowOperationResultDupes {
			fmt.Fprintln(s.streams.out, "All trackers skipped after duplicate checks.")
			return 0, nil
		}
		if s.current.Selection != nil && len(s.current.Selection.TrackerIDs) == 0 {
			fmt.Fprintf(s.streams.out, "No trackers configured for %s\n", formatPathLabel(s.intent.sourcePath))
			return 0, nil
		}

		action := firstPendingCLICompositeAction(s.current.Continuation.RequiredActions)
		if action == nil {
			return 0, cliWorkflowContinuationError(s.current, s.intent.interaction)
		}
		feedback, declined, feedbackErr := s.collectCompositeUploadFeedback(ctx, reader, cfg, logger, *action)
		if feedbackErr != nil {
			return 0, feedbackErr
		}
		if declined {
			s.publishDeclinedAction(*action)
			return 0, nil
		}
		feedbackCtx := ctx
		if action.Kind == api.RequiredActionReviewDuplicates && feedback.Response.Kind == api.ReleaseWorkflowUploadFeedbackQuestionnaire {
			// Duplicate evidence is presented after the answers are applied.
			feedbackCtx = dupeQuestionnaireCtx
		}
		next, submitErr := s.core.SubmitReleaseWorkflowUploadFeedback(
			feedbackCtx,
			cliWorkflowOwnerID,
			s.current.Workflow.ID,
			feedback,
		)
		if submitErr != nil {
			return 0, fmt.Errorf("upbrr: submit composite upload feedback: %w", submitErr)
		}
		next, err = s.waitForCompositeUpload(ctx, next)
		s.current = next
		if err != nil {
			return 0, err
		}
		s.publishPresentation(ctx)
	}
	return 0, errors.New("upbrr: composite upload exceeded the transition limit")
}

func (s *cliWorkflowSession) printCompositeProjectionsOnce(enabled bool) {
	if !enabled || s.projectionsPrinted || s.current.Projections == nil || s.current.Dupes == nil {
		return
	}
	s.projectionsPrinted = true
	printCLIWorkflowProjections(
		s.streams.out,
		s.current.Projections,
		s.current.Dupes,
		cliWorkflowProjectionPolicyOutputEnabled(s.logger),
	)
}

func cliWorkflowProjectionOutputEnabled(configured string, runOverride string, debug bool) bool {
	level, err := logging.ParseLevel(logging.ResolveEffectiveLevel(configured, runOverride, debug))
	return err == nil && level >= logging.LevelDebug
}

func cliWorkflowProjectionPolicyOutputEnabled(logger api.Logger) bool {
	consoleLogger, ok := logger.(interface{ ConsoleEnabled(logging.Level) bool })
	return !ok || consoleLogger.ConsoleEnabled(logging.LevelDebug)
}

func resolveCLICompositeUploadInputs(
	ctx context.Context,
	request api.CreateReleaseWorkflowUploadRequest,
) (context.Context, api.CreateReleaseWorkflowUploadRequest, error) {
	resolvedContext, resolved, err := uploadinput.Resolve(ctx, request)
	if err != nil {
		return ctx, api.CreateReleaseWorkflowUploadRequest{}, fmt.Errorf("upbrr: resolve composite upload inputs: %w", err)
	}
	return resolvedContext, resolved, nil
}

func (s *cliWorkflowSession) resolveCompositeUploadInputs(ctx context.Context, reader *bufio.Reader,
	request api.CreateReleaseWorkflowUploadRequest) (context.Context, api.CreateReleaseWorkflowUploadRequest, error) {
	resolvedContext, resolved, err := resolveCLICompositeUploadInputs(ctx, request)
	missing, missingMain := errors.AsType[*uploadinput.ComparisonMainRequiredError](err)
	if !missingMain {
		return resolvedContext, resolved, err
	}
	if s.intent.interaction == api.InteractionModeUnattended {
		return ctx, api.CreateReleaseWorkflowUploadRequest{}, errors.New(
			"upbrr: unattended comparison import requires --comparison_index with the main source group number",
		)
	}
	action := api.RequiredAction{Prompt: "Choose the comparison column belonging to the main release input."}
	for _, source := range missing.Sources {
		action.Options = append(action.Options, api.RequiredActionOption{Value: source.ID, Label: source.ID + ": " + source.Label})
	}
	selected, err := selectCLICompositeOption(reader, s.streams.out, action, "Main comparison column")
	if err != nil {
		return ctx, api.CreateReleaseWorkflowUploadRequest{}, err
	}
	index, err := strconv.Atoi(selected)
	if err != nil || index < 1 {
		return ctx, api.CreateReleaseWorkflowUploadRequest{}, errors.New("upbrr: main comparison group must be a positive decimal number")
	}
	request.Media.Screenshots.ComparisonPrimaryIndex = &index
	return resolveCLICompositeUploadInputs(ctx, request)
}

func (s *cliWorkflowSession) waitForCompositeUpload(
	ctx context.Context,
	current releaseworkflow.CommandResult,
) (releaseworkflow.CommandResult, error) {
	if current.Operation == nil {
		return current, nil
	}
	if isTerminalCLIWorkflowOperation(current.Operation.Status) {
		return current, cliWorkflowOperationError(*current.Operation)
	}
	completed, waitErr := s.waitForOperation(ctx, *current.Operation)
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	latest, err := s.core.CurrentReleaseWorkflow(loadCtx, cliWorkflowOwnerID, current.Operation.WorkflowID)
	if waitErr != nil {
		if err == nil {
			printCLIHDRResult(s.streams.out, latest)
			return latest, waitErr
		}
		return current, waitErr
	}
	if err != nil {
		return current, fmt.Errorf("upbrr: load composite upload workflow: %w", err)
	}
	latest.Operation = &completed
	printCLIHDRResult(s.streams.out, latest)
	return latest, waitErr
}

func firstPendingCLICompositeAction(actions []api.RequiredAction) *api.RequiredAction {
	for index := range actions {
		if actions[index].Status == api.RequiredActionStatusPending {
			return &actions[index]
		}
	}
	return nil
}

func (s *cliWorkflowSession) collectCompositeUploadFeedback(
	ctx context.Context,
	reader *bufio.Reader,
	cfg config.Config,
	logger api.Logger,
	action api.RequiredAction,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	feedback := api.ReleaseWorkflowUploadFeedback{
		Action: api.ReleaseWorkflowUploadActionIdentity{
			ID:               action.ID,
			WorkflowRevision: action.WorkflowRevision,
		},
		IdempotencyKey: s.nextIdempotencyKey("feedback-" + string(action.Kind)),
	}
	if action.Kind == legacyTrackerAuthActionKind || action.Kind == legacyTrackerTwoFactorActionKind {
		return feedback, false, errors.New(
			"upbrr: tracker authentication must be resolved outside the upload workflow; start a fresh attempt",
		)
	}
	// Release-wide image prerequisites cannot be answered through tracker feedback.
	if action.Kind == api.RequiredActionProvideTrackerInput && action.TrackerID == "" &&
		s.current.Media != nil && s.current.Media.Status == api.StageStatusBlocked {
		if len(s.current.Media.Failures) > 0 {
			return feedback, false, fmt.Errorf(
				"upbrr: release media blocked (interaction=%s): %w",
				s.intent.interaction,
				api.NewOperationError(s.current.Media.Failures[0].Failure, nil),
			)
		}
		return feedback, false, fmt.Errorf("upbrr: release media blocked (interaction=%s): %s", s.intent.interaction, action.Prompt)
	}
	if action.Kind == api.RequiredActionSelectTorrentSource {
		printCLIClientTorrents(s.streams.out, "Client torrent comparison:", action.TorrentSources)
		if s.intent.interaction == api.InteractionModeUnattended {
			return feedback, false, errUnattendedTorrentSource
		}
	}
	if s.intent.interaction == api.InteractionModeUnattended &&
		action.Kind != api.RequiredActionAuthorizeRules && action.Kind != api.RequiredActionResolveTrackerPreparation &&
		action.Kind != api.RequiredActionApproveTrackers {
		if action.Kind == api.RequiredActionReviewComparisons {
			return feedback, false, errors.New(
				"upbrr: unattended comparison upload requires explicit image review; run interactively or with --uac to inspect and approve the retained comparisons",
			)
		}
		return feedback, false, fmt.Errorf("upbrr: strict unattended upload requires global action %s: %s", action.Kind, action.Prompt)
	}
	s.bindAction(ctx, action, action.Prompt)

	switch action.Kind {
	case api.RequiredActionSelectTorrentSource:
		selected, err := selectCLICompositeOption(reader, s.streams.out, action, "Torrent source")
		if err != nil {
			return feedback, false, err
		}
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind:                   api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection,
			TorrentSourceSelection: &api.ReleaseWorkflowUploadTorrentSourceSelection{Selection: selected},
		}
	case api.RequiredActionConfirmCorrections:
		return feedback, false, errors.New("upbrr: saved input corrections require --confirm-input or --reset-input before upload")
	case legacyTrackerAuthActionKind, legacyTrackerTwoFactorActionKind:
		return feedback, false, errors.New(
			"upbrr: tracker authentication must be resolved outside the upload workflow; start a fresh attempt",
		)
	case api.RequiredActionSelectPlaylist:
		selected, err := selectCLIWorkflowPlaylists(reader, s.streams.out, action, cfg.Metadata.UseLargestPlaylist)
		if err != nil {
			return feedback, false, err
		}
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackPlaylistSelection,
			PlaylistSelection: &api.ReleaseWorkflowUploadPlaylistSelection{
				Selected: selected,
			},
		}
	case api.RequiredActionSelectMetadata:
		selected, err := selectCLICompositeOption(reader, s.streams.out, action, "Metadata option")
		if err != nil {
			return feedback, false, err
		}
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackMetadataSelection,
			MetadataSelection: &api.ReleaseWorkflowUploadMetadataSelection{
				SelectedValues: []string{selected},
			},
		}
	case api.RequiredActionConfirmRescan:
		return compositeCLIConfirmationFeedback(
			reader,
			s.streams.out,
			action,
			feedback,
			api.ReleaseWorkflowUploadFeedbackRescanConfirmation,
		)
	case api.RequiredActionProvideTrackerInput, api.RequiredActionAnswerQuestionnaire:
		return s.collectCompositeTrackerFeedback(reader, action, feedback)
	case api.RequiredActionAuthorizeRules:
		return s.collectCompositeRuleOverrideFeedback(reader, action, feedback)
	case api.RequiredActionResolveTrackerPreparation:
		confirmed := false
		if s.intent.interaction != api.InteractionModeUnattended {
			var err error
			confirmed, err = promptYesNo(reader, s.streams.out, action.Prompt+" [y/N]: ", false)
			if err != nil {
				return feedback, false, err
			}
		}
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackTrackerPreparation,
			TrackerPreparation: &api.ReleaseWorkflowUploadConfirmation{
				Confirmed: confirmed,
			},
		}
	case api.RequiredActionReviewDuplicates:
		return s.collectCompositeDuplicateFeedback(reader, action, feedback)
	case api.RequiredActionApproveTrackers:
		return s.collectCompositeTrackerApproval(reader, logger, action, feedback)
	case api.RequiredActionReviewComparisons:
		return s.collectCompositeComparisonApproval(ctx, reader, feedback)
	case api.RequiredActionApproveUpload: //nolint:staticcheck // Reject retained v1 actions explicitly.
		return feedback, false, errors.New("upbrr: obsolete final upload approval requires a fresh workflow continuation")
	case api.RequiredActionReprepare:
		return compositeCLIConfirmationFeedback(
			reader,
			s.streams.out,
			action,
			feedback,
			api.ReleaseWorkflowUploadFeedbackReprepare,
		)
	case api.RequiredActionReconcileSubmission:
		confirmed, err := promptYesNo(reader, s.streams.out, action.Prompt+" Confirm it did not complete? [y/N]: ", false)
		if err != nil {
			return feedback, false, err
		}
		if !confirmed {
			return feedback, true, nil
		}
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackReconciliation,
			Reconciliation: &api.ReleaseWorkflowUploadReconciliation{
				Selection: api.RequiredActionReconcileNotCompleted,
			},
		}
	default:
		return feedback, false, fmt.Errorf("upbrr: unsupported composite upload action %s", action.Kind)
	}
	return feedback, false, nil
}

func (s *cliWorkflowSession) collectCompositeComparisonApproval(ctx context.Context, reader *bufio.Reader,
	feedback api.ReleaseWorkflowUploadFeedback) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	if s.current.Media == nil || s.current.Media.Comparisons == nil || s.current.Media.Comparisons.Fingerprint == "" {
		return feedback, false, errors.New("upbrr: comparison review requires retained images; import or capture comparisons first")
	}
	plan := s.current.Media.Comparisons
	labels := make(map[string]string, len(plan.Sources))
	for _, source := range plan.Sources {
		labels[source.ID] = source.Label
	}
	fmt.Fprintln(s.streams.out, "Review the retained comparison images before uploading:")
	for _, row := range plan.Rows {
		if row.Excluded {
			continue
		}
		fmt.Fprintf(s.streams.out, "Row %s:\n", safeTerminalText(row.ID))
		for _, cell := range row.Cells {
			path, err := s.core.ReleaseWorkflowMediaArtifactPath(ctx, cliWorkflowOwnerID, s.current.Workflow.ID,
				api.MediaArtifactSetRef{ID: s.current.Media.ID, Revision: s.current.Media.Revision}, cell.ArtifactID)
			if err != nil {
				return feedback, false, fmt.Errorf("upbrr: resolve comparison image for review: %w", err)
			}
			//logpolicy:allow local CLI review intentionally exposes an owner-authorized retained artifact path
			fmt.Fprintf(s.streams.out, "  %s (%s): %s\n", safeTerminalText(labels[cell.SourceID]), safeTerminalText(cell.SourceID), safeTerminalText(path))
		}
	}
	fmt.Fprintf(s.streams.out, "Use main column %s as normal screenshots: %t\n", safeTerminalText(plan.MainSourceID), plan.ReuseMainScreenshots)
	confirmed, err := askCLIConfirmation(reader, s.streams.out, cliPrompt{
		Kind:       cliPromptConfirm,
		Question:   "Have you inspected and approved these comparison images?",
		DefaultYes: false,
		Help:       "Open every retained image listed above. Approval applies only to these images, labels and row mapping. Decline to correct the comparison inputs before uploading.",
	})
	if err != nil {
		return feedback, false, err
	}
	if !confirmed {
		return feedback, true, nil
	}
	feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{Kind: api.ReleaseWorkflowUploadFeedbackComparisonApproval,
		ComparisonApproval: &api.ReleaseWorkflowUploadComparisonApproval{Confirmed: true, ExpectedFingerprint: plan.Fingerprint}}
	return feedback, false, nil
}

func (s *cliWorkflowSession) collectCompositeRuleOverrideFeedback(
	reader *bufio.Reader,
	action api.RequiredAction,
	feedback api.ReleaseWorkflowUploadFeedback,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	confirmed := false
	if s.intent.interaction != api.InteractionModeUnattended {
		var err error
		confirmed, err = promptYesNo(reader, s.streams.out, action.Prompt+" [y/N]: ", false)
		if err != nil {
			return feedback, false, err
		}
	}
	feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
		Kind: api.ReleaseWorkflowUploadFeedbackRuleAuthorization,
		RuleAuthorization: &api.ReleaseWorkflowUploadConfirmation{
			Confirmed: confirmed,
		},
	}
	if confirmed {
		return feedback, false, nil
	}
	trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(string(action.TrackerID))))
	if action.ReleaseRule == "modified_release" {
		return feedback, false, nil
	}
	if !s.hasTrackerAfterRuleSkip(trackerID) {
		return feedback, true, nil
	}
	return feedback, false, nil
}

func (s *cliWorkflowSession) hasTrackerAfterRuleSkip(skipped api.TrackerID) bool {
	if s.current.Projections == nil {
		return false
	}
	return slices.ContainsFunc(s.current.Projections.Projections, func(projection api.TrackerReleaseProjection) bool {
		return projection.TrackerID != skipped &&
			projection.Readiness != api.ReadinessStatusIneligible
	})
}

func compositeCLIConfirmationFeedback(
	reader *bufio.Reader,
	output io.Writer,
	action api.RequiredAction,
	feedback api.ReleaseWorkflowUploadFeedback,
	kind api.ReleaseWorkflowUploadFeedbackKind,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	confirmed, err := promptYesNo(reader, output, action.Prompt+" [y/N]: ", false)
	if err != nil {
		return feedback, false, err
	}
	if !confirmed {
		return feedback, true, nil
	}
	confirmation := &api.ReleaseWorkflowUploadConfirmation{Confirmed: true}
	feedback.Response.Kind = kind
	switch kind {
	case api.ReleaseWorkflowUploadFeedbackRescanConfirmation:
		feedback.Response.RescanConfirmation = confirmation
	case api.ReleaseWorkflowUploadFeedbackReprepare:
		feedback.Response.Reprepare = &api.ReleaseWorkflowUploadReprepare{Confirmed: true}
	case api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection,
		api.ReleaseWorkflowUploadFeedbackPlaylistSelection,
		api.ReleaseWorkflowUploadFeedbackMetadataSelection,
		legacyTrackerAuthFeedbackKind,
		legacyTrackerTwoFactorFeedbackKind,
		api.ReleaseWorkflowUploadFeedbackTrackerInput,
		api.ReleaseWorkflowUploadFeedbackQuestionnaire,
		api.ReleaseWorkflowUploadFeedbackRuleAuthorization,
		api.ReleaseWorkflowUploadFeedbackTrackerPreparation,
		api.ReleaseWorkflowUploadFeedbackDuplicateReview,
		api.ReleaseWorkflowUploadFeedbackTrackerApproval,
		api.ReleaseWorkflowUploadFeedbackComparisonApproval,
		api.ReleaseWorkflowUploadFeedbackUploadApproval, //nolint:staticcheck // Reject retained v1 feedback explicitly.
		api.ReleaseWorkflowUploadFeedbackReconciliation:
		return feedback, false, fmt.Errorf("upbrr: unsupported confirmation feedback %s", kind)
	}
	return feedback, false, nil
}

func (s *cliWorkflowSession) collectCompositeTrackerApproval(
	reader *bufio.Reader,
	logger api.Logger,
	action api.RequiredAction,
	feedback api.ReleaseWorkflowUploadFeedback,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	if s.current.Projections == nil || s.current.Dupes == nil {
		return feedback, false, errors.New("upbrr: post-dupe tracker review is unavailable")
	}
	diagnostic := s.current.Projections.ExecutionMode == api.WorkflowExecutionModeDebug
	projectionByTracker := make(map[api.TrackerID]api.TrackerReleaseProjection, len(s.current.Projections.Projections))
	for _, projection := range s.current.Projections.Projections {
		projectionByTracker[projection.TrackerID] = projection
	}
	dupeByTracker := make(map[api.TrackerID]api.TrackerDupeAssessment, len(s.current.Dupes.Results))
	for _, result := range s.current.Dupes.Results {
		dupeByTracker[result.TrackerID] = result
	}
	writer, _ := s.streams.out.(*cliPresentationWriter)
	approved := make([]api.TrackerID, 0, len(action.Options))
	for index, option := range action.Options {
		trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(option.Value)))
		projection, ok := projectionByTracker[trackerID]
		if !ok {
			return feedback, false, fmt.Errorf("upbrr: tracker approval candidate %s has no current projection", trackerID)
		}
		if index > 0 {
			fmt.Fprintln(s.streams.out)
		}
		tracker := strings.TrimSpace(projection.DisplayName)
		if tracker == "" {
			tracker = string(trackerID)
		}
		dupe, ok := dupeByTracker[trackerID]
		if !ok {
			return feedback, false, fmt.Errorf("upbrr: tracker approval candidate %s has no current duplicate assessment", trackerID)
		}
		showDupeEvidence := true
		review, reviewed := s.dupeReviews[trackerID]
		if (writer == nil || !writer.terminal) && reviewed && review.workflow == s.current.Workflow.ID {
			currentReview, err := s.duplicateReviewContext(dupe)
			if err != nil {
				return feedback, false, err
			}
			showDupeEvidence = currentReview != review
		}
		var evidence strings.Builder
		// Build one detached context for the active presenter.
		output := &evidence
		if showDupeEvidence || (diagnostic && len(action.Options) > 1) {
			fmt.Fprintf(output, "Tracker: %s (%s)\n", tracker, trackerID)
		}
		if showDupeEvidence {
			fmt.Fprintf(output, "Upload name: %q\n", projection.UploadReleaseName)
		}
		if len(projection.EditionFeatures) > 0 {
			selected := make([]string, 0, len(projection.EditionFeatures))
			for _, feature := range projection.EditionFeatures {
				if feature.Selected {
					selected = append(selected, "["+feature.Label+"]")
				}
			}
			fmt.Fprintf(output, "%s edition/features: %s\n", trackerID, emptyCLIValue(strings.Join(selected, " ")))
		}
		if showDupeEvidence {
			printCLICompositeDupeEvidence(output, dupe)
		}
		fmt.Fprintf(output, "Preparation: %d screenshots; %d DVD menu images.\n", projection.Artifacts.ScreenshotCount, projection.Artifacts.DVDMenuCount)
		if projection.Artifacts.ImageHosting {
			fmt.Fprintln(
				output,
				"Image-host requirements will be checked; compatible existing uploads may be reused. Missing images may be uploaded when uploads are enabled.",
			)
		}
		if projection.Artifacts.Description {
			fmt.Fprintln(output, "A tracker description will be prepared.")
		}
		if logger != nil {
			logger.Debugf(
				"tracker approval: tracker=%s screenshots=%d dvd_menus=%d image_hosting=%t descriptions=%t",
				trackerID,
				projection.Artifacts.ScreenshotCount,
				projection.Artifacts.DVDMenuCount,
				projection.Artifacts.ImageHosting,
				projection.Artifacts.Description,
			)
		}
		// An explicit remote-search waiver grants the same default as a clear check.
		// Other skipped prerequisites and duplicate overrides still require a decision.
		clearCheck := dupe.Decision == api.DupeDecisionNoMatch && dupe.Status == api.StageStatusCompleted && dupe.Search.Complete
		waivedCheck := s.uploadRequest.SkipDupeCheck && s.current.Dupes.SkipRemote &&
			dupe.Decision == api.DupeDecisionSkipped && dupe.Status == api.StageStatusSkipped &&
			projection.DupeReady && len(dupe.Matches) == 0 && s.current.Preflight != nil &&
			slices.ContainsFunc(s.current.Preflight.Results, func(result api.TrackerPreflightResult) bool {
				return result.TrackerID == trackerID && result.State == api.TrackerPreflightStateReady
			})
		defaultYes := releaseworkflow.ProjectionEligibleForDownstream(projection, dupe, true) &&
			(clearCheck || waivedCheck) && !dupe.RequiresStaffToken && !cliDupeRequiresRiskAcknowledgement(dupe)
		// Debug prepares every diagnostic candidate; upload approval cannot prune previews.
		confirmed := diagnostic || defaultYes
		if !diagnostic && s.intent.interaction != api.InteractionModeUnattended {
			choice := "[y/N]"
			if defaultYes {
				choice = "[Y/n]"
			}
			prompt := fmt.Sprintf("Use %s as %q? %s: ", tracker, projection.UploadReleaseName, choice)
			var err error
			confirmed, err = askCLIConfirmation(reader, s.streams.out, cliPrompt{
				Kind:       cliPromptConfirm,
				Question:   prompt,
				DefaultYes: defaultYes,
				Evidence:   evidence.String(),
				Help: "Yes includes only this tracker in the approved set for subsequent preparation and submission in this run. No leaves it out; other selected trackers can continue. " +
					"Debug and site-check still suppress tracker submission; client injection follows the run options. To change source facts, stop and rerun with correction flags before approving.",
			})
			if err != nil {
				return feedback, false, err
			}
		}
		if diagnostic || s.intent.interaction == api.InteractionModeUnattended {
			fmt.Fprint(s.streams.out, safeTerminalText(evidence.String()))
		}
		if confirmed {
			approved = append(approved, trackerID)
		} else {
			publishCLITrackerDecline(s.streams, trackerID)
		}
	}
	if len(action.Options) == 0 {
		return feedback, false, errors.New("upbrr: post-dupe tracker review contains no candidates")
	}
	if len(approved) == 0 {
		return feedback, true, nil
	}
	if logger != nil {
		logger.Infof("tracker approval: decision=approve count=%d candidates=%d", len(approved), len(action.Options))
	}
	feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
		Kind: api.ReleaseWorkflowUploadFeedbackTrackerApproval,
		TrackerApproval: &api.ReleaseWorkflowUploadTrackerApproval{
			Confirmed:  true,
			TrackerIDs: approved,
		},
	}
	return feedback, false, nil
}

// printCLIClientTorrents lists compared client torrents grouped by declared
// file sizes, with save locations, even when no prompt is allowed.
func printCLIClientTorrents(output io.Writer, heading string, sources *api.ClientTorrentSources) {
	if sources == nil || (len(sources.Groups) == 0 && !sources.SearchIncomplete) {
		return
	}
	terminalLine := func(text string) string { return strings.Join(strings.Fields(safeTerminalText(text)), " ") }
	fmt.Fprintln(output, heading)
	for _, group := range sources.Groups {
		switch group.Status {
		case api.TorrentSourceSizeMatched:
			if group.Reusable {
				fmt.Fprintln(output, "  Matching the selected files (reusable):")
			} else {
				fmt.Fprintln(output, "  Matching the selected files (not reusable):")
			}
		case api.TorrentSourceSizeMismatched:
			fmt.Fprintln(output, "  Different file sizes:")
			for _, size := range group.Differences {
				fmt.Fprintf(output, "    %s: local %d B; torrent %d B (difference %+d B)\n",
					terminalLine(size.Path), size.LocalBytes, size.TorrentBytes, size.TorrentBytes-size.LocalBytes)
			}
		case api.TorrentSourceSizeUnavailable:
			fmt.Fprintln(output, "  Sizes could not be compared:")
		}
		for _, torrent := range group.Torrents {
			marker := "-"
			if torrent.Selected {
				marker = "*"
			}
			location := ""
			if torrent.SavePath != "" {
				location = " at " + terminalLine(torrent.SavePath)
			}
			var details []string
			if torrent.PieceLength > 0 {
				details = append(details, "piece "+formatPieceMiB(torrent.PieceLength))
			}
			if link := dataLinkLabel(torrent.DataLink); link != "" {
				details = append(details, link)
			}
			if torrent.ReuseIssue != "" {
				// Whitespace stays intact so a name difference in spaces remains visible.
				details = append(details, "not reusable: "+safeTerminalText(torrent.ReuseIssue))
			}
			suffix := ""
			if len(details) > 0 {
				suffix = "; " + strings.Join(details, "; ")
			}
			fmt.Fprintf(output, "    %s %s on %s%s (%s%s)\n",
				marker, terminalLine(torrent.Name), terminalLine(torrent.Client), location, terminalLine(torrent.InfoHash), suffix)
		}
	}
	if sources.SearchIncomplete {
		fmt.Fprintln(output, "  Some clients or torrents could not be checked.")
	}
}

// dataLinkLabel says how a client torrent's data on disk is the selected source.
func dataLinkLabel(link api.TorrentDataLink) string {
	switch link {
	case api.TorrentDataSamePath:
		return "same path as the selected source"
	case api.TorrentDataHardlink:
		return "hardlink of the selected source"
	case api.TorrentDataSymlink:
		return "symlink to the selected source"
	case api.TorrentDataMixedLinks:
		return "hardlinks and symlinks to the selected source"
	default:
		return ""
	}
}

// formatPieceMiB renders a piece length in MiB without rounding power-of-two sizes.
func formatPieceMiB(bytes int64) string {
	return strconv.FormatFloat(float64(bytes)/(1<<20), 'f', -1, 64) + " MiB"
}

// errUnattendedTorrentSource names the explicit flag that resolves a size disagreement.
var errUnattendedTorrentSource = errors.New(
	"upbrr: unattended preparation found client torrents whose file sizes differ from the selected files; " +
		"pass --infohash to choose the torrent, or use --unattended_confirm/--uac to choose interactively",
)

func selectCLICompositeOption(
	reader *bufio.Reader,
	output io.Writer,
	action api.RequiredAction,
	label string,
) (string, error) {
	if len(action.Options) == 0 {
		return "", fmt.Errorf("upbrr: action %s has no options", action.Kind)
	}
	options := make([]cliPromptOption, len(action.Options))
	for index, option := range action.Options {
		options[index] = cliPromptOption{Label: strings.Join(strings.Fields(safeTerminalText(option.Label)), " "), Value: strconv.Itoa(index + 1)}
	}
	answer, err := askCLIField(reader, output, cliPrompt{
		Kind:     cliPromptSelect,
		Question: label + " number: ",
		Evidence: action.Prompt,
		Help: "Choose the candidate that matches the source. Enter its listed number; the choice is returned to this workflow for preparation. " +
			"If none matches, stop and correct the source or provider selection before retrying.",
		Options:  options,
		Required: true,
	})
	if err != nil {
		return "", err
	}
	for index, option := range action.Options {
		if answer == strconv.Itoa(index+1) {
			return option.Value, nil
		}
	}
	for _, option := range action.Options {
		if strings.EqualFold(strings.TrimSpace(answer), option.Value) {
			return option.Value, nil
		}
	}
	return "", fmt.Errorf("upbrr: no valid option selected for %s", action.Kind)
}

// cliTrackerQuestionnaireProjection selects one action's controls and overlays
// remote requirements only from the dry run bound to the current projection.
func cliTrackerQuestionnaireProjection(current releaseworkflow.CommandResult, trackerID api.TrackerID) *api.TrackerReleaseProjectionSet {
	if current.Projections == nil {
		return nil
	}
	index := slices.IndexFunc(current.Projections.Projections, func(projection api.TrackerReleaseProjection) bool { return projection.TrackerID == trackerID })
	if index < 0 {
		return nil
	}
	selected := *current.Projections
	projection := current.Projections.Projections[index]
	projection.Questionnaire = slices.Clone(projection.Questionnaire)
	if dupes := current.Dupes; dupes != nil && dupes.WorkflowID == current.Workflow.ID && dupes.ProjectionSet.ID == selected.ID &&
		dupes.ProjectionSet.Revision == selected.Revision {
		for _, result := range dupes.Results {
			if result.TrackerID == trackerID {
				for _, field := range result.Questionnaire {
					fieldIndex := slices.IndexFunc(
						projection.Questionnaire,
						func(existing api.TrackerQuestionnaireRequirement) bool { return existing.Key == field.Key },
					)
					if fieldIndex < 0 {
						projection.Questionnaire = append(projection.Questionnaire, field)
					} else {
						projection.Questionnaire[fieldIndex] = field
					}
				}
			}
		}
	}
	if report := current.DryRun; report != nil && report.WorkflowID == current.Workflow.ID && report.ProjectionSet.ID == selected.ID &&
		report.ProjectionSet.Revision == selected.Revision {
		for _, tracker := range report.Reports {
			if tracker.TrackerID != trackerID {
				continue
			}
			for _, field := range tracker.Questionnaire {
				fieldIndex := slices.IndexFunc(
					projection.Questionnaire,
					func(existing api.TrackerQuestionnaireRequirement) bool { return existing.Key == field.Key },
				)
				if fieldIndex < 0 {
					projection.Questionnaire = append(projection.Questionnaire, field)
				} else {
					projection.Questionnaire[fieldIndex] = field
				}
			}
		}
	}
	selected.Projections = []api.TrackerReleaseProjection{projection}
	return &selected
}

func (s *cliWorkflowSession) collectCompositeTrackerFeedback(
	reader *bufio.Reader,
	action api.RequiredAction,
	feedback api.ReleaseWorkflowUploadFeedback,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	if action.TrackerID == "" {
		return feedback, false, fmt.Errorf("upbrr: action %s requires media or input outside tracker projection feedback", action.Kind)
	}
	instructions := cliProjectionInstructions(s.uploadRequest)
	ensureCLIWorkflowProjectionOverrides(
		instructions,
		[]api.TrackerID{action.TrackerID},
		s.intent.trackerConfig,
		s.intent.trackerSite,
	)
	collected, err := collectCLIWorkflowQuestionnaires(
		reader,
		s.streams.out,
		s.intent.interaction,
		cliTrackerQuestionnaireProjection(s.current, action.TrackerID),
		instructions,
	)
	if err != nil {
		return feedback, false, err
	}
	if action.Kind == api.RequiredActionAnswerQuestionnaire && !collected {
		return feedback, false, fmt.Errorf("upbrr: questionnaire for %s requires correction but has no reviewable fields", action.TrackerID)
	}
	instruction := instructions[action.TrackerID]
	if action.Kind == api.RequiredActionProvideTrackerInput && action.AllowsFreeText && len(action.Options) > 0 {
		proposed := strings.TrimSpace(action.Options[0].Value)
		if proposed == "" {
			return feedback, false, fmt.Errorf("upbrr: release-name confirmation for %s has no proposed name", action.TrackerID)
		}
		fmt.Fprintln(s.streams.out)
		fmt.Fprintln(s.streams.out, action.Prompt)
		answer, promptErr := promptLine(reader, s.streams.out, fmt.Sprintf("Release name [%s]: ", proposed))
		if promptErr != nil {
			return feedback, false, promptErr
		}
		if answer == "" {
			answer = proposed
		}
		instruction.UploadReleaseName = api.WorkflowPatch[string]{Present: true, Value: answer}
		instructions[action.TrackerID] = instruction
	}
	projection := compositeCLIProjectionFromInstruction(instruction)
	if action.Kind == api.RequiredActionProvideTrackerInput {
		feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
			Kind: api.ReleaseWorkflowUploadFeedbackTrackerInput,
			TrackerInput: &api.ReleaseWorkflowUploadTrackerInput{
				TrackerID:  action.TrackerID,
				Projection: projection,
			},
		}
		return feedback, false, nil
	}
	if len(instruction.Questionnaire) == 0 {
		return feedback, false, fmt.Errorf("upbrr: questionnaire answers for %s remain incomplete", action.TrackerID)
	}
	feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
		Kind: api.ReleaseWorkflowUploadFeedbackQuestionnaire,
		Questionnaire: &api.ReleaseWorkflowUploadQuestionnaire{
			TrackerID: action.TrackerID,
			Answers:   cloneCLIStringPointerMap(instruction.Questionnaire),
		},
	}
	return feedback, false, nil
}

type cliDupeReviewContext struct {
	workflow api.WorkflowID
	evidence api.WorkflowFingerprint
}

type cliDupeOverrideConfirmation struct {
	review cliDupeReviewContext
	key    string
}

const cliUnchangedDupeEvidence = "Duplicate evidence is unchanged from the preceding review above."

func (s *cliWorkflowSession) duplicateReviewContext(result api.TrackerDupeAssessment) (cliDupeReviewContext, error) {
	// Staff-token requirements can change when the answer is applied. Bind the
	// confirmation to the search and candidates the user reviewed before answering.
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Release       api.ReleaseRef
		Tracker       api.TrackerID
		UploadName    string
		Target        api.WorkflowFingerprint
		SearchInput   api.WorkflowFingerprint
		Policy        string
		Search        api.DupeSearchEvidence
		Matches       []api.DupeMatchProjection
		ReviewReasons []api.DupeReason
	}{
		Release:       s.current.Dupes.ReleaseRef,
		Tracker:       result.TrackerID,
		UploadName:    result.UploadReleaseName,
		Target:        result.TargetFingerprint,
		SearchInput:   result.SearchFingerprint,
		Policy:        result.PolicyID,
		Search:        result.Search,
		Matches:       result.Matches,
		ReviewReasons: result.ReviewReasons,
	})
	if err != nil {
		return cliDupeReviewContext{}, fmt.Errorf("upbrr: fingerprint reviewed duplicate evidence: %w", err)
	}
	return cliDupeReviewContext{workflow: s.current.Workflow.ID, evidence: fingerprint}, nil
}

func (s *cliWorkflowSession) collectCompositeDuplicateFeedback(
	reader *bufio.Reader,
	action api.RequiredAction,
	feedback api.ReleaseWorkflowUploadFeedback,
) (api.ReleaseWorkflowUploadFeedback, bool, error) {
	if s.current.Dupes == nil {
		return feedback, false, errors.New("upbrr: duplicate workflow produced no assessment")
	}
	resultIndex := slices.IndexFunc(s.current.Dupes.Results, func(result api.TrackerDupeAssessment) bool {
		return result.TrackerID == action.TrackerID
	})
	if resultIndex < 0 {
		return feedback, false, fmt.Errorf("upbrr: duplicate assessment for %s is unavailable", action.TrackerID)
	}
	result := s.current.Dupes.Results[resultIndex]
	currentReview, err := s.duplicateReviewContext(result)
	if err != nil {
		return feedback, false, err
	}
	var evidence strings.Builder
	fmt.Fprintf(&evidence, "Tracker: %s\nUpload name: %q\n", result.TrackerID, result.UploadReleaseName)
	printCLICompositeDupeEvidence(&evidence, result)
	if cliDupeRequiresRiskAcknowledgement(result) {
		evidence.WriteString("Risk acknowledgement required: incomplete or manual evidence.\n")
	}
	overrideQuestion := slices.IndexFunc(result.Questionnaire, func(field api.TrackerQuestionnaireRequirement) bool {
		return field.DuplicateOverrideInput && cliQuestionnaireIsYesNo(field)
	})
	confirmation := s.dupeOverrideConfirmations[result.TrackerID]
	if confirmation.key != "" && confirmation.review != currentReview {
		delete(s.dupeOverrideConfirmations, result.TrackerID)
		confirmation = cliDupeOverrideConfirmation{}
	}
	visibleEvidence := evidence.String()
	followingEvidence := cliUnchangedDupeEvidence
	writer, _ := s.streams.out.(*cliPresentationWriter)
	if writer != nil && writer.terminal {
		// The TUI replaces its evidence panel; keep it available for each question.
		followingEvidence = visibleEvidence
	} else if previous, reviewed := s.dupeReviews[result.TrackerID]; reviewed && previous.workflow == currentReview.workflow {
		if previous == currentReview {
			visibleEvidence = followingEvidence
		} else {
			visibleEvidence = "Duplicate evidence changed since the previous review.\n" + visibleEvidence
		}
	}
	if s.dupeReviews == nil {
		s.dupeReviews = make(map[api.TrackerID]cliDupeReviewContext)
	}
	s.dupeReviews[result.TrackerID] = currentReview
	if len(result.Questionnaire) > 0 && s.intent.interaction != api.InteractionModeUnattended {
		review := slices.ContainsFunc(result.Questionnaire, func(field api.TrackerQuestionnaireRequirement) bool {
			return field.NeedsReview || (field.Required && strings.TrimSpace(field.Value) == "")
		})
		if !review {
			var reviewErr error
			review, reviewErr = askCLIConfirmation(reader, s.streams.out, cliPrompt{
				Kind:     cliPromptConfirm,
				Question: "Review comparison evidence before deciding? [y/N]: ",
				Evidence: visibleEvidence,
				Help:     "Yes opens the current comparison questions and refreshes the assessment from your answers. No keeps the existing answers and continues to duplicate review. Neither answer approves upload.",
			})
			if reviewErr != nil {
				return feedback, false, reviewErr
			}
			visibleEvidence = followingEvidence
		}
		if review {
			projections := cliTrackerQuestionnaireProjection(s.current, action.TrackerID)
			if projections == nil {
				return feedback, false, errors.New("upbrr: comparison questionnaire projection is unavailable")
			}
			// Review these duplicate-stage fields; other tracker inputs keep their normal prompt policy.
			for index := range projections.Projections[0].Questionnaire {
				field := &projections.Projections[0].Questionnaire[index]
				if slices.ContainsFunc(result.Questionnaire, func(question api.TrackerQuestionnaireRequirement) bool { return question.Key == field.Key }) {
					field.NeedsReview = true
				}
			}
			instructions := cliProjectionInstructions(s.uploadRequest)
			if _, collectErr := collectCLIWorkflowQuestionnairesWithEvidence(
				reader, s.streams.out, s.intent.interaction, projections, instructions, visibleEvidence, followingEvidence,
			); collectErr != nil {
				return feedback, false, collectErr
			}
			answers := instructions[action.TrackerID].Questionnaire
			if overrideQuestion >= 0 {
				key := result.Questionnaire[overrideQuestion].Key
				delete(s.dupeOverrideConfirmations, result.TrackerID)
				if answer := answers[key]; answer != nil && *answer == "yes" {
					if s.dupeOverrideConfirmations == nil {
						s.dupeOverrideConfirmations = make(map[api.TrackerID]cliDupeOverrideConfirmation)
					}
					s.dupeOverrideConfirmations[result.TrackerID] = cliDupeOverrideConfirmation{review: currentReview, key: key}
				}
			}
			feedback.Response = api.ReleaseWorkflowUploadFeedbackResponse{
				Kind: api.ReleaseWorkflowUploadFeedbackQuestionnaire,
				Questionnaire: &api.ReleaseWorkflowUploadQuestionnaire{
					TrackerID: action.TrackerID,
					Answers:   cloneCLIStringPointerMap(answers),
				},
			}
			return feedback, false, nil
		}
	}
	delete(s.dupeOverrideConfirmations, result.TrackerID)
	if key := confirmation.key; key != "" && !result.RequiresStaffToken && s.current.Projections != nil &&
		slices.ContainsFunc(s.current.Projections.Projections, func(projection api.TrackerReleaseProjection) bool {
			return projection.TrackerID == result.TrackerID && projection.QuestionnaireAnswers[key] == "yes"
		}) {
		feedback.Response = cliDuplicateReviewResponse(result.TrackerID, api.DupeDecisionIgnored, false)
		return feedback, false, nil
	}
	fmt.Fprintln(s.streams.out)
	prompt := fmt.Sprintf("Upload to %s despite duplicate evidence? [y/N]: ", result.TrackerID)
	if cliDupeRequiresRiskAcknowledgement(result) {
		prompt = fmt.Sprintf("Acknowledge incomplete/manual policy evidence and upload to %s? [y/N]: ", result.TrackerID)
	}
	if result.RequiresStaffToken {
		prompt = fmt.Sprintf("Confirm you have the appropriate staff-issued %s token for this upload? [y/N]: ", result.TrackerID)
	}
	help := "Yes records an explicit duplicate override for this tracker and continues to any remaining tracker approval. No keeps the duplicate block for this tracker. " +
		"It does not establish missing evidence or waive other tracker rules. If source facts are wrong, stop and rerun with corrections before reviewing again."
	if result.RequiresStaffToken {
		help += "\nYes attests that you already have the required staff-issued token; do not enter the token here. No leaves this tracker blocked."
	}
	debug := s.current.Projections != nil && s.current.Projections.ExecutionMode == api.WorkflowExecutionModeDebug
	if debug {
		prompt = fmt.Sprintf("Record an override of the duplicate evidence for %s? [y/N]: ", result.TrackerID)
		help = "Debug never submits tracker uploads. Yes records the diagnostic override; No preserves the duplicate block. Both answers continue to payload inspection when inputs permit it. Neither answer establishes missing evidence or confirms possession of a staff token."
	}
	allow, err := askCLIConfirmation(reader, s.streams.out, cliPrompt{
		Kind:     cliPromptConfirm,
		Question: prompt,
		Evidence: visibleEvidence,
		Help:     help,
	})
	if err != nil {
		return feedback, false, err
	}
	fmt.Fprintln(s.streams.out)
	decision := api.DupeDecisionAccepted
	if allow {
		decision = api.DupeDecisionIgnored
	}
	feedback.Response = cliDuplicateReviewResponse(result.TrackerID, decision, result.RequiresStaffToken && allow && !debug)
	return feedback, false, nil
}

func cliDuplicateReviewResponse(tracker api.TrackerID, decision api.DupeDecision, staffTokenConfirmed bool) api.ReleaseWorkflowUploadFeedbackResponse {
	return api.ReleaseWorkflowUploadFeedbackResponse{
		Kind: api.ReleaseWorkflowUploadFeedbackDuplicateReview,
		DuplicateReview: &api.ReleaseWorkflowUploadDuplicateReview{
			StaffTokenConfirmed: staffTokenConfirmed,
			TrackerID:           tracker,
			Decision:            decision,
		},
	}
}

// printCLICompositeDupeEvidence explains retained assessments without making or
// overriding a duplicate decision. The workflow remains the authority.
func printCLICompositeDupeEvidence(output io.Writer, result api.TrackerDupeAssessment) {
	decision := "Review the retained duplicate assessment"
	switch result.Decision {
	case api.DupeDecisionPending:
		decision = "The duplicate assessment is awaiting a decision"
	case api.DupeDecisionNoMatch:
		decision = "No blocking duplicate was identified in the available evidence"
	case api.DupeDecisionAccepted:
		decision = "Duplicate evidence blocks this tracker unless an allowed override is explicitly confirmed"
	case api.DupeDecisionIgnored:
		decision = "An explicit duplicate override is retained for this assessment"
	case api.DupeDecisionBypassed:
		decision = "The retained assessment records a bypass of this duplicate gate"
	case api.DupeDecisionSkipped:
		decision = "The duplicate search was skipped by workflow policy"
	}
	fmt.Fprintf(output, "Duplicate check: %s (%s).\n", decision, result.Decision)
	if result.Search.Complete {
		fmt.Fprintln(output, "Search: complete for the assessed work and scope.")
	} else {
		fmt.Fprintln(output, "Search: incomplete or unavailable; missing results do not prove that no duplicate exists.")
	}
	fmt.Fprintf(
		output,
		"Candidates requiring review: %d; search pages: %d; policy: %s.\n",
		len(result.Matches),
		result.Search.Pages,
		emptyCLIValue(result.PolicyID),
	)
	for _, warning := range result.Search.Warnings {
		fmt.Fprintf(output, "Search warning: %s\n", safeDiagnosticText(warning))
	}
	printCLICompositeDupeReviewReasons(output, result.ReviewReasons)
	printCLICompositeDupeMatches(output, result.Matches)
}

func printCLICompositeDupeReviewReasons(output io.Writer, reasons []api.DupeReason) {
	for _, reason := range reasons {
		message := strings.TrimSpace(reason.Message)
		if message == "" {
			message = "This policy check needs review (" + reason.Code + ")."
		}
		fmt.Fprintf(output, "Policy review: %s\n", logging.SanitizeMessage(message))
	}
}

func printCLICompositeDupeMatches(output io.Writer, matches []api.DupeMatchProjection) {
	if len(matches) == 0 {
		return
	}
	fmt.Fprintln(output, "Duplicate candidates:")
	for index, match := range matches {
		fmt.Fprintf(output, "  %d. %s\n", index+1, strings.TrimSpace(match.Name))
		fmt.Fprintf(
			output,
			"     Evidence: %s/%s\n",
			emptyCLIValue(string(match.EvidenceStatus)),
			emptyCLIValue(string(match.HDR.Origin)),
		)
		if match.ID != "" {
			fmt.Fprintf(output, "     Candidate ID: %s\n", logging.SanitizeMessage(match.ID))
		}
		if match.Relation == api.DupeRelationManualReview {
			fmt.Fprintln(output, "     Policy review: manual comparison is required (manual_review).")
		}
		if len(match.Reasons) > 0 {
			reasons := make([]string, 0, len(match.Reasons))
			for _, reason := range match.Reasons {
				if code := strings.TrimSpace(reason.Code); code != "" {
					reasons = append(reasons, code)
				}
			}
			if len(reasons) > 0 {
				fmt.Fprintf(output, "     Reasons: %s\n", strings.Join(reasons, ","))
			}
			for _, reason := range match.Reasons {
				if message := strings.TrimSpace(logging.SanitizeMessage(reason.Message)); message != "" {
					fmt.Fprintf(output, "     %s\n", message)
				}
			}
		} else if reason := strings.TrimSpace(match.Reason); reason != "" {
			fmt.Fprintf(output, "     Reason: %s\n", reason)
		}
		if link := strings.TrimSpace(logging.SanitizeMessage(match.Link)); link != "" {
			fmt.Fprintf(output, "     Link: %s\n", link)
		}
	}
}

func cliDupeRequiresRiskAcknowledgement(result api.TrackerDupeAssessment) bool {
	if len(result.ReviewReasons) > 0 || (result.Search.Pages > 0 && !result.Search.Complete) {
		return true
	}
	return slices.ContainsFunc(result.Matches, func(match api.DupeMatchProjection) bool {
		switch match.Relation {
		case api.DupeRelationSameSlot, api.DupeRelationProposedTrumps, api.DupeRelationManualReview,
			api.DupeRelationInsufficientEvidence:
			return true
		case "", api.DupeRelationExactDuplicate, api.DupeRelationExistingPreferred, api.DupeRelationCoexists:
			return false
		}
		return false
	})
}

func emptyCLIValue(value string) string {
	if value = strings.TrimSpace(value); value != "" {
		return value
	}
	return "none"
}

func compositeCLIProjectionFromInstruction(
	instruction api.TrackerProjectionInstructions,
) api.ReleaseWorkflowUploadTrackerProjection {
	return api.ReleaseWorkflowUploadTrackerProjection{
		UploadReleaseName: instruction.UploadReleaseName,
		AdditionalNames:   cloneCLIStringPointerMap(instruction.AdditionalNames),
		Questionnaire:     cloneCLIStringPointerMap(instruction.Questionnaire),
		Config: api.ReleaseWorkflowUploadTrackerConfig{
			Anon:    cloneCLIBoolPointer(instruction.TrackerConfig.Anon),
			Draft:   cloneCLIBoolPointer(instruction.TrackerConfig.Draft),
			ModQ:    cloneCLIBoolPointer(instruction.TrackerConfig.ModQ),
			Channel: cloneCLIStringPointer(instruction.TrackerConfig.Channel),
		},
		Site: api.ReleaseWorkflowUploadTrackerSite{
			TIK: api.ReleaseWorkflowUploadTIKOptions{
				Foreign:  cloneCLIBoolPointer(instruction.TrackerSite.TIK.Foreign),
				Opera:    cloneCLIBoolPointer(instruction.TrackerSite.TIK.Opera),
				Asian:    cloneCLIBoolPointer(instruction.TrackerSite.TIK.Asian),
				DiscType: cloneCLIStringPointer(instruction.TrackerSite.TIK.DiscType),
			},
		},
	}
}

func mapCLICompositeUploadRequest(
	request api.Request,
	debug bool,
	idempotencyKey string,
	screenshotCountIsDefault bool,
) (api.CreateReleaseWorkflowUploadRequest, error) {
	preparation, err := api.MapPreparationRequest(request, api.PreparationIntentUpload)
	if err != nil {
		return api.CreateReleaseWorkflowUploadRequest{}, fmt.Errorf("upbrr: map composite upload preparation: %w", err)
	}
	mode := api.ReleaseWorkflowUploadModeUpload
	if debug || request.Execution.SiteCheck {
		mode = api.ReleaseWorkflowUploadModeDebug
	}
	confirm := request.Options.InteractionMode != api.InteractionModeUnattended
	var sourceIDs map[api.TrackerID]string
	if len(preparation.Instructions.TrackerIDs) > 0 {
		sourceIDs = make(map[api.TrackerID]string, len(preparation.Instructions.TrackerIDs))
		for trackerID, sourceID := range preparation.Instructions.TrackerIDs {
			normalized := api.TrackerID(strings.ToUpper(strings.TrimSpace(trackerID)))
			if normalized != "" {
				sourceIDs[normalized] = strings.TrimSpace(sourceID)
			}
		}
		if len(sourceIDs) == 0 {
			sourceIDs = nil
		}
	}
	projections := make(map[api.TrackerID]api.ReleaseWorkflowUploadTrackerProjection)
	for trackerID, instruction := range cliProjectionInstructions(request) {
		projections[trackerID] = api.ReleaseWorkflowUploadTrackerProjection{
			UploadReleaseName: instruction.UploadReleaseName,
			AdditionalNames:   cloneCLIStringPointerMap(instruction.AdditionalNames),
			Questionnaire:     cloneCLIStringPointerMap(instruction.Questionnaire),
		}
	}
	defaultProjection := &api.ReleaseWorkflowUploadTrackerProjection{
		Config: api.ReleaseWorkflowUploadTrackerConfig{
			Anon:    cloneCLIBoolPointer(request.TrackerConfigOverrides.Anon),
			Draft:   cloneCLIBoolPointer(request.TrackerConfigOverrides.Draft),
			ModQ:    cloneCLIBoolPointer(request.TrackerConfigOverrides.ModQ),
			Channel: cloneCLIStringPointer(request.TrackerConfigOverrides.Channel),
		},
		Site: api.ReleaseWorkflowUploadTrackerSite{
			TIK: api.ReleaseWorkflowUploadTIKOptions{
				Foreign:  cloneCLIBoolPointer(request.TrackerSiteOverrides.TIK.Foreign),
				Opera:    cloneCLIBoolPointer(request.TrackerSiteOverrides.TIK.Opera),
				Asian:    cloneCLIBoolPointer(request.TrackerSiteOverrides.TIK.Asian),
				DiscType: cloneCLIStringPointer(request.TrackerSiteOverrides.TIK.DiscType),
			},
		},
	}
	if compositeCLIProjectionEmpty(*defaultProjection) {
		defaultProjection = nil
	}
	descriptions := make([]api.ReleaseWorkflowUploadDescriptionOverride, 0, len(request.DescriptionGroups)+1)
	for _, group := range request.DescriptionGroups {
		source := group.Source()
		if strings.TrimSpace(group.GroupKey) != "" && strings.TrimSpace(source) != "" {
			descriptions = append(descriptions, api.ReleaseWorkflowUploadDescriptionOverride{
				GroupKey: strings.TrimSpace(group.GroupKey),
				Inline:   &source,
			})
		}
	}
	if source := request.DescriptionOverrideRaw; strings.TrimSpace(source) != "" {
		group := strings.TrimSpace(request.DescriptionOverrideGroup)
		if group == "" {
			group = "default"
		}
		descriptions = append(descriptions, api.ReleaseWorkflowUploadDescriptionOverride{GroupKey: group, Inline: &source})
	} else if sourceURL := strings.TrimSpace(request.DescriptionOverrideURL); sourceURL != "" {
		group := strings.TrimSpace(request.DescriptionOverrideGroup)
		if group == "" {
			group = "default"
		}
		descriptions = append(descriptions, api.ReleaseWorkflowUploadDescriptionOverride{GroupKey: group, URL: &sourceURL})
	}
	remoteCheck := !request.SkipDupeCheck
	onEvidence := api.ReleaseWorkflowDuplicateDisposition("")
	if request.SkipDupeAsActual {
		onEvidence = api.ReleaseWorkflowDuplicateBlock
	}
	screenshotCount := request.Options.Screens
	automaticScreenshots := screenshotCountIsDefault && len(request.ScreenshotOverrides.ManualFrames) == 0 &&
		len(request.ScreenshotOverrides.ComparisonPaths) == 0
	captureMenus := request.Options.CaptureDVDMenus
	return api.CreateReleaseWorkflowUploadRequest{
		Source: api.ReleaseWorkflowUploadSource{Path: preparation.SourcePath},
		Unattended: &api.ReleaseWorkflowUploadUnattended{
			Confirm: confirm,
		},
		Execution: api.ReleaseWorkflowUploadExecution{
			Mode:            mode,
			PreparedRelease: api.ReleaseWorkflowPreparedReleaseRequire,
			RunLogLevel:     stringPointerWhenSet(request.Options.RunLogLevel),
		},
		Trackers: api.ReleaseWorkflowUploadTrackers{
			Include:           normalizeCLIWorkflowTrackerIDs(request.Trackers),
			Remove:            normalizeCLIWorkflowTrackerIDs(request.TrackersRemove),
			SourceIDs:         sourceIDs,
			DefaultProjection: defaultProjection,
			Projection:        projections,
		},
		Preparation: api.ReleaseWorkflowUploadPreparation{
			Facts:         compositeCLIFacts(preparation.Instructions),
			Policy:        compositeCLIPolicy(preparation.Policy),
			ClientSearch:  compositeCLIClientSearch(preparation.Search),
			Force:         preparation.Force,
			ConfirmRescan: preparation.Controls.ConfirmBDMVRescan,
		},
		Duplicates: api.ReleaseWorkflowUploadDuplicates{
			RemoteCheck: &remoteCheck,
			OnEvidence:  onEvidence,
			AllowUpload: normalizeCLIWorkflowTrackerIDs(request.IgnoreDupesFor),
		},
		HDRAnalysis:            request.Options.HDRAnalysis,
		HDRComparisonSelection: request.Options.HDRComparisonSelection,
		Media: api.ReleaseWorkflowUploadMedia{
			Screenshots: api.ReleaseWorkflowUploadScreenshots{
				Count:                  &screenshotCount,
				CountIsDefault:         automaticScreenshots,
				Frames:                 append([]int(nil), request.ScreenshotOverrides.ManualFrames...),
				ComparisonPaths:        append([]string(nil), request.ScreenshotOverrides.ComparisonPaths...),
				ComparisonPrimaryIndex: cloneCLIIntPointer(request.ScreenshotOverrides.ComparisonPrimaryIndex),
				ComparisonReuseMain:    request.ScreenshotOverrides.ComparisonReuseMain,
			},
			DVDMenus: api.ReleaseWorkflowUploadDVDMenus{
				Capture:   &captureMenus,
				MenuPaths: append([]string(nil), request.ScreenshotOverrides.MenuPaths...),
			},
		},
		Descriptions: api.ReleaseWorkflowUploadDescriptions{Overrides: descriptions},
		ImageHosting: api.ReleaseWorkflowUploadImageHosting{
			PreferredHost: cloneCLIStringPointer(request.ImageHostOverrides.PreferredHost),
			SkipUpload:    cloneCLIBoolPointer(request.ImageHostOverrides.SkipUpload),
		},
		Client: api.ReleaseWorkflowUploadClient{
			NoSeed:            new(request.Options.NoSeed),
			SkipAutoDiscovery: new(request.Options.SkipAutoTorrent),
			Selected:          cloneCLIStringPointer(request.ClientOverrides.Client),
			QbitTag:           cloneCLIStringPointer(request.ClientOverrides.QbitTag),
			QbitCategory:      cloneCLIStringPointer(request.ClientOverrides.QbitCategory),
			ForceRecheck:      cloneCLIBoolPointer(request.ClientOverrides.ForceRecheck),
		},
		Torrent: api.ReleaseWorkflowUploadTorrent{
			InfoHash:        cloneCLIStringPointer(request.TorrentOverrides.InfoHash),
			MaxPieceSizeMiB: cloneCLIIntPointer(request.TorrentOverrides.MaxPieceSizeMiB),
			NoHash:          cloneCLIBoolPointer(request.TorrentOverrides.NoHash),
			Rehash:          cloneCLIBoolPointer(request.TorrentOverrides.Rehash),
		},
		IdempotencyKey: idempotencyKey,
	}, nil
}

func compositeCLIFacts(instructions api.ReleaseFactInstructions) api.ReleaseWorkflowUploadFacts {
	facts := api.ReleaseWorkflowUploadFacts{
		ReleaseName: api.ReleaseWorkflowUploadReleaseName{
			Category:         cloneCLIStringPointer(instructions.ReleaseName.Category),
			Type:             cloneCLIStringPointer(instructions.ReleaseName.Type),
			Source:           cloneCLIStringPointer(instructions.ReleaseName.Source),
			Resolution:       cloneCLIStringPointer(instructions.ReleaseName.Resolution),
			Tag:              cloneCLIStringPointer(instructions.ReleaseName.Tag),
			Service:          cloneCLIStringPointer(instructions.ReleaseName.Service),
			Edition:          cloneCLIStringPointer(instructions.ReleaseName.Edition),
			Repack:           cloneCLIStringPointer(instructions.ReleaseName.Repack),
			ThreeD:           cloneCLIBoolPointer(instructions.ReleaseName.ThreeD),
			Season:           cloneCLIStringPointer(instructions.ReleaseName.Season),
			Episode:          cloneCLIStringPointer(instructions.ReleaseName.Episode),
			EpisodeTitle:     cloneCLIStringPointer(instructions.ReleaseName.EpisodeTitle),
			ManualYear:       cloneCLIIntPointer(instructions.ReleaseName.ManualYear),
			Daily:            cloneCLIStringPointer(instructions.ReleaseName.ManualDate),
			UseSeasonEpisode: cloneCLIBoolPointer(instructions.ReleaseName.UseSeasonEpisode),
			NoSeason:         cloneCLIBoolPointer(instructions.ReleaseName.NoSeason),
			NoYear:           cloneCLIBoolPointer(instructions.ReleaseName.NoYear),
			NoAKA:            cloneCLIBoolPointer(instructions.ReleaseName.NoAKA),
			NoTag:            cloneCLIBoolPointer(instructions.ReleaseName.NoTag),
			NoEpisodeTitle:   cloneCLIBoolPointer(instructions.ReleaseName.NoEpisodeTitle),
			NoDistributor:    cloneCLIBoolPointer(instructions.ReleaseName.NoDistributor),
			NoEdition:        cloneCLIBoolPointer(instructions.ReleaseName.NoEdition),
			NoDub:            cloneCLIBoolPointer(instructions.ReleaseName.NoDub),
			NoDual:           cloneCLIBoolPointer(instructions.ReleaseName.NoDual),
			DualAudio:        cloneCLIBoolPointer(instructions.ReleaseName.DualAudio),
			Region:           cloneCLIStringPointer(instructions.ReleaseName.Region),
		},
		Metadata: api.ReleaseWorkflowUploadMetadata{
			Distributor:      cloneCLIStringPointer(instructions.Metadata.Distributor),
			OriginalLanguage: cloneCLIStringPointer(instructions.Metadata.OriginalLanguage),
			PersonalRelease:  cloneCLIBoolPointer(instructions.Metadata.PersonalRelease),
			Commentary:       cloneCLIBoolPointer(instructions.Metadata.Commentary),
			WebDV:            cloneCLIBoolPointer(instructions.Metadata.WebDV),
			StreamOptimized:  cloneCLIBoolPointer(instructions.Metadata.StreamOptimized),
			Anime:            cloneCLIBoolPointer(instructions.Metadata.Anime),
		},
		Category: cloneCLICategoryPointer(instructions.Category),
	}
	facts.Bluray = instructions.Bluray
	if instructions.SourceLookup != "" {
		facts.SourceLookup = cloneCLIStringPointer(&instructions.SourceLookup)
	}
	if instructions.Playlist.Set {
		facts.Playlist = &api.ReleaseWorkflowUploadPlaylist{
			Selected: append([]string(nil), instructions.Playlist.Selected...),
			UseAll:   instructions.Playlist.UseAll,
		}
	}
	facts.ExternalIDs = compositeCLIExternalIDs(instructions.Identity)
	return facts
}

func compositeCLIExternalIDs(ids api.ExternalIDOverrides) api.ReleaseWorkflowUploadExternalIDs {
	result := api.ReleaseWorkflowUploadExternalIDs{
		TMDB:   compositeCLINumericID(ids.TMDBID),
		TVDB:   compositeCLINumericID(ids.TVDBID),
		TVmaze: compositeCLINumericID(ids.TVmazeID),
		MAL:    compositeCLINumericID(ids.MALID),
	}
	if ids.IMDBID != nil {
		value := ""
		if *ids.IMDBID > 0 {
			value = providerid.IMDb(*ids.IMDBID).Prefixed()
		}
		result.IMDB = &api.ReleaseWorkflowUploadStringID{Value: &value}
	}
	return result
}

func compositeCLINumericID(value *int) *api.ReleaseWorkflowUploadNumericID {
	if value == nil {
		return nil
	}
	return &api.ReleaseWorkflowUploadNumericID{Value: cloneCLIIntPointer(value)}
}

func compositeCLIPolicy(policy api.PreparationPolicy) api.ReleaseWorkflowUploadPolicy {
	return api.ReleaseWorkflowUploadPolicy{
		KeepFolder: new(policy.KeepFolder),
		KeepImages: new(policy.KeepImages),
		OnlyID:     new(policy.OnlyID),
	}
}

func compositeCLIClientSearch(search api.ClientSearchPolicy) api.ReleaseWorkflowUploadClientSearch {
	return api.ReleaseWorkflowUploadClientSearch{
		Skip:   new(search.Skip),
		Client: cloneCLIStringPointer(search.Client),
	}
}

func compositeCLIProjectionEmpty(value api.ReleaseWorkflowUploadTrackerProjection) bool {
	return value.Config.Anon == nil && value.Config.Draft == nil && value.Config.ModQ == nil && value.Config.Channel == nil &&
		value.Site.TIK.Foreign == nil && value.Site.TIK.Opera == nil && value.Site.TIK.Asian == nil && value.Site.TIK.DiscType == nil
}

func stringPointerWhenSet(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func cloneCLIStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneCLIBoolPointer(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneCLIIntPointer(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneCLICategoryPointer(value *api.CanonicalCategory) *api.CanonicalCategory {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

func cloneCLIStringPointerMap(value map[string]*string) map[string]*string {
	if value == nil {
		return nil
	}
	cloned := make(map[string]*string, len(value))
	for key, item := range value {
		cloned[key] = cloneCLIStringPointer(item)
	}
	return cloned
}
