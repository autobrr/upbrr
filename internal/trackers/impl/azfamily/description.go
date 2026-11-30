// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package azfamily

import (
	"context"
	"html"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/internal/trackers"
)

var (
	azTagStripPattern  = regexp.MustCompile(`(?is)\[/?(?:size|align|left|center|right|img|table|tr|td|spoiler|code|url)[^\]]*\]`)
	azNFOStripPattern  = regexp.MustCompile(`(?is)\[center\]\[spoiler=.*? NFO:\]\[code\].*?\[/code\]\[/spoiler\]\[/center\]`)
	azLinkStripPattern = regexp.MustCompile(`https?://\S+|www\.\S+`)
)

func buildDescription(raw string, defaults config.DescriptionSettingsConfig) string {
	trimmed := trackers.StripDescriptionSignatures(raw)
	if trimmed == "" {
		return ""
	}
	trimmed, analysisSections := description.SplitAnalysisSections(trimmed)
	trimmed = azNFOStripPattern.ReplaceAllString(trimmed, "")
	trimmed = azLinkStripPattern.ReplaceAllString(trimmed, "")
	trimmed = azTagStripPattern.ReplaceAllString(trimmed, "")
	escaped := html.EscapeString(strings.TrimSpace(trimmed))
	lines := strings.Split(escaped, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		value := strings.TrimSpace(line)
		if value == "" {
			continue
		}
		cleaned = append(cleaned, value)
	}
	base := strings.Join(cleaned, "<br>\n")
	if len(analysisSections) == 0 {
		return base
	}
	parts := []description.Section{{ID: "kept", Text: base}}
	for _, section := range analysisSections {
		text := description.RelabelAnalysis(section.Text, defaults.AudioPlotsLabel, defaults.HDRPlotsLabel)
		parts = append(parts, description.Section{ID: section.ID, Text: description.Render(text)})
	}
	result := strings.TrimSpace(description.FormatSectionsSeparated(parts, defaults, "<br>\n"))
	if base == "" && result != "" {
		// Retain the original separator behavior when analysis is the only item.
		return "<br>\n" + result
	}
	return result
}

func buildDescriptionFromAssets(_ context.Context, req trackers.PreparationInput) string {
	assets, err := trackers.PreparedDescriptionAssets(req.Assets)
	if err != nil {
		return ""
	}
	if assets.Final {
		return strings.TrimSpace(assets.Description)
	}
	return buildDescription(assets.Description, req.Runtime.Description)
}

// DescriptionLayout lists the movable groups the AZ HTML composer emits.
func (*Definition) DescriptionLayout(_ config.TrackerConfig) []trackers.DescriptionLayoutItem {
	return []trackers.DescriptionLayoutItem{
		{ID: "kept", Label: "Imported or custom text"},
		trackers.AudioPlotsLayoutItem(false),
		trackers.HDRPlotsLayoutItem(false),
	}
}

// RenderDescriptionSample uses the AZ HTML composer without supplying media or credentials.
func (*Definition) RenderDescriptionSample(
	_ context.Context,
	sample trackers.DescriptionSample,
	defaults config.DescriptionSettingsConfig,
	_ config.TrackerConfig,
) (string, error) {
	return buildDescription(sample.Assets.Description, defaults), nil
}
