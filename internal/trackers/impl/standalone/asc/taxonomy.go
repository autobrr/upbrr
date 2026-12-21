// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

// Category IDs of Filmes and Séries. ASC folded its anime categories into
// them, and the linked work's genre marks a release as anime.
const (
	categoryMovie  = "4"
	categorySeries = "3"
)

func resolveAPICategory(meta api.UploadSubject) (id string, mediaType string) {
	if categoryOf(meta) == "MOVIE" {
		return categoryMovie, "movie"
	}
	return categorySeries, "tv"
}

func categoryOf(meta api.UploadSubject) string {
	category, err := meta.Identity.RequireCategory()
	if err != nil {
		return ""
	}
	return strings.ToUpper(string(category))
}
