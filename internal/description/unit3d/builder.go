// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode/comparison"
	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	paths "github.com/autobrr/upbrr/internal/pathing/layout"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/pkg/api"
)

const uaSignatureText = "Uploaded by upbrr"
const uaSignatureLink = "https://github.com/autobrr/upbrr"
const dvdVOBMediaInfoHeader = "[spoiler=VOB MediaInfo][code]"
const dvdVOBMediaInfoFooter = "[/code][/spoiler]"

var collapseNewlines = regexp.MustCompile(`\n{3,}`)
var bbcodeImageTag = regexp.MustCompile(`(?is)\[img(?:=[^\]]*)?\](.*?)\[/img\]`)

var unit3DBotSignatureTag = regexp.MustCompile(
	`(?is)(?:\[(?:center|right|align=right)\]\s*(?:\[img=\d+\]https://blutopia\.xyz/favicon\.ico\[/img\]\s*)?\[b\]?Uploaded\s+Using\s+\[url=https://github\.com/HDInnovations/UNIT3D\]UNIT3D\[/url\]\s+Auto\s+Uploader\[/b\]?(?:\s*\[img=\d+\]https://blutopia\.xyz/favicon\.ico\[/img\])?\s*\[/(?:center|right|align)\])|(?:\[center\]\s*\[url=https://github\.com/z-ink/uploadrr\]\[img=\d+\]https://i\.ibb\.co/2NVWb0c/uploadrr\.webp\[/img\]\[/url\]\s*\[/center\])|(?:\[center\]\s*\[url=https://github\.com/edge20200/Only-Uploader\]Powered\s+by\s+Only-Uploader\[/url\]\s*\[/center\])|(?:\[center\]\s*\[url=/torrents\?perPage=\d+&name=[^\]]*\]\s*\[/url\]\s*\[/center\])|(?:\[center\]\s*(?:\[b\]\s*(?:\[size=\d+\])?brush(?:\[/size\])?\s*\[/b\]\s*)?This is an internal release which was first released exclusively on Aither\.\s*Cheers to all the Aither(?:\s+users)?\s*\[/center\])|(?:\[(?:center|right|align=right)\]\s*(?:\[url=[^\]]+\]\s*)?(?:\[size=[^\]]+\]\s*)?(?:Created by(?:\s+[^[]*?)?\s*Upload Assistant(?:\s+v?\d+(?:\.\d+)*)?|Shared\s+with\s+Upload-Assistant\s+v\d+(?:\.\d+)*\s+\(fork\))(?:\s*\[/size\])?(?:\s*\[/url\])?\s*\[/(?:center|right|align)\])`,
)
var unit3DEmptyCenterTag = regexp.MustCompile(`(?is)\[center\]\s*\[/center\]`)
var unit3DAlignBlockTag = regexp.MustCompile(`(?is)\[align=(center|left|right)\](.*?)\[/align\]`)
var unit3DWrapperBlockTag = regexp.MustCompile(`(?is)\[(center|align=(?:center|left|right))\](.*?)\[/(center|align)\]`)
var unit3DWidthImageTag = regexp.MustCompile(`(?i)\[img\s+width=(\d+)\]`)
var unit3DSourceComparisonTag = regexp.MustCompile(
	`(?is)\[spoiler=source_comparisons\]\s*(\[comparison=[^\]]*\].*?\[/comparison\])\s*\[/spoiler\]`,
)

var unit3DUASignatureTag = regexp.MustCompile(
	`(?is)\[(?:right|align=right)\]\s*\[url=https://github\.com/(?:Audionut|autobrr)/upbrr\].*?\[/url\]\s*\[/(?:right|align)\]`,
)

var unit3DNFOBlockTag = regexp.MustCompile(
	`(?is)\[(?:center|align=center)\]\s*\[spoiler=(?:Scene|FraMeSToR) NFO:\]\[code\].*?\[/code\]\[/spoiler\]\s*\[/(?:center|align)\]`,
)

