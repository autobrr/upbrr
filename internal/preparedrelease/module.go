// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package preparedrelease owns immutable, source-scoped prepared-release
// generations and their private preparation resources.
package preparedrelease

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/externalidentity"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/pkg/api"
)

// ContractVersion changes whenever prepared fact semantics or the private seed
// contract become incompatible, forcing persisted generations to be recomputed.
const ContractVersion = "prepared-release-v97-tv-disc-scope-evidence"

// Store is the prepared-release persistence port. Implementations must commit
// facts, identity, and provider metadata as one generation transaction.
type Store interface {
	LoadPreparedRelease(context.Context, string) (api.PreparedRelease, error)
	CommitPreparedRelease(context.Context, api.PreparedRelease) error
	PurgePreparedRelease(context.Context, string) error
	LoadReleaseCorrections(context.Context, string) (api.ReleaseCorrectionsSnapshot, error)
	UpdateReleaseCorrections(context.Context, string, api.ReleaseCorrectionUpdate) (api.ReleaseCorrectionsSnapshot, error)
	CompareAndSwapReleaseCorrections(context.Context, string, uint64, api.StoredReleaseCorrectionsV1) (api.ReleaseCorrectionsSnapshot, error)
	CommitPreparedReleaseWithCorrections(context.Context, api.PreparedRelease, *api.PreparedGeneration, uint64, api.StoredReleaseCorrectionsV1,
		func(uint64) (api.PreparationCompatibility, error)) (uint64, error)
}

// IdentityResolver builds an unpersisted canonical identity candidate. The
// module commits it with the rest of the prepared generation.
type IdentityResolver interface {
	Resolve(context.Context, externalidentity.Request) (externalidentity.Result, error)
}

// Collector finalizes reusable source-derived facts. It does not persist,
// publish, or attach workflow choices/outcomes.
type Collector interface {
	Collect(context.Context, preparationstate.Request) (CollectedFacts, error)
}

// CollectedFacts is the collector-to-owner handoff. Identity and provider
// metadata are supplied by IdentityResolver; source-tracker image receipts
// remain separate until the owner stamps their exact prepared generation.
type CollectedFacts struct {
	PackageInventory           api.PackageInventory
	ImportedScreenshotEvidence *api.ImportedScreenshotEvidence
	// NamingCategory records the category used to derive the collected names.
	// A concrete movie/TV mismatch with the resolved identity prevents generation commit.
	NamingCategory api.CanonicalCategory
	Naming         api.NamingFacts
	Episode        api.EpisodeFacts
	Media          api.MediaFacts
	Disc           api.DiscFacts
	Assessments    api.ReleaseAssessments
	Identity       externalidentity.ResolutionIntent
	Diagnostics    []api.PreparationDiagnostic
	Resources      CollectedResources
}

// CollectedResources is the collector-to-owner handoff for local artifacts
// required by later operations. Resources remain inside the prepared-release
// module and are never included in PreparedRelease. Path fields are host
// filesystem paths.
type CollectedResources struct {
	HDRFileEligibility    map[string]bool
	HDRFileEvidence       map[string]api.HDRSourceEvidence
	SourcePath            string
	VideoPath             string
	FileList              []string
	MediaInfoJSONPath     string
	MediaInfoTextPath     string
	DVDIFOPath            string
	DVDVOBPath            string
	DVDVOBMediaInfoJSON   string
	DVDVOBMediaInfoText   string
	SceneNFOPath          string
	DescriptionTemplate   string
	SelectedBDMVPlaylists []api.PlaylistInfo
	Discs                 []preparationstate.DiscResource
	ClientEvidence        preparationstate.ClientEvidenceSnapshot
}

type privateResourcesHydrator interface {
	HydratePrivateResources(context.Context, preparationstate.Request) (CollectedResources, error)
}

// Module owns one current immutable generation and private envelope per
// normalized source. It serializes mutation for the same source while allowing
// different sources to prepare concurrently.
type Module struct {
	store     Store
	identity  IdentityResolver
	collector Collector
	logger    api.Logger
	now       func() time.Time

	mu        sync.RWMutex
	envelopes map[string]envelope
	gates     sourceGates
}

// New borrows persistence, identity, collection, and an optional diagnostic logger.
func New(store Store, identity IdentityResolver, collector Collector, logger ...api.Logger) (*Module, error) {
	if store == nil {
		return nil, errors.New("prepared release: store is required")
	}
	if identity == nil {
		return nil, errors.New("prepared release: identity resolver is required")
	}
	if collector == nil {
		return nil, errors.New("prepared release: fact collector is required")
	}
	var fallback api.Logger = api.NopLogger{}
	if len(logger) > 0 && logger[0] != nil {
		fallback = logger[0]
	}
	return &Module{
		logger:    fallback,
		store:     store,
		identity:  identity,
		collector: collector,
		now:       func() time.Time { return time.Now().UTC() },
		envelopes: make(map[string]envelope),
	}, nil
}

// Prepare serializes same-source work and returns a detached copy of the exact
// compatible generation when reuse is allowed. Otherwise it commits a new
// generation before publishing it; failed collection or commit leaves the
// prior published generation intact.
func (m *Module) Prepare(ctx context.Context, input api.PrepareInput) (api.PrepareResult, error) {
	resolved, err := m.ResolveInput(ctx, input, api.ReleaseCorrectionUpdate{Mode: api.ReleaseCorrectionUpdateInherit})
	if err != nil {
		return api.PrepareResult{}, err
	}
	return m.PrepareResolved(ctx, resolved)
}

