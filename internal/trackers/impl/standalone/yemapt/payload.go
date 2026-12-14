// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

func payload(meta api.UploadSubject, title string, anonymous bool) (map[string]string, error) {
	sub := strings.Join(strings.Fields(meta.EffectiveMetadata.PreferredTitle(meta.Release.Title)), " ")
	if sub == "" {
		sub = title
	}
	for _, v := range []string{title, sub} {
		if v == "" || strings.ContainsAny(v, "\r\n") || len(utf16.Encode([]rune(v))) > 512 {
			return nil, errors.New("YemaPT requires single-line titles up to 512 characters")
		}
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
		if meta.Identity.Category == api.CanonicalCategoryTV && meta.SeasonInt >= 0 {
			f["season"] = strconv.Itoa(meta.SeasonInt)
		}
	}
	if text := synopsis(meta); text != "" {
		f["longDesc"] = text
	}
	if media := commonhttp.ReadOptionalFile(meta.MediaInfoTextPath); media != "" {
		f["mediaInfo"] = media
	}
	technicalFields(meta, f)
	return f, nil
}
