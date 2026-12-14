// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestCLICompositeDupeEvidenceIncludesBackendWarning(t *testing.T) {
	const warning = "Audio-language matching is unverified. You may acknowledge this warning and continue the upload; this does not establish matching content or trump eligibility."
	var output strings.Builder
	printCLICompositeDupeMatches(&output, []api.DupeMatchProjection{{
		Name:                "Example.Show.S01E02.1080p.WEB-DL-GRP",
		ID:                  "123",
		EvidenceFingerprint: "comparison-fingerprint",
		Relation:            api.DupeRelationManualReview,
		Reasons:             []api.DupeReason{{Code: "pack_audio_languages_unverified", Message: warning}},
	}})
	if !strings.Contains(output.String(), warning) || !strings.Contains(output.String(), "manual_review") || !strings.Contains(output.String(), "Candidate ID: 123") || strings.Contains(output.String(), "comparison-fingerprint") {
		t.Fatalf("CLI hid the waiver warning: %s", output.String())
	}
}

func TestCLICompositeFailurePreservesInvalidInputRecovery(t *testing.T) {
	t.Parallel()

	for _, initialStatus := range []api.StageStatus{api.StageStatusQueued, api.StageStatusFailed} {
		t.Run(string(initialStatus), func(t *testing.T) {
			t.Parallel()
			failure := api.OperationFailure{
				Code:      api.OperationFailureInvalidInput,
				Operation: api.OperationKindUploadExecute,
				Message:   "Required input is missing or invalid: Release source. Edit the input and retry.",
				Recovery:  api.OperationRecoveryEditInput,
			}
			operation := api.WorkflowOperationStatus{
				ID:         "operation-invalid-input",
				WorkflowID: "workflow-invalid-input",
				Command:    "composite_upload",
				Operation:  api.OperationKindUploadExecute,
				Status:     api.StageStatusFailed,
				Failures:   []api.WorkflowFailure{{Failure: failure}},
			}
			current := releaseworkflow.CommandResult{
				Workflow: api.ReleaseWorkflow{
					ID:       operation.WorkflowID,
					Revision: 2,
					Status:   api.WorkflowStatusFailed,
				},
				Operation: &operation,
				Selection: &api.TrackerSelection{},
			}
			coreSvc := &cliWorkflowCoreFake{current: current, operation: operation}
			coreSvc.startUploadFn = func(api.CreateReleaseWorkflowUploadRequest) (releaseworkflow.CommandResult, error) {
				initial := operation
				initial.Status = initialStatus
				current.Operation = &initial
				return current, nil
			}
			var output strings.Builder
			session := &cliWorkflowSession{
				core: coreSvc,
				uploadRequest: api.Request{
					SourcePath: "Example.Release.2026.1080p-GRP.mkv",
					Options:    api.UploadOptions{InteractionMode: api.InteractionModeUnattended},
				},
				streams: cliIO{out: &output},
			}
			uploaded, err := session.completeComposite(t.Context(), false, bufio.NewReader(strings.NewReader("")), config.Config{}, api.NopLogger{})
			got, ok := api.AsOperationFailure(err)
			if uploaded != 0 || !ok || got != failure {
				t.Fatalf("composite failure = uploaded:%d failure:%#v err:%v", uploaded, got, err)
			}
			if got, want := formatCLIError(err), failure.Message+" Next step: correct the input options or source path before running this command again."; got != want {
				t.Fatalf("CLI failure = %q, want %q", got, want)
			}
			if strings.Contains(output.String(), "No trackers configured") {
				t.Fatalf("failed composite reported a successful empty selection: %q", output.String())
			}
		})
	}
}

func TestCLICompositeMediaUsesConfiguredScreenshotsUnlessOverridden(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		count  int
		frames []int
	}{
		{
			name:  "configured default",
			args:  []string{"Example.Show.S01E01.mkv"},
			count: 7,
		},
		{
			name:  "explicit count",
			args:  []string{"--screens=5", "Example.Show.S01E01.mkv"},
			count: 5,
		},
		{
			name: "zero override",
			args: []string{"-s", "0", "Example.Show.S01E01.mkv"},
		},
		{
			name:   "manual frames",
			args:   []string{"--manual_frames=100,200", "Example.Show.S01E01.mkv"},
			count:  7,
			frames: []int{100, 200},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, visited, paths, err := parseCLIOptions(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.Config{ScreenshotHandling: config.ScreenshotHandlingConfig{Screens: 7}}
			request, err := buildCLIRequest(opts, visited, paths, cfg.ScreenshotHandling.Screens)
			if err != nil {
				t.Fatal(err)
			}
			if request.Options.Screens != tc.count {
				t.Fatalf("description screenshot count = %d, want %d", request.Options.Screens, tc.count)
			}
			mapped, err := mapCLICompositeUploadRequest(request, false, "media-test", !visited["screens"])
			if err != nil {
				t.Fatal(err)
			}
			if mapped.Media.Screenshots.Count == nil || *mapped.Media.Screenshots.Count != tc.count ||
				!slices.Equal(mapped.Media.Screenshots.Frames, tc.frames) {
				t.Fatalf("media screenshots = %#v, want count %d frames %v", mapped.Media.Screenshots, tc.count, tc.frames)
			}
		})
	}
}

func TestCLICompositeBlockedMediaStopsWithoutTrackerFeedback(t *testing.T) {
	t.Parallel()

	const prompt = "Capture, select, or host the required release images before continuing."
	failure := api.OperationFailure{
		Code:      api.OperationFailureInternal,
		Operation: api.OperationKindMedia,
		Message:   "Screenshot capture failed. Repair source media before retrying.",
		Recovery:  api.OperationRecoveryRetry,
	}
	for _, interaction := range []api.InteractionMode{
		api.InteractionModeInteractive,
		api.InteractionModeUnattended,
		api.InteractionModeUnattendedConfirm,
	} {
		for _, withFailure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/failure=%t", interaction, withFailure), func(t *testing.T) {
				t.Parallel()
				action := api.RequiredAction{
					ID:               "media-required",
					Kind:             api.RequiredActionProvideTrackerInput,
					Status:           api.RequiredActionStatusPending,
					WorkflowRevision: 3,
					Prompt:           prompt,
				}
				media := &api.MediaArtifactSet{Status: api.StageStatusBlocked}
				if withFailure {
					media.Failures = []api.WorkflowFailure{{Failure: failure}}
				}
				coreSvc := &cliWorkflowCoreFake{current: releaseworkflow.CommandResult{
					Workflow: api.ReleaseWorkflow{
						ID:       "workflow-media-blocked",
						Revision: 3,
						Status:   api.WorkflowStatusBlocked,
					},
					Media:        media,
					Continuation: api.WorkflowContinuation{RequiredActions: []api.RequiredAction{action}},
				}}
				var output strings.Builder
				session := &cliWorkflowSession{
					core:    coreSvc,
					intent:  cliWorkflowIntent{interaction: interaction},
					streams: cliIO{out: &output},
					uploadRequest: api.Request{
						SourcePath: "Example.Release.2026.1080p-GRP.mkv",
						Options:    api.UploadOptions{InteractionMode: interaction},
					},
				}
				// A nil reader makes any accidental questionnaire prompt fail the test.
				uploaded, err := session.completeComposite(t.Context(), false, nil, config.Config{}, api.NopLogger{})
				if err == nil || uploaded != 0 || len(coreSvc.uploadFeedback) != 0 {
					t.Fatalf("blocked media = uploaded:%d feedback:%d err:%v", uploaded, len(coreSvc.uploadFeedback), err)
				}
				if strings.Contains(err.Error(), "outside tracker projection feedback") || output.Len() != 0 {
					t.Fatalf("media recovery entered tracker feedback: err:%v output:%q", err, output.String())
				}
				if withFailure {
					got, ok := api.AsOperationFailure(err)
					if !ok || got != failure || formatCLIError(err) != failure.Message+" Next step: resolve the reported problem before retrying the failed operation." {
						t.Fatalf("media recovery was lost: failure:%#v err:%v", got, err)
					}
				} else if !strings.Contains(err.Error(), prompt) || !strings.Contains(err.Error(), "media blocked") {
					t.Fatalf("media recovery prompt was lost: %v", err)
				}
			})
		}
	}
}

