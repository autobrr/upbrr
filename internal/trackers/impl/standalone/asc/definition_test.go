// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func prepareDryRun(ctx context.Context, input trackers.PreparationInput) (api.TrackerDryRunEntry, error) {
	input.Intent = trackers.PreparationIntentDryRun
	plan, failure := New().Prepare(ctx, input)
	if failure != nil {
		return api.TrackerDryRunEntry{}, failure
	}
	return plan.DryRun(), nil
}

const testCookieFileName = "ASC.txt"

func TestDefinitionBuildUploadDryRunBlockedWithoutCookies(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	torrentPath := filepath.Join(tmp, "release.torrent")
	if err := os.WriteFile(torrentPath, []byte("dummy"), 0o600); err != nil {
		t.Fatalf("write torrent: %v", err)
	}

	request := trackers.PreparationInput{
		Tracker: "ASC",
		Meta: api.UploadSubject{
			SourcePath:  filepath.Join(tmp, "series.mkv"),
			TorrentPath: torrentPath,
			Release: api.ReleaseInfo{
				Title:      "Series",
				Year:       2024,
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: "TV", IMDBID: 1234567},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{
					Poster:   "https://img/poster.jpg",
					Overview: "Overview",
					Genres:   "Drama",
					PTBRSeasons: []api.TMDBSeasonSummary{{
						SeasonNumber: 1,
						Overview:     "Season overview",
						AirDate:      "2026-03-14",
						EpisodeCount: new(8),
					}},
				},
				IMDB: &api.IMDBMetadata{IMDbIDText: "tt1234567"},
			},
		},
		Runtime: trackers.PreparationRuntimeFromConfig(config.Config{
			MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(tmp, "ua.db")},
			Description: config.DescriptionSettingsConfig{
				ItemOptions:  map[string]config.DescriptionItemOptions{"plot": {Hidden: true}},
				SectionOrder: config.DescriptionSectionOrder{"seasons", "plot"},
				Labels: map[string]string{
					"asc.synopsis":     "Details",
					"asc.seasonDate":   "Premiere",
					"asc.episodeCount": "Episode total",
				},
			},
		}),
		Logger: api.NopLogger{},
	}
	entry, err := prepareDryRun(t.Context(), request)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if entry.Status != "blocked" {
		t.Fatalf("expected blocked status, got %q", entry.Status)
	}
	raw := entry.Payload["descr"]
	if overview, season := strings.Index(raw, "Overview"), strings.Index(raw, "Season overview"); season < 0 || overview < season {
		t.Fatalf("ASC payload should contain the required overview after the season section: %s", raw)
	}
	for _, label := range []string{"Details:", "Premiere:", "Episode total: 8"} {
		if !strings.Contains(raw, label) {
			t.Errorf("ASC payload missing %q: %s", label, raw)
		}
	}
	request.Runtime.Description.ItemOptions["seasons"] = config.DescriptionItemOptions{Hidden: true}
	hidden, err := prepareDryRun(t.Context(), request)
	if err != nil || strings.Contains(hidden.Payload["descr"], "Season overview") || !strings.Contains(hidden.Payload["descr"], "Overview") {
		t.Fatalf("hiding seasons must retain the required overview: %s, err=%v", hidden.Payload["descr"], err)
	}
}

func TestDefinitionBuildUploadDryRunRejectsMissingQuestionnaireMetadata(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	cookieDir := filepath.Join(tmp, "cookies")
	if err := os.MkdirAll(cookieDir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "# Netscape HTTP Cookie File\n.cliente.amigos-share.club\tTRUE\t/\tTRUE\t0\tsession\tcookievalue\n"
	if err := os.WriteFile(filepath.Join(cookieDir, testCookieFileName), []byte(content), 0o600); err != nil {
		t.Fatalf("write cookie: %v", err)
	}
	torrentPath := filepath.Join(tmp, "release.torrent")
	if err := os.WriteFile(torrentPath, []byte("dummy"), 0o600); err != nil {
		t.Fatalf("write torrent: %v", err)
	}

	_, err := prepareDryRun(context.Background(), trackers.PreparationInput{
		Tracker: "ASC",
		Meta: api.UploadSubject{
			SourcePath:  filepath.Join(tmp, "movie.mkv"),
			TorrentPath: torrentPath,
			Release: api.ReleaseInfo{
				Title:      "Movie",
				Year:       2024,
				Resolution: "1080p",
			},
			Identity: api.ExternalIdentity{Category: "MOVIE", IMDBID: 1234567},
			ProviderMetadata: api.SourceScopedMetadata{
				TMDB: &api.TMDBMetadata{Poster: "https://img/poster.jpg"},
				IMDB: &api.IMDBMetadata{IMDbIDText: "tt1234567"},
			},
		},
		Runtime: trackers.PreparationRuntimeFromConfig(config.Config{
			MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(tmp, "ua.db")},
		}),
		Logger: api.NopLogger{},
	})
	if err == nil || !strings.Contains(err.Error(), "required_genre") {
		t.Fatalf("expected direct dry-run constructibility error, got %v", err)
	}
}

func TestBuildQuestionnaireForMissingMetadata(t *testing.T) {
	t.Parallel()

	questionnaire := buildQuestionnaire(api.UploadSubject{})
	if questionnaire == nil {
		t.Fatal("expected questionnaire")
	}
	if got := len(questionnaire.Fields); got != 2 {
		t.Fatalf("expected 2 questionnaire fields, got %d", got)
	}
}
