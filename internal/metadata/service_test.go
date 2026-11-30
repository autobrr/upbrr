// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/filesystem"
	"github.com/autobrr/upbrr/internal/metadata/mediainfo"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	paths "github.com/autobrr/upbrr/internal/pathing/layout"
	"github.com/autobrr/upbrr/internal/services/bdinfo"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/pkg/api"
)

func testCollectionRequest(t *testing.T, request api.Request) preparationstate.Request {
	t.Helper()
	input, _ := api.MapPreparationRequest(request, api.PreparationIntentPreview)
	layout, _ := sourcelayout.Resolve(context.Background(), request.SourcePath)
	return preparationstate.Request{Input: input, Layout: layout}
}

func TestCollectSourceEvidenceKeepsCanonicalSource(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "example")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	videoPath := filepath.Join(path, "example.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o600); err != nil {
		t.Fatalf("write video failed: %v", err)
	}
	for _, name := range []string{"sample.mkv", "release.nfo", "excluded.rar"} {
		if err := os.WriteFile(filepath.Join(path, name), []byte("excluded"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	repo := &stubRepo{existing: db.FileMetadata{Path: videoPath, InfoHash: "hash"}}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t, repo, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}), WithConfig(cfg))

	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: path,
		Trackers:   []string{"blu", "bhd"},
		Options: api.UploadOptions{
			OnlyID:          true,
			KeepImages:      true,
			InteractionMode: api.InteractionModeUnattended,
		},
		TrackersRemove: []string{"bhd"},
	}))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if meta.SourcePath != path {
		t.Fatalf("unexpected source path: %s", meta.SourcePath)
	}
	if meta.PackageInventory.Status != api.MetadataEvidenceStatusComplete || !slices.Equal(meta.PackageInventory.Files, []string{videoPath}) {
		t.Fatalf("intended torrent inventory = %+v", meta.PackageInventory)
	}
	if len(meta.Paths) != 1 {
		t.Fatalf("unexpected paths length: %d", len(meta.Paths))
	}
	if len(meta.EvidenceTrackers) != 0 {
		t.Fatalf("workflow trackers leaked into preparation evidence: %v", meta.EvidenceTrackers)
	}
	if !meta.Policy.OnlyID || !meta.Policy.KeepImages || meta.Policy.InteractionMode != api.InteractionModeUnattended {
		t.Fatalf("unexpected collection policy: %+v", meta.Policy)
	}
	if len(meta.Paths) != 1 || meta.Paths[0] != path {
		t.Fatalf("unexpected paths: %v", meta.Paths)
	}
	if repo.saved.Path != path {
		t.Fatalf("expected repo save path, got %q", repo.saved.Path)
	}

	_, err = service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{}))
	if !errors.Is(err, internalerrors.ErrInvalidInput) {
		t.Fatalf("expected invalid input error, got: %v", err)
	}
}

func TestCollectSourceEvidenceCarriesExternalFreshness(t *testing.T) {
	t.Parallel()

	sourcePath := filepath.Join(t.TempDir(), "Example.Release.2026.1080p-GRP.mkv")
	if err := os.WriteFile(sourcePath, []byte("video"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	for _, sourceURL := range []string{"", "https://www.blu-ray.com/movies/Example/123/", "https://tracker.example/torrents/blu-ray.com/123"} {
		t.Run(fmt.Sprintf("source URL %q", sourceURL), func(t *testing.T) {
			request := testCollectionRequest(t, api.Request{SourcePath: sourcePath})
			request.Input.ExternalFreshness = api.ExternalFreshnessRefresh
			request.Input.Instructions.Bluray = &api.BluraySelection{Mode: "manual", Release: "https://www.blu-ray.com/movies/Example/123/"}
			request.Input.Instructions.SourceLookup = sourceURL
			if sourceURL == request.Input.Instructions.Bluray.Release {
				request.Input.Instructions.Bluray = nil
			}
			service := newTestService(t, &stubRepo{}, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}))

			meta, err := service.collectSourceEvidence(t.Context(), request)
			if err != nil {
				t.Fatalf("collect source evidence: %v", err)
			}
			if meta.ExternalFreshness != api.ExternalFreshnessRefresh {
				t.Fatalf("external freshness = %q, want refresh", meta.ExternalFreshness)
			}
			if meta.Bluray == nil || meta.Bluray.Mode != "manual" || meta.Bluray.Release != "https://www.blu-ray.com/movies/Example/123/" {
				t.Fatalf("Blu-ray instruction = %#v", meta.Bluray)
			}
		})
	}
}

func TestApplyDVDCapacityUsesMeasuredSourceSize(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		meta preparationstate.State
		want string
	}{
		{
			name: "below DVD5 boundary",
			meta: preparationstate.State{DiscType: "DVD", SourceSize: dvd5CapacityThreshold - 1},
			want: "DVD5",
		},
		{
			name: "at DVD5 boundary",
			meta: preparationstate.State{DiscType: "DVD", SourceSize: dvd5CapacityThreshold},
			want: "DVD5",
		},
		{
			name: "above DVD5 boundary",
			meta: preparationstate.State{DiscType: "DVD", SourceSize: dvd5CapacityThreshold + 1},
			want: "DVD9",
		},
		{
			name: "zero size preserves parsed DVD fact",
			meta: preparationstate.State{DiscType: "DVD", Release: api.ReleaseInfo{Size: "DVD9"}},
			want: "DVD9",
		},
		{
			name: "non-DVD preserves parsed size",
			meta: preparationstate.State{
				DiscType:   "BDMV",
				SourceSize: dvd5CapacityThreshold + 1,
				Release:    api.ReleaseInfo{Size: "BD50"},
			},
			want: "BD50",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			applyDVDCapacity(&test.meta)
			if test.meta.Release.Size != test.want {
				t.Fatalf("release size = %q, want %q", test.meta.Release.Size, test.want)
			}
		})
	}
}

func TestCollectSourceEvidencePublishesMeasuredDVDCapacity(t *testing.T) {
	t.Parallel()

	sourcePath := filepath.Join(t.TempDir(), "Example Release 2026 PAL DVD")
	videoTSPath := filepath.Join(sourcePath, "VIDEO_TS")
	if err := os.MkdirAll(videoTSPath, 0o755); err != nil {
		t.Fatalf("create VIDEO_TS: %v", err)
	}
	if err := os.WriteFile(filepath.Join(videoTSPath, "VTS_01_1.VOB"), []byte("dvd"), 0o600); err != nil {
		t.Fatalf("write DVD content: %v", err)
	}

	repo := &stubRepo{}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")}}
	service := newTestService(t, repo, WithConfig(cfg), WithMediaInfoExporter(stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}))
	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{SourcePath: sourcePath}))
	if err != nil {
		t.Fatalf("collect source evidence: %v", err)
	}
	if meta.DiscType != "DVD" || meta.SourceSize != 3 || meta.Release.Size != "DVD5" {
		t.Fatalf("collected DVD facts = type %q, size %d, capacity %q", meta.DiscType, meta.SourceSize, meta.Release.Size)
	}
	if repo.saved.Size != "DVD5" {
		t.Fatalf("persisted release size = %q, want DVD5", repo.saved.Size)
	}
}

func TestCollectSourceEvidenceRejectsMalformedSeasonEpisodeInstructionsBeforeSourceScan(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	sourcePath := filepath.Join(base, "Example.Release.2026.1080p-GRP")
	if err := os.MkdirAll(sourcePath, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	repo := &stubRepo{}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t, repo, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}), WithConfig(cfg))

	tests := []struct {
		name      string
		overrides api.ReleaseNameOverrides
	}{
		{name: "combined season token", overrides: api.ReleaseNameOverrides{Season: new("S01E05")}},
		{name: "ranged episode token", overrides: api.ReleaseNameOverrides{Episode: new("E01-E03")}},
		{name: "malformed daily date", overrides: api.ReleaseNameOverrides{ManualDate: new("not-a-date")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
				SourcePath:           sourcePath,
				ReleaseNameOverrides: tc.overrides,
			}))
			if !errors.Is(err, internalerrors.ErrInvalidInput) {
				t.Fatalf("expected typed invalid input error, got: %v", err)
			}
		})
	}
}

