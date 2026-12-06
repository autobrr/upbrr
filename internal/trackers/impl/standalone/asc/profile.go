// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strings"

	"github.com/autobrr/upbrr/internal/trackers"
	authcontract "github.com/autobrr/upbrr/internal/trackers/auth/contract"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

// Profile returns ASC identity, preparation, dupe, auth, and policy behavior.
func Profile() standalone.Profile {
	return standalone.Profile{
		ConnectionProbe:           trackers.ConnectionProbe{Test: testConnection, StoredCookies: true},
		Name:                      "ASC",
		BaseURL:                   siteURL,
		DescriptionGroup:          "asc",
		UploadContentMode:         trackers.UploadContentModeDescription,
		WorkflowMedia:             &trackers.WorkflowMediaRequirements{LocalScreenshotCount: minScreenshots},
		LocalizedMetadataLocale:   "pt-BR",
		PrepareDescription:        prepareDescription,
		DescriptionDefaultsLayout: descriptionDefaultsLayout,
		DescriptionSample:         renderDescriptionSample,
		PrepareUpload:             prepareUpload,
		ProjectionQuestionnaire:   projectionQuestionnaire,
		ValidationPolicy:          validationPolicy(),
		MetadataPolicy: &trackers.TrackerMetadataPolicy{
			CollectTMDBPTBRSeasons: true,
			Requirements: []trackers.MetadataRequirement{{
				Scope:       trackers.MetadataScopeAny,
				AnyOf:       []trackers.MetadataField{trackers.MetadataFieldGenres},
				Disposition: api.RuleDispositionStrict,
			}},
		},
		ReleaseNamePolicy: trackers.NewReleaseNamePolicy("standalone/asc/v4", func(input trackers.ReleaseNameInput) (trackers.ResolvedReleaseNames, error) {
			uploadName := resolveUploadTitle(input.Subject)
			if input.RequestedName != nil {
				uploadName = strings.TrimSpace(*input.RequestedName)
			}
			searchName := uploadName
			if input.Subject.Anime {
				searchName = resolveSearchTitle(input.Subject)
			}
			return trackers.ResolvedReleaseNames{Upload: uploadName, Duplicate: searchName}, nil
		}),
		NewDuplicateAdapter:   newDuplicateAdapter,
		UploadArtifactPolicy:  &trackers.UploadArtifactPolicy{Source: sourceFlag, RequireAnnounce: true},
		AudioPolicy:           &trackers.AudioPolicy{AllowBloat: true},
		TorrentIdentityPolicy: &trackers.TorrentIdentityPolicy{TrackerURLPatterns: []string{"amigos-share.club"}},
		AuthCapability:        authcontract.CookieCapability("ASC"),
		AuthResolver:          resolveAuthSession,
	}
}

// New returns a fresh ASC definition from its tracker-local profile.
func New() *standalone.Definition { return standalone.MustNew(Profile()) }
