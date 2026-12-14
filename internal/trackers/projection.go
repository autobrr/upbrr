// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

// pureReleaseProjection derives only canonical tracker-facing facts. It never
// invokes tracker preparation, builds payloads, reads artifacts, or performs
// remote work. Readiness remains unproven until naming, generic rules,
// metadata policy, and tracker-native validation complete.
func pureReleaseProjection(input PreparationInput) api.TrackerReleaseProjection {
	answers := make(map[string]string)
	maps.Copy(answers, input.Meta.TrackerQuestionnaireAnswers[strings.ToUpper(strings.TrimSpace(input.Tracker))])
	canonicalName := canonicalProjectionName(input.Meta)
	if canonicalName == "" {
		canonicalName = "unresolved"
	}
	category := projectionTaxonomyLabel(input.Meta.Release.Category)
	typeValue := projectionTaxonomyLabel(input.Meta.Type, input.Meta.Release.Type)
	resolution := projectionTaxonomyLabel(input.Meta.Release.Resolution)
	source := projectionTaxonomyLabel(input.Meta.Source, input.Meta.Release.Source)
	container := projectionTaxonomyLabel(input.Meta.Container)
	codec := projectionTaxonomyLabel(input.Meta.VideoCodec)
	var codecs []string
	if codec.Label != "" {
		codecs = []string{codec.Label}
	}
	criteria := api.TrackerDuplicateCriteria{
		Name:        canonicalName,
		ProviderIDs: projectionProviderIDs(input.Meta.Identity),
		Category:    category,
		Type:        typeValue,
		Resolution:  resolution,
		Source:      source,
		Container:   container,
		Codecs:      codecs,
		Season:      input.Meta.SeasonInt,
		Episode:     input.Meta.EpisodeInt,
		Date:        strings.TrimSpace(input.Meta.DailyEpisodeDate),
	}
	target := duplicateTarget(input.Meta)
	target.Names = append([]string{canonicalName}, target.Names...)
	projection := api.TrackerReleaseProjection{
		DerivedFlags:            []api.TrackerDerivedFlag{{Key: "anonymous", Value: input.TrackerConfig.Anon}},
		ModifiedReleaseDecision: input.Meta.ModifiedReleaseDecision,
		QuestionnaireAnswers:    answers,
		TrackerID:               api.TrackerID(strings.ToUpper(strings.TrimSpace(input.Tracker))),
		DisplayName:             strings.ToUpper(strings.TrimSpace(input.Tracker)),
		CanonicalReleaseName:    canonicalName,
		UploadReleaseName:       canonicalName,
		Taxonomy: api.TrackerTaxonomy{
			Category:   category,
			Type:       typeValue,
			Resolution: resolution,
			Source:     source,
			Container:  container,
			Codec:      codec,
		},
		ProviderIDs:       append([]api.TrackerProviderID(nil), criteria.ProviderIDs...),
		DuplicateCriteria: criteria,
		DuplicateTarget:   target,
		Readiness:         api.ReadinessStatusUnknown,
	}
	if sceneName := strings.TrimSpace(input.Meta.SceneName); sceneName != "" && sceneName != canonicalName {
		projection.AdditionalNames = append(projection.AdditionalNames, api.TrackerReleaseName{
			Role:  api.TrackerReleaseNameRoleScene,
			Value: sceneName,
		})
	}
	return projection
}

func projectionTaxonomyLabel(values ...string) api.TrackerTaxonomyValue {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return api.TrackerTaxonomyValue{Label: value}
		}
	}
	return api.TrackerTaxonomyValue{}
}

