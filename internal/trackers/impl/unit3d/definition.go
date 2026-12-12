// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	descriptionunit3d "github.com/autobrr/upbrr/internal/description/unit3d"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

// Definition provides one Unit3D site profile through the shared tracker contracts.
type Definition struct {
	profile Profile
}

// Profile declares Unit3D site identity, endpoint, and site-owned policies.
type Profile struct {
	// TitleSearchPolicy opts into preflight whole-work language evidence.
	TitleSearchPolicy trackers.TitleSearchPolicy
	// Name is the stable normalized tracker identifier.
	Name string
	// BaseURL is the site's default Unit3D endpoint.
	BaseURL string
	// Site contains optional site-specific payload callbacks.
	Site SiteProfile
	// ReleaseNamePolicy overrides the generic site BuildName policy.
	ReleaseNamePolicy trackers.ReleaseNamePolicyBinding
	// NameProviders overrides the automatic TMDB title/movie-year defaults.
	// An empty policy preserves source names or site-owned provider selection.
	NameProviders *NameProviders
	// OmitEpisodeTitle removes generated single-episode titles before site naming.
	OmitEpisodeTitle bool
	// Rules contains site-specific release validation requirements.
	Rules *trackers.RuleSet
	// ValidationPolicy contains optional site-specific validation composed with
	// mandatory Unit3D constructibility.
	ValidationPolicy trackers.ValidationPolicyBinding
	// MetadataPolicy overrides the Unit3D metadata requirements for this site.
	MetadataPolicy *trackers.TrackerMetadataPolicy
	// AudioPolicy contains site-specific multi-language constraints.
	AudioPolicy *trackers.AudioPolicy
	// DupePolicy contains site-specific duplicate comparison settings.
	DupePolicy *trackers.DupePolicy
	// UploadArtifact contains site-specific torrent personalization settings.
	UploadArtifact *trackers.UploadArtifactPolicy
	// BannedPolicy contains optional dynamic banned-group retrieval settings.
	BannedPolicy *trackers.BannedGroupPolicy
	// BannedGroups is the site's static banned release-group list.
	BannedGroups []string
	// ImageHost contains accepted image-host restrictions.
	ImageHost *trackers.ImageHostPolicy
	// WorkflowMedia contains site-owned media minimums and imported-reference reuse.
	WorkflowMedia *trackers.WorkflowMediaRequirements
	// SourceOnlyImageReusable accepts site-local proxy links in imported descriptions.
	SourceOnlyImageReusable func(string, []api.TrackerMetadata) bool
	// TorrentIdentity contains site-specific torrent identity aliases or overrides.
	TorrentIdentity *trackers.TorrentIdentityPolicy
	// ClaimPolicy contains generic claim-orchestration settings.
	ClaimPolicy *trackers.ClaimPolicy
	// DescriptionGroup identifies the site's description override group.
	DescriptionGroup string
}

// NameProviders keeps a site's primary-title and movie-year authorities separate.
// Empty fields leave that part of the site's existing naming policy unchanged.
type NameProviders struct {
	Title     api.IdentityProvider
	MovieYear api.IdentityProvider
}

// New returns a Unit3D definition for the requested registered profile name.
func New(name string) *Definition {
	return NewWithProfile(Profile{Name: name})
}

// NewWithProfile normalizes profile identity, copies static banned groups,
// metadata and media requirements and naming providers, and retains the remaining site
// callbacks and policy pointers as immutable compiled configuration.
func NewWithProfile(profile Profile) *Definition {
	profile.Name = strings.ToUpper(strings.TrimSpace(profile.Name))
	profile.BaseURL = strings.TrimSpace(profile.BaseURL)
	profile.DescriptionGroup = strings.ToLower(strings.TrimSpace(profile.DescriptionGroup))
	profile.BannedGroups = append([]string(nil), profile.BannedGroups...)
	profile.MetadataPolicy = cloneMetadataPolicy(profile.MetadataPolicy)
	if profile.WorkflowMedia != nil {
		policy := *profile.WorkflowMedia
		profile.WorkflowMedia = &policy
	}
	if profile.NameProviders != nil {
		providers := *profile.NameProviders
		profile.NameProviders = &providers
	}
	return &Definition{profile: profile}
}

