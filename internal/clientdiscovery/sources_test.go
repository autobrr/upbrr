// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package clientdiscovery

import (
	"errors"
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

const (
	pinnedHash  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	siblingHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	otherHash   = "cccccccccccccccccccccccccccccccccccccccc"
)

func comparedEvidence() Evidence {
	return Evidence{
		Disposition:         DispositionSearched,
		SourceSizeInventory: "inventory",
		InfoHash:            siblingHash,
		TorrentPath:         "sibling.torrent",
		TorrentDataVerified: true,
		TorrentSourceSizes: []api.TorrentSourceSizeEvidence{
			{
				Client:   "one",
				InfoHash: pinnedHash,
				Status:   api.TorrentSourceSizeMatched,
			},
			{
				Client:   "two",
				InfoHash: siblingHash,
				Status:   api.TorrentSourceSizeMatched,
			},
			{
				Client:   "two",
				InfoHash: otherHash,
				Status:   api.TorrentSourceSizeMismatched,
				Differences: []api.TorrentSourceSizeDifference{{
					Path:         "Example.mkv",
					LocalBytes:   3,
					TorrentBytes: 4,
				}},
			},
		},
		TorrentCandidates: []api.ClientTorrentCandidate{
			{
				Client:   "one",
				InfoHash: pinnedHash,
				Path:     "pinned.torrent",
			},
			{
				Client:   "two",
				InfoHash: siblingHash,
				Path:     "sibling.torrent",
			},
		},
	}
}

func TestResolveSourcesRequiresChoiceOnlyWhenSizesDisagree(t *testing.T) {
	t.Parallel()
	_, _, err := ResolveSources(comparedEvidence(), api.ClientSearchPolicy{}, "Example.mkv")
	var required *api.TorrentSourceSelectionRequiredError
	if !errors.As(err, &required) || len(required.Sources.Groups) != 2 || required.Sources.Groups[0].Status != api.TorrentSourceSizeMatched ||
		len(required.Sources.Groups[0].Torrents) != 2 {
		t.Fatalf("disagreement = %+v, %v", required, err)
	}
	agreeing := comparedEvidence()
	agreeing.TorrentSourceSizes = agreeing.TorrentSourceSizes[:2]
	resolved, _, err := ResolveSources(agreeing, api.ClientSearchPolicy{}, "Example.mkv")
	if err != nil || len(resolved.TorrentCandidates) != 2 {
		t.Fatalf("agreeing torrents were restricted: %+v, %v", resolved.TorrentCandidates, err)
	}
}

func TestResolveSourcesUsesPinnedTorrentStrictly(t *testing.T) {
	t.Parallel()
	resolved, differing, err := ResolveSources(comparedEvidence(), api.ClientSearchPolicy{InfoHash: pinnedHash}, "Example.mkv")
	if err != nil || differing != 1 || len(resolved.TorrentCandidates) != 1 || resolved.TorrentCandidates[0].Path != "pinned.torrent" ||
		resolved.InfoHash != pinnedHash || resolved.TorrentPath != "" || resolved.TorrentDataVerified {
		t.Fatalf("pinned resolution kept a sibling's exact torrent: %+v differing=%d err=%v", resolved, differing, err)
	}
	exact := comparedEvidence()
	exact.InfoHash, exact.TorrentPath = pinnedHash, "pinned.torrent"
	if resolved, _, err = ResolveSources(exact, api.ClientSearchPolicy{InfoHash: pinnedHash}, "Example.mkv"); err != nil ||
		resolved.TorrentPath != "pinned.torrent" || !resolved.TorrentDataVerified {
		t.Fatalf("pinned exact torrent lost: %+v err=%v", resolved, err)
	}
	withUnavailable := comparedEvidence()
	withUnavailable.TorrentSourceSizes = append([]api.TorrentSourceSizeEvidence{{
		Client:   "default",
		InfoHash: pinnedHash,
		Status:   api.TorrentSourceSizeUnavailable,
	}}, withUnavailable.TorrentSourceSizes...)
	resolved, _, err = ResolveSources(withUnavailable, api.ClientSearchPolicy{InfoHash: pinnedHash}, "Example.mkv")
	if err != nil || len(resolved.TorrentCandidates) != 1 || resolved.TorrentCandidates[0].Client != "one" {
		t.Fatalf("unavailable default masked the valid copy: %+v, %v", resolved.TorrentCandidates, err)
	}
	summary := api.GroupClientTorrents(resolved.TorrentSourceSizes, resolved.TorrentCandidates, "one", pinnedHash, false)
	if len(summary.Groups[0].Torrents) != 2 || !summary.Groups[0].Torrents[1].Reusable || summary.Groups[0].Torrents[1].Selected {
		t.Fatalf("pin changed its sibling's layout eligibility: %+v", summary.Groups[0])
	}

	for _, test := range []struct {
		name   string
		policy api.ClientSearchPolicy
		edit   func(*Evidence)
		reason string
	}{
		{
			name:   "differing sizes",
			policy: api.ClientSearchPolicy{InfoHash: otherHash},
			reason: "its file sizes differ from the selected files",
		},
		{
			name:   "other client",
			policy: api.ClientSearchPolicy{InfoHash: pinnedHash, Client: new("two")},
			reason: "it was not found in the searched clients",
		},
		{
			name:   "no reusable export",
			policy: api.ClientSearchPolicy{InfoHash: pinnedHash},
			edit:   func(evidence *Evidence) { evidence.TorrentCandidates = evidence.TorrentCandidates[1:] },
			reason: "its file layout does not match the selected source",
		},
		{
			name:   "no search",
			policy: api.ClientSearchPolicy{InfoHash: pinnedHash},
			edit:   func(evidence *Evidence) { evidence.Disposition = DispositionUnavailable },
			reason: "no torrent client could be searched",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			evidence := comparedEvidence()
			if test.edit != nil {
				test.edit(&evidence)
			}
			_, _, err := ResolveSources(evidence, test.policy, "Example.mkv")
			var pinErr *api.ClientTorrentPinError
			if !errors.As(err, &pinErr) || pinErr.Reason != test.reason {
				t.Fatalf("pin error = %v, want reason %q", err, test.reason)
			}
			if test.name == "differing sizes" && len(pinErr.Differences) != 1 {
				t.Fatalf("pin error lost the size difference: %+v", pinErr)
			}
		})
	}
}
