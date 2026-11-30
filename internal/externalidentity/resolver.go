// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package externalidentity resolves one canonical, source-scoped external
// identity without persisting it. Prepared-release publication owns the commit.
package externalidentity

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/pkg/api"
)

// ContractVersion changes whenever identity resolution semantics become
// incompatible with a previously resolved identity.
const ContractVersion = "external-identity-v23-movie-imdb-episode-rejection"

// CompatibleStoredIdentity preserves manual pins and clears across upgrades.
// Still-enabled Keep choices survive the v22-to-current upgrade; older
// incompatible retained facts are rebuilt.
func CompatibleStoredIdentity(stored api.ExternalIdentity, overrides api.ExternalIDOverrides) api.ExternalIdentity {
	if stored.Resolution.ContractVersion == ContractVersion {
		return stored
	}
	return filterStoredIdentity(stored, false, overrides)
}

// StoredIdentityForSource admits same-source automatic matches and path-scoped
// user choices. A previously kept match requires Keep to remain enabled or a
// fresh automatic match to establish it again.
func StoredIdentityForSource(stored api.ExternalIdentity, path, fingerprint string, overrides api.ExternalIDOverrides) api.ExternalIdentity {
	if !sourceEvidenceMatches(stored.SourcePath, path) {
		return api.ExternalIdentity{}
	}
	return filterStoredIdentity(stored, stored.Resolution.SourceFingerprint == fingerprint, overrides)
}

// StoredMetadataForSource admits provider snapshots paired with the same
// source generation. Older snapshots retain display facts without superseded
// naming and anime-ranking evidence.
func StoredMetadataForSource(
	metadata api.SourceScopedMetadata,
	stored api.ExternalIdentity,
	path, fingerprint string,
) api.SourceScopedMetadata {
	if !sourceEvidenceMatches(metadata.SourcePath, path) || !sourceEvidenceMatches(stored.SourcePath, path) ||
		stored.Resolution.SourceFingerprint != fingerprint || metadata.Generation != stored.Generation {
		return api.SourceScopedMetadata{}
	}
	if stored.Resolution.ContractVersion != ContractVersion {
		return migrateStoredProviderNaming(metadata)
	}
	return metadata
}

func migrateStoredProviderNaming(metadata api.SourceScopedMetadata) api.SourceScopedMetadata {
	if metadata.TMDB != nil {
		current := *metadata.TMDB
		current.MALID, current.AnimeSeason, current.RetrievedAKA = 0, "", ""
		if current.OriginalTitle == current.Title {
			current.OriginalTitle = ""
		}
		metadata.TMDB = &current
	}
	if metadata.IMDB != nil && metadata.IMDB.AKA != "" {
		current := *metadata.IMDB
		current.AKA = ""
		metadata.IMDB = &current
	}
	if metadata.TVDB != nil && strings.TrimSpace(metadata.TVDB.Name) != "" {
		// Older snapshots could promote a search result or an alias to Name.
		current := *metadata.TVDB
		if len(current.Aliases) == 0 || current.Aliases[0] != current.Name {
			current.Aliases = append([]string{current.Name}, current.Aliases...)
		}
		current.Name = ""
		metadata.TVDB = &current
	}
	return metadata
}

func filterStoredIdentity(stored api.ExternalIdentity, sameSource bool, overrides api.ExternalIDOverrides) api.ExternalIdentity {
	currentContract := stored.Resolution.ContractVersion == ContractVersion
	sameSource = sameSource && currentContract
	keepCompatible := stored.Resolution.ContractVersion == "external-identity-v22-weak-imdb-provider-agreement"
	providers := []struct {
		id         *int
		provenance *api.IdentityProvenance
		override   api.OverrideState
		dependency *api.IdentityDependency
		keep       *bool
	}{
		{&stored.TMDBID, &stored.Provenance.TMDB, stored.Overrides.TMDB, &stored.Dependencies.TMDB, overrides.KeepTMDB},
		{&stored.IMDBID, &stored.Provenance.IMDB, stored.Overrides.IMDB, &stored.Dependencies.IMDB, overrides.KeepIMDB},
		{&stored.TVDBID, &stored.Provenance.TVDB, stored.Overrides.TVDB, &stored.Dependencies.TVDB, overrides.KeepTVDB},
		{&stored.TVmazeID, &stored.Provenance.TVmaze, stored.Overrides.TVmaze, &stored.Dependencies.TVmaze, overrides.KeepTVmaze},
		{&stored.MALID, &stored.Provenance.MAL, stored.Overrides.MAL, &stored.Dependencies.MAL, overrides.KeepMAL},
	}
	for _, provider := range providers {
		if providerIdentityLocked(provider.override, *provider.provenance) || sameSource && *provider.provenance != api.IdentityProvenanceRetained {
			continue
		}
		if provider.keep != nil && *provider.keep && *provider.id > 0 &&
			(currentContract || keepCompatible && *provider.provenance == api.IdentityProvenanceRetained) {
			*provider.provenance = api.IdentityProvenanceRetained
			continue
		}
		*provider.id = 0
		*provider.provenance = api.IdentityProvenanceUnknown
		*provider.dependency = api.IdentityDependency{}
	}
	if sameSource || providerIdentityLocked(stored.Overrides.Category, stored.Provenance.Category) || stored.HasRetainedProvider() {
		return stored
	}
	stored.Category = api.CanonicalCategoryUnknown
	stored.Provenance.Category = api.IdentityProvenanceUnknown
	return stored
}