// DescriptionGroup returns the site-specific description override group.
func (d *Definition) DescriptionGroup() string { return d.profile.DescriptionGroup }

// UseGenericDescriptionCleanup enables shared cleanup only for the default builder.
func (d *Definition) UseGenericDescriptionCleanup() bool {
	return d.profile.Site.BuildDescription == nil
}

// ProjectionQuestionnaire returns site-owned controls before duplicate checking.
func (d *Definition) ProjectionQuestionnaire(input trackers.PreparationInput) *api.TrackerQuestionnaire {
	if d.profile.Site.ProjectionQuestionnaire == nil {
		return nil
	}
	return d.profile.Site.ProjectionQuestionnaire(input)
}

// InputSchema returns site-owned controls for required preparation evidence.
func (d *Definition) InputSchema(subject api.UploadSubject) *api.TrackerQuestionnaire {
	if d.profile.Site.InputSchema == nil {
		return nil
	}
	return d.profile.Site.InputSchema(subject)
}

// InputReadiness returns site-owned readiness outcomes for supplied evidence.
func (d *Definition) InputReadiness(subject api.UploadSubject) []api.InputReadinessFieldOutcome {
	if d.profile.Site.InputReadiness == nil {
		return nil
	}
	return d.profile.Site.InputReadiness(subject)
}

// TitleSearchPolicy returns the site-owned whole-work evidence requirement.
func (d *Definition) TitleSearchPolicy() trackers.TitleSearchPolicy {
	return d.profile.TitleSearchPolicy
}

// DefaultBaseURL returns the site's endpoint used when configuration supplies none.
func (d *Definition) DefaultBaseURL() string { return d.profile.BaseURL }

// WorkflowMediaRequirements returns an independent copy of the site's media policy.
func (d *Definition) WorkflowMediaRequirements() *trackers.WorkflowMediaRequirements {
	if d.profile.WorkflowMedia == nil {
		return nil
	}
	policy := *d.profile.WorkflowMedia
	return &policy
}

// ClaimPolicy returns an independent copy of the site's claim policy.
func (d *Definition) ClaimPolicy() *trackers.ClaimPolicy {
	if d.profile.ClaimPolicy == nil {
		return nil
	}
	policy := *d.profile.ClaimPolicy
	return &policy
}

// UploadArtifactPolicy returns an independent copy of the site's torrent personalization policy.
func (d *Definition) UploadArtifactPolicy() *trackers.UploadArtifactPolicy {
	if d.profile.UploadArtifact == nil {
		return nil
	}
	policy := *d.profile.UploadArtifact
	return &policy
}

// MetadataPolicy returns an independent copy of this site's metadata
// requirements. Profiles without an override require TMDB metadata as a strict
// failure for every category.
func (d *Definition) MetadataPolicy() *trackers.TrackerMetadataPolicy {
	if d.profile.MetadataPolicy != nil {
		return cloneMetadataPolicy(d.profile.MetadataPolicy)
	}
	return &trackers.TrackerMetadataPolicy{
		Requirements: []trackers.MetadataRequirement{{
			Scope:       trackers.MetadataScopeAny,
			AnyOf:       []trackers.MetadataField{trackers.MetadataFieldTMDB},
			Disposition: api.RuleDispositionStrict,
		}},
	}
}

// cloneMetadataPolicy deep-copies mutable requirement slices so callers cannot
// alter the compiled profile through a returned policy.
func cloneMetadataPolicy(policy *trackers.TrackerMetadataPolicy) *trackers.TrackerMetadataPolicy {
	if policy == nil {
		return nil
	}
	cloned := *policy
	cloned.Requirements = slices.Clone(policy.Requirements)
	for i := range cloned.Requirements {
		cloned.Requirements[i].AnyOf = slices.Clone(cloned.Requirements[i].AnyOf)
	}
	return &cloned
}

