// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

// ValidationContractID versions shared eligibility semantics independently of site policies.
const ValidationContractID = "tracker-validation-season-episode-eligibility-v8"

const (
	// SeasonEpisodeIneligibleRule identifies a single TV episode blocked after the
	// confirmed season finale grace window on participating trackers.
	SeasonEpisodeIneligibleRule = "season_episode_ineligible"
	// SeasonEpisodeGuidanceRule identifies non-blocking season-finale timing or
	// uncertainty guidance for individual TV episodes.
	SeasonEpisodeGuidanceRule = "guidance_season_episode_eligibility"
	// SeasonEpisodeGraceWindow is the eligibility window after a confirmed season
	// finale airs before individual episode uploads become ineligible.
	SeasonEpisodeGraceWindow = 2 * time.Hour
	// SubmissionFailureCodeRuleExpired marks a tracker blocked when a time-sensitive
	// rule activates before submission without an exact matching waiver.
	SubmissionFailureCodeRuleExpired = "rule_expired"
)

// ValidationCheck returns keyed tracker-specific constructibility or policy
// failures without performing I/O or reading runtime secrets.
type ValidationCheck func(ctx context.Context, subject api.TrackerValidationSubject, logger api.Logger) ([]api.RuleFailure, error)

// ValidationPolicyBinding identifies one versioned tracker validation policy.
type ValidationPolicyBinding struct {
	ID    string
	Check ValidationCheck
	// LanguageAssessment exposes the same pure language predicates to source review.
	LanguageAssessment func(api.TrackerValidationSubject) []api.RuleFailure
}

// NoExtraValidationPolicy returns an explicit versioned policy that reports no
// tracker-specific failures.
func NoExtraValidationPolicy(id string) ValidationPolicyBinding {
	return ValidationPolicyBinding{
		ID: strings.TrimSpace(id),
		Check: func(context.Context, api.TrackerValidationSubject, api.Logger) ([]api.RuleFailure, error) {
			return nil, nil
		},
	}
}

func validateValidationPolicy(binding ValidationPolicyBinding) error {
	switch {
	case strings.TrimSpace(binding.ID) == "":
		return errors.New("validation policy ID is required")
	case binding.Check == nil:
		return errors.New("validation policy check is required")
	default:
		return nil
	}
}

// NewRuleFailure constructs a normalized keyed tracker-rule result.
func NewRuleFailure(rule string, reason string, disposition api.RuleDisposition) api.RuleFailure {
	return api.RuleFailure{
		Rule:           strings.TrimSpace(rule),
		Reason:         strings.TrimSpace(reason),
		Disposition:    api.NormalizeRuleDisposition(disposition),
		EvidenceStatus: "",
	}
}

// NewQuestionnaireRuleFailure keeps a corrective tracker answer actionable while
// preserving the strict preparation and submission gate.
func NewQuestionnaireRuleFailure(rule, reason string) api.RuleFailure {
	failure := NewRuleFailure(rule, reason, api.RuleDispositionStrict)
	failure.QuestionnaireInput = true
	return failure
}

// NewEvidenceRuleFailure constructs a normalized keyed tracker-rule result
// carrying the completeness of the evidence used for that decision.
func NewEvidenceRuleFailure(
	rule string,
	reason string,
	disposition api.RuleDisposition,
	evidenceStatus api.MetadataEvidenceStatus,
) api.RuleFailure {
	failure := NewRuleFailure(rule, reason, disposition)
	failure.EvidenceStatus = normalizeRuleEvidenceStatus(evidenceStatus)
	return failure
}