func TestCLICompositePreservesProviderClears(t *testing.T) {
	t.Parallel()
	opts, visited, paths, err := parseCLIOptions([]string{
		"--tmdb=", "--imdb=", "--tvdb=", "--tvmaze=", "--mal=", "--category=MOVIE", "Example.Release.2026.1080p-GRP.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	request, err := buildCLIRequest(opts, visited, paths, opts.Screens)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if request.ReleaseNameOverrides.Category == nil || *request.ReleaseNameOverrides.Category != "MOVIE" {
		t.Fatalf("clearing TMDB replaced the explicit category: %#v", request.ReleaseNameOverrides.Category)
	}
	mapped, err := mapCLICompositeUploadRequest(request, false, "provider-clear-test", !visited["screens"])
	if err != nil {
		t.Fatalf("map request: %v", err)
	}
	if err := mapped.Validate(); err != nil {
		t.Fatalf("validate provider clears: %v", err)
	}
	ids := mapped.Preparation.Facts.ExternalIDs
	for provider, id := range map[string]*api.ReleaseWorkflowUploadNumericID{
		"tmdb":   ids.TMDB,
		"tvdb":   ids.TVDB,
		"tvmaze": ids.TVmaze,
		"mal":    ids.MAL,
	} {
		if id == nil || id.Value == nil || *id.Value != 0 {
			t.Fatalf("%s clear missing from composite request: %#v", provider, id)
		}
	}
	if ids.IMDB == nil || ids.IMDB.Value == nil || *ids.IMDB.Value != "" {
		t.Fatalf("IMDb clear missing from composite request: %#v", ids.IMDB)
	}
}

func TestMapCLICompositeUploadRequestPreservesPerUploadOptions(t *testing.T) {
	t.Parallel()

	request := api.Request{
		SourcePath: `C:\releases\Example.Release.2026.1080p-GRP`,
		Options: api.UploadOptions{
			RunLogLevel:     "trace",
			Screens:         7,
			NoSeed:          true,
			SkipAutoTorrent: true,
			OnlyID:          true,
			KeepFolder:      true,
			KeepImages:      true,
			CaptureDVDMenus: true,
			InteractionMode: api.InteractionModeUnattendedConfirm,
		},
		Execution: api.ExecutionOptions{SiteCheck: true},
		Trackers:  []string{"alpha", "beta"},
		TrackersRemove: []string{
			"gamma",
		},
		IgnoreDupesFor:   []string{"BETA"},
		SkipDupeCheck:    true,
		SkipDupeAsActual: true,
		DescriptionGroups: []api.DescriptionBuilderGroup{{
			GroupKey:    "unit3d",
			Description: "Synthetic tracker description.",
		}},
		DescriptionOverrideURL:   "https://example.test/description.txt",
		DescriptionOverrideGroup: "default",
		MetadataOverrides: api.MetadataOverrides{
			Distributor:      new("Synthetic Distributor"),
			OriginalLanguage: new("English"),
			PersonalRelease:  new(true),
			Commentary:       new(true),
			WebDV:            new(true),
			StreamOptimized:  new(true),
			Anime:            new(false),
		},
		TrackerConfigOverrides: api.TrackerConfigOverrides{
			Anon:    new(false),
			Draft:   new(true),
			ModQ:    new(false),
			Channel: new("synthetic"),
		},
		TrackerSiteOverrides: api.TrackerSiteOverrides{
			TIK: api.TIKOverrides{
				Foreign:  new(true),
				Opera:    new(false),
				Asian:    new(true),
				DiscType: new("UHD"),
			},
		},
		ClientOverrides: api.ClientOverrides{
			Client:       new("qBittorrent"),
			QbitTag:      new("synthetic"),
			QbitCategory: new("tests"),
			ForceRecheck: new(false),
		},
		ImageHostOverrides: api.ImageHostOverrides{
			PreferredHost: new("imgbox"),
			SkipUpload:    new(false),
		},
		ScreenshotOverrides: api.ScreenshotOverrides{
			ManualFrames:           []int{100, 200},
			ComparisonPaths:        []string{`C:\images\one.png`, `C:\images\two.png`},
			ComparisonPrimaryIndex: new(2),
			MenuPaths:              []string{`C:\images\menus`},
		},
		TorrentOverrides: api.TorrentOverrides{
			InfoHash:        new("0123456789abcdef0123456789abcdef01234567"),
			MaxPieceSizeMiB: new(16),
			NoHash:          new(false),
			Rehash:          new(true),
		},
		TrackerIDOverrides: map[string]string{
			"ALPHA": "synthetic-source-id",
		},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID:   new(123),
			IMDBID:   new(456),
			MALID:    new(456),
			TVDBID:   new(789),
			TVmazeID: new(321),
		},
		ReleaseNameOverrides: api.ReleaseNameOverrides{
			Category:         new("Movie"),
			Type:             new("Encode"),
			Source:           new("WEB-DL"),
			Resolution:       new("1080p"),
			Tag:              new("GRP"),
			Service:          new("Example"),
			Edition:          new("Synthetic"),
			Repack:           new("PROPER"),
			Season:           new("S01"),
			Episode:          new("E01"),
			EpisodeTitle:     new("Pilot"),
			ManualYear:       new(2026),
			ManualDate:       new("2026-07-25"),
			UseSeasonEpisode: new(true),
			NoSeason:         new(false),
			NoYear:           new(false),
			NoAKA:            new(false),
			NoTag:            new(false),
			NoEpisodeTitle:   new(false),
			NoDistributor:    new(false),
			NoEdition:        new(false),
			NoDub:            new(false),
			NoDual:           new(false),
			DualAudio:        new(true),
			Region:           new("A"),
		},
		TrackerQuestionnaireAnswers: map[string]map[string]string{
			"ALPHA": {"source": "web"},
		},
		PlaylistInstruction: api.PlaylistInstruction{
			Set:      true,
			Selected: []string{"00001.mpls"},
			UseAll:   false,
		},
		ConfirmBDMVRescan: true,
	}

	mapped, err := mapCLICompositeUploadRequest(request, false, "cli-parity", false)
	if err != nil {
		t.Fatalf("map CLI composite upload: %v", err)
	}
	if err := mapped.Validate(); err != nil {
		t.Fatalf("validate mapped request: %v", err)
	}
	if mapped.Execution.Mode != api.ReleaseWorkflowUploadModeDebug ||
		mapped.Execution.PreparedRelease != api.ReleaseWorkflowPreparedReleaseRequire ||
		mapped.Unattended == nil || !mapped.Unattended.Confirm {
		t.Fatalf("execution mapping = %#v / %#v", mapped.Execution, mapped.Unattended)
	}
	if !slicesEqual(mapped.Trackers.Include, []api.TrackerID{"ALPHA", "BETA"}) ||
		!slicesEqual(mapped.Trackers.Remove, []api.TrackerID{"GAMMA"}) ||
		mapped.Trackers.SourceIDs["ALPHA"] != "synthetic-source-id" {
		t.Fatalf("tracker mapping = %#v", mapped.Trackers)
	}
	if mapped.Trackers.DefaultProjection == nil ||
		mapped.Trackers.DefaultProjection.Config.Anon == nil ||
		*mapped.Trackers.DefaultProjection.Config.Anon ||
		mapped.Trackers.Projection["ALPHA"].Questionnaire["source"] == nil {
		t.Fatalf("projection mapping = %#v", mapped.Trackers)
	}
	if mapped.Duplicates.RemoteCheck == nil || *mapped.Duplicates.RemoteCheck ||
		mapped.Duplicates.CheckCount != nil ||
		mapped.Duplicates.OnEvidence != api.ReleaseWorkflowDuplicateBlock ||
		!slicesEqual(mapped.Duplicates.AllowUpload, []api.TrackerID{"BETA"}) {
		t.Fatalf("duplicate mapping = %#v", mapped.Duplicates)
	}
	if mapped.Preparation.Facts.ExternalIDs.IMDB == nil ||
		mapped.Preparation.Facts.ExternalIDs.IMDB.Value == nil ||
		*mapped.Preparation.Facts.ExternalIDs.IMDB.Value != "tt0000456" ||
		mapped.Preparation.Facts.ReleaseName.Repack == nil ||
		*mapped.Preparation.Facts.ReleaseName.Repack != "PROPER" ||
		mapped.Preparation.Facts.ReleaseName.Tag == nil ||
		*mapped.Preparation.Facts.ReleaseName.Tag != "GRP" ||
		mapped.Preparation.Facts.ReleaseName.NoEpisodeTitle == nil ||
		*mapped.Preparation.Facts.ReleaseName.NoEpisodeTitle ||
		mapped.Preparation.Facts.ReleaseName.NoDistributor == nil ||
		*mapped.Preparation.Facts.ReleaseName.NoDistributor ||
		mapped.Preparation.Facts.Metadata.Anime == nil ||
		*mapped.Preparation.Facts.Metadata.Anime {
		t.Fatalf("fact mapping = %#v", mapped.Preparation.Facts)
	}
	if mapped.Media.Screenshots.Count == nil || *mapped.Media.Screenshots.Count != 7 ||
		mapped.Media.Screenshots.ComparisonPrimaryIndex == nil ||
		*mapped.Media.Screenshots.ComparisonPrimaryIndex != 2 ||
		mapped.Media.DVDMenus.Capture == nil || !*mapped.Media.DVDMenus.Capture {
		t.Fatalf("media mapping = %#v", mapped.Media)
	}
	if len(mapped.Descriptions.Overrides) != 2 ||
		mapped.Descriptions.Overrides[0].Inline == nil ||
		*mapped.Descriptions.Overrides[0].Inline != "Synthetic tracker description." ||
		mapped.Descriptions.Overrides[1].URL == nil ||
		*mapped.Descriptions.Overrides[1].URL != "https://example.test/description.txt" {
		t.Fatalf("description mapping = %#v", mapped.Descriptions)
	}
	if mapped.Client.NoSeed == nil || !*mapped.Client.NoSeed ||
		mapped.Client.SkipAutoDiscovery == nil || !*mapped.Client.SkipAutoDiscovery ||
		mapped.Torrent.Rehash == nil || !*mapped.Torrent.Rehash {
		t.Fatalf("client/torrent mapping = %#v / %#v", mapped.Client, mapped.Torrent)
	}
}

