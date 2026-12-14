// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestSeasonEpisodeEligibilityTrackerScope(t *testing.T) {
	t.Parallel()

	registry := impl.MustNewRegistry()
	participatingStandalone := map[string]bool{
		"BHD": true,
		"BTN": true,
		"HDB": true,
	}
	unit3dCount := 0
	for _, name := range registry.Names() {
		descriptor, ok := registry.LookupDescriptor(name)
		if !ok {
			t.Fatalf("missing descriptor for %s", name)
		}
		rules, hasRules := registry.LookupRules(descriptor.Name)
		got := hasRules && rules.BlockPostFinaleEpisodes
		want := descriptor.Family == trackers.FamilyUnit3D || participatingStandalone[descriptor.Name]
		if descriptor.Family == trackers.FamilyUnit3D {
			unit3dCount++
		}
		if got != want {
			t.Fatalf("tracker %s (family=%s) BlockPostFinaleEpisodes = %t, want %t", descriptor.Name, descriptor.Family, got, want)
		}
	}
	if unit3dCount == 0 {
		t.Fatal("expected built-in Unit3D trackers in registry")
	}
}

func TestSeasonEpisodeEligibilityClockBoundariesAndEdgeCases(t *testing.T) {
	t.Parallel()

	registry := impl.MustNewRegistry()
	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	cutoff := finaleAired.Add(2 * time.Hour)
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p.WEB-DL-GRP.mkv")

	baseSubject := func() api.RuleSubject {
		return api.RuleSubject{
			SourcePath: sourcePath,
			Identity: api.ExternalIdentity{
				SourcePath: sourcePath,
				Category:   api.CanonicalCategoryTV,
				TMDBID:     100,
				IMDBID:     200,
				TVDBID:     300,
			},
			SeasonInt:  1,
			EpisodeInt: 3,
			Type:       "WEBDL",
			Release:    api.ReleaseInfo{Resolution: "1080p"},
			Assessments: api.ReleaseAssessments{
				MediaInfoEncodeSettings: api.EncodeSettingsStatusPresent,
				MediaInfoUniqueID:       api.UniqueIDStatusPresent,
			},
			SeasonFinale: api.SeasonFinaleEvidence{
				Status:  api.MetadataEvidenceStatusComplete,
				Season:  1,
				Episode: 10,
				AirDate: "2026-05-19",
				AiredAt: finaleAired.Format(time.RFC3339),
				Source:  "tmdb+tvmaze",
			},
		}
	}

	findRule := func(failures []api.RuleFailure, code string) (api.RuleFailure, bool) {
		for _, failure := range failures {
			if failure.Rule == code {
				return failure, true
			}
		}
		return api.RuleFailure{}, false
	}

	// Clock boundaries on a participating tracker (BLU).
	for _, tc := range []struct {
		name            string
		now             time.Time
		wantRule        string
		wantDisposition api.RuleDisposition
		wantEvidence    api.MetadataEvidenceStatus
	}{
		{"before finale airs", finaleAired.Add(-time.Hour), "", "", ""},
		{"at finale air time", finaleAired, trackers.SeasonEpisodeGuidanceRule, api.RuleDispositionAdvisory, api.MetadataEvidenceStatusComplete},
		{"one second before 2h cutoff", cutoff.Add(-time.Second), trackers.SeasonEpisodeGuidanceRule, api.RuleDispositionAdvisory, api.MetadataEvidenceStatusComplete},
		{"exact 2h cutoff", cutoff, trackers.SeasonEpisodeIneligibleRule, api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete},
		{"after 2h cutoff", cutoff.Add(time.Hour), trackers.SeasonEpisodeIneligibleRule, api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := baseSubject()
			subject.EvaluatedAt = tc.now
			failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "BLU", subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("evaluate rules: %v", err)
			}
			_, hasIneligible := findRule(failures, trackers.SeasonEpisodeIneligibleRule)
			_, hasGuidance := findRule(failures, trackers.SeasonEpisodeGuidanceRule)
			if tc.wantRule == "" {
				if hasIneligible || hasGuidance {
					t.Fatalf("unexpected season eligibility failures before finale: %#v", failures)
				}
				return
			}
			got, ok := findRule(failures, tc.wantRule)
			if !ok {
				t.Fatalf("missing rule %q in %#v", tc.wantRule, failures)
			}
			if got.Disposition != tc.wantDisposition || got.EvidenceStatus != tc.wantEvidence {
				t.Fatalf("rule %q = %+v, want disposition=%s evidence=%s", tc.wantRule, got, tc.wantDisposition, tc.wantEvidence)
			}
			if !strings.Contains(got.Reason, cutoff.Format(time.RFC3339)) {
				t.Fatalf("rule %q reason missing cutoff %s: %q", tc.wantRule, cutoff.Format(time.RFC3339), got.Reason)
			}
			if strings.Contains(got.Reason, "unless a same-season pack") {
				t.Fatalf("rule %q reason still has misleading pack exception: %q", tc.wantRule, got.Reason)
			}
		})
	}

	// Deterministic waiver fingerprint across time and invalidation when finale timestamp changes.
	atCutoff := baseSubject()
	atCutoff.EvaluatedAt = cutoff
	f1, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "BHD", atCutoff, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	later := baseSubject()
	later.EvaluatedAt = cutoff.Add(45 * time.Minute)
	f2, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "BHD", later, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	fp1, err := trackers.WaivableRuleFailureFingerprint("BHD", f1)
	if err != nil || fp1 == "" {
		t.Fatalf("fp1=%q err=%v", fp1, err)
	}
	fp2, err := trackers.WaivableRuleFailureFingerprint("BHD", f2)
	if err != nil || fp2 != fp1 {
		t.Fatalf("waiver fingerprint drifted across time: %q vs %q (err=%v)", fp1, fp2, err)
	}
	changedFinale := later
	changedFinale.SeasonFinale.AiredAt = finaleAired.Add(time.Hour).Format(time.RFC3339)
	changedFinale.EvaluatedAt = cutoff.Add(2 * time.Hour)
	f3, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "BHD", changedFinale, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	fp3, err := trackers.WaivableRuleFailureFingerprint("BHD", f3)
	if err != nil || fp3 == "" || fp3 == fp1 {
		t.Fatalf("changed finale did not invalidate waiver fingerprint: %q vs %q (err=%v)", fp3, fp1, err)
	}

	// Uncertainty, ambiguity, season packs, specials, multi-episode, movies, and unrelated trackers remain permitted.
	for _, tc := range []struct {
		name         string
		tracker      string
		mutate       func(*api.RuleSubject)
		wantGuidance api.MetadataEvidenceStatus
	}{
		{
			name:    "date-only partial finale permits with partial guidance",
			tracker: "BTN",
			mutate: func(s *api.RuleSubject) {
				s.SeasonFinale = api.SeasonFinaleEvidence{
					Status:  api.MetadataEvidenceStatusPartial,
					Season:  1,
					Episode: 10,
					AirDate: "2026-05-19",
					Reason:  "date-only",
				}
			},
			wantGuidance: api.MetadataEvidenceStatusPartial,
		},
		{
			name:    "contradictory finale permits with contradictory guidance",
			tracker: "HDB",
			mutate: func(s *api.RuleSubject) {
				s.SeasonFinale = api.SeasonFinaleEvidence{
					Status:  api.MetadataEvidenceStatusContradictory,
					Season:  1,
					Episode: 10,
					Reason:  "provider dates conflict",
				}
			},
			wantGuidance: api.MetadataEvidenceStatusContradictory,
		},
		{
			name:    "unavailable finale permits with unavailable guidance",
			tracker: "BLU",
			mutate: func(s *api.RuleSubject) {
				s.SeasonFinale = api.SeasonFinaleEvidence{
					Status: api.MetadataEvidenceStatusUnavailable,
					Season: 1,
					Reason: "TMDB season details lookup failed",
				}
			},
			wantGuidance: api.MetadataEvidenceStatusUnavailable,
		},
		{
			name:    "empty finale evidence permits with unavailable guidance",
			tracker: "BHD",
			mutate: func(s *api.RuleSubject) {
				s.SeasonFinale = api.SeasonFinaleEvidence{}
			},
			wantGuidance: api.MetadataEvidenceStatusUnavailable,
		},
		{
			name:    "no finale marker permits quietly",
			tracker: "BLU",
			mutate: func(s *api.RuleSubject) {
				s.SeasonFinale = api.SeasonFinaleEvidence{Status: api.MetadataEvidenceStatusPartial, Season: 1}
			},
		},
		{
			name:    "season pack preserved",
			tracker: "BLU",
			mutate:  func(s *api.RuleSubject) { s.TVPack = true },
		},
		{
			name:    "partial season pack preserved",
			tracker: "BHD",
			mutate: func(s *api.RuleSubject) {
				s.TVPack = true
				s.EpisodeInt = 0
				s.EpisodeCoverage = api.EpisodeCoverage{
					Status:   api.MetadataEvidenceStatusComplete,
					Part:     "Part.1",
					Episodes: []int{1, 2, 3, 4},
				}
			},
		},
		{
			name:    "special season zero permitted",
			tracker: "BTN",
			mutate:  func(s *api.RuleSubject) { s.SeasonInt = 0; s.EpisodeCoverage.SeasonKnown = true },
		},
		{
			name:    "multi-episode permitted conservatively",
			tracker: "HDB",
			mutate:  func(s *api.RuleSubject) { s.MultipleEpisodes = true; s.EpisodeCoverage.Episodes = []int{3, 4} },
		},
		{
			name:    "contradictory episode coverage permitted",
			tracker: "BLU",
			mutate:  func(s *api.RuleSubject) { s.EpisodeCoverage.Status = api.MetadataEvidenceStatusContradictory },
		},
		{
			name:    "movie category unaffected",
			tracker: "BLU",
			mutate:  func(s *api.RuleSubject) { s.Identity.Category = api.CanonicalCategoryMovie },
		},
		{
			name:    "unrelated tracker unaffected",
			tracker: "TL",
			mutate:  func(*api.RuleSubject) {},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := baseSubject()
			subject.EvaluatedAt = cutoff.Add(time.Hour)
			tc.mutate(&subject)
			failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, tc.tracker, subject, api.NopLogger{})
			if err != nil {
				t.Fatalf("evaluate rules: %v", err)
			}
			if _, blocked := findRule(failures, trackers.SeasonEpisodeIneligibleRule); blocked {
				t.Fatalf("unexpected season_episode_ineligible failure: %#v", failures)
			}
			guidance, hasGuidance := findRule(failures, trackers.SeasonEpisodeGuidanceRule)
			if tc.wantGuidance == "" {
				if hasGuidance {
					t.Fatalf("unexpected guidance failure: %#v", guidance)
				}
			} else if !hasGuidance || guidance.Disposition != api.RuleDispositionAdvisory || guidance.EvidenceStatus != tc.wantGuidance {
				t.Fatalf("guidance = %+v (found=%t), want advisory evidence=%s", guidance, hasGuidance, tc.wantGuidance)
			}
		})
	}
}