func projectDryRunEntry(input PreparationInput, preview api.TrackerDryRunEntry) (api.TrackerReleaseProjection, error) {
	canonicalName := canonicalProjectionName(input.Meta)
	uploadName := strings.TrimSpace(preview.UploadReleaseName)
	if uploadName == "" {
		uploadName = strings.TrimSpace(preview.ReleaseName)
	}
	if uploadName == "" {
		uploadName = canonicalName
	}
	if uploadName == "" {
		return api.TrackerReleaseProjection{}, fmt.Errorf("tracker %s produced no upload release name", input.Tracker)
	}
	criteria := api.TrackerDuplicateCriteria{
		Name:        uploadName,
		ProviderIDs: projectionProviderIDs(input.Meta.Identity),
		Category:    taxonomyValue(preview.Payload, "category_id", "category", "cat"),
		Type:        taxonomyValue(preview.Payload, "type_id", "type", "release_type", "format"),
		Resolution:  taxonomyValue(preview.Payload, "resolution_id", "resolution", "res"),
		Source:      taxonomyValue(preview.Payload, "source_id", "source", "origin"),
		Container:   taxonomyValue(preview.Payload, "container_id", "container"),
		Season:      input.Meta.SeasonInt,
		Episode:     input.Meta.EpisodeInt,
		Date:        strings.TrimSpace(input.Meta.DailyEpisodeDate),
	}
	if codec := strings.TrimSpace(input.Meta.VideoCodec); codec != "" {
		criteria.Codecs = []string{codec}
	}
	target := duplicateTarget(input.Meta)
	target.ReleaseOrigin = taxonomyValue(preview.Payload, "origin").Label
	target.Names = append([]string{canonicalName, uploadName}, target.Names...)
	criteriaFingerprint, err := api.CanonicalWorkflowFingerprint(criteria)
	if err != nil {
		return api.TrackerReleaseProjection{}, fmt.Errorf("tracker projection criteria fingerprint: %w", err)
	}
	readiness := api.ReadinessStatusReady
	dupeReady := true
	if !strings.EqualFold(strings.TrimSpace(preview.Status), "ready") {
		readiness = api.ReadinessStatusBlocked
		dupeReady = false
	}
	projection := api.TrackerReleaseProjection{
		TrackerID:            api.TrackerID(strings.ToUpper(strings.TrimSpace(input.Tracker))),
		DisplayName:          strings.ToUpper(strings.TrimSpace(input.Tracker)),
		CanonicalReleaseName: canonicalName,
		UploadReleaseName:    uploadName,
		Taxonomy: api.TrackerTaxonomy{
			Category:   criteria.Category,
			Type:       criteria.Type,
			Resolution: criteria.Resolution,
			Source:     criteria.Source,
			Container:  criteria.Container,
			Codec:      taxonomyValue(preview.Payload, "codec_id", "codec", "video_codec"),
		},
		ProviderIDs:         append([]api.TrackerProviderID(nil), criteria.ProviderIDs...),
		DuplicateCriteria:   criteria,
		DuplicateTarget:     target,
		EditionFeatures:     slices.Clone(preview.EditionFeatures),
		DescriptionGroup:    strings.ToLower(strings.TrimSpace(preview.DescriptionGroup)),
		Questionnaire:       ProjectQuestionnaire(preview.Questionnaire),
		Readiness:           readiness,
		DupeReady:           dupeReady,
		UploadReady:         dupeReady,
		DiagnosticReady:     dupeReady,
		CriteriaFingerprint: criteriaFingerprint,
	}
	if sceneName := strings.TrimSpace(input.Meta.SceneName); sceneName != "" && sceneName != uploadName {
		projection.AdditionalNames = append(projection.AdditionalNames, api.TrackerReleaseName{
			Role:  api.TrackerReleaseNameRoleScene,
			Value: sceneName,
		})
	}
	if preview.ContentFailure != nil || readiness == api.ReadinessStatusBlocked {
		message := strings.TrimSpace(preview.Message)
		if message == "" {
			message = "tracker projection requires additional input"
		}
		projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
			Code:     "projection_readiness",
			Decision: "blocked",
			Blocking: true,
			Message:  message,
		})
	}
	return projection, nil
}

// applyReviewedQuestionnaire restores only exact answer authority, before name
// verification or payload preparation can consult mutable caller answers.
func applyReviewedQuestionnaire(input PreparationInput) PreparationInput {
	if input.Projection == nil || input.Projection.QuestionnaireAnswers == nil {
		return input
	}
	input.Meta.TrackerQuestionnaireAnswers = maps.Clone(input.Meta.TrackerQuestionnaireAnswers)
	if input.Meta.TrackerQuestionnaireAnswers == nil {
		input.Meta.TrackerQuestionnaireAnswers = make(map[string]map[string]string)
	}
	input.Meta.TrackerQuestionnaireAnswers[string(input.Projection.TrackerID)] = maps.Clone(input.Projection.QuestionnaireAnswers)
	return input
}

func applyReviewedProjection(input PreparationInput) PreparationInput {
	input = applyReviewedQuestionnaire(input)
	if input.Projection == nil {
		return input
	}
	projection := *input.Projection
	input.Projection = &projection
	// Attribution follows the reviewed effective choice, including explicit false.
	for _, flag := range projection.DerivedFlags {
		if flag.Key == "anonymous" {
			input.TrackerConfig.Anon = flag.Value
		}
	}

	if value := strings.TrimSpace(projection.Taxonomy.Type.Label); value != "" {
		input.Meta.Type = value
	}
	if value := strings.TrimSpace(projection.Taxonomy.Source.Label); value != "" {
		input.Meta.Source = value
	}
	if value := strings.TrimSpace(projection.Taxonomy.Container.Label); value != "" {
		input.Meta.Container = value
	}
	if value := strings.TrimSpace(projection.Taxonomy.Codec.Label); value != "" {
		input.Meta.VideoCodec = value
	}
	return input
}

