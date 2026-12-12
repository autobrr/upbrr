// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dp

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/languageutil"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func namePolicy() trackers.ReleaseNamePolicyBinding {
	return trackers.StructuredReleaseNamePolicy("unit3d/dp/v20", trackers.StructuredNamePolicy{
		Defaults: applyDPNameDefaults,
	})
}

func applyDPNameDefaults(editor *trackers.NameEditor, meta api.UploadSubject, _ config.TrackerConfig) error {
	if err := unit3d.ApplyDVDNameDefaults(editor, meta, false); err != nil {
		return fmt.Errorf("apply DP DVD naming: %w", err)
	}
	if err := applyDPDownscaleMarker(editor, meta); err != nil {
		return err
	}
	if err := applyDPSourceBlockOrder(editor, meta); err != nil {
		return err
	}
	if err := applyDPTVDBDisambiguation(editor, meta); err != nil {
		return err
	}
	if trackers.IsFullDiscUpload(meta.DiscType, meta.Type) {
		return applyDPLegacyAudioLabel(editor, meta)
	}
	subject := api.NewTrackerValidationSubject(meta, "DP")
	label, established, err := audioLabelForFacts(subject)
	if err != nil {
		manual, _ := editor.Component(api.NameRoleDualAudio)
		if !manual.Manual {
			return err
		}
	}
	if !established {
		var chosen bool
		label, chosen = manualAudioLabel(subject)
		if chosen {
			for _, role := range []api.ReleaseNameRole{api.NameRoleDualAudio, api.NameRoleDubbed} {
				component, _ := editor.Component(role)
				if !component.Manual {
					continue
				}
				present := label != "" && role == audioLabelRole(label)
				if component.Present != present || present && component.Value != label {
					return &trackers.NameRuleError{
						Rule:   manualLanguageMarkerKey,
						Role:   role,
						Reason: "The DP language-marker choice conflicts with a forced language component; clear it or choose the same marker",
					}
				}
			}
		}
	}

	for _, role := range []api.ReleaseNameRole{api.NameRoleDualAudio, api.NameRoleDubbed} {
		if err := editor.Omit(role); err != nil {
			return fmt.Errorf("omit DP audio-language marker: %w", err)
		}
	}
	if label != "" {
		role := audioLabelRole(label)
		component, _ := editor.Component(role)
		if !component.Manual {
			anchor := api.NameRoleAudio
			if audio, ok := editor.Component(anchor); !ok || !audio.Present {
				anchor = api.NameRoleGroup
			}
			if component, ok := editor.Component(anchor); !ok || !component.Present {
				return &trackers.NameRuleError{
					Rule:   "audio_language_anchor",
					Role:   role,
					Reason: "The DP language marker needs a present audio or release-group component; reprepare the structured name",
				}
			}
			if err := editor.InsertBefore(role, label, anchor); err != nil {
				return fmt.Errorf("set DP audio label: %w", err)
			}
		}
	}
	if err := trackers.ApplyDefaultAudioName(editor, meta); err != nil {
		return fmt.Errorf("apply DP default audio: %w", err)
	}

	return nil
}

func audioLabelRole(label string) api.ReleaseNameRole {
	if strings.HasSuffix(label, "Dubbed") {
		return api.NameRoleDubbed
	}
	return api.NameRoleDualAudio
}

// applyDPLegacyAudioLabel preserves full-disc behavior outside issue 606.
func applyDPLegacyAudioLabel(editor *trackers.NameEditor, meta api.UploadSubject) error {
	if unit3d.IsDiscType(meta.DiscType) {
		return nil
	}
	if label := audioLabel(meta.AudioLanguages); label != "" {
		if err := editor.Set(api.NameRoleDualAudio, label); err != nil {
			return fmt.Errorf("preserve DP audio label: %w", err)
		}
	}
	return nil
}

func applyDPTVDBDisambiguation(editor *trackers.NameEditor, meta api.UploadSubject) error {
	if unit3d.Category(meta) != "TV" {
		return nil
	}
	evidence, ok := trackers.CurrentTVDBNameDisambiguation(editor, meta)
	if !ok {
		return nil
	}
	manualYear := meta.EffectiveMetadata.YearProvenance.IsManual()
	if !manualYear {
		if !evidence.IncludeYear || evidence.SeriesYear <= 0 {
			if err := editor.Omit(api.NameRoleYear); err != nil {
				return fmt.Errorf("omit DP TVDB year: %w", err)
			}
		} else {
			if err := editor.Set(api.NameRoleYear, strconv.Itoa(evidence.SeriesYear)); err != nil {
				return fmt.Errorf("set DP TVDB year: %w", err)
			}
			if err := editor.Include(api.NameRoleYear); err != nil {
				return fmt.Errorf("include DP TVDB year: %w", err)
			}
		}
	}

	anchor := api.NameRoleAlternateTitle
	component, ok := editor.Component(anchor)
	if !ok || !component.Present {
		anchor = api.NameRoleTitle
	}
	if evidence.IncludeLocale && strings.TrimSpace(evidence.Locale) != "" {
		if err := editor.InsertAfter(api.NameRoleLocale, evidence.Locale, anchor); err != nil {
			return fmt.Errorf("insert DP TVDB locale: %w", err)
		}
		anchor = api.NameRoleLocale
	}
	if !manualYear && evidence.IncludeYear && evidence.SeriesYear > 0 {
		if err := editor.MoveAfter(api.NameRoleYear, anchor); err != nil {
			return fmt.Errorf("move DP TVDB year: %w", err)
		}
	}
	return nil
}