type fakePreSubmitDefinition struct {
	name     string
	rules    *trackers.RuleSet
	onSubmit func()
}

func (d *fakePreSubmitDefinition) Name() string             { return d.name }
func (d *fakePreSubmitDefinition) Rules() *trackers.RuleSet { return d.rules }
func (d *fakePreSubmitDefinition) ValidationPolicy() trackers.ValidationPolicyBinding {
	return trackers.NoExtraValidationPolicy("fake/v1")
}
func (d *fakePreSubmitDefinition) ReleaseNamePolicy() trackers.ReleaseNamePolicyBinding {
	return trackers.StructuredReleaseNamePolicy("fake/name/v1", trackers.StructuredNamePolicy{})
}
func (d *fakePreSubmitDefinition) DefaultBaseURL() string { return "https://example.invalid" }
func (d *fakePreSubmitDefinition) UploadContentMode() trackers.UploadContentMode {
	return trackers.UploadContentModeNone
}
func (d *fakePreSubmitDefinition) Prepare(ctx context.Context, input trackers.PreparationInput) (trackers.TrackerPlan, *trackers.PreparationFailure) {
	if err := standalone.ValidatePreparation(ctx, input, trackers.ValidationPolicyBinding{}); err != nil {
		if prepFailure, ok := errors.AsType[*trackers.PreparationFailure](err); ok {
			return trackers.TrackerPlan{}, prepFailure
		}
		return trackers.TrackerPlan{}, trackers.NewPreparationFailure(d.name, "constructibility", err.Error(), err)
	}
	return trackers.NewUploadPlan(
		d.name,
		api.TrackerDryRunEntry{
			Tracker:  d.name,
			Status:   "ready",
			Endpoint: "https://example.invalid/upload",
		},
		func(context.Context) (api.UploadSummary, error) {
			if d.onSubmit != nil {
				d.onSubmit()
			}
			return api.UploadSummary{Uploaded: 1}, nil
		},
		nil,
	), nil
}

