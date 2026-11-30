// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bbcode_test

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/bbcode"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone/bhd"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone/hdb"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone/ptp"
)

func TestCleanUnit3DDescription(t *testing.T) {
	desc := "[url=https://blutopia.xyz/torrents/123]Title[/url]\n[img]https://example.com/a.jpg[/img]\n[img]https://i.ibb.co/2NVWb0c/uploadrr.webp[/img]"
	report := bbcode.CleanUnit3DDescription(desc, "https://blutopia.xyz")

	if report.Description != "Title" {
		t.Fatalf("expected description text to be preserved, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://example.com/a.jpg" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanUnit3DDescriptionPreservesFetchedTextWithoutScreenshotBlocks(t *testing.T) {
	desc := "[center]Existing tracker description[/center]\n\n" +
		"[center][url=https://img.example/a.jpg][img]https://img.example/a.jpg[/img][/url][/center]\n\n" +
		"[right][url=https://github.com/HDInnovations/UNIT3D]UNIT3D[/url][/right]"
	report := bbcode.CleanUnit3DDescription(desc, "https://example.org")

	if report.Description != "[center]Existing tracker description[/center]\n\n[right][url=https://github.com/HDInnovations/UNIT3D]UNIT3D[/url][/right]" {
		t.Fatalf("expected text body without screenshot block, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
}

func TestCleanUnit3DDescriptionConvertsPixhostThumbRawURL(t *testing.T) {
	desc := "[url=https://pixhost.to/show/11645/685417513_file-upload-0.png][img]https://t1.pixhost.to/thumbs/11645/685417513_file-upload-0.png[/img][/url]"
	report := bbcode.CleanUnit3DDescription(desc, "https://example.org")

	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].RawURL != "https://img1.pixhost.to/images/11645/685417513_file-upload-0.png" {
		t.Fatalf("unexpected converted raw url %q", report.Images[0].RawURL)
	}
}

func TestCleanUnit3DDescriptionRemovesOrphanedTonemapAndEmptyAlign(t *testing.T) {
	desc := "[center][code] Screenshots have been tonemapped for reference [/code][/center]\n\n[align=center]\n[url=https://img.example/a.jpg][img]https://img.example/a.jpg[/img][/url]\n[/align]"
	report := bbcode.CleanUnit3DDescription(desc, "https://example.org")

	if report.Description != "" {
		t.Fatalf("expected orphaned tonemap note to be discarded, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://img.example/a.jpg" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanUnit3DDescriptionKeepsFirstScreenshotSetAfterTMDBPoster(t *testing.T) {
	desc := "[center][img=300]https://image.tmdb.org/t/p/original/poster.png[/img][/center]\n\n" +
		"[center]Stranger.Things.S05E01[/center]\n\n" +
		"[center]" +
		"[url=https://imgbox.com/A][img=300]https://images2.imgbox.com/aa/aa/A_o.png[/img][/url] " +
		"[url=https://imgbox.com/B][img=300]https://images2.imgbox.com/bb/bb/B_o.png[/img][/url] " +
		"[url=https://imgbox.com/C][img=300]https://images2.imgbox.com/cc/cc/C_o.png[/img][/url]" +
		"[/center]\n\n" +
		"[center][spoiler=Other files]" +
		"[url=https://imgbox.com/D][img=300]https://images2.imgbox.com/dd/dd/D_o.png[/img][/url]" +
		"[/spoiler][/center]"

	report := bbcode.CleanUnit3DDescription(desc, "https://example.org")

	if report.Description != "[center]Stranger.Things.S05E01[/center]" {
		t.Fatalf("expected non-screenshot text to be preserved, got %q", report.Description)
	}
	if len(report.Images) != 3 {
		t.Fatalf("expected first screenshot set only (3 images), got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://images2.imgbox.com/aa/aa/A_o.png" {
		t.Fatalf("unexpected first image %q", report.Images[0].ImgURL)
	}
	if report.Images[1].ImgURL != "https://images2.imgbox.com/bb/bb/B_o.png" {
		t.Fatalf("unexpected second image %q", report.Images[1].ImgURL)
	}
	if report.Images[2].ImgURL != "https://images2.imgbox.com/cc/cc/C_o.png" {
		t.Fatalf("unexpected third image %q", report.Images[2].ImgURL)
	}
}

func TestCleanHDBDescription(t *testing.T) {
	desc := "Text\n[url=https://imgbox.com/abc][img]https://thumbs2.imgbox.com/abc_t.png[/img][/url]\nhttps://hdbits.org/x"
	report := hdb.CleanDescription(desc)

	if report.Description != "Text" {
		t.Fatalf("expected description to be cleaned, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].RawURL != "https://images2.imgbox.com/abc_o.png" {
		t.Fatalf("expected raw url conversion, got %q", report.Images[0].RawURL)
	}
}

func TestCleanHDBDescriptionRemovesEmptyURLTags(t *testing.T) {
	desc := "Text\n[url=][/url] [url=][/url] [url=][/url] [url=][/url]"
	report := hdb.CleanDescription(desc)
	if report.Description != "Text" {
		t.Fatalf("expected empty url tags removed, got %q", report.Description)
	}
}

func TestCleanBHDDescription(t *testing.T) {
	desc := "hello\n[url=https://example.com/full/a][img]https://example.com/a.png[/img][/url]\n[img]https://example.com/b.webp[/img]"
	report := bhd.CleanDescription(desc, bhd.BBCodeOptions{Framestor: true, Flux: true})

	if report.Description != "[code]hello[/code]" {
		t.Fatalf("expected code block description, got %q", report.Description)
	}
	if len(report.Images) != 2 {
		t.Fatalf("expected 2 images, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://example.com/a.png" || report.Images[0].WebURL != "https://example.com/full/a" {
		t.Fatalf("unexpected first image %+v", report.Images[0])
	}
	if report.Images[1].ImgURL != "https://example.com/b.webp" {
		t.Fatalf("unexpected second image %+v", report.Images[1])
	}
	if len(report.Artifacts) != 1 {
		t.Fatalf("expected 1 artifact, got %d", len(report.Artifacts))
	}
	if report.Artifacts[0].Name != "bhd.nfo" {
		t.Fatalf("unexpected artifact name %q", report.Artifacts[0].Name)
	}
}

func TestCleanBHDDescriptionRemovesOrphanedEmptyAlign(t *testing.T) {
	desc := "[center][code] Screenshots have been tonemapped for reference [/code][/center]\n\n[align=center]\n[url=https://img.example/a.jpg][img]https://img.example/a.jpg[/img][/url]\n[/align]"
	report := bhd.CleanDescription(desc, bhd.BBCodeOptions{})

	if report.Description != "" {
		t.Fatalf("expected empty wrapper bbcode removed, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://img.example/a.jpg" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanBHDDescriptionRemovesKnownBotSignatures(t *testing.T) {
	desc := strings.Join([]string{
		"Body",
		"[center][b]Uploaded Using [url=https://github.com/HDInnovations/UNIT3D]UNIT3D[/url] Auto Uploader[/b][/center]",
		"[center][url=https://github.com/z-ink/uploadrr][img=300]https://i.ibb.co/2NVWb0c/uploadrr.webp[/img][/url][/center]",
		"[center][url=https://github.com/edge20200/Only-Uploader]Powered by Only-Uploader[/url][/center]",
		"[center][url=/torrents?perPage=50&name=Example][/url][/center]",
		"[right]Created by Upload Assistant[/right]",
		"[right][url=https://github.com/Audionut/Upload-Assistant][size=4]Created by Upload Assistant v7.0.2[/size][/url][/right]",
		"[center][url=https://github.com/Audionut/Upload-Assistant][size=4]Created by Upload Assistant 7.0.2[/size][/url][/center]",
		"[right][url=https://github.com/wastaken7/Upload-Assistant][size=4]Shared with Upload-Assistant v3.7 (fork)[/size][/url][/right]",
		"[right][url=https://github.com/wastaken7/Upload-Assistant][size=4]Shared with Upload-Assistant v10.12.345 (fork)[/size][/url][/right]",
	}, "\n")
	report := bhd.CleanDescription(desc, bhd.BBCodeOptions{})

	if report.Description != "Body" {
		t.Fatalf("expected bot signatures removed, got %q", report.Description)
	}
	if len(report.Images) != 0 {
		t.Fatalf("expected bot images removed with signatures, got %d", len(report.Images))
	}
}

func TestCleanBHDDescriptionKeepsCenteredScreenshotBeforeAitherFooter(t *testing.T) {
	desc := strings.Join([]string{
		"Body",
		"[center][url=https://web.example/1][img=350]https://raw.example/1.png[/img][/url][/center]",
		"[center][b][size=20]brush[/size][/b] This is an internal release which was first released exclusively on Aither. Cheers to all the Aither users[/center]",
	}, "\n\n")
	report := bhd.CleanDescription(desc, bhd.BBCodeOptions{})

	if report.Description != "Body" {
		t.Fatalf("expected body preserved and footer stripped, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image retained, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://raw.example/1.png" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanPTPDescriptionRemovesKnownBotSignatures(t *testing.T) {
	desc := strings.Join([]string{
		"Body",
		"[center][b]Uploaded Using [url=https://github.com/HDInnovations/UNIT3D]UNIT3D[/url] Auto Uploader[/b][/center]",
		"[center][url=https://github.com/z-ink/uploadrr][img=300]https://i.ibb.co/2NVWb0c/uploadrr.webp[/img][/url][/center]",
		"[center][url=https://github.com/edge20200/Only-Uploader]Powered by Only-Uploader[/url][/center]",
		"[center][url=/torrents?perPage=50&name=Example][/url][/center]",
		"[center][b][size=20]brush[/size][/b] This is an internal release which was first released exclusively on Aither. Cheers to all the Aither users[/center]",
		"[right]Created by Upload Assistant[/right]",
		"[right][url=https://github.com/Audionut/Upload-Assistant][size=4]Created by Upload Assistant v7.0.2[/size][/url][/right]",
		"[center][url=https://github.com/Audionut/Upload-Assistant][size=4]Created by Upload Assistant 7.0.2[/size][/url][/center]",
		"[right][url=https://github.com/wastaken7/Upload-Assistant][size=4]Shared with Upload-Assistant v3.7 (fork)[/size][/url][/right]",
		"[right][url=https://github.com/wastaken7/Upload-Assistant][size=4]Shared with Upload-Assistant v10.12.345 (fork)[/size][/url][/right]",
	}, "\n")
	report := ptp.CleanDescription(desc, "")

	if report.Description != "Body" {
		t.Fatalf("expected bot signatures removed, got %q", report.Description)
	}
	if len(report.Images) != 0 {
		t.Fatalf("expected bot images removed with signatures, got %d", len(report.Images))
	}
}

func TestCleanPTPDescriptionKeepsCenteredScreenshotBeforeAitherFooter(t *testing.T) {
	desc := strings.Join([]string{
		"Body",
		"[center][img]https://raw.example/1.png[/img][/center]",
		"[center][b][size=20]brush[/size][/b] This is an internal release which was first released exclusively on Aither. Cheers to all the Aither users[/center]",
	}, "\n\n")
	report := ptp.CleanDescription(desc, "")

	if report.Description != "Body" {
		t.Fatalf("expected body preserved and footer stripped, got %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image retained, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://raw.example/1.png" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanPTPDescription(t *testing.T) {
	desc := "&bull; item\n[quote]x[/quote]\nhttps://example.com/test.jpg"
	report := ptp.CleanDescription(desc, "")

	if report.Description != "- item\n[code]x[/code]" {
		t.Fatalf("unexpected description %q", report.Description)
	}
	if len(report.Images) != 1 {
		t.Fatalf("expected 1 image, got %d", len(report.Images))
	}
	if report.Images[0].ImgURL != "https://example.com/test.jpg" {
		t.Fatalf("unexpected image url %q", report.Images[0].ImgURL)
	}
}

func TestCleanPTPDescriptionRemovesWidthStyledImageBlocks(t *testing.T) {
	desc := `[align=center]
[url=https://pixhost.to/fv71hr.png][img width=350]https://pixhost.to/fv71hr.png[/img][/url]
[/align]`
	report := ptp.CleanDescription(desc, "")

	if strings.Contains(report.Description, "[url=][img][/img][/url]") {
		t.Fatalf("expected no orphaned empty image tags, got %q", report.Description)
	}
	if strings.TrimSpace(report.Description) != "" {
		t.Fatalf("expected screenshot-only description to be removed, got %q", report.Description)
	}
}

func TestNormalizeImageRawURLConvertsPixhostThumbURL(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "current domain",
			in:   "https://t1.pixhost.cc/thumbs/11645/685417513_file-upload-0.png",
			want: "https://img1.pixhost.cc/images/11645/685417513_file-upload-0.png",
		},
		{
			name: "mixed case current domain",
			in:   "https://T1.PixHost.Cc/thumbs/11645/685417513_file-upload-0.png",
			want: "https://img1.pixhost.cc/images/11645/685417513_file-upload-0.png",
		},
		{
			name: "legacy domain",
			in:   "https://t1.pixhost.to/thumbs/11645/685417513_file-upload-0.png",
			want: "https://img1.pixhost.to/images/11645/685417513_file-upload-0.png",
		},
		{
			name: "exact current host",
			in:   "https://pixhost.cc/thumbs/11645/685417513_file-upload-0.png",
			want: "https://pixhost.cc/images/11645/685417513_file-upload-0.png",
		},
		{
			name: "foreign suffix current domain",
			in:   "https://t1.evilpixhost.cc/thumbs/11645/685417513_file-upload-0.png",
			want: "https://t1.evilpixhost.cc/thumbs/11645/685417513_file-upload-0.png",
		},
		{
			name: "foreign suffix legacy domain",
			in:   "https://t1.evilpixhost.to/thumbs/11645/685417513_file-upload-0.png",
			want: "https://t1.evilpixhost.to/thumbs/11645/685417513_file-upload-0.png",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			value := bbcode.NormalizeImageRawURL(tt.in)
			if value != tt.want {
				t.Fatalf("unexpected normalized value %q", value)
			}
		})
	}
}

func TestNormalizeImageRawURLConvertsAdditionalFullSizeHosts(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"imgbox numbered host", "https://thumbs3.imgbox.com/a/shot_t.webp", "https://images3.imgbox.com/a/shot_o.webp"},
		{"onlyimage medium", "https://img.onlyimage.org/Ab12.md.png", "https://img.onlyimage.org/Ab12.png"},
		{"onlyimage page", "https://onlyimage.org/image/Ab12", "https://img.onlyimage.org/Ab12.png"},
		{"beyondhd thumbnail", "https://img.beyondhd.co/a/shot.th.webp", "https://img.beyondhd.co/a/shot.webp"},
		{"ptscreens thumbnail", "https://ptscreens.com/a/shot.thumb.jpg", "https://ptscreens.com/a/shot.jpg"},
		{"blutopia medium", "https://img.blutopia.cc/a/shot.md.png", "https://img.blutopia.cc/a/shot.png"},
		{"wsrv source", "https://wsrv.nl/?url=https%3A%2F%2Fimg.onlyimage.org%2FAb12.md.png", "https://img.onlyimage.org/Ab12.png"},
		{"Aither proxy for Blutopia", "https://wsrv.aither.cc/?url=https%3A%2F%2Fimg.blutopia.cc%2Fshot.md.png", "https://img.blutopia.cc/shot.png"},
		{"OnlyImage unsupported suffix", "https://img.onlyimage.org/Ab12.th.png", "https://img.onlyimage.org/Ab12.th.png"},
		{"foreign wsrv host", "https://wsrv.nl.evil.example/?url=https%3A%2F%2Fimg.onlyimage.org%2FAb12.md.png", "https://wsrv.nl.evil.example/?url=https%3A%2F%2Fimg.onlyimage.org%2FAb12.md.png"},
		{"foreign suffix host", "https://img.evilonlyimage.org/Ab12.md.png", "https://img.evilonlyimage.org/Ab12.md.png"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := bbcode.NormalizeImageRawURL(test.in); got != test.want {
				t.Fatalf("normalized URL = %q, want %q", got, test.want)
			}
		})
	}
}

func TestCleanPTPDescriptionKeepsComparisonAndFullSizeImages(t *testing.T) {
	const block = "[comparison=Source, Encode]\r\n[img]https://img.onlyimage.org/Compare.png[/img]\r\n[/comparison]"
	description := "Notes\n" + block + "\n[img]https://img.onlyimage.org/Ab12.png[/img]\n" +
		"https://passthepopcorn.me/i/direct.webp"
	report := ptp.CleanDescription(description, "")
	if !strings.Contains(report.Description, block) || strings.Contains(strings.ReplaceAll(report.Description, block, ""), "Ab12.png") {
		t.Fatalf("comparison or screenshot body changed incorrectly: %q", report.Description)
	}
	if len(report.Images) != 2 || report.Images[0].RawURL != "https://img.onlyimage.org/Ab12.png" ||
		report.Images[1].RawURL != "https://passthepopcorn.me/i/direct.webp" {
		t.Fatalf("PTP full-size images = %#v", report.Images)
	}
}

func TestCleanPTPDescriptionKeepsFullSizeStaticImage(t *testing.T) {
	t.Parallel()
	const source = "https://passthepopcorn.me/static/screenshot.jpg"
	report := ptp.CleanDescription("[img]"+source+"[/img]", "")
	if len(report.Images) != 1 || report.Images[0].RawURL != source {
		t.Fatalf("PTP static full-size image = %#v", report.Images)
	}
}

func TestIsOnlyBBCode(t *testing.T) {
	if !bbcode.IsOnlyTags("[b][/b]") {
		t.Fatal("expected only bbcode to be true")
	}
	if bbcode.IsOnlyTags("text [b][/b]") {
		t.Fatal("expected text to be false")
	}
}

func TestPTPDescriptionPreservesInternalBlankLines(t *testing.T) {
	const wanted = "First paragraph.\n\nSecond paragraph.\n\n\nThird paragraph."
	const source = "First paragraph.\r\n\r\nSecond paragraph.\r\n\r\n\r\nThird paragraph."
	if got := ptp.CleanDescription(source, "").Description; got != wanted {
		t.Fatalf("cleaned PTP description = %q, want %q", got, wanted)
	}
}
