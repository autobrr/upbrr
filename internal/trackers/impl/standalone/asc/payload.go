// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strconv"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/pkg/api"
)

// apiUploadFields returns the integration API's form fields. ASC reads the
// characteristics, synopsis and cover from the MediaInfo report and the linked
// work, and ignores attributes sent for films and series.
func apiUploadFields(
	meta api.UploadSubject,
	trackerCfg config.TrackerConfig,
	description string,
	releaseName string,
	mediaInfo string,
) map[string][]string {
	category, mediaType := resolveAPICategory(meta)
	fields := map[string][]string{
		"category_id": {category},
		"name":        {releaseName},
		"year":        {intString(resolveYear(meta))},
		"description": {description},
		"anonymous":   {anonymousFlag(trackerCfg.Anon)},
		"mediainfo":   {mediaInfo},
	}
	if imdbID := resolveIMDbIDText(meta); imdbID != "" {
		fields["imdb_id"] = []string{imdbID}
	} else if meta.Identity.TMDBID > 0 && mediaType != "" {
		fields["tmdb_code"] = []string{mediaType + "/" + strconv.Itoa(meta.Identity.TMDBID)}
	}
	if meta.PersonalRelease {
		fields["personal_release"] = []string{"1"}
	}
	if meta.Internal {
		fields["internal"] = []string{"1"}
	}
	return fields
}

// previewFields flattens the fields for dry-run display. The description is
// shown in its own preview section and the MediaInfo report is omitted for size.
func previewFields(fields map[string][]string) map[string]string {
	out := make(map[string]string, len(fields))
	for key, values := range fields {
		if key == "description" || key == "mediainfo" {
			continue
		}
		out[key] = values[0]
	}
	return out
}

func anonymousFlag(anon bool) string {
	if anon {
		return "1"
	}
	return "0"
}
