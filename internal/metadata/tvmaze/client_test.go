// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package tvmaze

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/autobrr/upbrr/internal/metadata/evidence"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestSearchAutoSelect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/lookup/shows", func(w http.ResponseWriter, r *http.Request) {
		query, _ := url.ParseQuery(r.URL.RawQuery)
		if query.Get("thetvdb") == "999" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":        55,
				"name":      "Example Show",
				"premiered": "2021-01-01",
				"externals": map[string]any{"thetvdb": 999, "imdb": "tt000055"},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/search/shows", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"show": map[string]any{
				"id":        55,
				"name":      "Example Show",
				"premiered": "2021-01-01",
				"externals": map[string]any{"thetvdb": 999, "imdb": "tt000055"},
			},
		}})
	})
	mux.HandleFunc("/shows/55/images", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"type": "poster", "resolutions": map[string]any{"original": map[string]any{"url": "poster.jpg"}}},
			{"type": "background", "resolutions": map[string]any{
				"original": map[string]any{"url": "backdrop.jpg"},
				"medium":   map[string]any{"url": "backdrop-medium.jpg"},
			}},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	result, err := client.Search(context.Background(), SearchInput{
		Filename: "Example Show",
		TVDBID:   "999",
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if result.SelectedID != 55 {
		t.Fatalf("expected selected ID 55, got %d", result.SelectedID)
	}
	if len(result.Candidates) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(result.Candidates))
	}
	if result.TVDBID != 999 {
		t.Fatalf("expected TVDBID 999, got %d", result.TVDBID)
	}
	if !result.Candidates[0].BackdropLookupAttempted ||
		result.Candidates[0].Backdrop.Original != "backdrop.jpg" || result.Candidates[0].Backdrop.Medium != "backdrop-medium.jpg" {
		t.Fatalf("expected selected show backdrop sizes, got %#v", result.Candidates[0].Backdrop)
	}
}

func TestEpisodeFallbackByDate(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/shows/55/episodebynumber", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/shows/55/episodesbydate", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"name":    "Pilot",
			"summary": "<p>Episode summary</p>",
			"season":  1,
			"number":  1,
			"airdate": "2020-01-01",
			"runtime": 50,
			"image":   map[string]any{"original": "ep.jpg", "medium": "epm.jpg"},
			"_links": map[string]any{
				"show": map[string]any{"href": muxURL(r, "/shows/55"), "name": "Example Show"},
			},
		}})
	})
	mux.HandleFunc("/shows/55", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name":    "Example Show",
			"summary": "<p>Series summary</p>",
			"image":   map[string]any{"original": "show.jpg", "medium": "showm.jpg"},
		})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	ctx := EpisodeLookupContext{ManualDate: "2020-01-01"}
	data, err := client.GetEpisodeByNumber(context.Background(), 55, 1, 1, ctx)
	if err != nil {
		t.Fatalf("episode lookup failed: %v", err)
	}
	if data.EpisodeName != "Pilot" {
		t.Fatalf("expected Pilot, got %q", data.EpisodeName)
	}
	if data.SeriesName != "Example Show" {
		t.Fatalf("expected series name, got %q", data.SeriesName)
	}
	if data.Overview != "Episode summary" {
		t.Fatalf("expected cleaned overview, got %q", data.Overview)
	}
	if data.SeriesOverview != "Series summary" {
		t.Fatalf("expected cleaned series overview, got %q", data.SeriesOverview)
	}
}

func TestSearchManualIDLoadsExternalIDs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/shows/55", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":        55,
			"name":      "Example Show",
			"premiered": "2021-01-01",
			"externals": map[string]any{"thetvdb": 999, "imdb": "tt1234567"},
		})
	})
	mux.HandleFunc("/shows/55/images", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"type":        "background",
			"resolutions": map[string]any{"medium": map[string]any{"url": "backdrop-medium.jpg"}},
		}})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	result, err := client.Search(context.Background(), SearchInput{ManualID: 55})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if result.SelectedID != 55 {
		t.Fatalf("expected selected ID 55, got %d", result.SelectedID)
	}
	if result.IMDBID != 1234567 {
		t.Fatalf("expected imdb id 1234567, got %d", result.IMDBID)
	}
	if result.TVDBID != 999 {
		t.Fatalf("expected tvdb id 999, got %d", result.TVDBID)
	}
	if len(result.Candidates) != 1 || !result.Candidates[0].BackdropLookupAttempted ||
		result.Candidates[0].Backdrop.Medium != "backdrop-medium.jpg" {
		t.Fatalf("expected manual show backdrop from medium-only artwork, got %#v", result.Candidates)
	}
}

func TestSearchRetriesBackdropAfterArtworkFailure(t *testing.T) {
	imageCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/shows/55", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 55, "name": "Example Show"})
	})
	mux.HandleFunc("/shows/55/images", func(w http.ResponseWriter, _ *http.Request) {
		imageCalls++
		if imageCalls == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"type": "background",
			"resolutions": map[string]any{
				"original": map[string]any{"url": "backdrop.jpg"},
			},
		}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL
	first, err := client.Search(t.Context(), SearchInput{ManualID: 55})
	if err != nil {
		t.Fatalf("search after artwork failure: %v", err)
	}
	if len(first.Candidates) != 1 || first.Candidates[0].BackdropLookupAttempted {
		t.Fatalf("failed artwork lookup must remain retryable, got %#v", first.Candidates)
	}
	second, err := client.Search(t.Context(), SearchInput{ManualID: 55})
	if err != nil {
		t.Fatalf("retry show artwork: %v", err)
	}
	if len(second.Candidates) != 1 || !second.Candidates[0].BackdropLookupAttempted ||
		second.Candidates[0].Backdrop.Original != "backdrop.jpg" || imageCalls != 2 {
		t.Fatalf("expected successful backdrop retry, calls=%d candidates=%#v", imageCalls, second.Candidates)
	}
}