// PrepareResolved validates the accepted correction revision before collecting
// and committing facts. Concurrent edits reject the old generation.
// A movie/TV naming-category mismatch returns a CorrectionConflictError without
// committing a generation. Retired corrections may still be removed from storage.
func (m *Module) PrepareResolved(ctx context.Context, resolved api.ResolvedPreparationInput) (api.PrepareResult, error) {
	input := resolved.Input
	if m == nil || m.store == nil || m.identity == nil || m.collector == nil {
		return api.PrepareResult{}, errors.New("prepared release: module is not initialized")
	}
	if ctx == nil {
		return api.PrepareResult{}, errors.New("prepared release: context is required")
	}
	normalized, err := normalizePrepareInput(input)
	if err != nil {
		return api.PrepareResult{}, err
	}
	input = normalized.input
	effective := effectivePrepareInput(input)

	releaseGate, err := m.gates.acquire(ctx, normalized.sourceKey)
	if err != nil {
		return api.PrepareResult{}, fmt.Errorf("prepared release: wait for source: %w", err)
	}
	defer releaseGate()
	if err := ctx.Err(); err != nil {
		return api.PrepareResult{}, fmt.Errorf("prepared release: prepare canceled: %w", err)
	}

	api.EmitPreparationProgress(
		ctx,
		api.NewPreparationProgressUpdate(api.PreparationPhaseSourceInspection, api.PreparationProgressRunning, "Inspecting source layout."),
	)
	layout, err := sourcelayout.Resolve(ctx, input.SourcePath)
	if err != nil {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhaseSourceInspection, api.PreparationProgressFailed, "Source inspection failed."),
		)
		return api.PrepareResult{}, fmt.Errorf("prepared release: resolve source layout: %w", err)
	}
	manifest, sourceFingerprint, err := inspectSource(ctx, input, layout)
	if err != nil {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhaseSourceInspection, api.PreparationProgressFailed, "Source inspection failed."),
		)
		return api.PrepareResult{}, err
	}
	verifiedSource, err := validatedVerifiedSource(manifest, sourceFingerprint, input.VerifiedSource)
	if err != nil {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhaseSourceInspection, api.PreparationProgressFailed, "Source changed during verification."),
		)
		return api.PrepareResult{}, err
	}
	identitySourceFingerprint := sourceFingerprint
	if verifiedSource.Digest != "" {
		identitySourceFingerprint = fmt.Sprintf("%x", sha256.Sum256([]byte(sourceFingerprint+":"+verifiedSource.Digest)))
	}
	if sourceFingerprint != resolved.SourceFingerprint {
		return api.PrepareResult{}, fmt.Errorf("prepared release: source changed after input resolution: %w", api.ErrCorrectionConflict)
	}
	currentCorrections, err := m.store.LoadReleaseCorrections(ctx, input.SourcePath)
	if err != nil {
		return api.PrepareResult{}, fmt.Errorf("prepared release: load accepted corrections: %w", err)
	}
	if currentCorrections.Revision != resolved.Corrections.Revision {
		return api.PrepareResult{}, api.ErrCorrectionConflict
	}
	api.EmitPreparationProgress(
		ctx,
		api.NewPreparationProgressUpdate(api.PreparationPhaseSourceInspection, api.PreparationProgressCompleted, "Source inspection complete."),
	)
	api.EmitPreparationProgress(
		ctx,
		api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressRunning, "Checking prepared generation compatibility."),
	)
	compatibility, err := preparationCompatibilityForSource(effective, sourceFingerprint, resolved.Corrections.Revision, layout.DiscType)
	if err != nil {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressFailed, "Prepared cache check failed."),
		)
		return api.PrepareResult{}, err
	}

	current, hasCurrent, err := m.loadCurrent(ctx, input.SourcePath)
	if err != nil {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressFailed, "Prepared cache check failed."),
		)
		return api.PrepareResult{}, err
	}
	// A remembered BDMV selection is repository state, not part of the input
	// fingerprint. Keep that compatibility fallback non-cacheable so a changed
	// remembered selection cannot silently reuse an older generation. Normal CLI
	// and WebUI calls carry their resolved selection directly and remain reusable.
	reuseAllowed := layout.DiscType != "BDMV" || input.Instructions.Playlist.Set
	forceClientRefresh := input.Controls.ForceRecheck != nil && *input.Controls.ForceRecheck
	retryProviderLookup := !input.RequirePrepared && NeedsProviderLookupRetry(current, input.Instructions.Identity)
	if hasCurrent && reuseAllowed && !retryProviderLookup && !input.Force && !input.ExternalFreshness.RequiresRefresh() && !forceClientRefresh &&
		!input.Controls.CaptureHDRMetadata && input.Controls.BlurayDetails == nil &&
		(input.ExternalFreshness != api.ExternalFreshnessLoad || input.RequirePrepared) &&
		current.Compatibility == compatibility && current.Identity.Resolution.SourceFingerprint == identitySourceFingerprint {
		// Public prepared rows omit private byte-verification evidence. Restore
		// it only from the current active input's validated private manifest.
		if verifiedSource.Version != "" {
			current.SourceIdentity = verifiedSource
		}
		if err := validateGeneration(current); err != nil {
			api.EmitPreparationProgress(
				ctx,
				api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressFailed, "Prepared cache check failed."),
			)
			return api.PrepareResult{}, err
		}
		cache := "memory"
		if !m.hasPublishedGeneration(current.Source.SourcePath, current.Generation) {
			cache = "persisted"
			hydrator, ok := m.collector.(privateResourcesHydrator)
			if !ok {
				return api.PrepareResult{}, errors.New("prepared release: collector cannot hydrate private resources")
			}
			finish := api.BeginPreparationProgress(ctx, api.PreparationPhaseClientDiscovery, "Hydrating private prepared resources.")
			resources, hydrateErr := hydrator.HydratePrivateResources(ctx, preparationstate.Request{
				Input:                     effective,
				Manifest:                  current.Source,
				Layout:                    layout,
				SourceFingerprint:         sourceFingerprint,
				IdentitySourceFingerprint: identitySourceFingerprint,
			})
			finish(hydrateErr)
			if hydrateErr != nil {
				return api.PrepareResult{}, fmt.Errorf("prepared release: hydrate persisted private resources: %w", hydrateErr)
			}
			owned := envelopeFromPersisted(current, input)
			owned.resources = mergePreparationResources(owned.resources, resourcesFromCollected(resources))
			owned.result.Diagnostics = append(owned.result.Diagnostics, sourceSeasonDiagnostics(owned)...)
			m.publish(owned)
		}
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressCompleted, "Reused the compatible prepared generation."),
		)
		skipReusedPreparationStages(ctx)
		latest, err := m.store.LoadReleaseCorrections(ctx, input.SourcePath)
		if err != nil {
			return api.PrepareResult{}, fmt.Errorf("prepared release: verify reused correction revision: %w", err)
		}
		if latest.Revision != resolved.Corrections.Revision {
			return api.PrepareResult{}, api.ErrCorrectionConflict
		}
		owned, err := m.resolveEnvelope(ctx, api.ReleaseRef{SourcePath: current.Source.SourcePath, Generation: current.Generation})
		if err != nil {
			return api.PrepareResult{}, err
		}
		m.logPreparedFacts(ctx, current, cache, resolved.Corrections.Revision)
		return cloneResult(api.PrepareResult{
			Diagnostics:           append(preparedMetadataDiagnostics(current), sourceSeasonDiagnostics(owned)...),
			Release:               current,
			EffectiveInstructions: input.Instructions,
			Corrections:           resolved.Corrections,
		})
	}
	if input.RequirePrepared {
		api.EmitPreparationProgress(
			ctx,
			api.NewPreparationProgressUpdate(
				api.PreparationPhasePreparedCache,
				api.PreparationProgressFailed,
				"A compatible prepared generation is required.",
			),
		)
		return api.PrepareResult{}, api.NewOperationError(api.OperationFailure{
			Code:      api.OperationFailureIncompatibleGeneration,
			Operation: api.OperationKindPreparation,
			Message:   "A compatible prepared generation is required. Prepare the input again.",
			Recovery:  api.OperationRecoveryReprepare,
		}, &IncompatiblePreparationError{SourcePath: input.SourcePath, Reason: "compatible prepared generation is required"})
	}
	api.EmitPreparationProgress(
		ctx,
		api.NewPreparationProgressUpdate(api.PreparationPhasePreparedCache, api.PreparationProgressCompleted, "A new prepared generation is required."),
	)

	generation := api.PreparedGeneration(1)
	if hasCurrent {
		generation = current.Generation + 1
		if generation == 0 {
			return api.PrepareResult{}, errors.New("prepared release: generation overflow")
		}
	}
	collected, err := m.collector.Collect(ctx, preparationstate.Request{
		Input:                     effective,
		Manifest:                  manifest,
		Layout:                    layout,
		SourceFingerprint:         sourceFingerprint,
		IdentitySourceFingerprint: identitySourceFingerprint,
		IdentityResetFields:       slices.Clone(resolved.Corrections.Corrections.IdentityResetFields),
		RetainedClientEvidence:    m.retainedClientEvidence(effective, compatibility, current.Generation),
	})
	if err != nil {
		return api.PrepareResult{}, fmt.Errorf("prepared release: collect facts: %w", err)
	}
	capturesPublished := false
	defer func() {
		if !capturesPublished {
			for _, disc := range collected.Resources.Discs {
				preparationstate.ReleaseHDRCaptures(disc.HDRCaptures)
			}
		}
	}()
	// Confirmation survives ordinary fact refreshes for an unchanged source and
	// exact selected timeline. An explicit native recheck replaces the old fact.
	if hasCurrent && current.Compatibility.SourceFingerprint == sourceFingerprint && !input.Controls.CaptureHDRMetadata {
		for discIndex, disc := range collected.Disc.Items {
			for reportIndex, report := range disc.Reports {
				for _, previousDisc := range current.Disc.Items {
					if previousDisc.ID != disc.ID {
						continue
					}
					for _, previousReport := range previousDisc.Reports {
						if previousReport.Playlist.ID == report.Playlist.ID && previousReport.Playlist.File == report.Playlist.File {
							collected.Disc.Items[discIndex].Reports[reportIndex].HDR10PlusConfirmed = previousReport.HDR10PlusConfirmed
						}
					}
				}
			}
		}
	}
	manifest.SelectedPlaylists = clonePreparedPlaylists(collected.Disc.SelectedPlaylists())
	identityIntent := collected.Identity
	identityIntent.IdentityResetFields = slices.Clone(resolved.Corrections.Corrections.IdentityResetFields)
	mergeFactInstructions(&identityIntent, input.Instructions)
	identityFinish := api.BeginPreparationProgress(ctx, api.PreparationPhaseCanonicalIdentity, "Resolving canonical identity.")
	identityResult, err := m.identity.Resolve(ctx, externalidentity.Request{
		SourcePath:        manifest.SourcePath,
		SourceFingerprint: identitySourceFingerprint,
		Generation:        generation,
		Intent:            identityIntent,
	})
	if err != nil {
		identityFinish(err)
		return api.PrepareResult{}, fmt.Errorf("prepared release: resolve identity: %w", err)
	}
	identityFinish(nil)
	tvdbOwnsYear := identityResult.Identity.Category == api.CanonicalCategoryTV &&
		identityResult.ProviderMetadata.TVDBNamingAvailable(input.SourcePath, identityResult.Identity)
	if collected.NamingCategory == api.CanonicalCategoryMovie && identityResult.Identity.Category == api.CanonicalCategoryTV ||
		collected.NamingCategory == api.CanonicalCategoryTV && identityResult.Identity.Category == api.CanonicalCategoryMovie {
		cleaned, err := api.ApplyReleaseCorrectionUpdate(resolved.Corrections, api.ReleaseCorrectionUpdate{Mode: api.ReleaseCorrectionUpdateInherit})
		if err != nil {
			return api.PrepareResult{}, fmt.Errorf("prepared release: sanitize mismatched corrections: %w", err)
		}
		discardProviderOwnedCorrections(&cleaned, tvdbOwnsYear)
		if !reflect.DeepEqual(cleaned, resolved.Corrections.Corrections) {
			if _, err := m.store.CompareAndSwapReleaseCorrections(ctx, input.SourcePath, resolved.Corrections.Revision, cleaned); err != nil {
				return api.PrepareResult{}, fmt.Errorf("prepared release: persist sanitized corrections: %w", err)
			}
		}
		return api.PrepareResult{}, &api.CorrectionConflictError{
			Field:  api.CorrectionFieldReleaseNameCategory,
			Reason: "resolved category differs from collected names; select Category and refresh metadata",
		}
	}
	finalCorrections, err := m.finalizeCorrectionBindings(ctx, resolved, identityResult.Identity, tvdbOwnsYear)
	if err != nil {
		return api.PrepareResult{}, err
	}
	input.Instructions, err = effectiveCorrectionInstructions(input.Instructions, finalCorrections)
	if err != nil {
		return api.PrepareResult{}, err
	}
	if input.VerifiedSource != nil {
		if err := VerifySourceManifestStability(ctx, manifest); err != nil {
			return api.PrepareResult{}, err
		}
	}
	if input.Instructions.Metadata.Anime != nil {
		collected.Media.Anime = *input.Instructions.Metadata.Anime
		collected.Media.AnimeKnown = true
	}
	preparedAt := m.now().UTC()
	// Only current collection receipts enter the generation; prior provider
	// snapshots cannot restore missing or superseded image acceptance.
	identityResult.ProviderMetadata.ImportedScreenshotEvidence = collected.ImportedScreenshotEvidence.Clone()
	manifest.PackageInventory = collected.PackageInventory.Clone()
	release := api.PreparedRelease{
		Generation:       generation,
		Compatibility:    compatibility,
		Source:           manifest,
		SourceIdentity:   verifiedSource,
		Naming:           collected.Naming,
		Episode:          collected.Episode,
		Media:            collected.Media,
		Disc:             collected.Disc,
		Identity:         identityResult.Identity,
		ProviderMetadata: identityResult.ProviderMetadata,
		Assessments:      normalizeAssessments(collected.Assessments),
		PreparedAt:       preparedAt,
	}
	commitFinish := api.BeginPreparationProgress(ctx, api.PreparationPhaseGenerationCommit, "Committing prepared generation.")
	if err := validateGeneration(release); err != nil {
		commitFinish(err)
		return api.PrepareResult{}, err
	}
	var equivalentPrevious *api.ReleaseRef
	var expectedPreviousGeneration *api.PreparedGeneration
	if hasCurrent && reuseAllowed && !input.Force && !input.ExternalFreshness.RequiresRefresh() &&
		input.ExternalFreshness != api.ExternalFreshnessLoad && !forceClientRefresh &&
		!input.Controls.CaptureHDRMetadata && !input.Controls.ConfirmBDMVRescan && verifiedSource.Version != "" {
		// Persistence omits private source samples and provider availability.
		// Compare the complete published predecessor only while its exact stored
		// generation, source and compatibility remain current.
		m.mu.RLock()
		prior, published := m.envelopes[canonicalSourceKey(input.SourcePath)]
		m.mu.RUnlock()
		previous := prior.result.Release
		if published && prior.completeFacts && previous.Generation == current.Generation && previous.Source.SourcePath == current.Source.SourcePath &&
			previous.Compatibility == current.Compatibility && previous.SourceIdentity.Version != "" &&
			equivalentPreparedFacts(previous, release) {
			expectedPreviousGeneration = &current.Generation
			equivalentPrevious = &api.ReleaseRef{SourcePath: current.Source.SourcePath, Generation: current.Generation}
		}
	}
	committedRevision, err := m.store.CommitPreparedReleaseWithCorrections(
		ctx,
		release,
		expectedPreviousGeneration,
		resolved.Corrections.Revision,
		finalCorrections,
		func(revision uint64) (api.PreparationCompatibility, error) {
			committedCompatibility, err := preparationCompatibilityForSource(effectivePrepareInput(input), sourceFingerprint, revision, layout.DiscType)
			if err == nil {
				release.Compatibility = committedCompatibility
			}
			return committedCompatibility, err
		},
	)
	if err != nil {
		commitFinish(err)
		return api.PrepareResult{}, fmt.Errorf("prepared release: commit generation: %w", err)
	}

	diagnostics := append([]api.PreparationDiagnostic(nil), collected.Diagnostics...)
	diagnostics = append(diagnostics, identityResult.Diagnostics...)
	diagnostics = append(diagnostics, imdbEditionDiagnostics(release)...)
	owned := envelope{
		completeFacts: true,
		result: api.PrepareResult{
			EquivalentPreviousRelease: equivalentPrevious,
			Release:                   release,
			Diagnostics:               diagnostics,
			EffectiveInstructions:     input.Instructions,
			Corrections:               api.ReleaseCorrectionsSnapshot{Corrections: finalCorrections, Revision: committedRevision},
		},
		resources: mergePreparationResources(resourcesFromManifest(manifest, input), resourcesFromCollected(collected.Resources)),
	}
	owned.result.Diagnostics = append(owned.result.Diagnostics, sourceSeasonDiagnostics(owned)...)
	m.publish(owned)
	capturesPublished = true
	commitFinish(nil)
	m.logPreparedFacts(ctx, release, "collected", committedRevision)
	return cloneResult(owned.result)
}

