// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"slices"
	"testing"
)

func TestASCGenreOptionsKeepBrowserIDsAndUseAPICatalog(t *testing.T) {
	t.Parallel()

	ids, names := resolveGenreOptions("Drama, Sci-Fi, Curta-metragem, TV Movie, Telefilme, Talk, Game Show, Programa de TV, Reality Show, Humour, Humor, Esportes, Infantis, Seriados, Drama") //nolint:misspell // Portuguese genre name.
	wantIDs := []string{"231", "236", "229", "237", "249", "238", "244", "245", "214", "219", "213", "247"}
	if !slices.Equal(ids, wantIDs) {
		t.Errorf("browser genre IDs = %v, want %v", ids, wantIDs)
	}
	wantNames := []string{"Drama", "Ficção Científica", "Curta-Metragem", "Filme de TV", "Talk Show", "Game Show", "Programa de TV", "Reality Show"}
	if !slices.Equal(names, wantNames) {
		t.Errorf("API genre names = %v, want %v", names, wantNames)
	}
}
