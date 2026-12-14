// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ptp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func mustBuildDescription(t *testing.T, meta api.UploadSubject, cfg config.TrackerConfig, assets trackers.DescriptionAssets) string {
	t.Helper()
	text, err := buildDescription(meta, cfg, config.Config{}, assets)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestPackScreenshotSectionUsesTwoDistinctFramesPerVideoAndPreservesSpacing(t *testing.T) {
	files := []string{"Movie.cd1.mkv", "Movie.cd2.mkv"}
	first, second := mediafacts.TrackResourceID(files[0]), mediafacts.TrackResourceID(files[1])
	meta := api.UploadSubject{FileList: files, ExactMedia: &api.ExactMediaAssets{}}
	image := func(member, suffix string) api.ScreenshotImage {
		return api.ScreenshotImage{
			PackMemberID: member,
			Host:         "pixhost",
			RawURL:       "https://img.pixhost.to/" + suffix + ".png",
		}
	}
	ordinary := image("", "ordinary")
	pack := []api.ScreenshotImage{image(second, "b1"), image(first, "a1"), image(first, "a2"), image(first, "a3"), image(second, "b2"), ordinary}
	for _, blank := range []bool{false, true} {
		separator := "\n"
		if blank {
			separator += "\n"
		}
		want := make([]string, 0, 4)
		for _, suffix := range []string{"a1", "a2", "b1", "b2"} {
			want = append(want, "[img]https://img.pixhost.to/"+suffix+".png[/img]")
		}
		if got := buildScreenshotSection(meta, pack, blank); got != strings.Join(want, separator) {
			t.Fatalf("pack description with blankLine=%t: %q", blank, got)
		}
	}
	if got := buildScreenshotSection(meta, append(pack[:4:4], ordinary), true); got != "" {
		t.Fatalf("extra frames from one file filled a different member: %q", got)
	}
}

func TestDiscScreenshotSectionCapsExtrasWithoutDroppingFirstDiscFrames(t *testing.T) {
	t.Parallel()

	meta := api.UploadSubject{
		Discs:      []api.DiscEvidenceResource{{ID: "first"}, {ID: "second"}, {ID: "third"}},
		ExactMedia: &api.ExactMediaAssets{},
	}
	screenshots := make([]api.ScreenshotImage, 0, 4*len(meta.Discs))
	for _, disc := range meta.Discs {
		for _, frame := range []string{"a", "b", "c", "d"} {
			screenshots = append(screenshots, api.ScreenshotImage{
				DiscID: disc.ID,
				Host:   "pixhost",
				RawURL: "https://img.pixhost.to/" + disc.ID + "-" + frame + ".png",
			})
		}
	}
	section := strings.Join(ptpDiscScreenshotGroups(meta.Discs, screenshots, "\n"), "\n")
	if strings.Count(section, "[img]") != 8 || !strings.Contains(section, "first-d.png") ||
		strings.Contains(section, "second-c.png") || strings.Contains(section, "third-c.png") {
		t.Fatalf("wrong per-disc screenshots: %q", section)
	}
	if got := ptpDiscScreenshotGroups(meta.Discs, screenshots[:9], "\n"); got != nil {
		t.Fatalf("other discs supplied missing third-disc frames: %q", got)
	}
}

func TestMultiDVDDescriptionPairsEachReportWithItsOwnImages(t *testing.T) {
	t.Parallel()
	ifo := filepath.Join(t.TempDir(), "second-ifo.txt")
	if err := os.WriteFile(ifo, []byte("DVD B IFO"), 0o600); err != nil {
		t.Fatal(err)
	}
	meta := api.UploadSubject{
		DiscType:   "DVD",
		ExactMedia: &api.ExactMediaAssets{},
		Discs: []api.DiscEvidenceResource{
			{ID: "a", DVDVOBMediaInfoText: "DVD A VOB"},
			{
				ID:                  "b",
				DVDVOBMediaInfoText: "DVD B VOB",
				MediaInfoTextPath:   ifo,
			},
		},
	}
	assets := trackers.DescriptionAssets{Screenshots: []api.ScreenshotImage{
		{
			DiscID: "b",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/b1.png",
		},
		{
			DiscID: "a",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/a1.png",
		},
		{
			DiscID: "b",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/b2.png",
		},
	}}
	want := "[mediainfo]DVD A VOB[/mediainfo]\n[img]https://img.pixhost.to/a1.png[/img]\n\n\n" +
		"[mediainfo]DVD B IFO\n\nDVD B VOB[/mediainfo]\n[img]https://img.pixhost.to/b1.png[/img]\n[img]https://img.pixhost.to/b2.png[/img]"
	if got := mustBuildDescription(t, meta, config.TrackerConfig{ScreenshotBlankLine: new(false)}, assets); got != want {
		t.Fatalf("DVD report and screenshot sequence = %q", got)
	}
}