func TestCollectSourceEvidenceUsesResolvedInstructionsWithoutHistoryLookup(t *testing.T) {
	t.Parallel()
	sourcePath := filepath.Join(t.TempDir(), "Example.Release.2026.1080p-GRP.mkv")
	if err := os.WriteFile(sourcePath, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	incoming := api.ReleaseNameOverrides{Type: new("REMUX"), Season: new("S03")}
	repo := &stubRepo{
		releaseNameOverrides:    api.ReleaseNameOverrides{Episode: new("E04")},
		releaseNameOverridesErr: errors.New("collector must not read correction history"),
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")}}
	service := newTestService(t, repo, WithConfig(cfg))
	meta, err := service.collectSourceEvidence(t.Context(), testCollectionRequest(t, api.Request{
		SourcePath:           sourcePath,
		ReleaseNameOverrides: incoming,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(meta.ReleaseNameOverrides, incoming) {
		t.Fatalf("resolved instructions changed: got %#v, want %#v", meta.ReleaseNameOverrides, incoming)
	}
}
func TestApplySceneDetectionCopiesResultAfterRecoverableNFOFailure(t *testing.T) {
	t.Parallel()

	// Scene detection runs during fact derivation; applySceneDetection is the
	// plumbing that copies the result and surfaces a recoverable NFO side effect.
	logger := &recordingLogger{}
	service := newTestService(t, &stubRepo{},
		WithSceneDetector(staticSceneDetector{
			result: SceneResult{
				IsScene:   true,
				SceneName: "Example.Release.2024.1080p-WEB",
				TMDBID:    42,
				IMDBID:    1234567,
				TVDBID:    333,
			},
			err: newSceneNFOError(errors.New("scene: write nfo: permission denied")),
		}),
		WithLogger(logger),
	)

	meta, err := service.applySceneDetection(context.Background(), preparationstate.State{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !meta.Scene || meta.SceneName != "Example.Release.2024.1080p-WEB" {
		t.Fatalf("expected scene result copied, got scene=%t name=%q", meta.Scene, meta.SceneName)
	}
	if meta.SceneTMDBID != 42 || meta.SceneIMDB != 1234567 || meta.SceneTVDBID != 333 {
		t.Fatalf("expected scene ids copied, got tmdb=%d imdb=%d tvdb=%d", meta.SceneTMDBID, meta.SceneIMDB, meta.SceneTVDBID)
	}
	if len(logger.warnings) != 1 || !strings.Contains(logger.warnings[0], "scene nfo side effect failed") {
		t.Fatalf("expected visible NFO warning, got %#v", logger.warnings)
	}
}

func TestApplySceneDetectionBackfillsIMDbID(t *testing.T) {
	t.Parallel()

	service := newTestService(t, &stubRepo{},
		WithSceneDetector(staticSceneDetector{result: SceneResult{IsScene: true, IMDBID: 132245}}),
	)
	// No externally resolved ID: scene evidence backfills canonical identity.
	meta, err := service.applySceneDetection(context.Background(), preparationstate.State{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Identity.IMDBID != 132245 {
		t.Fatalf("expected scene imdb backfilled, got %d", meta.Identity.IMDBID)
	}
	// An already-resolved id is not overwritten.
	meta, err = service.applySceneDetection(context.Background(), preparationstate.State{Identity: api.ExternalIdentity{IMDBID: 999}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Identity.IMDBID != 999 {
		t.Fatalf("expected resolved imdb preserved, got %d", meta.Identity.IMDBID)
	}

	clearIMDB := 0
	meta, err = service.applySceneDetection(context.Background(), preparationstate.State{
		ExternalIDOverrides: api.ExternalIDOverrides{
			IMDBID: &clearIMDB,
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Identity.IMDBID != 0 || meta.SceneIMDB != 132245 {
		t.Fatalf("explicit IMDb clear allowed canonical backfill: identity=%d scene=%d", meta.Identity.IMDBID, meta.SceneIMDB)
	}

	tmdbID := 42
	meta, err = service.applySceneDetection(context.Background(), preparationstate.State{
		Identity: api.ExternalIdentity{
			TMDBID: tmdbID,
		},
		ExternalIDOverrides: api.ExternalIDOverrides{
			TMDBID: &tmdbID,
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Identity.IMDBID != 0 || meta.SceneIMDB != 132245 {
		t.Fatalf("positive TMDB anchor allowed canonical backfill: identity=%d scene=%d", meta.Identity.IMDBID, meta.SceneIMDB)
	}

	meta, err = service.applySceneDetection(context.Background(), preparationstate.State{
		Identity: api.ExternalIdentity{
			TMDBID: tmdbID,
			Provenance: api.IdentityProvenanceSet{
				TMDB: api.IdentityProvenanceExplicit,
			},
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Identity.IMDBID != 0 || meta.SceneIMDB != 132245 {
		t.Fatalf("stored TMDB anchor allowed canonical backfill: identity=%d scene=%d", meta.Identity.IMDBID, meta.SceneIMDB)
	}
}

func TestApplySceneDetectionPropagatesCancellation(t *testing.T) {
	t.Parallel()

	// Context cancellation must abort the pipeline, not be swallowed as a soft
	// srrdb failure that continues into tracker rules.
	service := newTestService(t, &stubRepo{},
		WithSceneDetector(staticSceneDetector{err: context.Canceled}),
	)
	if _, err := service.applySceneDetection(context.Background(), preparationstate.State{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation propagated, got %v", err)
	}
}

func TestPrepareCLIKeepFolderPreservesSingleFileDirectory(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "Example.Movie.2026.1080p.WEB-DL-GRP")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	videoPath := filepath.Join(path, "Example.Movie.2026.1080p.WEB-DL-GRP.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o600); err != nil {
		t.Fatalf("write video failed: %v", err)
	}

	repo := &stubRepo{}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t, repo, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}), WithConfig(cfg))

	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: path,
		Options:    api.UploadOptions{KeepFolder: true},
	}))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if meta.SourcePath != path {
		t.Fatalf("expected folder source path, got %q", meta.SourcePath)
	}
	if meta.VideoPath != videoPath {
		t.Fatalf("expected selected video path %q, got %q", videoPath, meta.VideoPath)
	}
	if repo.saved.Path != path {
		t.Fatalf("expected repo save path to remain folder, got %q", repo.saved.Path)
	}
}

func TestPrepareCLITVPackPreservesDirectory(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "Example.Show.S01.1080p.WEB-DL-GRP")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir failed: %v", err)
	}
	episode1 := filepath.Join(path, "Example.Show.S01E01.mkv")
	episode2 := filepath.Join(path, "Example.Show.S01E02.mkv")
	if err := os.WriteFile(episode1, []byte("episode 1"), 0o600); err != nil {
		t.Fatalf("write first episode failed: %v", err)
	}
	if err := os.WriteFile(episode2, []byte("episode 2 larger"), 0o600); err != nil {
		t.Fatalf("write second episode failed: %v", err)
	}

	repo := &stubRepo{}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t, repo, WithMediaInfoExporter(&stubMediaInfo{}), WithSceneDetector(stubSceneDetector{}), WithConfig(cfg))

	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: path,
	}))
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if meta.SourcePath != path {
		t.Fatalf("expected folder source path, got %q", meta.SourcePath)
	}
	if !meta.TVPack {
		t.Fatalf("expected TV pack metadata")
	}
	if len(meta.FileList) != 2 {
		t.Fatalf("expected both episode files, got %#v", meta.FileList)
	}
	if repo.saved.Path != path {
		t.Fatalf("expected repo save path to remain folder, got %q", repo.saved.Path)
	}
}

func TestCollectTVPackSelectsFirstEpisodeForMediaInfoAndScreenshots(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		season string
		files  []string
		want   string
	}{
		{"unpadded episodes", "S01", []string{"Example.Show.S01E10.mkv", "Example.Show.S01E2.mkv"}, "Example.Show.S01E2.mkv"},
		{"different prefixes", "S01", []string{"A.Show.S01E02.mkv", "Z.Show.S01E01.mkv"}, "Z.Show.S01E01.mkv"},
		{"unrecognized episodes", "S01", []string{"A.mkv", "Z.mkv"}, "A.mkv"},
		{"ignore specials in season pack", "S01", []string{"Example.Show.S00E01.mkv", "Example.Show.S01E01.mkv"}, "Example.Show.S01E01.mkv"},
		{"match pack season", "S02", []string{"Example.Show.S01E01.mkv", "Example.Show.S02E02.mkv"}, "Example.Show.S02E02.mkv"},
		{"specials pack", "S00", []string{"Example.Show.S00E10.mkv", "Example.Show.S00E2.mkv"}, "Example.Show.S00E2.mkv"},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			source := filepath.Join(base, "Example.Show."+test.season+".1080p.WEB-DL-GRP")
			if err := os.Mkdir(source, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, name := range test.files {
				if err := os.WriteFile(filepath.Join(source, name), []byte("video"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			mediaInfo := &recordingMediaInfo{}
			service := newTestService(t, &stubRepo{}, WithMediaInfoExporter(mediaInfo), WithSceneDetector(stubSceneDetector{}),
				WithConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}))
			meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{SourcePath: source}))
			if err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(source, test.want)
			if !meta.TVPack || meta.VideoPath != want || mediaInfo.requests[0].VideoPath != want || len(mediaInfo.requests) != 1 {
				t.Fatalf(
					"expected pack media/screenshot source %q, got pack=%t video=%q mediainfo=%q",
					want,
					meta.TVPack,
					meta.VideoPath,
					mediaInfo.request.VideoPath,
				)
			}
		})
	}
}

func TestResolveServiceDarkroom(t *testing.T) {
	t.Parallel()

	service, longName, filename := resolveService(preparationstate.State{
		SourcePath: `/releases/Example.Movie.2025.DARKROOM.WEB-DL.mkv`,
	})
	if service != "DARKROOM" {
		t.Fatalf("expected DARKROOM service, got %q", service)
	}
	if longName != "DARKROOM" {
		t.Fatalf("expected DARKROOM long name, got %q", longName)
	}
	if filename == "" {
		t.Fatalf("expected filename to be preserved")
	}
}

func TestResolveServiceMGMPlus(t *testing.T) {
	t.Parallel()

	service, longName, filename := resolveService(preparationstate.State{
		SourcePath: `D:\TV\Example.Spy.Show.S01.2160p.MGMP.WEB-DL.DDP5.1.H.265-GRP`,
	})
	if service != "MGMP" {
		t.Fatalf("expected MGMP service, got %q", service)
	}
	if longName != "MGM Plus" {
		t.Fatalf("expected MGM Plus long name, got %q", longName)
	}
	if filename == "" {
		t.Fatalf("expected filename to be preserved")
	}
}

func TestResolveServiceIgnoresTitleServiceTokens(t *testing.T) {
	t.Parallel()

	service, longName, filename := resolveService(preparationstate.State{
		SourcePath: `/releases/Example.Show.S01E01.Netflix.and.Chill.1080p.WEB-DL.DDP5.1.H.264-GRP.mkv`,
	})
	if service != "" {
		t.Fatalf("expected no service from episode title, got %q", service)
	}
	if longName != "" {
		t.Fatalf("expected no long name from episode title, got %q", longName)
	}
	if filename == "" {
		t.Fatalf("expected filename to be preserved")
	}
}

func TestResolveServiceUsesAliasAdjacentToWebSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		sourcePath string
	}{
		{
			name:       "web dl with separator",
			sourcePath: `/releases/Netflix.Documentary.2026.1080p.AMZN.WEB-DL.DDP5.1.H.264-GRP.mkv`,
		},
		{
			name:       "split web dl",
			sourcePath: `/releases/Netflix.Documentary.2026.1080p.AMZN WEB DL DDP5.1 H.264-GRP.mkv`,
		},
		{
			name:       "split web rip",
			sourcePath: `/releases/Netflix.Documentary.2026.1080p.AMZN WEB RIP DDP5.1 H.264-GRP.mkv`,
		},
		{
			name:       "compact webrip",
			sourcePath: `/releases/Netflix.Documentary.2026.1080p.AMZN.WEBRip.DDP5.1.H.264-GRP.mkv`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertResolvedService(t, tt.sourcePath, "AMZN", "Amazon Prime")
		})
	}
}

func TestResolveServicePrefersLongestAdjacentAlias(t *testing.T) {
	t.Parallel()

	assertResolvedService(t, `/releases/Example.Movie.2026.1080p.Apple.TV+.WEB-DL.DDP5.1.H.264-GRP.mkv`, "ATVP", "Apple TV+")
}

func TestResolveServiceFandangoAtHome(t *testing.T) {
	t.Parallel()

	for _, sourcePath := range []string{
		`/releases/Example.Movie.2026.1080p.FNDG.WEB-DL.DDP5.1.H.264-GRP.mkv`,
		`/releases/Example.Movie.2026.1080p.VUDU.WEB-DL.DDP5.1.H.264-GRP.mkv`,
	} {
		assertResolvedService(t, sourcePath, "FNDG", "Fandango at Home")
	}
}

func assertResolvedService(t *testing.T, sourcePath, wantService, wantLongName string) {
	t.Helper()

	service, longName, filename := resolveService(preparationstate.State{
		SourcePath: sourcePath,
	})
	if service != wantService {
		t.Fatalf("expected %s service, got %q", wantService, service)
	}
	if longName != wantLongName {
		t.Fatalf("expected %s long name, got %q", wantLongName, longName)
	}
	if filename == "" {
		t.Fatalf("expected filename to be preserved")
	}
}

func TestResolveServiceValue(t *testing.T) {
	t.Parallel()

	service, longName := resolveServiceValue("ITUNES")
	if service != "iT" {
		t.Fatalf("expected iT service, got %q", service)
	}
	if longName == "" {
		t.Fatalf("expected service long name")
	}

	service, _ = resolveServiceValue("AMAZON")
	if service != "AMZN" {
		t.Fatalf("expected AMZN service, got %q", service)
	}

	service, _ = resolveServiceValue("MGM+")
	if service != "MGMP" {
		t.Fatalf("expected MGMP service, got %q", service)
	}

	for _, alias := range []string{"FNDG", "VUDU", "Vudu", "Fandango", "Fandango at Home"} {
		service, longName := resolveServiceValue(alias)
		if service != "FNDG" {
			t.Fatalf("expected FNDG service for %q, got %q", alias, service)
		}
		if longName != "Fandango at Home" {
			t.Fatalf("expected Fandango at Home long name for %q, got %q", alias, longName)
		}
	}
}

func TestApplySceneDetectionAppliesServiceFromNFO(t *testing.T) {
	t.Parallel()

	service := newTestService(t, &stubRepo{},
		WithSceneDetector(staticSceneDetector{result: SceneResult{
			IsScene:         true,
			Service:         "iT",
			ServiceLongName: "iTunes",
		}}),
	)

	meta, err := service.applySceneDetection(context.Background(), preparationstate.State{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if meta.Service != "iT" {
		t.Fatalf("expected iT service from scene nfo, got %q", meta.Service)
	}
	if meta.ServiceLongName != "iTunes" {
		t.Fatalf("expected iTunes long name from scene nfo, got %q", meta.ServiceLongName)
	}
}

func TestPrepareBDMVMultiPlaylistUsesFullScanAndDerivesSummaries(t *testing.T) {
	base := t.TempDir()
	sourcePath := filepath.Join(base, "disc")
	bdmvPath := filepath.Join(sourcePath, "BDMV")
	if err := os.MkdirAll(filepath.Join(bdmvPath, "PLAYLIST"), 0o755); err != nil {
		t.Fatalf("mkdir playlist failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bdmvPath, "STREAM"), 0o755); err != nil {
		t.Fatalf("mkdir stream failed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(bdmvPath, "index.bdmv"), []byte("synthetic disc marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	repo := &stubRepo{
		playlistSelection: db.PlaylistSelection{
			SelectedPlaylists: []string{"00002.MPLS", "00001.MPLS"},
		},
		playlistSelectionPath: filepath.ToSlash(filepath.Clean(sourcePath)),
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	mediaInfo := &recordingMediaInfo{}
	service := newTestService(t,
		repo,
		WithMediaInfoExporter(mediaInfo),
		WithSceneDetector(stubSceneDetector{}),
		WithConfig(cfg),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
	)

	originalDiscover := discoverBDMVPlaylists
	originalParse := parseBDMVPlaylist
	originalFullScan := executeFullBDInfoScan
	originalPlaylistScan := executePlaylistBDInfo
	originalParseOutput := parseBDInfoOutput
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
		parseBDMVPlaylist = originalParse
		executeFullBDInfoScan = originalFullScan
		executePlaylistBDInfo = originalPlaylistScan
		parseBDInfoOutput = originalParseOutput
	})

	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
			{File: "00002.MPLS", Duration: 6000},
		}, nil
	}
	parseBDMVPlaylist = func(mplsPath string) (float64, []filesystem.PlaylistItem, error) {
		switch filepath.Base(strings.ToUpper(mplsPath)) {
		case "00001.MPLS":
			return 5400, []filesystem.PlaylistItem{
				{File: "00001.m2ts", Size: 100},
				{File: "00002.m2ts", Size: 150},
			}, nil
		case "00002.MPLS":
			return 6000, []filesystem.PlaylistItem{
				{File: "00002.m2ts", Size: 150},
				{File: "00003.m2ts", Size: 200},
			}, nil
		default:
			return 0, nil, errors.New("unexpected playlist")
		}
	}

	fullReport := strings.Join([]string{
		"header",
		"********************",
		"PLAYLIST: 00002.MPLS",
		"********************",
		"[code]",
		"table two",
		"[/code]",
		"[code]",
		"DISC INFO:",
		"extended summary two",
		"FILES:",
		"-------------",
		"00003.m2ts        01:40:00     2,000,000,000",
		"CHAPTERS:",
		"QUICK SUMMARY:",
		"Playlist: 00002.MPLS",
		"Disc Label: DISC-TWO",
		"Length: 01:40:00.000",
		"********************",
		"FILES:",
		"[/code]",
		"********************",
		"PLAYLIST: 00001.MPLS",
		"********************",
		"[code]",
		"table one",
		"[/code]",
		"[code]",
		"DISC INFO:",
		"extended summary one",
		"FILES:",
		"-------------",
		"00001.m2ts        01:30:00     1,000,000,000",
		"CHAPTERS:",
		"QUICK SUMMARY:",
		"Playlist: 00001.MPLS",
		"Disc Label: DISC-ONE",
		"Length: 01:30:00.000",
		"********************",
		"FILES:",
		"[/code]",
	}, "\n")

	fullScans := 0
	playlistScans := 0
	executeFullBDInfoScan = func(_ *bdinfo.Service, _ context.Context, _ string, outputDir string, selected ...string) (bdinfo.ScanResult, error) {
		if strings.Join(selected, ",") != "00001.MPLS,00002.MPLS" {
			t.Fatalf("scan validation lost selected playlists: %v", selected)
		}
		fullScans++
		return bdinfo.ScanResult{
			ReportPath: filepath.Join(outputDir, "BD_FULL.txt"),
			ReportText: fullReport,
		}, nil
	}
	executePlaylistBDInfo = func(_ *bdinfo.Service, _ context.Context, _ string, _ string, _ string, _ bool) (string, error) {
		playlistScans++
		return "", errors.New("unexpected playlist scan")
	}
	parseBDInfoOutput = func(_ *bdinfo.Service, _ context.Context, filePath string) (map[string]any, error) {
		payload, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read BDInfo output fixture: %w", err)
		}
		return map[string]any{"summary": string(payload)}, nil
	}

	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: sourcePath,
	}))
	if err != nil {
		t.Fatalf("prepare failed: %v", err)
	}

	if fullScans != 1 {
		t.Fatalf("expected 1 full scan, got %d", fullScans)
	}
	if playlistScans != 0 {
		t.Fatalf("expected 0 playlist scans, got %d", playlistScans)
	}
	wantMainFile := filepath.Join(bdmvPath, "STREAM", "00003.m2ts")
	if got, want := meta.VideoPath, wantMainFile; got != want {
		t.Fatalf("expected main file %q, got %q", want, got)
	}
	if mediaInfo.request.VideoPath != wantMainFile {
		t.Fatalf("expected mediainfo target %q, got %q", wantMainFile, mediaInfo.request.VideoPath)
	}
	wantFiles := []string{
		filepath.Join(bdmvPath, "STREAM", "00001.m2ts"),
		filepath.Join(bdmvPath, "STREAM", "00002.m2ts"),
		filepath.Join(bdmvPath, "STREAM", "00003.m2ts"),
	}
	if !reflect.DeepEqual(sortedStrings(meta.FileList), sortedStrings(wantFiles)) {
		t.Fatalf("unexpected file list: %#v", meta.FileList)
	}
	if len(meta.SelectedBDMVPlaylists) != 2 || meta.SelectedBDMVPlaylists[0].File != "00001.MPLS" || meta.SelectedBDMVPlaylists[1].File != "00002.MPLS" {
		t.Fatalf("unexpected selected playlists: %#v", meta.SelectedBDMVPlaylists)
	}

	tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		t.Fatalf("tmp root: %v", err)
	}
	tmpDir := firstDiscTempDir(t, tmpRoot, sourcePath)

	assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00002.MPLS"), "Playlist: 00002.MPLS")
	assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00001.MPLS"), "Playlist: 00001.MPLS")
	assertFileContains(t, paths.BDMVExtSummaryPath(tmpDir, "00002.MPLS"), "extended summary two")
	assertFileContains(t, paths.BDMVExtSummaryPath(tmpDir, "00001.MPLS"), "extended summary one")
	assertFileContains(t, filepath.Join(tmpDir, "BD_FULL.txt"), "PLAYLIST: 00002.MPLS")
}

