// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

// ValidationPolicy enforces LT's upload-guide package, asset, software,
// source, 3D ISO, and staff-tag requirements.
func ValidationPolicy() trackers.ValidationPolicyBinding {
	return trackers.ValidationPolicyBinding{
		ID:    "unit3d-lt-policy-v2",
		Check: checkRules,
	}
}

func checkRules(ctx context.Context, meta api.TrackerValidationSubject, _ api.Logger) ([]api.RuleFailure, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context canceled: %w", err)
	}
	ruleSubject := unit3d.ValidationRuleSubject(meta)
	var failures []api.RuleFailure

	if meta.Identity.Category == api.CanonicalCategoryMovie || meta.Identity.Category == api.CanonicalCategoryTV {
		if !trackers.MetadataFieldPresent(trackers.MetadataFieldIMDBIDOnly, ruleSubject) &&
			!trackers.MetadataFieldPresent(trackers.MetadataFieldIMDBUnavailable, ruleSubject) {
			failures = append(failures, trackers.NewRuleFailure(
				"lt_imdb_id",
				"LT requires an IMDb ID unless the work has no IMDb entry.",
				api.RuleDispositionWaivable,
			))
		}
	}
	if meta.Identity.Category == api.CanonicalCategoryTV {
		if !trackers.MetadataFieldPresent(trackers.MetadataFieldTVDBIDOnly, ruleSubject) &&
			!trackers.MetadataFieldPresent(trackers.MetadataFieldTVDBUnavailable, ruleSubject) {
			failures = append(failures, trackers.NewRuleFailure(
				"lt_tvdb_id",
				"LT requires a TVDB ID for TV uploads unless the series has no TVDB entry.",
				api.RuleDispositionWaivable,
			))
		}
	}

	if !meta.Internal && strings.EqualFold(unit3d.RuleGroup(ruleSubject), "LatTeam") {
		failures = append(failures, trackers.NewRuleFailure(
			"lt_staff_group",
			"LT reserves the -LatTeam tag for staff uploads unless moderator permission was granted.",
			api.RuleDispositionWaivable,
		))
	}

	extraKinds := []api.PackageFileKind{api.PackageFileKindExecutable}
	if !unit3d.IsDiscType(meta.DiscType) {
		extraKinds = append(
			extraKinds,
			api.PackageFileKindImage,
			api.PackageFileKindText,
			api.PackageFileKindChecksum,
			api.PackageFileKindOther,
		)
	}
	failures = append(failures, trackers.ValidatePackageExtensions(meta.PackageFacts, trackers.PackageExtensionPolicy{
		Evidence:          ltEvidencePolicy("lt_package_files"),
		BlockArchives:     true,
		BlockedExtraKinds: extraKinds,
	})...)

	if !unit3d.IsDiscType(meta.DiscType) && hasAdditionalSampleOrProof(meta) {
		failures = append(failures, trackers.NewEvidenceRuleFailure(
			"lt_package_files",
			"package contains a blocked sample or proof file",
			api.RuleDispositionStrict,
			meta.PackageFacts.Status,
		))
	}

	if meta.PackageFacts.ExternalSubtitleFileCount > 0 {
		failures = append(failures, trackers.NewEvidenceRuleFailure(
			"lt_external_subtitles",
			"LT requires subtitles to be muxed inside the media container; separate subtitle files are not allowed.",
			api.RuleDispositionStrict,
			meta.PackageFacts.Status,
		))
	}

	if meta.TVPack || len(meta.PackageFacts.DetectedSeasons) > 1 {
		failures = append(failures, trackers.ValidateMultiSeasonPackage(meta.PackageFacts, ltEvidencePolicy("lt_multi_season_pack"))...)
	}

	failures = append(failures, lt3DDiscISOFailures(meta)...)
	failures = append(failures, ltSoftwareFailures(meta)...)
	failures = append(failures, ltRequiredAssetFailures(meta)...)

	if isProhibitedSource(meta.Source, unit3d.RuleType(ruleSubject)) {
		failures = append(failures, trackers.NewRuleFailure(
			"lt_prohibited_source",
			"Pre-retail, CAM, and HDRip releases are not allowed at LT.",
			api.RuleDispositionStrict,
		))
	}

	return failures, nil
}