// BuildDescription composes the shared Unit3D upload description from prepared
// metadata and selected images. Existing NFO and known uploader signature
// blocks are removed; when screenshots are supplied, prior screenshot blocks
// are replaced. Case-insensitive duplicate top-level parts are skipped. The
// general MediaInfo payload intended for the upload API is not embedded, though
// DVD VOB MediaInfo may be rendered as a dedicated block.
func BuildDescription(
	ctx context.Context,
	meta api.DescriptionSubject,
	appConfig config.Config,
	_ config.TrackerConfig,
	logger api.Logger,
	keptDescription string,
	menuImages []api.ScreenshotImage,
	screenshots []api.ScreenshotImage,
) (string, error) {
	if len(screenshots) > 0 {
		meta.DescriptionTemplate = StripScreenshotBlocks(meta.DescriptionTemplate)
		keptDescription = StripScreenshotBlocks(keptDescription)
	}
	meta.DescriptionTemplate = stripUnit3DSignature(stripUnit3DNFOBlocks(meta.DescriptionTemplate))
	keptDescription = stripUnit3DSignature(stripUnit3DNFOBlocks(keptDescription))
	description, err := ComposeDescription(ctx, meta, appConfig, logger, keptDescription, menuImages, screenshots)
	if err != nil {
		return "", err
	}
	return finalizeUnit3DDescription(description), nil
}

