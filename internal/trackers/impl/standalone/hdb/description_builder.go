// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package hdb

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

var (
	hdbImgSizedPattern = regexp.MustCompile(`(?i)\[img=\d+\]`)
	hdbSizePattern     = regexp.MustCompile(`(?i)\[/size\]|\[size=\d+\]`)
	hdbSpoilerPattern  = regexp.MustCompile(`(?i)\[spoiler([^\]]*)\]`)
	hdbCompPattern     = regexp.MustCompile(`(?i)\[comparison=([^\]]+)\]([\s\S]*?)\[/comparison\]`)
	hdbImgURLPattern   = regexp.MustCompile(`(?i)(https?://[^\s\]]+\.(?:png|jpg|jpeg|webp))`)
	hdbURLImgPattern   = regexp.MustCompile(`(?is)\[url=(https?://[^\]]+)\]\s*\[img(?:[^\]]*)?\](https?://[^\[]+?)\[/img\]\s*\[/url\]`)
	hdbImgBlockPattern = regexp.MustCompile(`(?is)\[img(?:[^\]]*)?\](https?://[^\[]+?)\[/img\]`)
	hdbUARegex         = regexp.MustCompile(
		`(?is)\[(?:right|align=right)\]\s*\[url=https://github\.com/(?:Audionut|autobrr)/upbrr\].*?\[/url\]\s*\[/(?:right|align)\]`,
	)
	hdbEmptyWrapperTag = regexp.MustCompile(`(?is)\[(?:center|align=center)\]\s*\[/(?:center|align)\]`)
)

// BuildDescription builds HDB-compatible BBCode from retained description
// text and resolved image assets. Disc-menu images render in their own section
// before normal screenshots; cancellation and disc-metadata read failures are
// returned to the caller.
func BuildDescription(
	ctx context.Context,
	meta api.UploadSubject,
	appConfig config.Config,
	keptDescription string,
	menuImages []api.ScreenshotImage,
	screenshots []api.ScreenshotImage,
) (string, error) {
	select {
	case <-ctx.Done():
		return "", fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	discSection, err := buildDiscSection(meta, appConfig.MainSettings.DBPath, appConfig.Description.VOBReportLabel)
	if err != nil {
		return "", err
	}
	return composeDescription(meta, appConfig.Description, keptDescription, menuImages, screenshots, discSection), nil
}

func composeDescription(
	meta api.UploadSubject,
	defaults config.DescriptionSettingsConfig,
	keptDescription string,
	menuImages, screenshots []api.ScreenshotImage,
	discSection string,
) string {
	keptDescription = trackers.StripDescriptionSignatures(keptDescription)
	keptDescription, discReports := description.SplitLeadingDiscReports(keptDescription)
	keptDescription, audioAnalysis := description.SplitTrailingSourceAudioSpoiler(keptDescription)
	audioAnalysis = description.RelabelAnalysis(audioAnalysis, defaults.AudioPlotsLabel, defaults.HDRPlotsLabel)
	keptDescription, comparisonBlock := description.SeparateGeneratedComparison(keptDescription, defaults, false)
	var parts []description.Section
	appendPart := func(id, text string) { parts = description.AppendSection(parts, id, text) }

	if strings.EqualFold(strings.TrimSpace(meta.Type), "WEBDL") && strings.TrimSpace(meta.ServiceLongName) != "" && strings.TrimSpace(keptDescription) == "" {
		appendPart("web_source", fmt.Sprintf("[center][quote]This release is sourced from %s[/quote][/center]", strings.TrimSpace(meta.ServiceLongName)))
	}

	if strings.TrimSpace(discSection) != "" {
		appendPart("mediainfo", discSection)
	}

	if transformed := transformBaseDescription(keptDescription, len(menuImages) > 0 || len(screenshots) > 0); strings.TrimSpace(transformed) != "" {
		appendPart("kept", transformed)
	}

	if text := transformBaseDescription(comparisonBlock, false); text != "" {
		appendPart("comparison", text)
	}
	if len(menuImages) > 0 {
		if header := strings.TrimSpace(defaults.DiscMenuHeader); header != "" {
			appendPart("disc_menu", header)
		}
		if section := buildDiscScreenshotSections(meta, menuImages, 0); section != "" {
			appendPart("disc_menu", section)
		}
	}
	if audioAnalysis != "" {
		appendPart("audio_analysis", transformBaseDescription(audioAnalysis, false))
	}

	if discReports != "" {
		appendPart("screenshots", transformBaseDescription(discReports, false))
	}
	if section := buildScreenshotSection(screenshots, meta.Options.Screens); section != "" {
		appendPart("screenshots", section)
	}

	if signature := strings.TrimSpace(defaults.CustomSignature); signature != "" {
		appendPart("", signature)
	}

	return normalize(description.FormatSections(parts, defaults))
}

func buildDiscSection(meta api.UploadSubject, dbPath, vobLabel string) (string, error) {
	if media := trackers.ReadDVDVOBMediaInfo(meta); media != "" {
		return quoteVOBReport(media, vobLabel), nil
	}

	if !strings.EqualFold(strings.TrimSpace(meta.DiscType), "BDMV") {
		return "", nil
	}

	content, err := trackers.ReadBDInfoForDescription(dbPath, meta)
	if err != nil {
		return "", fmt.Errorf("description: HDB read BDInfo: %w", err)
	}
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return "", nil
	}
	return "[quote]" + trimmed + "[/quote]", nil
}

