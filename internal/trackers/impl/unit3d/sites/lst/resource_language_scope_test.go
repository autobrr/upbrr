// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func resourceScopeSubject() api.TrackerValidationSubject {
	return api.TrackerValidationSubject{
		Tracker: "LST",
		Type:    "WEBDL",
		LanguageFacts: api.LanguageFacts{
			OriginalLanguages:      []string{"Japanese"},
			OriginalLanguagesKnown: true,
			ProgrammeLanguages:     []string{"English", "Japanese"},
			SubtitleLanguages:      []string{"English"},
			ProgrammeStatus:        api.MetadataEvidenceStatusComplete,
			SubtitleStatus:         api.MetadataEvidenceStatusComplete,
			TrackCoverageComplete:  true,
			Tracks: []api.MediaTrackFacts{
				{
					ID:           "a",
					ResourceID:   "A",
					Kind:         api.MediaTrackAudio,
					Role:         api.AudioRoleProgramme,
					Languages:    []string{"English"},
					Default:      true,
					DefaultKnown: true,
				},
				{
					ID:         "as",
					ResourceID: "A",
					Kind:       api.MediaTrackSubtitle,
					Languages:  []string{"English"},
				},
				{
					ID:           "b",
					ResourceID:   "B",
					Kind:         api.MediaTrackAudio,
					Role:         api.AudioRoleProgramme,
					Languages:    []string{"Japanese"},
					Default:      true,
					DefaultKnown: true,
				},
			},
		},
	}
}

func TestLSTResourceLanguageScope(t *testing.T) {
	subject := resourceScopeSubject()
	before := subject.LanguageFacts.Clone()
	key := trackers.LanguageQuestionKey(subject, "test")
	failures := languageAssessment(subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_subtitles_search" && strings.Contains(f.Reason, "resource B:")
	}) {
		t.Fatalf("foreign resource bypassed: %#v", failures)
	}
	if !titleSearchPolicy().Required(subject) {
		t.Fatal("English resource suppressed foreign-resource search")
	}
	if !reflect.DeepEqual(before, subject.LanguageFacts) || key != trackers.LanguageQuestionKey(subject, "test") {
		t.Fatal("canonical evidence mutated")
	}
	subject.LanguageFacts = mediafacts.ResolveLanguages(api.MediaFacts{
		OriginalLanguage:      "ja",
		TitleLanguages:        []string{"ja", "en"},
		Tracks:                subject.LanguageFacts.Tracks,
		TrackCoverageComplete: true,
	})
	resource := resourceLanguageFacts(subject, "A", subject.LanguageFacts.Tracks[:2])
	if !resource.HasEnglishDub() || resource.HasOriginalAudio() {
		t.Fatalf("resource projection lost definitive Japanese original: %#v", resource)
	}
	subject.LanguageFacts.Tracks[2].Languages = nil
	failures = languageAssessment(subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_evidence" && strings.Contains(f.Reason, "resource B:") && f.Disposition == api.RuleDispositionStrict
	}) {
		t.Fatalf("unknown resource downgraded: %#v", failures)
	}
}

func TestLSTSingleVideoAggregateFactsDoNotCreateAnotherResource(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "Example.mkv")
	rule := api.RuleSubject{
		SourcePath: path,
		VideoPath:  path,
		FileList:   []string{path},
		Type:       "ENCODE",
		Container:  "mkv",
		Source:     "BluRay",
		LanguageFacts: api.LanguageFacts{
			OriginalLanguages:      []string{"English"},
			OriginalLanguagesKnown: true,
			ProgrammeLanguages:     []string{"English"},
			ProgrammeStatus:        api.MetadataEvidenceStatusComplete,
			SubtitleStatus:         api.MetadataEvidenceStatusComplete,
			TrackCoverageComplete:  true,
			Tracks: []api.MediaTrackFacts{{
				ID:           "audio",
				ResourceID:   "video",
				Kind:         api.MediaTrackAudio,
				Role:         api.AudioRoleProgramme,
				Languages:    []string{"English"},
				Default:      true,
				DefaultKnown: true,
			}},
		},
		AudioLanguages: []string{"English"},
	}
	subject := api.NewTrackerValidationSubjectFromRuleSubject(rule, "LST")
	failures := languageAssessment(subject)
	if slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return strings.HasPrefix(f.Reason, "resource :")
	}) {
		t.Errorf("aggregate facts created an extra resource: %+v", failures)
	}
	failures = sourceValidationFailures(subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "guidance_lst_resource_encode_rate_control" &&
			f.Disposition == api.RuleDispositionAdvisory && strings.HasPrefix(f.Reason, "Primary video: ")
	}) {
		t.Errorf("primary video rate-control advice has no useful label: %+v", failures)
	}
}

