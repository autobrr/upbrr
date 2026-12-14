// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bhd

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/autobrr/upbrr/internal/mediafacts"

	"github.com/autobrr/upbrr/pkg/api"
)

func TestDeterministicValidationEvidence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		mutate          func(*api.TrackerValidationSubject)
		wantRule        string
		wantDisposition api.RuleDisposition
		wantStatus      api.MetadataEvidenceStatus
	}{
		{name: "complete evidence passes"},
		{
			name: "archive is strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.PackageFacts.ArchiveFileCount = 1
			},
			wantRule:        "bhd_package_safety",
			wantDisposition: api.RuleDispositionStrict,
			wantStatus:      api.MetadataEvidenceStatusComplete,
		},
		{
			name: "missing package evidence is advisory",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.PackageFacts.Status = api.MetadataEvidenceStatusUnavailable
			},
			wantRule:        "bhd_package_safety",
			wantDisposition: api.RuleDispositionAdvisory,
			wantStatus:      api.MetadataEvidenceStatusUnavailable,
		},
		{
			name: "too few screenshots is strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.AssetFacts.HostedScreenshots.Count = 2
			},
			wantRule:        "bhd_required_assets_hosted_screenshot",
			wantDisposition: api.RuleDispositionStrict,
			wantStatus:      api.MetadataEvidenceStatusComplete,
		},
		{
			name: "missing screenshot evidence is advisory",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.AssetFacts.HostedScreenshots.Status = api.MetadataEvidenceStatusUnavailable
			},
			wantRule:        "bhd_required_assets_hosted_screenshot",
			wantDisposition: api.RuleDispositionAdvisory,
			wantStatus:      api.MetadataEvidenceStatusUnavailable,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			subject := bhdValidationSubject()
			if test.mutate != nil {
				test.mutate(&subject)
			}
			failures, err := validationPolicy().Check(context.Background(), subject, nil)
			if err != nil {
				t.Fatalf("validate BHD subject: %v", err)
			}
			if test.wantRule == "" {
				if len(failures) != 2 {
					t.Fatalf("unexpected failures: %#v", failures)
				}
				requireBHDValidationFailure(t, failures, "language_existing_release", api.RuleDispositionAdvisory, api.MetadataEvidenceStatusPartial)
				requireBHDValidationFailure(t, failures, "language_foreign_dialogue_subtitles", api.RuleDispositionAdvisory, api.MetadataEvidenceStatusPartial)
				return
			}
			requireBHDValidationFailure(t, failures, test.wantRule, test.wantDisposition, test.wantStatus)
		})
	}
}

func TestRulesRequireEncodeSettings(t *testing.T) {
	t.Parallel()
	if !rules().RequireValidMISetting {
		t.Fatal("BHD encode-settings rule is disabled")
	}
}

func bhdValidationSubject() api.TrackerValidationSubject {
	return api.TrackerValidationSubject{
		Tracker:       "BHD",
		LanguageFacts: bhdTestLanguageFacts("English", []string{"English"}, []string{"English"}),
		Source:        "WEB",
		Type:          "WEBDL",
		Container:     "mkv",
		Identity:      api.ExternalIdentity{TMDBID: 1234567},
		PackageFacts: api.PackageFacts{
			Status:         api.MetadataEvidenceStatusComplete,
			KnownFileCount: 1,
			MediaFileCount: 1,
		},
		AssetFacts: api.AssetFacts{
			Status: api.MetadataEvidenceStatusComplete,
			MediaInfoText: api.AssetEvidence{
				Status: api.MetadataEvidenceStatusComplete,
				Ready:  true,
				Count:  1,
			},
			HostedScreenshots: api.AssetEvidence{
				Status: api.MetadataEvidenceStatusComplete,
				Ready:  true,
				Count:  3,
			},
		},
	}
}

func requireBHDValidationFailure(
	t *testing.T,
	failures []api.RuleFailure,
	rule string,
	disposition api.RuleDisposition,
	status api.MetadataEvidenceStatus,
) {
	t.Helper()
	for _, failure := range failures {
		if failure.Rule == rule && failure.Disposition == disposition && failure.EvidenceStatus == status {
			return
		}
	}
	t.Fatalf("missing failure rule=%s disposition=%s status=%s in %#v", rule, disposition, status, failures)
}

// bhdTestLanguageFacts models inspected, identified programme streams and full
// embedded subtitles so unrelated fixtures satisfy the current facts contract.
func bhdTestLanguageFacts(original string, programme, subtitles []string) api.LanguageFacts {
	media := api.MediaFacts{
		OriginalLanguage:      original,
		SubtitleLanguages:     subtitles,
		TrackCoverageComplete: true,
		PrimaryAudioTrackID:   "audio-0",
	}
	for index, language := range programme {
		media.Tracks = append(media.Tracks, api.MediaTrackFacts{
			ID:        "audio-" + strconv.Itoa(index),
			Kind:      api.MediaTrackAudio,
			Role:      api.AudioRoleProgramme,
			Languages: []string{language},
			Codec:     "AC-3",
			Default:   index == 0,
		})
	}
	for index, language := range subtitles {
		media.Tracks = append(media.Tracks, api.MediaTrackFacts{
			ID:        "subtitle-" + strconv.Itoa(index),
			Kind:      api.MediaTrackSubtitle,
			Languages: []string{language},
			Default:   index == 0,
		})
	}
	// These existing policy fixtures describe reviewed alternate-language dubs.
	// Unreviewed tag-only evidence is exercised separately by origin regressions.
	for index := range media.Tracks {
		track := &media.Tracks[index]
		if track.Kind == api.MediaTrackAudio && len(track.Languages) == 1 && track.Languages[0] != original && track.Languages[0] != "" && track.Languages[0] != "und" && track.Languages[0] != "mul" && track.Languages[0] != "Multiple Languages" {
			track.AudioOrigin = api.TrackAudioDubbed
		}
	}
	return mediafacts.ResolveLanguages(media)
}