func audioLabel(values []string) string {
	unique := map[string]struct{}{}
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			unique[strings.ToUpper(value)] = struct{}{}
		}
	}
	switch len(unique) {
	case 0:
		return ""
	case 1:
		for value := range unique {
			return value
		}
		return ""
	case 2:
		return "Dual-Audio"
	default:
		return "MULTi"
	}
}

// audioLabelForFacts applies established DP rows. A false boolean identifies an
// uncovered complete composition needing manual choice, including explicit
// original/dub combinations, confirmed non-Nordic dub pairs and Nordic dubs with unknown
// title-language exclusions.
// Incomplete facts select no marker; ambiguous primary-track evidence returns a
// naming error. Unknown title language permits only established automatic markers.
func audioLabelForFacts(subject api.TrackerValidationSubject) (string, bool, error) {
	facts := subject.LanguageFacts
	languages := languageutil.LanguageMatchKeys(facts.ProgrammeLanguages)
	if trackers.ProgrammeLanguageStatus(subject) != api.MetadataEvidenceStatusComplete ||
		slices.ContainsFunc(facts.ProgrammeLanguages, func(value string) bool { return !languageutil.IsIdentifiedLanguage(value) }) ||
		len(languages) == 0 {
		return "", true, nil
	}
	original := facts.HasOriginalAudio()
	english := languageutil.ContainsLanguage(languages, "English")
	if len(languages) == 1 && original {
		return "", true, nil
	}
	if len(languages) >= 3 && original {
		return "MULTi", true, nil
	}
	if facts.HasEnglishDub() && original {
		return "Dual-Audio", true, nil
	}
	if len(languages) == 1 && facts.HasEnglishDub() {
		return "Dubbed", true, nil
	}
	originalKnown := facts.OriginalLanguagesKnown && len(facts.OriginalLanguages) > 0
	if len(languages) == 2 && english && (originalKnown || facts.HasEnglishDub() && !facts.HasUnresolvedProgrammeAudioOrigin()) {
		for _, language := range languages {
			if !languageutil.SameLanguage(language, "English") {
				if originalKnown && languageutil.ContainsLanguage(facts.OriginalLanguages, "English") &&
					languageutil.ContainsLanguage(facts.OriginalLanguages, language) {
					return "", false, nil
				}
				return languageutil.NormalizeLanguageDisplay(language) + " MULTi", true, nil
			}
		}
	}
	nordic := []string{"da", "fi", "is", "no", "nb", "nn", "sv"}
	nordicDub := len(languages) == 1 && !original && !english && languageutil.ContainsLanguage(nordic, languages[0]) &&
		slices.ContainsFunc(facts.Tracks, func(track api.MediaTrackFacts) bool {
			return facts.ProgrammeAudioOrigin(track) == api.TrackAudioDubbed && languageutil.ContainsLanguage(track.Languages, languages[0])
		})
	if !originalKnown {
		confirmedDubPair := len(languages) == 2 && !original && !facts.HasUnresolvedProgrammeAudioOrigin() &&
			!slices.ContainsFunc(languages, func(language string) bool { return languageutil.ContainsLanguage(nordic, language) })
		if nordicDub || confirmedDubPair || original && slices.ContainsFunc(facts.Tracks, func(track api.MediaTrackFacts) bool {
			return facts.ProgrammeAudioOrigin(track) == api.TrackAudioDubbed
		}) {
			return "", false, nil
		}
		return "", true, nil
	}
	if nordicDub && !languageutil.ContainsLanguage(facts.OriginalLanguages, "English") &&
		!slices.ContainsFunc(
			facts.OriginalLanguages,
			func(language string) bool { return languageutil.ContainsLanguage(nordic, language) },
		) {
		return languageutil.NormalizeLanguageDisplay(languages[0]) + " Dubbed", true, nil
	}
	if len(languages) != 2 {
		return "", false, nil
	}
	if !original &&
		languageutil.ContainsLanguage(nordic, languages[0]) && languageutil.ContainsLanguage(nordic, languages[1]) {
		if language := primaryProgrammeLanguage(facts); language != "" {
			return languageutil.NormalizeLanguageDisplay(language) + " MULTi", true, nil
		}
		return "", true, &trackers.NameRuleError{
			Rule:   "primary_audio_language",
			Role:   api.NameRoleDualAudio,
			Reason: "Unresolved DP language naming: one inspected primary programme audio track with a single established language is required",
		}
	}
	if !languageutil.ContainsLanguage(facts.OriginalLanguages, "English") {
		for index, language := range languages {
			other := languages[1-index]
			if original {
				if languageutil.ContainsLanguage(facts.OriginalLanguages, language) && !languageutil.ContainsLanguage(facts.OriginalLanguages, other) {
					return languageutil.NormalizeLanguageDisplay(other) + " MULTi", true, nil
				}
			} else if languageutil.ContainsLanguage(nordic, language) && !languageutil.ContainsLanguage(nordic, other) {
				return languageutil.NormalizeLanguageDisplay(other) + " MULTi", true, nil
			}
		}
	}
	return "", false, nil
}