// equivalentPreparedFacts excludes only generation and collection bookkeeping.
// Identity provenance, overrides, dependencies, conflicts and resolution intent
// remain authoritative, as do provider availability and all source samples.
// NeedsProviderLookupRetry reports whether ordinary preparation can recover a pending provider lookup.
func NeedsProviderLookupRetry(release api.PreparedRelease, overrides api.ExternalIDOverrides) bool {
	tmdb := release.ProviderMetadata.TMDB
	return tmdb != nil && (tmdb.LogoLookupPending ||
		tmdb.Anime && (tmdb.AnimeLookupPending || tmdb.AnimeSeason == "") &&
			overrides.MALID == nil && release.Identity.Provenance.MAL != api.IdentityProvenanceRetained &&
			release.Identity.Overrides.MAL != api.OverrideStateValue && release.Identity.Overrides.MAL != api.OverrideStateClear)
}

func equivalentPreparedFacts(previous, candidate api.PreparedRelease) bool {
	normalize := func(release api.PreparedRelease) api.PreparedRelease {
		release.Generation = 0
		release.Compatibility.FactInstructionFingerprint = ""
		release.PreparedAt = time.Time{}
		release.Identity.Generation = 0
		release.Identity.ResolvedAt = time.Time{}
		release.ProviderMetadata.Generation = 0
		release.ProviderMetadata.UpdatedAt = time.Time{}
		return release
	}
	return reflect.DeepEqual(normalize(previous), normalize(candidate))
}

