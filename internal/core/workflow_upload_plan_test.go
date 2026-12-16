// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/go-torrent/bencode"
	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrentclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

type dryRunClientService struct {
	subjects   []api.ClientSubject
	injections []api.TorrentResult
	searches   int
	injectErr  error
}

type workflowUploadResolverFixed struct {
	subject api.UploadSubject
}

func (f workflowUploadResolverFixed) ResolveUploadSubject(context.Context, api.UploadSubjectInput) (api.UploadSubject, error) {
	return f.subject, nil
}

type workflowTorrentServiceCapture struct {
	subject api.TorrentSubject
	result  api.TorrentResult
	calls   int
}

type workflowSubmissionFenceRepositoryFake struct {
	records map[string]api.SubmissionFenceRecord
}

func (f workflowSubmissionFenceRepositoryFake) LoadSubmissionFence(
	_ context.Context,
	identity api.SubmissionContentIdentity,
	site string,
) (api.SubmissionFenceRecord, error) {
	record, ok := f.records[identity.Digest+"|"+site]
	if !ok {
		return api.SubmissionFenceRecord{}, api.ErrSubmissionFenceNotFound
	}
	return record, nil
}

type workflowSubmissionTrackerRegistryFake map[string]trackers.Descriptor

func (f workflowSubmissionTrackerRegistryFake) LookupDescriptor(name string) (trackers.Descriptor, bool) {
	descriptor, ok := f[strings.ToUpper(strings.TrimSpace(name))]
	return descriptor, ok
}

func (f *workflowTorrentServiceCapture) Create(_ context.Context, subject api.TorrentSubject) (api.TorrentResult, error) {
	f.subject = subject
	f.calls++
	if f.result.Path == "" && len(f.result.SkippedTrackers) == 0 {
		return api.TorrentResult{Path: "prepared.torrent"}, nil
	}
	return f.result, nil
}

func (s *dryRunClientService) Inject(_ context.Context, subject api.ClientSubject, torrent api.TorrentResult) error {
	s.subjects = append(s.subjects, subject)
	s.injections = append(s.injections, torrent)
	return s.injectErr
}

func (*dryRunClientService) InjectionDestinationFingerprint(api.ClientSubject, api.TorrentResult) (api.WorkflowFingerprint, error) {
	return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
}

func (s *dryRunClientService) SearchPathedTorrents(context.Context, api.ClientSubject) (api.ClientSearchResult, error) {
	s.searches++
	return api.ClientSearchResult{}, nil
}

type workflowRetainedUploadPlanFake struct {
	preparations []trackers.RetainedTrackerPreparation
	resolved     map[string]trackers.RetainedTrackerPreparation
	results      []trackers.RetainedTrackerResult
}

func (f *workflowRetainedUploadPlanFake) Preparations() []trackers.RetainedTrackerPreparation {
	return append([]trackers.RetainedTrackerPreparation(nil), f.preparations...)
}

func (f *workflowRetainedUploadPlanFake) ResolveAction(
	_ context.Context,
	trackerID string,
	_ api.RequiredActionKind,
	_ bool,
) (trackers.RetainedTrackerPreparation, error) {
	if preparation, ok := f.resolved[trackerID]; ok {
		return preparation, nil
	}
	for _, preparation := range f.preparations {
		if strings.EqualFold(preparation.Tracker, trackerID) {
			return preparation, nil
		}
	}
	return trackers.RetainedTrackerPreparation{}, trackers.ErrPlanActionUnavailable
}

func (f *workflowRetainedUploadPlanFake) Execute(context.Context) ([]trackers.RetainedTrackerResult, error) {
	return append([]trackers.RetainedTrackerResult(nil), f.results...), nil
}

func (f *workflowRetainedUploadPlanFake) ExecuteSelected(
	_ context.Context,
	trackerIDs []string,
) ([]trackers.RetainedTrackerResult, error) {
	selected := make(map[string]struct{}, len(trackerIDs))
	for _, trackerID := range trackerIDs {
		selected[strings.ToUpper(strings.TrimSpace(trackerID))] = struct{}{}
	}
	results := make([]trackers.RetainedTrackerResult, 0, len(trackerIDs))
	for _, result := range f.results {
		if _, exists := selected[strings.ToUpper(strings.TrimSpace(result.Tracker))]; exists {
			results = append(results, result)
		}
	}
	return results, nil
}

func (*workflowRetainedUploadPlanFake) Release() error { return nil }

func TestWorkflowUploadExecutionResolveActionReprojectsResolvedPreparation(t *testing.T) {
	t.Parallel()

	torrentPath := filepath.Join(t.TempDir(), "Example.Release.2026.BTN-GRP.torrent")
	writeWorkflowRegisteredTorrent(t, torrentPath, "BTN")
	tests := []struct {
		name            string
		torrentPath     string
		wantStatus      api.StageStatus
		wantEligible    bool
		wantMessage     string
		wantArtifact    bool
		wantFailureCode api.OperationFailureCode
	}{
		{
			name:         "ready replacement",
			torrentPath:  torrentPath,
			wantStatus:   api.StageStatusReady,
			wantEligible: true,
			wantMessage:  "deferred",
			wantArtifact: true,
		},
		{
			name:            "missing exact torrent",
			wantStatus:      api.StageStatusFailed,
			wantMessage:     "not ready",
			wantFailureCode: api.OperationFailureMissingExactTorrent,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			execution := &workflowUploadExecution{
				plan: &workflowRetainedUploadPlanFake{preparations: []trackers.RetainedTrackerPreparation{{
					Tracker:     "BTN",
					TorrentPath: test.torrentPath,
					Preview: api.TrackerDryRunEntry{
						Payload: map[string]string{"name": "Revised upload name"},
					},
				}}},
				projections: map[api.TrackerID]api.TrackerReleaseProjection{
					"BTN": {TrackerID: "BTN"},
				},
				inputFingerprint: api.WorkflowFingerprint(strings.Repeat("a", 64)),
				trackers: []api.UploadPlanTracker{{
					TrackerID:              "BTN",
					Eligible:               true,
					Status:                 api.StageStatusReady,
					RequiredActions:        []api.RequiredAction{{Kind: api.RequiredActionResolveTrackerPreparation}},
					TorrentFingerprint:     api.WorkflowFingerprint(strings.Repeat("b", 64)),
					ClientInjectionStatus:  api.StageStatusFailed,
					ClientInjectionMessage: "stale client injection failure",
					ClientFailureCode:      api.OperationFailureDryRunClientInjection,
				}},
			}
			logger := &recordingMediaLogger{}
			resolved, err := execution.ResolveAction(
				logging.WithOperationLogger(t.Context(), logger),
				"BTN",
				api.RequiredActionResolveTrackerPreparation,
				false,
			)
			if err != nil {
				t.Fatalf("resolve tracker preparation: %v", err)
			}
			if !slices.ContainsFunc(logger.entries, func(entry mediaLogEntry) bool {
				return strings.Contains(entry.message, `"name":"Revised upload name"`)
			}) {
				t.Fatal("resolved payload was absent from operation diagnostics")
			}
			if resolved.Status != test.wantStatus || resolved.Eligible != test.wantEligible ||
				resolved.ClientInjectionStatus != api.StageStatusSkipped ||
				!strings.Contains(resolved.ClientInjectionMessage, test.wantMessage) || resolved.ClientFailureCode != "" ||
				(resolved.TorrentArtifactID != "") != test.wantArtifact || len(resolved.RequiredActions) != 0 {
				t.Fatalf("resolved tracker = %#v", resolved)
			}
			if test.wantFailureCode == "" {
				if len(resolved.Failures) != 0 {
					t.Fatalf("resolved tracker failures = %#v", resolved.Failures)
				}
			} else if len(resolved.Failures) != 1 || resolved.Failures[0].Failure.Code != test.wantFailureCode {
				t.Fatalf("resolved tracker failures = %#v", resolved.Failures)
			}
		})
	}
}

type workflowRetainedUploadServiceFake struct {
	blockedPreviews map[api.TrackerID]string
	payload         map[string]string
	questionnaires  map[api.TrackerID]*api.TrackerQuestionnaire
	projections     []api.TrackerReleaseProjection
	failures        map[api.TrackerID]trackers.TrackerFailure
	actions         map[api.TrackerID][]api.RequiredAction
	resolved        map[string]trackers.RetainedTrackerPreparation
	torrentPaths    map[api.TrackerID]string
	results         []trackers.RetainedTrackerResult
	subject         api.UploadSubject
	mode            api.WorkflowExecutionMode
}

func (f *workflowRetainedUploadServiceFake) PrepareRetainedUploadPlan(
	_ context.Context,
	subject api.UploadSubject,
	projections []api.TrackerReleaseProjection,
	mode api.WorkflowExecutionMode,
) (workflowRetainedUploadPlan, error) {
	f.subject = subject
	f.mode = mode
	f.projections = append([]api.TrackerReleaseProjection(nil), projections...)
	preparations := make([]trackers.RetainedTrackerPreparation, 0, len(projections))
	for _, projection := range projections {
		preparation := trackers.RetainedTrackerPreparation{
			Tracker: string(projection.TrackerID),
			Preview: api.TrackerDryRunEntry{
				Tracker:         string(projection.TrackerID),
				Status:          "ready",
				Payload:         f.payload,
				RequiredActions: append([]api.RequiredAction(nil), f.actions[projection.TrackerID]...),
				Questionnaire:   f.questionnaires[projection.TrackerID],
				EditionFeatures: slices.Clone(projection.EditionFeatures),
				Files: []api.TrackerDryRunFile{{
					Field:   "file_input",
					Path:    filepath.Join("preview", "must-not-drive-injection.torrent"),
					Present: true,
				}},
			},
		}
		if message := f.blockedPreviews[projection.TrackerID]; message != "" {
			preparation.Preview.Status, preparation.Preview.Message = "blocked", message
		}
		if torrentPath := f.torrentPaths[projection.TrackerID]; torrentPath != "" {
			preparation.TorrentPath = torrentPath
		}
		if failure, ok := f.failures[projection.TrackerID]; ok {
			preparation.Failure = &failure
		}
		preparations = append(preparations, preparation)
	}
	return &workflowRetainedUploadPlanFake{
		preparations: preparations,
		resolved:     f.resolved,
		results:      append([]trackers.RetainedTrackerResult(nil), f.results...),
	}, nil
}

func TestSanitizeWorkflowUploadPreviewPreservesSemanticsWithoutSecretsOrPaths(t *testing.T) {
	t.Parallel()

	encodedAttachment := base64.StdEncoding.EncodeToString([]byte("https://tracker.example/announce?passkey=private"))
	endpoint, fields, files := sanitizeWorkflowUploadPreview(api.TrackerDryRunEntry{
		Endpoint: "https://tracker.example/upload?api_token=private#fragment",
		Payload: map[string]string{
			"api_token":   "private",
			"name":        "Example.Release.2026.REVIEWED-GRP",
			"poster":      "https://images.example/poster.jpg?signature=private",
			"torrent":     "C:\\private\\Example.Release.2026.torrent",
			"file":        encodedAttachment,
			"source_path": "C:\\private\\Example.Release.2026.mkv",
		},
		Files: []api.TrackerDryRunFile{{Field: "file", Present: true}, {
			Field:   "torrent",
			Path:    "C:\\private\\Example.Release.2026.torrent",
			Present: true,
		}},
	})
	if endpoint != "https://tracker.example/upload" {
		t.Fatalf("sanitized endpoint = %q", endpoint)
	}
	values := make(map[string]string, len(fields))
	for _, field := range fields {
		values[field.Key] = field.Value
	}
	if values["api_token"] != "[redacted]" || values["torrent"] != "[attachment]" || values["file"] != "[attachment]" ||
		values["source_path"] != "[private path]" || values["name"] != "Example.Release.2026.REVIEWED-GRP" || values["poster"] != "https://images.example/poster.jpg" {
		t.Fatalf("sanitized fields = %#v", fields)
	}
	if len(files) != 2 || files[0].Field != "file" || !files[0].Present || files[1].Field != "torrent" || !files[1].Present {
		t.Fatalf("sanitized files = %#v", files)
	}
	for _, value := range []string{endpoint, values["api_token"], values["torrent"], values["poster"], values["file"], values["source_path"]} {
		if value == "private" || strings.Contains(value, "C:\\private") || strings.Contains(value, "signature=private") || strings.Contains(value, encodedAttachment) {
			t.Fatalf("sanitized preview exposed private material: %q", value)
		}
	}
}

