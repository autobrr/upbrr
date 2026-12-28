// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ant

import (
	"slices"
	"testing"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestANTRequiresMetadataBeforePreparation(t *testing.T) {
	t.Parallel()
	registry := trackers.NewRegistry()
	if err := registry.Register(New()); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"none", "tmdb", "imdb", "tvdb", "tvmaze"} {
		var subject api.RuleSubject
		if provider == "imdb" {
			subject.Identity.IMDBID = 100001
			subject.ProviderMetadata.IMDB = &api.IMDBMetadata{IMDBID: 100001}
		}
		if provider == "tmdb" {
			subject.Identity.TMDBID = 100001
			subject.ProviderMetadata.TMDB = &api.TMDBMetadata{TMDBID: 100001}
		}
		if provider == "tvdb" {
			subject.Identity.TVDBID = 100001
			subject.ProviderMetadata.TVDB = &api.TVDBMetadata{TVDBID: 100001}
		}
		if provider == "tvmaze" {
			subject.Identity.TVmazeID = 100001
			subject.ProviderMetadata.TVmaze = &api.TVmazeMetadata{TVmazeID: 100001}
		}
		for _, category := range []api.CanonicalCategory{api.CanonicalCategoryMovie, api.CanonicalCategoryTV} {
			subject.Identity.Category = category
			failures, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "ANT", subject, nil)
			if err != nil {
				t.Fatal(err)
			}
			blocked := slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
				return f.Rule == "require_metadata_id" && f.Disposition == api.RuleDispositionStrict
			})
			if blocked != (provider == "none" || provider == "tvmaze" || provider == "tvdb" && category == api.CanonicalCategoryMovie) {
				t.Fatalf("%s metadata readiness with provider=%s: %+v", category, provider, failures)
			}
		}
	}
}