// skipReusedPreparationStages emits terminal skipped updates for work supplied
// by a compatible prepared generation.
func skipReusedPreparationStages(ctx context.Context) {
	for _, phase := range []api.PreparationProgressPhase{
		api.PreparationPhaseSourceEvidence,
		api.PreparationPhaseBDInfo,
		api.PreparationPhaseClientDiscovery,
		api.PreparationPhaseTrackerEvidence,
		api.PreparationPhaseMediaInfoIdentity,
		api.PreparationPhaseArrIdentity,
		api.PreparationPhaseExternalIdentity,
		api.PreparationPhaseMediaFacts,
		api.PreparationPhaseCanonicalIdentity,
		api.PreparationPhaseGenerationCommit,
	} {
		api.SkipPreparationProgress(ctx, phase, "Reused from the compatible prepared generation.")
	}
}

// Export returns an opaque immutable seed for one exact published generation.
func (m *Module) Export(ctx context.Context, ref api.ReleaseRef) (Seed, error) {
	if m == nil {
		return Seed{}, errors.New("prepared release: module is not initialized")
	}
	if ctx == nil {
		return Seed{}, errors.New("prepared release: context is required")
	}
	normalized, err := normalizeSourcePath(ref.SourcePath)
	if err != nil || ref.Generation == 0 {
		return Seed{}, internalerrors.ErrInvalidInput
	}
	key := canonicalSourceKey(normalized)
	if err := ctx.Err(); err != nil {
		return Seed{}, fmt.Errorf("prepared release: export canceled: %w", err)
	}
	m.mu.RLock()
	owned, ok := m.envelopes[key]
	m.mu.RUnlock()
	if !ok || owned.result.Release.Generation != ref.Generation {
		return Seed{}, &StalePreparationError{
			SourcePath: key,
			Generation: ref.Generation,
			Reason:     StaleReasonGeneration,
		}
	}
	cloned, err := cloneEnvelope(owned)
	if err != nil {
		return Seed{}, err
	}
	// Provisional files stay with their owner; seeds transfer only source-bound failures.
	for index := range cloned.resources.discs {
		for name, capture := range cloned.resources.discs[index].HDRCaptures {
			if capture.Failure == nil {
				delete(cloned.resources.discs[index].HDRCaptures, name)
				continue
			}
			cloned.resources.discs[index].HDRCaptures[name] = preparationstate.HDRCaptureResource{
				Failure: capture.Failure, SourceFingerprint: capture.SourceFingerprint,
			}
		}
	}
	return Seed{payload: cloned}, nil
}

