// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/language"

	"github.com/autobrr/upbrr/internal/languageutil"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

const trackPresentationHelp = "Review the actual MediaInfo and tracks for complete bitrates, correct audio and subtitle tags, descriptive audio titles, subtitle dialects and forced-only content. If the original group omitted tags, document what the tracks contain; this does not correct the file tags."

func presentationReviewFailures(subject api.TrackerValidationSubject) []api.RuleFailure {
	if trackers.IsFullDiscUpload(subject.DiscType, subject.Type) {
		return nil
	}
	failures := []api.RuleFailure{presentationFinding(subject, "track_presentation", trackPresentationHelp, api.MetadataEvidenceStatusPartial)}
	var missingTitles, unverifiedTitles, missingTags, invalidSubtitleTags, correctedTags []string
	for _, track := range subject.LanguageFacts.Tracks {
		key := track.ResourceID + ":" + track.ID
		if track.Kind == api.MediaTrackAudio && strings.TrimSpace(track.Title) == "" {
			if track.MediaInfoTagsInspected {
				missingTitles = append(missingTitles, key)
			} else {
				unverifiedTitles = append(unverifiedTitles, key)
			}
		}
		if !track.MediaInfoTagsInspected || track.Kind != api.MediaTrackAudio && track.Kind != api.MediaTrackSubtitle {
			continue
		}
		tag := track.MediaInfoLanguageTag
		if tag == "" && len(track.DetectedLanguages) == 0 {
			missingTags = append(missingTags, key)
		}
		if tag != "" && track.LanguageProvenance.IsManual() && len(track.Languages) == 1 &&
			correctedLanguageTagMismatch(tag, track.Languages[0], track.Kind) {
			correctedTags = append(correctedTags, key)
		}
		if track.Kind == api.MediaTrackSubtitle && tag != "" {
			if _, err := language.Parse(tag); err != nil || strings.Contains(tag, "_") {
				invalidSubtitleTags = append(invalidSubtitleTags, key)
			}
		}
	}
	if len(missingTitles) > 0 {
		failures = append(failures, presentationFinding(subject, "audio_titles",
			"add descriptive titles to the audio tracks with absent titles: "+strings.Join(missingTitles, ", "), api.MetadataEvidenceStatusComplete))
	}
	if len(unverifiedTitles) > 0 {
		failures = append(failures, presentationFinding(subject, "audio_titles",
			"verify whether the audio title tags are missing: "+strings.Join(unverifiedTitles, ", "), api.MetadataEvidenceStatusPartial))
	}
	if len(missingTags) > 0 {
		failures = append(failures, presentationFinding(
			subject,
			"native_language_tags",
			"add the missing file language tags: "+strings.Join(
				missingTags,
				", ",
			)+". If the original group omitted tags, include a description note identifying the tracks.",
			api.MetadataEvidenceStatusComplete,
		))
	}
	if len(invalidSubtitleTags) > 0 {
		failures = append(failures, presentationFinding(subject, "subtitle_language_tags",
			"use valid BCP 47 subtitle language tags: "+strings.Join(invalidSubtitleTags, ", "), api.MetadataEvidenceStatusComplete))
	}
	if len(correctedTags) > 0 {
		failures = append(failures, presentationFinding(subject, "language_tag_mismatch",
			"file language tags disagree with explicit track-language corrections: "+strings.Join(correctedTags, ", "), api.MetadataEvidenceStatusComplete))
	}
	if tracks := tracksMissingLanguages(subject); len(tracks) > 0 {
		failures = append(failures, presentationFinding(
			subject,
			"presentation_tags",
			"resolve the language using the shared track-language correction, then inspect the file tags for tracks: "+strings.Join(
				tracks,
				", ",
			),
			api.MetadataEvidenceStatusPartial,
		))
	}
	for _, file := range subject.MediaFileFacts.Files {
		if file.BitrateReportStatus != api.MetadataEvidenceStatusComplete {
			continue
		}
		if file.MissingBitrateCount > 0 {
			failures = append(failures, presentationFinding(subject, "reported_bitrates",
				fmt.Sprintf("resource %s: MediaInfo omits the bitrate for %d video, audio or subtitle tracks", file.ResourceID, file.MissingBitrateCount),
				api.MetadataEvidenceStatusComplete))
		}
		if file.UnverifiedBitrateCount > 0 {
			failures = append(failures, presentationFinding(subject, "reported_bitrates",
				fmt.Sprintf("resource %s: verify ambiguous bitrate reporting for %d tracks", file.ResourceID, file.UnverifiedBitrateCount),
				api.MetadataEvidenceStatusPartial))
		}
	}
	switch strings.ToUpper(strings.TrimSpace(subject.Type)) {
	case "REMUX", "ENCODE":
		failures = append(failures, sourceDocumentationFindings(subject)...)
	case "WEBDL", "WEB-DL":
		if failure, ok := webSourceFilenameFinding(subject); ok {
			failures = append(failures, failure)
		}
	}
	return failures
}

