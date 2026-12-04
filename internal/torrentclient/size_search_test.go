// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"github.com/autobrr/go-torrent/metainfo"
	mkbrr "github.com/autobrr/mkbrr/torrent"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestSizeSearchFindsRenamedHardlinkedTorrents(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "Example.Release.2026.mkv")
	namedHash, namedData := createTestTorrent(t, dir, filepath.Base(source), 20)
	if err := os.Remove(source + ".torrent"); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "cross-seed", "Example.Release.2026.DD5.1-GRP.mkv")
	if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(source, linked); err != nil {
		t.Skipf("hardlinks unavailable: %v", err)
	}
	pieceExp := uint(22)
	renamedPath := filepath.Join(t.TempDir(), "renamed.torrent")
	if _, err := mkbrr.Create(mkbrr.CreateOptions{
		Path:           linked,
		OutputPath:     renamedPath,
		IsPrivate:      true,
		PieceLengthExp: &pieceExp,
	}); err != nil {
		t.Fatal(err)
	}
	renamed, err := metainfo.LoadFromFile(renamedPath)
	if err != nil {
		t.Fatal(err)
	}
	renamedHash := renamed.HashInfoBytes().String()
	renamedData, err := os.ReadFile(renamedPath)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}

	exports := map[string][]byte{namedHash: namedData, renamedHash: renamedData}
	named := qbittorrent.Torrent{
		Hash:        namedHash,
		Name:        filepath.Base(source),
		ContentPath: source,
		SavePath:    dir,
		TotalSize:   info.Size(),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/torrents/search":
			// The name search never returns a renamed copy.
			_ = json.NewEncoder(w).Encode([]qbittorrent.Torrent{named})
		case "/api/v2/torrents/info":
			_ = json.NewEncoder(w).Encode([]qbittorrent.Torrent{
				named,
				{
					Hash:        renamedHash,
					Name:        filepath.Base(linked),
					ContentPath: linked,
					SavePath:    filepath.Join(dir, strings.Repeat("a", 32), "private-library"),
					TotalSize:   info.Size(),
				},
				{
					Hash:        "dddddddddddddddddddddddddddddddddddddddd",
					Name:        "Unrelated.mkv",
					ContentPath: filepath.Join(filepath.Dir(source), "Unrelated.mkv"),
					TotalSize:   info.Size() + 1,
				},
			})
		case "/api/v2/torrents/properties":
			_ = json.NewEncoder(w).Encode(qbittorrent.TorrentProperties{})
		case "/api/v2/torrents/export":
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write(exports[r.FormValue("hash")])
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	cfg := config.Config{
		MainSettings:   config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")},
		ClientSetup:    config.ClientSetupConfig{DefaultClient: "qui", SearchClients: config.CSVList{"qui"}},
		TorrentClients: map[string]config.TorrentClientConfig{"qui": {Type: "qui", QuiProxyURL: server.URL}},
	}
	result, err := NewServiceWithRegistry(cfg, api.NopLogger{}, trackerPatternRegistry(t)).SearchPathedTorrents(t.Context(), api.ClientSubject{
		SourcePath:         source,
		FileList:           []string{source},
		CompareSourceSizes: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	byHash := make(map[string]api.TorrentSourceSizeEvidence)
	for _, evidence := range result.TorrentSourceSizes {
		byHash[evidence.InfoHash] = evidence
	}
	sameSize, found := byHash[renamedHash]
	if len(byHash) != 2 || !found || sameSize.Status != api.TorrentSourceSizeMatched || sameSize.DataLink != api.TorrentDataHardlink || sameSize.PieceLength != 1<<pieceExp {
		t.Fatalf("renamed hardlinked torrent evidence = %+v", result.TorrentSourceSizes)
	}
	// The rename is reported as the reason this matching torrent is not reusable.
	if want := `file name differs (selected → torrent): "mkv" → "DD5.1-GRP.mkv", the torrent adds "DD5.1-GRP."`; sameSize.ReuseIssue != want {
		t.Fatalf("renamed torrent reuse issue = %q, want %q", sameSize.ReuseIssue, want)
	}
	if byHash[namedHash].PieceLength != 1<<20 || byHash[namedHash].DataLink != api.TorrentDataSamePath || byHash[namedHash].ReuseIssue != "" {
		t.Fatalf("same-named torrent evidence = %+v", byHash[namedHash])
	}
	comparison := api.GroupClientTorrents(result.TorrentSourceSizes, result.TorrentCandidates, "", "", false)
	namedAuthority := comparison.SavePathAuthorities[api.TorrentSourceOptionValue("qui", namedHash)]
	if namedAuthority == "" || namedAuthority != SavePathAuthority(cfg.TorrentClients["qui"], dir) {
		t.Error("the unchanged save location lost its discovery authority")
	}
	if authority := comparison.SavePathAuthorities[api.TorrentSourceOptionValue("qui", renamedHash)]; authority != "" ||
		!strings.Contains(sameSize.SavePath, "[REDACTED]") {
		t.Error("the redacted save location established discovery authority")
	}
	// The renamed file cannot supply this source, so only the named export is reusable.
	if len(result.TorrentCandidates) != 1 || result.TorrentCandidates[0].InfoHash != namedHash {
		t.Fatalf("reuse candidates = %+v", result.TorrentCandidates)
	}
}
