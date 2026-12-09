// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lume

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestDescriptionBuildUsesFullSizeImages(t *testing.T) {
	t.Parallel()

	menuImages := []api.ScreenshotImage{{
		RawURL: "https://images.example.invalid/menu.png",
		ImgURL: "https://images.example.invalid/menu-thumb.png",
		WebURL: "https://images.example.invalid/menu",
	}}
	screenshots := []api.ScreenshotImage{
		{
			RawURL: "https://images.example.invalid/one.png",
			ImgURL: "https://images.example.invalid/one-thumb.png",
			WebURL: "https://images.example.invalid/one",
		},
		{RawURL: "https://images.example.invalid/two.png"},
		{ImgURL: "https://images.example.invalid/three.png"},
	}

	got, err := unit3d.NewWithProfile(Profile()).RenderDescriptionSample(
		t.Context(),
		trackers.DescriptionSample{
			Assets: trackers.DescriptionAssets{
				MenuImages:  menuImages,
				Screenshots: screenshots,
			},
		},
		config.DescriptionSettingsConfig{ThumbnailSize: 350},
		config.TrackerConfig{},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"[url=https://images.example.invalid/menu][img=350]https://images.example.invalid/menu.png[/img][/url]",
		"[url=https://images.example.invalid/one][img=350]https://images.example.invalid/one.png[/img][/url]",
		"[url=https://images.example.invalid/two.png][img=350]https://images.example.invalid/two.png[/img][/url]",
		"[img=350]https://images.example.invalid/three.png[/img]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("description missing %q: %q", want, got)
		}
	}
	for _, unwanted := range []string{"menu-thumb.png", "one-thumb.png"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("LUME must use full-size image URLs instead of %q: %q", unwanted, got)
		}
	}
	if menuImages[0].ImgURL != "https://images.example.invalid/menu-thumb.png" ||
		screenshots[0].ImgURL != "https://images.example.invalid/one-thumb.png" {
		t.Fatal("full-size image normalization mutated caller image slices")
	}
}

func TestDescriptionBuildReplacesInlineThumbnailWithoutDuplicatingIt(t *testing.T) {
	t.Parallel()

	const comparison = "[comparison=Source,Encode]https://images.example.invalid/one-thumb.png https://images.example.invalid/encode.png[/comparison]"
	menuImages := []api.ScreenshotImage{{
		RawURL: "https://images.example.invalid/menu.png",
		ImgURL: "https://images.example.invalid/menu-thumb.png",
		WebURL: "https://images.example.invalid/menu",
	}}
	screenshots := []api.ScreenshotImage{
		{
			RawURL: "https://images.example.invalid/one.png",
			ImgURL: "https://images.example.invalid/one-thumb.png",
			WebURL: "https://images.example.invalid/one",
		},
		{
			RawURL: "https://images.example.invalid/two.png",
			ImgURL: "https://images.example.invalid/two-thumb.png",
			WebURL: "https://images.example.invalid/two",
		},
		{RawURL: "https://images.example.invalid/three.png"},
	}
	kept := "notes [url=https://images.example.invalid/one][img=300]https://images.example.invalid/one-thumb.png[/img][/url] " +
		"[url=https://images.example.invalid/two][img]https://images.example.invalid/two-thumb.png[/img][/url] more\n\n" + comparison
	subject := api.UploadSubject{
		DescriptionTemplate: "header [url=https://images.example.invalid/menu][img]https://images.example.invalid/menu-thumb.png[/img][/url]",
	}

	got, err := unit3d.NewWithProfile(Profile()).RenderDescriptionSample(
		t.Context(),
		trackers.DescriptionSample{
			Subject: subject,
			Assets: trackers.DescriptionAssets{
				Description: kept,
				MenuImages:  menuImages,
				Screenshots: screenshots,
			},
		},
		config.DescriptionSettingsConfig{ThumbnailSize: 400},
		config.TrackerConfig{},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"header [url=https://images.example.invalid/menu][img=400]https://images.example.invalid/menu.png[/img][/url]",
		"notes [url=https://images.example.invalid/one][img=300]https://images.example.invalid/one.png[/img][/url] [url=https://images.example.invalid/two][img=400]https://images.example.invalid/two.png[/img][/url] more",
		"[img=400]https://images.example.invalid/three.png[/img]",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in description: %q", want, got)
		}
	}
	for _, rawURL := range []string{"https://images.example.invalid/one.png", "https://images.example.invalid/two.png"} {
		if count := strings.Count(got, rawURL); count != 1 {
			t.Errorf("inline screenshot %q rendered %d times: %q", rawURL, count, got)
		}
	}
	if !strings.Contains(got, comparison) || strings.Count(got, "one-thumb.png") != 1 ||
		strings.Contains(got, "two-thumb.png") || strings.Contains(got, "menu-thumb.png") {
		t.Errorf("thumbnail rewrite leaked or altered comparison block: %q", got)
	}
}
