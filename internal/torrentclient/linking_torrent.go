// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"github.com/autobrr/go-torrent/metainfo"

	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/pkg/api"
)

// torrentLinkPlan describes the qBittorrent-visible tree derived from the final
// torrent artifact, excluding padding files that require no source content.
type torrentLinkPlan struct {
	root           string
	files          []torrentLinkFile
	paddingFiles   int
	torrentIsMulti bool
}

// torrentLinkFile maps one non-padding metainfo file to its local source and
// exact path beneath qBittorrent's configured save directory.
type torrentLinkFile struct {
	sourcePath string
	destRel    string
	length     int64
	match      string
}

// sourceLinkCandidate tracks one regular source file while a torrent layout is
// matched. A candidate can satisfy at most one metainfo file.
type sourceLinkCandidate struct {
	path string
	rel  string
	name string
	size int64
	used bool
}

func loadInjectionMetainfo(path string, payload []byte) (*metainfo.MetaInfo, error) {
	var meta *metainfo.MetaInfo
	var err error
	if payload != nil {
		meta, err = metainfo.Load(bytes.NewReader(payload))
	} else {
		meta, err = metainfo.LoadFromFile(path)
	}
	if err != nil {
		return nil, fmt.Errorf("load injected torrent metainfo: %w", err)
	}
	return meta, nil
}

// buildTorrentLinkPlan parses the final torrent artifact and maps every
// non-padding metainfo file to one unique regular source file. Destination
// paths preserve the torrent root and internal file layout. It checks ctx
// around metainfo processing and during source discovery and matching, returning
// an error that wraps the context error when canceled.
func buildTorrentLinkPlan(ctx context.Context, torrentPath string, meta api.ClientSubject, payload []byte) (torrentLinkPlan, error) {
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return torrentLinkPlan{}, err
	}
	torrentMeta, err := loadInjectionMetainfo(torrentPath, payload)
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return torrentLinkPlan{}, err
	}
	if err != nil {
		return torrentLinkPlan{}, err
	}
	info, err := torrentMeta.UnmarshalInfo()
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return torrentLinkPlan{}, err
	}
	if err != nil {
		return torrentLinkPlan{}, fmt.Errorf("decode injected torrent info: %w", err)
	}
	root, err := safeTorrentLinkComponent(info.BestName())
	if err != nil {
		return torrentLinkPlan{}, fmt.Errorf("injected torrent root: %w", err)
	}
	candidates, err := sourceLinkCandidates(ctx, meta)
	if err != nil {
		return torrentLinkPlan{}, err
	}
	if len(candidates) == 0 {
		return torrentLinkPlan{}, errors.New("no regular source files available for injected torrent")
	}

	plan := torrentLinkPlan{root: root, torrentIsMulti: len(info.Files) != 0}
	for _, torrentFile := range torrentV1Files(info) {
		if err := torrentLinkPlanContextError(ctx); err != nil {
			return torrentLinkPlan{}, err
		}
		if strings.Contains(torrentFile.Attr, "p") {
			plan.paddingFiles++
			continue
		}
		torrentRel := root
		destRel := root
		if plan.torrentIsMulti {
			components, err := safeTorrentLinkPath(torrentFile.BestPath())
			if err != nil {
				return torrentLinkPlan{}, fmt.Errorf("injected torrent file path: %w", err)
			}
			torrentRel = filepath.Join(components...)
			destRel = filepath.Join(append([]string{root}, components...)...)
		}
		candidate, match, err := matchSourceLinkCandidate(ctx, candidates, torrentRel, torrentFile.Length)
		if err != nil {
			return torrentLinkPlan{}, fmt.Errorf("map injected torrent file %q: %w", filepath.ToSlash(torrentRel), err)
		}
		plan.files = append(plan.files, torrentLinkFile{
			sourcePath: candidate.path,
			destRel:    destRel,
			length:     torrentFile.Length,
			match:      match,
		})
	}
	if len(plan.files) == 0 {
		return torrentLinkPlan{}, errors.New("injected torrent has no non-padding files")
	}
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return torrentLinkPlan{}, err
	}
	return plan, nil
}