// Request contains normalized source scope and identity-resolution intent. It
// carries no gathered MediaInfo, scene, Arr, tracker, or provider evidence.
type Request struct {
	SourcePath        string
	SourceFingerprint string
	Generation        api.PreparedGeneration
	Intent            ResolutionIntent
}

// ResolutionIntent contains caller instructions that affect canonical identity
// resolution and its lineage fingerprint. Provider override pointers use nil
// to preserve evidence, non-positive values to clear an ID, and positive values
// to set one. CategoryOverride similarly preserves on nil, clears on empty or
// unknown, and accepts movie or TV as explicit values.
type ResolutionIntent struct {
	Title             string
	Year              int
	Season            int
	Episode           int
	TrackerContext    []string
	ProviderOverrides api.ExternalIDOverrides
	// IdentityResetFields excludes prior explicit pins returned to Auto.
	IdentityResetFields     []api.CorrectionField
	CategoryOverride        *api.CanonicalCategory
	ReResolve               bool
	RefreshProviderMetadata bool
}

// EvidenceFingerprint identifies one non-secret evidence snapshot considered
// during resolution. Digest is a lowercase hexadecimal SHA-256 hash.
type EvidenceFingerprint struct {
	Kind   string
	Digest string
}

// Result contains the canonical identity candidate, source-scoped provider
// metadata, diagnostics, typed missing requirements, and evidence lineage.
// The prepared-release module decides whether and how to commit it.
type Result struct {
	Identity             api.ExternalIdentity
	ProviderMetadata     api.SourceScopedMetadata
	Diagnostics          []api.PreparationDiagnostic
	MissingRequirements  []api.MissingRequirementError
	EvidenceFingerprints []EvidenceFingerprint
}

// CandidateEvidence is temporary provider-resolution evidence supplied by a
// private adapter. Candidate lists remain diagnostics and never become
// canonical identity facts by themselves.
type CandidateEvidence struct {
	Identity   api.ExternalIdentity
	Metadata   api.SourceScopedMetadata
	Candidates []api.ExternalIdentityCandidate
	// These flags allow the candidate to withdraw stored automatic provider IDs.
	AuthoritativeIMDB   bool
	AuthoritativeTVmaze bool
	AuthoritativeMAL    bool
	// WithdrawnStoredIDs identifies stored automatic matches disqualified by collection.
	WithdrawnStoredIDs map[api.IdentityProvider]int
}

// CandidateSource supplies provider evidence without persistence. It exists
// at the resolver boundary so provider clients remain private implementation
// details rather than request fields.
type CandidateSource interface {
	ResolveIdentityCandidate(context.Context, Request) (CandidateEvidence, error)
}

// Clone returns a detached result projection.
func (r Result) Clone() (Result, error) {
	var cloned Result
	payload, err := json.Marshal(r)
	if err != nil {
		return Result{}, fmt.Errorf("external identity: clone result: marshal: %w", err)
	}
	if err := json.Unmarshal(payload, &cloned); err != nil {
		return Result{}, fmt.Errorf("external identity: clone result: unmarshal: %w", err)
	}
	return cloned, nil
}

type legacyEvidence struct {
	identity api.ExternalIdentity
	metadata api.SourceScopedMetadata
	hasIDs   bool
	hasMeta  bool
}

type evidenceLoader interface {
	load(context.Context, string) (legacyEvidence, error)
}

type repositoryEvidenceLoader struct {
	repo api.ReleaseStateRepository
}

func (l repositoryEvidenceLoader) load(ctx context.Context, sourcePath string) (legacyEvidence, error) {
	var evidence legacyEvidence
	ids, err := l.repo.GetExternalIdentity(ctx, sourcePath)
	if err == nil {
		evidence.identity = ids
		evidence.hasIDs = true
	} else if !errors.Is(err, internalerrors.ErrNotFound) {
		return legacyEvidence{}, fmt.Errorf("load stored identity evidence: %w", err)
	}
	metadata, err := l.repo.GetExternalMetadata(ctx, sourcePath)
	if err == nil {
		evidence.metadata = metadata
		evidence.hasMeta = true
	} else if !errors.Is(err, internalerrors.ErrNotFound) {
		return legacyEvidence{}, fmt.Errorf("load stored provider evidence: %w", err)
	}
	return evidence, nil
}

// Resolver owns identity evidence precedence, tri-state overrides, source
// serialization, diagnostics, and immutable result projection.
type Resolver struct {
	evidence  evidenceLoader
	candidate CandidateSource
	gates     sourceGates
	now       func() time.Time
}

// New constructs a resolver using the repository only as a private legacy
// evidence adapter. Resolve never writes through it.
func New(repo api.ReleaseStateRepository) (*Resolver, error) {
	return NewWithCandidateSource(repo, nil)
}

