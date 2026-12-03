// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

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

// TorrentSourceSizeEvidence compares one client torrent with the selected local files.
// SavePath is the client-reported save location; metainfo is never exposed.
type TorrentSourceSizeEvidence struct {
	Client      string                        `json:"client"`
	Name        string                        `json:"name"`
	InfoHash    string                        `json:"infoHash"`
	SavePath    string                        `json:"savePath,omitempty"`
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

// ClientTorrentLocation identifies one client torrent and where the client saves it.
type ClientTorrentLocation struct {
	Client   string `json:"client"`
	Name     string `json:"name"`
	InfoHash string `json:"infoHash"`
	SavePath string `json:"savePath,omitempty"`
	// Selected marks the torrent pinned by --infohash or an explicit choice.
	Selected bool `json:"selected,omitempty"`
}

// ClientTorrentGroup lists client torrents that declare identical sizes for the
// selected files. Differences are relative to the local files and shared by every member.
type ClientTorrentGroup struct {
	Status      TorrentSourceSizeStatus       `json:"status"`
	Differences []TorrentSourceSizeDifference `json:"differences,omitempty"`
	Torrents    []ClientTorrentLocation       `json:"torrents"`
}

// ClientTorrentSources groups the client torrents preparation considered for this source.
// Groups matching the local files come first.
type ClientTorrentSources struct {
	Groups           []ClientTorrentGroup `json:"groups"`
	SearchIncomplete bool                 `json:"searchIncomplete,omitempty"`
}

// TorrentSourceConflictCancel is the explicit choice to stop the workflow.
const TorrentSourceConflictCancel = "cancel"

// TorrentSourceIgnoreClients continues without using any client torrent for this source.
const TorrentSourceIgnoreClients = "ignore"

// TorrentSourceOptionValue encodes one selectable torrent. Infohashes never contain ':'.
func TorrentSourceOptionValue(client, infoHash string) string {
	return strings.ToLower(infoHash) + ":" + client
}

// ParseTorrentSourceOptionValue decodes a value produced by TorrentSourceOptionValue.
func ParseTorrentSourceOptionValue(value string) (client, infoHash string, ok bool) {
	infoHash, client, ok = strings.Cut(value, ":")
	if !ok || infoHash == "" || client == "" {
		return "", "", false
	}
	return client, infoHash, true
}

// GroupClientTorrents groups compared torrents by their declared sizes and marks
// the selected torrent. A blank selected client matches the infohash on any client.
func GroupClientTorrents(evidence []TorrentSourceSizeEvidence, selectedClient, selectedHash string, incomplete bool) ClientTorrentSources {
	sources := ClientTorrentSources{Groups: []ClientTorrentGroup{}, SearchIncomplete: incomplete}
	index := make(map[string]int)
	for _, item := range evidence {
		var builder strings.Builder
		builder.WriteString(string(item.Status))
		differences := slices.Clone(item.Differences)
		slices.SortFunc(differences, func(a, b TorrentSourceSizeDifference) int { return strings.Compare(a.Path, b.Path) })
		if item.Status == TorrentSourceSizeMismatched {
			for _, difference := range differences {
				fmt.Fprintf(&builder, "\x00%s\x00%d", difference.Path, difference.TorrentBytes)
			}
		}
		key := builder.String()
		position, exists := index[key]
		if !exists {
			position = len(sources.Groups)
			index[key] = position
			sources.Groups = append(sources.Groups, ClientTorrentGroup{
				Status:      item.Status,
				Differences: differences,
				Torrents:    []ClientTorrentLocation{},
			})
		}
		sources.Groups[position].Torrents = append(sources.Groups[position].Torrents, ClientTorrentLocation{
			Client:   item.Client,
			Name:     item.Name,
			InfoHash: item.InfoHash,
			SavePath: item.SavePath,
			Selected: selectedHash != "" && strings.EqualFold(item.InfoHash, selectedHash) &&
				(selectedClient == "" || item.Client == selectedClient),
		})
	}
	rank := map[TorrentSourceSizeStatus]int{
		TorrentSourceSizeMatched:     0,
		TorrentSourceSizeMismatched:  1,
		TorrentSourceSizeUnavailable: 2,
	}
	slices.SortStableFunc(sources.Groups, func(a, b ClientTorrentGroup) int { return cmp.Compare(rank[a.Status], rank[b.Status]) })
	for _, group := range sources.Groups {
		slices.SortStableFunc(group.Torrents, func(a, b ClientTorrentLocation) int {
			return cmp.Or(strings.Compare(a.Client, b.Client), strings.Compare(a.InfoHash, b.InfoHash))
		})
	}
	return sources
}

// TorrentSourceSelectionRequiredError reports client torrents that disagree with
// the selected files' sizes when no torrent has been pinned.
type TorrentSourceSelectionRequiredError struct {
	SourcePath string
	Sources    ClientTorrentSources
}

func (*TorrentSourceSelectionRequiredError) Error() string {
	return "client torrents disagree with the selected files' sizes; choose the torrent to use"
}

// ClientTorrentPinError reports a pinned infohash that cannot supply this source.
// A pinned torrent is never replaced by another discovered torrent.
type ClientTorrentPinError struct {
	InfoHash    string
	Reason      string
	Differences []TorrentSourceSizeDifference
}

func (e *ClientTorrentPinError) Error() string {
	return fmt.Sprintf("client torrent %s cannot be used for this source: %s", e.InfoHash, e.Reason)
}
