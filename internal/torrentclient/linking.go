// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"github.com/autobrr/upbrr/internal/logging"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/pkg/api"
)

// linkStagingResult records a link-staging decision and any cleanup needed if
// the subsequent client add fails. LayoutValidated and FileCount describe only
// staging derived from a local torrent artifact.
type linkStagingResult struct {
	SavePath        string
	ContentLayout   qbittorrent.ContentLayout
	Linked          bool
	LayoutValidated bool
	FileCount       int
	Cleanup         *linkStagingCleanup
}

// linkStagingCleanup records the staged files and directories created by an
// attempt when client injection fails and whether its now-empty tracker
// directory may also be removed.
type linkStagingCleanup struct {
	TrackerDir       string
	Files            []string
	Dirs             []string
	RemoveTrackerDir bool
}

// Run unlinks each staged file after proving its parent is within TrackerDir,
// removes directories created by the attempt, and combines cleanup errors. It
// removes TrackerDir only when requested and the directory is empty.
func (c *linkStagingCleanup) Run() error {
	if c == nil {
		return nil
	}
	trackerDir, err := absLocalPath("link staging tracker dir", c.TrackerDir)
	if err != nil {
		return err
	}
	var cleanupErrs []error
	for _, stagedFile := range c.Files {
		file, err := absLocalPath("link staging file", stagedFile)
		if err != nil {
			cleanupErrs = append(cleanupErrs, err)
			continue
		}
		if pathutil.SamePath(trackerDir, file) || !pathutil.IsWithinRoot(trackerDir, filepath.Dir(file)) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("link staging cleanup destination escapes tracker dir: %w", internalerrors.ErrInvalidInput))
			continue
		}
		if _, err := os.Lstat(file); err == nil {
			if err := os.Remove(file); err != nil {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("remove staged file: %w", err))
			}
		} else if !os.IsNotExist(err) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("stat staged file: %w", err))
		}
	}
	cleanupErrs = append(cleanupErrs, removeCreatedDirectories(trackerDir, c.Dirs, false)...)
	if c.RemoveTrackerDir {
		if err := removeEmptyDir(trackerDir, "remove staged tracker dir"); err != nil {
			cleanupErrs = append(cleanupErrs, err)
		}
	}
	return errors.Join(cleanupErrs...)
}

func removeCreatedDirectories(root string, dirs []string, allowRoot bool) []error {
	rootAbs, err := absLocalPath("link staging directory root", root)
	if err != nil {
		return []error{err}
	}
	var cleanupErrs []error
	for _, dir := range slices.Backward(dirs) {
		dir, err := absLocalPath("link staging directory", dir)
		if err != nil {
			cleanupErrs = append(cleanupErrs, err)
			continue
		}
		if pathutil.SamePath(rootAbs, dir) {
			if !allowRoot {
				cleanupErrs = append(cleanupErrs, fmt.Errorf("link staging cleanup directory escapes tracker dir: %w", internalerrors.ErrInvalidInput))
				continue
			}
		} else if !pathutil.IsWithinRoot(rootAbs, dir) {
			cleanupErrs = append(cleanupErrs, fmt.Errorf("link staging cleanup directory escapes tracker dir: %w", internalerrors.ErrInvalidInput))
			continue
		}
		if err := removeEmptyDir(dir, "remove staged directory"); err != nil {
			cleanupErrs = append(cleanupErrs, err)
		}
	}
	return cleanupErrs
}

func removeEmptyDir(dir, label string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("list %s: %w", label, err)
	}
	if len(entries) != 0 {
		return nil
	}
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%s: %w", label, err)
	}
	return nil
}

var createReflink = reflinkFile

