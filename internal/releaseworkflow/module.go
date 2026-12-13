// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package releaseworkflow

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/pkg/api"
)

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now().UTC() }

type randomIDGenerator struct{}

type operationExecutionContextKey struct{}

type recoveredOperationContextKey struct{}

func (randomIDGenerator) NewID(prefix string) (string, error) {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate workflow id: %w", err)
	}
	return strings.TrimSpace(prefix) + "_" + hex.EncodeToString(bytes[:]), nil
}

const (
	workflowPreviewTTL    = 15 * time.Minute
	workflowWorkLeaseTTL  = time.Minute
	workflowWorkHeartbeat = 20 * time.Second
	workflowCommandTTL    = 24 * time.Hour
	operationCleanupTTL   = 5 * time.Second
	// maxPlaylistActionOptionsPerDisc bounds retained selectable playlist details without
	// allowing one disc to hide every option for another disc.
	maxPlaylistActionOptionsPerDisc = 10
)

// Option configures a workflow module.
type Option func(*Module) error

// OperationLifetime borrows a config-scoped dependency bundle for asynchronous
// workers and recovery timers. Success returns a release callback to call exactly
// once after cleanup; false rejects work from a retired runtime generation.
type OperationLifetime func() (func(), bool)

// ConfigActivationGuard rejects admissions from a runtime generation that is
// no longer the durable active configuration.
type ConfigActivationGuard func(context.Context) error

type operationLifetimeContextKey struct{}

// WithClock installs a deterministic workflow clock.
func WithClock(clock Clock) Option {
	return func(module *Module) error {
		if clock == nil {
			return errors.New("release workflow: clock is required")
		}
		module.clock = clock
		return nil
	}
}

// WithConfigActivationGuard installs the host's durable config-generation
// admission check. A nil guard leaves non-WebUI callers unchanged.
func WithConfigActivationGuard(guard ConfigActivationGuard) Option {
	return func(module *Module) error {
		module.configActivationGuard = guard
		return nil
	}
}

// WithConfigActivationAuthority binds all work from this immutable runtime
// bundle to one durable effective configuration generation.
func WithConfigActivationAuthority(authority api.ConfigActivationAuthority) Option {
	return func(module *Module) error {
		if authority.Fingerprint == "" {
			return errors.New("release workflow: config activation fingerprint is required")
		}
		module.configActivationAuthority = authority
		return nil
	}
}

// WithIDGenerator installs an opaque ID generator.
func WithIDGenerator(generator IDGenerator) Option {
	return func(module *Module) error {
		if generator == nil {
			return errors.New("release workflow: id generator is required")
		}
		module.ids = generator
		return nil
	}
}

// WithProcessEpoch installs a process identity for deterministic restart
// tests. Production callers use a random epoch created by [New].
func WithProcessEpoch(epoch string) Option {
	return func(module *Module) error {
		epoch = strings.TrimSpace(epoch)
		if epoch == "" {
			return errors.New("release workflow: process epoch is required")
		}
		module.processEpoch = epoch
		return nil
	}
}

// WithCoordinator installs process-lifetime coordination shared by otherwise
// immutable config-scoped workflow modules.
func WithCoordinator(coordinator *Coordinator) Option {
	return func(module *Module) error {
		if coordinator == nil {
			return errors.New("release workflow: coordinator is required")
		}
		module.Coordinator = coordinator
		return nil
	}
}

// WithTrackerProjectionBuilder installs tracker catalog/runtime/projection ownership.
func WithTrackerProjectionBuilder(builder TrackerProjectionBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: tracker projection builder is required")
		}
		module.trackerProjector = builder
		return nil
	}
}

// WithInputReadinessEvaluator installs selected-tracker local input evaluation.
func WithInputReadinessEvaluator(evaluator InputReadinessEvaluator) Option {
	return func(module *Module) error {
		if evaluator == nil {
			return errors.New("release workflow: input readiness evaluator is required")
		}
		module.inputReadiness = evaluator
		return nil
	}
}

// WithTrackerPreflightBuilder installs projection-bound live readiness checks.
func WithTrackerPreflightBuilder(builder TrackerPreflightBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: tracker preflight builder is required")
		}
		module.trackerPreflight = builder
		return nil
	}
}

// WithDupeAssessmentBuilder installs projection-bound duplicate execution.
func WithDupeAssessmentBuilder(builder DupeAssessmentBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: duplicate assessment builder is required")
		}
		module.dupeBuilder = builder
		return nil
	}
}

// WithMediaArtifactBuilder installs generation-bound media capture.
func WithMediaArtifactBuilder(builder MediaArtifactBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: media artifact builder is required")
		}
		module.mediaBuilder = builder
		return nil
	}
}

// WithAudioAnalysisBuilder installs exact-generation local audio analysis.
func WithAudioAnalysisBuilder(builder AudioAnalysisBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: audio analysis builder is required")
		}
		module.audioAnalysisBuilder = builder
		return nil
	}
}

// WithDescriptionBuilder installs retained description generation.
func WithDescriptionBuilder(builder DescriptionBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: description builder is required")
		}
		module.descriptionBuilder = builder
		return nil
	}
}

// WithUploadPlanBuilder installs exact reviewed-operation planning.
func WithUploadPlanBuilder(builder UploadPlanBuilder) Option {
	return func(module *Module) error {
		if builder == nil {
			return errors.New("release workflow: upload plan builder is required")
		}
		module.uploadPlanBuilder = builder
		return nil
	}
}

// WithOperationErrorClassifier installs the application boundary that maps
// asynchronous command errors to transport-safe operation failures.
func WithOperationErrorClassifier(classifier func(api.OperationKind, error) error) Option {
	return func(module *Module) error {
		if classifier == nil {
			return errors.New("release workflow: operation error classifier is required")
		}
		module.operationErrorClassifier = classifier
		return nil
	}
}

// WithLogger installs the application logger used for sanitized asynchronous
// operation diagnostics.
func WithLogger(logger api.Logger) Option {
	return func(module *Module) error {
		if logger == nil {
			return errors.New("release workflow: logger is required")
		}
		module.logger = logger
		return nil
	}
}

// Module owns workflow sequencing, invalidation, idempotency, and private retention.
type Module struct {
	*Coordinator
	activeInputs              api.ActiveInputRepository
	inputVerifier             InputVerifier
	submissionHistory         SubmissionHistoryFilter
	operationLifetime         OperationLifetime
	configActivationGuard     ConfigActivationGuard
	configActivationAuthority api.ConfigActivationAuthority
	liveTest                  *api.LiveTestPolicy
	repository                Repository
	operations                OperationRepository
	durability                DurabilityRepository
	private                   PrivateResourceStore
	preparer                  ReleasePreparer
	inputReadiness            InputReadinessEvaluator
	trackerProjector          TrackerProjectionBuilder
	trackerPreflight          TrackerPreflightBuilder
	dupeBuilder               DupeAssessmentBuilder
	mediaBuilder              MediaArtifactBuilder
	hdrAnalysisBuilder        HDRAnalysisBuilder
	hdrComparisonInspector    HDRComparisonInspector
	audioAnalysisBuilder      AudioAnalysisBuilder
	descriptionBuilder        DescriptionBuilder
	uploadPlanBuilder         UploadPlanBuilder
	operationErrorClassifier  func(api.OperationKind, error) error
	logger                    api.Logger
	clock                     Clock
	ids                       IDGenerator
}

type operationWorker struct {
	ownerID    string
	workflowID api.WorkflowID
	cancel     context.CancelFunc
	done       <-chan struct{}
}

// New constructs the deep release-workflow application module.
func New(repository Repository, privateStore PrivateResourceStore, preparer ReleasePreparer, options ...Option) (*Module, error) {
	if repository == nil || privateStore == nil || preparer == nil {
		return nil, errors.New("release workflow: repository, private store, and preparer are required")
	}
	operations, ok := repository.(OperationRepository)
	if !ok || operations == nil {
		return nil, errors.New("release workflow: operation repository is required")
	}
	durability, ok := repository.(DurabilityRepository)
	if !ok || durability == nil {
		return nil, errors.New("release workflow: durability repository is required")
	}
	coordinator, err := NewCoordinator()
	if err != nil {
		return nil, err
	}
	module := &Module{
		Coordinator:              coordinator,
		repository:               repository,
		operations:               operations,
		durability:               durability,
		private:                  privateStore,
		preparer:                 preparer,
		operationErrorClassifier: func(_ api.OperationKind, err error) error { return err },
		logger:                   api.NopLogger{},
		clock:                    systemClock{},
		ids:                      randomIDGenerator{},
	}
	for _, option := range options {
		if option == nil {
			continue
		}
		if err := option(module); err != nil {
			return nil, err
		}
	}
	return module, nil
}

// SharedCoordinator returns the process-lifetime coordinator used by m.
func (m *Module) SharedCoordinator() *Coordinator {
	if m == nil {
		return nil
	}
	return m.Coordinator
}

// SetOperationLifetime installs the immutable runtime-bundle borrower before
// the Module is published. It is used only by host runtime construction.
func (m *Module) SetOperationLifetime(lifetime OperationLifetime) {
	if m != nil {
		m.operationLifetime = lifetime
	}
}

func (m *Module) requireActiveConfig(ctx context.Context) error {
	if m.configActivationGuard == nil {
		return nil
	}
	if err := m.configActivationGuard(ctx); err != nil {
		return fmt.Errorf("release workflow: config activation admission: %w", err)
	}
	return nil
}

func (m *Module) withConfigActivationAuthority(ctx context.Context) context.Context {
	if m.configActivationAuthority.Fingerprint == "" {
		return ctx
	}
	return api.WithConfigActivationAuthority(ctx, m.configActivationAuthority)
}

// Execute applies one typed command with owner scoping, optimistic concurrency, and idempotency.
func (m *Module) Execute(ctx context.Context, ownerID string, command Command) (CommandResult, error) {
	return m.execute(ctx, ownerID, command)
}

func (m *Module) execute(ctx context.Context, ownerID string, command mutation) (CommandResult, error) {
	if err := m.rejectLiveTestCommand(command); err != nil {
		return CommandResult{}, err
	}
	if ctx == nil {
		return CommandResult{}, errors.New("release workflow: context is required")
	}
	if err := ctx.Err(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow command: %w", err)
	}
	ctx = m.withConfigActivationAuthority(ctx)
	if err := m.requireActiveConfig(ctx); err != nil {
		return CommandResult{}, err
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || command == nil {
		return CommandResult{}, errors.New("release workflow: owner and command are required")
	}
	if ctx.Value(operationLifetimeContextKey{}) == nil {
		release, ok := m.borrowOperationLifetime()
		if !ok {
			return CommandResult{}, errors.New("release workflow: runtime generation retired")
		}
		defer release()
	}
	fingerprint, err := acceptedCommandFingerprint(command)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow %s fingerprint: %w", command.commandName(), err)
	}
	if create, ok := command.(CreateWorkflowCommand); ok {
		lock := m.commandLock(ownerID + "\x00create\x00" + strings.TrimSpace(create.IdempotencyKey))
		lock.Lock()
		defer lock.Unlock()
		return m.create(ctx, ownerID, create, fingerprint)
	}

	workflowID, expectedRevision, idempotencyKey, err := commandTarget(command)
	if err != nil {
		return CommandResult{}, err
	}
	ctx, legacyRecovery, err := m.legacyRecoveryMutationContext(ctx, ownerID, workflowID, command)
	if err != nil {
		return CommandResult{}, err
	}
	if !legacyRecovery {
		ctx, err = m.activeMutationContext(ctx, ownerID, workflowID)
		if err != nil {
			return CommandResult{}, err
		}
	}
	if err := m.requireOperationOwnership(ctx, ownerID, workflowID); err != nil {
		return CommandResult{}, err
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	if err := m.requireOperationOwnership(ctx, ownerID, workflowID); err != nil {
		return CommandResult{}, err
	}

	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow load: %w", err)
	}
	if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
		return CommandResult{}, err
	}
	ctx, err = m.withCommandRunLogLevel(ctx, ownerID, state, command)
	if err != nil {
		return CommandResult{}, err
	}
	ctx = withTrackerGuidanceHistory(ctx, state)
	receiptKey := commandReceiptKey(command.commandName(), idempotencyKey, fingerprint)
	if receipt, ok := state.Receipts[receiptKey]; ok {
		if receipt.Fingerprint != fingerprint {
			return CommandResult{}, ErrIdempotencyConflict
		}
		if receiptMediaIsCurrent(state.Workflow, receipt.Result.Media) && commandFinalizesMedia(command) {
			if err := m.finalizeRetainedMedia(ctx, ownerID, state.Workflow.ID, receipt.Result.Media, true); err != nil {
				return CommandResult{}, err
			}
		}
		if receiptMediaIsCurrent(state.Workflow, receipt.Result.Media) {
			if err := m.recordReusableMedia(ctx, ownerID, state.Workflow.ID, receipt.Result.Media, m.clock.Now().UTC()); err != nil {
				return CommandResult{}, err
			}
		}
		return cloneCommandResult(receipt.Result)
	}
	if state.Workflow.Revision != expectedRevision {
		return CommandResult{}, ErrRevisionConflict
	}

	priorWorkflow := state.Workflow
	priorActions := slices.Clone(state.Workflow.RequiredActions)
	priorComparisonMedia := state.ComparisonMedia
	priorHDRExtractions := maps.Clone(state.HDRExtractions)
	priorHDRMeasurements := cloneHDRMeasurements(state.HDRMeasurements)
	priorDuplicateReuse := state.PendingDuplicateReuse
	now := m.clock.Now().UTC()
	nextRevision := state.Workflow.Revision + 1
	result, err := m.apply(ctx, ownerID, &state, nextRevision, now, command)
	stoppedComparisons := retainsStoppedComparisons(command, result, err)
	expiredUploadProjection := retainsExpiredUploadProjection(command, result, err)
	if err != nil && !stoppedComparisons && !expiredUploadProjection {
		return CommandResult{}, err
	}
	if (result.Dupes != nil || result.TrackerApproval != nil) && (state.ComparisonMedia == nil || state.Workflow.Media != nil) {
		if err := m.restoreReusableMedia(ctx, ownerID, &state, priorWorkflow.Media, nextRevision, now, &result); err != nil {
			m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
			return CommandResult{}, err
		}
	}
	if err := m.retainClientInjectionReconciliations(ctx, ownerID, &state, priorActions, nextRevision); err != nil {
		m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
		return CommandResult{}, err
	}
	state.Workflow.Revision = nextRevision
	state.Workflow.UpdatedAt = now
	result.Workflow = state.Workflow
	result.InputReview = inputReviewContext(&state)
	if !expiredUploadProjection {
		if operationID, _ := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID); operationID != "" {
			m.checkpointCompositeStage(&state, operationID, command, nextRevision)
		}
	}
	if err := state.Workflow.Validate(); err != nil {
		m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
		return CommandResult{}, fmt.Errorf("release workflow validate transition: %w", err)
	}
	if !expiredUploadProjection {
		if state.Receipts == nil {
			state.Receipts = make(map[string]commandReceipt)
		}
		state.Receipts[receiptKey] = commandReceipt{Fingerprint: fingerprint, Result: result}
		if pending := state.PendingDryRunInjection; pending != nil && pending.Ref.Revision == nextRevision && result.DryRun != nil {
			pending.ReceiptKey = receiptKey
		}
	}
	commitCtx := ctx
	if retainsStoppedAudioAnalysis(command, result) || hdrStoppedResult(command, result) || stoppedComparisons {
		commitCtx = context.WithoutCancel(ctx)
		if stoppedComparisons {
			var cancel context.CancelFunc
			commitCtx, cancel = context.WithTimeout(commitCtx, 30*time.Second)
			defer cancel()
		}
	} else if err := ctx.Err(); err != nil {
		m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
		return CommandResult{}, fmt.Errorf("release workflow command canceled before commit: %w", err)
	}
	if commandCommitsMediaBeforeSave(command) {
		if err := m.finalizeRetainedMedia(commitCtx, ownerID, state.Workflow.ID, result.Media, true); err != nil {
			m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
			return CommandResult{}, err
		}
	}
	if err := m.prepareReusableDescriptions(commitCtx, ownerID, &state, result.Descriptions, now); err != nil {
		m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
		return CommandResult{}, err
	}
	if err := m.repository.Save(commitCtx, ownerID, expectedRevision, state); err != nil {
		m.cleanupUncommittedResult(ownerID, priorWorkflow, result)
		return CommandResult{}, fmt.Errorf("release workflow save: %w", err)
	}
	if pending := state.PendingDryRunInjection; pending != nil && pending.ReceiptKey == receiptKey {
		result, err := m.continueDryRunDecision(ctx, ownerID, &state, pending, m.clock.Now().UTC())
		if err == nil {
			return result, nil
		}
		// This command owns the dispatched phase and no more effects will run.
		// Use a fresh bounded context to publish the ledger's recovery outcome.
		recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		recovered, recoveryErr := m.settleDryRunDecision(recoveryCtx, ownerID, workflowID, pending)
		if recoveryErr != nil {
			return CommandResult{}, errors.Join(err, recoveryErr)
		}
		logging.FromContext(ctx, m.logger).Warnf(
			"releaseworkflow: stage=dry_run_decision state=recovered cause=%s", logging.SanitizeMessage(err.Error()),
		)
		return recovered, nil
	}
	if state.effectResolution != nil && priorWorkflow.DryRun != nil && state.Workflow.DryRun == nil {
		m.private.Delete(ownerID, state.Workflow.ID, uploadPlanPrivateResourceID(priorWorkflow.DryRun.ID))
	}
	if legacyRecovery {
		if err := m.finishLegacyInputRecovery(commitCtx, ownerID, workflowID); err != nil {
			return CommandResult{}, err
		}
	}
	if priorWorkflow.HDRComparison != nil && (state.Workflow.HDRComparison == nil || state.Workflow.HDRComparison.ID != priorWorkflow.HDRComparison.ID) {
		m.private.Delete(ownerID, state.Workflow.ID, hdrComparisonPrivateResourceID(priorWorkflow.HDRComparison.ID))
	}
	if priorComparisonMedia != nil && (state.ComparisonMedia == nil || *state.ComparisonMedia != *priorComparisonMedia) &&
		(state.Workflow.Media == nil || *state.Workflow.Media != *priorComparisonMedia) {
		m.private.Delete(ownerID, state.Workflow.ID, mediaPrivateResourceID(priorComparisonMedia.ID))
	}
	for id := range priorHDRExtractions {
		if _, retained := state.HDRExtractions[id]; !retained {
			m.private.Delete(ownerID, state.Workflow.ID, hdrExtractionPrivateResourceID(id))
		}
	}
	for id := range priorHDRMeasurements {
		if _, retained := state.HDRMeasurements[id]; !retained {
			m.private.Delete(ownerID, state.Workflow.ID, hdrMeasurementPrivateResourceID(id))
		}
	}
	if result.Dupes != nil || state.effectResolution != nil {
		m.cleanupSupersededDupeResources(ownerID, state.Workflow.ID, priorWorkflow, state.Workflow, state.ComparisonMedia)
	}
	if priorDuplicateReuse != nil && (state.PendingDuplicateReuse == nil ||
		priorDuplicateReuse.Assessment != state.PendingDuplicateReuse.Assessment) {
		m.private.Delete(ownerID, state.Workflow.ID, dupePrivateResourceID(priorDuplicateReuse.Assessment.ID))
	}
	if result.Media != nil || result.Descriptions != nil {
		m.cleanupSupersededMediaResources(ownerID, state.Workflow.ID, priorWorkflow, state.Workflow, state.ComparisonMedia)
	}
	if result.HDRAnalysis != nil {
		for _, prior := range state.HDRAnalyses {
			if prior.AttemptID != result.HDRAnalysis.AttemptID {
				m.private.Delete(ownerID, state.Workflow.ID, hdrAnalysisPrivateResourceID(prior.AttemptID))
			}
		}
	}
	if result.AudioAnalysis != nil {
		for _, prior := range state.AudioAnalyses {
			if prior.AttemptID != result.AudioAnalysis.AttemptID {
				m.private.Delete(ownerID, state.Workflow.ID, audioAnalysisPrivateResourceID(prior.AttemptID))
			}
		}
	}
	if commandFinalizesMedia(command) && !commandCommitsMediaBeforeSave(command) {
		if err := m.finalizeRetainedMedia(commitCtx, ownerID, state.Workflow.ID, result.Media, true); err != nil {
			return CommandResult{}, err
		}
	}
	if err := m.recordReusableMedia(commitCtx, ownerID, state.Workflow.ID, result.Media, now); err != nil {
		return CommandResult{}, err
	}
	if expiredUploadProjection {
		return CommandResult{}, err
	}
	return cloneCommandResult(result)
}

func retainsExpiredUploadProjection(command mutation, result CommandResult, err error) bool {
	_, ok := command.(ExecuteUploadsCommand)
	return ok && errors.Is(err, ErrInvalidTransition) && result.Projections != nil && result.Projections.Status == api.StageStatusStale
}

func retainsStoppedAudioAnalysis(command mutation, result CommandResult) bool {
	_, audioCommand := command.(AnalyzeAudioCommand)
	return audioCommand && result.AudioAnalysis != nil &&
		(result.AudioAnalysis.Status == api.StageStatusCanceled || result.AudioAnalysis.Status == api.StageStatusInterrupted)
}

func (m *Module) cleanupUncommittedResult(ownerID string, prior api.ReleaseWorkflow, result CommandResult) {
	workflowID := prior.ID
	if result.HDRComparison != nil && (prior.HDRComparison == nil || prior.HDRComparison.ID != result.HDRComparison.ID) {
		m.private.Delete(ownerID, workflowID, hdrComparisonPrivateResourceID(result.HDRComparison.ID))
	}
	if result.Descriptions != nil && (prior.Descriptions == nil || prior.Descriptions.ID != result.Descriptions.ID) {
		m.private.Delete(ownerID, workflowID, descriptionPrivateResourceID(result.Descriptions.ID))
	}
	if result.Dupes != nil {
		m.private.Delete(ownerID, workflowID, dupePrivateResourceID(result.Dupes.ID))
	}
	if result.Media != nil && (prior.Media == nil || prior.Media.ID != result.Media.ID) {
		m.private.Delete(ownerID, workflowID, mediaPrivateResourceID(result.Media.ID))
	}
	if result.HDRAnalysis != nil && (prior.HDRAnalysis == nil || prior.HDRAnalysis.ID != result.HDRAnalysis.ID) {
		m.private.Delete(ownerID, workflowID, hdrAnalysisPrivateResourceID(result.HDRAnalysis.AttemptID))
	}
	if result.AudioAnalysis != nil && (prior.AudioAnalysis == nil || prior.AudioAnalysis.ID != result.AudioAnalysis.ID) {
		m.private.Delete(ownerID, workflowID, audioAnalysisPrivateResourceID(result.AudioAnalysis.AttemptID))
	}
	if result.DryRun != nil {
		m.private.Delete(ownerID, workflowID, uploadPlanPrivateResourceID(result.DryRun.ID))
	}
	if result.UploadResult != nil && (prior.UploadResult == nil || prior.UploadResult.ID != result.UploadResult.ID) {
		m.private.Delete(ownerID, workflowID, registeredArtifactAuthorityPrivateResourceID(result.UploadResult.ID))
	}
}

func commandFinalizesMedia(command mutation) bool {
	switch command.(type) {
	case DeleteMediaArtifactsCommand, RemoveHostedImagesCommand:
		return true
	default:
		return false
	}
}

func receiptMediaIsCurrent(workflow api.ReleaseWorkflow, media *api.MediaArtifactSet) bool {
	return media != nil && workflow.Media != nil && media.ID == workflow.Media.ID && media.Revision == workflow.Media.Revision
}

// commandCommitsMediaBeforeSave selects commands whose staged local deletions
// commit before the snapshot save: a failed commit then fails the command while
// durable state still owns the artifact, so any retry is a fresh, valid delete.
// Hosted-image removal stays post-save because its cleanup belongs to the
// already-committed hosted-image revision.
func commandCommitsMediaBeforeSave(command mutation) bool {
	switch command.(type) {
	case DeleteMediaArtifactsCommand:
		return true
	default:
		return false
	}
}

func (m *Module) finalizeRetainedMedia(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	media *api.MediaArtifactSet,
	strict bool,
) error {
	if media == nil {
		return nil
	}
	value, err := m.private.Get(ownerID, workflowID, mediaPrivateResourceID(media.ID), m.clock.Now().UTC())
	if err != nil {
		if !strict && errors.Is(err, ErrPrivateResourceUnavailable) {
			return nil
		}
		return fmt.Errorf("release workflow finalize media mutation: %w", err)
	}
	committer, ok := value.(RetainedMediaCommitter)
	if !ok {
		return nil
	}
	if err := committer.Commit(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("release workflow finalize media mutation: %w", err)
	}
	return nil
}

func (m *Module) cleanupSupersededDupeResources(
	ownerID string,
	workflowID api.WorkflowID,
	prior api.ReleaseWorkflow,
	current api.ReleaseWorkflow,
	comparisonMedia *api.MediaArtifactSetRef,
) {
	if prior.Dupes != nil && (current.Dupes == nil || *prior.Dupes != *current.Dupes) {
		m.private.Delete(ownerID, workflowID, dupePrivateResourceID(prior.Dupes.ID))
	}
	if prior.Media != nil && (current.Media == nil || *prior.Media != *current.Media) &&
		(comparisonMedia == nil || *prior.Media != *comparisonMedia) {
		m.private.Delete(ownerID, workflowID, mediaPrivateResourceID(prior.Media.ID))
	}
	if prior.Descriptions != nil && (current.Descriptions == nil || *prior.Descriptions != *current.Descriptions) {
		m.private.Delete(ownerID, workflowID, descriptionPrivateResourceID(prior.Descriptions.ID))
	}
}

func (m *Module) cleanupSupersededMediaResources(
	ownerID string,
	workflowID api.WorkflowID,
	prior api.ReleaseWorkflow,
	current api.ReleaseWorkflow,
	comparisonMedia *api.MediaArtifactSetRef,
) {
	if prior.Media != nil && (current.Media == nil || *prior.Media != *current.Media) &&
		(comparisonMedia == nil || *prior.Media != *comparisonMedia) {
		m.private.Delete(ownerID, workflowID, mediaPrivateResourceID(prior.Media.ID))
	}
	if prior.Descriptions != nil && (current.Descriptions == nil || *prior.Descriptions != *current.Descriptions) {
		m.private.Delete(ownerID, workflowID, descriptionPrivateResourceID(prior.Descriptions.ID))
	}
}

// Start durably accepts one long-running command and returns its operation status.
// Idempotent retries return the retained status. Newly accepted work runs on
// coordinator-owned workers independently of the request context.
func (m *Module) Start(ctx context.Context, ownerID string, command Command) (api.WorkflowOperationStatus, error) {
	if err := m.rejectLiveTestCommand(command); err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	if ctx == nil {
		return api.WorkflowOperationStatus{}, errors.New("release workflow: context is required")
	}
	if err := ctx.Err(); err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow start operation: %w", err)
	}
	ctx = m.withConfigActivationAuthority(ctx)
	if err := m.requireActiveConfig(ctx); err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || command == nil {
		return api.WorkflowOperationStatus{}, errors.New("release workflow: owner and command are required")
	}
	operationKind, ok := operationKindForCommand(command)
	if !ok {
		return api.WorkflowOperationStatus{}, fmt.Errorf("%w: command %s is not long-running", ErrInvalidTransition, command.commandName())
	}
	workflowID, expectedRevision, idempotencyKey, err := commandTarget(command)
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	ctx, err = m.activeMutationContext(ctx, ownerID, workflowID)
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	if err := m.ensureOperationRecovery(ctx); err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	fingerprint, err := acceptedCommandFingerprint(command)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow %s fingerprint: %w", command.commandName(), err)
	}
	legacyFingerprint, err := command.commandFingerprint()
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow %s legacy fingerprint: %w", command.commandName(), err)
	}
	if prior, found, loadErr := m.loadActiveOperationReceipt(
		ctx,
		ownerID,
		workflowID,
		command.commandName(),
		idempotencyKey,
		fingerprint,
	); loadErr != nil {
		return api.WorkflowOperationStatus{}, loadErr
	} else if found {
		return prior, nil
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow start load: %w", err)
	}
	if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	ctx, err = m.withCommandRunLogLevel(ctx, ownerID, state, command)
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	if prior, found, loadErr := m.loadOperationReceipt(
		ctx,
		ownerID,
		workflowID,
		command.commandName(),
		idempotencyKey,
		fingerprint,
		legacyFingerprint,
		state,
	); loadErr != nil {
		return api.WorkflowOperationStatus{}, loadErr
	} else if found {
		return prior, nil
	}
	release, ok := m.borrowOperationLifetime()
	if !ok {
		return api.WorkflowOperationStatus{}, errors.New("release workflow: runtime generation retired")
	}
	transferredLifetime := false
	defer func() {
		if !transferredLifetime {
			release()
		}
	}()
	if state.Workflow.Revision != expectedRevision {
		return api.WorkflowOperationStatus{}, ErrRevisionConflict
	}
	operationID, err := m.newID("operation")
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	now := m.clock.Now().UTC()
	status := api.WorkflowOperationStatus{
		ID:         api.WorkflowOperationID(operationID),
		WorkflowID: workflowID,
		Revision:   expectedRevision,
		Sequence:   1,
		Command:    command.commandName(),
		Operation:  operationKind,
		Phase:      command.commandName(),
		Status:     api.StageStatusQueued,
		Message:    "Operation queued.",
		StartedAt:  now,
		UpdatedAt:  now,
	}
	if composite, ok := compositeUploadCommandTarget(command); ok {
		if state.Composite == nil || state.Composite.RequestFingerprint != composite.SessionFingerprint ||
			state.Composite.ActiveOperationID != "" {
			return api.WorkflowOperationStatus{}, ErrOperationConflict
		}
		if decision := composite.PreparationDecision; decision != nil {
			if err := m.requireOperationOwnership(ctx, ownerID, workflowID); err != nil {
				return api.WorkflowOperationStatus{}, err
			}
			if !slices.ContainsFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
				return action.ID == decision.ActionID && action.Kind == api.RequiredActionResolveTrackerPreparation &&
					action.Status == api.RequiredActionStatusPending && action.WorkflowRevision == expectedRevision &&
					(action.ExpiresAt == nil || action.ExpiresAt.After(now))
			}) {
				return api.WorkflowOperationStatus{}, fmt.Errorf("%w: upload preparation action is stale", ErrRevisionConflict)
			}
		}
		state.Composite.ActiveOperationID = status.ID
		state.Composite.LastOperationID = status.ID
		state.Composite.TerminalReason = ""
		if err := m.saveCompositeMetadata(ctx, ownerID, &state); err != nil {
			return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow bind composite operation: %w", err)
		}
		status.Items = compositeUploadInitialItems()
		status.Total = len(compositeUploadStages) * 100
	}
	if hdrCommand, ok := command.(AnalyzeHDRCommand); ok {
		hdrCommand.Comparison, err = m.resolveHDRComparison(ownerID, state, hdrCommand.Instructions)
		if err != nil {
			return api.WorkflowOperationStatus{}, err
		}
		command = hdrCommand
	}
	commandResourceID := operationCommandResourceID(status.ID)
	if err := m.private.Put(
		ownerID,
		workflowID,
		commandResourceID,
		durableOperationCommand{command: command},
		now.Add(workflowCommandTTL),
	); err != nil {
		if state.Composite != nil && state.Composite.ActiveOperationID == status.ID {
			state.Composite.ActiveOperationID = ""
			state.Composite.TerminalReason = "start_failed"
			_ = m.saveCompositeMetadata(ctx, ownerID, &state)
		}
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow retain operation command: %w", err)
	}
	record, idempotent, err := m.operations.CreateOperation(ctx, api.ReleaseWorkflowOperationRecord{
		OwnerID:            ownerID,
		WorkflowID:         workflowID,
		OperationID:        status.ID,
		ExpectedRevision:   expectedRevision,
		IdempotencyKey:     strings.TrimSpace(idempotencyKey),
		CommandFingerprint: fingerprint,
		ProcessEpoch:       m.processEpoch,
		Status:             status,
	})
	if err != nil {
		m.private.Delete(ownerID, workflowID, commandResourceID)
		if state.Composite != nil && state.Composite.ActiveOperationID == status.ID {
			state.Composite.ActiveOperationID = ""
			state.Composite.TerminalReason = "start_failed"
			_ = m.saveCompositeMetadata(ctx, ownerID, &state)
		}
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow create operation: %w", err)
	}
	if idempotent {
		m.private.Delete(ownerID, workflowID, commandResourceID)
		return cloneWorkflowOperationStatus(record.Status, "start idempotent operation")
	}
	if err := m.durability.ClaimWork(ctx, workflowWorkRecord(record, status, now, nil)); err != nil {
		if m.failAcceptedOperation(ctx, record, false, "Operation work could not be claimed. Retry the stage.") {
			m.finishCompositeAdmissionLocked(ctx, ownerID, &state, record.OperationID)
		}
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow claim operation work: %w", err)
	}
	events, err := m.durability.AppendEvents(ctx, ownerID, workflowID, projectOperationEvents(status))
	if err != nil {
		if m.failAcceptedOperation(ctx, record, true, "Operation queue could not be published. Retry the stage.") {
			m.finishCompositeAdmissionLocked(ctx, ownerID, &state, record.OperationID)
		}
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow append queued operation event: %w", err)
	}
	status.Events = events
	sourcePath := cmp.Or(strings.TrimSpace(state.SourcePath), currentWorkflowSourcePath(&state))
	if _, preparing := command.(PrepareReleaseCommand); sourcePath == "" && preparing {
		sourcePath = m.activeOperationLogPath(ctx, ownerID, workflowID)
	}
	m.dispatchOperationWorker(ctx, ownerID, sourcePath, command, record, release)
	transferredLifetime = true
	return cloneWorkflowOperationStatus(status, "start operation")
}

// dispatchOperationWorker takes ownership of release, including rejected
// dispatches. Accepted work outlives the request context and remains tracked
// until operation cleanup and runtime-lifetime release have both finished.
func (m *Module) dispatchOperationWorker(
	ctx context.Context,
	ownerID string,
	sourcePath string,
	command Command,
	record api.ReleaseWorkflowOperationRecord,
	release func(),
) {
	workerCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	workerDone := make(chan struct{})
	m.operationWorkersMu.Lock()
	if _, exists := m.operationWorkers[record.OperationID]; exists || m.shuttingDown.Load() {
		m.operationWorkersMu.Unlock()
		cancel()
		if release != nil {
			release()
		}
		return
	}
	m.operationWorkers[record.OperationID] = operationWorker{
		ownerID:    record.OwnerID,
		workflowID: record.WorkflowID,
		cancel:     cancel,
		done:       workerDone,
	}
	m.operationWorkersMu.Unlock()
	go func() {
		defer func() {
			cancel()
			if release != nil {
				release()
			}
			m.operationWorkersMu.Lock()
			delete(m.operationWorkers, record.OperationID)
			close(workerDone)
			m.operationWorkersMu.Unlock()
		}()
		runCtx, finishLogs := m.beginInputLog(workerCtx, sourcePath, string(record.Status.Operation))
		logging.FromContext(runCtx, m.logger).Debugf("input: running operation kind=%s", record.Status.Operation)
		m.runOperation(context.WithValue(runCtx, operationLifetimeContextKey{}, struct{}{}), ownerID, command, record)
		outcome := ""
		if current, err := m.operations.LoadOperation(context.WithoutCancel(runCtx), ownerID, record.WorkflowID, record.OperationID); err == nil {
			switch {
			case current.ProcessEpoch != record.ProcessEpoch:
				outcome = string(api.StageStatusInterrupted)
			case isTerminalProgressStatus(current.Status.Status):
				outcome = string(current.Status.Status)
			}
		}
		finishLogs("", outcome)
	}()
}

func (m *Module) borrowOperationLifetime() (func(), bool) {
	if m.operationLifetime == nil {
		return func() {}, true
	}
	return m.operationLifetime()
}

func (m *Module) loadActiveOperationReceipt(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	commandName string,
	idempotencyKey string,
	fingerprint api.WorkflowFingerprint,
) (api.WorkflowOperationStatus, bool, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return api.WorkflowOperationStatus{}, false, nil
	}
	prior, err := m.operations.LoadOperationByIdempotency(ctx, ownerID, workflowID, commandName, idempotencyKey)
	switch {
	case err == nil:
		if isTerminalProgressStatus(prior.Status.Status) {
			return api.WorkflowOperationStatus{}, false, nil
		}
		if prior.CommandFingerprint != fingerprint {
			return api.WorkflowOperationStatus{}, false, ErrOperationConflict
		}
		status, cloneErr := cloneWorkflowOperationStatus(prior.Status, "load active operation receipt")
		return status, true, cloneErr
	case errors.Is(err, ErrWorkflowNotFound):
		return api.WorkflowOperationStatus{}, false, nil
	default:
		return api.WorkflowOperationStatus{}, false, fmt.Errorf("release workflow load active operation receipt: %w", err)
	}
}

func (m *Module) loadOperationReceipt(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	commandName string,
	idempotencyKey string,
	fingerprint api.WorkflowFingerprint,
	legacyFingerprint api.WorkflowFingerprint,
	state State,
) (api.WorkflowOperationStatus, bool, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return api.WorkflowOperationStatus{}, false, nil
	}
	prior, err := m.operations.LoadOperationByIdempotency(
		ctx,
		ownerID,
		workflowID,
		commandName,
		idempotencyKey,
	)
	switch {
	case err == nil:
		if prior.CommandFingerprint != fingerprint {
			if prior.CommandFingerprint == legacyFingerprint {
				stale, staleErr := m.markOperationResultStale(ctx, prior)
				return stale, true, staleErr
			}
			return api.WorkflowOperationStatus{}, false, ErrOperationConflict
		}
		if operationClaimsSuccessfulResult(prior.Status) {
			isCurrent := m.operationResultIsCurrent(ownerID, prior.Status.Result, state)
			if !isCurrent && prior.Status.Command == (RetryClientInjectionsCommand{}).commandName() {
				isCurrent = retainedSameGenerationUploadResultCurrent(prior.Status.Result, state)
			}
			if !isCurrent {
				stale, staleErr := m.markOperationResultStale(ctx, prior)
				return stale, true, staleErr
			}
		}
		if isTerminalProgressStatus(prior.Status.Status) {
			if waitErr := m.waitForOperationCleanup(ctx, prior.OperationID); waitErr != nil {
				return api.WorkflowOperationStatus{}, false, waitErr
			}
		}
		status, cloneErr := cloneWorkflowOperationStatus(prior.Status, "load operation receipt")
		return status, true, cloneErr
	case errors.Is(err, ErrWorkflowNotFound):
		return api.WorkflowOperationStatus{}, false, nil
	default:
		return api.WorkflowOperationStatus{}, false, fmt.Errorf("release workflow load operation receipt: %w", err)
	}
}

func operationClaimsSuccessfulResult(status api.WorkflowOperationStatus) bool {
	return status.Status == api.StageStatusCompleted || status.Status == api.StageStatusPartial || status.Status == api.StageStatusExecuted
}

func (m *Module) operationResultIsCurrent(ownerID string, result *api.WorkflowOperationResult, state State) bool {
	if result == nil || result.WorkflowRevision == 0 || result.RefRevision == 0 || strings.TrimSpace(result.RefID) == "" {
		return false
	}
	switch result.Kind {
	case api.WorkflowOperationResultAlreadyUploaded:
		return state.Workflow.AllSelectedTrackersAlreadyUploaded() && string(state.Workflow.ID) == result.RefID && state.Workflow.Revision == result.RefRevision
	case api.WorkflowOperationResultRelease:
		ref := state.Workflow.Release
		snapshot, ok := state.Releases[api.ReleaseSnapshotID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultInputReadiness:
		ref := state.Workflow.InputReadiness
		snapshot, ok := state.InputReadiness[api.InputReadinessSnapshotID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultProjections:
		ref := state.Workflow.TrackerProjections
		snapshot, ok := state.Projections[api.TrackerReleaseProjectionSetID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultPreflight:
		ref := state.Workflow.TrackerPreflight
		snapshot, ok := state.Preflights[api.TrackerPreflightAssessmentID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultDupes:
		ref := state.Workflow.Dupes
		snapshot, ok := state.Dupes[api.DupeAssessmentID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultMedia:
		ref := state.Workflow.Media
		snapshot, ok := state.Media[api.MediaArtifactSetID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultHDRAnalysis:
		ref := state.Workflow.HDRAnalysis
		snapshot, ok := state.HDRAnalyses[api.HDRAnalysisResultID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultAudioAnalysis:
		ref := state.Workflow.AudioAnalysis
		snapshot, ok := state.AudioAnalyses[api.AudioAnalysisResultID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultDescriptions:
		ref := state.Workflow.Descriptions
		snapshot, ok := state.Descriptions[api.DescriptionSetID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	case api.WorkflowOperationResultDryRun:
		ref := state.Workflow.DryRun
		snapshot, ok := state.DryRuns[api.UploadDryRunResultID(result.RefID)]
		if ref == nil || string(ref.ID) != result.RefID || ref.Revision != result.RefRevision || !ok || snapshot.Revision != result.RefRevision {
			return false
		}
		if dryRunHasExpiredRuleFailure(snapshot) {
			return true
		}
		_, err := m.private.Get(
			ownerID,
			state.Workflow.ID,
			uploadPlanPrivateResourceID(snapshot.ID),
			m.clock.Now().UTC(),
		)
		return err == nil
	case api.WorkflowOperationResultUpload:
		ref := state.Workflow.UploadResult
		snapshot, ok := state.UploadResults[api.UploadResultID(result.RefID)]
		return ref != nil && string(ref.ID) == result.RefID && ref.Revision == result.RefRevision && ok && snapshot.Revision == result.RefRevision
	}
	return false
}

func (m *Module) markOperationResultStale(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
) (api.WorkflowOperationStatus, error) {
	status, err := m.mutateOperationIf(ctx, record.OwnerID, record.WorkflowID, record.OperationID, func(status *api.WorkflowOperationStatus) bool {
		if status.Status == api.StageStatusStale {
			return false
		}
		now := m.clock.Now().UTC()
		status.Status = api.StageStatusStale
		status.Message = "The operation result is no longer current. Reprepare the workflow."
		status.ResultRevision = 0
		status.Result = nil
		status.CompletedAt = &now
		status.Failures = []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureStaleResult,
				Operation: status.Operation,
				Message:   "The operation result is no longer current. Reprepare the workflow.",
				Recovery:  api.OperationRecoveryReprepare,
			},
		}}
		return true
	})
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow mark stale operation result: %w", err)
	}
	return status, nil
}

func operationKindForCommand(command Command) (api.OperationKind, bool) {
	return CommandOperationKind(command)
}

func (m *Module) requireOperationOwnership(ctx context.Context, ownerID string, workflowID api.WorkflowID) error {
	records, err := m.operations.ListActiveOperations(ctx)
	if err != nil {
		return fmt.Errorf("release workflow list active operations: %w", err)
	}
	operationID, _ := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID)
	for _, record := range records {
		if record.OwnerID != ownerID || record.WorkflowID != workflowID {
			continue
		}
		if operationID == record.OperationID {
			return nil
		}
		return ErrOperationConflict
	}
	return nil
}

func (m *Module) runOperation(
	ctx context.Context,
	ownerID string,
	command Command,
	record api.ReleaseWorkflowOperationRecord,
) {
	// Lease renewal is part of worker cleanup and must join before lifetime release.
	workerLeaseCtx, cancelLease := context.WithCancel(ctx)
	leaseDone := make(chan struct{})
	go func() {
		defer close(leaseDone)
		m.renewOperationWorkLease(workerLeaseCtx, record)
	}()
	stopLease := func() {
		cancelLease()
		<-leaseDone
	}
	defer stopLease()
	_, runningErr := m.mutateOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID, func(status *api.WorkflowOperationStatus) {
		status.Status = api.StageStatusRunning
		status.Message = "Operation running."
	})
	if runningErr != nil {
		if m.failAcceptedOperation(ctx, record, true, "Operation could not begin. Retry the stage.") {
			if err := m.finishCompositeSession(ctx, record.OwnerID, record.WorkflowID, record.OperationID, "admission_failed"); err != nil {
				logging.FromContext(ctx, m.logger).Warnf(
					"releaseworkflow: workflow=%s operation=%s stage=admission_composite_cleanup state=retry_pending cause=%s",
					record.WorkflowID,
					record.OperationID,
					logging.SanitizeMessage(err.Error()),
				)
			}
		}
		return
	}
	workerCtx := context.WithValue(ctx, operationExecutionContextKey{}, record.OperationID)
	closeProgress := func() {}
	if _, composite := compositeUploadCommandTarget(command); composite {
		workerCtx = api.WithWorkflowExternalEffectReporter(
			workerCtx,
			newDurableExternalEffectReporter(m, record.OwnerID, record.WorkflowID, record.OperationID),
		)
	} else {
		workerCtx, closeProgress = m.withOperationReporters(workerCtx, record.OwnerID, record.WorkflowID, record.OperationID)
	}
	var (
		result CommandResult
		err    error
	)
	if composite, ok := compositeUploadCommandTarget(command); ok {
		result, err = m.runCompositeUpload(workerCtx, ownerID, composite)
	} else {
		result, err = m.Execute(workerCtx, ownerID, command)
	}
	closeProgress()
	stopLease()
	terminalStatus := api.StageStatusFailed
	var operationResult *api.WorkflowOperationResult
	if err == nil {
		if _, composite := compositeUploadCommandTarget(command); composite {
			terminalStatus = compositeUploadTerminalStatus(result)
			operationResult = compositeUploadResult(result)
		} else {
			terminalStatus = terminalOperationStatus(command, result)
			operationResult, err = operationResultForCommand(command, result)
		}
		requiresResult := operationClaimsSuccessfulResult(api.WorkflowOperationStatus{Status: terminalStatus})
		if _, composite := compositeUploadCommandTarget(command); composite && terminalStatus == api.StageStatusPartial {
			requiresResult = false
		}
		if err == nil && requiresResult && operationResult == nil {
			err = fmt.Errorf("release workflow %s terminal result descriptor is missing", command.commandName())
		}
	}
	privateErr := err
	if err != nil {
		err = m.operationErrorClassifier(record.Status.Operation, err)
		logging.FromContext(ctx, m.logger).Errorf(
			"releaseworkflow: command=%s operation=%s stage=%s state=failed cause=%s",
			command.commandName(),
			record.Status.Operation,
			record.Status.Phase,
			logging.SanitizeMessage(privateErr.Error()),
		)
	}
	if terminalErr := m.completeOperation(ctx, record, func(status *api.WorkflowOperationStatus) {
		now := m.clock.Now().UTC()
		status.CompletedAt = &now
		switch {
		case errors.Is(err, context.Canceled):
			status.Status = api.StageStatusCanceled
			status.Message = "Operation canceled."
		case err != nil:
			status.Status = api.StageStatusFailed
			failure, ok := api.AsOperationFailure(err)
			if !ok {
				failure = api.OperationFailure{
					Code:      api.OperationFailureInternal,
					Operation: status.Operation,
					Message:   "The operation could not be completed.",
					Recovery:  api.OperationRecoveryRetry,
				}
			}
			status.Message = failure.Message
			status.Failures = []api.WorkflowFailure{{Failure: failure}}
		default:
			status.Status = terminalStatus
			status.ResultRevision = result.Workflow.Revision
			status.Result = operationResult
			for _, tracker := range detachedClientRetryResults(command, result) {
				status.Failures = append(status.Failures, tracker.Failures...)
			}
			if terminalStatus != api.StageStatusBlocked {
				status.Progress = 100
				status.Completed = max(status.Completed, status.Total)
			}
			if status.Operation == api.OperationKindHDRAnalysis && result.HDRAnalysis != nil {
				for _, target := range result.HDRAnalysis.Targets {
					failures := []*api.HDRAnalysisFailure{target.Failure}
					for _, format := range target.Formats {
						failures = append(failures, format.Failure)
					}
					for _, hdrFailure := range failures {
						if hdrFailure == nil {
							continue
						}
						classified := m.operationErrorClassifier(status.Operation, api.NewHDRAnalysisError(*hdrFailure, nil))
						if failure, ok := api.AsOperationFailure(classified); ok {
							status.Failures = append(status.Failures, api.WorkflowFailure{Failure: failure})
						}
					}
				}
			}
			switch status.Status {
			case api.StageStatusBlocked:
				status.Message = "Operation requires action."
			case api.StageStatusFailed:
				status.Message = "Operation completed with retained failures."
				status.Failures = append(status.Failures, result.Workflow.Failures...)
			case api.StageStatusPartial:
				status.Message = "Operation completed with mixed outcomes."
			case api.StageStatusExecuted:
				status.Message = "Operation executed."
			case api.StageStatusInterrupted:
				status.Message = "Operation interrupted."
			case api.StageStatusCanceled:
				status.Message = "Operation canceled."
			case api.StageStatusPending,
				api.StageStatusQueued,
				api.StageStatusReady,
				api.StageStatusStale,
				api.StageStatusSkipped,
				api.StageStatusRunning,
				api.StageStatusCompleted,
				api.StageStatusUnavailable:
				status.Message = "Operation complete."
			}
		}
	}); terminalErr != nil && !errors.Is(terminalErr, ErrOperationConflict) {
		logging.FromContext(ctx, m.logger).Warnf(
			"releaseworkflow: workflow=%s operation=%s stage=work_completion state=retry_pending cause=%s",
			record.WorkflowID,
			record.OperationID,
			logging.SanitizeMessage(terminalErr.Error()),
		)
	}
}

func (m *Module) completeOperation(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	mutate func(*api.WorkflowOperationStatus),
) error {
	lock := m.operationLock(record.OperationID)
	lock.Lock()
	defer lock.Unlock()

	operationCtx := context.WithoutCancel(ctx)
	current, err := m.operations.LoadOperation(operationCtx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow load operation for completion: %w", err)
	}
	if current.ProcessEpoch != m.processEpoch || !workflowOperationActive(current.Status.Status) {
		return ErrOperationConflict
	}
	expectedSequence := current.Status.Sequence
	previousStatus, err := cloneWorkflowOperationStatus(current.Status, "capture operation state before completion")
	if err != nil {
		return err
	}
	current.Status.Events = nil
	mutate(&current.Status)
	current.Status.Sequence = expectedSequence + 1
	current.Status.UpdatedAt = m.clock.Now().UTC()
	current.ProcessEpoch = m.processEpoch
	sanitizeWorkflowOperationStatus(&current.Status)
	eventChanges := projectOperationEventChanges(previousStatus, current.Status)
	current.Status.Events = eventChanges

	completedAt := current.Status.UpdatedAt
	if err := m.durability.CompleteWork(
		operationCtx,
		workflowWorkRecord(current, current.Status, current.Status.UpdatedAt, &completedAt),
	); err != nil {
		return fmt.Errorf("release workflow complete operation work: %w", err)
	}
	if err := m.operations.SaveOperation(operationCtx, expectedSequence, current); err != nil {
		if retryErr := m.operations.SaveOperation(operationCtx, expectedSequence, current); retryErr != nil {
			return fmt.Errorf("release workflow publish completed operation: %w", retryErr)
		}
	}
	m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
	_, err = m.durability.AppendEvents(
		operationCtx,
		current.OwnerID,
		current.WorkflowID,
		eventChanges,
	)
	if err != nil {
		return fmt.Errorf("release workflow append completed operation events: %w", err)
	}
	return nil
}

// failAcceptedOperation closes an operation which was accepted before one of
// its admission steps failed. It runs on a fresh bounded context so a request
// cancellation cannot leave a same-process queued operation blocking retries.
func (m *Module) failAcceptedOperation(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	claimedWork bool,
	reason string,
) bool {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), operationCleanupTTL)
	defer cancel()
	if claimedWork {
		if err := m.completeOperation(cleanupCtx, record, m.operationAdmissionFailure(reason)); err == nil {
			return true
		} else if _, loadErr := recoveredOperationStatus(cleanupCtx, m.operations, record); loadErr == nil {
			return true
		}
	}
	if err := m.publishOperationAdmissionFailure(cleanupCtx, record, reason); err != nil {
		logging.FromContext(ctx, m.logger).Warnf(
			"releaseworkflow: workflow=%s operation=%s stage=admission_cleanup state=failed cause=%s",
			record.WorkflowID,
			record.OperationID,
			logging.SanitizeMessage(err.Error()),
		)
		return false
	}
	return true
}

// finishCompositeAdmissionLocked clears a composite slot after its matching
// accepted operation is terminal. The caller holds the workflow command lock.
func (m *Module) finishCompositeAdmissionLocked(
	ctx context.Context,
	ownerID string,
	state *State,
	operationID api.WorkflowOperationID,
) {
	if state == nil || state.Composite == nil || state.Composite.ActiveOperationID != operationID {
		return
	}
	state.Composite.ActiveOperationID = ""
	state.Composite.LastOperationID = operationID
	state.Composite.TerminalReason = "admission_failed"
	if err := m.saveCompositeMetadata(context.WithoutCancel(ctx), ownerID, state); err != nil {
		logging.FromContext(ctx, m.logger).Warnf(
			"releaseworkflow: workflow=%s operation=%s stage=admission_composite_cleanup state=retry_pending cause=%s",
			state.Workflow.ID,
			operationID,
			logging.SanitizeMessage(err.Error()),
		)
	}
}

func (m *Module) operationAdmissionFailure(reason string) func(*api.WorkflowOperationStatus) {
	return func(status *api.WorkflowOperationStatus) {
		now := m.clock.Now().UTC()
		status.Status = api.StageStatusFailed
		status.Message = "Operation setup failed. Retry the stage."
		status.CompletedAt = &now
		status.Failures = []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureInternal,
				Operation: status.Operation,
				Message:   "Operation setup failed. Retry the stage.",
				Recovery:  api.OperationRecoveryRetry,
			},
			Resource: logging.SanitizeMessage(reason),
		}}
	}
}

func recoveredOperationStatus(
	ctx context.Context,
	repository OperationRepository,
	record api.ReleaseWorkflowOperationRecord,
) (api.WorkflowOperationStatus, error) {
	current, err := repository.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow load recovered operation: %w", err)
	}
	if workflowOperationActive(current.Status.Status) {
		return api.WorkflowOperationStatus{}, ErrOperationConflict
	}
	return cloneWorkflowOperationStatus(current.Status, "recover terminal operation")
}

func (m *Module) publishOperationAdmissionFailure(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	reason string,
) error {
	lock := m.operationLock(record.OperationID)
	lock.Lock()
	defer lock.Unlock()
	current, err := m.operations.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow load admission operation: %w", err)
	}
	if !workflowOperationActive(current.Status.Status) {
		m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
		return nil
	}
	expectedSequence := current.Status.Sequence
	previous, err := cloneWorkflowOperationStatus(current.Status, "capture admission operation state")
	if err != nil {
		return err
	}
	current.Status.Events = nil
	m.operationAdmissionFailure(reason)(&current.Status)
	current.Status.Sequence = expectedSequence + 1
	current.Status.UpdatedAt = m.clock.Now().UTC()
	current.ProcessEpoch = m.processEpoch
	sanitizeWorkflowOperationStatus(&current.Status)
	events := projectOperationEventChanges(previous, current.Status)
	current.Status.Events = events
	if err := m.operations.SaveOperation(ctx, expectedSequence, current); err != nil {
		return fmt.Errorf("release workflow save admission operation: %w", err)
	}
	m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
	if _, err := m.durability.AppendEvents(ctx, current.OwnerID, current.WorkflowID, events); err != nil {
		return fmt.Errorf("release workflow append admission events: %w", err)
	}
	return nil
}

func (m *Module) renewOperationWorkLease(ctx context.Context, record api.ReleaseWorkflowOperationRecord) {
	ticker := time.NewTicker(workflowWorkHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := m.clock.Now().UTC()
			renewal := api.ReleaseWorkflowWorkRecord{
				OwnerID:        record.OwnerID,
				WorkflowID:     record.WorkflowID,
				OperationID:    record.OperationID,
				LeaseOwner:     m.processEpoch,
				LeaseExpiresAt: now.Add(workflowWorkLeaseTTL),
				Checkpoint:     []byte(`{}`),
				UpdatedAt:      now,
			}
			if err := m.durability.RenewWork(ctx, renewal); err != nil {
				if ctx.Err() != nil {
					return
				}
				m.operationWorkersMu.Lock()
				worker := m.operationWorkers[record.OperationID]
				m.operationWorkersMu.Unlock()
				if worker.cancel != nil {
					worker.cancel()
				}
				return
			}
		}
	}
}

// detachedClientRetryResults returns the retried tracker outcomes when the
// workflow no longer references their upload result. The operation is then the
// only readback for the retry.
func detachedClientRetryResults(command Command, result CommandResult) []api.UploadTrackerResult {
	if _, ok := command.(RetryClientInjectionsCommand); !ok || result.UploadResult == nil ||
		(result.Workflow.UploadResult != nil && result.Workflow.UploadResult.ID == result.UploadResult.ID) {
		return nil
	}
	return result.UploadResult.Results
}

func operationResultForCommand(command Command, result CommandResult) (*api.WorkflowOperationResult, error) {
	if result.Workflow.AllSelectedTrackersAlreadyUploaded() && len(detachedClientRetryResults(command, result)) == 0 {
		return compositeUploadResult(result), nil
	}
	var (
		kind     api.WorkflowOperationResultKind
		refID    string
		revision api.WorkflowRevision
	)
	switch command.(type) {
	case PrepareReleaseCommand, ResetReleaseCommand, SelectBlurayCandidateCommand:
		kind = api.WorkflowOperationResultRelease
		if result.Release != nil {
			refID, revision = string(result.Release.ID), result.Release.Revision
		}
	case ProjectTrackersCommand:
		kind = api.WorkflowOperationResultProjections
		if result.Projections != nil {
			refID, revision = string(result.Projections.ID), result.Projections.Revision
		}
	case EvaluateInputReadinessCommand:
		kind = api.WorkflowOperationResultInputReadiness
		if result.InputReadiness != nil {
			refID, revision = string(result.InputReadiness.ID), result.InputReadiness.Revision
		}
	case PreflightTrackersCommand:
		kind = api.WorkflowOperationResultPreflight
		if result.Preflight != nil {
			refID, revision = string(result.Preflight.ID), result.Preflight.Revision
		}
	case CheckDuplicatesCommand:
		kind = api.WorkflowOperationResultDupes
		if result.Dupes != nil {
			refID, revision = string(result.Dupes.ID), result.Dupes.Revision
		}
	case CaptureMediaCommand, UploadMediaImagesCommand, EditComparisonsCommand, RestoreComparisonsCommand:
		kind = api.WorkflowOperationResultMedia
		if result.Media != nil {
			refID, revision = string(result.Media.ID), result.Media.Revision
		}
	case AnalyzeHDRCommand:
		kind = api.WorkflowOperationResultHDRAnalysis
		if result.HDRAnalysis != nil {
			refID, revision = string(result.HDRAnalysis.ID), result.HDRAnalysis.Revision
		}
	case AnalyzeAudioCommand:
		kind = api.WorkflowOperationResultAudioAnalysis
		if result.AudioAnalysis != nil {
			refID, revision = string(result.AudioAnalysis.ID), result.AudioAnalysis.Revision
		}
	case GenerateDescriptionsCommand:
		kind = api.WorkflowOperationResultDescriptions
		if result.Descriptions != nil {
			refID, revision = string(result.Descriptions.ID), result.Descriptions.Revision
		}
	case DryRunUploadsCommand, resolveTrackerPreparationCommand:
		kind = api.WorkflowOperationResultDryRun
		if result.DryRun != nil {
			refID, revision = string(result.DryRun.ID), result.DryRun.Revision
		}
	case ExecuteUploadsCommand, RetryFailedUploadsCommand, RetryClientInjectionsCommand:
		kind = api.WorkflowOperationResultUpload
		if result.UploadResult != nil {
			refID, revision = string(result.UploadResult.ID), result.UploadResult.Revision
		}
	default:
		return nil, nil
	}
	if strings.TrimSpace(refID) == "" || revision == 0 {
		return nil, nil
	}
	if result.Workflow.Revision == 0 || revision > result.Workflow.Revision {
		return nil, fmt.Errorf("release workflow %s terminal result lineage is invalid", command.commandName())
	}
	return &api.WorkflowOperationResult{
		Kind:             kind,
		WorkflowRevision: result.Workflow.Revision,
		RefID:            refID,
		RefRevision:      revision,
	}, nil
}

func terminalOperationStatus(command Command, result CommandResult) api.StageStatus {
	stageStatus := api.StageStatusCompleted
	switch command.(type) {
	case PrepareReleaseCommand:
		switch result.Workflow.Status {
		case api.WorkflowStatusBlocked:
			stageStatus = api.StageStatusBlocked
		case api.WorkflowStatusFailed:
			stageStatus = api.StageStatusFailed
		case api.WorkflowStatusDraft, api.WorkflowStatusActive, api.WorkflowStatusCompleted, api.WorkflowStatusCanceled:
		}
	case ProjectTrackersCommand:
		if result.Projections != nil {
			stageStatus = result.Projections.Status
		}
	case EvaluateInputReadinessCommand:
		if result.InputReadiness != nil {
			stageStatus = result.InputReadiness.Status
		}
	case PreflightTrackersCommand:
		if result.Preflight != nil {
			stageStatus = result.Preflight.Status
		}
	case CheckDuplicatesCommand:
		if result.Dupes != nil {
			stageStatus = result.Dupes.Status
		}
	case CaptureMediaCommand, EditComparisonsCommand, RestoreComparisonsCommand:
		if result.Media != nil {
			stageStatus = result.Media.Status
		}
	case AnalyzeHDRCommand:
		if result.HDRAnalysis != nil {
			stageStatus = result.HDRAnalysis.Status
		}
	case AnalyzeAudioCommand:
		if result.AudioAnalysis != nil {
			stageStatus = result.AudioAnalysis.Status
		}
	case UploadMediaImagesCommand:
		if result.Media != nil && len(result.Media.HostAttempts) > 0 {
			hasHostedResult := slices.ContainsFunc(latestHostedImageAttempts(result.Media.HostAttempts), func(attempt api.HostedImageAttempt) bool {
				return len(attempt.Results) > 0
			})
			hasUnresolvedFailure := slices.ContainsFunc(result.Media.Failures, func(failure api.WorkflowFailure) bool {
				return failure.Failure.Operation == api.OperationKindImageHosting
			})
			switch {
			case hasUnresolvedFailure && hasHostedResult:
				stageStatus = api.StageStatusPartial
			case hasUnresolvedFailure:
				stageStatus = api.StageStatusFailed
			}
		}
	case GenerateDescriptionsCommand:
		if result.Descriptions != nil {
			stageStatus = result.Descriptions.Status
		}
	case DryRunUploadsCommand:
		if result.DryRun != nil {
			stageStatus = result.DryRun.Status
		}
	case resolveTrackerPreparationCommand:
		if result.DryRun != nil {
			stageStatus = result.DryRun.Status
		} else if result.Workflow.Status == api.WorkflowStatusBlocked {
			stageStatus = api.StageStatusBlocked
		}
	case ExecuteUploadsCommand, RetryFailedUploadsCommand, RetryClientInjectionsCommand:
		stageStatus = api.StageStatusExecuted
		if retried := detachedClientRetryResults(command, result); len(retried) > 0 {
			stageStatus = derivedUploadResultStatus(retried)
		}
	}
	switch stageStatus {
	case api.StageStatusReady, api.StageStatusSkipped:
		return api.StageStatusCompleted
	case api.StageStatusBlocked, api.StageStatusFailed, api.StageStatusPartial, api.StageStatusExecuted:
		return stageStatus
	case api.StageStatusCanceled:
		return api.StageStatusCanceled
	case api.StageStatusInterrupted:
		return api.StageStatusInterrupted
	case api.StageStatusPending,
		api.StageStatusQueued,
		api.StageStatusStale,
		api.StageStatusRunning,
		api.StageStatusCompleted,
		api.StageStatusUnavailable:
		return api.StageStatusCompleted
	}
	return api.StageStatusCompleted
}

func latestHostedImageAttempts(attempts []api.HostedImageAttempt) []api.HostedImageAttempt {
	var latest time.Time
	for _, attempt := range attempts {
		if attempt.AttemptedAt.After(latest) {
			latest = attempt.AttemptedAt
		}
	}
	if latest.IsZero() {
		return attempts
	}
	return slices.DeleteFunc(append([]api.HostedImageAttempt(nil), attempts...), func(attempt api.HostedImageAttempt) bool {
		return !attempt.AttemptedAt.Equal(latest)
	})
}

func (m *Module) ensureOperationRecovery(ctx context.Context) error {
	return m.recoverOperationsOnce(ctx, false, 0)
}

func (m *Module) discardInterruptedOperations(ctx context.Context) error {
	return m.recoverOperationsOnce(ctx, true, workflowWorkLeaseTTL+5*time.Second)
}

// recoverOperationsOnce settles prior-process operations once after a successful pass.
// Startup recovery waits within one deadline for live work leases and interrupts unfinished work;
// ordinary recovery may resume a valid retained command after its lease ends.
// Completed work checkpoints are published in either mode.
func (m *Module) recoverOperationsOnce(ctx context.Context, discardInterrupted bool, maxWait time.Duration) (recoveryErr error) {
	m.operationRecoveryMu.Lock()
	defer m.operationRecoveryMu.Unlock()
	if discardInterrupted {
		m.startupRecoveryRequested = true
	}
	discardInterrupted = discardInterrupted || m.startupRecoveryRequested
	if discardInterrupted && maxWait == 0 {
		maxWait = workflowWorkLeaseTTL + 5*time.Second
	}
	if m.operationRecovered && (!discardInterrupted || m.startupRecoveryCompleted) {
		return nil
	}
	previouslyRecovered, previouslyCompleted := m.operationRecovered, m.startupRecoveryCompleted
	recoveryCtx := context.WithoutCancel(ctx)
	if discardInterrupted {
		var cancel context.CancelFunc
		recoveryCtx, cancel = context.WithTimeoutCause(ctx, maxWait, api.ErrActiveInputBusy)
		defer cancel()
	}
	defer func() {
		if discardInterrupted && ctx.Err() == nil && errors.Is(context.Cause(recoveryCtx), api.ErrActiveInputBusy) {
			recoveryErr = fmt.Errorf("release workflow startup recovery deadline: %w", api.ErrActiveInputBusy)
		}
		if recoveryErr != nil {
			m.operationRecovered, m.startupRecoveryCompleted = previouslyRecovered, previouslyCompleted
		}
	}()
	records, err := m.operations.ListActiveOperations(recoveryCtx)
	if err != nil {
		if discardInterrupted {
			logging.FromContext(
				ctx,
				m.logger,
			).Debugf(
				"releaseworkflow: startup operation recovery state=failed stage=list cause=%s",
				logging.SanitizeMessage(err.Error()),
			)
		}
		return fmt.Errorf("release workflow recover operations: %w", err)
	}
	if discardInterrupted {
		logging.FromContext(ctx, m.logger).Debugf("releaseworkflow: startup operation recovery state=started active_count=%d", len(records))
	}
	for _, record := range records {
		if record.ProcessEpoch == m.processEpoch {
			continue
		}
		if err := m.recoverOperationAfterLease(recoveryCtx, record, discardInterrupted); err != nil {
			if discardInterrupted {
				logging.FromContext(ctx, m.logger).Debugf(
					"releaseworkflow: startup operation recovery state=failed workflow=%s operation=%s cause=%s",
					record.WorkflowID,
					record.OperationID,
					logging.SanitizeMessage(err.Error()),
				)
			}
			return err
		}
	}
	if discardInterrupted && m.activeInputs != nil {
		slot, err := m.activeInputs.LoadActiveInput(recoveryCtx)
		if err != nil {
			return fmt.Errorf("release workflow load startup recovery input: %w", err)
		}
		authority, ok := api.ActiveInputAuthorityFromContext(recoveryCtx)
		if ok && (slot.State == api.ActiveInputActive || IsLegacyRecoverySlot(slot)) &&
			slot.CoordinatorID == authority.CoordinatorID && slot.Fence == authority.Fence {
			incomplete, err := m.operations.ListInterruptedOperationsWithIncompleteWork(recoveryCtx, slot.OwnerID, slot.WorkflowID)
			if err != nil {
				return fmt.Errorf("release workflow list interrupted incomplete work: %w", err)
			}
			for _, record := range incomplete {
				if err := m.completeInterruptedWorkAfterLease(recoveryCtx, record); err != nil {
					return err
				}
			}
		}
	}
	if discardInterrupted {
		logging.FromContext(ctx, m.logger).Debugf("releaseworkflow: startup operation recovery state=completed active_count=%d", len(records))
		m.startupRecoveryCompleted = true
	}
	m.operationRecovered = true
	return nil
}

// completeInterruptedWorkAfterLease settles work left incomplete after its
// operation was already published as interrupted.
func (m *Module) completeInterruptedWorkAfterLease(ctx context.Context, record api.ReleaseWorkflowOperationRecord) error {
	work, err := m.durability.LoadWork(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow load interrupted incomplete work: %w", err)
	}
	if work.CompletedAt != nil {
		return nil
	}
	now := m.clock.Now().UTC()
	if work.LeaseExpiresAt.After(now) {
		logging.FromContext(ctx, m.logger).Debugf(
			"releaseworkflow: startup operation recovery decision=wait_terminal_work_lease workflow=%s operation=%s remaining=%s",
			record.WorkflowID,
			record.OperationID,
			work.LeaseExpiresAt.Sub(now).Round(time.Second),
		)
		timer := time.NewTimer(work.LeaseExpiresAt.Sub(now))
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return fmt.Errorf("release workflow wait for interrupted terminal work lease: %w", ctx.Err())
		case <-timer.C:
			return m.completeInterruptedWorkAfterLease(ctx, record)
		}
	}
	current, err := m.operations.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow reload interrupted terminal operation: %w", err)
	}
	if current.Status.Status != api.StageStatusInterrupted {
		return fmt.Errorf("release workflow interrupted terminal operation changed: %w", ErrOperationConflict)
	}
	current.ProcessEpoch = m.processEpoch
	if err := m.durability.ClaimWork(ctx, workflowWorkRecord(current, current.Status, now, nil)); err != nil {
		return fmt.Errorf("release workflow claim interrupted terminal work: %w", err)
	}
	completedAt := now
	if err := m.durability.CompleteWork(ctx, workflowWorkRecord(current, current.Status, now, &completedAt)); err != nil {
		return fmt.Errorf("release workflow complete interrupted terminal work: %w", err)
	}
	logging.FromContext(ctx, m.logger).Debugf(
		"releaseworkflow: startup operation recovery decision=complete_terminal_work workflow=%s operation=%s",
		record.WorkflowID,
		record.OperationID,
	)
	m.private.Delete(record.OwnerID, record.WorkflowID, operationCommandResourceID(record.OperationID))
	return nil
}

func (m *Module) recoverOperationAfterLease(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	discardInterrupted bool,
) error {
	work, err := m.durability.LoadWork(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		if errors.Is(err, ErrWorkflowNotFound) {
			if discardInterrupted {
				logging.FromContext(ctx, m.logger).Debugf(
					"releaseworkflow: startup operation recovery decision=interrupt reason=missing_work workflow=%s operation=%s",
					record.WorkflowID,
					record.OperationID,
				)
			}
			return m.interruptRecoveredOperation(ctx, record, "Operation command predates durable restart recovery.")
		}
		return fmt.Errorf("release workflow load interrupted work lease: %w", err)
	}
	if work.CompletedAt != nil {
		checkpoint, checkpointErr := completedOperationCheckpoint(record, work)
		if checkpointErr != nil {
			if discardInterrupted {
				logging.FromContext(ctx, m.logger).Debugf(
					"releaseworkflow: startup operation recovery decision=interrupt reason=invalid_checkpoint workflow=%s operation=%s",
					record.WorkflowID,
					record.OperationID,
				)
			}
			return m.interruptRecoveredOperation(ctx, record, "The completed operation checkpoint failed its integrity check.")
		}
		if discardInterrupted {
			logging.FromContext(ctx, m.logger).Debugf(
				"releaseworkflow: startup operation recovery decision=publish_checkpoint workflow=%s operation=%s",
				record.WorkflowID,
				record.OperationID,
			)
		}
		return m.publishCompletedOperationCheckpoint(ctx, record, checkpoint)
	}
	now := m.clock.Now().UTC()
	if work.LeaseExpiresAt.After(now) {
		delay := work.LeaseExpiresAt.Sub(now)
		if discardInterrupted {
			logging.FromContext(ctx, m.logger).Debugf(
				"releaseworkflow: startup operation recovery decision=wait_work_lease workflow=%s operation=%s remaining=%s",
				record.WorkflowID,
				record.OperationID,
				delay.Round(time.Second),
			)
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return fmt.Errorf("release workflow wait for interrupted work lease: %w", ctx.Err())
			case <-timer.C:
				return m.recoverOperationAfterLease(ctx, record, true)
			}
		}
		// Delayed recovery outlives this request, so retain the runtime bundle and
		// register the timer with the coordinator before starting its goroutine.
		release, ok := m.borrowOperationLifetime()
		if !ok {
			return errors.New("release workflow: runtime generation retired")
		}
		recoveryCtx, cancelRecovery := context.WithCancel(context.WithoutCancel(ctx))
		recoveryDone := make(chan struct{})
		m.operationWorkersMu.Lock()
		if m.shuttingDown.Load() {
			m.operationWorkersMu.Unlock()
			cancelRecovery()
			release()
			return errors.New("release workflow: coordinator shutting down")
		}
		m.recoveryWorkers[recoveryDone] = operationWorker{cancel: cancelRecovery, done: recoveryDone}
		m.operationWorkersMu.Unlock()
		go func() {
			defer func() {
				cancelRecovery()
				release()
				m.operationWorkersMu.Lock()
				delete(m.recoveryWorkers, recoveryDone)
				close(recoveryDone)
				m.operationWorkersMu.Unlock()
			}()
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-recoveryCtx.Done():
				return
			case <-timer.C:
			}
			m.operationRecoveryMu.Lock()
			defer m.operationRecoveryMu.Unlock()
			if recoveryCtx.Err() != nil || m.startupRecoveryRequested {
				return
			}
			if recoveryErr := m.recoverOperationAfterLease(recoveryCtx, record, discardInterrupted); recoveryErr != nil {
				logging.FromContext(ctx, m.logger).Errorf(
					"releaseworkflow: workflow=%s operation=%s stage=restart_recovery state=failed cause=%s",
					record.WorkflowID,
					record.OperationID,
					logging.SanitizeMessage(recoveryErr.Error()),
				)
			}
		}()
		return nil
	}

	current, err := m.operations.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow reload interrupted operation: %w", err)
	}
	if !workflowOperationActive(current.Status.Status) || current.ProcessEpoch == m.processEpoch {
		return nil
	}
	current.ProcessEpoch = m.processEpoch
	if err := m.durability.ClaimWork(
		ctx,
		workflowWorkRecord(current, current.Status, now, nil),
	); err != nil {
		if errors.Is(err, ErrOperationConflict) {
			return nil
		}
		return fmt.Errorf("release workflow claim interrupted work: %w", err)
	}
	if discardInterrupted {
		logging.FromContext(ctx, m.logger).Debugf(
			"releaseworkflow: startup operation recovery decision=interrupt reason=expired_work workflow=%s operation=%s",
			current.WorkflowID,
			current.OperationID,
		)
		return m.interruptRecoveredOperation(ctx, current, "Operation interrupted by process restart.")
	}
	value, err := m.private.Get(
		current.OwnerID,
		current.WorkflowID,
		operationCommandResourceID(current.OperationID),
		now,
	)
	if err != nil {
		return m.interruptRecoveredOperation(ctx, current, "The retained operation command is unavailable.")
	}
	capsule, ok := value.(durableOperationCommand)
	if !ok || capsule.command == nil {
		return m.interruptRecoveredOperation(ctx, current, "The retained operation command is invalid.")
	}
	fingerprint, err := acceptedCommandFingerprint(capsule.command)
	if err != nil || fingerprint != current.CommandFingerprint {
		return m.interruptRecoveredOperation(ctx, current, "The retained operation command failed its integrity check.")
	}
	workflowID, expectedRevision, idempotencyKey, err := commandTarget(capsule.command)
	if err != nil || workflowID != current.WorkflowID || expectedRevision != current.ExpectedRevision {
		return m.interruptRecoveredOperation(ctx, current, "The retained operation command no longer matches its work receipt.")
	}
	state, err := m.repository.Load(ctx, current.OwnerID, current.WorkflowID)
	if err != nil {
		if errors.Is(err, ErrWorkflowNotFound) {
			return m.interruptRecoveredOperation(ctx, current, "The retained operation workflow is unavailable.")
		}
		return fmt.Errorf("release workflow load interrupted operation authority: %w", err)
	}
	receiptKey := commandReceiptKey(capsule.command.commandName(), idempotencyKey, fingerprint)
	_, commandCommitted := state.Receipts[receiptKey]
	composite, compositeCommand := compositeUploadCommandTarget(capsule.command)
	compositeValid := compositeCommand && compositeUploadRecoveryValid(composite, current, state)
	if state.Workflow.Revision != current.ExpectedRevision && !commandCommitted && !compositeValid {
		return m.interruptRecoveredOperation(ctx, current, "The retained operation authority is stale.")
	}
	_, rebuildingProjections := capsule.command.(ProjectTrackersCommand)
	if !commandCommitted && !rebuildingProjections {
		switch capsule.command.operationKind() {
		case api.OperationKindDuplicateCheck, api.OperationKindMedia, api.OperationKindImageHosting,
			api.OperationKindDescription, api.OperationKindUploadDryRun, api.OperationKindUploadExecute:
			stale, policyErr := m.staleTrackerPolicies(state)
			if policyErr != nil {
				return policyErr
			}
			if len(stale) > 0 {
				return m.interruptRecoveredOperation(ctx, current, "Tracker policies changed; rebuild projections before retrying this stage.")
			}
		case api.OperationKindUnknown, api.OperationKindPreparation, api.OperationKindDryRun,
			api.OperationKindClientInjection, api.OperationKindHDRAnalysis, api.OperationKindAudioAnalysis:
		}
	}
	if hdrCommand, hdr := capsule.command.(AnalyzeHDRCommand); hdr && !commandCommitted {
		m.private.Delete(current.OwnerID, current.WorkflowID, hdrAnalysisPrivateResourceID(string(current.OperationID)))
		if cleaner, ok := m.hdrAnalysisBuilder.(HDRAnalysisAttemptCleaner); ok {
			if err := cleaner.CleanupAttempt(
				hdrCommand.Instructions.Release,
				string(current.OperationID),
				state.HDRExtractions,
				state.HDRMeasurements,
			); err != nil {
				return fmt.Errorf("clean interrupted HDR attempt: %w", err)
			}
		}
	}
	if _, audioCommand := capsule.command.(AnalyzeAudioCommand); audioCommand && !commandCommitted {
		m.private.Delete(
			current.OwnerID,
			current.WorkflowID,
			audioAnalysisPrivateResourceID(string(current.OperationID)),
		)
	}
	if err := m.durability.MarkOperationEffectsUnknown(
		ctx,
		current.OwnerID,
		current.WorkflowID,
		current.OperationID,
		now,
	); err != nil {
		return fmt.Errorf("release workflow fence interrupted effects: %w", err)
	}
	claimedStatus, err := m.mutateOperation(
		ctx,
		current.OwnerID,
		current.WorkflowID,
		current.OperationID,
		func(*api.WorkflowOperationStatus) {},
	)
	if err != nil {
		return fmt.Errorf("release workflow claim interrupted operation record: %w", err)
	}
	current.Status = claimedStatus
	release, ok := m.borrowOperationLifetime()
	if !ok {
		return errors.New("release workflow: runtime generation retired")
	}
	m.dispatchOperationWorker(
		context.WithValue(ctx, recoveredOperationContextKey{}, true),
		current.OwnerID,
		cmp.Or(strings.TrimSpace(state.SourcePath), currentWorkflowSourcePath(&state)),
		capsule.command,
		current,
		release,
	)
	return nil
}

func completedOperationCheckpoint(
	record api.ReleaseWorkflowOperationRecord,
	work api.ReleaseWorkflowWorkRecord,
) (api.WorkflowOperationStatus, error) {
	var checkpoint api.WorkflowOperationStatus
	if err := json.Unmarshal(work.Checkpoint, &checkpoint); err != nil ||
		checkpoint.ID != record.OperationID ||
		checkpoint.WorkflowID != record.WorkflowID ||
		checkpoint.Command != record.Status.Command ||
		checkpoint.Sequence != record.Status.Sequence+1 ||
		!isTerminalProgressStatus(checkpoint.Status) ||
		checkpoint.Validate() != nil {
		return api.WorkflowOperationStatus{}, errors.New("completed operation checkpoint failed integrity validation")
	}
	return checkpoint, nil
}

// convergeCompletedOperationCheckpoint publishes a terminal durable checkpoint
// left behind by a transient operation-record write failure in this process.
// It accepts a stale receipt and returns true when the caller must reload it.
// Incomplete durable work returns without acquiring the completion lock.
func (m *Module) convergeCompletedOperationCheckpoint(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
) (bool, error) {
	if !workflowOperationActive(record.Status.Status) {
		return false, nil
	}
	work, err := m.durability.LoadWork(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if errors.Is(err, ErrWorkflowNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("release workflow load completed operation checkpoint: %w", err)
	}
	if work.CompletedAt == nil {
		return false, nil
	}
	lock := m.operationLock(record.OperationID)
	if !lock.TryLock() {
		// Completion already owns this checkpoint. A poll can retain its
		// active receipt and retry without blocking behind durable writes.
		return false, nil
	}
	defer lock.Unlock()

	// A completed checkpoint is immutable, but polling may have loaded the
	// receipt before the worker advanced it. Reload under the completion lock.
	current, err := m.operations.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return false, fmt.Errorf("release workflow reload operation for checkpoint convergence: %w", err)
	}
	if !workflowOperationActive(current.Status.Status) {
		return true, nil
	}
	checkpoint, err := completedOperationCheckpoint(current, work)
	if err != nil {
		return false, err
	}
	if err := m.publishCompletedOperationCheckpointLocked(ctx, current, checkpoint); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Module) publishCompletedOperationCheckpoint(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	checkpoint api.WorkflowOperationStatus,
) error {
	lock := m.operationLock(record.OperationID)
	lock.Lock()
	defer lock.Unlock()

	current, err := m.operations.LoadOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID)
	if err != nil {
		return fmt.Errorf("release workflow load completed operation checkpoint: %w", err)
	}
	return m.publishCompletedOperationCheckpointLocked(ctx, current, checkpoint)
}

// publishCompletedOperationCheckpointLocked requires the operation lock so the
// checkpoint sequence is checked against the current operation record.
func (m *Module) publishCompletedOperationCheckpointLocked(
	ctx context.Context,
	current api.ReleaseWorkflowOperationRecord,
	checkpoint api.WorkflowOperationStatus,
) error {
	if !workflowOperationActive(current.Status.Status) {
		m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
		return nil
	}
	if checkpoint.Sequence != current.Status.Sequence+1 {
		return fmt.Errorf(
			"release workflow completed operation checkpoint sequence=%d does not follow receipt sequence=%d",
			checkpoint.Sequence,
			current.Status.Sequence,
		)
	}
	expectedSequence := current.Status.Sequence
	previousStatus, err := cloneWorkflowOperationStatus(current.Status, "capture operation state before recovered completion")
	if err != nil {
		return err
	}
	checkpoint.Events = nil
	current.Status = checkpoint
	current.ProcessEpoch = m.processEpoch
	eventChanges := projectOperationEventChanges(previousStatus, current.Status)
	current.Status.Events = eventChanges
	if err := m.operations.SaveOperation(ctx, expectedSequence, current); err != nil {
		if errors.Is(err, ErrRevisionConflict) {
			reloaded, loadErr := m.operations.LoadOperation(ctx, current.OwnerID, current.WorkflowID, current.OperationID)
			if loadErr == nil && !workflowOperationActive(reloaded.Status.Status) {
				m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
				return nil
			}
		}
		return fmt.Errorf("release workflow publish completed operation checkpoint: %w", err)
	}
	m.private.Delete(current.OwnerID, current.WorkflowID, operationCommandResourceID(current.OperationID))
	if _, err := m.durability.AppendEvents(
		ctx,
		current.OwnerID,
		current.WorkflowID,
		eventChanges,
	); err != nil {
		return fmt.Errorf("release workflow append recovered completion events: %w", err)
	}
	return nil
}

func (m *Module) interruptRecoveredOperation(
	ctx context.Context,
	record api.ReleaseWorkflowOperationRecord,
	reason string,
) error {
	if err := m.cleanupInterruptedHDR(ctx, record); err != nil {
		return err
	}
	now := m.clock.Now().UTC()
	terminal, err := m.mutateOperation(ctx, record.OwnerID, record.WorkflowID, record.OperationID, func(status *api.WorkflowOperationStatus) {
		status.Status = api.StageStatusInterrupted
		status.Message = "Operation interrupted by process restart. Retry the stage."
		status.CompletedAt = &now
		status.Failures = []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureStaleReview,
				Operation: status.Operation,
				Message:   "Operation interrupted by process restart. Retry the stage.",
				Recovery:  api.OperationRecoveryRetry,
			},
			Resource: logging.SanitizeMessage(reason),
		}}
	})
	if err != nil {
		return fmt.Errorf("release workflow interrupt operation: %w", err)
	}
	record.ProcessEpoch = m.processEpoch
	completedAt := now
	if err := m.durability.CompleteWork(
		ctx,
		workflowWorkRecord(record, terminal, now, &completedAt),
	); err != nil && !errors.Is(err, ErrOperationConflict) {
		return fmt.Errorf("release workflow complete interrupted work: %w", err)
	}
	m.private.Delete(record.OwnerID, record.WorkflowID, operationCommandResourceID(record.OperationID))
	return nil
}

func (m *Module) operationLock(operationID api.WorkflowOperationID) *sync.Mutex {
	m.operationLocksMu.Lock()
	defer m.operationLocksMu.Unlock()
	lock, ok := m.operationLocks[operationID]
	if !ok {
		lock = &sync.Mutex{}
		m.operationLocks[operationID] = lock
	}
	return lock
}

func (m *Module) mutateOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	mutate func(*api.WorkflowOperationStatus),
) (api.WorkflowOperationStatus, error) {
	return m.mutateOperationIf(ctx, ownerID, workflowID, operationID, func(status *api.WorkflowOperationStatus) bool {
		mutate(status)
		return true
	})
}

// mutateOperationIf runs mutate under the operation lock. Returning false
// discards the mutation and returns the prior status without writing a receipt,
// checkpoint, or events.
func (m *Module) mutateOperationIf(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	mutate func(*api.WorkflowOperationStatus) bool,
) (api.WorkflowOperationStatus, error) {
	lock := m.operationLock(operationID)
	lock.Lock()
	defer lock.Unlock()
	operationCtx := context.WithoutCancel(ctx)
	record, err := m.operations.LoadOperation(operationCtx, ownerID, workflowID, operationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow load operation for update: %w", err)
	}
	expectedSequence := record.Status.Sequence
	previousStatus, err := cloneWorkflowOperationStatus(record.Status, "capture operation state before update")
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	record.Status.Events = nil
	if !mutate(&record.Status) {
		return previousStatus, nil
	}
	record.Status.Sequence = expectedSequence + 1
	record.Status.UpdatedAt = m.clock.Now().UTC()
	ownsWorkLease := record.ProcessEpoch == m.processEpoch
	record.ProcessEpoch = m.processEpoch
	sanitizeWorkflowOperationStatus(&record.Status)
	eventChanges := projectOperationEventChanges(previousStatus, record.Status)
	record.Status.Events = eventChanges
	if err := m.operations.SaveOperation(operationCtx, expectedSequence, record); err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow save operation update: %w", err)
	}
	if err := m.durability.CheckpointWork(
		operationCtx,
		workflowWorkRecord(record, record.Status, record.Status.UpdatedAt, nil),
	); err != nil && ownsWorkLease {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow checkpoint operation: %w", err)
	}
	events, err := m.durability.AppendEvents(
		operationCtx,
		record.OwnerID,
		record.WorkflowID,
		eventChanges,
	)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow append operation events: %w", err)
	}
	record.Status.Events = events
	return cloneWorkflowOperationStatus(record.Status, "update operation")
}

func workflowWorkRecord(
	operation api.ReleaseWorkflowOperationRecord,
	status api.WorkflowOperationStatus,
	now time.Time,
	completedAt *time.Time,
) api.ReleaseWorkflowWorkRecord {
	checkpoint, err := json.Marshal(status)
	if err != nil {
		checkpoint = []byte(`{}`)
	}
	return api.ReleaseWorkflowWorkRecord{
		OwnerID:        operation.OwnerID,
		WorkflowID:     operation.WorkflowID,
		OperationID:    operation.OperationID,
		LeaseOwner:     operation.ProcessEpoch,
		LeaseExpiresAt: now.Add(workflowWorkLeaseTTL),
		Checkpoint:     checkpoint,
		UpdatedAt:      now,
		CompletedAt:    completedAt,
	}
}

func sanitizeWorkflowOperationStatus(status *api.WorkflowOperationStatus) {
	status.Message = logging.SanitizeMessage(status.Message)
	for index := range status.Items {
		status.Items[index].Label = logging.SanitizeMessage(status.Items[index].Label)
		status.Items[index].Message = logging.SanitizeMessage(status.Items[index].Message)
	}
	for index := range status.Failures {
		status.Failures[index].Failure.Message = logging.SanitizeMessage(status.Failures[index].Failure.Message)
		status.Failures[index].Resource = logging.SanitizeMessage(status.Failures[index].Resource)
	}
}

func cloneWorkflowOperationStatus(
	status api.WorkflowOperationStatus,
	action string,
) (api.WorkflowOperationStatus, error) {
	cloned, err := status.Clone()
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow %s clone: %w", action, err)
	}
	if len(cloned.Events) == 0 {
		cloned.Events = projectOperationEvents(cloned)
	}
	return cloned, nil
}

func (m *Module) withOperationReporters(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (context.Context, func()) {
	progress := newDurableOperationProgressReporter(ctx, m, ownerID, workflowID, operationID)
	report := progress.Report
	ctx = api.WithWorkflowProgressReporter(ctx, report)
	ctx = api.WithWorkflowExternalEffectReporter(
		ctx,
		newDurableExternalEffectReporter(m, ownerID, workflowID, operationID),
	)
	ctx = api.WithPreparationProgressReporter(ctx, func(update api.PreparationProgressUpdate) {
		if candidate := update.BlurayCandidate; candidate != nil {
			status := api.StageStatusCompleted
			if candidate.DetailsStatus == "failed" {
				status = api.StageStatusFailed
			}
			report(api.WorkflowProgressUpdate{
				Phase:           string(update.Phase),
				ItemID:          "bluray:" + candidate.ReleaseID,
				Kind:            "bluray_detail",
				Label:           candidate.Title,
				Status:          status,
				Completed:       1,
				Total:           1,
				Message:         update.Message,
				ItemOnly:        true,
				BlurayCandidate: candidate,
			})
			return
		}
		itemStatus := api.StageStatusRunning
		switch update.Status {
		case api.PreparationProgressCompleted:
			itemStatus = api.StageStatusCompleted
		case api.PreparationProgressSkipped:
			itemStatus = api.StageStatusSkipped
		case api.PreparationProgressFailed:
			itemStatus = api.StageStatusFailed
		case api.PreparationProgressPartial:
			itemStatus = api.StageStatusPartial
		case api.PreparationProgressCanceled:
			itemStatus = api.StageStatusCanceled
		case api.PreparationProgressRunning:
		}
		completed := 0
		if itemStatus != api.StageStatusRunning {
			completed = min(update.Order, 1200)
		}
		kind, total := "preparation_phase", 1200
		if update.Substep != "" {
			kind = "preparation_substep"
			completed, total = update.CompletedItems, update.TotalItems
		}
		report(api.WorkflowProgressUpdate{
			Phase:     string(update.Phase),
			ItemID:    string(update.Phase),
			Kind:      kind,
			Label:     update.Label,
			Status:    itemStatus,
			Completed: completed,
			Total:     total,
			Message:   update.Detail(),
			ItemOnly:  update.Substep != "",
		})
	})
	ctx = api.WithDupeProgressReporter(ctx, func(update api.DupeProgressUpdate) {
		report(api.WorkflowProgressUpdate{
			Phase:     "duplicate_check",
			ItemID:    strings.ToUpper(strings.TrimSpace(update.Tracker)),
			Kind:      "tracker",
			Label:     strings.ToUpper(strings.TrimSpace(update.Tracker)),
			Status:    operationItemStatus(update.Status),
			Completed: update.Completed,
			Total:     update.Total,
			Message:   update.Message,
		})
	})
	ctx = api.WithDVDMenuProgressReporter(ctx, func(update api.DVDMenuProgressUpdate) {
		total := max(update.DiscoveredMenus, update.CapturedCount)
		report(api.WorkflowProgressUpdate{
			Phase:     "dvd_menu_" + strings.TrimSpace(update.Phase),
			ItemID:    "dvd_menus",
			Kind:      "media",
			Label:     "DVD menus",
			Status:    api.StageStatusRunning,
			Completed: update.CapturedCount,
			Total:     total,
			Message:   update.Message,
		})
	})
	ctx = api.WithImageUploadProgressReporter(ctx, func(update api.ImageUploadProgressUpdate) {
		report(api.WorkflowProgressUpdate{
			Phase:     "image_hosting",
			ItemID:    strings.TrimSpace(update.AttemptID),
			Kind:      "image_host",
			Label:     strings.ToLower(strings.TrimSpace(update.Host)),
			Status:    operationItemStatus(string(update.Status)),
			Completed: update.Completed,
			Total:     update.Total,
			Message:   update.Message,
		})
	})
	ctx = api.WithUploadProgressReporter(ctx, func(update api.UploadProgressUpdate) {
		itemID := strings.TrimSpace(update.Task)
		if tracker := strings.ToUpper(strings.TrimSpace(update.Tracker)); tracker != "" {
			itemID = tracker + ":" + itemID
		}
		report(api.WorkflowProgressUpdate{
			Phase:     strings.TrimSpace(update.Task),
			ItemID:    itemID,
			Kind:      "upload",
			Label:     strings.ToUpper(strings.TrimSpace(update.Tracker)),
			Status:    operationItemStatus(update.Status),
			Completed: update.CompletedPieces,
			Total:     update.TotalPieces,
			Message:   update.Message,
		})
	})
	return ctx, progress.Close
}

func applyWorkflowProgress(status *api.WorkflowOperationStatus, update api.WorkflowProgressUpdate) {
	itemID := strings.TrimSpace(update.ItemID)
	itemIndex := -1
	for index := range status.Items {
		if status.Items[index].ID == itemID {
			itemIndex = index
			break
		}
	}
	if itemIndex >= 0 && isTerminalProgressStatus(status.Items[itemIndex].Status) && !isTerminalProgressStatus(update.Status) {
		return
	}
	if !update.ItemOnly || !strings.HasPrefix(update.Phase, "comparisons_") {
		status.Phase = strings.TrimSpace(update.Phase)
		status.Message = strings.TrimSpace(update.Message)
	}
	if !update.ItemOnly {
		status.Completed = max(status.Completed, max(0, update.Completed))
		status.Total = max(status.Total, max(0, update.Total))
		if status.Total > 0 {
			progress := min(100, status.Completed*100/status.Total)
			status.Progress = max(status.Progress, progress)
		}
	}
	if itemID == "" {
		return
	}
	item := api.WorkflowOperationItem{
		BlurayCandidate: update.BlurayCandidate,
		ID:              itemID,
		Kind:            strings.TrimSpace(update.Kind),
		Label:           strings.TrimSpace(update.Label),
		Phase:           strings.TrimSpace(update.Phase),
		Status:          update.Status,
		Completed:       max(0, update.Completed),
		Total:           max(0, update.Total),
		Message:         strings.TrimSpace(update.Message),
	}
	if itemIndex >= 0 {
		// A preparation substep can start a new work set or discover its total.
		// These local counts never advance aggregate stage-order progress.
		if update.Kind != "preparation_substep" && status.Items[itemIndex].Kind != "preparation_substep" {
			item.Completed = max(status.Items[itemIndex].Completed, item.Completed)
			item.Total = max(status.Items[itemIndex].Total, item.Total)
		}
		if progressStatusRank(status.Items[itemIndex].Status) > progressStatusRank(item.Status) {
			item.Status = status.Items[itemIndex].Status
			item.Message = status.Items[itemIndex].Message
			item.Phase = status.Items[itemIndex].Phase
		}
		status.Items[itemIndex] = item
	} else {
		status.Items = append(status.Items, item)
	}
	slices.SortStableFunc(status.Items, func(left, right api.WorkflowOperationItem) int {
		return strings.Compare(left.Kind+"\x00"+left.Label+"\x00"+left.ID, right.Kind+"\x00"+right.Label+"\x00"+right.ID)
	})
}

func progressStatusRank(status api.StageStatus) int {
	switch status {
	case api.StageStatusFailed, api.StageStatusPartial, api.StageStatusBlocked, api.StageStatusCanceled, api.StageStatusInterrupted:
		return 4
	case api.StageStatusCompleted, api.StageStatusExecuted, api.StageStatusSkipped:
		return 3
	case api.StageStatusRunning:
		return 2
	case api.StageStatusPending, api.StageStatusQueued, api.StageStatusReady, api.StageStatusStale, api.StageStatusUnavailable:
		return 1
	}
	return 0
}

func operationItemStatus(status string) api.StageStatus {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "pending":
		return api.StageStatusQueued
	case "running", "searching":
		return api.StageStatusRunning
	case "completed", "ready", "success", "succeeded":
		return api.StageStatusCompleted
	case "bypassed":
		return api.StageStatusCompleted
	case "skipped":
		return api.StageStatusSkipped
	case "blocked":
		return api.StageStatusBlocked
	case "failed", "error":
		return api.StageStatusFailed
	case "canceled", "cancelled":
		return api.StageStatusCanceled
	case "interrupted":
		return api.StageStatusInterrupted
	default:
		return api.StageStatusRunning
	}
}

// Workflow returns one detached owner-scoped aggregate.
func (m *Module) Workflow(ctx context.Context, ownerID string, workflowID api.WorkflowID) (api.ReleaseWorkflow, error) {
	ownerID = strings.TrimSpace(ownerID)
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.ReleaseWorkflow{}, fmt.Errorf("release workflow query: %w", err)
	}
	if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
		return api.ReleaseWorkflow{}, err
	}
	workflow, err := state.Workflow.Clone()
	if err != nil {
		return api.ReleaseWorkflow{}, fmt.Errorf("release workflow query clone: %w", err)
	}
	return workflow, nil
}

// Current returns detached current stage snapshots without regenerating or
// refreshing any workflow dependency.
func (m *Module) Current(ctx context.Context, ownerID string, workflowID api.WorkflowID) (CommandResult, error) {
	_, admitted := api.ActiveInputAuthorityFromContext(ctx)
	if m.activeInputs == nil || admitted {
		if err := m.ensureOperationRecovery(ctx); err != nil {
			return CommandResult{}, err
		}
	}
	ownerID = strings.TrimSpace(ownerID)
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow current query: %w", err)
	}
	if m.activeInputs == nil || admitted {
		if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
			return CommandResult{}, err
		}
	}
	operation, operationErr := m.operations.LoadLatestOperation(ctx, ownerID, workflowID)
	if operationErr == nil {
		if isTerminalProgressStatus(operation.Status.Status) {
			if err := m.waitForOperationCleanup(ctx, operation.OperationID); err != nil {
				return CommandResult{}, err
			}
			// The worker may have published its final workflow checkpoint after
			// our first read. Project actions from that state, not its predecessor.
			state, err = m.repository.Load(ctx, ownerID, workflowID)
			if err != nil {
				return CommandResult{}, fmt.Errorf("release workflow current terminal query: %w", err)
			}
			if state.PendingDryRunInjection != nil && (m.activeInputs == nil || admitted) {
				if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
					return CommandResult{}, err
				}
			}
		}
		if len(operation.Status.Events) == 0 {
			operation.Status.Events = projectOperationEvents(operation.Status)
		}
	} else if !errors.Is(operationErr, ErrWorkflowNotFound) {
		return CommandResult{}, fmt.Errorf("release workflow current operation query: %w", operationErr)
	}
	removeOrphanedMediaPreparationActions(&state)
	result := CommandResult{Workflow: state.Workflow}
	result.InputReview = inputReviewContext(&state)
	if operationErr == nil {
		result.Operation = &operation.Status
	}
	result.FactInstructions = currentSnapshot(state.FactInstructions, state.Workflow.FactInstructions.ID)
	if ref := state.Workflow.Release; ref != nil {
		result.Release = currentSnapshot(state.Releases, ref.ID)
	}
	if state.Corrections != nil {
		corrections, cloneErr := state.Corrections.Clone()
		if cloneErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow current corrections: %w", cloneErr)
		}
		result.Corrections = &corrections
	}
	if ref := state.Workflow.InputReadiness; ref != nil {
		result.InputReadiness = currentSnapshot(state.InputReadiness, ref.ID)
	}
	if ref := state.Workflow.TrackerCatalog; ref != nil {
		result.Catalog = currentSnapshot(state.Catalogs, ref.ID)
	}
	if ref := state.Workflow.TrackerRuntime; ref != nil {
		result.Runtime = currentSnapshot(state.Runtimes, ref.ID)
	}
	if ref := state.Workflow.Selection; ref != nil {
		result.Selection = currentSnapshot(state.Selections, ref.ID)
	}
	if ref := state.Workflow.ProjectionInstructions; ref != nil {
		result.ProjectionInstructions = currentSnapshot(state.ProjectionInstructions, ref.ID)
	}
	if ref := state.Workflow.TrackerProjections; ref != nil {
		result.Projections = currentSnapshot(state.Projections, ref.ID)
	}
	if ref := state.Workflow.TrackerPreflight; ref != nil {
		result.Preflight = currentSnapshot(state.Preflights, ref.ID)
	}
	if ref := state.Workflow.Dupes; ref != nil {
		result.Dupes = currentSnapshot(state.Dupes, ref.ID)
	}
	if ref := state.Workflow.TrackerApproval; ref != nil {
		result.TrackerApproval = currentSnapshot(state.TrackerApprovals, ref.ID)
	}
	if ref := state.Workflow.Media; ref != nil {
		result.Media = currentSnapshot(state.Media, ref.ID)
		if m.activeInputs == nil || admitted {
			if err := m.finalizeRetainedMedia(ctx, ownerID, workflowID, result.Media, false); err != nil {
				logging.FromContext(ctx, m.logger).Warnf(
					"releaseworkflow: workflow=%s stage=media_cleanup state=retry_pending cause=%s",
					workflowID,
					logging.SanitizeMessage(err.Error()),
				)
			}
		}
	}
	result.HDRComparison = state.Workflow.HDRComparison
	if pending := state.HDRPendingRequest; pending != nil && result.Release != nil &&
		pending.Instructions.Release == (api.ReleaseRef{SourcePath: result.Release.Release.Source.SourcePath, Generation: result.Release.Release.Generation}) {
		result.HDRPendingRequest = &pending.Instructions
	}
	if ref := state.Workflow.HDRAnalysis; ref != nil {
		result.HDRAnalysis = currentSnapshot(state.HDRAnalyses, ref.ID)
	}
	if ref := state.Workflow.AudioAnalysis; ref != nil {
		result.AudioAnalysis = currentSnapshot(state.AudioAnalyses, ref.ID)
	}
	if ref := state.Workflow.Descriptions; ref != nil {
		result.Descriptions = currentSnapshot(state.Descriptions, ref.ID)
	}
	if ref := state.Workflow.DryRun; ref != nil {
		result.DryRun = currentSnapshot(state.DryRuns, ref.ID)
	}
	if ref := state.Workflow.UploadResult; ref != nil {
		result.UploadResult = currentSnapshot(state.UploadResults, ref.ID)
	}
	result.ClientRetryResults = m.detachedClientRetries(ownerID, state)
	result.Continuation = projectWorkflowContinuationForState(result, &state, m.clock.Now().UTC())
	result.Workflow.RequiredActions = append(
		[]api.RequiredAction(nil),
		result.Continuation.RequiredActions...,
	)
	events, eventsErr := m.durability.LoadEvents(ctx, ownerID, workflowID, 0, 1000)
	if eventsErr != nil {
		return CommandResult{}, fmt.Errorf("release workflow load retained events: %w", eventsErr)
	}
	result.Continuation.Events = events
	if m.activeInputs == nil || admitted {
		continuationPayload, marshalErr := json.Marshal(result.Continuation)
		if marshalErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow encode materialized continuation: %w", marshalErr)
		}
		if err := m.durability.SaveContinuation(ctx, api.ReleaseWorkflowContinuationRecord{
			OwnerID:    ownerID,
			WorkflowID: workflowID,
			Revision:   result.Workflow.Revision,
			Payload:    continuationPayload,
			UpdatedAt:  result.Workflow.UpdatedAt,
		}); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow save materialized continuation: %w", err)
		}
	}
	cloned, err := cloneCommandResult(result)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow current query clone: %w", err)
	}
	return cloned, nil
}

// MediaPlan returns a safe page-facing plan bound to the current exact release
// and tracker-projection revision.
func (m *Module) MediaPlan(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
) (api.MediaPlan, error) {
	if err := ctx.Err(); err != nil {
		return api.MediaPlan{}, fmt.Errorf("release workflow media plan: %w", err)
	}
	planner, ok := m.mediaBuilder.(MediaPlanner)
	if !ok {
		return api.MediaPlan{}, fmt.Errorf("%w: media planner is unavailable", ErrInvalidTransition)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || workflowID == "" {
		return api.MediaPlan{}, ErrWorkflowNotFound
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.MediaPlan{}, fmt.Errorf("release workflow media plan load: %w", err)
	}
	if state.Workflow.Release == nil || state.Workflow.TrackerProjections == nil {
		return api.MediaPlan{}, fmt.Errorf("%w: media plan dependencies are incomplete", ErrInvalidTransition)
	}
	release, releaseOK := state.Releases[state.Workflow.Release.ID]
	projections, projectionsOK := state.Projections[state.Workflow.TrackerProjections.ID]
	if !releaseOK || !projectionsOK || release.Revision != state.Workflow.Release.Revision ||
		projections.Revision != state.Workflow.TrackerProjections.Revision {
		return api.MediaPlan{}, fmt.Errorf("%w: media plan dependencies are stale", ErrInvalidTransition)
	}
	now := m.clock.Now().UTC()
	targets, err := resolveDownstreamTrackerSet(&state, nil, downstreamStageMedia, now)
	if err != nil {
		return api.MediaPlan{}, err
	}
	plan, err := planner.Plan(ctx, api.ReleaseRef{
		SourcePath: release.Release.Source.SourcePath,
		Generation: release.Release.Generation,
	}, targets.Projections(), now)
	if err != nil {
		return api.MediaPlan{}, fmt.Errorf("release workflow build media plan: %w", err)
	}
	planID, err := api.MediaPlanContentID(projections.ReleaseRef, targets.Projections(), plan.SuggestedSelections, plan.SavedTrackerImages)
	if err != nil {
		return api.MediaPlan{}, fmt.Errorf("release workflow media plan fingerprint: %w", err)
	}
	plan.ID = planID
	plan.WorkflowID = workflowID
	plan.Revision = state.Workflow.Revision
	plan.Release = *state.Workflow.Release
	plan.ProjectionSet = *state.Workflow.TrackerProjections
	plan.CreatedAt = now
	if state.Workflow.Media != nil {
		if media, exists := state.Media[state.Workflow.Media.ID]; exists && media.Revision == state.Workflow.Media.Revision {
			plan.ExistingArtifacts = append([]api.MediaArtifact(nil), media.Artifacts...)
		}
	}
	m.logMediaInventory(ctx, "plan", plan.ExistingArtifacts)
	return plan, nil
}

// PreviewFrame creates non-authoritative owner-scoped preview content without
// publishing media or invalidating downstream workflow state.
func (m *Module) PreviewFrame(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expectedRevision api.WorkflowRevision,
	discID string,
	timestampSeconds float64,
) (api.FramePreview, error) {
	var err error
	ctx, err = m.activeMutationContext(ctx, strings.TrimSpace(ownerID), workflowID)
	if err != nil {
		return api.FramePreview{}, err
	}
	if err := m.requireActiveConfig(ctx); err != nil {
		return api.FramePreview{}, err
	}
	if err := ctx.Err(); err != nil {
		return api.FramePreview{}, fmt.Errorf("release workflow preview frame: %w", err)
	}
	if timestampSeconds < 0 {
		return api.FramePreview{}, fmt.Errorf("%w: frame preview timestamp cannot be negative", ErrInvalidTransition)
	}
	planner, ok := m.mediaBuilder.(MediaPlanner)
	if !ok {
		return api.FramePreview{}, fmt.Errorf("%w: frame preview service is unavailable", ErrInvalidTransition)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || workflowID == "" || expectedRevision == 0 {
		return api.FramePreview{}, ErrWorkflowNotFound
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.FramePreview{}, fmt.Errorf("release workflow preview frame load: %w", err)
	}
	if state.Workflow.Revision != expectedRevision {
		return api.FramePreview{}, ErrRevisionConflict
	}
	if state.Workflow.Release == nil {
		return api.FramePreview{}, fmt.Errorf("%w: prepared release is unavailable", ErrInvalidTransition)
	}
	release, exists := state.Releases[state.Workflow.Release.ID]
	if !exists || release.Revision != state.Workflow.Release.Revision {
		return api.FramePreview{}, fmt.Errorf("%w: prepared release is stale", ErrInvalidTransition)
	}
	content, err := planner.PreviewFrame(ctx, api.ReleaseRef{
		SourcePath: release.Release.Source.SourcePath,
		Generation: release.Release.Generation,
	}, discID, timestampSeconds)
	if err != nil {
		return api.FramePreview{}, fmt.Errorf("release workflow preview frame: %w", err)
	}
	id, err := m.newID("preview")
	if err != nil {
		return api.FramePreview{}, err
	}
	previewID := api.PublicResourceID(id)
	expiresAt := m.clock.Now().UTC().Add(workflowPreviewTTL)
	if err := m.private.Put(ownerID, workflowID, previewPrivateResourceID(previewID), content, expiresAt); err != nil {
		return api.FramePreview{}, fmt.Errorf("release workflow retain frame preview: %w", err)
	}
	return api.FramePreview{
		Processing:       &content.Processing,
		ID:               previewID,
		WorkflowID:       workflowID,
		WorkflowRevision: expectedRevision,
		Release:          *state.Workflow.Release,
		DiscID:           content.DiscID,
		DiscName:         content.DiscName,
		TimestampSeconds: content.TimestampSeconds,
		ExpiresAt:        expiresAt,
	}, nil
}

// PreviewArtifact returns owner-scoped transient preview bytes by opaque ID.
func (m *Module) PreviewArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	previewID api.PublicResourceID,
) (MediaArtifactContent, error) {
	if err := ctx.Err(); err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow preview artifact: %w", err)
	}
	value, err := m.private.Get(strings.TrimSpace(ownerID), workflowID, previewPrivateResourceID(previewID), m.clock.Now().UTC())
	if err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow preview artifact resource: %w", err)
	}
	content, ok := value.(MediaPreviewContent)
	if !ok {
		return MediaArtifactContent{}, ErrPrivateResourceUnavailable
	}
	return MediaArtifactContent{
		Body:        io.NopCloser(bytes.NewReader(content.Bytes)),
		ContentType: content.ContentType,
	}, nil
}

func previewPrivateResourceID(id api.PublicResourceID) string { return "preview:" + string(id) }

// StageMediaResource retains owner-scoped image bytes for a later exact
// AttachMediaArtifactsCommand without exposing a host filesystem path.
func (m *Module) StageMediaResource(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	expectedRevision api.WorkflowRevision,
	content StagedMediaContent,
) (api.WorkflowResourceRef, error) {
	var err error
	ctx, err = m.activeMutationContext(ctx, strings.TrimSpace(ownerID), workflowID)
	if err != nil {
		return api.WorkflowResourceRef{}, err
	}
	if err := m.requireActiveConfig(ctx); err != nil {
		return api.WorkflowResourceRef{}, err
	}
	if err := ctx.Err(); err != nil {
		return api.WorkflowResourceRef{}, fmt.Errorf("release workflow stage media: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	content.ContentType = strings.ToLower(strings.TrimSpace(strings.SplitN(content.ContentType, ";", 2)[0]))
	if ownerID == "" || workflowID == "" || expectedRevision == 0 {
		return api.WorkflowResourceRef{}, ErrWorkflowNotFound
	}
	if len(content.Bytes) == 0 || !strings.HasPrefix(content.ContentType, "image/") {
		return api.WorkflowResourceRef{}, fmt.Errorf("%w: staged media must be a non-empty image", ErrInvalidTransition)
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.WorkflowResourceRef{}, fmt.Errorf("release workflow stage media load: %w", err)
	}
	if state.Workflow.Revision != expectedRevision {
		return api.WorkflowResourceRef{}, ErrRevisionConflict
	}
	id, err := m.newID("resource")
	if err != nil {
		return api.WorkflowResourceRef{}, err
	}
	resourceID := api.WorkflowResourceID(id)
	content.Bytes = append([]byte(nil), content.Bytes...)
	if err := m.private.Put(
		ownerID,
		workflowID,
		stagedMediaPrivateResourceID(resourceID),
		content,
		m.clock.Now().UTC().Add(time.Hour),
	); err != nil {
		return api.WorkflowResourceRef{}, fmt.Errorf("release workflow retain staged media: %w", err)
	}
	return api.WorkflowResourceRef{
		ID:          resourceID,
		ContentType: content.ContentType,
		SizeBytes:   int64(len(content.Bytes)),
	}, nil
}

func stagedMediaPrivateResourceID(id api.WorkflowResourceID) string {
	return "staged-media:" + string(id)
}

// MediaArtifact returns one retained owner-scoped media stream addressed only
// by its exact workflow/media revision and opaque artifact ID.
func (m *Module) MediaArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	mediaRef api.MediaArtifactSetRef,
	artifactID api.PublicResourceID,
) (MediaArtifactContent, error) {
	if err := ctx.Err(); err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow media artifact: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || workflowID == "" || mediaRef.ID == "" || mediaRef.Revision == 0 || artifactID == "" {
		return MediaArtifactContent{}, ErrWorkflowNotFound
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow media artifact load: %w", err)
	}
	if state.Workflow.Media == nil || *state.Workflow.Media != mediaRef {
		return MediaArtifactContent{}, ErrRevisionConflict
	}
	snapshot, ok := state.Media[mediaRef.ID]
	if !ok || snapshot.Revision != mediaRef.Revision {
		return MediaArtifactContent{}, ErrRevisionConflict
	}
	value, err := m.private.Get(ownerID, workflowID, mediaPrivateResourceID(mediaRef.ID), m.clock.Now().UTC())
	if err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow media artifact resource: %w", err)
	}
	resource, ok := value.(RetainedMediaResource)
	if !ok {
		return MediaArtifactContent{}, ErrPrivateResourceUnavailable
	}
	content, err := resource.OpenArtifact(ctx, snapshot, artifactID)
	if err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow open media artifact: %w", err)
	}
	return content, nil
}

// AudioAnalysisArtifact returns one owner-scoped retained PNG or statistics
// report addressed by its current analysis revision and opaque artifact ID.
// It rejects stale references and artifacts that fail retained-file checks.
func (m *Module) AudioAnalysisArtifact(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysisRef api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (MediaArtifactContent, error) {
	snapshot, value, err := m.audioAnalysisResource(ctx, ownerID, workflowID, analysisRef, artifactID)
	if err != nil {
		return MediaArtifactContent{}, err
	}
	resource, ok := value.(RetainedAudioAnalysisResource)
	if !ok {
		return MediaArtifactContent{}, ErrPrivateResourceUnavailable
	}
	content, err := resource.OpenArtifact(ctx, snapshot, artifactID)
	if err != nil {
		return MediaArtifactContent{}, fmt.Errorf("release workflow open audio analysis artifact: %w", err)
	}
	return content, nil
}

// AudioAnalysisArtifactPath returns a private local path only to in-process
// callers after the same owner, revision, and artifact checks as content reads.
func (m *Module) AudioAnalysisArtifactPath(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysisRef api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (string, error) {
	snapshot, value, err := m.audioAnalysisResource(ctx, ownerID, workflowID, analysisRef, artifactID)
	if err != nil {
		return "", err
	}
	resource, ok := value.(RetainedAudioAnalysisLocalPath)
	if !ok {
		return "", ErrPrivateResourceUnavailable
	}
	pathValue, err := resource.LocalArtifactPath(snapshot, artifactID)
	if err != nil {
		return "", fmt.Errorf("release workflow resolve audio analysis artifact path: %w", err)
	}
	return pathValue, nil
}

func (m *Module) audioAnalysisResource(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	analysisRef api.AudioAnalysisRef,
	artifactID api.PublicResourceID,
) (api.AudioAnalysisResult, any, error) {
	if err := ctx.Err(); err != nil {
		return api.AudioAnalysisResult{}, nil, fmt.Errorf("release workflow audio analysis resource: %w", err)
	}
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || workflowID == "" || analysisRef.ID == "" || analysisRef.Revision == 0 || artifactID == "" {
		return api.AudioAnalysisResult{}, nil, ErrWorkflowNotFound
	}
	lock := m.commandLock(ownerID + "\x00" + string(workflowID))
	lock.Lock()
	defer lock.Unlock()
	state, err := m.repository.Load(ctx, ownerID, workflowID)
	if err != nil {
		return api.AudioAnalysisResult{}, nil, fmt.Errorf("release workflow audio analysis resource load: %w", err)
	}
	if state.Workflow.AudioAnalysis == nil || *state.Workflow.AudioAnalysis != analysisRef {
		return api.AudioAnalysisResult{}, nil, ErrRevisionConflict
	}
	snapshot, ok := state.AudioAnalyses[analysisRef.ID]
	if !ok || snapshot.Revision != analysisRef.Revision {
		return api.AudioAnalysisResult{}, nil, ErrRevisionConflict
	}
	value, err := m.private.Get(ownerID, workflowID, audioAnalysisPrivateResourceID(snapshot.AttemptID), m.clock.Now().UTC())
	if err != nil {
		return api.AudioAnalysisResult{}, nil, fmt.Errorf("release workflow audio analysis private resource: %w", err)
	}
	return snapshot, value, nil
}

func currentSnapshot[ID comparable, Snapshot any](values map[ID]Snapshot, id ID) *Snapshot {
	value, ok := values[id]
	if !ok {
		return nil
	}
	return &value
}

// Operation returns one detached owner-scoped pollable operation status.
func (m *Module) Operation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	_, admitted := api.ActiveInputAuthorityFromContext(ctx)
	if m.activeInputs == nil || admitted {
		if err := m.ensureOperationRecovery(ctx); err != nil {
			return api.WorkflowOperationStatus{}, err
		}
	}
	ownerID = strings.TrimSpace(ownerID)
	record, err := m.operations.LoadOperation(ctx, ownerID, workflowID, operationID)
	if err != nil {
		if !errors.Is(err, ErrWorkflowNotFound) {
			return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow operation query: %w", err)
		}
		lock := m.commandLock(ownerID + "\x00" + string(workflowID))
		lock.Lock()
		defer lock.Unlock()
		state, loadErr := m.repository.Load(ctx, ownerID, workflowID)
		if loadErr != nil {
			return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow operation legacy query: %w", loadErr)
		}
		if m.activeInputs == nil || admitted {
			if recoveryErr := m.recoverAfterRestart(ctx, ownerID, &state); recoveryErr != nil {
				return api.WorkflowOperationStatus{}, recoveryErr
			}
		}
		operation, ok := state.Operations[operationID]
		if !ok {
			return api.WorkflowOperationStatus{}, ErrWorkflowNotFound
		}
		return cloneWorkflowOperationStatus(operation, "query legacy operation")
	}
	if converged, convergenceErr := m.convergeCompletedOperationCheckpoint(ctx, record); convergenceErr != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow converge completed operation: %w", convergenceErr)
	} else if converged {
		record, err = m.operations.LoadOperation(ctx, ownerID, workflowID, operationID)
		if err != nil {
			return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow reload converged operation: %w", err)
		}
	}
	if isTerminalProgressStatus(record.Status.Status) {
		if err := m.waitForOperationCleanup(ctx, operationID); err != nil {
			return api.WorkflowOperationStatus{}, err
		}
	}
	return cloneWorkflowOperationStatus(record.Status, "query operation")
}

// OperationEvents returns retained events for one owner-scoped operation after
// a workflow-global event cursor.
func (m *Module) OperationEvents(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
	after uint64,
	limit int,
) ([]api.WorkflowEvent, error) {
	_, admitted := api.ActiveInputAuthorityFromContext(ctx)
	if m.activeInputs == nil || admitted {
		if err := m.ensureOperationRecovery(ctx); err != nil {
			return nil, err
		}
	}
	ownerID = strings.TrimSpace(ownerID)
	if _, err := m.operations.LoadOperation(ctx, ownerID, workflowID, operationID); err != nil {
		return nil, fmt.Errorf("release workflow operation events query: %w", err)
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	const pageSize = 1000
	cursor := after
	result := make([]api.WorkflowEvent, 0, limit)
	for len(result) < limit {
		events, err := m.durability.LoadEvents(ctx, ownerID, workflowID, cursor, pageSize)
		if err != nil {
			return nil, fmt.Errorf("release workflow load operation events: %w", err)
		}
		if len(events) == 0 {
			break
		}
		for _, event := range events {
			cursor = event.Sequence
			if event.OperationID != operationID {
				continue
			}
			result = append(result, event)
			if len(result) == limit {
				return result, nil
			}
		}
		if len(events) < pageSize {
			break
		}
	}
	return result, nil
}

func (m *Module) waitForOperationCleanup(ctx context.Context, operationID api.WorkflowOperationID) error {
	m.operationWorkersMu.Lock()
	worker := m.operationWorkers[operationID]
	m.operationWorkersMu.Unlock()
	if worker.done == nil {
		return nil
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("release workflow wait for operation cleanup: %w", ctx.Err())
	case <-worker.done:
		return nil
	}
}

// CancelOperation requests cancellation of one active owner-scoped operation.
// The acknowledgement is advisory; the worker persists its terminal outcome.
// If the operation finishes while cancellation is requested, its terminal
// status is returned unchanged.
func (m *Module) CancelOperation(
	ctx context.Context,
	ownerID string,
	workflowID api.WorkflowID,
	operationID api.WorkflowOperationID,
) (api.WorkflowOperationStatus, error) {
	var err error
	ctx, err = m.activeMutationContext(ctx, strings.TrimSpace(ownerID), workflowID)
	if err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	if err := m.ensureOperationRecovery(ctx); err != nil {
		return api.WorkflowOperationStatus{}, err
	}
	record, err := m.operations.LoadOperation(ctx, strings.TrimSpace(ownerID), workflowID, operationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow cancel operation: %w", err)
	}
	if !workflowOperationActive(record.Status.Status) {
		return cloneWorkflowOperationStatus(record.Status, "cancel terminal operation")
	}
	m.operationWorkersMu.Lock()
	worker := m.operationWorkers[operationID]
	m.operationWorkersMu.Unlock()
	if worker.cancel != nil {
		worker.cancel()
	}
	// Do not queue an advisory write behind the worker's durable completion.
	// In particular, cancellation must not lose its caller's cleanup deadline.
	record, err = m.operations.LoadOperation(ctx, record.OwnerID, workflowID, operationID)
	if err != nil {
		return api.WorkflowOperationStatus{}, fmt.Errorf("release workflow read cancellation acknowledgement: %w", err)
	}
	if workflowOperationActive(record.Status.Status) {
		record.Status.Message = "Cancellation requested."
	}
	return cloneWorkflowOperationStatus(record.Status, "acknowledge cancellation")
}

func (m *Module) newID(prefix string) (string, error) {
	id, err := m.ids.NewID(prefix)
	if err != nil {
		return "", fmt.Errorf("release workflow generate %s id: %w", prefix, err)
	}
	return id, nil
}

func (m *Module) commandLock(key string) *sync.Mutex {
	m.locksMu.Lock()
	defer m.locksMu.Unlock()
	lock, ok := m.locks[key]
	if !ok {
		lock = &sync.Mutex{}
		m.locks[key] = lock
	}
	return lock
}

func (m *Module) recoverAfterRestart(ctx context.Context, ownerID string, state *State) error {
	if state.ProcessEpoch == m.processEpoch {
		expected := state.Workflow.Revision
		recovered, err := m.recoverDryRunDecision(ctx, ownerID, state, expected+1, m.clock.Now().UTC(), "")
		if err != nil || !recovered {
			return err
		}
		return m.saveRecoveredState(ctx, ownerID, expected, state)
	}
	inFlight, _ := ctx.Value(recoveredOperationContextKey{}).(bool)
	if !inFlight {
		operations, err := m.operations.ListActiveOperations(ctx)
		if err != nil {
			return fmt.Errorf("release workflow list active operations during restart recovery: %w", err)
		}
		inFlight = slices.ContainsFunc(operations, func(operation api.ReleaseWorkflowOperationRecord) bool {
			return operation.OwnerID == ownerID && operation.WorkflowID == state.Workflow.ID && operation.ProcessEpoch == m.processEpoch
		})
	}
	stalePolicies, err := m.staleTrackerPolicies(*state)
	if err != nil {
		return err
	}
	if inFlight {
		// Finish/reconcile already-started work before withdrawing dependencies,
		// but do not certify obsolete policy state as current when it commits.
		if len(stalePolicies) == 0 {
			state.ProcessEpoch = m.processEpoch
		}
		return nil
	}
	authRetryRequired, obsoletePreflightActions := currentPreflightAuthRetry(*state)
	if !workflowNeedsRestartRecovery(*state) && !authRetryRequired && len(stalePolicies) == 0 {
		state.ProcessEpoch = m.processEpoch
		return nil
	}

	now := m.clock.Now().UTC()
	expected := state.Workflow.Revision
	nextRevision := expected + 1
	interrupted := false
	for id, operation := range state.Operations {
		if operation.Status != api.StageStatusRunning {
			continue
		}
		operation.Revision = nextRevision
		operation.Status = api.StageStatusInterrupted
		operation.Message = "Operation interrupted by process restart. Prepare and review the workflow again."
		operation.Failures = []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureStaleReview,
				Operation: operation.Operation,
				Message:   "Operation interrupted by process restart.",
				Recovery:  api.OperationRecoveryReviewAgain,
			},
		}}
		completedAt := now
		operation.CompletedAt = &completedAt
		state.Operations[id] = operation
		interrupted = true
	}

	workflow := &state.Workflow
	legacyAuthAction := slices.ContainsFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == legacyTrackerAuthActionKind || action.Kind == legacyTrackerTwoFactorActionKind
	})
	if state.Composite != nil &&
		state.Composite.Version < compositeUploadSessionVersion &&
		len(state.Composite.RemoveTrackers) > 0 &&
		(authRetryRequired || legacyAuthAction) {
		workflow.Revision = nextRevision
		workflow.UpdatedAt = now
		workflow.RequiredActions = nil
		workflow.Status = api.WorkflowStatusFailed
		workflow.Failures = []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureStaleReview,
				Operation: api.OperationKindUploadExecute,
				Message:   "Legacy tracker exclusions cannot be safely attributed. Start a fresh upload workflow.",
				Recovery:  api.OperationRecoveryNone,
			},
		}}
		state.Composite.ActiveOperationID = ""
		state.Composite.TerminalReason = "legacy_tracker_exclusions_require_fresh_workflow"
		state.ProcessEpoch = m.processEpoch
		if err := workflow.Validate(); err != nil {
			return fmt.Errorf("release workflow legacy auth restart recovery validate: %w", err)
		}
		if err := m.saveRecoveredState(ctx, ownerID, expected, state); err != nil {
			return fmt.Errorf("release workflow legacy auth restart recovery save: %w", err)
		}
		return nil
	}
	reconciliationPending := slices.ContainsFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionReconcileSubmission && action.Status == api.RequiredActionStatusPending
	})
	if len(stalePolicies) > 0 {
		invalidateStaleTrackerPolicies(state, stalePolicies, nextRevision, now)
	}
	if err := m.invalidateUnavailablePrivateAuthority(ownerID, workflow, state.DryRuns, now); err != nil {
		return err
	}
	if authRetryRequired {
		workflow.TrackerProjections = nil
		workflow.TrackerPreflight = nil
		invalidateDupeAndDownstream(workflow)
	}
	retainedClientReconciliations := make(map[api.RequiredActionID]struct{})
	for _, action := range workflow.RequiredActions {
		unresolved, err := m.clientInjectionReconciliationUnresolved(ctx, ownerID, *state, action)
		if err != nil {
			return err
		}
		if unresolved {
			retainedClientReconciliations[action.ID] = struct{}{}
		}
	}
	workflow.Revision = nextRevision
	workflow.UpdatedAt = now
	workflow.RequiredActions = slices.DeleteFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		if _, obsolete := obsoletePreflightActions[action.ID]; obsolete {
			return true
		}
		switch action.Kind {
		case api.RequiredActionReprepare:
			return true
		case api.RequiredActionReviewDuplicates:
			return workflow.Dupes == nil
		case api.RequiredActionReviewComparisons:
			return workflow.Media == nil
		case api.RequiredActionApproveTrackers:
			return true
		//nolint:staticcheck // Remove retained v1 action during restart.
		case api.RequiredActionApproveUpload:
			return true
		case api.RequiredActionReconcileSubmission:
			if action.EffectKind == api.WorkflowExternalEffectClientInjection && strings.HasPrefix(action.EffectScopeID, "dry-run:") {
				return false
			}
			if _, retained := retainedClientReconciliations[action.ID]; retained {
				return false
			}
			return workflow.UploadResult == nil && workflow.Media == nil
		case api.RequiredActionSelectPlaylist,
			api.RequiredActionSelectMetadata,
			api.RequiredActionConfirmRescan,
			api.RequiredActionConfirmCorrections,
			api.RequiredActionProvideTrackerInput,
			api.RequiredActionAnswerQuestionnaire,
			api.RequiredActionAuthorizeRules:
			return false
		case api.RequiredActionResolveTrackerPreparation:
			return workflow.DryRun == nil
		case legacyTrackerAuthActionKind,
			legacyTrackerTwoFactorActionKind:
			return true
		}
		return false
	})
	for index := range workflow.RequiredActions {
		workflow.RequiredActions[index].WorkflowRevision = nextRevision
	}
	if workflow.Status != api.WorkflowStatusFailed || workflow.Dupes == nil {
		if hasPendingRequiredAction(workflow.RequiredActions) {
			workflow.Status = api.WorkflowStatusBlocked
		} else {
			workflow.Status = api.WorkflowStatusActive
		}
	}
	workflow.Failures = slices.DeleteFunc(workflow.Failures, func(failure api.WorkflowFailure) bool {
		if authRetryRequired &&
			(failure.Failure.Code == api.OperationFailureTrackerAuthRequired ||
				failure.Failure.Code == api.OperationFailureNoEligibleTrackers) {
			return true
		}
		if failure.Failure.Code == api.OperationFailureStaleReview {
			return true
		}
		if failure.Failure.Code == api.OperationFailureUnknownOutcome {
			return !reconciliationPending
		}
		return interrupted
	})
	state.ProcessEpoch = m.processEpoch
	if _, err := m.recoverDryRunDecision(ctx, ownerID, state, nextRevision, now, ""); err != nil {
		return err
	}
	if err := workflow.Validate(); err != nil {
		return fmt.Errorf("release workflow restart recovery validate: %w", err)
	}
	if err := m.saveRecoveredState(ctx, ownerID, expected, state); err != nil {
		return fmt.Errorf("release workflow restart recovery save: %w", err)
	}
	return nil
}

// saveRecoveredState preserves a newer state when a current-process recovery
// commits between a query's workflow snapshot and its active-operation check.
func (m *Module) saveRecoveredState(ctx context.Context, ownerID string, expected api.WorkflowRevision, state *State) error {
	err := m.repository.Save(ctx, ownerID, expected, *state)
	if err == nil {
		return nil
	}
	err = fmt.Errorf("save recovered workflow: %w", err)
	if !errors.Is(err, ErrRevisionConflict) {
		return err
	}
	current, loadErr := m.repository.Load(ctx, ownerID, state.Workflow.ID)
	if loadErr != nil {
		return fmt.Errorf("reload concurrent restart recovery: %w", loadErr)
	}
	if current.ProcessEpoch != m.processEpoch {
		return err
	}
	*state = current
	return nil
}

func currentPreflightAuthRetry(state State) (bool, map[api.RequiredActionID]struct{}) {
	actionIDs := make(map[api.RequiredActionID]struct{})
	ref := state.Workflow.TrackerPreflight
	if ref == nil {
		return false, actionIDs
	}
	assessment, ok := state.Preflights[ref.ID]
	if !ok || assessment.Revision != ref.Revision {
		return false, actionIDs
	}
	authBlocked := false
	for _, result := range assessment.Results {
		for _, action := range result.RequiredActions {
			if action.ID != "" {
				actionIDs[action.ID] = struct{}{}
			}
			if action.Kind == legacyTrackerAuthActionKind || action.Kind == legacyTrackerTwoFactorActionKind {
				authBlocked = true
			}
		}
		if slices.ContainsFunc(result.Failures, func(failure api.WorkflowFailure) bool {
			return failure.Failure.Code == api.OperationFailureTrackerAuthRequired
		}) {
			authBlocked = true
		}
	}
	return authBlocked, actionIDs
}

// invalidateUnavailablePrivateAuthority clears workflow refs whose private resources
// are unavailable or consumed, including projections and preflight for obsolete dupes.
// It preserves submitted lineage and defers invalidation during pending reconciliation.
// Preserved results support history and client-only retries; fresh tracker submissions
// still require current private duplicate evidence. Expired diagnostic dryRuns never
// have a private plan, so their refs stay readable.
// Unexpected private-store errors are returned to the caller.
func (m *Module) invalidateUnavailablePrivateAuthority(
	ownerID string,
	workflow *api.ReleaseWorkflow,
	dryRuns map[api.UploadDryRunResultID]api.UploadDryRunResult,
	now time.Time,
) error {
	if workflow.UploadResult != nil {
		return nil
	}
	if slices.ContainsFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionReconcileSubmission && action.Status == api.RequiredActionStatusPending
	}) {
		return nil
	}
	if workflow.Dupes != nil {
		available, err := m.privateResourceAvailable(
			ownerID,
			workflow.ID,
			dupePrivateResourceID(workflow.Dupes.ID),
			now,
		)
		if err != nil {
			return err
		}
		if !available {
			workflow.TrackerProjections = nil
			workflow.TrackerPreflight = nil
			invalidateDupeAndDownstream(workflow)
		}
	}
	if workflow.Dupes != nil && workflow.Media != nil {
		available, err := m.privateResourceAvailable(
			ownerID,
			workflow.ID,
			mediaPrivateResourceID(workflow.Media.ID),
			now,
		)
		if err != nil {
			return err
		}
		if !available {
			workflow.Media = nil
			workflow.Descriptions = nil
			invalidateUploadPlan(workflow)
		}
	}
	if workflow.Media != nil && workflow.Descriptions != nil {
		available, err := m.privateResourceAvailable(
			ownerID,
			workflow.ID,
			descriptionPrivateResourceID(workflow.Descriptions.ID),
			now,
		)
		if err != nil {
			return err
		}
		if !available {
			workflow.Descriptions = nil
			invalidateUploadPlan(workflow)
		}
	}
	if workflow.UploadResult == nil && workflow.DryRun != nil {
		if dryRun, ok := dryRuns[workflow.DryRun.ID]; ok && dryRun.Revision == workflow.DryRun.Revision &&
			dryRunHasExpiredRuleFailure(dryRun) {
			return nil
		}
		available, err := m.privateResourceAvailable(
			ownerID,
			workflow.ID,
			uploadPlanPrivateResourceID(workflow.DryRun.ID),
			now,
		)
		if err != nil {
			return err
		}
		if !available {
			workflow.DryRun = nil
		}
	}
	return nil
}

func (m *Module) privateResourceAvailable(
	ownerID string,
	workflowID api.WorkflowID,
	resourceID string,
	now time.Time,
) (bool, error) {
	_, err := m.private.Get(ownerID, workflowID, resourceID, now)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrPrivateResourceUnavailable), errors.Is(err, ErrPrivateResourceConsumed):
		return false, nil
	default:
		return false, fmt.Errorf("release workflow recover private resource: %w", err)
	}
}

// workflowNeedsRestartRecovery includes failed workflows only while duplicate authority
// remains and no upload result exists, allowing contract invalidation before they resume.
func workflowNeedsRestartRecovery(state State) bool {
	switch state.Workflow.Status {
	case api.WorkflowStatusCompleted, api.WorkflowStatusCanceled:
		return false
	case api.WorkflowStatusFailed:
		return state.Workflow.Dupes != nil && state.Workflow.UploadResult == nil
	case api.WorkflowStatusDraft, api.WorkflowStatusActive, api.WorkflowStatusBlocked:
	}
	if state.Workflow.Release != nil {
		return true
	}
	for _, operation := range state.Operations {
		if operation.Status == api.StageStatusRunning {
			return true
		}
	}
	return state.Workflow.Status == api.WorkflowStatusActive || state.Workflow.Status == api.WorkflowStatusBlocked
}

func (m *Module) create(
	ctx context.Context,
	ownerID string,
	command CreateWorkflowCommand,
	fingerprint api.WorkflowFingerprint,
) (CommandResult, error) {
	now := m.clock.Now().UTC()
	workflowID := command.WorkflowID
	if workflowID == "" {
		value, err := m.newID("workflow")
		if err != nil {
			return CommandResult{}, err
		}
		workflowID = api.WorkflowID(value)
	}
	factID, err := m.newID("facts")
	if err != nil {
		return CommandResult{}, err
	}
	facts := api.ReleaseFactInstructionSnapshot{
		ID:           api.ReleaseFactInstructionSnapshotID(factID),
		WorkflowID:   workflowID,
		Revision:     1,
		Instructions: command.Instructions,
		CreatedAt:    now,
	}
	facts, err = facts.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow create facts: %w", err)
	}
	if err := facts.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow create facts: %w", err)
	}
	workflow := api.ReleaseWorkflow{
		ID:               workflowID,
		Revision:         1,
		FactInstructions: api.ReleaseFactInstructionSnapshotRef{ID: facts.ID, Revision: facts.Revision},
		Status:           api.WorkflowStatusDraft,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := workflow.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow create: %w", err)
	}
	state := newState(ownerID, workflow)
	state.SourcePath = strings.TrimSpace(command.SourcePath)
	state.PreparationInput = command.PreparationInput
	if state.SourcePath == "" && command.Composite != nil && command.Composite.Intent.Preparation != nil {
		state.SourcePath = strings.TrimSpace(command.Composite.Intent.Preparation.SourcePath)
	}
	state.ProcessEpoch = m.processEpoch
	state.TrackerDecisionMode = normalizeTrackerDecisionMode(command.TrackerDecisionMode)
	state.FactInstructions[facts.ID] = facts
	state.Composite = command.Composite
	if state.Composite != nil {
		state.Composite.StartedRevision = workflow.Revision
		state.Composite.LastCommittedRevision = workflow.Revision
	}
	state, idempotent, err := m.repository.Create(ctx, ownerID, command.IdempotencyKey, fingerprint, state)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow create: %w", err)
	}
	if idempotent {
		if err := m.recoverAfterRestart(ctx, ownerID, &state); err != nil {
			return CommandResult{}, err
		}
		facts = state.FactInstructions[state.Workflow.FactInstructions.ID]
		workflow = state.Workflow
	}
	result := CommandResult{Workflow: workflow, FactInstructions: &facts}
	return cloneCommandResult(result)
}

func newState(ownerID string, workflow api.ReleaseWorkflow) State {
	return State{
		OwnerID:                ownerID,
		Workflow:               workflow,
		FactInstructions:       make(map[api.ReleaseFactInstructionSnapshotID]api.ReleaseFactInstructionSnapshot),
		Releases:               make(map[api.ReleaseSnapshotID]api.ReleaseSnapshot),
		InputReadiness:         make(map[api.InputReadinessSnapshotID]api.InputReadinessSnapshot),
		TrackerInputAnswers:    make(map[api.TrackerID]map[string]string),
		Catalogs:               make(map[api.TrackerCatalogSnapshotID]api.TrackerCatalogSnapshot),
		Runtimes:               make(map[api.TrackerRuntimeSnapshotID]api.TrackerRuntimeSnapshot),
		Selections:             make(map[api.TrackerSelectionID]api.TrackerSelection),
		ProjectionInstructions: make(map[api.TrackerProjectionInstructionSnapshotID]api.TrackerProjectionInstructionSnapshot),
		Projections:            make(map[api.TrackerReleaseProjectionSetID]api.TrackerReleaseProjectionSet),
		Preflights:             make(map[api.TrackerPreflightAssessmentID]api.TrackerPreflightAssessment),
		Dupes:                  make(map[api.DupeAssessmentID]api.DupeAssessment),
		TrackerApprovals:       make(map[api.TrackerApprovalSnapshotID]api.TrackerApprovalSnapshot),
		Media:                  make(map[api.MediaArtifactSetID]api.MediaArtifactSet),
		HDRAnalyses:            make(map[api.HDRAnalysisResultID]api.HDRAnalysisResult),
		HDRExtractions:         make(map[api.HDRExtractionID]HDRExtractionRecord),
		HDRMeasurements:        make(map[string]HDRMeasurementRecord),
		AudioAnalyses:          make(map[api.AudioAnalysisResultID]api.AudioAnalysisResult),
		Descriptions:           make(map[api.DescriptionSetID]api.DescriptionSet),
		DryRuns:                make(map[api.UploadDryRunResultID]api.UploadDryRunResult),
		UploadResults:          make(map[api.UploadResultID]api.UploadResult),
		Operations:             make(map[api.WorkflowOperationID]api.WorkflowOperationStatus),
		Receipts:               make(map[string]commandReceipt),
	}
}

func commandReceiptKey(name string, idempotencyKey string, fingerprint api.WorkflowFingerprint) string {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		idempotencyKey = string(fingerprint)
	}
	return name + "\x00" + idempotencyKey
}

// acceptedCommandFingerprint binds every receipt to the same authority-aware
// envelope. Individual command payload fingerprints cannot omit workflow or
// revision authority accidentally.
func acceptedCommandFingerprint(command mutation) (api.WorkflowFingerprint, error) {
	payload, err := command.commandFingerprint()
	if err != nil {
		return "", err
	}
	var (
		workflowID       api.WorkflowID
		expectedRevision api.WorkflowRevision
		operation        api.OperationKind
	)
	if create, ok := command.(CreateWorkflowCommand); ok {
		workflowID = create.WorkflowID
	} else {
		workflowID, expectedRevision, _, err = commandTarget(command)
		if err != nil {
			return "", err
		}
	}
	if typed, ok := command.(Command); ok {
		operation = typed.operationKind()
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Command          string
		WorkflowID       api.WorkflowID
		ExpectedRevision api.WorkflowRevision
		Operation        api.OperationKind
		Payload          api.WorkflowFingerprint
	}{command.commandName(), workflowID, expectedRevision, operation, payload})
	if err != nil {
		return "", fmt.Errorf("canonical accepted command fingerprint: %w", err)
	}
	return fingerprint, nil
}

func commandTarget(command mutation) (api.WorkflowID, api.WorkflowRevision, string, error) {
	switch typed := command.(type) {
	case ReplaceFactInstructionsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case PrepareReleaseCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ResetReleaseCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SelectBlurayCandidateCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ProjectTrackersCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case EvaluateInputReadinessCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case PreflightTrackersCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case CheckDuplicatesCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case DecideDuplicatesCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ApproveTrackersCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case refreshPersistedMediaStatusCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case CaptureMediaCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case EditComparisonsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case RestoreComparisonsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case AnalyzeHDRCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SelectHDRComparisonCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SetHDRAnalysisEnabledCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case AnalyzeAudioCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SetAudioAnalysisEnabledCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SetMediaSelectionCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case DeleteMediaArtifactsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ReorderMediaArtifactsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case AttachMediaArtifactsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case UploadMediaImagesCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case RemoveHostedImagesCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case GenerateDescriptionsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case SaveDescriptionOverrideCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ResetDescriptionOverrideCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case DryRunUploadsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ExecuteUploadsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case RetryFailedUploadsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case RetryClientInjectionsCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case CancelWorkflowCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case InvalidateTrackersCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case ResolveActionCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case resolveTrackerPreparationCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case CompositeUploadCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case applyCompositeUploadFeedbackCommand:
		return typed.WorkflowID, typed.ExpectedRevision, typed.IdempotencyKey, nil
	case CreateWorkflowCommand:
		return "", 0, "", errors.New("release workflow create command has no existing target")
	}
	return "", 0, "", errors.New("release workflow unsupported command")
}

func (m *Module) apply(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command mutation,
) (CommandResult, error) {
	if m.clock != nil {
		ctx = api.WithEvaluationClock(ctx, m.clock.Now)
	}
	switch typed := command.(type) {
	case ProjectTrackersCommand, PreflightTrackersCommand, CheckDuplicatesCommand,
		ResolveActionCommand, resolveTrackerPreparationCommand, EvaluateInputReadinessCommand:
	case ReplaceFactInstructionsCommand:
		stageMetadataDuplicateReuse(state, now)
	case PrepareReleaseCommand:
		if ordinaryMetadataRefresh(typed.Input) {
			stageMetadataDuplicateReuse(state, now)
		} else {
			state.PendingDuplicateReuse = nil
		}
	default:
		state.PendingDuplicateReuse = nil
	}
	switch typed := command.(type) {
	case ReplaceFactInstructionsCommand:
		return m.replaceFactInstructions(ctx, ownerID, state, nextRevision, now, typed)
	case PrepareReleaseCommand:
		return m.prepareRelease(ctx, ownerID, state, nextRevision, now, typed)
	case ResetReleaseCommand:
		return m.resetRelease(ctx, ownerID, state, nextRevision, now, typed)
	case SelectBlurayCandidateCommand:
		return m.selectBlurayCandidate(ctx, ownerID, state, nextRevision, now, typed)
	case ProjectTrackersCommand:
		return m.projectTrackers(ctx, ownerID, state, nextRevision, now, typed)
	case EvaluateInputReadinessCommand:
		return m.evaluateInputReadiness(ctx, state, nextRevision, now, typed)
	case PreflightTrackersCommand:
		return m.preflightTrackers(ctx, ownerID, state, nextRevision, now, typed)
	case CheckDuplicatesCommand:
		return m.checkDuplicates(ctx, ownerID, state, nextRevision, now, typed)
	case DecideDuplicatesCommand:
		return m.decideDuplicates(ownerID, state, nextRevision, now, typed)
	case ApproveTrackersCommand:
		return m.approveTrackers(state, nextRevision, now, typed)
	case refreshPersistedMediaStatusCommand:
		return m.refreshPersistedMediaStatus(ctx, ownerID, state, nextRevision, now, typed)
	case CaptureMediaCommand:
		return m.captureMedia(ctx, ownerID, state, nextRevision, now, typed)
	case EditComparisonsCommand:
		return m.editComparisons(ctx, ownerID, state, nextRevision, now, typed)
	case RestoreComparisonsCommand:
		return m.restoreComparisons(ctx, ownerID, state, nextRevision, now)
	case AnalyzeHDRCommand:
		return m.analyzeHDR(ctx, ownerID, state, nextRevision, now, typed, nil, nil)
	case SelectHDRComparisonCommand:
		return m.selectHDRComparison(ctx, ownerID, state, now, typed)
	case SetHDRAnalysisEnabledCommand:
		return CommandResult{}, m.setHDRAnalysisEnabled(ctx, state, typed)
	case AnalyzeAudioCommand:
		return m.analyzeAudio(ctx, ownerID, state, nextRevision, now, typed)
	case SetAudioAnalysisEnabledCommand:
		m.setAudioAnalysisEnabled(state, typed)
		return CommandResult{}, nil
	case SetMediaSelectionCommand:
		return m.setMediaSelection(ctx, ownerID, state, nextRevision, now, typed)
	case DeleteMediaArtifactsCommand:
		return m.deleteMediaArtifacts(ctx, ownerID, state, nextRevision, now, typed)
	case ReorderMediaArtifactsCommand:
		return m.reorderMediaArtifacts(ctx, ownerID, state, nextRevision, now, typed)
	case AttachMediaArtifactsCommand:
		return m.attachMediaArtifacts(ctx, ownerID, state, nextRevision, now, typed)
	case UploadMediaImagesCommand:
		return m.uploadMediaImages(ctx, ownerID, state, nextRevision, now, typed)
	case RemoveHostedImagesCommand:
		return m.removeHostedImages(ctx, ownerID, state, nextRevision, now, typed)
	case GenerateDescriptionsCommand:
		return m.generateDescriptions(ctx, ownerID, state, nextRevision, now, typed)
	case SaveDescriptionOverrideCommand:
		return m.mutateDescriptionOverride(ctx, ownerID, state, nextRevision, now, typed.Descriptions, typed.GroupKey, &typed.Source)
	case ResetDescriptionOverrideCommand:
		return m.mutateDescriptionOverride(ctx, ownerID, state, nextRevision, now, typed.Descriptions, typed.GroupKey, nil)
	case DryRunUploadsCommand:
		return m.dryRunUploads(ctx, ownerID, state, nextRevision, now, typed)
	case ExecuteUploadsCommand:
		return m.executeUploads(ctx, ownerID, state, nextRevision, now, typed)
	case RetryFailedUploadsCommand:
		return m.retryFailedUploads(ctx, ownerID, state, nextRevision, now, typed)
	case RetryClientInjectionsCommand:
		return m.retryClientInjections(ctx, ownerID, state, nextRevision, now, typed)
	case CancelWorkflowCommand:
		return m.cancelWorkflow(ctx, ownerID, state)
	case InvalidateTrackersCommand:
		return m.invalidateTrackers(ctx, ownerID, state, nextRevision, now, typed)
	case ResolveActionCommand:
		return m.resolveAction(ctx, ownerID, state, nextRevision, now, typed)
	case resolveTrackerPreparationCommand:
		return m.resolveAction(ctx, ownerID, state, nextRevision, now, typed.ResolveActionCommand)
	case applyCompositeUploadFeedbackCommand:
		return m.applyCompositeUploadFeedback(ctx, ownerID, state, nextRevision, now, typed)
	case CompositeUploadCommand:
		return CommandResult{}, errors.New("release workflow composite command cannot update one workflow stage")
	case CreateWorkflowCommand:
		return CommandResult{}, errors.New("release workflow create command cannot update existing state")
	}
	return CommandResult{}, errors.New("release workflow unsupported command")
}

// invalidateWorkflowPrivateResources clears stale stage authority while
// retaining current analysis, pending composite imports and the active command.
func (m *Module) invalidateWorkflowPrivateResources(
	ctx context.Context,
	ownerID string,
	state *State,
) error {
	var preserved []string
	if state.ComparisonMedia != nil && state.Workflow.Status != api.WorkflowStatusCanceled && state.Workflow.Status != api.WorkflowStatusCompleted {
		preserved = append(preserved, mediaPrivateResourceID(state.ComparisonMedia.ID))
	}
	if session := state.Composite; session != nil && state.Workflow.Status != api.WorkflowStatusCanceled &&
		state.Workflow.Status != api.WorkflowStatusCompleted {
		var attachments []api.MediaAttachment
		if !session.ManualMedia.Attached {
			attachments = append(attachments, session.ManualMedia.Attachments...)
		}
		if !session.ManualMedia.ComparisonsConfigured && session.ManualMedia.Comparisons != nil {
			attachments = append(attachments, session.ManualMedia.Comparisons.Attachments...)
		}
		for _, attachment := range attachments {
			preserved = append(preserved, stagedMediaPrivateResourceID(attachment.Resource.ID))
		}
	}
	if ref := state.Workflow.HDRComparison; ref != nil {
		preserved = append(preserved, hdrComparisonPrivateResourceID(ref.ID))
	}
	for id := range state.HDRExtractions {
		preserved = append(preserved, hdrExtractionPrivateResourceID(id))
	}
	for id := range state.HDRMeasurements {
		preserved = append(preserved, hdrMeasurementPrivateResourceID(id))
	}
	if ref := state.Workflow.HDRAnalysis; ref != nil {
		if analysis, ok := state.HDRAnalyses[ref.ID]; ok && analysis.Revision == ref.Revision {
			preserved = append(preserved, hdrAnalysisPrivateResourceID(analysis.AttemptID))
		}
	}
	if ref := state.PendingHDRAnalysis; ref != nil && state.PendingHDRAnalysisWorkflowID == state.Workflow.ID {
		if analysis, ok := state.HDRAnalyses[ref.ID]; ok && analysis.Revision == ref.Revision {
			preserved = append(preserved, hdrAnalysisPrivateResourceID(analysis.AttemptID))
		}
	}
	if pending := state.PendingDuplicateReuse; pending != nil {
		preserved = append(preserved, dupePrivateResourceID(pending.Assessment.ID))
	}
	if state.Workflow.AudioAnalysis != nil {
		if analysis, ok := state.AudioAnalyses[state.Workflow.AudioAnalysis.ID]; ok &&
			analysis.Revision == state.Workflow.AudioAnalysis.Revision {
			preserved = append(preserved, audioAnalysisPrivateResourceID(analysis.AttemptID))
		}
	}
	if state.PendingAudioAnalysis != nil && state.PendingAudioAnalysisWorkflowID == state.Workflow.ID {
		if analysis, ok := state.AudioAnalyses[state.PendingAudioAnalysis.ID]; ok &&
			analysis.Revision == state.PendingAudioAnalysis.Revision {
			preserved = append(preserved, audioAnalysisPrivateResourceID(analysis.AttemptID))
		}
	}
	if state.Workflow.Status != api.WorkflowStatusCanceled {
		for id, uploadResult := range state.UploadResults {
			if uploadResultMatchesCurrentReleaseGeneration(*state, uploadResult) &&
				uploadResultHasUnsupersededClientRetry(*state, uploadResult) {
				preserved = append(preserved, registeredArtifactAuthorityPrivateResourceID(id))
			}
		}
	}
	operationID, _ := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID)
	if operationID != "" {
		preserved = append(preserved, operationCommandResourceID(operationID))
	}
	if err := m.private.InvalidateWorkflowExcept(ownerID, state.Workflow.ID, preserved...); err != nil {
		return fmt.Errorf("release workflow invalidate private resources: %w", err)
	}
	return nil
}

func (m *Module) cancelWorkflow(ctx context.Context, ownerID string, state *State) (CommandResult, error) {
	switch state.Workflow.Status {
	case api.WorkflowStatusCompleted, api.WorkflowStatusCanceled:
		return CommandResult{}, fmt.Errorf("%w: terminal workflow cannot be canceled", ErrInvalidTransition)
	case api.WorkflowStatusDraft, api.WorkflowStatusActive, api.WorkflowStatusBlocked, api.WorkflowStatusFailed:
	}
	state.Workflow.Release = nil
	state.Workflow.InputReadiness = nil
	state.Workflow.TrackerCatalog = nil
	state.Workflow.TrackerRuntime = nil
	state.Workflow.Selection = nil
	state.Workflow.ProjectionInstructions = nil
	state.Workflow.TrackerProjections = nil
	state.Workflow.TrackerPreflight = nil
	state.Workflow.Dupes = nil
	state.Workflow.TrackerApproval = nil
	state.Workflow.Media = nil
	state.Workflow.HDRAnalysis = nil
	state.Workflow.HDRComparison = nil
	state.Workflow.HDRAnalysisEnabled = false
	state.Workflow.AudioAnalysis = nil
	state.Workflow.AudioAnalysisEnabled = false
	state.PendingAudioAnalysis = nil
	state.PendingAudioAnalysisWorkflowID = ""
	state.HDRExtractions = make(map[api.HDRExtractionID]HDRExtractionRecord)
	state.HDRMeasurements = make(map[string]HDRMeasurementRecord)
	state.HDRPendingRequest = nil
	state.HDRAnalyses = make(map[api.HDRAnalysisResultID]api.HDRAnalysisResult)
	state.PendingHDRAnalysis, state.PendingHDRAnalysisWorkflowID = nil, ""
	state.Workflow.Descriptions = nil
	state.Workflow.DryRun = nil
	state.Workflow.UploadResult = nil
	state.Workflow.RequiredActions = nil
	state.Workflow.Failures = nil
	state.Workflow.Status = api.WorkflowStatusCanceled
	state.ComparisonMedia = nil
	state.PendingCorrectionConfirmation = nil
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	return CommandResult{}, nil
}

func (m *Module) replaceFactInstructions(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ReplaceFactInstructionsCommand,
) (CommandResult, error) {
	if command.CorrectionPatch != nil {
		facts, ok := state.FactInstructions[state.Workflow.FactInstructions.ID]
		if !ok || facts.Revision != state.Workflow.FactInstructions.Revision {
			return CommandResult{}, fmt.Errorf("%w: fact instructions unavailable", ErrInvalidTransition)
		}
		command.Instructions = facts.Instructions
	}
	var resolved *api.ResolvedPreparationInput
	sourcePath := command.SourcePath
	if sourcePath == "" && state.Workflow.Release != nil {
		if release, exists := state.Releases[state.Workflow.Release.ID]; exists {
			sourcePath = release.Release.Source.SourcePath
		}
	}
	var (
		confirmation        *api.CorrectionConfirmation
		pendingConfirmation *api.CorrectionConfirmation
	)
	if command.CorrectionPatch != nil && len(command.CorrectionPatch.ConfirmFields) > 0 {
		var confirmationErr error
		confirmation, confirmationErr = pendingCorrectionConfirmation(state, sourcePath, *command.CorrectionPatch)
		if confirmationErr != nil {
			return CommandResult{}, confirmationErr
		}
		pendingConfirmation = cloneCorrectionConfirmation(confirmation)
		pendingConfirmation.Fields = make([]api.CorrectionField, 0, len(command.CorrectionPatch.ConfirmFields))
		for _, field := range command.CorrectionPatch.ConfirmFields {
			pendingConfirmation.Fields = append(pendingConfirmation.Fields, field.Field)
		}
	} else if command.CorrectionPatch != nil {
		pendingConfirmation = approvedCorrectionConfirmation(state, sourcePath, *command.CorrectionPatch)
		confirmation = cloneCorrectionConfirmation(pendingConfirmation)
	}
	if sourcePath != "" {
		update := api.ReleaseCorrectionUpdate{Mode: api.ReleaseCorrectionUpdateReplace, Values: api.ReleaseCorrectionValues{
			Identity:    command.Instructions.Identity,
			ReleaseName: command.Instructions.ReleaseName,
			Metadata:    command.Instructions.Metadata,
		}}
		if command.CorrectionPatch != nil {
			update = api.ReleaseCorrectionUpdate{
				Mode:         api.ReleaseCorrectionUpdatePatch,
				Patch:        command.CorrectionPatch,
				Confirmation: confirmation,
			}
		}
		input, err := m.preparer.ResolveInput(ctx, api.PrepareInput{SourcePath: sourcePath, Instructions: command.Instructions}, update)
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow accept corrections: %w", err)
		}
		resolved = &input
		command.Instructions = input.Input.Instructions
	} else if command.CorrectionPatch != nil {
		return CommandResult{}, fmt.Errorf("%w: source is required for corrections", ErrInvalidTransition)
	}
	id, err := m.newID("facts")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := api.ReleaseFactInstructionSnapshot{
		ID:           api.ReleaseFactInstructionSnapshotID(id),
		WorkflowID:   state.Workflow.ID,
		Revision:     nextRevision,
		Instructions: command.Instructions,
		CreatedAt:    now,
	}
	if resolved != nil {
		snapshot.CorrectionRevision = resolved.Corrections.Revision
		snapshot.ExplicitCorrectionFields = resolved.ExplicitFields
		corrections, cloneErr := resolved.Corrections.Clone()
		if cloneErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow clone corrections: %w", cloneErr)
		}
		state.Corrections = &corrections
	}
	state.PendingCorrectionConfirmation = nil
	if resolved != nil {
		state.PendingCorrectionConfirmation = confirmationAfterPatch(pendingConfirmation, resolved.Corrections, command.CorrectionPatch)
	}
	snapshot, err = snapshot.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow replace facts: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow replace facts: %w", err)
	}
	state.FactInstructions[snapshot.ID] = snapshot
	state.Workflow.FactInstructions = api.ReleaseFactInstructionSnapshotRef{ID: snapshot.ID, Revision: snapshot.Revision}
	retainInputReview(state)
	invalidatePreparedAndDownstream(&state.Workflow)
	state.Workflow.Status = api.WorkflowStatusDraft
	state.Workflow.RequiredActions = nil
	state.Workflow.Failures = nil
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	return CommandResult{FactInstructions: &snapshot}, nil
}

func (m *Module) prepareRelease(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command PrepareReleaseCommand,
) (CommandResult, error) {
	command.TrackerIDs = workflowTrackerScope(state, command.TrackerIDs)
	if err := m.attachVerifiedInput(ctx, ownerID, state.Workflow.ID, &command.Input); err != nil {
		return CommandResult{}, err
	}
	requestFingerprint, err := preparationLineageFingerprint(command.Input)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint preparation request: %w", err)
	}
	if m.inputReadiness != nil && len(command.TrackerIDs) > 0 {
		requirements, err := m.inputReadiness.Requirements(ctx, normalizeContinuationTrackerIDs(command.TrackerIDs))
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow collect input requirements: %w", err)
		}
		command.Input.MetadataRequirements = requirements
	}
	command.Input.MetadataRequirements, err = command.Input.MetadataRequirements.Normalize()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow normalize input requirements: %w", err)
	}
	state.TrackerScope = slices.Clone(command.TrackerIDs)
	facts, ok := state.FactInstructions[state.Workflow.FactInstructions.ID]
	if !ok || facts.Revision != state.Workflow.FactInstructions.Revision {
		return CommandResult{}, fmt.Errorf("%w: fact instructions unavailable", ErrInvalidTransition)
	}
	command.Input.Instructions = facts.Instructions
	if facts.CorrectionRevision != 0 || state.Workflow.Release != nil {
		command.Input.Instructions.Identity = api.ExternalIDOverrides{}
		command.Input.Instructions.ReleaseName = api.ReleaseNameOverrides{}
		command.Input.Instructions.Metadata = api.MetadataOverrides{}
		command.Input.Instructions.Category = nil
	}
	resolved, err := m.preparer.ResolveInput(ctx, command.Input, api.ReleaseCorrectionUpdate{
		Mode:         api.ReleaseCorrectionUpdateInherit,
		Confirmation: cloneCorrectionConfirmation(state.PendingCorrectionConfirmation),
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve effective input: %w", err)
	}
	if facts.CorrectionRevision != 0 {
		resolved.ExplicitFields = facts.ExplicitCorrectionFields
	}
	prepared, err := m.preparer.PrepareResolved(ctx, resolved)
	if err != nil {
		if stale, ok := errors.AsType[*api.StaleContentCorrectionsError](err); ok {
			corrections, cloneErr := stale.Corrections.Clone()
			if cloneErr != nil {
				return CommandResult{}, fmt.Errorf("release workflow clone stale corrections: %w", cloneErr)
			}
			state.Corrections = &corrections
			state.PreparationInput = &command.Input
			state.PendingCorrectionConfirmation = retainCorrectionConfirmation(
				state.PendingCorrectionConfirmation,
				corrections,
				stale.CurrentBinding,
			)
			if actionErr := m.blockForCorrectionConfirmation(state, nextRevision, now, stale.CurrentBinding); actionErr != nil {
				return CommandResult{}, actionErr
			}
			return CommandResult{}, nil
		}
		if playlistRequired, ok := errors.AsType[*api.PlaylistSelectionRequiredError](err); ok {
			options := playlistActionOptions(playlistRequired.Candidates)
			if len(options) > 0 {
				if actionErr := m.blockForPlaylistSelection(state, nextRevision, now, options); actionErr != nil {
					return CommandResult{}, actionErr
				}
				return CommandResult{}, nil
			}
		}
		return CommandResult{}, fmt.Errorf("release workflow prepare canonical release: %w", err)
	}
	certifyMetadataDuplicateReuse(state, prepared)
	command.Input = resolved.Input
	command.Input.Instructions = prepared.EffectiveInstructions
	corrections, cloneErr := prepared.Corrections.Clone()
	if cloneErr != nil {
		return CommandResult{}, fmt.Errorf("release workflow clone corrections: %w", cloneErr)
	}
	state.Corrections = &corrections
	factID, err := m.newID("facts")
	if err != nil {
		return CommandResult{}, err
	}
	facts.ID = api.ReleaseFactInstructionSnapshotID(factID)
	facts.Revision = nextRevision
	facts.CreatedAt = now
	facts.Instructions = prepared.EffectiveInstructions
	facts.CorrectionRevision = prepared.Corrections.Revision
	facts.ExplicitCorrectionFields = nil
	facts, err = facts.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow effective facts fingerprint: %w", err)
	}
	state.FactInstructions[facts.ID] = facts
	state.Workflow.FactInstructions = api.ReleaseFactInstructionSnapshotRef{ID: facts.ID, Revision: facts.Revision}
	ref := api.ReleaseRef{SourcePath: prepared.Release.Source.SourcePath, Generation: prepared.Release.Generation}
	display, err := m.preparer.ResolveDisplay(ctx, ref)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow project release display: %w", err)
	}
	id, err := m.newID("release")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := api.ReleaseSnapshot{
		ID:               api.ReleaseSnapshotID(id),
		WorkflowID:       state.Workflow.ID,
		Revision:         nextRevision,
		FactInstructions: state.Workflow.FactInstructions,
		Release:          prepared.Release,
		Display:          display,
		Diagnostics:      prepared.Diagnostics,
		CreatedAt:        now,
	}
	snapshot.PreparationFingerprint = requestFingerprint
	snapshot.Fingerprint, err = snapshot.ComputeFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint release: %w", err)
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish release: %w", err)
	}
	state.Releases[snapshot.ID] = snapshot
	if state.PendingHDRAnalysisWorkflowID == "" && (state.Workflow.HDRAnalysis != nil || len(state.HDRExtractions) > 0) {
		state.PendingHDRAnalysis = state.Workflow.HDRAnalysis
		state.PendingHDRAnalysisWorkflowID = state.Workflow.ID
	}
	prior := state.Workflow.Release
	retainInputReview(state)
	if review := state.InputReview; review != nil && state.Releases[review.Release.ID].Release.Source.SourcePath != ref.SourcePath {
		state.InputReview = nil
	}
	state.Workflow.Release = &api.ReleaseSnapshotRef{ID: snapshot.ID, Revision: snapshot.Revision}
	if prior == nil || prior.ID != snapshot.ID || prior.Revision != snapshot.Revision {
		invalidateTrackerAndDownstream(&state.Workflow)
		if state.Workflow.AudioAnalysis != nil {
			analysis, ok := state.AudioAnalyses[state.Workflow.AudioAnalysis.ID]
			if !ok || analysis.Revision != state.Workflow.AudioAnalysis.Revision || analysis.Release != ref {
				state.Workflow.AudioAnalysis = nil
				state.Workflow.AudioAnalysisEnabled = false
			}
		}
		if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
			return CommandResult{}, err
		}
	}
	restoredAudio, err := m.restorePendingAudioAnalysis(ctx, ownerID, state, ref, nextRevision, now)
	if err != nil {
		return CommandResult{}, err
	}
	var capturedHDRTargets []string
	if pending := state.HDRPendingRequest; pending != nil && pending.Instructions.Release != ref {
		state.HDRPendingRequest = nil
	}
	if command.Input.Controls.CaptureHDRMetadata && state.Composite == nil {
		for _, target := range display.HDRTargets {
			if target.Supported && target.SelectionPolicy == "primary_hevc_angle_zero" {
				capturedHDRTargets = append(capturedHDRTargets, target.ID)
			}
		}
	}
	if err := m.restorePendingHDR(ctx, ownerID, state, ref, nextRevision, now, capturedHDRTargets); err != nil {
		return CommandResult{}, err
	}
	if len(capturedHDRTargets) > 0 && state.Workflow.HDRAnalysis == nil {
		_, err := m.analyzeHDR(ctx, ownerID, state, nextRevision, now, AnalyzeHDRCommand{Instructions: api.HDRAnalysisInstructions{
			Release: ref, TargetIDs: capturedHDRTargets,
		}}, nil, nil)
		if err != nil {
			return CommandResult{}, err
		}
	}
	for id, record := range state.HDRExtractions {
		if record.Release != ref {
			delete(state.HDRExtractions, id)
		}
	}
	if comparison := state.Workflow.HDRComparison; comparison != nil && comparison.Release != ref {
		state.Workflow.HDRComparison = nil
	}
	for id, record := range state.HDRMeasurements {
		if record.Release != ref {
			delete(state.HDRMeasurements, id)
		}
	}
	state.Workflow.Status = api.WorkflowStatusActive
	state.Workflow.RequiredActions = nil
	state.Workflow.Failures = nil
	retainedInput := command.Input
	retainedInput.ExternalFreshness = api.ExternalFreshnessReuse
	state.PreparationInput = &retainedInput
	state.PreparationDemand = command.Input.MetadataRequirements
	state.PendingCorrectionConfirmation = nil
	return CommandResult{
		Release:          &snapshot,
		FactInstructions: &facts,
		AudioAnalysis:    restoredAudio,
		HDRAnalysis:      currentHDRResult(state),
	}, nil
}

func (m *Module) restorePendingAudioAnalysis(
	ctx context.Context,
	ownerID string,
	state *State,
	release api.ReleaseRef,
	nextRevision api.WorkflowRevision,
	now time.Time,
) (*api.AudioAnalysisResult, error) {
	pending := state.PendingAudioAnalysis
	sourceWorkflowID := state.PendingAudioAnalysisWorkflowID
	state.PendingAudioAnalysis = nil
	state.PendingAudioAnalysisWorkflowID = ""
	if pending == nil || sourceWorkflowID == "" {
		return nil, nil
	}
	source := state
	if sourceWorkflowID != state.Workflow.ID {
		loaded, err := m.repository.Load(ctx, ownerID, sourceWorkflowID)
		if errors.Is(err, ErrWorkflowNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("release workflow load reusable audio analysis: %w", err)
		}
		source = &loaded
	}
	analysis, ok := source.AudioAnalyses[pending.ID]
	if !ok || analysis.Revision != pending.Revision || analysis.ProfileVersion != api.AudioAnalysisProfileVersion {
		if sourceWorkflowID == state.Workflow.ID && ok {
			m.private.Delete(ownerID, sourceWorkflowID, audioAnalysisPrivateResourceID(analysis.AttemptID))
		}
		return nil, nil
	}
	retained, err := m.private.Get(ownerID, sourceWorkflowID, audioAnalysisPrivateResourceID(analysis.AttemptID), now)
	if err != nil {
		if !errors.Is(err, ErrPrivateResourceUnavailable) {
			logging.FromContext(
				ctx,
				m.logger,
			).Warnf(
				"release workflow audio analysis restore skipped workflow=%s state=retained_resource_unavailable",
				state.Workflow.ID,
			)
		}
		return nil, nil
	}
	restorer, ok := m.audioAnalysisBuilder.(CompatibleAudioAnalysisRestorer)
	if !ok {
		return nil, nil
	}
	resource, ok := retained.(RetainedAudioAnalysisResource)
	if !ok {
		return nil, nil
	}
	attemptID, err := m.newID("audio-attempt")
	if err != nil {
		return nil, err
	}
	restored, cloned, err := restorer.RestoreCompatible(ctx, release, analysis, resource, attemptID)
	if errors.Is(err, ErrPrivateResourceUnavailable) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("release workflow restore audio analysis: %w", err)
	}
	id, err := m.newID("audio-analysis")
	if err != nil {
		releasePrivateResource(cloned)
		return nil, err
	}
	restored.ID = api.AudioAnalysisResultID(id)
	restored.WorkflowID = state.Workflow.ID
	restored.Revision = nextRevision
	restored.CreatedAt = now
	restored.CompletedAt = &now
	if err := restored.Validate(); err != nil {
		releasePrivateResource(cloned)
		return nil, fmt.Errorf("release workflow validate restored audio analysis: %w", err)
	}
	if err := m.private.PutWithoutExpiry(ownerID, state.Workflow.ID, audioAnalysisPrivateResourceID(attemptID), cloned); err != nil {
		releasePrivateResource(cloned)
		return nil, fmt.Errorf("release workflow retain restored audio analysis: %w", err)
	}
	state.AudioAnalyses[restored.ID] = restored
	state.Workflow.AudioAnalysis = &api.AudioAnalysisRef{ID: restored.ID, Revision: restored.Revision}
	state.Workflow.AudioAnalysisEnabled = true
	return &restored, nil
}

func pendingCorrectionConfirmation(
	state *State,
	sourcePath string,
	patch api.ReleaseCorrectionPatch,
) (*api.CorrectionConfirmation, error) {
	if err := patch.Validate(); err != nil {
		return nil, fmt.Errorf("%w: invalid correction confirmation: %w", ErrInvalidTransition, err)
	}
	if patch.ExpectedRevision == nil {
		return nil, fmt.Errorf("%w: correction confirmation requires current corrections", ErrInvalidTransition)
	}
	details, err := currentCorrectionConfirmation(state, sourcePath, *patch.ExpectedRevision)
	if err != nil {
		return nil, err
	}
	for _, field := range patch.ConfirmFields {
		if !slices.Contains(details.Fields, field.Field) {
			return nil, fmt.Errorf("%w: correction confirmation field is unavailable", ErrInvalidTransition)
		}
	}
	return details, nil
}

func currentCorrectionConfirmation(
	state *State,
	sourcePath string,
	expectedRevision uint64,
) (*api.CorrectionConfirmation, error) {
	if state.Corrections == nil {
		return nil, fmt.Errorf("%w: correction confirmation requires current corrections", ErrInvalidTransition)
	}
	if strings.TrimSpace(sourcePath) == "" || strings.TrimSpace(sourcePath) != currentWorkflowSourcePath(state) {
		return nil, fmt.Errorf("%w: correction confirmation source does not match the current workflow", ErrInvalidTransition)
	}
	var action *api.RequiredAction
	for index := range state.Workflow.RequiredActions {
		candidate := &state.Workflow.RequiredActions[index]
		if candidate.Kind != api.RequiredActionConfirmCorrections || candidate.Status != api.RequiredActionStatusPending {
			continue
		}
		if action != nil {
			return nil, fmt.Errorf("%w: correction confirmation action is ambiguous", ErrInvalidTransition)
		}
		action = candidate
	}
	if action == nil || action.CorrectionConfirmation == nil || action.WorkflowRevision != state.Workflow.Revision {
		return nil, fmt.Errorf("%w: correction confirmation action is unavailable", ErrInvalidTransition)
	}
	details := action.CorrectionConfirmation
	if details.Revision != state.Corrections.Revision || expectedRevision != state.Corrections.Revision ||
		!sameCorrectionFields(details.Fields, state.Corrections.Corrections.StaleContentFields) ||
		!maps.Equal(details.PreviousBindings, state.Corrections.Corrections.ContentBindings) {
		return nil, fmt.Errorf("%w: correction confirmation action is stale", ErrInvalidTransition)
	}
	return cloneCorrectionConfirmation(details), nil
}

func approvedCorrectionConfirmation(
	state *State,
	sourcePath string,
	patch api.ReleaseCorrectionPatch,
) *api.CorrectionConfirmation {
	if state.Corrections == nil {
		return nil
	}
	revision := state.Corrections.Revision
	if patch.ExpectedRevision != nil {
		revision = *patch.ExpectedRevision
	}
	details, err := currentCorrectionConfirmation(state, sourcePath, revision)
	if err != nil {
		return nil
	}
	approved := cloneCorrectionConfirmation(details)
	approved.Fields = nil
	for field, previous := range details.PreviousBindings {
		current, exists := state.Corrections.Corrections.ContentBindings[field]
		if field.IsContentBound() && previous == details.CurrentBinding && exists && current == details.CurrentBinding &&
			!slices.Contains(state.Corrections.Corrections.StaleContentFields, field) {
			approved.Fields = append(approved.Fields, field)
		}
	}
	slices.Sort(approved.Fields)
	if len(approved.Fields) == 0 {
		return nil
	}
	return approved
}

func confirmationAfterPatch(
	confirmation *api.CorrectionConfirmation,
	corrections api.ReleaseCorrectionsSnapshot,
	patch *api.ReleaseCorrectionPatch,
) *api.CorrectionConfirmation {
	if confirmation == nil {
		return nil
	}
	replaced := make(map[api.CorrectionField]struct{})
	if patch != nil {
		for _, field := range patch.ResetFields {
			replaced[field.Field] = struct{}{}
		}
		for _, field := range patch.Values.Fields() {
			replaced[field.Field] = struct{}{}
		}
	}
	retained := retainCorrectionConfirmation(confirmation, corrections, confirmation.CurrentBinding)
	if retained == nil {
		return nil
	}
	retained.Fields = slices.DeleteFunc(retained.Fields, func(field api.CorrectionField) bool {
		_, changed := replaced[field]
		return changed
	})
	if len(retained.Fields) == 0 {
		return nil
	}
	return retained
}

func retainCorrectionConfirmation(
	confirmation *api.CorrectionConfirmation,
	corrections api.ReleaseCorrectionsSnapshot,
	binding api.ContentBinding,
) *api.CorrectionConfirmation {
	if confirmation == nil || confirmation.CurrentBinding != binding {
		return nil
	}
	retained := cloneCorrectionConfirmation(confirmation)
	retained.Revision = corrections.Revision
	retained.Fields = slices.DeleteFunc(retained.Fields, func(field api.CorrectionField) bool {
		current, exists := corrections.Corrections.ContentBindings[field]
		return !field.IsContentBound() || !exists || current != binding || slices.Contains(corrections.Corrections.StaleContentFields, field)
	})
	if len(retained.Fields) == 0 {
		return nil
	}
	return retained
}

func currentWorkflowSourcePath(state *State) string {
	if state.Workflow.Release != nil {
		if release, exists := state.Releases[state.Workflow.Release.ID]; exists {
			return strings.TrimSpace(release.Release.Source.SourcePath)
		}
	}
	if state.PreparationInput != nil {
		return strings.TrimSpace(state.PreparationInput.SourcePath)
	}
	return ""
}

func sameCorrectionFields(left, right []api.CorrectionField) bool {
	return slices.Equal(slices.Sorted(slices.Values(left)), slices.Sorted(slices.Values(right)))
}

func cloneCorrectionConfirmation(value *api.CorrectionConfirmation) *api.CorrectionConfirmation {
	if value == nil {
		return nil
	}
	return &api.CorrectionConfirmation{
		Revision:         value.Revision,
		Fields:           slices.Clone(value.Fields),
		PreviousBindings: maps.Clone(value.PreviousBindings),
		CurrentBinding:   value.CurrentBinding,
	}
}

func (m *Module) blockForCorrectionConfirmation(state *State, nextRevision api.WorkflowRevision, now time.Time, binding api.ContentBinding) error {
	actionID, err := m.newID("action")
	if err != nil {
		return err
	}
	state.Workflow.Status = api.WorkflowStatusBlocked
	state.Workflow.RequiredActions = []api.RequiredAction{{
		CorrectionConfirmation: &api.CorrectionConfirmation{
			Revision:         state.Corrections.Revision,
			Fields:           slices.Clone(state.Corrections.Corrections.StaleContentFields),
			PreviousBindings: maps.Clone(state.Corrections.Corrections.ContentBindings),
			CurrentBinding:   binding,
		},
		ID:               api.RequiredActionID(actionID),
		Kind:             api.RequiredActionConfirmCorrections,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: nextRevision,
		Prompt:           "Confirm saved input corrections for the current source identity.",
		CreatedAt:        now,
	}}
	state.Workflow.Failures = nil
	return nil
}

func playlistActionOptions(candidates []api.PlaylistInfo) []api.RequiredActionOption {
	options := make([]api.RequiredActionOption, 0, len(candidates))
	counts := make(map[string]int)
	for _, candidate := range candidates {
		candidate.ID = strings.TrimSpace(candidate.ID)
		candidate.DiscID = strings.TrimSpace(candidate.DiscID)
		candidate.DiscName = strings.TrimSpace(candidate.DiscName)
		candidate.File = strings.TrimSpace(candidate.File)
		if candidate.ID == "" || candidate.File == "" || counts[candidate.DiscID] >= maxPlaylistActionOptionsPerDisc {
			continue
		}
		counts[candidate.DiscID]++
		candidate.Items = append([]api.PlaylistItem(nil), candidate.Items...)
		label := candidate.File
		if candidate.DiscName != "" {
			label = candidate.DiscName + " — " + label
		}
		options = append(options, api.RequiredActionOption{
			Value:    candidate.ID,
			Label:    label,
			Playlist: &candidate,
		})
	}
	return options
}

// blockForPlaylistSelection replaces workflow failures with one pending,
// revision-bound Blu-ray playlist action and marks the workflow blocked.
func (m *Module) blockForPlaylistSelection(
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	options []api.RequiredActionOption,
) error {
	actionID, err := m.newID("action")
	if err != nil {
		return err
	}
	state.Workflow.Status = api.WorkflowStatusBlocked
	state.Workflow.RequiredActions = []api.RequiredAction{{
		ID:               api.RequiredActionID(actionID),
		Kind:             api.RequiredActionSelectPlaylist,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: nextRevision,
		Prompt:           "Select one or more Blu-ray playlists to analyze.",
		Options:          options,
		CreatedAt:        now,
	}}
	state.Workflow.Failures = nil
	return nil
}

func (m *Module) resetRelease(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ResetReleaseCommand,
) (CommandResult, error) {
	current, err := currentReleaseSnapshot(state)
	if err != nil {
		return CommandResult{}, err
	}
	sourcePath := strings.TrimSpace(command.Input.SourcePath)
	if sourcePath == "" || sourcePath != strings.TrimSpace(current.Release.Source.SourcePath) {
		return CommandResult{}, fmt.Errorf("%w: reset source does not match the current release", ErrInvalidTransition)
	}
	command.Input.SourcePath = sourcePath
	command.Input.Force = true
	return m.replaceFactsAndPrepare(ctx, ownerID, state, nextRevision, now, command.Input)
}

func (m *Module) selectBlurayCandidate(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command SelectBlurayCandidateCommand,
) (CommandResult, error) {
	current, err := currentReleaseSnapshot(state)
	if err != nil {
		return CommandResult{}, err
	}
	releaseID := strings.TrimSpace(command.ReleaseID)
	bluray := current.Release.ProviderMetadata.Bluray
	if bluray == nil {
		return CommandResult{}, fmt.Errorf("%w: retained Blu-ray candidates are unavailable", ErrInvalidTransition)
	}
	found := false
	for _, candidate := range bluray.Candidates {
		if strings.TrimSpace(candidate.ReleaseID) == releaseID {
			found = true
			break
		}
	}
	if !found {
		return CommandResult{}, fmt.Errorf("%w: Blu-ray candidate is not retained by this workflow", ErrInvalidTransition)
	}
	facts, ok := state.FactInstructions[state.Workflow.FactInstructions.ID]
	if !ok || facts.Revision != state.Workflow.FactInstructions.Revision {
		return CommandResult{}, fmt.Errorf("%w: fact instructions unavailable", ErrInvalidTransition)
	}
	instructions := facts.Instructions
	instructions.Bluray = &api.BluraySelection{Mode: "manual", Release: releaseID}
	return m.replaceFactsAndPrepare(ctx, ownerID, state, nextRevision, now, api.PrepareInput{
		SourcePath:   current.Release.Source.SourcePath,
		Intent:       api.PreparationIntentPreview,
		Instructions: instructions,
		Controls: api.PreparationControls{
			Interaction: api.InteractionModeInteractive,
		},
		Force: true,
	})
}

func (m *Module) replaceFactsAndPrepare(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	input api.PrepareInput,
) (CommandResult, error) {
	factsResult, err := m.replaceFactInstructions(ctx, ownerID, state, nextRevision, now, ReplaceFactInstructionsCommand{
		Instructions: input.Instructions,
	})
	if err != nil {
		return CommandResult{}, err
	}
	preparedResult, err := m.prepareRelease(ctx, ownerID, state, nextRevision, now, PrepareReleaseCommand{Input: input})
	if err != nil {
		return CommandResult{}, err
	}
	preparedResult.FactInstructions = factsResult.FactInstructions
	return preparedResult, nil
}

func currentReleaseSnapshot(state *State) (api.ReleaseSnapshot, error) {
	if state.Workflow.Release == nil {
		return api.ReleaseSnapshot{}, fmt.Errorf("%w: current release is required", ErrInvalidTransition)
	}
	current, ok := state.Releases[state.Workflow.Release.ID]
	if !ok || current.Revision != state.Workflow.Release.Revision {
		return api.ReleaseSnapshot{}, fmt.Errorf("%w: current release is unavailable", ErrInvalidTransition)
	}
	return current, nil
}

func (m *Module) setTrackerContext(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command trackerContextPublication,
) (CommandResult, error) {
	if state.Workflow.Release == nil {
		return CommandResult{}, fmt.Errorf("%w: release is required before tracker selection", ErrInvalidTransition)
	}
	catalogID, err := m.newID("catalog")
	if err != nil {
		return CommandResult{}, err
	}
	command.Catalog.ID = api.TrackerCatalogSnapshotID(catalogID)
	command.Catalog.Revision = nextRevision
	command.Catalog.CreatedAt = now
	catalog, err := command.Catalog.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker catalog: %w", err)
	}
	if err := catalog.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker catalog: %w", err)
	}

	runtimeID, err := m.newID("runtime")
	if err != nil {
		return CommandResult{}, err
	}
	command.Runtime.ID = api.TrackerRuntimeSnapshotID(runtimeID)
	command.Runtime.Revision = nextRevision
	command.Runtime.Catalog = api.TrackerCatalogSnapshotRef{ID: catalog.ID, Revision: catalog.Revision}
	command.Runtime.CreatedAt = now
	runtime, err := command.Runtime.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker runtime: %w", err)
	}
	if err := runtime.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker runtime: %w", err)
	}

	selectionID, err := m.newID("selection")
	if err != nil {
		return CommandResult{}, err
	}
	command.Selection.ID = api.TrackerSelectionID(selectionID)
	command.Selection.WorkflowID = state.Workflow.ID
	command.Selection.Revision = nextRevision
	command.Selection.Catalog = runtime.Catalog
	command.Selection.Runtime = api.TrackerRuntimeSnapshotRef{ID: runtime.ID, Revision: runtime.Revision}
	command.Selection.CreatedAt = now
	selection, err := command.Selection.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker selection: %w", err)
	}
	if err := selection.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow tracker selection: %w", err)
	}

	state.Catalogs[catalog.ID] = catalog
	state.Runtimes[runtime.ID] = runtime
	state.Selections[selection.ID] = selection
	state.TrackerScope = slices.Clone(selection.TrackerIDs)
	state.Workflow.TrackerCatalog = &api.TrackerCatalogSnapshotRef{ID: catalog.ID, Revision: catalog.Revision}
	state.Workflow.TrackerRuntime = &api.TrackerRuntimeSnapshotRef{ID: runtime.ID, Revision: runtime.Revision}
	state.Workflow.Selection = &api.TrackerSelectionRef{ID: selection.ID, Revision: selection.Revision}
	invalidateProjectionAndDownstream(&state.Workflow)
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	state.Workflow.Status = api.WorkflowStatusActive
	return CommandResult{
		Catalog:   &catalog,
		Runtime:   &runtime,
		Selection: &selection,
	}, nil
}

func (m *Module) projectTrackers(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ProjectTrackersCommand,
) (CommandResult, error) {
	questionnaireOnly, err := stageQuestionnaireDuplicateReuse(state, command)
	if err != nil {
		return CommandResult{}, err
	}
	var authorizations map[api.TrackerID]api.WorkflowFingerprint
	if questionnaireOnly && state.Workflow.TrackerProjections != nil {
		authorizations = projectionRuleAuthorizations(state.Projections[state.Workflow.TrackerProjections.ID])
	} else if pending := state.PendingDuplicateReuse; questionnaireOnly && pending != nil && pending.ProjectionContext != nil {
		authorizations = projectionRuleAuthorizations(state.Projections[pending.ProjectionContext.ID])
		for _, trackerID := range pending.InvalidatedTrackers {
			delete(authorizations, trackerID)
		}
	}
	return m.projectTrackersWithRuleAuthorizations(ctx, ownerID, state, nextRevision, now, command, authorizations)
}

func (m *Module) projectTrackersWithRuleAuthorizations(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ProjectTrackersCommand,
	authorizations map[api.TrackerID]api.WorkflowFingerprint,
) (CommandResult, error) {
	instructions, err := retainConfirmedNameProjectionInstructions(state, command.TrackerIDs, command.Instructions)
	if err != nil {
		return CommandResult{}, err
	}
	command.Instructions = instructions
	if state.Workflow.Release == nil {
		return CommandResult{}, fmt.Errorf("%w: release is required before tracker projection", ErrInvalidTransition)
	}
	release, ok := state.Releases[state.Workflow.Release.ID]
	if !ok || release.Revision != state.Workflow.Release.Revision {
		return CommandResult{}, fmt.Errorf("%w: release snapshot is unavailable", ErrInvalidTransition)
	}
	trackerNames := make([]string, len(command.TrackerIDs))
	for index, trackerID := range command.TrackerIDs {
		trackerNames[index] = string(trackerID)
	}
	subject, err := m.preparer.ResolveUploadSubject(ctx, api.UploadSubjectInput{
		Release: api.ReleaseRef{
			SourcePath: release.Release.Source.SourcePath,
			Generation: release.Release.Generation,
		},
		Trackers:             trackerNames,
		QuestionnaireAnswers: cloneTrackerInputAnswers(state.TrackerInputAnswers),
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve tracker projection subject: %w", err)
	}
	if decision := state.ModifiedReleaseDecision; decision != nil &&
		decision.Release == (api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}) {
		subject.ModifiedReleaseDecision = new(decision.Confirmed)
	}
	subject.SuppressImportedScreenshotReferences = screenshotReferenceSuppression(state, command.TrackerIDs, command.Instructions)
	subject.TrackerDuplicateReviewCandidates = questionnaireDuplicateCandidates(state, release, now)
	applyDescriptionHDRQuestionnaireEvidence(&subject, state)
	// Acknowledgement reprojects the same generation; preserve only server-owned
	// title evidence. A new source generation must acquire its own evidence.
	if retainedRef := state.Workflow.TrackerProjections; retainedRef != nil {
		retained := state.Projections[retainedRef.ID]
		if retained.ReleaseRef == (api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}) {
			subject.TrackerTitleSearchEvidence = make(map[string]api.TrackerTitleSearchEvidence)
			for _, projection := range retained.Projections {
				if evidence := projection.TitleSearchEvidence; evidence != nil && evidence.Current(subject.Identity) && evidence.FreshUntil.After(now) {
					subject.TrackerTitleSearchEvidence[string(projection.TrackerID)] = *evidence
				}
			}
		}
	}
	if m.submissionHistory != nil {
		remaining, exclusions, filterErr := m.submissionHistory.FilterConfirmedSubmissions(ctx, subject, command.TrackerIDs)
		if filterErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow filter confirmed submissions: %w", filterErr)
		}
		state.Workflow.SubmissionExclusions = exclusions
		command.TrackerIDs = remaining
		if len(remaining) == 0 && len(exclusions) > 0 {
			invalidateTrackerAndDownstream(&state.Workflow)
			state.Workflow.Status = api.WorkflowStatusCompleted
			state.Workflow.RequiredActions, state.Workflow.Failures = nil, nil
			return CommandResult{}, nil
		}
	}
	if m.trackerProjector == nil {
		return CommandResult{}, fmt.Errorf("%w: tracker projection builder is unavailable", ErrInvalidTransition)
	}
	catalog, runtime, selection, projections, err := m.trackerProjector.Build(
		ctx,
		release,
		subject,
		command.TrackerIDs,
		command.Instructions,
		authorizations,
		command.ExecutionMode,
	)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build tracker projections: %w", err)
	}
	contextResult, err := m.setTrackerContext(ctx, ownerID, state, nextRevision, now, trackerContextPublication{
		Catalog:   catalog,
		Runtime:   runtime,
		Selection: selection,
	})
	if err != nil {
		return CommandResult{}, err
	}
	instructionID, err := m.newID("projection_instructions")
	if err != nil {
		return CommandResult{}, err
	}
	instructionSnapshot := api.TrackerProjectionInstructionSnapshot{
		ID:           api.TrackerProjectionInstructionSnapshotID(instructionID),
		WorkflowID:   state.Workflow.ID,
		Revision:     nextRevision,
		Instructions: command.Instructions,
		CreatedAt:    now,
	}
	instructionSnapshot, err = instructionSnapshot.WithFingerprint()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow projection instructions: %w", err)
	}
	if err := instructionSnapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow projection instructions: %w", err)
	}
	state.ProjectionInstructions[instructionSnapshot.ID] = instructionSnapshot
	state.Workflow.ProjectionInstructions = &api.TrackerProjectionInstructionSnapshotRef{
		ID:       instructionSnapshot.ID,
		Revision: instructionSnapshot.Revision,
	}
	projections.Instructions = state.Workflow.ProjectionInstructions
	projectionResult, err := m.publishProjections(ctx, ownerID, state, nextRevision, now, projectionSetPublication{Snapshot: projections})
	if err != nil {
		return CommandResult{}, err
	}
	return CommandResult{
		Catalog:                contextResult.Catalog,
		Runtime:                contextResult.Runtime,
		Selection:              contextResult.Selection,
		ProjectionInstructions: &instructionSnapshot,
		Projections:            projectionResult.Projections,
	}, nil
}

func validateConfirmedNameProjectionInstructions(
	state *State,
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
) error {
	for trackerID, instruction := range instructions {
		if instruction.ConfirmedNameFingerprint == "" {
			continue
		}
		if state.Workflow.ProjectionInstructions == nil {
			return fmt.Errorf("%w: confirmed tracker name authority is server-owned", ErrInvalidTransition)
		}
		snapshot, ok := state.ProjectionInstructions[state.Workflow.ProjectionInstructions.ID]
		if !ok || snapshot.Revision != state.Workflow.ProjectionInstructions.Revision {
			return fmt.Errorf("%w: retained tracker name authority is unavailable", ErrInvalidTransition)
		}
		retained := snapshot.Instructions[api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))]
		if retained.ConfirmedNameFingerprint != instruction.ConfirmedNameFingerprint {
			return fmt.Errorf("%w: confirmed tracker name authority is server-owned", ErrInvalidTransition)
		}
	}
	return nil
}

func retainConfirmedNameProjectionInstructions(
	state *State,
	trackerIDs []api.TrackerID,
	instructions map[api.TrackerID]api.TrackerProjectionInstructions,
) (map[api.TrackerID]api.TrackerProjectionInstructions, error) {
	if err := validateConfirmedNameProjectionInstructions(state, instructions); err != nil {
		return nil, err
	}
	if state.Workflow.ProjectionInstructions == nil {
		return instructions, nil
	}
	snapshot, ok := state.ProjectionInstructions[state.Workflow.ProjectionInstructions.ID]
	if !ok || snapshot.Revision != state.Workflow.ProjectionInstructions.Revision {
		return nil, fmt.Errorf("%w: retained tracker name authority is unavailable", ErrInvalidTransition)
	}
	retained := maps.Clone(instructions)
	if retained == nil {
		retained = make(map[api.TrackerID]api.TrackerProjectionInstructions, len(trackerIDs))
	}
	for _, trackerID := range trackerIDs {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		previous := snapshot.Instructions[trackerID]
		if previous.ConfirmedNameFingerprint == "" {
			continue
		}
		current := retained[trackerID]
		if current.UploadReleaseName.Present || current.ConfirmedNameFingerprint != "" {
			continue
		}
		current.ConfirmedNameFingerprint = previous.ConfirmedNameFingerprint
		retained[trackerID] = current
	}
	return retained, nil
}

func (m *Module) publishProjections(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command projectionSetPublication,
) (CommandResult, error) {
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerCatalog == nil || workflow.TrackerRuntime == nil || workflow.Selection == nil {
		return CommandResult{}, fmt.Errorf("%w: tracker projection dependencies are incomplete", ErrInvalidTransition)
	}
	id, err := m.newID("projections")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := command.Snapshot
	snapshot.ID = api.TrackerReleaseProjectionSetID(id)
	snapshot.WorkflowID = workflow.ID
	snapshot.Revision = nextRevision
	snapshot.Release = *workflow.Release
	release := state.Releases[workflow.Release.ID]
	snapshot.ReleaseRef = api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}
	snapshot.Catalog = *workflow.TrackerCatalog
	snapshot.Runtime = *workflow.TrackerRuntime
	snapshot.Selection = *workflow.Selection
	snapshot.CreatedAt = now
	if err := m.stampProjectionActions(&snapshot, nextRevision, now); err != nil {
		return CommandResult{}, err
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish projections: %w", err)
	}
	state.Projections[snapshot.ID] = snapshot
	state.Workflow.TrackerProjections = &api.TrackerReleaseProjectionSetRef{ID: snapshot.ID, Revision: snapshot.Revision}
	invalidatePreflightAndDownstream(&state.Workflow)
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	setWorkflowStageStatus(&state.Workflow, snapshot.Status, snapshot.RequiredActions, snapshot.Failures)
	return CommandResult{Projections: &snapshot}, nil
}

func (m *Module) preflightTrackers(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command PreflightTrackersCommand,
) (CommandResult, error) {
	if m.trackerPreflight == nil {
		return CommandResult{}, fmt.Errorf("%w: tracker preflight builder is unavailable", ErrInvalidTransition)
	}
	workflow := state.Workflow
	if workflow.TrackerCatalog == nil || workflow.TrackerRuntime == nil || workflow.TrackerProjections == nil {
		return CommandResult{}, fmt.Errorf("%w: tracker projection dependencies are incomplete", ErrInvalidTransition)
	}
	catalog, catalogOK := state.Catalogs[workflow.TrackerCatalog.ID]
	runtime, runtimeOK := state.Runtimes[workflow.TrackerRuntime.ID]
	initial, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	if !catalogOK || !runtimeOK || !projectionsOK || catalog.Revision != workflow.TrackerCatalog.Revision ||
		runtime.Revision != workflow.TrackerRuntime.Revision || initial.Revision != workflow.TrackerProjections.Revision {
		return CommandResult{}, fmt.Errorf("%w: tracker preflight dependencies are unavailable", ErrInvalidTransition)
	}
	trackerIDs := make([]string, len(initial.Projections))
	for index, projection := range initial.Projections {
		trackerIDs[index] = string(projection.TrackerID)
	}
	subject, err := m.preparer.ResolveUploadSubject(ctx, api.UploadSubjectInput{
		Release:              initial.ReleaseRef,
		Trackers:             trackerIDs,
		QuestionnaireAnswers: cloneTrackerInputAnswers(state.TrackerInputAnswers),
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve tracker preflight subject: %w", err)
	}
	if api.NormalizeWorkflowExecutionMode(command.ExecutionMode) != api.NormalizeWorkflowExecutionMode(initial.ExecutionMode) {
		return CommandResult{}, fmt.Errorf("%w: tracker preflight execution mode does not match projections", ErrInvalidTransition)
	}
	subject.SuppressImportedScreenshotReferences = currentScreenshotReferenceSuppression(state)
	assessment, finalized, err := m.trackerPreflight.Build(ctx, subject, catalog, runtime, initial, now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build tracker preflight: %w", err)
	}
	if err := validatePreflightBuild(initial, assessment, finalized); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build tracker preflight: %w", err)
	}
	if err := mergePreflightActions(&assessment, finalized); err != nil {
		return CommandResult{}, err
	}
	applyPreflightInteractionPolicy(command.Interaction, &assessment, finalized)
	if command.InputFingerprint != "" {
		assessment.InputFingerprint = command.InputFingerprint
	}
	preflightID, err := m.newID("preflight")
	if err != nil {
		return CommandResult{}, err
	}
	assessment.ID = api.TrackerPreflightAssessmentID(preflightID)
	assessment.WorkflowID = workflow.ID
	assessment.Revision = nextRevision
	assessment.ProjectionSet = *workflow.TrackerProjections
	assessment.Runtime = *workflow.TrackerRuntime
	assessment.ExecutionMode = api.NormalizeWorkflowExecutionMode(command.ExecutionMode)
	assessment.CreatedAt = now
	if err := m.stampPreflightActions(&assessment, nextRevision, now); err != nil {
		return CommandResult{}, err
	}
	// Both published views must carry the same action authority. Builders return
	// detached action slices, and preflight may introduce new tracker questions.
	actionsByTracker := make(map[api.TrackerID][]api.RequiredAction, len(assessment.Results))
	for _, result := range assessment.Results {
		actionsByTracker[result.TrackerID] = result.RequiredActions
	}
	for index := range finalized {
		finalized[index].RequiredActions = slices.Clone(actionsByTracker[finalized[index].TrackerID])
	}
	assessment.Status = preflightStageStatus(assessment.Results)
	if err := assessment.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow finalize tracker preflight: %w", err)
	}

	projectionID, err := m.newID("projections")
	if err != nil {
		return CommandResult{}, err
	}
	finalSet := initial
	finalSet.ID = api.TrackerReleaseProjectionSetID(projectionID)
	finalSet.Revision = nextRevision
	finalSet.Preflight = &api.TrackerPreflightAssessmentRef{ID: assessment.ID, Revision: assessment.Revision}
	finalSet.Projections = finalized
	finalSet.RequiredActions = collectPreflightActions(assessment.Results)
	finalSet.Failures = collectPreflightFailures(assessment.Results)
	finalSet.Status = finalizedProjectionStatus(finalized, finalSet.RequiredActions, finalSet.Failures)
	finalSet.CreatedAt = now
	if err := finalSet.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow finalize tracker projections: %w", err)
	}
	state.Preflights[assessment.ID] = assessment
	state.Projections[finalSet.ID] = finalSet
	state.Workflow.TrackerPreflight = finalSet.Preflight
	state.Workflow.TrackerProjections = &api.TrackerReleaseProjectionSetRef{ID: finalSet.ID, Revision: finalSet.Revision}
	invalidateDupeAndDownstream(&state.Workflow)
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	setWorkflowStageStatus(&state.Workflow, finalSet.Status, finalSet.RequiredActions, finalSet.Failures)
	reused, err := m.rebindQuestionnaireDupes(ctx, ownerID, state, nextRevision, now, command, finalSet, assessment)
	if err != nil {
		return CommandResult{}, err
	}
	return CommandResult{
		Preflight:   &assessment,
		Projections: &finalSet,
		Dupes:       reused,
	}, nil
}

// mergePreflightActions retains finalized projection prerequisites omitted from
// the assessment, while giving its live result precedence for shared identities.
// New actions are deduplicated before the workflow assigns their IDs.
func mergePreflightActions(assessment *api.TrackerPreflightAssessment, finalized []api.TrackerReleaseProjection) error {
	projectionActions := make(map[api.TrackerID][]api.RequiredAction, len(finalized))
	for _, projection := range finalized {
		projectionActions[projection.TrackerID] = projection.RequiredActions
	}
	for index := range assessment.Results {
		result := &assessment.Results[index]
		seen := make(map[string]struct{})
		actions := make([]api.RequiredAction, 0, len(result.RequiredActions)+len(projectionActions[result.TrackerID]))
		for _, action := range slices.Concat(result.RequiredActions, projectionActions[result.TrackerID]) {
			if !isModifiedReleaseAction(action) {
				action.TrackerID = result.TrackerID
			}
			key := "id:" + string(action.ID)
			if action.ID == "" {
				fingerprint, err := api.CanonicalWorkflowFingerprint(action)
				if err != nil {
					return fmt.Errorf("release workflow fingerprint preflight action: %w", err)
				}
				key = "new:" + string(fingerprint)
			}
			if _, exists := seen[key]; exists {
				continue
			}
			seen[key] = struct{}{}
			actions = append(actions, action)
		}
		result.RequiredActions = actions
	}
	return nil
}

func applyPreflightInteractionPolicy(
	interaction api.InteractionMode,
	assessment *api.TrackerPreflightAssessment,
	finalized []api.TrackerReleaseProjection,
) {
	if interaction != api.InteractionModeUnattended || assessment == nil {
		return
	}
	projectionIndexes := make(map[api.TrackerID]int, len(finalized))
	for index := range finalized {
		projectionIndexes[finalized[index].TrackerID] = index
	}
	for index := range assessment.Results {
		result := &assessment.Results[index]
		if !hasPendingRequiredAction(result.RequiredActions) {
			continue
		}
		projectionIndex, ok := projectionIndexes[result.TrackerID]
		if len(result.Failures) == 0 {
			message := "Tracker requires manual input and was skipped in unattended mode."
			if ok && slices.ContainsFunc(result.RequiredActions, func(action api.RequiredAction) bool {
				return action.Kind == api.RequiredActionAuthorizeRules
			}) {
				var reasons []string
				for _, decision := range finalized[projectionIndex].PolicyDecisions {
					if decision.Blocking && decision.Decision == "authorization_required" {
						if reason := strings.TrimSpace(logging.SanitizeMessage(decision.Message)); reason != "" {
							reasons = append(reasons, reason)
						}
					}
				}
				if len(reasons) > 0 {
					message += " " + strings.Join(reasons, "; ")
				}
			}
			result.Failures = []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureMissingPrerequisite,
					Operation: api.OperationKindDuplicateCheck,
					Message:   message,
					Recovery:  api.OperationRecoveryCompletePrerequisite,
				},
				TrackerID: result.TrackerID,
			}}
		}
		result.RequiredActions = nil
		result.State = api.TrackerPreflightStateFailed
		if !ok {
			continue
		}
		projection := &finalized[projectionIndex]
		projection.RequiredActions = nil
		if len(projection.Failures) == 0 {
			projection.Failures = append([]api.WorkflowFailure(nil), result.Failures...)
		}
		appendPreflightFailureDecision(projection, result.Failures)
		projection.Readiness = api.ReadinessStatusIneligible
		projection.DupeReady = false
		projection.UploadReady = false
	}
}

func appendPreflightFailureDecision(projection *api.TrackerReleaseProjection, failures []api.WorkflowFailure) {
	if projection == nil {
		return
	}
	for _, failure := range failures {
		code := strings.TrimSpace(string(failure.Failure.Code))
		reason := strings.TrimSpace(failure.Failure.Message)
		if code == "" || reason == "" {
			continue
		}
		if slices.ContainsFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
			return strings.EqualFold(strings.TrimSpace(decision.Code), code)
		}) {
			return
		}
		projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
			Code:     code,
			Decision: "ineligible",
			Blocking: true,
			Message:  reason,
		})
		return
	}
}

func validatePreflightBuild(
	initial api.TrackerReleaseProjectionSet,
	assessment api.TrackerPreflightAssessment,
	finalized []api.TrackerReleaseProjection,
) error {
	if api.NormalizeWorkflowExecutionMode(assessment.ExecutionMode) != api.NormalizeWorkflowExecutionMode(initial.ExecutionMode) {
		return errors.New("preflight execution mode does not match projections")
	}
	if len(initial.Projections) == 0 || len(assessment.Results) != len(initial.Projections) || len(finalized) != len(initial.Projections) {
		return errors.New("preflight must return one result and finalized projection per selected tracker")
	}
	results := make(map[api.TrackerID]api.TrackerPreflightResult, len(assessment.Results))
	finalByTracker := make(map[api.TrackerID]api.TrackerReleaseProjection, len(finalized))
	for _, result := range assessment.Results {
		results[result.TrackerID] = result
	}
	for _, projection := range finalized {
		finalByTracker[projection.TrackerID] = projection
	}
	for _, projection := range initial.Projections {
		result, resultOK := results[projection.TrackerID]
		finalProjection, finalOK := finalByTracker[projection.TrackerID]
		if !resultOK || !finalOK {
			return fmt.Errorf("preflight omitted tracker %s", projection.TrackerID)
		}
		fingerprint, err := api.CanonicalWorkflowFingerprint(projection)
		if err != nil {
			return fmt.Errorf("fingerprint initial projection %s: %w", projection.TrackerID, err)
		}
		if result.ConfigFingerprint != projection.ConfigFingerprint || result.ProjectionFingerprint != fingerprint {
			return fmt.Errorf("preflight fingerprint mismatch for tracker %s", projection.TrackerID)
		}
		if finalProjection.InputFingerprint != projection.InputFingerprint ||
			finalProjection.CatalogFingerprint != projection.CatalogFingerprint ||
			finalProjection.ConfigFingerprint != projection.ConfigFingerprint {
			return fmt.Errorf("finalized projection dependency mismatch for tracker %s", projection.TrackerID)
		}
	}
	return nil
}

func (m *Module) stampProjectionActions(
	snapshot *api.TrackerReleaseProjectionSet,
	revision api.WorkflowRevision,
	now time.Time,
) error {
	actions := make([]api.RequiredAction, 0)
	var shared *api.RequiredAction
	for projectionIndex := range snapshot.Projections {
		projection := &snapshot.Projections[projectionIndex]
		for actionIndex := range projection.RequiredActions {
			action := &projection.RequiredActions[actionIndex]
			global := isModifiedReleaseAction(*action)
			if global && shared != nil {
				*action = *shared
				continue
			}
			if action.ID == "" {
				id, err := m.newID("action")
				if err != nil {
					return err
				}
				action.ID = api.RequiredActionID(id)
			}
			if action.Status != api.RequiredActionStatusResolved {
				action.Status = api.RequiredActionStatusPending
			}
			action.WorkflowRevision = revision
			if !global {
				action.TrackerID = projection.TrackerID
			}
			action.CreatedAt = now
			actions = append(actions, *action)
			if global {
				sharedAction := *action
				shared = &sharedAction
			}
		}
	}
	snapshot.RequiredActions = actions
	return nil
}

func (m *Module) stampPreflightActions(
	assessment *api.TrackerPreflightAssessment,
	revision api.WorkflowRevision,
	now time.Time,
) error {
	var shared *api.RequiredAction
	for resultIndex := range assessment.Results {
		result := &assessment.Results[resultIndex]
		for actionIndex := range result.RequiredActions {
			action := &result.RequiredActions[actionIndex]
			global := isModifiedReleaseAction(*action)
			if global && shared != nil {
				*action = *shared
				continue
			}
			if action.ID == "" {
				id, err := m.newID("action")
				if err != nil {
					return err
				}
				action.ID = api.RequiredActionID(id)
			}
			if action.Status != api.RequiredActionStatusResolved {
				action.Status = api.RequiredActionStatusPending
			}
			action.WorkflowRevision = revision
			if !isModifiedReleaseAction(*action) {
				action.TrackerID = result.TrackerID
			}
			action.CreatedAt = now
			if global {
				action.ExpiresAt = nil
				sharedAction := *action
				shared = &sharedAction
			} else if action.ExpiresAt == nil {
				expiresAt := result.FreshUntil
				action.ExpiresAt = &expiresAt
			}
		}
	}
	return nil
}

func preflightStageStatus(results []api.TrackerPreflightResult) api.StageStatus {
	readyCount := 0
	hasRecoverable := false
	for _, result := range results {
		switch result.State {
		case api.TrackerPreflightStateReady:
			readyCount++
		case api.TrackerPreflightStateFailed:
		case api.TrackerPreflightStateActionRequired, api.TrackerPreflightStateRetryable, api.TrackerPreflightStateExpired:
			hasRecoverable = true
		default:
			return api.StageStatusFailed
		}
	}
	if readyCount > 0 {
		return api.StageStatusReady
	}
	if hasRecoverable {
		return api.StageStatusBlocked
	}
	return api.StageStatusFailed
}

func collectPreflightActions(results []api.TrackerPreflightResult) []api.RequiredAction {
	var actions []api.RequiredAction
	for _, result := range results {
		for _, action := range result.RequiredActions {
			if !slices.ContainsFunc(actions, func(existing api.RequiredAction) bool { return existing.ID == action.ID }) {
				actions = append(actions, action)
			}
		}
	}
	return actions
}

func collectPreflightFailures(results []api.TrackerPreflightResult) []api.WorkflowFailure {
	var failures []api.WorkflowFailure
	for _, result := range results {
		failures = append(failures, result.Failures...)
	}
	return failures
}

func finalizedProjectionStatus(
	projections []api.TrackerReleaseProjection,
	actions []api.RequiredAction,
	failures []api.WorkflowFailure,
) api.StageStatus {
	readyCount := 0
	for _, projection := range projections {
		if projection.DupeReady && projection.Readiness == api.ReadinessStatusReady {
			readyCount++
		}
	}
	if readyCount > 0 {
		return api.StageStatusReady
	}
	if hasPendingRequiredAction(actions) {
		return api.StageStatusBlocked
	}
	_ = failures
	return api.StageStatusFailed
}

func (m *Module) checkDuplicates(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command CheckDuplicatesCommand,
) (CommandResult, error) {
	if m.dupeBuilder == nil {
		return CommandResult{}, fmt.Errorf("%w: duplicate assessment builder is unavailable", ErrInvalidTransition)
	}
	workflow := state.Workflow
	if workflow.TrackerProjections == nil || workflow.TrackerPreflight == nil {
		return CommandResult{}, fmt.Errorf("%w: finalized tracker projections and preflight are required", ErrInvalidTransition)
	}
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	preflight, preflightOK := state.Preflights[workflow.TrackerPreflight.ID]
	if !projectionsOK || !preflightOK || projections.Preflight == nil || *projections.Preflight != *workflow.TrackerPreflight ||
		((projections.Status != api.StageStatusReady || preflight.Status != api.StageStatusReady) && !diagnosticProjectionsReady(projections)) || !preflight.ExpiresAt.After(now) {
		return CommandResult{}, fmt.Errorf("%w: duplicate assessment dependencies are stale or not ready", ErrInvalidTransition)
	}
	trackerIDs := make([]string, len(projections.Projections))
	for index, projection := range projections.Projections {
		trackerIDs[index] = string(projection.TrackerID)
	}
	subject, err := m.preparer.ResolveDuplicateSubject(ctx, api.DuplicateCheckInput{
		Release:  projections.ReleaseRef,
		Trackers: trackerIDs,
		Skip:     command.SkipRemote,
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve duplicate subject: %w", err)
	}
	reuse, err := m.pendingDuplicateReuse(ownerID, state, projections, command, now)
	if err != nil {
		return CommandResult{}, err
	}
	var snapshot api.DupeAssessment
	var privateEvidence any
	if incremental, ok := m.dupeBuilder.(IncrementalDupeAssessmentBuilder); ok && reuse != nil {
		snapshot, privateEvidence, err = incremental.BuildWithReuse(ctx, subject, projections, preflight, now, command.SkipRemote, *reuse)
	} else {
		snapshot, privateEvidence, err = m.dupeBuilder.Build(ctx, subject, projections, preflight, now, command.SkipRemote)
	}
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build duplicate assessment: %w", err)
	}
	snapshot, err = m.projectDuplicateQuestionnaires(ctx, state, projections, snapshot)
	if err != nil {
		return CommandResult{}, err
	}
	return m.publishBuiltDupes(ownerID, state, nextRevision, now, projections, snapshot, privateEvidence, command.CheckOrdinal, command.SkipRemote)
}

func (m *Module) publishBuiltDupes(
	ownerID string, state *State, nextRevision api.WorkflowRevision, now time.Time,
	projections api.TrackerReleaseProjectionSet, snapshot api.DupeAssessment, privateEvidence any, checkOrdinal uint8, skipRemote bool,
) (CommandResult, error) {
	if err := validateDupeBuild(projections, snapshot); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build duplicate assessment: %w", err)
	}
	snapshot.CheckOrdinal = normalizedDuplicateCheckOrdinal(checkOrdinal)
	snapshot.SkipRemote = skipRemote
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		BuilderFingerprint api.WorkflowFingerprint
		CheckOrdinal       uint8
		SkipRemote         bool
	}{
		BuilderFingerprint: snapshot.InputFingerprint,
		CheckOrdinal:       snapshot.CheckOrdinal,
		SkipRemote:         skipRemote,
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint duplicate assessment ordinal: %w", err)
	}
	snapshot.InputFingerprint = fingerprint
	if err := m.stampDupeActions(&snapshot, nextRevision, now); err != nil {
		return CommandResult{}, err
	}
	snapshot.Status = dupeStageStatus(snapshot.Results)
	result, err := m.publishDupes(state, nextRevision, now, dupeAssessmentPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if privateEvidence != nil && result.Dupes != nil {
		if err := m.private.Put(
			ownerID,
			state.Workflow.ID,
			dupePrivateResourceID(result.Dupes.ID),
			privateEvidence,
			result.Dupes.ExpiresAt,
		); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow retain duplicate evidence: %w", err)
		}
	}
	state.PendingDuplicateReuse = nil
	return result, nil
}

func (m *Module) decideDuplicates(
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command DecideDuplicatesCommand,
) (CommandResult, error) {
	if state.Workflow.Dupes == nil {
		return CommandResult{}, fmt.Errorf("%w: duplicate assessment is required", ErrInvalidTransition)
	}
	current, ok := state.Dupes[state.Workflow.Dupes.ID]
	if !ok || current.Revision != state.Workflow.Dupes.Revision || !current.ExpiresAt.After(now) {
		return CommandResult{}, fmt.Errorf("%w: duplicate assessment is stale or unavailable", ErrInvalidTransition)
	}
	privateEvidence, privateErr := m.private.Get(
		ownerID,
		state.Workflow.ID,
		dupePrivateResourceID(current.ID),
		now,
	)
	if privateErr != nil && !errors.Is(privateErr, ErrPrivateResourceUnavailable) {
		return CommandResult{}, fmt.Errorf("release workflow load duplicate evidence: %w", privateErr)
	}
	snapshot, err := current.Clone()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow clone duplicate assessment: %w", err)
	}
	seen := make(map[api.TrackerID]struct{}, len(snapshot.Results))
	for index := range snapshot.Results {
		result := &snapshot.Results[index]
		seen[result.TrackerID] = struct{}{}
		decision, requested := command.Decisions[result.TrackerID]
		if !requested {
			if result.Decision == api.DupeDecisionPending {
				for actionIndex := range result.RequiredActions {
					result.RequiredActions[actionIndex].ID = ""
				}
			}
			continue
		}
		if (result.Decision != api.DupeDecisionPending && result.Decision != api.DupeDecisionAccepted &&
			result.Decision != api.DupeDecisionIgnored) ||
			(decision != api.DupeDecisionAccepted && decision != api.DupeDecisionIgnored) {
			return CommandResult{}, fmt.Errorf("%w: invalid duplicate decision for tracker %s", ErrInvalidTransition, result.TrackerID)
		}
		if decision == api.DupeDecisionIgnored && strictDupeResult(*result) {
			return CommandResult{}, fmt.Errorf("%w: tracker %s is already in client and cannot be overridden", ErrInvalidTransition, result.TrackerID)
		}
		confirmed := command.StaffTokenConfirmations[result.TrackerID] == current.ID
		if decision == api.DupeDecisionIgnored && result.RequiresStaffToken && !confirmed &&
			!workflowDebugMode(state) {
			return CommandResult{}, fmt.Errorf(
				"%w: tracker %s requires confirmation of an appropriate staff-issued token",
				ErrInvalidTransition,
				result.TrackerID,
			)
		}
		result.StaffTokenConfirmed = decision == api.DupeDecisionIgnored && result.RequiresStaffToken && confirmed
		result.Decision = decision
		result.Status = api.StageStatusCompleted
		result.RequiredActions = nil
	}
	for trackerID := range command.Decisions {
		if _, ok := seen[trackerID]; !ok {
			return CommandResult{}, fmt.Errorf("%w: duplicate decision tracker %s is absent", ErrInvalidTransition, trackerID)
		}
	}
	if err := m.stampDupeActions(&snapshot, nextRevision, now); err != nil {
		return CommandResult{}, err
	}
	snapshot.Status = dupeStageStatus(snapshot.Results)
	result, err := m.publishDupes(state, nextRevision, now, dupeAssessmentPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if privateErr == nil && result.Dupes != nil {
		if err := m.private.Put(
			ownerID,
			state.Workflow.ID,
			dupePrivateResourceID(result.Dupes.ID),
			privateEvidence,
			result.Dupes.ExpiresAt,
		); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow retain decided duplicate evidence: %w", err)
		}
	}
	return result, nil
}

func (m *Module) approveTrackers(
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ApproveTrackersCommand,
) (CommandResult, error) {
	if normalizeTrackerDecisionMode(state.TrackerDecisionMode) != TrackerDecisionModePostDupeGate {
		return CommandResult{}, fmt.Errorf("%w: tracker approval is unavailable for this workflow", ErrInvalidTransition)
	}
	action, actionFingerprint, err := projectedTrackerApprovalAction(state, now)
	if err != nil {
		return CommandResult{}, err
	}
	eligible, dupes, candidateIDs, err := trackerApprovalCandidates(state, now)
	if err != nil {
		return CommandResult{}, err
	}
	if action == nil || command.Approval.ActionID != action.ID ||
		state.Workflow.Dupes == nil || command.Approval.Dupes != *state.Workflow.Dupes ||
		command.Approval.InputFingerprint != dupes.InputFingerprint {
		return CommandResult{}, fmt.Errorf("%w: tracker approval action is stale", ErrRevisionConflict)
	}
	requested := make(map[api.TrackerID]struct{}, len(command.Approval.TrackerIDs))
	for _, trackerID := range command.Approval.TrackerIDs {
		trackerID = normalizeDownstreamTrackerID(trackerID)
		if trackerID == "" {
			return CommandResult{}, fmt.Errorf("%w: tracker approval ID is required", ErrInvalidTransition)
		}
		if _, duplicate := requested[trackerID]; duplicate {
			return CommandResult{}, fmt.Errorf("%w: tracker approval contains duplicate tracker %s", ErrInvalidTransition, trackerID)
		}
		if !slices.Contains(candidateIDs, trackerID) {
			return CommandResult{}, fmt.Errorf("%w: tracker %s is not an approval candidate", ErrInvalidTransition, trackerID)
		}
		requested[trackerID] = struct{}{}
	}
	if len(requested) == 0 {
		return CommandResult{}, fmt.Errorf("%w: tracker approval requires at least one tracker", ErrInvalidTransition)
	}
	approvedIDs := make([]api.TrackerID, 0, len(requested))
	for _, projection := range eligible.Projections {
		if _, approved := requested[projection.TrackerID]; approved {
			approvedIDs = append(approvedIDs, projection.TrackerID)
		}
	}
	id, err := m.newID("tracker_approval")
	if err != nil {
		return CommandResult{}, err
	}
	approvalFingerprint, err := trackerApprovalFingerprint(actionFingerprint, candidateIDs, approvedIDs)
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := api.TrackerApprovalSnapshot{
		ID:                  api.TrackerApprovalSnapshotID(id),
		WorkflowID:          state.Workflow.ID,
		Revision:            nextRevision,
		Release:             *state.Workflow.Release,
		Selection:           *state.Workflow.Selection,
		ProjectionSet:       *state.Workflow.TrackerProjections,
		Preflight:           *state.Workflow.TrackerPreflight,
		Dupes:               api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision},
		CandidateTrackerIDs: append([]api.TrackerID(nil), candidateIDs...),
		ApprovedTrackerIDs:  approvedIDs,
		InputFingerprint:    approvalFingerprint,
		CreatedAt:           now,
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow approve trackers: %w", err)
	}
	state.TrackerApprovals[snapshot.ID] = snapshot
	state.Workflow.TrackerApproval = &api.TrackerApprovalSnapshotRef{ID: snapshot.ID, Revision: snapshot.Revision}
	state.Workflow.Media = nil
	state.Workflow.Descriptions = nil
	invalidateUploadPlan(&state.Workflow)
	state.Workflow.RequiredActions = nil
	state.Workflow.Failures = nil
	state.Workflow.Status = api.WorkflowStatusActive
	return CommandResult{TrackerApproval: &snapshot}, nil
}

// strictDupeResult reports in-client evidence regardless of the current decision.
func strictDupeResult(result api.TrackerDupeAssessment) bool {
	return slices.ContainsFunc(result.Matches, func(match api.DupeMatchProjection) bool {
		return strings.EqualFold(strings.TrimSpace(match.Reason), "in_client")
	})
}

// strictDuplicateForTracker reports accepted in-client evidence for one tracker.
func strictDuplicateForTracker(assessment *api.DupeAssessment, trackerID api.TrackerID) bool {
	return trackerID != "" && assessment != nil && slices.ContainsFunc(assessment.Results, func(result api.TrackerDupeAssessment) bool {
		return result.TrackerID == trackerID && result.Decision == api.DupeDecisionAccepted && strictDupeResult(result)
	})
}

func validateDupeBuild(projections api.TrackerReleaseProjectionSet, snapshot api.DupeAssessment) error {
	if len(snapshot.Results) != len(projections.Projections) {
		return errors.New("duplicate assessment must return one result per projection")
	}
	results := make(map[api.TrackerID]api.TrackerDupeAssessment, len(snapshot.Results))
	for _, result := range snapshot.Results {
		results[result.TrackerID] = result
	}
	for _, projection := range projections.Projections {
		result, ok := results[projection.TrackerID]
		if !ok {
			return fmt.Errorf("duplicate assessment omitted tracker %s", projection.TrackerID)
		}
		fingerprint, err := api.CanonicalWorkflowFingerprint(projection)
		if err != nil {
			return fmt.Errorf("fingerprint duplicate projection %s: %w", projection.TrackerID, err)
		}
		criteriaFingerprint, err := api.CanonicalWorkflowFingerprint(result.Criteria)
		if err != nil {
			return fmt.Errorf("fingerprint duplicate criteria %s: %w", projection.TrackerID, err)
		}
		if result.UploadReleaseName != projection.UploadReleaseName || criteriaFingerprint != projection.CriteriaFingerprint ||
			result.ProjectionFingerprint != fingerprint || result.CriteriaFingerprint != projection.CriteriaFingerprint ||
			result.TargetFingerprint != projection.DuplicateTargetFingerprint ||
			result.SearchFingerprint != projection.DuplicateSearchFingerprint ||
			result.PolicyID != projection.DuplicatePolicyID ||
			result.PolicyFingerprint != projection.DuplicatePolicyFingerprint {
			return fmt.Errorf("duplicate assessment lineage mismatch for tracker %s", projection.TrackerID)
		}
	}
	return nil
}

func (m *Module) stampDupeActions(snapshot *api.DupeAssessment, revision api.WorkflowRevision, now time.Time) error {
	for resultIndex := range snapshot.Results {
		result := &snapshot.Results[resultIndex]
		for actionIndex := range result.RequiredActions {
			action := &result.RequiredActions[actionIndex]
			if action.ID == "" {
				id, err := m.newID("action")
				if err != nil {
					return err
				}
				action.ID = api.RequiredActionID(id)
			}
			action.Status = api.RequiredActionStatusPending
			action.WorkflowRevision = revision
			action.TrackerID = result.TrackerID
			action.CreatedAt = now
			if action.ExpiresAt == nil {
				expiresAt := result.FreshUntil
				action.ExpiresAt = &expiresAt
			}
		}
	}
	return nil
}

func dupeStageStatus(results []api.TrackerDupeAssessment) api.StageStatus {
	completedCount := 0
	hasFailure := false
	for _, result := range results {
		if result.Status == api.StageStatusFailed {
			hasFailure = true
		}
		if result.Decision == api.DupeDecisionPending || result.Status == api.StageStatusBlocked {
			return api.StageStatusBlocked
		}
		if result.Status == api.StageStatusCompleted || result.Status == api.StageStatusSkipped {
			completedCount++
		}
	}
	if completedCount > 0 {
		return api.StageStatusCompleted
	}
	if hasFailure {
		return api.StageStatusFailed
	}
	return api.StageStatusCompleted
}

func collectDupeActions(results []api.TrackerDupeAssessment) []api.RequiredAction {
	var actions []api.RequiredAction
	for _, result := range results {
		actions = append(actions, result.RequiredActions...)
	}
	return actions
}

func collectDupeFailures(results []api.TrackerDupeAssessment) []api.WorkflowFailure {
	var failures []api.WorkflowFailure
	for _, result := range results {
		failures = append(failures, result.Failures...)
	}
	return failures
}

func dupePrivateResourceID(id api.DupeAssessmentID) string { return "dupe:" + string(id) }

func (m *Module) publishDupes(
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command dupeAssessmentPublication,
) (CommandResult, error) {
	workflow := state.Workflow
	if workflow.Release == nil || workflow.Selection == nil || workflow.TrackerProjections == nil || workflow.TrackerPreflight == nil {
		return CommandResult{}, fmt.Errorf("%w: duplicate assessment dependencies are incomplete", ErrInvalidTransition)
	}
	preflight, ok := state.Preflights[workflow.TrackerPreflight.ID]
	if !ok || preflight.Revision != workflow.TrackerPreflight.Revision || !preflight.ExpiresAt.After(now) {
		return CommandResult{}, fmt.Errorf("%w: tracker preflight is unavailable, expired, or not ready", ErrInvalidTransition)
	}
	projections, ok := state.Projections[workflow.TrackerProjections.ID]
	if !ok || (projections.Preflight != nil && *projections.Preflight != *workflow.TrackerPreflight) ||
		(preflight.Status != api.StageStatusReady && !diagnosticProjectionsReady(projections)) {
		return CommandResult{}, fmt.Errorf("%w: finalized tracker projections do not match preflight", ErrInvalidTransition)
	}
	id, err := m.newID("dupes")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := command.Snapshot
	snapshot.ID = api.DupeAssessmentID(id)
	snapshot.WorkflowID = workflow.ID
	snapshot.Revision = nextRevision
	snapshot.Release = *workflow.Release
	release := state.Releases[workflow.Release.ID]
	snapshot.ReleaseRef = api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}
	snapshot.Selection = *workflow.Selection
	snapshot.ProjectionSet = *workflow.TrackerProjections
	snapshot.Preflight = workflow.TrackerPreflight
	snapshot.CreatedAt = now
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish dupes: %w", err)
	}
	state.Dupes[snapshot.ID] = snapshot
	state.Workflow.Dupes = &api.DupeAssessmentRef{ID: snapshot.ID, Revision: snapshot.Revision}
	state.Workflow.TrackerApproval = nil
	state.Workflow.Media = nil
	state.Workflow.Descriptions = nil
	invalidateUploadPlan(&state.Workflow)
	actions := append([]api.RequiredAction(nil), projections.RequiredActions...)
	actions = append(actions, collectDupeActions(snapshot.Results)...)
	actions = slices.DeleteFunc(actions, func(action api.RequiredAction) bool {
		return strictDuplicateForTracker(&snapshot, action.TrackerID)
	})
	setWorkflowStageStatus(&state.Workflow, snapshot.Status, actions, collectDupeFailures(snapshot.Results))
	return CommandResult{Dupes: &snapshot}, nil
}

func requireReconciledExternalEffects(workflow api.ReleaseWorkflow) error {
	if slices.ContainsFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionReconcileSubmission && action.Status == api.RequiredActionStatusPending
	}) {
		return fmt.Errorf("%w: reconcile the pending external effect before changing media", ErrInvalidTransition)
	}
	return nil
}

// captureMedia publishes local media for the current authorized tracker set.
// Retained captures clear skip mode so continuation can prepare images again;
// pending external-effect reconciliation prevents capture from replacing its evidence.
func (m *Module) captureMedia(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command CaptureMediaCommand,
) (CommandResult, error) {
	if m.mediaBuilder == nil {
		return CommandResult{}, fmt.Errorf("%w: media artifact builder is unavailable", ErrInvalidTransition)
	}
	if command.Instructions.ScreenshotCount < 0 || command.Instructions.MaxDVDMenuItems < 0 {
		return CommandResult{}, fmt.Errorf("%w: media capture counts cannot be negative", ErrInvalidTransition)
	}
	switch command.Instructions.Purpose {
	case "", api.ScreenshotPurposeFinal, api.ScreenshotPurposeMenu:
	case api.ScreenshotPurposePreview:
		return CommandResult{}, fmt.Errorf("%w: preview images cannot satisfy retained media requirements", ErrInvalidTransition)
	case api.ScreenshotPurposeComparison:
		return CommandResult{}, fmt.Errorf("%w: capture comparisons through the aligned-row comparison workflow", ErrInvalidTransition)
	case api.ScreenshotPurposeAudioAnalysis, api.ScreenshotPurposeHDRAnalysis:
		return CommandResult{}, fmt.Errorf("%w: analysis images cannot satisfy retained media requirements", ErrInvalidTransition)
	default:
		return CommandResult{}, fmt.Errorf("%w: invalid media capture purpose", ErrInvalidTransition)
	}
	workflow := state.Workflow
	if err := requireReconciledExternalEffects(workflow); err != nil {
		return CommandResult{}, err
	}
	if workflow.Release == nil || workflow.TrackerProjections == nil || workflow.Dupes == nil {
		return CommandResult{}, fmt.Errorf("%w: media dependencies are incomplete", ErrInvalidTransition)
	}
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[workflow.Dupes.ID]
	if !projectionsOK || !dupesOK || projections.Revision != workflow.TrackerProjections.Revision ||
		dupes.Revision != workflow.Dupes.Revision || !dupes.ExpiresAt.After(now) || !dupesAllowContinuation(&projections, &dupes) {
		return CommandResult{}, fmt.Errorf("%w: media dependencies are stale or unresolved", ErrInvalidTransition)
	}
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageMedia, now)
	if err != nil {
		return CommandResult{}, err
	}
	eligibleProjections := targets.Projections()
	var priorMedia *api.MediaArtifactSet
	var priorPrivate any
	if workflow.Media != nil {
		media, ok := state.Media[workflow.Media.ID]
		if !ok || media.Revision != workflow.Media.Revision {
			return CommandResult{}, fmt.Errorf("%w: retained media is stale", ErrInvalidTransition)
		}
		priorMedia = &media
		priorPrivate, err = m.private.Get(ownerID, workflow.ID, mediaPrivateResourceID(media.ID), now)
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow load retained media for capture: %w", err)
		}
	}
	var snapshot api.MediaArtifactSet
	var privateArtifacts any
	if priorMedia == nil && state.ComparisonMedia != nil {
		var retained RetainedMediaResource
		priorMedia, retained, err = m.retainedComparisons(ctx, ownerID, state, projections.ReleaseRef, eligibleProjections, now)
		if err != nil {
			return CommandResult{}, err
		}
		priorPrivate = retained
	}
	if priorMedia == nil {
		if restorer, ok := m.mediaBuilder.(CompatibleMediaRestorer); ok {
			restored, retained, restoreErr := restorer.RestoreCompatible(ctx, projections.ReleaseRef, eligibleProjections, nil, nil, now)
			if restoreErr != nil {
				return CommandResult{}, fmt.Errorf("release workflow restore compatible media: %w", restoreErr)
			}
			if len(restored.Artifacts) > 0 {
				// Saved media from another workflow has unknown selection provenance.
				restored.AutomaticScreenshotSelection = false
				priorMedia, priorPrivate = &restored, retained
			}
		}
	}
	if incremental, ok := m.mediaBuilder.(IncrementalMediaArtifactBuilder); ok {
		var retained RetainedMediaResource
		snapshot, retained, err = incremental.BuildIncremental(
			ctx,
			projections.ReleaseRef,
			eligibleProjections,
			command.Instructions,
			priorMedia,
			priorPrivate,
			now,
		)
		privateArtifacts = retained
	} else {
		snapshot, privateArtifacts, err = m.mediaBuilder.Build(ctx, projections.ReleaseRef, eligibleProjections, command.Instructions, now)
	}
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build media artifacts: %w", err)
	}
	requirementsFingerprint, err := mediaRequirementsFingerprint(eligibleProjections.Projections)
	if err != nil {
		return CommandResult{}, err
	}
	snapshot.AutomaticScreenshotSelection = automaticScreenshotSelection(command.Instructions, priorMedia)
	// Stale prep flags from priorMedia would skip UploadMediaImages / MediaSelection.
	// Fresh builds keep any ImageRequirementsPrepared set by the builder.
	if priorMedia != nil {
		if snapshot.ImageHostUploadSkipped || snapshot.RequirementsFingerprint != requirementsFingerprint {
			snapshot.ImageRequirementsPrepared = false
		}
		snapshot.ImageHostUploadSkipped = false
	}
	if snapshot.RequirementsFingerprint != requirementsFingerprint {
		return CommandResult{}, errors.New("release workflow build media artifacts: requirements fingerprint mismatch")
	}
	if len(snapshot.Failures) == 0 {
		refreshMutatedMediaStatus(&snapshot, eligibleProjections.Projections, projections.Projections)
	}
	snapshot.TrackerApproval = targets.TrackerApproval()
	result, err := m.publishMedia(ownerID, state, nextRevision, now, mediaArtifactsPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if privateArtifacts != nil && result.Media != nil {
		if err := m.private.Put(
			ownerID,
			workflow.ID,
			mediaPrivateResourceID(result.Media.ID),
			privateArtifacts,
			now.Add(24*time.Hour),
		); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow retain media artifacts: %w", err)
		}
	}
	return result, nil
}

func (m *Module) analyzeAudio(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command AnalyzeAudioCommand,
) (CommandResult, error) {
	if m.audioAnalysisBuilder == nil {
		return CommandResult{}, fmt.Errorf("%w: audio analysis builder is unavailable", ErrInvalidTransition)
	}
	release, err := currentReleaseSnapshot(state)
	if err != nil {
		return CommandResult{}, err
	}
	releaseRef := api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}
	normalized, err := command.Instructions.Normalize()
	if err != nil {
		return CommandResult{}, fmt.Errorf("%w: %w", ErrInvalidTransition, err)
	}
	if normalized.Release != releaseRef {
		return CommandResult{}, fmt.Errorf("%w: audio analysis must target the current prepared release", ErrInvalidTransition)
	}
	attemptID := ""
	if operationID, ok := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID); ok {
		attemptID = string(operationID)
	}
	if attemptID == "" {
		attemptID, err = m.newID("audio-attempt")
		if err != nil {
			return CommandResult{}, err
		}
	}
	var prior *api.AudioAnalysisResult
	var priorResource RetainedAudioAnalysisResource
	if state.Workflow.AudioAnalysis != nil {
		candidate, ok := state.AudioAnalyses[state.Workflow.AudioAnalysis.ID]
		if ok && candidate.Revision == state.Workflow.AudioAnalysis.Revision &&
			audioAnalysisRetryCompatible(candidate, normalized, releaseRef) {
			prior = &candidate
			if retained, getErr := m.private.Get(
				ownerID,
				state.Workflow.ID,
				audioAnalysisPrivateResourceID(candidate.AttemptID),
				now,
			); getErr == nil {
				priorResource, _ = retained.(RetainedAudioAnalysisResource)
			}
		}
	}
	snapshot, resource, err := m.audioAnalysisBuilder.Build(
		ctx,
		releaseRef,
		normalized,
		attemptID,
		now,
		prior,
		priorResource,
	)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow analyze audio: %w", err)
	}
	id, err := m.newID("audio-analysis")
	if err != nil {
		releasePrivateResource(resource)
		return CommandResult{}, err
	}
	snapshot.ID = api.AudioAnalysisResultID(id)
	snapshot.WorkflowID = state.Workflow.ID
	snapshot.Revision = nextRevision
	snapshot.Release = releaseRef
	snapshot.AttemptID = attemptID
	if snapshot.CreatedAt.IsZero() {
		snapshot.CreatedAt = now
	}
	if snapshot.CompletedAt == nil {
		completedAt := now
		snapshot.CompletedAt = &completedAt
	}
	if err := snapshot.Validate(); err != nil {
		releasePrivateResource(resource)
		return CommandResult{}, fmt.Errorf("release workflow publish audio analysis: %w", err)
	}
	if resource != nil {
		if err := m.private.PutWithoutExpiry(
			ownerID,
			state.Workflow.ID,
			audioAnalysisPrivateResourceID(snapshot.AttemptID),
			resource,
		); err != nil {
			releasePrivateResource(resource)
			return CommandResult{}, fmt.Errorf("release workflow retain audio analysis: %w", err)
		}
	}
	state.AudioAnalyses[snapshot.ID] = snapshot
	state.Workflow.AudioAnalysisEnabled = true
	state.Workflow.AudioAnalysis = &api.AudioAnalysisRef{ID: snapshot.ID, Revision: snapshot.Revision}
	state.Workflow.Descriptions = nil
	invalidateUploadPlan(&state.Workflow)
	return CommandResult{AudioAnalysis: &snapshot}, nil
}

func (m *Module) setAudioAnalysisEnabled(state *State, command SetAudioAnalysisEnabledCommand) {
	changed := state.Workflow.AudioAnalysisEnabled != command.Enabled || (!command.Enabled && state.Workflow.AudioAnalysis != nil)
	state.Workflow.AudioAnalysisEnabled = command.Enabled
	if !command.Enabled {
		state.Workflow.AudioAnalysis = nil
		state.PendingAudioAnalysis = nil
		state.PendingAudioAnalysisWorkflowID = ""
	}
	if changed {
		state.Workflow.Descriptions = nil
		invalidateUploadPlan(&state.Workflow)
	}
}

func audioAnalysisRetryCompatible(
	prior api.AudioAnalysisResult,
	instructions api.AudioAnalysisInstructions,
	release api.ReleaseRef,
) bool {
	return prior.Release == release && prior.ResourceID == instructions.ResourceID &&
		prior.Selection == instructions.Selection && prior.ProfileVersion == instructions.ProfileVersion &&
		prior.ResourceLimits == instructions.ResourceLimits &&
		slices.Equal(prior.TrackIDs, instructions.TrackIDs) && slices.Equal(prior.Variants, instructions.Variants)
}

func audioAnalysisPrivateResourceID(attemptID string) string {
	return "audio-analysis:" + strings.TrimSpace(attemptID)
}

func mediaRequirementsFingerprint(projections []api.TrackerReleaseProjection) (api.WorkflowFingerprint, error) {
	type trackerRequirements struct {
		TrackerID api.TrackerID
		Artifacts api.TrackerArtifactRequirements
	}
	requirements := make([]trackerRequirements, len(projections))
	for index, projection := range projections {
		requirements[index] = trackerRequirements{TrackerID: projection.TrackerID, Artifacts: projection.Artifacts}
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(requirements)
	if err != nil {
		return "", fmt.Errorf("release workflow media requirements fingerprint: %w", err)
	}
	return fingerprint, nil
}

func mediaPrivateResourceID(id api.MediaArtifactSetID) string { return "media:" + string(id) }

func descriptionPrivateResourceID(id api.DescriptionSetID) string { return "description:" + string(id) }

func uploadPlanPrivateResourceID(id api.UploadDryRunResultID) string {
	return "upload-plan:" + string(id)
}

// setMediaSelection updates the requested artifact selections in the exact media
// revision, clears image preparation and skip mode, and publishes revised readiness.
func (m *Module) setMediaSelection(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command SetMediaSelectionCommand,
) (CommandResult, error) {
	snapshot, resource, err := m.currentMutableMedia(ctx, ownerID, state, command.Media, command.ArtifactIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	if comparisonCellMutation(snapshot, command.ArtifactIDs) {
		return CommandResult{}, fmt.Errorf("%w: select or exclude complete comparison rows through comparison settings", ErrInvalidTransition)
	}
	selected := make(map[api.PublicResourceID]struct{}, len(command.ArtifactIDs))
	for _, artifactID := range command.ArtifactIDs {
		selected[artifactID] = struct{}{}
	}
	for index := range snapshot.Artifacts {
		if _, ok := selected[snapshot.Artifacts[index].ID]; ok {
			snapshot.Artifacts[index].Selected = command.Selected
		}
	}
	if !command.preserveAutomaticScreenshotSelection {
		markExplicitScreenshotSelection(&snapshot, command.ArtifactIDs)
	}
	snapshot.ImageRequirementsPrepared = false
	snapshot.ImageHostUploadSkipped = false
	return m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, resource)
}

func (m *Module) reorderMediaArtifacts(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ReorderMediaArtifactsCommand,
) (CommandResult, error) {
	snapshot, resource, err := m.currentMutableMedia(ctx, ownerID, state, command.Media, command.ArtifactIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	if comparisonCellMutation(snapshot, command.ArtifactIDs) {
		return CommandResult{}, fmt.Errorf("%w: reorder comparison rows or columns through comparison settings", ErrInvalidTransition)
	}
	order := make(map[api.PublicResourceID]int, len(command.ArtifactIDs))
	for index, artifactID := range command.ArtifactIDs {
		order[artifactID] = index
	}
	nextOrder := len(order)
	for index := range snapshot.Artifacts {
		if artifactOrder, ok := order[snapshot.Artifacts[index].ID]; ok {
			snapshot.Artifacts[index].Order = artifactOrder
			snapshot.Artifacts[index].Selected = true
			continue
		}
		snapshot.Artifacts[index].Order = nextOrder
		nextOrder++
	}
	markExplicitScreenshotSelection(&snapshot, command.ArtifactIDs)
	snapshot.ImageRequirementsPrepared = false
	return m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, resource)
}

// attachMediaArtifacts resolves staged attachments against the current media
// context and publishes replacement resources. New attachments clear image
// preparation and skip mode so continuation reassesses the selected images.
func (m *Module) attachMediaArtifacts(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command AttachMediaArtifactsCommand,
) (CommandResult, error) {
	mutator, ok := m.mediaBuilder.(MediaArtifactMutator)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: media attachment service is unavailable", ErrInvalidTransition)
	}
	if len(command.Attachments) == 0 {
		return CommandResult{}, fmt.Errorf("%w: at least one media attachment is required", ErrInvalidTransition)
	}
	if slices.ContainsFunc(command.Attachments, func(attachment api.MediaAttachment) bool {
		return attachment.Kind == api.MediaArtifactComparison || attachment.Purpose == api.ScreenshotPurposeComparison
	}) {
		return CommandResult{}, fmt.Errorf("%w: import comparison images through comparison settings so rows can be reviewed", ErrInvalidTransition)
	}
	release, projections, eligible, snapshot, privateMedia, err := m.mediaExtensionContext(
		ctx,
		ownerID,
		state,
		command.Media,
		now,
	)
	if err != nil {
		return CommandResult{}, err
	}
	attachments := make([]StagedMediaAttachment, 0, len(command.Attachments))
	seen := make(map[api.WorkflowResourceID]struct{}, len(command.Attachments))
	for _, attachment := range command.Attachments {
		if attachment.Resource.ID == "" {
			return CommandResult{}, fmt.Errorf("%w: staged media resource is required", ErrInvalidTransition)
		}
		if _, duplicate := seen[attachment.Resource.ID]; duplicate {
			return CommandResult{}, fmt.Errorf("%w: duplicate staged media resource", ErrInvalidTransition)
		}
		seen[attachment.Resource.ID] = struct{}{}
		value, loadErr := m.private.Get(
			ownerID,
			state.Workflow.ID,
			stagedMediaPrivateResourceID(attachment.Resource.ID),
			now,
		)
		if loadErr != nil {
			return CommandResult{}, fmt.Errorf("release workflow load staged media: %w", loadErr)
		}
		content, contentOK := value.(StagedMediaContent)
		if !contentOK {
			return CommandResult{}, ErrPrivateResourceUnavailable
		}
		attachments = append(attachments, StagedMediaAttachment{Attachment: attachment, Content: content})
	}
	updated, retained, err := mutator.Attach(ctx, release, eligible, snapshot, privateMedia, attachments, now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow attach media artifacts: %w", err)
	}
	if err := validateMediaRequirementsFingerprint(updated, projections); err != nil {
		return CommandResult{}, err
	}
	updated.AutomaticScreenshotSelection = snapshot != nil && snapshot.AutomaticScreenshotSelection
	for _, attachment := range command.Attachments {
		if attachment.Kind == api.MediaArtifactScreenshot {
			updated.AutomaticScreenshotSelection = false
		}
	}
	refreshMutatedMediaStatus(&updated, eligible.Projections, projections.Projections)
	updated.ImageRequirementsPrepared = false
	updated.ImageHostUploadSkipped = false
	return m.publishMediaReplacement(ownerID, state, nextRevision, now, updated, retained)
}

// uploadMediaImages prepares selected artifacts through required or explicit-host
// uploads, or records skip without calling the mutator. Unknown external outcomes
// retain a reconciliation action; leaving skip through one host does not mark all
// required hosts prepared.
func (m *Module) uploadMediaImages(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command UploadMediaImagesCommand,
) (CommandResult, error) {
	artifactIDs := append([]api.PublicResourceID(nil), command.ArtifactIDs...)
	if len(artifactIDs) == 0 {
		selectedArtifactIDs, selectionErr := selectedLocalMediaArtifactIDs(state, command.Media)
		if selectionErr != nil {
			return CommandResult{}, selectionErr
		}
		artifactIDs = selectedArtifactIDs
	}
	snapshot, retained, err := m.currentMutableMedia(ctx, ownerID, state, command.Media, artifactIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	if !ComparisonMediaReviewSatisfied(snapshot) {
		return CommandResult{}, fmt.Errorf("%w: review and approve the current comparison rows before image upload", ErrInvalidTransition)
	}
	if strings.TrimSpace(command.Host) == "" && len(command.ArtifactIDs) > 0 {
		for _, artifact := range snapshot.Artifacts {
			if artifact.Kind == api.MediaArtifactComparison && artifact.Selected && !slices.Contains(artifactIDs, artifact.ID) {
				artifactIDs = append(artifactIDs, artifact.ID)
			}
		}
		selectExplicitMediaArtifacts(&snapshot, artifactIDs)
		markExplicitScreenshotSelection(&snapshot, artifactIDs)
	}
	if command.SkipUpload {
		snapshot.ImageRequirementsPrepared = true
		snapshot.ImageHostUploadSkipped = true
		return m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, retained)
	}
	mutator, ok := m.mediaBuilder.(MediaArtifactMutator)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: workflow image hosting is unavailable", ErrInvalidTransition)
	}
	leavingSkipMode := snapshot.ImageHostUploadSkipped
	snapshot.ImageHostUploadSkipped = false
	release, _, eligible, _, _, err := m.mediaExtensionContext(ctx, ownerID, state, &command.Media, now)
	if err != nil {
		return CommandResult{}, err
	}
	updated, nextRetained, attempts, err := mutator.UploadImages(
		ctx,
		release,
		eligible,
		snapshot,
		retained,
		artifactIDs,
		command.Host,
		command.Retry,
		command.PreferredHost,
		now,
	)
	if err != nil {
		failure, ok := api.AsOperationFailure(err)
		if ok && failure.Code == api.OperationFailureUnknownOutcome {
			effectScopeID := workflowImageHostingEffectScope(command.Host, eligible)
			action, idErr := m.newReconcileAction(
				nextRevision,
				now,
				"",
				api.WorkflowExternalEffectImageHosting,
				effectScopeID,
				"Verify that the image-host upload did not complete before retrying.",
			)
			if idErr != nil {
				return CommandResult{}, idErr
			}
			snapshot.Status = api.StageStatusBlocked
			snapshot.ImageRequirementsPrepared = false
			snapshot.RequiredActions = append(snapshot.RequiredActions, action)
			snapshot.Failures = append(snapshot.Failures, api.WorkflowFailure{
				Failure:  failure,
				Resource: effectScopeID,
			})
			return m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, retained)
		}
		return CommandResult{}, fmt.Errorf("release workflow upload media images: %w", err)
	}
	updated.AutomaticScreenshotSelection = snapshot.AutomaticScreenshotSelection
	updated.HostAttempts = append(updated.HostAttempts, attempts...)
	switch {
	case strings.TrimSpace(command.Host) == "":
		updated.ImageRequirementsPrepared = true
		updated.ImageHostPreference = cloneStringPointer(command.PreferredHost)
	case leavingSkipMode:
		// Host-specific upload after skip must not retain full preparation, or
		// partial host coverage can block other trackers before required hosting runs.
		updated.ImageRequirementsPrepared = false
	}
	return m.publishMediaMutation(ownerID, state, nextRevision, now, updated, nextRetained)
}

func workflowImageHostingEffectScope(host string, projections api.TrackerReleaseProjectionSet) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host != "" {
		return host
	}
	trackerIDs := make([]string, 0, len(projections.Projections))
	for _, projection := range projections.Projections {
		trackerIDs = append(trackerIDs, string(projection.TrackerID))
	}
	slices.Sort(trackerIDs)
	return "required:" + strings.Join(trackerIDs, ",")
}

func selectedLocalMediaArtifactIDs(state *State, mediaRef api.MediaArtifactSetRef) ([]api.PublicResourceID, error) {
	if state == nil || state.Workflow.Media == nil || *state.Workflow.Media != mediaRef {
		return nil, fmt.Errorf("%w: media revision is stale", ErrInvalidTransition)
	}
	snapshot, ok := state.Media[mediaRef.ID]
	if !ok || snapshot.Revision != mediaRef.Revision {
		return nil, fmt.Errorf("%w: media revision is unavailable", ErrInvalidTransition)
	}
	artifactIDs := make([]api.PublicResourceID, 0, len(snapshot.Artifacts))
	for _, artifact := range snapshot.Artifacts {
		if !artifact.Selected ||
			(artifact.Kind != api.MediaArtifactScreenshot && artifact.Kind != api.MediaArtifactDVDMenu && artifact.Kind != api.MediaArtifactComparison) {
			continue
		}
		artifactIDs = append(artifactIDs, artifact.ID)
	}
	if len(artifactIDs) == 0 {
		return nil, fmt.Errorf("%w: select at least one local media artifact", ErrInvalidTransition)
	}
	return artifactIDs, nil
}

// selectExplicitMediaArtifacts replaces local screenshot and DVD-menu selection
// with the requested IDs while preserving hosted-artifact selection. Callers
// validate the requested IDs against the exact media revision before mutation.
func selectExplicitMediaArtifacts(snapshot *api.MediaArtifactSet, artifactIDs []api.PublicResourceID) {
	selected := make(map[api.PublicResourceID]struct{}, len(artifactIDs))
	for _, artifactID := range artifactIDs {
		selected[artifactID] = struct{}{}
	}
	for index := range snapshot.Artifacts {
		if snapshot.Artifacts[index].Kind != api.MediaArtifactScreenshot && snapshot.Artifacts[index].Kind != api.MediaArtifactDVDMenu {
			continue
		}
		_, keep := selected[snapshot.Artifacts[index].ID]
		// Replacing the final list also expresses intent for omitted screenshots.
		if snapshot.Artifacts[index].Kind == api.MediaArtifactScreenshot && snapshot.Artifacts[index].Selected && !keep {
			snapshot.AutomaticScreenshotSelection = false
		}
		snapshot.Artifacts[index].Selected = keep
	}
}

// removeHostedImages removes requested hosted variants from the exact media
// revision and clears preparation and skip mode before publishing revised readiness.
func (m *Module) removeHostedImages(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command RemoveHostedImagesCommand,
) (CommandResult, error) {
	mutator, ok := m.mediaBuilder.(MediaArtifactMutator)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: workflow hosted-image removal is unavailable", ErrInvalidTransition)
	}
	snapshot, retained, err := m.currentMutableMedia(ctx, ownerID, state, command.Media, command.ArtifactIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	release, _, _, _, _, err := m.mediaExtensionContext(ctx, ownerID, state, &command.Media, now)
	if err != nil {
		return CommandResult{}, err
	}
	updated, nextRetained, err := mutator.RemoveHostedImages(ctx, release, snapshot, retained, command.ArtifactIDs, now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow remove hosted images: %w", err)
	}
	updated.ImageRequirementsPrepared = false
	updated.ImageHostUploadSkipped = false
	return m.publishMediaMutation(ownerID, state, nextRevision, now, updated, nextRetained)
}

func (m *Module) mediaExtensionContext(
	ctx context.Context,
	ownerID string,
	state *State,
	mediaRef *api.MediaArtifactSetRef,
	now time.Time,
) (
	api.ReleaseRef,
	api.TrackerReleaseProjectionSet,
	api.TrackerReleaseProjectionSet,
	*api.MediaArtifactSet,
	any,
	error,
) {
	if err := ctx.Err(); err != nil {
		return api.ReleaseRef{}, api.TrackerReleaseProjectionSet{}, api.TrackerReleaseProjectionSet{}, nil, nil,
			fmt.Errorf("release workflow media extension: %w", err)
	}
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerProjections == nil || workflow.Dupes == nil {
		return api.ReleaseRef{}, api.TrackerReleaseProjectionSet{}, api.TrackerReleaseProjectionSet{}, nil, nil,
			fmt.Errorf("%w: media dependencies are incomplete", ErrInvalidTransition)
	}
	releaseSnapshot, releaseOK := state.Releases[workflow.Release.ID]
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[workflow.Dupes.ID]
	if !releaseOK || !projectionsOK || !dupesOK || releaseSnapshot.Revision != workflow.Release.Revision ||
		projections.Revision != workflow.TrackerProjections.Revision || dupes.Revision != workflow.Dupes.Revision ||
		dupes.ProjectionSet != *workflow.TrackerProjections || !dupes.ExpiresAt.After(now) || !dupesAllowContinuation(&projections, &dupes) {
		return api.ReleaseRef{}, api.TrackerReleaseProjectionSet{}, api.TrackerReleaseProjectionSet{}, nil, nil,
			fmt.Errorf("%w: media dependencies are stale or unresolved", ErrInvalidTransition)
	}
	snapshot, retained, err := m.mediaExtensionSnapshot(ownerID, state, mediaRef, now)
	if err != nil {
		return api.ReleaseRef{}, api.TrackerReleaseProjectionSet{}, api.TrackerReleaseProjectionSet{}, nil, nil, err
	}
	release := api.ReleaseRef{
		SourcePath: releaseSnapshot.Release.Source.SourcePath,
		Generation: releaseSnapshot.Release.Generation,
	}
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageMedia, now)
	if err != nil {
		return api.ReleaseRef{}, api.TrackerReleaseProjectionSet{}, api.TrackerReleaseProjectionSet{}, nil, nil, err
	}
	return release, projections, targets.Projections(), snapshot, retained, nil
}

func (m *Module) mediaExtensionSnapshot(ownerID string, state *State, mediaRef *api.MediaArtifactSetRef, now time.Time) (*api.MediaArtifactSet, any, error) {
	workflow := state.Workflow
	var snapshot *api.MediaArtifactSet
	var retained any
	switch {
	case workflow.Media == nil && mediaRef != nil:
		return nil, nil,
			fmt.Errorf("%w: media revision is stale", ErrInvalidTransition)
	case workflow.Media != nil:
		if mediaRef == nil || *workflow.Media != *mediaRef {
			return nil, nil,
				fmt.Errorf("%w: media revision is stale", ErrInvalidTransition)
		}
		media, mediaOK := state.Media[workflow.Media.ID]
		if !mediaOK || media.Revision != workflow.Media.Revision {
			return nil, nil,
				fmt.Errorf("%w: media revision is unavailable", ErrInvalidTransition)
		}
		value, loadErr := m.private.Get(ownerID, workflow.ID, mediaPrivateResourceID(media.ID), now)
		if loadErr != nil {
			return nil, nil,
				fmt.Errorf("release workflow load media extension resource: %w", loadErr)
		}
		snapshot = &media
		retained = value
	}
	return snapshot, retained, nil
}

func validateMediaRequirementsFingerprint(snapshot api.MediaArtifactSet, projections api.TrackerReleaseProjectionSet) error {
	expected, err := mediaRequirementsFingerprint(projections.Projections)
	if err != nil {
		return err
	}
	if snapshot.RequirementsFingerprint != expected {
		return errors.New("release workflow media mutation: requirements fingerprint mismatch")
	}
	return nil
}

// deleteMediaArtifacts removes local artifacts and their hosted URL associations,
// then clears preparation and skip mode before publishing the remaining readiness.
func (m *Module) deleteMediaArtifacts(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command DeleteMediaArtifactsCommand,
) (CommandResult, error) {
	snapshot, resource, err := m.currentMutableMedia(ctx, ownerID, state, command.Media, command.ArtifactIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	resource, err = resource.DeleteArtifacts(ctx, snapshot, command.ArtifactIDs)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow delete media artifacts: %w", err)
	}
	markExplicitScreenshotSelection(&snapshot, command.ArtifactIDs)
	deleted := make(map[api.PublicResourceID]struct{}, len(command.ArtifactIDs))
	for _, artifactID := range command.ArtifactIDs {
		deleted[artifactID] = struct{}{}
	}
	artifacts := make([]api.MediaArtifact, 0, len(snapshot.Artifacts)-len(deleted))
	for _, artifact := range snapshot.Artifacts {
		if _, remove := deleted[artifact.ID]; remove {
			continue
		}
		if artifact.Kind == api.MediaArtifactHostedImage {
			if _, remove := deleted[api.PublicResourceID(artifact.Source)]; remove {
				continue
			}
		}
		artifacts = append(artifacts, artifact)
	}
	snapshot.Artifacts = artifacts
	if err := invalidateDeletedComparisonCells(&snapshot, deleted); err != nil {
		return CommandResult{}, err
	}
	snapshot.ImageRequirementsPrepared = false
	snapshot.ImageHostUploadSkipped = false
	return m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, resource)
}

func (m *Module) currentMutableMedia(
	ctx context.Context,
	ownerID string,
	state *State,
	mediaRef api.MediaArtifactSetRef,
	artifactIDs []api.PublicResourceID,
	now time.Time,
) (api.MediaArtifactSet, RetainedMediaResource, error) {
	if err := ctx.Err(); err != nil {
		return api.MediaArtifactSet{}, nil, fmt.Errorf("release workflow mutate media: %w", err)
	}
	if state.Workflow.Media == nil || *state.Workflow.Media != mediaRef {
		return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: media revision is stale", ErrInvalidTransition)
	}
	snapshot, ok := state.Media[mediaRef.ID]
	if !ok || snapshot.Revision != mediaRef.Revision {
		return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: media revision is unavailable", ErrInvalidTransition)
	}
	if len(artifactIDs) == 0 {
		return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: at least one media artifact is required", ErrInvalidTransition)
	}
	known := make(map[api.PublicResourceID]struct{}, len(snapshot.Artifacts))
	for _, artifact := range snapshot.Artifacts {
		known[artifact.ID] = struct{}{}
	}
	requested := make(map[api.PublicResourceID]struct{}, len(artifactIDs))
	for _, artifactID := range artifactIDs {
		if artifactID == "" {
			return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: media artifact id is required", ErrInvalidTransition)
		}
		if _, duplicate := requested[artifactID]; duplicate {
			return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: duplicate media artifact id", ErrInvalidTransition)
		}
		if _, exists := known[artifactID]; !exists {
			return api.MediaArtifactSet{}, nil, fmt.Errorf("%w: media artifact is unavailable", ErrInvalidTransition)
		}
		requested[artifactID] = struct{}{}
	}
	value, err := m.private.Get(ownerID, state.Workflow.ID, mediaPrivateResourceID(mediaRef.ID), now)
	if err != nil {
		return api.MediaArtifactSet{}, nil, fmt.Errorf("release workflow load media mutation resource: %w", err)
	}
	resource, ok := value.(RetainedMediaResource)
	if !ok {
		return api.MediaArtifactSet{}, nil, ErrPrivateResourceUnavailable
	}
	return snapshot, resource, nil
}

// publishMediaMutation recomputes readiness and tracker authority before publishing
// a fingerprinted media revision, retaining its private resources for 24 hours.
func (m *Module) publishMediaMutation(
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	snapshot api.MediaArtifactSet,
	resource RetainedMediaResource,
) (CommandResult, error) {
	if state.Workflow.TrackerProjections == nil || state.Workflow.Dupes == nil {
		return CommandResult{}, fmt.Errorf("%w: media dependencies are incomplete", ErrInvalidTransition)
	}
	projections, projectionsOK := state.Projections[state.Workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[state.Workflow.Dupes.ID]
	if !projectionsOK || !dupesOK || projections.Revision != state.Workflow.TrackerProjections.Revision ||
		dupes.Revision != state.Workflow.Dupes.Revision {
		return CommandResult{}, fmt.Errorf("%w: media dependencies are stale", ErrInvalidTransition)
	}
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageMedia, now)
	if err != nil {
		return CommandResult{}, err
	}
	eligible := targets.Projections()
	refreshMutatedMediaStatus(&snapshot, eligible.Projections, projections.Projections)
	snapshot.TrackerApproval = targets.TrackerApproval()
	return m.publishRetainedMediaMutation(ownerID, state, nextRevision, now, snapshot, resource)
}

func (m *Module) publishRetainedMediaMutation(ownerID string, state *State, nextRevision api.WorkflowRevision, now time.Time,
	snapshot api.MediaArtifactSet, resource RetainedMediaResource) (CommandResult, error) {
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Prior                        api.WorkflowFingerprint
		Artifacts                    []api.MediaArtifact
		HostAttempts                 []api.HostedImageAttempt
		FailedHosts                  []string
		ImageRequirementsPrepared    bool
		ImageHostUploadSkipped       bool
		AutomaticScreenshotSelection bool
		ImageHostPreference          *string             `json:",omitempty"`
		Comparisons                  *api.ComparisonPlan `json:",omitempty"`
	}{
		snapshot.CaptureFingerprint,
		snapshot.Artifacts,
		snapshot.HostAttempts,
		snapshot.FailedHosts,
		snapshot.ImageRequirementsPrepared,
		snapshot.ImageHostUploadSkipped,
		snapshot.AutomaticScreenshotSelection,
		snapshot.ImageHostPreference,
		snapshot.Comparisons,
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint media mutation: %w", err)
	}
	snapshot.CaptureFingerprint = fingerprint
	result, err := m.publishMedia(ownerID, state, nextRevision, now, mediaArtifactsPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if result.Media == nil {
		return CommandResult{}, errors.New("release workflow publish media mutation returned no media")
	}
	if err := m.private.Put(
		ownerID,
		state.Workflow.ID,
		mediaPrivateResourceID(result.Media.ID),
		resource,
		now.Add(24*time.Hour),
	); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow retain media mutation: %w", err)
	}
	return result, nil
}

// publishMediaReplacement binds current tracker authority and the mutation
// fingerprint to a new media revision, retaining replacement resources for 24 hours.
// Callers compute media readiness before publication.
func (m *Module) publishMediaReplacement(
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	snapshot api.MediaArtifactSet,
	resource any,
) (CommandResult, error) {
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageMedia, now)
	if err != nil {
		return CommandResult{}, err
	}
	snapshot.TrackerApproval = targets.TrackerApproval()
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Prior                        api.WorkflowFingerprint
		Artifacts                    []api.MediaArtifact
		HostAttempts                 []api.HostedImageAttempt
		FailedHosts                  []string
		ImageRequirementsPrepared    bool
		ImageHostUploadSkipped       bool
		AutomaticScreenshotSelection bool
	}{
		snapshot.CaptureFingerprint,
		snapshot.Artifacts,
		snapshot.HostAttempts,
		snapshot.FailedHosts,
		snapshot.ImageRequirementsPrepared,
		snapshot.ImageHostUploadSkipped,
		snapshot.AutomaticScreenshotSelection,
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint media replacement: %w", err)
	}
	snapshot.CaptureFingerprint = fingerprint
	result, err := m.publishMedia(ownerID, state, nextRevision, now, mediaArtifactsPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if result.Media == nil {
		return CommandResult{}, errors.New("release workflow publish media replacement returned no media")
	}
	if err := m.private.Put(
		ownerID,
		state.Workflow.ID,
		mediaPrivateResourceID(result.Media.ID),
		resource,
		now.Add(24*time.Hour),
	); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow retain media replacement: %w", err)
	}
	return result, nil
}

func (m *Module) refreshPersistedMediaStatus(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command refreshPersistedMediaStatusCommand,
) (CommandResult, error) {
	_, projections, eligible, snapshot, resource, err := m.mediaExtensionContext(ctx, ownerID, state, &command.Media, now)
	if err != nil {
		return CommandResult{}, err
	}
	if snapshot == nil || snapshot.Status != api.StageStatusBlocked || !snapshot.ImageRequirementsPrepared {
		return CommandResult{}, fmt.Errorf("%w: persisted media is not eligible for readiness refresh", ErrInvalidTransition)
	}
	if len(eligible.Projections) == 0 {
		return CommandResult{}, fmt.Errorf("%w: persisted media requirements remain blocked", ErrInvalidTransition)
	}
	refreshed := *snapshot
	refreshMutatedMediaStatus(&refreshed, eligible.Projections, projections.Projections)
	if refreshed.Status != api.StageStatusCompleted {
		return CommandResult{}, fmt.Errorf("%w: persisted media requirements remain blocked", ErrInvalidTransition)
	}
	return m.publishMediaReplacement(ownerID, state, nextRevision, now, refreshed, resource)
}

func isMediaPreparationAction(media *api.MediaArtifactSet, action api.RequiredAction) bool {
	return media != nil && action.ID != "" &&
		(action.Kind == api.RequiredActionReviewComparisons ||
			action.Kind == api.RequiredActionProvideTrackerInput && action.TrackerID == "") &&
		slices.ContainsFunc(media.RequiredActions, func(mediaAction api.RequiredAction) bool {
			return mediaAction.ID == action.ID
		})
}

// removeOrphanedMediaPreparationActions retires input requests from withdrawn
// media snapshots while keeping unrelated input and reconciliation actions.
func removeOrphanedMediaPreparationActions(state *State) {
	workflow := &state.Workflow
	if workflow.Media != nil || len(workflow.RequiredActions) == 0 {
		return
	}
	priorCount := len(workflow.RequiredActions)
	workflow.RequiredActions = slices.DeleteFunc(workflow.RequiredActions, func(action api.RequiredAction) bool {
		for _, media := range state.Media {
			if isMediaPreparationAction(&media, action) {
				return true
			}
		}
		return false
	})
	if len(workflow.RequiredActions) < priorCount && workflow.Status == api.WorkflowStatusBlocked &&
		!hasPendingRequiredAction(workflow.RequiredActions) && len(workflow.Failures) == 0 {
		workflow.Status = api.WorkflowStatusActive
	}
}

// refreshMutatedMediaStatus recomputes media readiness after a mutation while
// retaining image-host failures and pending reconciliation actions. Before
// required hosting runs and during explicit skip, selected local assets determine
// readiness. After normal hosting preparation,
// each surviving tracker must have enough applicable hosted screenshot sources.
// The full known projection set distinguishes an excluded tracker's retained
// failure from an unscoped or unknown-tracker failure that must still block.
func refreshMutatedMediaStatus(snapshot *api.MediaArtifactSet, projections, knownProjections []api.TrackerReleaseProjection) {
	retainedFailures := make([]api.WorkflowFailure, 0, len(snapshot.Failures))
	for _, failure := range snapshot.Failures {
		if obsoleteLocalImageHostFailure(failure, knownProjections) {
			continue
		}
		if failure.Failure.Operation == api.OperationKindImageHosting || incompleteComparisonFailure(failure) {
			retainedFailures = append(retainedFailures, failure)
		}
	}
	readinessProjections := projections
	allTrackerHostsFailed := false
	unmatchedTrackerHostFailure := false
	if snapshot.ImageRequirementsPrepared && !snapshot.ImageHostUploadSkipped {
		unmatchedTrackerHostFailure = mediaHasUnscopedOrUnknownImageHostFailure(*snapshot, knownProjections)
		readinessProjections = slices.DeleteFunc(
			append([]api.TrackerReleaseProjection(nil), projections...),
			func(projection api.TrackerReleaseProjection) bool {
				_, failed := ProjectionImageHostFailure(*snapshot, projection)
				return failed
			},
		)
		allTrackerHostsFailed = len(projections) > 0 && len(readinessProjections) == 0
	}
	reconcileActions := slices.DeleteFunc(append([]api.RequiredAction(nil), snapshot.RequiredActions...), func(action api.RequiredAction) bool {
		return action.Kind != api.RequiredActionReconcileSubmission
	})
	requiredScreenshots, requiredLocalScreenshots, requiredMenus := 0, 0, 0
	for _, projection := range readinessProjections {
		if projection.Artifacts.LocalScreenshotsOnly {
			requiredLocalScreenshots = max(requiredLocalScreenshots, projection.Artifacts.ScreenshotCount)
		} else {
			requiredScreenshots = max(requiredScreenshots, projection.Artifacts.ScreenshotCount)
		}
	}
	for _, projection := range projections {
		requiredMenus = max(requiredMenus, projection.Artifacts.DVDMenuCount)
	}
	selectedScreenshots, selectedFinalScreenshots, selectedMenus := 0, 0, 0
	comparisonScreenshots := ComparisonMainScreenshotIDs(snapshot.Comparisons)
	for _, artifact := range snapshot.Artifacts {
		if !artifact.Selected {
			continue
		}
		switch artifact.Kind {
		case api.MediaArtifactScreenshot:
			if artifact.PackMemberID == "" && !artifact.AdditionalDisc {
				selectedScreenshots++
				if artifact.Purpose == api.ScreenshotPurposeFinal && !artifact.SourceUnavailable {
					selectedFinalScreenshots++
				}
			}
		case api.MediaArtifactComparison:
			if _, reused := comparisonScreenshots[artifact.ID]; reused {
				selectedScreenshots++
				if !artifact.SourceUnavailable {
					selectedFinalScreenshots++
				}
			}
		case api.MediaArtifactDVDMenu:
			selectedMenus++
		case api.MediaArtifactHostedImage:
		}
	}
	snapshot.Failures = retainedFailures
	snapshot.RequiredActions = reconcileActions
	if !ComparisonMediaReviewSatisfied(*snapshot) {
		snapshot.Status = api.StageStatusBlocked
		snapshot.RequiredActions = append(snapshot.RequiredActions, api.RequiredAction{
			Kind:   api.RequiredActionReviewComparisons,
			Prompt: "Capture or import complete comparison rows, inspect every source image, and explicitly approve the current images before upload.",
		})
		return
	}
	sourceCoverageReady := LocalScreenshotSourceRequirementsMet(snapshot.Artifacts, readinessProjections)
	screenshotsReady := selectedFinalScreenshots >= requiredLocalScreenshots
	if snapshot.ImageRequirementsPrepared && !snapshot.ImageHostUploadSkipped {
		screenshotsReady = screenshotsReady && !allTrackerHostsFailed && !unmatchedTrackerHostFailure &&
			HostedScreenshotRequirementsMet(*snapshot, readinessProjections)
	} else {
		screenshotsReady = screenshotsReady && selectedScreenshots >= requiredScreenshots && sourceCoverageReady
	}
	if !screenshotsReady || selectedMenus < requiredMenus {
		prompt := "Prepare the required image hosts before upload. Published links must cover the required screenshots and comparisons for the eligible trackers."
		switch {
		case selectedFinalScreenshots < requiredLocalScreenshots:
			prompt = fmt.Sprintf(
				"Capture or select more local final screenshots before upload (%d of %d required).",
				selectedFinalScreenshots,
				requiredLocalScreenshots,
			)
		case selectedScreenshots < requiredScreenshots:
			prompt = fmt.Sprintf("Capture or select more release screenshots before upload (%d of %d required).", selectedScreenshots, requiredScreenshots)
			if len(comparisonScreenshots) > 0 {
				prompt += fmt.Sprintf(" This includes %d from the main comparison column.", len(comparisonScreenshots))
			}
		case !sourceCoverageReady:
			prompt = "Capture or select the required screenshots for each eligible source before upload."
		case selectedMenus < requiredMenus:
			prompt = fmt.Sprintf("Capture or select more DVD menu images before upload (%d of %d required).", selectedMenus, requiredMenus)
		}
		snapshot.Status = api.StageStatusBlocked
		snapshot.RequiredActions = append(snapshot.RequiredActions, api.RequiredAction{
			Kind:   api.RequiredActionProvideTrackerInput,
			Prompt: prompt,
		})
		return
	}
	if len(reconcileActions) > 0 {
		snapshot.Status = api.StageStatusBlocked
		return
	}
	if requiredScreenshots == 0 && requiredLocalScreenshots == 0 && requiredMenus == 0 && len(snapshot.Artifacts) == 0 {
		snapshot.Status = api.StageStatusSkipped
		return
	}
	snapshot.Status = api.StageStatusCompleted
}

// LocalScreenshotSourceRequirementsMet checks the current selected local sources,
// never an ordinary screenshot total or an unselected hosted variant.
func LocalScreenshotSourceRequirementsMet(artifacts []api.MediaArtifact, projections []api.TrackerReleaseProjection) bool {
	for _, projection := range projections {
		if discs := projection.Artifacts.DiscScreenshots; discs != nil {
			seen := make(map[api.PublicResourceID]bool)
			counts := make(map[string]int)
			for _, artifact := range artifacts {
				if artifact.Selected && artifact.Kind == api.MediaArtifactScreenshot && artifact.Purpose == api.ScreenshotPurposeFinal && !seen[artifact.ID] {
					seen[artifact.ID] = true
					counts[artifact.DiscID]++
				}
			}
			if !DiscScreenshotCountsCover(counts, discs, projection.Artifacts.ScreenshotCount) {
				return false
			}
		}
		pack := projection.Artifacts.PackScreenshots
		if pack == nil {
			continue
		}
		sources := make(map[string]map[api.PublicResourceID]struct{}, len(pack.MemberIDs))
		for _, artifact := range artifacts {
			if !artifact.Selected || artifact.Kind != api.MediaArtifactScreenshot ||
				artifact.Purpose != api.ScreenshotPurposeFinal || !slices.Contains(pack.MemberIDs, artifact.PackMemberID) {
				continue
			}
			byMember := sources[artifact.PackMemberID]
			if byMember == nil {
				byMember = make(map[api.PublicResourceID]struct{})
				sources[artifact.PackMemberID] = byMember
			}
			byMember[artifact.ID] = struct{}{}
		}
		for _, member := range pack.MemberIDs {
			if len(sources[member]) < pack.CountPerMember {
				return false
			}
		}
	}
	return true
}

// DiscScreenshotCountsCover checks the projected quota independently for each prepared disc.
func DiscScreenshotCountsCover(counts map[string]int, discs *api.DiscScreenshotRequirement, primaryCount int) bool {
	if len(discs.DiscIDs) < 2 || counts[discs.DiscIDs[0]] < primaryCount {
		return false
	}
	return !slices.ContainsFunc(discs.DiscIDs[1:], func(id string) bool { return counts[id] < discs.AdditionalCount })
}

func mediaHasUnscopedOrUnknownImageHostFailure(media api.MediaArtifactSet, projections []api.TrackerReleaseProjection) bool {
	known := make(map[api.TrackerID]struct{}, len(projections))
	for _, projection := range projections {
		known[normalizeDownstreamTrackerID(projection.TrackerID)] = struct{}{}
	}
	return slices.ContainsFunc(media.Failures, func(failure api.WorkflowFailure) bool {
		if failure.Failure.Operation != api.OperationKindImageHosting {
			return false
		}
		_, ok := known[normalizeDownstreamTrackerID(failure.TrackerID)]
		return !ok
	})
}

// HostedScreenshotRequirementsMet checks screenshot minimums and complete
// comparison coverage for each tracker. A comparison set must share one host
// and usage scope, including when the tracker requires no ordinary screenshots.
func HostedScreenshotRequirementsMet(snapshot api.MediaArtifactSet, projections []api.TrackerReleaseProjection) bool {
	comparisonScreenshots := ComparisonMainScreenshotIDs(snapshot.Comparisons)
	comparisonCells := make(map[api.PublicResourceID]struct{})
	if snapshot.Comparisons != nil {
		for _, row := range snapshot.Comparisons.Rows {
			if !row.Excluded {
				for _, cell := range row.Cells {
					comparisonCells[cell.ArtifactID] = struct{}{}
				}
			}
		}
	}
	artifacts := make(map[api.PublicResourceID]api.MediaArtifact, len(snapshot.Artifacts))
	for _, artifact := range snapshot.Artifacts {
		artifacts[artifact.ID] = artifact
	}
	for _, projection := range projections {
		pack, discs := projection.Artifacts.PackScreenshots, projection.Artifacts.DiscScreenshots
		if projection.Artifacts.LocalScreenshotsOnly ||
			(projection.Artifacts.ScreenshotCount <= 0 && pack == nil && discs == nil && len(comparisonCells) == 0) {
			continue
		}
		trackerID := normalizeDownstreamTrackerID(projection.TrackerID)
		sources := make(map[api.PublicResourceID]struct{}, projection.Artifacts.ScreenshotCount)
		comparisonCoverage := make(map[string]map[api.PublicResourceID]struct{})
		packSources := make(map[string]map[string]map[api.PublicResourceID]struct{})
		discSources := make(map[string]map[api.PublicResourceID]string)
		for _, attempt := range snapshot.HostAttempts {
			if !hostedAttemptAppliesToTracker(attempt, trackerID) {
				continue
			}
			host := strings.ToLower(strings.TrimSpace(attempt.Host))
			comparisonHostFailed := slices.ContainsFunc(snapshot.FailedHosts, func(failed string) bool {
				return strings.EqualFold(strings.TrimSpace(failed), host)
			})
			scope := strings.ToLower(strings.TrimSpace(attempt.UsageScope))
			if scope == "" {
				scope = "global"
			}
			group := host + "\x00" + scope
			for _, result := range attempt.Results {
				hosted := artifacts[result.ID]
				source := artifacts[api.PublicResourceID(strings.TrimSpace(hosted.Source))]
				if _, comparison := comparisonCells[source.ID]; comparison && !comparisonHostFailed && hosted.Selected && source.Selected &&
					hosted.Kind == api.MediaArtifactHostedImage && hosted.Purpose == api.ScreenshotPurposeComparison &&
					source.Kind == api.MediaArtifactComparison && source.Purpose == api.ScreenshotPurposeComparison {
					if comparisonCoverage[group] == nil {
						comparisonCoverage[group] = make(map[api.PublicResourceID]struct{})
					}
					comparisonCoverage[group][source.ID] = struct{}{}
				}
				_, reusedComparison := comparisonScreenshots[source.ID]
				final := source.Kind == api.MediaArtifactScreenshot && source.Purpose == api.ScreenshotPurposeFinal &&
					hosted.Purpose == api.ScreenshotPurposeFinal
				if !hosted.Selected || hosted.Kind != api.MediaArtifactHostedImage || !source.Selected {
					continue
				}
				if final && source.PackMemberID != "" {
					if pack != nil && !comparisonHostFailed && host != "" && slices.Contains(pack.MemberIDs, source.PackMemberID) {
						byMember := packSources[host]
						if byMember == nil {
							byMember = make(map[string]map[api.PublicResourceID]struct{})
							packSources[host] = byMember
						}
						sources := byMember[source.PackMemberID]
						if sources == nil {
							sources = make(map[api.PublicResourceID]struct{})
							byMember[source.PackMemberID] = sources
						}
						sources[source.ID] = struct{}{}
					}
				} else if final && (!source.AdditionalDisc || discs != nil) ||
					source.Kind == api.MediaArtifactComparison && reusedComparison && !comparisonHostFailed {
					sources[source.ID] = struct{}{}
					if discs != nil && final && !comparisonHostFailed && host != "" {
						if discSources[host] == nil {
							discSources[host] = make(map[api.PublicResourceID]string)
						}
						discSources[host][source.ID] = source.DiscID
					}
				}
			}
		}
		switch {
		case pack != nil:
			complete := false
			for _, byMember := range packSources {
				if !slices.ContainsFunc(pack.MemberIDs, func(member string) bool {
					return len(byMember[member]) < pack.CountPerMember
				}) {
					complete = true
					break
				}
			}
			if !complete {
				return false
			}
		case discs != nil:
			complete := false
			for _, ids := range discSources {
				counts := make(map[string]int, len(discs.DiscIDs))
				for _, discID := range ids {
					counts[discID]++
				}
				if DiscScreenshotCountsCover(counts, discs, projection.Artifacts.ScreenshotCount) {
					complete = true
					break
				}
			}
			if !complete {
				return false
			}
		case len(sources) < projection.Artifacts.ScreenshotCount:
			return false
		}
		if len(comparisonCells) > 0 {
			complete := false
			for _, covered := range comparisonCoverage {
				complete = complete || len(covered) == len(comparisonCells)
			}
			if !complete {
				return false
			}
		}
	}
	return true
}

// hostedAttemptAppliesToTracker reports whether an attempt explicitly targeted
// the tracker and used either global scope or that tracker's owned scope. An
// empty usage scope is treated as global.
func hostedAttemptAppliesToTracker(attempt api.HostedImageAttempt, trackerID api.TrackerID) bool {
	if !slices.ContainsFunc(attempt.TrackerIDs, func(candidate api.TrackerID) bool {
		return normalizeDownstreamTrackerID(candidate) == trackerID
	}) {
		return false
	}
	scope := strings.TrimSpace(attempt.UsageScope)
	return scope == "" || strings.EqualFold(scope, "global") || strings.EqualFold(scope, "tracker:"+string(trackerID))
}

func (m *Module) publishMedia(
	_ string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command mediaArtifactsPublication,
) (CommandResult, error) {
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerProjections == nil {
		return CommandResult{}, fmt.Errorf("%w: media dependencies are incomplete", ErrInvalidTransition)
	}
	if state.ComparisonMedia != nil && command.Snapshot.Comparisons == nil {
		return CommandResult{}, fmt.Errorf("%w: media publication must retain comparisons or explicitly clear their setup", ErrInvalidTransition)
	}
	id, err := m.newID("media")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := command.Snapshot
	snapshot.ID = api.MediaArtifactSetID(id)
	snapshot.WorkflowID = workflow.ID
	snapshot.Revision = nextRevision
	snapshot.Release = *workflow.Release
	release := state.Releases[workflow.Release.ID]
	snapshot.ReleaseRef = api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}
	snapshot.ProjectionSet = *workflow.TrackerProjections
	snapshot.CreatedAt = now
	for index := range snapshot.HostAttempts {
		attempt := &snapshot.HostAttempts[index]
		if attempt.Media == (api.MediaArtifactSetRef{}) {
			// Restored host coverage becomes authoritative with this publication.
			attempt.Media = api.MediaArtifactSetRef{ID: snapshot.ID, Revision: snapshot.Revision}
			attempt.AttemptedAt = now
		}
	}
	if err := m.stampMediaActions(&snapshot, nextRevision, now); err != nil {
		return CommandResult{}, err
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish media: %w", err)
	}
	state.Media[snapshot.ID] = snapshot
	state.Workflow.Media = &api.MediaArtifactSetRef{ID: snapshot.ID, Revision: snapshot.Revision}
	if snapshot.Comparisons != nil {
		state.ComparisonMedia = new(*state.Workflow.Media)
	}
	state.Workflow.Descriptions = nil
	invalidateUploadPlan(&state.Workflow)
	setWorkflowStageStatus(&state.Workflow, snapshot.Status, snapshot.RequiredActions, snapshot.Failures)
	return CommandResult{Media: &snapshot}, nil
}

func (m *Module) stampMediaActions(snapshot *api.MediaArtifactSet, revision api.WorkflowRevision, now time.Time) error {
	for index := range snapshot.RequiredActions {
		action := &snapshot.RequiredActions[index]
		if action.ID == "" {
			id, err := m.newID("action")
			if err != nil {
				return err
			}
			action.ID = api.RequiredActionID(id)
		}
		action.Status = api.RequiredActionStatusPending
		action.WorkflowRevision = revision
		action.CreatedAt = now
	}
	return nil
}

func (m *Module) audioDescriptionResources(ownerID string, state *State, media any, now time.Time) (any, error) {
	ref := state.Workflow.AudioAnalysis
	if !state.Workflow.AudioAnalysisEnabled || ref == nil {
		return media, nil
	}
	analysis, ok := state.AudioAnalyses[ref.ID]
	if !ok || analysis.Revision != ref.Revision || state.Workflow.Release == nil {
		return nil, fmt.Errorf("%w: audio analysis is stale", ErrInvalidTransition)
	}
	release := state.Releases[state.Workflow.Release.ID]
	if analysis.Release != (api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}) {
		return nil, fmt.Errorf("%w: audio analysis release is stale", ErrInvalidTransition)
	}
	hasImages := false
	for _, track := range analysis.Tracks {
		for _, artifact := range track.Artifacts {
			if artifact.Status == api.StageStatusCompleted && artifact.Variant != api.AudioAnalysisStats {
				hasImages = true
			}
		}
	}
	if !hasImages {
		return DescriptionResources{Media: media, AudioAnalysis: analysis}, nil
	}
	value, err := m.private.Get(ownerID, state.Workflow.ID, audioAnalysisPrivateResourceID(analysis.AttemptID), now)
	if err != nil {
		return nil, fmt.Errorf("release workflow load audio analysis for descriptions: %w", err)
	}
	paths, ok := value.(RetainedAudioAnalysisLocalPath)
	if !ok {
		return nil, ErrPrivateResourceUnavailable
	}
	return DescriptionResources{
		Media:         media,
		AudioAnalysis: analysis,
		AudioPaths:    paths,
	}, nil
}

func (m *Module) generateDescriptions(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command GenerateDescriptionsCommand,
) (CommandResult, error) {
	command.Instructions = descriptionInstructionsWithTrackerInputs(command.Instructions, state)
	if m.descriptionBuilder == nil {
		return CommandResult{}, fmt.Errorf("%w: description builder is unavailable", ErrInvalidTransition)
	}
	if err := command.Instructions.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("%w: %w", ErrInvalidTransition, err)
	}
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerProjections == nil || workflow.Dupes == nil || workflow.Media == nil {
		return CommandResult{}, fmt.Errorf("%w: description dependencies are incomplete", ErrInvalidTransition)
	}
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[workflow.Dupes.ID]
	media, mediaOK := state.Media[workflow.Media.ID]
	if mediaOK && !ComparisonMediaReviewSatisfied(media) {
		return CommandResult{}, fmt.Errorf("%w: review and approve the current comparison rows before generating descriptions", ErrInvalidTransition)
	}
	if !projectionsOK || !dupesOK || !mediaOK || projections.Revision != workflow.TrackerProjections.Revision ||
		dupes.Revision != workflow.Dupes.Revision || dupes.ProjectionSet != *workflow.TrackerProjections ||
		media.Revision != workflow.Media.Revision || media.ProjectionSet != *workflow.TrackerProjections ||
		(media.Status != api.StageStatusCompleted && media.Status != api.StageStatusSkipped) {
		return CommandResult{}, fmt.Errorf("%w: description dependencies are stale or not ready", ErrInvalidTransition)
	}
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageDescriptions, now)
	if err != nil {
		return CommandResult{}, err
	}
	descriptionProjections := targets.Projections()
	privateMedia, err := m.private.Get(ownerID, workflow.ID, mediaPrivateResourceID(media.ID), now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow load media artifacts for descriptions: %w", err)
	}
	privateMedia, err = m.descriptionResources(ctx, ownerID, state, privateMedia, now)
	if err != nil {
		return CommandResult{}, err
	}
	inputFingerprint, templateFingerprint, err := m.descriptionBuilder.Fingerprints(
		ctx,
		projections.ReleaseRef,
		descriptionProjections,
		media,
		privateMedia,
		command.Instructions,
	)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow fingerprint descriptions: %w", err)
	}
	if workflow.Descriptions != nil {
		current, ok := state.Descriptions[workflow.Descriptions.ID]
		if ok && current.Revision == workflow.Descriptions.Revision && current.Release == *workflow.Release &&
			current.ProjectionSet == *workflow.TrackerProjections && current.Media != nil && *current.Media == *workflow.Media &&
			current.InputFingerprint == inputFingerprint && current.TemplateFingerprint == templateFingerprint {
			return CommandResult{Descriptions: &current}, nil
		}
	}
	var snapshot api.DescriptionSet
	if restorer, ok := m.descriptionBuilder.(ReusableDescriptionBuilder); ok {
		var instructions api.DescriptionInstructions
		snapshot, instructions, err = restorer.RestoreCompatibleDescriptions(
			ctx, projections.ReleaseRef, descriptionProjections, media, privateMedia, command.Instructions,
		)
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow restore descriptions: %w", err)
		}
		if snapshot.Status != "" {
			command.Instructions = instructions
			inputFingerprint, templateFingerprint, err = m.descriptionBuilder.Fingerprints(
				ctx, projections.ReleaseRef, descriptionProjections, media, privateMedia, instructions,
			)
			if err != nil {
				return CommandResult{}, fmt.Errorf("release workflow fingerprint restored descriptions: %w", err)
			}
			logging.FromContext(ctx, m.logger).Debugf("release workflow: description reuse state=restored count=%d", len(snapshot.Descriptions))
		}
	}
	if snapshot.Status == "" {
		snapshot, err = m.descriptionBuilder.Build(
			ctx, projections.ReleaseRef, descriptionProjections, media, privateMedia, command.Instructions, now,
		)
		if err != nil {
			return CommandResult{}, fmt.Errorf("release workflow build descriptions: %w", err)
		}
	}
	if snapshot.InputFingerprint != inputFingerprint || snapshot.TemplateFingerprint != templateFingerprint {
		return CommandResult{}, errors.New("release workflow build descriptions: dependency fingerprint mismatch")
	}
	snapshot.TrackerApproval = targets.TrackerApproval()
	if err := validateDescriptionBuild(descriptionProjections, snapshot); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow build descriptions: %w", err)
	}
	result, err := m.publishDescriptions(ownerID, state, nextRevision, now, descriptionsPublication{Snapshot: snapshot})
	if err != nil {
		return CommandResult{}, err
	}
	if result.Descriptions != nil {
		if err := m.private.Put(
			ownerID,
			workflow.ID,
			descriptionPrivateResourceID(result.Descriptions.ID),
			cloneDescriptionInstructions(command.Instructions),
			now.Add(24*time.Hour),
		); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow retain description inputs: %w", err)
		}
	}
	return result, nil
}

func cloneDescriptionInstructions(input api.DescriptionInstructions) api.DescriptionInstructions {
	cloned := input
	cloned.Overrides = append([]api.DescriptionOverrideInput(nil), input.Overrides...)
	for index := range cloned.Overrides {
		cloned.Overrides[index].TrackerIDs = slices.Clone(input.Overrides[index].TrackerIDs)
	}
	cloned.QuestionnaireAnswers = make(map[api.TrackerID]map[string]string, len(input.QuestionnaireAnswers))
	for trackerID, answers := range input.QuestionnaireAnswers {
		clonedAnswers := make(map[string]string, len(answers))
		maps.Copy(clonedAnswers, answers)
		cloned.QuestionnaireAnswers[trackerID] = clonedAnswers
	}
	return cloned
}

// descriptionInstructionsWithTrackerInputs carries canonical local answers into
// retained description inputs, which also feed the reviewed upload payload.
func descriptionInstructionsWithTrackerInputs(input api.DescriptionInstructions, state *State) api.DescriptionInstructions {
	input = cloneDescriptionInstructions(input)
	if ref := state.Workflow.InputReadiness; ref != nil {
		for _, schema := range state.InputReadiness[ref.ID].Schemas {
			trackerID := api.TrackerID(strings.ToUpper(strings.TrimSpace(schema.Tracker)))
			for _, field := range schema.Fields {
				delete(input.QuestionnaireAnswers[trackerID], field.Key)
			}
		}
	}
	for trackerID, fields := range state.TrackerInputAnswers {
		if input.QuestionnaireAnswers[trackerID] == nil {
			input.QuestionnaireAnswers[trackerID] = make(map[string]string)
		}
		maps.Copy(input.QuestionnaireAnswers[trackerID], fields)
	}
	return input
}

func (m *Module) mutateDescriptionOverride(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	descriptionsRef api.DescriptionSetRef,
	groupKey string,
	source *string,
) (CommandResult, error) {
	if m.descriptionBuilder == nil {
		return CommandResult{}, fmt.Errorf("%w: description builder is unavailable", ErrInvalidTransition)
	}
	groupKey = strings.TrimSpace(groupKey)
	if groupKey == "" {
		return CommandResult{}, fmt.Errorf("%w: description group key is required", ErrInvalidTransition)
	}
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerProjections == nil || workflow.Dupes == nil || workflow.Media == nil ||
		workflow.Descriptions == nil || *workflow.Descriptions != descriptionsRef {
		return CommandResult{}, fmt.Errorf("%w: description revision is stale", ErrInvalidTransition)
	}
	current, currentOK := state.Descriptions[descriptionsRef.ID]
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[workflow.Dupes.ID]
	media, mediaOK := state.Media[workflow.Media.ID]
	if !currentOK || !projectionsOK || !dupesOK || !mediaOK || current.Revision != descriptionsRef.Revision ||
		projections.Revision != workflow.TrackerProjections.Revision || dupes.Revision != workflow.Dupes.Revision ||
		media.Revision != workflow.Media.Revision || current.Media == nil || *current.Media != *workflow.Media {
		return CommandResult{}, fmt.Errorf("%w: description dependencies are stale", ErrInvalidTransition)
	}
	targetIndex := -1
	for index := range current.Descriptions {
		if strings.EqualFold(strings.TrimSpace(current.Descriptions[index].GroupKey), groupKey) {
			targetIndex = index
			break
		}
	}
	if targetIndex < 0 {
		return CommandResult{}, fmt.Errorf("%w: description group is unavailable", ErrInvalidTransition)
	}
	privateInputs, err := m.private.Get(ownerID, workflow.ID, descriptionPrivateResourceID(current.ID), now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow load description inputs: %w", err)
	}
	instructions, ok := privateInputs.(api.DescriptionInstructions)
	if !ok {
		return CommandResult{}, ErrPrivateResourceUnavailable
	}
	target := current.Descriptions[targetIndex]
	instructions = cloneDescriptionInstructions(instructions)
	instructions.Overrides = editDescriptionOverrides(instructions.Overrides, target, source)
	if err := instructions.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow validate description override: %w", err)
	}

	privateMedia, err := m.private.Get(ownerID, workflow.ID, mediaPrivateResourceID(media.ID), now)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow load media artifacts for description override: %w", err)
	}
	privateMedia, err = m.descriptionResources(ctx, ownerID, state, privateMedia, now)
	if err != nil {
		return CommandResult{}, err
	}
	retainedHDRArtifacts := currentDescriptionHDRArtifacts(state)
	if len(retainedHDRArtifacts) > 0 {
		resources, wrapped := privateMedia.(DescriptionResources)
		if !wrapped {
			resources.Media = privateMedia
		}
		resources.HDRArtifacts = retainedHDRArtifacts
		privateMedia = resources
	}
	targets, err := resolveDownstreamTrackerSet(state, nil, downstreamStageDescriptions, now)
	if err != nil {
		return CommandResult{}, err
	}
	descriptionProjections := targets.Projections()
	rebuilt, err := m.descriptionBuilder.Build(
		ctx,
		projections.ReleaseRef,
		descriptionProjections,
		media,
		privateMedia,
		instructions,
		now,
	)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow rebuild description group: %w", err)
	}
	affectedTrackers := make(map[api.TrackerID]bool, len(target.TrackerIDs))
	// A split or merge can change both tracker membership and display keys.
	affectedGroups := map[string]bool{target.GroupKey: true}
	for groups := slices.Concat(current.Descriptions, rebuilt.Descriptions); len(groups) > 0; {
		remaining := slices.DeleteFunc(groups, func(desc api.RenderedDescription) bool {
			if !affectedGroups[desc.GroupKey] && !slices.ContainsFunc(desc.TrackerIDs, func(id api.TrackerID) bool {
				return affectedTrackers[id]
			}) {
				return false
			}
			affectedGroups[desc.GroupKey] = true
			for _, id := range desc.TrackerIDs {
				affectedTrackers[id] = true
			}
			return true
		})
		if len(remaining) == len(groups) {
			break
		}
		groups = remaining
	}

	var rebuiltTargets []api.RenderedDescription
	rebuiltTrackers := make(map[api.TrackerID]bool, len(affectedTrackers))
	for _, desc := range rebuilt.Descriptions {
		if !affectedGroups[desc.GroupKey] {
			continue
		}
		rebuiltTargets = append(rebuiltTargets, desc)
		for _, id := range desc.TrackerIDs {
			rebuiltTrackers[id] = true
		}
	}

	updated := current
	updated.HDRArtifacts = retainedHDRArtifacts
	updated.Descriptions = make([]api.RenderedDescription, 0, len(current.Descriptions))
	for index, desc := range current.Descriptions {
		switch {
		case !affectedGroups[desc.GroupKey]:
			updated.Descriptions = append(updated.Descriptions, desc)
		case slices.ContainsFunc(desc.TrackerIDs, func(id api.TrackerID) bool { return !rebuiltTrackers[id] }):
			return CommandResult{}, fmt.Errorf("release workflow rebuild description group: %w", ErrPrivateResourceUnavailable)
		case index == targetIndex:
			updated.Descriptions = append(updated.Descriptions, rebuiltTargets...)
		}
	}
	updated.InputFingerprint = rebuilt.InputFingerprint
	updated.TemplateFingerprint = rebuilt.TemplateFingerprint
	updated.TrackerApproval = targets.TrackerApproval()
	for trackerID := range affectedTrackers {
		delete(updated.HDRArtifacts, trackerID)
		if artifacts := rebuilt.HDRArtifacts[trackerID]; len(artifacts) > 0 {
			if updated.HDRArtifacts == nil {
				updated.HDRArtifacts = make(map[api.TrackerID][]api.HDRArtifactEvidence)
			}
			updated.HDRArtifacts[trackerID] = artifacts
		}
	}
	updated.TrackerResults = make([]api.DescriptionTrackerResult, 0, len(current.TrackerResults))
	for _, result := range current.TrackerResults {
		if !affectedTrackers[result.TrackerID] {
			updated.TrackerResults = append(updated.TrackerResults, result)
		}
	}
	for _, result := range rebuilt.TrackerResults {
		if affectedTrackers[result.TrackerID] {
			updated.TrackerResults = append(updated.TrackerResults, result)
		}
	}
	updated.Failures = make([]api.WorkflowFailure, 0, len(current.Failures)+len(rebuilt.Failures))
	for _, failure := range current.Failures {
		if !affectedTrackers[failure.TrackerID] {
			updated.Failures = append(updated.Failures, failure)
		}
	}
	for _, failure := range rebuilt.Failures {
		if affectedTrackers[failure.TrackerID] {
			updated.Failures = append(updated.Failures, failure)
		}
	}
	updated.RequiredActions = nil
	switch {
	case len(updated.Descriptions) == 0 && len(updated.Failures) > 0:
		updated.Status = api.StageStatusFailed
	case len(updated.Descriptions) == 0:
		updated.Status = api.StageStatusSkipped
	case len(updated.Failures) > 0:
		updated.Status = api.StageStatusBlocked
	default:
		updated.Status = api.StageStatusCompleted
	}
	if err := validateDescriptionBuild(descriptionProjections, updated); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow validate description group mutation: %w", err)
	}
	result, err := m.publishDescriptions(ownerID, state, nextRevision, now, descriptionsPublication{Snapshot: updated})
	if err != nil {
		return CommandResult{}, err
	}
	if result.Descriptions != nil {
		if err := m.private.Put(
			ownerID,
			workflow.ID,
			descriptionPrivateResourceID(result.Descriptions.ID),
			instructions,
			now.Add(24*time.Hour),
		); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow retain mutated description inputs: %w", err)
		}
	}
	return result, nil
}

func editDescriptionOverrides(overrides []api.DescriptionOverrideInput, target api.RenderedDescription, source *string) []api.DescriptionOverrideInput {
	retained := make([]api.DescriptionOverrideInput, 0, len(overrides)+1)
	for _, override := range overrides {
		if len(override.TrackerIDs) == 0 {
			if strings.EqualFold(strings.TrimSpace(override.GroupKey), strings.TrimSpace(target.GroupKey)) {
				continue
			}
		} else {
			override.TrackerIDs = slices.DeleteFunc(slices.Clone(override.TrackerIDs), func(id api.TrackerID) bool {
				return slices.Contains(target.TrackerIDs, api.TrackerID(strings.ToUpper(strings.TrimSpace(string(id)))))
			})
			if len(override.TrackerIDs) == 0 {
				continue
			}
		}
		retained = append(retained, override)
	}
	if source == nil {
		return retained
	}
	key := target.GroupKey
	// A retained override can still own the display key for other trackers.
	base, _, _ := strings.Cut(key, "|")
	for variant := 2; slices.ContainsFunc(retained, func(override api.DescriptionOverrideInput) bool {
		return strings.EqualFold(strings.TrimSpace(override.GroupKey), strings.TrimSpace(key))
	}); variant++ {
		key = fmt.Sprintf("%s|variant:%d|global", base, variant)
	}
	// The asset selector breaks equally specific matches in input order.
	return slices.Insert(retained, 0, api.DescriptionOverrideInput{
		GroupKey:   key,
		TrackerIDs: slices.Clone(target.TrackerIDs),
		Source:     *source,
		Final:      true,
	})
}

func validateDescriptionBuild(projections api.TrackerReleaseProjectionSet, snapshot api.DescriptionSet) error {
	projected := make(map[api.TrackerID]api.TrackerReleaseProjection, len(projections.Projections))
	covered := make(map[api.TrackerID]struct{}, len(projections.Projections))
	failed := make(map[api.TrackerID]struct{}, len(snapshot.Failures))
	for _, projection := range projections.Projections {
		projected[projection.TrackerID] = projection
	}
	for _, failure := range snapshot.Failures {
		if failure.TrackerID != "" {
			failed[failure.TrackerID] = struct{}{}
		}
	}
	for _, rendered := range snapshot.Descriptions {
		if len(rendered.TrackerIDs) == 0 {
			return fmt.Errorf("description group %s has no projected trackers", rendered.GroupKey)
		}
		baseGroup := strings.TrimSpace(strings.SplitN(rendered.GroupKey, "|", 2)[0])
		for _, trackerID := range rendered.TrackerIDs {
			projection, ok := projected[trackerID]
			if !ok {
				return fmt.Errorf("description group %s references unprojected tracker %s", rendered.GroupKey, trackerID)
			}
			if !projection.Artifacts.Description {
				return fmt.Errorf("description group %s references tracker %s that does not consume descriptions", rendered.GroupKey, trackerID)
			}
			if projection.DescriptionGroup != "" && !strings.EqualFold(strings.TrimSpace(projection.DescriptionGroup), baseGroup) {
				return fmt.Errorf(
					"description group %s mismatches projected group %s for tracker %s",
					rendered.GroupKey,
					projection.DescriptionGroup,
					trackerID,
				)
			}
			if _, duplicate := covered[trackerID]; duplicate {
				return fmt.Errorf("tracker %s appears in more than one description group", trackerID)
			}
			covered[trackerID] = struct{}{}
		}
	}
	if len(snapshot.TrackerResults) > 0 {
		results := make(map[api.TrackerID]api.DescriptionTrackerResult, len(snapshot.TrackerResults))
		for _, result := range snapshot.TrackerResults {
			projection, ok := projected[result.TrackerID]
			if !ok || !projection.Artifacts.Description {
				return fmt.Errorf("description result references unprojected tracker %s", result.TrackerID)
			}
			if _, duplicate := results[result.TrackerID]; duplicate {
				return fmt.Errorf("tracker %s has more than one description result", result.TrackerID)
			}
			results[result.TrackerID] = result
		}
		for _, projection := range projections.Projections {
			if !projection.Artifacts.Description {
				continue
			}
			result, ok := results[projection.TrackerID]
			if !ok {
				return fmt.Errorf("descriptions omit tracker result %s", projection.TrackerID)
			}
			_, hasDescription := covered[projection.TrackerID]
			_, hasFailure := failed[projection.TrackerID]
			switch result.Status {
			case api.StageStatusCompleted:
				if !hasDescription || hasFailure {
					return fmt.Errorf("completed description result is inconsistent for tracker %s", projection.TrackerID)
				}
			case api.StageStatusSkipped:
				if hasDescription || hasFailure {
					return fmt.Errorf("skipped description result is inconsistent for tracker %s", projection.TrackerID)
				}
			case api.StageStatusFailed:
				if hasDescription || !hasFailure {
					return fmt.Errorf("failed description result is inconsistent for tracker %s", projection.TrackerID)
				}
			case api.StageStatusPending, api.StageStatusQueued, api.StageStatusReady, api.StageStatusBlocked, api.StageStatusStale,
				api.StageStatusPartial, api.StageStatusRunning, api.StageStatusExecuted, api.StageStatusInterrupted, api.StageStatusCanceled,
				api.StageStatusUnavailable, "":
				return fmt.Errorf("tracker %s has invalid description result status %q", projection.TrackerID, result.Status)
			default:
				return fmt.Errorf("tracker %s has invalid description result status %q", projection.TrackerID, result.Status)
			}
		}
		return nil
	}
	if snapshot.Status == api.StageStatusCompleted {
		for _, projection := range projections.Projections {
			if !projection.Artifacts.Description {
				continue
			}
			if _, ok := covered[projection.TrackerID]; !ok {
				if _, failedOK := failed[projection.TrackerID]; !failedOK {
					return fmt.Errorf("completed descriptions omit tracker %s", projection.TrackerID)
				}
			}
		}
	}
	return nil
}

func (m *Module) publishDescriptions(
	_ string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command descriptionsPublication,
) (CommandResult, error) {
	workflow := state.Workflow
	if workflow.Release == nil || workflow.TrackerProjections == nil {
		return CommandResult{}, fmt.Errorf("%w: description dependencies are incomplete", ErrInvalidTransition)
	}
	id, err := m.newID("descriptions")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := command.Snapshot
	snapshot.ID = api.DescriptionSetID(id)
	snapshot.WorkflowID = workflow.ID
	snapshot.Revision = nextRevision
	snapshot.Release = *workflow.Release
	release := state.Releases[workflow.Release.ID]
	snapshot.ReleaseRef = api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation}
	snapshot.ProjectionSet = *workflow.TrackerProjections
	snapshot.Media = workflow.Media
	snapshot.CreatedAt = now
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish descriptions: %w", err)
	}
	state.Descriptions[snapshot.ID] = snapshot
	state.Workflow.Descriptions = &api.DescriptionSetRef{ID: snapshot.ID, Revision: snapshot.Revision}
	invalidateUploadPlan(&state.Workflow)
	setWorkflowStageStatus(&state.Workflow, snapshot.Status, snapshot.RequiredActions, snapshot.Failures)
	return CommandResult{Descriptions: &snapshot}, nil
}

type preparedUploads struct {
	projections  api.TrackerReleaseProjectionSet
	dupes        api.DupeAssessment
	media        api.MediaArtifactSet
	descriptions api.DescriptionSet
	trackerIDs   []api.TrackerID
	plan         api.UploadPlan
	execution    RetainedUploadExecution
	dryRun       bool
}

func (p *preparedUploads) Release() error {
	if p == nil || p.execution == nil {
		return nil
	}
	err := p.execution.Release()
	p.execution = nil
	if err != nil {
		return fmt.Errorf("release retained upload execution: %w", err)
	}
	return nil
}

func (m *Module) prepareUploads(
	ctx context.Context,
	ownerID string,
	state *State,
	options UploadPlanBuildOptions,
	now time.Time,
) (preparedUploads, error) {
	if m.uploadPlanBuilder == nil {
		return preparedUploads{}, fmt.Errorf("%w: upload execution builder is unavailable", ErrInvalidTransition)
	}
	workflow := state.Workflow
	if workflow.TrackerProjections == nil || workflow.Dupes == nil || workflow.Media == nil || workflow.Descriptions == nil {
		return preparedUploads{}, fmt.Errorf("%w: upload dependencies are incomplete", ErrInvalidTransition)
	}
	projections, projectionsOK := state.Projections[workflow.TrackerProjections.ID]
	dupes, dupesOK := state.Dupes[workflow.Dupes.ID]
	media, mediaOK := state.Media[workflow.Media.ID]
	descriptions, descriptionsOK := state.Descriptions[workflow.Descriptions.ID]
	if !projectionsOK || !dupesOK || !mediaOK || !descriptionsOK ||
		projections.Revision != workflow.TrackerProjections.Revision || dupes.Revision != workflow.Dupes.Revision ||
		media.Revision != workflow.Media.Revision || descriptions.Revision != workflow.Descriptions.Revision ||
		dupes.ProjectionSet != *workflow.TrackerProjections || media.ProjectionSet != *workflow.TrackerProjections ||
		descriptions.ProjectionSet != *workflow.TrackerProjections || descriptions.Media == nil || *descriptions.Media != *workflow.Media ||
		(projections.Status != api.StageStatusReady && !diagnosticProjectionsReady(projections)) || !dupesAllowContinuation(&projections, &dupes) || !dupes.ExpiresAt.After(now) ||
		!stageSucceeded(media.Status) ||
		!descriptionsHaveViableTracker(&descriptions) {
		return preparedUploads{}, fmt.Errorf("%w: upload dependencies are stale or not ready", ErrInvalidTransition)
	}
	targets, err := resolveDownstreamTrackerSet(state, options.TrackerIDs, downstreamStageUpload, now)
	if err != nil {
		return preparedUploads{}, err
	}
	if !trackerApprovalRefsEqual(media.TrackerApproval, targets.TrackerApproval()) ||
		!trackerApprovalRefsEqual(descriptions.TrackerApproval, targets.TrackerApproval()) {
		return preparedUploads{}, fmt.Errorf("%w: upload tracker authority lineage is stale", ErrInvalidTransition)
	}
	projections = targets.Projections()
	options.TrackerIDs = targets.TrackerIDs()
	options.TrackerApproval = targets.TrackerApproval()
	options.AuthorityFingerprint = targets.authority
	inputFingerprint, err := m.uploadPlanBuilder.Fingerprint(ctx, projections, dupes, media, descriptions, options)
	if err != nil {
		return preparedUploads{}, fmt.Errorf("release workflow fingerprint upload execution: %w", err)
	}
	privateDupes, err := m.private.Get(ownerID, workflow.ID, dupePrivateResourceID(dupes.ID), now)
	if err != nil {
		return preparedUploads{}, fmt.Errorf("release workflow load duplicate evidence for upload: %w", err)
	}
	privateMedia, err := m.private.Get(ownerID, workflow.ID, mediaPrivateResourceID(media.ID), now)
	if err != nil {
		return preparedUploads{}, fmt.Errorf("release workflow load media for upload: %w", err)
	}
	privateDescriptions, err := m.private.Get(ownerID, workflow.ID, descriptionPrivateResourceID(descriptions.ID), now)
	if err != nil {
		return preparedUploads{}, fmt.Errorf("release workflow load description inputs for upload: %w", err)
	}
	privateMedia = screenshotDescriptionResources(state, privateMedia)
	plan, execution, err := m.uploadPlanBuilder.Build(
		ctx,
		projections,
		dupes,
		privateDupes,
		media,
		privateMedia,
		descriptions,
		privateDescriptions,
		options,
		now,
	)
	if err != nil {
		return preparedUploads{}, fmt.Errorf("release workflow prepare uploads: %w", err)
	}
	if execution == nil {
		return preparedUploads{}, errors.New("release workflow prepare uploads: retained execution is required")
	}
	plan.TrackerApproval = options.TrackerApproval
	if err := validateUploadPlanBuild(projections, inputFingerprint, plan); err != nil {
		_ = execution.Release()
		return preparedUploads{}, fmt.Errorf("release workflow prepare uploads: %w", err)
	}
	return preparedUploads{
		projections:  projections,
		dupes:        dupes,
		media:        media,
		descriptions: descriptions,
		trackerIDs:   targets.TrackerIDs(),
		plan:         plan,
		execution:    execution,
		dryRun:       options.DryRun,
	}, nil
}

func trackerApprovalRefsEqual(left, right *api.TrackerApprovalSnapshotRef) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func validateUploadPlanBuild(
	projections api.TrackerReleaseProjectionSet,
	inputFingerprint api.WorkflowFingerprint,
	plan api.UploadPlan,
) error {
	if plan.InputFingerprint != inputFingerprint {
		return errors.New("input fingerprint mismatch")
	}
	if len(plan.Trackers) != len(projections.Projections) {
		return errors.New("upload plan must contain one tracker result per downstream projection")
	}
	projectionByTracker := make(map[api.TrackerID]api.TrackerReleaseProjection, len(projections.Projections))
	for _, projection := range projections.Projections {
		projectionByTracker[projection.TrackerID] = projection
	}
	seen := make(map[api.TrackerID]struct{}, len(plan.Trackers))
	for index, tracker := range plan.Trackers {
		projection, ok := projectionByTracker[tracker.TrackerID]
		if !ok {
			return fmt.Errorf("upload plan includes unselected tracker %s", tracker.TrackerID)
		}
		if _, ok := seen[tracker.TrackerID]; ok {
			return fmt.Errorf("upload plan contains duplicate tracker %s", tracker.TrackerID)
		}
		if tracker.TrackerID != projections.Projections[index].TrackerID {
			return errors.New("upload plan tracker order does not match downstream authority")
		}
		seen[tracker.TrackerID] = struct{}{}
		if tracker.UploadReleaseName != projection.UploadReleaseName || tracker.Taxonomy != projection.Taxonomy ||
			tracker.DescriptionGroup != projection.DescriptionGroup {
			return fmt.Errorf("upload plan semantic projection mismatch for tracker %s", tracker.TrackerID)
		}
	}
	return nil
}

func (m *Module) dryRunUploads(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command DryRunUploadsCommand,
) (CommandResult, error) {
	if m.liveTest != nil {
		command.NoSeed = true
	}
	prepared, err := m.prepareUploads(
		ctx,
		ownerID,
		state,
		UploadPlanBuildOptions{
			DryRun:     true,
			ReviewOnly: command.ReviewOnly,
			NoSeed:     command.NoSeed,
			TrackerIDs: command.TrackerIDs,
		},
		now,
	)
	if err != nil {
		return CommandResult{}, err
	}
	retained := false
	defer func() {
		if !retained {
			_ = prepared.Release()
		}
	}()
	uploadActions, err := m.stampUploadPlanActions(prepared.plan, nextRevision, now)
	if err != nil {
		return CommandResult{}, err
	}
	reports := uploadDryRunReports(prepared.plan.Trackers)
	succeededCount, failedCount, skippedCount, status := reduceUploadDryRunReports(reports)
	id, err := m.newID("upload_dry_run")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := api.UploadDryRunResult{
		ExplicitDryRun:           !command.ReviewOnly,
		ID:                       api.UploadDryRunResultID(id),
		WorkflowID:               state.Workflow.ID,
		Revision:                 nextRevision,
		ProjectionSet:            api.TrackerReleaseProjectionSetRef{ID: prepared.projections.ID, Revision: prepared.projections.Revision},
		Dupes:                    api.DupeAssessmentRef{ID: prepared.dupes.ID, Revision: prepared.dupes.Revision},
		TrackerApproval:          prepared.plan.TrackerApproval,
		Media:                    api.MediaArtifactSetRef{ID: prepared.media.ID, Revision: prepared.media.Revision},
		Descriptions:             api.DescriptionSetRef{ID: prepared.descriptions.ID, Revision: prepared.descriptions.Revision},
		InputFingerprint:         prepared.plan.InputFingerprint,
		NoSeed:                   command.NoSeed,
		ClientInjectionRequested: !command.ReviewOnly && !command.NoSeed,
		TrackerIDs:               append([]api.TrackerID(nil), prepared.trackerIDs...),
		Reports:                  reports,
		SucceededCount:           succeededCount,
		FailedCount:              failedCount,
		SkippedCount:             skippedCount,
		Status:                   status,
		CreatedAt:                now,
	}
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish upload dry run: %w", err)
	}
	reconcileActions, reconcileFailures, err := m.reconcileActionsForDryRun(snapshot, nextRevision, now)
	if err != nil {
		return CommandResult{}, err
	}
	actions := slices.Concat(uploadActions, reconcileActions)
	var expiredTrackers []api.TrackerID
	var expiredFailures []api.WorkflowFailure
	for _, tracker := range prepared.plan.Trackers {
		expiredTrackers, expiredFailures = appendExpiredRuleFailures(expiredTrackers, expiredFailures, tracker.TrackerID, tracker.Failures)
	}
	if len(expiredTrackers) > 0 {
		if prior := state.Workflow.DryRun; prior != nil {
			m.private.Delete(ownerID, state.Workflow.ID, uploadPlanPrivateResourceID(prior.ID))
		}
		state.DryRuns[snapshot.ID] = snapshot
		state.Workflow.DryRun = &api.UploadDryRunResultRef{ID: snapshot.ID, Revision: snapshot.Revision}
		staleProjections := markStaleTrackerProjections(state, expiredTrackers, nextRevision, now, false)
		if state.Workflow.UploadResult == nil {
			setWorkflowStageStatus(&state.Workflow, api.StageStatusStale, reconcileActions, slices.Concat(reconcileFailures, expiredFailures))
		}
		return CommandResult{DryRun: &snapshot, Projections: staleProjections}, nil
	}
	if err := m.private.Put(
		ownerID,
		state.Workflow.ID,
		uploadPlanPrivateResourceID(snapshot.ID),
		&prepared,
		prepared.plan.ExpiresAt,
	); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow retain exact upload plan: %w", err)
	}
	if prior := state.Workflow.DryRun; prior != nil && prior.ID != snapshot.ID {
		m.private.Delete(ownerID, state.Workflow.ID, uploadPlanPrivateResourceID(prior.ID))
	}
	retained = true
	state.DryRuns[snapshot.ID] = snapshot
	state.Workflow.DryRun = &api.UploadDryRunResultRef{ID: snapshot.ID, Revision: snapshot.Revision}
	if state.Workflow.UploadResult == nil {
		setWorkflowStageStatus(&state.Workflow, snapshot.Status, actions, reconcileFailures)
		if len(actions) > 0 {
			state.Workflow.Status = api.WorkflowStatusBlocked
		}
	}
	return CommandResult{DryRun: &snapshot}, nil
}

func (m *Module) resolveTrackerPreparationAction(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	action api.RequiredAction,
	answer api.RequiredActionAnswer,
) (CommandResult, error) {
	if answer.Confirmed == nil || answer.TextValue != nil || len(answer.SelectedValues) > 0 {
		return CommandResult{}, fmt.Errorf("%w: tracker preparation requires an explicit decision", ErrInvalidTransition)
	}
	if action.TrackerID == "" || state.Workflow.DryRun == nil {
		return CommandResult{}, fmt.Errorf("%w: retained tracker preparation is unavailable", ErrInvalidTransition)
	}
	ref := *state.Workflow.DryRun
	prior, ok := state.DryRuns[ref.ID]
	if !ok || prior.Revision != ref.Revision {
		return CommandResult{}, fmt.Errorf("%w: retained upload dry run is stale", ErrInvalidTransition)
	}
	operationID, _ := ctx.Value(operationExecutionContextKey{}).(api.WorkflowOperationID)
	if prior.ClientInjectionRequested {
		if _, ok := api.WorkflowExternalEffectReporterFromContext(ctx); !ok || operationID == "" {
			return CommandResult{}, fmt.Errorf("%w: preparation client injection requires a durable workflow operation", ErrInvalidTransition)
		}
	}
	resourceID := uploadPlanPrivateResourceID(ref.ID)
	value, err := m.private.Consume(ownerID, state.Workflow.ID, resourceID, now)
	if errors.Is(err, ErrPrivateResourceUnavailable) || errors.Is(err, ErrPrivateResourceConsumed) {
		return m.requireFreshDryRunPreparation(state, prior, nextRevision, now)
	}
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve tracker preparation: %w", err)
	}
	prepared, ok := value.(*preparedUploads)
	if !ok || prepared == nil || prepared.execution == nil || !prepared.dryRun || !prepared.plan.ExpiresAt.After(now) {
		releasePrivateResource(value)
		return CommandResult{}, fmt.Errorf("%w: retained tracker preparation has invalid private authority", ErrInvalidTransition)
	}
	restore := true
	resolved := false
	defer func() {
		switch {
		case restore && !resolved:
			_ = m.private.Put(ownerID, state.Workflow.ID, resourceID, prepared, prepared.plan.ExpiresAt)
		case restore:
			_ = prepared.Release()
		}
	}()
	continuation, canInject := prepared.execution.(ResolvedDryRunClientInjection)
	if prior.ClientInjectionRequested && !canInject {
		return CommandResult{}, fmt.Errorf("%w: retained plan cannot continue client injection after a durable decision", ErrInvalidTransition)
	}
	tracker, err := prepared.execution.ResolveAction(ctx, action.TrackerID, action.Kind, *answer.Confirmed)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow resolve tracker preparation: %w", err)
	}
	resolved = true
	index := slices.IndexFunc(prepared.plan.Trackers, func(candidate api.UploadPlanTracker) bool {
		return candidate.TrackerID == action.TrackerID
	})
	if index < 0 || tracker.TrackerID != action.TrackerID {
		return CommandResult{}, fmt.Errorf("%w: resolved tracker preparation does not match the action", ErrInvalidTransition)
	}
	var effect api.WorkflowExternalEffect
	if prior.ClientInjectionRequested {
		effect, _ = continuation.DryRunInjectionEffect(tracker.TrackerID)
	}
	prepared.plan.Trackers[index] = tracker
	prepared.plan.Revision = nextRevision
	refreshDecisionPlanStatus(&prepared.plan)
	uploadActions, err := m.stampUploadPlanActions(prepared.plan, nextRevision, now)
	if err != nil {
		return CommandResult{}, err
	}
	reports := uploadDryRunReports(prepared.plan.Trackers)
	succeededCount, failedCount, skippedCount, status := reduceUploadDryRunReports(reports)
	id, err := m.newID("upload_dry_run")
	if err != nil {
		return CommandResult{}, err
	}
	snapshot := prior
	snapshot.ID = api.UploadDryRunResultID(id)
	snapshot.Revision = nextRevision
	snapshot.Reports = reports
	snapshot.SucceededCount = succeededCount
	snapshot.FailedCount = failedCount
	snapshot.SkippedCount = skippedCount
	snapshot.Status = status
	snapshot.CreatedAt = now
	if err := snapshot.Validate(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow publish resolved upload dry run: %w", err)
	}
	reconcileActions, reconcileFailures, err := m.reconcileActionsForDryRun(snapshot, nextRevision, now)
	if err != nil {
		return CommandResult{}, err
	}
	if err := m.private.Put(
		ownerID,
		state.Workflow.ID,
		uploadPlanPrivateResourceID(snapshot.ID),
		prepared,
		prepared.plan.ExpiresAt,
	); err != nil {
		logging.FromContext(ctx, m.logger).Warnf("releaseworkflow: stage=dry_run_decision state=plan_retention_failed")
		return m.requireFreshDryRunPreparation(state, prior, nextRevision, now)
	}
	restore = false
	state.DryRuns[snapshot.ID] = snapshot
	state.Workflow.DryRun = &api.UploadDryRunResultRef{ID: snapshot.ID, Revision: snapshot.Revision}
	if effect.SemanticFingerprint != "" {
		state.PendingDryRunInjection = &pendingDryRunInjection{
			Ref:         *state.Workflow.DryRun,
			TrackerID:   tracker.TrackerID,
			OperationID: operationID,
			Effect:      effect,
		}
	}
	setWorkflowStageStatus(&state.Workflow, snapshot.Status, slices.Concat(uploadActions, reconcileActions), reconcileFailures)
	return CommandResult{DryRun: &snapshot}, nil
}

// requireFreshDryRunPreparation replaces questions backed by a lost private plan
// without clearing reconciliation for any earlier external effect.
func (m *Module) requireFreshDryRunPreparation(
	state *State, prior api.UploadDryRunResult, revision api.WorkflowRevision, now time.Time,
) (CommandResult, error) {
	actions, failures, err := m.reconcileActionsForDryRun(prior, revision, now)
	if err != nil {
		return CommandResult{}, err
	}
	id, err := m.newID("action")
	if err != nil {
		return CommandResult{}, err
	}
	actions = append(actions, api.RequiredAction{
		ID:               api.RequiredActionID(id),
		Kind:             api.RequiredActionReprepare,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: revision,
		Prompt:           "The exact dry-run plan is no longer available. Prepare again to continue.",
		CreatedAt:        now,
	})
	state.Workflow.DryRun = nil
	setWorkflowStageStatus(&state.Workflow, api.StageStatusBlocked, actions, failures)
	return CommandResult{}, nil
}

// stampUploadPlanActions prepares tracker actions for workflow presentation.
// It assigns missing IDs and expiry while resetting status, revision, and creation time.
func (m *Module) stampUploadPlanActions(
	plan api.UploadPlan,
	revision api.WorkflowRevision,
	now time.Time,
) ([]api.RequiredAction, error) {
	var actions []api.RequiredAction
	for _, tracker := range plan.Trackers {
		for _, action := range tracker.RequiredActions {
			action.TrackerID = tracker.TrackerID
			if action.ID == "" {
				id, err := m.newID("action")
				if err != nil {
					return nil, err
				}
				action.ID = api.RequiredActionID(id)
			}
			action.Status = api.RequiredActionStatusPending
			action.WorkflowRevision = revision
			action.CreatedAt = now
			if action.ExpiresAt == nil {
				expiresAt := plan.ExpiresAt
				action.ExpiresAt = &expiresAt
			}
			actions = append(actions, action)
		}
	}
	return actions, nil
}

func (m *Module) reconcileActionsForDryRun(
	snapshot api.UploadDryRunResult,
	revision api.WorkflowRevision,
	now time.Time,
) ([]api.RequiredAction, []api.WorkflowFailure, error) {
	var actions []api.RequiredAction
	var failures []api.WorkflowFailure
	for _, report := range snapshot.Reports {
		for _, failure := range report.Failures {
			if failure.Failure.Code != api.OperationFailureUnknownOutcome {
				continue
			}
			action, err := m.newReconcileAction(
				revision,
				now,
				report.TrackerID,
				api.WorkflowExternalEffectClientInjection,
				failure.Resource,
				"Verify that the client injection did not complete before preparing and reviewing a replacement exact upload plan.",
			)
			if err != nil {
				return nil, nil, err
			}
			actions = append(actions, action)
			failures = append(failures, failure)
		}
	}
	return actions, failures, nil
}

func uploadDryRunReports(trackers []api.UploadPlanTracker) []api.TrackerDryRunReport {
	reports := make([]api.TrackerDryRunReport, 0, len(trackers))
	for _, tracker := range trackers {
		status := api.StageStatusCompleted
		failures := append([]api.WorkflowFailure(nil), tracker.Failures...)
		switch {
		case tracker.ClientInjectionStatus == api.StageStatusPending || slices.ContainsFunc(tracker.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionResolveTrackerPreparation
		}):
			status = api.StageStatusBlocked
		case tracker.Status == api.StageStatusSkipped:
			status = api.StageStatusSkipped
		case tracker.Status != api.StageStatusReady || tracker.ClientInjectionStatus == api.StageStatusFailed || len(failures) > 0:
			status = api.StageStatusFailed
			if len(failures) == 0 {
				message := uploadDryRunFailureMessage(tracker)
				code := tracker.ClientFailureCode
				if code == "" {
					code = api.OperationFailureMissingPreparedTracker
				}
				operation := api.OperationKindUploadDryRun
				resource := ""
				if code == api.OperationFailureUnknownOutcome {
					operation = api.OperationKindClientInjection
					resource = "dry-run:" + string(tracker.TrackerID)
				}
				failures = append(failures, api.WorkflowFailure{
					Failure: api.OperationFailure{
						Code:      code,
						Operation: operation,
						Message:   message,
						Recovery:  api.OperationRecoveryRetry,
					},
					TrackerID: tracker.TrackerID,
					Resource:  resource,
				})
			}
		}
		reports = append(reports, api.TrackerDryRunReport{
			TrackerID:           tracker.TrackerID,
			DisplayName:         tracker.DisplayName,
			UploadReleaseName:   tracker.UploadReleaseName,
			Status:              status,
			Endpoint:            tracker.Endpoint,
			EditionFeatures:     slices.Clone(tracker.EditionFeatures),
			Fields:              append([]api.UploadPlanField(nil), tracker.Fields...),
			Files:               append([]api.UploadPlanFile(nil), tracker.Files...),
			PreparedOperationID: tracker.PreparedOperationID,
			TorrentArtifactID:   tracker.TorrentArtifactID,
			TorrentFingerprint:  tracker.TorrentFingerprint,
			SemanticFingerprint: tracker.SemanticFingerprint,
			Questionnaire:       append([]api.TrackerQuestionnaireRequirement(nil), tracker.Questionnaire...),
			ClientInjection: api.ClientInjectionOutcome{
				Status:  tracker.ClientInjectionStatus,
				Message: tracker.ClientInjectionMessage,
			},
			Warnings: append([]string(nil), tracker.Warnings...),
			Failures: failures,
		})
	}
	for reportIndex := range reports {
		for fieldIndex := range reports[reportIndex].Questionnaire {
			field := &reports[reportIndex].Questionnaire[fieldIndex]
			field.Options = slices.Clone(field.Options)
		}
	}
	return reports
}

func reduceUploadDryRunReports(reports []api.TrackerDryRunReport) (int, int, int, api.StageStatus) {
	var succeeded, failed, skipped int
	blocked := false
	for _, report := range reports {
		switch report.Status {
		case api.StageStatusCompleted:
			succeeded++
		case api.StageStatusFailed:
			failed++
		case api.StageStatusSkipped:
			skipped++
		case api.StageStatusBlocked:
			blocked = true
		case api.StageStatusPending, api.StageStatusQueued, api.StageStatusReady, api.StageStatusStale,
			api.StageStatusPartial, api.StageStatusRunning, api.StageStatusExecuted, api.StageStatusInterrupted, api.StageStatusCanceled,
			api.StageStatusUnavailable, "":
		}
	}
	switch {
	case blocked:
		return succeeded, failed, skipped, api.StageStatusBlocked
	case succeeded > 0 && failed > 0:
		return succeeded, failed, skipped, api.StageStatusPartial
	case failed > 0:
		return succeeded, failed, skipped, api.StageStatusFailed
	case succeeded > 0:
		return succeeded, failed, skipped, api.StageStatusCompleted
	default:
		return succeeded, failed, skipped, api.StageStatusSkipped
	}
}

func uploadDryRunFailureMessage(tracker api.UploadPlanTracker) string {
	if tracker.Status != api.StageStatusReady {
		for _, warning := range tracker.Warnings {
			if message := strings.TrimSpace(logging.SanitizeMessage(warning)); message != "" {
				return message
			}
		}
	}
	if tracker.ClientInjectionStatus == api.StageStatusFailed {
		if message := strings.TrimSpace(logging.SanitizeMessage(tracker.ClientInjectionMessage)); message != "" {
			return message
		}
	}
	return "Tracker dry run did not complete. Review the retained report and retry."
}

func (m *Module) executeUploads(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ExecuteUploadsCommand,
) (CommandResult, error) {
	if state.Workflow.UploadResult != nil {
		return CommandResult{}, fmt.Errorf("%w: upload already has a retained result; retry failed trackers or change workflow inputs", ErrInvalidTransition)
	}
	intent := api.WorkflowIntent{Interaction: command.Interaction}
	if slices.ContainsFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
		return (action.Kind == api.RequiredActionAuthorizeRules || action.Kind == api.RequiredActionResolveTrackerPreparation) &&
			action.Status == api.RequiredActionStatusPending &&
			uploadTrackerSelected(action.TrackerID, command.TrackerIDs) &&
			!continuationUnattendedSkipsTrackerAction(intent, action)
	}) {
		return CommandResult{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureConfirmationRequired,
			Operation: api.OperationKindUploadExecute,
			Message:   "Upload requires resolution of a pending tracker decision.",
			Recovery:  api.OperationRecoveryConfirm,
		}, ErrInvalidTransition)
	}
	prepared, err := m.preparedUploadsForExecution(ctx, ownerID, state, command.NoSeed, command.TrackerIDs, now)
	if err != nil {
		return CommandResult{}, err
	}
	defer func() { _ = prepared.Release() }()
	skipUnattendedUploadTrackers(&prepared.plan, command)
	if slices.ContainsFunc(prepared.plan.Trackers, func(tracker api.UploadPlanTracker) bool {
		return uploadTrackerSelected(tracker.TrackerID, command.TrackerIDs) && len(tracker.RequiredActions) > 0
	}) && state.Workflow.DryRun == nil {
		return CommandResult{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureConfirmationRequired,
			Operation: api.OperationKindUploadExecute,
			Message:   "Prepare and review the upload before confirming its tracker preparation result.",
			Recovery:  api.OperationRecoveryReviewAgain,
		}, ErrInvalidTransition)
	}
	trackerIDs, err := validateUploadExecutionTrackerIDs(prepared.plan.Trackers, command.TrackerIDs)
	if err != nil {
		var expiredTrackers []api.TrackerID
		var expiredFailures []api.WorkflowFailure
		for _, tracker := range prepared.plan.Trackers {
			if !uploadTrackerSelected(tracker.TrackerID, command.TrackerIDs) {
				continue
			}
			expiredTrackers, expiredFailures = appendExpiredRuleFailures(expiredTrackers, expiredFailures, tracker.TrackerID, tracker.Failures)
		}
		if len(expiredTrackers) > 0 {
			staleProjections := markStaleTrackerProjections(state, expiredTrackers, nextRevision, now, true)
			setWorkflowStageStatus(&state.Workflow, api.StageStatusStale, nil, expiredFailures)
			failure := expiredFailures[0].Failure
			failure.Operation = api.OperationKindUploadExecute
			return CommandResult{Projections: staleProjections}, api.NewOperationError(failure, err)
		}
		return CommandResult{}, err
	}
	var results []api.UploadTrackerResult
	var executionErr error
	if len(trackerIDs) > 0 {
		results, executionErr = prepared.execution.Execute(ctx, trackerIDs)
	}
	results = completeUploadExecutionResults(prepared.plan.Trackers, results, executionErr, trackerIDs)
	authority := prepared.execution.RegisteredArtifactAuthority()
	return m.publishUploadResult(ctx, ownerID, state, nextRevision, now, prepared, results, authority)
}

func uploadTrackerSelected(trackerID api.TrackerID, requested []api.TrackerID) bool {
	if trackerID == "" || len(requested) == 0 {
		return true
	}
	trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
	return slices.Contains(normalizeContinuationTrackerIDs(requested), trackerID)
}

func skipUnattendedUploadTrackers(plan *api.UploadPlan, command ExecuteUploadsCommand) {
	intent := api.WorkflowIntent{Interaction: command.Interaction}
	for index := range plan.Trackers {
		tracker := &plan.Trackers[index]
		if !uploadTrackerSelected(tracker.TrackerID, command.TrackerIDs) || !slices.ContainsFunc(tracker.RequiredActions, func(action api.RequiredAction) bool {
			action.TrackerID = tracker.TrackerID
			return continuationUnattendedSkipsTrackerAction(intent, action)
		}) {
			continue
		}
		tracker.Eligible = false
		tracker.Status = api.StageStatusSkipped
		tracker.RequiredActions = nil
		tracker.ClientInjectionStatus = api.StageStatusSkipped
		tracker.ClientInjectionMessage = "Client injection skipped because unattended mode cannot resolve the required tracker decision."
		tracker.ClientFailureCode = ""
	}
}

func (m *Module) preparedUploadsForExecution(
	ctx context.Context,
	ownerID string,
	state *State,
	noSeed bool,
	trackerIDs []api.TrackerID,
	now time.Time,
) (preparedUploads, error) {
	if state.Workflow.DryRun == nil {
		return m.prepareUploads(ctx, ownerID, state, UploadPlanBuildOptions{NoSeed: noSeed, TrackerIDs: trackerIDs}, now)
	}
	value, err := m.private.Consume(
		ownerID,
		state.Workflow.ID,
		uploadPlanPrivateResourceID(state.Workflow.DryRun.ID),
		now,
	)
	if err != nil {
		return preparedUploads{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureStaleReview,
			Operation: api.OperationKindUploadExecute,
			Message:   "The exact reviewed upload plan is no longer available. Prepare and review uploads again.",
			Recovery:  api.OperationRecoveryReviewAgain,
		}, err)
	}
	prepared, ok := value.(*preparedUploads)
	if !ok || prepared == nil {
		releasePrivateResource(value)
		return preparedUploads{}, errors.New("release workflow exact upload plan has an invalid private resource type")
	}
	if !prepared.dryRun || !prepared.plan.ExpiresAt.After(now) ||
		state.Workflow.TrackerProjections == nil || prepared.plan.ProjectionSet != *state.Workflow.TrackerProjections ||
		state.Workflow.Dupes == nil || prepared.plan.Dupes != *state.Workflow.Dupes ||
		!trackerApprovalRefsEqual(prepared.plan.TrackerApproval, state.Workflow.TrackerApproval) ||
		state.Workflow.Media == nil || prepared.plan.Media == nil || *prepared.plan.Media != *state.Workflow.Media ||
		state.Workflow.Descriptions == nil || prepared.plan.Descriptions == nil || *prepared.plan.Descriptions != *state.Workflow.Descriptions {
		_ = prepared.Release()
		return preparedUploads{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureStaleReview,
			Operation: api.OperationKindUploadExecute,
			Message:   "Workflow inputs no longer match the exact reviewed upload plan. Prepare and review uploads again.",
			Recovery:  api.OperationRecoveryReviewAgain,
		}, ErrInvalidTransition)
	}
	if verifier, ok := prepared.execution.(interface{ VerifyTorrentSource(context.Context) error }); ok {
		if err := verifier.VerifyTorrentSource(ctx); err != nil {
			_ = prepared.Release()
			return preparedUploads{}, fmt.Errorf("release workflow recheck reviewed torrent source: %w", err)
		}
	}
	result := *prepared
	return result, nil
}

func (m *Module) retryFailedUploads(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command RetryFailedUploadsCommand,
) (CommandResult, error) {
	prior, ok := state.UploadResults[command.Retry.Result.ID]
	if !ok || prior.Revision != command.Retry.Result.Revision {
		return CommandResult{}, fmt.Errorf("%w: prior upload result is stale", ErrInvalidTransition)
	}
	failed := make(map[api.TrackerID]struct{})
	for _, result := range prior.Results {
		if result.SubmissionRetryable() {
			failed[api.TrackerID(strings.ToUpper(strings.TrimSpace(string(result.TrackerID))))] = struct{}{}
		}
	}
	targets := make([]api.TrackerID, 0, len(command.Retry.TrackerIDs))
	for _, trackerID := range command.Retry.TrackerIDs {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		if _, ok := failed[trackerID]; !ok {
			return CommandResult{}, fmt.Errorf("%w: tracker %s did not fail in the referenced upload result", ErrInvalidTransition, trackerID)
		}
		if !slices.Contains(targets, trackerID) {
			targets = append(targets, trackerID)
		}
	}
	if len(targets) == 0 {
		return CommandResult{}, fmt.Errorf("%w: failed upload retry targets are required", ErrInvalidTransition)
	}
	priorProjRef, ok := retryUploadResultProjectionSet(prior, *state, targets)
	if !ok {
		return CommandResult{}, fmt.Errorf("%w: prior upload result is stale", ErrInvalidTransition)
	}
	prepState := state
	if priorProjRef != nil {
		scoped := *state
		scoped.Workflow.TrackerProjections = priorProjRef
		prepState = &scoped
	}
	prepared, err := m.prepareUploads(ctx, ownerID, prepState, UploadPlanBuildOptions{NoSeed: command.NoSeed, TrackerIDs: targets}, now)
	if err != nil {
		return CommandResult{}, err
	}
	defer func() { _ = prepared.execution.Release() }()
	// The plan is already scoped to the retry targets. Record failures even if none are ready.
	trackerIDs, executionErr := validateUploadExecutionTrackerIDs(prepared.plan.Trackers, nil)
	var retried []api.UploadTrackerResult
	if len(trackerIDs) > 0 {
		retried, executionErr = prepared.execution.Execute(ctx, trackerIDs)
	}
	retried = completeUploadExecutionResults(prepared.plan.Trackers, retried, executionErr, trackerIDs)
	byTracker := make(map[api.TrackerID]api.UploadTrackerResult, len(retried))
	for _, result := range retried {
		byTracker[result.TrackerID] = result
	}
	merged := append([]api.UploadTrackerResult(nil), prior.Results...)
	for index, result := range merged {
		if replacement, exists := byTracker[result.TrackerID]; exists {
			merged[index] = replacement
			delete(byTracker, result.TrackerID)
		}
	}
	for _, trackerID := range targets {
		if result, exists := byTracker[trackerID]; exists {
			merged = append(merged, result)
		}
	}
	authority := prepared.execution.RegisteredArtifactAuthority()
	if priorAuthority, ok := m.registeredArtifactAuthority(ownerID, state.Workflow.ID, prior.ID, now); ok {
		authority = mergeRegisteredArtifactAuthorities(priorAuthority, authority)
	}
	return m.publishUploadResult(ctx, ownerID, state, nextRevision, now, prepared, merged, authority)
}

func (m *Module) retryClientInjections(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command RetryClientInjectionsCommand,
) (CommandResult, error) {
	prior, ok := state.UploadResults[command.Retry.Result.ID]
	if !ok || prior.Revision != command.Retry.Result.Revision {
		return CommandResult{}, fmt.Errorf("%w: prior upload result is stale", ErrInvalidTransition)
	}
	isCurrentResult, matches := clientInjectionResultMatchesCurrent(prior, *state)
	if !matches {
		return CommandResult{}, fmt.Errorf("%w: prior upload result is stale", ErrInvalidTransition)
	}
	retryable := make(map[api.TrackerID]struct{})
	for _, result := range prior.Results {
		if result.ClientInjectionRetryable() {
			retryable[api.TrackerID(strings.ToUpper(strings.TrimSpace(string(result.TrackerID))))] = struct{}{}
		}
	}
	targets := make([]api.TrackerID, 0, len(command.Retry.TrackerIDs))
	for _, trackerID := range command.Retry.TrackerIDs {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		if _, ok := retryable[trackerID]; !ok {
			return CommandResult{}, fmt.Errorf(
				"%w: tracker %s has no retryable client injection in the referenced upload result",
				ErrInvalidTransition,
				trackerID,
			)
		}
		if !slices.Contains(targets, trackerID) {
			targets = append(targets, trackerID)
		}
	}
	if len(targets) == 0 {
		return CommandResult{}, fmt.Errorf("%w: client injection retry targets are required", ErrInvalidTransition)
	}
	if !isCurrentResult {
		for _, trackerID := range targets {
			if uploadResultTrackerSuperseded(*state, prior, trackerID) {
				return CommandResult{}, fmt.Errorf("%w: prior upload result is stale", ErrInvalidTransition)
			}
		}
	}
	authority, ok := m.registeredArtifactAuthority(ownerID, state.Workflow.ID, prior.ID, now)
	if !ok {
		return CommandResult{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureStaleResult,
			Operation: api.OperationKindClientInjection,
			Message:   "Registered tracker artifact authority is unavailable. The tracker upload will not be resubmitted.",
			Recovery:  api.OperationRecoveryNone,
		}, ErrPrivateResourceUnavailable)
	}
	retried, err := m.uploadPlanBuilder.RetryClientInjections(ctx, authority, targets)
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow retry client injections: %w", err)
	}
	byTracker := make(map[api.TrackerID]api.UploadTrackerResult, len(retried))
	for _, result := range retried {
		byTracker[result.TrackerID] = result
	}
	merged := append([]api.UploadTrackerResult(nil), prior.Results...)
	detached := make([]api.UploadTrackerResult, 0, len(targets))
	for index, result := range merged {
		retryResult, exists := byTracker[result.TrackerID]
		if !exists {
			continue
		}
		result.ClientInjectionStatus = retryResult.ClientInjectionStatus
		result.ClientInjectionMessage = retryResult.ClientInjectionMessage
		result.ClientFailureCode = retryResult.ClientFailureCode
		result.ClientInjected = retryResult.ClientInjected
		result.Failures = slices.DeleteFunc(slices.Clone(result.Failures), func(failure api.WorkflowFailure) bool {
			return failure.Failure.Operation == api.OperationKindClientInjection
		})
		result.Failures = append(result.Failures, retryResult.Failures...)
		result.Status = result.DerivedStatus()
		merged[index] = result
		detached = append(detached, result)
		delete(byTracker, result.TrackerID)
	}
	if len(byTracker) > 0 {
		return CommandResult{}, errors.New("release workflow client injection retry returned an unrelated tracker")
	}
	prepared, err := preparedUploadsForRetriedResult(state, prior)
	if err != nil {
		return CommandResult{}, err
	}
	if !isCurrentResult {
		snapshot, err := m.recordUploadResultSnapshot(ctx, ownerID, state, nextRevision, now, prepared, detached, authority)
		if err != nil {
			return CommandResult{}, err
		}
		if err := m.recordUnknownUploadOutcomes(state, nextRevision, now, retried); err != nil {
			return CommandResult{}, err
		}
		blockOnPendingActions(&state.Workflow)
		return CommandResult{UploadResult: &snapshot}, nil
	}
	return m.publishUploadResult(ctx, ownerID, state, nextRevision, now, prepared, merged, authority)
}

func (m *Module) registeredArtifactAuthority(
	ownerID string,
	workflowID api.WorkflowID,
	resultID api.UploadResultID,
	now time.Time,
) (RegisteredArtifactAuthority, bool) {
	value, err := m.private.Get(
		ownerID,
		workflowID,
		registeredArtifactAuthorityPrivateResourceID(resultID),
		now,
	)
	if err != nil {
		return RegisteredArtifactAuthority{}, false
	}
	authority, ok := value.(RegisteredArtifactAuthority)
	if !ok {
		return RegisteredArtifactAuthority{}, false
	}
	return cloneRegisteredArtifactAuthority(authority), true
}

func preparedUploadsForRetriedResult(state *State, result api.UploadResult) (preparedUploads, error) {
	projections, projectionsOK := state.Projections[result.ProjectionSet.ID]
	dupes, dupesOK := state.Dupes[result.Dupes.ID]
	media, mediaOK := state.Media[result.Media.ID]
	descriptions, descriptionsOK := state.Descriptions[result.Descriptions.ID]
	if !projectionsOK || !dupesOK || !mediaOK || !descriptionsOK {
		return preparedUploads{}, fmt.Errorf("%w: upload result lineage is unavailable", ErrInvalidTransition)
	}
	return preparedUploads{
		projections:  projections,
		dupes:        dupes,
		media:        media,
		descriptions: descriptions,
		plan: api.UploadPlan{
			TrackerApproval:  result.TrackerApproval,
			InputFingerprint: result.InputFingerprint,
		},
	}, nil
}

func uploadResultMatchesCurrent(result api.UploadResult, workflow api.ReleaseWorkflow) bool {
	return workflow.UploadResult != nil &&
		result.ID == workflow.UploadResult.ID &&
		result.Revision == workflow.UploadResult.Revision &&
		workflow.TrackerProjections != nil && result.ProjectionSet == *workflow.TrackerProjections &&
		uploadResultDownstreamMatchesCurrent(result, workflow)
}

func uploadResultMatchesStaleProjection(result api.UploadResult, state State) bool {
	if state.Workflow.TrackerProjections == nil || !uploadResultDownstreamMatchesCurrent(result, state.Workflow) ||
		state.Workflow.UploadResult == nil ||
		result.ID != state.Workflow.UploadResult.ID ||
		result.Revision != state.Workflow.UploadResult.Revision {
		return false
	}
	proj, ok := state.Projections[state.Workflow.TrackerProjections.ID]
	return ok && proj.Revision == state.Workflow.TrackerProjections.Revision && proj.Status == api.StageStatusStale
}

func retryUploadResultProjectionSet(
	result api.UploadResult,
	state State,
	targets []api.TrackerID,
) (*api.TrackerReleaseProjectionSetRef, bool) {
	if uploadResultMatchesCurrent(result, state.Workflow) {
		return nil, true
	}
	if !uploadResultMatchesStaleProjection(result, state) {
		return nil, false
	}
	currentProj := state.Projections[state.Workflow.TrackerProjections.ID]
	priorProj, ok := state.Projections[result.ProjectionSet.ID]
	if !ok || priorProj.Revision != result.ProjectionSet.Revision ||
		currentProj.Release != priorProj.Release ||
		currentProj.ReleaseRef != priorProj.ReleaseRef ||
		currentProj.Selection != priorProj.Selection {
		return nil, false
	}
	for _, target := range targets {
		laneIdx := slices.IndexFunc(currentProj.Projections, func(lane api.TrackerReleaseProjection) bool {
			return lane.TrackerID == target
		})
		if laneIdx < 0 {
			return nil, false
		}
		lane := currentProj.Projections[laneIdx]
		if lane.Readiness == api.ReadinessStatusStale ||
			(!lane.UploadReady && (currentProj.ExecutionMode != api.WorkflowExecutionModeDebug || !lane.DiagnosticReady)) {
			return nil, false
		}
	}
	ref := result.ProjectionSet
	return &ref, true
}

func uploadResultMatchesCurrentReleaseGeneration(state State, result api.UploadResult) bool {
	release, err := currentReleaseSnapshot(&state)
	if err != nil || release.Release.Source.SourcePath == "" || release.Release.Generation == 0 {
		return false
	}
	proj, ok := state.Projections[result.ProjectionSet.ID]
	return ok && proj.Revision == result.ProjectionSet.Revision &&
		proj.ReleaseRef == (api.ReleaseRef{SourcePath: release.Release.Source.SourcePath, Generation: release.Release.Generation})
}

func uploadResultTrackerSuperseded(state State, prior api.UploadResult, trackerID api.TrackerID) bool {
	for _, other := range state.UploadResults {
		if other.Revision <= prior.Revision {
			continue
		}
		if slices.ContainsFunc(other.Results, func(r api.UploadTrackerResult) bool {
			return api.TrackerID(strings.ToUpper(strings.TrimSpace(string(r.TrackerID)))) == trackerID &&
				(r.EffectiveSubmissionStatus() != api.StageStatusSkipped || r.EffectiveClientInjectionStatus() != api.StageStatusSkipped)
		}) {
			return true
		}
	}
	return false
}

// uploadResultNeedsRegisteredArtifact reports whether a client-only retry,
// uncertain injection, or receipt recovery can still need the registered torrent.
func uploadResultNeedsRegisteredArtifact(result api.UploadTrackerResult) bool {
	return result.EffectiveClientInjectionStatus() == api.StageStatusFailed ||
		slices.ContainsFunc(result.Failures, func(failure api.WorkflowFailure) bool {
			return failure.Failure.Code == api.OperationFailureReceiptRetention
		})
}

// unresolvedClientInjectionResult finds the newest same-generation result that
// still reports the action's client injection as unknown, including a result the
// workflow no longer references after reprojection.
func unresolvedClientInjectionResult(state State, action api.RequiredAction) (api.UploadResult, bool) {
	if action.Kind != api.RequiredActionReconcileSubmission || action.EffectKind != api.WorkflowExternalEffectClientInjection {
		return api.UploadResult{}, false
	}
	for _, result := range state.UploadResults {
		if !uploadResultMatchesCurrentReleaseGeneration(state, result) {
			continue
		}
		for _, tracker := range result.Results {
			if slices.ContainsFunc(tracker.Failures, func(failure api.WorkflowFailure) bool {
				return unknownClientInjection(failure, action.EffectScopeID)
			}) && !uploadResultTrackerSuperseded(state, result, normalizeDownstreamTrackerID(tracker.TrackerID)) {
				return result, true
			}
		}
	}
	return api.UploadResult{}, false
}

func unknownClientInjection(failure api.WorkflowFailure, scopeID string) bool {
	return failure.Failure.Code == api.OperationFailureUnknownOutcome &&
		failure.Failure.Operation == api.OperationKindClientInjection && failure.Resource == scopeID
}

// dryRunReportsUnknownInjection distinguishes the dry run an action came from
// from a later review that resolving the action must preserve.
func dryRunReportsUnknownInjection(state State, scopeID string) bool {
	return state.Workflow.DryRun != nil &&
		slices.ContainsFunc(state.DryRuns[state.Workflow.DryRun.ID].Reports, func(report api.TrackerDryRunReport) bool {
			return slices.ContainsFunc(report.Failures, func(failure api.WorkflowFailure) bool {
				return unknownClientInjection(failure, scopeID)
			})
		})
}

// clientInjectionResultForAction selects the result an upload client-injection
// action reconciles, falling back to the workflow's current result.
func clientInjectionResultForAction(state State, action api.RequiredAction) (api.UploadResult, bool) {
	if result, ok := unresolvedClientInjectionResult(state, action); ok {
		return result, true
	}
	ref := state.Workflow.UploadResult
	if ref == nil || action.EffectKind != api.WorkflowExternalEffectClientInjection || !strings.HasPrefix(action.EffectScopeID, "upload:") {
		return api.UploadResult{}, false
	}
	result, ok := state.UploadResults[ref.ID]
	return result, ok && result.Revision == ref.Revision
}

func (m *Module) clientInjectionReconciliationUnresolved(
	ctx context.Context,
	ownerID string,
	state State,
	action api.RequiredAction,
) (bool, error) {
	if action.Kind != api.RequiredActionReconcileSubmission ||
		action.EffectKind != api.WorkflowExternalEffectClientInjection {
		return false, nil
	}
	if state.effectResolution != nil &&
		state.effectResolution.Kind == action.EffectKind &&
		state.effectResolution.ScopeID == action.EffectScopeID {
		return false, nil
	}
	if _, unresolved := unresolvedClientInjectionResult(state, action); unresolved {
		return true, nil
	}
	if m.durability == nil {
		return false, nil
	}
	// An accepted upload supersedes only its own tracker's dry-run client injection.
	if ref := state.Workflow.UploadResult; ref != nil &&
		slices.ContainsFunc(state.UploadResults[ref.ID].Results, func(result api.UploadTrackerResult) bool {
			return result.EffectiveSubmissionStatus() == api.StageStatusCompleted &&
				"dry-run:"+string(result.TrackerID) == action.EffectScopeID
		}) {
		return false, nil
	}
	record, err := m.durability.LoadLatestEffect(ctx, ownerID, state.Workflow.ID, action.EffectKind, action.EffectScopeID, "")
	if errors.Is(err, ErrWorkflowNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("release workflow check unresolved client injection effect: %w", err)
	}
	return record.Status == api.WorkflowEffectStatusStarted || record.Status == api.WorkflowEffectStatusUnknown, nil
}

// retainClientInjectionReconciliations keeps unresolved client injections
// actionable when a later stage replaces the workflow's required actions.
func (m *Module) retainClientInjectionReconciliations(
	ctx context.Context,
	ownerID string,
	state *State,
	prior []api.RequiredAction,
	revision api.WorkflowRevision,
) error {
	if state.Workflow.Status == api.WorkflowStatusCanceled {
		return nil
	}
	for _, action := range prior {
		if action.Status != api.RequiredActionStatusPending ||
			slices.ContainsFunc(state.Workflow.RequiredActions, func(current api.RequiredAction) bool {
				return current.EffectKind == action.EffectKind && current.EffectScopeID == action.EffectScopeID
			}) {
			continue
		}
		unresolved, err := m.clientInjectionReconciliationUnresolved(ctx, ownerID, *state, action)
		if err != nil {
			return err
		}
		if !unresolved {
			continue
		}
		action.WorkflowRevision = revision
		state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, action)
		blockOnPendingActions(&state.Workflow)
	}
	return nil
}

// blockOnPendingActions preserves the already-uploaded terminal state, which is
// the only record that no tracker remains to project.
func blockOnPendingActions(workflow *api.ReleaseWorkflow) {
	if hasPendingRequiredAction(workflow.RequiredActions) && !workflow.AllSelectedTrackersAlreadyUploaded() {
		workflow.Status = api.WorkflowStatusBlocked
	}
}

// unblockWithoutPendingActions completes a workflow that retains an upload
// result, unless a stale projection still needs tracker assessment.
func unblockWithoutPendingActions(state *State) {
	workflow := &state.Workflow
	if workflow.Status != api.WorkflowStatusBlocked || hasPendingRequiredAction(workflow.RequiredActions) {
		return
	}
	workflow.Status = api.WorkflowStatusActive
	if workflow.UploadResult != nil &&
		(workflow.TrackerProjections == nil || state.Projections[workflow.TrackerProjections.ID].Status != api.StageStatusStale) {
		workflow.Status = api.WorkflowStatusCompleted
	}
}

func uploadResultHasUnsupersededClientRetry(state State, result api.UploadResult) bool {
	return slices.ContainsFunc(result.Results, func(tracker api.UploadTrackerResult) bool {
		return uploadResultNeedsRegisteredArtifact(tracker) &&
			!uploadResultTrackerSuperseded(state, result, normalizeDownstreamTrackerID(tracker.TrackerID))
	})
}

// detachedClientRetries projects all same-generation results that the workflow
// no longer references whose exact registered torrents can still be injected,
// ordered newest first. Other tracker outcomes are dropped so they cannot look current.
func (m *Module) detachedClientRetries(ownerID string, state State) []api.UploadResult {
	if state.Workflow.Status == api.WorkflowStatusCanceled {
		return nil
	}
	now := m.clock.Now().UTC()
	var results []api.UploadResult
	for _, result := range state.UploadResults {
		if ref := state.Workflow.UploadResult; (ref != nil && ref.ID == result.ID) ||
			!uploadResultMatchesCurrentReleaseGeneration(state, result) {
			continue
		}
		result.Results = slices.DeleteFunc(slices.Clone(result.Results), func(tracker api.UploadTrackerResult) bool {
			trackerID := normalizeDownstreamTrackerID(tracker.TrackerID)
			scopeID := "upload:" + string(trackerID)
			return !tracker.ClientInjectionRetryable() ||
				uploadResultTrackerSuperseded(state, result, trackerID) ||
				slices.ContainsFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
					return action.Kind == api.RequiredActionReconcileSubmission &&
						action.Status == api.RequiredActionStatusPending &&
						action.EffectKind == api.WorkflowExternalEffectClientInjection &&
						action.EffectScopeID == scopeID
				})
		})
		if len(result.Results) == 0 {
			continue
		}
		if _, ok := m.registeredArtifactAuthority(ownerID, state.Workflow.ID, result.ID, now); !ok {
			continue
		}
		result.Status = derivedUploadResultStatus(result.Results)
		results = append(results, result)
	}
	slices.SortFunc(results, func(a, b api.UploadResult) int {
		return cmp.Or(cmp.Compare(b.Revision, a.Revision), cmp.Compare(a.ID, b.ID))
	})
	return results
}

func retainedSameGenerationUploadResultCurrent(result *api.WorkflowOperationResult, state State) bool {
	if result == nil || result.Kind != api.WorkflowOperationResultUpload ||
		state.Workflow.Status == api.WorkflowStatusCanceled {
		return false
	}
	snapshot, ok := state.UploadResults[api.UploadResultID(result.RefID)]
	return ok && snapshot.Revision == result.RefRevision && uploadResultMatchesCurrentReleaseGeneration(state, snapshot)
}

func clientInjectionResultMatchesCurrent(result api.UploadResult, state State) (bool, bool) {
	if state.Workflow.Status == api.WorkflowStatusCanceled {
		return false, false
	}
	if uploadResultMatchesCurrent(result, state.Workflow) || uploadResultMatchesStaleProjection(result, state) {
		return true, true
	}
	return false, uploadResultMatchesCurrentReleaseGeneration(state, result)
}

func uploadResultDownstreamMatchesCurrent(result api.UploadResult, workflow api.ReleaseWorkflow) bool {
	return workflow.Dupes != nil && result.Dupes == *workflow.Dupes &&
		trackerApprovalRefsEqual(result.TrackerApproval, workflow.TrackerApproval) &&
		workflow.Media != nil && result.Media == *workflow.Media &&
		workflow.Descriptions != nil && result.Descriptions == *workflow.Descriptions
}

func completeUploadExecutionResults(
	trackers []api.UploadPlanTracker,
	results []api.UploadTrackerResult,
	executionErr error,
	selectedTrackerIDs []api.TrackerID,
) []api.UploadTrackerResult {
	byTracker := make(map[api.TrackerID]api.UploadTrackerResult, len(results))
	for _, result := range results {
		byTracker[result.TrackerID] = result
	}
	selected := make(map[api.TrackerID]struct{}, len(selectedTrackerIDs))
	for _, trackerID := range selectedTrackerIDs {
		selected[trackerID] = struct{}{}
	}
	completed := make([]api.UploadTrackerResult, 0, len(trackers))
	for _, tracker := range trackers {
		if result, ok := byTracker[tracker.TrackerID]; ok {
			completed = append(completed, result)
			continue
		}
		if len(selected) > 0 && tracker.Eligible {
			if _, approved := selected[tracker.TrackerID]; !approved {
				completed = append(completed, api.UploadTrackerResult{
					TrackerID:             tracker.TrackerID,
					Status:                api.StageStatusSkipped,
					SubmissionStatus:      api.StageStatusSkipped,
					ClientInjectionStatus: api.StageStatusSkipped,
				})
				continue
			}
		}
		if !tracker.Eligible {
			switch tracker.Status {
			case api.StageStatusSkipped:
				completed = append(completed, api.UploadTrackerResult{
					TrackerID:             tracker.TrackerID,
					Status:                api.StageStatusSkipped,
					SubmissionStatus:      api.StageStatusSkipped,
					ClientInjectionStatus: api.StageStatusSkipped,
				})
			case api.StageStatusBlocked:
				completed = append(completed, api.UploadTrackerResult{
					TrackerID:             tracker.TrackerID,
					Status:                api.StageStatusFailed,
					SubmissionStatus:      api.StageStatusFailed,
					ClientInjectionStatus: api.StageStatusPending,
					Failures: []api.WorkflowFailure{{
						Failure: api.OperationFailure{
							Code:      api.OperationFailureInternal,
							Operation: api.OperationKindUploadExecute,
							Message:   "Tracker upload was not attempted because its operation could not be prepared.",
							Recovery:  api.OperationRecoveryRetry,
						},
						TrackerID: tracker.TrackerID,
					}},
				})
			case api.StageStatusFailed:
				// Dry-run client injection failures belong to the dry run and its reconciliation.
				if tracker.ClientInjectionStatus == api.StageStatusFailed && tracker.ClientFailureCode != "" {
					continue
				}
				failures := slices.DeleteFunc(slices.Clone(tracker.Failures), func(failure api.WorkflowFailure) bool {
					return failure.Failure.Operation == api.OperationKindClientInjection
				})
				if len(failures) > 0 {
					completed = append(completed, api.UploadTrackerResult{
						TrackerID:             tracker.TrackerID,
						Status:                api.StageStatusFailed,
						SubmissionStatus:      api.StageStatusFailed,
						ClientInjectionStatus: api.StageStatusPending,
						Failures:              failures,
					})
				}
			case api.StageStatusPending, api.StageStatusQueued, api.StageStatusReady, api.StageStatusStale,
				api.StageStatusPartial, api.StageStatusRunning, api.StageStatusCompleted, api.StageStatusExecuted, api.StageStatusInterrupted,
				api.StageStatusCanceled, api.StageStatusUnavailable, "":
			}
			continue
		}
		message := "Tracker upload did not return an outcome. Review the tracker result and retry."
		if executionErr != nil {
			message = "Tracker upload failed. Review the tracker result and retry."
		}
		completed = append(completed, api.UploadTrackerResult{
			TrackerID:             tracker.TrackerID,
			Status:                api.StageStatusFailed,
			SubmissionStatus:      api.StageStatusFailed,
			ClientInjectionStatus: api.StageStatusPending,
			Failures: []api.WorkflowFailure{{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureInternal,
					Operation: api.OperationKindUploadExecute,
					Message:   message,
					Recovery:  api.OperationRecoveryRetry,
				},
				TrackerID: tracker.TrackerID,
			}},
		})
	}
	return completed
}

// validateUploadExecutionTrackerIDs selects ready, eligible trackers from the retained plan.
// An empty request selects all. A fully skipped plan is a valid no-op; a plan with no ready lane is rejected.
// Explicit skipped trackers are ignored, while other invalid or duplicate IDs reject the request.
func validateUploadExecutionTrackerIDs(
	trackers []api.UploadPlanTracker,
	requested []api.TrackerID,
) ([]api.TrackerID, error) {
	eligible := make(map[api.TrackerID]struct{}, len(trackers))
	skipped := make(map[api.TrackerID]struct{}, len(trackers))
	for _, tracker := range trackers {
		if tracker.Eligible && tracker.Status == api.StageStatusReady {
			eligible[tracker.TrackerID] = struct{}{}
		} else if tracker.Status == api.StageStatusSkipped {
			skipped[tracker.TrackerID] = struct{}{}
		}
	}
	if len(eligible) == 0 && (len(trackers) == 0 || len(skipped) != len(trackers)) {
		for _, tracker := range trackers {
			for _, failure := range tracker.Failures {
				if failure.Failure.Code == api.OperationFailureConfirmationRequired {
					return nil, api.NewOperationError(failure.Failure, ErrInvalidTransition)
				}
			}
		}
		return nil, fmt.Errorf("%w: retained upload plan has no eligible trackers", ErrInvalidTransition)
	}
	if len(requested) == 0 {
		selected := make([]api.TrackerID, 0, len(eligible))
		for _, tracker := range trackers {
			if _, ok := eligible[tracker.TrackerID]; ok {
				selected = append(selected, tracker.TrackerID)
			}
		}
		return selected, nil
	}
	selected := make(map[api.TrackerID]struct{}, len(requested))
	for _, trackerID := range requested {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		if _, wasSkipped := skipped[trackerID]; wasSkipped {
			continue
		}
		if _, exists := eligible[trackerID]; !exists {
			if failure, ok := expiredRuleFailureForTracker(trackers, trackerID); ok {
				return nil, api.NewOperationError(failure, ErrInvalidTransition)
			}
			return nil, fmt.Errorf("%w: tracker %s is not eligible in the retained upload plan", ErrInvalidTransition, trackerID)
		}
		if _, duplicate := selected[trackerID]; duplicate {
			return nil, fmt.Errorf("%w: tracker %s appears more than once in the upload selection", ErrInvalidTransition, trackerID)
		}
		selected[trackerID] = struct{}{}
	}
	normalized := make([]api.TrackerID, 0, len(selected))
	for _, tracker := range trackers {
		if _, exists := selected[tracker.TrackerID]; exists {
			normalized = append(normalized, tracker.TrackerID)
		}
	}
	return normalized, nil
}

func (m *Module) recordUploadResultSnapshot(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	prepared preparedUploads,
	results []api.UploadTrackerResult,
	authority RegisteredArtifactAuthority,
) (api.UploadResult, error) {
	id, err := m.newID("upload_result")
	if err != nil {
		return api.UploadResult{}, err
	}
	status := derivedUploadResultStatus(results)
	snapshot := api.UploadResult{
		ID:               api.UploadResultID(id),
		WorkflowID:       state.Workflow.ID,
		Revision:         nextRevision,
		ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: prepared.projections.ID, Revision: prepared.projections.Revision},
		Dupes:            api.DupeAssessmentRef{ID: prepared.dupes.ID, Revision: prepared.dupes.Revision},
		TrackerApproval:  prepared.plan.TrackerApproval,
		Media:            api.MediaArtifactSetRef{ID: prepared.media.ID, Revision: prepared.media.Revision},
		Descriptions:     api.DescriptionSetRef{ID: prepared.descriptions.ID, Revision: prepared.descriptions.Revision},
		InputFingerprint: prepared.plan.InputFingerprint,
		Results:          results,
		Status:           status,
		CreatedAt:        now,
	}
	if err := snapshot.Validate(); err != nil {
		return api.UploadResult{}, fmt.Errorf("release workflow record upload result: %w", err)
	}
	if len(authority.Torrents) > 0 && slices.ContainsFunc(results, uploadResultNeedsRegisteredArtifact) {
		if err := m.private.Put(
			ownerID,
			state.Workflow.ID,
			registeredArtifactAuthorityPrivateResourceID(snapshot.ID),
			cloneRegisteredArtifactAuthority(authority),
			now.Add(workflowCommandTTL),
		); err != nil {
			logging.FromContext(ctx, m.logger).Warnf(
				"releaseworkflow: registered artifact authority retention failed workflow=%s decision=unavailable",
				state.Workflow.ID,
			)
		}
	}
	state.UploadResults[snapshot.ID] = snapshot
	return snapshot, nil
}

func (m *Module) publishUploadResult(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	prepared preparedUploads,
	results []api.UploadTrackerResult,
	authority RegisteredArtifactAuthority,
) (CommandResult, error) {
	snapshot, err := m.recordUploadResultSnapshot(ctx, ownerID, state, nextRevision, now, prepared, results, authority)
	if err != nil {
		return CommandResult{}, err
	}
	state.Workflow.UploadResult = &api.UploadResultRef{ID: snapshot.ID, Revision: snapshot.Revision}
	state.Workflow.Status = api.WorkflowStatusCompleted
	state.Workflow.RequiredActions = nil
	state.Workflow.Failures = nil
	if err := m.recordUnknownUploadOutcomes(state, nextRevision, now, results); err != nil {
		return CommandResult{}, err
	}
	var expiredTrackers []api.TrackerID
	var expiredFailures []api.WorkflowFailure
	for _, result := range results {
		expiredTrackers, expiredFailures = appendExpiredRuleFailures(expiredTrackers, expiredFailures, result.TrackerID, result.Failures)
	}
	var staleProjections *api.TrackerReleaseProjectionSet
	if len(expiredTrackers) > 0 {
		staleProjections = markStaleTrackerProjections(state, expiredTrackers, nextRevision, now, false)
		state.Workflow.Failures = append(state.Workflow.Failures, expiredFailures...)
		state.Workflow.Status = api.WorkflowStatusActive
	}
	if hasPendingRequiredAction(state.Workflow.RequiredActions) {
		state.Workflow.Status = api.WorkflowStatusBlocked
	}
	return CommandResult{UploadResult: &snapshot, Projections: staleProjections}, nil
}

// recordUnknownUploadOutcomes adds each uncertain external effect to the
// workflow with the action that reconciles it.
func (m *Module) recordUnknownUploadOutcomes(
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	results []api.UploadTrackerResult,
) error {
	for _, result := range results {
		for _, failure := range result.Failures {
			if failure.Failure.Code != api.OperationFailureUnknownOutcome {
				continue
			}
			state.Workflow.Failures = append(state.Workflow.Failures, failure)
			effectKind := api.WorkflowExternalEffectTrackerSubmission
			effectScopeID := string(result.TrackerID)
			prompt := "Verify that the tracker submission did not complete before preparing and reviewing a replacement exact upload plan."
			if failure.Failure.Operation == api.OperationKindClientInjection {
				effectKind = api.WorkflowExternalEffectClientInjection
				effectScopeID = failure.Resource
				prompt = "Verify that the client injection did not complete before retrying the retained registered tracker artifact."
			}
			if effectKind == api.WorkflowExternalEffectTrackerSubmission && (failure.Failure.Recovery != api.OperationRecoveryConfirm ||
				result.SubmissionReceiptID == "" || result.SubmissionOperationID == "") {
				continue
			}
			action, actionErr := m.newReconcileAction(
				nextRevision,
				now,
				result.TrackerID,
				effectKind,
				effectScopeID,
				prompt,
			)
			if actionErr != nil {
				return actionErr
			}
			if effectKind == api.WorkflowExternalEffectTrackerSubmission {
				action.EffectID = result.SubmissionReceiptID
				action.EffectOperationID = result.SubmissionOperationID
			}
			state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, action)
		}
	}
	return nil
}

func derivedUploadResultStatus(results []api.UploadTrackerResult) api.StageStatus {
	if slices.ContainsFunc(results, func(result api.UploadTrackerResult) bool {
		submission := result.EffectiveSubmissionStatus()
		return submission == api.StageStatusFailed || submission == api.StageStatusUnavailable
	}) {
		return api.StageStatusFailed
	}
	if slices.ContainsFunc(results, func(result api.UploadTrackerResult) bool {
		return result.DerivedStatus() == api.StageStatusPartial
	}) {
		return api.StageStatusPartial
	}
	return api.StageStatusCompleted
}

func (m *Module) newReconcileAction(
	revision api.WorkflowRevision,
	now time.Time,
	trackerID api.TrackerID,
	effectKind api.WorkflowExternalEffectKind,
	effectScopeID string,
	prompt string,
) (api.RequiredAction, error) {
	effectScopeID = strings.TrimSpace(effectScopeID)
	if effectKind == "" || effectScopeID == "" {
		return api.RequiredAction{}, errors.New("release workflow reconciliation effect identity is unavailable")
	}
	actionID, err := m.newID("action")
	if err != nil {
		return api.RequiredAction{}, err
	}
	return api.RequiredAction{
		ID:               api.RequiredActionID(actionID),
		Kind:             api.RequiredActionReconcileSubmission,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: revision,
		TrackerID:        trackerID,
		EffectKind:       effectKind,
		EffectScopeID:    effectScopeID,
		Prompt:           prompt,
		Options: []api.RequiredActionOption{{
			Value: api.RequiredActionReconcileNotCompleted,
			Label: "Confirmed not completed; allow a fresh exact attempt",
		}},
		CreatedAt: now,
	}, nil
}

func (m *Module) invalidateTrackers(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command InvalidateTrackersCommand,
) (CommandResult, error) {
	if state.Workflow.TrackerProjections == nil {
		return CommandResult{}, fmt.Errorf("%w: tracker projections are unavailable", ErrInvalidTransition)
	}
	invalid := make([]api.TrackerID, 0, len(command.TrackerIDs))
	for _, trackerID := range command.TrackerIDs {
		trackerID = api.TrackerID(strings.ToUpper(strings.TrimSpace(string(trackerID))))
		if trackerID != "" && !slices.Contains(invalid, trackerID) {
			invalid = append(invalid, trackerID)
		}
	}
	if len(invalid) == 0 {
		return CommandResult{}, errors.New("release workflow tracker invalidation requires tracker ids")
	}
	reason := strings.TrimSpace(command.Reason)
	if reason == "" {
		reason = "tracker projection invalidated"
	}
	actionID, err := m.newID("action")
	if err != nil {
		return CommandResult{}, err
	}
	action := api.RequiredAction{
		ID:               api.RequiredActionID(actionID),
		Kind:             api.RequiredActionProvideTrackerInput,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: nextRevision,
		Prompt:           reason,
		CreatedAt:        now,
	}
	projectionRef := *state.Workflow.TrackerProjections
	projections := state.Projections[projectionRef.ID]
	projections.Projections = slices.DeleteFunc(projections.Projections, func(projection api.TrackerReleaseProjection) bool {
		return slices.Contains(invalid, api.TrackerID(strings.ToUpper(strings.TrimSpace(string(projection.TrackerID)))))
	})
	var result CommandResult
	if len(projections.Projections) == 0 {
		state.Workflow.TrackerProjections = nil
		state.Workflow.TrackerPreflight = nil
		state.Workflow.Dupes = nil
	} else {
		projectionID, idErr := m.newID("projections")
		if idErr != nil {
			return CommandResult{}, idErr
		}
		projections.ID = api.TrackerReleaseProjectionSetID(projectionID)
		projections.Revision = nextRevision
		projections.Status = api.StageStatusStale
		projections.RequiredActions = append(projections.RequiredActions, action)
		projections.CreatedAt = now
		projections.Preflight = nil
		state.Projections[projections.ID] = projections
		state.Workflow.TrackerProjections = &api.TrackerReleaseProjectionSetRef{ID: projections.ID, Revision: projections.Revision}
		result.Projections = &projections

		if err := m.filterPreflight(state, invalid, nextRevision, now, state.Workflow.TrackerProjections); err != nil {
			return CommandResult{}, err
		}
		if err := m.filterDupes(state, invalid, nextRevision, now, state.Workflow.TrackerProjections, state.Workflow.TrackerPreflight); err != nil {
			return CommandResult{}, err
		}
	}
	state.Workflow.TrackerApproval = nil
	state.Workflow.Media = nil
	state.Workflow.Descriptions = nil
	invalidateUploadPlan(&state.Workflow)
	state.Workflow.Status = api.WorkflowStatusBlocked
	state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, action)
	if err := m.invalidateWorkflowPrivateResources(ctx, ownerID, state); err != nil {
		return CommandResult{}, err
	}
	return result, nil
}

func (m *Module) filterPreflight(
	state *State,
	invalid []api.TrackerID,
	nextRevision api.WorkflowRevision,
	now time.Time,
	projectionRef *api.TrackerReleaseProjectionSetRef,
) error {
	if state.Workflow.TrackerPreflight == nil {
		return nil
	}
	preflight := state.Preflights[state.Workflow.TrackerPreflight.ID]
	preflight.Results = slices.DeleteFunc(preflight.Results, func(result api.TrackerPreflightResult) bool {
		return slices.Contains(invalid, api.TrackerID(strings.ToUpper(strings.TrimSpace(string(result.TrackerID)))))
	})
	if len(preflight.Results) == 0 {
		state.Workflow.TrackerPreflight = nil
		return nil
	}
	id, err := m.newID("preflight")
	if err != nil {
		return fmt.Errorf("release workflow invalidate preflight: %w", err)
	}
	preflight.ID = api.TrackerPreflightAssessmentID(id)
	preflight.Revision = nextRevision
	preflight.ProjectionSet = *projectionRef
	preflight.Status = api.StageStatusStale
	preflight.CreatedAt = now
	preflight.ExpiresAt = now.Add(time.Nanosecond)
	state.Preflights[preflight.ID] = preflight
	state.Workflow.TrackerPreflight = &api.TrackerPreflightAssessmentRef{ID: preflight.ID, Revision: preflight.Revision}
	return nil
}

func (m *Module) filterDupes(
	state *State,
	invalid []api.TrackerID,
	nextRevision api.WorkflowRevision,
	now time.Time,
	projectionRef *api.TrackerReleaseProjectionSetRef,
	preflightRef *api.TrackerPreflightAssessmentRef,
) error {
	if state.Workflow.Dupes == nil {
		return nil
	}
	dupes := state.Dupes[state.Workflow.Dupes.ID]
	dupes.Results = slices.DeleteFunc(dupes.Results, func(result api.TrackerDupeAssessment) bool {
		return slices.Contains(invalid, api.TrackerID(strings.ToUpper(strings.TrimSpace(string(result.TrackerID)))))
	})
	if len(dupes.Results) == 0 {
		state.Workflow.Dupes = nil
		return nil
	}
	id, err := m.newID("dupes")
	if err != nil {
		return fmt.Errorf("release workflow invalidate dupes: %w", err)
	}
	dupes.ID = api.DupeAssessmentID(id)
	dupes.Revision = nextRevision
	dupes.ProjectionSet = *projectionRef
	dupes.Preflight = preflightRef
	dupes.Status = api.StageStatusStale
	dupes.CreatedAt = now
	dupes.ExpiresAt = now.Add(time.Nanosecond)
	state.Dupes[dupes.ID] = dupes
	state.Workflow.Dupes = &api.DupeAssessmentRef{ID: dupes.ID, Revision: dupes.Revision}
	return nil
}

func (m *Module) resolveAction(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	command ResolveActionCommand,
) (CommandResult, error) {
	var resolvedUploadResult *api.UploadResult
	if command.Answer.WorkflowRevision != command.ExpectedRevision {
		return CommandResult{}, ErrRevisionConflict
	}
	var currentProjections *api.TrackerReleaseProjectionSet
	if state.Workflow.TrackerProjections != nil {
		currentProjections = currentSnapshot(state.Projections, state.Workflow.TrackerProjections.ID)
	}
	var currentDupes *api.DupeAssessment
	if state.Workflow.Dupes != nil {
		currentDupes = currentSnapshot(state.Dupes, state.Workflow.Dupes.ID)
	} else if pending := state.PendingDuplicateReuse; pending != nil {
		currentDupes = currentSnapshot(state.Dupes, pending.Assessment.ID)
	}
	if action, ok := releaseNameConfirmationAction(currentProjections, command.Answer.ActionID); ok {
		if strictDuplicateForTracker(currentDupes, action.TrackerID) {
			return CommandResult{}, fmt.Errorf("%w: required action is stale or unknown", ErrInvalidTransition)
		}
		return m.reviewTrackerReleaseName(ctx, ownerID, state, nextRevision, now, action, command.Answer)
	}
	if currentProjections != nil {
		for _, action := range currentProjections.RequiredActions {
			if action.ID == command.Answer.ActionID && isModifiedReleaseAction(action) {
				return m.authorizeModifiedRelease(ctx, ownerID, state, nextRevision, now, *currentProjections, action, command.Answer)
			}
		}
	}
	if projection, action, ok := projectionRuleAuthorizationAction(currentProjections, command.Answer.ActionID); ok {
		if strictDuplicateForTracker(currentDupes, action.TrackerID) {
			return CommandResult{}, fmt.Errorf("%w: required action is stale or unknown", ErrInvalidTransition)
		}
		return m.authorizeTrackerRules(ctx, ownerID, state, nextRevision, now, projection, action, command.Answer)
	}
	state.PendingDuplicateReuse = nil
	index := slices.IndexFunc(state.Workflow.RequiredActions, func(action api.RequiredAction) bool {
		return action.ID == command.Answer.ActionID && action.Status == api.RequiredActionStatusPending
	})
	if index < 0 {
		return CommandResult{}, fmt.Errorf("%w: required action is stale or unknown", ErrInvalidTransition)
	}
	action := state.Workflow.RequiredActions[index]

	if action.Kind == api.RequiredActionReprepare {
		return CommandResult{}, fmt.Errorf("%w: reprepare action must be completed by preparing the release", ErrInvalidTransition)
	}
	if action.Kind == api.RequiredActionResolveTrackerPreparation {
		return m.resolveTrackerPreparationAction(ctx, ownerID, state, nextRevision, now, action, command.Answer)
	}
	if action.Kind == api.RequiredActionAuthorizeRules &&
		(command.Answer.Confirmed == nil || !*command.Answer.Confirmed || command.Answer.TextValue != nil || len(command.Answer.SelectedValues) > 0) {
		return CommandResult{}, fmt.Errorf("%w: rule authorization requires explicit confirmation", ErrInvalidTransition)
	}
	if action.Kind == api.RequiredActionReconcileSubmission {
		if len(command.Answer.SelectedValues) != 1 ||
			command.Answer.SelectedValues[0] != api.RequiredActionReconcileNotCompleted ||
			command.Answer.TextValue != nil || command.Answer.Confirmed != nil {
			return CommandResult{}, fmt.Errorf(
				"%w: reconciliation requires exact confirmation that the external effect did not complete",
				ErrInvalidTransition,
			)
		}
		if action.EffectKind == "" || strings.TrimSpace(action.EffectScopeID) == "" {
			return CommandResult{}, fmt.Errorf("%w: reconciliation effect identity is unavailable", ErrInvalidTransition)
		}
		var expected []api.WorkflowExternalEffectReceipt
		if action.EffectID != "" || action.EffectOperationID != "" {
			expected = []api.WorkflowExternalEffectReceipt{{EffectID: action.EffectID, OperationID: action.EffectOperationID}}
		}
		state.effectResolution = &api.ReleaseWorkflowEffectResolution{
			Kind:     action.EffectKind,
			ScopeID:  action.EffectScopeID,
			Expected: expected,
		}
		if action.EffectKind == api.WorkflowExternalEffectImageHosting {
			state.Workflow.RequiredActions = slices.Delete(state.Workflow.RequiredActions, index, index+1)
			remainingActions := slices.Clone(state.Workflow.RequiredActions)
			// Check deferred policy before publishing a revision of shared media.
			if err := m.recheckReconciledTrackerPolicies(state, nextRevision, now); err != nil {
				return CommandResult{}, err
			}
			result, err := m.resolveImageHostingAction(ctx, ownerID, state, nextRevision, now, action)
			if err != nil {
				return CommandResult{}, err
			}
			// Recovery can retain uncertain effects only on the workflow, outside
			// the media snapshot. Publication must not discard those actions.
			for _, pending := range remainingActions {
				if pending.Kind != api.RequiredActionReconcileSubmission || pending.Status != api.RequiredActionStatusPending {
					continue
				}
				if !slices.ContainsFunc(state.Workflow.RequiredActions, func(current api.RequiredAction) bool { return current.ID == pending.ID }) {
					pending.WorkflowRevision = nextRevision
					state.Workflow.RequiredActions = append(state.Workflow.RequiredActions, pending)
				}
			}
			if hasPendingRequiredAction(state.Workflow.RequiredActions) {
				state.Workflow.Status = api.WorkflowStatusBlocked
			}
			if err := m.invalidateUnavailablePrivateAuthority(ownerID, &state.Workflow, state.DryRuns, now); err != nil {
				return CommandResult{}, fmt.Errorf("release workflow reconcile image-host private authority: %w", err)
			}
			if state.Workflow.Media == nil {
				result.Media = nil
			}
			return result, nil
		}
		if prior, ok := clientInjectionResultForAction(*state, action); ok {
			reconciled, err := m.reconcileClientInjectionResult(ownerID, state, nextRevision, now, prior, action)
			if err != nil {
				return CommandResult{}, err
			}
			resolvedUploadResult = &reconciled
		} else if action.EffectKind != api.WorkflowExternalEffectClientInjection ||
			(state.Workflow.UploadResult == nil && dryRunReportsUnknownInjection(*state, action.EffectScopeID)) {
			invalidateUploadPlan(&state.Workflow)
		}
		state.Workflow.Failures = slices.DeleteFunc(state.Workflow.Failures, func(failure api.WorkflowFailure) bool {
			if failure.Failure.Code != api.OperationFailureUnknownOutcome {
				return false
			}
			if action.EffectKind == api.WorkflowExternalEffectClientInjection {
				return failure.Resource == action.EffectScopeID
			}
			return failure.TrackerID == action.TrackerID && failure.Failure.Operation == api.OperationKindUploadExecute
		})
	}
	state.Workflow.RequiredActions = slices.Delete(state.Workflow.RequiredActions, index, index+1)
	if action.Kind == api.RequiredActionReconcileSubmission {
		if err := m.recheckReconciledTrackerPolicies(state, nextRevision, now); err != nil {
			return CommandResult{}, err
		}
		if err := m.invalidateUnavailablePrivateAuthority(ownerID, &state.Workflow, state.DryRuns, now); err != nil {
			return CommandResult{}, fmt.Errorf("release workflow reconcile private authority: %w", err)
		}
	}
	unblockWithoutPendingActions(state)
	return CommandResult{UploadResult: resolvedUploadResult}, nil
}

func (m *Module) reconcileClientInjectionResult(
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	prior api.UploadResult,
	action api.RequiredAction,
) (api.UploadResult, error) {
	id, err := m.newID("upload_result")
	if err != nil {
		return api.UploadResult{}, err
	}
	authority, authorityAvailable := m.registeredArtifactAuthority(ownerID, state.Workflow.ID, prior.ID, now)
	isCurrentResult := state.Workflow.UploadResult != nil && state.Workflow.UploadResult.ID == prior.ID
	snapshot := prior
	snapshot.ID = api.UploadResultID(id)
	snapshot.Revision = nextRevision
	snapshot.CreatedAt = now
	snapshot.Results = append([]api.UploadTrackerResult(nil), prior.Results...)
	var detached []api.UploadTrackerResult
	for index, result := range snapshot.Results {
		result.Failures = append([]api.WorkflowFailure(nil), result.Failures...)
		failureUpdated := false
		for failureIndex, failure := range result.Failures {
			if !unknownClientInjection(failure, action.EffectScopeID) {
				continue
			}
			failure.Failure.Code = api.OperationFailureClientInjection
			failure.Failure.Message = "Client injection was confirmed incomplete and can be retried without resubmitting."
			failure.Failure.Recovery = api.OperationRecoveryRetry
			if !authorityAvailable {
				failure.Failure.Code = api.OperationFailureMissingExactTorrent
				failure.Failure.Message = "Registered tracker artifact authority is unavailable; tracker submission remains completed."
				failure.Failure.Recovery = api.OperationRecoveryNone
			}
			result.Failures[failureIndex] = failure
			failureUpdated = true
		}
		if !failureUpdated {
			continue
		}
		result.ClientFailureCode = api.OperationFailureClientInjection
		result.ClientInjectionMessage = "Client injection was confirmed incomplete and can be retried without resubmitting."
		if !authorityAvailable {
			result.ClientFailureCode = api.OperationFailureMissingExactTorrent
			result.ClientInjectionMessage = "Registered tracker artifact authority is unavailable; tracker submission remains completed."
		}
		result.ClientInjectionStatus = api.StageStatusFailed
		result.Status = result.DerivedStatus()
		snapshot.Results[index] = result
		detached = append(detached, result)
	}
	if len(detached) == 0 {
		// An interrupted retry can persist its effect before publishing a new
		// aggregate. Its prior submitted result remains authoritative.
		return prior, nil
	}
	if !isCurrentResult {
		snapshot.Results = detached
	}
	snapshot.Status = derivedUploadResultStatus(snapshot.Results)
	if err := snapshot.Validate(); err != nil {
		return api.UploadResult{}, fmt.Errorf("release workflow reconcile client injection result: %w", err)
	}
	if authorityAvailable {
		if err := m.private.Put(
			ownerID,
			state.Workflow.ID,
			registeredArtifactAuthorityPrivateResourceID(snapshot.ID),
			authority,
			now.Add(workflowCommandTTL),
		); err != nil {
			return api.UploadResult{}, fmt.Errorf("release workflow retain reconciled client artifact authority: %w", err)
		}
	}
	state.UploadResults[snapshot.ID] = snapshot
	if isCurrentResult {
		state.Workflow.UploadResult = &api.UploadResultRef{ID: snapshot.ID, Revision: snapshot.Revision}
	}
	return snapshot, nil
}

func (m *Module) resolveImageHostingAction(
	ctx context.Context,
	ownerID string,
	state *State,
	nextRevision api.WorkflowRevision,
	now time.Time,
	action api.RequiredAction,
) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{}, fmt.Errorf("release workflow reconcile image hosting: %w", err)
	}
	if state.Workflow.Media == nil {
		finishUnavailableImageHostingReconciliation(&state.Workflow, action)
		return CommandResult{}, nil
	}
	mediaRef := *state.Workflow.Media
	snapshot, ok := state.Media[mediaRef.ID]
	if !ok || snapshot.Revision != mediaRef.Revision {
		finishUnavailableImageHostingReconciliation(&state.Workflow, action)
		return CommandResult{}, nil
	}
	snapshot, err := snapshot.Clone()
	if err != nil {
		return CommandResult{}, fmt.Errorf("release workflow clone reconciled media: %w", err)
	}
	value, err := m.private.Get(ownerID, state.Workflow.ID, mediaPrivateResourceID(mediaRef.ID), now)
	if err != nil {
		if errors.Is(err, ErrPrivateResourceUnavailable) || errors.Is(err, ErrPrivateResourceConsumed) {
			finishUnavailableImageHostingReconciliation(&state.Workflow, action)
			return CommandResult{}, nil
		}
		return CommandResult{}, fmt.Errorf("release workflow load reconciled media resource: %w", err)
	}
	resource, ok := value.(RetainedMediaResource)
	if !ok {
		finishUnavailableImageHostingReconciliation(&state.Workflow, action)
		return CommandResult{}, nil
	}
	actionIndex := slices.IndexFunc(snapshot.RequiredActions, func(candidate api.RequiredAction) bool {
		return candidate.ID == action.ID && candidate.Kind == api.RequiredActionReconcileSubmission
	})
	// A crash may retain the effect before its media action was published.
	if actionIndex >= 0 {
		snapshot.RequiredActions = slices.Delete(snapshot.RequiredActions, actionIndex, actionIndex+1)
	}
	snapshot.Failures = slices.DeleteFunc(snapshot.Failures, func(failure api.WorkflowFailure) bool {
		return failure.Failure.Code == api.OperationFailureUnknownOutcome &&
			failure.Failure.Operation == api.OperationKindImageHosting &&
			failure.Resource == action.EffectScopeID
	})
	snapshot.ImageRequirementsPrepared = false
	result, err := m.publishMediaMutation(ownerID, state, nextRevision, now, snapshot, resource)
	if errors.Is(err, ErrInvalidTransition) {
		// Stale downstream authority still requires fresh preparation after recovery.
		finishUnavailableImageHostingReconciliation(&state.Workflow, action)
		return CommandResult{}, nil
	}
	return result, err
}

func finishUnavailableImageHostingReconciliation(workflow *api.ReleaseWorkflow, action api.RequiredAction) {
	workflow.Media = nil
	workflow.Descriptions = nil
	invalidateUploadPlan(workflow)
	workflow.RequiredActions = slices.DeleteFunc(workflow.RequiredActions, func(candidate api.RequiredAction) bool {
		return candidate.ID == action.ID
	})
	workflow.Failures = slices.DeleteFunc(workflow.Failures, func(failure api.WorkflowFailure) bool {
		return failure.Failure.Code == api.OperationFailureUnknownOutcome &&
			failure.Failure.Operation == api.OperationKindImageHosting &&
			failure.Resource == action.EffectScopeID
	})
	if !hasPendingRequiredAction(workflow.RequiredActions) && workflow.Status == api.WorkflowStatusBlocked {
		workflow.Status = api.WorkflowStatusActive
	}
}

func invalidatePreparedAndDownstream(workflow *api.ReleaseWorkflow) {
	workflow.Release = nil
	workflow.HDRAnalysis = nil
	workflow.HDRAnalysisEnabled = false
	workflow.AudioAnalysis = nil
	workflow.AudioAnalysisEnabled = false
	workflow.InputReadiness = nil
	workflow.TrackerCatalog = nil
	workflow.TrackerRuntime = nil
	workflow.Selection = nil
	invalidateProjectionAndDownstream(workflow)
}

func invalidateTrackerAndDownstream(workflow *api.ReleaseWorkflow) {
	workflow.InputReadiness = nil
	workflow.TrackerCatalog = nil
	workflow.TrackerRuntime = nil
	workflow.Selection = nil
	invalidateProjectionAndDownstream(workflow)
}

func invalidateProjectionAndDownstream(workflow *api.ReleaseWorkflow) {
	workflow.ProjectionInstructions = nil
	workflow.TrackerProjections = nil
	invalidatePreflightAndDownstream(workflow)
}

func invalidatePreflightAndDownstream(workflow *api.ReleaseWorkflow) {
	workflow.TrackerPreflight = nil
	invalidateDupeAndDownstream(workflow)
}

func invalidateDupeAndDownstream(workflow *api.ReleaseWorkflow) {
	workflow.Dupes = nil
	workflow.TrackerApproval = nil
	workflow.Media = nil
	workflow.Descriptions = nil
	invalidateUploadPlan(workflow)
}

func invalidateUploadPlan(workflow *api.ReleaseWorkflow) {
	workflow.DryRun = nil
	workflow.UploadResult = nil
	if workflow.Status == api.WorkflowStatusCompleted {
		workflow.Status = api.WorkflowStatusActive
	}
}

func setWorkflowStageStatus(
	workflow *api.ReleaseWorkflow,
	status api.StageStatus,
	actions []api.RequiredAction,
	failures []api.WorkflowFailure,
) {
	workflow.RequiredActions = append([]api.RequiredAction(nil), actions...)
	workflow.Failures = append([]api.WorkflowFailure(nil), failures...)
	if hasPendingRequiredAction(actions) {
		workflow.Status = api.WorkflowStatusBlocked
		return
	}
	switch status {
	case api.StageStatusPending,
		api.StageStatusQueued,
		api.StageStatusReady,
		api.StageStatusBlocked,
		api.StageStatusStale,
		api.StageStatusFailed,
		api.StageStatusPartial,
		api.StageStatusSkipped,
		api.StageStatusRunning,
		api.StageStatusCompleted,
		api.StageStatusExecuted,
		api.StageStatusInterrupted,
		api.StageStatusCanceled,
		api.StageStatusUnavailable:
		workflow.Status = api.WorkflowStatusActive
	}
}

func hasPendingRequiredAction(actions []api.RequiredAction) bool {
	return slices.ContainsFunc(actions, func(action api.RequiredAction) bool {
		return action.Status == "" || action.Status == api.RequiredActionStatusPending
	})
}

func cloneCommandResult(result CommandResult) (CommandResult, error) {
	state := State{Receipts: map[string]commandReceipt{"result": {Result: result}}}
	cloned, err := cloneState(state)
	if err != nil {
		return CommandResult{}, fmt.Errorf("clone workflow command result: %w", err)
	}
	return cloned.Receipts["result"].Result, nil
}
