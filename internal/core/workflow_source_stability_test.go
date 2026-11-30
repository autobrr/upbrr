// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrentclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

type sourceMutationTorrentService struct {
	workflowTorrentServiceCapture
	mutate func()
}

func (s *sourceMutationTorrentService) Create(ctx context.Context, subject api.TorrentSubject) (api.TorrentResult, error) {
	s.mutate()
	return s.workflowTorrentServiceCapture.Create(ctx, subject)
}

func TestUploadPlanRejectsSourceMutationDuringTorrentCreation(t *testing.T) {
	source, verified := sourceStabilityFixture(t)
	retained := &workflowRetainedUploadServiceFake{}
	torrents := &sourceMutationTorrentService{mutate: func() { mutateVerifiedSource(t, source) }}
	builder := workflowUploadPlanBuilder{
		resolver: workflowUploadResolverFixed{subject: api.UploadSubject{
			SourcePath:     source,
			SourceIdentity: verified.Identity,
			SourceManifest: verified.Manifest,
		}},
		trackers: retained,
		torrents: torrents,
	}
	ctx := api.WithActiveInputAuthority(t.Context(), api.ActiveInputAuthority{CoordinatorID: "coordinator", Fence: 1})
	_, _, err := builder.Build(ctx,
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
		workflowDupePrivateEvidence{}, api.MediaArtifactSet{}, workflowMediaPrivateArtifacts{},
		api.DescriptionSet{}, api.DescriptionInstructions{}, releaseworkflow.UploadPlanBuildOptions{}, time.Now())
	if !errors.Is(err, preparedrelease.ErrSourceChanged) || torrents.calls != 1 || retained.subject.SourcePath != "" {
		t.Fatalf("mutation admitted: err=%v torrent_calls=%d retained=%t", err, torrents.calls, retained.subject.SourcePath != "")
	}
}

type sourceStabilityReporter struct {
	begins int
	err    error
	begin  func()
}

func (r *sourceStabilityReporter) Begin(context.Context, api.WorkflowExternalEffect) (api.WorkflowExternalEffectReceipt, error) {
	r.begins++
	if r.begin != nil {
		r.begin()
	}
	return api.WorkflowExternalEffectReceipt{EffectID: "effect", OperationID: "operation"}, r.err
}

func (*sourceStabilityReporter) Complete(context.Context, api.WorkflowExternalEffectReceipt, bool) error {
	return nil
}

type sourceStabilityUploadPlan struct {
	workflowRetainedUploadPlanFake
	submits int
	receipt api.WorkflowExternalEffectReceipt
}

func (p *sourceStabilityUploadPlan) Execute(ctx context.Context) ([]trackers.RetainedTrackerResult, error) {
	receipt, err := api.BeginWorkflowExternalEffect(ctx, api.WorkflowExternalEffect{
		Kind:                api.WorkflowExternalEffectTrackerSubmission,
		ScopeID:             "PTP",
		SemanticFingerprint: "exact-plan",
	})
	p.receipt = receipt
	if err != nil {
		return nil, fmt.Errorf("begin test submission: %w", err)
	}
	p.submits++
	return nil, nil
}

func TestRetainedUploadRejectsSourceMutationBeforeFinalFence(t *testing.T) {
	for _, test := range []struct {
		name    string
		changed bool
		err     error
	}{
		{name: "stable"},
		{name: "same-size mutation", changed: true},
		{name: "stable unknown attempt", err: api.ErrReleaseWorkflowEffectOutcomeUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, verified := sourceStabilityFixture(t)
			plan := &sourceStabilityUploadPlan{}
			execution := &workflowUploadExecution{sourceManifest: &verified.Manifest, plan: plan}
			if test.changed {
				mutateVerifiedSource(t, source)
			}
			reporter := &sourceStabilityReporter{err: test.err}
			ctx := api.WithWorkflowExternalEffectReporter(t.Context(), reporter)
			_, err := execution.Execute(ctx, nil)
			switch {
			case test.changed:
				if !errors.Is(err, preparedrelease.ErrSourceChanged) || reporter.begins != 0 || plan.submits != 0 || plan.receipt.EffectID != "" {
					t.Fatalf("changed source reached fence: err=%v begins=%d submits=%d", err, reporter.begins, plan.submits)
				}
			case test.err != nil:
				if !errors.Is(err, test.err) || reporter.begins != 1 || plan.submits != 0 || plan.receipt.EffectID != "effect" ||
					plan.receipt.OperationID != "operation" {
					t.Fatalf("denied admission lost its diagnostic receipt: err=%v begins=%d submits=%d receipt=%#v", err, reporter.begins, plan.submits, plan.receipt)
				}
			default:
				if err != nil || reporter.begins != 1 || plan.submits != 1 {
					t.Fatalf("stable source rejected: err=%v begins=%d submits=%d", err, reporter.begins, plan.submits)
				}
			}
		})
	}
}

