// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"testing"

	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestBTCompletenessForSeasonRangeNames(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name     string
		complete bool
	}{
		{"Example.Show.S01.and.S02.1080p-GRP", false},
		{"Example.Show.S01.through.S03.1080p-GRP", false},
		{"Example.Show.S01.to.03.1080p-GRP", false},
		{"Example.Show.S01_To_S03.1080p-GRP", false},
		{"Example.Show.S01-S03.1080p-GRP", false},
		{"Example.Show.S02.1080p-GRP", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := btResolved([]api.DupeEntry{{Name: test.name}}, dupe.WorkScopeProviderID, true)
			if got := result.SearchEvidence().Complete; got != test.complete {
				t.Errorf("search completeness = %v, want %v", got, test.complete)
			}
			if entries := result.Entries(); len(entries) != 1 || entries[0].Name != test.name {
				t.Errorf("search did not preserve the matching entry %q: %v", test.name, entries)
			}
		})
	}
}