// ResolveResult validates one exact published generation and returns a cloned
// public projection without exposing preparation resources.
func (m *Module) ResolveResult(ctx context.Context, ref api.ReleaseRef) (api.PrepareResult, error) {
	owned, err := m.resolveEnvelope(ctx, ref)
	if err != nil {
		return api.PrepareResult{}, err
	}
	return cloneResult(owned.result)
}

// Import validates and publishes an opaque seed. Persistence completes before
// the in-memory generation becomes visible.
func (m *Module) Import(ctx context.Context, seed Seed) (api.ReleaseRef, error) {
	if m == nil || m.store == nil {
		return api.ReleaseRef{}, errors.New("prepared release: module is not initialized")
	}
	if ctx == nil {
		return api.ReleaseRef{}, errors.New("prepared release: context is required")
	}
	owned, err := seed.clonePayload()
	if err != nil {
		return api.ReleaseRef{}, err
	}
	release := owned.result.Release
	normalized, err := normalizeSourcePath(release.Source.SourcePath)
	if err != nil || release.Generation == 0 {
		return api.ReleaseRef{}, internalerrors.ErrInvalidInput
	}
	key := canonicalSourceKey(normalized)
	if err := validateGeneration(release); err != nil {
		return api.ReleaseRef{}, err
	}

	releaseGate, err := m.gates.acquire(ctx, key)
	if err != nil {
		return api.ReleaseRef{}, fmt.Errorf("prepared release: wait to import source: %w", err)
	}
	defer releaseGate()
	current, found, err := m.loadCurrent(ctx, release.Source.SourcePath)
	if err != nil {
		return api.ReleaseRef{}, err
	}
	if err := validateSeedSource(ctx, owned); err != nil {
		return api.ReleaseRef{}, err
	}
	if found && current.Generation > release.Generation {
		return api.ReleaseRef{}, &StalePreparationError{
			SourcePath: key,
			Generation: release.Generation,
			Reason:     StaleReasonGeneration,
		}
	}
	if found && current.Generation == release.Generation && current.Compatibility != release.Compatibility {
		return api.ReleaseRef{}, &IncompatiblePreparationError{SourcePath: key, Reason: "generation compatibility differs"}
	}
	if !found || current.Generation != release.Generation {
		if err := m.store.CommitPreparedRelease(ctx, release); err != nil {
			return api.ReleaseRef{}, fmt.Errorf("prepared release: import generation: %w", err)
		}
	}
	m.publish(owned)
	return api.ReleaseRef{SourcePath: release.Source.SourcePath, Generation: release.Generation}, nil
}

// Purge removes persisted and published prepared state for sourcePath.
func (m *Module) Purge(ctx context.Context, sourcePath string) error {
	if m == nil || m.store == nil {
		return errors.New("prepared release: module is not initialized")
	}
	normalized, err := normalizeSourcePath(sourcePath)
	if err != nil {
		return err
	}
	key := canonicalSourceKey(normalized)
	releaseGate, err := m.gates.acquire(ctx, key)
	if err != nil {
		return fmt.Errorf("prepared release: wait to purge source: %w", err)
	}
	defer releaseGate()
	if err := m.store.PurgePreparedRelease(ctx, normalized); err != nil {
		return fmt.Errorf("prepared release: purge: %w", err)
	}
	m.mu.Lock()
	prior := m.envelopes[key]
	delete(m.envelopes, key)
	m.mu.Unlock()
	for _, disc := range prior.resources.discs {
		preparationstate.ReleaseHDRCaptures(disc.HDRCaptures)
	}
	return nil
}

// Invalidate removes one published prepared generation without changing
// persisted state. History cleanup calls it after durable cleanup succeeds and
// before its writer reservation releases.
func (m *Module) Invalidate(sourcePath string) {
	if m == nil {
		return
	}
	normalized, err := normalizeSourcePath(sourcePath)
	if err != nil {
		return
	}
	m.mu.Lock()
	key := canonicalSourceKey(normalized)
	prior := m.envelopes[key]
	delete(m.envelopes, key)
	m.mu.Unlock()
	for _, disc := range prior.resources.discs {
		preparationstate.ReleaseHDRCaptures(disc.HDRCaptures)
	}
}

func (m *Module) loadCurrent(ctx context.Context, sourcePath string) (api.PreparedRelease, bool, error) {
	release, err := m.store.LoadPreparedRelease(ctx, sourcePath)
	if err == nil {
		cloned, cloneErr := release.Clone()
		if cloneErr != nil {
			return api.PreparedRelease{}, false, fmt.Errorf("prepared release: clone current release: %w", cloneErr)
		}
		return cloned, true, nil
	}
	if errors.Is(err, internalerrors.ErrNotFound) {
		return api.PreparedRelease{}, false, nil
	}
	return api.PreparedRelease{}, false, fmt.Errorf("prepared release: load current: %w", err)
}

func (m *Module) publish(owned envelope) {
	key := canonicalSourceKey(owned.result.Release.Source.SourcePath)
	cloned, err := cloneEnvelope(owned)
	if err != nil {
		panic(fmt.Sprintf("prepared release: clone validated generation for publication: %v", err))
	}
	m.mu.Lock()
	prior := m.envelopes[key]
	m.envelopes[key] = cloned
	m.mu.Unlock()
	for _, disc := range prior.resources.discs {
		for name, capture := range disc.HDRCaptures {
			keep := false
			for _, current := range cloned.resources.discs {
				if current.HDRCaptures[name].Directory == capture.Directory {
					keep = true
				}
			}
			if !keep {
				preparationstate.ReleaseHDRCaptures(map[string]preparationstate.HDRCaptureResource{name: capture})
			}
		}
	}
}

func (m *Module) hasPublishedGeneration(sourcePath string, generation api.PreparedGeneration) bool {
	key := canonicalSourceKey(sourcePath)
	m.mu.RLock()
	current, ok := m.envelopes[key]
	m.mu.RUnlock()
	return ok && current.result.Release.Generation == generation
}