func correctedLanguageTagMismatch(native, corrected string, kind api.MediaTrackKind) bool {
	if !languageutil.IsIdentifiedLanguage(native) || !languageutil.IsIdentifiedLanguage(corrected) {
		return false
	}
	nativeTag, _ := languageutil.LanguageTag(native)
	correctedTag, _ := languageutil.LanguageTag(corrected)
	nativeBase, nativeScript, nativeRegion := nativeTag.Raw()
	correctedBase, correctedScript, correctedRegion := correctedTag.Raw()
	return nativeBase != correctedBase || kind == api.MediaTrackSubtitle &&
		(correctedScript != (language.Script{}) && nativeScript != correctedScript ||
			correctedRegion != (language.Region{}) && nativeRegion != correctedRegion)
}

func presentationFinding(subject api.TrackerValidationSubject, key, reason string, status api.MetadataEvidenceStatus) api.RuleFailure {
	disposition := api.RuleDispositionAdvisory
	if status == api.MetadataEvidenceStatusComplete && promotedRules(subject) {
		disposition = api.RuleDispositionStrict
	}
	failure := trackers.NewEvidenceRuleFailure("language_"+key, reason, disposition, status)
	failure.DebugBypass = true
	return failure
}

func webSourceFilenameFinding(subject api.TrackerValidationSubject) (api.RuleFailure, bool) {
	service := cmp.Or(strings.TrimSpace(subject.Service), strings.TrimSpace(subject.ServiceLongName))
	if service == "" || subject.PackageFacts.Status != api.MetadataEvidenceStatusComplete || len(subject.PackageFacts.MediaFileNames) == 0 {
		reason := "Verify the WEB-DL source service in each video filename using the source records and complete torrent inventory."
		if service != "" {
			reason += " Resolved service: " + service
		}
		return presentationFinding(subject, "web_source_naming", reason, api.MetadataEvidenceStatusPartial), true
	}
	aliases := metautil.ServiceCodeMap()
	code := lstProvider(service)
	for alias, value := range aliases {
		if strings.EqualFold(alias, service) {
			code = lstProvider(value)
			break
		}
	}
	tagForms := []string{filenameServiceWords(service), filenameServiceWords(code)}
	for alias, value := range aliases {
		if strings.EqualFold(lstProvider(value), code) {
			tagForms = append(tagForms, filenameServiceWords(alias))
		}
	}
	tagForms = append(tagForms, filenameServiceWords(subject.ServiceLongName))
	missing := 0
	for _, filename := range subject.PackageFacts.MediaFileNames {
		stem := filenameServiceWords(strings.TrimSuffix(filename, filepath.Ext(filename)))
		if !slices.ContainsFunc(tagForms, func(tag string) bool { return tag != "  " && strings.Contains(stem, tag) }) {
			missing++
		}
	}
	if missing == 0 {
		return api.RuleFailure{}, false
	}
	return presentationFinding(subject, "web_source_naming", fmt.Sprintf(
		"%d of %d selected video filenames do not identify the resolved WEB-DL service %s",
		missing, len(subject.PackageFacts.MediaFileNames), service), api.MetadataEvidenceStatusComplete), true
}

func filenameServiceWords(value string) string {
	words := strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '+' && r != '&'
	})
	return " " + strings.Join(words, " ") + " "
}