func TestResolveBDMVPlaylistSelectionRejectsUnknownDirectPlaylist(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
	})

	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
		}, nil
	}

	_, err := (&Service{}).resolveBDMVPlaylistSelection(context.Background(), preparationstate.Request{
		Input: api.PrepareInput{Instructions: api.ReleaseFactInstructions{Playlist: api.PlaylistInstruction{
			Set:      true,
			Selected: []string{"00001.MPLS", "00002.MPLS"},
		}}},
		Layout: sourcelayout.Layout{
			SourcePath: "Disc",
			DiscType:   "BDMV",
			Discs: []sourcelayout.DiscResource{{
				ID:   "disc-test",
				Name: "Disc 1",
				Type: "BDMV",
				Root: filepath.Join("Disc", "BDMV"),
			}},
		},
	})
	var invalid *api.InvalidPlaylistSelectionError
	if !errors.As(err, &invalid) || invalid.Playlist != "00002.MPLS" {
		t.Fatalf("expected typed missing playlist error for 00002.MPLS, got %v", err)
	}
}

func TestResolveBDMVPlaylistSelectionRequiredIncludesCandidates(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
	})

	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{{
			File:     "00001.MPLS",
			Duration: 5400,
			Items:    []filesystem.PlaylistItem{{File: "00001.m2ts", Size: 100}},
			Score:    75,
		}}, nil
	}

	_, err := (&Service{repo: &fakeRepo{}}).resolveBDMVPlaylistSelection(context.Background(), preparationstate.Request{
		Layout: sourcelayout.Layout{
			SourcePath: "Disc",
			DiscType:   "BDMV",
			Discs: []sourcelayout.DiscResource{{
				ID:   "disc-test",
				Name: "Disc 1",
				Type: "BDMV",
				Root: filepath.Join("Disc", "BDMV"),
			}},
		},
	})
	var required *api.PlaylistSelectionRequiredError
	if !errors.As(err, &required) || len(required.Candidates) != 1 || required.Candidates[0].File != "00001.MPLS" ||
		required.Candidates[0].Duration != 5400 || len(required.Candidates[0].Items) != 1 {
		t.Fatalf("playlist selection error candidates = %#v", required)
	}
}

