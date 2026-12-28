// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dupe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	trackerspkg "github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

type bannedGroupDefinition struct{}

func (bannedGroupDefinition) Name() string { return "DP" }

func (bannedGroupDefinition) DefaultBaseURL() string { return "https://tracker.example.invalid" }

func (bannedGroupDefinition) UploadContentMode() trackerspkg.UploadContentMode {
	return trackerspkg.UploadContentModeNone
}

func (bannedGroupDefinition) BannedGroups() []string { return []string{"SUBSPLEASE"} }

func (bannedGroupDefinition) Prepare(
	context.Context,
	trackerspkg.PreparationInput,
) (trackerspkg.TrackerPlan, *trackerspkg.PreparationFailure) {
	return trackerspkg.TrackerPlan{}, nil
}

func testService(adapters map[string]Adapter) *Service {
	return &Service{
		cfg:                    adaptersConfig(adapters),
		logger:                 api.NopLogger{},
		adapters:               adapters,
		cancelWarningThreshold: time.Second,
	}
}

type recordingDupeLogger struct {
	debug []string
	info  []string
	trace []string
}

func (l *recordingDupeLogger) Tracef(format string, args ...any) {
	l.trace = append(l.trace, fmt.Sprintf(format, args...))
}

func (l *recordingDupeLogger) Debugf(format string, args ...any) {
	l.debug = append(l.debug, fmt.Sprintf(format, args...))
}

func (l *recordingDupeLogger) Infof(format string, args ...any) {
	l.info = append(l.info, fmt.Sprintf(format, args...))
}

func (*recordingDupeLogger) Warnf(string, ...any) {}

func (*recordingDupeLogger) Errorf(string, ...any) {}

func dupeLogContaining(entries []string, fragment string) string {
	for _, entry := range entries {
		if strings.Contains(entry, fragment) {
			return entry
		}
	}
	return ""
}

func TestProjectAdapterResultTraceLogsEveryCandidateEvaluation(t *testing.T) {
	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	candidateHDR := api.HDRFacts{
		Origin: api.HDREvidenceUnknown,
		Status: api.HDREvidenceMissing,
	}
	result, _ := service.projectAdapterResult("BHD", api.DuplicateSubject{
		HDRFacts: api.HDRFacts{
			Formats: []api.HDRFormat{api.HDRFormatHDR10},
			Origin:  api.HDREvidenceMediaInfo,
			Status:  api.HDREvidenceComplete,
		},
	}, ResolvedWithSearch([]api.DupeEntry{
		{
			ID:       "candidate-1",
			Name:     "Example.Release.2026.1080p.WEB-DL-GRP",
			Type:     "WEB-DL",
			Res:      "1080p",
			HDR:      candidateHDR,
			Provider: "EXAMPLE",
		},
		{
			ID:   "candidate-2",
			Name: "Example.Release.2026.1080p.WEB-DL-OTHER",
			Type: "WEB-DL",
			Res:  "1080p",
			HDR:  candidateHDR,
		},
	}, nil, SearchEvidence{
		Complete:  true,
		WorkScope: WorkScopeProviderID,
		Pages:     1,
	}), time.Now().UTC())

	if len(result.Evaluations) != 2 {
		t.Fatalf("candidate evaluations = %d, want 2", len(result.Evaluations))
	}
	var candidateLogs []string
	for _, entry := range logger.trace {
		if strings.Contains(entry, "dupechecking: candidate ") {
			candidateLogs = append(candidateLogs, entry)
		}
	}
	if len(candidateLogs) != 2 {
		t.Fatalf("candidate debug logs = %d, want 2", len(candidateLogs))
	}
	if !strings.Contains(candidateLogs[0], `tracker=BHD candidate_id="candidate-1" relation=same_slot`) ||
		!strings.Contains(candidateLogs[0], `winning_rule=`+GeneralPolicyID+`/same_slot`) ||
		!strings.Contains(candidateLogs[0], `kind=web_dl class=web source_family=web`) ||
		!strings.Contains(candidateLogs[0], `name="Example.Release.2026.1080p.WEB-DL-GRP"`) ||
		!strings.Contains(candidateLogs[0], `facts="WEB-DL · EXAMPLE · 1080p"`) ||
		!strings.Contains(candidateLogs[0], `hdr_status=missing`) ||
		!strings.Contains(candidateLogs[0], `hdr="unknown" hdr_origin=unknown`) ||
		!strings.Contains(candidateLogs[0], `reasons="same_tracker_slot — Candidate occupies the same tracker slot and requires review."`) {
		t.Fatalf("first candidate debug log missing evaluation evidence: %q", candidateLogs[0])
	}
	if !strings.Contains(candidateLogs[1], `candidate_id="candidate-2"`) ||
		!strings.Contains(candidateLogs[1], `name="Example.Release.2026.1080p.WEB-DL-OTHER"`) {
		t.Fatalf("second candidate debug log missing candidate identity: %q", candidateLogs[1])
	}
	if len(logger.debug) != 0 {
		t.Fatalf("candidate evaluations unexpectedly logged at debug: %#v", logger.debug)
	}
}

