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

const testCookieFileName = "ASC.txt"

func TestASCPreflightRequiresImportedSession(t *testing.T) {
	t.Parallel()
	resolver := Profile().AuthResolver
	if resolver == nil {
		t.Fatal("ASC upload preflight has no session resolver")
	}
	err := resolver(t.Context(), config.TrackerConfig{}, filepath.Join(t.TempDir(), "upbrr.db"), api.TrackerAuthLoginRequest{})
	failure, ok := errors.AsType[*trackers.AuthResolutionError](err)
	if !ok || !failure.AuthRequired || failure.ConfirmedInvalid {
		t.Fatalf("missing ASC cookies returned %v", err)
	}
}

func TestASCPreflightPreservesCookieStorageError(t *testing.T) {
	t.Parallel()
	blockedDir := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blockedDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := resolveAuthSession(t.Context(), config.TrackerConfig{}, filepath.Join(blockedDir, "upbrr.db"), api.TrackerAuthLoginRequest{})
	failure, ok := errors.AsType[*trackers.AuthResolutionError](err)
	if !ok || !failure.Transient || failure.AuthRequired {
		t.Fatalf("ASC storage failure returned %v", err)
	}
	joined, ok := errors.AsType[interface {
		error
		Unwrap() []error
	}](err)
	if !ok || len(joined.Unwrap()) != 2 {
		t.Fatal("ASC resolution and storage errors must remain separately visible")
	}
	if _, ok := errors.AsType[*os.PathError](joined.Unwrap()[1]); !ok {
		t.Fatal("ASC storage failure lost its filesystem cause")
	}
}

func TestASCMigratedUploadDryRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cookieDir := filepath.Join(dir, "cookies")
	if err := os.Mkdir(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(cookieDir, testCookieFileName), "amigos-share.club\tFALSE\t/\tTRUE\t0\tasc-session\tsynthetic\n")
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
	req := trackers.PreparationInput{
		Intent:  trackers.PreparationIntentDryRun,
		Tracker: "ASC",
		Runtime: trackers.PreparationRuntime{DBPath: filepath.Join(dir, "upbrr.db")},
		Logger:  api.NopLogger{},
		Assets:  &trackers.DescriptionAssets{Screenshots: images},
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
				Poster:           "https://image.tmdb.org/t/p/original/synthetic.jpg",
				Overview:         "Synthetic overview",
				Genres:           "Drama",
				OriginalLanguage: "en",
			}},
		},
	}
	plan, failure := New().Prepare(t.Context(), req)
	if failure != nil {
		t.Fatal(failure)
	}
	preview := plan.DryRun()
	if preview.Status != "ready" || preview.Endpoint != "https://amigos-share.club/torrents" ||
		preview.Payload["category_id"] != "4" || len(preview.Files) != 4 || hasForeignImages(preview.Description) {
		t.Fatalf("unexpected preview status=%s message=%s files=%d", preview.Status, preview.Message, len(preview.Files))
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
	req.TrackerConfig.APIKey = "synthetic-key"
	// The integration key replaces the browser session, and ASC reads genres,
	// quality and the poster from the MediaInfo report and the linked work.
	cookieFile := filepath.Join(cookieDir, testCookieFileName)
	if err := os.Remove(cookieFile); err != nil {
		t.Fatal(err)
	}
	req.Meta.ProviderMetadata.TMDB.Genres = "Esportes" //nolint:misspell // Portuguese genre name.
	req.Meta.ProviderMetadata.TMDB.Poster = ""
	req.Meta.ProviderMetadata.TMDB.Overview = ""
	apiPlan, apiFailure := New().Prepare(t.Context(), req)
	if apiFailure != nil {
		t.Fatal(apiFailure)
	}
	apiPreview := apiPlan.DryRun()
	if apiPreview.Status != "ready" || apiPreview.Endpoint != siteURL+ascAPIUploadPath || apiPreview.Payload["imdb_id"] != "tt1234567" ||
		len(apiPreview.Files) != 4 || apiPreview.Files[1].Present || apiPreview.Files[2].Field != apiScreenshotField || apiPreview.Files[3].Field != apiScreenshotField {
		t.Fatalf("unexpected API preview: %+v", apiPreview)
	}
	for field := range apiPreview.Payload {
		if strings.HasPrefix(field, "attributes") {
			t.Errorf("API upload sent %s, which ASC ignores for films and series", field)
		}
	}
	if apiPreview.Questionnaire != nil && slices.ContainsFunc(apiPreview.Questionnaire.Fields, func(field api.TrackerQuestionnaireField) bool {
		return field.Key == "genre"
	}) {
		t.Fatalf("API dry run asked for genres: %+v", apiPreview.Questionnaire)
	}
	if _, err := apiPlan.Submit(t.Context()); !errors.Is(err, trackers.ErrPlanNotSubmittable) {
		t.Fatalf("API dry-run plan was submittable: %v", err)
	}
	write(cookieFile, "amigos-share.club\tFALSE\t/\tTRUE\t0\tasc-session\tsynthetic\n")
	req.Meta.ProviderMetadata.TMDB.Poster = "https://image.tmdb.org/t/p/original/synthetic.jpg"
	req.Meta.ProviderMetadata.TMDB.Overview = "Synthetic overview"
	req.Meta.ProviderMetadata.TMDB.Genres = "Drama"
	animeReq := req
	animeReq.Meta.Anime = true
	animeReq.Meta.Identity.IMDBID = 0
	animeSubject := api.NewTrackerValidationSubject(animeReq.Meta, "ASC")
	failures, err := trackers.EvaluatePreparationRules(t.Context(), animeReq, animeSubject, validationPolicy())
	if err != nil || len(failures) != 1 || failures[0].Rule != "required_provider_id" {
		t.Fatalf("API anime without a provider ID should fail pre-dupe validation: %+v, err=%v", failures, err)
	}
	registry := trackers.NewRegistry()
	if err := registry.Register(New()); err != nil {
		t.Fatal(err)
	}
	projection, _ := registry.ProjectRelease(t.Context(), animeReq, "", "", "")
	if projection.DupeReady || !slices.ContainsFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
		return decision.Code == "required_provider_id" && decision.Blocking
	}) {
		t.Fatalf("pre-dupe projection should block anime without an API provider ID: %+v", projection.PolicyDecisions)
	}
	animeReq.TrackerConfig.APIKey = ""
	failures, err = trackers.EvaluatePreparationRules(t.Context(), animeReq, animeSubject, validationPolicy())
	if err != nil || len(failures) != 0 {
		t.Fatalf("browser anime should still allow a missing provider ID: %+v, err=%v", failures, err)
	}
	filmReq := req
	filmReq.Meta.Identity.IMDBID, filmReq.Meta.Identity.TMDBID = 0, 7654321
	filmSubject := api.NewTrackerValidationSubject(filmReq.Meta, "ASC")
	failures, err = trackers.EvaluatePreparationRules(t.Context(), filmReq, filmSubject, validationPolicy())
	if err != nil || len(failures) != 0 {
		t.Fatalf("API film with only a TMDB ID should pass pre-dupe validation: %+v, err=%v", failures, err)
	}
	filmReq.TrackerConfig.APIKey = ""
	failures, err = trackers.EvaluatePreparationRules(t.Context(), filmReq, filmSubject, validationPolicy())
	if err != nil || !slices.ContainsFunc(failures, func(failure api.RuleFailure) bool { return failure.Rule == "required_provider_id" }) {
		t.Fatalf("browser film without an IMDb ID should still fail pre-dupe validation: %+v, err=%v", failures, err)
	}
	req.TrackerConfig.APIKey = ""
	req.Assets = &trackers.DescriptionAssets{Screenshots: images[:1]}
	blocked, err := prepareDryRun(t.Context(), req)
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

	subject := api.NewTrackerValidationSubject(req.Meta, "ASC")
	subject.Type, subject.Source = "ENCODE", "HDDVD"
	failures, err = validationPolicy().Check(t.Context(), subject, api.NopLogger{})
	if err != nil || len(failures) != 1 || failures[0].Rule != "required_quality" || failures[0].Disposition != api.RuleDispositionStrict {
		t.Fatalf("unsupported encode pre-dupe result: %+v, err=%v", failures, err)
	}
	subject.Source = "DVD"
	failures, err = validationPolicy().Check(t.Context(), subject, api.NopLogger{})
	if err != nil || len(failures) != 0 {
		t.Fatalf("supported encode pre-dupe result: %+v, err=%v", failures, err)
	}
}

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
			Type:        "WEBDL",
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

	questionnaire := buildQuestionnaire(api.UploadSubject{}, false)
	if questionnaire == nil {
		t.Fatal("expected questionnaire")
	}
	if got := len(questionnaire.Fields); got != 2 {
		t.Fatalf("expected 2 questionnaire fields, got %d", got)
	}
}
