// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package preparedrelease

import (
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestSavedMovieIMDbEpisodeRequiresReprepare(t *testing.T) {
	for _, tc := range []struct {
		name      string
		titleType string
		block     bool
	}{
		{"movie control", "movie", false},
		{"episode retained as automatic", "tvEpisode", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := writePreparedTestFile(t, "Example.Movie.2026.mkv", "synthetic movie")
			store := newMemoryStore()
			input := api.PrepareInput{SourcePath: source, Intent: api.PreparationIntentUpload}
			old, err := newTestModule(t, store, &recordingCollector{}).Prepare(t.Context(), input)
			if err != nil {
				t.Fatal(err)
			}
			stale := old.Release
			if tc.block {
				stale.Compatibility.ContractVersion = "prepared-release-v93-weak-imdb-provider-agreement"
			}
			stale.Identity.Category = api.CanonicalCategoryMovie
			stale.Identity.IMDBID = 9876
			stale.Identity.Provenance.IMDB = api.IdentityProvenanceProvider
			stale.ProviderMetadata.IMDB = &api.IMDBMetadata{
				IMDBID: 9876,
				Title:  "Example Movie",
				Type:   tc.titleType,
			}
			store.mu.Lock()
			store.current[canonicalSourceKey(source)] = stale
			store.mu.Unlock()
			collector := &clientEvidenceTestCollector{}
			restarted := newTestModule(t, store, collector)
			input.RequirePrepared = true
			result, err := restarted.Prepare(t.Context(), input)
			if tc.block {
				failure, ok := api.AsOperationFailure(err)
				if !ok || failure.Code != api.OperationFailureIncompatibleGeneration || failure.Recovery != api.OperationRecoveryReprepare {
					t.Fatalf("required preparation reused ID %d (error %v), want incompatible generation requiring reprepare", result.Release.Identity.IMDBID, err)
				}
			} else if err != nil || result.Release.Identity.IMDBID != 9876 {
				t.Fatalf("known movie control reuse ID %d, error %v", result.Release.Identity.IMDBID, err)
			}
			if collector.collectCount() != 0 {
				t.Fatal("required preparation must not recollect")
			}
			if tc.block {
				input.RequirePrepared = false
				result, err = restarted.Prepare(t.Context(), input)
				if err != nil || result.Release.Identity.IMDBID != 0 || result.Release.ProviderMetadata.IMDB != nil || collector.collectCount() != 1 {
					t.Fatalf("reprepare retained stale IMDb metadata: ID %d, metadata %v, collections %d, error %v",
						result.Release.Identity.IMDBID, result.Release.ProviderMetadata.IMDB, collector.collectCount(), err)
				}
			}
		})
	}
}
