// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package impl

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/metadata"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/aither"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/blu"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/ihd"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/itt"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/ldu"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/lst"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/oe"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/otw"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/pt"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/r4e"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/rf"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/shri"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/stc"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/tlz"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/tos"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/utp"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/yus"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/znth"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestExplicitUnit3DProfilesPreserveResolvers(t *testing.T) {
	tests := []struct {
		name    string
		profile unit3d.Profile
		meta    api.UploadSubject
		want    string
	}{
		{
			name:    "ITT DLMux",
			profile: itt.Profile(),
			meta:    api.UploadSubject{ReleaseName: "Example.Release.2026.1080p.DLMux-GRP", Type: "WEBDL"},
			want:    "27",
		},
		{
			name:    "OE HEVC",
			profile: oe.Profile(),
			meta:    api.UploadSubject{Type: "WEBRIP", VideoCodec: "HEVC"},
			want:    "10",
		},
		{
			name:    "OTW DVD",
			profile: otw.Profile(),
			meta:    api.UploadSubject{DiscType: "DVD", Type: "REMUX"},
			want:    "7",
		},
		{
			name:    "STC pack",
			profile: stc.Profile(),
			meta: api.UploadSubject{
				Type:    "WEBDL",
				TVPack:  true,
				Release: api.ReleaseInfo{Resolution: "1080p"},
			},
			want: "13",
		},
		{
			name:    "TLZ pack",
			profile: tlz.Profile(),
			meta:    api.UploadSubject{Identity: api.ExternalIdentity{Category: "TV"}, TVPack: true},
			want:    "4",
		},
		{
			name:    "ZNTH DVDRIP",
			profile: znth.Profile(),
			meta:    api.UploadSubject{Type: "DVDRIP"},
			want:    "11",
		},
		{
			name:    "RF encode",
			profile: rf.Profile(),
			meta:    api.UploadSubject{Type: "ENCODE"},
			want:    "41",
		},
		{
			name:    "YUS disc",
			profile: yus.Profile(),
			meta:    api.UploadSubject{Type: "DISC"},
			want:    "17",
		},
		{
			name:    "BLU encode",
			profile: blu.Profile(),
			meta:    api.UploadSubject{Type: "ENCODE"},
			want:    "12",
		},
		{
			name:    "PT WEBRIP",
			profile: pt.Profile(),
			meta:    api.UploadSubject{Type: "WEBRIP"},
			want:    "39",
		},
		{
			name:    "SHRI remux",
			profile: shri.Profile(),
			meta:    api.UploadSubject{Type: "REMUX"},
			want:    "7",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := test.profile.Site.ResolveTypeID(test.meta); got != test.want {
				t.Fatalf("type ID = %q, want %q", got, test.want)
			}
		})
	}
	if got := rf.Profile().Site.ResolveResolutionID(api.UploadSubject{Release: api.ReleaseInfo{Resolution: "1440p"}}); got != "10" {
		t.Fatalf("RF resolution ID = %q, want 10", got)
	}
	if got := utp.Profile().Site.ResolveResolutionID(api.UploadSubject{Release: api.ReleaseInfo{Resolution: "720p"}}); got != "11" {
		t.Fatalf("UTP resolution ID = %q, want 11", got)
	}
	if got := blu.Profile().Site.ResolveResolutionID(api.UploadSubject{Release: api.ReleaseInfo{Resolution: "2160p"}}); got != "1" {
		t.Fatalf("BLU resolution ID = %q, want 1", got)
	}
	if got := ihd.Profile().Site.ResolveCategoryID(api.UploadSubject{Identity: api.ExternalIdentity{Category: "MOVIE"}, Anime: true}); got != "4" {
		t.Fatalf("IHD category ID = %q, want 4", got)
	}
	if got := tos.Profile().Site.ResolveCategoryID(api.UploadSubject{
		Identity: api.ExternalIdentity{Category: "TV"},
		TVPack:   true,
		Tag:      "-vostfr",
	}); got != "9" {
		t.Fatalf("TOS category ID = %q, want 9", got)
	}
	if got := ldu.Profile().Site.ResolveCategoryID(api.UploadSubject{Identity: api.ExternalIdentity{Category: "TV"}, Anime: true}); got != "9" {
		t.Fatalf("LDU anime category ID = %q, want 9", got)
	}
	if got := ldu.Profile().Site.ResolveCategoryID(api.UploadSubject{
		Identity:          api.ExternalIdentity{Category: "MOVIE"},
		AudioLanguages:    []string{"Portuguese"},
		SubtitleLanguages: []string{"Portuguese"},
	}); got != "22" {
		t.Fatalf("LDU non-English category ID = %q, want 22", got)
	}
	data := map[string]string{}
	pt.Profile().Site.ApplyAdditionalPayload(trackers.PreparationInput{Meta: api.UploadSubject{AudioLanguages: []string{"Portuguese"}, SubtitleLanguages: []string{"PT-BR", "English"}}}, data)
	if data["audio_pt"] != "1" || data["legenda_pt"] != "0" {
		t.Fatalf("PT language payload = %#v", data)
	}
	shriData := map[string]string{}
	shri.Profile().Site.ApplyAdditionalPayload(trackers.PreparationInput{Meta: api.UploadSubject{Region: "3", Distributor: "42"}}, shriData)
	if shriData["region_id"] != "3" || shriData["distributor_id"] != "42" {
		t.Fatalf("SHRI payload = %#v", shriData)
	}
	description := shri.Profile().Site.FinalizeDescription("Base description", api.UploadSubject{Release: api.ReleaseInfo{Group: "island"}}, 350)
	if !strings.Contains(description, "Release Shareisland") || !strings.Contains(description, "Base description") {
		t.Fatalf("SHRI description = %q", description)
	}
	lstData := map[string]string{}
	lst.Profile().Site.ApplyAdditionalPayload(trackers.PreparationInput{TrackerConfig: config.TrackerConfig{Draft: true}, Meta: api.UploadSubject{Edition: "Director's Cut"}}, lstData)
	if lstData["draft_queue_opt_in"] != "1" || lstData["edition_id"] != "2" {
		t.Fatalf("LST payload = %#v", lstData)
	}
	aitherData := map[string]string{}
	aither.Profile().Site.ApplyAdditionalPayload(trackers.PreparationInput{Meta: api.UploadSubject{HDR: "HDR10+ DV"}}, aitherData)
	if aitherData["hdr10p"] != "1" || aitherData["dv"] != "1" {
		t.Fatalf("AITHER HDR payload = %#v", aitherData)
	}
	generated := metadata.BuildReleaseName(api.ReleaseNameRequest{
		Category:    "MOVIE",
		Title:       "Example Release",
		Year:        2020,
		Resolution:  "480p",
		Type:        "DVDRIP",
		Source:      "DVD",
		Audio:       "AAC 2.0",
		VideoEncode: "XVID",
		Tag:         "-GRP",
	}, nil)
	sourcePath := t.TempDir()
	aitherMeta := api.UploadSubject{
		SourcePath: sourcePath,
		Identity: api.ExternalIdentity{
			SourcePath: sourcePath,
			Generation: 1,
			Category:   api.CanonicalCategoryMovie,
			TMDBID:     4242,
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: sourcePath,
			Generation: 1,
			TMDB: &api.TMDBMetadata{
				TMDBID:   4242,
				Category: "MOVIE",
				Title:    "Example Release",
				Year:     2020,
			},
		},
		ReleaseName:   generated.Name,
		GeneratedName: generated.GeneratedName,
		Release:       api.ReleaseInfo{Year: 2020, Resolution: "480p"},
		Type:          "DVDRIP",
		Source:        "DVD",
		Audio:         "AAC 2.0",
		VideoEncode:   "XVID",
	}
	prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: "AITHER", Meta: aitherMeta}, unit3d.NewWithProfile(aither.Profile()).ReleaseNamePolicy())
	if failure != nil {
		t.Fatal(failure)
	}
	if got, err := prepared.ReviewedUploadName(); err != nil || got != "Example Release 2020 480p DVDRip AAC 2.0 XVID-GRP" {
		t.Fatalf("AITHER name = %q", got)
	}
	r4eMeta := api.UploadSubject{Identity: api.ExternalIdentity{Category: "TV"}, ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{GenreIDs: "99,18"}}}
	if got := r4e.Profile().Site.ResolveCategoryID(r4eMeta); got != "2" {
		t.Fatalf("R4E category ID = %q, want 2", got)
	}
}

