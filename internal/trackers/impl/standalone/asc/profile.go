// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strings"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

// Profile returns ASC identity, preparation, dupe, auth, and policy behavior.
func Profile() standalone.Profile {
	return standalone.Profile{
		ConnectionProbe:           trackers.ConnectionProbe{Test: testConnection, DraftConfig: trackers.APIKeyProbeConfig},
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
		ValidationPolicy:          validationPolicy(),
		MetadataPolicy:            &trackers.TrackerMetadataPolicy{CollectTMDBPTBRSeasons: true},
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
		AuthCapability: &api.TrackerAuthCapability{
			TrackerID:      "ASC",
			DisplayName:    "ASC",
			AuthKind:       "api_key",
			RequiresAPIKey: true,
			Notes:          []string{"Generate the integration key under Configurações > Integrações on ASC."},
		},
		AuthResolver: resolveAuthSession,
	}
}

// New returns a fresh ASC definition from its tracker-local profile.
func New() *standalone.Definition { return standalone.MustNew(Profile()) }
