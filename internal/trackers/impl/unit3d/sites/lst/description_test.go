// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	descriptionunit3d "github.com/autobrr/upbrr/internal/description/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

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