// ComposeDescription assembles prepared markup, configured sections, and images
// without applying Unit3D cleanup or tag conversion to tracker-owned content.
// Callers own removal of stale signatures, NFO, and screenshot blocks. Composition
// normalizes whitespace outside literal and comparison blocks, skips duplicate
// parts and images, and appends the configured or default signature. Additional
// disc reports precede the screenshot section. A canceled context returns an error.
func ComposeDescription(
	ctx context.Context,
	meta api.DescriptionSubject,
	appConfig config.Config,
	logger api.Logger,
	keptDescription string,
	menuImages []api.ScreenshotImage,
	screenshots []api.ScreenshotImage,
) (string, error) {
	select {
	case <-ctx.Done():
		return "", fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}
	if logger == nil {
		logger = api.NopLogger{}
	}
	keptDescription, discReports := description.SplitLeadingDiscReports(keptDescription)
	keptDescription, analysisSections := description.SplitAnalysisSections(keptDescription)
	keptDescription, comparisonBlock := description.SeparateGeneratedComparison(keptDescription, appConfig.Description, false)
	if comparisonBlock != "" && description.MarkupLabel(appConfig.Description.Labels["comparison.heading"]) != "" {
		comparisonBlock = description.MarkGeneratedSpoiler(comparisonBlock)
	}

	parts := make([]description.Section, 0, 10)
	seenParts := make(map[string]string, 4)
	appendUniquePart := func(value string, logLabel string) {
		normalized := strings.TrimSpace(value)
		if normalized == "" || description.SectionHidden(logLabel, appConfig.Description.ItemOptions) {
			return
		}
		key := strings.ToLower(normalized)
		if previous, ok := seenParts[key]; ok &&
			(previous == logLabel || !description.IsAnalysisSection(previous) || !description.IsAnalysisSection(logLabel)) {
			logger.Debugf("trackers: unit3d desc skipped duplicate part=%s", logLabel)
			return
		}
		seenParts[key] = logLabel
		id := logLabel
		switch id {
		case "menu_header", "menu_images":
			id = "disc_menu"
		case "additional_disc_reports", "screenshot_header", "screenshots":
			id = "screenshots"
		case "custom_signature", "signature":
			// Signature is a fixed footer rather than a movable section.
			id = ""
		}
		parts = description.AppendSection(parts, id, normalized)
	}
	if template := strings.TrimSpace(meta.DescriptionTemplate); template != "" {
		appendUniquePart(template, "template")
		logger.Tracef("trackers: unit3d desc part=template len=%d", len(template))
	}
	if kept := strings.TrimSpace(keptDescription); kept != "" {
		appendUniquePart(kept, "kept")
		logger.Tracef("trackers: unit3d desc part=kept len=%d imgs=%d", len(kept), countBBCodeImages(kept))
	}
	appendUniquePart(comparisonBlock, "comparison")
	if header := strings.TrimSpace(appConfig.Description.CustomDescriptionHeader); header != "" {
		appendUniquePart(header, "custom_header")
		logger.Tracef("trackers: unit3d desc part=custom_header len=%d", len(header))
	}

	logoURL, logoSize := ResolveLogo(meta, appConfig)
	if logoURL != "" {
		appendUniquePart(fmt.Sprintf("[center][img=%d]%s[/img][/center]", logoSize, logoURL), "logo")
		logger.Tracef("trackers: unit3d desc part=logo size=%d", logoSize)
	}

	if episodeOverview := EpisodeOverviewBlock(meta, appConfig); episodeOverview != "" {
		appendUniquePart(episodeOverview, "episode_overview")
		logger.Tracef("trackers: unit3d desc part=episode_overview len=%d", len(episodeOverview))
	}

	if bluray := BlurayBlock(meta, appConfig); bluray != "" {
		appendUniquePart(bluray, "bluray")
		logger.Tracef("trackers: unit3d desc part=bluray")
	}

	if vobMediaInfo := dvdVOBMediaInfoBlock(meta, appConfig.Description.VOBReportLabel); vobMediaInfo != "" {
		appendUniquePart(vobMediaInfo, "dvd_vob_mediainfo")
		logger.Tracef("trackers: unit3d desc part=dvd_vob_mediainfo")
	}

	if len(menuImages) > 0 {
		menuHeader := strings.TrimSpace(appConfig.Description.DiscMenuHeader)
		if menuHeader != "" {
			appendUniquePart(menuHeader, "menu_header")
		}
		menuSection := buildDiscScreenshotSections(
			meta,
			menuImages,
			appConfig.Description.ThumbnailSize,
			parseScreensPerRow(appConfig.Description.ScreensPerRow),
		)
		if menuSection != "" {
			appendUniquePart(menuSection, "menu_images")
			logger.Tracef("trackers: unit3d desc part=menu_images count=%d", len(menuImages))
		}
	}

	logger.Tracef("trackers: unit3d desc part=mediainfo skipped (sent via API)")
	if len(analysisSections) > 0 {
		thumbnailSize := appConfig.Description.ThumbnailSize
		if thumbnailSize <= 0 {
			thumbnailSize = 350
		}
		imgTag := fmt.Sprintf("[img=%d]", thumbnailSize)
		// Match existing text against both the source and the rendered plots.
		sourceSections := slices.Clone(analysisSections)
		for i := range analysisSections {
			text := description.RelabelGeneratedAnalysis(analysisSections[i].Text, appConfig.Description.AudioPlotsLabel, appConfig.Description.HDRPlotsLabel)
			analysisSections[i].Text = strings.ReplaceAll(text, "[img]", imgTag)
		}
		if len(analysisSections) == 2 {
			// Existing text can contain the exact pair that was previously one section.
			first, second := analysisSections[0], analysisSections[1]
			sourceKey := strings.ToLower(sourceSections[0].Text + "\n\n" + sourceSections[1].Text)
			key := strings.ToLower(first.Text + "\n\n" + second.Text)
			_, sourceDuplicate := seenParts[sourceKey]
			if _, duplicate := seenParts[key]; duplicate || sourceDuplicate {
				analysisSections = nil
			} else if !description.SectionHidden(first.ID, appConfig.Description.ItemOptions) &&
				!description.SectionHidden(second.ID, appConfig.Description.ItemOptions) {
				seenParts[key] = ""
			}
		}
		for i, section := range analysisSections {
			sourceKey := strings.ToLower(sourceSections[i].Text)
			if previous, duplicate := seenParts[sourceKey]; duplicate && !description.IsAnalysisSection(previous) {
				continue
			}
			appendUniquePart(section.Text, section.ID)
		}
	}

	filteredScreenshots := filterScreenshotDuplicates(screenshots, keptDescription, menuImages)
	logger.Tracef("trackers: unit3d desc screenshots total=%d filtered=%d", len(screenshots), len(filteredScreenshots))
	screenshotHeader := strings.TrimSpace(appConfig.Description.ScreenshotHeader)
	screenshotSection := buildScreenshotSection(
		filteredScreenshots,
		appConfig.Description.ThumbnailSize,
		parseScreensPerRow(appConfig.Description.ScreensPerRow),
	)
	// Selected images already present in kept text still count toward the notice.
	noticeScreenshots := filterScreenshotDuplicates(screenshots, "", menuImages)
	if tonemapHeader := TonemappingNotice(appConfig.Description.TonemappedHeader, noticeScreenshots); tonemapHeader != "" {
		appendUniquePart(tonemapHeader, "tonemap_header")
		logger.Tracef("trackers: unit3d desc part=tonemap_header len=%d", len(tonemapHeader))
	}

	appendUniquePart(discReports, "additional_disc_reports")
	if screenshotSection != "" && screenshotHeader != "" {
		appendUniquePart(screenshotHeader, "screenshot_header")
		logger.Tracef("trackers: unit3d desc part=screenshot_header len=%d", len(screenshotHeader))
	}
	if screenshotSection != "" {
		appendUniquePart(screenshotSection, "screenshots")
		logger.Tracef("trackers: unit3d desc part=screenshots count=%d", countBBCodeImages(screenshotSection))
	}
	if customSignature := strings.TrimSpace(appConfig.Description.CustomSignature); customSignature != "" {
		appendUniquePart(customSignature, "custom_signature")
		logger.Tracef("trackers: unit3d desc part=custom_signature len=%d", len(customSignature))
	} else {
		link, text := UppbrrSignatureLink()
		appendUniquePart(fmt.Sprintf("[right][url=%s][size=4]%s[/size][/url][/right]", link, text), "signature")
		logger.Tracef("trackers: unit3d desc part=signature")
	}

	description := normalizeDescription(description.FormatSections(parts, appConfig.Description))
	if strings.TrimSpace(description) == "" {
		return "", nil
	}

	return description, nil
}

