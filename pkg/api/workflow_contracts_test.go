// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func workflowTestFingerprint(t *testing.T, value any) WorkflowFingerprint {
	t.Helper()
	fingerprint, err := CanonicalWorkflowFingerprint(value)
	if err != nil {
		t.Fatalf("fingerprint fixture: %v", err)
	}
	return fingerprint
}

func TestNumberedTVScopeSurvivesProjectionPersistenceAndClone(t *testing.T) {
	t.Parallel()
	snapshot := TrackerReleaseProjectionSet{Projections: []TrackerReleaseProjection{{
		TrackerID: "ANT",
		DuplicateTarget: TrackerDuplicateTarget{TVScope: &DupeTVScope{
			Season:    new(0),
			Episodes:  []int{1, 3},
			FromFiles: true,
		}},
	}}}
	clone, err := snapshot.Clone()
	if err != nil {
		t.Fatal(err)
	}
	scope := clone.Projections[0].DuplicateTarget.TVScope
	if scope == nil || scope.Season == nil || *scope.Season != 0 || !reflect.DeepEqual(scope.Episodes, []int{1, 3}) || !scope.FromFiles {
		t.Fatalf("projection persistence lost explicit specials or bounded membership: %+v", scope)
	}
	*scope.Season, scope.Episodes[0] = 1, 2
	original := snapshot.Projections[0].DuplicateTarget.TVScope
	if *original.Season != 0 || original.Episodes[0] != 1 {
		t.Fatal("cloned projection changed retained duplicate authority")
	}
	if workflowTestFingerprint(t, clone) == workflowTestFingerprint(t, snapshot) {
		t.Fatal("numbered membership did not contribute to retained authority")
	}
	clone.Projections[0].DuplicateTarget.TVScope.Season = nil
	clone.Projections[0].DuplicateTarget.TVScope.Episodes[0] = 1
	if workflowTestFingerprint(t, clone) == workflowTestFingerprint(t, snapshot) {
		t.Fatal("unknown season collided with explicit season zero")
	}
}

func TestMediaInfoDisplayPreservesLegacySnapshotFingerprint(t *testing.T) {
	t.Parallel()
	legacy := struct {
		ReleaseName string
		Providers   []ProviderDisplay
		TrackerData []TrackerPreview
	}{ReleaseName: "Example.Release.2026-GRP"}
	display := PreparedReleaseDisplay{ReleaseName: legacy.ReleaseName}
	legacyJSON, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	displayJSON, err := json.Marshal(display)
	if err != nil {
		t.Fatal(err)
	}
	if string(displayJSON) != string(legacyJSON) {
		t.Fatalf("empty preview changed legacy display JSON: %s != %s", displayJSON, legacyJSON)
	}
	withPreview := display
	withPreview.MediaInfoHTML = "<p>MediaInfo</p>"
	if workflowTestFingerprint(t, display) == workflowTestFingerprint(t, withPreview) {
		t.Fatal("MediaInfo preview did not contribute to display fingerprint")
	}
}