func TestResolveBDMVPlaylistSelectionRejectsDiscWithoutPlaylists(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() { discoverBDMVPlaylists = originalDiscover })
	discoverBDMVPlaylists = func(context.Context, string) ([]filesystem.PlaylistInfo, error) { return nil, nil }

	_, err := (&Service{repo: &fakeRepo{}}).resolveBDMVPlaylistSelection(context.Background(), preparationstate.Request{
		Layout: sourcelayout.Layout{
			SourcePath: "Collection",
			DiscType:   "BDMV",
			Discs: []sourcelayout.DiscResource{{
				ID:   "disc-test",
				Name: "Disc 1",
				Type: "BDMV",
				Root: filepath.Join("Collection", "Disc 1", "BDMV"),
			}},
		},
	})
	if !errors.Is(err, internalerrors.ErrInvalidInput) {
		t.Fatalf("expected invalid input, got %v", err)
	}
	if required, ok := errors.AsType[*api.PlaylistSelectionRequiredError](err); ok {
		t.Fatalf("empty disc produced unsatisfiable selection action: %#v", required)
	}
}

func TestPersistDiscDVDMediaInfoKeepsSingleDiscSourceIdentity(t *testing.T) {
	t.Parallel()

	repo := &stubRepo{}
	sourcePath := filepath.Join("Collection", "Example.Release.2026")
	err := (&Service{repo: repo}).persistDiscDVDMediaInfo(
		context.Background(),
		preparationstate.State{SourcePath: sourcePath},
		preparationstate.DiscResource{Root: filepath.Join(sourcePath, "VIDEO_TS")},
		true,
	)
	if err != nil {
		t.Fatalf("persist DVD MediaInfo: %v", err)
	}
	if repo.savedDVD.SourcePath != sourcePath {
		t.Fatalf("saved source path = %q, want %q", repo.savedDVD.SourcePath, sourcePath)
	}
}

func TestResolveBDMVPlaylistSelectionKeepsDuplicateBasenamesDiscScoped(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() { discoverBDMVPlaylists = originalDiscover })
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{{
			File:     "00001.MPLS",
			Duration: 5400,
			Score:    100,
		}}, nil
	}

	repo := &stubRepo{}
	request := preparationstate.Request{
		Input: api.PrepareInput{Instructions: api.ReleaseFactInstructions{Playlist: api.PlaylistInstruction{
			Set:      true,
			Selected: []string{"disc-a:00001.MPLS", "disc-b:00001.MPLS"},
		}}},
		Layout: sourcelayout.Layout{
			SourcePath: "Collection",
			DiscType:   "BDMV",
			Discs: []sourcelayout.DiscResource{
				{
					ID:   "disc-a",
					Name: "Disc 1",
					Type: "BDMV",
					Root: filepath.Join("Collection", "Disc 1", "BDMV"),
				},
				{
					ID:   "disc-b",
					Name: "Disc 2",
					Type: "BDMV",
					Root: filepath.Join("Collection", "Disc 2", "BDMV"),
				},
			},
		},
		SourceFingerprint: "inventory-fingerprint",
	}
	selected, err := (&Service{repo: repo}).resolveBDMVPlaylistSelection(context.Background(), request)
	if err != nil {
		t.Fatalf("resolve selection: %v", err)
	}
	want := []string{"disc-a:00001.MPLS", "disc-b:00001.MPLS"}
	got := []string{selected[0].ID, selected[1].ID}
	if !slices.Equal(got, want) || !slices.Equal(repo.playlistSelection.SelectedPlaylists, want) ||
		repo.playlistSelection.SourceFingerprint != request.SourceFingerprint {
		t.Fatalf("resolved=%#v stored=%#v", selected, repo.playlistSelection)
	}
}

func TestCollectDiscEvidenceNamespacesDuplicatePlaylists(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	originalParse := parseBDMVPlaylist
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
		parseBDMVPlaylist = originalParse
	})

	base := t.TempDir()
	sourcePath := filepath.Join(base, "Example.Release.2026.COMPLETE.BLURAY-GRP")
	for _, name := range []string{"Disc 1", "Disc 2"} {
		if err := os.MkdirAll(filepath.Join(sourcePath, name, "BDMV", "PLAYLIST"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(sourcePath, name, "BDMV", "STREAM"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sourcePath, name, "BDMV", "STREAM", "00001.m2ts"), []byte("synthetic media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	layout, err := sourcelayout.Resolve(context.Background(), sourcePath)
	if err != nil {
		t.Fatalf("resolve layout: %v", err)
	}
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{
File: "00001.MPLS",
 Duration: 5400,
 Score: 100,
},
			{
File: "00002.MPLS",
 Duration: 5300,
 Score: 90,
},
		}, nil
	}
	parseBDMVPlaylist = func(_ string) (float64, []filesystem.PlaylistItem, error) {
		return 5400, []filesystem.PlaylistItem{{File: "00001.m2ts", Size: 100}}, nil
	}

	dbPath := filepath.Join(base, "upbrr.db")
	tmpRoot, err := db.Subdir(dbPath, "tmp")
	if err != nil {
		t.Fatal(err)
	}
	releaseDir, _, err := paths.ReleaseTempDirFor(tmpRoot, sourcePath, api.ReleaseInfo{})
	if err != nil {
		t.Fatal(err)
	}
	for index, disc := range layout.Discs {
		discDir, err := paths.DiscTempDir(releaseDir, disc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(discDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeBDMVSummaryFixture(t, discDir, "00001.MPLS", fmt.Sprintf("extended summary %d", index+1))
		writeBDMVSummaryFixture(t, discDir, "00002.MPLS", fmt.Sprintf("second extended summary %d", index+1))
	}

	selected := make([]string, 0, len(layout.Discs))
	for _, disc := range layout.Discs {
		selected = append(selected, disc.ID+":00001.MPLS", disc.ID+":00002.MPLS")
	}
	service := newTestService(t,
		&stubRepo{},
		WithConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: dbPath}}),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
		WithMediaInfoExporter(mediainfo.NewService(nil, &packAnalyzer{})),
	)
	meta := preparationstate.State{
		SourcePath: sourcePath,
		Paths:      []string{sourcePath},
		DiscType:   "BDMV",
	}
		var updates []api.PreparationProgressUpdate
	ctx := api.WithPreparationProgressReporter(t.Context(), func(update api.PreparationProgressUpdate) {
		updates = append(updates, update)
	})
	err = service.collectDiscEvidence(ctx, preparationstate.Request{
		Input: api.PrepareInput{SourcePath: sourcePath, Instructions: api.ReleaseFactInstructions{Playlist: api.PlaylistInstruction{
			Set: true, Selected: selected,
		}}},
		Layout:            layout,
		SourceFingerprint: "inventory-fingerprint",
	}, &meta)
	if err != nil {
		t.Fatalf("collect disc evidence: %v", err)
	}
	if len(meta.Discs) != 2 || len(meta.SelectedBDMVPlaylists) != 4 || len(meta.FileList) != 2 {
		t.Fatalf("disc evidence = discs:%d playlists:%d files:%d", len(meta.Discs), len(meta.SelectedBDMVPlaylists), len(meta.FileList))
	}
	if len(updates) != 4 {
		t.Fatalf("expected start and completion for both cached discs, got %#v", updates)
	}
	for i, update := range updates {
		disc := i / 2
		if update.Phase != api.PreparationPhaseBDInfo || update.Status != api.PreparationProgressRunning ||
			update.Substep != fmt.Sprintf("Disc %d of 2 (2 selected playlists)", disc+1) ||
			update.CompletedItems != disc+i%2 || update.TotalItems != 2 || strings.Contains(update.Detail(), sourcePath) {
			t.Fatalf("wrong disc progress for update %d: %+v", i, update)
		}
		if i%2 == 1 && !strings.Contains(update.Message, "from cache") {
			t.Fatalf("cached evidence reported as scanning: %+v", update)
		}
	}
	firstPath := meta.Discs[0].Reports[0].SummaryPath
	secondPath := meta.Discs[1].Reports[0].SummaryPath
	if firstPath == secondPath || !strings.Contains(firstPath, meta.Discs[0].ID) || !strings.Contains(secondPath, meta.Discs[1].ID) {
		t.Fatalf("report paths are not disc-scoped: %q %q", firstPath, secondPath)
	}
	if meta.Discs[0].Reports[0].Playlist.ID == meta.Discs[1].Reports[0].Playlist.ID {
		t.Fatal("duplicate playlist basenames shared an ID")
	}
	if meta.MediaInfoJSONPath != filepath.Join(releaseDir, "MediaInfo.json") ||
		meta.Discs[0].MediaInfoJSONPath == meta.Discs[1].MediaInfoJSONPath || !pathutil.IsWithinRoot(releaseDir, meta.Discs[1].MediaInfoJSONPath) {
		t.Fatalf("primary/secondary report ownership changed: primary=%s discs=%+v", meta.MediaInfoJSONPath, meta.Discs)
	}
}

