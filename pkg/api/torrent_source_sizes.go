// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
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

// TorrentDataLink reports how a torrent's data on disk relates to the selected files.
type TorrentDataLink string

const (
	// TorrentDataSamePath means the torrent's data is at the selected files' own paths.
	TorrentDataSamePath TorrentDataLink = "same_path"
	// TorrentDataHardlink means the torrent's data is a hardlink of the selected files.
	TorrentDataHardlink TorrentDataLink = "hardlink"
	// TorrentDataSymlink means the torrent's data path resolves to the selected files through a symlink.
	TorrentDataSymlink TorrentDataLink = "symlink"
	// TorrentDataMixedLinks means the selected files are reached through both hardlinks and symlinks.
	TorrentDataMixedLinks TorrentDataLink = "mixed"
)

// TorrentSourceSizeEvidence compares one client torrent with the selected local files.
// SavePath is the client-reported save location; metainfo is never exposed.
type TorrentSourceSizeEvidence struct {
	Client      string                        `json:"client"`
	Name        string                        `json:"name"`
	InfoHash    string                        `json:"infoHash"`
	SavePath    string                        `json:"savePath,omitempty"`
	Status      TorrentSourceSizeStatus       `json:"status"`
	Differences []TorrentSourceSizeDifference `json:"differences,omitempty"`
	// PieceLength is the torrent's piece size in bytes when its metainfo was read.
	PieceLength int64 `json:"pieceLength,omitempty"`
	// DataLink is set when every selected file is this torrent's file on disk,
	// rather than only a file of the same size, and says how it is linked.
	DataLink TorrentDataLink `json:"dataLink,omitempty"`
	// ReuseIssue explains why a torrent with matching sizes cannot supply this
	// source, such as a file name that differs from the selected file.
	ReuseIssue string `json:"reuseIssue,omitempty"`
	// Reusable survives narrowing the upload candidates to a selected source.
	Reusable bool `json:"-"`
	// SavePathAuthority is set only when redaction leaves the reported path intact.
	SavePathAuthority WorkflowFingerprint `json:"-"`
}

// ClientTorrentLocation identifies one client torrent and where the client saves it.
type ClientTorrentLocation struct {
	Client   string `json:"client"`
	Name     string `json:"name"`
	InfoHash string `json:"infoHash"`
	SavePath string `json:"savePath,omitempty"`
	// PieceLength is the torrent's piece size in bytes when known.
	PieceLength int64 `json:"pieceLength,omitempty"`
	// DataLink says how the torrent's data on disk is the selected files, when it is.
	DataLink TorrentDataLink `json:"dataLink,omitempty"`
	// ReuseIssue explains why a torrent with matching sizes is not reusable.
	ReuseIssue string `json:"reuseIssue,omitempty"`
	// Reusable marks a torrent whose file layout matches the selected source, so
	// its export can be used for this release.
	Reusable bool `json:"reusable,omitempty"`
	Pinnable bool `json:"-"`
	// Selected marks the torrent pinned by --infohash or an explicit choice.
	Selected bool `json:"selected,omitempty"`
}

// ClientTorrentGroup lists client torrents that declare identical sizes for the
// selected files. Matched groups are split by whether their export can be
// reused for this source. Differences are relative to the local files and
// shared by every member.
type ClientTorrentGroup struct {
	Status      TorrentSourceSizeStatus       `json:"status"`
	Reusable    bool                          `json:"reusable,omitempty"`
	Differences []TorrentSourceSizeDifference `json:"differences,omitempty"`
	Torrents    []ClientTorrentLocation       `json:"torrents"`
}

