// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestWorkflowTorrentSourceConfirmationPinsCapturedExport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source, candidates := issue860CandidateFixture(t)
	match := candidates[1]
	capture := func() api.ClientTorrentCandidate {
		t.Helper()
		data, err := os.ReadFile(match.Path)
		if err != nil {
			t.Fatal(err)
		}
		match.ContentSHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
		match.Client = "first"
		return match
	}
	clients := &issue860Client{result: api.ClientSearchResult{
		TorrentCandidates: []api.ClientTorrentCandidate{capture()},
		TorrentSourceSizes: []api.TorrentSourceSizeEvidence{
			{
				Client:   "first",
				Name:     "Example good",
				InfoHash: match.InfoHash,
				Status:   api.TorrentSourceSizeMatched,
			},
			{
				Client:   "second",
				Name:     "Example mismatch",
				InfoHash: "bad-hash",
				Status:   api.TorrentSourceSizeMismatched,
				Differences: []api.TorrentSourceSizeDifference{{
					Path:         "video.mkv",
					LocalBytes:   11,
					TorrentBytes: 12,
				}},
			},
		},
	}}
	builder := workflowUploadPlanBuilder{torrents: torrent.NewService(api.NopLogger{}, t.TempDir()), clients: clients}
	subject := api.TorrentSubject{
		SourcePath: source,
		SourceSize: 11,
		Trackers:   []string{"PTP"},
	}
	policy := api.ClientSearchPolicy{}
	selected, _, err := builder.inspectWorkflowTorrentSource(ctx, policy, subject, nil, nil)
	var conflict *releaseworkflow.TorrentSourceConflictError
	if !errors.As(err, &conflict) || selected != nil || len(conflict.Options) != 2 {
		t.Fatalf("initial scan selected %v or lost the conflict: %v", selected, err)
	}
	answer := &releaseworkflow.TorrentSourceChoice{Value: conflict.Options[0].Value, Fingerprint: conflict.Fingerprint}
	subject.ForceRecheck = true
	selected, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, nil, answer)
	if err != nil || selected == nil || *selected != match {
		t.Fatalf("explicit confirmation selected %v, %v; want captured %v", selected, err, match)
	}
	if clients.searches != 3 || !clients.subject.RequireInfoHash || clients.subject.InfoHash != match.InfoHash ||
		clients.subject.ClientOverrides.Client == nil || *clients.subject.ClientOverrides.Client != match.Client ||
		clients.subject.ClientOverrides.ForceRecheck == nil || !*clients.subject.ClientOverrides.ForceRecheck {
		t.Fatalf("selected export was not rechecked on its exact client: searches=%d subject=%+v", clients.searches, clients.subject)
	}
	subject.TorrentOverrides.Rehash = new(true)
	selected, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, nil, nil)
	if selected != nil || !errors.As(err, &conflict) || len(conflict.Options) != 1 || conflict.Options[0].Value != api.TorrentSourceConflictCancel {
		t.Fatalf("rehash conflict was skipped or offered reuse: selected=%v err=%v", selected, err)
	}
	subject.TorrentOverrides.Rehash = nil
	// A replacement export with the same reported client/hash is not approval
	// for different bytes, including a changed metainfo envelope.
	clients.result.TorrentCandidates[0].ContentSHA256 = "changed"
	selected, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, nil, answer)
	if selected != nil || !errors.As(err, &conflict) || len(conflict.Options) != 1 || conflict.Options[0].Value != api.TorrentSourceConflictCancel {
		t.Fatalf("stale confirmation permitted reuse: selected=%v options=%v err=%v", selected, conflict.Options, err)
	}
}

func TestWorkflowTorrentSourceReusesExactPreparationScan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source, _ := issue860CandidateFixture(t)
	subject := api.TorrentSubject{SourcePath: source}
	inventory, complete, err := torrent.ResolveSubmissionContentInventory(subject)
	if err != nil || !complete {
		t.Fatalf("source inventory missing: %v", err)
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(inventory)
	if err != nil {
		t.Fatal(err)
	}
	retained := &api.TorrentSourceSizeScan{Inventory: fingerprint, ScannedAt: time.Now()}
	clients := &issue860Client{}
	builder := workflowUploadPlanBuilder{clients: clients}
	policy := api.ClientSearchPolicy{}

	// Even a scan with no client candidates is evidence, not an absent scan.
	_, scan, err := builder.inspectWorkflowTorrentSource(ctx, policy, subject, retained, nil)
	if err != nil || scan == nil || clients.searches != 0 {
		t.Fatalf("exact preparation scan was not reused: searches=%d scan=%v err=%v", clients.searches, scan, err)
	}
	retained.Candidates = []api.TorrentSourceSizeEvidence{{Status: api.TorrentSourceSizeMismatched}}
	_, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, retained, nil)
	var conflict *releaseworkflow.TorrentSourceConflictError
	if !errors.As(err, &conflict) || clients.searches != 0 {
		t.Fatalf("known preparation conflict lost or searched again: searches=%d err=%v", clients.searches, err)
	}
	retained.ScannedAt = time.Now().Add(-workflowUploadPlanTTL)
	_, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, retained, nil)
	if err != nil || clients.searches != 1 {
		t.Fatalf("expired inventory scan was reused: searches=%d err=%v", clients.searches, err)
	}
	retained.ScannedAt = time.Now()
	// The canonical inventory changes when a selected local file changes length.
	f, err := os.OpenFile(inventory.Files[0].LocalPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := f.WriteString("x")
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	_, _, err = builder.inspectWorkflowTorrentSource(ctx, policy, subject, retained, nil)
	if err != nil || clients.searches != 2 {
		t.Fatalf("changed inventory reused stale evidence: searches=%d err=%v", clients.searches, err)
	}
}