func quoteVOBReport(report, label string) string {
	return "[quote=" + cmp.Or(description.MarkupLabel(label), "VOB MediaInfo") + "]" + report + "[/quote]"
}

func transformBaseDescription(value string, stripScreens bool) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	transformed := trimmed
	transformed = hdbUARegex.ReplaceAllString(transformed, "")
	if stripScreens {
		transformed = hdbURLImgPattern.ReplaceAllString(transformed, "")
		transformed = hdbImgBlockPattern.ReplaceAllString(transformed, "")
		transformed = hdbEmptyWrapperTag.ReplaceAllString(transformed, "")
	}
	transformed = strings.ReplaceAll(transformed, "[code]", "[font=monospace]")
	transformed = strings.ReplaceAll(transformed, "[/code]", "[/font]")
	for _, tag := range []string{"user", "left", "right", "sup", "sub", "alert", "note", "hr", "ul", "ol"} {
		transformed = strings.ReplaceAll(transformed, "["+tag+"]", "")
		transformed = strings.ReplaceAll(transformed, "[/"+tag+"]", "")
	}
	transformed = strings.ReplaceAll(transformed, "[align=left]", "")
	transformed = strings.ReplaceAll(transformed, "[align=right]", "")
	transformed = strings.ReplaceAll(transformed, "[/align]", "")
	transformed = strings.ReplaceAll(transformed, "[h1]", "[u][b]")
	transformed = strings.ReplaceAll(transformed, "[/h1]", "[/b][/u]")
	transformed = strings.ReplaceAll(transformed, "[h2]", "[u][b]")
	transformed = strings.ReplaceAll(transformed, "[/h2]", "[/b][/u]")
	transformed = strings.ReplaceAll(transformed, "[h3]", "[u][b]")
	transformed = strings.ReplaceAll(transformed, "[/h3]", "[/b][/u]")
	transformed = strings.ReplaceAll(transformed, "[*]", "* ")
	transformed = hdbSpoilerPattern.ReplaceAllString(transformed, "[hide$1]")
	transformed = strings.ReplaceAll(transformed, "[/spoiler]", "[/hide]")
	transformed = convertComparisonToCentered(transformed, 1000)
	transformed = hdbImgSizedPattern.ReplaceAllString(transformed, "[img]")
	transformed = hdbSizePattern.ReplaceAllString(transformed, "")
	return normalize(transformed)
}