func buildDiscScreenshotSections(meta api.DescriptionSubject, images []api.ScreenshotImage, thumbnailSize int, screensPerRow int) string {
	if len(meta.Disc.Items) < 2 {
		return buildScreenshotSection(images, thumbnailSize, screensPerRow)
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
		if section := buildScreenshotSection(group, thumbnailSize, screensPerRow); section != "" {
			parts = append(parts, "[b]"+safeDiscLabel(disc.Name)+"[/b]\n"+section)
		}
	}
	unscoped := make([]api.ScreenshotImage, 0, len(images)-len(used))
	for index, image := range images {
		if _, ok := used[index]; !ok {
			unscoped = append(unscoped, image)
		}
	}
	if section := buildScreenshotSection(unscoped, thumbnailSize, screensPerRow); section != "" {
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

func buildScreenshotSection(images []api.ScreenshotImage, thumbnailSize int, screensPerRow int) string {
	if thumbnailSize <= 0 {
		thumbnailSize = 350
	}
	if screensPerRow <= 0 {
		screensPerRow = 2
	}
	rows := make([]string, 0)
	rowParts := make([]string, 0, min(screensPerRow, len(images)))
	for _, image := range images {
		imgTag := buildScreenshotTag(image, thumbnailSize)
		if imgTag == "" {
			continue
		}
		rowParts = append(rowParts, imgTag)
		if len(rowParts) == screensPerRow {
			rows = append(rows, strings.Join(rowParts, " "))
			rowParts = rowParts[:0]
		}
	}
	if len(rowParts) > 0 {
		rows = append(rows, strings.Join(rowParts, " "))
	}
	if len(rows) == 0 {
		return ""
	}
	return "[center]\n" + strings.Join(rows, "\n") + "\n[/center]"
}

func buildScreenshotTag(image api.ScreenshotImage, thumbnailSize int) string {
	webURL := strings.TrimSpace(image.WebURL)
	rawURL := strings.TrimSpace(image.RawURL)
	url := pickScreenshotURL(image)
	if url == "" {
		return ""
	}
	if webURL != "" {
		return fmt.Sprintf("[url=%s][img=%d]%s[/img][/url]", webURL, thumbnailSize, url)
	}
	if rawURL != "" {
		return fmt.Sprintf("[url=%s][img=%d]%s[/img][/url]", rawURL, thumbnailSize, url)
	}
	return fmt.Sprintf("[img=%d]%s[/img]", thumbnailSize, url)
}

func parseScreensPerRow(value string) int {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 2
	}
	parsed, err := strconv.Atoi(trimmed)
	if err != nil || parsed <= 0 {
		return 2
	}
	return parsed
}

func filterScreenshotDuplicates(images []api.ScreenshotImage, keptDescription string, menuImages []api.ScreenshotImage) []api.ScreenshotImage {
	if len(images) == 0 {
		return images
	}
	seen := extractBBCodeImageURLs(comparison.RemoveComparisonBlocks(keptDescription))
	if seen == nil {
		seen = make(map[string]struct{})
	}
	for _, img := range menuImages {
		u := pickScreenshotURL(img)
		if u != "" {
			seen[u] = struct{}{}
		}
	}
	if len(seen) == 0 {
		return images
	}
	filtered := make([]api.ScreenshotImage, 0, len(images))
	for _, image := range images {
		url := pickScreenshotURL(image)
		if url == "" {
			continue
		}
		if _, ok := seen[url]; ok {
			continue
		}
		if rawURL := strings.TrimSpace(image.RawURL); rawURL != "" {
			if _, ok := seen[rawURL]; ok {
				continue
			}
		}
		filtered = append(filtered, image)
	}
	return filtered
}

func extractBBCodeImageURLs(value string) map[string]struct{} {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	matches := bbcodeImageTag.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return nil
	}
	results := make(map[string]struct{}, len(matches))
	for _, match := range matches {
		if len(match) < 2 {
			continue
		}
		url := strings.TrimSpace(match[1])
		if url == "" {
			continue
		}
		results[url] = struct{}{}
	}
	return results
}

