// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"strings"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

var ruleResolutionOrder = map[string]int{
	"480i":  1,
	"480p":  2,
	"540i":  3,
	"540p":  4,
	"576i":  5,
	"576p":  6,
	"720p":  7,
	"1080i": 8,
	"1080p": 9,
	"1440p": 10,
	"2160p": 11,
	"4320p": 12,
	"8640p": 13,
}

// ValidationRuleSubject projects the shared validation contract into the
// narrower helpers used by existing Unit3D site policies.
func ValidationRuleSubject(meta api.TrackerValidationSubject) api.RuleSubject {
	return trackers.RuleSubjectFromValidation(meta)
}

// KnownResolution reports whether value appears in the Unit3D resolution order.
func KnownResolution(value string) bool {
	_, ok := ruleResolutionOrder[strings.ToLower(strings.TrimSpace(value))]
	return ok
}

// ResolutionBelow reports whether value ranks below minimum in the Unit3D resolution order.
func ResolutionBelow(value, minimum string) bool {
	return ruleResolutionOrder[strings.ToLower(strings.TrimSpace(value))] < ruleResolutionOrder[strings.ToLower(strings.TrimSpace(minimum))]
}

// RuleType returns the normalized release type used by site-specific rules.
func RuleType(meta api.RuleSubject) string {
	value := strings.ToUpper(strings.TrimSpace(meta.Type))
	if value == "" {
		value = strings.ToUpper(strings.TrimSpace(meta.Release.Type))
	}
	return value
}

// RuleGroup returns the parsed release group or the normalized tag fallback.
func RuleGroup(meta api.RuleSubject) string {
	if group := strings.TrimSpace(meta.Release.Group); group != "" {
		return group
	}
	return strings.TrimPrefix(strings.TrimSpace(meta.Tag), "-")
}

// DolbyVisionOnly reports whether the release has Dolby Vision without HDR fallback.
func DolbyVisionOnly(meta api.RuleSubject) bool {
	if meta.WebDV {
		return true
	}
	hdr := strings.ToUpper(strings.TrimSpace(meta.HDR))
	return strings.Contains(hdr, "DV") && !strings.Contains(hdr, "HDR")
}

// RuleKeywords returns normalized current-source TMDB keywords.
func RuleKeywords(meta api.RuleSubject) []string {
	if !ruleMetadataMatchesSource(meta) || meta.ProviderMetadata.TMDB == nil {
		return nil
	}
	return NormalizeRuleValues(splitRuleList(meta.ProviderMetadata.TMDB.Keywords))
}

// Anime reports whether current metadata classifies the release as anime.
func Anime(meta api.RuleSubject) bool {
	if ruleMetadataMatchesSource(meta) && meta.ProviderMetadata.TMDB != nil && meta.ProviderMetadata.TMDB.Anime {
		return true
	}
	return ContainsRuleValue(RuleKeywords(meta), []string{"anime"})
}

// Animation reports whether current metadata contains the animation genre.
func Animation(meta api.RuleSubject) bool {
	return ContainsRuleValue(trackers.RuleGenres(meta), []string{"animation"})
}

// NormalizeRuleValues trims, lowercases, and deduplicates values while preserving order.
func NormalizeRuleValues(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		trimmed := strings.ToLower(strings.TrimSpace(value))
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// ContainsRuleValue reports whether normalized values and targets intersect.
func ContainsRuleValue(values, targets []string) bool {
	if len(values) == 0 || len(targets) == 0 {
		return false
	}
	targetSet := make(map[string]bool, len(targets))
	for _, target := range targets {
		targetSet[strings.ToLower(strings.TrimSpace(target))] = true
	}
	for _, value := range values {
		if targetSet[strings.ToLower(strings.TrimSpace(value))] {
			return true
		}
	}
	return false
}

func ruleMetadataMatchesSource(meta api.RuleSubject) bool {
	storedSource := strings.TrimSpace(meta.ProviderMetadata.SourcePath)
	return storedSource == "" || strings.EqualFold(storedSource, strings.TrimSpace(meta.SourcePath))
}

func splitRuleList(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