func TestMultiBluRayDescriptionRequiresEveryPreparedReport(t *testing.T) {
	t.Parallel()
	meta := api.UploadSubject{
		DiscType:   "BDMV",
		ExactMedia: &api.ExactMediaAssets{},
		Discs:      []api.DiscEvidenceResource{{ID: "first"}, {ID: "second"}},
		Disc: api.DiscFacts{Items: []api.DiscItemFacts{
			{ID: "first", Reports: []api.DiscReportFacts{{Summary: "PRIMARY REPORT"}}},
			{ID: "second", Reports: []api.DiscReportFacts{{Summary: "SECONDARY REPORT"}}},
		}},
	}
	assets := trackers.DescriptionAssets{Description: "[b]Kept text[/b]", Screenshots: []api.ScreenshotImage{
		{
			DiscID: "first",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/primary.png",
		},
		{
			DiscID: "second",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/second-1.png",
		},
		{
			DiscID: "second",
			Host:   "pixhost",
			RawURL: "https://img.pixhost.to/second-2.png",
		},
	}}
	req := trackers.PreparationInput{Meta: meta, Assets: &assets}
	req.Runtime.Description.SectionOrder = config.DescriptionSectionOrder{"screenshots", "kept"}
	got, err := prepareDescription(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Description, "[mediainfo]") || !strings.HasSuffix(got.Description, "[b]Kept text[/b]") {
		t.Fatalf("gallery and kept text were not reordered: %q", got.Description)
	}
	for _, part := range []string{"PRIMARY REPORT[/mediainfo]\n[img]https://img.pixhost.to/primary.png", "SECONDARY REPORT[/mediainfo]\n[img]https://img.pixhost.to/second-1.png"} {
		if !strings.Contains(got.Description, part) {
			t.Fatalf("description report and gallery do not match: %q", got.Description)
		}
	}
	req.Meta.Disc.Items = req.Meta.Disc.Items[:1]
	got, err = prepareDescription(t.Context(), req)
	if err == nil || got.Description != "" {
		t.Fatalf("published incomplete multi-disc description: %+v, err = %v", got, err)
	}

	assets.Final, assets.Description = true, "[b]Reviewed[/b]"
	got, err = prepareDescription(t.Context(), req)
	if err != nil || got.Description != assets.Description {
		t.Fatalf("reviewed output changed: %+v, err = %v", got, err)
	}
}