func countBBCodeImages(value string) int {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0
	}
	return len(bbcodeImageTag.FindAllStringSubmatch(trimmed, -1))
}

func pickScreenshotURL(image api.ScreenshotImage) string {
	url := strings.TrimSpace(image.ImgURL)
	if url == "" {
		url = strings.TrimSpace(image.RawURL)
	}
	if url == "" {
		url = strings.TrimSpace(image.WebURL)
	}
	return url
}

func stripUnit3DSignature(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	return strings.TrimSpace(comparison.MapOutsideBlocks(trimmed, func(fragment string) string {
		fragment = unit3DBotSignatureTag.ReplaceAllString(fragment, "")
		fragment = unit3DEmptyCenterTag.ReplaceAllString(fragment, "")
		return unit3DUASignatureTag.ReplaceAllString(fragment, "")
	}))
}

// StripScreenshotBlocks removes prior pure screenshot sections when a builder
// replaces selected images. Text, comparison sections, and poster-like blocks
// remain available to the tracker's own markup handling.
func StripScreenshotBlocks(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	return normalizeDescription(comparison.MapOutsideBlocks(trimmed, stripScreenshotBlocksFragment))
}

// PrepareSiteText keeps complete comparison blocks unchanged while applying
// tracker-specific text preparation to the surrounding content.
func PrepareSiteText(value string, prepare func(string) string) string {
	return comparison.MapOutsideBlocks(value, prepare)
}