func TestKeepFolderEligibilityContributesToDisplayFingerprint(t *testing.T) {
	t.Parallel()
	display := PreparedReleaseDisplay{ReleaseName: "Example.Release.2026-GRP"}
	eligible := display
	eligible.CanKeepFolder = true
	data, err := json.Marshal(eligible)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"CanKeepFolder":true`) {
		t.Fatalf("eligible folder missing from display JSON: %s", data)
	}
	if workflowTestFingerprint(t, display) == workflowTestFingerprint(t, eligible) {
		t.Fatal("folder eligibility did not contribute to display fingerprint")
	}
}

func TestReleaseFactInstructionSnapshotFingerprintAndClonePreserveTriState(t *testing.T) {
	t.Parallel()

	zero := 0
	empty := ""
	falseValue := false
	snapshot := ReleaseFactInstructionSnapshot{
		ID:         "facts-1",
		WorkflowID: "workflow-1",
		Revision:   1,
		Instructions: ReleaseFactInstructions{
			Identity: ExternalIDOverrides{TMDBID: &zero},
			ReleaseName: ReleaseNameOverrides{
				Tag:    &empty,
				NoYear: &falseValue,
			},
			TrackerIDs: map[string]string{" btn ": " 123 "},
		},
		CreatedAt: time.Date(2026, 7, 20, 1, 2, 3, 0, time.UTC),
	}
	snapshot, err := snapshot.WithFingerprint()
	if err != nil {
		t.Fatalf("fingerprint fact instructions: %v", err)
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate fact instructions: %v", err)
	}
	if got := snapshot.Instructions.TrackerIDs["BTN"]; got != "123" {
		t.Fatalf("normalized tracker id = %q", got)
	}

	clone, err := snapshot.Clone()
	if err != nil {
		t.Fatalf("clone fact instructions: %v", err)
	}
	*clone.Instructions.Identity.TMDBID = 9
	*clone.Instructions.ReleaseName.Tag = "GRP"
	if *snapshot.Instructions.Identity.TMDBID != 0 || *snapshot.Instructions.ReleaseName.Tag != "" || *snapshot.Instructions.ReleaseName.NoYear {
		t.Fatal("clone mutated tri-state source values")
	}

	changed := snapshot
	changed.Instructions.Identity.TMDBID = nil
	changedFingerprint, err := changed.ComputeFingerprint()
	if err != nil {
		t.Fatalf("fingerprint changed instructions: %v", err)
	}
	if changedFingerprint == snapshot.Fingerprint {
		t.Fatal("absent and explicit zero instructions produced the same fingerprint")
	}
}

func TestReleaseFactInstructionUpdatePreservesAbsentNullAndZero(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		payload string
		present bool
		reset   bool
		zeroID  bool
	}{
		{name: "absent", payload: `{}`},
		{
			name:    "reset",
			payload: `{"instructions":null}`,
			present: true,
			reset:   true,
		},
		{
			name:    "zero",
			payload: `{"instructions":{"Identity":{"TMDBID":0}}}`,
			present: true,
			zeroID:  true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var update ReleaseFactInstructionUpdate
			if err := json.Unmarshal([]byte(test.payload), &update); err != nil {
				t.Fatalf("unmarshal update: %v", err)
			}
			if update.Instructions.Present != test.present || update.Instructions.Reset != test.reset {
				t.Fatalf("presence/reset = %t/%t", update.Instructions.Present, update.Instructions.Reset)
			}
			if test.zeroID {
				if update.Instructions.Value.Identity.TMDBID == nil || *update.Instructions.Value.Identity.TMDBID != 0 {
					t.Fatal("explicit zero provider id was not preserved")
				}
			}
			encoded, err := json.Marshal(update)
			if err != nil {
				t.Fatalf("marshal update: %v", err)
			}
			var roundTrip ReleaseFactInstructionUpdate
			if err := json.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("round-trip update: %v", err)
			}
			if roundTrip.Instructions.Present != test.present || roundTrip.Instructions.Reset != test.reset {
				t.Fatal("round-trip changed patch presence")
			}
		})
	}
}

func TestTrackerProjectionInstructionsPreserveAbsentNullAndEmptyName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		payload string
		present bool
		reset   bool
		value   string
	}{
		{name: "absent", payload: `{}`},
		{
			name:    "reset",
			payload: `{"uploadReleaseName":null}`,
			present: true,
			reset:   true,
		},
		{
			name:    "clear",
			payload: `{"uploadReleaseName":""}`,
			present: true,
		},
		{
			name:    "value",
			payload: `{"uploadReleaseName":"Example.Release.2026.1080p-GRP"}`,
			present: true,
			value:   "Example.Release.2026.1080p-GRP",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var instructions TrackerProjectionInstructions
			if err := json.Unmarshal([]byte(test.payload), &instructions); err != nil {
				t.Fatalf("unmarshal projection instructions: %v", err)
			}
			if instructions.UploadReleaseName.Present != test.present || instructions.UploadReleaseName.Reset != test.reset ||
				instructions.UploadReleaseName.Value != test.value {
				t.Fatalf("patch = %#v", instructions.UploadReleaseName)
			}
			encoded, err := json.Marshal(instructions)
			if err != nil {
				t.Fatalf("marshal projection instructions: %v", err)
			}
			var roundTrip TrackerProjectionInstructions
			if err := json.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("round-trip projection instructions: %v", err)
			}
			if roundTrip.UploadReleaseName != instructions.UploadReleaseName {
				t.Fatal("round-trip changed projection patch presence")
			}
		})
	}
}

func TestTrackerProjectionInstructionsPreserveOptionalScreenshotCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		payload string
		want    *int
	}{
		{name: "absent", payload: `{}`},
		{
			name:    "zero",
			payload: `{"screenshotCount":0}`,
			want:    new(0),
		},
		{
			name:    "value",
			payload: `{"screenshotCount":7}`,
			want:    new(7),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var instructions TrackerProjectionInstructions
			if err := json.Unmarshal([]byte(test.payload), &instructions); err != nil {
				t.Fatalf("unmarshal projection instructions: %v", err)
			}
			if !reflect.DeepEqual(instructions.ScreenshotCount, test.want) {
				t.Fatalf("screenshot count = %#v, want %#v", instructions.ScreenshotCount, test.want)
			}
			encoded, err := json.Marshal(instructions)
			if err != nil {
				t.Fatalf("marshal projection instructions: %v", err)
			}
			var roundTrip TrackerProjectionInstructions
			if err := json.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("round-trip projection instructions: %v", err)
			}
			if !reflect.DeepEqual(roundTrip.ScreenshotCount, test.want) {
				t.Fatalf("round-trip screenshot count = %#v, want %#v", roundTrip.ScreenshotCount, test.want)
			}
		})
	}

	zero := 0
	snapshot := TrackerProjectionInstructionSnapshot{Instructions: map[TrackerID]TrackerProjectionInstructions{
		"EXAMPLE": {ScreenshotCount: &zero},
	}}
	clone, err := snapshot.Clone()
	if err != nil {
		t.Fatalf("clone projection instructions: %v", err)
	}
	*clone.Instructions["EXAMPLE"].ScreenshotCount = 5
	if *snapshot.Instructions["EXAMPLE"].ScreenshotCount != 0 {
		t.Fatal("clone mutated screenshot count source value")
	}
}

func TestTrackerProjectionInstructionSnapshotRejectsNegativeScreenshotCount(t *testing.T) {
	t.Parallel()

	negative := -1
	snapshot := TrackerProjectionInstructionSnapshot{
		ID:         "instructions-1",
		WorkflowID: "workflow-1",
		Revision:   1,
		Instructions: map[TrackerID]TrackerProjectionInstructions{
			"EXAMPLE": {ScreenshotCount: &negative},
		},
		CreatedAt: time.Date(2026, 9, 13, 0, 0, 0, 0, time.UTC),
	}
	var err error
	snapshot, err = snapshot.WithFingerprint()
	if err != nil {
		t.Fatalf("fingerprint projection instructions: %v", err)
	}
	if err := snapshot.Validate(); err == nil || !strings.Contains(err.Error(), "screenshot count must not be negative") {
		t.Fatalf("negative screenshot count error = %v", err)
	}

	zero := 0
	snapshot.Instructions["EXAMPLE"] = TrackerProjectionInstructions{ScreenshotCount: &zero}
	snapshot, err = snapshot.WithFingerprint()
	if err != nil {
		t.Fatalf("fingerprint zero screenshot count: %v", err)
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("zero screenshot count validation: %v", err)
	}
}

func TestTrackerProjectionInstructionsIgnoreRuleAuthorization(t *testing.T) {
	t.Parallel()

	var instructions TrackerProjectionInstructions
	if err := json.Unmarshal([]byte(`{"authorizedRuleFingerprint":"forged"}`), &instructions); err != nil {
		t.Fatalf("unmarshal projection rule authorization: %v", err)
	}
	payload, err := json.Marshal(instructions)
	if err != nil {
		t.Fatalf("marshal projection rule authorization: %v", err)
	}
	if strings.Contains(string(payload), "authorizedRuleFingerprint") {
		t.Fatalf("caller rule authorization survived: %s", payload)
	}
}

func TestTrackerProjectionInstructionNormalizationRejectsDuplicateTrackerIDs(t *testing.T) {
	t.Parallel()

	duplicateTrackerID := TrackerID(" alpha ")
	_, err := (TrackerProjectionInstructionSnapshot{Instructions: map[TrackerID]TrackerProjectionInstructions{
		"ALPHA":            {},
		duplicateTrackerID: {},
	}}).Normalize()
	if err == nil || !strings.Contains(err.Error(), "duplicate tracker id ALPHA") {
		t.Fatalf("duplicate normalized tracker ID error = %v", err)
	}
}

func TestTrackerCatalogNormalizesAliasesAndFingerprintsDeterministically(t *testing.T) {
	t.Parallel()

	createdAt := time.Date(2026, 7, 20, 1, 2, 3, 0, time.UTC)
	policyA := workflowTestFingerprint(t, "policy-a")
	policyB := workflowTestFingerprint(t, "policy-b")
	catalog := TrackerCatalogSnapshot{
		ID:             "catalog-1",
		Revision:       1,
		CatalogVersion: "v1",
		Trackers: []TrackerCatalogDescriptor{
			{
				TrackerID:         "beta",
				DisplayName:       "Beta",
				Aliases:           []string{" old-beta ", "BETA", "OLD-BETA"},
				Family:            "standalone",
				BaseURL:           "https://beta.example.invalid/",
				UploadContentMode: "description",
				ProjectorVersion:  "1",
				PolicyFingerprint: policyB,
			},
			{
				TrackerID:         "alpha",
				DisplayName:       "Alpha",
				Family:            "unit3d",
				BaseURL:           "https://alpha.example.invalid",
				UploadContentMode: "description",
				ProjectorVersion:  "1",
				PolicyFingerprint: policyA,
			},
		},
		CreatedAt: createdAt,
	}
	catalog, err := catalog.WithFingerprint()
	if err != nil {
		t.Fatalf("fingerprint catalog: %v", err)
	}
	if err := catalog.Validate(); err != nil {
		t.Fatalf("validate catalog: %v", err)
	}
	if catalog.Trackers[0].TrackerID != "ALPHA" || catalog.Trackers[1].TrackerID != "BETA" {
		t.Fatalf("catalog order = %v, %v", catalog.Trackers[0].TrackerID, catalog.Trackers[1].TrackerID)
	}
	if got, ok := catalog.ResolveTrackerID(" old-beta "); !ok || got != "BETA" {
		t.Fatalf("alias resolution = %q, %t", got, ok)
	}

	reordered := catalog
	reordered.Trackers = []TrackerCatalogDescriptor{catalog.Trackers[1], catalog.Trackers[0]}
	fingerprint, err := reordered.ComputeFingerprint()
	if err != nil {
		t.Fatalf("fingerprint reordered catalog: %v", err)
	}
	if fingerprint != catalog.Fingerprint {
		t.Fatal("catalog fingerprint depends on input ordering")
	}
}

func TestReleaseWorkflowRejectsInvalidLineageAndBlockedStatus(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 20, 1, 2, 3, 0, time.UTC)
	workflow := ReleaseWorkflow{
		ID:               "workflow-1",
		Revision:         1,
		FactInstructions: ReleaseFactInstructionSnapshotRef{ID: "facts-1", Revision: 1},
		Status:           WorkflowStatusActive,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := workflow.Validate(); err != nil {
		t.Fatalf("validate minimal workflow: %v", err)
	}

	selection := TrackerSelectionRef{ID: "selection-1", Revision: 1}
	workflow.Selection = &selection
	if err := workflow.Validate(); err == nil || !strings.Contains(err.Error(), "catalog and runtime") {
		t.Fatalf("expected selection lineage failure, got %v", err)
	}

	workflow.Selection = nil
	workflow.Status = WorkflowStatusBlocked
	if err := workflow.Validate(); err == nil || !strings.Contains(err.Error(), "actions or failures") {
		t.Fatalf("expected blocked-status failure, got %v", err)
	}
}

func TestReleaseWorkflowValidatesInputReadinessReference(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 20, 1, 2, 3, 0, time.UTC)
	for _, test := range []struct {
		name    string
		ref     InputReadinessSnapshotRef
		release *ReleaseSnapshotRef
		wantErr bool
	}{
		{
			name:    "valid",
			ref:     InputReadinessSnapshotRef{ID: "ready-1", Revision: 1},
			release: &ReleaseSnapshotRef{ID: "release-1", Revision: 1},
		},
		{
			name:    "empty id",
			ref:     InputReadinessSnapshotRef{Revision: 1},
			release: &ReleaseSnapshotRef{ID: "release-1", Revision: 1},
			wantErr: true,
		},
		{
			name:    "zero revision",
			ref:     InputReadinessSnapshotRef{ID: "ready-1"},
			release: &ReleaseSnapshotRef{ID: "release-1", Revision: 1},
			wantErr: true,
		},
		{
			name:    "missing release",
			ref:     InputReadinessSnapshotRef{ID: "ready-1", Revision: 1},
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			workflow := ReleaseWorkflow{
				ID:               "workflow-1",
				Revision:         1,
				FactInstructions: ReleaseFactInstructionSnapshotRef{ID: "facts-1", Revision: 1},
				Release:          test.release,
				InputReadiness:   &test.ref,
				Status:           WorkflowStatusActive,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			if err := workflow.Validate(); (err != nil) != test.wantErr {
				t.Fatalf("validate input readiness reference: %v, want error %t", err, test.wantErr)
			}
		})
	}
}

func TestDirectUploadContractsValidateExactLineageAndTerminalOutcomes(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 20, 1, 2, 3, 0, time.UTC)
	lineage := struct {
		projection   TrackerReleaseProjectionSetRef
		dupes        DupeAssessmentRef
		media        MediaArtifactSetRef
		descriptions DescriptionSetRef
	}{
		projection:   TrackerReleaseProjectionSetRef{ID: "projections-1", Revision: 2},
		dupes:        DupeAssessmentRef{ID: "dupes-1", Revision: 3},
		media:        MediaArtifactSetRef{ID: "media-1", Revision: 4},
		descriptions: DescriptionSetRef{ID: "descriptions-1", Revision: 5},
	}
	fingerprint := workflowTestFingerprint(t, "direct-upload-input")
	dryRun := UploadDryRunResult{
		ID:               "dry-run-1",
		WorkflowID:       "workflow-1",
		Revision:         6,
		ProjectionSet:    lineage.projection,
		Dupes:            lineage.dupes,
		Media:            lineage.media,
		Descriptions:     lineage.descriptions,
		InputFingerprint: fingerprint,
		TrackerIDs:       []TrackerID{"ALPHA"},
		Reports: []TrackerDryRunReport{{
			TrackerID:           "ALPHA",
			UploadReleaseName:   "Example.Release.2026.1080p-GRP",
			Status:              StageStatusCompleted,
			Endpoint:            "https://tracker.example.invalid/upload",
			Fields:              []UploadPlanField{{Key: "api_token", Value: "[redacted]"}},
			SemanticFingerprint: workflowTestFingerprint(t, "direct-upload-alpha"),
			ClientInjection:     ClientInjectionOutcome{Status: StageStatusSkipped},
		}},
		SucceededCount: 1,
		Status:         StageStatusCompleted,
		CreatedAt:      now,
	}
	if err := dryRun.Validate(); err != nil {
		t.Fatalf("validate direct dry run: %v", err)
	}
	blockedDryRun := dryRun
	blockedDryRun.Reports = append([]TrackerDryRunReport(nil), dryRun.Reports...)
	blockedDryRun.Status, blockedDryRun.SucceededCount = StageStatusBlocked, 0
	blockedDryRun.Reports[0].Status = StageStatusBlocked
	blockedDryRun.Reports[0].ClientInjection.Status = StageStatusPending
	if err := blockedDryRun.Validate(); err != nil {
		t.Fatalf("validate dry run awaiting a preparation decision: %v", err)
	}
	blockedDryRun.Reports[0].ClientInjection.Status = StageStatusCompleted
	if err := blockedDryRun.Validate(); err == nil {
		t.Fatal("blocked preparation claimed completed client injection")
	}
	blockedDryRun.Status, blockedDryRun.SucceededCount = StageStatusCompleted, 1
	blockedDryRun.Reports[0].Status = StageStatusCompleted
	blockedDryRun.Reports[0].ClientInjection.Status = StageStatusPending
	if err := blockedDryRun.Validate(); err == nil {
		t.Fatal("completed preparation retained pending client injection")
	}
	missingTargets := dryRun
	missingTargets.TrackerIDs = nil
	if err := missingTargets.Validate(); err == nil || !strings.Contains(err.Error(), "target tracker IDs") {
		t.Fatalf("expected missing target tracker rejection, got %v", err)
	}
	unsafeDryRun := dryRun
	unsafeDryRun.Reports = append([]TrackerDryRunReport(nil), dryRun.Reports...)
	unsafeDryRun.Reports[0].Endpoint += "?api_token=private"
	if err := unsafeDryRun.Validate(); err == nil || !strings.Contains(err.Error(), "query values") {
		t.Fatalf("expected unsafe dry-run endpoint rejection, got %v", err)
	}

	result := UploadResult{
		ID:               "upload-result-1",
		WorkflowID:       "workflow-1",
		Revision:         7,
		ProjectionSet:    lineage.projection,
		Dupes:            lineage.dupes,
		Media:            lineage.media,
		Descriptions:     lineage.descriptions,
		InputFingerprint: fingerprint,
		Results: []UploadTrackerResult{
			{TrackerID: "ALPHA", Status: StageStatusCompleted},
			{
				TrackerID: "BETA",
				Status:    StageStatusFailed,
				Failures: []WorkflowFailure{{Failure: OperationFailure{
					Code:      OperationFailureInternal,
					Operation: OperationKindUploadExecute,
					Message:   "Synthetic tracker failure.",
					Recovery:  OperationRecoveryRetry,
				}}},
			},
		},
		Status:    StageStatusFailed,
		CreatedAt: now,
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("validate direct upload result: %v", err)
	}
	result.Status = StageStatusCompleted
	if err := result.Validate(); err == nil || !strings.Contains(err.Error(), "cannot contain failed trackers") {
		t.Fatalf("expected aggregate upload status rejection, got %v", err)
	}
}

func TestWorkflowPublicContractsDeclareNoSecretOrExecutionFields(t *testing.T) {
	t.Parallel()

	forbidden := []string{"password", "apikey", "apitoken", "authkey", "passkey", "cookie", "session", "callback", "factory", "preparedseed", "executiontoken"}
	types := []reflect.Type{
		reflect.TypeFor[ReleaseFactInstructionSnapshot](),
		reflect.TypeFor[TrackerCatalogSnapshot](),
		reflect.TypeFor[TrackerRuntimeSnapshot](),
		reflect.TypeFor[TrackerReleaseProjectionSet](),
		reflect.TypeFor[TrackerPreflightAssessment](),
		reflect.TypeFor[DupeAssessment](),
		reflect.TypeFor[MediaArtifactSet](),
		reflect.TypeFor[DescriptionInstructions](),
		reflect.TypeFor[DescriptionSet](),
		reflect.TypeFor[UploadPlan](),
		reflect.TypeFor[UploadDryRunResult](),
		reflect.TypeFor[UploadResult](),
		reflect.TypeFor[ReleaseWorkflow](),
	}
	for _, contractType := range types {
		assertWorkflowTypeHasNoForbiddenFields(t, contractType, forbidden, map[reflect.Type]bool{})
	}
	privateAuthority := []string{"sourcepath", "localpath", "token", "credential", "cookie"}
	for _, contractType := range []reflect.Type{
		reflect.TypeFor[WorkflowResourceRef](),
		reflect.TypeFor[MediaPlan](),
		reflect.TypeFor[UploadDryRunResult](),
	} {
		assertWorkflowTypeHasNoForbiddenFields(t, contractType, privateAuthority, map[reflect.Type]bool{})
	}
	// Check actual output too, including custom marshalers not described by field tags.
	for _, value := range []any{
		WorkflowResourceRef{
			ID:          "resource-1",
			ContentType: "image/png",
			SizeBytes:   42,
		},
		MediaPlan{
			ID:         "plan-1",
			WorkflowID: "workflow-1",
			Revision:   3,
		},
		UploadDryRunResult{
			ID:         "dry-run-1",
			WorkflowID: "workflow-1",
			Revision:   4,
		},
	} {
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal public contract %T: %v", value, err)
		}
		for _, forbidden := range privateAuthority {
			if strings.Contains(strings.ToLower(string(payload)), forbidden) {
				t.Fatalf("public contract %T serialized forbidden authority %q: %s", value, forbidden, payload)
			}
		}
	}
}

func TestReadyTrackerProjectionRequiresDeclaredSearchName(t *testing.T) {
	t.Parallel()

	fingerprint := WorkflowFingerprint(strings.Repeat("a", 64))
	projectionSet := TrackerReleaseProjectionSet{
		ID:                "projection-set-1",
		WorkflowID:        "workflow-1",
		Revision:          1,
		Release:           ReleaseSnapshotRef{ID: "release-1", Revision: 1},
		ReleaseRef:        ReleaseRef{SourcePath: `C:\Media\Example.Release.2026.mkv`, Generation: 1},
		Catalog:           TrackerCatalogSnapshotRef{ID: "catalog-1", Revision: 1},
		Runtime:           TrackerRuntimeSnapshotRef{ID: "runtime-1", Revision: 1},
		Selection:         TrackerSelectionRef{ID: "selection-1", Revision: 1},
		InputFingerprint:  fingerprint,
		PolicyFingerprint: fingerprint,
		Projections: []TrackerReleaseProjection{{
			TrackerID:            "EXAMPLE",
			UploadReleaseName:    "Example.Release.2026.1080p-GRP",
			DuplicateCriteria:    TrackerDuplicateCriteria{Name: "Example Release 2026"},
			InputFingerprint:     fingerprint,
			CatalogFingerprint:   fingerprint,
			ConfigFingerprint:    fingerprint,
			ProjectorFingerprint: fingerprint,
			CriteriaFingerprint:  fingerprint,
			Readiness:            ReadinessStatusReady,
			DupeReady:            true,
			UploadReady:          true,
		}},
		Status:    StageStatusReady,
		CreatedAt: time.Now().UTC(),
	}
	if err := projectionSet.Validate(); err == nil || !strings.Contains(err.Error(), "undeclared duplicate-search name") {
		t.Fatalf("expected undeclared search-name rejection, got %v", err)
	}
	projectionSet.Projections[0].AdditionalNames = []TrackerReleaseName{{
		Role:  TrackerReleaseNameRoleSearch,
		Value: "Example Release 2026",
	}}
	if err := projectionSet.Validate(); err != nil {
		t.Fatalf("validate declared search name: %v", err)
	}
	projectionSet.Projections[0].PolicyDecisions = []TrackerPolicyDecision{{
		Code:     "constructibility",
		Decision: "blocked",
		Blocking: true,
	}}
	if err := projectionSet.Validate(); err == nil || !strings.Contains(err.Error(), "dupe-ready with a blocking policy decision") {
		t.Fatalf("expected ready projection blocking-policy rejection, got %v", err)
	}
	projectionSet.Projections[0].PolicyDecisions = nil
	projectionSet.Projections[0].PolicyDecisions = []TrackerPolicyDecision{
		{
			Code:         "release_name_override_generated",
			NamingRole:   "title",
			NamingRuleID: "rule-1",
		},
		{
			Code:         "release_name_override_generated",
			NamingRole:   "title",
			NamingRuleID: "rule-1",
		},
	}
	if err := projectionSet.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate naming decision") {
		t.Fatalf("expected duplicate naming-decision rejection, got %v", err)
	}
	projectionSet.Projections[0].PolicyDecisions[1].NamingRuleID = "rule-2"
	if err := projectionSet.Validate(); err != nil {
		t.Fatalf("validate distinct naming decision rules: %v", err)
	}
	projectionSet.Projections[0].PolicyDecisions = []TrackerPolicyDecision{{Code: "release_name_override_generated"}}
	if err := projectionSet.Validate(); err == nil || !strings.Contains(err.Error(), "requires naming role and rule id") {
		t.Fatalf("expected incomplete naming-decision rejection, got %v", err)
	}
	projectionSet.Projections[0].PolicyDecisions = nil
	projectionSet.Projections[0].DuplicateCriteria.Name = ""
	if err := projectionSet.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate-search name") {
		t.Fatalf("expected missing search-name rejection, got %v", err)
	}
}

func TestTrackerProjectionInstructionsPreserveGeneratedNameConfirmation(t *testing.T) {
	t.Parallel()

	fingerprint := WorkflowFingerprint(strings.Repeat("b", 64))
	instructions := TrackerProjectionInstructions{ConfirmedNameFingerprint: fingerprint}
	if err := validateTrackerProjectionInstructions(map[TrackerID]TrackerProjectionInstructions{"EXAMPLE": instructions}); err != nil {
		t.Fatalf("validate generated name confirmation: %v", err)
	}
	payload, err := json.Marshal(instructions)
	if err != nil {
		t.Fatalf("marshal generated name confirmation: %v", err)
	}
	var decoded TrackerProjectionInstructions
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal generated name confirmation: %v", err)
	}
	if decoded.ConfirmedNameFingerprint != fingerprint || decoded.UploadReleaseName.Present {
		t.Fatalf("generated name confirmation round-trip = %#v", decoded)
	}
	snapshot := TrackerProjectionInstructionSnapshot{Instructions: map[TrackerID]TrackerProjectionInstructions{"EXAMPLE": decoded}}
	clone, err := snapshot.Clone()
	if err != nil {
		t.Fatalf("clone generated name confirmation: %v", err)
	}
	clonedInstruction := clone.Instructions["EXAMPLE"]
	clonedInstruction.ConfirmedNameFingerprint = WorkflowFingerprint(strings.Repeat("c", 64))
	clone.Instructions["EXAMPLE"] = clonedInstruction
	if snapshot.Instructions["EXAMPLE"].ConfirmedNameFingerprint != fingerprint {
		t.Fatalf("clone mutated generated name confirmation: %#v", snapshot)
	}
	decoded.UploadReleaseName = WorkflowPatch[string]{Present: true, Value: "Example.Release.2026-GRP"}
	if err := validateTrackerProjectionInstructions(map[TrackerID]TrackerProjectionInstructions{"EXAMPLE": decoded}); err == nil ||
		!strings.Contains(err.Error(), "cannot also override upload name") {
		t.Fatalf("expected generated/override conflict, got %v", err)
	}
}

func assertWorkflowTypeHasNoForbiddenFields(t *testing.T, contractType reflect.Type, forbidden []string, seen map[reflect.Type]bool) {
	t.Helper()
	for contractType.Kind() == reflect.Pointer || contractType.Kind() == reflect.Slice || contractType.Kind() == reflect.Array || contractType.Kind() == reflect.Map {
		contractType = contractType.Elem()
	}
	if contractType.Kind() != reflect.Struct || contractType.PkgPath() != reflect.TypeFor[ReleaseWorkflow]().PkgPath() || seen[contractType] {
		return
	}
	seen[contractType] = true
	for field := range contractType.Fields() {
		name := strings.ToLower(field.Name + "," + strings.Split(field.Tag.Get("json"), ",")[0])
		for _, value := range forbidden {
			if strings.Contains(name, value) {
				t.Fatalf("public contract %s declares forbidden field %s", contractType, field.Name)
			}
		}
		assertWorkflowTypeHasNoForbiddenFields(t, field.Type, forbidden, seen)
	}
}

func TestProjectionQuestionnaireAnswersPreserveEmptyAuthorityInJSON(t *testing.T) {
	for _, answers := range []map[string]string{nil, {}, {"tags": "drama"}} {
		projection := TrackerReleaseProjection{QuestionnaireAnswers: answers}
		encoded, err := json.Marshal(projection)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(encoded, &fields); err != nil {
			t.Fatal(err)
		}
		_, included := fields["questionnaireAnswers"]
		if included != (answers != nil) {
			t.Fatalf("nil/empty authority changed: %s", encoded)
		}
		var restored TrackerReleaseProjection
		if err := json.Unmarshal(encoded, &restored); err != nil {
			t.Fatal(err)
		}
		if (restored.QuestionnaireAnswers == nil) != (answers == nil) || len(restored.QuestionnaireAnswers) != len(answers) {
			t.Fatalf("answer authority roundtrip=%+v", restored.QuestionnaireAnswers)
		}
	}
}