// prepareLinkStaging creates a client-visible staging tree for the final local
// torrent artifact. It uses the torrent's metainfo layout, validates staged
// files before returning, and maps the containing directory to the qBittorrent
// host path. URL-only or invalid layouts return an unlinked original-path
// fallback only when the client permits it. Cancellation during metainfo
// planning returns a wrapped context error instead of falling back.
func (s *Service) prepareLinkStaging(
	ctx context.Context,
	clientName string,
	client config.TorrentClientConfig,
	meta api.ClientSubject,
	torrent api.TorrentResult,
	payload []byte,
	contentLayout qbittorrent.ContentLayout,
) (linkStagingResult, error) {
	logger := logging.FromContext(ctx, s.logger)
	mode := client.LinkingMode()
	if mode == "" {
		logger.Tracef("clients: %s link staging disabled", clientName)
		return linkStagingResult{}, nil
	}
	if mode != "symlink" && mode != "hardlink" && mode != "reflink" {
		return linkStagingResult{}, fmt.Errorf("clients: %s linking must be symlink, hardlink, reflink, or empty", clientName)
	}
	contentLayout, err := normalizeTorrentContentLayout(contentLayout)
	if err != nil {
		return linkStagingResult{}, fmt.Errorf("clients: %s content layout: %w", clientName, err)
	}

	source, err := sourcePathForLinking(meta)
	if err != nil {
		return linkStagingResult{}, fmt.Errorf("clients: %s linking source: %w", clientName, err)
	}
	linkTargets, err := linkedFolderCandidates(source, client.LinkedFolder, mode)
	if err != nil {
		return linkStagingResult{}, fmt.Errorf("clients: %s linking target: %w", clientName, err)
	}

	tracker := strings.TrimSpace(torrent.Tracker)
	trackerDirName, err := sanitizeTrackerLinkDirName(s.trackerLinkDirName(tracker))
	if err != nil {
		return linkStagingResult{}, fmt.Errorf("clients: %s invalid link staging directory for tracker %q: %w", clientName, strings.TrimSpace(tracker), err)
	}

	var torrentPlan torrentLinkPlan
	if torrentPath := strings.TrimSpace(torrent.Path); torrentPath != "" {
		logger.Debugf("clients: inspecting injected torrent layout client=%s tracker=%s mode=%s", clientName, tracker, mode)
		plan, err := buildTorrentLinkPlan(ctx, torrentPath, meta, payload)
		if err != nil {
			if ctx.Err() != nil {
				return linkStagingResult{}, fmt.Errorf("clients: %s plan %s staging from injected torrent: %w", clientName, mode, err)
			}
			if client.FallbackAllowed() {
				logger.Warnf(
					"clients: injected torrent layout validation failed client=%s tracker=%s mode=%s decision=original-path-fallback reason=%s",
					clientName,
					tracker,
					mode,
					redaction.RedactValue(err.Error(), nil),
				)
				return linkStagingResult{}, nil
			}
			return linkStagingResult{}, fmt.Errorf("clients: %s plan %s staging from injected torrent: %w", clientName, mode, err)
		}
		torrentPlan, err = applyTorrentContentLayout(plan, contentLayout)
		if err != nil {
			return linkStagingResult{}, fmt.Errorf("clients: %s content layout %s: %w", clientName, contentLayout, err)
		}
		logger.Debugf(
			"clients: injected torrent layout ready client=%s tracker=%s layout=%s root=%q files=%d padding_files=%d multi_file=%t",
			clientName,
			tracker,
			contentLayout,
			torrentPlan.root,
			len(torrentPlan.files),
			plan.paddingFiles,
			plan.torrentIsMulti,
		)
		for _, file := range plan.files {
			logger.Tracef(
				"clients: injected torrent file mapped client=%s tracker=%s match=%s source=%s destination=%s",
				clientName,
				tracker,
				file.match,
				file.sourcePath,
				file.destRel,
			)
		}
	} else {
		if !client.FallbackAllowed() {
			return linkStagingResult{}, fmt.Errorf(
				"clients: %s cannot validate %s staging for URL-only torrent; provide a torrent file or enable allow_fallback for this client",
				clientName,
				mode,
			)
		}
		logger.Warnf(
			"clients: URL-only linked injection cannot inspect torrent layout client=%s tracker=%s mode=%s decision=original-path-fallback",
			clientName,
			tracker,
			mode,
		)
		return linkStagingResult{}, nil
	}

	mappingPairs := pathMappingPairs(client.LocalPath, client.RemotePath)
	mappingRequired := len(mappingPairs) > 0
	mappingCandidateFound := false
	var lastErr error
	for _, linkTarget := range linkTargets {
		trackerDir := filepath.Join(linkTarget, trackerDirName)
		if !pathutil.IsWithinRoot(linkTarget, trackerDir) {
			lastErr = fmt.Errorf("clients: %s link staging directory escapes target: %w", clientName, internalerrors.ErrInvalidInput)
			continue
		}

		stagingDir := trackerDir
		if contentLayout == qbittorrent.ContentLayoutSubfolderNone && torrentPlan.torrentIsMulti {
			stagingDir = filepath.Join(trackerDir, torrentPlan.root)
			if pathutil.SamePath(trackerDir, stagingDir) || !pathutil.IsWithinRoot(trackerDir, stagingDir) {
				lastErr = fmt.Errorf("clients: %s link staging directory escapes target: %w", clientName, internalerrors.ErrInvalidInput)
				continue
			}
		}

		savePath := stagingDir
		mappingState := "not-configured"
		if mappingRequired {
			mappedPath, mapped := mappedRemotePath(stagingDir, client.LocalPath, client.RemotePath)
			if !mapped {
				lastErr = fmt.Errorf("clients: %s linked staging path is outside configured local_path roots: %w", clientName, internalerrors.ErrInvalidInput)
				logger.Debugf(
					"clients: linked torrent path mapping skipped client=%s tracker=%s mode=%s state=no-local-root-match tracker_dir=%s",
					clientName,
					tracker,
					mode,
					stagingDir,
				)
				continue
			}
			mappingCandidateFound = true
			mappingState = "matched"
			savePath = mappedPath
			logger.Debugf(
				"clients: linked torrent path mapping ready client=%s tracker=%s mode=%s state=%s local=%s remote=%s",
				clientName,
				tracker,
				mode,
				mappingState,
				stagingDir,
				savePath,
			)
		}

		trackerDirExisted, err := pathExists(trackerDir)
		if err != nil {
			lastErr = fmt.Errorf("clients: %s stat link staging directory: %w", clientName, err)
			continue
		}
		if err := os.MkdirAll(trackerDir, 0o700); err != nil {
			lastErr = fmt.Errorf("clients: %s create link target: %w", clientName, err)
			continue
		}

		created, createdDirs, linkErr := createTorrentLinkPlan(ctx, stagingDir, torrentPlan, mode)
		if linkErr != nil {
			if !trackerDirExisted {
				if cleanupErr := (&linkStagingCleanup{
					TrackerDir:       trackerDir,
					RemoveTrackerDir: true,
				}).Run(); cleanupErr != nil {
					logger.Warnf("clients: %s cleanup failed after staged link error target=%s: %v", clientName, linkTarget, cleanupErr)
				}
			}
			lastErr = fmt.Errorf("clients: %s %s target %s: %w", clientName, mode, linkTarget, linkErr)
			continue
		}

		var cleanup *linkStagingCleanup
		if len(created) > 0 || len(createdDirs) > 0 {
			cleanup = &linkStagingCleanup{
				TrackerDir:       trackerDir,
				Files:            created,
				Dirs:             createdDirs,
				RemoveTrackerDir: !trackerDirExisted,
			}
		}
		result := linkStagingResult{
			SavePath:        qbitSavePath(savePath),
			ContentLayout:   contentLayout,
			Linked:          true,
			LayoutValidated: true,
			FileCount:       len(torrentPlan.files),
			Cleanup:         cleanup,
		}
		logger.Debugf(
			"clients: linked torrent staging ready client=%s tracker=%s mode=%s layout=%s files=%d layout_validated=%t path_mapping=%s save_path=[REDACTED]",
			clientName,
			tracker,
			mode,
			result.ContentLayout,
			result.FileCount,
			result.LayoutValidated,
			mappingState,
		)
		return result, nil
	}

	if mappingRequired && !mappingCandidateFound {
		logger.Warnf(
			"clients: linked torrent path mapping blocked client=%s tracker=%s mode=%s decision=abort reason=no-local-root-match",
			clientName,
			tracker,
			mode,
		)
		return linkStagingResult{}, lastErr
	}
	if client.FallbackAllowed() {
		logger.Warnf("clients: %s %s failed for %s, falling back to original qbit path: %v", clientName, mode, source, lastErr)
		return linkStagingResult{}, nil
	}
	return linkStagingResult{}, lastErr
}

