// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"cmp"
	"fmt"
	"html"
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode/comparison"
	"github.com/autobrr/upbrr/internal/description"
	"github.com/autobrr/upbrr/pkg/api"
)

// ReplaceThumbnailURLs embeds the known images at full size inside existing image
// tags: hosted thumbnails become their RawURL, with ImgURL as the fallback, and
// every matching tag is sized to width. Link targets, unknown images, literal
// blocks and comparison blocks are unchanged.
func ReplaceThumbnailURLs(value string, images []api.ScreenshotImage, width int) string {
	replacements := make(map[string]string, 2*len(images))
	for _, image := range images {
		thumbnail, rawURL := strings.TrimSpace(image.ImgURL), strings.TrimSpace(image.RawURL)
		fullURL := cmp.Or(rawURL, thumbnail)
		replacements[thumbnail], replacements[fullURL] = fullURL, fullURL
	}
	delete(replacements, "")
	if len(replacements) == 0 {
		return value
	}
	return description.MapOutsideLiteralBlocks(value, func(text string) string {
		return comparison.MapOutsideBlocks(text, func(fragment string) string {
			return bbcodeImageTag.ReplaceAllStringFunc(fragment, func(tag string) string {
				imageURL := strings.TrimSpace(bbcodeImageTag.FindStringSubmatch(tag)[1])
				fullURL, ok := replacements[imageURL]
				if !ok {
					decodedURL := strings.TrimSpace(html.UnescapeString(imageURL))
					fullURL, ok = replacements[decodedURL]
					if ok && fullURL == decodedURL {
						// A width-only edit can keep the original URL encoding.
						fullURL = imageURL
					}
				}
				if !ok {
					return tag
				}
				return fmt.Sprintf("[img=%d]%s[/img]", width, fullURL)
			})
		})
	})
}