func TestCLICompleteUsesCompositeStartAndFeedback(t *testing.T) {
	action := api.RequiredAction{
		ID:               "action-approval",
		Kind:             api.RequiredActionApproveTrackers,
		Status:           api.RequiredActionStatusPending,
		WorkflowRevision: 7,
		Prompt:           "Select trackers.",
		Options: []api.RequiredActionOption{
			{Value: "ALPHA", Label: "Alpha"},
			{Value: "BETA", Label: "Beta"},
		},
	}
	coreSvc := &cliWorkflowCoreFake{startProgress: []api.DupeProgressUpdate{
		{
			Tracker:   "ALPHA",
			Status:    "completed",
			Completed: 1,
			Total:     2,
		},
		{
			Tracker:   "BETA",
			Status:    "completed",
			Completed: 2,
			Total:     2,
		},
	}}
	coreSvc.startUploadFn = func(api.CreateReleaseWorkflowUploadRequest) (releaseworkflow.CommandResult, error) {
		return releaseworkflow.CommandResult{
			Workflow: api.ReleaseWorkflow{
				ID:       "workflow-composite",
				Revision: 7,
				Status:   api.WorkflowStatusBlocked,
			},
			Continuation: api.WorkflowContinuation{RequiredActions: []api.RequiredAction{action}},
			Projections: &api.TrackerReleaseProjectionSet{
				Projections: []api.TrackerReleaseProjection{
					{
						TrackerID:         "ALPHA",
						DisplayName:       "Alpha",
						UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
						EditionFeatures: []api.TrackerEditionFeature{
							{Label: "With Commentary", Selected: true},
							{Label: "Remastered", Selected: true},
							{Label: "Extended", Selected: false},
						},
					},
					{
						TrackerID:         "BETA",
						UploadReady:       true,
						Readiness:         api.ReadinessStatusReady,
						DisplayName:       "Beta",
						UploadReleaseName: "Example.Release.2026.BETA-GRP",
						EditionFeatures:   []api.TrackerEditionFeature{{Label: "With Commentary", Selected: false}},
					},
				},
			},
			Dupes: &api.DupeAssessment{Results: []api.TrackerDupeAssessment{
				{
					TrackerID: "ALPHA",
					Decision:  api.DupeDecisionAccepted,
					Matches: []api.DupeMatchProjection{{
						Name:     "Example.Release.2026.1080p.WEB-DL-GRP",
						Relation: api.DupeRelationExactDuplicate,
					}},
				},
				{
					TrackerID: "BETA",
					Decision:  api.DupeDecisionNoMatch,
					Status:    api.StageStatusCompleted,
					Search:    api.DupeSearchEvidence{Complete: true},
				},
			}},
		}, nil
	}
	coreSvc.feedbackFn = func(feedback api.ReleaseWorkflowUploadFeedback) (releaseworkflow.CommandResult, error) {
		if feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackTrackerApproval ||
			feedback.Action.ID != action.ID ||
			feedback.Action.WorkflowRevision != action.WorkflowRevision ||
			feedback.Response.TrackerApproval == nil ||
			!slices.Equal(feedback.Response.TrackerApproval.TrackerIDs, []api.TrackerID{"ALPHA"}) {
			t.Fatalf("approval feedback = %#v", feedback)
		}
		return releaseworkflow.CommandResult{
			Workflow: api.ReleaseWorkflow{
				ID:       "workflow-composite",
				Revision: 9,
				Status:   api.WorkflowStatusCompleted,
			},
			UploadResult: &api.UploadResult{ID: "upload-composite", Status: api.StageStatusCompleted},
		}, nil
	}
	var output strings.Builder
	session := &cliWorkflowSession{
		core: coreSvc,
		intent: cliWorkflowIntent{
			sourcePath:  `C:\releases\Example.Release.2026.1080p-GRP`,
			interaction: api.InteractionModeUnattendedConfirm,
		},
		uploadRequest: api.Request{
			SourcePath: `C:\releases\Example.Release.2026.1080p-GRP`,
			Options: api.UploadOptions{
				Screens:         0,
				InteractionMode: api.InteractionModeUnattendedConfirm,
			},
		},
		streams: cliIO{out: &output},
	}
	err := session.complete(
		context.Background(),
		false,
		bufio.NewReader(strings.NewReader("y\nn\n")),
		config.Config{Logging: config.LoggingConfig{Level: "info"}},
		api.NopLogger{},
	)
	if err != nil {
		t.Fatalf("complete composite upload: %v", err)
	}
	if strings.Contains(output.String(), "Tracker projections") {
		t.Fatalf("INFO output included tracker projections: %q", output.String())
	}
	if !strings.Contains(output.String(), "Dupe checking: 1/2\nDupe checking: 2/2\n") {
		t.Fatalf("INFO output omitted dupe progress: %q", output.String())
	}
	for _, review := range []struct{ summary, prompt string }{
		{"ALPHA edition/features: [With Commentary] [Remastered]", "Use Alpha"},
		{"BETA edition/features: none", "Use Beta"},
	} {
		if !strings.Contains(output.String(), review.summary) || strings.Index(output.String(), review.summary) > strings.Index(output.String(), review.prompt) {
			t.Fatalf("edition/features missing before approval: %q", output.String())
		}
	}
	if strings.Contains(output.String(), "Extended") {
		t.Fatal("CLI summary included unselected feature")
	}
	for _, prompt := range []string{
		`Use Alpha as "Example.Release.2026.ALPHA-GRP"? [y/N]:`,
		`Use Beta as "Example.Release.2026.BETA-GRP"? [Y/n]:`,
	} {
		if !strings.Contains(output.String(), prompt) {
			t.Fatalf("INFO output missing tracker approval prompt %q", prompt)
		}
	}
	if !strings.Contains(output.String(), "Duplicate candidates:\n  1. Example.Release.2026.1080p.WEB-DL-GRP") {
		t.Fatalf("tracker approval output omitted duplicate evidence: %q", output.String())
	}
	if len(coreSvc.uploadRequests) != 1 || len(coreSvc.uploadFeedback) != 1 ||
		len(coreSvc.continuations) != 0 {
		t.Fatalf(
			"composite calls: starts=%d feedback=%d granular=%d",
			len(coreSvc.uploadRequests),
			len(coreSvc.uploadFeedback),
			len(coreSvc.continuations),
		)
	}
}

