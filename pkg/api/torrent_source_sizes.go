// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import "time"

// TorrentSourceSizeStatus reports what the selected files establish about one client torrent.
type TorrentSourceSizeStatus string

const (
	TorrentSourceSizeMatched     TorrentSourceSizeStatus = "matched"
	TorrentSourceSizeMismatched  TorrentSourceSizeStatus = "mismatched"
	TorrentSourceSizeUnavailable TorrentSourceSizeStatus = "unavailable"
)

// TorrentSourceSizeDifference holds the byte lengths of one mismatching selected file.
type TorrentSourceSizeDifference struct {
	Path         string `json:"path"`
	LocalBytes   int64  `json:"localBytes"`
	TorrentBytes int64  `json:"torrentBytes"`
}

// TorrentSourceSizeEvidence identifies one comparison without exposing local paths or metainfo.
type TorrentSourceSizeEvidence struct {
	Client      string                        `json:"client"`
	Name        string                        `json:"name"`
	InfoHash    string                        `json:"infoHash"`
	Status      TorrentSourceSizeStatus       `json:"status"`
	Differences []TorrentSourceSizeDifference `json:"differences,omitempty"`
}

// TorrentSourceSizeScan retains a size comparison for one exact local inventory.
// An empty candidate list is meaningful when the scan actually ran.
type TorrentSourceSizeScan struct {
	Inventory        WorkflowFingerprint
	ScannedAt        time.Time
	Candidates       []TorrentSourceSizeEvidence
	SearchIncomplete bool
}

// TorrentSourceConflict presents comparison evidence when an existing torrent disagrees
// with a selected local source. A dialog must not infer a default choice.
type TorrentSourceConflict struct {
	Candidates       []TorrentSourceSizeEvidence `json:"candidates"`
	SearchIncomplete bool                        `json:"searchIncomplete,omitempty"`
}

// TorrentSourceConflictCancel is the explicit choice to stop the workflow.
const TorrentSourceConflictCancel = "cancel"