// NewWithCandidateSource constructs a resolver with an optional, read-only
// provider evidence source. Neither source can publish canonical state.
func NewWithCandidateSource(repo api.ReleaseStateRepository, candidate CandidateSource) (*Resolver, error) {
	if isNilRepository(repo) {
		return nil, errors.New("external identity: repository is required")
	}
	return &Resolver{
		evidence:  repositoryEvidenceLoader{repo: repo},
		candidate: candidate,
		now:       func() time.Time { return time.Now().UTC() },
	}, nil
}

func isNilRepository(repo api.ReleaseStateRepository) bool {
	if repo == nil {
		return true
	}
	value := reflect.ValueOf(repo)
	return value.Kind() == reflect.Pointer && value.IsNil()
}

// Resolve serializes work per normalized source, applies stored evidence then
// provider candidates then explicit overrides, and returns a detached,
// unpersisted result. Provider metadata whose ID no longer matches the final
// identity is removed; absent IDs and category are reported through
// Result.MissingRequirements rather than as an error.
func (r *Resolver) Resolve(ctx context.Context, request Request) (Result, error) {
	if r == nil || r.evidence == nil {
		return Result{}, errors.New("external identity: resolver is not initialized")
	}
	if ctx == nil {
		return Result{}, errors.New("external identity: context is required")
	}
	normalized, err := normalizeSourcePath(request.SourcePath)
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(request.SourceFingerprint) == "" || request.Generation == 0 {
		return Result{}, internalerrors.ErrInvalidInput
	}
	request.SourcePath = normalized

	release, err := r.gates.acquire(ctx, normalized)
	if err != nil {
		return Result{}, fmt.Errorf("external identity: wait for source: %w", err)
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("external identity: resolve canceled: %w", err)
	}

	evidence, err := r.evidence.load(ctx, normalized)
	if err != nil {
		return Result{}, fmt.Errorf("external identity: %w", err)
	}
	intentFingerprint, err := fingerprintIntent(request.Intent)
	if err != nil {
		return Result{}, err
	}
	var candidate CandidateEvidence
	if r.candidate != nil {
		candidate, err = r.candidate.ResolveIdentityCandidate(ctx, request)
		if err != nil && !errors.Is(err, internalerrors.ErrNotFound) {
			return Result{}, fmt.Errorf("external identity: resolve provider evidence: %w", err)
		}
	}
	result, err := r.resolveCandidate(request, intentFingerprint, evidence, candidate)
	if err != nil {
		return Result{}, err
	}
	return result.Clone()
}

func (r *Resolver) resolveCandidate(
	request Request,
	intentFingerprint string,
	evidence legacyEvidence,
	candidate CandidateEvidence,
) (Result, error) {
	resolvedAt := r.now().UTC()
	identity := api.ExternalIdentity{
		SourcePath: request.SourcePath,
		Generation: request.Generation,
		Category:   api.CanonicalCategoryUnknown,
		Provenance: unknownProvenance(),
		Overrides:  unsetOverrides(),
		Conflict:   api.IdentityConflictNone,
		Resolution: api.IdentityResolutionKey{
			SourceFingerprint: request.SourceFingerprint,
			IntentFingerprint: intentFingerprint,
			ContractVersion:   ContractVersion,
		},
		ResolvedAt: resolvedAt,
	}
	metadata := api.SourceScopedMetadata{
		SourcePath: request.SourcePath,
		Generation: request.Generation,
		UpdatedAt:  resolvedAt,
	}
	result := Result{Identity: identity, ProviderMetadata: metadata}

	if evidence.hasIDs {
		stored := StoredIdentityForSource(
			evidence.identity.WithoutResetPins(
				request.Intent.IdentityResetFields,
			),
			request.SourcePath,
			request.SourceFingerprint,
			request.Intent.ProviderOverrides,
		)
		applyStoredIdentity(&result.Identity, stored)
		if err := appendEvidenceFingerprint(&result, "stored_identity", stored); err != nil {
			return Result{}, err
		}
		result.Diagnostics = append(result.Diagnostics, api.PreparationDiagnostic{
			Code:     "legacy_identity_evidence",
			Severity: api.DiagnosticSeverityInfo,
			Message:  "stored external identity was considered as resolution evidence",
		})
	}
	storedMetadata := StoredMetadataForSource(evidence.metadata, evidence.identity, request.SourcePath, request.SourceFingerprint)
	if evidence.hasMeta && hasCandidateMetadata(storedMetadata) {
		result.ProviderMetadata = sourceScopedMetadata(storedMetadata, request.SourcePath, request.Generation, resolvedAt)
		if err := appendEvidenceFingerprint(&result, "stored_provider_metadata", storedMetadata); err != nil {
			return Result{}, err
		}
	}
	if err := applyCandidateEvidence(&result, candidate, request, resolvedAt); err != nil {
		return Result{}, err
	}
	if err := applyResolutionIntent(&result.Identity, request.Intent); err != nil {
		return Result{}, err
	}
	normalizeIdentityDependencies(&result.Identity)
	normalizeIdentityLineage(&result.Identity)
	invalidateMismatchedMetadata(&result.ProviderMetadata, result.Identity)
	result.MissingRequirements = missingRequirements(result.Identity)
	return result, nil
}

