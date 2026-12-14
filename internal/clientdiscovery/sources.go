// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package clientdiscovery

import (
	"slices"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

// ResolveSources applies the source-of-truth contract to compared evidence.
//
// A pinned torrent must be found, declare the selected files' sizes and
// supply a reusable export. Only that export remains a reuse candidate.
// The returned count identifies differing torrents excluded by the pin.
func ResolveSources(evidence Evidence, policy api.ClientSearchPolicy) (Evidence, int, error) {
	pinned := strings.ToLower(strings.TrimSpace(policy.InfoHash))
	if pinned == "" {
		return evidence, 0, nil
	}
	if evidence.Disposition != DispositionSearched {
		return evidence, 0, &api.ClientTorrentPinError{InfoHash: pinned, Reason: "no torrent client could be searched"}
	}
	// Preserve sibling reusability in the comparison after narrowing the candidates.
	evidence.TorrentSourceSizes = slices.Clone(evidence.TorrentSourceSizes)
	for i, item := range evidence.TorrentSourceSizes {
		reusable := slices.ContainsFunc(evidence.TorrentCandidates, func(candidate api.ClientTorrentCandidate) bool {
			return !candidate.AlternativeLayout && strings.EqualFold(candidate.InfoHash, item.InfoHash) &&
				(candidate.Client == "" || candidate.Client == item.Client)
		})
		evidence.TorrentSourceSizes[i].Reusable = item.Reusable || reusable
	}
	client := ""
	if policy.Client != nil && !strings.EqualFold(strings.TrimSpace(*policy.Client), "none") {
		client = strings.TrimSpace(*policy.Client)
	}
	sameTorrent := func(hash, owner string) bool {
		return strings.EqualFold(hash, pinned) && (client == "" || owner == "" || strings.EqualFold(owner, client))
	}
	differing := 0
	index := slices.IndexFunc(evidence.TorrentCandidates, func(candidate api.ClientTorrentCandidate) bool {
		if candidate.AlternativeLayout || !sameTorrent(candidate.InfoHash, candidate.Client) {
			return false
		}
		return evidence.SourceSizeInventory == "" || slices.ContainsFunc(evidence.TorrentSourceSizes, func(item api.TorrentSourceSizeEvidence) bool {
			return sameTorrent(item.InfoHash, item.Client) && item.Status == api.TorrentSourceSizeMatched &&
				(candidate.Client == "" || strings.EqualFold(candidate.Client, item.Client))
		})
	})
	if evidence.SourceSizeInventory != "" {
		first := slices.IndexFunc(evidence.TorrentSourceSizes, func(item api.TorrentSourceSizeEvidence) bool {
			return sameTorrent(item.InfoHash, item.Client)
		})
		if first < 0 {
			return evidence, 0, &api.ClientTorrentPinError{InfoHash: pinned, Reason: "it was not found in the searched clients"}
		}
		selected := evidence.TorrentSourceSizes[first]
		switch {
		case index < 0 && selected.Status == api.TorrentSourceSizeMismatched:
			return evidence, 0, &api.ClientTorrentPinError{
				InfoHash:    pinned,
				Reason:      "its file sizes differ from the selected files",
				Differences: slices.Clone(selected.Differences),
			}
		case index < 0 && selected.Status == api.TorrentSourceSizeUnavailable:
			return evidence, 0, &api.ClientTorrentPinError{InfoHash: pinned, Reason: "its file sizes could not be compared with the selected files"}
		}
		for _, item := range evidence.TorrentSourceSizes {
			if item.Status == api.TorrentSourceSizeMismatched {
				differing++
			}
		}
	}
	if index < 0 {
		return evidence, 0, &api.ClientTorrentPinError{InfoHash: pinned, Reason: "its file layout does not match the selected source"}
	}
	candidate := evidence.TorrentCandidates[index]
	// The exact-layout path is kept only when it is the pinned torrent's; a
	// pinned wrapper remains a reuse candidate, never the source torrent.
	if !strings.EqualFold(evidence.InfoHash, candidate.InfoHash) || evidence.TorrentPath != candidate.Path {
		evidence.TorrentPath, evidence.TorrentDataVerified = "", false
	}
	evidence.InfoHash = candidate.InfoHash
	evidence.TorrentCandidates = []api.ClientTorrentCandidate{candidate}
	return evidence, differing, nil
}