// normalizeTorrentContentLayout applies the default for missing values and
// rejects unrecognized layout names.
func normalizeTorrentContentLayout(layout qbittorrent.ContentLayout) (qbittorrent.ContentLayout, error) {
	switch layout {
	case "", qbittorrent.ContentLayoutOriginal:
		return qbittorrent.ContentLayoutOriginal, nil
	case qbittorrent.ContentLayoutSubfolderCreate, qbittorrent.ContentLayoutSubfolderNone:
		return layout, nil
	default:
		return "", fmt.Errorf("unsupported torrent content layout %q", layout)
	}
}

// applyTorrentContentLayout maps the metainfo-shaped staging plan to the
// layout requested when qBittorrent adds the torrent. It mirrors qBittorrent's
// normalization: single-file torrents gain a subfolder named after the file
// without its extension, while multi-file torrents lose their root folder. The
// plan is returned unchanged for the original layout and for layouts that
// already match the metainfo shape.
func applyTorrentContentLayout(plan torrentLinkPlan, layout qbittorrent.ContentLayout) (torrentLinkPlan, error) {
	switch layout {
	case "", qbittorrent.ContentLayoutOriginal:
		return plan, nil
	case qbittorrent.ContentLayoutSubfolderCreate:
		if plan.torrentIsMulti {
			return plan, nil
		}
		folder, err := torrentContentSubfolder(plan.root)
		if err != nil {
			return torrentLinkPlan{}, err
		}
		for index := range plan.files {
			plan.files[index].destRel = filepath.Join(folder, plan.files[index].destRel)
		}
		plan.root = folder
		return plan, nil
	case qbittorrent.ContentLayoutSubfolderNone:
		if !plan.torrentIsMulti {
			return plan, nil
		}
		for index := range plan.files {
			rel, err := filepath.Rel(plan.root, plan.files[index].destRel)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return torrentLinkPlan{}, fmt.Errorf("strip torrent root folder from %q", plan.files[index].destRel)
			}
			plan.files[index].destRel = rel
		}
		return plan, nil
	default:
		return torrentLinkPlan{}, fmt.Errorf("unsupported torrent content layout %q", layout)
	}
}

