// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"bytes"
	"crypto/sha1"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestIncludeSRTPreparesPackageAndReusableTorrent(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "Example.2004")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(root, "Example.mp4")
	want := []string{"Example.en.srt", "Example.mp4", "Example.pt-BR.srt"}
	request := testCollectionRequest(t, api.Request{SourcePath: root, Options: api.UploadOptions{KeepFolder: true}})
	request.Manifest.SourcePath = root
	for _, name := range append(slices.Clone(want), "Other.en.srt", "Example.extra.srt", "release.nfo") {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte(name), 20_000), 0o600); err != nil {
			t.Fatal(err)
		}
		request.Manifest.Entries = append(request.Manifest.Entries, api.SourceManifestEntry{Path: path, Type: api.SourceEntryTypeFile})
	}

	service := newTestService(t, &stubRepo{}, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}))
	defaultMeta, err := service.collectSourceEvidence(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(defaultMeta.PackageInventory.Files, []string{video}) {
		t.Fatalf("default package = %v, want only %q", defaultMeta.PackageInventory.Files, video)
	}

	request.Input.Policy.IncludeSRT = true
	meta, err := service.collectSourceEvidence(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(meta.FileList, []string{video}) {
		t.Fatalf("media analysis inputs = %v, want only %q", meta.FileList, video)
	}
	torrents := torrent.NewService(nil, t.TempDir())
	subject := api.TorrentSubject{
		SourcePath: root,
		FileList:   meta.PackageInventory.Files,
		KeepFolder: true,
	}
	result, err := torrents.Create(t.Context(), subject)
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := metainfo.LoadFromFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := artifact.UnmarshalInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != filepath.Base(root) || len(info.Files) != len(want) {
		t.Fatalf("wrong torrent layout: %q %v", info.Name, info.Files)
	}
	var data []byte
	for index, file := range info.Files {
		if !slices.Equal(file.Path, []string{want[index]}) {
			t.Fatalf("file %d = %v, want %q", index, file.Path, want[index])
		}
		contents, err := os.ReadFile(filepath.Join(root, want[index]))
		if err != nil {
			t.Fatal(err)
		}
		if int64(len(contents)) != file.Length {
			t.Fatalf("file %q has wrong length %d", want[index], file.Length)
		}
		data = append(data, contents...)
	}
	var pieces []byte
	for start := 0; start < len(data); start += int(info.PieceLength) {
		end := min(start+int(info.PieceLength), len(data))
		hash := sha1.Sum(data[start:end]) // BitTorrent v1 piece hashes.
		pieces = append(pieces, hash[:]...)
	}
	if !bytes.Equal(pieces, info.Pieces) {
		t.Fatal("torrent pieces do not match the selected files")
	}
	if meta.SourceSize != int64(len(data)) {
		t.Fatalf("source size = %d, want %d", meta.SourceSize, len(data))
	}

	subject.ClientTorrentPath = result.Path
	subject.ClientTorrentInfoHash = result.InfoHash
	subject.TorrentOverrides.NoHash = new(true)
	reused, err := torrents.Create(t.Context(), subject)
	if err != nil || reused.InfoHash != result.InfoHash {
		t.Fatalf("the same manifest should reuse pieces: %+v, %v", reused, err)
	}
	subject.FileList = defaultMeta.PackageInventory.Files
	if _, err := torrents.Create(t.Context(), subject); err == nil {
		t.Fatal("a different manifest must not reuse pieces with nohash")
	}
}
