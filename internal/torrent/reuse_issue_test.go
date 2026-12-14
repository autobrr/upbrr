// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
	"path/filepath"
	"testing"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestDescribeReuseMismatchNamesTheDifference(t *testing.T) {
	t.Parallel()
	single := func(name string) metainfo.Info {
		return metainfo.Info{
			Name:        name,
			PieceLength: 1 << 14,
			Pieces:      make([]byte, metainfo.HashSize),
			Length:      5,
		}
	}
	folder := func(name string, paths ...string) metainfo.Info {
		info := metainfo.Info{
			Name:        name,
			PieceLength: 1 << 14,
			Pieces:      make([]byte, metainfo.HashSize),
		}
		for _, path := range paths {
			info.Files = append(info.Files, metainfo.FileInfo{Path: []string{path}, Length: 5})
		}
		return info
	}
	file := func(path string) SubmissionContentInventory {
		return SubmissionContentInventory{
			Scope: api.SubmissionContentScopeSingleFile,
			Files: []SubmissionContentFile{{TorrentPath: path, Size: 5}},
		}
	}
	source := filepath.Join(t.TempDir(), "Example.Release.2026-GRP")
	files := SubmissionContentInventory{
		Scope: api.SubmissionContentScopeFileSet,
		Files: []SubmissionContentFile{{TorrentPath: "Example.Release.2026-GRP.mkv", Size: 5}},
	}
	cases := []struct {
		name      string
		inventory SubmissionContentInventory
		info      metainfo.Info
		want      string
	}{
		{
			name:      "space in place of a dot",
			inventory: file("Example.Release 2026.H264-GRP.mkv"),
			info:      single("Example.Release.2026.H.264-GRP.mkv"),
			want: `file name differs (selected → torrent): "Release 2026" → "Release.2026", ` +
				`the torrent has "." where the selected name has a space; "H264" → "H.264", the torrent adds "."`,
		},
		{
			name:      "letter case",
			inventory: file("Example.Release.mkv"),
			info:      single("Example.release.mkv"),
			want:      `file name differs (selected → torrent): "Release" → "release", letter case differs`,
		},
		{
			name:      "wrapper folder",
			inventory: file("Example.Release.mkv"),
			info:      folder("Example.Release", "Example.Release.mkv", "Sample.mkv"),
			want:      `the torrent puts the file in the folder "Example.Release" with 1 other file`,
		},
		{
			name:      "single file for a folder source",
			inventory: files,
			info:      single("Example.Release.2026-GRP.mkv"),
			want:      `the torrent is a single file, but the selected source is the folder "Example.Release.2026-GRP"`,
		},
		{
			name:      "folder name",
			inventory: files,
			info:      folder("Example.Release.2026.GRP", "Example.Release.2026-GRP.mkv"),
			want:      `folder name differs (selected → torrent): "2026-GRP" → "2026.GRP", the torrent has "." where the selected name has "-"`,
		},
		{
			name:      "extra file",
			inventory: files,
			info:      folder("Example.Release.2026-GRP", "Example.Release.2026-GRP.mkv", "Example.Release.2026-GRP.nfo"),
			want:      `the torrent also contains 1 other file, such as "Example.Release.2026-GRP.nfo"`,
		},
		{
			name:      "matching layout",
			inventory: files,
			info:      folder("Example.Release.2026-GRP", "Example.Release.2026-GRP.mkv"),
		},
	}
	for _, tc := range cases {
		if got := DescribeReuseMismatch(tc.inventory, source, tc.info); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}
