// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ptp

import (
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

// languageFailures assesses language findings from finalized evidence.
// Legacy payload choices never authorize a language-rule waiver.
func languageFailures(subject api.TrackerValidationSubject) []api.RuleFailure {
	if trackers.IsFullDiscUpload(subject.DiscType, subject.Type) {
		return nil
	}
	facts := subject.LanguageFacts
	programmeStatus := trackers.ProgrammeLanguageStatus(subject)
	audioStatus := trackers.ProgrammeAudioStatus(subject)
	if ptpNoProgrammeDialogue(facts, programmeStatus) {
		return ptpRemuxLanguageFailures(subject)
	}
	var failures []api.RuleFailure
	add := func(key, reason string, outcome trackers.LanguageOutcome) {
		failures = append(failures, trackers.LanguageRuleFailure(subject, key, reason, outcome))
	}
	needsDubEvidence := slices.ContainsFunc(facts.Tracks, func(track api.MediaTrackFacts) bool {
		return facts.ProgrammeAudioOrigin(track) == api.TrackAudioDubbed &&
			(len(track.Languages) == 0 || slices.ContainsFunc(track.Languages, func(language string) bool {
				return !languageutil.SameLanguage(language, "English") && !languageutil.SameLanguage(language, "ZXX")
			}))
	})
	switch {
	case !facts.OriginalLanguagesKnown && needsDubEvidence &&
		(programmeStatus != api.MetadataEvidenceStatusComplete || facts.HasUnresolvedProgrammeAudioOrigin()) &&
		(programmeStatus == api.MetadataEvidenceStatusContradictory || !facts.HasOriginalAudio() && !languageutil.ContainsLanguage(facts.ProgrammeLanguages, "English")):
		failures = append(failures, trackers.DubLanguageEvidenceFailure(
			subject,
			"confirmed dubbing needs usable programme-language and inspected-coverage evidence to assess the non-English-dub rule; identify its language and correct or reset cleared or contradictory Audio languages",
		))
	case facts.OriginalLanguagesKnown && audioStatus != api.MetadataEvidenceStatusComplete:
		failures = append(failures, trackers.ProgrammeAudioEvidenceFailure(subject, "original/programme language and track-role evidence is unresolved"))
	case facts.OriginalLanguagesKnown && !facts.HasOriginalAudio() && !languageutil.ContainsLanguage(facts.ProgrammeLanguages, "English") && facts.HasUnresolvedProgrammeAudioOrigin():
		failures = append(failures, trackers.ProgrammeAudioOriginFailures(subject)...)
	case programmeStatus == api.MetadataEvidenceStatusComplete && len(facts.ProgrammeLanguages) > 0 &&
		!facts.HasUnresolvedProgrammeAudioOrigin() && !facts.HasOriginalAudio() && !languageutil.ContainsLanguage(facts.ProgrammeLanguages, "English"):
		add("non_english_dub", "Non-English Language Dub; a replacement must resolve this defect", trackers.LanguageTrumpable)
	}
	failures = append(failures, ptpRemuxLanguageFailures(subject)...)
	if audioStatus == api.MetadataEvidenceStatusComplete && ptpNeedsTrackPurposeReview(facts) {
		failure := trackers.LanguageRuleFailure(
			subject,
			"redundant_audio",
			"additional programme tracks should preserve distinct necessary mixes/content; track counts and codecs cannot establish redundant mixes or superfluous dubs. Programme tracks: "+ptpProgrammeTrackDetails(
				facts,
			),
			trackers.LanguageAdvisory,
		)
		failure.EvidenceStatus = api.MetadataEvidenceStatusPartial
		failures = append(failures, failure)
	}
	primary := ptpPrimaryProgrammeLanguage(facts, programmeStatus)
	if primary == "" && programmeStatus == api.MetadataEvidenceStatusComplete && !languageutil.ContainsLanguage(facts.SubtitleLanguages, "English") {
		failure := trackers.LanguageRuleFailure(
			subject,
			"primary_evidence",
			"primary programme language is unresolved; check English-subtitle guidance where applicable",
			trackers.LanguageAdvisory,
		)
		failure.EvidenceStatus = api.MetadataEvidenceStatusPartial
		failures = append(failures, failure)
	}
	if primary != "" && !languageutil.SameLanguage(primary, "English") && !languageutil.SameLanguage(primary, "ZXX") &&
		!languageutil.ContainsLanguage(facts.SubtitleLanguages, "English") {
		failure := trackers.LanguageRuleFailure(
			subject,
			"english_subtitles",
			"English subtitles should be available locally or in PTP's subtitle manager; manager availability cannot be established from the upload alone",
			trackers.LanguageAdvisory,
		)
		failure.EvidenceStatus = api.MetadataEvidenceStatusPartial
		failures = append(failures, failure)
	}
	return failures
}

// ptpRemuxLanguageFailures checks measured remux default and programme boundaries
// independently of source-comparison guidance about additional programme audio.
func ptpRemuxLanguageFailures(subject api.TrackerValidationSubject) []api.RuleFailure {
	if !strings.EqualFold(strings.TrimSpace(subject.Type), "REMUX") {
		return nil
	}
	facts := subject.LanguageFacts
	if facts.AudioAbsent {
		return nil
	}
	var failures []api.RuleFailure
	add := func(key, reason string, outcome trackers.LanguageOutcome) {
		failures = append(failures, trackers.LanguageRuleFailure(subject, key, reason, outcome))
	}
	audioStatus := trackers.ProgrammeAudioStatus(subject)
	primary, primaryKnown := ptpPrimaryProgrammeTrack(facts, audioStatus)
	switch {
	case !facts.TrackCoverageComplete || !primaryKnown:
		add(
			"remux_main_default",
			"the inspected main programme track and complete remux track manifest must be established before the main audio default flag can be assessed",
			trackers.LanguageUnresolved,
		)
	case !primary.DefaultKnown:
		add(
			"remux_main_default",
			"default main audio is not established for track "+primary.ID+"; inspect its default flag",
			trackers.LanguageUnresolved,
		)
	case !primary.Default:
		add(
			"remux_main_default",
			"the main programme audio is explicitly not flagged default; a compliant replacement must correct its default flag",
			trackers.LanguageTrumpable,
		)
	}
	if subject.Anime && !ptpNoProgrammeDialogue(facts, trackers.ProgrammeLanguageStatus(subject)) &&
		facts.TrackCoverageComplete && audioStatus == api.MetadataEvidenceStatusComplete {
		if reason, outcome := ptpAnimeRemuxProgrammeIssue(facts); reason != "" {
			if outcome == trackers.LanguageUnresolved {
				failure := trackers.LanguageRuleFailure(subject, "evidence", reason+". Programme tracks: "+ptpProgrammeTrackDetails(facts), outcome)
				failure.Rule = "language_anime_remux_programme"
				failures = append(failures, failure)
			} else {
				add("anime_remux_programme", reason+". Programme tracks: "+ptpProgrammeTrackDetails(facts), outcome)
			}
		}
	}
	return failures
}

func ptpAnimeRemuxProgrammeIssue(facts api.LanguageFacts) (string, trackers.LanguageOutcome) {
	seen := map[string]bool{}
	excess := false
	for _, track := range facts.Tracks {
		if track.Kind != api.MediaTrackAudio || (track.Role != api.AudioRoleProgramme && track.Role != api.AudioRoleAlternateMix) {
			continue
		}
		if len(track.Languages) != 1 || !languageutil.IsIdentifiedLanguage(track.Languages[0]) {
			return "anime remux programme-track languages do not establish the one-Japanese/one-English track count", trackers.LanguageUnresolved
		}
		language := languageutil.NormalizeLanguageCode(track.Languages[0])
		if (language != "ja" && language != "en") || seen[language] {
			excess = true
		}
		seen[language] = true
	}
	if excess {
		return "anime remuxes permit at most one Japanese and one English programme track, excluding commentary; a compliant replacement must correct the excess programme tracks", trackers.LanguageTrumpable
	}
	return "", ""
}

func ptpPrimaryProgrammeTrack(facts api.LanguageFacts, status api.MetadataEvidenceStatus) (api.MediaTrackFacts, bool) {
	if status != api.MetadataEvidenceStatusComplete || facts.PrimaryAudioTrackID == "" {
		return api.MediaTrackFacts{}, false
	}
	var primary api.MediaTrackFacts
	count := 0
	for _, track := range facts.Tracks {
		if track.ID == facts.PrimaryAudioTrackID && track.Kind == api.MediaTrackAudio &&
			(track.Role == api.AudioRoleProgramme || track.Role == api.AudioRoleAlternateMix) {
			primary = track
			count++
		}
	}
	return primary, count == 1
}

func ptpProgrammeTrackDetails(facts api.LanguageFacts) string {
	var details []string
	for _, track := range facts.Tracks {
		if track.Kind == api.MediaTrackAudio && (track.Role == api.AudioRoleProgramme || track.Role == api.AudioRoleAlternateMix) {
			details = append(details, strings.TrimSpace(track.ID+" "+track.Title)+" ["+strings.Join(track.Languages, ", ")+"]")
		}
	}
	return strings.Join(details, "; ")
}

func ptpNoProgrammeDialogue(facts api.LanguageFacts, status api.MetadataEvidenceStatus) bool {
	return (facts.AudioAbsent && len(facts.ProgrammeLanguages) == 0) ||
		(status == api.MetadataEvidenceStatusComplete && len(facts.ProgrammeLanguages) == 1 && languageutil.ContainsLanguage(facts.ProgrammeLanguages, "ZXX"))
}

// ptpPrimaryProgrammeLanguage uses the inspected primary stream, never original
// metadata or an optional English/secondary track elsewhere in the release.
func ptpPrimaryProgrammeLanguage(facts api.LanguageFacts, status api.MetadataEvidenceStatus) string {
	track, ok := ptpPrimaryProgrammeTrack(facts, status)
	if !ok || len(track.Languages) != 1 {
		return ""
	}
	if !languageutil.IsIdentifiedLanguage(track.Languages[0]) {
		return ""
	}
	return languageutil.NormalizeLanguageLabel(track.Languages[0])
}

// ptpNeedsTrackPurposeReview identifies source-comparison guidance. Track counts and
// language differences alone never prove that a mix or dub is redundant.
func ptpNeedsTrackPurposeReview(facts api.LanguageFacts) bool {
	confirmedOtherDub := false
	seen := map[string]bool{}
	programmeTracks := 0
	for _, track := range facts.Tracks {
		if track.Kind != api.MediaTrackAudio || (track.Role != api.AudioRoleProgramme && track.Role != api.AudioRoleAlternateMix) {
			continue
		}
		programmeTracks++
		confirmedOtherDub = confirmedOtherDub || facts.ProgrammeAudioOrigin(track) == api.TrackAudioDubbed &&
			slices.ContainsFunc(track.Languages, func(language string) bool {
				return languageutil.IsIdentifiedLanguage(language) && !languageutil.SameLanguage(language, "English") &&
					!languageutil.SameLanguage(language, "ZXX")
			})
		for _, language := range languageutil.LanguageMatchKeys(track.Languages) {
			if seen[language] {
				return true
			}
			seen[language] = true
		}
	}
	return programmeTracks > 1 && facts.OriginalLanguagesKnown &&
		(confirmedOtherDub || slices.ContainsFunc(facts.ProgrammeLanguages, func(language string) bool {
			return !languageutil.SameLanguage(language, "English") && !languageutil.SameLanguage(language, "ZXX") &&
				!languageutil.ContainsLanguage(facts.OriginalLanguages, language)
		}))
}