func TestCLICompositeAdoptionPreservesRequestedFacts(t *testing.T) {
	t.Parallel()

	requestedSourceLookup := "Requested Example Release"
	effectiveSourceLookup := "Provider Resolved Example Release"
	coreSvc := &cliWorkflowCoreFake{
		startUploadFn: func(request api.CreateReleaseWorkflowUploadRequest) (releaseworkflow.CommandResult, error) {
			if request.Authority == nil || request.Authority.WorkflowID != "workflow-composite" || request.Authority.ExpectedRevision != 7 {
				t.Fatalf("composite authority = %#v", request.Authority)
			}
			if request.Trackers.SourceIDs != nil {
				t.Fatalf("empty source IDs changed requested facts: %#v", request.Trackers.SourceIDs)
			}
			if request.Preparation.Facts.SourceLookup == nil || *request.Preparation.Facts.SourceLookup != requestedSourceLookup {
				t.Fatalf("composite facts = %#v", request.Preparation.Facts)
			}
			return releaseworkflow.CommandResult{DryRun: &api.UploadDryRunResult{Status: api.StageStatusCompleted}}, nil
		},
	}
	session := &cliWorkflowSession{
		core: coreSvc,
		current: releaseworkflow.CommandResult{
			Workflow: api.ReleaseWorkflow{ID: "workflow-composite", Revision: 7},
			FactInstructions: &api.ReleaseFactInstructionSnapshot{
				Instructions: api.ReleaseFactInstructions{SourceLookup: effectiveSourceLookup},
			},
		},
		uploadRequest: api.Request{
			SourcePath:      `C:\releases\Example.Release.2026.1080p-GRP`,
			SourceLookupURL: requestedSourceLookup,
			Options:         api.UploadOptions{InteractionMode: api.InteractionModeInteractive},
		},
		streams: cliIO{out: io.Discard},
	}
	if _, err := session.completeComposite(t.Context(), true, bufio.NewReader(strings.NewReader("")), config.Config{}, api.NopLogger{}); err != nil {
		t.Fatalf("complete composite upload: %v", err)
	}
	if len(coreSvc.uploadRequests) != 1 {
		t.Fatalf("composite starts = %d", len(coreSvc.uploadRequests))
	}
}

func TestCLICompositePrintsTrackerProjectionsOnce(t *testing.T) {
	logger, err := logging.NewWithConsoleLevel(config.LoggingConfig{Level: "trace"}, "", "info")
	if err != nil {
		t.Fatalf("new logger: %v", err)
	}
	var output strings.Builder
	session := cliWorkflowSession{
		logger: logger,
		current: releaseworkflow.CommandResult{
			Projections: &api.TrackerReleaseProjectionSet{
				Revision: 1,
				Projections: []api.TrackerReleaseProjection{{
					TrackerID:         "ALPHA",
					DisplayName:       "Alpha",
					UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
					PolicyDecisions: []api.TrackerPolicyDecision{{
						Code:        "example_policy",
						Decision:    "ineligible",
						Disposition: api.RuleDispositionStrict,
					}},
				}},
			},
			Dupes: &api.DupeAssessment{},
		},
		streams: cliIO{out: &output},
	}
	session.printCompositeProjectionsOnce(true)
	session.current.Projections.Revision++
	session.printCompositeProjectionsOnce(true)

	if got := strings.Count(output.String(), "Tracker projections"); got != 1 {
		t.Fatalf("tracker projection output count = %d, want 1: %q", got, output.String())
	}
	if strings.Contains(output.String(), "policy:") {
		t.Fatalf("INFO console output included tracker policy detail: %q", output.String())
	}
}

func TestCLICompositeTrackerFeedbackConfirmsOrEditsReleaseName(t *testing.T) {
	const proposed = "Example.Release.2026-GRP"
	action := api.RequiredAction{
		Kind:             api.RequiredActionProvideTrackerInput,
		TrackerID:        "AR",
		Prompt:           "Confirm or edit the non-scene release name for AR.",
		Options:          []api.RequiredActionOption{{Value: proposed, Label: proposed}},
		AllowsFreeText:   true,
		WorkflowRevision: 4,
	}
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "confirm proposed",
			input: "\n",
			want:  proposed,
		},
		{
			name:  "edit proposed",
			input: "Example.Release.2026.EDIT-GRP\n",
			want:  "Example.Release.2026.EDIT-GRP",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			session := &cliWorkflowSession{
				streams: cliIO{out: io.Discard},
				intent:  cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
				uploadRequest: api.Request{
					Trackers: []string{"AR"},
				},
				current: releaseworkflow.CommandResult{
					Media: &api.MediaArtifactSet{Status: api.StageStatusBlocked},
					Projections: &api.TrackerReleaseProjectionSet{
						Projections: []api.TrackerReleaseProjection{{TrackerID: "AR"}},
					},
				},
			}
			feedback, declined, err := session.collectCompositeUploadFeedback(
				t.Context(),
				bufio.NewReader(strings.NewReader(test.input)),
				config.Config{},
				api.NopLogger{},
				action,
			)
			if err != nil {
				t.Fatalf("collect tracker feedback: %v", err)
			}
			if declined || feedback.Response.TrackerInput == nil {
				t.Fatalf("tracker feedback = %#v, declined=%t", feedback, declined)
			}
			patch := feedback.Response.TrackerInput.Projection.UploadReleaseName
			if !patch.Present || patch.Reset || patch.Value != test.want {
				t.Fatalf("release-name patch = %#v, want %q", patch, test.want)
			}
		})
	}
}

func TestCLICompositeRuleAuthorizationHonorsInteractionMode(t *testing.T) {
	action := api.RequiredAction{
		ID:               "action-waive-rules",
		Kind:             api.RequiredActionAuthorizeRules,
		TrackerID:        "ALPHA",
		WorkflowRevision: 4,
		Prompt:           "ALPHA rule warning: language rule. Upload to this tracker anyway?",
	}
	session := &cliWorkflowSession{
		intent:  cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
		streams: cliIO{out: io.Discard},
		current: releaseworkflow.CommandResult{
			Projections: &api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{
				{TrackerID: "ALPHA", Readiness: api.ReadinessStatusBlocked},
				{TrackerID: "BETA", Readiness: api.ReadinessStatusReady},
			}},
		},
	}
	var (
		feedback api.ReleaseWorkflowUploadFeedback
		declined bool
		err      error
	)
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		bufio.NewReader(strings.NewReader("y\n")),
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || declined ||
		feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackRuleAuthorization ||
		feedback.Response.RuleAuthorization == nil || !feedback.Response.RuleAuthorization.Confirmed {
		t.Fatalf("rule authorization feedback = %#v declined=%t err=%v", feedback, declined, err)
	}

	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		bufio.NewReader(strings.NewReader("n\n")),
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || declined || feedback.Response.RuleAuthorization == nil || feedback.Response.RuleAuthorization.Confirmed {
		t.Fatalf("rule rejection feedback = %#v declined=%t err=%v", feedback, declined, err)
	}

	session.current.Projections.Projections = session.current.Projections.Projections[:1]
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		bufio.NewReader(strings.NewReader("n\n")),
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || !declined ||
		feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackRuleAuthorization ||
		feedback.Response.RuleAuthorization == nil || feedback.Response.RuleAuthorization.Confirmed {
		t.Fatalf("last tracker rejection = %#v declined=%t err=%v", feedback, declined, err)
	}

	session.intent.interaction = api.InteractionModeUnattended
	session.current.Projections.Projections = append(
		session.current.Projections.Projections,
		api.TrackerReleaseProjection{TrackerID: "BETA", Readiness: api.ReadinessStatusReady},
	)
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		nil,
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || declined || feedback.Response.RuleAuthorization == nil || feedback.Response.RuleAuthorization.Confirmed {
		t.Fatalf("strict unattended rule rejection = %#v declined=%t err=%v", feedback, declined, err)
	}

	session.current.Projections.Projections = session.current.Projections.Projections[:1]
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		nil,
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || !declined ||
		feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackRuleAuthorization ||
		feedback.Response.RuleAuthorization == nil || feedback.Response.RuleAuthorization.Confirmed {
		t.Fatalf("strict unattended last tracker rejection = %#v declined=%t err=%v", feedback, declined, err)
	}
}

