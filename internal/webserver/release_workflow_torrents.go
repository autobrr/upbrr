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
	if result.Release == nil || result.Release.Display.ClientTorrents == nil {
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
	return result, nil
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
			authority := sources.SavePathAuthorities[api.ClientTorrentKey(torrent.Client, torrent.InfoHash)]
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