func (s *Service) trackerLinkDirName(tracker string) string {
	trimmed := strings.TrimSpace(tracker)
	if trimmed == "" {
		return "UNKNOWN"
	}
	for name, cfg := range s.cfg.Trackers.Trackers {
		if !strings.EqualFold(strings.TrimSpace(name), trimmed) {
			continue
		}
		if linkDirName := strings.TrimSpace(cfg.LinkDirName); linkDirName != "" {
			return linkDirName
		}
		return strings.TrimSpace(name)
	}
	return trimmed
}

// sourcePathForLinking returns an existing local source path suitable for link
// creation. It stats candidate paths because link staging must copy or link real
// filesystem content. Relative FileList entries are ignored: they are
// torrent-internal names, and resolving them would match against the process
// working directory instead of the prepared source.
func sourcePathForLinking(meta api.ClientSubject) (string, error) {
	if len(meta.FileList) == 1 && !meta.KeepFolder {
		if candidate := strings.TrimSpace(meta.FileList[0]); candidate != "" && filepath.IsAbs(candidate) {
			info, err := os.Stat(candidate)
			if err == nil && !info.IsDir() {
				return absLocalPath("linking candidate", candidate)
			}
		}
	}
	source := strings.TrimSpace(meta.SourcePath)
	if source == "" {
		return "", internalerrors.ErrInvalidInput
	}
	info, err := os.Stat(source)
	if err != nil {
		if os.IsNotExist(err) {
			return "", internalerrors.ErrNotFound
		}
		return "", fmt.Errorf("stat linking source: %w", err)
	}
	if !info.IsDir() {
		return absLocalPath("linking source", source)
	}
	return absLocalPath("linking source", source)
}

