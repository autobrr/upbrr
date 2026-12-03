// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/clientdiscovery"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/pkg/api"
)

// errTorrentSourceChanged asks for a new preparation instead of deciding at upload.
var errTorrentSourceChanged = errors.New("client torrents changed since preparation; prepare the input again")

// verifyWorkflowTorrentSource re-checks preparation's client torrent decision
// before the reuse probe can take an existing artifact. It never prompts: a
// pinned torrent must still be present with the prepared metainfo, and without
// a pin no client torrent may now disagree with the selected files' sizes.
func (b workflowUploadPlanBuilder) verifyWorkflowTorrentSource(
	ctx context.Context, subject api.UploadSubject, torrentSubject api.TorrentSubject,
) (*api.ClientTorrentCandidate, *clientdiscovery.Evidence, error) {
	if b.clients == nil || !subject.ClientSearchPerformed || strings.EqualFold(filepath.Ext(torrentSubject.SourcePath), ".torrent") {
		return nil, nil, nil
	}
	policy := subject.ClientSearchPolicy
	var found clientdiscovery.Evidence
	if retained := subject.ClientSourceSizeScan; retained != nil && !torrentSubject.ForceRecheck {
		age := time.Since(retained.ScannedAt)
		if age >= 0 && age < workflowUploadPlanTTL {
			_, fingerprint, err := torrent.ResolveSourceSizeInventory(torrentSubject)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve retained torrent source inventory: %w", err)
			}
			if fingerprint != "" && fingerprint == retained.Inventory {
				found = clientdiscovery.Evidence{
					Disposition:                clientdiscovery.DispositionSearched,
					SourceSizeInventory:        fingerprint,
					TorrentSourceSizes:         slices.Clone(retained.Candidates),
					SourceSizeSearchIncomplete: retained.SearchIncomplete,
					TorrentCandidates:          slices.Clone(torrentSubject.ClientTorrentCandidates),
				}
			}
		}
	}
	if found.SourceSizeInventory == "" {
		policy.Skip = false
		fresh, err := clientdiscovery.New(b.clients, api.NopLogger{}).Discover(ctx, clientdiscovery.SearchInput{
			SourcePath:         torrentSubject.SourcePath,
			FileList:           torrentSubject.FileList,
			DiscType:           torrentSubject.DiscType,
			KeepFolder:         torrentSubject.KeepFolder,
			Policy:             policy,
			ForceRecheck:       new(torrentSubject.ForceRecheck),
			FindAllCandidates:  true,
			CompareSourceSizes: true,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("verify client torrent sizes: %w", err)
		}
		found = fresh
	}
	resolved, _, err := clientdiscovery.ResolveSources(found, policy, torrentSubject.SourcePath)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errTorrentSourceChanged, err)
	}
	if strings.TrimSpace(policy.InfoHash) == "" {
		return nil, &resolved, nil
	}
	selected := resolved.TorrentCandidates[0]
	if !slices.ContainsFunc(torrentSubject.ClientTorrentCandidates, func(prepared api.ClientTorrentCandidate) bool {
		return strings.EqualFold(prepared.InfoHash, selected.InfoHash) && prepared.ContentSHA256 == selected.ContentSHA256
	}) {
		return nil, nil, fmt.Errorf("%w: pinned client torrent %s metainfo differs", errTorrentSourceChanged, selected.InfoHash)
	}
	return &selected, &resolved, nil
}