func TestResolveBDMVPlaylistSelectionRejectsIncompleteMultiDiscAtomically(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() { discoverBDMVPlaylists = originalDiscover })
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{{File: "00001.MPLS", Duration: 5400}}, nil
	}

	repo := &stubRepo{}
	_, err := (&Service{repo: repo}).resolveBDMVPlaylistSelection(context.Background(), preparationstate.Request{
		Input: api.PrepareInput{Instructions: api.ReleaseFactInstructions{Playlist: api.PlaylistInstruction{
			Set:      true,
			Selected: []string{"disc-a:00001.MPLS"},
		}}},
		Layout: sourcelayout.Layout{
			SourcePath: "Collection",
			DiscType:   "BDMV",
			Discs: []sourcelayout.DiscResource{
				{
					ID:   "disc-a",
					Name: "Disc 1",
					Type: "BDMV",
					Root: filepath.Join("Collection", "Disc 1", "BDMV"),
				},
				{
					ID:   "disc-b",
					Name: "Disc 2",
					Type: "BDMV",
					Root: filepath.Join("Collection", "Disc 2", "BDMV"),
				},
			},
		},
		SourceFingerprint: "inventory-fingerprint",
	})
	var invalid *api.InvalidPlaylistSelectionError
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Error(), "every disc") {
		t.Fatalf("selection error = %v", err)
	}
	if repo.playlistSelectionSaveCalls != 0 {
		t.Fatalf("partial selection was saved %d time(s)", repo.playlistSelectionSaveCalls)
	}
}

func TestResolveBDMVPlaylistSelectionRejectsStaleAndMultiDiscLegacyState(t *testing.T) {
	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() { discoverBDMVPlaylists = originalDiscover })
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{{File: "00001.MPLS", Duration: 5400}}, nil
	}

	for _, storedFingerprint := range []string{"old-inventory", ""} {
		t.Run("fingerprint="+storedFingerprint, func(t *testing.T) {
			repo := &stubRepo{playlistSelection: db.PlaylistSelection{
				SourceFingerprint: storedFingerprint,
				SelectedPlaylists: []string{"disc-a:00001.MPLS", "disc-b:00001.MPLS"},
			}}
			_, err := (&Service{repo: repo}).resolveBDMVPlaylistSelection(context.Background(), preparationstate.Request{
				Layout: sourcelayout.Layout{
					SourcePath: "Collection",
					DiscType:   "BDMV",
					Discs: []sourcelayout.DiscResource{
						{
							ID:   "disc-a",
							Name: "Disc 1",
							Type: "BDMV",
							Root: filepath.Join("Collection", "Disc 1", "BDMV"),
						},
						{
							ID:   "disc-b",
							Name: "Disc 2",
							Type: "BDMV",
							Root: filepath.Join("Collection", "Disc 2", "BDMV"),
						},
					},
				},
				SourceFingerprint: "current-inventory",
			})
			if _, ok := errors.AsType[*api.PlaylistSelectionRequiredError](err); !ok {
				t.Fatalf("selection error = %v", err)
			}
		})
	}
}

func TestDiscoverBDMVSummaryCache(t *testing.T) {
	tmpDir := t.TempDir()
	writeBDMVSummaryFixture(t, tmpDir, "00002.MPLS", "extended summary two")
	writeBDMVSummaryFixture(t, tmpDir, "00001.MPLS", "extended summary one")

	cache, err := discoverBDMVSummaryCache(tmpDir)
	if err != nil {
		t.Fatalf("discover cache: %v", err)
	}
	if len(cache.Entries) != 2 {
		t.Fatalf("expected 2 cache entries, got %d", len(cache.Entries))
	}
	if got := cache.Entries["00002.MPLS"].ExtPath; got != paths.BDMVExtSummaryPath(tmpDir, "00002.MPLS") {
		t.Fatalf("expected playlist ext path, got %q", got)
	}
	if got := strings.TrimSpace(cache.Entries["00001.MPLS"].ExtSummary); got != "extended summary one" {
		t.Fatalf("unexpected ext summary: %q", got)
	}
}