func TestCLICompositeTrackerPreparationDeclineReturnsFeedback(t *testing.T) {
	session := &cliWorkflowSession{
		intent:  cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
		streams: cliIO{out: io.Discard},
	}
	action := api.RequiredAction{
		ID:               "action-btn-autofill",
		Kind:             api.RequiredActionResolveTrackerPreparation,
		WorkflowRevision: 4,
		Prompt:           "Continue with BTN's autofill result?",
	}
	var (
		feedback api.ReleaseWorkflowUploadFeedback
		declined bool
		err      error
	)
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		bufio.NewReader(strings.NewReader("n\n")),
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || declined || feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackTrackerPreparation ||
		feedback.Response.TrackerPreparation == nil || feedback.Response.TrackerPreparation.Confirmed {
		t.Fatalf("tracker preparation feedback = %#v declined=%t err=%v", feedback, declined, err)
	}

	session.intent.interaction = api.InteractionModeUnattended
	feedback, declined, err = session.collectCompositeUploadFeedback(
		context.Background(),
		nil,
		config.Config{},
		api.NopLogger{},
		action,
	)
	if err != nil || declined || feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackTrackerPreparation ||
		feedback.Response.TrackerPreparation == nil || feedback.Response.TrackerPreparation.Confirmed {
		t.Fatalf("strict unattended tracker preparation feedback = %#v declined=%t err=%v", feedback, declined, err)
	}
}

func TestCLICompositeDuplicateReviewPrintsMatchesAndSeparatesTrackers(t *testing.T) {
	var output strings.Builder
	session := &cliWorkflowSession{
		streams: cliIO{out: &output},
		current: releaseworkflow.CommandResult{
			Dupes: &api.DupeAssessment{
				Results: []api.TrackerDupeAssessment{
					{
						TrackerID:         "ALPHA",
						UploadReleaseName: "Example.Release.2026.1080p-GRP",
						Matches: []api.DupeMatchProjection{
							{
								Name:           "Example.Release.2026.1080p.WEB-DL-GRP",
								Link:           "https://alpha.example/torrents/123?passkey=never-print-this",
								Relation:       api.DupeRelationExactDuplicate,
								Reason:         "same_tracker_slot",
								EvidenceStatus: api.HDREvidenceComplete,
								HDR: api.HDRFacts{
									Formats: []api.HDRFormat{api.HDRFormatHDR10},
									Origin:  api.HDREvidenceMediaInfo,
								},
							},
							{Name: "Example.Release.2026.1080p.BluRay-GRP"},
						},
						Decision: api.DupeDecisionAccepted,
					},
					{
						TrackerID:         "BETA",
						UploadReleaseName: "Example.Release.2026.1080p-GRP",
						Matches: []api.DupeMatchProjection{
							{Name: "Example.Release.2026.1080p.Encode-GRP"},
						},
						Decision: api.DupeDecisionAccepted,
					},
				},
			},
		},
	}
	feedbackByTracker := make([]api.ReleaseWorkflowUploadFeedback, 0, 2)
	for _, trackerID := range []api.TrackerID{"ALPHA", "BETA"} {
		feedback, declined, err := session.collectCompositeDuplicateFeedback(
			bufio.NewReader(strings.NewReader("n\n")),
			api.RequiredAction{TrackerID: trackerID},
			api.ReleaseWorkflowUploadFeedback{},
		)
		if err != nil {
			t.Fatalf("collect duplicate feedback for %s: %v", trackerID, err)
		}
		if declined {
			t.Fatalf("duplicate feedback for %s was declined", trackerID)
		}
		feedbackByTracker = append(feedbackByTracker, feedback)
	}

	for _, expected := range []string{
		"Tracker: ALPHA", "Tracker: BETA", "Example.Release.2026.1080p-GRP",
		"Example.Release.2026.1080p.WEB-DL-GRP", "Example.Release.2026.1080p.BluRay-GRP", "Example.Release.2026.1080p.Encode-GRP",
		"complete/mediainfo", "same_tracker_slot", "https://alpha.example/torrents/123?passkey=[REDACTED]",
	} {
		if !strings.Contains(output.String(), expected) {
			t.Fatalf("duplicate review lost evidence %q", expected)
		}
	}
	if strings.Count(output.String(), "Duplicate candidates:") != 2 || strings.Count(output.String(), "[y/N]:") != 2 {
		t.Fatal("duplicate review repeated or omitted tracker evidence or decisions")
	}
	text := output.String()
	alpha, beta := strings.Index(text, "Tracker: ALPHA"), strings.Index(text, "Tracker: BETA")
	if alpha < 0 || beta <= alpha {
		t.Fatal("duplicate review tracker sections are out of order")
	}
	for _, name := range []string{"Example.Release.2026.1080p.WEB-DL-GRP", "Example.Release.2026.1080p.BluRay-GRP"} {
		if !strings.Contains(text[alpha:beta], name) || strings.Contains(text[beta:], name) {
			t.Fatalf("ALPHA duplicate %q was not confined to its tracker", name)
		}
	}
	if strings.Contains(text[alpha:beta], "Example.Release.2026.1080p.Encode-GRP") || !strings.Contains(text[beta:], "Example.Release.2026.1080p.Encode-GRP") {
		t.Fatal("BETA duplicate was not confined to its tracker")
	}
	if strings.Contains(output.String(), "never-print-this") {
		t.Fatalf("duplicate review output exposed passkey: %q", output.String())
	}
	for _, removed := range []string{"Relation:", "HDR:"} {
		if strings.Contains(output.String(), removed) {
			t.Fatalf("duplicate review output included %q: %q", removed, output.String())
		}
	}
	for index, trackerID := range []api.TrackerID{"ALPHA", "BETA"} {
		review := feedbackByTracker[index].Response.DuplicateReview
		if review == nil || review.TrackerID != trackerID || review.Decision != api.DupeDecisionAccepted {
			t.Fatalf("duplicate feedback for %s = %#v", trackerID, feedbackByTracker[index])
		}
	}
}

func TestCLIWorkflowProjectionOutputEnabledOnlyForDebugDetail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		configured string
		override   string
		debug      bool
		want       bool
	}{
		{name: "info", configured: "info"},
		{name: "warn", configured: "warn"},
		{name: "error", configured: "error"},
		{
			name:       "debug configured",
			configured: "debug",
			want:       true,
		},
		{
			name:       "trace override",
			configured: "info",
			override:   "trace",
			want:       true,
		},
		{
			name:       "debug mode fallback",
			configured: "info",
			debug:      true,
			want:       true,
		},
		{
			name:       "explicit info overrides debug mode",
			configured: "trace",
			override:   "info",
			debug:      true,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := cliWorkflowProjectionOutputEnabled(test.configured, test.override, test.debug); got != test.want {
				t.Fatalf("projection output enabled = %t, want %t", got, test.want)
			}
		})
	}
}

func TestCLICompositeLegacyAuthActionRequiresFreshAttempt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		kind api.RequiredActionKind
	}{
		{name: "authentication", kind: legacyTrackerAuthActionKind},
		{name: "unfinished two-factor", kind: legacyTrackerTwoFactorActionKind},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			session := &cliWorkflowSession{
				intent: cliWorkflowIntent{interaction: api.InteractionModeInteractive},
			}
			feedback, declined, err := session.collectCompositeUploadFeedback(
				context.Background(),
				nil,
				config.Config{},
				api.NopLogger{},
				api.RequiredAction{
					ID:               "action-auth-skip",
					Kind:             test.kind,
					WorkflowRevision: 4,
					TrackerID:        "ALPHA",
				},
			)
			if err == nil ||
				!strings.Contains(err.Error(), "outside the upload workflow") ||
				!strings.Contains(err.Error(), "fresh attempt") {
				t.Fatalf("legacy tracker auth error = %v", err)
			}
			if declined || feedback.Response.Kind != "" {
				t.Fatalf("legacy tracker auth feedback = %#v declined=%t", feedback, declined)
			}
		})
	}
}