func applyCandidateEvidence(
	result *Result,
	candidate CandidateEvidence,
	request Request,
	resolvedAt time.Time,
) error {
	if result == nil || candidate.Identity.Resolution.SourceFingerprint != "" && candidate.Identity.Resolution.SourceFingerprint != request.SourceFingerprint {
		return nil
	}
	storedCategory, _ := api.NormalizeCanonicalCategory(string(result.Identity.Category))
	candidateCategory, _ := api.NormalizeCanonicalCategory(string(candidate.Identity.Category))
	categoryChanged := storedCategory != api.CanonicalCategoryUnknown && candidateCategory != api.CanonicalCategoryUnknown &&
		storedCategory != candidateCategory
	authoritativeProviders := hasExplicitProviderCorrection(candidate.Identity) || categoryChanged
	candidateIdentityApplies := hasCandidateIdentity(candidate.Identity) && sourceEvidenceMatches(candidate.Identity.SourcePath, request.SourcePath)
	if candidateIdentityApplies {
		if authoritativeProviders || hasExplicitProviderCorrection(result.Identity) {
			applyAuthoritativeCandidateProviders(&result.Identity, candidate.Identity)
			applyCandidateCategory(&result.Identity, candidate.Identity)
		} else {
			applyCandidateIdentity(&result.Identity, candidate, request.Intent.ProviderOverrides)
		}
		if err := appendEvidenceFingerprint(result, "provider_candidate", candidate.Identity); err != nil {
			return err
		}
	}
	if (hasCandidateMetadata(candidate.Metadata) || authoritativeProviders && candidateIdentityApplies) &&
		sourceEvidenceMatches(candidate.Metadata.SourcePath, request.SourcePath) {
		result.ProviderMetadata = sourceScopedMetadata(candidate.Metadata, request.SourcePath, request.Generation, resolvedAt)
		if err := appendEvidenceFingerprint(result, "provider_metadata_candidate", candidate.Metadata); err != nil {
			return err
		}
	}
	result.ProviderMetadata.IdentityCandidates = nil
	if diagnostics := CandidateDiagnostics(candidate.Candidates); len(diagnostics) > 0 {
		result.ProviderMetadata.IdentityCandidates = diagnostics[0].Candidates
		result.Diagnostics = append(result.Diagnostics, diagnostics...)
	}
	return nil
}

func hasExplicitProviderCorrection(identity api.ExternalIdentity) bool {
	return providerIdentityLocked(identity.Overrides.TMDB, identity.Provenance.TMDB) ||
		providerIdentityLocked(identity.Overrides.IMDB, identity.Provenance.IMDB) ||
		providerIdentityLocked(identity.Overrides.TVDB, identity.Provenance.TVDB) ||
		providerIdentityLocked(identity.Overrides.TVmaze, identity.Provenance.TVmaze) ||
		providerIdentityLocked(identity.Overrides.MAL, identity.Provenance.MAL)
}

// applyAuthoritativeCandidateProviders replaces automatic IDs, including with
// zero after a failed replacement lookup. Existing explicit corrections survive
// unless the candidate supplies an explicit correction for the same provider.
func applyAuthoritativeCandidateProviders(identity *api.ExternalIdentity, candidate api.ExternalIdentity) {
	if identity == nil {
		return
	}
	applyAuthoritativeCandidateProvider(
		&identity.TMDBID,
		&identity.Dependencies.TMDB,
		&identity.Provenance.TMDB,
		&identity.Overrides.TMDB,
		candidate.TMDBID,
		candidate.Dependencies.TMDB,
		candidate.Provenance.TMDB,
		candidate.Overrides.TMDB,
	)
	applyAuthoritativeCandidateProvider(
		&identity.IMDBID,
		&identity.Dependencies.IMDB,
		&identity.Provenance.IMDB,
		&identity.Overrides.IMDB,
		candidate.IMDBID,
		candidate.Dependencies.IMDB,
		candidate.Provenance.IMDB,
		candidate.Overrides.IMDB,
	)
	applyAuthoritativeCandidateProvider(
		&identity.TVDBID,
		&identity.Dependencies.TVDB,
		&identity.Provenance.TVDB,
		&identity.Overrides.TVDB,
		candidate.TVDBID,
		candidate.Dependencies.TVDB,
		candidate.Provenance.TVDB,
		candidate.Overrides.TVDB,
	)
	applyAuthoritativeCandidateProvider(
		&identity.TVmazeID,
		&identity.Dependencies.TVmaze,
		&identity.Provenance.TVmaze,
		&identity.Overrides.TVmaze,
		candidate.TVmazeID,
		candidate.Dependencies.TVmaze,
		candidate.Provenance.TVmaze,
		candidate.Overrides.TVmaze,
	)
	applyAuthoritativeCandidateProvider(
		&identity.MALID,
		&identity.Dependencies.MAL,
		&identity.Provenance.MAL,
		&identity.Overrides.MAL,
		candidate.MALID,
		candidate.Dependencies.MAL,
		candidate.Provenance.MAL,
		candidate.Overrides.MAL,
	)
}

