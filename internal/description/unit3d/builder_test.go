// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"math"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestUnit3DFinalizationPreservesLiteralAndComparisonWhitespace(t *testing.T) {
	t.Parallel()
	for _, block := range []string{
		"[code]first\n\n\n  indented line[/code]",
		"[pre]first\n\n\n  indented line[/pre]",
		"[comparison=Source,Encode]first\n\n\n  indented line[/comparison]",
		"[comparison=Source,Encode][code]first\n\n\n  indented line[/code][/comparison]",
	} {
		input := " \nBefore\n\n\n" + block + "\n\n\nAfter\n "
		want := "Before\n\n\n" + block + "\n\n\nAfter"
		if got := finalizeUnit3DDescription(input); got != want {
			t.Errorf("normalized description = %q, want %q", got, want)
		}
	}
}

func TestComposeDescriptionKeepsSignatureWhenMatchingIntroductionIsHidden(t *testing.T) {
	const shared = "[i]Shared note[/i]"
	cfg := config.Config{Description: config.DescriptionSettingsConfig{
		CustomDescriptionHeader: shared,
		CustomSignature:         shared,
		ItemOptions:             map[string]config.DescriptionItemOptions{"custom_header": {Hidden: true}},
	}}
	got, err := ComposeDescription(t.Context(), api.DescriptionSubject{}, cfg, api.NopLogger{}, "Release notes", nil, nil)
	if err != nil || got != "Release notes\n\n"+shared {
		t.Fatalf("hidden introduction with matching signature = %q, err=%v", got, err)
	}
}

func TestComposeDescriptionDeduplicatesAnalysisAgainstOtherSections(t *testing.T) {
	const audio = "[spoiler=Audio Plots][code]Peak: -1 dB[/code][/spoiler]"
	const audioWithPlot = "[spoiler=Audio Plots][img]https://images.example/plot.png[/img][code]Peak: -1 dB[/code][/spoiler]"
	const hdr = "[spoiler=HDR plots]HDR statistics[/spoiler]"
	for _, tc := range []struct{ name, audio, label string }{
		{"exact match", audio, ""},
		{"explicit native heading", audio, "Audio Plots"},
		{"image resizing", audioWithPlot, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{Description: config.DescriptionSettingsConfig{AudioPlotsLabel: tc.label}}
			for _, plots := range []string{tc.audio, tc.audio + "\n\n" + hdr} {
				meta := api.DescriptionSubject{DescriptionTemplate: plots}
				got, err := ComposeDescription(t.Context(), meta, cfg, api.NopLogger{}, "Notes\n\n"+plots, nil, nil)
				if err != nil || strings.Count(got, "Peak: -1 dB") != 1 || strings.Count(got, hdr) != strings.Count(plots, hdr) {
					t.Fatalf("description must include one copy of the supplied analysis: %q, err=%v", got, err)
				}
			}
		})
	}
}

func TestComposeDescriptionKeepsDistinctAnalysisSectionsWithIdenticalText(t *testing.T) {
	const body = "[img]https://images.example/plot.png[/img][/spoiler]"
	cfg := config.Config{Description: config.DescriptionSettingsConfig{AudioPlotsLabel: "Analysis", HDRPlotsLabel: "Analysis"}}
	source := "[spoiler=Audio Plots]" + body + "\n\n[spoiler=HDR plots]" + body
	got, err := ComposeDescription(t.Context(), api.DescriptionSubject{}, cfg, api.NopLogger{}, source, nil, nil)
	if err != nil || strings.Count(got, "[spoiler=Analysis]") != 2 {
		t.Fatalf("description must include both analysis sections: %q, err=%v", got, err)
	}
}

func TestBuildDescriptionKeepsComparisonImagesWhenReplacingScreenshots(t *testing.T) {
	comparison := "[spoiler=Comparisons]\r\n[align=left]Source &amp; Encode[/align]\r\n\r\n\r\n" +
		"[center][url=https://img.example/comparison-page][img width=320]https://img.example/comparison.png[/img][/url][/center]\r\n[/spoiler]"
	kept := "Release notes\n\n" + comparison + "\n\n[center][img]https://img.example/old-screen.png[/img][/center]"
	description, err := BuildDescription(t.Context(), api.DescriptionSubject{}, config.Config{}, config.TrackerConfig{},
		api.NopLogger{}, kept, nil, []api.ScreenshotImage{{ImgURL: "https://img.example/new-screen.png"}})
	if err != nil {
		t.Fatalf("build description: %v", err)
	}
	if !strings.Contains(description, comparison) {
		t.Fatalf("comparison block was changed or removed: %q", description)
	}
	if strings.Contains(description, "old-screen.png") || !strings.Contains(description, "new-screen.png") {
		t.Fatalf("screenshot replacement failed: %q", description)
	}
}