// sourcePathForQbitSavePath returns the prepared content path used for
// qBittorrent savepath mapping. Resolution is lexical because client-visible content need
// not be available to stat locally. A torrent artifact path or URL is separate
// from the prepared content source and cannot replace it. Relative FileList
// entries are ignored: they are torrent-internal names, and resolving them
// lexically would anchor the save path to the process working directory.
func sourcePathForQbitSavePath(meta api.ClientSubject) (string, error) {
	if len(meta.FileList) == 1 && !meta.KeepFolder {
		if candidate := strings.TrimSpace(meta.FileList[0]); candidate != "" && filepath.IsAbs(candidate) {
			return absLocalPath("qbit mapping source", candidate)
		}
	}
	source := strings.TrimSpace(meta.SourcePath)
	if source == "" {
		return "", fmt.Errorf(
			"prepared source path is required for qBittorrent save path; torrent artifact path or URL does not replace it: %w",
			internalerrors.ErrInvalidInput,
		)
	}
	return absLocalPath("qbit mapping source", source)
}

func linkedFolderCandidates[S ~[]string](source string, folders S, mode string) ([]string, error) {
	candidates := nonEmptyClientPaths(folders)
	if len(candidates) == 0 {
		return nil, internalerrors.ErrInvalidInput
	}

	sourceAbs, err := absLocalPath("linking source", source)
	if err != nil {
		return nil, err
	}
	sourceVolume := filepath.VolumeName(sourceAbs)
	absCandidates := make([]string, 0, len(candidates))
	sameVolume := make([]string, 0, len(candidates))
	for _, folder := range candidates {
		folderAbs, err := absLocalPath("linked folder", folder)
		if err != nil {
			continue
		}
		absCandidates = append(absCandidates, folderAbs)
		if strings.EqualFold(filepath.VolumeName(folderAbs), sourceVolume) {
			sameVolume = append(sameVolume, folderAbs)
		}
	}
	if len(absCandidates) == 0 {
		return nil, internalerrors.ErrInvalidInput
	}
	if mode == "hardlink" || mode == "reflink" {
		if runtime.GOOS == "windows" {
			if len(sameVolume) == 0 {
				return nil, internalerrors.ErrNotFound
			}
			return sameVolume, nil
		}
		return absCandidates, nil
	}
	if runtime.GOOS == "windows" && len(sameVolume) > 0 {
		ordered := make([]string, 0, len(absCandidates))
		seen := make(map[string]struct{}, len(absCandidates))
		for _, folder := range sameVolume {
			key := strings.ToLower(folder)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			ordered = append(ordered, folder)
		}
		for _, folder := range absCandidates {
			key := strings.ToLower(folder)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			ordered = append(ordered, folder)
		}
		return ordered, nil
	}
	return absCandidates, nil
}

