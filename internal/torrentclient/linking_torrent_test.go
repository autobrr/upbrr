// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"github.com/autobrr/go-torrent/bencode"
	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/config"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/pkg/api"
)

func writeQbitTestTorrentForSource(t *testing.T, torrentPath string, sourcePath string) {
	t.Helper()
	info, err := os.Stat(sourcePath)
	if err != nil {
		t.Fatalf("stat torrent source fixture: %v", err)
	}
	if !info.IsDir() {
		writeQbitTestTorrent(t, torrentPath, filepath.Base(sourcePath), map[string]string{
			filepath.Base(sourcePath): sourcePath,
		}, false)
		return
	}
	files := make(map[string]string)
	if err := filepath.WalkDir(sourcePath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(sourcePath, path)
		if err != nil {
			return fmt.Errorf("torrent source fixture relative path: %w", err)
		}
		files[rel] = path
		return nil
	}); err != nil {
		t.Fatalf("walk torrent source fixture: %v", err)
	}
	writeQbitTestTorrent(t, torrentPath, filepath.Base(sourcePath), files, true)
}

func writeQbitTestTorrent(t *testing.T, torrentPath string, rootName string, files map[string]string, multi bool) {
	t.Helper()
	info := metainfo.Info{
		Name:        rootName,
		PieceLength: 16 * 1024,
		Private:     new(true),
	}
	if multi {
		for rel, source := range files {
			fileInfo, err := os.Stat(source)
			if err != nil {
				t.Fatalf("stat torrent source fixture: %v", err)
			}
			info.Files = append(info.Files, metainfo.FileInfo{
				Length: fileInfo.Size(),
				Path:   strings.Split(filepath.ToSlash(rel), "/"),
			})
		}
	} else {
		for _, source := range files {
			fileInfo, err := os.Stat(source)
			if err != nil {
				t.Fatalf("stat torrent source fixture: %v", err)
			}
			info.Length = fileInfo.Size()
			break
		}
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatalf("marshal torrent fixture info: %v", err)
	}
	file, err := os.OpenFile(torrentPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("create torrent fixture: %v", err)
	}
	if err := (&metainfo.MetaInfo{InfoBytes: infoBytes}).Write(file); err != nil {
		_ = file.Close()
		t.Fatalf("write torrent fixture: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close torrent fixture: %v", err)
	}
}

func TestBuildTorrentLinkPlanUsesInjectedSingleFileName(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "Original.Name.2026.mkv")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	torrentPath := filepath.Join(root, "renamed.torrent")
	writeQbitTestTorrent(t, torrentPath, "Tracker.Name.2026.mkv", map[string]string{"source": source}, false)

	plan, err := buildTorrentLinkPlan(context.Background(), torrentPath, api.ClientSubject{SourcePath: source, FileList: []string{source}}, nil)
	if err != nil {
		t.Fatalf("build plan: %v", err)
	}
	if plan.root != "Tracker.Name.2026.mkv" || len(plan.files) != 1 || plan.files[0].destRel != "Tracker.Name.2026.mkv" {
		t.Fatalf("unexpected single-file torrent plan")
	}
}

