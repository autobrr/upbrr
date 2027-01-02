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

// ValidationPolicy enforces LT's upload-guide package, source, 3D ISO, and
// staff-tag requirements.
func ValidationPolicy() trackers.ValidationPolicyBinding {
	return trackers.ValidationPolicyBinding{
		ID:    "unit3d-lt-policy-v1",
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

	if trackers.IsFullDiscUpload(meta.DiscType, meta.Type) &&
		strings.EqualFold(strings.TrimSpace(meta.Is3D), "3D") &&
		meta.PackageFacts.Status == api.MetadataEvidenceStatusComplete &&
		!slices.Contains(meta.PackageFacts.Extensions, ".iso") {
		failures = append(failures, trackers.NewRuleFailure(
			"lt_3d_disc_iso",
			"LT requires 3D full-disc uploads to be packaged as ISO.",
			api.RuleDispositionStrict,
		))
	}

	if unit3d.ContainsRuleValue(
		unit3d.NormalizeRuleValues([]string{meta.Source, unit3d.RuleType(ruleSubject)}),
		[]string{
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
			"bdscr",
			"webscr",
			"scr",
			"workprint",
			"hdrip",
		},
	) {
		failures = append(failures, trackers.NewRuleFailure(
			"lt_prohibited_source",
			"Pre-retail, CAM, and HDRip releases are not allowed at LT.",
			api.RuleDispositionStrict,
		))
	}

	return failures, nil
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

// isSelectedEpisodeMedia treats non-extra episode media files in a pack (or
// explicitly inspected MediaFileFacts entries) as content rather than sample or
// proof extras.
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
	if slices.ContainsFunc(meta.MediaFileFacts.Files, func(file api.MediaFileFact) bool {
		return strings.TrimSpace(file.FileName) != "" && strings.EqualFold(file.FileName, base)
	}) {
		return true
	}
	if meta.TVPack || meta.MultipleEpisodes || len(meta.PackageFacts.DetectedEpisodes) > 0 {
		_, hasSeason := api.DetectedFileSeason(base)
		return hasSeason
	}
	return false
}