func TestBHDLanguageRoleAndDiscBoundaries(t *testing.T) {
	t.Parallel()
	subject := bhdValidationSubject()
	subject.LanguageFacts = bhdTestLanguageFacts("Japanese", []string{"Japanese", "English"}, nil)
	requireBHDSourceWarnings(t, subject, "language_existing_release", "language_foreign_dialogue_subtitles")
	subject.LanguageFacts.Tracks[0].Codec = "TrueHD"
	subject.LanguageFacts.Tracks = append(subject.LanguageFacts.Tracks, api.MediaTrackFacts{
		ID:        "wrong-core",
		Kind:      api.MediaTrackAudio,
		Role:      api.AudioRoleCompatibility,
		Languages: []string{"German"},
		Codec:     "AC-3",
	})
	requireBHDValidationFailure(t, languageAssessment(subject), "language_compatibility_mix", api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)
	subject.Type, subject.DiscType = "DISC", ""
	requireBHDSourceWarnings(t, subject, "language_foreign_dialogue_subtitles")
}

func TestAnimationAlreadyHasEnglishOriginalSoundtrack(t *testing.T) {
	for _, tc := range []struct {
		name         string
		title, audio []string
		wantAdvice   bool
	}{
		{"English original with incidental French dialogue", []string{"en", "fr"}, []string{"English"}, false},
		{"incidental English in a multilingual original", []string{"ja", "en"}, []string{"Japanese", "English"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := bhdValidationSubject()
			subject.Anime = true
			subject.EffectiveMetadata.OriginalLanguage = "Italian"
			subject.LanguageFacts = mediafacts.ResolveLanguages(api.MediaFacts{
				OriginalLanguage:      "it",
				TitleLanguages:        tc.title,
				TrackCoverageComplete: true,
				Tracks: []api.MediaTrackFacts{{
					Kind:        api.MediaTrackAudio,
					Role:        api.AudioRoleProgramme,
					Languages:   tc.audio,
					AudioOrigin: api.TrackAudioOriginal,
				}},
			})
			failures := languageAssessment(subject)
			got := slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.Rule == "language_animated_dual_audio" })
			if got != tc.wantAdvice {
				t.Fatalf("animated English-dub advice=%t, want %t: %#v", got, tc.wantAdvice, failures)
			}
			if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.Rule == "language_foreign_dialogue_subtitles" }) {
				t.Fatal("existing foreign-dialogue subtitle guidance disappeared")
			}
		})
	}
}

func TestBHDSelectedPackAnimatedAdvisoryAndForeignDialogueBoundary(t *testing.T) {
	t.Parallel()
	newPack := func(original string, audio ...string) api.TrackerValidationSubject {
		subject := bhdValidationSubject()
		dir := t.TempDir()
		subject.SourcePath = dir
		subject.VideoPath = filepath.Join(dir, "Example.S01E01.mkv")
		subject.FileList = []string{subject.VideoPath, filepath.Join(dir, "Example.S01E02.mkv")}
		subject.Anime = true
		subject.LanguageFacts = bhdTestLanguageFacts(original, audio, nil)
		subject.LanguageFacts.TrackCoverageComplete = false
		subject.LanguageFacts.ProgrammeStatus = api.MetadataEvidenceStatusPartial
		subject.LanguageFacts.AudioStatus = api.MetadataEvidenceStatusPartial
		subject.LanguageFacts.PrimaryAudioTrackID = "audio-0"
		for index := range subject.LanguageFacts.Tracks {
			subject.LanguageFacts.Tracks[index].ResourceID = "selected-resource"
			subject.LanguageFacts.Tracks[index].ManifestFingerprint = "selected-report"
		}
		return subject
	}

	origOnly := newPack("Japanese", "Japanese")
	before := origOnly.LanguageFacts.Clone()
	failures := languageAssessment(origOnly)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_animated_dual_audio" && f.Disposition == api.RuleDispositionAdvisory
	}) {
		t.Fatalf("selected animated original-only pack missed dual-audio advisory: %+v", failures)
	}
	if !reflect.DeepEqual(origOnly.LanguageFacts, before) || origOnly.LanguageFacts.ProgrammeStatus != api.MetadataEvidenceStatusPartial {
		t.Fatal("selected-pack BHD assessment mutated canonical facts")
	}

	dual := newPack("Japanese", "Japanese", "English")
	if failures := languageAssessment(dual); slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_animated_dual_audio"
	}) {
		t.Fatalf("selected animated dual-audio pack emitted original-only advisory: %+v", failures)
	}

	unselected := newPack("Japanese", "Japanese")
	unselected.VideoPath = ""
	if failures := languageAssessment(unselected); slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_animated_dual_audio"
	}) {
		t.Fatalf("unselected partial pack emitted animated dual-audio advisory: %+v", failures)
	}

	// Selected ZXX pack keeps foreign-dialogue guidance because uninspected pack files may contain dialogue.
	zxx := newPack("ZXX", "ZXX")
	zxx.Anime = false
	if failures := languageAssessment(zxx); !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "language_foreign_dialogue_subtitles" && f.Disposition == api.RuleDispositionAdvisory
	}) {
		t.Fatalf("partial ZXX pack suppressed pack-wide foreign-dialogue guidance: %+v", failures)
	}
}
