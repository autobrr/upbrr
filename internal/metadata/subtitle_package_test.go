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

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/metadata/mediainfo"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	"github.com/autobrr/upbrr/internal/services/db/dbfixture"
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

func TestIncludeSRTSurvivesPreparationRestart(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "Example.Movie.2026.1080p")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(root, "French.mkv")
	subtitle := filepath.Join(root, "French.ro (Full).srt")
	unknownSubtitle := filepath.Join(root, "French.srt")
	for _, file := range []string{video, subtitle, unknownSubtitle, filepath.Join(root, "Other.fr.srt")} {
		if err := os.WriteFile(file, []byte("synthetic file"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "metadata.sqlite")}}
	repo := dbfixture.OpenMigrated(t, cfg.MainSettings.DBPath)
	service := newTestService(t, repo,
		WithConfig(cfg),
		WithMediaInfoExporter(mediainfo.NewService(nil, dvdPrimaryWitnessAnalyzer{})),
		WithSceneDetector(stubSceneDetector{}),
		WithIMDBClient(&stubIMDB{}),
		WithTMDBClient(&stubTMDB{}),
		WithTVDBClient(&stubTVDB{}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	input := api.PrepareInput{
		SourcePath: root,
		Policy:     api.PreparationPolicy{KeepFolder: true, IncludeSRT: true},
		Search:     api.ClientSearchPolicy{Skip: true},
	}
	var generation api.PreparedGeneration
	for _, stage := range []string{"initial", "restart"} {
		collector, err := preparedrelease.NewEvidenceCollector(service)
		if err != nil {
			t.Fatal(err)
		}
		identity, err := externalidentity.NewWithCandidateSource(repo, collector)
		if err != nil {
			t.Fatal(err)
		}
		module, err := preparedrelease.New(repo, identity, collector)
		if err != nil {
			t.Fatal(err)
		}
		result, err := module.Prepare(t.Context(), input)
		if err != nil {
			t.Fatalf("%s preparation: %v", stage, err)
		}
		release := result.Release
		if generation != 0 && release.Generation != generation {
			t.Fatal("restart did not restore the prepared generation")
		}
		generation = release.Generation
		subject, err := module.ResolveUploadSubject(t.Context(), api.UploadSubjectInput{
			Release: api.ReleaseRef{SourcePath: root, Generation: generation},
		})
		if err != nil {
			t.Fatalf("%s upload subject: %v", stage, err)
		}
		if !subject.KeepFolder || !subject.Options.IncludeSRT || !slices.Equal(subject.FileList, []string{video, subtitle, unknownSubtitle}) {
			t.Fatalf("%s package: keep folder = %t, include SRT = %t, files = %v", stage, subject.KeepFolder, subject.Options.IncludeSRT, subject.FileList)
		}
		if !languageutil.ContainsLanguage(subject.SubtitleLanguages, "ro") ||
			!languageutil.ContainsLanguage(subject.LanguageFacts.SubtitleLanguages, "ro") ||
			!languageutil.ContainsLanguage(subject.LanguageFacts.FullSubtitleLanguages, "ro") ||
			len(subject.SubtitleLanguages) != 1 {
			t.Fatalf("%s wrong package subtitle languages: %v and %v", stage, subject.SubtitleLanguages, subject.LanguageFacts.SubtitleLanguages)
		}
		validation := api.NewTrackerValidationSubject(subject, "LST")
		if validation.PackageFacts.Status != api.MetadataEvidenceStatusComplete || validation.PackageFacts.MediaFileCount != 1 ||
			validation.PackageFacts.ExternalSubtitleFileCount != 2 ||
			validation.MediaFileFacts.ExpectedFileCount != 1 {
			t.Fatalf("%s wrong validation inventory: package=%+v video count=%d", stage, validation.PackageFacts, validation.MediaFileFacts.ExpectedFileCount)
		}
		if subject.LanguageFacts.SubtitleStatus != api.MetadataEvidenceStatusPartial {
			t.Fatalf("%s subtitle status with unknown SRT = %q, want partial", stage, subject.LanguageFacts.SubtitleStatus)
		}
		if len(release.Media.TrackSubtitleLanguages) != 0 || slices.ContainsFunc(subject.LanguageFacts.Tracks, func(track api.MediaTrackFacts) bool {
			return track.Kind == api.MediaTrackSubtitle
		}) {
			t.Fatalf("%s external subtitle appeared as an embedded track", stage)
		}
	}
}

func TestIncludeSRTRetainsExplicitSubtitleCoverage(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	video := filepath.Join(root, "Movie.mkv")
	manifest := api.SourceManifest{SourcePath: root}
	for _, name := range []string{"Movie.en (Forced).srt", "Movie.en (Full).srt", "Movie.pt-BR.srt"} {
		manifest.Entries = append(manifest.Entries, api.SourceManifestEntry{Path: filepath.Join(root, name), Type: api.SourceEntryTypeFile})
	}
	selection, err := filesWithSRT(manifest, []string{video}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"English (Forced)", "English (Full)", "Portuguese [pt-BR]"}
	if !slices.Equal(selection.languages, want) || selection.unknownLanguages {
		t.Fatalf("subtitle labels = %v, want %v", selection.languages, want)
	}
}