func TestWorkflowUploadPlanFingerprintChangesWithReviewedDependency(t *testing.T) {
	t.Parallel()

	builder := workflowUploadPlanBuilder{}
	projections := api.TrackerReleaseProjectionSet{
		ID:                "projections-1",
		Revision:          1,
		InputFingerprint:  workflowTestFingerprint(t, "projection"),
		PolicyFingerprint: workflowTestFingerprint(t, "projection-policy"),
	}
	dupes := api.DupeAssessment{
		ID:               "dupes-1",
		Revision:         2,
		InputFingerprint: workflowTestFingerprint(t, "dupes"),
	}
	media := api.MediaArtifactSet{
		ID:                 "media-1",
		Revision:           3,
		CaptureFingerprint: workflowTestFingerprint(t, "media"),
	}
	descriptions := api.DescriptionSet{
		ID:               "descriptions-1",
		Revision:         4,
		InputFingerprint: workflowTestFingerprint(t, "descriptions"),
	}
	first, err := builder.Fingerprint(context.Background(), projections, dupes, media, descriptions, releaseworkflow.UploadPlanBuildOptions{})
	if err != nil {
		t.Fatalf("fingerprint upload plan: %v", err)
	}
	policyChangedProjections := projections
	policyChangedProjections.PolicyFingerprint = workflowTestFingerprint(t, "changed-projection-policy")
	policyChanged, err := builder.Fingerprint(
		context.Background(),
		policyChangedProjections,
		dupes,
		media,
		descriptions,
		releaseworkflow.UploadPlanBuildOptions{},
	)
	if err != nil {
		t.Fatalf("fingerprint changed projection policy: %v", err)
	}
	if first == policyChanged {
		t.Fatal("upload plan fingerprint ignored projection policy")
	}
	dupes.Revision++
	changed, err := builder.Fingerprint(context.Background(), projections, dupes, media, descriptions, releaseworkflow.UploadPlanBuildOptions{})
	if err != nil {
		t.Fatalf("fingerprint changed upload plan: %v", err)
	}
	if first == changed {
		t.Fatal("upload plan fingerprint ignored duplicate revision")
	}
	options := releaseworkflow.UploadPlanBuildOptions{
		TrackerIDs:           []api.TrackerID{"ALPHA"},
		TrackerApproval:      &api.TrackerApprovalSnapshotRef{ID: "approval-1", Revision: 5},
		AuthorityFingerprint: workflowTestFingerprint(t, "approval-authority"),
	}
	authorityFirst, err := builder.Fingerprint(context.Background(), projections, dupes, media, descriptions, options)
	if err != nil {
		t.Fatalf("fingerprint authorized upload plan: %v", err)
	}
	options.AuthorityFingerprint = workflowTestFingerprint(t, "changed-approval-authority")
	authorityChanged, err := builder.Fingerprint(context.Background(), projections, dupes, media, descriptions, options)
	if err != nil {
		t.Fatalf("fingerprint changed upload authority: %v", err)
	}
	if authorityFirst == authorityChanged {
		t.Fatal("upload plan fingerprint ignored tracker authority")
	}
}

func TestDryRunClientInjectionReportsAggregateTerminalProgress(t *testing.T) {
	t.Parallel()

	torrentPath := filepath.Join(t.TempDir(), "Example.Release.2026.ALPHA-GRP.torrent")
	if err := os.WriteFile(torrentPath, []byte("exact tracker torrent"), 0o600); err != nil {
		t.Fatalf("write exact tracker torrent: %v", err)
	}
	updates := make([]api.WorkflowProgressUpdate, 0, 2)
	ctx := api.WithWorkflowProgressReporter(context.Background(), func(update api.WorkflowProgressUpdate) {
		updates = append(updates, update)
	})
	clientService := &dryRunClientService{}
	projection := api.TrackerReleaseProjection{TrackerID: "ALPHA", DisplayName: "Alpha"}

	status, _, _, err := injectWorkflowDryRunClient(
		ctx,
		clientService,
		api.ClientSubject{},
		projection,
		torrentPath,
		2,
		4, "", "",
	)
	if err != nil {
		t.Fatalf("inject dry-run client: %v", err)
	}
	if status != api.StageStatusCompleted {
		t.Fatalf("client injection status=%s", status)
	}
	if len(updates) != 2 {
		t.Fatalf("client injection progress = %#v", updates)
	}
	if updates[0].Status != api.StageStatusRunning || updates[0].Completed != 2 || updates[0].Total != 4 {
		t.Fatalf("running client injection progress = %#v", updates[0])
	}
	if updates[1].Status != api.StageStatusCompleted || updates[1].Completed != 3 || updates[1].Total != 4 {
		t.Fatalf("terminal client injection progress = %#v", updates[1])
	}
}

func TestDryRunClientInjectionPreservesFailureRecovery(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		err      error
		code     api.OperationFailureCode
		recovery api.OperationRecovery
	}{
		{
			name:     "live-test rejection",
			err:      fmt.Errorf("client policy: %w", api.ErrLiveTestMutationDisabled),
			code:     api.OperationFailureLiveTestMutationDisabled,
			recovery: api.OperationRecoveryNone,
		},
		{
			name:     "client failure",
			err:      errors.New("client unavailable"),
			code:     api.OperationFailureDryRunClientInjection,
			recovery: api.OperationRecoveryRetry,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			torrentPath := filepath.Join(t.TempDir(), "Example.Release.2026.torrent")
			if err := os.WriteFile(torrentPath, []byte("exact tracker torrent"), 0o600); err != nil {
				t.Fatalf("write exact tracker torrent: %v", err)
			}
			status, message, code, err := injectWorkflowDryRunClient(
				t.Context(), &dryRunClientService{injectErr: test.err}, api.ClientSubject{},
				api.TrackerReleaseProjection{TrackerID: "ALPHA"}, torrentPath, 0, 1, "", "",
			)
			if err != nil || status != api.StageStatusFailed || code != test.code {
				t.Fatalf("injection status=%s code=%s err=%v", status, code, err)
			}
			failure := workflowDryRunClientFailure("ALPHA", code, message)
			if failure.Failure.Recovery != test.recovery {
				t.Fatalf("failure recovery=%s, want %s", failure.Failure.Recovery, test.recovery)
			}
			if code == api.OperationFailureLiveTestMutationDisabled && failure.Failure.Operation != api.OperationKindClientInjection {
				t.Fatalf("live-test rejection operation=%s", failure.Failure.Operation)
			}
		})
	}
}

func TestWorkflowDryRunClientFailureRetainsReconciliationIdentity(t *testing.T) {
	t.Parallel()

	failure := workflowDryRunClientFailure(
		"ALPHA",
		api.OperationFailureUnknownOutcome,
		"Client injection outcome is unknown.",
	)
	if failure.Failure.Operation != api.OperationKindClientInjection ||
		failure.Failure.Recovery != api.OperationRecoveryConfirm ||
		failure.Resource != "dry-run:ALPHA" {
		t.Fatalf("unknown client effect failure = %#v", failure)
	}
}

func TestWorkflowUploadPlanPassesSavedClientTorrentForValidation(t *testing.T) {
	t.Parallel()

	clientTorrent := "C:\\client\\BT_backup\\example.torrent"
	clientInfoHash := "0123456789abcdef0123456789abcdef01234567"
	torrents := &workflowTorrentServiceCapture{}
	builder := workflowUploadPlanBuilder{
		resolver: workflowUploadResolverFixed{subject: api.UploadSubject{
			SourcePath:                "C:\\media\\Example.Release.2026.mkv",
			InfoHash:                  clientInfoHash,
			ClientTorrentPath:         clientTorrent,
			ClientTorrentDataVerified: true,
		}},
		trackers: &workflowRetainedUploadServiceFake{},
		torrents: torrents,
	}
	_, execution, err := builder.Build(
		context.Background(),
		api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
			TrackerID:   "PTP",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		}}},
		api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
			TrackerID: "PTP",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		}}},
		workflowDupePrivateEvidence{},
		api.MediaArtifactSet{},
		workflowMediaPrivateArtifacts{},
		api.DescriptionSet{},
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	if torrents.subject.ClientTorrentPath != clientTorrent {
		t.Fatalf("client torrent path=%q, want %q", torrents.subject.ClientTorrentPath, clientTorrent)
	}
	if torrents.subject.ClientTorrentInfoHash != clientInfoHash {
		t.Fatalf("client torrent infohash=%q, want %q", torrents.subject.ClientTorrentInfoHash, clientInfoHash)
	}
	if !torrents.subject.ClientTorrentDataVerified {
		t.Fatal("client torrent verification evidence was not propagated")
	}
}

func TestWorkflowUploadPlanDerivesSubmissionContentIdentityForActiveInput(t *testing.T) {
	t.Parallel()

	source := filepath.Join(t.TempDir(), "Example.Release.2026.mkv")
	contents := []byte("verified release bytes")
	if err := os.WriteFile(source, contents, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	digest := sha256.Sum256(contents)
	inspection, err := preparedrelease.VerifyInputSource(t.Context(), api.PrepareInput{SourcePath: source})
	if err != nil {
		t.Fatal(err)
	}
	verified := api.SourceContentIdentity{
		Version: api.SourceContentIdentityVersion,
		Digest:  strings.Repeat("a", 64),
		Files: []api.VerifiedSourceFile{{
			LocalPath: source,
			Size:      int64(len(contents)),
			SHA256:    hex.EncodeToString(digest[:]),
		}},
	}
	retained := &workflowRetainedUploadServiceFake{}
	builder := workflowUploadPlanBuilder{
		resolver: workflowUploadResolverFixed{subject: api.UploadSubject{
			SourcePath:     source,
			SourceIdentity: verified,
			SourceManifest: inspection.Manifest,
		}},
		trackers: retained,
		torrents: &workflowTorrentServiceCapture{},
	}
	ctx := api.WithActiveInputAuthority(context.Background(), api.ActiveInputAuthority{CoordinatorID: "coordinator", Fence: 1})
	_, execution, err := builder.Build(
		ctx,
		api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
			TrackerID:   "PTP",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		}}},
		api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
			TrackerID: "PTP",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		}}},
		workflowDupePrivateEvidence{},
		api.MediaArtifactSet{},
		workflowMediaPrivateArtifacts{},
		api.DescriptionSet{},
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	want, err := api.NewSubmissionContentIdentity(api.SubmissionContentScopeSingleFile, []api.SubmissionContentFile{{
		Size: int64(len(contents)), SHA256: hex.EncodeToString(digest[:]),
	}})
	if err != nil {
		t.Fatalf("derive expected identity: %v", err)
	}
	if retained.subject.SubmissionContentIdentity.Version != want.Version ||
		retained.subject.SubmissionContentIdentity.Digest != want.Digest ||
		retained.subject.SubmissionContentIdentity.Scope != want.Scope ||
		len(retained.subject.SubmissionContentIdentity.Files) != len(want.Files) ||
		retained.subject.SubmissionContentIdentity.Files[0] != want.Files[0] {
		t.Fatalf("submission content identity = %#v, want %#v", retained.subject.SubmissionContentIdentity, want)
	}
}

