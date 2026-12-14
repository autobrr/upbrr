// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package preparedrelease

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/otw"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d/sites/rhd"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestPreparedFullDiscNamesKeepOnlyForcedDualAudio(t *testing.T) {
	source := filepath.Join(t.TempDir(), "Example.Film.2026.COMPLETE.BLURAY-GRP")
	streamDir := filepath.Join(source, "BDMV", "STREAM")
	if err := os.MkdirAll(streamDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stream := filepath.Join(streamDir, "00001.m2ts")
	if err := os.WriteFile(stream, []byte("synthetic media"), 0o600); err != nil {
		t.Fatal(err)
	}
	layout, err := sourcelayout.Resolve(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(layout.Discs) != 1 {
		t.Fatalf("fixture has %d discs, want 1", len(layout.Discs))
	}
	disc := layout.Discs[0]
	for _, tc := range []struct {
		name      string
		dualAudio *bool
		wantCount int
	}{
		{name: "auto"},
		{name: "disabled", dualAudio: new(false)},
		{
			name:      "forced",
			dualAudio: new(true),
			wantCount: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			instructions := api.ReleaseFactInstructions{
				ReleaseName: api.ReleaseNameOverrides{DualAudio: tc.dualAudio},
			}
			collector, err := NewEvidenceCollector(resolvedNamingPipelineFake{state: preparationstate.State{
				SourcePath: source,
				VideoPath:  stream,
				Release: api.ReleaseInfo{
					Title:      "Example Film",
					Year:       2026,
					Category:   "MOVIE",
					Resolution: "1080p",
				},
				Type:                 "DISC",
				DiscType:             "BDMV",
				Source:               "BluRay",
				Audio:                "Dubbed DD 5.1 Dual-Audio",
				ReleaseNameOverrides: instructions.ReleaseName,
				Discs: []preparationstate.DiscResource{{
					ID:   disc.ID,
					Name: disc.Name,
					Root: disc.Root,
					Type: disc.Type,
				}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			module, err := New(newMemoryStore(), staticIdentityResolver{tmdb: &api.TMDBMetadata{
				TMDBID:   1234567,
				Title:    "Example Film",
				Year:     2026,
				Category: "MOVIE",
			}}, collector)
			if err != nil {
				t.Fatal(err)
			}
			prepared, err := module.Prepare(t.Context(), api.PrepareInput{SourcePath: source, Instructions: instructions})
			if err != nil {
				t.Fatal(err)
			}
			subject, err := module.ResolveUploadSubject(t.Context(), api.UploadSubjectInput{
				Release: api.ReleaseRef{SourcePath: source, Generation: prepared.Release.Generation},
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, profile := range []unit3d.Profile{otw.Profile(), rhd.Profile()} {
				policy := unit3d.NewWithProfile(profile).ReleaseNamePolicy()
				input, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{Tracker: profile.Name, Meta: subject}, policy)
				if failure != nil {
					t.Errorf("%s: %v: %v", profile.Name, failure, errors.Unwrap(failure))
					continue
				}
				name, err := input.ReviewedUploadName()
				if err != nil {
					t.Errorf("%s: %v", profile.Name, err)
					continue
				}
				if strings.Count(name, "Dual-Audio") != tc.wantCount || strings.Contains(name, "Dubbed") {
					t.Errorf("%s name = %q, want %d Dual-Audio markers and no Dubbed marker", profile.Name, name, tc.wantCount)
				}
			}
		})
	}
}