func applyAuthoritativeCandidateProvider(
	target *int,
	dependency *api.IdentityDependency,
	provenance *api.IdentityProvenance,
	override *api.OverrideState,
	value int,
	candidateDependency api.IdentityDependency,
	source api.IdentityProvenance,
	candidateOverride api.OverrideState,
) {
	if providerIdentityLocked(*override, *provenance) && !providerIdentityLocked(candidateOverride, source) {
		return
	}
	*target = value
	*provenance = source
	*override = candidateOverride
	applyIdentityDependency(dependency, value, candidateDependency)
}

func providerIdentityLocked(override api.OverrideState, provenance api.IdentityProvenance) bool {
	return override == api.OverrideStateValue || override == api.OverrideStateClear || provenance == api.IdentityProvenanceExplicit
}

func hasCandidateIdentity(value api.ExternalIdentity) bool {
	return hasExplicitProviderCorrection(value) || value.TMDBID > 0 || value.IMDBID > 0 || value.TVDBID > 0 || value.TVmazeID > 0 || value.MALID > 0 ||
		value.Category != ""
}

func hasCandidateMetadata(value api.SourceScopedMetadata) bool {
	return value.TMDB != nil || value.IMDB != nil || value.TVDB != nil || value.TVmaze != nil || value.AniList != nil || value.Bluray != nil
}

func applyCandidateIdentity(identity *api.ExternalIdentity, evidence CandidateEvidence, overrides api.ExternalIDOverrides) {
	if identity == nil {
		return
	}
	candidate := evidence.Identity
	for _, provider := range []struct {
		key                 api.IdentityProvider
		id                  *int
		dependency          *api.IdentityDependency
		provenance          *api.IdentityProvenance
		candidateID         int
		candidateDependency api.IdentityDependency
		candidateProvenance api.IdentityProvenance
		keep                *bool
		authoritative       bool
	}{
		{api.IdentityProviderTMDB, &identity.TMDBID, &identity.Dependencies.TMDB, &identity.Provenance.TMDB,
			candidate.TMDBID, candidate.Dependencies.TMDB, candidate.Provenance.TMDB, overrides.KeepTMDB, false},
		{api.IdentityProviderIMDB, &identity.IMDBID, &identity.Dependencies.IMDB, &identity.Provenance.IMDB,
			candidate.IMDBID, candidate.Dependencies.IMDB, candidate.Provenance.IMDB, overrides.KeepIMDB, evidence.AuthoritativeIMDB},
		{api.IdentityProviderTVDB, &identity.TVDBID, &identity.Dependencies.TVDB, &identity.Provenance.TVDB,
			candidate.TVDBID, candidate.Dependencies.TVDB, candidate.Provenance.TVDB, overrides.KeepTVDB, false},
		{api.IdentityProviderTVmaze, &identity.TVmazeID, &identity.Dependencies.TVmaze, &identity.Provenance.TVmaze,
			candidate.TVmazeID, candidate.Dependencies.TVmaze, candidate.Provenance.TVmaze, overrides.KeepTVmaze, evidence.AuthoritativeTVmaze},
		{api.IdentityProviderMAL, &identity.MALID, &identity.Dependencies.MAL, &identity.Provenance.MAL,
			candidate.MALID, candidate.Dependencies.MAL, candidate.Provenance.MAL, overrides.KeepMAL, evidence.AuthoritativeMAL},
	} {
		withdrawnID := evidence.WithdrawnStoredIDs[provider.key]
		withdraw := (provider.authoritative || withdrawnID > 0 && withdrawnID == *provider.id) &&
			!candidateProviderRetained(*provider.provenance, provider.keep)
		applyCandidateProvider(provider.id, provider.dependency, provider.provenance, provider.candidateID,
			provider.candidateDependency, provider.candidateProvenance, withdraw)
	}
	applyCandidateCategory(identity, candidate)
}

func candidateProviderRetained(provenance api.IdentityProvenance, keep *bool) bool {
	if keep != nil {
		return *keep
	}
	return provenance == api.IdentityProvenanceRetained
}

func applyCandidateCategory(identity *api.ExternalIdentity, candidate api.ExternalIdentity) {
	if category, err := api.NormalizeCanonicalCategory(string(candidate.Category)); err == nil && category != api.CanonicalCategoryUnknown {
		identity.Category = category
		identity.Provenance.Category = candidate.Provenance.Category
		if identity.Provenance.Category == "" || identity.Provenance.Category == api.IdentityProvenanceUnknown {
			identity.Provenance.Category = api.IdentityProvenanceProvider
		}
	}
}

func applyCandidateProvider(
	target *int,
	dependency *api.IdentityDependency,
	provenance *api.IdentityProvenance,
	value int,
	candidateDependency api.IdentityDependency,
	source api.IdentityProvenance,
	withdraw bool,
) {
	if value <= 0 {
		if withdraw && value == 0 {
			*target = 0
			*dependency = api.IdentityDependency{}
			*provenance = api.IdentityProvenanceUnknown
		}
		return
	}
	*target = value
	applyIdentityDependency(dependency, value, candidateDependency)
	*provenance = source
	if *provenance == "" || *provenance == api.IdentityProvenanceUnknown {
		*provenance = api.IdentityProvenanceProvider
	}
}

