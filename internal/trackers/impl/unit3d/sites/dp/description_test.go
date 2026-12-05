// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dp

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestDescriptionBuildUsesFixedThumbnailSize(t *testing.T) {
	const notes = "Notes [img=120]https://img.example/other.png[/img]"
	sample := trackers.DescriptionSample{
		Subject: api.UploadSubject{ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Logo: "https://image.tmdb.org/t/p/original/logo.png"}}},
		Assets: trackers.DescriptionAssets{
			Description: notes,
			MenuImages:  []api.ScreenshotImage{{ImgURL: "https://img.example/menu.png"}},
			Screenshots: []api.ScreenshotImage{{
				RawURL: "https://img.example/screen.png",
				WebURL: "https://img.example/view",
			}},
		},
	}
	cfg := config.DescriptionSettingsConfig{
		ThumbnailSize: 520,
		AddLogo:       true,
		LogoSize:      640,
	}
	d := unit3d.NewWithProfile(Profile())
	got, err := d.RenderDescriptionSample(t.Context(), sample, cfg, config.TrackerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[url=https://img.example/view][img=350]https://img.example/screen.png[/img][/url]",
		"[img=350]https://img.example/menu.png[/img]",
		"[img=640]https://image.tmdb.org/t/p/original/logo.png[/img]",
		notes,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("description missing %q: %q", want, got)
		}
	}
}