func (m *Module) retainedClientEvidence(
	input api.PrepareInput,
	compatibility api.PreparationCompatibility,
	generation api.PreparedGeneration,
) *preparationstate.ClientEvidenceSnapshot {
	if input.Force || input.ExternalFreshness == api.ExternalFreshnessLoad || input.Controls.ForceRecheck != nil && *input.Controls.ForceRecheck {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	current, ok := m.envelopes[canonicalSourceKey(input.SourcePath)]
	if !ok || current.result.Release.Generation != generation || current.resources.policy.KeepFolder != input.Policy.KeepFolder ||
		current.result.Release.Compatibility.SourceFingerprint != compatibility.SourceFingerprint ||
		current.resources.playlist.Set != input.Instructions.Playlist.Set || current.resources.playlist.UseAll != input.Instructions.Playlist.UseAll ||
		!slices.Equal(current.resources.playlist.Selected, input.Instructions.Playlist.Selected) ||
		input.VerifiedSource != nil && current.result.Release.SourceIdentity.Digest != input.VerifiedSource.Identity.Digest {
		return nil
	}
	evidence := current.resources.clientEvidence
	if evidence.Disposition != preparationstate.ClientEvidenceDispositionSearched || evidence.Policy.Skip != input.Search.Skip ||
		evidence.Policy.InfoHash != input.Search.InfoHash ||
		evidence.Policy.SourceClient != input.Search.SourceClient || evidence.Policy.IgnoreSource != input.Search.IgnoreSource ||
		(evidence.Policy.Client == nil) != (input.Search.Client == nil) ||
		evidence.Policy.Client != nil && *evidence.Policy.Client != *input.Search.Client {
		return nil
	}
	retained := preparationstate.CloneClientEvidenceSnapshot(evidence)
	return &retained
}

func mergeFactInstructions(intent *externalidentity.ResolutionIntent, instructions api.ReleaseFactInstructions) {
	intent.ProviderOverrides = cloneExternalIDOverrides(instructions.Identity)
	if instructions.Category != nil {
		value := *instructions.Category
		intent.CategoryOverride = &value
	}
}

func normalizeAssessments(value api.ReleaseAssessments) api.ReleaseAssessments {
	if value.MediaInfoUniqueID == "" {
		value.MediaInfoUniqueID = api.UniqueIDStatusUnknown
	}
	if value.MediaInfoEncodeSettings == "" {
		value.MediaInfoEncodeSettings = api.EncodeSettingsStatusUnknown
	}
	if value.VideoBitrate.Status == "" {
		value.VideoBitrate.Status = api.VideoBitrateStatusUnknown
	}
	if value.Naming.Status == "" {
		value.Naming.Status = api.NamingStatusUnknown
	}
	value.Naming.Missing = append([]api.NamingRequirement(nil), value.Naming.Missing...)
	return value
}

func validateGeneration(release api.PreparedRelease) error {
	if release.Generation == 0 || canonicalSourceKey(release.Source.SourcePath) == "" {
		return internalerrors.ErrInvalidInput
	}
	if release.Compatibility.ContractVersion != ContractVersion {
		return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: "unsupported prepared-release contract"}
	}
	if document := release.Naming.GeneratedName; document != nil {
		if err := document.Validate(); err != nil {
			return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: "invalid generated name components; reprepare the release"}
		}
	}
	if strings.TrimSpace(release.Compatibility.SourceFingerprint) == "" ||
		strings.TrimSpace(release.Compatibility.FactInstructionFingerprint) == "" ||
		strings.TrimSpace(release.Compatibility.PolicyFingerprint) == "" {
		return internalerrors.ErrInvalidInput
	}
	if release.SourceIdentity.Version != "" &&
		(release.SourceIdentity.Version != api.SourceContentIdentityVersion || !validIdentityDigest(release.SourceIdentity.Digest) ||
			strings.TrimSpace(release.SourceIdentity.ManifestFingerprint) == "") {
		return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: "invalid verified source identity"}
	}
	if release.Identity.Generation != release.Generation || release.ProviderMetadata.Generation != release.Generation ||
		canonicalSourceKey(release.Identity.SourcePath) != canonicalSourceKey(release.Source.SourcePath) ||
		canonicalSourceKey(release.ProviderMetadata.SourcePath) != canonicalSourceKey(release.Source.SourcePath) {
		return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: "generation components differ"}
	}
	if reason := providerIdentityMismatch(release); reason != "" {
		return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: reason}
	}
	if reason := discProjectionMismatch(release); reason != "" {
		return &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: reason}
	}
	return nil
}

func discProjectionMismatch(release api.PreparedRelease) string {
	disc := release.Disc
	if release.Source.Classification.DiscCount != len(disc.Items) {
		return "disc inventory count differs from canonical facts"
	}
	if release.Source.Classification.DiscType != disc.Type {
		return "disc type differs from source classification"
	}
	selected := disc.SelectedPlaylists()
	if !reflect.DeepEqual(selected, release.Source.SelectedPlaylists) {
		return "selected playlist projection differs from canonical disc facts"
	}
	if disc.PlaylistCount != len(selected) || disc.Summary != disc.AggregateSummary() {
		return "disc scalar projection differs from canonical disc facts"
	}
	itemByID := make(map[string]api.DiscItemFacts, len(disc.Items))
	for _, item := range disc.Items {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Name) == "" || item.Type != disc.Type {
			return "canonical disc item is invalid"
		}
		if _, exists := itemByID[item.ID]; exists {
			return "canonical disc IDs are not unique"
		}
		itemByID[item.ID] = item
		primaryReport := -1
		for index, report := range item.Reports {
			if strings.TrimSpace(report.Playlist.ID) == "" || report.Playlist.DiscID != item.ID || report.Playlist.DiscName != item.Name {
				return "canonical disc report identity is invalid"
			}
			if item.Type != "BDMV" {
				return "non-BDMV disc contains canonical reports"
			}
			if primaryReport < 0 || report.Playlist.Score > item.Reports[primaryReport].Playlist.Score {
				primaryReport = index
			}
		}
		if primaryReport >= 0 && item.DurationSeconds != item.Reports[primaryReport].Playlist.Duration {
			return "disc duration differs from canonical primary report"
		}
	}
	for _, entry := range release.Source.Entries {
		if entry.DiscID == "" {
			continue
		}
		if _, exists := itemByID[entry.DiscID]; !exists {
			return "source manifest references an unknown disc"
		}
	}
	expectedDiscID, expectedReportID, expectedDuration, expectedVOBSet := disc.CanonicalPrimary()
	if disc.PrimaryDiscID != expectedDiscID || disc.PrimaryReportID != expectedReportID ||
		disc.DurationSeconds != expectedDuration || disc.DVDVOBSet != expectedVOBSet {
		return "disc primary projection differs from canonical disc items"
	}
	return ""
}