func validatePreparedProjection(input PreparationInput, preview api.TrackerDryRunEntry) error {
	if input.Projection == nil {
		return nil
	}
	prepared, err := projectDryRunEntry(input, preview)
	if err != nil {
		return err
	}
	want := input.Projection
	if want.EditionFeatures != nil && !slices.Equal(prepared.EditionFeatures, want.EditionFeatures) {
		return errors.New("prepared edition/features differ from reviewed projection")
	}
	if prepared.UploadReleaseName != want.UploadReleaseName {
		return fmt.Errorf(
			"prepared upload name %q differs from reviewed projection %q",
			prepared.UploadReleaseName,
			want.UploadReleaseName,
		)
	}
	for _, comparison := range []struct {
		label string
		got   api.TrackerTaxonomyValue
		want  api.TrackerTaxonomyValue
	}{
		{
			label: "category",
			got:   prepared.Taxonomy.Category,
			want:  want.Taxonomy.Category,
		},
		{
			label: "type",
			got:   prepared.Taxonomy.Type,
			want:  want.Taxonomy.Type,
		},
		{
			label: "resolution",
			got:   prepared.Taxonomy.Resolution,
			want:  want.Taxonomy.Resolution,
		},
		{
			label: "source",
			got:   prepared.Taxonomy.Source,
			want:  want.Taxonomy.Source,
		},
		{
			label: "container",
			got:   prepared.Taxonomy.Container,
			want:  want.Taxonomy.Container,
		},
		{
			label: "codec",
			got:   prepared.Taxonomy.Codec,
			want:  want.Taxonomy.Codec,
		},
	} {
		if strings.TrimSpace(comparison.want.ID) != "" && comparison.got.ID != comparison.want.ID {
			return fmt.Errorf(
				"prepared %s taxonomy %q differs from reviewed projection %q",
				comparison.label,
				comparison.got.ID,
				comparison.want.ID,
			)
		}
	}
	return nil
}

func blockedReleaseProjection(input PreparationInput, message string) api.TrackerReleaseProjection {
	name := canonicalProjectionName(input.Meta)
	if name == "" {
		name = "unresolved"
	}
	return api.TrackerReleaseProjection{
		TrackerID:            api.TrackerID(strings.ToUpper(strings.TrimSpace(input.Tracker))),
		DisplayName:          strings.ToUpper(strings.TrimSpace(input.Tracker)),
		CanonicalReleaseName: name,
		UploadReleaseName:    name,
		DuplicateCriteria:    api.TrackerDuplicateCriteria{Name: name},
		PolicyDecisions: []api.TrackerPolicyDecision{{
			Code:     "projection_failed",
			Decision: "blocked",
			Blocking: true,
			Message:  strings.TrimSpace(message),
		}},
		Readiness: api.ReadinessStatusBlocked,
	}
}

func canonicalProjectionName(meta api.UploadSubject) string {
	for _, value := range []string{meta.ReleaseName, meta.ReleaseNameNoTag, meta.Filename} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return canonicalSourceBaseName(meta)
}

func taxonomyValue(payload map[string]string, keys ...string) api.TrackerTaxonomyValue {
	for _, key := range keys {
		for candidate, value := range payload {
			if strings.EqualFold(strings.TrimSpace(candidate), key) {
				value = strings.TrimSpace(value)
				return api.TrackerTaxonomyValue{ID: value, Label: value}
			}
		}
	}
	return api.TrackerTaxonomyValue{}
}

func projectionProviderIDs(identity api.ExternalIdentity) []api.TrackerProviderID {
	values := []struct {
		provider string
		id       int
	}{
		{provider: string(api.IdentityProviderTMDB), id: identity.TMDBID},
		{provider: string(api.IdentityProviderIMDB), id: identity.IMDBID},
		{provider: string(api.IdentityProviderTVDB), id: identity.TVDBID},
		{provider: string(api.IdentityProviderTVmaze), id: identity.TVmazeID},
		{provider: string(api.IdentityProviderMAL), id: identity.MALID},
	}
	result := make([]api.TrackerProviderID, 0, len(values))
	for _, value := range values {
		if value.id > 0 {
			result = append(result, api.TrackerProviderID{Provider: value.provider, Value: strconv.Itoa(value.id)})
		}
	}
	return result
}

// ProjectQuestionnaire returns detached tracker-owned fields for safe workflow review.
func ProjectQuestionnaire(questionnaire *api.TrackerQuestionnaire) []api.TrackerQuestionnaireRequirement {
	if questionnaire == nil {
		return nil
	}
	result := make([]api.TrackerQuestionnaireRequirement, len(questionnaire.Fields))
	for index, field := range questionnaire.Fields {
		result[index] = api.TrackerQuestionnaireRequirement{
			HDRGradeComparison:     field.HDRGradeComparison,
			NeedsReview:            field.NeedsReview,
			DuplicateOverrideInput: field.DuplicateOverrideInput,
			Key:                    strings.TrimSpace(field.Key),
			Kind:                   field.Kind,
			Value:                  field.Value,
			Help:                   field.Help,
			Label:                  strings.TrimSpace(field.Label),
			Required:               field.Required,
			Options:                append([]string(nil), field.Options...),
		}
	}
	return result
}