func TestPrepareDescriptionScreenshotSpacing(t *testing.T) {
	t.Parallel()
	const notes = "First line\nSecond line\n\n[comparison=Source, Encode]\r\n[center][img]https://img.onlyimage.org/compare.png[/img][/center]\r\n[/comparison]\n\nAfter"
	const shots = "[img]https://pixhost.to/1.png[/img]\n\n[img]https://pixhost.to/2.png[/img]\n\n[img]https://pixhost.to/3.png[/img]"
	const final = "[b]Reviewed[/b]\n[img]https://pixhost.to/1.png[/img]\n[img]https://pixhost.to/2.png[/img]"
	images := []api.ScreenshotImage{
		{Host: "pixhost", RawURL: "https://pixhost.to/1.png"},
		{Host: "pixhost", RawURL: "https://pixhost.to/2.png"},
		{Host: "pixhost", RawURL: "https://pixhost.to/3.png"},
	}
	for _, test := range []struct {
		name   string
		config config.TrackerConfig
		assets trackers.DescriptionAssets
		want   string
	}{
		{
			name:   "multiple screenshots leave one blank line",
			assets: trackers.DescriptionAssets{Description: notes, Screenshots: images},
			want:   notes + "\n\n" + shots,
		},
		{
			name:   "disabled blank line only changes generated screenshots",
			config: config.TrackerConfig{ScreenshotBlankLine: new(false)},
			assets: trackers.DescriptionAssets{Description: notes, Screenshots: images},
			want:   notes + "\n\n" + strings.ReplaceAll(shots, "\n\n", "\n"),
		},
		{
			name:   "single screenshot stays below the minimum",
			assets: trackers.DescriptionAssets{Description: notes, Screenshots: images[:1]},
			want:   notes,
		},
		{
			name:   "empty screenshots add no spacing",
			assets: trackers.DescriptionAssets{Description: notes},
			want:   notes,
		},
		{
			name:   "final description keeps reviewed spacing",
			config: config.TrackerConfig{ScreenshotBlankLine: new(false)},
			assets: trackers.DescriptionAssets{
				Description: final,
				Screenshots: images,
				Final:       true,
			},
			want: final,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := prepareDescription(t.Context(), trackers.PreparationInput{TrackerConfig: test.config, Assets: &test.assets})
			if err != nil {
				t.Fatal(err)
			}
			if got.Description != test.want {
				t.Fatalf("description = %q, want %q", got.Description, test.want)
			}
		})
	}
	const rendered = `<img src="https://pixhost.to/1.png" /><br /><br /><img src="https://pixhost.to/2.png" /><br /><br /><img src="https://pixhost.to/3.png" />`
	for _, blankLine := range []bool{false, true} {
		want := rendered
		if !blankLine {
			want = strings.ReplaceAll(want, "<br /><br />", "<br />")
		}
		if got := description.Render(buildScreenshotSection(api.UploadSubject{}, images, blankLine)); got != want {
			t.Fatalf("rendered screenshots = %q, want %q", got, want)
		}
	}
	if got := mustBuildDescription(t, api.UploadSubject{}, config.TrackerConfig{}, trackers.DescriptionAssets{
		Description: final,
		Screenshots: images,
		Final:       true,
	}); got != final {
		t.Fatalf("upload description changed reviewed spacing: %q", got)
	}
}