func lt3DDiscISOFailures(meta api.TrackerValidationSubject) []api.RuleFailure {
	if !trackers.IsFullDiscUpload(meta.DiscType, meta.Type) ||
		!strings.EqualFold(strings.TrimSpace(meta.Is3D), "3D") {
		return nil
	}
	if meta.PackageFacts.Status != api.MetadataEvidenceStatusComplete {
		return []api.RuleFailure{trackers.NewEvidenceRuleFailure(
			"lt_3d_disc_iso",
			"complete package evidence is required to confirm 3D full-disc ISO packaging",
			api.RuleDispositionAdvisory,
			meta.PackageFacts.Status,
		)}
	}
	if !slices.Contains(meta.PackageFacts.Extensions, ".iso") ||
		meta.PackageFacts.MediaFileCount > 0 ||
		slices.ContainsFunc(meta.PackageFacts.Extensions, func(ext string) bool {
			return ext == ".m2ts" || ext == ".vob" || ext == ".evo"
		}) {
		return []api.RuleFailure{trackers.NewEvidenceRuleFailure(
			"lt_3d_disc_iso",
			"LT requires 3D full-disc uploads to be packaged as ISO.",
			api.RuleDispositionStrict,
			meta.PackageFacts.Status,
		)}
	}
	return nil
}

func ltSoftwareFailures(meta api.TrackerValidationSubject) []api.RuleFailure {
	if meta.Internal {
		return nil
	}
	typeValue := strings.ToUpper(strings.TrimSpace(meta.Type))
	if typeValue == "" {
		typeValue = strings.ToUpper(strings.TrimSpace(meta.Release.Type))
	}
	switch typeValue {
	case "APP", "APPLICATION", "SOFTWARE":
		return []api.RuleFailure{trackers.NewEvidenceRuleFailure(
			"lt_block_software",
			"Software uploads are not allowed at LT without staff authorization.",
			api.RuleDispositionWaivable,
			api.MetadataEvidenceStatusComplete,
		)}
	default:
		return nil
	}
}

func ltRequiredAssetFailures(meta api.TrackerValidationSubject) []api.RuleFailure {
	return trackers.ValidateRequiredAssets(meta.AssetFacts, trackers.RequiredAssetPolicy{
		Evidence:     ltEvidencePolicy("lt_required_assets"),
		Requirements: ltAssetRequirements(meta),
	})
}

func ltAssetRequirements(meta api.TrackerValidationSubject) []trackers.AssetRequirement {
	var requirements []trackers.AssetRequirement
	if !trackers.IsFullDiscUpload(meta.DiscType, meta.Type) {
		requirements = append(requirements, trackers.AssetRequirement{
			Kind:         trackers.AssetKindHostedScreenshot,
			MinimumCount: 3,
		})
	}
	switch strings.ToUpper(strings.TrimSpace(meta.DiscType)) {
	case "BDMV", "HDDVD":
		return append(requirements, trackers.AssetRequirement{Kind: trackers.AssetKindBDInfo})
	case "DVD":
		return append(
			requirements,
			trackers.AssetRequirement{Kind: trackers.AssetKindMediaInfoText},
			trackers.AssetRequirement{Kind: trackers.AssetKindDVDVOBMediaInfo},
		)
	default:
		return append(requirements, trackers.AssetRequirement{Kind: trackers.AssetKindMediaInfoText})
	}
}