func slicesEqual[T comparable](actual []T, expected []T) bool {
	if len(actual) != len(expected) {
		return false
	}
	for index := range actual {
		if actual[index] != expected[index] {
			return false
		}
	}
	return true
}

func TestCLICompositeTrackerFeedbackCollectsCurrentLateQuestionnaire(t *testing.T) {
	for _, test := range []struct{ tracker, key, previous, answer string }{{"GPW", "director_imdb", "", "nm0000123"}, {"PTP", "tags", "", "drama"}, {"SPD", "channel", "rejected-channel", "42"}} {
		t.Run(test.tracker, func(t *testing.T) {
			projection := api.TrackerReleaseProjection{
				TrackerID:            api.TrackerID(test.tracker),
				QuestionnaireAnswers: map[string]string{"retained": "saved", test.key: test.previous},
				Questionnaire: []api.TrackerQuestionnaireRequirement{{
					Key:   test.key,
					Kind:  "text",
					Label: test.key,
					Value: test.previous,
				}},
			}
			session := &cliWorkflowSession{
				streams:       cliIO{out: io.Discard},
				intent:        cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
				uploadRequest: api.Request{Trackers: []string{test.tracker}, TrackerQuestionnaireAnswers: map[string]map[string]string{test.tracker: {test.key: test.previous}}},
				current: releaseworkflow.CommandResult{
					Workflow: api.ReleaseWorkflow{ID: "workflow"},
					Media:    &api.MediaArtifactSet{Status: api.StageStatusBlocked},
					Projections: &api.TrackerReleaseProjectionSet{
						ID:          "projection",
						Revision:    3,
						Projections: []api.TrackerReleaseProjection{projection},
					},
					DryRun: &api.UploadDryRunResult{
						WorkflowID:    "workflow",
						ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projection", Revision: 3},
						Reports: []api.TrackerDryRunReport{{TrackerID: api.TrackerID(test.tracker), Questionnaire: []api.TrackerQuestionnaireRequirement{{
							Key:      test.key,
							Kind:     "text",
							Label:    test.key,
							Required: true,
						}}}},
					},
				},
			}
			feedback, declined, err := session.collectCompositeUploadFeedback(t.Context(), bufio.NewReader(strings.NewReader(test.answer+"\n")), config.Config{}, api.NopLogger{}, api.RequiredAction{Kind: api.RequiredActionAnswerQuestionnaire, TrackerID: api.TrackerID(test.tracker)})
			if err != nil || declined || feedback.Response.Questionnaire == nil {
				t.Fatalf("late questionnaire feedback=%+v declined=%t error=%v", feedback, declined, err)
			}
			answers := feedback.Response.Questionnaire.Answers
			if answers[test.key] == nil || *answers[test.key] != test.answer || answers["retained"] == nil || *answers["retained"] != "saved" {
				t.Fatalf("late required/corrected answer missing: %+v", answers)
			}
		})
	}
}

func TestCLITrackerQuestionnaireIgnoresStaleReportsAndOtherTrackers(t *testing.T) {
	current := releaseworkflow.CommandResult{
		Workflow: api.ReleaseWorkflow{ID: "workflow"},
		Projections: &api.TrackerReleaseProjectionSet{
			ID:          "projection",
			Revision:    3,
			Projections: []api.TrackerReleaseProjection{{TrackerID: "GPW", Questionnaire: []api.TrackerQuestionnaireRequirement{{Key: "director_imdb"}}}, {TrackerID: "OTHER", Questionnaire: []api.TrackerQuestionnaireRequirement{{Key: "other", Required: true}}}},
		},
		DryRun: &api.UploadDryRunResult{
			WorkflowID:    "workflow",
			ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projection", Revision: 2},
			Reports:       []api.TrackerDryRunReport{{TrackerID: "GPW", Questionnaire: []api.TrackerQuestionnaireRequirement{{Key: "director_imdb", Required: true}}}},
		},
	}
	selected := cliTrackerQuestionnaireProjection(current, "GPW")
	if len(selected.Projections) != 1 || selected.Projections[0].Questionnaire[0].Required {
		t.Fatalf("stale or unrelated questionnaire selected: %+v", selected)
	}
	current.DryRun.ProjectionSet.Revision = 3
	selected = cliTrackerQuestionnaireProjection(current, "GPW")
	if !selected.Projections[0].Questionnaire[0].Required || current.Projections.Projections[0].Questionnaire[0].Required {
		t.Fatal("late schema not detached from retained projection")
	}
}

func TestCLICompositeSequentialFeedbackUsesLatestQuestionnaireAuthority(t *testing.T) {
	for _, test := range []struct {
		name     string
		accepted map[string]string
		want     string
	}{
		{"corrected accepted answer", map[string]string{"no_english_subtitles": "no"}, "no"},
		{"cleared accepted answers", map[string]string{}, ""},
		{"legacy original request", nil, "yes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := &cliWorkflowSession{
				streams:       cliIO{out: io.Discard},
				intent:        cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
				uploadRequest: api.Request{Trackers: []string{"PTP"}, TrackerQuestionnaireAnswers: map[string]map[string]string{"PTP": {"no_english_subtitles": "yes"}}},
				current: releaseworkflow.CommandResult{
					Workflow: api.ReleaseWorkflow{ID: "workflow"},
					Projections: &api.TrackerReleaseProjectionSet{
						ID:          "projection",
						Revision:    3,
						Projections: []api.TrackerReleaseProjection{{TrackerID: "PTP", QuestionnaireAnswers: test.accepted}},
					},
					DryRun: &api.UploadDryRunResult{
						WorkflowID:    "workflow",
						ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projection", Revision: 3},
						Reports: []api.TrackerDryRunReport{{TrackerID: "PTP", Questionnaire: []api.TrackerQuestionnaireRequirement{{
							Key:      "tags",
							Kind:     "text",
							Label:    "Tags",
							Required: true,
						}}}},
					},
				},
			}
			feedback, _, err := session.collectCompositeTrackerFeedback(bufio.NewReader(strings.NewReader("drama\n")), api.RequiredAction{Kind: api.RequiredActionAnswerQuestionnaire, TrackerID: "PTP"}, api.ReleaseWorkflowUploadFeedback{})
			if err != nil {
				t.Fatal(err)
			}
			answers := feedback.Response.Questionnaire.Answers
			answer := answers["no_english_subtitles"]
			if (test.want == "" && answer != nil) || (test.want != "" && (answer == nil || *answer != test.want)) || answers["tags"] == nil || *answers["tags"] != "drama" {
				t.Fatalf("sequential feedback restored stale request: %+v", answers)
			}
		})
	}
}