func TestProjectAdapterResultIncompleteEmptySearchIsNotCandidateEvidence(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	result, entry := service.projectAdapterResult(
		"AR",
		api.DuplicateSubject{},
		ResolvedWithSearch(nil, nil, SearchEvidence{
			Complete: false,
			Pages:    1,
			Warnings: []string{"adapter search completeness is not evidenced"},
		}),
		time.Now().UTC(),
	)
	if result.HasDupes {
		t.Fatalf("incomplete empty search reported dupes: %#v", result)
	}
	if entry.verdict != VerdictBlocked || entry.match.MatchedReason != "incomplete_search" {
		t.Fatalf("incomplete empty assessment = %#v", entry)
	}
	if got := dupeProgressMessage(result); got != "search incomplete; review required" {
		t.Fatalf("incomplete search progress = %q", got)
	}
	outcomeLog := dupeLogContaining(logger.trace, "state=completed")
	if len(logger.info) != 0 ||
		!strings.Contains(outcomeLog, "received=0 evaluated=0 wrong_work=0 exhaustive=false effective_complete=false "+
			"candidate_action=false review_required=true") {
		t.Fatalf("incomplete search logs: debug=%#v info=%#v", logger.trace, logger.info)
	}
}

func TestProjectAdapterResultExactDuplicateDominatesReview(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	result, _ := service.projectAdapterResult(
		"EXAMPLE",
		api.DuplicateSubject{ReleaseName: "Example.Release.2026.1080p.WEB-DL-GRP"},
		ResolvedWithSearch([]api.DupeEntry{
			{ID: "2", Name: "Example.Release.2026.1080p.WEB-DL-OTHER"},
			{ID: "1", Name: "Example.Release.2026.1080p.WEB-DL-GRP"},
		}, nil, SearchEvidence{
			Complete:  true,
			WorkScope: WorkScopeProviderID,
			Pages:     1,
		}),
		time.Now().UTC(),
	)
	if !result.HasDupes || result.Evaluations[0].Relation != api.DupeRelationExactDuplicate {
		t.Fatalf("exact duplicate result = %#v", result)
	}
	if got := dupeProgressMessage(result); got != "duplicate found; upload blocked" {
		t.Fatalf("exact duplicate progress = %q", got)
	}
	outcomeLog := dupeLogContaining(logger.trace, "state=completed")
	if len(logger.info) != 0 || !strings.Contains(outcomeLog, "candidate_action=true review_required=false") {
		t.Fatalf("exact duplicate outcome logs: debug=%#v info=%#v", logger.trace, logger.info)
	}
}

func TestProjectAdapterResultEmptySearchNeedsAuthoritativeWorkScope(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name         string
		workScope    WorkScope
		wantComplete bool
		wantVerdict  Verdict
		wantReason   string
	}{
		{
			name:         "provider",
			workScope:    WorkScopeProviderID,
			wantComplete: true,
			wantVerdict:  VerdictClear,
		},
		{
			name:        "title",
			workScope:   WorkScopeTitle,
			wantVerdict: VerdictBlocked,
			wantReason:  "incomplete_search",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, entry := testService(nil).projectAdapterResult(
				"EXAMPLE",
				api.DuplicateSubject{},
				ResolvedWithSearch(nil, nil, SearchEvidence{
					Complete:  true,
					WorkScope: test.workScope,
					Pages:     1,
				}),
				time.Now().UTC(),
			)
			if result.Search.Complete != test.wantComplete || entry.verdict != test.wantVerdict || entry.match.MatchedReason != test.wantReason {
				t.Fatalf("empty search result=%#v entry=%#v", result, entry)
			}
		})
	}
}

func TestCheckTrackerLogsLocalClientOutcome(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	result, entry, canceled := service.checkTracker(
		context.Background(),
		api.DuplicateSubject{
			ReleaseName:     "Example.Release.2026.1080p.WEB-DL-GRP",
			MatchedTrackers: []string{"HDB"},
		},
		"HDB",
		CheckOptions{},
	)
	service.logCheckOutcome(result, entry)
	localClientLog := dupeLogContaining(logger.debug, "source=local_client")
	if canceled || !result.HasDupes || localClientLog == "" || len(logger.info) != 0 {
		t.Fatalf("local-client result=%#v canceled=%t debug=%#v info=%#v", result, canceled, logger.trace, logger.info)
	}
	if !strings.Contains(
		localClientLog,
		"tracker=HDB state=completed source=local_client candidates=1 complete=true candidate_action=true decision=blocked code=none",
	) {
		t.Fatalf("local-client log = %q", localClientLog)
	}
}

func TestCheckTrackerLogsRemoteLifecycleAtTrace(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(map[string]Adapter{
		"EXAMPLE": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			return ResolvedWithSearch(nil, nil, SearchEvidence{
				Complete:  true,
				WorkScope: WorkScopeProviderID,
			})
		}),
	})
	service.logger = logger
	result, _, canceled := service.checkTracker(t.Context(), api.DuplicateSubject{}, "EXAMPLE", CheckOptions{})

	if canceled || result.Status != "completed" || len(logger.info) != 0 ||
		dupeLogContaining(logger.trace, "tracker=EXAMPLE state=start") == "" ||
		dupeLogContaining(logger.trace, "tracker=EXAMPLE state=completed work_scope=provider_id") == "" {
		t.Fatalf("remote search result=%#v canceled=%t debug=%#v info=%#v", result, canceled, logger.trace, logger.info)
	}
}

