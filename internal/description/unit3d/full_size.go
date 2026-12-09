// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode/comparison"
	"github.com/autobrr/upbrr/pkg/api"
)

// FullSizeImages returns copies of images that embed their direct RawURL
// instead of a hosted thumbnail. Images without a RawURL are unchanged.
func FullSizeImages(images []api.ScreenshotImage) []api.ScreenshotImage {
	if len(images) == 0 {
		return images
	}
	prepared := make([]api.ScreenshotImage, len(images))
	for i, image := range images {
		if rawURL := strings.TrimSpace(image.RawURL); rawURL != "" {
			image.RawURL = rawURL
			image.ImgURL = rawURL
		}
		prepared[i] = image
	}
	return prepared
}

// ReplaceThumbnailURLs swaps the known hosted thumbnails of images for their
// RawURL inside image tags, so builders that embed full-size images recognize
// screenshots already present in the description. Link targets, unknown images
// and comparison blocks are unchanged.
func ReplaceThumbnailURLs(description string, images []api.ScreenshotImage) string {
	replacements := make(map[string]string, len(images))
	for _, image := range images {
		thumbnail, rawURL := strings.TrimSpace(image.ImgURL), strings.TrimSpace(image.RawURL)
		if thumbnail != "" && rawURL != "" && thumbnail != rawURL {
			replacements[thumbnail] = rawURL
		}
	}
	if len(replacements) == 0 || strings.TrimSpace(description) == "" {
		return description
	}
	return comparison.MapOutsideBlocks(description, func(fragment string) string {
		return bbcodeImageTag.ReplaceAllStringFunc(fragment, func(tag string) string {
			match := bbcodeImageTag.FindStringSubmatchIndex(tag)
			rawURL, ok := replacements[strings.TrimSpace(tag[match[2]:match[3]])]
			if !ok {
				return tag
			}
			return tag[:match[2]] + rawURL + tag[match[3]:]
		})
	})
}
