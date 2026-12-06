// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/pkg/api"
)

// printMetadataPreview writes the canonical workflow metadata projection shown
// by the CLI before tracker projection and upload review.
func printMetadataPreview(output io.Writer, preview api.MetadataPreview, release api.PreparedRelease, debug bool) {
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Release details")
	if debug {
		fmt.Fprintln(output, "Debug mode: validates the end-to-end workflow while suppressing tracker submission.")
	}
	fmt.Fprintf(output, "Path: %s\n", formatPathLabel(preview.SourcePath))
	fmt.Fprintf(output, "Type: %s\nResolution: %s\nSource: %s\n\n", release.Media.Type, release.Naming.Resolution, release.Media.Source)
	fmt.Fprintf(output, "Upload name: %s\n", preview.ReleaseName)
	fmt.Fprintf(output, "Commentary: %t\n", preview.Display.Commentary)
	if external := primaryMetadataPreview(preview); external != nil {
		printMetadataDatabaseInfo(output, *external)
	}
	if preview.TrackerName != "" {
		fmt.Fprintf(output, "Tracker data from: %s\n", preview.TrackerName)
	}
	printMetadataExternalIdentity(output, preview)
	if metadataPreviewHasCandidates(preview.Diagnostics) {
		fmt.Fprintln(output, "Provider matches available. Enter search in metadata corrections to inspect or select a title.")
		if metadataSelectionRequired(preview) {
			fmt.Fprintln(output, "Metadata identity unresolved: select a provider match or supply an exact provider ID before continuing.")
		}
	}
	warnings := make([]string, 0)
	if sources := preview.Display.ClientTorrents; sources != nil {
		if slices.ContainsFunc(sources.Groups, func(group api.ClientTorrentGroup) bool {
			return group.Status == api.TorrentSourceSizeMismatched || group.Status == api.TorrentSourceSizeUnavailable
		}) {
			fmt.Fprintln(output)
			printCLIClientTorrents(output, "Client torrents (* = pinned for upload)", sources)
		} else if sources.SearchIncomplete {
			warnings = append(warnings, cliTorrentSearchIncompleteWarning)
		}
	}
	for _, diagnostic := range preview.Diagnostics {
		if diagnostic.Severity == api.DiagnosticSeverityWarning && strings.TrimSpace(diagnostic.Message) != "" {
			warnings = append(warnings, diagnostic.Message)
		}
	}
	if len(warnings) > 0 {
		fmt.Fprintln(output, "Warnings:")
		for _, warning := range warnings {
			fmt.Fprintf(output, "- %s\n", warning)
		}
	}
}

func printMetadataDatabaseInfo(output io.Writer, external api.ProviderDisplay) {
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Database info")
	summary := external.Summary
	if summary.Title != "" && summary.Year != 0 {
		fmt.Fprintf(output, "Title: %s (%d)\n", summary.Title, summary.Year)
	} else if summary.Title != "" {
		fmt.Fprintf(output, "Title: %s\n", summary.Title)
	}
	if overview := summarizeMetadataText(summary.Overview, 260); overview != "" {
		fmt.Fprintf(output, "Overview: %s\n", overview)
	}
	if genres := strings.TrimSpace(summary.Genres); genres != "" {
		fmt.Fprintf(output, "Genres: %s\n", genres)
	}
	if summary.Category != "" {
		fmt.Fprintf(output, "Category: %s\n", strings.ToUpper(summary.Category))
	}
	if summary.Date != "" {
		fmt.Fprintf(output, "Date: %s\n", summary.Date)
	}
	if summary.RuntimeMinutes != 0 {
		fmt.Fprintf(output, "Runtime: %d min\n", summary.RuntimeMinutes)
	}
	if summary.Rating != 0 {
		if summary.RatingCount != 0 {
			fmt.Fprintf(output, "Rating: %.1f (%d votes)\n", summary.Rating, summary.RatingCount)
		} else {
			fmt.Fprintf(output, "Rating: %.1f\n", summary.Rating)
		}
	}
}

func printMetadataExternalIdentity(output io.Writer, preview api.MetadataPreview) {
	labels := metadataExternalIDLabels(preview.Identity)
	if len(labels) == 0 {
		return
	}
	fmt.Fprintln(output)
	fmt.Fprintln(output, "External IDs")
	for _, label := range labels {
		fmt.Fprintln(output, label)
	}
}

func metadataExternalIDLabels(identity api.ExternalIdentity) []string {
	var labels []string
	if identity.TMDBID != 0 {
		labels = append(labels, fmt.Sprintf("TMDB: %d", identity.TMDBID))
	}
	if identity.IMDBID != 0 {
		labels = append(labels, "IMDb: "+providerid.IMDb(identity.IMDBID).Prefixed())
	}
	if identity.TVDBID != 0 {
		labels = append(labels, fmt.Sprintf("TVDB: %d", identity.TVDBID))
	}
	if identity.TVmazeID != 0 {
		labels = append(labels, fmt.Sprintf("TVmaze: %d", identity.TVmazeID))
	}
	if identity.MALID != 0 {
		labels = append(labels, fmt.Sprintf("MAL: %d", identity.MALID))
	}
	return labels
}

func primaryMetadataPreview(preview api.MetadataPreview) *api.ProviderDisplay {
	for index := range preview.Display.Providers {
		if preview.Display.Providers[index].SummaryAvailable {
			return &preview.Display.Providers[index]
		}
	}
	return nil
}

func metadataPreviewHasCandidates(diagnostics []api.PreparationDiagnostic) bool {
	for _, diagnostic := range diagnostics {
		if len(diagnostic.Candidates) > 0 {
			return true
		}
	}
	return false
}

func summarizeMetadataText(value string, limit int) string {
	compact := strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if compact == "" || limit <= 0 {
		return compact
	}
	runes := []rune(compact)
	if len(runes) <= limit {
		return compact
	}
	return string(runes[:limit]) + "..."
}