func TestSearchStrictIDOnlySkipsNameFallback(t *testing.T) {
	searchCalls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/lookup/shows", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/search/shows", func(w http.ResponseWriter, _ *http.Request) {
		searchCalls++
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	})

	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	result, err := client.Search(context.Background(), SearchInput{
		Filename:     "Example Show",
		TVDBID:       "999",
		StrictIDOnly: true,
	})
	if err != nil {
		t.Fatalf("search failed: %v", err)
	}
	if result.SelectedID != 0 {
		t.Fatalf("expected no selected id in strict mode, got %d", result.SelectedID)
	}
	if searchCalls != 0 {
		t.Fatalf("expected strict id mode to skip name fallback, got %d search calls", searchCalls)
	}
}

func TestGetEpisodeByNumberParsesAirStamp(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/shows/77/episodebynumber", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("number") {
		case "10":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":     "Season Finale",
				"season":   1,
				"number":   10,
				"airdate":  "2026-05-19",
				"airstamp": "2026-05-20T01:00:00+00:00",
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name":    "Date Only",
				"season":  1,
				"number":  9,
				"airdate": "2026-05-12",
			})
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	withStamp, err := client.GetEpisodeByNumber(t.Context(), 77, 1, 10, EpisodeLookupContext{})
	if err != nil {
		t.Fatalf("episode with airstamp: %v", err)
	}
	if withStamp.AirDate != "2026-05-19" || withStamp.AirStamp != "2026-05-20T01:00:00+00:00" {
		t.Fatalf("parsed episode = %#v", withStamp)
	}

	withoutStamp, err := client.GetEpisodeByNumber(t.Context(), 77, 1, 9, EpisodeLookupContext{})
	if err != nil {
		t.Fatalf("episode without airstamp: %v", err)
	}
	if withoutStamp.AirDate != "2026-05-12" || withoutStamp.AirStamp != "" {
		t.Fatalf("date-only episode = %#v", withoutStamp)
	}
}

func TestEpisodeEvidenceRecollectsLegacyRecordWithoutAirStamp(t *testing.T) {
	var byNumberCalls, byDateCalls atomic.Int32
	episodePayload := map[string]any{
		"name":     "Season Finale",
		"season":   1,
		"number":   10,
		"airdate":  "2026-05-19",
		"airstamp": "2026-05-20T01:00:00+00:00",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/shows/77/episodebynumber", func(w http.ResponseWriter, _ *http.Request) {
		byNumberCalls.Add(1)
		_ = json.NewEncoder(w).Encode(episodePayload)
	})
	mux.HandleFunc("/shows/77/episodesbydate", func(w http.ResponseWriter, _ *http.Request) {
		byDateCalls.Add(1)
		_ = json.NewEncoder(w).Encode([]map[string]any{episodePayload})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	repo, err := db.OpenContext(t.Context(), filepath.Join(t.TempDir(), "tvmaze.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	if err := repo.MigrateContext(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, scope := evidence.WithScope(t.Context(), repo, filepath.Join(t.TempDir(), "Example.Series.S01E10.1080p-GRP.mkv"), "fingerprint", api.ExternalFreshnessReuse, api.NopLogger{})
	client := NewClient(server.Client(), api.NopLogger{})
	client.baseURL = server.URL

	// Seed legacy "provider.tvmaze" evidence written before episodeResponse included Airstamp.
	legacyEp := episodeResponse{
		Name:    "Season Finale",
		Season:  1,
		Number:  10,
		Airdate: "2026-05-19",
	}
	numberParams := url.Values{"season": {"1"}, "number": {"10"}}
	if err := evidence.JSON(ctx, "provider.tvmaze", []any{client.baseURL + "/shows/77/episodebynumber", numberParams.Encode()}, &legacyEp, errNotFound, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	legacyList := []episodeResponse{legacyEp}
	dateParams := url.Values{"date": {"2026-05-19"}}
	if err := evidence.JSON(ctx, "provider.tvmaze", []any{client.baseURL + "/shows/77/episodesbydate", dateParams.Encode()}, &legacyList, errNotFound, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		ep, err := client.GetEpisodeByNumber(ctx, 77, 1, 10, EpisodeLookupContext{})
		if err != nil {
			t.Fatal(err)
		}
		if byNumberCalls.Load() != 1 || ep.AirStamp != "2026-05-20T01:00:00+00:00" {
			t.Fatalf("episodebynumber calls=%d airstamp=%q", byNumberCalls.Load(), ep.AirStamp)
		}
		epByDate, err := client.GetEpisodeByDate(ctx, 77, "2026-05-19")
		if err != nil {
			t.Fatal(err)
		}
		if byDateCalls.Load() != 1 || epByDate.AirStamp != "2026-05-20T01:00:00+00:00" {
			t.Fatalf("episodesbydate calls=%d airstamp=%q", byDateCalls.Load(), epByDate.AirStamp)
		}
	}
	if err := scope.Err(); err != nil {
		t.Fatal(err)
	}
}

func muxURL(r *http.Request, path string) string {
	return "http://" + r.Host + path
}