// primaryProgrammeLanguage uses inspected track identity, never aggregate order
// or the default flag. Duplicate identities and conflicting languages are unresolved.
func primaryProgrammeLanguage(facts api.LanguageFacts) string {
	if facts.PrimaryAudioTrackID == "" {
		return ""
	}
	language := ""
	matches := 0
	for _, track := range facts.Tracks {
		if track.ID != facts.PrimaryAudioTrackID {
			continue
		}
		matches++
		if track.Kind == api.MediaTrackAudio && (track.Role == api.AudioRoleProgramme || track.Role == api.AudioRoleAlternateMix) &&
			len(track.Languages) == 1 && languageutil.ContainsLanguage(facts.ProgrammeLanguages, track.Languages[0]) {
			language = track.Languages[0]
		}
	}
	if matches != 1 {
		return ""
	}
	return language
}

// applyDPDownscaleMarker projects retained source evidence without changing the
// canonical document or inferring a source resolution from the delivered video.
func applyDPDownscaleMarker(editor *trackers.NameEditor, meta api.UploadSubject) error {
	marker, ok := editor.Component(api.NameRoleDownscale)
	if !ok || marker.Manual {
		return nil
	}
	if err := editor.Omit(api.NameRoleDownscale); err != nil {
		return fmt.Errorf("omit DP downscale marker: %w", err)
	}
	web := strings.EqualFold(meta.Source, "Web") || strings.EqualFold(meta.Type, "WEBRIP") || strings.EqualFold(meta.Type, "WEBDL")
	television := strings.EqualFold(meta.Type, "HDTV") || strings.EqualFold(meta.Source, "HDTV") ||
		strings.EqualFold(meta.Source, "UHDTV") || strings.EqualFold(meta.Source, "SDTV")
	if trackers.IsFullDiscUpload(meta.DiscType, meta.Type) || strings.EqualFold(meta.Source, "BluRay") ||
		strings.EqualFold(meta.Source, "UHD BluRay") || (!web && !television) || marker.AvailableValue != "DS4K" {
		return nil
	}
	if err := editor.Include(api.NameRoleDownscale); err != nil {
		return fmt.Errorf("include DP downscale marker: %w", err)
	}
	if err := editor.MoveAfter(api.NameRoleDownscale, api.NameRoleResolution); err != nil {
		return fmt.Errorf("position DP downscale marker: %w", err)
	}
	return nil
}

// applyDPSourceBlockOrder formats retained components without inventing missing
// anchors or overriding manual components. Cuts and presentation facts stay separate.
func applyDPSourceBlockOrder(editor *trackers.NameEditor, meta api.UploadSubject) error {
	if err := editor.Include(api.NameRoleThreeD); err != nil {
		return fmt.Errorf("include DP 3D component: %w", err)
	}
	var anchor api.ReleaseNameRole
	for _, role := range editor.PresentRoles() {
		if role == api.NameRoleUHD || role == api.NameRoleSource || role == api.NameRoleService ||
			role == api.NameRoleVideoFormat || role == api.NameRoleDVDSystem {
			anchor = role
			break
		}
	}
	if anchor == "" {
		return nil
	}
	roles := []api.ReleaseNameRole{api.NameRoleResolution, api.NameRoleDownscale, api.NameRoleEdition, api.NameRoleEditionDisplay}
	if trackers.IsFullDiscUpload(meta.DiscType, meta.Type) || strings.EqualFold(meta.Type, "REMUX") {
		if err := editor.Include(api.NameRoleRegion); err != nil {
			return fmt.Errorf("include DP disc region: %w", err)
		}
		roles = append(roles, api.NameRoleRegion)
	}
	roles = append(roles, api.NameRoleThreeD)
	for _, role := range slices.Backward(roles) {
		component, exists := editor.Component(role)
		if !exists || !component.Present || component.Manual {
			continue
		}
		if err := editor.MoveBefore(role, anchor); err != nil {
			return fmt.Errorf("order DP source block: %w", err)
		}
		anchor = role
	}
	return nil
}