// CandidateDiagnostics projects detached advisory matches without selecting an ID.
// Prepared-generation reuse uses the same projection as fresh identity resolution.
func CandidateDiagnostics(value []api.ExternalIdentityCandidate) []api.PreparationDiagnostic {
	candidates := make([]api.ExternalIdentityCandidate, 0, len(value))
	for _, candidate := range value {
		provider := api.IdentityProvider(strings.ToLower(strings.TrimSpace(string(candidate.Provider))))
		if provider != api.IdentityProviderTMDB && provider != api.IdentityProviderIMDB {
			continue
		}
		category, _ := api.NormalizeCanonicalCategory(string(candidate.Category))
		candidate.Provider = provider
		candidate.Category = category
		if candidate.TentativeConfidence != nil {
			candidate.TentativeConfidence = new(*candidate.TentativeConfidence)
		}
		candidate.Cast = append([]string{}, candidate.Cast...)
		candidate.Directors = append([]string{}, candidate.Directors...)
		candidates = append(candidates, candidate)
	}
	if len(candidates) == 0 {
		return nil
	}
	return []api.PreparationDiagnostic{{
		Code:       "external_identity_candidates",
		Severity:   api.DiagnosticSeverityInfo,
		Message:    "provider candidates were considered during identity resolution",
		Candidates: candidates,
	}}
}

func applyStoredIdentity(identity *api.ExternalIdentity, stored api.ExternalIdentity) {
	if identity == nil || !sourceEvidenceMatches(stored.SourcePath, identity.SourcePath) {
		return
	}
	identity.TMDBID = stored.TMDBID
	identity.IMDBID = stored.IMDBID
	identity.TVDBID = stored.TVDBID
	identity.TVmazeID = stored.TVmazeID
	identity.MALID = stored.MALID
	if category, err := api.NormalizeCanonicalCategory(string(stored.Category)); err == nil {
		identity.Category = category
	}
	identity.Provenance = stored.Provenance
	identity.Overrides = stored.Overrides
	identity.Dependencies = stored.Dependencies
	ensureStoredProvenance(&identity.Provenance.TMDB, stored.TMDBID)
	ensureStoredProvenance(&identity.Provenance.IMDB, stored.IMDBID)
	ensureStoredProvenance(&identity.Provenance.TVDB, stored.TVDBID)
	ensureStoredProvenance(&identity.Provenance.TVmaze, stored.TVmazeID)
	ensureStoredProvenance(&identity.Provenance.MAL, stored.MALID)
	ensureStoredProvenance(&identity.Provenance.Category, boolInt(identity.Category != api.CanonicalCategoryUnknown))
}

func ensureStoredProvenance(provenance *api.IdentityProvenance, value int) {
	if value > 0 && (*provenance == "" || *provenance == api.IdentityProvenanceUnknown) {
		*provenance = api.IdentityProvenanceLegacy
	}
}

func applyResolutionIntent(identity *api.ExternalIdentity, intent ResolutionIntent) error {
	if identity == nil {
		return internalerrors.ErrInvalidInput
	}
	applyProviderOverride(&identity.TMDBID, &identity.Dependencies.TMDB, &identity.Provenance.TMDB, &identity.Overrides.TMDB, intent.ProviderOverrides.TMDBID)
	applyProviderOverride(&identity.IMDBID, &identity.Dependencies.IMDB, &identity.Provenance.IMDB, &identity.Overrides.IMDB, intent.ProviderOverrides.IMDBID)
	applyProviderOverride(&identity.TVDBID, &identity.Dependencies.TVDB, &identity.Provenance.TVDB, &identity.Overrides.TVDB, intent.ProviderOverrides.TVDBID)
	applyProviderOverride(
		&identity.TVmazeID,
		&identity.Dependencies.TVmaze,
		&identity.Provenance.TVmaze,
		&identity.Overrides.TVmaze,
		intent.ProviderOverrides.TVmazeID,
	)
	applyProviderOverride(&identity.MALID, &identity.Dependencies.MAL, &identity.Provenance.MAL, &identity.Overrides.MAL, intent.ProviderOverrides.MALID)
	*identity = identity.WithProviderRetention(intent.ProviderOverrides)
	if intent.CategoryOverride != nil {
		category := *intent.CategoryOverride
		switch category {
		case "", api.CanonicalCategoryUnknown:
			identity.Category = api.CanonicalCategoryUnknown
			identity.Overrides.Category = api.OverrideStateClear
		case api.CanonicalCategoryMovie, api.CanonicalCategoryTV:
			identity.Category = category
			identity.Overrides.Category = api.OverrideStateValue
		default:
			return fmt.Errorf("external identity: invalid category override %q: %w", category, internalerrors.ErrInvalidInput)
		}
		identity.Provenance.Category = api.IdentityProvenanceExplicit
	}
	return nil
}

