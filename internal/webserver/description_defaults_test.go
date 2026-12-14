// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerimpl "github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestDescriptionPreviewLimitLeavesSettingsSaveAvailable(t *testing.T) {
	t.Parallel()
	s := newAuthTestServer(t, filepath.Join(t.TempDir(), "description.db"))
	s.generalLimiter = newFixedWindowLimiter(1, time.Minute)
	mux := http.NewServeMux()
	s.registerAppRoutes(mux)
	active, err := s.sessions.Create("admin", false)
	if err != nil {
		t.Fatal(err)
	}
	const previewPath = "/api/app/PreviewDescriptionDefaults"
	for range 300 {
		if out := serveLegacyRecoveryRequest(t.Context(), t, mux, active, previewPath, "{"); out.Code != http.StatusBadRequest {
			t.Fatalf("preview unexpectedly shared general budget: HTTP %d", out.Code)
		}
	}
	if out := serveLegacyRecoveryRequest(t.Context(), t, mux, active, previewPath, "{"); out.Code != http.StatusTooManyRequests {
		t.Fatalf("preview did not enforce its own budget: HTTP %d", out.Code)
	}
	if out := serveLegacyRecoveryRequest(t.Context(), t, mux, active, "/api/app/SaveConfig", "{"); out.Code != http.StatusBadRequest {
		t.Fatalf("settings save could not reach request validation: HTTP %d", out.Code)
	}
}