func TestUnit3DDescriptionsEmbedSizedFullImages(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	const host = "https://images.example.invalid/"
	untouched := []string{
		"[comparison=Source,Encode]" + host + "inline-thumb.png " + host + "encode.png[/comparison]",
		"[code][img=90]" + host + "inline-thumb.png[/img][/code]",
		"[code][img=500]" + host + "new.png[/img][/code]",
		"[NoParse][img=90]" + host + "inline-thumb.png[/img]\n[img=90]" + host + "new.png[/img][/nOpArSe]",
		"[img=120]" + host + "unrelated.png[/img]",
	}
	hosted := func(name string) api.ScreenshotImage {
		return api.ScreenshotImage{
			ImgURL: host + name + "-thumb.png",
			RawURL: host + name + ".png",
			WebURL: host + name,
		}
	}
	sized := hosted("sized")
	const rawSized = "sized.png?x=1&y=2"
	const encodedSized = "sized.png?x=1&amp;y=2"
	sized.RawURL = host + rawSized
	assets := trackers.DescriptionAssets{
		Description: "Notes [url=" + host + "inline][img=300]" + host + "inline-thumb.png[/img][/url] " +
			"[url=" + host + "sized][img width=500]" + host + encodedSized + "[/img][/url] " +
			"[url=" + host + "single.png][img]" + host + "single.png[/img][/url]\n\n" + strings.Replace(strings.Join(untouched, "\n\n"), "[img=500]", "[img width=500]", 1),
		MenuImages:  []api.ScreenshotImage{hosted("menu")},
		Screenshots: []api.ScreenshotImage{hosted("inline"), sized, hosted("new"), {ImgURL: host + "single.png"}},
	}
	subject := api.UploadSubject{DescriptionTemplate: "Template [img]" + host + "menu-thumb.png[/img]"}
	settings := config.DescriptionSettingsConfig{ThumbnailSize: 420}
	for _, name := range registry.Names() {
		registered, _ := registry.Lookup(name)
		definition, ok := registered.(*unit3d.Definition)
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			width := "[img=420]"
			if name == "AITHER" || name == "DP" || name == "OE" {
				width = "[img=350]"
			}
			preview, err := definition.RenderDescriptionSample(t.Context(), trackers.DescriptionSample{Subject: subject, Assets: assets}, settings, config.TrackerConfig{})
			if err != nil {
				t.Fatal(err)
			}
			plan, failure := definition.Prepare(t.Context(), trackers.PreparationInput{
				Intent:  trackers.PreparationIntentDescriptionPreview,
				Tracker: name,
				Meta:    subject,
				Runtime: trackers.PreparationRuntimeFromConfig(config.Config{Description: settings}),
				Logger:  api.NopLogger{},
				Assets:  &assets,
			})
			if failure != nil {
				t.Fatal(failure)
			}
			if production := plan.Description().Description; production != preview {
				t.Errorf("production description differs from preview:\n%s\n---\n%s", production, preview)
			}
			screenshots := preview
			for _, block := range untouched {
				if !strings.Contains(preview, block) {
					block = strings.Replace(block, "[img=500]", "[img width=500]", 1)
				}
				if !strings.Contains(preview, block) {
					t.Errorf("content %q changed: %s", block, preview)
				}
				screenshots = strings.Replace(screenshots, block, "", 1)
			}
			if strings.Contains(screenshots, "-thumb.png") {
				t.Errorf("hosted thumbnail embedded: %s", screenshots)
			}
			screenshots = strings.ReplaceAll(screenshots, host+encodedSized+"[/img]", sized.RawURL+"[/img]")
			for image, want := range map[string]int{
				"menu.png":   2,
				"inline.png": 1,
				rawSized:     1,
				"new.png":    1,
				"single.png": 1,
			} {
				tag := width + host + image + "[/img]"
				if strings.Count(screenshots, tag) != want || strings.Count(screenshots, "]"+host+image+"[/img]") != want {
					t.Errorf("image %q must render %d times as %q: %s", image, want, tag, screenshots)
				}
			}
		})
	}
}
