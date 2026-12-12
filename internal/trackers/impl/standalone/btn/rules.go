// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later
package btn

import (
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func languageValidationPolicy() trackers.ValidationPolicyBinding {
	return trackers.WithLanguageAssessment(validationPolicy(), languageAssessment)
}
func languageAssessment(subject api.TrackerValidationSubject) []api.RuleFailure {
	if trackers.IsFullDiscUpload(subject.DiscType, subject.Type) {
		return nil
	}
	facts := subject.LanguageFacts
	englishOriginal, originalShowKnown := englishOriginalShow(subject)
	programmeStatus := trackers.ProgrammeLanguageStatus(subject)
	remux := strings.EqualFold(subject.Type, "REMUX")
	policy := trackers.LanguagePolicy{}
	if remux {
		policy.OriginalAudio = trackers.LanguageProhibited
	}
	failures := trackers.EvaluateLanguagePolicy(subject, policy)
	if !remux && (originalShowKnown || facts.OriginalLanguagesKnown) &&
		(englishOriginal || (!subject.Anime && !facts.HasOriginalAudio())) {
		failures = append(failures, trackers.ProgrammeAudioOriginFailures(subject)...)
	}
	add := func(key, reason string, outcome trackers.LanguageOutcome) {
		failure := trackers.LanguageRuleFailure(subject, key, reason, outcome)
		failure.QuestionnaireInput = key == "primary_country"
		failures = append(failures, failure)
	}
	if programmeStatus != api.MetadataEvidenceStatusComplete {
		if !remux {
			add("evidence", "programme language, track role or inspected coverage is required to derive the Foreign flag", trackers.LanguageUnresolved)
		}
	} else if language := btnPrimaryProgrammeLanguage(subject); language == "" {
		add("primary_evidence", "one identified primary programme language is required for the Foreign flag", trackers.LanguageUnresolved)
	} else if !isBTNEnglishLanguage(language) && btnPrimaryCountryID(subject) == "" {
		add("primary_country", "select the BTN country matching the primary "+language+" programme audio", trackers.LanguageUnresolved)
	}
	english := languageutil.ContainsLanguage(facts.ProgrammeLanguages, "English")
	if programmeStatus != api.MetadataEvidenceStatusContradictory {
		for _, track := range facts.Tracks {
			if facts.ProgrammeAudioOrigin(track) != api.TrackAudioDubbed {
				continue
			}
			if !originalShowKnown {
				add(
					"staff_dub_evidence",
					"a confirmed dub needs established original-soundtrack language to assess staff approval for an English-original show; correct Original language only from verified source knowledge",
					trackers.LanguageUnresolved,
				)
				break
			}
			for _, language := range track.Languages {
				if !languageutil.IsIdentifiedLanguage(language) {
					continue
				}
				if englishOriginal {
					add("staff_dub", "dubs of English-original shows require staff approval", trackers.LanguageStaffException)
				} else if !languageutil.SameLanguage(language, "English") {
					add("optional_dub", "other non-English dubs should be omitted", trackers.LanguageAdvisory)
				}
			}
		}
	}
	if subject.Anime && !english &&
		(!languageutil.ContainsLanguage(facts.ProgrammeLanguages, "Japanese") || !languageutil.ContainsLanguage(facts.SubtitleLanguages, "English")) {
		outcome := trackers.LanguageProhibited
		if programmeStatus != api.MetadataEvidenceStatusComplete || facts.SubtitleStatus != api.MetadataEvidenceStatusComplete {
			outcome = trackers.LanguageUnresolved
		}
		add("anime_audio", "anime requires Japanese audio with English subtitles or English programme audio", outcome)
	}
	if !subject.Anime && !remux && facts.OriginalLanguagesKnown &&
		programmeStatus == api.MetadataEvidenceStatusComplete && !languageutil.ContainsLanguage(facts.OriginalLanguages, "English") && !facts.HasUnresolvedProgrammeAudioOrigin() && !facts.HasOriginalAudio() {
		add("original_pack", "a foreign non-anime release lacking original audio can be replaced by an original-audio pack", trackers.LanguageTrumpable)
	}
	return append(failures, sourceLanguageFailures(subject)...)
}

// englishOriginalShow applies verified title corrections before soundtrack evidence.
// Confirmed original-source language outranks Auto title-language matches;
// multilingual originals do not select a primary language or rewrite inspected tracks.
func englishOriginalShow(subject api.TrackerValidationSubject) (english, known bool) {
	facts := subject.LanguageFacts
	if subject.EffectiveMetadata.OriginalLanguageProvenance.IsManual() &&
		facts.OriginalLanguagesKnown && languageutil.LanguageIdentityCount(facts.OriginalLanguages) == 1 {
		return languageutil.ContainsLanguage(facts.OriginalLanguages, "English"), true
	}
	confirmedOriginal := slices.ContainsFunc(facts.Tracks, func(track api.MediaTrackFacts) bool {
		if track.AudioOrigin != api.TrackAudioOriginal || facts.ProgrammeAudioOrigin(track) != api.TrackAudioOriginal || len(track.Languages) == 0 {
			return false
		}
		return !slices.ContainsFunc(track.Languages, func(language string) bool { return !languageutil.IsIdentifiedLanguage(language) })
	})
	originalObserved := false
	nonEnglishOriginal := false
	for _, track := range facts.Tracks {
		if facts.ProgrammeAudioOrigin(track) != api.TrackAudioOriginal || (confirmedOriginal && track.AudioOrigin != api.TrackAudioOriginal) {
			continue
		}
		originalObserved = true
		if facts.HasOriginalAudio() && len(track.Languages) > 0 &&
			!slices.ContainsFunc(track.Languages, func(language string) bool { return !languageutil.SameLanguage(language, "English") }) {
			return true, true
		}
		if len(track.Languages) > 0 &&
			!slices.ContainsFunc(track.Languages, func(language string) bool { return !languageutil.IsIdentifiedLanguage(language) }) &&
			!languageutil.ContainsLanguage(track.Languages, "English") {
			nonEnglishOriginal = true
		}
	}
	if nonEnglishOriginal {
		return false, true
	}
	if (!originalObserved || facts.OriginalLanguageDefinitive) && facts.OriginalLanguagesKnown &&
		languageutil.LanguageIdentityCount(facts.OriginalLanguages) == 1 {
		return languageutil.ContainsLanguage(facts.OriginalLanguages, "English"), true
	}
	return false, false
}

// sourceLanguageFailures reports source comparisons as partial-evidence guidance,
// independent of saved answers. These findings do not establish replacement eligibility.
func sourceLanguageFailures(subject api.TrackerValidationSubject) []api.RuleFailure {
	var failures []api.RuleFailure
	add := func(key, reason string) {
		failure := trackers.LanguageRuleFailure(subject, key, reason, trackers.LanguageAdvisory)
		failure.EvidenceStatus = api.MetadataEvidenceStatusPartial
		failures = append(failures, failure)
	}
	if !sourceKindKnown(subject) {
		add("source_kind", "source-disc extras and Blu-ray/broadcast soundtrack applicability are unknown; check the release source")
	}
	remux := strings.EqualFold(subject.Type, "REMUX")
	if remux {
		add("source_audio", "remuxes must retain the best available original-language audio; track metadata does not establish best-source retention")
	}
	if discSourceVideo(subject) {
		add(
			"source_extras",
			"available source-disc commentary, isolated scores and chapters must be included; source availability and retention are not established",
		)
	}
	if bluRaySourceVideo(subject) {
		add(
			"broadcast_soundtrack",
			"compare the Blu-ray and original broadcast soundtracks; both should be retained when different, and track metadata does not establish that comparison",
		)
	}
	if needsRetailEnglishDubReview(subject) {
		add("retail_english_dub", "foreign animation should include an English dub when available from retail sources; retail availability is not established")
	}
	if remux && foreignOriginal(subject.LanguageFacts) {
		add(
			"retail_english_subtitles",
			"retail English subtitles can improve a foreign remux; track metadata does not establish retail availability or provenance",
		)
	}
	return failures
}

func bluRaySourceVideo(subject api.TrackerValidationSubject) bool {
	source := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(subject.Source), "-", ""))
	switch source {
	case "BLURAY", "BLU RAY", "BLURAY 3D", "BD", "BDMV", "BDRIP", "BRRIP":
		return true
	default:
		discType := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.ToUpper(strings.TrimSpace(subject.DiscType)))
		return discType == "BDMV" || discType == "BLURAY"
	}
}