func providerIdentityMismatch(release api.PreparedRelease) string {
	metadata := release.ProviderMetadata
	identity := release.Identity
	checks := []struct {
		provider api.IdentityProvider
		present  bool
		ownID    int
		identity int
	}{
		{
			provider: api.IdentityProviderTMDB,
			present:  metadata.TMDB != nil,
			ownID:    metadataIDTMDB(metadata.TMDB),
			identity: identity.TMDBID,
		},
		{
			provider: api.IdentityProviderIMDB,
			present:  metadata.IMDB != nil,
			ownID:    metadataIDIMDB(metadata.IMDB),
			identity: identity.IMDBID,
		},
		{
			provider: api.IdentityProviderTVDB,
			present:  metadata.TVDB != nil,
			ownID:    metadataIDTVDB(metadata.TVDB),
			identity: identity.TVDBID,
		},
		{
			provider: api.IdentityProviderTVmaze,
			present:  metadata.TVmaze != nil,
			ownID:    metadataIDTVmaze(metadata.TVmaze),
			identity: identity.TVmazeID,
		},
		{
			provider: api.IdentityProviderMAL,
			present:  metadata.AniList != nil,
			ownID:    metadataIDMAL(metadata.AniList),
			identity: identity.MALID,
		},
	}
	for _, check := range checks {
		if check.present && (check.ownID <= 0 || check.identity <= 0 || check.ownID != check.identity) {
			return fmt.Sprintf("%s provider metadata does not match canonical identity", check.provider)
		}
	}
	return ""
}

func metadataIDTMDB(value *api.TMDBMetadata) int {
	if value == nil {
		return 0
	}
	return value.TMDBID
}

func metadataIDIMDB(value *api.IMDBMetadata) int {
	if value == nil {
		return 0
	}
	return value.IMDBID
}

func metadataIDTVDB(value *api.TVDBMetadata) int {
	if value == nil {
		return 0
	}
	return value.TVDBID
}

func metadataIDTVmaze(value *api.TVmazeMetadata) int {
	if value == nil {
		return 0
	}
	return value.TVmazeID
}

func metadataIDMAL(value *api.AniListMetadata) int {
	if value == nil {
		return 0
	}
	return value.MALID
}

func cloneResult(result api.PrepareResult) (api.PrepareResult, error) {
	cloned, err := result.Clone()
	if err != nil {
		return api.PrepareResult{}, fmt.Errorf("prepared release: clone result: %w", err)
	}
	return cloned, nil
}

func cloneExternalIDOverrides(value api.ExternalIDOverrides) api.ExternalIDOverrides {
	return api.ExternalIDOverrides{
		TMDBID:     cloneInt(value.TMDBID),
		IMDBID:     cloneInt(value.IMDBID),
		TVDBID:     cloneInt(value.TVDBID),
		TVmazeID:   cloneInt(value.TVmazeID),
		MALID:      cloneInt(value.MALID),
		KeepTMDB:   cloneBool(value.KeepTMDB),
		KeepIMDB:   cloneBool(value.KeepIMDB),
		KeepTVDB:   cloneBool(value.KeepTVDB),
		KeepTVmaze: cloneBool(value.KeepTVmaze),
		KeepMAL:    cloneBool(value.KeepMAL),
	}
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	return new(*value)
}

func cloneInt(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}

type envelope struct {
	// completeFacts distinguishes freshly resolved authority from lossy persisted hydration.
	completeFacts bool
	result        api.PrepareResult
	resources     preparationResources
}

type preparationResources struct {
	policy                api.PreparationPolicy
	sourcePath            string
	playlist              api.PlaylistInstruction
	videoPath             string
	fileList              []string
	mediaInfoJSONPath     string
	hdrFileEligibility    map[string]bool
	hdrFileEvidence       map[string]api.HDRSourceEvidence
	mediaInfoTextPath     string
	dvdIFOPath            string
	dvdVOBPath            string
	dvdVOBMediaInfoJSON   string
	dvdVOBMediaInfoText   string
	sceneNFOPath          string
	descriptionTemplate   string
	selectedBDMVPlaylists []api.PlaylistInfo
	discs                 []preparationstate.DiscResource
	clientEvidence        preparationstate.ClientEvidenceSnapshot
}

func resourcesFromManifest(manifest api.SourceManifest, input api.PrepareInput) preparationResources {
	playlist := api.PlaylistInstruction{
		Set:      input.Instructions.Playlist.Set,
		Selected: append([]string(nil), input.Instructions.Playlist.Selected...),
		UseAll:   input.Instructions.Playlist.UseAll,
	}
	return preparationResources{
		policy:     input.Policy,
		sourcePath: manifest.SourcePath,
		playlist:   playlist,
	}
}

func preparedMetadataDiagnostics(release api.PreparedRelease) []api.PreparationDiagnostic {
	return append(externalidentity.CandidateDiagnostics(release.ProviderMetadata.IdentityCandidates), imdbEditionDiagnostics(release)...)
}

func envelopeFromPersisted(release api.PreparedRelease, input api.PrepareInput) envelope {
	return envelope{
		result: api.PrepareResult{
			Release:               release,
			Diagnostics:           preparedMetadataDiagnostics(release),
			EffectiveInstructions: input.Instructions,
		},
		resources: resourcesFromManifest(release.Source, input),
	}
}

func mergePreparationResources(base preparationResources, collected preparationResources) preparationResources {
	if strings.TrimSpace(collected.sourcePath) != "" {
		base.sourcePath = collected.sourcePath
	}
	base.videoPath = collected.videoPath
	base.fileList = append([]string(nil), collected.fileList...)
	base.mediaInfoJSONPath = collected.mediaInfoJSONPath
	base.hdrFileEligibility = maps.Clone(collected.hdrFileEligibility)
	base.hdrFileEvidence = maps.Clone(collected.hdrFileEvidence)
	base.mediaInfoTextPath = collected.mediaInfoTextPath
	base.dvdIFOPath = collected.dvdIFOPath
	base.dvdVOBPath = collected.dvdVOBPath
	base.dvdVOBMediaInfoJSON = collected.dvdVOBMediaInfoJSON
	base.dvdVOBMediaInfoText = collected.dvdVOBMediaInfoText
	base.sceneNFOPath = collected.sceneNFOPath
	base.descriptionTemplate = collected.descriptionTemplate
	base.selectedBDMVPlaylists = collected.selectedBDMVPlaylists
	base.discs = cloneDiscResources(collected.discs)
	base.clientEvidence = preparationstate.CloneClientEvidenceSnapshot(collected.clientEvidence)
	return base
}

