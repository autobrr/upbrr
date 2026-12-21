// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"slices"
	"testing"
)

func TestASCGenreIDsMapBrowserCatalog(t *testing.T) {
	t.Parallel()

	ids := resolveGenreIDs("Drama, Sci-Fi, Curta-metragem, TV Movie, Telefilme, Talk, Game Show, Programa de TV, Reality Show, Humour, Humor, Esportes, Infantis, Seriados, Drama") //nolint:misspell // Portuguese genre name.
	wantIDs := []string{"231", "236", "229", "237", "249", "238", "244", "245", "214", "219", "213", "247"}
	if !slices.Equal(ids, wantIDs) {
		t.Errorf("browser genre IDs = %v, want %v", ids, wantIDs)
	}
}