type recordingEffectReporter struct {
	mu               sync.Mutex
	alreadySucceeded map[string]bool
	completed        map[string]bool
}

func (r *recordingEffectReporter) Begin(_ context.Context, effect api.WorkflowExternalEffect) (api.WorkflowExternalEffectReceipt, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return api.WorkflowExternalEffectReceipt{
		EffectID:         "eff-" + effect.ScopeID,
		OperationID:      "op-1",
		AlreadySucceeded: r.alreadySucceeded[effect.ScopeID],
	}, nil
}

func (r *recordingEffectReporter) Complete(_ context.Context, receipt api.WorkflowExternalEffectReceipt, succeeded bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.completed == nil {
		r.completed = make(map[string]bool)
	}
	r.completed[receipt.EffectID] = succeeded
	return nil
}

func TestRetainedPlanRechecksSeasonEpisodeExpiryBeforeSubmission(t *testing.T) {
	t.Parallel()

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	beforeCutoff := finaleAired.Add(110 * time.Minute)
	afterCutoff := finaleAired.Add(125 * time.Minute)
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p.WEB-DL-GRP.mkv")

	var bluSubmits, tlSubmits atomic.Int32
	registry := trackers.NewRegistry()
	if err := registry.Register(&fakePreSubmitDefinition{
		name:     "BLU",
		rules:    &trackers.RuleSet{BlockPostFinaleEpisodes: true},
		onSubmit: func() { bluSubmits.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(&fakePreSubmitDefinition{
		name:     "TL",
		rules:    &trackers.RuleSet{},
		onSubmit: func() { tlSubmits.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{}
	cfg.MainSettings.DBPath = filepath.Join(t.TempDir(), "test.db")
	cfg.Trackers.Trackers = map[string]config.TrackerConfig{
		"BLU": {APIKey: "test-key"},
		"TL":  {APIKey: "test-key"},
	}
	svc := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, nil, registry)

	meta := api.UploadSubject{
		SourcePath: sourcePath,
		Identity:   api.ExternalIdentity{SourcePath: sourcePath, Category: api.CanonicalCategoryTV},
		SeasonInt:  1,
		EpisodeInt: 3,
		SeasonFinale: api.SeasonFinaleEvidence{
			Status:  api.MetadataEvidenceStatusComplete,
			Season:  1,
			Episode: 10,
			AirDate: "2026-05-19",
			AiredAt: finaleAired.Format(time.RFC3339),
			Source:  "tmdb+tvmaze",
		},
	}

	// Prepare before cutoff: both BLU and TL are ready with no waiver.
	currentNow := beforeCutoff
	ctx := api.WithEvaluationClock(t.Context(), func() time.Time { return currentNow })
	projections := []api.TrackerReleaseProjection{
		{
			TrackerID:   "BLU",
			DisplayName: "BLU",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
			DupeReady:   true,
		},
		{
			TrackerID:   "TL",
			DisplayName: "TL",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
			DupeReady:   true,
		},
	}
	plan, err := svc.PrepareRetainedUploadPlan(ctx, meta, projections, api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatalf("prepare retained plan before cutoff: %v", err)
	}

	// Advance clock past 2-hour cutoff before execution.
	currentNow = afterCutoff
	reporter := &recordingEffectReporter{}
	execCtx := api.WithWorkflowExternalEffectReporter(ctx, reporter)
	results, err := plan.Execute(execCtx)
	if err != nil {
		t.Fatalf("execute retained plan: %v", err)
	}
	if bluSubmits.Load() != 0 || tlSubmits.Load() != 1 {
		t.Fatalf("submits blu=%d tl=%d, want 0 and 1 (results=%+v)", bluSubmits.Load(), tlSubmits.Load(), results)
	}
	bluIdx := slices.IndexFunc(results, func(r trackers.RetainedTrackerResult) bool { return r.Tracker == "BLU" })
	if bluIdx < 0 || results[bluIdx].Failure == nil || results[bluIdx].Failure.Code != trackers.SubmissionFailureCodeRuleExpired ||
		results[bluIdx].SubmissionOutcome != submission.NotSent {
		t.Fatalf("expired BLU result = %+v", results)
	}
	if succeeded, ok := reporter.completed["eff-BLU"]; !ok || succeeded {
		t.Fatalf("BLU effect fence was not released as NotSent: %#v", reporter.completed)
	}

	// Stale authorization from an unrelated rule cannot waive newly-expired season_episode_ineligible.
	// With a real concurrent warning (like BHD's block_adult) approved during grace, expiry must
	// surface rule_expired with the cutoff message on both preparation and retained execution.
	var bhdSubmits atomic.Int32
	if err := registry.Register(&fakePreSubmitDefinition{
		name: "BHD",
		rules: &trackers.RuleSet{
			BlockAdult:              true,
			AdultMessage:            "adult content not allowed at BHD",
			BlockPostFinaleEpisodes: true,
		},
		onSubmit: func() { bhdSubmits.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	cfg.Trackers.Trackers["BHD"] = config.TrackerConfig{APIKey: "test-key"}
	svc = trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, nil, registry)

	adultMeta := meta
	adultMeta.EffectiveMetadata = api.EffectiveMetadata{
		Genres:           []string{"Adult"},
		GenresProvenance: api.FactProvenanceManual,
	}
	currentNow = beforeCutoff
	graceSubject := api.NewTrackerValidationSubject(adultMeta, "BHD")
	graceSubject.EvaluatedAt = beforeCutoff
	graceFailures, err := trackers.EvaluateTrackerValidationWithRegistry(ctx, registry, "BHD", graceSubject, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	adultFP, err := trackers.WaivableRuleFailureFingerprint("BHD", graceFailures)
	if err != nil || adultFP == "" {
		t.Fatalf("adultFP=%q err=%v", adultFP, err)
	}
	adultProjection := api.TrackerReleaseProjection{
		TrackerID:                    "BHD",
		DisplayName:                  "BHD",
		Readiness:                    api.ReadinessStatusReady,
		UploadReady:                  true,
		DupeReady:                    true,
		WaivableRuleFingerprint:      adultFP,
		RuleAuthorizationFingerprint: adultFP,
	}
	stalePlan, err := svc.PrepareRetainedUploadPlan(ctx, adultMeta, []api.TrackerReleaseProjection{adultProjection}, api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatalf("prepare stale-waiver plan: %v", err)
	}
	if preps := stalePlan.Preparations(); len(preps) != 1 || preps[0].Failure != nil {
		t.Fatalf("prepare before cutoff with approved adult warning = %+v, want ready", preps)
	}

	currentNow = afterCutoff
	// Path 1: preparation after cutoff must report rule_expired with the cutoff message, not block_adult.
	expiredPrepPlan, err := svc.PrepareRetainedUploadPlan(ctx, adultMeta, []api.TrackerReleaseProjection{adultProjection}, api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatalf("prepare expired-waiver plan: %v", err)
	}
	if preps := expiredPrepPlan.Preparations(); len(preps) != 1 || preps[0].Failure == nil ||
		preps[0].Failure.Code != trackers.SubmissionFailureCodeRuleExpired ||
		!strings.Contains(preps[0].Failure.Message, "2-hour window ended at") ||
		strings.Contains(preps[0].Failure.Message, "adult content") {
		t.Fatalf("preparation after cutoff = %+v, want rule_expired with cutoff reason", preps)
	}
	_ = expiredPrepPlan.Release()

	// Path 2: retained execution after cutoff must report rule_expired with the cutoff message, not block_adult.
	staleResults, err := stalePlan.Execute(execCtx)
	if err != nil {
		t.Fatalf("execute stale-waiver plan: %v", err)
	}
	if len(staleResults) != 1 || staleResults[0].Failure == nil ||
		staleResults[0].Failure.Code != trackers.SubmissionFailureCodeRuleExpired ||
		staleResults[0].SubmissionOutcome != submission.NotSent ||
		!strings.Contains(staleResults[0].Failure.Message, "2-hour window ended at") ||
		strings.Contains(staleResults[0].Failure.Message, "adult content") ||
		bhdSubmits.Load() != 0 {
		t.Fatalf("retained execution after cutoff = %+v bhdSubmits=%d, want rule_expired with cutoff reason", staleResults, bhdSubmits.Load())
	}

	// AlreadySucceeded replay after cutoff must preserve success and never re-submit or fail.
	currentNow = beforeCutoff
	replayPlan, err := svc.PrepareRetainedUploadPlan(ctx, meta, projections[:1], api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatalf("prepare replay plan: %v", err)
	}
	currentNow = afterCutoff
	replayReporter := &recordingEffectReporter{alreadySucceeded: map[string]bool{"BLU": true}}
	replayResults, err := replayPlan.Execute(api.WithWorkflowExternalEffectReporter(ctx, replayReporter))
	if err != nil {
		t.Fatalf("execute replay plan: %v", err)
	}
	if len(replayResults) != 1 || !replayResults[0].AlreadySucceeded || replayResults[0].Failure != nil || bluSubmits.Load() != 0 {
		t.Fatalf("already-succeeded replay = %+v bluSubmits=%d", replayResults, bluSubmits.Load())
	}

	// Explicit matching waiver allows BLU to submit after cutoff.
	afterSubject := api.NewTrackerValidationSubject(meta, "BLU")
	afterSubject.EvaluatedAt = afterCutoff
	afterFailures, err := trackers.EvaluateTrackerValidationWithRegistry(ctx, registry, "BLU", afterSubject, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	waiverFP, err := trackers.WaivableRuleFailureFingerprint("BLU", afterFailures)
	if err != nil || waiverFP == "" {
		t.Fatalf("waiverFP=%q err=%v", waiverFP, err)
	}
	waivedProjection := api.TrackerReleaseProjection{
		TrackerID:                    "BLU",
		DisplayName:                  "BLU",
		Readiness:                    api.ReadinessStatusReady,
		UploadReady:                  true,
		DupeReady:                    true,
		WaivableRuleFingerprint:      waiverFP,
		RuleAuthorizationFingerprint: waiverFP,
	}
	waivedPlan, err := svc.PrepareRetainedUploadPlan(ctx, meta, []api.TrackerReleaseProjection{waivedProjection}, api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatalf("prepare waived plan: %v", err)
	}
	waivedResults, err := waivedPlan.Execute(execCtx)
	if err != nil {
		t.Fatalf("execute waived plan: %v", err)
	}
	if len(waivedResults) != 1 || waivedResults[0].Failure != nil || bluSubmits.Load() != 1 {
		t.Fatalf("waived execution = %+v bluSubmits=%d", waivedResults, bluSubmits.Load())
	}

	// Debug mode rejects submission unconditionally even with a prepared plan.
	debugPlan, err := svc.PrepareRetainedUploadPlan(ctx, meta, []api.TrackerReleaseProjection{{
		TrackerID:       "BLU",
		DisplayName:     "BLU",
		Readiness:       api.ReadinessStatusBlocked,
		DiagnosticReady: true,
	}}, api.WorkflowExecutionModeDebug)
	if err != nil {
		t.Fatalf("prepare debug plan: %v", err)
	}
	if _, err := debugPlan.Execute(execCtx); err == nil {
		t.Fatal("expected debug retained plan execution to be rejected")
	}
	_ = debugPlan.Release()
}

func TestLSTRetainedPlanRequiresSeasonPackFromFinaleAirtime(t *testing.T) {
	t.Parallel()

	rules, ok := impl.MustNewRegistry().LookupRules("LST")
	if !ok {
		t.Fatal("missing LST rules")
	}
	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	sourcePath := filepath.Join(t.TempDir(), "Example.Show.S01E03.1080p.WEB-DL-GRP.mkv")
	multiEpisode := func(m *api.UploadSubject) { m.EpisodeCoverage.Episodes = []int{3, 4} }
	partialSeasonFolder := func(m *api.UploadSubject) {
		m.TVPack = true
		m.EpisodeInt = 0
		m.EpisodeCoverage = api.EpisodeCoverage{
			Status:   api.MetadataEvidenceStatusComplete,
			Part:     "Part.1",
			Episodes: []int{1, 2, 3, 4},
		}
	}
	wholeSeasonPack := func(m *api.UploadSubject) {
		m.TVPack = true
		m.EpisodeInt = 0
		m.EpisodeCoverage = api.EpisodeCoverage{
			Status:   api.MetadataEvidenceStatusComplete,
			Episodes: []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10},
		}
	}

	for _, tc := range []struct {
		name               string
		mutate             func(*api.UploadSubject)
		prepareAt, execute time.Duration
		approve            bool
		wantSubmits        int32
	}{
		{"unapproved before airtime", nil, -2 * time.Minute, -time.Minute, false, 1},
		{"unapproved crossing airtime", nil, -time.Minute, 0, false, 0},
		{"unapproved multi-episode crossing airtime", multiEpisode, -time.Minute, time.Minute, false, 0},
		{"unapproved partial season folder crossing airtime", partialSeasonFolder, -time.Minute, time.Minute, false, 0},
		{"approved partial season folder crossing two hours", partialSeasonFolder, time.Minute, 125 * time.Minute, true, 1},
		{"whole season pack crossing airtime", wholeSeasonPack, -time.Minute, time.Minute, false, 1},
		{"approved crossing two hours", nil, time.Minute, 125 * time.Minute, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var submits atomic.Int32
			registry := trackers.NewRegistry()
			if err := registry.Register(&fakePreSubmitDefinition{
				name:     "LST",
				rules:    &rules,
				onSubmit: func() { submits.Add(1) },
			}); err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{}
			cfg.MainSettings.DBPath = filepath.Join(t.TempDir(), "test.db")
			cfg.Trackers.Trackers = map[string]config.TrackerConfig{"LST": {APIKey: "test-key"}}
			svc := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, nil, registry)
			meta := api.UploadSubject{
				SourcePath:  sourcePath,
				Identity:    api.ExternalIdentity{SourcePath: sourcePath, Category: api.CanonicalCategoryTV},
				SeasonInt:   1,
				EpisodeInt:  3,
				Assessments: api.ReleaseAssessments{MediaInfoEncodeSettings: api.EncodeSettingsStatusPresent},
				SeasonFinale: api.SeasonFinaleEvidence{
					Status:  api.MetadataEvidenceStatusComplete,
					Season:  1,
					Episode: 10,
					AiredAt: finaleAired.Format(time.RFC3339),
				},
			}
			if tc.mutate != nil {
				tc.mutate(&meta)
			}
			now := finaleAired.Add(tc.prepareAt)
			ctx := api.WithEvaluationClock(t.Context(), func() time.Time { return now })
			projection := api.TrackerReleaseProjection{
				TrackerID:   "LST",
				DisplayName: "LST",
				Readiness:   api.ReadinessStatusReady,
				UploadReady: true,
				DupeReady:   true,
			}
			if tc.approve {
				subject := api.NewTrackerValidationSubject(meta, "LST")
				subject.EvaluatedAt = now
				failures, err := trackers.EvaluateTrackerValidationWithRegistry(ctx, registry, "LST", subject, api.NopLogger{})
				if err != nil {
					t.Fatal(err)
				}
				fingerprint, err := trackers.WaivableRuleFailureFingerprint("LST", failures)
				if err != nil || fingerprint == "" {
					t.Fatalf("fingerprint=%q err=%v", fingerprint, err)
				}
				projection.WaivableRuleFingerprint = fingerprint
				projection.RuleAuthorizationFingerprint = fingerprint
			}
			plan, err := svc.PrepareRetainedUploadPlan(ctx, meta, []api.TrackerReleaseProjection{projection}, api.WorkflowExecutionModeNormal)
			if err != nil {
				t.Fatal(err)
			}
			if preps := plan.Preparations(); len(preps) != 1 || preps[0].Failure != nil {
				t.Fatalf("preparation = %+v, want ready", preps)
			}
			now = finaleAired.Add(tc.execute)
			results, err := plan.Execute(api.WithWorkflowExternalEffectReporter(ctx, &recordingEffectReporter{}))
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || submits.Load() != tc.wantSubmits {
				t.Fatalf("submits=%d want=%d results=%+v", submits.Load(), tc.wantSubmits, results)
			}
			if tc.wantSubmits == 0 && (results[0].Failure == nil || results[0].Failure.Code != trackers.SubmissionFailureCodeRuleExpired) {
				t.Fatalf("result = %+v, want rule_expired", results[0])
			}
		})
	}
}
