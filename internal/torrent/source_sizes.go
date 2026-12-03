// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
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