// Rules returns a shallow copy of the site rules with valid MediaInfo settings
// and post-finale single-episode eligibility required for every Unit3D upload.
func (d *Definition) Rules() *trackers.RuleSet {
	if d.profile.Rules == nil {
		return &trackers.RuleSet{
			RequireValidMISetting:   true,
			BlockPostFinaleEpisodes: true,
		}
	}
	rules := *d.profile.Rules
	rules.RequireValidMISetting = true
	rules.BlockPostFinaleEpisodes = true
	return &rules
}

// ValidationPolicy composes mandatory Unit3D constructibility with optional
// site-specific policy.
func (d *Definition) ValidationPolicy() trackers.ValidationPolicyBinding {
	sitePolicy := d.profile.ValidationPolicy
	id := "unit3d-" + strings.ToLower(d.profile.Name) + "-constructibility-v1"
	if strings.TrimSpace(sitePolicy.ID) != "" {
		id += "+" + strings.TrimSpace(sitePolicy.ID)
	}
	return trackers.ValidationPolicyBinding{
		ID:                 id,
		LanguageAssessment: sitePolicy.LanguageAssessment,
		Check: func(ctx context.Context, subject api.TrackerValidationSubject, logger api.Logger) ([]api.RuleFailure, error) {
			failures := validateUnit3DConstructibility(d.profile.Name, subject, d.profile.Site)
			if sitePolicy.Check == nil {
				return failures, nil
			}
			siteFailures, err := sitePolicy.Check(ctx, subject, logger)
			if err != nil {
				return nil, fmt.Errorf("unit3d site validation: %w", err)
			}
			return append(failures, siteFailures...), nil
		},
	}
}

// BannedGroups returns a defensive copy of the site's static release-group blacklist.
func (d *Definition) BannedGroups() []string { return append([]string(nil), d.profile.BannedGroups...) }

// BannedGroupPolicy returns the site's dynamic banned-group retrieval settings.
func (d *Definition) BannedGroupPolicy() *trackers.BannedGroupPolicy { return d.profile.BannedPolicy }

// DupePolicy returns the site's duplicate comparison settings.
func (d *Definition) DupePolicy() *trackers.DupePolicy { return d.profile.DupePolicy }

// AudioPolicy returns the site's multi-language constraints.
func (d *Definition) AudioPolicy() *trackers.AudioPolicy { return d.profile.AudioPolicy }

// ImageHostPolicy returns the site's accepted image-host restrictions.
func (d *Definition) ImageHostPolicy() *trackers.ImageHostPolicy { return d.profile.ImageHost }

// TorrentIdentityPolicy returns common Unit3D identity behavior plus site aliases.
func (d *Definition) TorrentIdentityPolicy() *trackers.TorrentIdentityPolicy {
	policy := trackers.TorrentIdentityPolicy{
		TrackerURLPatterns: []string{d.profile.BaseURL},
		CommentURLPatterns: []string{d.profile.BaseURL},
		DetailIDPattern:    `(?i)/torrents/(\d+)`,
	}
	if d.profile.TorrentIdentity != nil {
		policy.TrackerURLPatterns = append(policy.TrackerURLPatterns, d.profile.TorrentIdentity.TrackerURLPatterns...)
		policy.CommentURLPatterns = append(policy.CommentURLPatterns, d.profile.TorrentIdentity.CommentURLPatterns...)
		if d.profile.TorrentIdentity.DetailIDPattern != "" {
			policy.DetailIDPattern = d.profile.TorrentIdentity.DetailIDPattern
		}
		policy.WorkingTrackerID = d.profile.TorrentIdentity.WorkingTrackerID
	}
	return &policy
}

// Name returns the stable tracker identifier for this Unit3D profile.
func (d *Definition) Name() string {
	return d.profile.Name
}

