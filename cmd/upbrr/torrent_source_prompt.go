// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

const cliTorrentSearchIncompleteWarning = "Some clients or torrents could not be checked."

var errUnattendedTorrentSource = errors.New(
	"upbrr: unattended preparation found client torrents whose file sizes differ from the selected files; " +
		"pass --infohash to choose the torrent, or use --unattended_confirm/--uac to choose interactively",
)

func (s *cliWorkflowSession) selectTorrentSource(ctx context.Context, reader *bufio.Reader, action api.RequiredAction) (string, error) {
	if s.intent.interaction == api.InteractionModeUnattended {
		printCLIClientTorrents(s.streams.out, "Client torrent comparison:", action.TorrentSources)
		return "", errUnattendedTorrentSource
	}
	s.bindAction(ctx, action, action.Prompt)
	return selectCLIRequiredActionOption(reader, s.streams.out, action, cliTorrentSourcePrompt(action))
}

func cliTorrentSourcePrompt(action api.RequiredAction) cliPrompt {
	prompt := cliPrompt{
		Kind:            cliPromptSelect,
		Question:        "Torrent source number: ",
		Evidence:        safeTerminalText(action.Prompt),
		Required:        true,
		NumberedOptions: true,
		Options:         make([]cliPromptOption, len(action.Options)),
	}
	byTorrent := make(map[string]int, len(action.Options))
	for index, option := range action.Options {
		label := cliTorrentLine(option.Label)
		detail := ""
		switch option.Value {
		case api.TorrentSourceIgnoreClients:
			label = "Create a new torrent from the selected files"
			detail = "Keeps the selected input without using a client torrent."
		case api.TorrentSourceConflictCancel:
			label = "Cancel the workflow"
		default:
			if client, hash, ok := api.ParseTorrentSourceOptionValue(option.Value); ok {
				byTorrent[api.TorrentSourceOptionValue(client, hash)] = index
			}
		}
		prompt.Options[index] = cliPromptOption{
			Label:  label,
			Value:  strconv.Itoa(index + 1),
			Detail: detail,
		}
	}
	if action.TorrentSources == nil {
		return prompt
	}

	evidenceOnly := api.ClientTorrentSources{SearchIncomplete: action.TorrentSources.SearchIncomplete}
	for _, group := range action.TorrentSources.Groups {
		unavailable := group
		unavailable.Torrents = nil
		comparison, differences := cliTorrentGroupDetails(group)
		for _, torrent := range group.Torrents {
			index, offered := byTorrent[api.TorrentSourceOptionValue(torrent.Client, torrent.InfoHash)]
			if !offered {
				unavailable.Torrents = append(unavailable.Torrents, torrent)
				continue
			}
			option := &prompt.Options[index]
			option.Label = cliTorrentName(torrent)
			var details strings.Builder
			fmt.Fprintln(&details, "Keeps the selected input and pins this client torrent.")
			fmt.Fprintln(&details, comparison)
			for _, difference := range differences {
				fmt.Fprintln(&details, difference)
			}
			if torrent.SavePath != "" {
				//logpolicy:allow the local source-choice prompt displays the redacted client save location
				fmt.Fprintln(&details, "Save location:", cliTorrentLine(torrent.SavePath))
			}
			fmt.Fprintln(&details, "Infohash:", strings.Join(cliTorrentDetails(torrent), "; "))
			if torrent.Selected {
				fmt.Fprintln(&details, "Pinned for upload")
			}
			option.Detail = strings.TrimSuffix(details.String(), "\n")
		}
		if len(unavailable.Torrents) > 0 {
			evidenceOnly.Groups = append(evidenceOnly.Groups, unavailable)
		}
	}
	var extra strings.Builder
	heading := ""
	if len(evidenceOnly.Groups) > 0 {
		heading = "Torrents unavailable for selection:"
	}
	printCLIClientTorrents(&extra, heading, &evidenceOnly)
	if extra.Len() > 0 {
		prompt.Evidence = strings.TrimSpace(prompt.Evidence + "\n" + extra.String())
	}
	return prompt
}

// printCLIClientTorrents lists compared client torrents grouped by declared
// file sizes, with save locations, for preview, unattended and prompt evidence output.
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
