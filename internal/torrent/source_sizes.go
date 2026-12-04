// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/autobrr/go-torrent/metainfo"

	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/pkg/api"
)

// sourceFilePair is the torrent file declared for one submitted file. Found is
// false when the torrent declares no such file or declares it more than once.
type sourceFilePair struct {
	local SubmissionContentFile
	path  string
	bytes int64
	found bool
}

// pairSourceFiles matches submitted files to torrent files by content path; a
// single-file selection matches by file name. Outside disc structures, one
// selected file and a one-file torrent always pair, so renamed copies of the
// same file are compared too. Invalid metainfo pairs nothing.
func pairSourceFiles(inventory SubmissionContentInventory, info metainfo.Info) ([]sourceFilePair, bool) {
	if len(inventory.Files) == 0 || ValidatePieceMetadata(info) != nil {
		return nil, false
	}
	files := torrentContentPaths(info)
	if inventory.Scope != api.SubmissionContentScopeFullDisc && len(inventory.Files) == 1 && len(files) == 1 {
		return []sourceFilePair{{
			local: inventory.Files[0],
			path:  files[0].path,
			bytes: files[0].length,
			found: true,
		}}, true
	}
	key := func(path string) string {
		if inventory.Scope == api.SubmissionContentScopeSingleFile {
			return path[strings.LastIndexByte(path, '/')+1:]
		}
		return path
	}
	declared := make(map[string]int, len(files))
	for index, file := range files {
		if _, exists := declared[key(file.path)]; exists {
			declared[key(file.path)] = -1 // Ambiguous even if duplicate declarations agree.
		} else {
			declared[key(file.path)] = index
		}
	}
	pairs := make([]sourceFilePair, 0, len(inventory.Files))
	for _, local := range inventory.Files {
		pair := sourceFilePair{local: local}
		if index, ok := declared[key(local.TorrentPath)]; ok && index >= 0 {
			pair.path, pair.bytes, pair.found = files[index].path, files[index].length, true
		}
		pairs = append(pairs, pair)
	}
	return pairs, true
}

// CompareSourceFileSizes compares declared lengths for the canonical submitted files.
// It does not prove byte identity or establish that the torrent's layout is reusable.
func CompareSourceFileSizes(inventory SubmissionContentInventory, info metainfo.Info) (api.TorrentSourceSizeStatus, []api.TorrentSourceSizeDifference) {
	pairs, ok := pairSourceFiles(inventory, info)
	if !ok {
		return api.TorrentSourceSizeUnavailable, nil
	}
	status := api.TorrentSourceSizeMatched
	var differences []api.TorrentSourceSizeDifference
	for _, pair := range pairs {
		if !pair.found {
			status = api.TorrentSourceSizeUnavailable
		} else if pair.bytes != pair.local.Size {
			differences = append(differences, api.TorrentSourceSizeDifference{
				Path:         pair.local.TorrentPath,
				LocalBytes:   pair.local.Size,
				TorrentBytes: pair.bytes,
			})
		}
	}
	if len(differences) > 0 {
		status = api.TorrentSourceSizeMismatched
	}
	return status, differences
}

// SourceDataLink reports how every submitted file is the torrent's own file on
// disk, or "" when any is not. contentPath is the torrent's content location on
// this host: the file of a one-file torrent, otherwise its root folder. Missing
// or unreadable files report "", and equal sizes alone never qualify.
func SourceDataLink(inventory SubmissionContentInventory, info metainfo.Info, contentPath string) api.TorrentDataLink {
	contentPath = strings.TrimSpace(contentPath)
	pairs, ok := pairSourceFiles(inventory, info)
	if !ok || contentPath == "" || !filepath.IsAbs(contentPath) {
		return ""
	}
	seen := make(map[api.TorrentDataLink]struct{}, 2)
	for _, pair := range pairs {
		if !pair.found {
			return ""
		}
		// Torrent paths were validated as safe components by pairSourceFiles.
		target := contentPath
		if len(info.Files) > 0 {
			target = filepath.Join(contentPath, filepath.FromSlash(pair.path))
		}
		link := fileDataLink(pair.local.LocalPath, target)
		if link == "" {
			return ""
		}
		if link != api.TorrentDataSamePath {
			seen[link] = struct{}{}
		}
	}
	switch len(seen) {
	case 0:
		return api.TorrentDataSamePath
	case 1:
		for link := range seen {
			return link
		}
	}
	return api.TorrentDataMixedLinks
}

// fileDataLink classifies target as local's own path, a symlinked path that
// resolves to it, or a hardlink: a different name for the same file.
func fileDataLink(local, target string) api.TorrentDataLink {
	localInfo, err := os.Stat(local)
	if err != nil {
		return ""
	}
	targetInfo, err := os.Stat(target)
	if err != nil || !os.SameFile(localInfo, targetInfo) {
		return ""
	}
	localKeys, targetKeys := pathutil.ResolvePathMatchKeys(local), pathutil.ResolvePathMatchKeys(target)
	switch {
	case localKeys.Lexical != "" && localKeys.Lexical == targetKeys.Lexical:
		return api.TorrentDataSamePath
	case localKeys.Resolved != "" && localKeys.Resolved == targetKeys.Resolved:
		return api.TorrentDataSymlink
	default:
		return api.TorrentDataHardlink
	}
}
