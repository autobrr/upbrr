// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestWorkflowTorrentSourceVerifiesPinnedExportWithoutPrompting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source, candidates := issue860CandidateFixture(t)
	match := candidates[1]
	data, err := os.ReadFile(match.Path)
	if err != nil {
		t.Fatal(err)
	}
	match.ContentSHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	match.Client = "first"
	mismatched := api.TorrentSourceSizeEvidence{
		Client:   "second",
		Name:     "Example mismatch",
		InfoHash: "bad-hash",
		Status:   api.TorrentSourceSizeMismatched,
		Differences: []api.TorrentSourceSizeDifference{{
			Path:         "video.mkv",
			LocalBytes:   11,
			TorrentBytes: 12,
		}},
	}
	clients := &issue860Client{result: api.ClientSearchResult{
		SourceSizeInventory: "inventory",
		TorrentCandidates:   []api.ClientTorrentCandidate{match},
		TorrentSourceSizes: []api.TorrentSourceSizeEvidence{
			{
				Client:   "first",
				Name:     "Example good",
				InfoHash: match.InfoHash,
				Status:   api.TorrentSourceSizeMatched,
			},
			mismatched,
		},
	}}
	builder := workflowUploadPlanBuilder{clients: clients}
	upload := api.UploadSubject{
		ClientSearchPerformed: true,
		ClientSearchPolicy:    api.ClientSearchPolicy{InfoHash: match.InfoHash, Client: new("first")},
	}
	subject := api.TorrentSubject{
		SourcePath:              source,
		SourceSize:              11,
		ClientTorrentCandidates: []api.ClientTorrentCandidate{match},
	}

	// A pinned torrent keeps upload going despite differing siblings.
	selected, _, err := builder.verifyWorkflowTorrentSource(ctx, upload, subject)
	if err != nil || selected == nil || *selected != match {
		t.Fatalf("pinned export = %v, %v; want %v", selected, err, match)
	}
	if !clients.subject.CompareSourceSizes || clients.subject.InfoHash != match.InfoHash {
		t.Fatalf("verification did not compare the pinned torrent: %+v", clients.subject)
	}
	// Different bytes under the same client and hash are not the prepared torrent.
	clients.result.TorrentCandidates[0].ContentSHA256 = "changed"
	if selected, _, err = builder.verifyWorkflowTorrentSource(ctx, upload, subject); selected != nil || !errors.Is(err, errTorrentSourceChanged) {
		t.Fatalf("changed pinned metainfo was accepted: selected=%v err=%v", selected, err)
	}
	clients.result.TorrentCandidates[0].ContentSHA256 = match.ContentSHA256
	clients.result.TorrentSourceSizes = []api.TorrentSourceSizeEvidence{mismatched}
	var pinErr *api.ClientTorrentPinError
	if _, _, err = builder.verifyWorkflowTorrentSource(ctx, upload, subject); !errors.Is(err, errTorrentSourceChanged) || !errors.As(err, &pinErr) {
		t.Fatalf("missing pinned torrent fell back to another source: %v", err)
	}

	searches := clients.searches
	upload.ClientSearchPerformed = false
	if selected, scan, err := builder.verifyWorkflowTorrentSource(ctx, upload, subject); err != nil || selected != nil || scan != nil || clients.searches != searches {
		t.Fatalf("verification searched although preparation did not: searches=%d err=%v", clients.searches-searches, err)
	}
}

func TestWorkflowTorrentSourceRechecksWithoutBlockingOnDifferingSiblings(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source, _ := issue860CandidateFixture(t)
	subject := api.TorrentSubject{SourcePath: source}
	clients := &issue860Client{}
	builder := workflowUploadPlanBuilder{clients: clients}
	upload := api.UploadSubject{ClientSearchPerformed: true}
	_, scan, err := builder.verifyWorkflowTorrentSource(ctx, upload, subject)
	if err != nil || scan == nil || clients.searches != 1 {
		t.Fatalf("first comparison: searches=%d scan=%v err=%v", clients.searches, scan, err)
	}
	execution := &workflowUploadExecution{verifyTorrentSource: func(ctx context.Context) error {
		_, _, err := builder.verifyWorkflowTorrentSource(ctx, upload, subject)
		return err
	}}
	clients.result.TorrentSourceSizes = []api.TorrentSourceSizeEvidence{{Status: api.TorrentSourceSizeMismatched}}
	if err := execution.VerifyTorrentSource(ctx); err != nil || clients.searches != 2 {
		t.Fatalf("submission did not recheck without blocking: searches=%d err=%v", clients.searches, err)
	}
}

func TestWorkflowTorrentSourceHashesWhenNoCurrentCandidateMatches(t *testing.T) {
	t.Parallel()
	source, candidates := issue860CandidateFixture(t)
	clients := &issue860Client{result: api.ClientSearchResult{
		TorrentSourceSizes: []api.TorrentSourceSizeEvidence{{
			InfoHash: candidates[0].InfoHash,
			Status:   api.TorrentSourceSizeMismatched,
		}},
	}}
	builder := workflowUploadPlanBuilder{torrents: torrent.NewService(api.NopLogger{}, t.TempDir()), clients: clients}
	upload := api.UploadSubject{ClientSearchPerformed: true}
	input := api.TorrentSubject{SourcePath: source, ClientTorrentCandidates: candidates}
	hashed := false
	ctx := api.WithUploadProgressReporter(t.Context(), func(update api.UploadProgressUpdate) {
		hashed = hashed || update.TotalPieces > 0
	})
	_, scan, err := builder.verifyWorkflowTorrentSource(ctx, upload, input)
	if err != nil || scan == nil {
		t.Fatalf("source revalidation failed: %v", err)
	}
	if _, err := builder.prepareWorkflowTorrent(ctx, upload, input, scan); err != nil || !hashed || clients.searches != 1 {
		t.Fatalf("did not hash local input with no current reusable candidate: hashed=%t searches=%d err=%v", hashed, clients.searches, err)
	}
}