func TestCLICompositeTrackerApprovalDefaults(t *testing.T) {
	t.Parallel()
	for _, mode := range []api.InteractionMode{api.InteractionModeInteractive, api.InteractionModeUnattendedConfirm, api.InteractionModeUnattended} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name          string
				decision      api.DupeDecision
				status        api.StageStatus
				complete      bool
				staff         bool
				reasons       []api.DupeReason
				matches       []api.DupeMatchProjection
				skipDupeCheck bool
				preflight     api.TrackerPreflightState
				input         string
				want          bool
			}{
				{
					name:     "clear Enter",
					decision: api.DupeDecisionNoMatch,
					status:   api.StageStatusCompleted,
					complete: true,
					input:    "\n",
					want:     true,
				},
				{
					name:     "clear Yes",
					decision: api.DupeDecisionNoMatch,
					status:   api.StageStatusCompleted,
					complete: true,
					input:    "y\n",
					want:     true,
				},
				{
					name:     "duplicate Enter",
					decision: api.DupeDecisionAccepted,
					status:   api.StageStatusCompleted,
					complete: true,
					input:    "\n",
				},
				{
					name:     "overridden duplicate Enter",
					decision: api.DupeDecisionIgnored,
					status:   api.StageStatusCompleted,
					complete: true,
					input:    "\n",
				},
				{
					name:     "incomplete search",
					decision: api.DupeDecisionNoMatch,
					status:   api.StageStatusCompleted,
					input:    "\n",
				},
				{
					name:     "failed check",
					decision: api.DupeDecisionSkipped,
					status:   api.StageStatusFailed,
					input:    "\n",
				},
				{
					name:      "skipped check",
					decision:  api.DupeDecisionSkipped,
					status:    api.StageStatusSkipped,
					preflight: api.TrackerPreflightStateReady,
					input:     "\n",
				},
				{
					name:          "explicit skip waiver",
					decision:      api.DupeDecisionSkipped,
					status:        api.StageStatusSkipped,
					skipDupeCheck: true,
					preflight:     api.TrackerPreflightStateReady,
					input:         "\n",
					want:          true,
				},
				{
					name:          "explicit skip preserves in-client block",
					decision:      api.DupeDecisionAccepted,
					status:        api.StageStatusCompleted,
					complete:      true,
					skipDupeCheck: true,
					preflight:     api.TrackerPreflightStateReady,
					matches: []api.DupeMatchProjection{{
						Name:     "Example.Release.2026.1080p-GRP",
						Reason:   "in_client",
						Relation: api.DupeRelationExactDuplicate,
					}},
					input: "\n",
				},
				{
					name:          "explicit skip preserves auth block",
					decision:      api.DupeDecisionSkipped,
					status:        api.StageStatusSkipped,
					skipDupeCheck: true,
					preflight:     api.TrackerPreflightStateActionRequired,
					input:         "\n",
				},
				{
					name:          "explicit skip preserves failed check",
					decision:      api.DupeDecisionSkipped,
					status:        api.StageStatusFailed,
					skipDupeCheck: true,
					preflight:     api.TrackerPreflightStateReady,
					input:         "\n",
				},
				{
					name:     "staff token",
					decision: api.DupeDecisionNoMatch,
					status:   api.StageStatusCompleted,
					complete: true,
					staff:    true,
					input:    "\n",
				},
				{
					name:     "review reasons",
					decision: api.DupeDecisionNoMatch,
					status:   api.StageStatusCompleted,
					complete: true,
					reasons:  []api.DupeReason{{Code: "source_review", Message: "Verify source eligibility."}},
					input:    "\n",
				},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var output strings.Builder
					session := &cliWorkflowSession{
						intent:        cliWorkflowIntent{interaction: mode},
						streams:       cliIO{out: &output},
						uploadRequest: api.Request{SkipDupeCheck: tc.skipDupeCheck},
						current: releaseworkflow.CommandResult{
							Projections: &api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
								TrackerID:         "EXAMPLE",
								UploadReleaseName: "Example.Release.2026.1080p-GRP",
								UploadReady:       true,
								DupeReady:         true,
								Readiness:         api.ReadinessStatusReady,
								EditionFeatures:   []api.TrackerEditionFeature{{Label: "With Commentary", Selected: true}},
							}}},
							Dupes: &api.DupeAssessment{SkipRemote: tc.skipDupeCheck, Results: []api.TrackerDupeAssessment{{
								TrackerID:          "EXAMPLE",
								Decision:           tc.decision,
								Status:             tc.status,
								Search:             api.DupeSearchEvidence{Complete: tc.complete},
								RequiresStaffToken: tc.staff,
								ReviewReasons:      tc.reasons,
								Matches:            tc.matches,
							}}},
						},
					}
					if tc.preflight != "" {
						session.current.Preflight = &api.TrackerPreflightAssessment{
							Results: []api.TrackerPreflightResult{{TrackerID: "EXAMPLE", State: tc.preflight}},
						}
					}
					action := api.RequiredAction{
						ID:               "approval-default",
						Kind:             api.RequiredActionApproveTrackers,
						WorkflowRevision: 7,
						Options:          []api.RequiredActionOption{{Value: "EXAMPLE"}},
					}
					var reader *bufio.Reader
					if mode != api.InteractionModeUnattended {
						reader = bufio.NewReader(strings.NewReader(tc.input))
					}
					feedback, declined, err := session.collectCompositeUploadFeedback(t.Context(), reader, config.Config{}, api.NopLogger{}, action)
					if err != nil || declined == tc.want {
						t.Fatalf("tracker approval: declined=%t err=%v output=%s", declined, err, output.String())
					}
					if tc.want {
						if feedback.Action.ID != action.ID || feedback.Action.WorkflowRevision != 7 ||
							feedback.Response.TrackerApproval == nil || !feedback.Response.TrackerApproval.Confirmed ||
							!slices.Equal(feedback.Response.TrackerApproval.TrackerIDs, []api.TrackerID{"EXAMPLE"}) {
							t.Fatalf("tracker approval lost exact authority: %+v", feedback)
						}
					} else if feedback.Response.TrackerApproval != nil {
						t.Fatal("declining all trackers produced upload authority")
					}
					if mode == api.InteractionModeUnattended {
						if strings.Contains(output.String(), "[Y/n]") || strings.Contains(output.String(), "[y/N]") {
							t.Fatalf("unattended approval prompted: %s", output.String())
						}
					} else if !strings.Contains(output.String(), map[bool]string{true: "[Y/n]", false: "[y/N]"}[tc.want]) {
						t.Fatalf("tracker approval displayed wrong default: %s", output.String())
					}
				})
			}
		})
	}
}

func TestCLICompositeDebugTrackerApprovalIncludesDuplicateCandidates(t *testing.T) {
	for _, mode := range []api.InteractionMode{api.InteractionModeInteractive, api.InteractionModeUnattendedConfirm, api.InteractionModeUnattended} {
		t.Run(string(mode), func(t *testing.T) {
			var output strings.Builder
			session := &cliWorkflowSession{
				intent:  cliWorkflowIntent{interaction: mode},
				streams: cliIO{out: &output},
				current: releaseworkflow.CommandResult{
					Projections: &api.TrackerReleaseProjectionSet{
						ExecutionMode: api.WorkflowExecutionModeDebug,
						Projections: []api.TrackerReleaseProjection{
							{
								TrackerID:         "ALPHA",
								UploadReleaseName: "Example.Release.2026-GRP",
								Readiness:         api.ReadinessStatusReady,
								UploadReady:       true,
							},
							{
								TrackerID:         "BETA",
								UploadReleaseName: "Example.Release.2026-GRP",
								Readiness:         api.ReadinessStatusBlocked,
								DiagnosticReady:   true,
							},
						},
					},
					Dupes: &api.DupeAssessment{Results: []api.TrackerDupeAssessment{
						{
							TrackerID: "ALPHA",
							Decision:  api.DupeDecisionAccepted,
							Status:    api.StageStatusCompleted,
							Matches:   []api.DupeMatchProjection{{Reason: "in_client"}},
						},
						{
							TrackerID: "BETA",
							Decision:  api.DupeDecisionAccepted,
							Status:    api.StageStatusCompleted,
						},
					}},
				},
			}
			action := api.RequiredAction{
				ID:               "debug-approval",
				Kind:             api.RequiredActionApproveTrackers,
				WorkflowRevision: 7,
				Options:          []api.RequiredActionOption{{Value: "ALPHA"}, {Value: "BETA"}},
			}
			input := bufio.NewReader(strings.NewReader("n\nn\n"))
			feedback, declined, err := session.collectCompositeUploadFeedback(t.Context(), input, config.Config{}, api.NopLogger{}, action)
			if err != nil || declined || feedback.Response.TrackerApproval == nil ||
				!slices.Equal(feedback.Response.TrackerApproval.TrackerIDs, []api.TrackerID{"ALPHA", "BETA"}) {
				t.Fatalf("debug excluded diagnostic candidates: feedback=%+v declined=%t err=%v", feedback.Response, declined, err)
			}
			if remaining, _ := io.ReadAll(input); string(remaining) != "n\nn\n" {
				t.Fatal("debug requested upload approval instead of preparing diagnostic candidates")
			}
			if !strings.Contains(output.String(), "Tracker: ALPHA") || !strings.Contains(output.String(), "Tracker: BETA") {
				t.Fatal("debug hid the retained duplicate evidence")
			}
		})
	}
}

