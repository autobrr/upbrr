// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	authcontract "github.com/autobrr/upbrr/internal/trackers/auth/contract"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

// Profile returns ASC identity, preparation, dupe, auth, and policy behavior.
func Profile() standalone.Profile {
	return standalone.Profile{
		ConnectionProbe: trackers.ConnectionProbe{
			Test:          testConnection,
			DraftConfig:   trackers.APIKeyProbeConfig,
			StoredCookies: true,
		},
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
		AuthCapability: &api.TrackerAuthCapability{
			TrackerID:          "ASC",
			DisplayName:        "ASC",
			AuthKind:           "api_key_or_cookies",
			SupportsCookieFile: true,
			RequiresAPIKey:     true,
			Notes: []string{
				"With an integration key, auth checks, duplicate search and uploads use the ASC API. Generate the key under Configurações > Integrações.",
				"Without a key, they use an imported website session.",
			},
		},
		AuthPolicy: &trackers.AuthPolicy{
			ResolveRequirements: func(_ config.Config, cfg config.TrackerConfig) trackers.EffectiveAuthRequirements {
				if strings.TrimSpace(cfg.APIKey) != "" {
					return authcontract.Requirements("api_key", false, []trackers.AuthRequirement{trackers.AuthRequirementAPIKey})
				}
				return authcontract.Requirements("cookies", false, []trackers.AuthRequirement{trackers.AuthRequirementStoredCookie})
			},
		},
		AuthResolver: resolveAuthSession,
	}
}

// New returns a fresh ASC definition from its tracker-local profile.
func New() *standalone.Definition { return standalone.MustNew(Profile()) }
