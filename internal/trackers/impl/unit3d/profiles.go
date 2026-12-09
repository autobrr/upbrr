// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"context"
	"net/url"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

// SubmissionRequirements contains mandatory site constraints applied after user defaults.
// DescriptionAppendix is retained even when a final description override is supplied.
type SubmissionRequirements struct {
	ForceModeration     bool
	DescriptionAppendix string
}

// SiteProfile contains site-owned Unit3D taxonomy and preparation callbacks.
type SiteProfile struct {
	// APIKeyGuidance provides advisory account maintenance from upload POST responses.
	APIKeyGuidance *trackers.APIKeyGuidance
	// AllowSeasonZeroEpisodes admits explicitly identified individual specials.
	// Packs, missing season evidence, and known multiple episodes remain blocked.
	AllowSeasonZeroEpisodes bool
	// AdjustTitleSearchParams broadens only the dedicated preflight title lookup.
	// Ordinary duplicate searches retain AdjustSearchParams behavior.
	AdjustTitleSearchParams func(url.Values)
	// ProjectionQuestionnaire exposes tracker-local review without payload preparation or I/O.
	ProjectionQuestionnaire func(trackers.PreparationInput) *api.TrackerQuestionnaire
	// InputSchema declares site-specific controls using finalized prepared facts.
	InputSchema func(api.UploadSubject) *api.TrackerQuestionnaire
	// InputReadiness evaluates site-specific required evidence without prompting.
	InputReadiness func(api.UploadSubject) []api.InputReadinessFieldOutcome
	// BuildName optionally overrides the generic Unit3D release-name builder.
	BuildName func(meta api.UploadSubject, cfg config.TrackerConfig) string
	// BuildNameVersion identifies a custom BuildName implementation.
	BuildNameVersion string
	// BuildDescription optionally renders site-specific tracker markup.
	BuildDescription func(ctx context.Context, meta api.UploadSubject, appConfig config.Config, trackerConfig config.TrackerConfig, logger api.Logger, keptDescription string, menuImages []api.ScreenshotImage, screenshots []api.ScreenshotImage) (string, error)
	// DescriptionThumbnailSize overrides the shared builder's thumbnail size when positive.
	DescriptionThumbnailSize int
	// UseFullSizeImages makes the shared builder embed direct full-size image URLs,
	// sized in BBCode, instead of hosted thumbnails. It is ignored when
	// BuildDescription is set; site builders apply their own image policy.
	UseFullSizeImages bool
	// UnavailableDescriptionControls excludes section IDs or field names overridden by site rules.
	UnavailableDescriptionControls []string
	// KeepDescriptionHDR reports whether the release requires the HDR analysis section.
	KeepDescriptionHDR func(api.UploadSubject) bool
	// HDRVisibilityNote explains site rules that can require generated HDR analysis.
	HDRVisibilityNote string
	// ResolveKeywords optionally maps prepared metadata to Unit3D keywords.
	ResolveKeywords func(meta api.UploadSubject) string
	// ResolveTypeID optionally maps prepared metadata to a site type identifier.
	ResolveTypeID func(meta api.UploadSubject) string
	// ResolveResolutionID optionally maps prepared metadata to a site resolution identifier.
	ResolveResolutionID func(meta api.UploadSubject) string
	// ResolveRegionID maps site country extensions/overrides to positive numeric IDs.
	// Empty output uses the standard catalog; unknown names are never guessed.
	ResolveRegionID func(string) string
	// ResolveDistributorID maps site publisher extensions/overrides to positive IDs.
	// Empty output uses the standard catalog. Implement in the site's taxonomy.go.
	ResolveDistributorID func(string) string
	// ResolveCategoryID optionally selects the upload category from finalized facts.
	// A custom resolver requires CategoryIDs; empty or out-of-family IDs are unsupported.
	ResolveCategoryID func(meta api.UploadSubject) string
	// CategoryIDs returns the complete native family for a canonical movie or TV category.
	// Upload validation checks membership; duplicate search uses every returned ID,
	// including related subtype, language and pack categories. The callback must be pure
	// and return positive integer IDs; empty or invalid families are unsupported.
	// Without either category callback, movies use category 1 and TV uses category 2.
	CategoryIDs func(api.CanonicalCategory) []string
	// AdjustSearchParams adapts a validated work/category query to a site API dialect.
	// It must preserve provider identity and category scope; it may remove narrowing.
	AdjustSearchParams func(url.Values)
	// ApplyAdditionalPayload appends site-owned fields to a prepared payload.
	ApplyAdditionalPayload func(req trackers.PreparationInput, data map[string]string)
	// SubmissionRequirements resolves mandatory final payload constraints without I/O.
	SubmissionRequirements func(trackers.PreparationInput) (SubmissionRequirements, error)
	// ValidateFinalDescription checks final rendered content and parser fields after defaults and overrides.
	ValidateFinalDescription func(api.UploadSubject, string, string, string) error
	// FinalizeDescription applies final site-owned description transformations.
	FinalizeDescription func(description string, meta api.UploadSubject) string
}

func firstSiteProfile(profiles []SiteProfile) SiteProfile {
	if len(profiles) == 0 {
		return SiteProfile{}
	}
	return profiles[0]
}