func TestApplyTorrentContentLayoutMapsStagingPaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		plan      torrentLinkPlan
		layout    qbittorrent.ContentLayout
		wantRoot  string
		wantDests []string
	}{
		{
			name: "single file original",
			plan: torrentLinkPlan{
				root:  "Example.Release.2026.mkv",
				files: []torrentLinkFile{{destRel: "Example.Release.2026.mkv"}},
			},
			layout:    qbittorrent.ContentLayoutOriginal,
			wantRoot:  "Example.Release.2026.mkv",
			wantDests: []string{"Example.Release.2026.mkv"},
		},
		{
			name: "single file create subfolder",
			plan: torrentLinkPlan{
				root:  "Example.Release.2026.mkv",
				files: []torrentLinkFile{{destRel: "Example.Release.2026.mkv"}},
			},
			layout:    qbittorrent.ContentLayoutSubfolderCreate,
			wantRoot:  "Example.Release.2026",
			wantDests: []string{filepath.Join("Example.Release.2026", "Example.Release.2026.mkv")},
		},
		{
			name: "multi file original",
			plan: torrentLinkPlan{
				root:           "Example.Release.2026",
				files:          []torrentLinkFile{{destRel: filepath.Join("Example.Release.2026", "Feature", "Example.mkv")}},
				torrentIsMulti: true,
			},
			layout:    qbittorrent.ContentLayoutOriginal,
			wantRoot:  "Example.Release.2026",
			wantDests: []string{filepath.Join("Example.Release.2026", "Feature", "Example.mkv")},
		},
		{
			name: "multi file create subfolder",
			plan: torrentLinkPlan{
				root:           "Example.Release.2026",
				files:          []torrentLinkFile{{destRel: filepath.Join("Example.Release.2026", "Feature", "Example.mkv")}},
				torrentIsMulti: true,
			},
			layout:    qbittorrent.ContentLayoutSubfolderCreate,
			wantRoot:  "Example.Release.2026",
			wantDests: []string{filepath.Join("Example.Release.2026", "Feature", "Example.mkv")},
		},
		{
			name: "multi file no subfolder",
			plan: torrentLinkPlan{
				root:           "Example.Release.2026",
				files:          []torrentLinkFile{{destRel: filepath.Join("Example.Release.2026", "Feature", "Example.mkv")}},
				torrentIsMulti: true,
			},
			layout:    qbittorrent.ContentLayoutSubfolderNone,
			wantRoot:  "Example.Release.2026",
			wantDests: []string{filepath.Join("Feature", "Example.mkv")},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := applyTorrentContentLayout(tt.plan, tt.layout)
			if err != nil {
				t.Fatalf("apply layout: %v", err)
			}
			if got.root != tt.wantRoot || len(got.files) != len(tt.wantDests) {
				t.Fatalf("layout root=%q files=%d", got.root, len(got.files))
			}
			for index, file := range got.files {
				if file.destRel != tt.wantDests[index] {
					t.Fatalf("destRel[%d] = %q, want %q", index, file.destRel, tt.wantDests[index])
				}
			}
		})
	}
}

func TestBuildTorrentLinkPlanUsesInjectedMultiFileLayout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sourceRoot := filepath.Join(root, "Original.Release.2026")
	source := filepath.Join(sourceRoot, "Original.Name.2026.mkv")
	if err := os.MkdirAll(sourceRoot, 0o700); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	torrentPath := filepath.Join(root, "renamed-pack.torrent")
	writeQbitTestTorrent(t, torrentPath, "Tracker.Release.2026", map[string]string{
		filepath.Join("Feature", "Tracker.Name.2026.mkv"): source,
	}, true)

	plan, err := buildTorrentLinkPlan(context.Background(), torrentPath, api.ClientSubject{SourcePath: sourceRoot, FileList: []string{source}}, nil)
	if err != nil {
		t.Fatalf("build plan: %v", err)
	}
	wantDest := filepath.Join("Tracker.Release.2026", "Feature", "Tracker.Name.2026.mkv")
	if len(plan.files) != 1 || plan.files[0].destRel != wantDest {
		t.Fatalf("unexpected multi-file torrent plan")
	}
	trackerDir := filepath.Join(root, "links", "TRACKER")
	if err := os.MkdirAll(trackerDir, 0o700); err != nil {
		t.Fatalf("mkdir tracker staging: %v", err)
	}
	if _, _, err := createTorrentLinkPlan(context.Background(), trackerDir, plan, "hardlink"); err != nil {
		t.Fatalf("create torrent link plan: %v", err)
	}
	stagedInfo, err := os.Stat(filepath.Join(trackerDir, wantDest))
	if err != nil {
		t.Fatalf("stat staged torrent file: %v", err)
	}
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatalf("stat source: %v", err)
	}
	if !os.SameFile(sourceInfo, stagedInfo) {
		t.Fatalf("expected metainfo-shaped destination to hardlink source")
	}
}

