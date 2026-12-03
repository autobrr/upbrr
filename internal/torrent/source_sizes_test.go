// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/autobrr/go-torrent/metainfo"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestCompareSourceFileSizes(t *testing.T) {
	tests := []struct {
		name  string
		scope api.SubmissionContentScope
		local []SubmissionContentFile
		files []metainfo.FileInfo
		want  api.TorrentSourceSizeStatus
		diffs []api.TorrentSourceSizeDifference
	}{
		{
			name:  "single video in a container with irrelevant sidecar",
			scope: api.SubmissionContentScopeSingleFile,
			local: []SubmissionContentFile{{TorrentPath: "Video.mkv", Size: 8}},
			files: []metainfo.FileInfo{{Path: []string{"Part", "Video.mkv"}, Length: 8}, {Path: []string{"notes.nfo"}, Length: 2}},
			want:  api.TorrentSourceSizeMatched,
		},
		{
			name:  "ambiguous video leaf",
			scope: api.SubmissionContentScopeSingleFile,
			local: []SubmissionContentFile{{TorrentPath: "Video.mkv", Size: 8}},
			files: []metainfo.FileInfo{{Path: []string{"One", "Video.mkv"}, Length: 8}, {Path: []string{"Two", "Video.mkv"}, Length: 8}},
			want:  api.TorrentSourceSizeUnavailable,
		},
		{
			name:  "equal aggregate but different episode sizes",
			scope: api.SubmissionContentScopeFileSet,
			local: []SubmissionContentFile{{TorrentPath: "Season/One.mkv", Size: 8}, {TorrentPath: "Season/Two.mkv", Size: 2}},
			files: []metainfo.FileInfo{{Path: []string{"Season", "One.mkv"}, Length: 2}, {Path: []string{"Season", "Two.mkv"}, Length: 8}},
			want:  api.TorrentSourceSizeMismatched,
			diffs: []api.TorrentSourceSizeDifference{{
				Path:         "Season/One.mkv",
				LocalBytes:   8,
				TorrentBytes: 2,
			}, {
				Path:         "Season/Two.mkv",
				LocalBytes:   2,
				TorrentBytes: 8,
			}},
		},
		{
			name:  "renamed copy of one selected file",
			scope: api.SubmissionContentScopeSingleFile,
			local: []SubmissionContentFile{{TorrentPath: "Video.mkv", Size: 8}},
			files: []metainfo.FileInfo{{Path: []string{"Renamed.Video.mkv"}, Length: 9}},
			want:  api.TorrentSourceSizeMismatched,
			diffs: []api.TorrentSourceSizeDifference{{
				Path:         "Video.mkv",
				LocalBytes:   8,
				TorrentBytes: 9,
			}},
		},
		{
			name:  "disc requires the correct relative path",
			scope: api.SubmissionContentScopeFullDisc,
			local: []SubmissionContentFile{{TorrentPath: "BDMV/STREAM/00001.m2ts", Size: 8}},
			files: []metainfo.FileInfo{{Path: []string{"Other", "00001.m2ts"}, Length: 8}},
			want:  api.TorrentSourceSizeUnavailable,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := metainfo.Info{
				Name:        "Different root",
				PieceLength: 1 << 14,
				Pieces:      make([]byte, metainfo.HashSize),
				Files:       tc.files,
			}
			status, diffs := CompareSourceFileSizes(SubmissionContentInventory{Scope: tc.scope, Files: tc.local}, info)
			if status != tc.want || !slices.Equal(diffs, tc.diffs) {
				t.Fatalf("comparison = %s, %+v; want %s, %+v", status, diffs, tc.want, tc.diffs)
			}
		})
	}
}

func TestSameSourceFilesRequiresTheSameFileOnDisk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	source := filepath.Join(dir, "Video.mkv")
	if err := os.WriteFile(source, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(dir, "linked")
	copyRoot := filepath.Join(dir, "copy")
	for _, root := range []string{linkedRoot, copyRoot} {
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(source, filepath.Join(linkedRoot, "Renamed.Video.mkv")); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(copyRoot, "Renamed.Video.mkv"), []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	inventory := SubmissionContentInventory{
		Scope: api.SubmissionContentScopeSingleFile,
		Files: []SubmissionContentFile{{
			LocalPath:   source,
			TorrentPath: "Video.mkv",
			Size:        5,
		}},
	}
	folder := metainfo.Info{
		Name:        "Release",
		PieceLength: 1 << 14,
		Pieces:      make([]byte, metainfo.HashSize),
		Files:       []metainfo.FileInfo{{Path: []string{"Renamed.Video.mkv"}, Length: 5}},
	}
	single := metainfo.Info{
		Name:        "Renamed.Video.mkv",
		PieceLength: 1 << 14,
		Pieces:      make([]byte, metainfo.HashSize),
		Length:      5,
	}
	if !SameSourceFiles(inventory, folder, linkedRoot) || !SameSourceFiles(inventory, single, filepath.Join(linkedRoot, "Renamed.Video.mkv")) {
		t.Fatal("hardlinked torrent data was not recognized as the selected file")
	}
	if SameSourceFiles(inventory, folder, copyRoot) || SameSourceFiles(inventory, folder, filepath.Join(dir, "missing")) {
		t.Fatal("a same-sized copy or missing data was reported as the selected file")
	}
}