func stripScreenshotBlocksFragment(value string) string {
	return unit3DWrapperBlockTag.ReplaceAllStringFunc(value, func(match string) string {
		parts := unit3DWrapperBlockTag.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		if !isUnit3DScreenshotBlock(parts[2]) {
			return match
		}
		return ""
	})
}

func stripUnit3DNFOBlocks(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	return normalizeDescription(comparison.MapOutsideBlocks(trimmed, func(fragment string) string {
		return unit3DNFOBlockTag.ReplaceAllString(fragment, "")
	}))
}

func isUnit3DScreenshotBlock(value string) bool {
	images := extractUnit3DBlockImages(value)
	if len(images) == 0 || isPosterLikeTopBlock(images) {
		return false
	}
	withoutLinkedImages := unit3dURLImgPattern.ReplaceAllString(value, "")
	withoutImages := unit3dImgPattern.ReplaceAllString(withoutLinkedImages, "")
	return strings.TrimSpace(withoutImages) == ""
}

func extractUnit3DBlockImages(value string) []Image {
	report := extractUnit3DImages(value)
	images := make([]Image, 0, len(report))
	for _, image := range report {
		images = append(images, Image{
			ImgURL: image.ImgURL,
			RawURL: image.RawURL,
			WebURL: image.WebURL,
			Host:   image.Host,
		})
	}
	return images
}

// TonemappingNotice describes only renderable selected images. The configured
// blanket header is used only when every included image is known tonemapped.
// Mixed selections receive explicit counts rather than a blanket claim.
func TonemappingNotice(header string, screenshots []api.ScreenshotImage) string {
	if strings.TrimSpace(header) == "" {
		return ""
	}
	var mapped, unmapped, unknown int
	for _, image := range screenshots {
		if pickScreenshotURL(image) == "" {
			continue
		}
		switch image.Tonemapping {
		case api.ScreenshotTonemapped:
			mapped++
		case api.ScreenshotNotTonemapped:
			unmapped++
		default:
			unknown++
		}
	}
	if mapped == 0 {
		return ""
	}
	if unmapped == 0 && unknown == 0 {
		return strings.TrimSpace(header)
	}
	return fmt.Sprintf("Screenshots: %d tonemapped, %d not tonemapped, %d with unknown processing.", mapped, unmapped, unknown)
}

// ResolveLogo returns the configured description logo URL and display width for meta.
func ResolveLogo(meta api.DescriptionSubject, appConfig config.Config) (string, int) {
	if !appConfig.Description.AddLogo {
		return "", 0
	}
	logoURL := ""
	if meta.ProviderMetadata.TMDB != nil {
		logoURL = strings.TrimSpace(meta.ProviderMetadata.TMDB.Logo)
		if logoURL == "" {
			logoURL = strings.TrimSpace(meta.ProviderMetadata.TMDB.TMDBLogo)
		}
	}
	if logoURL == "" {
		return "", 0
	}
	size := appConfig.Description.LogoSize
	if size <= 0 {
		size = 300
	}
	return logoURL, size
}

// EpisodeOverviewBlock renders the episode overview section when applicable.
func EpisodeOverviewBlock(meta api.DescriptionSubject, appConfig config.Config) string {
	if !appConfig.Description.EpisodeOverview {
		return ""
	}
	overview := strings.TrimSpace(meta.EpisodeOverview)
	if overview == "" {
		return ""
	}
	return "[center]" + escapeBBCode(overview) + "[/center]"
}