// ProjectRelease invokes one registry-owned tracker projector and stamps
// deterministic identity and dependency fingerprints on its safe result.
func (r *Registry) ProjectRelease(
	ctx context.Context,
	input PreparationInput,
	inputFingerprint api.WorkflowFingerprint,
	catalogFingerprint api.WorkflowFingerprint,
	configFingerprint api.WorkflowFingerprint,
) (api.TrackerReleaseProjection, *PreparationFailure) {
	descriptor, ok := r.LookupDescriptor(input.Tracker)
	if !ok {
		failure := NewPreparationFailure(input.Tracker, "not_supported", "tracker release projection is not supported", nil)
		return blockedReleaseProjection(input, failure.Message()), failure
	}
	descriptor = descriptor.ForCategory(input.Meta.Identity.Category)
	projection := pureReleaseProjection(input)
	if descriptor.DupePolicy != nil && descriptor.DupePolicy.TargetTVScope != nil {
		projection.DuplicateTarget.TVScope = descriptor.DupePolicy.TargetTVScope(input.Meta)
	}
	if descriptor.EditionFeatures != nil {
		projection.EditionFeatures = slices.Clone(descriptor.EditionFeatures(input.Meta))
	}
	if descriptor.DupePolicy != nil && descriptor.DupePolicy.TargetReleaseOrigin != nil {
		projection.DuplicateTarget.ReleaseOrigin = strings.TrimSpace(descriptor.DupePolicy.TargetReleaseOrigin(input.Meta, input.Runtime.Internal))
	}
	if descriptor.DupePolicy != nil && descriptor.DupePolicy.TargetEvidence != nil {
		projection.DuplicateTarget.Evidence, projection.DuplicateTarget.Comparisons = descriptor.DupePolicy.TargetEvidence(input.Meta)
	}
	if descriptor.DupePolicy != nil && descriptor.DupePolicy.TargetSlot != nil {
		projection.DuplicateTarget.TrackerSlot = descriptor.DupePolicy.TargetSlot(input.Meta)
	}
	var failure *PreparationFailure
	if contextErr := ctx.Err(); contextErr != nil {
		failure = NewPreparationFailure(input.Tracker, "projection", "tracker projection canceled", contextErr)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
			Code:     "projection",
			Decision: "blocked",
			Blocking: true,
			Message:  failure.Message(),
		})
	} else if resolvedNames, resolveErr := resolveProjectedReleaseNames(input, descriptor.ReleaseNamePolicy); resolveErr != nil {
		code := "name_policy"
		message := "tracker release-name policy failed"
		if rule, ok := errors.AsType[*NameRuleError](resolveErr); ok {
			code = "name_rule_unsatisfied"
			message = rule.Error()
		} else if input.RequestedUploadName != nil && strings.TrimSpace(*input.RequestedUploadName) == "" {
			code = "name_instruction"
		} else if strings.Contains(resolveErr.Error(), "required") {
			code = "name_required"
		}
		failure = NewPreparationFailure(input.Tracker, code, message, resolveErr)
		projection.UploadReleaseName = ""
		projection.DuplicateCriteria.Name = ""
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
			Code:     code,
			Decision: "blocked",
			Blocking: true,
			Message:  failure.Message(),
		})
	} else {
		applyResolvedReleaseNames(&projection, resolvedNames)
	}
	nativeNames := descriptor.DupePolicy != nil && descriptor.DupePolicy.CompareSlots != nil
	projection.DuplicateTarget.Names = projectionDuplicateNames(projection, nativeNames)
	appendReleaseNameProvenance(&projection, descriptor.ReleaseNamePolicy, input.RequestedUploadName)
	projection.TrackerID = api.TrackerID(descriptor.Name)
	projection.DisplayName = descriptor.DisplayName
	projection.DescriptionGroup = descriptor.DescriptionGroup
	projection.MetadataLocale = descriptor.MetadataLocale
	projection.InputFingerprint = inputFingerprint
	projection.CatalogFingerprint = catalogFingerprint
	projection.ConfigFingerprint = configFingerprint
	projection.NamingPolicyID = descriptor.ReleaseNamePolicy.ID
	projection.DuplicatePolicyID = duplicatePolicyID(descriptor)
	policyFingerprint, err := descriptorPolicyFingerprint(descriptor)
	if err != nil {
		failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker policy fingerprint failed", err)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		return projection, failure
	}
	projection.ProjectorFingerprint, err = releaseNameProjectionFingerprint(descriptor, input, projection, policyFingerprint)
	if err != nil {
		failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker name projection fingerprint failed", err)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		return projection, failure
	}
	projection.NamingFingerprint = projection.ProjectorFingerprint
	reviewInternalAcrossGroups := descriptor.DupePolicy != nil && descriptor.DupePolicy.ReviewInternalAcrossGroups
	groupRestriction := TrackerGroupRestriction(input.TrackerConfig, input.Meta.Tag, reviewInternalAcrossGroups)
	var decisionInputs map[string]string
	if descriptor.DupePolicy != nil && descriptor.DupePolicy.DecisionInputs != nil {
		decisionInput := input
		decisionInput.Projection = &projection
		decisionInputs = descriptor.DupePolicy.DecisionInputs(decisionInput)
	}
	projection.DuplicatePolicyFingerprint, err = api.CanonicalWorkflowFingerprint(struct {
		GeneralPolicyID  string
		ID               string
		Policy           *DupePolicy
		GroupRestriction DupeGroupRestriction
		DecisionInputs   map[string]string `json:",omitempty"`
	}{
		GeneralPolicyID:  GeneralDuplicatePolicyID,
		ID:               projection.DuplicatePolicyID,
		Policy:           descriptor.DupePolicy,
		GroupRestriction: groupRestriction,
		DecisionInputs:   decisionInputs,
	})
	if err != nil {
		failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker duplicate policy fingerprint failed", err)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		return projection, failure
	}
	projection.DuplicateTargetFingerprint, err = api.CanonicalWorkflowFingerprint(projection.DuplicateTarget)
	if err != nil {
		failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker duplicate target fingerprint failed", err)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
		return projection, failure
	}
	if failure == nil {
		validationSubject := api.NewTrackerValidationSubject(input.Meta, input.Tracker)
		validationSubject.EvaluatedAt = api.EvaluationTimeFromContext(ctx)
		ApplyValidationConfig(&validationSubject, input.TrackerConfig)
		validationSubject.FinalizedUploadName = projection.UploadReleaseName
		if provider, ok := descriptor.Definition.(TitleSearchPolicyProvider); ok {
			policy := provider.TitleSearchPolicy()
			evidence := validationSubject.TitleSearchEvidence
			if evidence.Current(input.Meta.Identity) && evidence.ConfigFingerprint == configFingerprint && evidence.PolicyID == policy.ID {
				projection.TitleSearchEvidence = &evidence
			} else {
				validationSubject.TitleSearchEvidence = api.TrackerTitleSearchEvidence{}
			}
		}
		projection.PreparedResourceFingerprint = api.WorkflowFingerprint(validationSubject.PreparedResourceFingerprint)
		ruleFailures, ruleErr := EvaluateTrackerValidationWithRegistry(
			ctx,
			r,
			input.Tracker,
			validationSubject,
			input.Logger,
		)
		ruleFailures = append(ruleFailures, inputReadinessRuleFailures(input.Meta, descriptor.Definition)...)
		if ruleErr != nil {
			failure = NewPreparationFailure(input.Tracker, "rules", "tracker projection policy evaluation failed", ruleErr)
			projection.Readiness = api.ReadinessStatusBlocked
			projection.DupeReady = false
			projection.UploadReady = false
		} else {
			if applyErr := ApplyProjectionRuleFailures(
				&projection,
				ruleFailures,
				input.ExecutionMode,
				input.AuthorizedRuleFingerprint,
				input.Logger,
			); applyErr != nil {
				failure = NewPreparationFailure(input.Tracker, "rules", "tracker projection rule authorization failed", applyErr)
				projection.Readiness = api.ReadinessStatusBlocked
				projection.DupeReady = false
				projection.UploadReady = false
			} else if projection.Readiness == api.ReadinessStatusUnknown {
				projection.Readiness = api.ReadinessStatusReady
				projection.DupeReady = true
				projection.UploadReady = true
			}
		}
	}
	if projection.CriteriaFingerprint == "" {
		projection.CriteriaFingerprint, err = api.CanonicalWorkflowFingerprint(projection.DuplicateCriteria)
		if err != nil {
			failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker criteria fingerprint failed", err)
			projection.Readiness = api.ReadinessStatusBlocked
			projection.DupeReady = false
			projection.UploadReady = false
		}
	}
	searchScope := DupeSearchScope{MaxPages: 100}
	if descriptor.DupePolicy != nil {
		searchScope = descriptor.DupePolicy.SearchScope
		if searchScope.MaxPages <= 0 {
			searchScope.MaxPages = 100
		}
	}
	projection.DuplicateSearchFingerprint, err = api.CanonicalWorkflowFingerprint(struct {
		Contract string
		Criteria api.TrackerDuplicateCriteria
		Scope    DupeSearchScope
	}{
		Contract: DuplicateSearchContractID,
		Criteria: projection.DuplicateCriteria,
		Scope:    searchScope,
	})
	if err != nil {
		failure = NewPreparationFailure(input.Tracker, "fingerprint", "tracker duplicate search fingerprint failed", err)
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
	}
	if failure == nil &&
		(projection.Readiness == api.ReadinessStatusReady ||
			(api.NormalizeWorkflowExecutionMode(input.ExecutionMode) == api.WorkflowExecutionModeDebug && projection.DiagnosticReady)) &&
		releaseNameConfirmationApplies(input, descriptor.ReleaseNamePolicy) {
		trackerName := strings.TrimSpace(projection.DisplayName)
		if trackerName == "" {
			trackerName = strings.TrimSpace(descriptor.Name)
		}
		if releaseNameConfirmationRequired(input, descriptor.ReleaseNamePolicy, projection.UploadReleaseName) &&
			input.ConfirmedNameFingerprint != projection.NamingFingerprint {
			projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
				Code:     releaseNameConfirmationCode,
				Decision: "confirmation_required",
				Blocking: false,
				Message:  fmt.Sprintf("Confirm the non-scene release name for %s.", trackerName),
			})
			projection.RequiredActions = append(projection.RequiredActions, api.RequiredAction{
				Kind:           api.RequiredActionProvideTrackerInput,
				TrackerID:      projection.TrackerID,
				Prompt:         fmt.Sprintf("Confirm or edit the non-scene release name for %s.", trackerName),
				Options:        []api.RequiredActionOption{{Value: projection.UploadReleaseName, Label: projection.UploadReleaseName}},
				AllowsFreeText: true,
			})
			projection.UploadReady = false
		} else {
			projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
				Code:     releaseNameConfirmationCode,
				Decision: "confirmed",
				Blocking: false,
				Message:  fmt.Sprintf("Non-scene release name confirmed for %s.", trackerName),
			})
		}
	}
	if failure == nil && (projection.Readiness != api.ReadinessStatusIneligible ||
		api.NormalizeWorkflowExecutionMode(input.ExecutionMode) == api.WorkflowExecutionModeDebug) {
		if provider, ok := descriptor.Definition.(ProjectionQuestionnaireProvider); ok {
			input.Projection = &projection
			projection.Questionnaire = ProjectQuestionnaire(provider.ProjectionQuestionnaire(input))
		}
		inputRequired := slices.ContainsFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
			return decision.Decision == "input_required"
		})
		// Diagnostic-safe policy corrections remain visible without blocking construction.
		// Required questionnaire values and corrections still gate every mode.
		if (inputRequired && (api.NormalizeWorkflowExecutionMode(input.ExecutionMode) != api.WorkflowExecutionModeDebug || !projection.DiagnosticReady)) ||
			slices.ContainsFunc(projection.Questionnaire, func(field api.TrackerQuestionnaireRequirement) bool {
				return field.NeedsReview || (field.Required && strings.TrimSpace(field.Value) == "")
			}) {
			projection.RequiredActions = append(projection.RequiredActions, api.RequiredAction{
				Kind:      api.RequiredActionAnswerQuestionnaire,
				TrackerID: projection.TrackerID,
				Prompt:    "Review tracker inputs for " + projection.DisplayName + ".",
			})
			projection.UploadReady = false
			projection.DupeReady = false
			projection.DiagnosticReady = false
			projection.Readiness = api.ReadinessStatusBlocked
		}
	}
	if failure != nil {
		projection.DiagnosticReady = false
	}
	return projection, failure
}

