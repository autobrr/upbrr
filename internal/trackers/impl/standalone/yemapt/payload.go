// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"strconv"

	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/pkg/api"
)

func payload(meta api.UploadSubject, title, media string, anonymous bool) (map[string]string, error) {
	sub, err := validatedSubtitle(meta, title)
	if err != nil {
		return nil, err
	}
	f := map[string]string{
		"showName":            title,
		"shortDesc":           sub,
		"categoryId":          category(meta),
		"uploadUserAnonymous": "n",
	}
	if anonymous {
		f["uploadUserAnonymous"] = "y"
	}
	if meta.Identity.IMDBID > 0 {
		f["imdb"] = providerid.IMDb(meta.Identity.IMDBID).Digits()
		if meta.Identity.Category == api.CanonicalCategoryTV && (meta.SeasonInt > 0 || (meta.SeasonInt == 0 && meta.SeasonStr == "S00")) {
			f["season"] = strconv.Itoa(meta.SeasonInt)
		}
	}
	if text := synopsis(meta); text != "" {
		f["longDesc"] = text
	}
	if media != "" {
		f["mediaInfo"] = media
	}
	technicalFields(meta, f)
	return f, nil
}