// torrentContentSubfolder returns the folder name qBittorrent adds around a
// single-file torrent: the file name without its final extension.
func torrentContentSubfolder(name string) (string, error) {
	folder := strings.TrimSuffix(name, filepath.Ext(name))
	if folder == "" {
		folder = name
	}
	if folder == "." || folder == ".." || filepath.IsAbs(folder) || filepath.VolumeName(folder) != "" || strings.ContainsAny(folder, `/\`) {
		return "", fmt.Errorf("unsafe torrent content subfolder %q", folder)
	}
	return folder, nil
}

// torrentLinkDestinations returns the unique top-level paths written beneath
// trackerDir by plan. Cleanup removes only these paths, never the whole tracker
// directory.
func torrentLinkDestinations(trackerDir string, plan torrentLinkPlan) ([]string, error) {
	seen := make(map[string]struct{}, len(plan.files))
	dests := make([]string, 0, len(plan.files))
	for _, file := range plan.files {
		clean := filepath.Clean(file.destRel)
		if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("staged torrent path escapes tracker directory: %q", file.destRel)
		}
		first, _, _ := strings.Cut(filepath.ToSlash(clean), "/")
		dest := filepath.Join(trackerDir, first)
		if !pathutil.IsWithinRoot(trackerDir, dest) {
			return nil, fmt.Errorf("staged torrent path escapes tracker directory: %q", file.destRel)
		}
		if _, ok := seen[dest]; ok {
			continue
		}
		seen[dest] = struct{}{}
		dests = append(dests, dest)
	}
	return dests, nil
}

// sourceLinkCandidates enumerates regular files below the prepared source path.
// Single-file sources produce one candidate; directory sources are walked
// recursively. It checks ctx around filesystem operations and on every walk
// callback, returning a wrapped context error when canceled.
func sourceLinkCandidates(ctx context.Context, meta api.ClientSubject) ([]sourceLinkCandidate, error) {
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return nil, err
	}
	source := strings.TrimSpace(meta.SourcePath)
	if source == "" {
		return nil, errors.New("source path is required for torrent link staging")
	}
	sourceAbs, err := absLocalPath("torrent link source", source)
	if err != nil {
		return nil, err
	}
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return nil, err
	}
	sourceInfo, err := os.Stat(sourceAbs)
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("stat torrent link source: %w", err)
	}

	candidates := make([]sourceLinkCandidate, 0, max(1, len(meta.FileList)))
	seen := make(map[string]struct{})
	add := func(path string, rel string) error {
		if err := torrentLinkPlanContextError(ctx); err != nil {
			return err
		}
		pathAbs, err := absLocalPath("torrent link candidate", path)
		if err != nil {
			return err
		}
		info, err := os.Stat(pathAbs)
		if err := torrentLinkPlanContextError(ctx); err != nil {
			return err
		}
		if err != nil {
			return fmt.Errorf("stat torrent link candidate: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		key := pathAbs
		if runtime.GOOS == "windows" {
			key = strings.ToLower(key)
		}
		if _, ok := seen[key]; ok {
			return nil
		}
		seen[key] = struct{}{}
		candidates = append(candidates, sourceLinkCandidate{
			path: pathAbs,
			rel:  filepath.Clean(rel),
			name: filepath.Base(pathAbs),
			size: info.Size(),
		})
		return nil
	}

	if !sourceInfo.IsDir() {
		if err := add(sourceAbs, filepath.Base(sourceAbs)); err != nil {
			return nil, err
		}
		return candidates, nil
	}

	if err := filepath.WalkDir(sourceAbs, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := torrentLinkPlanContextError(ctx); err != nil {
			return err
		}
		if walkErr != nil {
			return fmt.Errorf("walk torrent link source: %w", walkErr)
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(sourceAbs, path)
		if err != nil {
			return fmt.Errorf("torrent link source relative path: %w", err)
		}
		return add(path, rel)
	}); err != nil {
		return nil, fmt.Errorf("walk torrent link candidates: %w", err)
	}
	if err := torrentLinkPlanContextError(ctx); err != nil {
		return nil, err
	}
	return candidates, nil
}

// matchSourceLinkCandidate selects one unused file by path and size, then name
// and size, then unique size. Ambiguous or absent matches return an error rather
// than risk staging the wrong content. Path and name matching follows host case
// semantics, and size-only matching cannot revive a rejected case-only match.
// It stops scanning and returns a wrapped context error when ctx is canceled.
func matchSourceLinkCandidate(ctx context.Context, candidates []sourceLinkCandidate, torrentRel string, length int64) (*sourceLinkCandidate, string, error) {
	return matchSourceLinkCandidateWithCaseFold(ctx, candidates, torrentRel, length, runtime.GOOS == "windows")
}

// matchSourceLinkCandidateWithCaseFold applies the matcher with explicit case
// semantics so host-independent tests can prove Windows and non-Windows rules.
func matchSourceLinkCandidateWithCaseFold(
	ctx context.Context,
	candidates []sourceLinkCandidate,
	torrentRel string,
	length int64,
	foldCase bool,
) (*sourceLinkCandidate, string, error) {
	torrentRel = filepath.Clean(torrentRel)
	torrentName := filepath.Base(torrentRel)
	checks := []struct {
		name  string
		match func(sourceLinkCandidate) bool
	}{
		{
			name: "path_size",
			match: func(candidate sourceLinkCandidate) bool {
				return candidate.size == length && sourceLinkPathEqual(filepath.Clean(candidate.rel), torrentRel, foldCase)
			},
		},
		{
			name: "name_size",
			match: func(candidate sourceLinkCandidate) bool {
				return candidate.size == length && sourceLinkPathEqual(candidate.name, torrentName, foldCase)
			},
		},
		{
			name: "unique_size",
			match: func(candidate sourceLinkCandidate) bool {
				return candidate.size == length && !sourceLinkCaseOnlyMismatch(candidate, torrentRel, torrentName, foldCase)
			},
		},
	}
	for _, check := range checks {
		if err := torrentLinkPlanContextError(ctx); err != nil {
			return nil, "", err
		}
		matched := -1
		for index := range candidates {
			if err := torrentLinkPlanContextError(ctx); err != nil {
				return nil, "", err
			}
			if candidates[index].used || !check.match(candidates[index]) {
				continue
			}
			if matched != -1 {
				matched = -2
				break
			}
			matched = index
		}
		if matched >= 0 {
			candidates[matched].used = true
			return &candidates[matched], check.name, nil
		}
		if matched == -2 {
			continue
		}
	}
	return nil, "", fmt.Errorf("no unique source match with length=%d", length)
}

// sourceLinkPathEqual compares a candidate path or name using the selected host
// case semantics.
func sourceLinkPathEqual(left string, right string, foldCase bool) bool {
	if foldCase {
		return strings.EqualFold(left, right)
	}
	return left == right
}

// sourceLinkCaseOnlyMismatch reports whether a candidate differs only by case.
// Such candidates cannot bypass case-sensitive rejection via unique-size match.
func sourceLinkCaseOnlyMismatch(candidate sourceLinkCandidate, torrentRel string, torrentName string, foldCase bool) bool {
	if foldCase {
		return false
	}
	candidateRel := filepath.Clean(candidate.rel)
	relMismatch := candidateRel != torrentRel && strings.EqualFold(candidateRel, torrentRel)
	nameMismatch := candidate.name != torrentName && strings.EqualFold(candidate.name, torrentName)
	return relMismatch || nameMismatch
}

// torrentLinkPlanContextError returns nil while ctx is active or an error that
// wraps ctx.Err after cancellation.
func torrentLinkPlanContextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("torrent link planning canceled: %w", err)
	}
	return nil
}

// safeTorrentLinkPath validates metainfo components before they become a local
// filesystem path. Empty, rooted, traversal, drive, and separator-bearing
// components are rejected.
func safeTorrentLinkPath(parts []string) ([]string, error) {
	if len(parts) == 0 {
		return nil, errors.New("empty torrent file path")
	}
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		component, err := safeTorrentLinkComponent(part)
		if err != nil {
			return nil, err
		}
		clean = append(clean, component)
	}
	return clean, nil
}

// safeTorrentLinkComponent validates one torrent name or path component for
// use beneath the guarded staging directory.
func safeTorrentLinkComponent(value string) (string, error) {
	if value == "" || value == "." || value == ".." || filepath.IsAbs(value) || filepath.VolumeName(value) != "" || strings.ContainsAny(value, `/\`) {
		return "", fmt.Errorf("unsafe component %q", value)
	}
	return value, nil
}

// createTorrentLinkPlan materializes a metainfo-shaped staging tree and checks
// that every destination is a regular file with the declared length. On failure
// it removes links created by the current attempt while preserving pre-existing
// destinations. qBittorrent performs the subsequent piece hash check.
func createTorrentLinkPlan(ctx context.Context, trackerDir string, plan torrentLinkPlan, mode string) error {
	created := make([]string, 0, len(plan.files))
	for _, file := range plan.files {
		dest := filepath.Join(trackerDir, file.destRel)
		if !pathutil.IsWithinRoot(trackerDir, dest) {
			return rollbackTorrentLinkPlan(trackerDir, created, errors.New("torrent link destination escapes tracker directory"))
		}
		destExisted, err := pathExists(dest)
		if err != nil {
			return rollbackTorrentLinkPlan(trackerDir, created, fmt.Errorf("stat staged torrent file: %w", err))
		}
		if err := createLinkTree(ctx, file.sourcePath, dest, mode); err != nil {
			return rollbackTorrentLinkPlan(trackerDir, created, fmt.Errorf("create metainfo-shaped %s link: %w", mode, err))
		}
		if !destExisted {
			created = append(created, dest)
		}
		info, err := os.Stat(dest)
		if err != nil {
			return rollbackTorrentLinkPlan(trackerDir, created, fmt.Errorf("validate staged torrent file: %w", err))
		}
		if !info.Mode().IsRegular() || info.Size() != file.length {
			return rollbackTorrentLinkPlan(
				trackerDir,
				created,
				fmt.Errorf("staged torrent file size mismatch: expected=%d actual=%d", file.length, info.Size()),
			)
		}
	}
	return nil
}

// rollbackTorrentLinkPlan removes created links in reverse order and combines
// cleanup failures with the original plan error.
func rollbackTorrentLinkPlan(trackerDir string, created []string, planErr error) error {
	var rollbackErrs []error
	for _, dest := range slices.Backward(created) {
		if !pathutil.IsWithinRoot(trackerDir, dest) {
			rollbackErrs = append(rollbackErrs, errors.New("torrent link rollback destination escapes tracker directory"))
			continue
		}
		if err := os.Remove(dest); err != nil && !os.IsNotExist(err) {
			rollbackErrs = append(rollbackErrs, fmt.Errorf("remove staged torrent link: %w", err))
		}
	}
	if len(rollbackErrs) == 0 {
		return planErr
	}
	return fmt.Errorf("rollback failed: %w", errors.Join(append([]error{planErr}, rollbackErrs...)...))
}