func projectionDuplicateNames(projection api.TrackerReleaseProjection, nativeNames bool) []string {
	values := make([]string, 0, 3+len(projection.AdditionalNames)+len(projection.DuplicateTarget.Names))
	values = append(values,
		projection.CanonicalReleaseName,
		projection.DuplicateCriteria.Name,
	)
	if nativeNames {
		values = append(values, projection.UploadReleaseName)
	}
	for _, additional := range projection.AdditionalNames {
		values = append(values, additional.Value)
	}
	values = append(values, projection.DuplicateTarget.Names...)
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || slices.ContainsFunc(result, func(existing string) bool {
			return strings.EqualFold(existing, value)
		}) {
			continue
		}
		result = append(result, value)
	}
	return result
}

func duplicateTarget(subject api.UploadSubject) api.TrackerDuplicateTarget {
	return api.TrackerDuplicateTarget{
		Names:       []string{SourceReleaseName(subject)},
		Category:    string(subject.Identity.Category),
		Type:        strings.TrimSpace(subject.Type),
		Source:      strings.TrimSpace(subject.Source),
		Provider:    firstProjectionValue(subject.Service, subject.ServiceLongName),
		Resolution:  strings.TrimSpace(subject.Release.Resolution),
		Container:   strings.TrimSpace(subject.Container),
		VideoCodec:  strings.TrimSpace(subject.VideoCodec),
		VideoEncode: strings.TrimSpace(subject.VideoEncode),
		HDR:         subject.HDRFacts,
		Edition:     subject.EditionLabel(),
		Region:      strings.TrimSpace(subject.Region),
		ThreeD:      strings.TrimSpace(subject.Is3D),
		Group:       strings.TrimSpace(subject.Tag),
		Repack:      strings.TrimSpace(subject.Repack),
		Season:      subject.SeasonInt,
		Episode:     subject.EpisodeInt,
		Date:        strings.TrimSpace(subject.DailyEpisodeDate),
		Pack:        subject.TVPack,
		Coverage:    subject.EpisodeCoverage,
		SizeBytes:   subject.SourceSize,
		FileNames:   append([]string(nil), subject.FileList...),

		ReleaseFeatures: append([]api.ReleaseFeature(nil), subject.ReleaseFeatures...),
	}
}