func TestLSTResourceLanguageAbsenceAndUnavailable(t *testing.T) {
	subject := resourceScopeSubject()
	subject.MediaFileFacts.Files = []api.MediaFileFact{{
		ResourceID:     "C",
		AudioStatus:    api.MetadataEvidenceStatusComplete,
		SubtitleStatus: api.MetadataEvidenceStatusComplete,
	}}
	facts := resourceLanguageFacts(subject, "C", nil)
	if !facts.AudioAbsent || facts.ProgrammeStatus != api.MetadataEvidenceStatusComplete || facts.SubtitleStatus != api.MetadataEvidenceStatusComplete {
		t.Fatalf("positive absence lost: %#v", facts)
	}
	subject.MediaFileFacts.Files[0].AudioStatus = api.MetadataEvidenceStatusUnavailable
	subject.MediaFileFacts.Files[0].SubtitleStatus = api.MetadataEvidenceStatusUnavailable
	facts = resourceLanguageFacts(subject, "C", nil)
	if facts.AudioAbsent || facts.ProgrammeStatus == api.MetadataEvidenceStatusComplete || facts.SubtitleStatus == api.MetadataEvidenceStatusComplete {
		t.Fatalf("unavailable became absence: %#v", facts)
	}
	facts = resourceLanguageFacts(subject, "missing", nil)
	if facts.AudioAbsent || facts.ProgrammeStatus == api.MetadataEvidenceStatusComplete || facts.SubtitleStatus == api.MetadataEvidenceStatusComplete {
		t.Fatalf("missing file became absence: %#v", facts)
	}
}

func TestLSTResourceLanguageKeepsCorrections(t *testing.T) {
	subject := resourceScopeSubject()
	subject.LanguageFacts.ProgrammeStatus = api.MetadataEvidenceStatusContradictory
	facts := resourceLanguageFacts(subject, "A", subject.LanguageFacts.Tracks[:2])
	if facts.ProgrammeStatus != api.MetadataEvidenceStatusContradictory {
		t.Fatal("contradiction lost")
	}
	subject.LanguageFacts.ProgrammeStatus = api.MetadataEvidenceStatusPartial
	subject.LanguageFacts.ProgrammeLanguages = nil
	facts = resourceLanguageFacts(subject, "A", subject.LanguageFacts.Tracks[:2])
	if len(facts.ProgrammeLanguages) != 0 || facts.ProgrammeStatus != api.MetadataEvidenceStatusPartial {
		t.Fatal("aggregate clear lost")
	}
	subject = resourceScopeSubject()
	subject.LanguageFacts.Tracks[0].Languages = nil
	subject.LanguageFacts.Tracks[0].LanguageProvenance = api.FactProvenanceManual
	facts = resourceLanguageFacts(subject, "A", subject.LanguageFacts.Tracks[:2])
	if facts.ProgrammeStatus != api.MetadataEvidenceStatusPartial {
		t.Fatal("track clear lost")
	}
	facts.Tracks[1].Languages[0] = "French"
	if subject.LanguageFacts.Tracks[1].Languages[0] != "English" {
		t.Fatal("resource slices alias canonical facts")
	}
}

