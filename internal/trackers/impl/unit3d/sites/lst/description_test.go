// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	descriptionunit3d "github.com/autobrr/upbrr/internal/description/unit3d"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestLSTComposedDescriptionSourceDocumentation(t *testing.T) {
	const rule = "language_source_documentation"
	profile := Profile()
	definition := unit3d.NewWithProfile(profile)
	for _, test := range []struct {
		name, body, reason string
		subject            api.UploadSubject
		disposition        api.RuleDisposition
	}{
		{
			name:        "internal remux with screenshot and empty source heading",
			body:        "[url=https://images.example.invalid/view][img]https://images.example.invalid/screen.png[/img][/url]\nSource:",
			subject:     api.UploadSubject{Type: "REMUX", Internal: true},
			reason:      "the final description is missing source references, source comparisons, eac3to logs",
			disposition: api.RuleDispositionStrict,
		},
		{
			name:        "personal encode",
			subject:     api.UploadSubject{Type: "ENCODE", PersonalRelease: true},
			reason:      "the final description is missing source references, source comparisons, encode logs",
			disposition: api.RuleDispositionStrict,
		},
		{
			name:        "ordinary encode with comparison link",
			body:        "[url=https://slow.pics/c/example]Frame pairs[/url]",
			subject:     api.UploadSubject{Type: "ENCODE"},
			reason:      "the final description is missing source references, encode logs",
			disposition: api.RuleDispositionAdvisory,
		},
		{
			name:    "personal remux with linked evidence",
			body:    "[url=https://examples.invalid/artifacts]Evidence[/url]",
			subject: api.UploadSubject{Type: "REMUX", PersonalRelease: true},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := test.subject
			description, err := definition.RenderDescriptionSample(t.Context(), trackers.DescriptionSample{
				Subject: meta,
				Assets:  trackers.DescriptionAssets{Description: test.body},
			}, config.DescriptionSettingsConfig{}, config.TrackerConfig{})
			if err != nil || !strings.Contains(description, "[url=https://github.com/autobrr/upbrr]") {
				t.Fatalf("expected composed description with default footer, got %q, err=%v", description, err)
			}
			meta.DescriptionGroupsFinal = true
			meta.DescriptionOverride = description
			failures := presentationReviewFailures(api.NewTrackerValidationSubject(meta, "LST"))
			requireLSTValidationFailure(t, failures, rule, api.RuleDispositionAdvisory, api.MetadataEvidenceStatusPartial)
			var complete api.RuleFailure
			for _, failure := range failures {
				if failure.Rule == rule && failure.EvidenceStatus == api.MetadataEvidenceStatusComplete {
					complete = failure
					break
				}
			}
			if complete.Disposition != test.disposition || complete.Reason != test.reason {
				t.Errorf("complete finding = %+v, want %s %q", complete, test.disposition, test.reason)
			}
			err = profile.Site.ValidateFinalDescription(meta, description, "", "")
			if test.disposition == api.RuleDispositionStrict {
				if err == nil || err.Error() != "LST: "+test.reason {
					t.Errorf("final validation = %v, want %q", err, test.reason)
				}
			} else if err != nil {
				t.Errorf("final validation rejected the description: %v", err)
			}
		})
	}
}

func TestPromotedDocumentationChecksFinalDescriptionAndRemuxLogType(t *testing.T) {
	meta := api.UploadSubject{Type: "REMUX", Internal: true}
	description := "[b]Source[/b]: Example retail disc\n" +
		"[comparison=Source,Encode]https://images.example.invalid/example.png[/comparison]\n" +
		"x265 [info]: encode complete"
	meta.DescriptionOverride = description +
		"\n[url=https://images.example.invalid/page][img]https://images.example.invalid/screen.png[/img][/url]"
	for _, failure := range presentationReviewFailures(api.NewTrackerValidationSubject(meta, "LST")) {
		if failure.Disposition == api.RuleDispositionStrict {
			t.Fatalf("pending description blocked: %+v", failure)
		}
	}
	meta.DescriptionGroupsFinal = true
	requireLSTValidationFailure(t, presentationReviewFailures(api.NewTrackerValidationSubject(meta, "LST")),
		"language_source_documentation", api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)
	if err := validateFinalDescription(meta, meta.DescriptionOverride, "", ""); err == nil || !strings.Contains(err.Error(), "eac3to logs") {
		t.Fatalf("remux incorrectly accepted an encode log: %v", err)
	}
	if err := validateFinalDescription(meta, description+"\neac3to v3.52\nDone.", "", ""); err != nil {
		t.Fatalf("remux documentation markers rejected: %v", err)
	}
	meta.Type = "ENCODE"
	if err := validateFinalDescription(meta, description, "", ""); err != nil {
		t.Fatalf("encode documentation markers rejected: %v", err)
	}
	emptyComparison := "[b]Source[/b]: Example retail disc\n[comparison=Source,Encode][/comparison]\nx265 [info]: encode complete"
	if err := validateFinalDescription(meta, emptyComparison, "", ""); err == nil || !strings.Contains(err.Error(), "source comparisons") {
		t.Fatalf("empty comparison markup escaped final-description validation: %v", err)
	}
	if err := validateFinalDescription(meta, "[url]https://examples.invalid/artifacts[/url]", "", ""); err != nil {
		t.Fatalf("unread linked evidence treated as absent: %v", err)
	}
}