func TestWorkflowSubmissionContentIdentityRejectsTorrentOnlySource(t *testing.T) {
	t.Parallel()

	_, err := workflowSubmissionContentIdentity(api.TorrentSubject{
		SourcePath:                "C:/private/existing.torrent",
		ClientTorrentPath:         "C:/private/manual-selection.torrent",
		ClientTorrentDataVerified: true,
	}, api.SourceContentIdentity{
		Version: api.SourceContentIdentityVersion,
		Digest:  strings.Repeat("a", 64),
	})
	if err == nil || !strings.Contains(err.Error(), "scope is unavailable") {
		t.Fatalf("torrent-only submission scope error = %v", err)
	}
}

func TestWorkflowSubmissionHistoryFilterExcludesOnlyConfirmedTracker(t *testing.T) {
	t.Parallel()

	source := filepath.Join(t.TempDir(), "Example.Release.2026.mkv")
	contents := []byte("verified release bytes")
	if err := os.WriteFile(source, contents, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	digest := sha256.Sum256(contents)
	subject := api.UploadSubject{
		SourcePath: source,
		SourceIdentity: api.SourceContentIdentity{
			Version: api.SourceContentIdentityVersion,
			Digest:  strings.Repeat("a", 64),
			Files: []api.VerifiedSourceFile{{
				LocalPath: source,
				Size:      int64(len(contents)),
				SHA256:    hex.EncodeToString(digest[:]),
			}},
		},
	}
	identity, err := workflowSubmissionContentIdentity(workflowSubmissionTorrentSubject(subject), subject.SourceIdentity)
	if err != nil {
		t.Fatalf("submission identity: %v", err)
	}
	site, err := trackers.CanonicalSubmissionTrackerSite("PTP", "https://ptp.example.invalid/")
	if err != nil {
		t.Fatalf("tracker site: %v", err)
	}
	confirmedAt := time.Now().UTC()
	filter := workflowSubmissionHistoryFilter{
		fences: workflowSubmissionFenceRepositoryFake{records: map[string]api.SubmissionFenceRecord{
			identity.Digest + "|" + site: {Status: api.WorkflowEffectStatusSucceeded, ConfirmedAt: &confirmedAt},
		}},
		registry: workflowSubmissionTrackerRegistryFake{
			"PTP": {Name: "PTP", BaseURL: "https://ptp.example.invalid/"},
			"BTN": {Name: "BTN", BaseURL: "https://btn.example.invalid/"},
		},
	}
	remaining, exclusions, err := filter.FilterConfirmedSubmissions(context.Background(), subject, []api.TrackerID{"ptp", "BTN"})
	if err != nil {
		t.Fatalf("filter submissions: %v", err)
	}
	if len(remaining) != 1 || remaining[0] != "BTN" || len(exclusions) != 1 || exclusions[0].TrackerID != "PTP" ||
		exclusions[0].Reason != "already_uploaded" || !exclusions[0].ConfirmedAt.Equal(confirmedAt) {
		t.Fatalf("remaining=%#v exclusions=%#v", remaining, exclusions)
	}
}

func TestWorkflowSubmissionHistoryFilterRejectsUnknownAttempt(t *testing.T) {
	t.Parallel()

	source := filepath.Join(t.TempDir(), "Example.Release.2026.mkv")
	contents := []byte("verified release bytes")
	if err := os.WriteFile(source, contents, 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	digest := sha256.Sum256(contents)
	subject := api.UploadSubject{SourcePath: source, SourceIdentity: api.SourceContentIdentity{
		Version: api.SourceContentIdentityVersion,
		Digest:  strings.Repeat("a", 64),
		Files: []api.VerifiedSourceFile{{
			LocalPath: source,
			Size:      int64(len(contents)),
			SHA256:    hex.EncodeToString(digest[:]),
		}},
	}}
	identity, err := workflowSubmissionContentIdentity(workflowSubmissionTorrentSubject(subject), subject.SourceIdentity)
	if err != nil {
		t.Fatalf("submission identity: %v", err)
	}
	site, err := trackers.CanonicalSubmissionTrackerSite("PTP", "https://ptp.example.invalid/")
	if err != nil {
		t.Fatalf("tracker site: %v", err)
	}
	filter := workflowSubmissionHistoryFilter{
		fences: workflowSubmissionFenceRepositoryFake{records: map[string]api.SubmissionFenceRecord{
			identity.Digest + "|" + site: {Status: api.WorkflowEffectStatusUnknown},
		}},
		registry: workflowSubmissionTrackerRegistryFake{
			"PTP": {Name: "PTP", BaseURL: "https://ptp.example.invalid/"},
		},
	}
	_, _, err = filter.FilterConfirmedSubmissions(context.Background(), subject, []api.TrackerID{"PTP"})
	if !errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
		t.Fatalf("unknown submission fence error = %v", err)
	}
}

func TestWorkflowUploadPlanAppliesSkipIfRehashAndQueuesSharedBaseUsers(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	trackerTorrentPaths := map[api.TrackerID]string{
		"PTP": filepath.Join(tempDir, "ptp.torrent"),
		"HDB": filepath.Join(tempDir, "hdb.torrent"),
	}
	for _, torrentPath := range trackerTorrentPaths {
		if err := os.WriteFile(torrentPath, []byte("exact torrent"), 0o600); err != nil {
			t.Fatalf("write tracker torrent: %v", err)
		}
	}
	torrents := &workflowTorrentServiceCapture{result: api.TorrentResult{
		Path:             filepath.Join(tempDir, "base.torrent"),
		RehashedTrackers: []string{"PTP"},
		SkippedTrackers:  []string{"BTN"},
	}}
	trackerService := &workflowRetainedUploadServiceFake{torrentPaths: trackerTorrentPaths}
	builder := workflowUploadPlanBuilder{
		config: config.Config{
			TorrentCreation: config.TorrentCreationConfig{RehashCooldown: 10},
			Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{
				"BTN": {SkipIfRehash: true},
			}},
		},
		resolver: workflowUploadResolverFixed{subject: api.UploadSubject{SourcePath: filepath.Join(tempDir, "Example.Release.2026.mkv")}},
		trackers: trackerService,
		torrents: torrents,
	}
	projections := api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{
		{
			TrackerID:   "PTP",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		},
		{
			TrackerID:   "BTN",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		},
		{
			TrackerID:   "HDB",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		},
	}}
	dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{
		{
			TrackerID: "PTP",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "BTN",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "HDB",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
	}}
	plan, execution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		api.MediaArtifactSet{CaptureFingerprint: workflowTestFingerprint(t, "rehash-media")},
		workflowMediaPrivateArtifacts{},
		api.DescriptionSet{InputFingerprint: workflowTestFingerprint(t, "rehash-descriptions")},
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build rehash upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	if torrents.calls != 1 || !slices.Equal(torrents.subject.SkipIfRehashTrackers, []string{"BTN"}) {
		t.Fatal("torrent preparation did not receive the BTN skip policy exactly once")
	}
	if len(trackerService.projections) != 2 || trackerService.projections[0].TrackerID != "PTP" || trackerService.projections[1].TrackerID != "HDB" ||
		!slices.Equal(trackerService.subject.RehashedTrackers, []string{"PTP"}) {
		t.Fatalf("retained tracker projections = %#v", trackerService.projections)
	}
	if plan.Status != api.StageStatusReady || len(plan.Trackers) != 3 || plan.Trackers[1].TrackerID != "BTN" ||
		plan.Trackers[1].Status != api.StageStatusSkipped || plan.Trackers[1].Eligible {
		t.Fatalf("BTN skip plan = %#v", plan.Trackers)
	}
}

