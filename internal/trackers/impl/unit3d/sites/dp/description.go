// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dp

import (
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/description"
)

var (
	dpImageTag      = regexp.MustCompile(`(?is)(\[img(?:[=\s][^\]]*)?\])(.*?)\[/img\]`)
	dpComparisonTag = regexp.MustCompile(`(?is)\[comparison=([^\]]+)\](.*?)\[/comparison\]`)
)

func normalizeDescriptionImages(value string) string {
	return description.MapOutsideLiteralBlocks(value, func(value string) string {
		value = dpComparisonTag.ReplaceAllStringFunc(value, resizeComparison)
		return dpImageTag.ReplaceAllStringFunc(value, func(tag string) string {
			parts := dpImageTag.FindStringSubmatch(tag)
			body := description.BBCodeImageURL(parts[1])
			if body == "" {
				body = parts[2]
			}
			if strings.TrimSpace(body) == "" {
				return tag
			}
			return "[img=350]" + body + "[/img]"
		})
	})
}

// resizeComparison turns a complete native comparison into fixed-width links.
// An unknown grid remains untouched rather than dropping or shuffling cells.
func resizeComparison(block string) string {
	sources, images := description.ParseNativeComparison(block)
	if len(images) == 0 {
		return block
	}
	var out strings.Builder
	out.WriteString("[spoiler=Comparisons][center]")
	out.WriteString(strings.Join(sources, " | "))
	out.WriteByte('\n')
	for i, image := range images {
		if strings.ContainsAny(image.Full, "[]") || strings.ContainsAny(image.Src, "[]") {
			return block
		}
		out.WriteString("[url=" + image.Full + "][img=350]" + image.Src + "[/img][/url]")
		if (i+1)%len(sources) == 0 {
			out.WriteByte('\n')
		} else {
			out.WriteByte(' ')
		}
	}
	out.WriteString("[/center][/spoiler]")
	return out.String()
}
