// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dp

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode/comparison"
	"github.com/autobrr/upbrr/internal/description"
)

var (
	dpImageTag      = regexp.MustCompile(`(?is)\[img(?:[=\s][^\]]*)?\](.*?)\[/img\]`)
	dpComparisonTag = regexp.MustCompile(`(?is)\[comparison=([^\]]+)\](.*?)\[/comparison\]`)
)

func normalizeDescriptionImages(value string) string {
	return description.MapOutsideLiteralBlocks(value, func(value string) string {
		value = dpComparisonTag.ReplaceAllStringFunc(value, resizeComparison)
		return dpImageTag.ReplaceAllStringFunc(value, func(tag string) string {
			body := dpImageTag.FindStringSubmatch(tag)[1]
			if strings.TrimSpace(body) == "" {
				return tag
			}
			return "[img=350]" + body + "[/img]"
		})
	})
}

// resizeComparison turns a complete native URL grid into fixed-width links.
// An unknown grid remains untouched rather than dropping or shuffling cells.
func resizeComparison(block string) string {
	parts := dpComparisonTag.FindStringSubmatch(block)
	sources := strings.Split(parts[1], ",")
	// A newline already separates URLs; a comma just before it can be part of the URL.
	var images []string
	for line := range strings.Lines(parts[2]) {
		images = append(images, strings.Fields(comparison.NormalizeURLSeparators(line))...)
	}
	if len(images) == 0 || len(images)%len(sources) != 0 {
		return block
	}
	for i, source := range sources {
		sources[i] = strings.TrimSpace(source)
		if sources[i] == "" {
			return block
		}
	}
	var out strings.Builder
	out.WriteString("[spoiler=Comparisons][center]")
	out.WriteString(strings.Join(sources, " | "))
	out.WriteByte('\n')
	for i, image := range images {
		parsed, err := url.Parse(image)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || strings.ContainsAny(image, "[]") {
			return block
		}
		out.WriteString("[url=" + image + "][img=350]" + image + "[/img][/url]")
		if (i+1)%len(sources) == 0 {
			out.WriteByte('\n')
		} else {
			out.WriteByte(' ')
		}
	}
	out.WriteString("[/center][/spoiler]")
	return out.String()
}
