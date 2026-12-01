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
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/pkg/api"
)

// inspectWorkflowTorrentSource runs before the reuse probe can take an existing
// artifact from disk. Only an answer for the identical fresh conflict can pin a
// captured artifact; a missing answer can never fall through to generation.
func (b workflowUploadPlanBuilder) inspectWorkflowTorrentSource(
	ctx context.Context, policy api.ClientSearchPolicy, subject api.TorrentSubject,
	retained *api.TorrentSourceSizeScan, choice *releaseworkflow.TorrentSourceChoice,
) (*api.ClientTorrentCandidate, *clientdiscovery.Evidence, error) {
	if b.clients == nil || strings.EqualFold(filepath.Ext(subject.SourcePath), ".torrent") {
		return nil, nil, nil
	}
	discovery := clientdiscovery.New(b.clients, api.NopLogger{})
	var found clientdiscovery.Evidence
	if retained != nil && choice == nil && !subject.ForceRecheck {
		age := time.Since(retained.ScannedAt)
		if age >= 0 && age < workflowUploadPlanTTL {
			_, fingerprint, err := torrent.ResolveSourceSizeInventory(subject)
			if err != nil {
				return nil, nil, fmt.Errorf("resolve retained torrent source inventory: %w", err)
			}
			if fingerprint != "" && fingerprint == retained.Inventory {
				found = clientdiscovery.Evidence{
					SourceSizeInventory:        fingerprint,
					TorrentSourceSizes:         slices.Clone(retained.Candidates),
					SourceSizeSearchIncomplete: retained.SearchIncomplete,
					TorrentCandidates:          subject.ClientTorrentCandidates,
				}
			}
		}
	}
	if found.SourceSizeInventory == "" {
		// Upload-time reuse can search even when preparation discovery was skipped.
		policy.Skip = false
		fresh, err := discovery.Discover(ctx, clientdiscovery.SearchInput{
			SourcePath:         subject.SourcePath,
			FileList:           subject.FileList,
			DiscType:           subject.DiscType,
			KeepFolder:         subject.KeepFolder,
			Policy:             policy,
			FindAllCandidates:  true,
			CompareSourceSizes: true,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("inspect client torrent sizes: %w", err)
		}
		found = fresh
	}
	evidence := found.TorrentSourceSizes
	hasMismatch := slices.ContainsFunc(evidence, func(item api.TorrentSourceSizeEvidence) bool {
		return item.Status == api.TorrentSourceSizeMismatched
	})
	if !hasMismatch && choice == nil {
		return nil, &found, nil
	}
	if !hasMismatch && len(evidence) == 0 {
		return nil, nil, errors.New("previously selected torrent source could not be verified; prepare the input again")
	}
	slices.SortStableFunc(evidence, func(a, b api.TorrentSourceSizeEvidence) int {
		return strings.Compare(a.Client+"\x00"+a.InfoHash, b.Client+"\x00"+b.InfoHash)
	})
	conflict := &releaseworkflow.TorrentSourceConflictError{
		Conflict: api.TorrentSourceConflict{Candidates: evidence, SearchIncomplete: found.SourceSizeSearchIncomplete},
	}
	options := make(map[string]api.ClientTorrentCandidate)
	forcedRehash := subject.TorrentOverrides.Rehash != nil && *subject.TorrentOverrides.Rehash
	if policyCheck, ok := b.torrents.(interface {
		ReusableClientSource(context.Context, api.TorrentSubject, api.ClientTorrentCandidate) (bool, error)
	}); ok && !forcedRehash {
		for _, item := range evidence {
			if item.Status != api.TorrentSourceSizeMatched {
				continue
			}
			idx := slices.IndexFunc(found.TorrentCandidates, func(c api.ClientTorrentCandidate) bool {
				return c.Client == item.Client && strings.EqualFold(c.InfoHash, item.InfoHash)
			})
			if idx < 0 {
				continue
			}
			candidate := found.TorrentCandidates[idx]
			reusable, err := policyCheck.ReusableClientSource(ctx, subject, candidate)
			if err != nil {
				return nil, nil, fmt.Errorf("check reusable client source: %w", err)
			}
			if !reusable {
				continue
			}
			id, err := api.CanonicalWorkflowFingerprint([]string{candidate.Client, candidate.InfoHash, candidate.ContentSHA256})
			if err != nil {
				return nil, nil, fmt.Errorf("fingerprint reusable client source: %w", err)
			}
			if _, duplicate := options[string(id)]; duplicate {
				continue
			}
			options[string(id)] = candidate
			conflict.Options = append(conflict.Options, api.RequiredActionOption{
				Value: string(id), Label: fmt.Sprintf("Use %s on %s (%s)", item.Name, item.Client, item.InfoHash),
			})
		}
	}
	conflict.Options = append(conflict.Options, api.RequiredActionOption{Value: api.TorrentSourceConflictCancel, Label: "Cancel"})
	fingerprint, err := api.CanonicalWorkflowFingerprint(struct {
		Conflict api.TorrentSourceConflict
		Options  []api.RequiredActionOption
	}{conflict.Conflict, conflict.Options})
	if err != nil {
		return nil, nil, fmt.Errorf("fingerprint client torrent size conflict: %w", err)
	}
	conflict.Fingerprint = fingerprint
	if choice != nil && choice.Fingerprint == conflict.Fingerprint {
		if selected, ok := options[choice.Value]; ok {
			if subject.ForceRecheck {
				rechecked, err := discovery.Discover(ctx, clientdiscovery.SearchInput{
					SourcePath:      subject.SourcePath,
					FileList:        subject.FileList,
					DiscType:        subject.DiscType,
					KeepFolder:      subject.KeepFolder,
					Policy:          api.ClientSearchPolicy{InfoHash: selected.InfoHash, Client: &selected.Client},
					ForceRecheck:    new(true),
					RequireInfoHash: true,
				})
				if err != nil {
					return nil, nil, fmt.Errorf("recheck selected client torrent: %w", err)
				}
				for _, candidate := range rechecked.TorrentCandidates {
					if strings.EqualFold(candidate.InfoHash, selected.InfoHash) && candidate.ContentSHA256 == selected.ContentSHA256 {
						selected.Path = candidate.Path
						return &selected, &found, nil
					}
				}
				return nil, nil, errors.New("rechecked client torrent changed; prepare the input again")
			}
			return &selected, &found, nil
		}
	}
	return nil, nil, conflict
}
