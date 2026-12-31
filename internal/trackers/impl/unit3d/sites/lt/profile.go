// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

// Profile returns LT's Unit3D site manifest.
func Profile() unit3d.Profile {
	return unit3d.Profile{
		Name:              "LT",
		BaseURL:           "https://lat-team.com",
		BannedGroups:      BannedGroups(),
		Rules:             Rules(),
		ValidationPolicy:  ValidationPolicy(),
		ReleaseNamePolicy: namePolicy(),
		MetadataPolicy: &trackers.TrackerMetadataPolicy{
			Requirements: []trackers.MetadataRequirement{
				{
					Scope:       trackers.MetadataScopeAny,
					AnyOf:       []trackers.MetadataField{trackers.MetadataFieldTMDB},
					Disposition: api.RuleDispositionStrict,
				},
				{
					Scope: trackers.MetadataScopeAny,
					AnyOf: []trackers.MetadataField{
						trackers.MetadataFieldIMDBIDOnly,
						trackers.MetadataFieldIMDBUnavailable,
					},
					Disposition: api.RuleDispositionStrict,
				},
				{
					Scope: trackers.MetadataScopeTV,
					AnyOf: []trackers.MetadataField{
						trackers.MetadataFieldTVDBIDOnly,
						trackers.MetadataFieldTVDBUnavailable,
					},
					Disposition: api.RuleDispositionStrict,
				},
			},
		},
		Site: unit3d.SiteProfile{
			CategoryIDs:       categoryIDs,
			ResolveCategoryID: resolveCategoryID,
		},
	}
}