func normalizeIdentityLineage(identity *api.ExternalIdentity) {
	if identity == nil {
		return
	}
	for _, provenance := range []*api.IdentityProvenance{
		&identity.Provenance.TMDB,
		&identity.Provenance.IMDB,
		&identity.Provenance.TVDB,
		&identity.Provenance.TVmaze,
		&identity.Provenance.MAL,
		&identity.Provenance.Category,
	} {
		if *provenance == "" {
			*provenance = api.IdentityProvenanceUnknown
		}
	}
	for _, override := range []*api.OverrideState{
		&identity.Overrides.TMDB,
		&identity.Overrides.IMDB,
		&identity.Overrides.TVDB,
		&identity.Overrides.TVmaze,
		&identity.Overrides.MAL,
		&identity.Overrides.Category,
	} {
		if *override == "" {
			*override = api.OverrideStateUnset
		}
	}
}

func applyProviderOverride(
	id *int,
	dependency *api.IdentityDependency,
	provenance *api.IdentityProvenance,
	state *api.OverrideState,
	override *int,
) {
	if override == nil {
		return
	}
	*provenance = api.IdentityProvenanceExplicit
	if *override <= 0 {
		*id = 0
		*dependency = api.IdentityDependency{}
		*state = api.OverrideStateClear
		return
	}
	*id = *override
	*dependency = api.IdentityDependency{ID: *override}
	*state = api.OverrideStateValue
}

func applyIdentityDependency(target *api.IdentityDependency, id int, candidate api.IdentityDependency) {
	if target == nil {
		return
	}
	if id <= 0 || candidate.ID != id {
		*target = api.IdentityDependency{}
		return
	}
	*target = candidate
}

func normalizeIdentityDependencies(identity *api.ExternalIdentity) {
	if identity == nil {
		return
	}
	applyIdentityDependency(&identity.Dependencies.TMDB, identity.TMDBID, identity.Dependencies.TMDB)
	applyIdentityDependency(&identity.Dependencies.IMDB, identity.IMDBID, identity.Dependencies.IMDB)
	applyIdentityDependency(&identity.Dependencies.TVDB, identity.TVDBID, identity.Dependencies.TVDB)
	applyIdentityDependency(&identity.Dependencies.TVmaze, identity.TVmazeID, identity.Dependencies.TVmaze)
	applyIdentityDependency(&identity.Dependencies.MAL, identity.MALID, identity.Dependencies.MAL)
}

func sourceScopedMetadata(
	stored api.SourceScopedMetadata,
	sourcePath string,
	generation api.PreparedGeneration,
	updatedAt time.Time,
) api.SourceScopedMetadata {
	return api.SourceScopedMetadata{
		SourcePath: sourcePath,
		Generation: generation,
		TMDB:       stored.TMDB,
		IMDB:       stored.IMDB,
		TVDB:       stored.TVDB,
		TVmaze:     stored.TVmaze,
		AniList:    stored.AniList,
		Bluray:     stored.Bluray,
		UpdatedAt:  updatedAt,
	}
}

func invalidateMismatchedMetadata(metadata *api.SourceScopedMetadata, identity api.ExternalIdentity) {
	if metadata == nil {
		return
	}
	if metadata.TMDB != nil && (metadata.TMDB.TMDBID != identity.TMDBID ||
		identity.Provenance.TMDB != api.IdentityProvenanceRetained && !providerIdentityLocked(identity.Overrides.TMDB, identity.Provenance.TMDB) &&
			(lockedProviderIDMismatch(identity.Overrides.IMDB, identity.Provenance.IMDB, identity.IMDBID, metadata.TMDB.IMDBID) ||
				lockedProviderIDMismatch(identity.Overrides.TVDB, identity.Provenance.TVDB, identity.TVDBID, metadata.TMDB.TVDBID))) {
		metadata.TMDB = nil
	}
	if metadata.IMDB != nil && metadata.IMDB.IMDBID != identity.IMDBID {
		metadata.IMDB = nil
	}
	if metadata.TVDB != nil && metadata.TVDB.TVDBID != identity.TVDBID {
		metadata.TVDB = nil
	}
	if metadata.TVmaze != nil && (metadata.TVmaze.TVmazeID != identity.TVmazeID ||
		identity.Provenance.TVmaze != api.IdentityProvenanceRetained && !providerIdentityLocked(identity.Overrides.TVmaze, identity.Provenance.TVmaze) &&
			(lockedProviderIDMismatch(identity.Overrides.IMDB, identity.Provenance.IMDB, identity.IMDBID, metadata.TVmaze.IMDBID) ||
				lockedProviderIDMismatch(identity.Overrides.TVDB, identity.Provenance.TVDB, identity.TVDBID, metadata.TVmaze.TVDBID))) {
		metadata.TVmaze = nil
	}
	if metadata.AniList != nil && metadata.AniList.MALID != identity.MALID {
		metadata.AniList = nil
	}
}

func lockedProviderIDMismatch(override api.OverrideState, provenance api.IdentityProvenance, expected, actual int) bool {
	return providerIdentityLocked(override, provenance) && expected > 0 && actual > 0 && actual != expected
}

