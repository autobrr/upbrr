// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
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