func TestDiscoverBDMVSummaryCacheSidecarConfinement(t *testing.T) {
	for _, kind := range []string{"regular", "missing", "directory", "relative-in-root", "relative-outside", "absolute-in-root", "absolute-outside"} {
		t.Run(kind, func(t *testing.T) {
			base := t.TempDir()
			tmpDir := filepath.Join(base, "cache")
			if err := os.Mkdir(tmpDir, 0o700); err != nil {
				t.Fatal(err)
			}
			writeBDMVSummaryFixture(t, tmpDir, "00001.MPLS", "original")
			for _, filename := range []string{paths.BDMVExtSummaryFilename("00001.MPLS"), paths.BDMVFullSummaryFilename("00001.MPLS")} {
				sidecar := filepath.Join(tmpDir, filename)
				if err := os.Remove(sidecar); err != nil {
					t.Fatal(err)
				}
				switch kind {
				case "missing":
					continue
				case "directory":
					if err := os.Mkdir(sidecar, 0o700); err != nil {
						t.Fatal(err)
					}
				case "regular":
					if err := os.WriteFile(sidecar, []byte("sidecar payload"), 0o600); err != nil {
						t.Fatal(err)
					}
				default:
					targetDir := tmpDir
					if strings.HasSuffix(kind, "outside") {
						targetDir = base
					}
					target := filepath.Join(targetDir, "target-"+filename)
					if err := os.WriteFile(target, []byte("sidecar payload"), 0o600); err != nil {
						t.Fatal(err)
					}
					if strings.HasPrefix(kind, "relative") {
						var err error
						target, err = filepath.Rel(tmpDir, target)
						if err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Symlink(target, sidecar); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				}
			}
			cache, err := discoverBDMVSummaryCache(tmpDir)
			if err != nil {
				t.Fatalf("discover cache: %v", err)
			}
			entry, ok := cache.Entries["00001.MPLS"]
			if !ok || len(cache.Entries) != 1 || entry.Summary == "" {
				t.Fatal("primary summary must remain available")
			}
			want := ""
			if kind == "regular" || kind == "relative-in-root" {
				want = "sidecar payload"
			}
			if entry.ExtSummary != want || entry.FullSummary != want {
				t.Fatalf("sidecars = (%q, %q), want %q", entry.ExtSummary, entry.FullSummary, want)
			}
			if entry.ExtPath != paths.BDMVExtSummaryPath(tmpDir, "00001.MPLS") || entry.FullPath != paths.BDMVFullSummaryPath(tmpDir, "00001.MPLS") {
				t.Fatal("sidecar paths must remain unchanged")
			}
		})
	}
}

func TestDiscoverBDMVSummaryCachePreservesWhitespaceRootGuard(t *testing.T) {
	base := t.TempDir()
	trimmedRoot := filepath.Join(base, "cache")
	actualRoot := filepath.Join(base, "cache ")
	for _, dir := range []string{trimmedRoot, actualRoot} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	trimmedInfo, err := os.Stat(trimmedRoot)
	if err != nil {
		t.Fatal(err)
	}
	actualInfo, err := os.Stat(actualRoot)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(trimmedInfo, actualInfo) {
		t.Skip("filesystem does not preserve trailing directory whitespace")
	}
	writeBDMVSummaryFixture(t, trimmedRoot, "00001.MPLS", "outside payload")
	for _, filename := range []string{
		paths.BDMVSummaryFilename("00001.MPLS"),
		paths.BDMVExtSummaryFilename("00001.MPLS"),
		paths.BDMVFullSummaryFilename("00001.MPLS"),
	} {
		if err := os.WriteFile(filepath.Join(actualRoot, filename), []byte("Playlist: 00001.MPLS\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache, err := discoverBDMVSummaryCache(actualRoot)
	if err != nil {
		t.Fatal(err)
	}
	entry, ok := cache.Entries["00001.MPLS"]
	if !ok || entry.ExtSummary != "" || entry.FullSummary != "" {
		t.Fatal("sidecars outside the untrimmed cache root must remain unread")
	}
}

func TestDiscoverBDMVSummaryCacheMissingDirectory(t *testing.T) {
	cache, err := discoverBDMVSummaryCache(filepath.Join(t.TempDir(), "missing"))
	if err != nil || len(cache.Entries) != 0 {
		t.Fatalf("missing directory must yield an empty cache, got %d entries and error %v", len(cache.Entries), err)
	}
}

func TestDiscoverBDMVSummaryCacheIgnoresMalformedSummary(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(paths.BDMVSummaryPath(tmpDir, "00001.MPLS"), []byte("Disc Label: BROKEN\n"), 0o600); err != nil {
		t.Fatalf("write malformed summary: %v", err)
	}

	cache, err := discoverBDMVSummaryCache(tmpDir)
	if err != nil {
		t.Fatalf("discover cache: %v", err)
	}
	if len(cache.Entries) != 0 {
		t.Fatalf("expected malformed summary to be ignored, got %#v", cache.Entries)
	}
}

func TestDiscoverBDMVSummaryCacheRejectsPlaylistMismatch(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(paths.BDMVSummaryPath(tmpDir, "00001.MPLS"), []byte("Playlist: 00002.MPLS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := discoverBDMVSummaryCache(tmpDir); err == nil || !strings.Contains(err.Error(), "does not match playlist") {
		t.Fatalf("expected filename/playlist mismatch error, got %v", err)
	}
}

func TestDiscoverBDMVSummaryCacheErrorsOnDuplicatePlaylist(t *testing.T) {
	tmpDir := t.TempDir()
	writeBDMVSummaryFixture(t, tmpDir, "00002.MPLS", "extended summary two")
	if err := os.WriteFile(filepath.Join(tmpDir, "BD_SUMMARY_00002.txt"), []byte(strings.Join([]string{
		"Disc Title: Example",
		"Disc Label: BDMV",
		"Playlist: 00002.MPLS",
		"Length: 01:30:00.000",
	}, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write duplicate summary fixture: %v", err)
	}

	_, err := discoverBDMVSummaryCache(tmpDir)
	if err == nil || !strings.Contains(err.Error(), "duplicate cached playlist summary for 00002.MPLS") {
		t.Fatalf("expected duplicate cache error, got %v", err)
	}
}

func TestPrepareBDMVUsesCachedSummariesWithoutRescan(t *testing.T) {
	base := t.TempDir()
	sourcePath := filepath.Join(base, "disc")
	bdmvPath := filepath.Join(sourcePath, "BDMV")
	if err := os.MkdirAll(filepath.Join(bdmvPath, "PLAYLIST"), 0o755); err != nil {
		t.Fatalf("mkdir playlist failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bdmvPath, "STREAM"), 0o755); err != nil {
		t.Fatalf("mkdir stream failed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(bdmvPath, "index.bdmv"), []byte("synthetic disc marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	repo := &stubRepo{
		playlistSelection: db.PlaylistSelection{
			SelectedPlaylists: []string{"00002.MPLS", "00001.MPLS"},
		},
		playlistSelectionPath: filepath.ToSlash(filepath.Clean(sourcePath)),
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t,
		repo,
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithConfig(cfg),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
	)

	originalDiscover := discoverBDMVPlaylists
	originalParse := parseBDMVPlaylist
	originalFullScan := executeFullBDInfoScan
	originalPlaylistScan := executePlaylistBDInfo
	originalParseOutput := parseBDInfoOutput
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
		parseBDMVPlaylist = originalParse
		executeFullBDInfoScan = originalFullScan
		executePlaylistBDInfo = originalPlaylistScan
		parseBDInfoOutput = originalParseOutput
	})

	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
			{File: "00002.MPLS", Duration: 6000},
		}, nil
	}
	parseBDMVPlaylist = func(mplsPath string) (float64, []filesystem.PlaylistItem, error) {
		switch filepath.Base(strings.ToUpper(mplsPath)) {
		case "00001.MPLS":
			return 5400, []filesystem.PlaylistItem{
				{File: "00001.m2ts", Size: 100},
				{File: "00002.m2ts", Size: 150},
			}, nil
		case "00002.MPLS":
			return 6000, []filesystem.PlaylistItem{
				{File: "00002.m2ts", Size: 150},
				{File: "00003.m2ts", Size: 200},
			}, nil
		default:
			return 0, nil, errors.New("unexpected playlist")
		}
	}
	fullScans := 0
	playlistScans := 0
	executeFullBDInfoScan = func(_ *bdinfo.Service, _ context.Context, _ string, _ string, _ ...string) (bdinfo.ScanResult, error) {
		fullScans++
		return bdinfo.ScanResult{}, errors.New("unexpected full scan")
	}
	executePlaylistBDInfo = func(_ *bdinfo.Service, _ context.Context, _ string, _ string, _ string, _ bool) (string, error) {
		playlistScans++
		return "", errors.New("unexpected playlist scan")
	}
	parseBDInfoOutput = func(_ *bdinfo.Service, _ context.Context, filePath string) (map[string]any, error) {
		payload, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read BDInfo output fixture: %w", err)
		}
		return map[string]any{"summary": string(payload)}, nil
	}

	tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		t.Fatalf("tmp root: %v", err)
	}
	tmpDir := firstDiscTempDir(t, tmpRoot, sourcePath)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmp dir: %v", err)
	}
	writeBDMVSummaryFixture(t, tmpDir, "00001.MPLS", "extended summary one")
	writeBDMVSummaryFixture(t, tmpDir, "00002.MPLS", "extended summary two")

	meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: sourcePath,
	}))
	if err != nil {
		t.Fatalf("prepare failed: %v", err)
	}

	if fullScans != 0 {
		t.Fatalf("expected no full scan, got %d", fullScans)
	}
	if playlistScans != 0 {
		t.Fatalf("expected no playlist scan, got %d", playlistScans)
	}
	assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00002.MPLS"), "Playlist: 00002.MPLS")
	assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00001.MPLS"), "Playlist: 00001.MPLS")
	assertFileContains(t, paths.BDMVExtSummaryPath(tmpDir, "00002.MPLS"), "extended summary two")
	got, ok := meta.BDInfo["summary"].(string)
	if !ok {
		t.Fatalf("expected BDInfo summary string, got %T", meta.BDInfo["summary"])
	}
	if !strings.Contains(got, "Playlist: 00001.MPLS") {
		t.Fatalf("expected cached canonical summary for first selected playlist, got %#v", meta.BDInfo)
	}
}

func TestPrepareBDMVDirectPlaylistInvokesBDInfoForParentAndRoot(t *testing.T) {
	base := t.TempDir()
	sourcePath := filepath.Join(base, "disc")
	bdmvPath := filepath.Join(sourcePath, "BDMV")
	if err := os.MkdirAll(filepath.Join(bdmvPath, "PLAYLIST"), 0o755); err != nil {
		t.Fatalf("mkdir playlist failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bdmvPath, "STREAM"), 0o755); err != nil {
		t.Fatalf("mkdir stream failed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(bdmvPath, "index.bdmv"), []byte("synthetic disc marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	repo := &stubRepo{}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t,
		repo,
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithConfig(cfg),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
	)

	originalDiscover := discoverBDMVPlaylists
	originalParse := parseBDMVPlaylist
	originalFullScan := executeFullBDInfoScan
	originalPlaylistScan := executePlaylistBDInfo
	originalParseOutput := parseBDInfoOutput
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
		parseBDMVPlaylist = originalParse
		executeFullBDInfoScan = originalFullScan
		executePlaylistBDInfo = originalPlaylistScan
		parseBDInfoOutput = originalParseOutput
	})

	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
		}, nil
	}
	parseBDMVPlaylist = func(_ string) (float64, []filesystem.PlaylistItem, error) {
		return 5400, []filesystem.PlaylistItem{
			{File: "00001.m2ts", Size: 100},
		}, nil
	}

	fullScans := 0
	playlistScans := 0
	var scannedRoots []string
	var scannedPlaylists []string
	dummyFullReport := strings.Join([]string{
		"DISC INFO:",
		"DISC LABEL: DISC-ONE",
		"FILES:",
		"-------------",
		"00001.m2ts        01:30:00     1,000,000,000",
		"CHAPTERS:",
		"[code]",
		"table one",
		"[/code]",
		"[code]",
		"extended summary one",
		"[/code]",
		"QUICK SUMMARY:",
		"Playlist: 00001.MPLS",
		"Disc Label: DISC-ONE",
		"Length: 01:30:00.000",
	}, "\n") + "\n"

	executeFullBDInfoScan = func(_ *bdinfo.Service, _ context.Context, _ string, _ string, _ ...string) (bdinfo.ScanResult, error) {
		fullScans++
		return bdinfo.ScanResult{}, errors.New("unexpected full scan")
	}
	executePlaylistBDInfo = func(_ *bdinfo.Service, _ context.Context, root string, playlist string, outputPath string, summaryOnly bool) (string, error) {
		playlistScans++
		scannedRoots = append(scannedRoots, root)
		scannedPlaylists = append(scannedPlaylists, playlist)
		if summaryOnly {
			return "", errors.New("expected full scan, got summaryOnly = true")
		}
		// Simulate writing the full report to the outputPath
		if err := os.WriteFile(outputPath, []byte(dummyFullReport), 0o600); err != nil {
			return "", fmt.Errorf("write dummy full report: %w", err)
		}
		return outputPath, nil
	}
	parseBDInfoOutput = func(_ *bdinfo.Service, _ context.Context, filePath string) (map[string]any, error) {
		payload, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read BDInfo output fixture: %w", err)
		}
		return map[string]any{"summary": string(payload)}, nil
	}

	for _, requestedSource := range []string{sourcePath, bdmvPath} {
		meta, err := service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
			SourcePath: requestedSource,
			PlaylistInstruction: api.PlaylistInstruction{
				Set:      true,
				Selected: []string{"00001.MPLS"},
			},
		}))
		if err != nil {
			t.Fatalf("prepare %q: %v", requestedSource, err)
		}
		if !sameFilesystemPath(meta.SourcePath, requestedSource) {
			t.Fatalf("prepared source = %q, want %q", meta.SourcePath, requestedSource)
		}
		tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
		if err != nil {
			t.Fatalf("tmp root: %v", err)
		}
		tmpDir := firstDiscTempDir(t, tmpRoot, requestedSource)
		assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00001.MPLS"), "Playlist: 00001.MPLS")
		assertFileContains(t, paths.BDMVExtSummaryPath(tmpDir, "00001.MPLS"), "extended summary one")
		assertFileContains(t, paths.BDMVFullSummaryPath(tmpDir, "00001.MPLS"), "QUICK SUMMARY:")

		got, ok := meta.BDInfo["summary"].(string)
		if !ok {
			t.Fatalf("expected BDInfo summary string, got %T", meta.BDInfo["summary"])
		}
		if !strings.Contains(got, "Playlist: 00001.MPLS") {
			t.Fatalf("unexpected summary in BDInfo: %v", got)
		}
	}

	if fullScans != 0 {
		t.Fatalf("expected no full scan, got %d", fullScans)
	}
	if playlistScans != 2 {
		t.Fatalf("expected exactly 2 playlist scans, got %d", playlistScans)
	}
	for index := range scannedRoots {
		if !sameFilesystemPath(scannedRoots[index], bdmvPath) || scannedPlaylists[index] != "00001.MPLS" {
			t.Fatalf("BDInfo call %d root=%q playlist=%q", index, scannedRoots[index], scannedPlaylists[index])
		}
	}
}

