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
			Description: "Notes [img width=120]https://img.example/other.png[/img]\n" +
				"[img=800 url=https://img.example/attribute.png][/img]\n" +
				`[img URL="https://img.example/café.png"]https://img.example/ignored.png[/img]` + "\n" + literal + "\n" + comparison,
			MenuImages: []api.ScreenshotImage{{ImgURL: "https://img.example/menu.png"}},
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
		"[img=350]https://img.example/attribute.png[/img]",
		"[img=350]https://img.example/café.png[/img]",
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
	for _, body := range []string{
		"https://img.example/a.png",
		"[center]https://img.example/a.png https://img.example/b.png[/align]",
		"[center]https://img.example/a.png https://img.example/b.png\nhttps://img.example/c.png\nhttps://img.example/d.png[/center]",
	} {
		source := "[comparison=Source, Encode]" + body + "[/comparison]"
		if got := normalizeDescriptionImages(source); got != source {
			t.Errorf("malformed comparison changed: %q", got)
		}
	}
}

func TestDescriptionImageWidthConvertsCenteredComparison(t *testing.T) {
	const first = "https://img.example/a.png?token=a,b,"
	const second = "https://img.example/b.png"
	const want = "[spoiler=Comparisons][center]Source | Encode\n" +
		"[url=" + first + "][img=350]" + first + "[/img][/url] " +
		"[url=" + second + "][img=350]" + second + "[/img][/url]\n[/center][/spoiler]"
	for _, body := range []string{
		"[center]" + first + ", " + second + "[/center]",
		"[ALIGN=center]\n" + first + "\r\n" + second + "\n[/ALIGN]",
	} {
		if got := normalizeDescriptionImages("[comparison=Source, Encode]" + body + "[/comparison]"); got != want {
			t.Errorf("centered comparison from %q = %q, want %q", body, got, want)
		}
	}

	const third = "https://img.example/c.png"
	const fourth = "https://img.example/d.png"
	perRow := "[comparison=Source, Encode]\n" +
		"[center]" + first + ", " + second + "[/center]\n" +
		"[align=center]" + third + " " + fourth + "[/align]\n" +
		"[/comparison]"
	wantPerRow := "[spoiler=Comparisons][center]Source | Encode\n" +
		"[url=" + first + "][img=350]" + first + "[/img][/url] " +
		"[url=" + second + "][img=350]" + second + "[/img][/url]\n" +
		"[url=" + third + "][img=350]" + third + "[/img][/url] " +
		"[url=" + fourth + "][img=350]" + fourth + "[/img][/url]\n[/center][/spoiler]"
	if got := normalizeDescriptionImages(perRow); got != wantPerRow {
		t.Errorf("per-row centered comparison = %q, want %q", got, wantPerRow)
	}

	const full = "https://img.example/full.png?token=one"
	const thumb = "https://img.example/thumb.png"
	const unicodeURL = "https://img.example/café.png?encoded=%20"
	for cell, src := range map[string]string{first: first, `[img url="` + unicodeURL + `"]` + second + "[/img]": unicodeURL} {
		mixed := "[comparison=Source, Encode][center]" + cell + "\n" +
			"[url=" + full + "][img=800]" + thumb + "[/img][/url][/center][/comparison]"
		wantMixed := "[spoiler=Comparisons][center]Source | Encode\n" +
			"[url=" + src + "][img=350]" + src + "[/img][/url] " +
			"[url=" + full + "][img=350]" + thumb + "[/img][/url]\n[/center][/spoiler]"
		if got := normalizeDescriptionImages(mixed); got != wantMixed {
			t.Errorf("mixed centered comparison from %q = %q, want %q", cell, got, wantMixed)
		}
	}
}

func TestDescriptionLayoutExcludesFixedWidthControls(t *testing.T) {
	d := unit3d.NewWithProfile(Profile())
	for _, item := range d.DescriptionLayout(config.TrackerConfig{}) {
		for _, field := range item.Fields {
			switch field {
			case "ThumbnailSize", "LogoSize", "BlurayImageSize":
				t.Errorf("DP description layout exposed fixed-width control %q in section %q", field, item.ID)
			}
		}
	}
}