func TestBuildDescriptionUnwrapsGeneratedComparison(t *testing.T) {
	const native = "[comparison=Source, Encode]\nhttps://images.example.invalid/source.png\nhttps://images.example.invalid/encode.png\n[/comparison]"
	const managed = "[spoiler=source_comparisons]\n" + native + "\n[/spoiler]"
	const literal = "[code]" + managed + "[/code]"
	const manual = "[comparison=Manual, Reference]" + managed + "[/comparison]"
	kept := "Notes\n\n" + managed + "\n\n" + literal + "\n\n" + manual
	want := "Notes\n\n" + native + "\n\n" + literal + "\n\n" + manual
	result, err := BuildDescription(t.Context(), api.DescriptionSubject{}, config.Config{}, config.TrackerConfig{}, api.NopLogger{}, kept, nil, nil)
	if err != nil || !strings.Contains(result, want) || strings.Count(result, "[spoiler=source_comparisons]") != 2 {
		t.Fatalf("generated comparison wrapper or protected content changed: %q, err=%v", result, err)
	}
}

func TestBuildScreenshotTagUsesHostedThumbnailAndFullSizeLink(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		image api.ScreenshotImage
		want  string
	}{
		{"host page", api.ScreenshotImage{
			ImgURL: "https://images.example.invalid/thumb.png",
			RawURL: "https://images.example.invalid/full.png",
			WebURL: "https://images.example.invalid/page",
		}, "[url=https://images.example.invalid/page][img=350]https://images.example.invalid/thumb.png[/img][/url]"},
		{"direct full image", api.ScreenshotImage{ImgURL: "https://images.example.invalid/thumb.png", RawURL: "https://images.example.invalid/full.png"}, "[url=https://images.example.invalid/full.png][img=350]https://images.example.invalid/thumb.png[/img][/url]"},
		{"no thumbnail", api.ScreenshotImage{RawURL: "https://images.example.invalid/full.png"}, "[url=https://images.example.invalid/full.png][img=350]https://images.example.invalid/full.png[/img][/url]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := buildScreenshotTag(test.image, 350); got != test.want {
				t.Fatalf("screenshot tag = %q, want %q", got, test.want)
			}
		})
	}
}

func TestBuildScreenshotSectionAcceptsLargeRowSize(t *testing.T) {
	t.Parallel()
	images := []api.ScreenshotImage{
		{ImgURL: "https://images.example.invalid/one.png"},
		{ImgURL: "https://images.example.invalid/two.png"},
	}
	want := "[center]\n[img=350]https://images.example.invalid/one.png[/img] [img=350]https://images.example.invalid/two.png[/img]\n[/center]"
	if got := buildScreenshotSection(images, 350, math.MaxInt); got != want {
		t.Fatalf("oversized row rendered as %q, want %q", got, want)
	}
}

func TestBuildDescriptionDoesNotDeduplicateSelectedScreenshotAgainstComparison(t *testing.T) {
	imageURL := "https://img.example/shared.png"
	comparison := "[spoiler=Comparisons][img]" + imageURL + "[/img][/spoiler]"
	description, err := BuildDescription(t.Context(), api.DescriptionSubject{}, config.Config{}, config.TrackerConfig{},
		api.NopLogger{}, comparison, nil, []api.ScreenshotImage{{ImgURL: imageURL}})
	if err != nil {
		t.Fatalf("build description: %v", err)
	}
	if !strings.Contains(description, comparison) || strings.Count(description, imageURL) != 2 {
		t.Fatalf("comparison hid separately selected screenshot: %q", description)
	}
}