func TestLSTResourceDefaultKnownStates(t *testing.T) {
	subject := resourceScopeSubject()
	subject.PersonalRelease = true
	subject.MediaFileFacts.Files = []api.MediaFileFact{{
		ResourceID:     "C",
		AudioStatus:    api.MetadataEvidenceStatusComplete,
		SubtitleStatus: api.MetadataEvidenceStatusComplete,
	}}
	for _, failure := range languageAssessment(subject) {
		if failure.Rule == "language_default_audio" && strings.Contains(failure.Reason, "resource C:") {
			t.Fatalf("absent audio required default: %#v", failure)
		}
	}
	subject.MediaFileFacts.Files[0].AudioStatus = api.MetadataEvidenceStatusUnavailable
	failures := languageAssessment(subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_default_audio" && strings.Contains(f.Reason, "resource C:") && f.EvidenceStatus == api.MetadataEvidenceStatusPartial
	}) {
		t.Fatal("unavailable resource not unresolved")
	}
	subject.MediaFileFacts.Files[0].AudioStatus = api.MetadataEvidenceStatusContradictory
	subject.MediaFileFacts.Files[0].SubtitleStatus = api.MetadataEvidenceStatusContradictory
	facts := resourceLanguageFacts(subject, "C", nil)
	if facts.ProgrammeStatus != api.MetadataEvidenceStatusContradictory || facts.SubtitleStatus != api.MetadataEvidenceStatusContradictory {
		t.Fatal("contradictory file states downgraded")
	}
}

func TestLSTResourceContradictoryEnglishCannotAuthorize(t *testing.T) {
	subject := resourceScopeSubject()
	subject.LanguageFacts.ProgrammeStatus = api.MetadataEvidenceStatusContradictory
	subject.LanguageFacts.SubtitleStatus = api.MetadataEvidenceStatusContradictory
	facts := resourceLanguageFacts(subject, "A", subject.LanguageFacts.Tracks[:2])
	if !resourceNeedsEnglishSubtitles(facts) {
		t.Fatal("contradictory English supplied positive coverage")
	}
	failures := languageAssessment(subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_evidence" && strings.Contains(f.Reason, "resource A:") && f.Disposition == api.RuleDispositionStrict
	}) {
		t.Fatal("contradictory coverage downgraded evidence")
	}
}

func TestLSTSingleVideoKeepsPackagedSubtitleEvidence(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		english bool
		status  api.MetadataEvidenceStatus
	}{
		{
			name:    "English SRT",
			english: true,
			status:  api.MetadataEvidenceStatusComplete,
		},
		{name: "unknown SRT", status: api.MetadataEvidenceStatusPartial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := resourceScopeSubject()
			subject.LanguageFacts.Tracks = subject.LanguageFacts.Tracks[2:]
			subject.LanguageFacts.ProgrammeLanguages = []string{"Japanese"}
			subject.LanguageFacts.SubtitleLanguages = nil
			if tc.english {
				subject.LanguageFacts.SubtitleLanguages = []string{"English"}
				subject.LanguageFacts.FullSubtitleLanguages = []string{"English"}
			}
			subject.LanguageFacts.SubtitleStatus = tc.status
			subject.PackageFacts = api.PackageFacts{
				Status:                    api.MetadataEvidenceStatusComplete,
				MediaFileCount:            1,
				ExternalSubtitleFileCount: 1,
			}
			subject.MediaFileFacts = api.MediaFileFacts{
				ExpectedFileCount: 1,
				Files: []api.MediaFileFact{{
					ResourceID:     "B",
					AudioStatus:    api.MetadataEvidenceStatusComplete,
					SubtitleStatus: api.MetadataEvidenceStatusComplete,
				}},
			}

			facts := resourceLanguageFacts(subject, "B", subject.LanguageFacts.Tracks)
			if !slices.Equal(facts.SubtitleLanguages, subject.LanguageFacts.SubtitleLanguages) ||
				!slices.Equal(facts.FullSubtitleLanguages, subject.LanguageFacts.FullSubtitleLanguages) ||
				facts.SubtitleStatus != tc.status {
				t.Fatalf("resource lost package subtitles: %#v", facts)
			}
			if len(facts.Tracks) != 1 || facts.Tracks[0].Kind != api.MediaTrackAudio {
				t.Fatalf("packaged subtitle became an embedded track: %#v", facts.Tracks)
			}
			failures := languageAssessment(subject)
			index := slices.IndexFunc(failures, func(failure api.RuleFailure) bool { return failure.Rule == "language_subtitles_search" })
			if tc.english && index >= 0 {
				t.Fatalf("packaged English triggered a subtitle search: %#v", failures[index])
			}
			if !tc.english && (index < 0 || !strings.Contains(failures[index].Reason, "coverage remain unresolved")) {
				t.Fatalf("unclassified subtitle was not treated as unresolved: %#v", failures)
			}
			if tc.english {
				subject.PackageFacts.Status = api.MetadataEvidenceStatusPartial
				if got := resourceLanguageFacts(subject, "B", subject.LanguageFacts.Tracks); len(got.SubtitleLanguages) != 0 {
					t.Fatalf("partial package inventory supplied resource subtitles: %v", got.SubtitleLanguages)
				}
			}
		})
	}
}