func missingRequirements(identity api.ExternalIdentity) []api.MissingRequirementError {
	requirements := make([]api.MissingRequirementError, 0, 6)
	for _, provider := range []api.IdentityProvider{
		api.IdentityProviderTMDB,
		api.IdentityProviderIMDB,
		api.IdentityProviderTVDB,
		api.IdentityProviderTVmaze,
		api.IdentityProviderMAL,
	} {
		if _, ok := identity.ProviderID(provider); !ok {
			requirements = append(requirements, api.MissingRequirementError{
				Requirement: api.RequirementKindProviderID,
				Provider:    provider,
			})
		}
	}
	if _, err := identity.RequireCategory(); err != nil {
		requirements = append(requirements, api.MissingRequirementError{Requirement: api.RequirementKindCategory})
	}
	return requirements
}

func unknownProvenance() api.IdentityProvenanceSet {
	return api.IdentityProvenanceSet{
		TMDB:     api.IdentityProvenanceUnknown,
		IMDB:     api.IdentityProvenanceUnknown,
		TVDB:     api.IdentityProvenanceUnknown,
		TVmaze:   api.IdentityProvenanceUnknown,
		MAL:      api.IdentityProvenanceUnknown,
		Category: api.IdentityProvenanceUnknown,
	}
}

func unsetOverrides() api.IdentityOverrideState {
	return api.IdentityOverrideState{
		TMDB:     api.OverrideStateUnset,
		IMDB:     api.OverrideStateUnset,
		TVDB:     api.OverrideStateUnset,
		TVmaze:   api.OverrideStateUnset,
		MAL:      api.OverrideStateUnset,
		Category: api.OverrideStateUnset,
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func sourceEvidenceMatches(storedPath string, sourcePath string) bool {
	storedPath = strings.TrimSpace(storedPath)
	if storedPath == "" {
		return true
	}
	return filepath.Clean(storedPath) == filepath.Clean(sourcePath)
}

func normalizeSourcePath(sourcePath string) (string, error) {
	sourcePath = strings.TrimSpace(sourcePath)
	if sourcePath == "" {
		return "", internalerrors.ErrInvalidInput
	}
	normalized, err := filepath.Abs(sourcePath)
	if err != nil {
		return "", fmt.Errorf("external identity: normalize source path: %w", err)
	}
	return filepath.Clean(normalized), nil
}

func fingerprintIntent(intent ResolutionIntent) (string, error) {
	normalized := intent
	normalized.Title = strings.TrimSpace(normalized.Title)
	normalized.TrackerContext = append([]string(nil), normalized.TrackerContext...)
	for index := range normalized.TrackerContext {
		normalized.TrackerContext[index] = strings.ToUpper(strings.TrimSpace(normalized.TrackerContext[index]))
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("external identity: fingerprint intent: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func appendEvidenceFingerprint(result *Result, kind string, evidence any) error {
	fingerprint, err := fingerprintEvidence(kind, evidence)
	if err != nil {
		return err
	}
	result.EvidenceFingerprints = append(result.EvidenceFingerprints, fingerprint)
	return nil
}

func fingerprintEvidence(kind string, evidence any) (EvidenceFingerprint, error) {
	payload, err := json.Marshal(evidence)
	if err != nil {
		return EvidenceFingerprint{}, fmt.Errorf("external identity: marshal %s evidence fingerprint: %w", kind, err)
	}
	digest := sha256.Sum256(payload)
	return EvidenceFingerprint{Kind: kind, Digest: hex.EncodeToString(digest[:])}, nil
}

type sourceWaiter struct {
	ready chan struct{}
}

type sourceGate struct {
	held    bool
	waiters []*sourceWaiter
}

type sourceGates struct {
	mu    sync.Mutex
	gates map[string]*sourceGate
}

func (g *sourceGates) acquire(ctx context.Context, sourcePath string) (func(), error) {
	g.mu.Lock()
	if g.gates == nil {
		g.gates = make(map[string]*sourceGate)
	}
	gate := g.gates[sourcePath]
	if gate == nil {
		gate = &sourceGate{held: true}
		g.gates[sourcePath] = gate
		g.mu.Unlock()
		return func() { g.release(sourcePath, gate) }, nil
	}
	waiter := &sourceWaiter{ready: make(chan struct{})}
	gate.waiters = append(gate.waiters, waiter)
	g.mu.Unlock()

	select {
	case <-waiter.ready:
		if err := ctx.Err(); err != nil {
			g.release(sourcePath, gate)
			return nil, fmt.Errorf("external identity: acquire source gate: %w", err)
		}
		return func() { g.release(sourcePath, gate) }, nil
	case <-ctx.Done():
		g.mu.Lock()
		removed := false
		for index, candidate := range gate.waiters {
			if candidate != waiter {
				continue
			}
			gate.waiters = append(gate.waiters[:index], gate.waiters[index+1:]...)
			removed = true
			break
		}
		g.mu.Unlock()
		if !removed {
			g.release(sourcePath, gate)
		}
		return nil, fmt.Errorf("external identity: wait for source gate: %w", ctx.Err())
	}
}

func (g *sourceGates) release(sourcePath string, gate *sourceGate) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(gate.waiters) > 0 {
		next := gate.waiters[0]
		gate.waiters = gate.waiters[1:]
		close(next.ready)
		return
	}
	gate.held = false
	delete(g.gates, sourcePath)
}