func convertComparisonToCentered(value string, maxWidth int) string {
	return hdbCompPattern.ReplaceAllStringFunc(value, func(match string) string {
		parts := hdbCompPattern.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		sourcePart := strings.TrimSpace(parts[1])
		imagePart := strings.TrimSpace(parts[2])
		sources := splitCSV(sourcePart)
		if len(sources) == 0 {
			return match
		}
		images := hdbImgURLPattern.FindAllString(imagePart, -1)
		if len(images) == 0 {
			return match
		}
		screensPerLine := len(sources)
		if screensPerLine <= 0 {
			return match
		}
		imgSize := min(maxWidth/screensPerLine, 350)
		rows := make([]string, 0)
		line := make([]string, 0, screensPerLine)
		for _, img := range images {
			u := strings.TrimSpace(img)
			if u == "" {
				continue
			}
			line = append(line, "[url="+u+"][img="+strconv.Itoa(imgSize)+"]"+u+"[/img][/url]")
			if len(line) == screensPerLine {
				rows = append(rows, strings.Join(line, ""))
				line = line[:0]
			}
		}
		return "[center]" + strings.Join(sources, " | ") + "\n" + strings.Join(rows, "\n") + "[/center]"
	})
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func buildScreenshotSection(images []api.ScreenshotImage, maxCount int) string {
	if len(images) == 0 {
		return ""
	}
	limit := len(images)
	if maxCount > 0 && maxCount < limit {
		limit = maxCount
	}
	parts := make([]string, 0, limit+2)
	parts = append(parts, "[center]")
	for _, image := range images[:limit] {
		imgURL := strings.TrimSpace(image.ImgURL)
		if imgURL == "" {
			imgURL = strings.TrimSpace(image.RawURL)
		}
		webURL := strings.TrimSpace(image.WebURL)
		if imgURL == "" {
			continue
		}
		if webURL != "" {
			parts = append(parts, "[url="+webURL+"][img]"+imgURL+"[/img][/url]")
			continue
		}
		parts = append(parts, "[img]"+imgURL+"[/img]")
	}
	parts = append(parts, "[/center]")
	return strings.Join(parts, "")
}

func buildDiscScreenshotSections(meta api.UploadSubject, images []api.ScreenshotImage, maxCount int) string {
	if len(meta.Disc.Items) < 2 {
		return buildScreenshotSection(images, maxCount)
	}
	if maxCount > 0 && maxCount < len(images) {
		images = images[:maxCount]
	}
	parts := make([]string, 0, len(meta.Disc.Items)+1)
	used := make(map[int]struct{}, len(images))
	for _, disc := range meta.Disc.Items {
		group := make([]api.ScreenshotImage, 0)
		for index, image := range images {
			if image.DiscID != disc.ID {
				continue
			}
			group = append(group, image)
			used[index] = struct{}{}
		}
		if section := buildScreenshotSection(group, 0); section != "" {
			parts = append(parts, "[b]"+safeDiscLabel(disc.Name)+"[/b]\n"+section)
		}
	}
	unscoped := make([]api.ScreenshotImage, 0, len(images)-len(used))
	for index, image := range images {
		if _, ok := used[index]; !ok {
			unscoped = append(unscoped, image)
		}
	}
	if section := buildScreenshotSection(unscoped, 0); section != "" {
		parts = append(parts, section)
	}
	return strings.Join(parts, "\n\n")
}

func safeDiscLabel(value string) string {
	value = strings.ReplaceAll(value, "[", "(")
	value = strings.ReplaceAll(value, "]", ")")
	value = strings.ReplaceAll(value, "\r", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	return strings.Join(strings.Fields(value), " ")
}

func normalize(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	re := regexp.MustCompile(`\n{3,}`)
	return strings.TrimSpace(re.ReplaceAllString(trimmed, "\n\n"))
}

func descriptionDefaultsLayout(_ config.TrackerConfig) []trackers.DescriptionLayoutItem {
	return []trackers.DescriptionLayoutItem{
		{
			ID:         "web_source",
			Label:      "Web source notice",
			CanCompact: true,
		},
		{
			ID:         "mediainfo",
			Label:      "VOB MediaInfo or BDInfo",
			CanCompact: true,
			Fields:     []string{"VOBReportLabel"},
		},
		{
			ID:         "kept",
			Label:      "Imported or custom text",
			CanCompact: true,
		},
		trackers.ComparisonLayoutItem(),
		{
			ID:         "disc_menu",
			Label:      "Disc menus",
			CanCompact: true,
			Fields:     []string{"DiscMenuHeader"},
		},
		{
			ID:         "audio_analysis",
			Label:      "Audio and HDR analysis",
			CanCompact: true,
			Fields:     []string{"AudioPlotsLabel", "HDRPlotsLabel"},
		},
		{
			ID:         "screenshots",
			Label:      "Screenshots and disc reports",
			CanCompact: true,
		},
		{Label: "Signature footer", Fields: []string{"CustomSignature"}},
	}
}

func renderDescriptionSample(
	_ context.Context,
	sample trackers.DescriptionSample,
	defaults config.DescriptionSettingsConfig,
	_ config.TrackerConfig,
) (string, error) {
	var report string
	switch sample.Subject.DiscType {
	case "DVD":
		report = quoteVOBReport(sample.Subject.DVDVOBMediaInfoText, defaults.VOBReportLabel)
	case "BDMV":
		report = "[quote]" + sample.Report + "[/quote]"
	}
	if sample.Subject.EpisodeInt > 0 {
		// The episode sample previews the notice used when no release notes exist.
		sample.Assets.Description = ""
	}
	return composeDescription(sample.Subject, defaults, sample.Assets.Description, sample.Assets.MenuImages, sample.Assets.Screenshots, report), nil
}