// NormalizeRuleFailure preserves evidence while normalizing legacy fields.
func NormalizeRuleFailure(failure api.RuleFailure) api.RuleFailure {
	normalized := NewRuleFailure(failure.Rule, failure.Reason, failure.Disposition)
	normalized.LanguageCorrectionTrackIDs = slices.Clone(failure.LanguageCorrectionTrackIDs)
	normalized.AudioOriginCorrectionTrackIDs = slices.Clone(failure.AudioOriginCorrectionTrackIDs)
	normalized.QuestionnaireInput = failure.QuestionnaireInput
	normalized.DebugBypass = failure.DebugBypass
	normalized.EvidenceFingerprint = failure.EvidenceFingerprint
	if failure.EvidenceStatus != "" {
		normalized.EvidenceStatus = normalizeRuleEvidenceStatus(failure.EvidenceStatus)
	}
	return normalized
}

func normalizeRuleEvidenceStatus(status api.MetadataEvidenceStatus) api.MetadataEvidenceStatus {
	switch status {
	case api.MetadataEvidenceStatusComplete,
		api.MetadataEvidenceStatusPartial,
		api.MetadataEvidenceStatusUnavailable,
		api.MetadataEvidenceStatusContradictory:
		return status
	default:
		return api.MetadataEvidenceStatusUnavailable
	}
}

// RuleFailureBlocksExecution reports whether a validation failure blocks the
// selected workflow execution mode. Strict failures block unless explicitly
// bypassed in debug mode; advisory and authorized waivable failures never block.
// Debug mode also bypasses unauthorized waivable failures.
func RuleFailureBlocksExecution(failure api.RuleFailure, mode api.WorkflowExecutionMode, authorized bool) bool {
	disposition := api.NormalizeRuleDisposition(failure.Disposition)
	if failure.DebugBypass && api.NormalizeWorkflowExecutionMode(mode) == api.WorkflowExecutionModeDebug {
		return false
	}
	if disposition == api.RuleDispositionAdvisory {
		return false
	}
	if disposition == api.RuleDispositionStrict {
		return true
	}
	return !authorized && api.NormalizeWorkflowExecutionMode(mode) != api.WorkflowExecutionModeDebug
}

type waivableRuleIdentity struct {
	EvidenceFingerprint api.WorkflowFingerprint
	Rule                string
	Reason              string
	Disposition         api.RuleDisposition
	EvidenceStatus      api.MetadataEvidenceStatus
}

// WaivableRuleFailureFingerprint identifies the normalized tracker-local
// waivable failures independently of evaluator return order. It returns an
// empty fingerprint when failures contains no waivable result.
func WaivableRuleFailureFingerprint(tracker string, failures []api.RuleFailure) (api.WorkflowFingerprint, error) {
	identities := make([]waivableRuleIdentity, 0, len(failures))
	for _, failure := range failures {
		failure = NormalizeRuleFailure(failure)
		if failure.Disposition != api.RuleDispositionWaivable {
			continue
		}
		identities = append(identities, waivableRuleIdentity{
			EvidenceFingerprint: failure.EvidenceFingerprint,
			Rule:                failure.Rule,
			Reason:              failure.Reason,
			Disposition:         failure.Disposition,
			EvidenceStatus:      failure.EvidenceStatus,
		})
	}
	if len(identities) == 0 {
		return "", nil
	}
	slices.SortFunc(identities, func(left, right waivableRuleIdentity) int {
		return cmp.Or(
			cmp.Compare(left.Rule, right.Rule),
			cmp.Compare(left.Reason, right.Reason),
			cmp.Compare(left.EvidenceStatus, right.EvidenceStatus),
			cmp.Compare(left.EvidenceFingerprint, right.EvidenceFingerprint),
		)
	})
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Contract string
		Tracker  string
		Failures []waivableRuleIdentity
	}{
		Contract: "tracker-waivable-rules-v1",
		Tracker:  strings.ToUpper(strings.TrimSpace(tracker)),
		Failures: identities,
	})
	if err != nil {
		return "", fmt.Errorf("fingerprint waivable tracker rules: %w", err)
	}
	return fingerprint, nil
}

