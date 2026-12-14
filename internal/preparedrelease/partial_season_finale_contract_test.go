// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package preparedrelease

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/externalidentity"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/pkg/api"
)

type partialSeasonIdentityResolver struct{}

func (partialSeasonIdentityResolver) Resolve(ctx context.Context, request externalidentity.Request) (externalidentity.Result, error) {
	result, err := (staticIdentityResolver{}).Resolve(ctx, request)
	result.Identity.Category = api.CanonicalCategoryTV
	result.ProviderMetadata.TMDB = &api.TMDBMetadata{TMDBID: result.Identity.TMDBID, Title: "Example Series"}
	return result, err
}

type partialSeasonFinaleCollector struct {
	finale api.SeasonFinaleEvidence
	calls  atomic.Int32
}

func (c *partialSeasonFinaleCollector) Collect(_ context.Context, request preparationstate.Request) (CollectedFacts, error) {
	c.calls.Add(1)
	return CollectedFacts{
		NamingCategory: api.CanonicalCategoryTV,
		Naming: api.NamingFacts{
			Filename:    filepath.Base(request.Manifest.SourcePath),
			ReleaseName: "Example.Series.S01.Part.1.1080p.WEB-DL-GRP",
		},
		Episode: api.EpisodeFacts{
			Season:      1,
			SeasonLabel: "S01",
			Pack:        true,
			Coverage: api.EpisodeCoverage{
				Status:   api.MetadataEvidenceStatusComplete,
				Part:     "Part.1",
				Episodes: []int{1, 2, 3, 4},
			},
			SeasonFinale: c.finale,
		},
		Resources: CollectedResources{
			SourcePath: request.Manifest.SourcePath,
			VideoPath:  filepath.Join(request.Manifest.SourcePath, "Example.Series.S01E01.1080p.WEB-DL-GRP.mkv"),
		},
	}, nil
}

func (c *partialSeasonFinaleCollector) HydratePrivateResources(_ context.Context, request preparationstate.Request) (CollectedResources, error) {
	return CollectedResources{SourcePath: request.Manifest.SourcePath}, nil
}

func TestCachedPartialSeasonPackUpgradesAndEnforcesLSTPostFinale(t *testing.T) {
	t.Parallel()

	source := filepath.Join(t.TempDir(), "Example.Series.S01.Part.1.1080p.WEB-DL-GRP")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"Example.Series.S01E01.1080p.WEB-DL-GRP.mkv",
		"Example.Series.S01E02.1080p.WEB-DL-GRP.mkv",
	} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("synthetic episode"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	finaleAired := time.Date(2026, 5, 20, 1, 0, 0, 0, time.UTC)
	store := newMemoryStore()
	input := api.PrepareInput{SourcePath: source, Intent: api.PreparationIntentUpload}

	baseline, err := New(store, partialSeasonIdentityResolver{}, &partialSeasonFinaleCollector{})
	if err != nil {
		t.Fatal(err)
	}
	old, err := baseline.Prepare(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	stale := old.Release
	stale.Compatibility.ContractVersion = "prepared-release-v98-season-finale-evidence"
	stale.Episode.SeasonFinale = api.SeasonFinaleEvidence{}
	store.mu.Lock()
	store.current[canonicalSourceKey(source)] = stale
	store.mu.Unlock()

	collector := &partialSeasonFinaleCollector{
		finale: api.SeasonFinaleEvidence{
			Status:  api.MetadataEvidenceStatusComplete,
			Season:  1,
			Episode: 10,
			AiredAt: finaleAired.Format(time.RFC3339),
		},
	}
	restarted, err := New(store, partialSeasonIdentityResolver{}, collector)
	if err != nil {
		t.Fatal(err)
	}

	input.RequirePrepared = true
	if _, err := restarted.Prepare(t.Context(), input); err == nil {
		t.Fatal("required preparation reused stale v98 partial-season pack")
	} else if failure, ok := api.AsOperationFailure(err); !ok ||
		failure.Code != api.OperationFailureIncompatibleGeneration ||
		failure.Recovery != api.OperationRecoveryReprepare {
		t.Fatalf("required preparation error = %v, want incompatible generation requiring reprepare", err)
	}
	if collector.calls.Load() != 0 {
		t.Fatalf("required preparation recollected %d times, want 0", collector.calls.Load())
	}

	input.RequirePrepared = false
	upgraded, err := restarted.Prepare(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	if collector.calls.Load() != 1 ||
		upgraded.Release.Generation != stale.Generation+1 ||
		upgraded.Release.Compatibility.ContractVersion != ContractVersion ||
		upgraded.Release.Episode.SeasonFinale != collector.finale {
		t.Fatalf("upgraded release = gen %d contract %q finale %+v (calls=%d)",
			upgraded.Release.Generation, upgraded.Release.Compatibility.ContractVersion, upgraded.Release.Episode.SeasonFinale, collector.calls.Load())
	}

	subject, err := restarted.ResolveUploadSubject(t.Context(), api.UploadSubjectInput{
		Release: api.ReleaseRef{SourcePath: upgraded.Release.Source.SourcePath, Generation: upgraded.Release.Generation},
	})
	if err != nil {
		t.Fatal(err)
	}
	ruleSubject := trackers.RuleSubjectFromValidation(api.NewTrackerValidationSubject(subject, "LST"))
	registry := impl.MustNewRegistry()

	ruleSubject.EvaluatedAt = finaleAired.Add(-time.Minute)
	beforeFinale, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "LST", ruleSubject, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(beforeFinale, func(f api.RuleFailure) bool { return f.Rule == trackers.SeasonEpisodeIneligibleRule }) {
		t.Fatalf("unexpected pre-finale LST ineligibility: %#v", beforeFinale)
	}

	ruleSubject.EvaluatedAt = finaleAired
	atFinale, err := trackers.EvaluateRulesWithRegistry(t.Context(), registry, "LST", ruleSubject, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(atFinale, func(f api.RuleFailure) bool {
		return f.Rule == trackers.SeasonEpisodeIneligibleRule && f.Disposition == api.RuleDispositionWaivable
	}) {
		t.Fatalf("expected waivable %q failure at finale airtime, got %#v", trackers.SeasonEpisodeIneligibleRule, atFinale)
	}
}