func TestCandidateLogIncludesOnlyDecisiveDeduplicatedEvidence(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	service.logCandidateEvaluation("OTW", CandidateEvaluation{
		Candidate:   TrackerCandidate{ID: "candidate-1", Name: "Example.Release.2026.1080p.WEB-DL-GRP"},
		Relation:    api.DupeRelationCoexists,
		WinningRule: GeneralPolicyID + "/media_class",
		Findings: []RuleFinding{
			{
				RuleID:      GeneralPolicyID + "/media_class",
				Status:      RuleFindingMatched,
				Compared:    []string{"media_class", "resolution", "media_class"},
				Priority:    findingPriorityGeneral,
				Specificity: 1,
			},
			{
				RuleID:   "otw/duplicate/v2/slot",
				Status:   RuleFindingDisproved,
				Compared: []string{"pack=equal", "pack=equal"},
				Missing:  []string{"target_season", "target_season"},
				Priority: findingPriorityTrackerMatched,
			},
			{
				RuleID:   "policy_evidence_unavailable",
				Status:   RuleFindingMatched,
				Priority: findingPriorityFallback,
			},
		},
	})
	if len(logger.trace) != 1 {
		t.Fatalf("candidate logs = %#v", logger.trace)
	}
	logLine := logger.trace[0]
	for _, value := range []string{
		`compared="media_class | resolution"`,
		`missing=""`,
		`matched="` + GeneralPolicyID + `/media_class"`,
	} {
		if !strings.Contains(logLine, value) {
			t.Fatalf("candidate log missing %q: %q", value, logLine)
		}
	}
	for _, value := range []string{"pack=equal", "target_season", "policy_evidence_unavailable"} {
		if strings.Contains(logLine, value) {
			t.Fatalf("candidate log includes non-decisive %q: %q", value, logLine)
		}
	}
}

func TestSetFindingLogIncludesBoundedOccupancyEvidence(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	service.logSetFinding("PTP", SetFinding{
		RuleID:                           "ptp/duplicate/v2/1080p_x264_capacity",
		Status:                           RuleFindingMatched,
		Relation:                         api.DupeRelationCoexists,
		ReasonCode:                       "set_capacity_available",
		ExistingOccupancy:                1,
		Capacity:                         2,
		MinimumSizeSeparationPercent:     20,
		ObservedMinimumSeparationPercent: 20,
		SeparationKnown:                  true,
		CandidateIDs:                     []string{"candidate-1"},
		FactSummaries: []string{
			"candidate[id=candidate-1,size=80,kind=disc_encode,resolution=1080p,codec=h264,hdr=sdr,edition=]",
		},
	})
	if len(logger.trace) != 1 {
		t.Fatalf("set logs = %#v", logger.trace)
	}
	for _, value := range []string{
		"relation=coexists",
		"occupancy=1 capacity=2",
		"minimum_size_separation=20.00 observed_size_separation=20.00",
		`candidates="candidate-1"`,
		"kind=disc_encode",
	} {
		if !strings.Contains(logger.trace[0], value) {
			t.Fatalf("set log missing %q: %q", value, logger.trace[0])
		}
	}
}

func TestCandidateLogIncludesStructuredComparisonOperands(t *testing.T) {
	t.Parallel()

	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	service.logCandidateEvaluation("SP", CandidateEvaluation{
		Candidate: TrackerCandidate{
			ID:            "candidate-1",
			Name:          "Example.Show.S01E12.1080p.WEB-DL-GRP",
			Type:          "WEB-DL",
			CanonicalType: "WEBDL",
			Resolution:    "1080p",
		},
		Facts: normalizedFacts{
			Type: Fact{
				Value:        "WEBDL",
				Status:       FactComplete,
				Origin:       FactOriginTrackerAPI,
				SourceFields: []string{"canonicalType"},
			},
			Resolution: completeFact("1080p", FactOriginTrackerAPI, "resolution"),
			MediaKind:  mediaKindWEBDL,
			MediaClass: mediaClassWEB,
			HDR: api.HDRFacts{
				Origin: api.HDREvidenceUnknown,
				Status: api.HDREvidenceMissing,
			},
		},
		Relation:    api.DupeRelationInsufficientEvidence,
		WinningRule: "sp/duplicate/v2/slot",
		Findings: []RuleFinding{{
			RuleID:      "sp/duplicate/v2/slot",
			Status:      RuleFindingIndeterminate,
			Missing:     []string{"candidate_hdr"},
			Priority:    findingPrioritySlotMissing,
			Specificity: 3,
			comparisons: []factComparison{{
				Dimension: trackerspkg.DupeDimensionType,
				Target: Fact{
					Value:  "WEBDL",
					Status: FactComplete,
					Origin: FactOriginTargetMedia,
				},
				Candidate: Fact{
					Value:  "WEBDL",
					Status: FactComplete,
					Origin: FactOriginTrackerAPI,
				},
				Result: DimensionEqual,
			}},
		}},
	})

	if len(logger.trace) != 1 {
		t.Fatalf("candidate logs = %#v", logger.trace)
	}
	logLine := logger.trace[0]
	for _, value := range []string{
		`raw_type="WEB-DL" comparison_type="WEBDL"`,
		`compared="type[target={WEBDL},target_status=complete,target_origin=target_media,candidate={WEBDL},candidate_status=complete,candidate_origin=tracker_api,result=equal]"`,
	} {
		if !strings.Contains(logLine, value) {
			t.Fatalf("candidate log missing %q: %q", value, logLine)
		}
	}
}

func TestCandidateLogShowsDifferentTargetAndCandidateOperands(t *testing.T) {
	t.Parallel()

	result := Evaluate(
		api.TrackerDuplicateTarget{
			Source:      "BluRay",
			Resolution:  "1080p",
			VideoEncode: "x264",
			Group:       "GRP",
		},
		[]TrackerCandidate{NormalizeCandidate(api.DupeEntry{
			Name: "Example.Release.2026.1080p.WEB-DL.H.264-GRP",
		}, "AR")},
		trackerspkg.DupePolicy{
			ID:         "ar/duplicate/v2",
			EvidenceID: "ar-uploading-guidelines",
			SlotDimensions: []trackerspkg.DupeDimension{
				trackerspkg.DupeDimensionSource,
				trackerspkg.DupeDimensionResolution,
				trackerspkg.DupeDimensionCodec,
				trackerspkg.DupeDimensionGroup,
			},
		},
		SearchEvidence{Complete: true},
	).Candidates[0]
	logger := &recordingDupeLogger{}
	service := testService(nil)
	service.logger = logger
	service.logCandidateEvaluation("AR", result)
	if len(logger.trace) != 1 || !strings.Contains(
		logger.trace[0],
		"source[target={bluray},target_status=complete,target_origin=target_media,candidate={web},candidate_status=partial,"+
			"candidate_origin=tracker_title,result=different]",
	) {
		t.Fatalf("different comparison operands missing: %#v", logger.trace)
	}
}