func TestBuildDescriptionStripsFontWrappers(t *testing.T) {
	t.Parallel()

	const comparisonBlock = "[comparison=Source, Encode]\n[font=Courier New][img]https://img.onlyimage.org/Compare.png[/img][/font]\n[/comparison]"
	tests := []struct {
		name  string
		final bool
		input string
		want  string
	}{
		{
			name: "strips all font syntax variants while preserving text and other tags",
			input: strings.Join([]string{
				`[font=Arial]Arial[/font] [FONT="Courier New"]Courier[/FONT] [font='Trebuchet MS', sans-serif]Quoted[/font]`,
				`[font = Georgia ]Spaced[/font ] [font=monospace]Mono[/font] [font face="Verdana" size=3]Attrs[/font]`,
				`[font]Bare[/font] [font=]EmptyArg[/font] [font=Arial]Outer [font=Verdana]Inner[/font] End[/font]`,
				`[b][font=Arial]Bold[/font][/b] [center][font=Verdana]Centered[/font][/center] [font=Arial]Unclosed`,
				`Orphan[/font] [fonts]KeepNonFont[/fonts] [fontface=Arial]KeepOther[/fontface]`,
			}, "\n"),
			want: strings.Join([]string{
				`Arial Courier Quoted`,
				`Spaced Mono Attrs`,
				`Bare EmptyArg Outer Inner End`,
				`[b]Bold[/b] [align=center]Centered[/align] Unclosed`,
				`Orphan [fonts]KeepNonFont[/fonts] [fontface=Arial]KeepOther[/fontface]`,
			}, "\n"),
		},
		{
			name: "strips font wrappers in quotes before code conversion including encoded tags while keeping code literal",
			input: strings.Join([]string{
				"[quote][font=Arial]Quoted[/font][/quote]",
				"[quote]&#91;font=Arial&#93;EncodedQuoted&#91;/font&#93;[/quote]",
				"[code]&#91;font=Courier&#93;LiteralCode&#91;/font&#93;[/code]",
				"&#91;code&#93;&#91;font=Arial&#93;Example&#91;/font&#93;&#91;/code&#93;",
				"&#91;pre&#93;&#91;font=Arial&#93;PreExample&#91;/font&#93;&#91;/pre&#93;",
				"[code]&amp;#91;/code] [font=Arial]AfterEncodedCodeClose[/font][/code]",
				"[pre]&amp;#91;/pre] [font=Georgia]AfterEncodedPreClose[/font][/pre]",
				"Intro [font=Arial&#93;Keep me[/font]",
				"Keep",
				"&#91;font=Verdana&#93;Escaped&#91;/font&#93;",
			}, "\n"),
			want: strings.Join([]string{
				"[code]Quoted[/code]",
				"[code]EncodedQuoted[/code]",
				"[code][font=Courier]LiteralCode[/font][/code]",
				"[code][font=Arial]Example[/font][/code]",
				"[pre][font=Arial]PreExample[/font][/pre]",
				"[code]&#91;/code] [font=Arial]AfterEncodedCodeClose[/font][/code]",
				"[pre]&#91;/pre] [font=Georgia]AfterEncodedPreClose[/font][/pre]",
				"Intro Keep me",
				"Keep",
				"Escaped",
			}, "\n"),
		},
		{
			name: "preserves PTP literal blocks and escapes while stripping undocumented wrappers",
			input: strings.Join([]string{
				`[font=Arial]Before[/font]`,
				`[code][font=Courier New]code[/font][/code]`,
				`[code=bbcode][font=Arial]lang[/font][/code]`,
				`[pre][font=Georgia]pre[/font][/pre]`,
				`[plain][font=Tahoma]plain[/font][/plain]`,
				`[noparse][font=Impact]noparse[/font][/noparse]`,
				`[font[n]=Arial]ptp escape[/font[n]]`,
				`[font=Verdana][code][font=Arial]wrapped[/font][/code][/font]`,
				`[code][comparison=A, B]` + "\n" + `[/comparison] [font=Arial]still code[/font][/code] [font=Verdana]outside[/font]`,
			}, "\n"),
			want: strings.Join([]string{
				`Before`,
				`[code][font=Courier New]code[/font][/code]`,
				`[code=bbcode][font=Arial]lang[/font][/code]`,
				`[pre][font=Georgia]pre[/font][/pre]`,
				`[plain]plain[/plain]`,
				`[noparse]noparse[/noparse]`,
				`[font[n]=Arial]ptp escape[/font[n]]`,
				`[code][font=Arial]wrapped[/font][/code]`,
				`[code][comparison=A, B]` + "\n" + `[/comparison] [font=Arial]still code[/font][/code] outside`,
			}, "\n"),
		},
		{
			name:  "preserves comparison data byte for byte while stripping spoiler and surrounding wrappers",
			input: "[font=Arial]Notes[/font]\n\n[spoiler=Comparison]\n[font=Arial]Spoiler notes[/font]\n" + comparisonBlock + "\n[/spoiler]",
			want:  "Notes\n\n[spoiler=Comparison]\nSpoiler notes\n" + comparisonBlock + "\n[/spoiler]",
		},
		{
			name:  "strips font wrappers in analysis sections while keeping code literal",
			input: "[font=Arial]Notes[/font]\n\n[spoiler=Audio Plots]\n[font=Courier New][b]Audio track 1[/b][/font]\n[code][font=monospace]Peak: -1 dB[/font][/code]\n[/spoiler]",
			want:  "Notes\n\n[hide=Audio Plots]\n[b]Audio track 1[/b]\n[code][font=monospace]Peak: -1 dB[/font][/code]\n[/hide]",
		},
		{
			name:  "final descriptions do not close raw literal blocks on encoded closers while keeping encoded blocks",
			final: true,
			input: strings.Join([]string{
				`[code]&#91;/code] [font=Arial]literal[/font][/code] [font=Verdana]outside[/font]`,
				`[code=bbcode][/code&#93; [font=Arial]mixed[/font][/code]`,
				`[pre]&#91;/pre] [font=Georgia]literal pre[/font][/pre]`,
				`&#91;code&#93; [font=Arial]before[/font] [code]&#91;/code] [font=Courier]inside[/font][/code]`,
				`&#91;code&#93;[pre]x[/pre][font=Arial]sample[/font]&#91;/code&#93;`,
				`&#91;code&#93;&#91;font=Arial&#93;encoded code&#91;/font&#93;&#91;/code&#93;`,
				`&#91;pre&#93;&#91;font=Arial&#93;encoded pre&#91;/font&#93;&#91;/pre&#93;`,
			}, "\n"),
			want: strings.Join([]string{
				`[code]&#91;/code] [font=Arial]literal[/font][/code] outside`,
				`[code=bbcode][/code&#93; [font=Arial]mixed[/font][/code]`,
				`[pre]&#91;/pre] [font=Georgia]literal pre[/font][/pre]`,
				`&#91;code&#93; before [code]&#91;/code] [font=Courier]inside[/font][/code]`,
				`&#91;code&#93;[pre]x[/pre][font=Arial]sample[/font]&#91;/code&#93;`,
				`&#91;code&#93;&#91;font=Arial&#93;encoded code&#91;/font&#93;&#91;/code&#93;`,
				`&#91;pre&#93;&#91;font=Arial&#93;encoded pre&#91;/font&#93;&#91;/pre&#93;`,
			}, "\n"),
		},
		{
			name:  "drops empty font-only description",
			input: "[font=Arial]   [/font]",
			want:  "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := mustBuildDescription(t, api.UploadSubject{}, config.TrackerConfig{}, trackers.DescriptionAssets{
				Description: test.input,
				Final:       test.final,
			}); got != test.want {
				t.Fatalf("description = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPTPFontStrippingEntrypointsOwnershipAndImportIsolation(t *testing.T) {
	t.Parallel()

	const (
		raw  = "[font=Courier New]Release note[/font]\n[code][font=Arial]Example[/font][/code]"
		want = "Release note\n[code][font=Arial]Example[/font][/code]"
	)

	prepared, err := prepareDescription(t.Context(), trackers.PreparationInput{
		Tracker: "PTP",
		Assets:  &trackers.DescriptionAssets{Description: raw},
	})
	if err != nil || prepared.Description != want {
		t.Fatalf("prepareDescription(non-final) = (%q, %v), want %q", prepared.Description, err, want)
	}

	reviewed, err := prepareDescription(t.Context(), trackers.PreparationInput{
		Tracker: "PTP",
		Assets:  &trackers.DescriptionAssets{Description: raw, Final: true},
	})
	if err != nil || reviewed.Description != want {
		t.Fatalf("prepareDescription(final) = (%q, %v), want %q", reviewed.Description, err, want)
	}

	sample, err := New().RenderDescriptionSample(t.Context(), trackers.DescriptionSample{
		Assets: trackers.DescriptionAssets{Description: raw},
	}, config.DescriptionSettingsConfig{}, config.TrackerConfig{})
	if err != nil || sample != want {
		t.Fatalf("RenderDescriptionSample = (%q, %v), want %q", sample, err, want)
	}

	tmp := t.TempDir()
	torrentPath := filepath.Join(tmp, "release.torrent")
	createTestTorrent(t, filepath.Join(tmp, "source.bin"), torrentPath)
	meta := ptpReviewedLanguageFixture(api.UploadSubject{
		SourcePath:  filepath.Join(tmp, "Movie.mkv"),
		TorrentPath: torrentPath,
		ReleaseName: "Movie.2026.1080p.BluRay.x264",
		Release:     api.ReleaseInfo{Resolution: "1080p"},
		Container:   "mkv",
		Source:      "BluRay",
		VideoCodec:  "AVC",
		Identity:    api.ExternalIdentity{Category: "MOVIE"},
		ProviderMetadata: api.SourceScopedMetadata{
			TMDB: &api.TMDBMetadata{
				Title:    "Movie",
				Year:     2026,
				Poster:   "https://img.example/poster.jpg",
				Genres:   "Action",
				Overview: "Plot",
			},
		},
	}, "English")
	runtime := trackers.PreparationRuntimeFromConfig(config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(tmp, "ua.db")}})

	for _, final := range []bool{false, true} {
		entry, err := New().prepareDryRun(t.Context(), trackers.PreparationInput{
			Tracker: "PTP",
			Meta:    meta,
			Assets:  &trackers.DescriptionAssets{Description: raw, Final: final},
			Runtime: runtime,
			Logger:  api.NopLogger{},
		})
		if err != nil {
			t.Fatalf("prepareDryRun(final=%t): %v", final, err)
		}
		if entry.Description != want || entry.Payload["release_desc"] != want {
			t.Fatalf("prepareDryRun(final=%t) description=%q release_desc=%q, want %q", final, entry.Description, entry.Payload["release_desc"], want)
		}
	}

	// Importing from PTP via CleanDescription feeds other trackers and must not
	// strip fonts outside PTP output composition.
	if imported := CleanDescription(raw, ""); imported.Description != raw {
		t.Fatalf("CleanDescription altered font tags for non-PTP consumers: %q", imported.Description)
	}
}
