// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package standalone

import (
	"context"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

// DescriptionPreparer builds tracker-local description content for one intent.
type DescriptionPreparer func(context.Context, trackers.PreparationInput) (trackers.DescriptionResult, error)

// Profile is the construction input for one standalone tracker's identity,
// preparation callbacks, duplicate adapter, and declarative capabilities.
// [New] normalizes identity fields and copies mutable policy data before the
// definition is published.
type Profile struct {
	Name                    string
	BaseURL                 string
	DescriptionGroup        string
	LocalizedMetadataLocale string
	UploadContentMode       trackers.UploadContentMode
	CategoryPolicies        map[api.CanonicalCategory]trackers.CategoryPolicy
	WorkflowMedia           *trackers.WorkflowMediaRequirements
	// UsesMenuImages reports whether this tracker's description consumes selected DVD menus.
	UsesMenuImages bool
	// SourceOnlyImageReusable lets the tracker accept its own source-only URL.
	// Stored tracker records are available for provenance checks; nil rejects it.
	SourceOnlyImageReusable   func(string, []api.TrackerMetadata) bool
	PrepareDescription        DescriptionPreparer
	DescriptionDefaultsLayout func(config.TrackerConfig) []trackers.DescriptionLayoutItem
	DescriptionSample         trackers.DescriptionSampleFunc
	PrepareUpload             trackers.UploadPreparer
	// ProjectionQuestionnaire exposes pure tracker-local controls before duplicate checking.
	ProjectionQuestionnaire func(trackers.PreparationInput) *api.TrackerQuestionnaire
	ReleaseNamePolicy       trackers.ReleaseNamePolicyBinding
	EditionFeatures         trackers.EditionFeatureResolver
	NewDuplicateAdapter     func(dupe.Dependencies) dupe.Adapter
	Rules                   *trackers.RuleSet
	ValidationPolicy        trackers.ValidationPolicyBinding
	ClaimPolicy             *trackers.ClaimPolicy
	DataPolicy              *trackers.DataLookupPolicy
	ArtifactPolicy          *trackers.ArtifactPolicy
	BannedGroups            []string
	BannedGroupPolicy       *trackers.BannedGroupPolicy
	MetadataPolicy          *trackers.TrackerMetadataPolicy
	UploadArtifactPolicy    *trackers.UploadArtifactPolicy
	DupePolicy              *trackers.DupePolicy
	AudioPolicy             *trackers.AudioPolicy
	ImageHostPolicy         *trackers.ImageHostPolicy
	TorrentIdentityPolicy   *trackers.TorrentIdentityPolicy
	AuthCapability          *api.TrackerAuthCapability
	ConnectionProbe         trackers.ConnectionProbe
	AuthResolver            trackers.AuthSessionResolver
	AuthPolicy              *trackers.AuthPolicy
	AuthStateManager        trackers.AuthStateManager
}
