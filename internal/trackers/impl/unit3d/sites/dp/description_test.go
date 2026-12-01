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

func TestDescriptionUsesFixedImageWidth(t *testing.T) {
	d := unit3d.NewWithProfile(Profile())
	const literal = "[code][img=25]https://img.example/literal.png[/img][/code]"
	const comparison = "[comparison=Source, Encode]\nhttps://img.example/a.webp?x=a,b, https://img.example/b.png\nhttps://img.example/c.png?token=value,\nhttps://img.example/d.png\n[/comparison]"
	sample := trackers.DescriptionSample{
		Subject: api.UploadSubject{ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Logo: "https://image.tmdb.org/t/p/original/logo.png"}}},
		Assets: trackers.DescriptionAssets{
			Description: "Notes [img width=120]https://img.example/other.png[/img]\n" + literal + "\n" + comparison,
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
	got, err := d.RenderDescriptionSample(t.Context(), sample, cfg, config.TrackerConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[url=https://img.example/view][img=350]https://img.example/screen.png[/img][/url]",
		"[img=350]https://img.example/menu.png[/img]",
		"[img=350]https://image.tmdb.org/t/p/original/logo.png[/img]",
		"[img=350]https://img.example/other.png[/img]",
		"[url=https://img.example/a.webp?x=a,b][img=350]https://img.example/a.webp?x=a,b[/img][/url]",
		"[url=https://img.example/c.png?token=value,][img=350]https://img.example/c.png?token=value,[/img][/url]",
		literal,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("description missing %q: %q", want, got)
		}
	}
}

func TestDescriptionImageWidthPreservesMalformedComparison(t *testing.T) {
	const source = "[comparison=Source, Encode]https://img.example/a.png[/comparison]"
	if got := normalizeDescriptionImages(source); got != source {
		t.Fatalf("malformed comparison changed: %q", got)
	}
}
