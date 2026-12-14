// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"slices"
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestLSTDefaultCountUsesKnownFlags(t *testing.T) {
	for _, test := range []struct {
		name              string
		anime             bool
		defaults, unknown int
		want              api.MetadataEvidenceStatus
	}{
		{"one plus unknown", false, 1, 1, api.MetadataEvidenceStatusPartial},
		{"two plus unknown", false, 2, 1, api.MetadataEvidenceStatusComplete},
		{"known zero", false, 0, 0, api.MetadataEvidenceStatusComplete},
		{"unknown zero", false, 0, 1, api.MetadataEvidenceStatusPartial},
		{"known one", false, 1, 0, ""},
		{"anime one plus unknown", true, 1, 1, ""},
		{"anime unknown only", true, 0, 1, api.MetadataEvidenceStatusPartial},
	} {
		t.Run(test.name, func(t *testing.T) {
			subject := lstValidationSubject()
			subject.Anime = test.anime
			subject.PersonalRelease = true
			subject.LanguageFacts = lstTestLanguageFacts("English", []string{"English"}, []string{"English"})
			base := subject.LanguageFacts.Tracks[0]
			base.Default = false
			subject.LanguageFacts.Tracks = []api.MediaTrackFacts{base}
			for i := 0; i < test.defaults+test.unknown; i++ {
				track := base
				track.Default = true
				track.DefaultKnown = i < test.defaults
				subject.LanguageFacts.Tracks = append(subject.LanguageFacts.Tracks, track)
			}
			failures := languageAssessment(subject)
			i := slices.IndexFunc(failures, func(f api.RuleFailure) bool { return f.Rule == "language_default_audio" })
			if test.want == "" {
				if i >= 0 {
					t.Fatalf("proved count rejected: %+v", failures[i])
				}
				return
			}
			wantDisposition := api.RuleDispositionAdvisory
			if test.want == api.MetadataEvidenceStatusComplete {
				wantDisposition = api.RuleDispositionStrict
			}
			if i < 0 || failures[i].EvidenceStatus != test.want || failures[i].Disposition != wantDisposition {
				t.Fatalf("wrong count evidence: %+v", failures)
			}
		})
	}
}

func TestLSTPromotesSecondaryAndForcedDefaultViolations(t *testing.T) {
	subject := lstValidationSubject()
	subject.Internal = true
	subject.LanguageFacts = lstTestLanguageFacts("Japanese", []string{"Japanese"}, []string{"English", "German"})
	subject.LanguageFacts.Tracks[2].Forced = true
	subject.LanguageFacts.Tracks[2].Default = true
	subject.LanguageFacts.Tracks = append(subject.LanguageFacts.Tracks, api.MediaTrackFacts{
		Kind:         api.MediaTrackAudio,
		Role:         api.AudioRoleCommentary,
		ID:           "commentary",
		Default:      true,
		DefaultKnown: true,
	})
	for _, rule := range []string{"language_default_audio", "language_forced_subtitle_default", "language_forced_subtitle_language"} {
		requireLSTValidationFailure(t, languageAssessment(subject), rule, api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)
	}
	subject.Anime = true
	for _, failure := range languageAssessment(subject) {
		if failure.Rule == "language_default_audio" && failure.Disposition == api.RuleDispositionStrict {
			t.Fatalf("anime multiple-default exception discarded: %+v", failure)
		}
	}
}

func TestLSTDualAudioAnimeSubtitleDefaults(t *testing.T) {
	for _, release := range []struct {
		name               string
		personal, internal bool
	}{
		{name: "ordinary"},
		{name: "personal", personal: true},
		{name: "internal", internal: true},
	} {
		t.Run(release.name, func(t *testing.T) {
			s := lstValidationSubject()
			s.Anime, s.AnimeKnown = true, true
			s.PersonalRelease, s.Internal = release.personal, release.internal
			s.LanguageFacts = lstTestLanguageFacts("Japanese", []string{"Japanese", "English"}, []string{"German"})
			s.LanguageFacts.Tracks[1].Default = true
			s.LanguageFacts.Tracks[2].Default = true

			const rule = "language_other_subtitle_default"
			failures := languageAssessment(s)
			if slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.Rule == "language_default_audio" }) {
				t.Fatalf("anime audio defaults were rejected: %+v", failures)
			}
			if !release.personal && !release.internal {
				if slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.Rule == rule }) {
					t.Fatalf("ordinary anime subtitle guidance changed: %+v", failures)
				}
				return
			}
			requireLSTValidationFailure(t, failures, rule, api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)

			s.LanguageFacts.Tracks[2].DefaultKnown = false
			requireLSTValidationFailure(t, languageAssessment(s), rule, api.RuleDispositionAdvisory, api.MetadataEvidenceStatusPartial)
		})
	}
}

func TestLSTForcedSubtitleFlagUsesManualCoverage(t *testing.T) {
	for _, test := range []struct {
		name               string
		label, title       string
		personal, internal bool
		manual, flagKnown  bool
		confirmed          bool
	}{
		{
			name:      "personal",
			label:     "English (Forced)",
			personal:  true,
			manual:    true,
			flagKnown: true,
			confirmed: true,
		},
		{
			name:      "internal",
			label:     "English (Forced)",
			internal:  true,
			manual:    true,
			flagKnown: true,
			confirmed: true,
		},
		{
			name:      "ordinary",
			label:     "English (Forced)",
			manual:    true,
			flagKnown: true,
		},
		{
			name:      "title only",
			label:     "English",
			title:     "Forced",
			personal:  true,
			manual:    true,
			flagKnown: true,
		},
		{
			name:      "automatic label",
			label:     "English (Forced)",
			personal:  true,
			flagKnown: true,
		},
		{
			name:     "unknown flag",
			label:    "English (Forced)",
			personal: true,
			manual:   true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := lstValidationSubject()
			s.PersonalRelease, s.Internal = test.personal, test.internal
			s.LanguageFacts = lstTestLanguageFacts("English", []string{"English"}, []string{test.label})
			track := &s.LanguageFacts.Tracks[1]
			track.Title, track.ForcedKnown = test.title, test.flagKnown
			if test.manual {
				track.LanguageProvenance = api.FactProvenanceManual
			}
			status, disposition := api.MetadataEvidenceStatusPartial, api.RuleDispositionAdvisory
			if test.confirmed {
				status, disposition = api.MetadataEvidenceStatusComplete, api.RuleDispositionStrict
			}
			requireLSTValidationFailure(t, languageAssessment(s), "language_forced_subtitle_flag", disposition, status)
		})
	}
}

func TestOrdinaryLanguagePreferencesSkipUnknownOriginalComparison(t *testing.T) {
	subject := lstValidationSubject()
	subject.LanguageFacts.OriginalLanguages = nil
	subject.LanguageFacts.OriginalLanguagesKnown = false
	for _, personal := range []bool{false, true} {
		subject.PersonalRelease = personal
		failures := languageAssessment(subject)
		for _, failure := range failures {
			if failure.Rule == "language_original_evidence" {
				t.Fatalf("unknown original required comparison evidence: %+v", failure)
			}
		}
		if subject.LanguageFacts.OriginalLanguagesKnown || subject.LanguageFacts.HasOriginalAudio() || !subject.LanguageFacts.HasUnresolvedProgrammeAudioOrigin() {
			t.Fatal("skipping comparison fabricated original soundtrack facts")
		}
	}
}