func firstProjectionValue(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func duplicatePolicyID(descriptor Descriptor) string {
	if descriptor.DupePolicy != nil && strings.TrimSpace(descriptor.DupePolicy.ID) != "" {
		return strings.TrimSpace(descriptor.DupePolicy.ID)
	}
	return strings.ToLower(strings.TrimSpace(descriptor.Name)) + "/duplicate/v1"
}

// ApplyProjectionRuleFailures replaces prior rule-derived projection state,
// fingerprints the current waivable failures, and updates tracker eligibility.
// Authorization is retained only for an exact fingerprint match. A nil
// projection is a no-op; fingerprinting failures are returned.
func ApplyProjectionRuleFailures(
	projection *api.TrackerReleaseProjection,
	failures []api.RuleFailure,
	executionMode api.WorkflowExecutionMode,
	authorizedFingerprint api.WorkflowFingerprint,
	logger api.Logger,
) error {
	if projection == nil {
		return nil
	}
	projection.PolicyDecisions = slices.DeleteFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
		return decision.Disposition != ""
	})
	projection.RequiredActions = slices.DeleteFunc(projection.RequiredActions, func(action api.RequiredAction) bool {
		return action.Kind == api.RequiredActionAuthorizeRules
	})
	projection.Failures = slices.DeleteFunc(projection.Failures, func(failure api.WorkflowFailure) bool {
		return failure.Failure.Code == api.OperationFailureNoEligibleTrackers &&
			failure.Failure.Operation == api.OperationKindDuplicateCheck
	})
	projection.WaivableRuleFingerprint = ""
	projection.RuleAuthorizationFingerprint = ""
	trackerFailures := slices.DeleteFunc(slices.Clone(failures), sharedModifiedReleaseFailure)
	waivableFingerprint, err := WaivableRuleFailureFingerprint(string(projection.TrackerID), trackerFailures)
	if err != nil {
		return err
	}
	projection.WaivableRuleFingerprint = waivableFingerprint
	authorized := waivableFingerprint != "" && authorizedFingerprint == waivableFingerprint
	if authorized {
		projection.RuleAuthorizationFingerprint = waivableFingerprint
	}
	projection.DiagnosticReady = true
	hasModified := false
	hasStrict := false
	hasQuestionnaireInput := false
	for _, failure := range failures {
		disposition := api.NormalizeRuleDisposition(failure.Disposition)
		shared := sharedModifiedReleaseFailure(failure)
		hasModified = hasModified || shared
		ruleAuthorized := authorized
		if shared {
			ruleAuthorized = projection.ModifiedReleaseDecision != nil && *projection.ModifiedReleaseDecision
		}
		if RuleFailureBlocksExecution(failure, api.WorkflowExecutionModeDebug, ruleAuthorized) {
			projection.DiagnosticReady = false
		}
		blocking := RuleFailureBlocksExecution(failure, api.WorkflowExecutionModeNormal, ruleAuthorized)
		decision := string(disposition)
		switch {
		case disposition == api.RuleDispositionStrict && failure.QuestionnaireInput:
			hasQuestionnaireInput = true
			decision = "input_required"
		case disposition == api.RuleDispositionStrict:
			hasStrict = true
			decision = "ineligible"
			if logger != nil {
				logger.Warnf(
					"trackers: projection validation blocked tracker=%s rule=%s decision=ineligible",
					projection.TrackerID,
					strings.TrimSpace(failure.Rule),
				)
			}
			projection.Failures = append(projection.Failures, api.WorkflowFailure{
				Failure: api.OperationFailure{
					Code:      api.OperationFailureNoEligibleTrackers,
					Operation: api.OperationKindDuplicateCheck,
					Message:   strings.TrimSpace(failure.Reason),
					Recovery:  api.OperationRecoverySelectTrackers,
				},
				TrackerID: projection.TrackerID,
			})
		case disposition == api.RuleDispositionWaivable && ruleAuthorized:
			decision = "authorized"
		case disposition == api.RuleDispositionWaivable:
			decision = "authorization_required"
			if logger != nil {
				logger.Warnf(
					"trackers: projection validation requires authorization tracker=%s rule=%s decision=authorization_required",
					projection.TrackerID,
					strings.TrimSpace(failure.Rule),
				)
			}
		}
		projection.PolicyDecisions = append(projection.PolicyDecisions, api.TrackerPolicyDecision{
			Code:           strings.TrimSpace(failure.Rule),
			Decision:       decision,
			Blocking:       blocking,
			Message:        strings.TrimSpace(failure.Reason),
			Disposition:    disposition,
			EvidenceStatus: failure.EvidenceStatus,
		})
	}
	if hasStrict {
		projection.Questionnaire = nil
		projection.RequiredActions = slices.DeleteFunc(projection.RequiredActions, func(action api.RequiredAction) bool {
			return action.Kind == api.RequiredActionAnswerQuestionnaire
		})
		projection.Readiness = api.ReadinessStatusIneligible
		projection.DupeReady = false
		projection.UploadReady = false
		return nil
	}
	if hasModified {
		if projection.ModifiedReleaseDecision == nil {
			projection.Readiness = api.ReadinessStatusBlocked
			projection.DupeReady, projection.UploadReady = false, false
			if api.NormalizeWorkflowExecutionMode(executionMode) != api.WorkflowExecutionModeDebug {
				projection.RequiredActions = append(projection.RequiredActions, api.RequiredAction{
					Kind:        api.RequiredActionAuthorizeRules,
					Status:      api.RequiredActionStatusPending,
					ReleaseRule: "modified_release",
					Prompt:      "The selected release appears renamed or modified. Have you verified its file hashes and source provenance and want to continue for all selected trackers?",
				})
			}
		} else if !*projection.ModifiedReleaseDecision {
			projection.Readiness = api.ReadinessStatusIneligible
			projection.DupeReady, projection.UploadReady = false, false
			projection.Failures = append(projection.Failures, api.WorkflowFailure{
				TrackerID: projection.TrackerID,
				Failure: api.OperationFailure{
					Code:      api.OperationFailureNoEligibleTrackers,
					Operation: api.OperationKindDuplicateCheck,
					Message:   "Modified-release confirmation was declined for this release.",
					Recovery:  api.OperationRecoverySelectTrackers,
				},
			})
			projection.RequiredActions = nil
			projection.Questionnaire = nil
			return nil
		}
	}
	if hasQuestionnaireInput {
		projection.Readiness = api.ReadinessStatusBlocked
		projection.DupeReady = false
		projection.UploadReady = false
	}
	if waivableFingerprint != "" {
		status := api.RequiredActionStatusResolved
		if !authorized {
			status = api.RequiredActionStatusPending
			projection.Readiness = api.ReadinessStatusBlocked
			projection.DupeReady = false
			projection.UploadReady = false
		}
		if api.NormalizeWorkflowExecutionMode(executionMode) != api.WorkflowExecutionModeDebug {
			projection.RequiredActions = append(projection.RequiredActions, api.RequiredAction{
				Kind:      api.RequiredActionAuthorizeRules,
				Status:    status,
				TrackerID: projection.TrackerID,
				Prompt:    waivableRuleAuthorizationPrompt(*projection, trackerFailures),
			})
		}
	}
	return nil
}

func waivableRuleAuthorizationPrompt(projection api.TrackerReleaseProjection, failures []api.RuleFailure) string {
	details := make([]string, 0, len(failures))
	for _, failure := range failures {
		failure = NormalizeRuleFailure(failure)
		if failure.Disposition != api.RuleDispositionWaivable {
			continue
		}
		detail := failure.Rule
		if failure.Reason != "" {
			detail += ": " + failure.Reason
		}
		details = append(details, detail)
	}
	slices.Sort(details)
	tracker := strings.TrimSpace(projection.DisplayName)
	if tracker == "" {
		tracker = string(projection.TrackerID)
	}
	label := "rule warning"
	if len(details) != 1 {
		label = "rule warnings"
	}
	detail := strings.Join(details, "; ")
	if detail == "" {
		detail = "Review required."
	} else if !strings.ContainsAny(detail[len(detail)-1:], ".!?") {
		detail += "."
	}
	return fmt.Sprintf("%s %s: %s Acknowledge these tracker warnings?", tracker, label, detail)
}
