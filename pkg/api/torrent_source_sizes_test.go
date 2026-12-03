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
			Client:   "two",
			InfoHash: "b",
			SavePath: "/data/b",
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
			Client:   "one",
			InfoHash: "A",
			SavePath: "/data/a",
			Status:   TorrentSourceSizeMatched,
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
	want := [][]string{{"A", "b"}, {"d", "c"}, {"e"}, {"u"}}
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
	if !sources.Groups[0].Torrents[0].Selected || sources.Groups[0].Torrents[0].SavePath != "/data/a" || sources.Groups[0].Torrents[1].Selected {
		t.Fatalf("selected torrent = %+v", sources.Groups[0].Torrents)
	}
	client, hash, ok := ParseTorrentSourceOptionValue(TorrentSourceOptionValue("client:with:colons", "ABC"))
	if !ok || client != "client:with:colons" || hash != "abc" {
		t.Fatalf("option value round trip = %q %q %t", client, hash, ok)
	}
}