func TestCreateTorrentLinkPlanRollsBackCreatedLinksUnderExistingRoot(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	trackerDir := filepath.Join(root, "links", "EXAMPLE")
	planRoot := filepath.Join(trackerDir, "Example.Release.2026")
	if err := os.MkdirAll(planRoot, 0o700); err != nil {
		t.Fatalf("mkdir existing plan root: %v", err)
	}
	firstSource := filepath.Join(root, "first.mkv")
	secondSource := filepath.Join(root, "second.mkv")
	for _, source := range []string{firstSource, secondSource} {
		if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
	}
	staleDest := filepath.Join(planRoot, "second.mkv")
	if err := os.WriteFile(staleDest, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write stale destination: %v", err)
	}

	plan := torrentLinkPlan{
		root: "Example.Release.2026",
		files: []torrentLinkFile{
			{
				sourcePath: firstSource,
				destRel:    filepath.Join("Example.Release.2026", "first.mkv"),
				length:     5,
			},
			{
				sourcePath: secondSource,
				destRel:    filepath.Join("Example.Release.2026", "second.mkv"),
				length:     5,
			},
		},
		torrentIsMulti: true,
	}
	if _, _, err := createTorrentLinkPlan(context.Background(), trackerDir, plan, "hardlink"); err == nil {
		t.Fatal("expected stale destination to fail link plan")
	}
	if _, err := os.Stat(filepath.Join(planRoot, "first.mkv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected failed attempt to remove its created link, stat err=%v", err)
	}
	stale, err := os.ReadFile(staleDest)
	if err != nil {
		t.Fatalf("read stale destination: %v", err)
	}
	if string(stale) != "stale" {
		t.Fatal("expected rollback to preserve pre-existing destination")
	}
}

func TestBuildTorrentLinkPlanRejectsAmbiguousSizeOnlyMatch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sourceRoot := filepath.Join(root, "Original.Release.2026")
	if err := os.MkdirAll(sourceRoot, 0o700); err != nil {
		t.Fatalf("mkdir source: %v", err)
	}
	first := filepath.Join(sourceRoot, "First.mkv")
	second := filepath.Join(sourceRoot, "Second.mkv")
	for _, path := range []string{first, second} {
		if err := os.WriteFile(path, []byte("same-size"), 0o600); err != nil {
			t.Fatalf("write source: %v", err)
		}
	}
	torrentPath := filepath.Join(root, "ambiguous.torrent")
	writeQbitTestTorrent(t, torrentPath, "Renamed.mkv", map[string]string{"source": first}, false)

	_, err := buildTorrentLinkPlan(context.Background(), torrentPath, api.ClientSubject{SourcePath: sourceRoot}, nil)
	if err == nil || !strings.Contains(err.Error(), "no unique source match") {
		t.Fatalf("expected ambiguous source mapping error")
	}
}

