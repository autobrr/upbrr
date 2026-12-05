// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

import "testing"

func TestGroupClientTorrentsBySizeAgreement(t *testing.T) {
	t.Parallel()
	difference := func(torrentBytes int64) []TorrentSourceSizeDifference {
		return []TorrentSourceSizeDifference{{
			Path:         "Example.mkv",
			LocalBytes:   3,
			TorrentBytes: torrentBytes,
		}}
	}
	sources := GroupClientTorrents([]TorrentSourceSizeEvidence{
		{
			Client:      "two",
			InfoHash:    "c",
			SavePath:    "/data/c",
			Status:      TorrentSourceSizeMismatched,
			Differences: difference(4),
		},
		{
			Client:   "one",
			InfoHash: "u",
			Status:   TorrentSourceSizeUnavailable,
		},
		{
			Client:   "one",
			InfoHash: "0",
			SavePath: "/data/0",
			Status:   TorrentSourceSizeMatched,
		},
		{
			Client:   "two",
			InfoHash: "b",
			SavePath: "/data/b",
			Status:   TorrentSourceSizeMatched,
		},
		{
			Client:   "two",
			InfoHash: "z",
			SavePath: "/data/z",
			Status:   TorrentSourceSizeMatched,
		},
		{
			Client:      "one",
			InfoHash:    "d",
			SavePath:    "/data/d",
			Status:      TorrentSourceSizeMismatched,
			Differences: difference(4),
		},
		{
			Client:      "one",
			InfoHash:    "e",
			Status:      TorrentSourceSizeMismatched,
			Differences: difference(5),
		},
		{
			Client:      "one",
			InfoHash:    "A",
			SavePath:    "/data/a",
			Status:      TorrentSourceSizeMatched,
			PieceLength: 1 << 24,
			DataLink:    TorrentDataHardlink,
		},
	}, []ClientTorrentCandidate{
		{
			Client:   "one",
			InfoHash: "a",
		},
		{
			Client:   "two",
			InfoHash: "z",
		},
	}, "one", "a", true)
	got := make([][]string, 0, len(sources.Groups))
	for _, group := range sources.Groups {
		var hashes []string
		for _, torrent := range group.Torrents {
			hashes = append(hashes, torrent.InfoHash)
		}
		got = append(got, hashes)
	}
	want := [][]string{{"A", "z"}, {"0", "b"}, {"d", "c"}, {"e"}, {"u"}}
	if len(got) != len(want) || !sources.SearchIncomplete {
		t.Fatalf("groups = %v incomplete=%t", got, sources.SearchIncomplete)
	}
	for index := range want {
		if len(got[index]) != len(want[index]) {
			t.Fatalf("groups = %v, want %v", got, want)
		}
		for position := range want[index] {
			if got[index][position] != want[index][position] {
				t.Fatalf("groups = %v, want %v", got, want)
			}
		}
	}
	if !sources.Groups[0].Reusable || sources.Groups[1].Reusable || sources.Groups[2].Reusable {
		t.Fatalf("group reusability = %+v", sources.Groups)
	}
	pinned, sibling := sources.Groups[0].Torrents[0], sources.Groups[1].Torrents[1]
	if !pinned.Selected || pinned.SavePath != "/data/a" || pinned.PieceLength != 1<<24 || pinned.DataLink != TorrentDataHardlink || !pinned.Reusable ||
		pinned.ReuseIssue != "" || sibling.Selected || sibling.Reusable || sibling.DataLink != "" ||
		sibling.ReuseIssue != "its file layout differs from the selected source" {
		t.Fatalf("matched torrents = %+v %+v", sources.Groups[0].Torrents, sources.Groups[1].Torrents)
	}
	client, hash, ok := ParseTorrentSourceOptionValue(TorrentSourceOptionValue("client:with:colons", "ABC"))
	if !ok || client != "client:with:colons" || hash != "abc" {
		t.Fatalf("option value round trip = %q %q %t", client, hash, ok)
	}
}