func sanitizeTrackerLinkDirName(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", internalerrors.ErrInvalidInput
	}
	if filepath.IsAbs(trimmed) || filepath.VolumeName(trimmed) != "" {
		return "", internalerrors.ErrInvalidInput
	}
	cleaned := filepath.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || filepath.Base(cleaned) != cleaned {
		return "", internalerrors.ErrInvalidInput
	}
	return cleaned, nil
}

func createLinkTree(ctx context.Context, source string, dest string, mode string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context canceled: %w", err)
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, internalerrors.ErrNotFound
		}
		return nil, fmt.Errorf("stat link source: %w", err)
	}
	if destInfo, err := os.Lstat(dest); err == nil {
		matches, err := existingLinkDestinationMatchesSource(source, dest, sourceInfo, destInfo, mode)
		if err != nil {
			return nil, err
		}
		if matches {
			return nil, nil
		}
		return nil, fmt.Errorf("existing link destination does not match source: %w", internalerrors.ErrInvalidInput)
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("stat link destination: %w", err)
	}
	createdDirs, err := createLinkParentDirs(filepath.Dir(dest))
	if err != nil {
		return createdDirs, fmt.Errorf("create link destination directory: %w", err)
	}

	if mode == "symlink" {
		return createdDirs, symlink(source, dest, sourceInfo.IsDir())
	}
	if mode == "reflink" {
		if !sourceInfo.IsDir() {
			if err := createReflink(source, dest); err != nil {
				return createdDirs, fmt.Errorf("create reflink: %w", err)
			}
			return createdDirs, nil
		}
		return createdDirs, reflinkDirectory(ctx, source, dest)
	}
	if !sourceInfo.IsDir() {
		if err := os.Link(source, dest); err != nil {
			return createdDirs, fmt.Errorf("create hardlink: %w", err)
		}
		return createdDirs, nil
	}
	return createdDirs, hardlinkDirectory(ctx, source, dest)
}

func createLinkParentDirs(dir string) ([]string, error) {
	var missing []string
	for current := dir; ; {
		_, err := os.Lstat(current)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat link destination directory: %w", err)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil, fmt.Errorf("create link destination directory: %w", internalerrors.ErrInvalidInput)
		}
		missing = append(missing, current)
		current = parent
	}
	created := make([]string, 0, len(missing))
	for _, dir := range slices.Backward(missing) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			if os.IsExist(err) {
				continue
			}
			return created, fmt.Errorf("create link destination directory: %w", err)
		}
		created = append(created, dir)
	}
	return created, nil
}

func existingLinkDestinationMatchesSource(source string, dest string, sourceInfo os.FileInfo, destInfo os.FileInfo, mode string) (bool, error) {
	if mode == "symlink" {
		return existingSymlinkMatchesSource(source, dest, destInfo)
	}
	if destInfo.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	if sourceInfo.IsDir() != destInfo.IsDir() {
		return false, nil
	}
	if !sourceInfo.IsDir() {
		return existingLinkedFileMatchesSource(source, dest, sourceInfo, destInfo, mode)
	}
	return existingLinkedDirectoryMatchesSource(source, dest, mode)
}

func existingSymlinkMatchesSource(source string, dest string, destInfo os.FileInfo) (bool, error) {
	if destInfo.Mode()&os.ModeSymlink == 0 {
		return false, nil
	}
	target, err := os.Readlink(dest)
	if err != nil {
		return false, fmt.Errorf("read existing symlink destination: %w", err)
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(dest), target)
	}
	sourceAbs, err := absLocalPath("linking source", source)
	if err != nil {
		return false, err
	}
	targetAbs, err := absLocalPath("existing symlink target", target)
	if err != nil {
		return false, err
	}
	return pathutil.SamePath(sourceAbs, targetAbs), nil
}