func TestMatchSourceLinkCandidateUsesHostCaseSemantics(t *testing.T) {
	t.Parallel()

	t.Run("exact case", func(t *testing.T) {
		candidates := []sourceLinkCandidate{{
			path: "exact",
			rel:  filepath.Join("Feature", "Example.Release.2026.mkv"),
			name: "Example.Release.2026.mkv",
			size: 5,
		}}
		candidate, match, err := matchSourceLinkCandidateWithCaseFold(
			context.Background(),
			candidates,
			filepath.Join("Feature", "Example.Release.2026.mkv"),
			5,
			false,
		)
		if err != nil {
			t.Fatalf("match exact-case candidate: %v", err)
		}
		if candidate.path != "exact" || match != "path_size" {
			t.Fatal("expected exact-case path match")
		}
	})

	t.Run("case-only mismatch", func(t *testing.T) {
		candidates := []sourceLinkCandidate{{
			path: "case-only",
			rel:  filepath.Join("Feature", "Example.Release.2026.mkv"),
			name: "Example.Release.2026.mkv",
			size: 5,
		}}
		candidate, match, err := matchSourceLinkCandidateWithCaseFold(
			context.Background(),
			candidates,
			filepath.Join("feature", "example.release.2026.mkv"),
			5,
			false,
		)
		if err == nil {
			t.Fatal("expected case-only mismatch rejection on case-sensitive host")
		}
		if candidate != nil || match != "" {
			t.Fatal("expected rejected case-only candidate without a match")
		}
	})

	t.Run("Windows case folding", func(t *testing.T) {
		candidates := []sourceLinkCandidate{{
			path: "case-only",
			rel:  filepath.Join("Feature", "Example.Release.2026.mkv"),
			name: "Example.Release.2026.mkv",
			size: 5,
		}}
		candidate, match, err := matchSourceLinkCandidateWithCaseFold(
			context.Background(),
			candidates,
			filepath.Join("feature", "example.release.2026.mkv"),
			5,
			true,
		)
		if err != nil {
			t.Fatalf("match Windows case-folded candidate: %v", err)
		}
		if candidate.path != "case-only" || match != "path_size" {
			t.Fatal("expected Windows case-folded path match")
		}
	})

	t.Run("true rename keeps unique-size fallback", func(t *testing.T) {
		candidates := []sourceLinkCandidate{{
			path: "renamed",
			rel:  "Original.Name.2026.mkv",
			name: "Original.Name.2026.mkv",
			size: 5,
		}}
		candidate, match, err := matchSourceLinkCandidateWithCaseFold(context.Background(), candidates, "Tracker.Name.2026.mkv", 5, false)
		if err != nil {
			t.Fatalf("match renamed candidate: %v", err)
		}
		if candidate.path != "renamed" || match != "unique_size" {
			t.Fatal("expected renamed unique-size match")
		}
	})
}

func TestPrepareLinkStagingReturnsPlannerCancellation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	source := filepath.Join(root, "Example.Release.2026.mkv")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	service := NewService(config.Config{}, nil)
	_, err := service.prepareLinkStaging(ctx, "qbit", config.TorrentClientConfig{
		Linking:      "hardlink",
		LinkedFolder: config.StringList{filepath.Join(root, "links")},
	}, api.ClientSubject{
		SourcePath: source,
		FileList:   []string{source},
	}, api.TorrentResult{Path: filepath.Join(root, "injected.torrent"), Tracker: "EXAMPLE"}, nil, "")
	if !errors.Is(err, context.Canceled) {
		t.Fatal("expected planner cancellation")
	}
}

func TestPrepareLinkStagingRejectsURLOnlyWhenFallbackDisabled(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "Example.Release.2026.mkv")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	linkRoot := filepath.Join(root, "links")
	client := config.TorrentClientConfig{
		Linking:       "hardlink",
		LinkedFolder:  config.StringList{linkRoot},
		AllowFallback: new(false),
	}
	service := NewService(config.Config{}, nil)

	_, err := service.prepareLinkStaging(context.Background(), "qbit", client, api.ClientSubject{
		SourcePath: source,
		FileList:   []string{source},
	}, api.TorrentResult{URL: "https://tracker.example/torrent/1", Tracker: "EXAMPLE"}, nil, "")
	if err == nil {
		t.Fatal("expected URL-only layout validation error")
	}
	for _, expected := range []string{"hardlink staging", "URL-only torrent", "provide a torrent file", "enable allow_fallback"} {
		if !strings.Contains(err.Error(), expected) {
			t.Fatalf("expected URL-only error to contain %q", expected)
		}
	}
}