func TestWorkflowUploadPlanOmitsSkippedTrackersAndKeepsPreparationFailuresLocal(t *testing.T) {
	t.Parallel()

	service := &workflowRetainedUploadServiceFake{
		failures: map[api.TrackerID]trackers.TrackerFailure{
			"GAMMA": {
				Tracker: "GAMMA",
				Code:    "prepare",
				Message: "fixture preparation failed",
			},
			"DELTA": {
				Tracker: "DELTA",
				Code:    trackers.PreparationFailureCodeSkipped,
				Message: "fixture preparation skipped",
			},
		},
		actions: map[api.TrackerID][]api.RequiredAction{
			"ALPHA": {{Kind: api.RequiredActionAuthorizeRules, Prompt: "Confirm fixture upload."}},
		},
		torrentPaths: map[api.TrackerID]string{
			"ALPHA": filepath.Join(t.TempDir(), "Example.Release.2026.ALPHA-GRP.torrent"),
			"GAMMA": filepath.Join(t.TempDir(), "Example.Release.2026.GAMMA-GRP.torrent"),
			"DELTA": filepath.Join(t.TempDir(), "Example.Release.2026.DELTA-GRP.torrent"),
		},
	}
	for tracker, path := range service.torrentPaths {
		if err := os.WriteFile(path, []byte("exact torrent "+tracker), 0o600); err != nil {
			t.Fatalf("write %s torrent: %v", tracker, err)
		}
	}
	clientService := &dryRunClientService{}
	builder := workflowUploadPlanBuilder{
		resolver: &workflowDescriptionResolverFake{},
		trackers: service,
		clients:  clientService,
	}
	projections := api.TrackerReleaseProjectionSet{
		ExecutionMode: api.WorkflowExecutionModeNormal,
		ReleaseRef:    api.ReleaseRef{SourcePath: "C:\\media\\Example.Release.2026", Generation: 1},
		Projections: []api.TrackerReleaseProjection{
			{
				TrackerID:         "ALPHA",
				DisplayName:       "Alpha",
				UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
				EditionFeatures: []api.TrackerEditionFeature{{
					Label:    "With Commentary",
					Category: "Feature",
					Selected: true,
				}, {Label: "Remastered", Category: "Edition"}},
				Artifacts:   api.TrackerArtifactRequirements{Description: true},
				Readiness:   api.ReadinessStatusReady,
				UploadReady: true,
			},
			{
				TrackerID:         "BETA",
				DisplayName:       "Beta",
				UploadReleaseName: "Example.Release.2026.BETA-GRP",
				Artifacts:         api.TrackerArtifactRequirements{Description: true},
				Readiness:         api.ReadinessStatusReady,
				UploadReady:       true,
			},
			{
				TrackerID:         "GAMMA",
				DisplayName:       "Gamma",
				UploadReleaseName: "Example.Release.2026.GAMMA-GRP",
				Artifacts:         api.TrackerArtifactRequirements{Description: true},
				Readiness:         api.ReadinessStatusReady,
				UploadReady:       true,
			},
			{
				TrackerID:         "DELTA",
				DisplayName:       "Delta",
				UploadReleaseName: "Example.Release.2026.DELTA-GRP",
				Artifacts:         api.TrackerArtifactRequirements{Description: true},
				Readiness:         api.ReadinessStatusReady,
				UploadReady:       true,
			},
		},
	}
	dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{
		{
			TrackerID: "ALPHA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "BETA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "GAMMA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "DELTA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
	}}
	media := api.MediaArtifactSet{
		ID:                 "media-1",
		Revision:           1,
		CaptureFingerprint: workflowTestFingerprint(t, "media"),
		FailedHosts:        []string{"onlyimage"},
		Artifacts: []api.MediaArtifact{
			{
				ID:       "screenshot-1",
				Kind:     api.MediaArtifactScreenshot,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
			},
			{
				ID:       "menu-1",
				Kind:     api.MediaArtifactDVDMenu,
				Purpose:  api.ScreenshotPurposeMenu,
				Selected: true,
			},
			{
				ID:       "hosted-1",
				Kind:     api.MediaArtifactHostedImage,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
				Source:   "screenshot-1",
			},
			{
				ID:       "hosted-menu-1",
				Kind:     api.MediaArtifactHostedImage,
				Purpose:  api.ScreenshotPurposeMenu,
				Selected: true,
				Source:   "menu-1",
			},
		},
	}
	exactScreenshotPath := filepath.Join(t.TempDir(), "screen.png")
	exactMenuPath := filepath.Join(t.TempDir(), "menu.png")
	exactUpload := api.UploadedImageLink{
		ImagePath:  exactScreenshotPath,
		Host:       "imgbox",
		UsageScope: "global",
		RawURL:     "https://img.example/exact-screen.png",
	}
	exactMenuUpload := api.UploadedImageLink{
		ImagePath:  exactMenuPath,
		Host:       "imgbox",
		UsageScope: "global",
		RawURL:     "https://img.example/exact-menu.png",
	}
	privateMedia := workflowMediaPrivateArtifacts{
		Screenshots: []api.ScreenshotImage{{Path: exactScreenshotPath, Purpose: api.ScreenshotPurposeFinal}},
		DVDMenus: []api.DVDMenuCaptureImage{{
			Path: exactMenuPath, Purpose: api.ScreenshotPurposeMenu}},
		HostedImages: map[api.PublicResourceID]api.UploadedImageLink{
			"hosted-1":      exactUpload,
			"hosted-menu-1": exactMenuUpload,
		},
		HostedSources: map[api.PublicResourceID]api.PublicResourceID{
			"hosted-1":      "screenshot-1",
			"hosted-menu-1": "menu-1",
		},
	}
	descriptions := api.DescriptionSet{
		ID:               "descriptions-1",
		Revision:         1,
		InputFingerprint: workflowTestFingerprint(t, "descriptions"),
		Descriptions: []api.RenderedDescription{{
			GroupKey:   "alpha",
			TrackerIDs: []api.TrackerID{"ALPHA", "GAMMA", "DELTA"},
		}},
		TrackerResults: []api.DescriptionTrackerResult{
			{TrackerID: "ALPHA", Status: api.StageStatusCompleted},
			{
				TrackerID: "BETA",
				Status:    api.StageStatusSkipped,
				Message:   "BETA could not find an allowed screenshot host.",
			},
		},
	}

	plan, execution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		privateMedia,
		descriptions,
		api.DescriptionInstructions{ImageHost: api.ImageHostOverrides{FailedHosts: []string{"pixhost"}}},
		releaseworkflow.UploadPlanBuildOptions{DryRun: true},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build workflow upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	if plan.Status != api.StageStatusReady || len(plan.Trackers) != 3 {
		t.Fatalf("upload plan = %#v", plan)
	}
	if !slices.Equal(plan.Trackers[0].EditionFeatures, projections.Projections[0].EditionFeatures) {
		t.Fatal("upload plan lost the prepared edition/features catalogue")
	}
	if plan.ProjectionSet.ID != projections.ID || plan.Dupes.ID != dupes.ID || plan.Media == nil || plan.Media.ID != media.ID ||
		plan.Descriptions == nil || plan.Descriptions.ID != descriptions.ID {
		t.Fatalf("upload plan exact refs = %#v", plan)
	}
	if len(service.projections) != 3 || service.projections[0].TrackerID != "ALPHA" || service.projections[1].TrackerID != "GAMMA" ||
		service.projections[2].TrackerID != "DELTA" {
		t.Fatalf("retained upload projections = %#v", service.projections)
	}
	if service.subject.ImageHostOverrides.SkipUpload == nil || !*service.subject.ImageHostOverrides.SkipUpload {
		t.Fatalf("retained preparation allowed hidden image upload: %#v", service.subject.ImageHostOverrides)
	}
	if !slices.Equal(service.subject.ImageHostOverrides.FailedHosts, []string{"pixhost", "onlyimage"}) {
		t.Fatalf("upload preparation lost current media or caller host exclusions: %#v", service.subject.ImageHostOverrides)
	}
	if service.subject.ExactMedia == nil || len(service.subject.ExactMedia.Screenshots) != 1 ||
		service.subject.ExactMedia.Screenshots[0].Path != exactScreenshotPath ||
		len(service.subject.ExactMedia.ScreenshotUploads) != 1 ||
		service.subject.ExactMedia.ScreenshotUploads[0].RawURL != exactUpload.RawURL ||
		len(service.subject.ExactMedia.DVDMenus) != 1 ||
		service.subject.ExactMedia.DVDMenus[0].Path != exactMenuPath ||
		len(service.subject.ExactMedia.DVDMenuUploads) != 1 ||
		service.subject.ExactMedia.DVDMenuUploads[0].RawURL != exactMenuUpload.RawURL {
		t.Fatalf(
			"retained preparation exact media screenshots=%#v uploads=%#v",
			service.subject.ExactMedia,
			service.subject.ExactMedia,
		)
	}
	if !plan.Trackers[0].Eligible || plan.Trackers[0].Status != api.StageStatusReady {
		t.Fatalf("ready tracker = %#v", plan.Trackers[0])
	}
	if len(plan.Trackers[0].RequiredActions) != 1 || plan.Trackers[0].RequiredActions[0].Kind != api.RequiredActionAuthorizeRules {
		t.Fatalf("ready tracker actions = %#v", plan.Trackers[0].RequiredActions)
	}
	if plan.Trackers[0].PreparedOperationID == "" || plan.Trackers[0].TorrentArtifactID == "" ||
		plan.Trackers[0].TorrentFingerprint == "" {
		t.Fatalf("ready tracker exact private identities = %#v", plan.Trackers[0])
	}
	publicPlan, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal public upload plan: %v", err)
	}
	if strings.Contains(string(publicPlan), service.torrentPaths["ALPHA"]) || strings.Contains(string(publicPlan), "must-not-drive-injection") {
		t.Fatalf("public upload plan exposed private torrent authority: %s", publicPlan)
	}
	if plan.Trackers[0].ClientInjectionStatus != api.StageStatusCompleted || len(clientService.injections) != 1 ||
		clientService.injections[0].Tracker != "ALPHA" || clientService.injections[0].Path != service.torrentPaths["ALPHA"] {
		t.Fatalf("dry-run client injection: tracker=%#v injections=%#v", plan.Trackers[0], clientService.injections)
	}
	if plan.Trackers[1].TrackerID != "GAMMA" || plan.Trackers[1].Eligible || plan.Trackers[1].Status != api.StageStatusFailed ||
		plan.Trackers[1].ClientInjectionStatus != api.StageStatusSkipped || len(plan.Trackers[1].Warnings) != 1 ||
		plan.Trackers[1].Warnings[0] != "fixture preparation failed" {
		t.Fatalf("failed tracker = %#v", plan.Trackers[1])
	}
	if plan.Trackers[2].TrackerID != "DELTA" || plan.Trackers[2].Eligible || plan.Trackers[2].Status != api.StageStatusSkipped ||
		len(plan.Trackers[2].Warnings) != 1 || plan.Trackers[2].Warnings[0] != "fixture preparation skipped" {
		t.Fatalf("skipped tracker = %#v", plan.Trackers[2])
	}

	noSeedPlan, noSeedExecution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		privateMedia,
		descriptions,
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{DryRun: true, NoSeed: true},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build no-seed workflow upload plan: %v", err)
	}
	defer func() { _ = noSeedExecution.Release() }()
	if len(clientService.injections) != 1 || noSeedPlan.Trackers[0].ClientInjectionStatus != api.StageStatusSkipped {
		t.Fatalf("no-seed dry-run client injection: tracker=%#v injections=%#v", noSeedPlan.Trackers[0], clientService.injections)
	}

	clientService.injectErr = errors.New("client unavailable")
	failedPlan, failedExecution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		privateMedia,
		descriptions,
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{DryRun: true},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build workflow upload plan with failed client injection: %v", err)
	}
	defer func() { _ = failedExecution.Release() }()
	if failedPlan.Status != api.StageStatusBlocked || failedPlan.Trackers[0].Status != api.StageStatusFailed ||
		failedPlan.Trackers[0].Eligible ||
		failedPlan.Trackers[0].ClientInjectionStatus != api.StageStatusFailed || len(clientService.injections) != 2 {
		t.Fatalf("failed dry-run client injection: plan=%#v injections=%#v", failedPlan, clientService.injections)
	}

	retryPlan, retryExecution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		privateMedia,
		descriptions,
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{TrackerIDs: []api.TrackerID{"GAMMA"}},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build failed-tracker retry upload plan: %v", err)
	}
	defer func() { _ = retryExecution.Release() }()
	if len(retryPlan.Trackers) != 1 || retryPlan.Trackers[0].TrackerID != "GAMMA" ||
		len(service.projections) != 1 || service.projections[0].TrackerID != "GAMMA" {
		t.Fatalf("retry preparation was not target-scoped: plan=%#v projections=%#v", retryPlan.Trackers, service.projections)
	}
}