func existingLinkedFileMatchesSource(source string, dest string, sourceInfo os.FileInfo, destInfo os.FileInfo, mode string) (bool, error) {
	if !sourceInfo.Mode().IsRegular() || !destInfo.Mode().IsRegular() {
		return false, nil
	}
	if mode == "hardlink" {
		return os.SameFile(sourceInfo, destInfo), nil
	}
	if sourceInfo.Size() != destInfo.Size() {
		return false, nil
	}
	return regularFilesEqual(source, dest)
}

func existingLinkedDirectoryMatchesSource(source string, dest string, mode string) (bool, error) {
	if err := filepath.WalkDir(source, func(sourcePath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk existing link source: %w", walkErr)
		}
		rel, err := filepath.Rel(source, sourcePath)
		if err != nil {
			return fmt.Errorf("relative existing link source path: %w", err)
		}
		destPath := filepath.Join(dest, rel)
		if !pathutil.IsWithinRoot(dest, destPath) {
			return fmt.Errorf("existing link destination escapes target: %w", internalerrors.ErrInvalidInput)
		}
		destInfo, err := os.Lstat(destPath)
		if err != nil {
			if os.IsNotExist(err) {
				return fs.ErrNotExist
			}
			return fmt.Errorf("stat existing link destination entry: %w", err)
		}
		if entry.IsDir() {
			if !destInfo.IsDir() {
				return fs.ErrInvalid
			}
			return nil
		}
		sourceInfo, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect existing link source entry: %w", err)
		}
		if !sourceInfo.Mode().IsRegular() {
			return nil
		}
		matches, err := existingLinkedFileMatchesSource(sourcePath, destPath, sourceInfo, destInfo, mode)
		if err != nil {
			return err
		}
		if !matches {
			return fs.ErrInvalid
		}
		return nil
	}); err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrInvalid) {
			return false, nil
		}
		return false, fmt.Errorf("walk existing link source tree: %w", err)
	}
	if err := filepath.WalkDir(dest, func(destPath string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk existing link destination: %w", walkErr)
		}
		rel, err := filepath.Rel(dest, destPath)
		if err != nil {
			return fmt.Errorf("relative existing link destination path: %w", err)
		}
		sourcePath := filepath.Join(source, rel)
		if !pathutil.IsWithinRoot(source, sourcePath) {
			return fmt.Errorf("existing link source escapes root: %w", internalerrors.ErrInvalidInput)
		}
		if _, err := os.Lstat(sourcePath); err != nil {
			if os.IsNotExist(err) {
				return fs.ErrNotExist
			}
			return fmt.Errorf("stat existing link source entry: %w", err)
		}
		return nil
	}); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("walk existing link destination tree: %w", err)
	}
	return true, nil
}

func regularFilesEqual(source string, dest string) (bool, error) {
	sourceFile, err := os.Open(source)
	if err != nil {
		return false, fmt.Errorf("open source file for existing link validation: %w", err)
	}
	defer sourceFile.Close()

	destFile, err := os.Open(dest)
	if err != nil {
		return false, fmt.Errorf("open destination file for existing link validation: %w", err)
	}
	defer destFile.Close()

	sourceBuf := make([]byte, 32*1024)
	destBuf := make([]byte, 32*1024)
	for {
		sourceN, sourceErr := sourceFile.Read(sourceBuf)
		destN, destErr := destFile.Read(destBuf)
		if sourceN != destN || !bytes.Equal(sourceBuf[:sourceN], destBuf[:destN]) {
			return false, nil
		}
		if errors.Is(sourceErr, io.EOF) && errors.Is(destErr, io.EOF) {
			return true, nil
		}
		if sourceErr != nil && !errors.Is(sourceErr, io.EOF) {
			return false, fmt.Errorf("read source file for existing link validation: %w", sourceErr)
		}
		if destErr != nil && !errors.Is(destErr, io.EOF) {
			return false, fmt.Errorf("read destination file for existing link validation: %w", destErr)
		}
		if errors.Is(sourceErr, io.EOF) != errors.Is(destErr, io.EOF) {
			return false, nil
		}
	}
}