func TestCheckWithAssessmentSearchesDebugBannedGroupWithoutWaiver(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"name":"GRP"}]}`))
	}))
	defer server.Close()
	registry := trackerspkg.NewRegistry()
	if err := registry.RegisterDescriptor(trackerspkg.Descriptor{
		Name:         "DP",
		Definition:   bannedGroupDefinition{},
		BannedPolicy: &trackerspkg.BannedGroupPolicy{DefaultEndpoint: server.URL},
	}); err != nil {
		t.Fatalf("register banned-group definition: %v", err)
	}
	tempDir := t.TempDir()
	var adapterCalled atomic.Bool
	service := testService(map[string]Adapter{
		"DP": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			adapterCalled.Store(true)
			return Resolved(nil, nil)
		}),
	})
	service.banned = trackerspkg.NewBannedGroupCheckerWithRegistry(filepath.Join(tempDir, "upbrr.db"), registry)
	var (
		progressMu sync.Mutex
		progress   []api.DupeProgressUpdate
	)
	ctx := api.WithDupeProgressReporter(context.Background(), func(update api.DupeProgressUpdate) {
		progressMu.Lock()
		progress = append(progress, update)
		progressMu.Unlock()
	})
	summary, assessment, err := service.CheckWithAssessment(ctx, api.DuplicateSubject{
		SourcePath: filepath.Join(tempDir, "Example.Release.2026.1080p-GRP.mkv"),
		Tag:        "GRP",
	}, []string{"DP"}, CheckOptions{Diagnostic: true})
	if err != nil {
		t.Fatalf("check bypassed banned group: %v", err)
	}
	if !adapterCalled.Load() {
		t.Fatal("diagnostic banned-group check skipped duplicate adapter")
	}
	if len(summary.Results) != 1 || summary.Results[0].Status != "completed" || summary.Results[0].SkipCode != "" {
		t.Fatalf("diagnostic duplicate result = %#v", summary.Results)
	}
	if !slices.Contains(summary.Results[0].Notes, "Diagnostic policy: group grp is banned on DP") {
		t.Fatalf("diagnostic search lost banned-group outcome: %+v", summary.Results[0])
	}
	decision, ok := assessment.Decision("DP")
	if !ok || decision.Verdict == VerdictWaived || decision.Authorization == AuthorizationWaiver {
		t.Fatalf("diagnostic search fabricated a waiver = %#v found=%t", decision, ok)
	}
	progressMu.Lock()
	if len(progress) == 0 || progress[len(progress)-1].Status != "completed" {
		t.Fatalf("diagnostic duplicate progress = %#v", progress)
	}
	progressMu.Unlock()
	if requests.Load() != 1 {
		t.Fatalf("diagnostic refresh requests = %d, want 1", requests.Load())
	}
	for _, diagnostic := range []bool{true, false} {
		adapterCalled.Store(false)
		result, _, canceled := service.checkTracker(context.Background(), api.DuplicateSubject{Tag: "GRP"}, "DP", CheckOptions{Diagnostic: diagnostic})
		if canceled || adapterCalled.Load() != diagnostic {
			t.Fatalf("diagnostic=%t adapterCalled=%t canceled=%t", diagnostic, adapterCalled.Load(), canceled)
		}
		if !diagnostic && result.SkipCode != NotRunBannedGroup {
			t.Fatalf("normal banned outcome = %#v", result)
		}
	}
	if requests.Load() != 1 {
		t.Fatalf("fresh banned-group cache was not reused: requests=%d", requests.Load())
	}
	adapterCalled.Store(false)
	result, entry, canceled := service.checkTracker(context.Background(), api.DuplicateSubject{
		Tag:             "GRP",
		MatchedTrackers: []string{"DP"},
	}, "DP", CheckOptions{Diagnostic: true})
	if canceled || adapterCalled.Load() || !result.HasDupes || entry.verdict != VerdictBlocked {
		t.Fatalf("diagnostic local-client gate = %#v, adapterCalled=%t", result, adapterCalled.Load())
	}
	brokenCache := t.TempDir()
	service.banned = trackerspkg.NewBannedGroupCheckerWithRegistry(filepath.Join(brokenCache, "upbrr.db"), registry)
	if err := os.WriteFile(filepath.Join(brokenCache, "cache", "banned"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	adapterCalled.Store(false)
	result, _, canceled = service.checkTracker(context.Background(), api.DuplicateSubject{Tag: "GRP"}, "DP", CheckOptions{Diagnostic: true})
	if canceled || !adapterCalled.Load() || result.Status != "completed" || !slices.ContainsFunc(result.Notes, func(note string) bool {
		return strings.HasPrefix(note, "Diagnostic policy: banned group check failed:")
	}) {
		t.Fatalf("diagnostic refresh failure lost or search blocked: %+v", result)
	}
}

func adaptersConfig(adapters map[string]Adapter) config.Config {
	trackers := make(map[string]config.TrackerConfig, len(adapters))
	for name := range adapters {
		trackers[name] = config.TrackerConfig{}
	}
	return config.Config{Trackers: config.TrackersConfig{Trackers: trackers}}
}

func TestAdapterResultDefensiveCopies(t *testing.T) {
	entries := []api.DupeEntry{{
		Name:        "Example.Release.2026.1080p-GRP",
		Files:       []string{"one.mkv"},
		ProviderIDs: []api.TrackerProviderID{{Provider: "tvdb", Value: "1234567"}},
	}}
	notes := []string{"display only"}
	result := Resolved(entries, notes)
	entries[0].Name = "mutated"
	entries[0].Files[0] = "mutated"
	entries[0].ProviderIDs[0].Value = "mutated"
	notes[0] = "mutated"

	gotEntries := result.Entries()
	gotNotes := result.Notes()
	if gotEntries[0].Name != "Example.Release.2026.1080p-GRP" || gotEntries[0].Files[0] != "one.mkv" ||
		gotEntries[0].ProviderIDs[0].Value != "1234567" || gotNotes[0] != "display only" {
		t.Fatalf("result changed through caller mutation: %#v %#v", gotEntries, gotNotes)
	}
	gotEntries[0].Files[0] = "again"
	gotEntries[0].ProviderIDs[0].Value = "again"
	if result.Entries()[0].Files[0] != "one.mkv" || result.Entries()[0].ProviderIDs[0].Value != "1234567" {
		t.Fatal("result accessor exposed mutable state")
	}
}

func TestCheckProjectionSetUsesExactCriteriaAndRetainsBlockedClientMatch(t *testing.T) {
	t.Parallel()

	var received api.DuplicateSubject
	var blockedAdapterCalls atomic.Int32
	service := testService(map[string]Adapter{
		"A": AdapterFunc(func(_ context.Context, subject api.DuplicateSubject) AdapterResult {
			received = subject
			return Resolved(nil, nil)
		}),
		"B": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			blockedAdapterCalls.Add(1)
			return Resolved(nil, nil)
		}),
	})
	projectionFingerprint := mustDupeFingerprint(t, "projection")
	criteriaFingerprint := mustDupeFingerprint(t, "criteria")
	inputFingerprint := mustDupeFingerprint(t, "input")
	catalogFingerprint := mustDupeFingerprint(t, "catalog")
	configFingerprint := mustDupeFingerprint(t, "config")
	policyFingerprint := mustDupeFingerprint(t, "policy")
	now := time.Date(2026, time.July, 20, 12, 0, 0, 0, time.UTC)
	projectionSet := api.TrackerReleaseProjectionSet{
		ID:         "projection-set-1",
		WorkflowID: "workflow-1",
		Revision:   1,
		Release: api.ReleaseSnapshotRef{
			ID:       "release-1",
			Revision: 1,
		},
		ReleaseRef: api.ReleaseRef{
			SourcePath: "C:\\releases\\Example.Release.2026.1080p-GRP",
			Generation: 1,
		},
		Catalog: api.TrackerCatalogSnapshotRef{
			ID:       "catalog-1",
			Revision: 1,
		},
		Runtime: api.TrackerRuntimeSnapshotRef{
			ID:       "runtime-1",
			Revision: 1,
		},
		Selection: api.TrackerSelectionRef{
			ID:       "selection-1",
			Revision: 1,
		},
		InputFingerprint:  inputFingerprint,
		PolicyFingerprint: policyFingerprint,
		Projections: []api.TrackerReleaseProjection{{
			TrackerID:            "A",
			DisplayName:          "Tracker A",
			CanonicalReleaseName: "Example.Release.2026.1080p-GRP",
			UploadReleaseName:    "Example.Release.2026.TrackerA-GRP",
			AdditionalNames: []api.TrackerReleaseName{{
				Role:  api.TrackerReleaseNameRoleSearch,
				Value: "Example Release 2026",
			}},
			DuplicateCriteria: api.TrackerDuplicateCriteria{
				Name:   "Example Release 2026",
				Season: 2,
			},
			InputFingerprint:     inputFingerprint,
			CatalogFingerprint:   catalogFingerprint,
			ConfigFingerprint:    configFingerprint,
			ProjectorFingerprint: projectionFingerprint,
			CriteriaFingerprint:  criteriaFingerprint,
			Readiness:            api.ReadinessStatusReady,
			DupeReady:            true,
			UploadReady:          true,
		}},
		Status:    api.StageStatusReady,
		CreatedAt: now,
	}
	blockedProjection := projectionSet.Projections[0]
	blockedProjection.TrackerID = "B"
	blockedProjection.DisplayName = "Tracker B"
	blockedProjection.CanonicalReleaseName = "Example.Release.2026.BLOCKED-GRP"
	blockedProjection.UploadReleaseName = ""
	blockedProjection.DuplicateCriteria = api.TrackerDuplicateCriteria{}
	blockedProjection.ProjectorFingerprint = mustDupeFingerprint(t, "blocked-projection")
	blockedProjection.CriteriaFingerprint = mustDupeFingerprint(t, "blocked-criteria")
	blockedProjection.Readiness = api.ReadinessStatusIneligible
	blockedProjection.DupeReady = false
	blockedProjection.UploadReady = false
	blockedProjection.PolicyDecisions = []api.TrackerPolicyDecision{{
		Code:        "unsupported_source",
		Decision:    "ineligible",
		Blocking:    true,
		Disposition: api.RuleDispositionStrict,
	}}
	projectionSet.Projections = append(projectionSet.Projections, blockedProjection)
	summary, _, err := service.CheckProjectionSet(context.Background(), api.DuplicateSubject{
		SourcePath:      projectionSet.ReleaseRef.SourcePath,
		ReleaseName:     projectionSet.Projections[0].CanonicalReleaseName,
		MatchedTrackers: []string{" b "},
	}, projectionSet, api.ProjectionDupeCheckOptions{})
	if err != nil {
		t.Fatalf("check projection set: %v", err)
	}
	if received.Projection == nil || received.ReleaseName != "Example Release 2026" || received.SeasonInt != 2 {
		t.Fatalf("adapter subject = %#v", received)
	}
	if len(summary.Results) != 2 {
		t.Fatalf("duplicate results = %#v", summary.Results)
	}
	result := summary.Results[0]
	if result.CanonicalReleaseName != projectionSet.Projections[0].CanonicalReleaseName ||
		result.UploadReleaseName != projectionSet.Projections[0].UploadReleaseName ||
		result.ProjectionFingerprint != projectionFingerprint || result.CriteriaFingerprint != criteriaFingerprint ||
		result.ProjectionStatus != api.ReadinessStatusReady {
		t.Fatalf("projected duplicate result = %#v", result)
	}
	clientResult := summary.Results[1]
	if blockedAdapterCalls.Load() != 0 || clientResult.Tracker != "B" || !clientResult.HasDupes ||
		len(clientResult.Evaluations) != 1 || clientResult.Evaluations[0].Name != blockedProjection.CanonicalReleaseName ||
		len(clientResult.Evaluations[0].Reasons) != 1 || clientResult.Evaluations[0].Reasons[0].Code != "in_client" ||
		clientResult.Search.Scope != "local_client" {
		t.Fatalf("blocked local-client result = %#v adapter_calls=%d", clientResult, blockedAdapterCalls.Load())
	}
	projectionSet.Projections = projectionSet.Projections[:1]
	projectionSet.Status = api.StageStatusBlocked
	projectionSet.Failures = []api.WorkflowFailure{{TrackerID: "A", Failure: api.OperationFailure{
		Code:      api.OperationFailureNoEligibleTrackers,
		Operation: api.OperationKindDuplicateCheck,
		Message:   "policy restriction",
	}}}
	projectionSet.Projections[0].Readiness = api.ReadinessStatusIneligible
	projectionSet.Projections[0].DupeReady = false
	projectionSet.Projections[0].UploadReady = false
	projectionSet.Projections[0].DiagnosticReady = true
	for _, diagnostic := range []bool{false, true} {
		received = api.DuplicateSubject{}
		_, _, err := service.CheckProjectionSet(t.Context(), api.DuplicateSubject{SourcePath: projectionSet.ReleaseRef.SourcePath}, projectionSet, api.ProjectionDupeCheckOptions{Diagnostic: diagnostic})
		if err != nil || (received.Projection != nil) != diagnostic {
			t.Fatalf("diagnostic=%t adapter subject=%+v err=%v", diagnostic, received, err)
		}
		if diagnostic && (received.ReleaseName != "Example Release 2026" || received.Projection.DupeReady) {
			t.Fatalf("diagnostic search changed criteria or granted readiness: %+v", received)
		}
	}
}

func mustDupeFingerprint(t *testing.T, value string) api.WorkflowFingerprint {
	t.Helper()
	fingerprint, err := api.CanonicalWorkflowFingerprint(value)
	if err != nil {
		t.Fatalf("fingerprint %q: %v", value, err)
	}
	return fingerprint
}

func TestCheckReturnsResolvedOrderAndActualCompletionProgress(t *testing.T) {
	startedA := make(chan struct{})
	startedB := make(chan struct{})
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	service := testService(map[string]Adapter{
		"A": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			close(startedA)
			<-releaseA
			return Resolved(nil, nil)
		}),
		"B": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			close(startedB)
			<-releaseB
			return Resolved(nil, nil)
		}),
	})

	var mu sync.Mutex
	completed := make([]string, 0, 2)
	completedB := make(chan struct{})
	ctx := api.WithDupeProgressReporter(context.Background(), func(update api.DupeProgressUpdate) {
		if update.Status == "completed" {
			mu.Lock()
			completed = append(completed, update.Tracker)
			mu.Unlock()
			if update.Tracker == "B" {
				close(completedB)
			}
		}
	})
	done := make(chan api.DupeCheckSummary, 1)
	go func() {
		summary, _ := service.Check(ctx, api.DuplicateSubject{SourcePath: "C:/media/example.mkv"}, []string{"A", "B"})
		done <- summary
	}()
	waitForSignal := func(label string, signal <-chan struct{}) {
		t.Helper()
		select {
		case <-signal:
		case <-time.After(10 * time.Second):
			t.Fatalf("timeout waiting for %s", label)
		}
	}
	waitForSignal("adapter A to start", startedA)
	waitForSignal("adapter B to start", startedB)
	close(releaseB)
	waitForSignal("adapter B completion progress", completedB)
	close(releaseA)
	var summary api.DupeCheckSummary
	select {
	case summary = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for duplicate check summary")
	}
	if len(summary.Results) != 2 || summary.Results[0].Tracker != "A" || summary.Results[1].Tracker != "B" {
		t.Fatalf("resolved order not preserved: %#v", summary.Results)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(completed) != 2 || completed[0] != "B" || completed[1] != "A" {
		t.Fatalf("completion progress not actual order: %v", completed)
	}
}

func TestCheckLimitsConcurrencyToFour(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var active atomic.Int32
		var maximum atomic.Int32
		release := make(chan struct{})
		releaseAdapters := sync.OnceFunc(func() { close(release) })
		defer releaseAdapters()
		adapters := make(map[string]Adapter)
		for _, name := range []string{"A", "B", "C", "D", "E", "F"} {
			adapters[name] = AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
				current := active.Add(1)
				for {
					previous := maximum.Load()
					if current <= previous || maximum.CompareAndSwap(previous, current) {
						break
					}
				}
				<-release
				active.Add(-1)
				return Resolved(nil, nil)
			})
		}
		done := make(chan struct{})
		go func() {
			_, _ = testService(adapters).Check(context.Background(), api.DuplicateSubject{SourcePath: "C:/media/example.mkv"}, []string{"A", "B", "C", "D", "E", "F"})
			close(done)
		}()
		synctest.Wait()
		if maximum.Load() != maxDupeWorkers {
			t.Fatalf("started concurrency = %d, want %d", maximum.Load(), maxDupeWorkers)
		}
		releaseAdapters()
		<-done
	})
}

func TestLiveTestChecksEverySelectedTrackerSerially(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var active, maximum atomic.Int32
		names := []string{"A", "B", "C", "D", "E", "F"}
		adapters := make(map[string]Adapter)
		for _, name := range names {
			adapters[name] = AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
				current := active.Add(1)
				for {
					previous := maximum.Load()
					if current <= previous || maximum.CompareAndSwap(previous, current) {
						break
					}
				}
				time.Sleep(5 * time.Millisecond)
				active.Add(-1)
				return Resolved(nil, nil)
			})
		}
		policy, err := api.NewLiveTestPolicy("serial-run", filepath.Join(t.TempDir(), "images.jsonl"), 0)
		if err != nil {
			t.Fatal(err)
		}
		cfg := adaptersConfig(adapters)
		cfg.MainSettings.DBPath = filepath.Join(t.TempDir(), "upbrr.db")
		service := NewServiceWithRegistry(cfg, api.NopLogger{}, &trackerspkg.Registry{}, policy)
		service.adapters = adapters
		summary, err := service.Check(t.Context(), api.DuplicateSubject{SourcePath: filepath.Join(t.TempDir(), "Synthetic.Release.2026-GRP.mkv")}, names)
		if err != nil {
			t.Fatal(err)
		}
		if maximum.Load() != 1 || len(summary.Results) != len(names) {
			t.Fatalf("live-test concurrency=%d results=%d", maximum.Load(), len(summary.Results))
		}
		for _, name := range names {
			if !slices.ContainsFunc(summary.Results, func(result api.DupeCheckResult) bool { return result.Tracker == name }) {
				t.Errorf("missing live-test result for tracker %q", name)
			}
		}
	})
}

func TestCheckCancellationWaitsForStartedAdapterAndReturnsCompletedEvidence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		completed := make(chan struct{})
		release := make(chan struct{})
		releaseAdapters := sync.OnceFunc(func() { close(release) })
		defer releaseAdapters()
		service := testService(map[string]Adapter{
			"A": AdapterFunc(func(ctx context.Context, _ api.DuplicateSubject) AdapterResult {
				close(started)
				<-ctx.Done()
				<-release
				return Failed(FailureRequest, "canceled", ctx.Err())
			}),
			"B": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
				close(completed)
				return Resolved(nil, nil)
			}),
		})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct {
			summary api.DupeCheckSummary
			err     error
		}, 1)
		go func() {
			summary, err := service.Check(ctx, api.DuplicateSubject{SourcePath: "C:/media/example.mkv"}, []string{"B", "A"})
			done <- struct {
				summary api.DupeCheckSummary
				err     error
			}{summary: summary, err: err}
		}()
		<-started
		<-completed
		cancel()
		synctest.Sleep(2 * service.cancelWarningThreshold)
		select {
		case <-done:
			t.Fatal("cancellation detached a started adapter")
		default:
		}
		releaseAdapters()
		got := <-done
		if !errors.Is(got.err, context.Canceled) {
			t.Fatalf("error = %v", got.err)
		}
		if len(got.summary.Results) != 1 || got.summary.Results[0].Tracker != "B" {
			t.Fatalf("completed evidence lost: %#v", got.summary.Results)
		}
	})
}

func TestPublicProjectionBlanksPrivateDownloadsAndSanitizesURLQueries(t *testing.T) {
	service := testService(map[string]Adapter{
		"A": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult {
			return Resolved([]api.DupeEntry{{
				Name:        "Example.Release.2026.1080p-GRP",
				Link:        "https://user@tracker.example/torrents.php?id=44&torrentid=55&token=secret#private",
				Download:    "https://tracker.example/download/1?passkey=secret",
				Attributes:  map[string]string{"authkey": "secret"},
				BDInfo:      "private tracker payload",
				Description: "private description",
			}}, nil)
		}),
	})
	summary, err := service.Check(context.Background(), api.DuplicateSubject{SourcePath: "C:/media/example.mkv"}, []string{"A"})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Results[0].Evaluations) != 1 {
		t.Fatalf("public evaluations = %#v", summary.Results[0].Evaluations)
	}
	entry := summary.Results[0].Evaluations[0]
	if entry.Link != "https://tracker.example/torrents.php?id=44&torrentid=55" {
		t.Fatalf("private URL leaked: %#v", entry)
	}
	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatalf("marshal summary: %v", err)
	}
	for _, secret := range []string{"passkey=secret", "authkey", "private tracker payload", "private description"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("private protocol payload leaked: %s", encoded)
		}
	}
}

func TestDuplicateTargetWithoutProjectionRetainsEditionParts(t *testing.T) {
	t.Parallel()
	legacy := duplicateTargetForEvaluation(api.DuplicateSubject{Release: api.ReleaseInfo{Edition: []string{"Extended Collector's Open Matte"}}})
	structured := duplicateTargetForEvaluation(api.DuplicateSubject{Release: api.ReleaseInfo{
		Cut:          []string{"Extended"},
		Edition:      []string{"Collector's"},
		Presentation: []string{"Open Matte"},
	}})
	if structured.Edition != legacy.Edition || structured.Edition == "" {
		t.Fatalf("structured target edition = %q, legacy = %q", structured.Edition, legacy.Edition)
	}
}

func TestDupeProgressMessageDistinguishesPolicyReview(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		candidates []api.DupeCandidateEvaluation
		want       string
	}{
		{"no candidates", nil, "duplicate policy review required"},
		{"coexisting candidates", []api.DupeCandidateEvaluation{{Relation: api.DupeRelationCoexists}}, "duplicate policy review required"},
		{"actionable candidate", []api.DupeCandidateEvaluation{{Relation: api.DupeRelationSameSlot}}, "1 candidates require attention"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := api.DupeCheckResult{
				Search:        api.DupeSearchEvidence{Complete: true},
				Evaluations:   test.candidates,
				ReviewReasons: []api.DupeReason{{Code: "slot_source_review", Message: "Source review required"}},
				HasDupes:      true,
			}
			if got := dupeProgressMessage(result); got != test.want {
				t.Fatalf("progress = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCheckLogsOneBoundedOutcomeForEachPass(t *testing.T) {
	scenarios := []struct {
		name     string
		result   AdapterResult
		options  CheckOptions
		local    bool
		expected string
	}{
		{
			name: "remote",
			result: ResolvedWithSearch(nil, nil, SearchEvidence{
				Complete:  true,
				WorkScope: WorkScopeProviderID,
				Pages:     3,
			}),
			expected: "source=remote candidates=0 complete=true",
		},
		{
			name:     "local",
			local:    true,
			expected: "source=local_client candidates=1 complete=true",
		},
		{
			name:     "not_run",
			result:   NotRun(NotRunMissingMetadata, "metadata unavailable", nil),
			expected: "source=not_run candidates=0 complete=false",
		},
		{
			name:     "failed",
			result:   Failed(FailureRequest, "request failed", nil),
			expected: "state=failed source=remote candidates=0 complete=false",
		},
		{
			name:     "skipped",
			options:  CheckOptions{SkipRemote: true},
			expected: "source=not_run candidates=0 complete=false",
		},
	}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			logger := &recordingDupeLogger{}
			service := testService(map[string]Adapter{"EXAMPLE": AdapterFunc(func(context.Context, api.DuplicateSubject) AdapterResult { return scenario.result })})
			service.logger = logger
			meta := api.DuplicateSubject{SourcePath: "synthetic.mkv"}
			if scenario.local {
				meta.MatchedTrackers = []string{"EXAMPLE"}
			}
			for range 2 {
				if _, _, err := service.CheckWithAssessment(t.Context(), meta, []string{"EXAMPLE"}, scenario.options); err != nil {
					t.Fatal(err)
				}
			}
			if len(logger.debug) != 2 {
				t.Fatalf("got %d DEBUG summaries, want one per pass", len(logger.debug))
			}
			for _, entry := range logger.debug {
				if !strings.Contains(entry, scenario.expected) || strings.Contains(entry, "pages=") || strings.Contains(entry, "warnings=") {
					t.Fatalf("unexpected outcome: %s", entry)
				}
			}
		})
	}
}

func TestProjectAdapterResultPreservesProviderConflicts(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name             string
		tmdb             string
		episode          int
		resolution       string
		exact            bool
		pack, targetPack bool
		want             api.DupeRelation
	}{
		{"secondary conflict", "200002", 1, "1080p", false, false, false, api.DupeRelationManualReview},
		{"matching IDs", "200001", 1, "1080p", false, false, false, api.DupeRelationSameSlot},
		{"missing secondary", "", 1, "1080p", false, false, false, api.DupeRelationSameSlot},
		{"different episode", "200002", 2, "1080p", false, false, false, api.DupeRelationCoexists},
		{"different resolution", "200002", 1, "720p", false, false, false, api.DupeRelationCoexists},
		{"exact identity", "200002", 1, "1080p", true, false, false, api.DupeRelationExactDuplicate},
		{"existing pack", "200002", 0, "1080p", false, true, false, api.DupeRelationManualReview},
		{"proposed pack", "200002", 1, "1080p", false, false, true, api.DupeRelationManualReview},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := api.DuplicateSubject{
				Identity: api.ExternalIdentity{
					Category: api.CanonicalCategoryTV,
					TVDBID:   100001,
					TMDBID:   200001,
				},
				Projection: &api.TrackerReleaseProjection{DuplicateTarget: api.TrackerDuplicateTarget{
					Names:      []string{"Example.S01E01.1080p.WEB-DL-GRP"},
					Category:   "tv",
					Season:     1,
					Episode:    1,
					Resolution: "1080p",
				}},
			}
			entry := api.DupeEntry{
				ID:          "1",
				Name:        "Example.Series",
				Season:      1,
				Episode:     test.episode,
				Res:         test.resolution,
				ProviderIDs: []api.TrackerProviderID{{Provider: "tvdb", Value: "100001"}, {Provider: "tmdb", Value: test.tmdb}},
			}
			entry.Pack = test.pack
			if test.targetPack {
				meta.Projection.DuplicateTarget.Pack = true
				meta.Projection.DuplicateTarget.Episode = 0
				meta.Projection.DuplicateTarget.Names = nil
			}
			if test.exact {
				entry.Name = meta.Projection.DuplicateTarget.Names[0]
			}
			result, _ := testService(nil).projectAdapterResult("EXAMPLE", meta,
				ResolvedWithSearch([]api.DupeEntry{entry}, nil, SearchEvidence{Complete: true, WorkScope: WorkScopeProviderID}), time.Now())
			if len(result.Evaluations) != 1 || result.Evaluations[0].Relation != test.want {
				t.Fatalf("provider evidence result=%+v want=%s", result, test.want)
			}
			if test.want == api.DupeRelationManualReview && result.Evaluations[0].Reasons[0].Code != "candidate_provider_identity_contradictory" {
				t.Fatalf("provider conflict not explained: %+v", result.Evaluations[0])
			}
		})
	}
}
