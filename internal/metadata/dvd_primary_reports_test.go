// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/externalidentity"
	"github.com/autobrr/upbrr/internal/metadata/mediainfo"
	"github.com/autobrr/upbrr/internal/metadata/tmdb"
	"github.com/autobrr/upbrr/internal/metadata/tvdb"
	paths "github.com/autobrr/upbrr/internal/pathing/layout"
	"github.com/autobrr/upbrr/internal/preparedrelease"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/services/db/dbfixture"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/rhd"
	"github.com/autobrr/upbrr/pkg/api"
)

type dvdPrimaryWitnessAnalyzer struct{}

func (dvdPrimaryWitnessAnalyzer) Analyze(_ context.Context, path string) (string, []byte, error) {
	marker, err := os.ReadFile(path)
	if err != nil {
		return "", nil, fmt.Errorf("read synthetic analyzer input: %w", err)
	}
	text := "General\nTitle : " + string(marker) + "\n"
	data := fmt.Appendf(nil, `{"media":{"track":[{"@type":"General","Title":%q,"Duration":"120"},{"@type":"Video","Width":"720","Height":"576"}]}}`, marker)
	return text, data, nil
}

func TestDVDPreparationPublishesRootReportsForCanonicalPrimary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		usable  []bool
		primary int
	}{
		{"partial first disc", []bool{false, true}, 1},
		{"ordinary single disc", []bool{true}, 0},
		{"multiple usable discs", []bool{true, true}, 0},
		{"no usable disc", []bool{false, false}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "Example.Movie.2026.PAL.DVD")
			for i, usable := range tc.usable {
				discRoot := root
				if len(tc.usable) > 1 {
					discRoot = filepath.Join(root, fmt.Sprintf("Disc %d", i+1))
				}
				videoTS := filepath.Join(discRoot, "VIDEO_TS")
				if err := os.MkdirAll(videoTS, 0o700); err != nil {
					t.Fatal(err)
				}
				ifo := "VIDEO_TS.IFO"
				if !usable && i > 0 {
					// A title-set IFO without a VOB is also only fallback evidence.
					ifo = "VTS_01_0.IFO"
				}
				marker := fmt.Sprintf("synthetic-disc-%d", i+1)
				if usable {
					ifo = "VTS_01_0.IFO"
					if err := os.WriteFile(filepath.Join(videoTS, "VTS_01_1.VOB"), []byte(marker), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(videoTS, ifo), []byte(marker), 0o600); err != nil {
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
				WithTVDBClient(&stubTVDB{}),
				WithTVmazeClient(&stubTVmaze{}),
			)
			layout, err := sourcelayout.Resolve(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			input := api.PrepareInput{
				SourcePath:   root,
				Search:       api.ClientSearchPolicy{Skip: true},
				Instructions: api.ReleaseFactInstructions{Category: new(api.CanonicalCategoryMovie)},
			}
			req := preparationstate.Request{
				Input:             input,
				Layout:            layout,
				Manifest:          api.SourceManifest{SourcePath: root},
				SourceFingerprint: "synthetic-dvd",
			}
			collector, err := preparedrelease.NewEvidenceCollector(service)
			if err != nil {
				t.Fatal(err)
			}
			result, err := collector.Collect(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			tmpRoot, err := db.Subdir(cfg.MainSettings.DBPath, "tmp")
			if err != nil {
				t.Fatal(err)
			}
			releaseRoot, _, err := paths.ReleaseTempDirFor(tmpRoot, root, ParseReleaseInfo(root))
			if err != nil {
				t.Fatal(err)
			}

			assertPair := func(text, json string, i int) {
				t.Helper()
				marker := fmt.Sprintf("synthetic-disc-%d", i+1)
				for _, report := range []string{text, json} {
					data, err := os.ReadFile(report)
					if err != nil || !strings.Contains(string(data), marker) {
						t.Errorf("report %s does not identify %s: %s (%v)", filepath.Base(report), marker, data, err)
					}
				}
			}
			if len(result.Resources.Discs) != len(tc.usable) {
				t.Fatalf("disc resources = %d, want %d", len(result.Resources.Discs), len(tc.usable))
			}
			for i, disc := range result.Resources.Discs {
				assertPair(disc.MediaInfoTextPath, disc.MediaInfoJSONPath, i)
			}
			jsonPath, textPath := filepath.Join(releaseRoot, "MediaInfo.json"), filepath.Join(releaseRoot, "mediainfo.txt")
			assertNoPrimary := func(facts preparedrelease.CollectedFacts) {
				t.Helper()
				if facts.Disc.PrimaryDiscID != "" || facts.Resources.MediaInfoJSONPath != "" || facts.Resources.MediaInfoTextPath != "" {
					t.Error("fallback-only collection must not expose a primary report")
				}
				for _, report := range []string{jsonPath, textPath, filepath.Join(releaseRoot, "mediainfo.identity.json")} {
					if _, err := os.Stat(report); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("fallback-only collection left a root report: %v", err)
					}
				}
			}
			if tc.primary < 0 {
				assertNoPrimary(result)
				return
			}
			if result.Disc.PrimaryDiscID != result.Resources.Discs[tc.primary].ID {
				t.Fatalf("canonical primary ID = %q, want %q", result.Disc.PrimaryDiscID, result.Resources.Discs[tc.primary].ID)
			}
			if result.Resources.MediaInfoJSONPath != jsonPath || result.Resources.MediaInfoTextPath != textPath {
				t.Errorf("primary compatibility paths do not point to root report pair")
			}
			assertPair(textPath, jsonPath, tc.primary)

			if tc.primary == 1 {
				// Prepare and hydrate through separate modules so the restart
				// cannot reuse the first module's in-memory report paths.
				identity, err := externalidentity.NewWithCandidateSource(repo, collector)
				if err != nil {
					t.Fatal(err)
				}
				module, err := preparedrelease.New(repo, identity, collector)
				if err != nil {
					t.Fatal(err)
				}
				prepared, err := module.Prepare(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				assertPair(textPath, jsonPath, tc.primary)
				for _, report := range []string{textPath, jsonPath} {
					if err := os.Remove(report); err != nil {
						t.Fatal(err)
					}
				}
				restarted, err := preparedrelease.New(repo, identity, collector)
				if err != nil {
					t.Fatal(err)
				}
				reused, err := restarted.Prepare(t.Context(), input)
				if err != nil {
					t.Fatal(err)
				}
				if reused.Release.Generation != prepared.Release.Generation ||
					reused.Release.Disc.PrimaryDiscID != prepared.Release.Disc.PrimaryDiscID ||
					reused.Release.Disc.PrimaryDiscID != result.Disc.PrimaryDiscID {
					t.Fatalf("restart did not reuse the saved primary: %+v", reused.Release.Disc)
				}
				subject, err := restarted.ResolveUploadSubject(t.Context(), api.UploadSubjectInput{Release: api.ReleaseRef{
					SourcePath: root,
					Generation: reused.Release.Generation,
				}})
				if err != nil {
					t.Fatal(err)
				}
				if subject.MediaInfoTextPath != textPath || subject.MediaInfoJSONPath != jsonPath {
					t.Fatalf("hydrated report paths = %q and %q, want the root pair", subject.MediaInfoTextPath, subject.MediaInfoJSONPath)
				}
				assertPair(subject.MediaInfoTextPath, subject.MediaInfoJSONPath, tc.primary)

				// Reprepare the same collection after its sole usable title disappears.
				path := filepath.Join(root, "Disc 2", "VIDEO_TS", "VTS_01_1.VOB")
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				req.SourceFingerprint = "changed-synthetic-dvd"
				reloaded, err := collector.Collect(t.Context(), req)
				if err != nil {
					t.Fatal(err)
				}
				assertNoPrimary(reloaded)
				for i, disc := range reloaded.Resources.Discs {
					assertPair(disc.MediaInfoTextPath, disc.MediaInfoJSONPath, i)
				}
			}
		})
	}
}

func TestPreparedTVDiscSeasonAndEpisodeCorrections(t *testing.T) {
	for _, tc := range []struct {
		source  string
		episode bool
		dated   bool
	}{
		{source: "Example.Series.PAL.DVD"},
		{source: "Example.Series.S01.Part.1.PAL.DVD"},
		{source: "Example.Series.S01E03.PAL.DVD", episode: true},
		{
			source:  "Example.Series.2026.01.05.PAL.DVD",
			episode: true,
			dated:   true,
		},
	} {
		t.Run(tc.source, func(t *testing.T) {
			assertPreparedTVDiscSeasonAndEpisodeCorrections(t, tc.source, tc.episode, tc.dated)
		})
	}
}

func assertPreparedTVDiscSeasonAndEpisodeCorrections(t *testing.T, source string, sourceEpisode, dated bool) {
	t.Helper()
	root := filepath.Join(t.TempDir(), source)
	videoTS := filepath.Join(root, "VIDEO_TS")
	if err := os.MkdirAll(videoTS, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"VTS_01_0.IFO", "VTS_01_1.VOB"} {
		if err := os.WriteFile(filepath.Join(videoTS, name), []byte("synthetic-disc"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "metadata.sqlite")}}
	repo := dbfixture.OpenMigrated(t, cfg.MainSettings.DBPath)
	provider := &stubTMDB{
		metadata: tmdb.MetadataResult{Title: "Example Series", TMDBType: "TV"},
		seasonDetails: tmdb.SeasonDetails{
			SeasonNumber: 1,
			Name:         "Season Story",
			Overview:     "Season summary",
		},
		episodeDetails: tmdb.EpisodeDetails{
			SeasonNumber:  1,
			EpisodeNumber: 3,
			Name:          "The Third Chapter",
			AirDate:       "2026-01-05",
			Overview:      "Episode summary",
		},
	}
	if dated {
		provider.dailySeason, provider.dailyEpisode = 1, 3
	}
	service := newTestService(t, repo,
		WithConfig(cfg),
		WithMediaInfoExporter(mediainfo.NewService(nil, dvdPrimaryWitnessAnalyzer{})),
		WithSceneDetector(stubSceneDetector{}),
		WithIMDBClient(&stubIMDB{}),
		WithTMDBClient(provider),
		WithTVDBClient(&stubTVDB{
			seriesMetadata: tvdb.SeriesMetadata{Name: "Example Series", OriginalLanguage: "eng"},
			episodes: tvdb.EpisodesData{Episodes: []tvdb.Episode{{
				ID:           555003,
				SeasonNumber: 1,
				SeasonKnown:  true,
				Number:       3,
				Name:         "The Third Chapter",
				Overview:     "Episode summary",
				Aired:        "2026-01-05",
				Year:         2026,
			}}},
		}),
		WithTVmazeClient(&stubTVmaze{}),
	)
	collector, err := preparedrelease.NewEvidenceCollector(service)
	if err != nil {
		t.Fatal(err)
	}
	open := func() *preparedrelease.Module {
		t.Helper()
		identity, err := externalidentity.NewWithCandidateSource(repo, collector)
		if err != nil {
			t.Fatal(err)
		}
		module, err := preparedrelease.New(repo, identity, collector)
		if err != nil {
			t.Fatal(err)
		}
		return module
	}
	module := open()
	input := api.PrepareInput{
		SourcePath: root,
		Search:     api.ClientSearchPolicy{Skip: true},
		Instructions: api.ReleaseFactInstructions{
			Category: new(api.CanonicalCategoryTV),
			Identity: api.ExternalIDOverrides{
				TMDBID:   new(555001),
				TVDBID:   new(555002),
				KeepTVDB: new(true),
			},
		},
	}
	if _, err := module.Prepare(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		overrides api.ReleaseNameOverrides
		season    int
		episode   int
		pack      bool
	}{
		{api.ReleaseNameOverrides{Season: new("S01")}, 1, 0, true},
		{api.ReleaseNameOverrides{Episode: new("E03")}, 1, 3, false},
		{api.ReleaseNameOverrides{Episode: new("")}, 1, 0, true},
	} {
		dailyCalls := provider.dailyCalls
		updated := prepareCorrectionEvidence(t, module, input, api.ReleaseCorrectionUpdate{
			Mode:  api.ReleaseCorrectionUpdatePatch,
			Patch: &api.ReleaseCorrectionPatch{Values: api.ReleaseCorrectionValues{ReleaseName: step.overrides}},
		})
		restarted := open()
		reused, err := restarted.Prepare(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		if reused.Release.Generation != updated.Release.Generation {
			t.Fatal("expected correction generation reuse after restart")
		}
		facts := reused.Release.Episode
		if i == 0 && sourceEpisode {
			step.episode, step.pack = 3, false
		}
		if facts.Season != step.season || facts.Episode != step.episode || facts.Pack != step.pack {
			t.Errorf("prepared season/episode/pack = %d/%d/%t, want %d/%d/%t", facts.Season, facts.Episode, facts.Pack, step.season, step.episode, step.pack)
		}
		wantTitle, wantOverview, wantYear := "The Third Chapter", "Episode summary", 2026
		if step.pack {
			wantTitle, wantOverview, wantYear = "Season Story", "Season summary", 0
		}
		if facts.Title != wantTitle || facts.Year != wantYear {
			t.Errorf("prepared title/year = %q/%d, want %q/%d", facts.Title, facts.Year, wantTitle, wantYear)
		}
		if facts.Overview != wantOverview {
			t.Errorf("prepared overview = %q, want %q", facts.Overview, wantOverview)
		}
		if i == 2 && (facts.DateMatched || provider.dailyCalls != dailyCalls) {
			t.Error("clearing the episode must not remap it from the source date")
		}
		if facts.Coverage.SeasonKnown != step.pack || facts.Coverage.CompleteSeason {
			t.Errorf("incorrect disc pack coverage: %+v", facts.Coverage)
		}
		ref := api.ReleaseRef{SourcePath: root, Generation: reused.Release.Generation}
		upload, err := restarted.ResolveUploadSubject(t.Context(), api.UploadSubjectInput{Release: ref})
		if err != nil {
			t.Fatal(err)
		}
		if step.pack {
			tv := upload.ProviderMetadata.TVDB
			if tv == nil || len(tv.Episodes) == 0 || tv.EpisodeNumber != 0 || tv.EpisodeName != "" || tv.EpisodeOverview != "" || tv.EpisodeAired != "" {
				t.Errorf("pack must retain the TVDB member list but not selected episode evidence: %+v", tv)
			}
		}
		if strings.Contains(source, ".Part.1.") {
			name := rhd.Profile().Site.BuildName(upload, config.TrackerConfig{})
			if facts.Coverage.Part != "Part.1" || !strings.Contains(name, "Part.1") {
				t.Errorf("source part not preserved in prepared coverage or tracker name: %q/%q (pack=%t)", facts.Coverage.Part, name, step.pack)
			}
		}
		subject := api.NewTrackerValidationSubject(upload, "AITHER")
		failures, err := unit3d.New("AITHER").ValidationPolicy().Check(t.Context(), subject, service.logger)
		if err != nil {
			t.Fatal(err)
		}
		for _, failure := range failures {
			if failure.Rule == "canonical_tv_metadata" {
				t.Errorf("valid TV disc scope rejected: season=%d episode=%d pack=%t", subject.SeasonInt, subject.EpisodeInt, subject.TVPack)
			}
		}
		if i == 2 {
			stale := reused.Release
			stale.Episode.Pack = false
			stale.Compatibility.ContractVersion = "prepared-release-v96-tv-disc-pack-scope"
			if err := repo.CommitPreparedRelease(t.Context(), stale); err != nil {
				t.Fatal(err)
			}
			input.RequirePrepared = true
			_, err := open().Prepare(t.Context(), input)
			failure, ok := api.AsOperationFailure(err)
			if !ok || failure.Code != api.OperationFailureIncompatibleGeneration || failure.Recovery != api.OperationRecoveryReprepare {
				t.Fatalf("expected old pack facts to require reprepare, got %v", err)
			}
			input.RequirePrepared = false
			regenerated, err := open().Prepare(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			if !regenerated.Release.Episode.Pack || regenerated.Release.Episode.Episode != 0 {
				t.Fatalf("regenerated pack scope: %+v", regenerated.Release.Episode)
			}
			if strings.Contains(source, ".Part.1.") {
				manual := prepareCorrectionEvidence(t, module, input, api.ReleaseCorrectionUpdate{
					Mode: api.ReleaseCorrectionUpdatePatch,
					Patch: &api.ReleaseCorrectionPatch{Values: api.ReleaseCorrectionValues{
						ReleaseName: api.ReleaseNameOverrides{EpisodeTitle: new("Owner's title")},
					}},
				})
				if !manual.Release.Episode.Pack || manual.Release.Episode.Title != "Owner's title" {
					t.Errorf("explicit title lost precedence in pack scope: %+v", manual.Release.Episode)
				}
			}
		}
	}
}
