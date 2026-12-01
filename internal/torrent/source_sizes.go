// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
	"context"
	"fmt"
	"strings"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/pkg/api"
)

// CompareSourceFileSizes compares declared lengths for the canonical submitted files.
// It does not prove byte identity or establish that the torrent's layout is reusable.
func CompareSourceFileSizes(inventory SubmissionContentInventory, info metainfo.Info) (api.TorrentSourceSizeStatus, []api.TorrentSourceSizeDifference) {
	if len(inventory.Files) == 0 || ValidatePieceMetadata(info) != nil {
		return api.TorrentSourceSizeUnavailable, nil
	}

	key := func(path string) string {
		if inventory.Scope == api.SubmissionContentScopeSingleFile {
			return path[strings.LastIndexByte(path, '/')+1:]
		}
		return path
	}
	lengths := make(map[string]int64)
	for _, file := range torrentContentPaths(info) {
		path := key(file.path)
		if _, exists := lengths[path]; exists {
			lengths[path] = -1 // Ambiguous even if duplicate declarations agree.
		} else {
			lengths[path] = file.length
		}
	}

	status := api.TorrentSourceSizeMatched
	var differences []api.TorrentSourceSizeDifference
	for _, local := range inventory.Files {
		length, ok := lengths[key(local.TorrentPath)]
		if !ok || length < 0 {
			status = api.TorrentSourceSizeUnavailable
		} else if length != local.Size {
			differences = append(differences, api.TorrentSourceSizeDifference{
				Path:         local.TorrentPath,
				LocalBytes:   local.Size,
				TorrentBytes: length,
			})
		}
	}
	if len(differences) > 0 {
		status = api.TorrentSourceSizeMismatched
	}
	return status, differences
}

// ReusableClientSource reports whether the captured export can supply at least
// one selected tracker without hashing any data or publishing an artifact.
func (s *Service) ReusableClientSource(ctx context.Context, subject api.TorrentSubject, selected api.ClientTorrentCandidate) (bool, error) {
	if selected.Path == "" || selected.InfoHash == "" || selected.ContentSHA256 == "" {
		return false, nil
	}
	subject.ClientTorrentPath = ""
	subject.ClientTorrentInfoHash = ""
	subject.ClientTorrentCandidates = []api.ClientTorrentCandidate{selected}
	subject.ForceRecheck = false
	for _, tracker := range subject.Trackers {
		if err := ctx.Err(); err != nil {
			return false, fmt.Errorf("check reusable client source: %w", err)
		}
		subject.Trackers = []string{tracker}
		policy := resolveTrackerPolicy(subject, s.registry)
		if validateCandidateTorrentPolicy(selected.Path, policy, subject, s.logger) == nil &&
			validateCandidateTorrentContent(ctx, selected.Path, subject, s.logger) == nil {
			return true, nil
		}
		if s.tmpRoot != "" {
			extraction, err := prepareSingleFileExtraction(selected.Path, subject, policy, s.logger)
			if err != nil {
				return false, err
			}
			if extraction != nil && extraction.plan.tailBytes == 0 {
				return true, nil
			}
		}
	}
	return false, nil
}