// ClientTorrentSources groups the client torrents preparation considered for this source.
// Reusable groups matching the local files come first, followed by non-reusable
// matching groups, mismatched groups and uncompared torrents.
type ClientTorrentSources struct {
	Groups           []ClientTorrentGroup `json:"groups"`
	SearchIncomplete bool                 `json:"searchIncomplete,omitempty"`
	// SavePathAuthorities holds private, durable discovery evidence by option value.
	SavePathAuthorities map[string]WorkflowFingerprint `json:"savePathAuthorities,omitempty" openapi:"-"`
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

// GroupClientTorrents groups compared torrents by their declared sizes (and,
// for matching sizes, by whether candidates supply a reusable export) and marks
// the selected torrent. A blank selected client matches the infohash on any client.
func GroupClientTorrents(
	evidence []TorrentSourceSizeEvidence,
	candidates []ClientTorrentCandidate,
	selectedClient, selectedHash string,
	incomplete bool,
) ClientTorrentSources {
	sources := ClientTorrentSources{Groups: []ClientTorrentGroup{}, SearchIncomplete: incomplete}
	index := make(map[string]int)
	for _, item := range evidence {
		if item.SavePathAuthority != "" {
			if sources.SavePathAuthorities == nil {
				sources.SavePathAuthorities = make(map[string]WorkflowFingerprint)
			}
			sources.SavePathAuthorities[TorrentSourceOptionValue(item.Client, item.InfoHash)] = item.SavePathAuthority
		}
		candidateIndex := slices.IndexFunc(candidates, func(candidate ClientTorrentCandidate) bool {
			return !candidate.AlternativeLayout && strings.EqualFold(candidate.InfoHash, item.InfoHash) &&
				(candidate.Client == "" || candidate.Client == item.Client)
		})
		reusable := item.Status == TorrentSourceSizeMatched && (item.Reusable || candidateIndex >= 0)
		var builder strings.Builder
		builder.WriteString(string(item.Status))
		if reusable {
			builder.WriteString("\x00reusable")
		}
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
				Reusable:    reusable,
				Differences: differences,
				Torrents:    []ClientTorrentLocation{},
			})
		}
		sources.Groups[position].Torrents = append(sources.Groups[position].Torrents, ClientTorrentLocation{
			Client:      item.Client,
			Name:        item.Name,
			InfoHash:    item.InfoHash,
			SavePath:    item.SavePath,
			PieceLength: item.PieceLength,
			DataLink:    item.DataLink,
			Reusable:    reusable,
			ReuseIssue:  reuseIssue(item, reusable),
			Pinnable:    reusable && candidateIndex >= 0 && !candidates[candidateIndex].NeedsTailHash,
			Selected: selectedHash != "" && strings.EqualFold(item.InfoHash, selectedHash) &&
				(selectedClient == "" || item.Client == selectedClient),
		})
	}
	groupRank := func(group ClientTorrentGroup) int {
		switch group.Status {
		case TorrentSourceSizeMatched:
			if group.Reusable {
				return 0
			}
			return 1
		case TorrentSourceSizeMismatched:
			return 2
		case TorrentSourceSizeUnavailable:
			return 3
		default:
			return 4
		}
	}
	slices.SortStableFunc(sources.Groups, func(a, b ClientTorrentGroup) int { return cmp.Compare(groupRank(a), groupRank(b)) })
	for _, group := range sources.Groups {
		slices.SortStableFunc(group.Torrents, func(a, b ClientTorrentLocation) int {
			return cmp.Or(strings.Compare(a.Client, b.Client), strings.Compare(a.InfoHash, b.InfoHash))
		})
	}
	return sources
}

// reuseIssue keeps a non-reusable matching torrent's reason, or names the
// layout as the cause when discovery recorded none.
func reuseIssue(item TorrentSourceSizeEvidence, reusable bool) string {
	if reusable || item.Status != TorrentSourceSizeMatched {
		return ""
	}
	if item.ReuseIssue != "" {
		return item.ReuseIssue
	}
	return "its file layout differs from the selected source"
}

// TorrentSourceSelectionRequiredError reports client torrents that disagree with
// the selected files' sizes when no torrent has been pinned.
type TorrentSourceSelectionRequiredError struct {
	SourcePath string
	Sources    ClientTorrentSources
	Prompt     string
}

func (e *TorrentSourceSelectionRequiredError) Error() string {
	if e.Prompt != "" {
		return e.Prompt
	}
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