func TestWorkflowUploadPlanFailsTerminalImageHostTrackerAndRestoresAfterRetry(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	service := &workflowRetainedUploadServiceFake{torrentPaths: map[api.TrackerID]string{
		"ALPHA": filepath.Join(tempDir, "Example.Release.2026.ALPHA-GRP.torrent"),
		"BETA":  filepath.Join(tempDir, "Example.Release.2026.BETA-GRP.torrent"),
	}}
	for tracker, torrentPath := range service.torrentPaths {
		if err := os.WriteFile(torrentPath, []byte("exact torrent "+tracker), 0o600); err != nil {
			t.Fatalf("write %s torrent: %v", tracker, err)
		}
	}
	builder := workflowUploadPlanBuilder{
		resolver: &workflowDescriptionResolverFake{},
		trackers: service,
	}
	projections := api.TrackerReleaseProjectionSet{
		ReleaseRef: api.ReleaseRef{SourcePath: "C:\\media\\Example.Release.2026", Generation: 1},
		Projections: []api.TrackerReleaseProjection{
			{
				TrackerID:         "ALPHA",
				DisplayName:       "Alpha",
				UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
				Readiness:         api.ReadinessStatusReady,
				UploadReady:       true,
			},
			{
				TrackerID:         "BETA",
				DisplayName:       "Beta",
				UploadReleaseName: "Example.Release.2026.BETA-GRP",
				Readiness:         api.ReadinessStatusReady,
				UploadReady:       true,
			},
		},
	}
	dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{
		{
			TrackerID: "ALPHA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
		{
			TrackerID: "BETA",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		},
	}}
	media := api.MediaArtifactSet{
		ID:                 "media-1",
		Revision:           1,
		CaptureFingerprint: workflowTestFingerprint(t, "media-with-image-host-failure"),
		Failures: []api.WorkflowFailure{{
			Failure: api.OperationFailure{
				Code:      api.OperationFailureImageHostUnavailable,
				Operation: api.OperationKindImageHosting,
				Message:   "Required image host failed.",
				Recovery:  api.OperationRecoveryRetry,
			},
			TrackerID: "BETA",
			Resource:  "pixhost",
		}},
	}
	descriptions := api.DescriptionSet{
		ID:               "descriptions-1",
		Revision:         1,
		InputFingerprint: workflowTestFingerprint(t, "descriptions-after-image-host-failure"),
	}

	plan, execution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		workflowMediaPrivateArtifacts{},
		descriptions,
		api.DescriptionInstructions{Options: api.UploadOptions{SkipAutoTorrent: true}},
		releaseworkflow.UploadPlanBuildOptions{},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build image-host-failed upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	if plan.Status != api.StageStatusReady || len(plan.Trackers) != 2 ||
		len(service.projections) != 1 || service.projections[0].TrackerID != "ALPHA" {
		t.Fatalf("image-host-failed upload plan=%#v retained=%#v", plan, service.projections)
	}
	if !plan.Trackers[0].Eligible || plan.Trackers[0].Status != api.StageStatusReady {
		t.Fatalf("successful sibling upload plan = %#v", plan.Trackers[0])
	}
	failed := plan.Trackers[1]
	if failed.TrackerID != "BETA" || failed.Eligible || failed.Status != api.StageStatusFailed ||
		len(failed.Failures) != 1 ||
		failed.Failures[0].Failure.Code != api.OperationFailureImageHostUnavailable {
		t.Fatalf("failed image-host upload plan = %#v", failed)
	}

	media.ImageHostUploadSkipped = true
	skippedPlan, skippedExecution, err := builder.Build(
		t.Context(), projections, dupes, workflowDupePrivateEvidence{}, media, workflowMediaPrivateArtifacts{}, descriptions,
		api.DescriptionInstructions{Options: api.UploadOptions{SkipAutoTorrent: true}}, releaseworkflow.UploadPlanBuildOptions{}, time.Now(),
	)
	if err != nil {
		t.Fatalf("build upload plan after explicit host skip: %v", err)
	}
	defer func() { _ = skippedExecution.Release() }()
	if len(skippedPlan.Trackers) != 2 || !skippedPlan.Trackers[1].Eligible || len(service.projections) != 2 ||
		service.subject.ExactMedia == nil || !service.subject.ExactMedia.ImageHostUploadSkipped {
		t.Fatalf("skip retained upload exclusion or lost upload opt-out: plan=%+v subject=%+v", skippedPlan, service.subject)
	}
	media.ImageHostUploadSkipped = false
	media.Failures = nil
	retryPlan, retryExecution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		workflowMediaPrivateArtifacts{},
		descriptions,
		api.DescriptionInstructions{Options: api.UploadOptions{SkipAutoTorrent: true}},
		releaseworkflow.UploadPlanBuildOptions{},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build upload plan after image-host retry: %v", err)
	}
	defer func() { _ = retryExecution.Release() }()
	if retryPlan.Status != api.StageStatusReady || len(retryPlan.Trackers) != 2 ||
		!retryPlan.Trackers[0].Eligible || !retryPlan.Trackers[1].Eligible ||
		len(service.projections) != 2 {
		t.Fatalf("restored image-host upload plan=%#v retained=%#v", retryPlan, service.projections)
	}
}

func TestWorkflowUploadPlanStopsBeforePreparationWhenEveryTrackerWasSkipped(t *testing.T) {
	t.Parallel()

	resolver := &workflowDescriptionResolverFake{}
	service := &workflowRetainedUploadServiceFake{}
	clientService := &dryRunClientService{}
	builder := workflowUploadPlanBuilder{
		resolver: resolver,
		trackers: service,
		clients:  clientService,
	}
	projections := api.TrackerReleaseProjectionSet{
		ReleaseRef: api.ReleaseRef{SourcePath: "C:\\media\\Example.Release.2026", Generation: 1},
		Projections: []api.TrackerReleaseProjection{{
			TrackerID:         "AITHER",
			DisplayName:       "Aither",
			UploadReleaseName: "Example.Release.2026.AITHER-GRP",
			Readiness:         api.ReadinessStatusReady,
			UploadReady:       true,
		}},
	}
	dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
		TrackerID: "AITHER",
		Decision:  api.DupeDecisionAccepted,
		Status:    api.StageStatusCompleted,
	}}}
	media := api.MediaArtifactSet{
		CaptureFingerprint: workflowTestFingerprint(t, "all-skipped-media-capture"),
	}
	descriptions := api.DescriptionSet{
		InputFingerprint:    workflowTestFingerprint(t, "all-skipped-descriptions"),
		TemplateFingerprint: workflowTestFingerprint(t, "all-skipped-template"),
	}

	plan, execution, err := builder.Build(
		context.Background(),
		projections,
		dupes,
		workflowDupePrivateEvidence{},
		media,
		workflowMediaPrivateArtifacts{},
		descriptions,
		api.DescriptionInstructions{},
		releaseworkflow.UploadPlanBuildOptions{DryRun: true},
		time.Now(),
	)
	if err != nil {
		t.Fatalf("build all-skipped workflow upload plan: %v", err)
	}
	defer func() { _ = execution.Release() }()
	if plan.Status != api.StageStatusSkipped || len(plan.Trackers) != 0 {
		t.Fatalf("all-skipped upload plan = %#v", plan)
	}
	if len(service.projections) != 0 || len(clientService.injections) != 0 || resolver.input.Release.SourcePath != "" {
		t.Fatalf(
			"skipped tracker reached preparation: projections=%#v injections=%#v resolver=%#v",
			service.projections,
			clientService.injections,
			resolver.input,
		)
	}
}

func TestWorkflowUploadExecutionRetainsSafeTrackerFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		code              string
		message           string
		wantMessage       string
		wantSubmission    api.StageStatus
		wantRedaction     bool
		wantPathPreserved bool
		unbound           bool
	}{
		{
			name:              "submission detail",
			code:              "submit",
			message:           `Tracker rejected payload passkey=never-print-this source=C:\releases\Example.Release.2026`,
			wantMessage:       "Tracker rejected payload",
			wantSubmission:    api.StageStatusFailed,
			wantRedaction:     true,
			wantPathPreserved: true,
		},
		{
			name:           "empty detail fallback",
			code:           "submit",
			message:        " ",
			wantMessage:    "Tracker upload failed. Review the tracker result and retry after correcting the failure.",
			wantSubmission: api.StageStatusFailed,
		},
		{
			name:           "unknown outcome semantics",
			code:           "unknown_outcome",
			message:        "Workflow receipt unavailable.",
			wantMessage:    "Tracker submission may have succeeded, but no terminal receipt was retained. Verify the tracker before continuing. Reason: Workflow receipt unavailable.",
			wantSubmission: api.StageStatusUnavailable,
		},
		{
			name:              "unknown outcome retains ANT rejection reason",
			code:              "unknown_outcome",
			message:           `trackers: ANT upload failed status=400: A file with the same infohash already exists on the site! passkey=never-print-this source=C:\releases\Example.Release.2026`,
			wantMessage:       "Reason: trackers: ANT upload failed status=400: A file with the same infohash already exists on the site!",
			wantSubmission:    api.StageStatusUnavailable,
			wantRedaction:     true,
			wantPathPreserved: true,
		},
		{
			name:           "unknown outcome empty detail fallback",
			code:           "unknown_outcome",
			message:        " ",
			wantMessage:    "Tracker submission may have succeeded, but no terminal receipt was retained. Verify the tracker before continuing.",
			wantSubmission: api.StageStatusUnavailable,
		},
		{
			name:           "unknown fence without local identity",
			code:           "unknown_outcome",
			wantMessage:    "Tracker submission may have succeeded, but no terminal receipt was retained. Verify the tracker before continuing.",
			wantSubmission: api.StageStatusUnavailable,
			unbound:        true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			receiptID := "effect-example"
			operationID := api.WorkflowOperationID("operation-example")
			if test.unbound {
				receiptID, operationID = "", ""
			}
			execution := &workflowUploadExecution{
				plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
					Tracker:               "EXAMPLE",
					SubmissionReceiptID:   receiptID,
					SubmissionOperationID: operationID,
					Failure:               &trackers.TrackerFailure{Code: test.code, Message: test.message},
				}}},
			}
			results, err := execution.Execute(t.Context(), nil)
			if err != nil {
				t.Fatalf("execute workflow upload: %v", err)
			}
			if len(results) != 1 || len(results[0].Failures) != 1 {
				t.Fatalf("upload execution results = %#v", results)
			}
			failure := results[0].Failures[0].Failure
			if results[0].SubmissionStatus != test.wantSubmission || !strings.Contains(failure.Message, test.wantMessage) {
				t.Fatalf("upload failure = %#v", results[0])
			}
			wantCode, wantRecovery := api.OperationFailureInternal, api.OperationRecoveryRetry
			if test.code == "unknown_outcome" {
				wantCode, wantRecovery = api.OperationFailureUnknownOutcome, api.OperationRecoveryConfirm
				if test.unbound {
					wantRecovery = api.OperationRecoveryNone
				}
				if results[0].SubmissionRetryable() {
					t.Fatal("unknown outcome permitted a fresh submission")
				}
			}
			if failure.Code != wantCode || failure.Recovery != wantRecovery {
				t.Fatalf("upload failure changed recovery semantics: %#v", failure)
			}
			if test.wantRedaction && (!strings.Contains(failure.Message, "passkey=[REDACTED]") || strings.Contains(failure.Message, "never-print-this")) {
				t.Fatal("upload failure did not redact the tracker detail")
			}
			if test.wantPathPreserved && !strings.Contains(failure.Message, `source=C:\releases\Example.Release.2026`) {
				t.Fatal("upload failure did not preserve the diagnostic path")
			}
		})
	}
}

func TestWorkflowUploadExecutionInjectsExactRegisteredTrackerTorrent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, tracker, page string
		pending             bool
	}{
		{
			name:    "PTP",
			tracker: "PTP",
			page:    "https://destination.invalid/torrents.php?id=555&torrentid=666",
		},
		{
			name:    "BHD published",
			tracker: "BHD",
			page:    "https://destination.invalid/details/123456",
		},
		{
			name:    "BHD draft",
			tracker: "BHD",
			pending: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			preparedPath := filepath.Join(t.TempDir(), "prepared.torrent")
			registeredPath := filepath.Join(t.TempDir(), "registered.torrent")
			writeWorkflowRegisteredTorrent(t, preparedPath, test.tracker)
			prepared, err := metainfo.LoadFromFile(preparedPath)
			if err != nil {
				t.Fatal(err)
			}
			if trackers.PersistReconstructedRegisteredTorrent(nil, test.tracker, preparedPath, registeredPath,
				"https://destination.invalid/announce", test.tracker, test.page) != registeredPath {
				t.Fatal("registered artifact was not retained")
			}
			watch := t.TempDir()
			clients := torrentclient.NewService(config.Config{
				PostUpload: config.PostUploadConfig{InjectDelay: 60},
				TorrentClients: map[string]config.TorrentClientConfig{
					"watch": {Type: "watch", WatchFolder: watch},
				},
			}, nil)
			acceptedAt := time.Now().Add(-2 * time.Minute)
			execution := &workflowUploadExecution{
				plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
					Tracker: test.tracker,
					Summary: api.UploadSummary{
						AcceptedAt:         acceptedAt,
						Uploaded:           1,
						PendingPublication: test.pending,
						UploadedTorrents: []api.UploadedTorrent{{
							Tracker:     test.tracker,
							TorrentURL:  test.page,
							TorrentPath: registeredPath,
						}},
					},
				}}},
				clients: clients,
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			results, err := execution.Execute(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || !results[0].ClientInjected {
				t.Fatal("registered tracker torrent was not injected")
			}
			authority := execution.RegisteredArtifactAuthority()
			id := api.TrackerID(test.tracker)
			if retained := authority.Torrents[id]; retained.Path != registeredPath || !retained.UploadAcceptedAt.Equal(acceptedAt) {
				t.Fatal("registered artifact authority lost the exact path or acceptance time")
			}
			if err := os.Remove(filepath.Join(watch, filepath.Base(registeredPath))); err != nil {
				t.Fatal(err)
			}
			retry := workflowUploadPlanBuilder{clients: clients}
			retried, err := retry.RetryClientInjections(ctx, authority, []api.TrackerID{id})
			if err != nil || len(retried) != 1 || !retried[0].ClientInjected {
				t.Fatalf("retry did not inject after the already elapsed delay: %#v, %v", retried, err)
			}
			retained, err := os.ReadFile(registeredPath)
			if err != nil {
				t.Fatal(err)
			}
			injected, err := os.ReadFile(filepath.Join(watch, filepath.Base(registeredPath)))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(injected, retained) {
				t.Fatal("client injection changed the retained torrent")
			}
			artifact, err := metainfo.Load(bytes.NewReader(injected))
			if err != nil {
				t.Fatal(err)
			}
			wantComment := "uploaded with upbrr"
			if test.page != "" {
				wantComment += "\n" + test.page
			}
			if artifact.Comment != wantComment || artifact.HashInfoBytes() != prepared.HashInfoBytes() || artifact.Announce != "https://destination.invalid/announce" {
				t.Fatal("client artifact lost its destination comment or registered metadata")
			}
		})
	}
}