type clientDestinationProbe struct {
	api.ClientService
	probe func()
}

func (c clientDestinationProbe) InjectionDestinationFingerprint(subject api.ClientSubject, torrent api.TorrentResult) (api.WorkflowFingerprint, error) {
	c.probe()
	fingerprint, err := c.ClientService.InjectionDestinationFingerprint(subject, torrent)
	if err != nil {
		return fingerprint, fmt.Errorf("probe injection destination: %w", err)
	}
	return fingerprint, nil
}

func TestResolvedDryRunRequiresExactClientInjectionAuthority(t *testing.T) {
	t.Parallel()
	for _, changed := range []string{"unchanged", "source", "torrent", "destination", "during resolution", "after admission", "no destination with stale source", "skip with stale source"} {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			source, verified := sourceStabilityFixture(t)
			torrentPath := filepath.Join(t.TempDir(), "prepared.torrent")
			if err := os.WriteFile(torrentPath, []byte("prepared torrent"), 0o600); err != nil {
				t.Fatal(err)
			}
			watch, alternate := t.TempDir(), t.TempDir()
			cfg := config.Config{TorrentClients: map[string]config.TorrentClientConfig{
				"original": {Type: "watch", WatchFolder: watch},
				"changed":  {Type: "watch", WatchFolder: alternate},
			}}
			cfg.ClientSetup.DefaultClient = "original"
			execution := &workflowUploadExecution{
				sourceManifest: &verified.Manifest,
				plan: &workflowRetainedUploadPlanFake{preparations: []trackers.RetainedTrackerPreparation{{
					Tracker: "ALPHA", TorrentPath: torrentPath,
				}}},
				clients:               torrentclient.NewService(cfg, nil),
				injectPreparedTorrent: true,
				inputFingerprint:      api.WorkflowFingerprint(verified.Identity.Digest),
				projections:           map[api.TrackerID]api.TrackerReleaseProjection{"ALPHA": {TrackerID: "ALPHA"}},
				trackers:              []api.UploadPlanTracker{{TrackerID: "ALPHA"}},
			}
			reporter := &sourceStabilityReporter{}
			ctx := api.WithWorkflowExternalEffectReporter(t.Context(), reporter)
			if changed == "no destination with stale source" || changed == "skip with stale source" {
				execution.clients = torrentclient.NewService(config.Config{}, nil)
				execution.noSeed = changed == "skip with stale source"
				mutateVerifiedSource(t, source)
				resolved, err := execution.ResolveAction(ctx, "ALPHA", api.RequiredActionResolveTrackerPreparation, true)
				if err != nil {
					t.Fatal(err)
				}
				if _, pending := execution.DryRunInjectionEffect("ALPHA"); pending || reporter.begins != 0 {
					t.Fatal("resolution admitted an external client effect")
				}
				if execution.noSeed {
					if !resolved.Eligible || resolved.ClientInjectionStatus != api.StageStatusSkipped {
						t.Fatalf("explicit skip lost its behavior: %#v", resolved)
					}
				} else if resolved.Eligible || resolved.ClientFailureCode != api.OperationFailureStaleGeneration ||
					len(resolved.Failures) != 1 || resolved.Failures[0].Failure.Recovery != api.OperationRecoveryReprepare {
					t.Fatalf("destination-less dry run accepted a stale source: %#v", resolved)
				}
				return
			}
			replaceTorrent := func() {
				t.Helper()
				if err := os.WriteFile(torrentPath, []byte("changed torrent"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if changed == "during resolution" {
				execution.clients = clientDestinationProbe{ClientService: execution.clients, probe: replaceTorrent}
			}
			resolved, err := execution.ResolveAction(ctx, "ALPHA", api.RequiredActionResolveTrackerPreparation, true)
			if err != nil {
				t.Fatal(err)
			}
			effect, pending := execution.DryRunInjectionEffect("ALPHA")
			if changed == "during resolution" {
				if pending || reporter.begins != 0 || resolved.Eligible || resolved.TorrentArtifactID != "" || len(resolved.Failures) != 1 ||
					resolved.Failures[0].Failure.Code != api.OperationFailureMissingExactTorrent ||
					resolved.Failures[0].Failure.Recovery != api.OperationRecoveryReprepare {
					t.Fatalf("consumed action did not publish reprepare: %#v, pending=%t", resolved, pending)
				}
				return
			}
			if !pending {
				t.Fatal("expected resolved preparation to retain an injection")
			}
			switch changed {
			case "source":
				mutateVerifiedSource(t, source)
			case "torrent":
				replaceTorrent()
			case "after admission":
				reporter.begin = replaceTorrent
			case "destination":
				execution.clientSubject.ClientOverrides.Client = new("changed")
			}
			result, err := execution.CompleteDryRunInjection(ctx, "ALPHA", effect)
			copied, readErr := os.ReadFile(filepath.Join(watch, filepath.Base(torrentPath)))
			if _, err := os.Stat(filepath.Join(alternate, filepath.Base(torrentPath))); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("changed destination received a file: %v", err)
			}
			if changed == "unchanged" {
				if err != nil || reporter.begins != 1 || readErr != nil || string(copied) != "prepared torrent" ||
					result.ClientInjectionStatus != api.StageStatusCompleted {
					t.Fatalf("exact authority did not deliver: status=%s begins=%d error=%v copy=%q / %v", result.ClientInjectionStatus, reporter.begins, err, copied, readErr)
				}
				return
			}
			if changed == "after admission" {
				if err != nil || reporter.begins != 1 || !errors.Is(readErr, os.ErrNotExist) ||
					result.ClientFailureCode != api.OperationFailureMissingExactTorrent {
					t.Fatalf("unmatched admitted copy was not stopped: status=%s code=%s begins=%d copy=%q / %v err=%v",
						result.ClientInjectionStatus, result.ClientFailureCode, reporter.begins, copied, readErr, err)
				}
				return
			}
			if reporter.begins != 0 || !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("changed %s reached the client: begins=%d copy=%q / %v", changed, reporter.begins, copied, readErr)
			}
			if changed != "source" {
				if err == nil {
					t.Fatalf("changed %s did not request a fresh exact plan", changed)
				}
				return
			}
			if err != nil || result.ClientInjectionStatus != api.StageStatusFailed || result.Eligible ||
				result.Status != api.StageStatusFailed || result.ClientFailureCode != api.OperationFailureStaleGeneration ||
				len(result.Failures) != 1 || result.Failures[0].Failure.Recovery != api.OperationRecoveryReprepare {
				t.Fatalf("changed source resolution: status=%s code=%s error=%v", result.ClientInjectionStatus, result.ClientFailureCode, err)
			}
		})
	}
}

func sourceStabilityFixture(t *testing.T) (string, api.VerifiedInputSource) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "Example.Release.2026.mkv")
	content := append(bytes.Repeat([]byte("a"), int(api.SourceContentIdentitySampleBytes)), []byte("original")...)
	if err := os.WriteFile(source, content, 0o600); err != nil {
		t.Fatal(err)
	}
	verified, err := preparedrelease.VerifyInputSource(t.Context(), api.PrepareInput{SourcePath: source})
	if err != nil {
		t.Fatal(err)
	}
	return source, verified
}

func mutateVerifiedSource(t *testing.T, source string) {
	t.Helper()
	file, err := os.OpenFile(source, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte("modified"), api.SourceContentIdentitySampleBytes); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	modified := time.Now().Add(time.Minute)
	if err := os.Chtimes(source, modified, modified); err != nil {
		t.Fatal(err)
	}
}