func TestPromotedDocumentationRecognizesSourceHeadingsAndImageComparisons(t *testing.T) {
	const source = "[b]Source[/b]\nExample.2026.1080p.BluRay.AVC-GRP"
	const bracketedSource = "[GRP] Example (2026) [1080p BluRay AVC]"
	const comparison = "\n[comparison=Source,Encode]https://images.example.invalid/example.png[/comparison]"
	const images = "[img]https://images.example.invalid/source.png[/img]\n" +
		"[url=https://images.example.invalid/encode][img]https://images.example.invalid/encode.png[/img][/url]"
	const log = "\nx265 [info]: encode complete"
	const rule = "language_source_documentation"
	for _, test := range []struct {
		name, description, missing string
	}{
		{name: "source heading", description: source + comparison},
		{
			name:        "code-wrapped source",
			description: "Source:\n[code]Example.2026.1080p.BluRay.AVC-GRP[/code]" + comparison,
		},
		{
			name:        "code-wrapped source with bracketed group",
			description: "Source:\n[code]" + bracketedSource + "[/code]" + comparison,
		},
		{
			name:        "unwrapped source with bracketed group",
			description: "Source:\n[Example Team] Example (2026) [1080p BluRay AVC]" + comparison,
		},
		{name: "paired images", description: "Source: Example retail disc\n[spoiler=Source vs Encode]" + images + "[/spoiler]"},
		{
			name:        "empty source heading",
			description: "[b]Source[/b]:" + comparison,
			missing:     "source references",
		},
		{
			name:        "empty source followed by video details",
			description: "[b]Source[/b]\n[b]Video:[/b] HEVC 1080p" + comparison,
			missing:     "source references",
		},
		{
			name:        "empty source followed by video codec",
			description: "[b]Source[/b]\n[b]Video Codec:[/b] HEVC" + comparison,
			missing:     "source references",
		},
		{
			name:        "empty source followed by spoiler",
			description: "Source:\n[spoiler] Release notes\nAdditional details.[/spoiler]" + comparison,
			missing:     "source references",
		},
		{
			name:        "empty source followed by image",
			description: "Source:\n[img=350]https://images.example.invalid/example.png[/img]" + comparison,
			missing:     "source references",
		},
		{
			name:        "empty code-wrapped source",
			description: "Source:\n[code]\n \t\n[/code]\nNothing else to add." + comparison,
			missing:     "source references",
		},
		{
			name:        "explicit video source",
			description: "[b]Source[/b]\n[b]Video Source:[/b] Example retail disc" + comparison,
		},
		{
			name:        "video source on the next line",
			description: "[b]Source[/b]\n[b]Video Source:[/b]\nExample retail disc" + comparison,
		},
		{
			name:        "empty comparison spoiler",
			description: source + "\n[spoiler=Source vs Encode][/spoiler]\n" + images,
			missing:     "source comparisons",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := api.UploadSubject{
				Type:                   "ENCODE",
				Internal:               true,
				DescriptionGroupsFinal: true,
				DescriptionOverride:    test.description + log,
			}
			err := validateFinalDescription(meta, meta.DescriptionOverride, "", "")
			failures := presentationReviewFailures(api.NewTrackerValidationSubject(meta, "LST"))
			requireLSTValidationFailure(t, failures, rule, api.RuleDispositionAdvisory, api.MetadataEvidenceStatusPartial)
			if test.missing != "" {
				if err == nil || !strings.Contains(err.Error(), test.missing) {
					t.Fatalf("expected missing %s, got %v", test.missing, err)
				}
				requireLSTValidationFailure(t, failures, rule, api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)
				return
			}
			if err != nil {
				t.Fatalf("description evidence rejected: %v", err)
			}
			for _, failure := range failures {
				if failure.Rule == rule && failure.Disposition == api.RuleDispositionStrict {
					t.Fatalf("description evidence blocked: %+v", failure)
				}
			}
		})
	}
}

func lstDescriptionScreenshots(meta *api.UploadSubject) string {
	meta.ExactMedia = &api.ExactMediaAssets{}
	images := make([]string, 0, 3)
	for i := range 3 {
		raw := fmt.Sprintf("https://images.example.invalid/full-%d.png", i)
		imagePath := filepath.Join("screenshots", fmt.Sprintf("screen-%d.png", i))
		meta.ExactMedia.Screenshots = append(meta.ExactMedia.Screenshots, api.ScreenshotImage{
			Path:    imagePath,
			Purpose: api.ScreenshotPurposeFinal,
			Format:  "png",
		})
		meta.ExactMedia.ScreenshotUploads = append(meta.ExactMedia.ScreenshotUploads, api.UploadedImageLink{
			ImagePath: imagePath,
			RawURL:    raw,
			ImgURL:    fmt.Sprintf("https://images.example.invalid/thumb-%d.png", i),
			WebURL:    fmt.Sprintf("https://images.example.invalid/page-%d", i),
		})
		images = append(images, "[img]"+raw+"[/img]")
	}
	if meta.TrackerQuestionnaireAnswers == nil {
		meta.TrackerQuestionnaireAnswers = make(map[string]map[string]string)
	}
	if meta.TrackerQuestionnaireAnswers["LST"] == nil {
		meta.TrackerQuestionnaireAnswers["LST"] = make(map[string]string)
	}
	return strings.Join(images, "\n")
}