func resourcesFromCollected(collected CollectedResources) preparationResources {
	return preparationResources{
		sourcePath:            collected.SourcePath,
		videoPath:             collected.VideoPath,
		fileList:              append([]string(nil), collected.FileList...),
		mediaInfoJSONPath:     collected.MediaInfoJSONPath,
		hdrFileEligibility:    maps.Clone(collected.HDRFileEligibility),
		hdrFileEvidence:       maps.Clone(collected.HDRFileEvidence),
		mediaInfoTextPath:     collected.MediaInfoTextPath,
		dvdIFOPath:            collected.DVDIFOPath,
		dvdVOBPath:            collected.DVDVOBPath,
		dvdVOBMediaInfoJSON:   collected.DVDVOBMediaInfoJSON,
		dvdVOBMediaInfoText:   collected.DVDVOBMediaInfoText,
		sceneNFOPath:          collected.SceneNFOPath,
		descriptionTemplate:   collected.DescriptionTemplate,
		selectedBDMVPlaylists: clonePreparedPlaylists(collected.SelectedBDMVPlaylists),
		discs:                 cloneDiscResources(collected.Discs),
		clientEvidence:        preparationstate.CloneClientEvidenceSnapshot(collected.ClientEvidence),
	}
}

func cloneEnvelope(value envelope) (envelope, error) {
	clonedResult, err := value.result.Clone()
	if err != nil {
		return envelope{}, fmt.Errorf("prepared release: clone envelope: %w", err)
	}
	cloned := envelope{
		completeFacts: value.completeFacts,
		result:        clonedResult,
		resources: preparationResources{
			policy:              value.resources.policy,
			sourcePath:          value.resources.sourcePath,
			videoPath:           value.resources.videoPath,
			fileList:            append([]string(nil), value.resources.fileList...),
			mediaInfoJSONPath:   value.resources.mediaInfoJSONPath,
			hdrFileEligibility:  maps.Clone(value.resources.hdrFileEligibility),
			hdrFileEvidence:     maps.Clone(value.resources.hdrFileEvidence),
			mediaInfoTextPath:   value.resources.mediaInfoTextPath,
			dvdIFOPath:          value.resources.dvdIFOPath,
			dvdVOBPath:          value.resources.dvdVOBPath,
			dvdVOBMediaInfoJSON: value.resources.dvdVOBMediaInfoJSON,
			dvdVOBMediaInfoText: value.resources.dvdVOBMediaInfoText,
			sceneNFOPath:        value.resources.sceneNFOPath,
			descriptionTemplate: value.resources.descriptionTemplate,
			playlist: api.PlaylistInstruction{
				Set:      value.resources.playlist.Set,
				Selected: append([]string(nil), value.resources.playlist.Selected...),
				UseAll:   value.resources.playlist.UseAll,
			},
			selectedBDMVPlaylists: clonePreparedPlaylists(value.resources.selectedBDMVPlaylists),
			discs:                 cloneDiscResources(value.resources.discs),
			clientEvidence:        preparationstate.CloneClientEvidenceSnapshot(value.resources.clientEvidence),
		},
	}
	return cloned, nil
}

func clonePreparedPlaylists(value []api.PlaylistInfo) []api.PlaylistInfo {
	cloned, err := cloneWithJSON(value)
	if err != nil {
		panic(fmt.Sprintf("prepared release: clone playlists: %v", err))
	}
	return cloned
}

func cloneWithJSON[T any](value T) (T, error) {
	var cloned T
	payload, err := json.Marshal(value)
	if err != nil {
		return cloned, fmt.Errorf("prepared release: clone value: marshal: %w", err)
	}
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return cloned, fmt.Errorf("prepared release: clone value: unmarshal: %w", err)
	}
	return cloned, nil
}

// Seed is an opaque prepared-generation transfer value. Its payload contains
// preparation resources but no workflow choices or outcomes.
type Seed struct {
	payload envelope
}

func (s Seed) clonePayload() (envelope, error) {
	if s.payload.result.Release.Generation == 0 {
		return envelope{}, internalerrors.ErrInvalidInput
	}
	return cloneEnvelope(s.payload)
}

// validateSeedSource rejects transferred generations whose current source
// fingerprint no longer matches the committed preparation resources.
func validateSeedSource(ctx context.Context, owned envelope) error {
	sourcePath := strings.TrimSpace(owned.resources.sourcePath)
	if sourcePath == "" {
		return &IncompatiblePreparationError{
			SourcePath: owned.result.Release.Source.SourcePath,
			Reason:     "seed has no source resources",
		}
	}
	input := api.PrepareInput{
		SourcePath: sourcePath,
		Instructions: api.ReleaseFactInstructions{
			Playlist: owned.resources.playlist,
		},
	}
	layout, err := sourcelayout.Resolve(ctx, sourcePath)
	if err != nil {
		return fmt.Errorf("prepared release: validate source layout: %w", err)
	}
	_, fingerprint, err := inspectSource(ctx, input, layout)
	if err != nil {
		return err
	}
	if fingerprint != owned.result.Release.Compatibility.SourceFingerprint {
		return &StalePreparationError{
			SourcePath: owned.result.Release.Source.SourcePath,
			Generation: owned.result.Release.Generation,
			Reason:     StaleReasonFingerprint,
		}
	}
	return nil
}

// StaleReason classifies why an exact prepared generation cannot be used.
type StaleReason string

const (
	// StaleReasonGeneration means the requested generation is not current/published.
	StaleReasonGeneration StaleReason = "generation"
	// StaleReasonFingerprint means source inventory no longer matches.
	StaleReasonFingerprint StaleReason = "fingerprint"
)

// StalePreparationError reports an exact-generation compatibility failure.
type StalePreparationError struct {
	SourcePath string
	Generation api.PreparedGeneration
	Reason     StaleReason
}

func (e *StalePreparationError) Error() string {
	if e == nil {
		return "stale prepared release"
	}
	return fmt.Sprintf("prepared release is stale: source=%s generation=%d reason=%s", e.SourcePath, e.Generation, e.Reason)
}

// IncompatiblePreparationError reports a prepared contract/lineage mismatch or
// invalid canonical facts. The release must be prepared again before reuse.
type IncompatiblePreparationError struct {
	SourcePath string
	Reason     string
}

func (e *IncompatiblePreparationError) Error() string {
	if e == nil {
		return "incompatible prepared release"
	}
	return fmt.Sprintf("prepared release is incompatible: source=%s reason=%s", e.SourcePath, e.Reason)
}