// TrackerFamily identifies the definition as Unit3D-backed.
func (d *Definition) TrackerFamily() trackers.Family { return trackers.FamilyUnit3D }

// UsesMenuImages reports that Unit3D descriptions consume selected DVD menus.
func (d *Definition) UsesMenuImages() bool { return true }

// SourceOnlyImageReusable reports whether this site accepts its own proxy image link.
func (d *Definition) SourceOnlyImageReusable(rawURL string, records []api.TrackerMetadata) bool {
	return d.profile.SourceOnlyImageReusable != nil && d.profile.SourceOnlyImageReusable(rawURL, records)
}

// ReleaseNamePolicy composes site formatting with separate automatic title and
// movie-year providers. Sites without an explicit exception use TMDB for both.
func (d *Definition) ReleaseNamePolicy() trackers.ReleaseNamePolicyBinding {
	var binding trackers.ReleaseNamePolicyBinding
	switch {
	case d.profile.ReleaseNamePolicy.Resolver != nil || d.profile.ReleaseNamePolicy.Structured != nil:
		binding = d.profile.ReleaseNamePolicy
	case d.profile.Site.BuildName != nil:
		version := strings.TrimSpace(d.profile.Site.BuildNameVersion)
		if version == "" {
			return trackers.ReleaseNamePolicyBinding{}
		}
		binding = trackers.SubjectReleaseNamePolicy(
			//pathpolicy:allow release-name policy ID is slash-delimited data, not a local filesystem path
			strings.Join([]string{"unit3d", strings.ToLower(d.profile.Name), version}, "/"),
			func(meta api.UploadSubject, cfg config.TrackerConfig) string {
				return buildUnit3DName(d.profile.Name, meta, cfg, d.profile.Site)
			},
		)
	default:
		binding = trackers.StructuredReleaseNamePolicy("unit3d/canonical/v3", trackers.StructuredNamePolicy{})
	}
	if d.profile.OmitEpisodeTitle {
		binding = trackers.WithEpisodeTitleMode(binding, api.EpisodeTitleModeOmit)
	}
	providers := NameProviders{Title: api.IdentityProviderTMDB, MovieYear: api.IdentityProviderTMDB}
	if d.profile.NameProviders != nil {
		providers = *d.profile.NameProviders
	}
	binding = trackers.WithTitleProvider(binding, providers.Title)
	return trackers.WithMovieYearProvider(binding, providers.MovieYear)
}

// UploadContentMode declares the aggregate description workflow shared by Unit3D sites.
func (d *Definition) UploadContentMode() trackers.UploadContentMode {
	return trackers.UploadContentModeDescription
}

// Prepare builds a fresh intent-scoped tracker plan for this Unit3D profile.
func (d *Definition) Prepare(ctx context.Context, input trackers.PreparationInput) (trackers.TrackerPlan, *trackers.PreparationFailure) {
	var failure *trackers.PreparationFailure
	input, failure = trackers.PrepareInputWithReleaseNamePolicy(input, d.ReleaseNamePolicy())
	if failure != nil {
		return trackers.TrackerPlan{}, failure
	}
	return trackers.PrepareAdapter(ctx, input, d.prepareDescription, d.prepareUpload)
}