// BlurayBlock renders the Blu-ray metadata section when applicable.
func BlurayBlock(meta api.DescriptionSubject, appConfig config.Config) string {
	if !strings.EqualFold(strings.TrimSpace(meta.DiscType), "BDMV") && !strings.EqualFold(strings.TrimSpace(meta.DiscType), "DVD") {
		return ""
	}
	if meta.ProviderMetadata.Bluray == nil {
		return ""
	}
	candidate := meta.ProviderMetadata.Bluray.SelectedCandidate()
	if candidate == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if appConfig.Description.AddBlurayLink {
		if releaseURL := sanitizeBlurayReleaseURL(candidate.URL); releaseURL != "" {
			parts = append(parts, "[center]"+releaseURL+"[/center]")
		}
	}
	if appConfig.Description.UseBlurayImages && len(candidate.CoverImages) > 0 {
		size := appConfig.Description.BlurayImageSize
		if size <= 0 {
			size = 250
		}
		imageTags := make([]string, 0, len(candidate.CoverImages))
		for _, image := range candidate.CoverImages {
			imageURL := sanitizeDescriptionURL(image.URL)
			if imageURL == "" {
				continue
			}
			imageTags = append(imageTags, fmt.Sprintf("[img=%d]%s[/img]", size, imageURL))
		}
		if len(imageTags) > 0 {
			parts = append(parts, "[center]"+strings.Join(imageTags, " ")+"[/center]")
		}
	}
	return strings.Join(parts, "\n")
}

func sanitizeBlurayReleaseURL(rawURL string) string {
	return sanitizeDescriptionURL(rawURL)
}

func sanitizeDescriptionURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	if scheme != "http" && scheme != "https" {
		return ""
	}
	return escapeBBCode(parsed.String())
}

func escapeBBCode(value string) string {
	return strings.NewReplacer("[", "%5B", "]", "%5D").Replace(value)
}

// UppbrrSignatureLink returns the project URL followed by the signature label
// used in descriptions.
func UppbrrSignatureLink() (string, string) {
	return uaSignatureLink, uaSignatureText
}

func dvdVOBMediaInfoBlock(meta api.DescriptionSubject, label string) string {
	return renderDVDVOBMediaInfoBlock(dvdVOBMediaInfoReport(meta), label)
}

func dvdVOBMediaInfoReport(meta api.DescriptionSubject) string {
	if !strings.EqualFold(strings.TrimSpace(meta.DiscType), "DVD") {
		return ""
	}
	return api.AggregateDVDVOBMediaInfo(meta.Discs, meta.DVDVOBMediaInfoText)
}

func renderDVDVOBMediaInfoBlock(vobText, label string) string {
	if vobText == "" {
		return ""
	}
	if title := description.MarkupLabel(label); title != "" {
		return "[spoiler=" + title + "][code]" + vobText + dvdVOBMediaInfoFooter
	}
	return dvdVOBMediaInfoHeader + vobText + dvdVOBMediaInfoFooter
}

var dvdVOBSpoiler = regexp.MustCompile(`(?s)\[spoiler=[^\[\]\r\n]+\]\[code\](.*?)\[/code\]\[/spoiler\]`)

// ContainsDVDVOBMediaInfoBlock checks for the prepared VOB report in a
// complete labelled spoiler without requiring a particular display heading.
func ContainsDVDVOBMediaInfoBlock(value string, meta api.DescriptionSubject) bool {
	return containsDVDVOBReport(value, dvdVOBMediaInfoReport(meta))
}

func containsDVDVOBReport(value, report string) bool {
	if report == "" {
		return false
	}
	for _, match := range dvdVOBSpoiler.FindAllStringSubmatch(value, -1) {
		if match[1] == report {
			return true
		}
	}
	return false
}