func reflinkDirectory(ctx context.Context, source string, dest string) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return fmt.Errorf("create reflink destination root: %w", err)
	}
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk reflink source: %w", walkErr)
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("context canceled: %w", err)
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return fmt.Errorf("relative reflink path: %w", err)
		}
		target := filepath.Join(dest, rel)
		if !pathutil.IsWithinRoot(dest, target) {
			return fmt.Errorf("reflink target escapes destination: %w", internalerrors.ErrInvalidInput)
		}
		if entry.IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return fmt.Errorf("create reflink subdirectory: %w", err)
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect reflink source entry: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if _, err := os.Lstat(target); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("stat reflink target: %w", err)
		}
		if err := createReflink(path, target); err != nil {
			return fmt.Errorf("create reflink for directory entry: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk reflink source tree: %w", err)
	}
	return nil
}

func hardlinkDirectory(ctx context.Context, source string, dest string) error {
	if err := os.MkdirAll(dest, 0o700); err != nil {
		return fmt.Errorf("create hardlink destination root: %w", err)
	}
	if err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk hardlink source: %w", walkErr)
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("context canceled: %w", err)
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return fmt.Errorf("relative hardlink path: %w", err)
		}
		target := filepath.Join(dest, rel)
		if !pathutil.IsWithinRoot(dest, target) {
			return fmt.Errorf("link target escapes destination: %w", internalerrors.ErrInvalidInput)
		}
		if entry.IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return fmt.Errorf("create hardlink subdirectory: %w", err)
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect hardlink source entry: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if _, err := os.Lstat(target); err == nil {
			return nil
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("stat hardlink target: %w", err)
		}
		//nolint:gosec // Hardlink staging intentionally links files from a user-selected source tree into a guarded destination.
		if err := os.Link(path, target); err != nil {
			return fmt.Errorf("create hardlink for directory entry: %w", err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk hardlink source tree: %w", err)
	}
	return nil
}

func symlink(source string, dest string, _ bool) error {
	if err := os.Symlink(source, dest); err != nil {
		return fmt.Errorf("create symlink: %w", err)
	}
	return nil
}

// mappedRemotePath reports whether value is under a usable configured local
// root and, when it is, returns the most-specific paired remote root plus
// relative suffix. Blank entries are ignored without shifting later pairs.
func mappedRemotePath[S ~[]string](value string, localPaths S, remotePaths S) (string, bool) {
	savePath := strings.TrimSpace(value)
	if savePath == "" {
		return "", false
	}
	bestSpecificity := -1
	bestMapped := ""
	for _, pair := range pathMappingPairs(localPaths, remotePaths) {
		rel, ok := relativePathUnderRoot(pair.local, savePath)
		if !ok {
			continue
		}
		localRoot, err := filepath.Abs(filepath.Clean(pair.local))
		if err != nil || len(localRoot) <= bestSpecificity {
			continue
		}
		bestSpecificity = len(localRoot)
		if rel == "." {
			bestMapped = pair.remote
			continue
		}
		bestMapped = filepath.Join(pair.remote, rel)
	}
	return bestMapped, bestSpecificity >= 0
}

// qbitSavePathForSource returns the prepared source parent, mapped to the
// qBittorrent host when a configured local/remote path pair matches.
func qbitSavePathForSource[S ~[]string](meta api.ClientSubject, localPaths S, remotePaths S) (string, bool, error) {
	source, err := sourcePathForQbitSavePath(meta)
	if err != nil {
		return "", false, err
	}
	mappedSource, ok := mappedRemotePath(source, localPaths, remotePaths)
	if !ok {
		return qbitSavePath(filepath.Dir(source)), false, nil
	}
	return qbitSavePath(filepath.Dir(mappedSource)), true, nil
}

// SavePathAuthority binds an unchanged display path to the client that reported it.
// The fingerprint is private workflow evidence and is omitted from responses.
func SavePathAuthority(client config.TorrentClientConfig, value string) api.WorkflowFingerprint {
	proof, _ := api.CanonicalWorkflowFingerprint(struct {
		Type       string
		Endpoint   string
		UsesProxy  bool
		Username   string
		LocalPath  config.StringList
		RemotePath config.StringList
		SavePath   string
	}{
		Type:       strings.ToLower(client.ClientType()),
		Endpoint:   client.QbitHost(),
		UsesProxy:  client.UsesQuiProxy(),
		Username:   strings.TrimSpace(client.QbitUsername()),
		LocalPath:  client.LocalPath,
		RemotePath: client.RemotePath,
		SavePath:   value,
	})
	return proof
}