func TestWorkflowLiveUploadInjectsRegisteredTorrentAfterPreparation(t *testing.T) {
	t.Parallel()
	for name, reviewOnly := range map[string]bool{"live review": true, "explicit dry run": false} {
		t.Run(name, func(t *testing.T) {
			tempDir := t.TempDir()
			preparedPath := filepath.Join(tempDir, "prepared", "Example.Release.2026.ALPHA-GRP.torrent")
			registeredPath := filepath.Join(tempDir, "registered", "[alpha].Example.Release.2026.ALPHA-GRP.torrent")
			writeWorkflowRegisteredTorrent(t, preparedPath, "prepared")
			writeWorkflowRegisteredTorrent(t, registeredPath, "registered")

			clientService := &dryRunClientService{}
			service := &workflowRetainedUploadServiceFake{
				payload: map[string]string{
					"name":       "Example reviewed upload",
					"file_input": "synthetic-encoded-attachment",
					"api_token":  "synthetic-private-token",
				},
				torrentPaths: map[api.TrackerID]string{"ALPHA": preparedPath},
				results: []trackers.RetainedTrackerResult{{
					Tracker: "ALPHA",
					Summary: api.UploadSummary{
						Uploaded: 1,
						UploadedTorrents: []api.UploadedTorrent{{
							Tracker:     "ALPHA",
							TorrentPath: registeredPath,
						}},
					},
				}},
			}
			source := filepath.Join(tempDir, "Example.Release.2026")
			selected := []string{filepath.Join(source, "Example.Release.2026.mkv")}
			subject := api.UploadSubject{
				SourcePath: source,
				FileList:   selected,
				KeepFolder: true,
				Options:    api.UploadOptions{SkipAutoTorrent: true},
			}
			torrentSubject := workflowSubmissionTorrentSubject(subject)
			if !torrentSubject.KeepFolder || torrentSubject.SourcePath != source || !slices.Equal(torrentSubject.FileList, selected) {
				t.Fatalf("submission torrent lost folder selection: %#v", torrentSubject)
			}
			builder := workflowUploadPlanBuilder{
				resolver: workflowUploadResolverFixed{subject: subject},
				trackers: service,
				clients:  clientService,
			}
			projections := api.TrackerReleaseProjectionSet{
				ExecutionMode: api.WorkflowExecutionModeNormal,
				ReleaseRef: api.ReleaseRef{
					SourcePath: filepath.Join(tempDir, "Example.Release.2026"),
					Generation: 1,
				},
				Projections: []api.TrackerReleaseProjection{{
					TrackerID:         "ALPHA",
					DisplayName:       "Alpha",
					UploadReleaseName: "Example.Release.2026.ALPHA-GRP",
					Readiness:         api.ReadinessStatusReady,
					UploadReady:       true,
				}},
			}
			dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
				TrackerID: "ALPHA",
				Decision:  api.DupeDecisionNoMatch,
				Status:    api.StageStatusCompleted,
			}}}
			media := api.MediaArtifactSet{
				CaptureFingerprint: workflowTestFingerprint(t, "live-review-media"),
			}
			descriptions := api.DescriptionSet{
				InputFingerprint: workflowTestFingerprint(t, "live-review-descriptions"),
			}

			logger := &recordingMediaLogger{}
			plan, execution, err := builder.Build(
				logging.WithOperationLogger(t.Context(), logger),
				projections,
				dupes,
				workflowDupePrivateEvidence{},
				media,
				workflowMediaPrivateArtifacts{},
				descriptions,
				api.DescriptionInstructions{Options: api.UploadOptions{SkipAutoTorrent: true}},
				releaseworkflow.UploadPlanBuildOptions{DryRun: true, ReviewOnly: reviewOnly},
				time.Now(),
			)
			if err != nil {
				t.Fatalf("build live upload review: %v", err)
			}
			defer func() { _ = execution.Release() }()
			if !slices.ContainsFunc(logger.entries, func(entry mediaLogEntry) bool {
				return strings.Contains(entry.message, "dry-run tracker payload tracker=ALPHA") &&
					strings.Contains(entry.message, `"name":"Example reviewed upload"`) &&
					strings.Contains(entry.message, `"file_input":"[attachment]"`) &&
					strings.Contains(entry.message, `"files":{"file_input":true}`) &&
					!strings.Contains(entry.message, "synthetic-")
			}) {
				t.Fatalf("missing sanitized prepared payload in trace entries: %v", logger.entries)
			}
			if reviewOnly {
				if len(plan.Trackers) != 1 || plan.Trackers[0].ClientInjectionStatus != api.StageStatusSkipped ||
					!strings.Contains(plan.Trackers[0].ClientInjectionMessage, "deferred") || len(clientService.injections) != 0 {
					t.Fatalf("live review tracker=%#v injections=%#v", plan.Trackers, clientService.injections)
				}
			} else if len(plan.Trackers) != 1 || plan.Trackers[0].ClientInjectionStatus != api.StageStatusCompleted ||
				len(clientService.injections) != 1 || clientService.injections[0].Path != preparedPath {
				t.Fatalf("explicit dry run tracker=%#v injections=%#v", plan.Trackers, clientService.injections)
			}
			priorInjections := len(clientService.injections)

			results, err := execution.Execute(context.Background(), nil)
			if err != nil {
				t.Fatalf("execute live upload: %v", err)
			}
			if len(results) != 1 || !results[0].ClientInjected || len(clientService.injections) != priorInjections+1 ||
				clientService.injections[priorInjections].Path != registeredPath ||
				clientService.injections[priorInjections].Path == preparedPath {
				t.Fatalf("live upload results=%#v injections=%#v", results, clientService.injections)
			}
			injected := clientService.subjects[priorInjections]
			if !injected.KeepFolder || injected.SourcePath != source || !slices.Equal(injected.FileList, selected) {
				t.Fatalf("client injection lost folder selection: %#v", injected)
			}
		})
	}
}

func TestWorkflowUploadExecutionUsesRegisteredTorrentURLFallback(t *testing.T) {
	t.Parallel()

	clientService := &dryRunClientService{}
	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
			Tracker: "ALPHA",
			Summary: api.UploadSummary{UploadedTorrents: []api.UploadedTorrent{{
				Tracker:     "ALPHA",
				TorrentID:   "123",
				DownloadURL: "https://tracker.invalid/torrent/download/123",
			}}},
		}}},
		clients: clientService,
	}
	results, err := execution.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("execute workflow upload: %v", err)
	}
	if len(results) != 1 || !results[0].ClientInjected || len(clientService.injections) != 1 ||
		clientService.injections[0].Path != "" ||
		clientService.injections[0].URL != "https://tracker.invalid/torrent/download/123" {
		t.Fatalf("registered URL injection results=%#v injections=%#v", results, clientService.injections)
	}
}

func TestWorkflowUploadExecutionKeepsSubmissionSuccessWithoutExactArtifact(t *testing.T) {
	t.Parallel()

	clientService := &dryRunClientService{}
	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
			Tracker: "ALPHA",
			Summary: api.UploadSummary{UploadedTorrents: []api.UploadedTorrent{{
				Tracker:   "BETA",
				TorrentID: "123",
			}}},
		}}},
		clients: clientService,
	}
	results, err := execution.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("execute workflow upload: %v", err)
	}
	if len(results) != 1 || results[0].SubmissionStatus != api.StageStatusCompleted ||
		results[0].ClientInjectionStatus != api.StageStatusFailed ||
		results[0].ClientFailureCode != api.OperationFailureMissingExactTorrent ||
		results[0].Status != api.StageStatusPartial || len(clientService.injections) != 0 {
		t.Fatalf("artifact-less upload results=%#v injections=%#v", results, clientService.injections)
	}
}

func TestWorkflowUploadExecutionRetainsRemoteOutcomeWhenReceiptFails(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		outcome        submission.Outcome
		noSeed         bool
		wantSubmission api.StageStatus
		wantClient     api.StageStatus
	}{
		{"accepted", submission.Accepted, false, api.StageStatusCompleted, api.StageStatusUnavailable},
		{"accepted without client injection", submission.Accepted, true, api.StageStatusCompleted, api.StageStatusSkipped},
		{"rejected", submission.Rejected, false, api.StageStatusFailed, api.StageStatusPending},
		{"not sent", submission.NotSent, false, api.StageStatusFailed, api.StageStatusPending},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &dryRunClientService{}
			retained := trackers.RetainedTrackerResult{
				Tracker:               "EXAMPLE",
				SubmissionOutcome:     test.outcome,
				SubmissionReceiptID:   "effect-example",
				SubmissionOperationID: "operation-example",
				ReceiptFailure:        &trackers.TrackerFailure{Code: "receipt_retention", Message: "synthetic local write failure api_key=never-print-this"},
			}
			if test.outcome == submission.Accepted {
				retained.Summary = api.UploadSummary{Uploaded: 1, UploadedTorrents: []api.UploadedTorrent{{
					Tracker:     "EXAMPLE",
					TorrentID:   "123",
					TorrentURL:  "https://tracker.invalid/torrents/123",
					DownloadURL: "https://tracker.invalid/download/123?passkey=synthetic-secret",
				}}}
			} else {
				retained.Failure = &trackers.TrackerFailure{Code: "submit", Message: "synthetic protocol rejection"}
			}
			execution := &workflowUploadExecution{
				plan:    &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{retained}},
				clients: client,
				noSeed:  test.noSeed,
			}
			results, err := execution.Execute(t.Context(), nil)
			if err != nil || len(results) != 1 {
				t.Fatalf("results=%v error=%v", results, err)
			}
			result := results[0]
			snapshot := api.UploadResult{
				ID:               "result",
				WorkflowID:       "workflow",
				Revision:         1,
				CreatedAt:        time.Now(),
				ProjectionSet:    api.TrackerReleaseProjectionSetRef{ID: "projections", Revision: 1},
				Dupes:            api.DupeAssessmentRef{ID: "dupes", Revision: 1},
				Media:            api.MediaArtifactSetRef{ID: "media", Revision: 1},
				Descriptions:     api.DescriptionSetRef{ID: "descriptions", Revision: 1},
				InputFingerprint: workflowTestFingerprint(t, "receipt-result"),
				Status:           result.Status,
				Results:          results,
			}
			if err := snapshot.Validate(); err != nil {
				t.Fatalf("retained result rejected: %v", err)
			}
			if result.SubmissionStatus != test.wantSubmission || result.ClientInjectionStatus != test.wantClient || result.SubmissionRetryable() || result.ClientInjectionRetryable() || len(client.injections) != 0 {
				t.Fatalf("outcome=%+v injections=%d", result, len(client.injections))
			}
			payload, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(payload), "never-print-this") || strings.Contains(string(payload), "synthetic-secret") {
				t.Fatal("public result exposed private evidence")
			}
			foundReceipt := false
			for _, failure := range result.Failures {
				if failure.Failure.Code == "receipt_retention" && failure.Resource == "effect-example" {
					foundReceipt = true
				}
				if failure.Failure.Code == api.OperationFailureUnknownOutcome {
					t.Fatal("known remote outcome became uncertain")
				}
			}
			if !foundReceipt {
				t.Fatal("missing exact receipt failure authority")
			}
			if test.outcome == submission.Accepted {
				if result.RemoteID != "123" || result.RemoteURL != "https://tracker.invalid/torrents/123" || result.Status != api.StageStatusPartial {
					t.Fatalf("accepted result=%+v", result)
				}
				if execution.RegisteredArtifactAuthority().Torrents["EXAMPLE"].URL != retained.Summary.UploadedTorrents[0].DownloadURL {
					t.Fatal("lost private registered artifact authority")
				}
			}
		})
	}
}

