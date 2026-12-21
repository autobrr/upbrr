// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/go-torrent/bencode"
	"github.com/autobrr/go-torrent/metainfo"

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

func TestASCPreflightRequiresIntegrationKey(t *testing.T) {
	t.Parallel()
	resolver := Profile().AuthResolver
	if resolver == nil {
		t.Fatal("ASC upload preflight has no key resolver")
	}
	err := resolver(t.Context(), config.TrackerConfig{}, filepath.Join(t.TempDir(), "upbrr.db"), api.TrackerAuthLoginRequest{})
	failure, ok := errors.AsType[*trackers.AuthResolutionError](err)
	if !ok || !failure.AuthRequired || failure.ConfirmedInvalid {
		t.Fatalf("missing ASC integration key returned %v", err)
	}
}

func TestASCUploadDryRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const stem = "Synthetic.Release.2026.1080p.WEB-DL.DDP5.1.H.264-GRP"
	content, err := bencode.Marshal(metainfo.Info{
		Name:        stem,
		PieceLength: 16384,
		Pieces:      make([]byte, 20),
		Files: []metainfo.FileInfo{
			{Path: []string{stem + ".mkv"}, Length: 1},
			{Path: []string{stem + ".pt-BR.srt"}, Length: 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	torrent := filepath.Join(dir, "synthetic.torrent")
	f, err := os.Create(torrent)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := (&metainfo.MetaInfo{InfoBytes: content}).Write(f)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(dir, "mediainfo.txt")
	reportText := "General\nComplete name : " + filepath.Join(dir, stem+".mkv")
	write(report, reportText)
	if cleaned := ascUploadMediaInfo(reportText); cleaned != "General\nComplete name : "+stem+".mkv" {
		t.Fatal("MediaInfo retained a local path")
	}
	images := make([]api.ScreenshotImage, 0, 2)
	for _, name := range []string{"a.png", "b.png"} {
		path := filepath.Join(dir, name)
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		writeErr := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 1, 1)))
		if err := errors.Join(writeErr, f.Close()); err != nil {
			t.Fatal(err)
		}
		images = append(images, api.ScreenshotImage{Path: path})
	}
	// No poster, overview or genre that ASC knows: ASC reads them from the linked work.
	req := trackers.PreparationInput{
		Intent:        trackers.PreparationIntentDryRun,
		Tracker:       "ASC",
		TrackerConfig: config.TrackerConfig{APIKey: "synthetic-key"},
		Runtime:       trackers.PreparationRuntime{DBPath: filepath.Join(dir, "upbrr.db")},
		Logger:        api.NopLogger{},
		Assets:        &trackers.DescriptionAssets{Screenshots: images},
		Meta: api.UploadSubject{
			SourcePath:        filepath.Join(dir, stem),
			TorrentPath:       torrent,
			MediaInfoTextPath: report,
			Identity:          api.ExternalIdentity{Category: api.CanonicalCategoryMovie, IMDBID: 1234567},
			Release: api.ReleaseInfo{
				Title:      "Synthetic Release",
				Year:       2026,
				Resolution: "1080p",
			},
			Type:       "WEBDL",
			Container:  "mkv",
			Audio:      "DD+ 5.1",
			VideoCodec: "AVC",
			ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{
				Genres:           "Esportes", //nolint:misspell // Portuguese genre name.
				OriginalLanguage: "en",
			}},
		},
	}
	plan, failure := New().Prepare(t.Context(), req)
	if failure != nil {
		t.Fatal(failure)
	}
	preview := plan.DryRun()
	if preview.Status != "ready" || preview.Endpoint != siteURL+ascAPIUploadPath || preview.Payload["category_id"] != "4" ||
		preview.Payload["imdb_id"] != "tt1234567" || preview.Questionnaire != nil || hasForeignImages(preview.Description) ||
		len(preview.Files) != 4 || preview.Files[1].Present || preview.Files[2].Field != apiScreenshotField || preview.Files[3].Field != apiScreenshotField {
		t.Fatalf("unexpected preview: %+v", preview)
	}
	for field := range preview.Payload {
		if strings.HasPrefix(field, "attribute") {
			t.Errorf("upload sent %s, which ASC ignores for films and series", field)
		}
	}
	if !strings.Contains(preview.Description, "Complete name : "+stem+".mkv") || strings.Contains(preview.Description, dir) {
		t.Fatal("generated description did not contain a basename-only MediaInfo report")
	}
	if _, err := plan.Submit(t.Context()); !errors.Is(err, trackers.ErrPlanNotSubmittable) {
		t.Fatalf("dry-run plan was submittable: %v", err)
	}
	preserved, err := metainfo.LoadFromFile(torrent)
	if err != nil || !bytes.Equal(preserved.InfoBytes, content) {
		t.Fatal("dry run changed the torrent payload containing the external subtitle")
	}
	req.Intent, req.ExecutionMode = trackers.PreparationIntentUpload, api.WorkflowExecutionModeDebug
	debug, failure := New().Prepare(t.Context(), req)
	if failure != nil {
		t.Fatal(failure)
	}
	if _, err := debug.Submit(t.Context()); !errors.Is(err, trackers.ErrPlanNotSubmittable) {
		t.Fatalf("debug plan was submittable: %v", err)
	}
	req.ExecutionMode = ""
	req.Intent = trackers.PreparationIntentDryRun

	keyless := req
	keyless.TrackerConfig.APIKey = ""
	blocked, err := prepareDryRun(t.Context(), keyless)
	if err != nil || blocked.Status != "blocked" || !strings.Contains(blocked.Message, "integration key") {
		t.Fatalf("upload without a key: status=%s message=%s err=%v", blocked.Status, blocked.Message, err)
	}

	animeReq := req
	animeReq.Meta.Anime = true
	animeReq.Meta.Identity.IMDBID = 0
	animeSubject := api.NewTrackerValidationSubject(animeReq.Meta, "ASC")
	failures, err := trackers.EvaluatePreparationRules(t.Context(), animeReq, animeSubject, validationPolicy())
	if err != nil || len(failures) != 1 || failures[0].Rule != "required_provider_id" {
		t.Fatalf("anime without a provider ID should fail pre-dupe validation: %+v, err=%v", failures, err)
	}
	registry := trackers.NewRegistry()
	if err := registry.Register(New()); err != nil {
		t.Fatal(err)
	}
	projection, _ := registry.ProjectRelease(t.Context(), animeReq, "", "", "")
	if projection.DupeReady || !slices.ContainsFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
		return decision.Code == "required_provider_id" && decision.Blocking
	}) {
		t.Fatalf("pre-dupe projection should block anime without a provider ID: %+v", projection.PolicyDecisions)
	}
	// An unknown category must block, not fall back to Séries.
	uncategorized := req
	uncategorized.Meta.Identity.Category = api.CanonicalCategoryUnknown
	failures, err = trackers.EvaluatePreparationRules(t.Context(), uncategorized, api.NewTrackerValidationSubject(uncategorized.Meta, "ASC"), validationPolicy())
	if err != nil || len(failures) != 1 || failures[0].Rule != "required_category" {
		t.Fatalf("an unknown category should fail pre-dupe validation: %+v, err=%v", failures, err)
	}
	if got := apiUploadFields(uncategorized.Meta, uncategorized.TrackerConfig, "d", "n", "m"); validateAPIFields(got, 2) != "missing film or series category" {
		t.Fatalf("API fields for an unknown category = %v", got["category_id"])
	}
	filmReq := req
	filmReq.Meta.Identity.IMDBID, filmReq.Meta.Identity.TMDBID = 0, 7654321
	filmSubject := api.NewTrackerValidationSubject(filmReq.Meta, "ASC")
	filmSubject.Type, filmSubject.Source = "ENCODE", "HDDVD"
	failures, err = trackers.EvaluatePreparationRules(t.Context(), filmReq, filmSubject, validationPolicy())
	if err != nil || len(failures) != 0 {
		t.Fatalf("a film with only a TMDB ID should pass pre-dupe validation: %+v, err=%v", failures, err)
	}

	req.Assets = &trackers.DescriptionAssets{Screenshots: images[:1]}
	blocked, err = prepareDryRun(t.Context(), req)
	if err != nil || blocked.Status != "blocked" || !strings.Contains(blocked.Message, "at least 2 local screenshots") {
		t.Fatalf("missing screenshot status=%s message=%s err=%v", blocked.Status, blocked.Message, err)
	}
	req.Assets = &trackers.DescriptionAssets{Screenshots: images}
	if err := os.Remove(images[0].Path); err != nil {
		t.Fatal(err)
	}
	blocked, err = prepareDryRun(t.Context(), req)
	if err != nil || blocked.Status != "blocked" || !strings.Contains(blocked.Message, "cannot open local image") ||
		len(blocked.Files) != 4 || blocked.Files[2].Present || !blocked.Files[3].Present {
		t.Fatalf("missing screenshot preview: %+v, err=%v", blocked.Files, err)
	}
	write(images[0].Path, "not an image")
	blocked, err = prepareDryRun(t.Context(), req)
	if err != nil || blocked.Status != "blocked" || !strings.Contains(blocked.Message, "use JPEG, PNG or WebP") ||
		len(blocked.Files) != 4 || !blocked.Files[2].Present || !blocked.Files[3].Present {
		t.Fatalf("invalid screenshot preview: %+v, err=%v", blocked.Files, err)
	}
}

func TestDefinitionBuildUploadDryRunBlockedWithoutKey(t *testing.T) {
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
			Type:        "WEBDL",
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
	raw := entry.Description
	if overview, season := strings.Index(raw, "Overview"), strings.Index(raw, "Season overview"); season < 0 || overview < season {
		t.Fatalf("ASC preview should contain the required overview after the season section: %s", raw)
	}
	for _, label := range []string{"Details:", "Premiere:", "Episode total: 8"} {
		if !strings.Contains(raw, label) {
			t.Errorf("ASC preview missing %q: %s", label, raw)
		}
	}
	request.Runtime.Description.ItemOptions["seasons"] = config.DescriptionItemOptions{Hidden: true}
	hidden, err := prepareDryRun(t.Context(), request)
	if err != nil || strings.Contains(hidden.Description, "Season overview") || !strings.Contains(hidden.Description, "Overview") {
		t.Fatalf("hiding seasons must retain the required overview: %s, err=%v", hidden.Description, err)
	}
}
