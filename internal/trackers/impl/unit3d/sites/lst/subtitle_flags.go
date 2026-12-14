// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

var forcedSubtitleTitle = regexp.MustCompile(`(?i)\bforced\b|signs\s*(?:and|&)\s*songs`)

func subtitleFlagFailures(subject api.TrackerValidationSubject, resource string) []api.RuleFailure {
	facts := subject.LanguageFacts
	foreign := trackers.ForeignLanguageContent(facts)
	englishDub := facts.HasEnglishDub()
	// A tag or aggregate correction alone cannot establish an English dub.
	noEnglishDub := facts.ProgrammeStatus == api.MetadataEvidenceStatusComplete && !englishDub &&
		(!languageutil.ContainsLanguage(facts.ProgrammeLanguages, "English") || !facts.HasUnresolvedProgrammeAudioOrigin())
	needsEnglish := foreign && noEnglishDub
	noException := englishDub || facts.OriginalLanguagesKnown && !foreign
	promoted := promotedRules(subject)
	skipOtherDefaults := !promoted && subject.Anime && foreign && englishDub && facts.HasOriginalAudio()
	var failures []api.RuleFailure
	add := func(rule, reason string, status api.MetadataEvidenceStatus, disposition api.RuleDisposition) {
		if status == api.MetadataEvidenceStatusComplete && promoted {
			disposition = api.RuleDispositionStrict
		}
		failure := trackers.NewEvidenceRuleFailure(rule, "resource "+resource+": "+reason, disposition, status)
		if disposition != api.RuleDispositionAdvisory {
			bindPresentationWarning(&failure, subject, resource)
		}
		failures = append(failures, failure)
	}

	eligible, eligibleDefault := false, false
	defaults := 0
	unknownRequired := facts.SubtitleStatus != api.MetadataEvidenceStatusComplete
	unknownOther := false
	for _, track := range facts.Tracks {
		if track.Kind != api.MediaTrackSubtitle {
			continue
		}
		var language, coverage string
		if len(track.Languages) == 1 {
			language, coverage = languageutil.SubtitleLanguageParts(track.Languages[0])
		}
		knownLanguage := facts.SubtitleStatus != api.MetadataEvidenceStatusContradictory && languageutil.IsIdentifiedLanguage(language)
		english := knownLanguage && languageutil.SameLanguage(language, "English")
		forcedCoverage := strings.EqualFold(coverage, "Forced")
		forcedLabel := forcedCoverage || forcedSubtitleTitle.MatchString(track.Title)
		canBeEnglish := !knownLanguage || english
		fullEnglish := english && track.ForcedKnown && !track.Forced && !forcedLabel &&
			(track.Role == "" || track.Role == api.AudioRoleProgramme)
		markedDefault := track.DefaultKnown && track.Default
		if markedDefault {
			defaults++
		}
		if fullEnglish {
			eligible = true
			eligibleDefault = eligibleDefault || markedDefault
			unknownRequired = unknownRequired || !track.DefaultKnown
		} else if !track.Forced && canBeEnglish && (!track.DefaultKnown || markedDefault) {
			unknownRequired = true
		}

		switch {
		case track.Forced:
			if markedDefault {
				add(
					"language_forced_subtitle_default",
					"forced subtitle "+track.ID+" must have Default set to No",
					api.MetadataEvidenceStatusComplete,
					api.RuleDispositionAdvisory,
				)
			} else if !track.DefaultKnown {
				add(
					"language_forced_subtitle_default",
					"verify that forced subtitle "+track.ID+" has Default set to No",
					api.MetadataEvidenceStatusPartial,
					api.RuleDispositionAdvisory,
				)
			}
			if knownLanguage && !english && facts.OriginalLanguagesKnown &&
				!languageutil.ContainsLanguage(facts.OriginalLanguages, language) {
				add(
					"language_forced_subtitle_language",
					"forced subtitle "+track.ID+" is tagged outside the original languages and English",
					api.MetadataEvidenceStatusComplete,
					api.RuleDispositionAdvisory,
				)
			} else if !knownLanguage || !english && !facts.OriginalLanguagesKnown {
				add(
					"language_forced_subtitle_language",
					"verify the language of forced subtitle "+track.ID,
					api.MetadataEvidenceStatusPartial,
					api.RuleDispositionAdvisory,
				)
			}
		case promoted && forcedCoverage && track.LanguageProvenance.IsManual() && track.ForcedKnown:
			add(
				"language_forced_subtitle_flag",
				"set Forced to Yes and Default to No on forced-only subtitle "+track.ID,
				api.MetadataEvidenceStatusComplete,
				api.RuleDispositionAdvisory,
			)
		case forcedLabel:
			add(
				"language_forced_subtitle_flag",
				"verify whether subtitle "+track.ID+" is forced and set Forced to Yes and Default to No if so",
				api.MetadataEvidenceStatusPartial,
				api.RuleDispositionAdvisory,
			)
		}
		if !skipOtherDefaults && !track.Forced {
			if markedDefault && (noException || !canBeEnglish) {
				add("language_other_subtitle_default", "clear Default on subtitle "+track.ID, api.MetadataEvidenceStatusComplete, api.RuleDispositionAdvisory)
			} else if !track.DefaultKnown || markedDefault && (!needsEnglish || !fullEnglish) {
				unknownOther = true
			}
		}
	}
	if !noException && defaults > 1 {
		add(
			"language_other_subtitle_default",
			fmt.Sprintf("%d subtitles are marked default; only the required full English track may be default", defaults),
			api.MetadataEvidenceStatusComplete,
			api.RuleDispositionAdvisory,
		)
	} else if unknownOther {
		add(
			"language_other_subtitle_default",
			"verify that all other subtitles have Default set to No",
			api.MetadataEvidenceStatusPartial,
			api.RuleDispositionAdvisory,
		)
	}
	if foreign && !englishDub && !eligibleDefault {
		switch {
		case needsEnglish && eligible && !unknownRequired:
			add(
				"language_subtitle_default",
				"set one full English subtitle as default (regular or SDH)",
				api.MetadataEvidenceStatusComplete,
				api.RuleDispositionWaivable,
			)
		case eligible || languageutil.ContainsLanguage(facts.SubtitleLanguages, "English"):
			add(
				"language_subtitle_default",
				"verify whether a full embedded English subtitle must be set as default; regular or SDH is acceptable",
				api.MetadataEvidenceStatusPartial,
				api.RuleDispositionAdvisory,
			)
		}
	}
	return failures
}
