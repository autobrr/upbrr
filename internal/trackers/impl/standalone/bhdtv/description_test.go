// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bhdtv

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestBuildDescriptionLinksHostedThumbnail(t *testing.T) {
	t.Parallel()
	assets := trackers.DescriptionAssets{Screenshots: []api.ScreenshotImage{{
		ImgURL: "https://images.example.invalid/thumb.png",
		RawURL: "https://images.example.invalid/full.png",
		WebURL: "https://images.example.invalid/page",
	}}}
	want := "[url=https://images.example.invalid/page][img]https://images.example.invalid/thumb.png[/img][/url]"
	if got := buildDescription(assets, config.DescriptionSettingsConfig{}); got != want {
		t.Fatalf("description = %q, want %q", got, want)
	}
}

func TestBuildDescriptionKeepsReorderedAnalysisReplaceable(t *testing.T) {
	const screenshot = "https://images.example.invalid/screenshot.png"
	assets := trackers.DescriptionAssets{
		Description: "[spoiler=Audio Plots][img]https://images.example.invalid/old-audio.png[/img][/spoiler]\n\n" +
			"[spoiler=HDR plots][img]https://images.example.invalid/old-hdr.png[/img][/spoiler]",
		Screenshots: []api.ScreenshotImage{{RawURL: screenshot}},
	}
	defaults := config.DescriptionSettingsConfig{
		AudioPlotsLabel: "Audio evidence",
		HDRPlotsLabel:   "HDR evidence",
		SectionOrder:    config.DescriptionSectionOrder{"screenshots", "kept"},
	}
	first := buildDescription(assets, defaults)
	gallery := "[url=" + screenshot + "][img]" + screenshot + "[/img][/url]"
	if !strings.HasPrefix(first, gallery) || !strings.Contains(first, "Audio evidence") || !strings.Contains(first, "HDR evidence") {
		t.Fatalf("first description must show the gallery before both renamed plots: %q", first)
	}
	if got := strings.TrimSpace(description.RemoveMarkedGeneratedSpoilers(first)); got != gallery {
		t.Fatalf("regeneration with deselected analysis retained a plot or lost the gallery: %q", got)
	}
}
