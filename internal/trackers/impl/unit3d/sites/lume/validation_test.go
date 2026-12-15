// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lume

import (
	"context"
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
			wantRule:        "lume_package_safety",
			wantDisposition: api.RuleDispositionStrict,
			wantStatus:      api.MetadataEvidenceStatusComplete,
		},
		{
			name: "missing package evidence is advisory",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.PackageFacts.Status = api.MetadataEvidenceStatusUnavailable
			},
			wantRule:        "lume_package_safety",
			wantDisposition: api.RuleDispositionAdvisory,
			wantStatus:      api.MetadataEvidenceStatusUnavailable,
		},
		{
			name: "too few screenshots is strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.AssetFacts.HostedScreenshots.Count = 2
			},
			wantRule:        "lume_required_assets_hosted_screenshot",
			wantDisposition: api.RuleDispositionStrict,
			wantStatus:      api.MetadataEvidenceStatusComplete,
		},
		{
			name: "missing screenshot evidence is advisory",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.AssetFacts.HostedScreenshots.Status = api.MetadataEvidenceStatusUnavailable
			},
			wantRule:        "lume_required_assets_hosted_screenshot",
			wantDisposition: api.RuleDispositionAdvisory,
			wantStatus:      api.MetadataEvidenceStatusUnavailable,
		},
		{
			name: "missing resolution remains strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = ""
			},
			wantRule:        "resolution_required",
			wantDisposition: api.RuleDispositionStrict,
		},
		{
			name: "unknown resolution remains strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "unknown"
			},
			wantRule:        "resolution_required",
			wantDisposition: api.RuleDispositionStrict,
		},
		{
			name: "OTHER resolution remains strict",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "OTHER"
			},
			wantRule:        "resolution_required",
			wantDisposition: api.RuleDispositionStrict,
		},
		{
			name: "sub 720p 540p is waivable",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "540p"
			},
			wantRule:        "min_resolution",
			wantDisposition: api.RuleDispositionWaivable,
		},
		{
			name: "sub 720p 540i is waivable",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "540i"
			},
			wantRule:        "min_resolution",
			wantDisposition: api.RuleDispositionWaivable,
		},
		{
			name: "sub 720p is waivable",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "576p"
			},
			wantRule:        "min_resolution",
			wantDisposition: api.RuleDispositionWaivable,
		},
		{
			name: "sub 720p requires manual availability proof",
			mutate: func(subject *api.TrackerValidationSubject) {
				subject.Release.Resolution = "576p"
			},
			wantRule:        "lume_lower_resolution_availability",
			wantDisposition: api.RuleDispositionAdvisory,
			wantStatus:      api.MetadataEvidenceStatusUnavailable,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			subject := lumeValidationSubject()
			if test.mutate != nil {
				test.mutate(&subject)
			}
			failures, err := ValidationPolicy().Check(context.Background(), subject, nil)
			if err != nil {
				t.Fatalf("validate LUME subject: %v", err)
			}
			if test.wantRule == "" {
				if len(failures) != 0 {
					t.Fatalf("unexpected failures: %#v", failures)
				}
				return
			}
			requireLUMEValidationFailure(t, failures, test.wantRule, test.wantDisposition, test.wantStatus)
		})
	}
}

func TestRulesRequireEncodeSettings(t *testing.T) {
	t.Parallel()
	if !Rules().RequireValidMISetting {
		t.Fatal("LUME encode-settings rule is disabled")
	}
}

func lumeValidationSubject() api.TrackerValidationSubject {
	return api.TrackerValidationSubject{
		Tracker:       "LUME",
		LanguageFacts: lumeTestLanguageFacts("English", []string{"English"}, []string{"English"}),
		Type:          "WEBDL",
		Container:     "mkv",
		Release:       api.ReleaseInfo{Resolution: "1080p"},
		PackageFacts: api.PackageFacts{
			Status:         api.MetadataEvidenceStatusComplete,
			KnownFileCount: 1,
			MediaFileCount: 1,
		},
		MediaFileFacts: api.MediaFileFacts{
			Status:            api.MetadataEvidenceStatusComplete,
			TechnicalStatus:   api.MetadataEvidenceStatusComplete,
			LanguageStatus:    api.MetadataEvidenceStatusComplete,
			ExpectedFileCount: 1,
			OriginalLanguage:  "English",
			Files: []api.MediaFileFact{{
				FileName:          "Example.Release.2026.1080p.WEB-DL-GRP.mkv",
				Container:         "MKV",
				Source:            "WEB",
				Resolution:        "1080p",
				VideoCodec:        "AVC",
				BitDepth:          "8",
				VideoTrackCount:   1,
				AudioLanguages:    []string{"English"},
				SubtitleLanguages: []string{"English"},
			}},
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
		AvailabilityFacts: api.AvailabilityFacts{Status: api.MetadataEvidenceStatusUnavailable},
	}
}

func requireLUMEValidationFailure(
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

// lumeTestLanguageFacts models inspected, identified programme streams and full
// embedded subtitles so unrelated fixtures satisfy the current facts contract.
func lumeTestLanguageFacts(original string, programme, subtitles []string) api.LanguageFacts {
	media := api.MediaFacts{
		OriginalLanguage:      original,
		SubtitleLanguages:     subtitles,
		TrackCoverageComplete: true,
		PrimaryAudioTrackID:   "audio-0",
	}
	for index, language := range programme {
		media.Tracks = append(media.Tracks, api.MediaTrackFacts{
			ID:               "audio-" + strconv.Itoa(index),
			StreamOrder:      index,
			StreamOrderKnown: true,
			Kind:             api.MediaTrackAudio,
			Role:             api.AudioRoleProgramme,
			Title:            language + " main audio",
			Languages:        []string{language},
			Codec:            "AC-3",
			Default:          index == 0,
		})
	}
	for index, language := range subtitles {
		media.Tracks = append(media.Tracks, api.MediaTrackFacts{
			ID:        "subtitle-" + strconv.Itoa(index),
			Kind:      api.MediaTrackSubtitle,
			Title:     language + " subtitles",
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

func TestLumeFullEnglishSubtitleAndPermittedDubBoundaries(t *testing.T) {
	t.Parallel()
	subject := lumeValidationSubject()
	subject.LanguageFacts = lumeTestLanguageFacts("Japanese", []string{"Japanese", "English", "German"}, []string{"English (Full)"})
	if failures := languageAssessment(subject); len(failures) != 0 {
		t.Fatalf("permitted extra dubs/full subtitle correction blocked: %+v", failures)
	}
	subject.LanguageFacts = lumeTestLanguageFacts("Japanese", []string{"Japanese", "English"}, []string{"English (Forced)"})
	requireLUMEValidationFailure(t, languageAssessment(subject), "language_subtitle_coverage", api.RuleDispositionStrict, api.MetadataEvidenceStatusPartial)
	subject.LanguageFacts = lumeTestLanguageFacts("English", []string{"English"}, nil)
	requireLUMEValidationFailure(t, languageAssessment(subject), "language_subtitles", api.RuleDispositionStrict, api.MetadataEvidenceStatusComplete)
	subject.Type = "DISC"
	if failures := languageAssessment(subject); len(failures) != 0 {
		t.Fatalf("full-disc subtitles changed: %+v", failures)
	}
}
