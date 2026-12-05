// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrentclient"
	"github.com/autobrr/upbrr/pkg/api"
)

func (s *Server) writeReleaseWorkflowResult(w http.ResponseWriter, status int, current session, result api.ReleaseWorkflowCurrent) {
	visible, err := s.projectReleaseWorkflow(current, result)
	if err != nil {
		writeAppError(w, err)
		return
	}
	writeJSON(w, status, visible)
}

func (s *Server) projectReleaseWorkflow(current session, result api.ReleaseWorkflowCurrent) (api.ReleaseWorkflowCurrent, error) {
	hasComparison := result.Release != nil && result.Release.Display.ClientTorrents != nil
	if !hasComparison && !slices.ContainsFunc(result.Workflow.RequiredActions, isTorrentSourceAction) &&
		!slices.ContainsFunc(result.Continuation.RequiredActions, isTorrentSourceAction) {
		return result, nil
	}
	// An unreadable browse policy grants no access to save paths.
	policy, _ := s.webBrowsePolicy(current)
	var allowsSavePath func(api.ClientTorrentLocation, api.WorkflowFingerprint) bool
	if !policy.AllowUnrestricted {
		// Browse Files presents resolved roots. Allow either spelling of a configured root.
		var roots []string
		if resolved, err := normalizedBrowseRoots(policy.Roots); err == nil {
			roots = slices.Concat(policy.Roots, resolved)
		}
		clients := s.backend.currentConfig().TorrentClients
		allowsSavePath = func(torrent api.ClientTorrentLocation, authority api.WorkflowFingerprint) bool {
			client, ok := clients[torrent.Client]
			if !ok || authority == "" || !browseAllowsClientSavePath(roots, torrent.SavePath) ||
				authority != torrentclient.SavePathAuthority(client, torrent.SavePath) {
				return false
			}
			// Both the displayed spelling and the client-mapped host location must be inside a browse root.
			host, ok := torrentclient.HostContentPath(torrent.SavePath, client.LocalPath, client.RemotePath)
			return ok && browseAllowsClientSavePath(roots, host)
		}
	}
	if hasComparison {
		release := *result.Release
		release.Display.ClientTorrents = browseClientTorrentSources(release.Display.ClientTorrents, allowsSavePath)
		if allowsSavePath != nil {
			fingerprint, err := release.ComputeFingerprint()
			if err != nil {
				return api.ReleaseWorkflowCurrent{}, fmt.Errorf("fingerprint projected release snapshot: %w", err)
			}
			release.Fingerprint = fingerprint
		}
		result.Release = &release
	}
	result.Workflow.RequiredActions = browseTorrentSourceActions(result.Workflow.RequiredActions, allowsSavePath)
	result.Continuation.RequiredActions = browseTorrentSourceActions(result.Continuation.RequiredActions, allowsSavePath)
	return result, nil
}

func isTorrentSourceAction(action api.RequiredAction) bool {
	return action.Kind == api.RequiredActionSelectTorrentSource
}

func browseClientTorrentSources(
	sources *api.ClientTorrentSources,
	allowsSavePath func(api.ClientTorrentLocation, api.WorkflowFingerprint) bool,
) *api.ClientTorrentSources {
	visible := *sources
	visible.SavePathAuthorities = nil
	if allowsSavePath == nil {
		return &visible
	}
	visible.Groups = slices.Clone(sources.Groups)
	for i := range visible.Groups {
		group := &visible.Groups[i]
		group.Torrents = slices.Clone(group.Torrents)
		for j := range group.Torrents {
			torrent := &group.Torrents[j]
			authority := sources.SavePathAuthorities[api.TorrentSourceOptionValue(torrent.Client, torrent.InfoHash)]
			if torrent.SavePath != "" && !allowsSavePath(*torrent, authority) {
				// A client can set its display name independently of the metainfo name.
				torrent.Name = redactClientSavePath(torrent.Name, torrent.SavePath)
				torrent.SavePath = ""
			}
		}
	}
	return &visible
}

var windowsClientSavePath = regexp.MustCompile(`^(?:[a-zA-Z]:[/\\]|[/\\]{2})`)

func redactClientSavePath(name, savePath string) string {
	const redacted = "[REDACTED]"
	if windowsClientSavePath.MatchString(savePath) {
		trimmed := strings.TrimRight(savePath, `/\`)
		if len(trimmed) <= 2 { // Keep the separator for a Windows root path.
			trimmed = savePath
		}
		pattern := strings.NewReplacer(`/`, `[/\\]`, `\\`, `[/\\]`).Replace(regexp.QuoteMeta(trimmed))
		return regexp.MustCompile(`(?i)`+pattern+`[/\\]*`).ReplaceAllLiteralString(name, redacted)
	}
	if strings.ContainsAny(savePath, `/\`) {
		name = strings.ReplaceAll(name, savePath, redacted)
		if trimmed := strings.TrimRight(savePath, "/"); trimmed != "" && trimmed != savePath {
			name = strings.ReplaceAll(name, trimmed, redacted)
		}
	}
	return name
}

func browseAllowsClientSavePath(roots []string, value string) bool {
	// Do not clean away traversal components before checking symlinks.
	return filepath.IsAbs(value) && !slices.ContainsFunc(strings.Split(filepath.ToSlash(value), "/"), func(part string) bool {
		return strings.TrimRight(part, " ") == ".."
	}) && containingRoot(roots, value) != ""
}

func browseTorrentSourceActions(
	actions []api.RequiredAction,
	allowsSavePath func(api.ClientTorrentLocation, api.WorkflowFingerprint) bool,
) []api.RequiredAction {
	visible := slices.Clone(actions)
	for i := range visible {
		if isTorrentSourceAction(visible[i]) {
			projectTorrentSourceAction(&visible[i], allowsSavePath)
		}
	}
	return visible
}

func projectTorrentSourceAction(action *api.RequiredAction, allowsSavePath func(api.ClientTorrentLocation, api.WorkflowFingerprint) bool) {
	if action.TorrentSources != nil {
		action.TorrentSources = browseClientTorrentSources(action.TorrentSources, allowsSavePath)
	}
	if allowsSavePath == nil {
		return
	}
	labels := make(map[string]string)
	if action.TorrentSources != nil {
		for _, group := range action.TorrentSources.Groups {
			for _, torrent := range group.Torrents {
				labels[api.TorrentSourceOptionValue(torrent.Client, torrent.InfoHash)] = releaseworkflow.TorrentSourceOptionLabel(torrent)
			}
		}
	}
	action.Options = slices.Clone(action.Options)
	for i := range action.Options {
		option := &action.Options[i]
		if client, hash, ok := api.ParseTorrentSourceOptionValue(option.Value); ok {
			label, found := labels[option.Value]
			if !found {
				label = releaseworkflow.TorrentSourceOptionLabel(api.ClientTorrentLocation{
					Client:   client,
					Name:     "client torrent",
					InfoHash: hash,
				})
			}
			option.Label = label
		}
	}
}