func TestDescriptionDefaultsUsesConfiguredRenderersAndDraftWithoutLiveResources(t *testing.T) {
	t.Parallel()

	s := newAuthTestServer(t, filepath.Join(t.TempDir(), "description.db"))
	s.backend.cfg = config.Config{Trackers: config.TrackersConfig{
		DefaultTrackers: config.CSVList{"RHD"},
		Trackers: map[string]config.TrackerConfig{
			"AITHER": {APIKey: "fake-api-key"},
			"PTP":    {Username: "fake-user"},
		},
	}}
	mux := http.NewServeMux()
	s.registerAppRoutes(mux)
	active, err := s.sessions.Create("admin", false)
	if err != nil {
		t.Fatal(err)
	}
	const catalogPath = "/api/app/ListDescriptionDefaultsTrackers"
	const previewPath = "/api/app/PreviewDescriptionDefaults"
	list := func() []descriptionDefaultsTracker {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, catalogPath, nil)
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: active.ID})
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, request)
		var choices []descriptionDefaultsTracker
		if err := json.NewDecoder(out.Body).Decode(&choices); err != nil || out.Code != http.StatusOK {
			t.Fatalf("sample catalog: status=%d decode=%v", out.Code, err)
		}
		return choices
	}
	choices := list()
	if len(choices) != 2 ||
		!slices.ContainsFunc(choices, func(entry descriptionDefaultsTracker) bool { return entry.Name == "AITHER" && len(entry.Items) > 0 }) ||
		!slices.ContainsFunc(choices, func(entry descriptionDefaultsTracker) bool { return entry.Name == "PTP" && len(entry.Items) > 0 }) {
		t.Fatalf("sample trackers must be configured, not merely default: %#v", choices)
	}
	render := func(tracker string, wantStatus int) string {
		t.Helper()
		data, err := json.Marshal(descriptionDefaultsRequest{
			Tracker: tracker,
			Draft: config.DescriptionSettingsConfig{
				TrackerSectionOrders: map[string]config.DescriptionSectionOrder{
					"AITHER": {"screenshots", "kept", "template", config.DescriptionHDRPlots, config.DescriptionAudioPlots},
				},
				ScreensPerRow:           "0002",
				AudioPlotsLabel:         "Audio tracks",
				HDRPlotsLabel:           "HDR measurements",
				CustomDescriptionHeader: "[b]Draft introduction[/b][img]https://outside.invalid/test.png[/img]",
				Labels: map[string]string{
					"comparison.heading": "Original and encode",
					"aither.hdr_plots":   "HDR evidence",
				},
				ItemOptions: map[string]config.DescriptionItemOptions{
					"mediainfo": {Hidden: true}, // Required evidence must still be emitted.
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		out := serveLegacyRecoveryRequest(t.Context(), t, mux, active, previewPath, string(data))
		if out.Code != wantStatus {
			t.Fatalf("%s preview status = %d, want %d, body %s", tracker, out.Code, wantStatus, out.Body.String())
		}
		if wantStatus != http.StatusOK {
			return ""
		}
		var result string
		if err := json.NewDecoder(out.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}

	unit, ptp := render("AITHER", http.StatusOK), render("PTP", http.StatusOK)
	if hdr := strings.Index(unit, "HDR evidence"); hdr < 0 || hdr >= strings.Index(unit, "Audio tracks") {
		t.Fatal("AITHER preview must show its HDR override before the global audio heading")
	}
	if audio := strings.Index(ptp, "Audio tracks"); audio < 0 || audio >= strings.Index(ptp, "HDR measurements") ||
		strings.Contains(ptp, "HDR evidence") {
		t.Fatal("PTP preview must use both global headings in its default order")
	}
	for name, rendered := range map[string]string{"AITHER": unit, "PTP": ptp} {
		if !strings.Contains(rendered, "Audio tracks") || !strings.Contains(rendered, "data:image/svg+xml;base64,") ||
			!strings.Contains(rendered, "Original and encode") {
			t.Fatalf("%s did not include the draft heading and offline asset", name)
		}
		if strings.Contains(rendered, "href=") || strings.Contains(rendered, "https://outside.invalid") ||
			strings.Contains(rendered, "src=\"https:") {
			t.Fatalf("%s preview retained a live URL", name)
		}
	}
	for name, rendered := range map[string]string{"AITHER": unit, "PTP": ptp} {
		img, notes := strings.Index(rendered, "<img"), strings.Index(rendered, "Sample release notes")
		if img < 0 || notes < 0 || (img < notes) != (name == "AITHER") {
			t.Fatalf("%s preview rendered the wrong order", name)
		}
	}
	if !strings.Contains(unit, "Draft introduction") || strings.Contains(ptp, "Draft introduction") ||
		!strings.Contains(ptp, "Matroska") {
		t.Fatal("preview did not use the selected tracker's renderer")
	}
	if got := s.backend.currentConfig().Description.AudioPlotsLabel; got != "" {
		t.Fatalf("preview changed saved settings: %q", got)
	}
	render("RHD", http.StatusNotFound)

	s.backend.cfg.Trackers.Trackers = nil
	if choices := list(); choices == nil || len(choices) > 0 {
		t.Fatalf("empty configured state = %#v", choices)
	}
}

func TestDescriptionSampleWiringCoversRegisteredDescriptionModes(t *testing.T) {
	t.Parallel()
	registry, err := trackerimpl.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, tracker := range registry.Names() {
		mode, _ := registry.LookupUploadContentMode(tracker)
		if !mode.UsesDescription() {
			continue
		}
		t.Run(tracker, func(t *testing.T) {
			def, _ := registry.Lookup(tracker)
			renderer, ok := def.(trackers.DescriptionSampleRenderer)
			if !ok {
				t.Fatal("description mode requires a sample renderer and declared items")
			}
			layout := renderer.DescriptionLayout(config.TrackerConfig{})
			if len(layout) == 0 {
				t.Fatal("description mode requires declared items")
			}
			for _, item := range layout {
				if tracker == "ASC" && item.ID == "plot" && !item.Required {
					t.Error("ASC overview must be required")
				}
				if tracker == "OE" && (item.ID == "logo" || slices.Contains(item.Fields, "ThumbnailSize")) ||
					tracker == "AITHER" && slices.Contains(item.Fields, "ThumbnailSize") ||
					tracker == "ACM" && slices.Contains(item.Fields, "ScreensPerRow") ||
					tracker == "ANT" && slices.Contains(item.Fields, "BlurayImageSize") ||
					tracker == "SPD" && slices.Contains(item.Fields, "LogoSize") {
					t.Errorf("layout advertises a field overridden by the tracker: %+v", item)
				}
			}
			if tracker == "TL" {
				rehost := renderer.DescriptionLayout(config.TrackerConfig{ImgRehost: true})
				for _, item := range rehost {
					if item.ID == "disc_menu" || slices.Contains(item.Fields, "ScreenshotHeader") {
						t.Errorf("TL native rehosting advertised an unavailable control: %+v", item)
					}
				}
			}
			for _, kind := range []string{"movie", "episode", "dvd", "bluray"} {
				site := config.TrackerConfig{}
				if tracker == "TVC" {
					site.ImageCount = 4
				}
				sample, images, ok := buildDescriptionSample(kind, site.ImageCount)
				if !ok {
					t.Fatalf("sample %q not configured", kind)
				}
				defaults := config.DescriptionSettingsConfig{}
				if kind == "movie" {
					movable := slices.ContainsFunc(layout, func(item trackers.DescriptionLayoutItem) bool { return item.ID == config.DescriptionAudioPlots })
					if movable || tracker == "CZT" || tracker == "BHDTV" {
						defaults.AudioPlotsLabel = "Custom audio heading"
						defaults.HDRPlotsLabel = "Custom HDR heading"
					}
					if movable {
						defaults.SectionOrder = config.DescriptionSectionOrder{config.DescriptionHDRPlots, config.DescriptionAudioPlots}
					}
					switch tracker {
					case "AR":
						defaults.Labels = map[string]string{"ar.links": "Sample provider links", "ar.trailer": "Sample trailer"}
					case "ASC":
						defaults.Labels = map[string]string{
							"asc.production": "Sample studios",
							"asc.runtime":    "Custom runtime",
							"asc.origin":     "Custom country",
							"asc.released":   "Custom date",
						}
					case "SPD":
						defaults.AddLogo = true
					case "TVC":
						defaults.ScreenshotLabel = "Sample frames"
					}
				}
				if kind == "episode" {
					switch tracker {
					case "ASC":
						season := slices.IndexFunc(layout, func(item trackers.DescriptionLayoutItem) bool { return item.ID == "seasons" })
						if season < 1 || season+1 >= len(layout) || layout[season-1].ID != "cast" || layout[season+1].ID != "ratings" {
							t.Fatal("ASC seasons must be offered between cast and ratings")
						}
						defaults.Labels = map[string]string{"asc.episode": "Custom episode heading"}
						for _, label := range layout[season].Labels {
							defaults.Labels[label.Key] = "Custom season " + label.Default
						}
						if len(defaults.Labels) != 4 {
							t.Fatal("ASC seasons must expose the synopsis, date, and episode count labels")
						}
					case "IS":
						defaults.Labels = map[string]string{"is.episodeTitle": "Custom episode title", "is.episodeOverview": "Custom episode overview"}
					}
				}
				if tracker == "BJS" && kind == "dvd" {
					defaults.Labels = map[string]string{"bjs.dvdReport": "Custom DVD report"}
				}
				if tracker == "BJS" && kind == "bluray" {
					defaults.Labels = map[string]string{"bjs.blurayReport": "Custom Blu-ray report"}
				}
				if tracker == "HDB" && kind == "dvd" {
					defaults.VOBReportLabel = "Custom VOB report"
				}
				raw, err := renderer.RenderDescriptionSample(t.Context(), sample, defaults, site)
				if err != nil || strings.TrimSpace(raw) == "" {
					t.Errorf("sample %q has no description: %v", kind, err)
				}
				if tracker == "BHD" && kind == "bluray" && strings.Contains(raw, "[spoiler=BDINFO]") {
					t.Error("BHD preview must not inline the primary Blu-ray report")
				}
				if (tracker == "BJS" || tracker == "PTS") && kind == "dvd" &&
					(!strings.Contains(raw, "Format : DVD Video") || strings.Contains(raw, "Format : AC-3")) {
					t.Errorf("%s DVD preview must render the primary IFO report", tracker)
				}
				if tracker == "ASC" && kind == "episode" && !strings.Contains(raw, "Signals at Sea") {
					t.Error("ASC TV preview must use the prepared episode metadata")
				}
				if tracker == "ASC" && kind == "movie" && (!strings.Contains(raw, "Mara Vale") || !strings.Contains(raw, "7.5/10")) {
					t.Error("ASC movie preview must include prepared cast and rating metadata")
				}
				if defaults.VOBReportLabel != "" && !strings.Contains(description.RenderSample(raw, images), "Custom VOB report") {
					t.Error("HDB DVD preview must use the configured VOB heading")
				}
				if tracker == "HDB" && kind == "episode" && !strings.Contains(raw, "This release is sourced from Sample Stream") {
					t.Error("HDB episode preview must show the web source notice")
				}
				if defaults.ScreenshotLabel != "" && (!strings.Contains(raw, defaults.ScreenshotLabel) || !strings.Contains(raw, "frame-4.png")) {
					t.Error("TVC movie preview must show the configured gallery heading and screenshot count")
				}
				if tracker == "TL" && kind == "movie" && !strings.Contains(description.RenderSample(raw, images), "max-width: min(100%, 350px)") {
					t.Error("TL preview lost its screenshot sizing")
				}
				if defaults.AudioPlotsLabel != "" {
					hdr, audio := strings.Index(raw, defaults.HDRPlotsLabel), strings.Index(raw, defaults.AudioPlotsLabel)
					if hdr < 0 || audio < 0 {
						t.Error("tracker formatting must retain both analysis headings")
					}
					switch tracker {
					case "CZT", "BHDTV":
						if audio >= hdr || hdr >= strings.Index(raw, "[spoiler=source_comparisons]") {
							t.Error("relabeling moved analysis away from its original position in the retained text")
						}
					case "DC", "HDS", "TL":
						if !strings.Contains(raw, "[b]Custom audio heading[/b]") || !strings.Contains(raw, "[b]Custom HDR heading[/b]") {
							t.Error("tracker formatting removed a configured visible analysis heading")
						}
					}
					if len(defaults.SectionOrder) != 0 && audio <= hdr {
						t.Error("tracker formatting must reorder both analysis headings")
					}
				}
				for _, text := range defaults.Labels {
					if !strings.Contains(raw, text) {
						t.Errorf("sample did not render the edited heading %q", text)
					}
				}
				if defaults.AddLogo && !strings.Contains(raw, "[img]https://description-sample.invalid/logo.png[/img]") {
					t.Error("SPD preview did not render the sample logo URL")
				}
				if tracker == "PTP" {
					if kind == "dvd" && (!strings.Contains(raw, "MPEG Video") || !strings.Contains(raw, "DVD Video") || strings.Count(raw, "[mediainfo]") != 2) {
						t.Error("PTP DVD preview must render both IFO and VOB evidence")
					}
					if kind == "bluray" && !strings.Contains(raw, "00001.MPLS") {
						t.Error("PTP Blu-ray preview must render playlist evidence")
					}
				}
			}
		})
	}
}

func TestStandaloneDescriptionRegenerationRemovesRenamedAnalysis(t *testing.T) {
	t.Parallel()
	registry := trackerimpl.MustNewRegistry()
	sample, _, _ := buildDescriptionSample("movie", 3)
	defaults := config.DescriptionSettingsConfig{
		AudioPlotsLabel: "Previous audio evidence",
		HDRPlotsLabel:   "Previous HDR evidence",
	}
	for _, name := range []string{"BHD", "BHDTV", "CZT", "GPW", "IS", "TVC"} {
		t.Run(name, func(t *testing.T) {
			def, _ := registry.Lookup(name)
			renderer, ok := def.(trackers.DescriptionSampleRenderer)
			if !ok {
				t.Fatal("tracker does not provide a description sample")
			}
			previous, err := renderer.RenderDescriptionSample(t.Context(), sample, defaults, config.TrackerConfig{})
			if err != nil || !strings.Contains(previous, "audio.png") || !strings.Contains(previous, "hdr.png") {
				t.Fatalf("original analysis is missing: %v", err)
			}
			subject := api.UploadSubject{
				SourcePath:          filepath.Join(t.TempDir(), "Synthetic.Release.mkv"),
				DescriptionOverride: previous,
				ExactMedia:          &api.ExactMediaAssets{},
			}
			assets, err := trackers.ResolveDescriptionAssets(t.Context(), name, subject, nil, api.NopLogger{}, registry)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(assets.Description, "Sample release notes") ||
				strings.Contains(assets.Description, "audio.png") || strings.Contains(assets.Description, "hdr.png") {
				t.Fatal("regeneration retained deselected analysis or lost the release notes")
			}
		})
	}
}
