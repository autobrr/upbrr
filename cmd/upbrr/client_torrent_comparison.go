// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

const cliTorrentSearchIncompleteWarning = "Some clients or torrents could not be checked."

// printCLIClientTorrents lists compared client torrents grouped by declared
// file sizes, with save locations, for the metadata preview.
func printCLIClientTorrents(output io.Writer, heading string, sources *api.ClientTorrentSources) {
	if sources == nil || (len(sources.Groups) == 0 && !sources.SearchIncomplete) {
		return
	}
	if heading != "" {
		fmt.Fprintln(output, heading)
	}
	for _, group := range sources.Groups {
		comparison, differences := cliTorrentGroupDetails(group)
		fmt.Fprintf(output, "  %s:\n", comparison)
		for _, difference := range differences {
			fmt.Fprintf(output, "    %s\n", difference)
		}
		for _, torrent := range group.Torrents {
			marker := "-"
			if torrent.Selected {
				marker = "*"
			}
			location := ""
			if torrent.SavePath != "" {
				location = " at " + cliTorrentLine(torrent.SavePath)
			}
			fmt.Fprintf(output, "    %s %s%s (%s)\n", marker, cliTorrentName(torrent), location, strings.Join(cliTorrentDetails(torrent), "; "))
		}
	}
	if sources.SearchIncomplete {
		fmt.Fprintln(output, "  "+cliTorrentSearchIncompleteWarning)
	}
}

func cliTorrentGroupDetails(group api.ClientTorrentGroup) (string, []string) {
	switch group.Status {
	case api.TorrentSourceSizeMatched:
		if group.Reusable {
			return "Matching the selected files (reusable)", nil
		}
		return "Matching the selected files (not reusable)", nil
	case api.TorrentSourceSizeMismatched:
		differences := make([]string, 0, len(group.Differences))
		for _, size := range group.Differences {
			differences = append(differences, fmt.Sprintf("%s: local %d B; torrent %d B (difference %+d B)",
				cliTorrentLine(size.Path), size.LocalBytes, size.TorrentBytes, size.TorrentBytes-size.LocalBytes))
		}
		return "Different file sizes", differences
	case api.TorrentSourceSizeUnavailable:
	}
	return "Sizes could not be compared", nil
}

func cliTorrentLine(value string) string {
	return strings.Join(strings.Fields(safeTerminalText(value)), " ")
}

func cliTorrentName(torrent api.ClientTorrentLocation) string {
	return cliTorrentLine(torrent.Name) + " on " + cliTorrentLine(torrent.Client)
}

func cliTorrentDetails(torrent api.ClientTorrentLocation) []string {
	details := []string{cliTorrentLine(torrent.InfoHash)}
	if torrent.PieceLength > 0 {
		details = append(details, "piece "+formatPieceMiB(torrent.PieceLength))
	}
	if link := dataLinkLabel(torrent.DataLink); link != "" {
		details = append(details, link)
	}
	if torrent.ReuseIssue != "" {
		// Preserve spaces within file names while keeping details on one line.
		details = append(details, "not reusable: "+strings.ReplaceAll(safeTerminalText(torrent.ReuseIssue), "\n", " "))
	}
	return details
}

// dataLinkLabel says how a client torrent's data on disk is the selected source.
func dataLinkLabel(link api.TorrentDataLink) string {
	switch link {
	case api.TorrentDataSamePath:
		return "same path as the selected source"
	case api.TorrentDataHardlink:
		return "hardlink of the selected source"
	case api.TorrentDataSymlink:
		return "symlink to the selected source"
	case api.TorrentDataMixedLinks:
		return "hardlinks and symlinks to the selected source"
	default:
		return ""
	}
}

// formatPieceMiB renders a piece length in MiB without rounding power-of-two sizes.
func formatPieceMiB(bytes int64) string {
	return strconv.FormatFloat(float64(bytes)/(1<<20), 'f', -1, 64) + " MiB"
}