func (d *Definition) prepareUpload(ctx context.Context, req trackers.PreparationInput) (trackers.PreparedOperation, error) {
	policy := d.ValidationPolicy()
	failures, err := trackers.EvaluatePreparationRules(ctx, req, api.NewTrackerValidationSubject(req.Meta, req.Tracker), policy)
	if err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: %s constructibility: %w", d.profile.Name, err)
	}
	blockingFailure, err := trackers.FirstBlockingRuleFailure(req.Tracker, failures, req.ExecutionMode, req.Projection)
	if err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: %s rule authorization: %w", d.profile.Name, err)
	}
	if blockingFailure != nil {
		if blockingFailure.QuestionnaireInput {
			if schema := d.ProjectionQuestionnaire(req); schema != nil {
				return trackers.PreparedOperation{}, trackers.NewQuestionnairePreparationFailure(req.Tracker, blockingFailure.Reason, schema)
			}
		}
		if blockingFailure.Rule == trackers.SeasonEpisodeIneligibleRule {
			return trackers.PreparedOperation{}, trackers.NewPreparationFailure(
				req.Tracker,
				trackers.SubmissionFailureCodeRuleExpired,
				blockingFailure.Reason,
				nil,
			)
		}
		return trackers.PreparedOperation{}, fmt.Errorf("%s: %s", blockingFailure.Rule, blockingFailure.Reason)
	}
	if d.profile.BaseURL != "" {
		return prepareUnit3DUpload(ctx, req, d.profile.BaseURL, d.profile.Site)
	}
	select {
	case <-ctx.Done():
		return trackers.PreparedOperation{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}
	if req.Logger != nil {
		req.Logger.Infof("trackers: preparation decision=not_implemented tracker=%s", d.profile.Name)
	}
	return trackers.PreparedOperation{}, internalerrors.ErrNotImplemented
}

func (d *Definition) prepareDescription(ctx context.Context, req trackers.PreparationInput) (trackers.DescriptionResult, error) {
	select {
	case <-ctx.Done():
		return trackers.DescriptionResult{}, fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}
	if req.Logger != nil {
		req.Logger.Debugf("trackers: %s building unit3d description", d.profile.Name)
	}
	var err error
	var assets trackers.DescriptionAssets
	if req.Assets != nil {
		assets = *req.Assets
	} else {
		assets, err = trackers.PreparedDescriptionAssets(req.Assets)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return trackers.DescriptionResult{}, fmt.Errorf("trackers: %w", err)
			}
			if req.Logger != nil {
				req.Logger.Warnf("trackers: description assets failed tracker=%s err=%s", d.profile.Name, redaction.RedactValue(err.Error(), nil))
			}
			assets = trackers.DescriptionAssets{}
		}
	}
	description := strings.TrimSpace(assets.Description)
	if !assets.Final {
		description, err = buildUnit3DDescription(
			ctx,
			d.profile.Name,
			req.Meta,
			req.Runtime.DescriptionConfig(),
			req.TrackerConfig,
			req.Logger,
			assets.Description,
			assets.MenuImages,
			assets.Screenshots,
			d.profile.Site,
		)
		if err != nil {
			return trackers.DescriptionResult{}, err
		}
	}
	if req.Intent == trackers.PreparationIntentDryRun && description != "" {
		descriptionunit3d.SaveDescriptionDebug(api.NewDescriptionSubject(req.Meta), "unit3d", req.Runtime.DBPath, description, req.Logger)
	}
	group := strings.TrimSpace(d.profile.DescriptionGroup)
	if group == "" {
		group = "unit3d"
	}
	return trackers.DescriptionResult{
		Group:       group,
		Description: description,
	}, nil
}

// Register adds scaffolded Unit3D definitions for the supplied tracker names,
// stops at the first registry error, and treats a nil registry as a no-op.
func Register(registry *trackers.Registry, trackersList []string) error {
	if registry == nil {
		return nil
	}
	for _, name := range trackersList {
		if err := registry.Register(New(name)); err != nil {
			return fmt.Errorf("trackers: %w", err)
		}
	}
	return nil
}

// RegisterProfiles registers composed Unit3D site profiles, rejects an empty
// profile name, stops at the first registry error, and treats a nil registry as
// a no-op.
func RegisterProfiles(registry *trackers.Registry, profiles []Profile) error {
	if registry == nil {
		return nil
	}
	for _, profile := range profiles {
		if strings.TrimSpace(profile.Name) == "" {
			return errors.New("trackers: unit3d profile has empty name")
		}
		definition := NewWithProfile(profile)
		if err := registry.Register(definition); err != nil {
			return fmt.Errorf("trackers: %w", err)
		}
	}
	return nil
}