// ApplyValidationConfig projects secret-free configuration used by tracker rules.
func ApplyValidationConfig(subject *api.TrackerValidationSubject, cfg config.TrackerConfig) {
	subject.APIUpload = cfg.APIUpload
	subject.HasAPIKey = strings.TrimSpace(cfg.APIKey) != ""
}

// EvaluatePreparationRules reevaluates the complete registered rule set for a
// service-created preparation. Legacy direct callers retain their supplied
// site policy; no subset of a reviewed warning set grants authorization.
func EvaluatePreparationRules(
	ctx context.Context,
	input PreparationInput,
	subject api.TrackerValidationSubject,
	fallback ValidationPolicyBinding,
) ([]api.RuleFailure, error) {
	ApplyValidationConfig(&subject, input.TrackerConfig)
	if subject.EvaluatedAt.IsZero() {
		subject.EvaluatedAt = api.EvaluationTimeFromContext(ctx)
	}
	if input.Projection != nil {
		subject.FinalizedUploadName = input.Projection.UploadReleaseName
	}
	if input.validationRegistry == nil {
		if fallback.Check == nil {
			return nil, nil
		}
		failures, err := fallback.Check(ctx, subject, input.Logger)
		if err != nil {
			return nil, err
		}
		return append(failures, programmeCoverageGuidance(subject)...), nil
	}
	failures, err := EvaluateTrackerValidationWithRegistry(ctx, input.validationRegistry, input.Tracker, subject, input.Logger)
	if err != nil {
		return nil, err
	}
	if descriptor, ok := input.validationRegistry.LookupDescriptor(input.Tracker); ok {
		failures = append(failures, inputReadinessRuleFailures(input.Meta, descriptor.Definition)...)
	}
	return failures, nil
}

func inputReadinessRuleFailures(subject api.UploadSubject, definition Definition) []api.RuleFailure {
	provider, ok := definition.(InputReadinessProvider)
	if !ok {
		return nil
	}
	var failures []api.RuleFailure
	for _, outcome := range provider.InputReadiness(subject) {
		if outcome.Status == api.InputReadinessFieldMissing || outcome.Status == api.InputReadinessFieldInvalid {
			failures = append(failures, api.RuleFailure{
				Rule:        "input." + outcome.Key,
				Reason:      outcome.Message,
				Disposition: outcome.Disposition,
			})
		}
	}
	return failures
}

// sharedModifiedReleaseFailure excludes authoritative scene failures from shared confirmation.
func sharedModifiedReleaseFailure(failure api.RuleFailure) bool {
	return strings.TrimSpace(failure.Rule) == "modified_release" && api.NormalizeRuleDisposition(failure.Disposition) == api.RuleDispositionWaivable
}

// FirstBlockingRuleFailure returns the first input failure that blocks tracker
// preparation. Tracker-local authorization requires matching warning fingerprints;
// the modified-release decision is separate. Nil means no failure blocks.
func FirstBlockingRuleFailure(
	tracker string,
	failures []api.RuleFailure,
	mode api.WorkflowExecutionMode,
	projection *api.TrackerReleaseProjection,
) (*api.RuleFailure, error) {
	authorized := false
	priorAuthorizedWithoutExpiry := false
	if projection != nil && projection.RuleAuthorizationFingerprint != "" {
		trackerFailures := slices.DeleteFunc(slices.Clone(failures), sharedModifiedReleaseFailure)
		fingerprint, err := WaivableRuleFailureFingerprint(tracker, trackerFailures)
		if err != nil {
			return nil, err
		}
		authorized = fingerprint != "" &&
			projection.WaivableRuleFingerprint == fingerprint &&
			projection.RuleAuthorizationFingerprint == fingerprint
		if !authorized && slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
			return f.Rule == SeasonEpisodeIneligibleRule && RuleFailureBlocksExecution(f, mode, false)
		}) {
			withoutExpiry := slices.DeleteFunc(trackerFailures, func(f api.RuleFailure) bool {
				return f.Rule == SeasonEpisodeIneligibleRule
			})
			priorFP, err := WaivableRuleFailureFingerprint(tracker, withoutExpiry)
			if err != nil {
				return nil, err
			}
			priorAuthorizedWithoutExpiry = priorFP != "" &&
				projection.WaivableRuleFingerprint == priorFP &&
				projection.RuleAuthorizationFingerprint == priorFP
		}
	}
	for index := range failures {
		ruleAuthorized := authorized
		if sharedModifiedReleaseFailure(failures[index]) {
			ruleAuthorized = projection != nil && projection.ModifiedReleaseDecision != nil && *projection.ModifiedReleaseDecision
		} else if priorAuthorizedWithoutExpiry && failures[index].Rule != SeasonEpisodeIneligibleRule {
			ruleAuthorized = true
		}
		if RuleFailureBlocksExecution(failures[index], mode, ruleAuthorized) {
			return &failures[index], nil
		}
	}
	return nil, nil
}