func TestLSTResourceSubtitleCorrectionSurvivesCanonicalProjection(t *testing.T) {
	for _, correction := range []struct {
		name       string
		languages  []string
		provenance api.FactProvenance
	}{
		{"replacement", []string{"French"}, api.FactProvenanceManual},
		{"clear", nil, api.FactProvenanceManualEmpty},
	} {
		t.Run(correction.name, func(t *testing.T) {
			media := api.MediaFacts{
				OriginalLanguage:            "Japanese",
				TrackCoverageComplete:       true,
				SubtitleLanguages:           correction.languages,
				SubtitleLanguagesProvenance: correction.provenance,
				Tracks: []api.MediaTrackFacts{
					{
						ID:         "a",
						ResourceID: "A",
						Kind:       api.MediaTrackAudio,
						Role:       api.AudioRoleProgramme,
						Languages:  []string{"Japanese"},
					},
					{
						ID:         "as",
						ResourceID: "A",
						Kind:       api.MediaTrackSubtitle,
						Languages:  []string{"English"},
					},
					{
						ID:         "b",
						ResourceID: "B",
						Kind:       api.MediaTrackAudio,
						Role:       api.AudioRoleProgramme,
						Languages:  []string{"Japanese"},
					},
					{
						ID:         "bs",
						ResourceID: "B",
						Kind:       api.MediaTrackSubtitle,
						Languages:  []string{"English"},
					},
				},
				MediaFileFacts: api.MediaFileFacts{ExpectedFileCount: 2, Files: []api.MediaFileFact{
					{
						ResourceID:      "A",
						Primary:         true,
						VideoTrackCount: 1,
						AudioStatus:     api.MetadataEvidenceStatusComplete,
						SubtitleStatus:  api.MetadataEvidenceStatusComplete,
					},
					{
						ResourceID:      "B",
						VideoTrackCount: 1,
						AudioStatus:     api.MetadataEvidenceStatusComplete,
						SubtitleStatus:  api.MetadataEvidenceStatusComplete,
					},
				}},
			}
			media.LanguageFacts = mediafacts.ResolveLanguages(media)
			files := mediafacts.ResolveFiles(media, "1080p")
			subject := api.NewTrackerValidationSubject(api.UploadSubject{
				Type:           "WEBDL",
				LanguageFacts:  media.LanguageFacts,
				MediaFileFacts: files,
			}, "LST")
			before := subject.LanguageFacts.Clone()
			key := trackers.LanguageQuestionKey(subject, "review")
			primary := resourceLanguageFacts(subject, "A", media.Tracks[:2])
			if !slices.Equal(primary.SubtitleLanguages, correction.languages) {
				t.Fatalf("corrected subtitles resurrected: %#v", primary)
			}
			sibling := resourceLanguageFacts(subject, "B", media.Tracks[2:])
			if !slices.Contains(sibling.SubtitleLanguages, "English") {
				t.Fatalf("primary correction leaked to sibling: %#v", sibling)
			}
			if correction.provenance == api.FactProvenanceManual && !titleSearchPolicy().Required(subject) {
				t.Fatal("corrected foreign primary did not request search")
			}
			if correction.provenance == api.FactProvenanceManualEmpty && primary.SubtitleStatus != api.MetadataEvidenceStatusPartial {
				t.Fatal("clear became inspected absence")
			}
			failures := languageAssessment(subject)
			if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
				return f.Rule == "language_subtitles_search" && strings.Contains(f.Reason, "resource A:")
			}) {
				t.Fatalf("primary omission bypassed: %#v", failures)
			}
			if !reflect.DeepEqual(before, subject.LanguageFacts) || key != trackers.LanguageQuestionKey(subject, "review") {
				t.Fatal("canonical input mutated")
			}
		})
	}
}