func countPreparedDescriptionImages(meta api.UploadSubject, description string) int {
	return countDescriptionScreenshotReferences(api.NewTrackerValidationSubject(meta, "LST").AssetFacts.ScreenshotReferences, description)
}

func TestLSTFinalDescriptionCountsActualPreparedImages(t *testing.T) {
	meta := api.UploadSubject{}
	description := lstDescriptionScreenshots(&meta)
	for _, tc := range []struct {
		name, description string
		count             int
	}{
		{
			name:        "full images",
			description: description,
			count:       3,
		},
		{name: "text URLs do not embed", description: strings.NewReplacer("[img]", "", "[/img]", "").Replace(description)},
		{name: "code block is literal", description: "[code]" + description + "[/code]"},
		{name: "pre block is literal", description: "[pre]" + description + "[/pre]"},
		{name: "noparse block is literal", description: "[noparse]" + description + "[/noparse]"},
		{name: "comparison is not an image group", description: "[comparison]" + description + "[/comparison]"},
		{name: "unclosed image", description: strings.ReplaceAll(description, "[/img]", "")},
		{
			name:        "repeated image",
			description: strings.Repeat("[img]"+meta.ExactMedia.ScreenshotUploads[0].RawURL+"[/img]", 3),
			count:       1,
		},
		{name: "unprepared images", description: strings.ReplaceAll(description, "full-", "unprepared-")},
		{
			name:        "independent blocks",
			description: strings.ReplaceAll(description, "\n", "\n\nRelease note\n\n"),
			count:       3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := countPreparedDescriptionImages(meta, tc.description); got != tc.count {
				t.Fatalf("prepared image count=%d, want %d", got, tc.count)
			}
		})
	}
	linked := make([]string, 0, len(meta.ExactMedia.ScreenshotUploads))
	for _, link := range meta.ExactMedia.ScreenshotUploads {
		linked = append(linked, "[url="+link.WebURL+"][img=350]"+link.ImgURL+"[/img][/url]")
	}
	if got := countPreparedDescriptionImages(meta, strings.Join(linked, "\n")); got != 3 {
		t.Fatalf("linked thumbnail count=%d", got)
	}
}

func TestLSTFinalDescriptionRequiresDiscParserReports(t *testing.T) {
	meta := api.UploadSubject{}
	description := lstDescriptionScreenshots(&meta)
	meta.DiscType = "BDMV"
	if err := validateFinalDescription(meta, description, "", "arbitrary report"); err == nil {
		t.Fatal("invalid BDInfo accepted")
	}
	if err := validateFinalDescription(meta, description, "", "QUICK SUMMARY:\nPlaylist: 00001.MPLS\nLength: 01:00:00\n"); err != nil {
		t.Fatal(err)
	}
	meta.DiscType = "DVD"
	meta.DVDVOBMediaInfoText = "General\nFormat : MPEG-PS\nVideo\nFormat : MPEG Video"
	if err := validateFinalDescription(meta, description, "General\nFormat : DVD Video", ""); err == nil {
		t.Fatal("missing VOB spoiler accepted")
	}
	for _, label := range []string{"", "Disc video"} {
		final := descriptionunit3d.AppendDVDVOBMediaInfoBlock(description, api.NewDescriptionSubject(meta), label)
		if err := validateFinalDescription(meta, final, meta.DVDVOBMediaInfoText, ""); err == nil {
			t.Fatal("VOB report accepted instead of IFO")
		}
		if err := validateFinalDescription(meta, final, "General\nFormat : DVD Video", ""); err != nil {
			t.Fatal(err)
		}
		if err := validateFinalDescription(meta, strings.Replace(final, meta.DVDVOBMediaInfoText, "Wrong evidence", 1), "General\nFormat : DVD Video", ""); err == nil {
			t.Fatal("spoiler with the wrong report accepted")
		}
	}
}

func TestLSTFinalDescriptionDoesNotCountHostedAliasesAsDistinctScreenshots(t *testing.T) {
	meta := api.UploadSubject{}
	description := lstDescriptionScreenshots(&meta)
	for i := range meta.ExactMedia.ScreenshotUploads {
		meta.ExactMedia.ScreenshotUploads[i].ImagePath = meta.ExactMedia.Screenshots[0].Path
	}
	if got := countPreparedDescriptionImages(meta, description); got != 1 {
		t.Fatalf("same screenshot hosted at three URLs counted %d times", got)
	}
}
