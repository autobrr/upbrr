// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package btn

import (
	"context"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	authcontract "github.com/autobrr/upbrr/internal/trackers/auth/contract"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

// Profile returns BTN identity, preparation, dupe, auth, bans, and policies.
func Profile() standalone.Profile {
	return standalone.Profile{
		ConnectionProbe:         trackers.ConnectionProbe{Test: testConnection, DraftConfig: trackers.APIKeyProbeConfig},
		Name:                    "BTN",
		BaseURL:                 btnDefaultBaseURL,
		DescriptionGroup:        "btn",
		UploadContentMode:       trackers.UploadContentModeNone,
		ValidationPolicy:        languageValidationPolicy(),
		ProjectionQuestionnaire: languageQuestionnaire,
		PrepareUpload: func(ctx context.Context, req trackers.PreparationInput) (trackers.PreparedOperation, error) {
			return prepareUploadAt(ctx, req, btnDefaultBaseURL)
		},
		ReleaseNamePolicy: trackers.StructuredReleaseNamePolicy("standalone/btn/v6", trackers.StructuredNamePolicy{
			Defaults:  applyBTNNameDefaults,
			ExactName: btnExactName,
			Separator: ".",
			Search:    func(meta api.UploadSubject, _ config.TrackerConfig) string { return resolveSearchName(meta) },
		}),
		NewDuplicateAdapter: newDuplicateAdapter,
		DupePolicy:          duplicatePolicy(),
		Rules:               &trackers.RuleSet{RequireTVOnly: true, BlockPostFinaleEpisodes: true},
		BannedGroups:        bannedGroups(),
		DataPolicy:          &trackers.DataLookupPolicy{DeferWhenCollectingImages: true, LegacyExternalIDsNeedRefresh: true},
		MetadataPolicy: &trackers.TrackerMetadataPolicy{
			RequireKnownCategory: true,
			Requirements: []trackers.MetadataRequirement{{
				Scope:       trackers.MetadataScopeTV,
				AnyOf:       []trackers.MetadataField{trackers.MetadataFieldIMDB, trackers.MetadataFieldTVDB},
				Disposition: api.RuleDispositionStrict,
			}},
		},
		UploadArtifactPolicy: &trackers.UploadArtifactPolicy{Source: "BTN", RequireAnnounce: true},
		TorrentIdentityPolicy: &trackers.TorrentIdentityPolicy{
			TrackerURLPatterns:       []string{"https://broadcasthe.net", "https://backup.landof.tv", "https://landof.tv", "landof.tv/"},
			CommentURLPatterns:       []string{"https://broadcasthe.net", "https://backup.landof.tv", "https://landof.tv"},
			DetailIDPattern:          `(?i)[?&]torrentid=(\d+)`,
			InferMatchFromResolvedID: true,
		},
		AuthCapability: &api.TrackerAuthCapability{
			TrackerID:          "BTN",
			DisplayName:        "BTN",
			AuthKind:           "api_key_cookies_login_manual_2fa",
			SupportsCookieFile: true,
			SupportsLogin:      true,
			SupportsAutoLogin:  true,
			SupportsTOTP:       true,
			SupportsManual2FA:  true,
			RequiresAPIKey:     true,
			Notes:              []string{"API key is required for torrent resolution; cookies/login cover upload auth."},
		},
		AuthResolver: func(ctx context.Context, cfg config.TrackerConfig, dbPath string, login api.TrackerAuthLoginRequest) error {
			return resolveSessionForTrackerAuthLoginAt(ctx, cfg, dbPath, login, btnDefaultBaseURL)
		},
		AuthPolicy: &trackers.AuthPolicy{ //nolint:gosec // Operator messages name API keys; no credential is embedded.
			ResolveRequirements: authcontract.StaticRequirements(authcontract.Requirements(
				"api_and_upload_session",
				true,
				[]trackers.AuthRequirement{trackers.AuthRequirementAPIKey, trackers.AuthRequirementStoredCookie},
				[]trackers.AuthRequirement{trackers.AuthRequirementAPIKey, trackers.AuthRequirementCredentialLogin},
			)),
			ResolveAPIKey:               func(cfg config.Config, _ config.TrackerConfig) string { return config.ResolveBTNAPIToken(cfg) },
			APIKeyRequiresUploadSession: true,
			MissingAPIKeyMessage:        "API key is required for torrent resolution; imported cookies or login credentials cover upload auth",
			UploadSessionMissingMessage: "API key covers torrent resolution; imported cookies or login credentials required for upload auth",
		},
	}
}

// Definition extends the shared standalone definition with BTN data and claim lookup.
type Definition struct {
	*standalone.Definition
	baseURL string
}

// New returns a fresh BTN definition from its tracker-local profile.
func New() *Definition {
	return &Definition{Definition: standalone.MustNew(Profile()), baseURL: btnDefaultBaseURL}
}