func TestPrepareBDMVPartialCacheRequiresConfirmation(t *testing.T) {
	base := t.TempDir()
	sourcePath := filepath.Join(base, "disc")
	bdmvPath := filepath.Join(sourcePath, "BDMV")
	if err := os.MkdirAll(filepath.Join(bdmvPath, "PLAYLIST"), 0o755); err != nil {
		t.Fatalf("mkdir playlist failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bdmvPath, "STREAM"), 0o755); err != nil {
		t.Fatalf("mkdir stream failed: %v", err)
	}

	repo := &stubRepo{
		playlistSelection: db.PlaylistSelection{
			SelectedPlaylists: []string{"00002.MPLS", "00001.MPLS"},
		},
		playlistSelectionPath: filepath.ToSlash(filepath.Clean(sourcePath)),
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t,
		repo,
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithConfig(cfg),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
	)

	originalDiscover := discoverBDMVPlaylists
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
	})
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
			{File: "00002.MPLS", Duration: 6000},
		}, nil
	}

	tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		t.Fatalf("tmp root: %v", err)
	}
	tmpDir := firstDiscTempDir(t, tmpRoot, sourcePath)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmp dir: %v", err)
	}
	writeBDMVSummaryFixture(t, tmpDir, "00001.MPLS", "extended summary one")

	_, err = service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath: sourcePath,
		Options:    api.UploadOptions{InteractionMode: api.InteractionModeInteractive},
	}))
	var rescanErr *api.BDMVRescanRequiredError
	if !errors.As(err, &rescanErr) {
		t.Fatalf("expected rescan confirmation error, got %v", err)
	}
	if !reflect.DeepEqual(rescanErr.MissingPlaylists, []string{"00002.MPLS"}) {
		t.Fatalf("unexpected missing playlists: %#v", rescanErr.MissingPlaylists)
	}
}

func TestPrepareBDMVPartialCacheRescansWhenConfirmed(t *testing.T) {
	base := t.TempDir()
	sourcePath := filepath.Join(base, "disc")
	bdmvPath := filepath.Join(sourcePath, "BDMV")
	if err := os.MkdirAll(filepath.Join(bdmvPath, "PLAYLIST"), 0o755); err != nil {
		t.Fatalf("mkdir playlist failed: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(bdmvPath, "STREAM"), 0o755); err != nil {
		t.Fatalf("mkdir stream failed: %v", err)
	}

	if err := os.WriteFile(filepath.Join(bdmvPath, "index.bdmv"), []byte("synthetic disc marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	repo := &stubRepo{
		playlistSelection: db.PlaylistSelection{
			SelectedPlaylists: []string{"00002.MPLS", "00001.MPLS"},
		},
		playlistSelectionPath: filepath.ToSlash(filepath.Clean(sourcePath)),
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(base, "db.sqlite")}}
	service := newTestService(t,
		repo,
		WithMediaInfoExporter(&stubMediaInfo{}),
		WithSceneDetector(stubSceneDetector{}),
		WithConfig(cfg),
		WithBDInfoService(bdinfo.New(api.NopLogger{})),
	)

	originalDiscover := discoverBDMVPlaylists
	originalParse := parseBDMVPlaylist
	originalFullScan := executeFullBDInfoScan
	originalParseOutput := parseBDInfoOutput
	t.Cleanup(func() {
		discoverBDMVPlaylists = originalDiscover
		parseBDMVPlaylist = originalParse
		executeFullBDInfoScan = originalFullScan
		parseBDInfoOutput = originalParseOutput
	})
	discoverBDMVPlaylists = func(_ context.Context, _ string) ([]filesystem.PlaylistInfo, error) {
		return []filesystem.PlaylistInfo{
			{File: "00001.MPLS", Duration: 5400},
			{File: "00002.MPLS", Duration: 6000},
		}, nil
	}
	parseBDMVPlaylist = func(_ string) (float64, []filesystem.PlaylistItem, error) {
		return 6000, []filesystem.PlaylistItem{{File: "00003.m2ts", Size: 200}}, nil
	}
	fullReport := strings.Join([]string{
		"********************",
		"PLAYLIST: 00002.MPLS",
		"********************",
		"[code]",
		"table two",
		"[/code]",
		"[code]",
		"DISC INFO:",
		"extended summary two",
		"FILES:",
		"-------------",
		"00003.m2ts        01:40:00     2,000,000,000",
		"CHAPTERS:",
		"QUICK SUMMARY:",
		"Playlist: 00002.MPLS",
		"Disc Label: DISC-TWO",
		"********************",
		"FILES:",
		"[/code]",
		"********************",
		"PLAYLIST: 00001.MPLS",
		"********************",
		"[code]",
		"table one",
		"[/code]",
		"[code]",
		"DISC INFO:",
		"extended summary one",
		"FILES:",
		"-------------",
		"00001.m2ts        01:30:00     1,000,000,000",
		"CHAPTERS:",
		"QUICK SUMMARY:",
		"Playlist: 00001.MPLS",
		"Disc Label: DISC-ONE",
		"********************",
		"FILES:",
		"[/code]",
	}, "\n")
	fullScans := 0
	executeFullBDInfoScan = func(_ *bdinfo.Service, _ context.Context, _ string, outputDir string, selected ...string) (bdinfo.ScanResult, error) {
		if strings.Join(selected, ",") != "00001.MPLS,00002.MPLS" {
			t.Fatalf("scan validation lost selected playlists: %v", selected)
		}
		fullScans++
		return bdinfo.ScanResult{
			ReportPath: filepath.Join(outputDir, "BD_FULL.txt"),
			ReportText: fullReport,
		}, nil
	}
	parseBDInfoOutput = func(_ *bdinfo.Service, _ context.Context, filePath string) (map[string]any, error) {
		payload, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read BDInfo output fixture: %w", err)
		}
		return map[string]any{"summary": string(payload)}, nil
	}

	tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		t.Fatalf("tmp root: %v", err)
	}
	tmpDir := firstDiscTempDir(t, tmpRoot, sourcePath)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir tmp dir: %v", err)
	}
	writeBDMVSummaryFixture(t, tmpDir, "00001.MPLS", "extended summary one")

	_, err = service.collectSourceEvidence(context.Background(), testCollectionRequest(t, api.Request{
		SourcePath:        sourcePath,
		ConfirmBDMVRescan: true,
		Options:           api.UploadOptions{InteractionMode: api.InteractionModeInteractive},
	}))
	if err != nil {
		t.Fatalf("prepare failed: %v", err)
	}
	if fullScans != 1 {
		t.Fatalf("expected 1 full scan after confirmation, got %d", fullScans)
	}
	assertFileContains(t, paths.BDMVSummaryPath(tmpDir, "00002.MPLS"), "Playlist: 00002.MPLS")
}

type stubRepo struct {
	saved                      db.FileMetadata
	savedDVD                   db.DVDMediaInfo
	existing                   db.FileMetadata
	releaseNameOverrides       db.ReleaseNameOverrides
	releaseNameOverridesErr    error
	playlistSelection          db.PlaylistSelection
	playlistSelectionPath      string
	playlistSelectionSaveCalls int
}

type stubMediaInfo struct{}

func (stubMediaInfo) Export(context.Context, mediainfo.Request) (mediainfo.Result, error) {
	return mediainfo.Result{}, nil
}

type recordingMediaInfo struct {
	request  mediainfo.Request
	requests []mediainfo.Request
}

func (r *recordingMediaInfo) Export(_ context.Context, req mediainfo.Request) (mediainfo.Result, error) {
	r.request = req
	r.requests = append(r.requests, req)
	return mediainfo.Result{}, nil
}