// AppendDVDVOBMediaInfoBlock appends the DVD report unless it is already
// included under a spoiler heading.
func AppendDVDVOBMediaInfoBlock(description string, meta api.DescriptionSubject, label string) string {
	trimmedDescription := strings.TrimSpace(description)
	vobText := dvdVOBMediaInfoReport(meta)
	if vobText == "" || containsDVDVOBReport(trimmedDescription, vobText) {
		return trimmedDescription
	}
	block := renderDVDVOBMediaInfoBlock(vobText, label)
	if trimmedDescription == "" {
		return block
	}
	if strings.Contains(trimmedDescription, dvdVOBMediaInfoHeader) && strings.Contains(trimmedDescription, vobText) {
		return trimmedDescription
	}
	return normalizeDescription(trimmedDescription + "\n\n" + block)
}

func normalizeDescription(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	cleaned := description.MapOutsideLiteralBlocks(trimmed, func(value string) string {
		return comparison.MapOutsideBlocks(value, func(fragment string) string {
			return collapseNewlines.ReplaceAllString(fragment, "\n\n")
		})
	})
	return strings.TrimSpace(cleaned)
}

func finalizeUnit3DDescription(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	// Asset assembly retains the generated marker for replacement. Unit3D
	// publishes the native comparison directly, preserving manual/literal blocks.
	value = description.MapOutsideLiteralBlocks(value, func(fragment string) string {
		protected := comparison.BlockRanges(fragment)
		var result strings.Builder
		last := 0
		for _, section := range unit3DSourceComparisonTag.FindAllStringSubmatchIndex(fragment, -1) {
			if slices.ContainsFunc(protected, func(span [2]int) bool {
				return span[0] <= section[0] && span[1] >= section[1]
			}) {
				continue
			}
			result.WriteString(fragment[last:section[0]])
			result.WriteString(fragment[section[2]:section[3]])
			last = section[1]
		}
		result.WriteString(fragment[last:])
		return result.String()
	})
	value = comparison.MapOutsideBlocks(value, func(fragment string) string {
		fragment = strings.ReplaceAll(fragment, "[hide", "[spoiler")
		fragment = strings.ReplaceAll(fragment, "[/hide]", "[/spoiler]")
		fragment = unit3DAlignBlockTag.ReplaceAllStringFunc(fragment, func(match string) string {
			parts := unit3DAlignBlockTag.FindStringSubmatch(match)
			if len(parts) != 3 {
				return match
			}
			tag := strings.ToLower(strings.TrimSpace(parts[1]))
			if tag == "left" {
				tag = "center"
			}
			return "[" + tag + "]" + parts[2] + "[/" + tag + "]"
		})
		fragment = unit3DWidthImageTag.ReplaceAllString(fragment, "[img=$1]")
		for _, tag := range []string{"[user]", "[/user]", "[hr]", "[/hr]", "[ul]", "[/ul]", "[ol]", "[/ol]"} {
			fragment = strings.ReplaceAll(fragment, tag, "")
		}
		return collapseNewlines.ReplaceAllString(fragment, "\n\n")
	})
	return normalizeDescription(value)
}

// SaveDescriptionDebug best-effort writes a tracker description diagnostic
// beneath the database's managed temp directory; newly created files use mode
// 0600. A blank dbPath is a no-op. Directory-resolution failures are silently
// ignored; write failures are logged when logger is non-nil, and no error is
// returned.
func SaveDescriptionDebug(meta api.DescriptionSubject, tracker string, dbPath string, description string, logger api.Logger) {
	if strings.TrimSpace(dbPath) == "" {
		return
	}
	tmpRoot, err := db.Subdir(dbPath, "tmp")
	if err != nil {
		return
	}
	tmpDir, _, err := paths.ReleaseTempDirFor(tmpRoot, meta.SourcePath, meta.Release)
	if err != nil {
		return
	}
	name := "[" + tracker + "]DESCRIPTION.txt"
	path := filepath.Join(tmpDir, name)
	if err := os.WriteFile(path, []byte(description), 0o600); err != nil {
		if logger != nil {
			logger.Warnf("trackers: %s description debug save: %v", tracker, err)
		}
		return
	}
	if logger != nil {
		logger.Debugf("trackers: %s description saved %s", tracker, path)
	}
}