func TestWorkflowUploadExecutionSkipsInjectionWhilePublicationPending(t *testing.T) {
	t.Parallel()

	clientService := &dryRunClientService{}
	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
			Tracker: "ALPHA",
			Summary: api.UploadSummary{
				Uploaded:           1,
				PendingPublication: true,
			},
		}}},
		clients: clientService,
	}
	results, err := execution.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("execute workflow upload: %v", err)
	}
	if len(results) != 1 || results[0].SubmissionStatus != api.StageStatusCompleted ||
		results[0].ClientInjectionStatus != api.StageStatusSkipped ||
		results[0].Status != api.StageStatusCompleted ||
		!strings.Contains(results[0].ClientInjectionMessage, "publication is pending") ||
		len(results[0].Failures) != 0 || len(clientService.injections) != 0 {
		t.Fatalf("pending-publication upload results=%#v injections=%#v", results, clientService.injections)
	}
}

func TestWorkflowUploadExecutionPendingWithRemoteIdentity(t *testing.T) {
	t.Parallel()
	const page = "https://www.yemapt.org/#/torrent/detail/42"
	clients := &dryRunClientService{}
	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
			Tracker: "YEMAPT",
			Summary: api.UploadSummary{
				Uploaded:           1,
				PendingPublication: true,
				UploadedTorrents: []api.UploadedTorrent{{
					Tracker:    "YEMAPT",
					TorrentID:  "42",
					TorrentURL: page,
				}},
			},
		}}},
		clients: clients,
	}
	results, err := execution.Execute(t.Context(), nil)
	if err != nil || len(results) != 1 {
		t.Fatalf("execute: %v, results=%#v", err, results)
	}
	result := results[0]
	if result.RemoteID != "42" || result.RemoteURL != page ||
		result.SubmissionStatus != api.StageStatusCompleted || result.Status != api.StageStatusCompleted ||
		result.ClientInjectionStatus != api.StageStatusSkipped || !strings.Contains(result.ClientInjectionMessage, "publication is pending") ||
		len(result.Failures) != 0 || len(clients.injections) != 0 {
		t.Fatalf("pending upload: %#v, injections=%#v", result, clients.injections)
	}
}

func TestWorkflowUploadExecutionNoSeedSkipsRegisteredTorrentInjection(t *testing.T) {
	t.Parallel()

	clientService := &dryRunClientService{}
	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
			Tracker: "ALPHA",
			Summary: api.UploadSummary{UploadedTorrents: []api.UploadedTorrent{{
				Tracker:     "ALPHA",
				DownloadURL: "https://tracker.invalid/torrent/download/123",
			}}},
		}}},
		clients: clientService,
		noSeed:  true,
	}
	results, err := execution.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("execute workflow upload: %v", err)
	}
	if len(results) != 1 || results[0].SubmissionStatus != api.StageStatusCompleted ||
		results[0].ClientInjectionStatus != api.StageStatusSkipped ||
		results[0].Status != api.StageStatusCompleted || len(clientService.injections) != 0 {
		t.Fatalf("no-seed upload results=%#v injections=%#v", results, clientService.injections)
	}
}

func writeWorkflowRegisteredTorrent(t *testing.T, path string, source string) {
	t.Helper()
	infoBytes, err := bencode.Marshal(metainfo.Info{
		Name:        "Example.Release.2026",
		PieceLength: 16 * 1024,
		Pieces:      make([]byte, 20),
		Length:      1,
		Source:      source,
	})
	if err != nil {
		t.Fatalf("marshal test torrent info: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create test torrent directory: %v", err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("create test torrent: %v", err)
	}
	if err := (&metainfo.MetaInfo{InfoBytes: infoBytes}).Write(file); err != nil {
		_ = file.Close()
		t.Fatalf("write test torrent: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close test torrent: %v", err)
	}
}

func TestWorkflowTrackerArtifactIdentityIsTrackerScoped(t *testing.T) {
	t.Parallel()

	sharedPath := filepath.Join(t.TempDir(), "Example.Release.2026.shared.torrent")
	if err := os.WriteFile(sharedPath, []byte("shared exact torrent"), 0o600); err != nil {
		t.Fatalf("write shared torrent: %v", err)
	}
	planFingerprint := workflowTestFingerprint(t, "shared-plan")
	alphaOperation, alphaTorrent, alphaFingerprint, err := workflowTrackerArtifactIdentity("ALPHA", sharedPath, planFingerprint)
	if err != nil {
		t.Fatalf("identify alpha torrent: %v", err)
	}
	betaOperation, betaTorrent, betaFingerprint, err := workflowTrackerArtifactIdentity("BETA", sharedPath, planFingerprint)
	if err != nil {
		t.Fatalf("identify beta torrent: %v", err)
	}
	if alphaOperation == betaOperation || alphaTorrent == betaTorrent || alphaFingerprint != betaFingerprint {
		t.Fatalf(
			"tracker-scoped identities collided: alpha=%s/%s/%s beta=%s/%s/%s",
			alphaOperation,
			alphaTorrent,
			alphaFingerprint,
			betaOperation,
			betaTorrent,
			betaFingerprint,
		)
	}
}

func TestWorkflowUploadPlanRetainsLateQuestionnaireFailure(t *testing.T) {
	service := &workflowRetainedUploadServiceFake{
		failures: map[api.TrackerID]trackers.TrackerFailure{"GPW": {
			Tracker: "GPW",
			Code:    "questionnaire_required",
			Message: "missing required new-group data",
		}},
		actions: map[api.TrackerID][]api.RequiredAction{"GPW": {{Kind: api.RequiredActionAnswerQuestionnaire, TrackerID: "GPW"}}},
		questionnaires: map[api.TrackerID]*api.TrackerQuestionnaire{"GPW": {Tracker: "GPW", Fields: []api.TrackerQuestionnaireField{{
			Key:      "director_imdb",
			Kind:     "text",
			Label:    "Director IMDb ID",
			Required: true,
		}}}},
	}
	builder := workflowUploadPlanBuilder{resolver: workflowUploadResolverFixed{subject: api.UploadSubject{SourcePath: filepath.Join(t.TempDir(), "Example.Movie.2026.mkv")}}, trackers: service}
	plan, execution, err := builder.Build(t.Context(),
		api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{{
			TrackerID:   "GPW",
			Readiness:   api.ReadinessStatusReady,
			UploadReady: true,
		}}},
		api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
			TrackerID: "GPW",
			Decision:  api.DupeDecisionNoMatch,
			Status:    api.StageStatusCompleted,
		}}},
		workflowDupePrivateEvidence{}, api.MediaArtifactSet{}, workflowMediaPrivateArtifacts{}, api.DescriptionSet{}, api.DescriptionInstructions{}, releaseworkflow.UploadPlanBuildOptions{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = execution.Release() }()
	if len(plan.Trackers) != 1 {
		t.Fatalf("trackers=%+v", plan.Trackers)
	}
	tracker := plan.Trackers[0]
	if tracker.Eligible || tracker.Status != api.StageStatusFailed || len(tracker.Questionnaire) != 1 || tracker.Questionnaire[0].Key != "director_imdb" || !tracker.Questionnaire[0].Required || len(tracker.RequiredActions) != 1 {
		t.Fatalf("late-required schema/failed authority not preserved: %+v", tracker)
	}
	before, err := workflowUploadTrackerSemanticFingerprint(api.TrackerReleaseProjection{}, tracker)
	if err != nil {
		t.Fatal(err)
	}
	tracker.Questionnaire[0].Required = false
	after, err := workflowUploadTrackerSemanticFingerprint(api.TrackerReleaseProjection{}, tracker)
	if err != nil || before == after {
		t.Fatalf("questionnaire omitted from semantic fingerprint: %v", err)
	}
}

func TestSanitizeWorkflowQuestionnaireDetachesAndRedactsValues(t *testing.T) {
	schema := &api.TrackerQuestionnaire{Fields: []api.TrackerQuestionnaireField{
		{Key: "api_key", Value: "private"},
		{
			Key:     "poster",
			Value:   "https://images.example/poster.jpg?token=private",
			Options: []string{"example"},
		},
		{Key: "trailer", Value: "https://www.youtube.com/watch?v=EXAMPLE#t=12"},
	}}
	fields := sanitizeWorkflowQuestionnaire(schema)
	if fields[0].Value != "" || fields[1].Value != "" || fields[2].Value != schema.Fields[2].Value {
		t.Fatalf("unsafe questionnaire=%+v", fields)
	}
	fields[1].Options[0] = "changed"
	if schema.Fields[1].Options[0] != "example" {
		t.Fatal("shared questionnaire storage")
	}
}

func TestWorkflowQuestionnaireAnswersPreserveClearedConditionalFields(t *testing.T) {
	projector, err := trackers.NewWorkflowProjector(impl.MustNewRegistry(), config.Config{}, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	subject := api.UploadSubject{
		ReleaseName:                 "Example.Movie.2026.1080p-GRP",
		Identity:                    api.ExternalIdentity{Category: api.CanonicalCategoryMovie},
		ProviderMetadata:            api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Genres: "Action"}},
		TrackerQuestionnaireAnswers: map[string]map[string]string{"ANT": {"tags": "drama"}},
	}
	_, _, _, projections, err := projector.Build(t.Context(), api.ReleaseSnapshot{}, subject, []api.TrackerID{"ANT"}, map[api.TrackerID]api.TrackerProjectionInstructions{"ANT": {Questionnaire: map[string]*string{"tags": nil}}}, nil, api.WorkflowExecutionModeNormal)
	if err != nil {
		t.Fatal(err)
	}
	if len(projections.Projections) != 1 {
		t.Fatalf("projections=%+v", projections)
	}
	projection := projections.Projections[0]
	if projection.QuestionnaireAnswers == nil || len(projection.QuestionnaireAnswers) != 0 {
		t.Fatalf("clear lacks exact empty authority: %+v", projection.QuestionnaireAnswers)
	}
	if slices.ContainsFunc(projection.Questionnaire, func(field api.TrackerQuestionnaireRequirement) bool { return field.Key == "tags" }) {
		t.Fatal("fixture must cover an auto-resolved field omitted from display schema")
	}
	encoded, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	var restored api.TrackerReleaseProjection
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.QuestionnaireAnswers == nil {
		t.Fatal("empty answer authority lost through JSON")
	}
	answers := workflowQuestionnaireAnswers(map[api.TrackerID]map[string]string{"ANT": {"tags": "stale drama"}}, []api.TrackerReleaseProjection{restored})
	if _, exists := answers["ANT"]["tags"]; exists {
		t.Fatalf("cleared field revived: %+v", answers)
	}
}

