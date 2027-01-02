// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

var (
	latStandalonePattern = regexp.MustCompile(`(?i)\blat\b`)
	latinoKeywords       = []string{
		"latino",
		"es-419",
		"latin america",
		"latinoamerica",
		"latinoamérica",
		"mexicano",
		"argentino",
		"chileno",
		"colombiano",
		"peruano",
		"venezolano",
	}
	castilianKeywords = []string{
		"castellano",
		"castilian",
		"es-es",
		"español de españa",
		"espanol de espana",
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
	if group, hasGroup := editor.Component(api.NameRoleGroup); hasGroup && group.Present {
		if err := editor.InsertBefore(api.NameRoleLanguageMarker, bracket, api.NameRoleGroup); err != nil {
			return fmt.Errorf("insert LT language marker before group: %w", err)
		}
		return nil
	}
	roles := editor.PresentRoles()
	if len(roles) > 0 {
		if err := editor.InsertAfter(api.NameRoleLanguageMarker, bracket, roles[len(roles)-1]); err != nil {
			return fmt.Errorf("insert LT language marker: %w", err)
		}
	}
	return nil
}

func applyTitleDefaults(editor *trackers.NameEditor, meta api.UploadSubject) error {
	alternate, hasAlternate := editor.Component(api.NameRoleAlternateTitle)
	title, hasTitle := editor.Component(api.NameRoleTitle)

	// Preserve manual title choices; only apply provider/localized defaults to
	// automatic components.
	if hasTitle && !title.Manual && isSpanishOriginal(meta) {
		target := ""
		if meta.EffectiveMetadata.OriginalTitleProvenance.IsManual() {
			target = strings.TrimSpace(trackers.PreferredOriginalTitle(meta, ""))
		} else if hasAlternate && alternate.Present && !alternate.Manual {
			target = metautil.TrimAKAPrefix(alternate.Value)
		}
		if target == "" && !meta.EffectiveMetadata.OriginalTitleProvenance.IsManual() &&
			meta.ProviderMetadata.IsCurrentFor(meta.SourcePath, meta.Identity) &&
			meta.ProviderMetadata.TMDB != nil {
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

func resolveOriginalLanguage(meta api.UploadSubject) string {
	if meta.EffectiveMetadata.OriginalLanguageProvenance.IsManual() {
		return strings.TrimSpace(trackers.PreferredOriginalLanguage(meta, ""))
	}
	if !meta.ProviderMetadata.IsCurrentFor(meta.SourcePath, meta.Identity) {
		return ""
	}
	switch {
	case meta.ProviderMetadata.TMDB != nil && strings.TrimSpace(meta.ProviderMetadata.TMDB.OriginalLanguage) != "":
		return strings.TrimSpace(meta.ProviderMetadata.TMDB.OriginalLanguage)
	case meta.ProviderMetadata.IMDB != nil && strings.TrimSpace(meta.ProviderMetadata.IMDB.OriginalLanguage) != "":
		return strings.TrimSpace(meta.ProviderMetadata.IMDB.OriginalLanguage)
	default:
		return ""
	}
}

func isSpanishOriginal(meta api.UploadSubject) bool {
	return languageutil.SameLanguage(resolveOriginalLanguage(meta), "es")
}

// spanishAudioMarker returns "CAST" for Castilian-only Spanish audio, "SUBS"
// when audio is absent or all non-commentary audio languages are known to be
// non-Spanish, and "" for Spanish-original releases, Latino or unclassified
// Spanish audio, or unknown audio languages.
func spanishAudioMarker(meta api.UploadSubject) string {
	if isSpanishOriginal(meta) {
		return ""
	}
	if meta.LanguageFacts.AudioAbsent {
		return "SUBS"
	}

	hasAudioTracks := false
	allAudioLanguagesKnown := true
	hasSpanishAudio := false
	hasLatino := false
	hasCastilian := false

	for _, track := range meta.LanguageFacts.Tracks {
		if track.Kind != api.MediaTrackAudio || track.Commentary {
			continue
		}
		hasAudioTracks = true

		titleLower := strings.ToLower(strings.TrimSpace(track.Title))
		isLatinoTitle := latStandalonePattern.MatchString(titleLower) || containsAny(titleLower, latinoKeywords)
		isCastilianTitle := containsAny(titleLower, castilianKeywords)

		trackKnown := false
		trackHasSpanish := false
		for _, raw := range collectTrackLanguages(track) {
			known, spanish, castilian, latino := classifyLanguageCandidate(raw)
			if known {
				trackKnown = true
			}
			if spanish {
				trackHasSpanish = true
			}
			if castilian {
				hasCastilian = true
			}
			if latino {
				hasLatino = true
			}
		}

		if !trackKnown {
			allAudioLanguagesKnown = false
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

	if hasAudioTracks {
		if hasSpanishAudio {
			if hasCastilian && !hasLatino {
				return "CAST"
			}
			return ""
		}
		if allAudioLanguagesKnown {
			return "SUBS"
		}
		return ""
	}

	if len(meta.AudioLanguages) == 0 {
		return ""
	}
	anyKnown := false
	allKnown := true
	for _, raw := range meta.AudioLanguages {
		known, spanish, castilian, latino := classifyLanguageCandidate(raw)
		if known {
			anyKnown = true
		} else {
			allKnown = false
		}
		if spanish {
			hasSpanishAudio = true
		}
		if castilian {
			hasCastilian = true
		}
		if latino {
			hasLatino = true
		}
	}
	if hasSpanishAudio {
		if hasCastilian && !hasLatino {
			return "CAST"
		}
		return ""
	}
	if anyKnown && allKnown {
		return "SUBS"
	}
	return ""
}

func classifyLanguageCandidate(raw string) (known, spanish, castilian, latino bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false, false, false, false
	}
	tag, ok := unit3d.ParseLanguageTag(trimmed)
	if !ok {
		return false, false, false, false
	}
	base, _, region := tag.Raw()
	switch base.String() {
	case "", "und", "mul":
		return false, false, false, false
	case "zxx":
		return true, false, false, false
	case "es":
		switch region.String() {
		case "ES":
			return true, true, true, false
		case "", "ZZ":
			if strings.EqualFold(trimmed, "castilian") {
				return true, true, true, false
			}
			return true, true, false, false
		default:
			return true, true, false, true
		}
	default:
		return true, false, false, false
	}
}

func collectTrackLanguages(track api.MediaTrackFacts) []string {
	if track.LanguageProvenance.IsManual() {
		return track.Languages
	}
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