// LanguageRule configures waivable language requirements and the release types to which they apply.
type LanguageRule struct {
	// Languages lists normalized languages accepted by the tracker.
	Languages []string
	// RequireAudio applies Languages to audio tracks.
	RequireAudio bool
	// RequireSubs applies Languages to subtitle tracks.
	RequireSubs bool
	// RequireBoth requires both accepted audio and subtitle tracks.
	RequireBoth bool
	// AllowOriginal accepts the release's original language independently of Languages.
	AllowOriginal bool
	// ApplyIfNonDisc limits the rule to non-disc releases.
	ApplyIfNonDisc bool
	// ApplyIfNonBDMV limits the rule to releases other than BDMV.
	ApplyIfNonBDMV bool
}

// RuleSet describes generic and tracker-specific validation applied before upload.
// Zero-valued fields disable their corresponding constraint.
type RuleSet struct {
	// RequireUniqueID requires at least one supported external metadata identifier.
	RequireUniqueID bool
	// RequireValidMISetting requires a supported MediaInfo configuration.
	RequireValidMISetting bool
	// RequireAudioLanguages requires parsed audio-language metadata as a waivable rule.
	RequireAudioLanguages bool
	// RequireDiscOnly rejects non-disc releases.
	RequireDiscOnly bool
	// RequireMovieOnly rejects non-movie releases.
	RequireMovieOnly bool
	// RequireMovieUnlessTVPack permits TV only when the release is a pack.
	RequireMovieUnlessTVPack bool
	// RequireTVOnly rejects non-TV releases.
	RequireTVOnly bool
	// RequireHEVCForTypes lists release types that must use HEVC video.
	RequireHEVCForTypes []string
	// MinResolution is the lowest accepted normalized resolution.
	MinResolution string
	// BlockAdult rejects metadata classified as adult content.
	BlockAdult bool
	// AdultMessage overrides the default adult-content failure text.
	AdultMessage string
	// Language configures audio and subtitle language constraints.
	Language *LanguageRule
	// BlockDVDRip rejects DVD rip release types.
	BlockDVDRip bool
	// BlockExternalSubs rejects releases with external subtitle files.
	BlockExternalSubs bool
	// BlockSingleFileFolder rejects a directory containing only one media file.
	BlockSingleFileFolder bool
	// BlockHardcodedSubs rejects releases detected with hardcoded subtitles.
	BlockHardcodedSubs bool
	// BlockGroups lists release groups rejected unconditionally.
	BlockGroups []string
	// BlockGroupUnlessType maps blocked groups to release types that remain allowed.
	BlockGroupUnlessType map[string][]string
	// RequireSceneNFO requires an NFO for scene releases.
	RequireSceneNFO bool
	// BlockPostFinaleEpisodes makes single TV episodes waivably ineligible two
	// hours after a confirmed season finale airs.
	BlockPostFinaleEpisodes bool
	// RequirePackAtFinale tightens BlockPostFinaleEpisodes to apply from
	// finale airtime, including to multi-episode and partial-season releases.
	RequirePackAtFinale bool
}