var ltProhibitedSources = []string{
	"cam",
	"camrip",
	"hdcam",
	"telesync",
	"hdts",
	"ts",
	"telecine",
	"hdtc",
	"tc",
	"screener",
	"dvdscr",
	"dvdscrrip",
	"bdscr",
	"webscr",
	"webscreener",
	"scr",
	"workprint",
	"hdrip",
	"webhdrip",
}

func isProhibitedSource(values ...string) bool {
	replacer := strings.NewReplacer("-", "", "_", "", " ", "")
	normalized := make([]string, 0, len(values))
	for _, value := range values {
		normalized = append(normalized, replacer.Replace(strings.TrimSpace(value)))
	}
	return unit3d.ContainsRuleValue(unit3d.NormalizeRuleValues(normalized), ltProhibitedSources)
}

func ltEvidencePolicy(rule string) trackers.EvidencePredicatePolicy {
	return trackers.EvidencePredicatePolicy{
		Rule:                       rule,
		ViolationDisposition:       api.RuleDispositionStrict,
		MissingEvidenceDisposition: api.RuleDispositionAdvisory,
	}
}

var sampleOrProofExtraNamePattern = regexp.MustCompile(`(?i)(?:^|[ ._-])(?:sample|proof)(?:\d+)?\.[^.]+$`)

// hasAdditionalSampleOrProof rejects sample and proof extras while avoiding
// false positives when selected main media or episode filenames contain those words.
func hasAdditionalSampleOrProof(meta api.TrackerValidationSubject) bool {
	if !slices.Contains(meta.PackageFacts.ExtraKinds, api.PackageFileKindSample) &&
		!slices.Contains(meta.PackageFacts.ExtraKinds, api.PackageFileKindProof) {
		return false
	}
	if len(meta.FileList) == 0 {
		return true
	}
	sep := string(filepath.Separator)
	for _, rawFile := range meta.FileList {
		clean := filepath.Clean(strings.TrimSpace(rawFile))
		if clean == "" || clean == "." {
			continue
		}
		if isSelectedMainMedia(clean, meta) {
			continue
		}
		base := filepath.Base(clean)
		lowerBase := strings.ToLower(base)
		lowerClean := strings.ToLower(clean)
		if isSelectedEpisodeMedia(base, lowerClean, sep, meta) {
			continue
		}
		if strings.Contains(lowerBase, "sample") ||
			strings.Contains(lowerClean, sep+"proof"+sep) ||
			strings.Contains(lowerBase, "proof") {
			return true
		}
	}
	return false
}

// isSelectedMainMedia compares producer-supplied paths lexically rather than
// calling pathing.SamePath so validation.go stays side-effect-free without
// filesystem reads.
func isSelectedMainMedia(cleanPath string, meta api.TrackerValidationSubject) bool {
	if video := strings.TrimSpace(meta.VideoPath); video != "" {
		return strings.EqualFold(cleanPath, filepath.Clean(video))
	}
	if source := strings.TrimSpace(meta.SourcePath); source != "" {
		return strings.EqualFold(cleanPath, filepath.Clean(source))
	}
	return false
}

// isSelectedEpisodeMedia treats explicitly inspected MediaFileFacts entries
// as content rather than sample or proof extras. A season token alone never
// exempts a file flagged as sample or proof.
func isSelectedEpisodeMedia(base string, lowerClean string, sep string, meta api.TrackerValidationSubject) bool {
	if strings.Contains(lowerClean, sep+"sample"+sep) || strings.Contains(lowerClean, sep+"proof"+sep) {
		return false
	}
	if sampleOrProofExtraNamePattern.MatchString(base) {
		return false
	}
	if !slices.ContainsFunc(meta.PackageFacts.MediaFileNames, func(name string) bool {
		return strings.EqualFold(name, base)
	}) {
		return false
	}
	return slices.ContainsFunc(meta.MediaFileFacts.Files, func(file api.MediaFileFact) bool {
		return strings.TrimSpace(file.FileName) != "" && strings.EqualFold(file.FileName, base)
	})
}