func TestCLICompositeTargetReviewWithoutCandidates(t *testing.T) {
	var output strings.Builder
	session := &cliWorkflowSession{streams: cliIO{out: &output}, current: releaseworkflow.CommandResult{Dupes: &api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
		TrackerID:     "EXAMPLE",
		Decision:      api.DupeDecisionPending,
		Search:        api.DupeSearchEvidence{Complete: true},
		ReviewReasons: []api.DupeReason{{Code: "source_review", Message: "Verify source eligibility."}},
	}}}}}
	feedback, declined, err := session.collectCompositeDuplicateFeedback(bufio.NewReader(strings.NewReader("y\n")), api.RequiredAction{TrackerID: "EXAMPLE"}, api.ReleaseWorkflowUploadFeedback{})
	if err != nil || declined {
		t.Fatalf("collect target review: %v", err)
	}
	if feedback.Response.DuplicateReview == nil || feedback.Response.DuplicateReview.Decision != api.DupeDecisionIgnored {
		t.Fatalf("missing bound duplicate feedback: %#v", feedback)
	}
	if !strings.Contains(output.String(), "Policy review: Verify source eligibility.") || !strings.Contains(output.String(), "Acknowledge incomplete/manual policy evidence") || strings.Contains(output.String(), "Duplicate candidates:") {
		t.Fatalf("target review output: %s", output.String())
	}
}

func TestCLICompositeStaffTokenConfirmation(t *testing.T) {
	for _, answer := range []string{"y\n", "n\n", "\n"} {
		var output strings.Builder
		session := &cliWorkflowSession{streams: cliIO{out: &output}, current: releaseworkflow.CommandResult{Dupes: &api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
			TrackerID:          "EXAMPLE",
			Decision:           api.DupeDecisionPending,
			RequiresStaffToken: true,
		}}}},
		}
		feedback, _, err := session.collectCompositeDuplicateFeedback(
			bufio.NewReader(strings.NewReader(answer)),
			api.RequiredAction{TrackerID: "EXAMPLE"},
			api.ReleaseWorkflowUploadFeedback{},
		)
		if err != nil {
			t.Fatal(err)
		}
		review := feedback.Response.DuplicateReview
		if review.StaffTokenConfirmed != (answer == "y\n") || (review.Decision == api.DupeDecisionIgnored) != review.StaffTokenConfirmed {
			t.Fatalf("answer %q: %+v", answer, review)
		}
		if !strings.Contains(output.String(), "appropriate staff-issued EXAMPLE token") {
			t.Fatal("missing explicit token prompt")
		}
	}
}

func TestCLICompositeDuplicateComparisonIsOptional(t *testing.T) {
	for _, test := range []struct {
		name, input string
		compare     bool
	}{
		{"keep duplicate decision", "n\nn\n", false},
		{"review evidence", "y\nreviewed\n", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := &cliWorkflowSession{
				streams:       cliIO{out: io.Discard},
				intent:        cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
				uploadRequest: api.Request{Trackers: []string{"LST"}},
				current: releaseworkflow.CommandResult{
					Workflow: api.ReleaseWorkflow{ID: "workflow"},
					Projections: &api.TrackerReleaseProjectionSet{
						ID:          "projection",
						Revision:    1,
						Projections: []api.TrackerReleaseProjection{{TrackerID: "LST"}},
					},
					Dupes: &api.DupeAssessment{
						WorkflowID:    "workflow",
						ProjectionSet: api.TrackerReleaseProjectionSetRef{ID: "projection", Revision: 1},
						Results: []api.TrackerDupeAssessment{{
							TrackerID: "LST",
							Decision:  api.DupeDecisionPending,
							Questionnaire: []api.TrackerQuestionnaireRequirement{{
								Key:     "candidate-bound",
								Kind:    "select",
								Label:   "Comparison",
								Options: []string{"unknown", "reviewed"},
							}},
						}},
					},
				},
			}
			feedback, declined, err := session.collectCompositeDuplicateFeedback(bufio.NewReader(strings.NewReader(test.input)), api.RequiredAction{Kind: api.RequiredActionReviewDuplicates, TrackerID: "LST"}, api.ReleaseWorkflowUploadFeedback{})
			if err != nil || declined {
				t.Fatalf("feedback=%+v declined=%t error=%v", feedback, declined, err)
			}
			if test.compare {
				if feedback.Response.Questionnaire == nil || *feedback.Response.Questionnaire.Answers["candidate-bound"] != "reviewed" || feedback.Response.DuplicateReview != nil {
					t.Fatalf("comparison became duplicate approval: %+v", feedback)
				}
			} else if feedback.Response.DuplicateReview == nil || feedback.Response.DuplicateReview.Decision != api.DupeDecisionAccepted || feedback.Response.Questionnaire != nil {
				t.Fatalf("ordinary duplicate decision changed: %+v", feedback)
			}
		})
	}
}

func TestCLISharedModifiedReleaseConfirmationSubmitsOneDecision(t *testing.T) {
	for _, test := range []struct {
		name, input string
		mode        api.InteractionMode
		want        bool
		prompt      bool
	}{
		{"yes", "y\n", api.InteractionModeInteractive, true, true},
		{"no", "n\n", api.InteractionModeInteractive, false, true},
		{"unattended", "", api.InteractionModeUnattended, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			session := &cliWorkflowSession{intent: cliWorkflowIntent{interaction: test.mode}, streams: cliIO{out: &output}}
			action := api.RequiredAction{
				Kind:        api.RequiredActionAuthorizeRules,
				ReleaseRule: "modified_release",
				Prompt:      "Verify source provenance for all selected trackers?",
			}
			feedback, declined, err := session.collectCompositeRuleOverrideFeedback(bufio.NewReader(strings.NewReader(test.input)), action, api.ReleaseWorkflowUploadFeedback{})
			if err != nil || declined || feedback.Response.RuleAuthorization == nil || feedback.Response.RuleAuthorization.Confirmed != test.want {
				t.Fatalf("shared answer=%#v declined=%v error=%v", feedback, declined, err)
			}
			wantPrompts := 0
			if test.prompt {
				wantPrompts = 1
			}
			if got := strings.Count(output.String(), action.Prompt); got != wantPrompts {
				t.Fatalf("prompts=%d, want %d", got, wantPrompts)
			}
		})
	}
}

func TestPrintCLIClientTorrentsWarnsWhenIncompleteWithoutMatches(t *testing.T) {
	var output bytes.Buffer
	printCLIClientTorrents(&output, "Client torrents", &api.ClientTorrentSources{SearchIncomplete: true})
	if !strings.Contains(output.String(), "Some clients or torrents could not be checked.") {
		t.Fatalf("incomplete search lost its warning: %q", output.String())
	}
}

func TestPrintCLIClientTorrentsShowsPieceSizeLinksAndReuseIssues(t *testing.T) {
	var output bytes.Buffer
	printCLIClientTorrents(&output, "Client torrents", &api.ClientTorrentSources{Groups: []api.ClientTorrentGroup{
		{
			Status:   api.TorrentSourceSizeMatched,
			Reusable: true,
			Torrents: []api.ClientTorrentLocation{{
				Client:      "qui",
				Name:        "Example.Release.2026.mkv",
				InfoHash:    "aaaa",
				PieceLength: 1 << 24,
				DataLink:    api.TorrentDataHardlink,
				Reusable:    true,
				Selected:    true,
			}},
		},
		{
			Status: api.TorrentSourceSizeMatched,
			Torrents: []api.ClientTorrentLocation{{
				Client:      "qui",
				Name:        "Example.Release.2026.DD5.1-GRP.mkv",
				InfoHash:    "bbbb",
				PieceLength: 1 << 19,
				DataLink:    api.TorrentDataSymlink,
				ReuseIssue:  `file name differs (selected → torrent): "Release  2026" → "Release 2026", the torrent omits a space`,
			}},
		},
	}})
	want := strings.Join([]string{
		"Client torrents",
		"  Matching the selected files (reusable):",
		"    * Example.Release.2026.mkv on qui (aaaa; piece 16 MiB; hardlink of the selected source)",
		"  Matching the selected files (not reusable):",
		"    - Example.Release.2026.DD5.1-GRP.mkv on qui (bbbb; piece 0.5 MiB; symlink to the selected source; " +
			`not reusable: file name differs (selected → torrent): "Release  2026" → "Release 2026", the torrent omits a space)`,
		"",
	}, "\n")
	if output.String() != want {
		t.Fatalf("output =\n%s\nwant:\n%s", output.String(), want)
	}
}