func discSourceVideo(subject api.TrackerValidationSubject) bool {
	return discSourceKindKnown(subject) || strings.EqualFold(subject.Type, "REMUX") || strings.EqualFold(subject.Type, "DVDRIP")
}

func discSourceKindKnown(subject api.TrackerValidationSubject) bool {
	if bluRaySourceVideo(subject) || trackers.IsDiscType(subject.DiscType) {
		return true
	}
	switch strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(subject.Source), "-", "")) {
	case "DVD", "PAL DVD", "NTSC DVD", "HDDVD", "HD DVD", "DVD5", "DVD9":
		return true
	default:
		return false
	}
}

// sourceKindKnown distinguishes unknown provenance from known non-disc video.
// A remux without its disc kind retains a warning about soundtrack applicability.
func sourceKindKnown(subject api.TrackerValidationSubject) bool {
	if discSourceKindKnown(subject) {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(subject.Source)) {
	case "WEB", "WEB-DL", "WEBDL", "WEBRIP", "HDTV", "UHDTV", "PDTV", "DSR", "TVRIP", "VHSRIP":
		return true
	case "":
		return strings.EqualFold(subject.Type, "WEBDL") || strings.EqualFold(subject.Type, "WEBRIP") ||
			strings.EqualFold(subject.Type, "HDTV") || strings.EqualFold(subject.Type, "DVDRIP")
	default:
		return false
	}
}

func foreignOriginal(facts api.LanguageFacts) bool {
	return trackers.ForeignLanguageContent(facts)
}

func needsRetailEnglishDubReview(subject api.TrackerValidationSubject) bool {
	animated := subject.Anime || slices.ContainsFunc(subject.EffectiveMetadata.Genres, func(genre string) bool { return strings.EqualFold(genre, "Animation") })
	return animated && foreignOriginal(subject.LanguageFacts) && trackers.ProgrammeLanguageStatus(subject) == api.MetadataEvidenceStatusComplete &&
		!languageutil.ContainsLanguage(subject.LanguageFacts.ProgrammeLanguages, "English")
}