func TestBuildDescriptionKeepsNestedSourceAudioInComparison(t *testing.T) {
	comparison := "[spoiler=Comparisons]\n[spoiler=Audio Plots]copied audio[/spoiler]\n[/spoiler]"
	description, err := BuildDescription(t.Context(), api.DescriptionSubject{}, config.Config{}, config.TrackerConfig{},
		api.NopLogger{}, "Notes\n\n"+comparison, nil, nil)
	if err != nil {
		t.Fatalf("build description: %v", err)
	}
	if !strings.Contains(description, comparison) {
		t.Fatalf("nested comparison changed: %q", description)
	}
}

func TestBuildDescriptionPlacesAudioAfterMenusBeforeScreenshots(t *testing.T) {
	t.Parallel()
	audio := "[spoiler=Audio Plots]\n[img]https://img.example/audio.png[/img]\n[code]Peak: -1 dB[/code]\n[/spoiler]"
	cfg := config.Config{}
	cfg.Description.ThumbnailSize = 420
	description, err := BuildDescription(t.Context(), api.DescriptionSubject{}, cfg,
		config.TrackerConfig{}, api.NopLogger{}, "Base description\n\n"+audio,
		[]api.ScreenshotImage{{ImgURL: "https://img.example/menu.png"}},
		[]api.ScreenshotImage{{ImgURL: "https://img.example/screen.png"}})
	if err != nil {
		t.Fatal(err)
	}
	basePos := strings.Index(description, "Base description")
	menuPos := strings.Index(description, "https://img.example/menu.png")
	audioPos := strings.Index(description, "https://img.example/audio.png")
	screenPos := strings.Index(description, "https://img.example/screen.png")
	if basePos < 0 || menuPos <= basePos || audioPos <= menuPos || screenPos <= audioPos ||
		!strings.Contains(description, "[spoiler=Audio Plots]") ||
		!strings.Contains(description, "[img=420]https://img.example/audio.png[/img]") ||
		!strings.Contains(description, "[img=420]https://img.example/screen.png[/img]") ||
		!strings.Contains(description, "[code]Peak: -1 dB[/code]") {
		t.Fatalf("audio analysis placement = %q", description)
	}
}

func TestBuildDiscScreenshotSectionsGroupsPreparedDiscOrder(t *testing.T) {
	t.Parallel()

	meta := api.DescriptionSubject{Disc: api.DiscFacts{Items: []api.DiscItemFacts{
		{
			ID:   "disc-one",
			Name: "Disc 1",
			Type: "BDMV",
		},
		{
			ID:   "disc-two",
			Name: "Disc 2",
			Type: "BDMV",
		},
	}}}
	images := []api.ScreenshotImage{
		{
			DiscID: "disc-two",
			RawURL: "https://images.example.invalid/disc-two.png",
		},
		{
			DiscID: "disc-one",
			RawURL: "https://images.example.invalid/disc-one.png",
		},
	}

	section := buildDiscScreenshotSections(meta, images, 350, 2)
	wantOrder := []string{"[b]Disc 1[/b]", "disc-one.png", "[b]Disc 2[/b]", "disc-two.png"}
	previous := -1
	for _, value := range wantOrder {
		index := strings.Index(section, value)
		if index <= previous {
			t.Fatalf("section order for %q in %q", value, section)
		}
		previous = index
	}
}

func TestDVDVOBMediaInfoBlockIncludesEveryDiscOnce(t *testing.T) {
	t.Parallel()

	meta := api.DescriptionSubject{
		DiscType: "DVD",
		Discs: []api.DiscEvidenceResource{
			{
				ID:                  "disc-one",
				Name:                "Disc 1",
				Type:                "DVD",
				DVDVOBMediaInfoText: "VOB INFO ONE",
			},
			{
				ID:                  "disc-two",
				Name:                "Disc 2",
				Type:                "DVD",
				DVDVOBMediaInfoText: "VOB INFO TWO",
			},
		},
		DVDVOBMediaInfoText: "VOB INFO ONE",
	}
	block := dvdVOBMediaInfoBlock(meta, "")
	if strings.Count(block, "VOB INFO ONE") != 1 || strings.Count(block, "VOB INFO TWO") != 1 {
		t.Fatalf("DVD VOB block = %q", block)
	}
	if strings.Index(block, "Disc 1") >= strings.Index(block, "Disc 2") {
		t.Fatalf("DVD VOB block order = %q", block)
	}
}