// HostContentPath maps a client-reported content or save path to this host through the
// most specific configured remote_path, or keeps it when it is already a local
// absolute path. Other paths are not reachable here and report false.
func HostContentPath[S ~[]string](value string, localPaths S, remotePaths S) (string, bool) {
	remote := normalizeClientContentPath(value)
	if remote == "" {
		return "", false
	}
	bestSpecificity := -1
	bestMapped := ""
	for _, pair := range pathMappingPairs(localPaths, remotePaths) {
		root := normalizeClientContentPath(pair.remote)
		if root == "" || len(root) <= bestSpecificity {
			continue
		}
		rel, ok := clientPathBelow(root, remote)
		if !ok {
			continue
		}
		bestSpecificity = len(root)
		bestMapped = filepath.Join(pair.local, filepath.FromSlash(rel))
	}
	if bestSpecificity >= 0 {
		return bestMapped, true
	}
	local := filepath.FromSlash(remote)
	// Slash-path cleaning drops the separator from a Windows drive root.
	if len(local) == 2 && local[1] == ':' && filepath.IsAbs(strings.TrimSpace(value)) {
		local += string(filepath.Separator)
	}
	return local, filepath.IsAbs(local)
}

// clientPathBelow returns target's slash-relative path under root. Both are
// cleaned client paths, so the result never contains "..". Windows-style client
// paths compare without case.
func clientPathBelow(root string, target string) (string, bool) {
	if clientContentPathsEqual(root, target) {
		return ".", true
	}
	if root == "/" {
		rel, ok := strings.CutPrefix(target, "/")
		return rel, ok && !windowsClientPath(target)
	}
	if len(target) <= len(root)+1 || target[len(root)] != '/' {
		return "", false
	}
	head := target[:len(root)]
	windows := windowsClientPath(root) || windowsClientPath(target)
	if head != root && (!windows || !strings.EqualFold(head, root)) {
		return "", false
	}
	return target[len(root)+1:], true
}

// pathMappingPair is one trimmed local_path/remote_path mapping that kept its
// original positional relationship from the client configuration.
type pathMappingPair struct {
	local  string
	remote string
}

// pathMappingPairs trims configured path entries while preserving positional
// local_path/remote_path pairing; entries with either side blank are ignored.
func pathMappingPairs[S ~[]string](localPaths S, remotePaths S) []pathMappingPair {
	limit := min(len(remotePaths), len(localPaths))
	pairs := make([]pathMappingPair, 0, limit)
	for idx := range limit {
		localPath := strings.TrimSpace(localPaths[idx])
		remotePath := strings.TrimSpace(remotePaths[idx])
		if localPath == "" || remotePath == "" {
			continue
		}
		pairs = append(pairs, pathMappingPair{local: localPath, remote: remotePath})
	}
	return pairs
}

func relativePathUnderRoot(root string, target string) (string, bool) {
	rootAbs, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", false
	}
	targetAbs, err := filepath.Abs(filepath.Clean(target))
	if err != nil {
		return "", false
	}
	if !pathutil.IsWithinRoot(rootAbs, targetAbs) {
		return "", false
	}
	rel, err := filepath.Rel(rootAbs, targetAbs)
	if err != nil {
		return "", false
	}
	return rel, true
}

func qbitSavePath(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	normalized := filepath.ToSlash(filepath.Clean(trimmed))
	if !strings.HasSuffix(normalized, "/") {
		normalized += "/"
	}
	return normalized
}

func nonEmptyClientPaths[S ~[]string](values S) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		result = append(result, trimmed)
	}
	return result
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if err == nil {
		return true, nil
	}
	if !os.IsNotExist(err) {
		return false, fmt.Errorf("stat path: %w", err)
	}
	return false, nil
}

func absLocalPath(label string, value string) (string, error) {
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("%s absolute path: %w", label, err)
	}
	return abs, nil
}