func TestLinkStagingCleanupTracksOwnedFilesAndPreservesSiblings(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceRoot := filepath.Join(root, "source")
	if err := os.MkdirAll(sourceRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	existingSource := filepath.Join(sourceRoot, "existing.mkv")
	newSource := filepath.Join(sourceRoot, "new.mkv")
	for _, source := range []string{existingSource, newSource} {
		if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	torrentPath := filepath.Join(root, "sample.torrent")
	writeQbitTestTorrent(t, torrentPath, "Tracker.Release.2026", map[string]string{
		filepath.Join("Feature", "existing.mkv"): existingSource,
		filepath.Join("Feature", "new.mkv"):      newSource,
	}, true)

	linkRoot := filepath.Join(root, "links")
	trackerDir := filepath.Join(linkRoot, "EXAMPLE")
	releaseDir := filepath.Join(trackerDir, "Tracker.Release.2026")
	featureDir := filepath.Join(releaseDir, "Feature")
	if err := os.MkdirAll(featureDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existingDest := filepath.Join(featureDir, "existing.mkv")
	if err := os.Link(existingSource, existingDest); err != nil {
		t.Fatal(err)
	}
	siblingDest := filepath.Join(featureDir, "other.mkv")
	if err := os.WriteFile(siblingDest, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}

	service := NewService(config.Config{}, nil)
	staging, err := service.prepareLinkStaging(context.Background(), "qbit", config.TorrentClientConfig{
		Linking:      "hardlink",
		LinkedFolder: config.StringList{linkRoot},
	}, api.ClientSubject{SourcePath: sourceRoot}, api.TorrentResult{
		Path:    torrentPath,
		Tracker: "EXAMPLE",
	}, nil, qbittorrent.ContentLayoutSubfolderNone)
	if err != nil {
		t.Fatalf("prepare link staging: %v", err)
	}
	if staging.Cleanup == nil || len(staging.Cleanup.Files) != 1 {
		t.Fatalf("cleanup files = %+v, want only newly created file", staging.Cleanup)
	}
	newDest := filepath.Join(featureDir, "new.mkv")
	if !pathutil.SamePath(staging.Cleanup.Files[0], newDest) {
		t.Fatalf("cleanup files = %v, want [%s]", staging.Cleanup.Files, newDest)
	}

	if err := staging.Cleanup.Run(); err != nil {
		t.Fatalf("run cleanup: %v", err)
	}
	if _, err := os.Lstat(newDest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new staged file remains after cleanup: %v", err)
	}
	if _, err := os.Lstat(existingDest); err != nil {
		t.Fatalf("pre-existing staged file was removed: %v", err)
	}
	if _, err := os.Lstat(siblingDest); err != nil {
		t.Fatalf("shared directory sibling was removed: %v", err)
	}
	if info, err := os.Stat(featureDir); err != nil || !info.IsDir() {
		t.Fatalf("shared directory was removed: info=%v err=%v", info, err)
	}
}

func TestCreateTorrentLinkPlanRemovesOnlyCreatedDirectoriesOnFailure(t *testing.T) {
	originalCreateReflink := createReflink
	createReflink = func(_, _ string) error {
		return errors.New("simulated reflink failure")
	}
	t.Cleanup(func() { createReflink = originalCreateReflink })

	root := t.TempDir()
	source := filepath.Join(root, "source.mkv")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackerDir := filepath.Join(root, "links", "EXAMPLE")
	if err := os.MkdirAll(trackerDir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("removes created ancestors", func(t *testing.T) {
		plan := torrentLinkPlan{
			root: "Release.2026",
			files: []torrentLinkFile{{
				sourcePath: source,
				destRel:    filepath.Join("Release.2026", "Feature", "movie.mkv"),
				length:     5,
			}},
			torrentIsMulti: true,
		}
		_, _, err := createTorrentLinkPlan(context.Background(), trackerDir, plan, "reflink")
		if err == nil || !strings.Contains(err.Error(), "simulated reflink failure") {
			t.Fatalf("create torrent link plan error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(trackerDir, "Release.2026")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created directory remains after failure: %v", err)
		}
		if info, err := os.Stat(trackerDir); err != nil || !info.IsDir() {
			t.Fatalf("pre-existing tracker directory was removed: info=%v err=%v", info, err)
		}
	})

	t.Run("preserves pre-existing empty ancestor", func(t *testing.T) {
		keepDir := filepath.Join(trackerDir, "Keep.2026")
		if err := os.MkdirAll(keepDir, 0o700); err != nil {
			t.Fatal(err)
		}
		plan := torrentLinkPlan{
			root: "Keep.2026",
			files: []torrentLinkFile{{
				sourcePath: source,
				destRel:    filepath.Join("Keep.2026", "Feature", "movie.mkv"),
				length:     5,
			}},
			torrentIsMulti: true,
		}
		_, _, err := createTorrentLinkPlan(context.Background(), trackerDir, plan, "reflink")
		if err == nil || !strings.Contains(err.Error(), "simulated reflink failure") {
			t.Fatalf("create torrent link plan error = %v", err)
		}
		if _, err := os.Lstat(filepath.Join(keepDir, "Feature")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("created directory remains after failure: %v", err)
		}
		if info, err := os.Stat(keepDir); err != nil || !info.IsDir() {
			t.Fatalf("pre-existing empty ancestor was removed: info=%v err=%v", info, err)
		}
	})
}

func TestLinkStagingCleanupContinuesAfterErrors(t *testing.T) {
	t.Parallel()

	t.Run("continues after file removal error", func(t *testing.T) {
		root := t.TempDir()
		trackerDir := filepath.Join(root, "TRACKER")
		blockedDir := filepath.Join(trackerDir, "blocked")
		if err := os.MkdirAll(blockedDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(blockedDir, "child"), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
		removable := filepath.Join(trackerDir, "removable.mkv")
		if err := os.WriteFile(removable, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(root, "outside.mkv")

		cleanup := &linkStagingCleanup{
			TrackerDir:       trackerDir,
			Files:            []string{blockedDir, outside, removable},
			RemoveTrackerDir: true,
		}
		err := cleanup.Run()
		if err == nil {
			t.Fatal("expected cleanup errors")
		}
		for _, want := range []string{"remove staged file", "escapes tracker dir"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("cleanup error %q does not contain %q", err, want)
			}
		}
		if _, err := os.Lstat(removable); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removable file remains after cleanup: %v", err)
		}
		if info, err := os.Stat(blockedDir); err != nil || !info.IsDir() {
			t.Fatalf("failed directory was removed: info=%v err=%v", info, err)
		}
	})

	t.Run("removes tracker directory after file error", func(t *testing.T) {
		root := t.TempDir()
		trackerDir := filepath.Join(root, "TRACKER")
		if err := os.MkdirAll(trackerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		removable := filepath.Join(trackerDir, "removable.mkv")
		if err := os.WriteFile(removable, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}

		cleanup := &linkStagingCleanup{
			TrackerDir:       trackerDir,
			Files:            []string{filepath.Join(root, "outside.mkv"), removable},
			RemoveTrackerDir: true,
		}
		if err := cleanup.Run(); err == nil {
			t.Fatal("expected cleanup error for escaping path")
		}
		if _, err := os.Lstat(removable); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("removable file remains after cleanup: %v", err)
		}
		if _, err := os.Lstat(trackerDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("tracker directory remains after cleanup: %v", err)
		}
	})
}

func TestPrepareLinkStagingSeparatesMultiFileNoSubfolderReleases(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	linkRoot := filepath.Join(root, "links")
	service := NewService(config.Config{}, nil)
	client := config.TorrentClientConfig{
		Linking:       "hardlink",
		LinkedFolder:  config.StringList{linkRoot},
		AllowFallback: new(false),
	}
	savePaths := make(map[string]struct{})
	for _, releaseRoot := range []string{"Release.One.2026", "Release.Two.2026"} {
		sourceRoot := filepath.Join(root, releaseRoot, "source")
		sourceFile := filepath.Join(sourceRoot, "Feature", "movie.mkv")
		if err := os.MkdirAll(filepath.Dir(sourceFile), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sourceFile, []byte(releaseRoot), 0o600); err != nil {
			t.Fatal(err)
		}
		torrentPath := filepath.Join(root, releaseRoot+".torrent")
		writeQbitTestTorrent(t, torrentPath, releaseRoot, map[string]string{
			filepath.Join("Feature", "movie.mkv"): sourceFile,
		}, true)

		staging, err := service.prepareLinkStaging(
			context.Background(),
			"qbit",
			client,
			api.ClientSubject{SourcePath: sourceRoot},
			api.TorrentResult{Path: torrentPath, Tracker: "EXAMPLE"},
			nil,
			qbittorrent.ContentLayoutSubfolderNone,
		)
		if err != nil {
			t.Fatalf("prepare link staging for %s: %v", releaseRoot, err)
		}
		wantSavePath := qbitSavePath(filepath.Join(linkRoot, "EXAMPLE", releaseRoot))
		if staging.SavePath != wantSavePath {
			t.Fatalf("save path for %s = %q, want %q", releaseRoot, staging.SavePath, wantSavePath)
		}
		if _, exists := savePaths[staging.SavePath]; exists {
			t.Fatalf("save path %q is shared between releases", staging.SavePath)
		}
		savePaths[staging.SavePath] = struct{}{}

		staged := filepath.Join(linkRoot, "EXAMPLE", releaseRoot, "Feature", "movie.mkv")
		stagedInfo, err := os.Stat(staged)
		if err != nil {
			t.Fatalf("stat staged file for %s: %v", releaseRoot, err)
		}
		sourceInfo, err := os.Stat(sourceFile)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(sourceInfo, stagedInfo) {
			t.Fatalf("staged file for %s is not a hardlink of its source", releaseRoot)
		}
	}
}

func TestSymlinkRootStagingRepeatAndCleanupUnlinksOwnedLink(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sourceRoot := filepath.Join(root, "source")
	if err := os.MkdirAll(sourceRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sourceRoot, "Example.mkv")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	torrentPath := filepath.Join(root, "sample.torrent")
	writeQbitTestTorrent(t, torrentPath, "Tracker.Release.2026", map[string]string{
		"Example.mkv": source,
	}, true)

	linkRoot := filepath.Join(root, "links")
	service := NewService(config.Config{}, nil)
	client := config.TorrentClientConfig{
		Linking:       "symlink",
		LinkedFolder:  config.StringList{linkRoot},
		AllowFallback: new(false),
	}
	meta := api.ClientSubject{SourcePath: sourceRoot}
	torrent := api.TorrentResult{Path: torrentPath, Tracker: "EXAMPLE"}
	first, err := service.prepareLinkStaging(context.Background(), "qbit", client, meta, torrent, nil, qbittorrent.ContentLayoutSubfolderNone)
	if err != nil {
		if runtime.GOOS == "windows" && strings.Contains(strings.ToLower(err.Error()), "privilege") {
			t.Skipf("symlink creation is unavailable: %v", err)
		}
		t.Fatalf("first symlink staging: %v", err)
	}
	if first.Cleanup == nil || len(first.Cleanup.Files) != 1 {
		t.Fatalf("first staging = %+v, want one created symlink", first)
	}
	trackerDir := filepath.Join(linkRoot, "EXAMPLE")
	staged := filepath.Join(trackerDir, "Tracker.Release.2026", "Example.mkv")
	if info, err := os.Lstat(staged); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("staged path is not a symlink: info=%v err=%v", info, err)
	}

	repeat, err := service.prepareLinkStaging(context.Background(), "qbit", client, meta, torrent, nil, qbittorrent.ContentLayoutSubfolderNone)
	if err != nil {
		t.Fatalf("repeat symlink staging: %v", err)
	}
	if !repeat.Linked || repeat.Cleanup != nil {
		t.Fatalf("repeat staging = %+v, want linked without cleanup", repeat)
	}

	if err := first.Cleanup.Run(); err != nil {
		t.Fatalf("cleanup symlink: %v", err)
	}
	if _, err := os.Lstat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged symlink remains after cleanup: %v", err)
	}
	if _, err := os.Lstat(trackerDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged tracker directory remains after cleanup: %v", err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("symlink cleanup removed source: %v", err)
	}
}