func TestWorkflowUploadExecutionPendingRegisteredDraft(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name             string
		artifact         string
		noSeed           bool
		alreadySucceeded bool
		clientErr        error
		wantStatus       api.StageStatus
		wantCalls        int
	}{
		{
			name:       "inject",
			artifact:   "valid",
			wantStatus: api.StageStatusCompleted,
			wantCalls:  1,
		},
		{
			name:       "explicit skip",
			artifact:   "valid",
			noSeed:     true,
			wantStatus: api.StageStatusSkipped,
		},
		{name: "missing artifact", wantStatus: api.StageStatusFailed},
		{
			name:       "corrupt artifact",
			artifact:   "corrupt",
			wantStatus: api.StageStatusFailed,
		},
		{
			name:       "client failure",
			artifact:   "valid",
			clientErr:  errors.New("client unavailable"),
			wantStatus: api.StageStatusFailed,
			wantCalls:  1,
		},
		{
			name:       "unverified client outcome preserves submission",
			artifact:   "valid",
			clientErr:  api.ErrReleaseWorkflowEffectOutcomeUnknown,
			wantStatus: api.StageStatusFailed,
			wantCalls:  1,
		},
		{
			name:             "submission fence",
			artifact:         "valid",
			alreadySucceeded: true,
			wantStatus:       api.StageStatusSkipped,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			artifact := ""
			if test.artifact != "" {
				artifact = filepath.Join(t.TempDir(), "registered.torrent")
				if test.artifact == "valid" {
					writeWorkflowRegisteredTorrent(t, artifact, "BHD")
				} else if err := os.WriteFile(artifact, []byte("invalid"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			clients := &dryRunClientService{injectErr: test.clientErr}
			execution := &workflowUploadExecution{
				plan: &workflowRetainedUploadPlanFake{results: []trackers.RetainedTrackerResult{{
					Tracker:          "BHD",
					AlreadySucceeded: test.alreadySucceeded,
					Summary: api.UploadSummary{
						Uploaded:           1,
						PendingPublication: true,
						UploadedTorrents:   []api.UploadedTorrent{{Tracker: "BHD", TorrentPath: artifact}},
					},
				}}},
				clients: clients,
				noSeed:  test.noSeed,
			}
			results, err := execution.Execute(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 {
				t.Fatalf("got %d results", len(results))
			}
			result := results[0]
			if result.SubmissionStatus != api.StageStatusCompleted || result.ClientInjectionStatus != test.wantStatus || len(clients.injections) != test.wantCalls {
				t.Fatalf("submission=%s injection=%s calls=%d", result.SubmissionStatus, result.ClientInjectionStatus, len(clients.injections))
			}
			if result.RemoteID != "" || result.RemoteURL != "" {
				t.Fatal("draft fabricated remote identity")
			}
			if test.wantStatus == api.StageStatusFailed && (result.ClientFailureCode == "" || result.ClientInjectionMessage == "" || result.Status != api.StageStatusPartial) {
				t.Fatal("local failure lost actionable result")
			}
			if test.wantCalls == 1 && clients.injections[0].Path != artifact {
				t.Fatal("injected a different artifact")
			}
		})
	}
}

func TestWorkflowDebugPlanPreservesDeclinedDuplicateAndNoSeed(t *testing.T) {
	for _, noSeed := range []bool{false, true} {
		t.Run(fmt.Sprintf("no-seed=%t", noSeed), func(t *testing.T) {
			dir := t.TempDir()
			preparedPath := filepath.Join(dir, "prepared.torrent")
			writeWorkflowRegisteredTorrent(t, preparedPath, "prepared")
			service := &workflowRetainedUploadServiceFake{torrentPaths: map[api.TrackerID]string{"ALPHA": preparedPath}}
			if noSeed {
				service.blockedPreviews = map[api.TrackerID]string{"ALPHA": "Final description rejected"}
			}
			clients := &dryRunClientService{}
			builder := workflowUploadPlanBuilder{
				resolver: workflowUploadResolverFixed{subject: api.UploadSubject{
					SourcePath: filepath.Join(dir, "Example.Release.2026.mkv"),
					Options:    api.UploadOptions{SkipAutoTorrent: true},
				}},
				trackers: service,
				clients:  clients,
			}
			projections := api.TrackerReleaseProjectionSet{
				ExecutionMode: api.WorkflowExecutionModeDebug,
				Projections: []api.TrackerReleaseProjection{{
					TrackerID:       "ALPHA",
					Readiness:       api.ReadinessStatusIneligible,
					DiagnosticReady: true,
				}},
			}
			dupes := api.DupeAssessment{Results: []api.TrackerDupeAssessment{{
				TrackerID: "ALPHA",
				Decision:  api.DupeDecisionAccepted,
				Status:    api.StageStatusCompleted,
			}}}
			plan, execution, err := builder.Build(t.Context(), projections, dupes, workflowDupePrivateEvidence{},
				api.MediaArtifactSet{}, workflowMediaPrivateArtifacts{}, api.DescriptionSet{},
				api.DescriptionInstructions{}, releaseworkflow.UploadPlanBuildOptions{NoSeed: noSeed}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = execution.Release() }()
			if service.mode != api.WorkflowExecutionModeDebug || len(plan.Trackers) != 1 || len(plan.Trackers[0].Files) == 0 {
				t.Fatalf("diagnostic preparation missing: mode=%s plan=%#v", service.mode, plan)
			}
			wantFailures := 1
			if noSeed {
				wantFailures++
			}
			if len(plan.Trackers[0].Failures) != wantFailures || len(plan.Trackers[0].Warnings) != wantFailures {
				t.Fatalf("diagnostic outcomes missing: %#v", plan.Trackers[0])
			}
			if dupes.Results[0].Decision != api.DupeDecisionAccepted || projections.Projections[0].Readiness != api.ReadinessStatusIneligible {
				t.Fatal("diagnostic preparation changed live policy outcomes")
			}
			wantInjections := 1
			if noSeed {
				wantInjections = 0
			}
			if len(clients.injections) != wantInjections {
				t.Fatalf("client injections=%d want=%d", len(clients.injections), wantInjections)
			}
		})
	}
}

func TestWorkflowDebugResolutionRefreshesValidationButRetainsPolicyFailure(t *testing.T) {
	torrentPath := filepath.Join(t.TempDir(), "diagnostic.torrent")
	writeWorkflowRegisteredTorrent(t, torrentPath, "EXAMPLE")
	retained := &workflowRetainedUploadPlanFake{resolved: map[string]trackers.RetainedTrackerPreparation{
		"EXAMPLE": {
			Tracker:     "EXAMPLE",
			TorrentPath: torrentPath,
			Preview: api.TrackerDryRunEntry{
				Status:  "blocked",
				Message: "Final description rejected",
				Payload: map[string]string{"name": "Example"},
			},
		},
	}}
	execution := &workflowUploadExecution{
		diagnostic: true,
		plan:       retained,
		noSeed:     true,
		projections: map[api.TrackerID]api.TrackerReleaseProjection{
			"EXAMPLE": {
				TrackerID:       "EXAMPLE",
				Readiness:       api.ReadinessStatusIneligible,
				DiagnosticReady: true,
			},
		},
		dupes: map[api.TrackerID]api.TrackerDupeAssessment{
			"EXAMPLE": {
				TrackerID: "EXAMPLE",
				Decision:  api.DupeDecisionAccepted,
				Status:    api.StageStatusCompleted,
			},
		},
		trackers: []api.UploadPlanTracker{{TrackerID: "EXAMPLE", Warnings: []string{"stale preparation failure"}}},
	}
	for _, blocked := range []bool{true, false} {
		if !blocked {
			preparation := retained.resolved["EXAMPLE"]
			preparation.Preview.Status, preparation.Preview.Message = "ready", ""
			retained.resolved["EXAMPLE"] = preparation
		}
		result, err := execution.ResolveAction(t.Context(), "EXAMPLE", api.RequiredActionResolveTrackerPreparation, true)
		if err != nil {
			t.Fatal(err)
		}
		wantFailures := 1
		if blocked {
			wantFailures++
		}
		if !result.Eligible || result.Status != api.StageStatusReady || len(result.Fields) != 1 ||
			len(result.Failures) != wantFailures || len(result.Warnings) != wantFailures ||
			result.Failures[0].Failure.Code != api.OperationFailureNoEligibleTrackers {
			t.Fatalf("resolved diagnostic outcomes: %#v", result)
		}
		if blocked && result.Failures[1].Failure.Code != api.OperationFailureInvalidInput {
			t.Fatalf("validation failure missing: %#v", result.Failures)
		}
	}
}

func TestWorkflowUploadExecutionMapsRuleExpiredToConfirmationRequired(t *testing.T) {
	t.Parallel()

	execution := &workflowUploadExecution{
		plan: &workflowRetainedUploadPlanFake{
			results: []trackers.RetainedTrackerResult{{
				Tracker: "BLU",
				Failure: &trackers.TrackerFailure{
					Tracker: "BLU",
					Code:    trackers.SubmissionFailureCodeRuleExpired,
					Message: "Individual episode upload is ineligible after the 2-hour post-finale window.",
				},
			}},
		},
	}
	results, err := execution.Execute(t.Context(), []api.TrackerID{"BLU"})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(results) != 1 || results[0].SubmissionStatus != api.StageStatusFailed ||
		len(results[0].Failures) != 1 ||
		results[0].Failures[0].Failure.Code != api.OperationFailureConfirmationRequired ||
		results[0].Failures[0].Failure.Recovery != api.OperationRecoveryReviewAgain {
		t.Fatalf("mapped rule_expired result = %#v", results)
	}

	t.Run("preserves_expiry_failure_when_receipt_retention_also_fails", func(t *testing.T) {
		t.Parallel()

		execWithReceiptFailure := &workflowUploadExecution{
			plan: &workflowRetainedUploadPlanFake{
				results: []trackers.RetainedTrackerResult{{
					Tracker:               "BLU",
					SubmissionOutcome:     submission.NotSent,
					SubmissionReceiptID:   "eff-blu-expired",
					SubmissionOperationID: "op-blu-expired",
					ReceiptFailure: &trackers.TrackerFailure{
						Tracker: "BLU",
						Code:    "receipt_retention",
						Message: "disk full",
					},
					Failure: &trackers.TrackerFailure{
						Tracker: "BLU",
						Code:    trackers.SubmissionFailureCodeRuleExpired,
						Message: "Individual episode upload is ineligible after the 2-hour post-finale window.",
					},
				}},
			},
		}
		got, err := execWithReceiptFailure.Execute(t.Context(), []api.TrackerID{"BLU"})
		if err != nil {
			t.Fatalf("execute: %v", err)
		}
		if len(got) != 1 || got[0].SubmissionStatus != api.StageStatusFailed || got[0].SubmissionRetryable() ||
			len(got[0].Failures) != 2 ||
			got[0].Failures[0].Failure.Code != api.OperationFailureReceiptRetention ||
			got[0].Failures[1].Failure.Code != api.OperationFailureConfirmationRequired ||
			got[0].Failures[1].Failure.Recovery != api.OperationRecoveryReviewAgain {
			t.Fatalf("combined receipt+expiry result = %#v", got)
		}
	})
}
