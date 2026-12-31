// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"fmt"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

var (
	audioLatinoCheck = map[string]bool{
		"lat": true, "es-419": true, "es-mx": true,
	}
	audioCastilianCheck = map[string]bool{
		"castilian": true, "es-es": true,
	}
	latinoKeywords = []string{
		"latino", "lat", "es-419", "mexicano", "argentino", "chileno", "colombiano", "peruano", "venezolano",
	}
	castilianKeywords = []string{
		"castellano", "castilian", "es-es", "español de españa", "espanol de espana",
	}
)

func namePolicy() trackers.ReleaseNamePolicyBinding {
	return trackers.StructuredReleaseNamePolicy("unit3d/lt/v2", trackers.StructuredNamePolicy{
		Defaults: applyNameDefaults,
	})
}

func applyNameDefaults(editor *trackers.NameEditor, meta api.UploadSubject, _ config.TrackerConfig) error {
	if unit3d.Category(meta) == "TV" {
		if err := editor.Omit(api.NameRoleEpisodeTitle); err != nil {
			return fmt.Errorf("omit LT episode title: %w", err)
		}
	}

	if err := editor.Omit(api.NameRoleDualAudio); err != nil {
		return fmt.Errorf("omit LT dual-audio marker: %w", err)
	}
	if err := editor.Omit(api.NameRoleDubbed); err != nil {
		return fmt.Errorf("omit LT dubbed marker: %w", err)
	}

	if err := applyTitleDefaults(editor, meta); err != nil {
		return err
	}

	if unit3d.IsDiscType(meta.DiscType) || trackers.IsFullDiscUpload(meta.DiscType, meta.Type) {
		return nil
	}

	label := spanishAudioMarker(meta)
	if label == "" {
		return nil
	}

	existing, ok := editor.Component(api.NameRoleLanguageMarker)
	if ok && existing.Present && strings.Contains(strings.ToUpper(existing.Value), label) {
		return nil
	}

	bracket := "[" + label + "]"
	if _, hasGroup := editor.Component(api.NameRoleGroup); hasGroup {
		if err := editor.InsertBefore(api.NameRoleLanguageMarker, bracket, api.NameRoleGroup); err != nil {
			return fmt.Errorf("insert LT language marker: %w", err)
		}
		return nil
	}
	if err := editor.Set(api.NameRoleLanguageMarker, bracket); err != nil {
		return fmt.Errorf("set LT language marker: %w", err)
	}
	return nil
}

func applyTitleDefaults(editor *trackers.NameEditor, meta api.UploadSubject) error {
	alternate, hasAlternate := editor.Component(api.NameRoleAlternateTitle)
	title, hasTitle := editor.Component(api.NameRoleTitle)

	// Preserve manual title choices; only apply provider/localized defaults to
	// automatic components.
	if hasTitle && !title.Manual && meta.ProviderMetadata.IsCurrentFor(meta.SourcePath, meta.Identity) && isSpanishOriginal(meta) {
		target := ""
		if hasAlternate && alternate.Present && !alternate.Manual {
			target = metautil.TrimAKAPrefix(alternate.Value)
		}
		if target == "" && meta.ProviderMetadata.TMDB != nil {
			target = strings.TrimSpace(meta.ProviderMetadata.TMDB.OriginalTitle)
		}
		if target != "" {
			if err := editor.Set(api.NameRoleTitle, target); err != nil {
				return fmt.Errorf("set LT Spanish title: %w", err)
			}
		}
	}

	if hasAlternate && alternate.Present && !alternate.Manual {
		if err := editor.Omit(api.NameRoleAlternateTitle); err != nil {
			return fmt.Errorf("omit LT alternate title: %w", err)
		}
	}
	return nil
}

func isSpanishOriginal(meta api.UploadSubject) bool {
	lang := trackers.PreferredOriginalLanguage(meta, "")
	if lang == "" && meta.ProviderMetadata.TMDB != nil {
		lang = meta.ProviderMetadata.TMDB.OriginalLanguage
	}
	if lang == "" && meta.ProviderMetadata.IMDB != nil {
		lang = meta.ProviderMetadata.IMDB.OriginalLanguage
	}
	return languageutil.SameLanguage(strings.TrimSpace(lang), "es")
}

// spanishAudioMarker returns "CAST" for Castilian-only Spanish audio, "SUBS"
// when no Spanish audio is detected, and "" when Latino or untitled/unclassified
// Spanish audio is present.
func spanishAudioMarker(meta api.UploadSubject) string {
	hasAudioTracks := false
	hasSpanishAudio := false
	hasLatino := false
	hasCastilian := false

	for _, track := range meta.LanguageFacts.Tracks {
		if track.Kind != api.MediaTrackAudio || track.Commentary {
			continue
		}
		hasAudioTracks = true

		titleLower := strings.ToLower(strings.TrimSpace(track.Title))
		isLatinoTitle := containsAny(titleLower, latinoKeywords)
		isCastilianTitle := containsAny(titleLower, castilianKeywords)

		trackHasSpanish := false
		candidates := collectTrackLanguages(track)
		for _, raw := range candidates {
			norm := strings.ToLower(strings.TrimSpace(raw))
			if norm == "" {
				continue
			}
			if languageutil.SameLanguage(norm, "es") || audioLatinoCheck[norm] || audioCastilianCheck[norm] {
				trackHasSpanish = true
			}
			if audioLatinoCheck[norm] {
				hasLatino = true
			}
			if audioCastilianCheck[norm] {
				hasCastilian = true
			}
		}

		if trackHasSpanish {
			hasSpanishAudio = true
			if isLatinoTitle {
				hasLatino = true
			}
			if isCastilianTitle {
				hasCastilian = true
			}
		}
	}

	if !hasAudioTracks {
		for _, lang := range meta.AudioLanguages {
			if languageutil.SameLanguage(strings.TrimSpace(lang), "es") {
				return ""
			}
		}
		return "SUBS"
	}

	if !hasSpanishAudio {
		return "SUBS"
	}
	if hasCastilian && !hasLatino {
		return "CAST"
	}
	return ""
}

func collectTrackLanguages(track api.MediaTrackFacts) []string {
	out := make([]string, 0, 1+len(track.Languages)+len(track.DetectedLanguages))
	if track.MediaInfoLanguageTag != "" {
		out = append(out, track.MediaInfoLanguageTag)
	}
	out = append(out, track.Languages...)
	out = append(out, track.DetectedLanguages...)
	return out
}

func containsAny(value string, keywords []string) bool {
	if value == "" {
		return false
	}
	for _, kw := range keywords {
		if strings.Contains(value, kw) {
			return true
		}
	}
	return false
}