type recordingLogger struct {
	api.NopLogger
	warnings []string
}

func (r *recordingLogger) Warnf(format string, args ...any) {
	r.warnings = append(r.warnings, fmt.Sprintf(format, args...))
}

type stubSceneDetector struct{}

func (stubSceneDetector) Detect(context.Context, preparationstate.State) (SceneResult, error) {
	return SceneResult{}, nil
}

type staticSceneDetector struct {
	result SceneResult
	err    error
}

func (s staticSceneDetector) Detect(context.Context, preparationstate.State) (SceneResult, error) {
	return s.result, s.err
}

func (s *stubRepo) GetByPath(context.Context, string) (db.FileMetadata, error) {
	if s.existing.Path != "" {
		return s.existing, nil
	}
	return db.FileMetadata{}, internalerrors.ErrNotFound
}

func (s *stubRepo) Save(_ context.Context, metadata db.FileMetadata) error {
	metadata.UpdatedAt = time.Now().UTC()
	s.saved = metadata
	return nil
}

func (s *stubRepo) GetExternalIdentity(context.Context, string) (db.Identity, error) {
	return db.Identity{}, internalerrors.ErrNotFound
}

func (s *stubRepo) SaveExternalIdentity(context.Context, db.Identity) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) GetExternalMetadata(context.Context, string) (db.ProviderMetadata, error) {
	return db.ProviderMetadata{}, internalerrors.ErrNotFound
}

func (s *stubRepo) SaveExternalMetadata(context.Context, db.ProviderMetadata) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) GetDVDMediaInfo(context.Context, string) (db.DVDMediaInfo, error) {
	return db.DVDMediaInfo{}, internalerrors.ErrNotFound
}

func (s *stubRepo) SaveDVDMediaInfo(_ context.Context, info db.DVDMediaInfo) error {
	s.savedDVD = info
	return nil
}

func (s *stubRepo) GetReleaseNameOverrides(context.Context, string) (db.ReleaseNameOverrides, error) {
	if s.releaseNameOverridesErr != nil {
		return db.ReleaseNameOverrides{}, s.releaseNameOverridesErr
	}
	if hasReleaseNameOverrides(s.releaseNameOverrides) {
		return s.releaseNameOverrides, nil
	}
	return db.ReleaseNameOverrides{}, internalerrors.ErrNotFound
}

func (s *stubRepo) SaveReleaseNameOverrides(context.Context, string, db.ReleaseNameOverrides) error {
	return nil
}

func (s *stubRepo) DeleteReleaseNameOverrides(context.Context, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) GetDescriptionOverride(context.Context, string, string) (db.DescriptionOverride, error) {
	return db.DescriptionOverride{}, internalerrors.ErrNotFound
}
func (s *stubRepo) ListDescriptionOverridesByPath(context.Context, string) ([]db.DescriptionOverride, error) {
	return nil, internalerrors.ErrNotFound
}

func (s *stubRepo) SaveDescriptionOverride(context.Context, db.DescriptionOverride) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) DeleteDescriptionOverride(context.Context, string, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListHistoryEntries(context.Context) ([]db.HistoryEntry, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListUploadHistoryByPath(context.Context, string) ([]db.UploadRecord, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListPendingUploads(context.Context) ([]db.UploadRecord, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) CreateUploadRecord(context.Context, db.UploadRecord) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) UpdateLatestUploadRecordStatus(context.Context, string, string, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveTrackerRuleFailures(context.Context, string, string, []db.TrackerRuleFailure) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListTrackerRuleFailuresByPath(context.Context, string) ([]db.TrackerRuleFailure, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) GetTrackerTimestamp(context.Context, string) (time.Time, error) {
	return time.Time{}, internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveTrackerTimestamp(context.Context, db.TrackerTimestamp) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveTrackerMetadata(context.Context, db.TrackerMetadata) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListTrackerMetadataByPath(context.Context, string) ([]db.TrackerMetadata, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveScreenshot(context.Context, db.Screenshot) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListScreenshotsByPath(context.Context, string) ([]db.Screenshot, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) DeleteScreenshot(context.Context, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveFinalSelections(context.Context, string, []db.ScreenshotFinalSelection) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListFinalSelections(context.Context, string) ([]db.ScreenshotFinalSelection, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) DeleteFinalSelection(context.Context, string) error {
	return internalerrors.ErrNotImplemented
}
func (s *stubRepo) ReplaceScreenshotSlots(context.Context, string, []db.ScreenshotSlot) error {
	return internalerrors.ErrNotImplemented
}
func (s *stubRepo) ListScreenshotSlotsByPath(context.Context, string) ([]db.ScreenshotSlot, error) {
	return nil, internalerrors.ErrNotImplemented
}
func (s *stubRepo) UpsertScreenshotSlotVariants(context.Context, string, []db.ScreenshotSlotVariant) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) SaveUploadedImages(context.Context, string, string, []db.UploadedImageLink) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListUploadedImagesByPath(context.Context, string) ([]db.UploadedImageLink, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) DeleteUploadedImage(context.Context, string, string, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) GetPlaylistSelection(_ context.Context, path string) (db.PlaylistSelection, error) {
	if len(s.playlistSelection.SelectedPlaylists) > 0 && (s.playlistSelectionPath == "" || s.playlistSelectionPath == path) {
		return s.playlistSelection, nil
	}
	return db.PlaylistSelection{}, internalerrors.ErrNotFound
}

func (s *stubRepo) SavePlaylistSelection(_ context.Context, path string, fingerprint string, playlists []string, useAll bool) error {
	s.playlistSelectionSaveCalls++
	s.playlistSelectionPath = path
	s.playlistSelection = db.PlaylistSelection{
		SourcePath:        path,
		SourceFingerprint: fingerprint,
		SelectedPlaylists: append([]string(nil), playlists...),
		UseAll:            useAll,
	}
	return nil
}

func (s *stubRepo) DeletePlaylistSelection(context.Context, string) error {
	return internalerrors.ErrNotImplemented
}

func (s *stubRepo) ListStoredReleasePaths(context.Context) ([]string, error) {
	return nil, internalerrors.ErrNotImplemented
}

func (s *stubRepo) PurgeContentData(context.Context, string) error {
	return internalerrors.ErrNotImplemented
}

func sortedStrings(values []string) []string {
	cloned := append([]string(nil), values...)
	slices.Sort(cloned)
	return cloned
}

func sameFilesystemPath(left string, right string) bool {
	return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
}

func assertFileContains(t *testing.T, path string, want string) {
	t.Helper()
	payload, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !strings.Contains(string(payload), want) {
		t.Fatalf("expected %s to contain %q, got %q", path, want, string(payload))
	}
}

func TestSafeWriteFileRejectsCrossPlatformTraversal(t *testing.T) {
	root := t.TempDir()
	if err := safeWriteFile(root, filepath.Join(root, "ok.txt"), []byte("ok")); err != nil {
		t.Fatalf("expected safe write to succeed: %v", err)
	}

	tests := []struct {
		name string
		path string
	}{
		{name: "posix absolute", path: "/outside.txt"},
		{name: "windows rooted", path: `\outside.txt`},
		{name: "windows drive absolute", path: `C:\outside.txt`},
		{name: "windows drive relative", path: `C:outside.txt`},
		{name: "windows unc", path: `\\server\share\outside.txt`},
		{name: "parent escape", path: filepath.Join(root, "..", "outside.txt")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := safeWriteFile(root, tt.path, []byte("bad")); err == nil {
				t.Fatalf("expected traversal error for %q", tt.path)
			}
		})
	}
}

func firstDiscTempDir(t *testing.T, tmpRoot string, sourcePath string) string {
	t.Helper()
	layout, err := sourcelayout.Resolve(context.Background(), sourcePath)
	if err != nil {
		t.Fatalf("resolve test disc layout: %v", err)
	}
	if len(layout.Discs) == 0 {
		t.Fatal("test source has no disc")
	}
	releaseDir, _, err := paths.ReleaseTempDirFor(tmpRoot, sourcePath, api.ReleaseInfo{})
	if err != nil {
		t.Fatalf("resolve test release temp dir: %v", err)
	}
	discDir, err := paths.DiscTempDir(releaseDir, layout.Discs[0].ID)
	if err != nil {
		t.Fatalf("resolve test disc temp dir: %v", err)
	}
	if err := os.MkdirAll(discDir, 0o700); err != nil {
		t.Fatalf("create test disc temp dir: %v", err)
	}
	return discDir
}

func writeBDMVSummaryFixture(t *testing.T, tmpDir string, playlist string, extSummary string) {
	t.Helper()
	summaryPath := paths.BDMVSummaryPath(tmpDir, playlist)
	summary := strings.Join([]string{
		"Disc Title: Example",
		"Disc Label: BDMV",
		"Playlist: " + playlist,
		"Length: 01:30:00.000",
	}, "\n") + "\n"
	if err := os.WriteFile(summaryPath, []byte(summary), 0o600); err != nil {
		t.Fatalf("write summary fixture: %v", err)
	}
	extPath := paths.BDMVExtSummaryPath(tmpDir, playlist)
	if err := os.WriteFile(extPath, []byte(extSummary+"\n"), 0o600); err != nil {
		t.Fatalf("write ext fixture: %v", err)
	}
	fullPath := paths.BDMVFullSummaryPath(tmpDir, playlist)
	fullReport := strings.Join([]string{
		"QUICK SUMMARY:",
		"Playlist: " + playlist,
		"[code]",
		"extended summary info",
		"[/code]",
		"[code]",
		extSummary,
		"[/code]",
	}, "\n") + "\n"
	if err := os.WriteFile(fullPath, []byte(fullReport), 0o600); err != nil {
		t.Fatalf("write full summary fixture: %v", err)
	}
}
