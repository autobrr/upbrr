// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"slices"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/pkg/api"
)

func reviewedLSTEncode(t *testing.T) api.TrackerValidationSubject {
	t.Helper()
	subject := exceptionTestSubject(t, "mkv", "Blu-ray", "x264")
	subject.Type = "ENCODE"
	subject.Release.Resolution = "1080p"
	subject.Assessments.MediaInfoEncodeSettings = api.EncodeSettingsStatusPresent
	return subject
}

func TestLSTSourceReviewBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*api.TrackerValidationSubject)
		rule   string
		status api.MetadataEvidenceStatus
	}{
		{name: "reviewed encode"},
		{
			name:   "prohibited source",
			change: func(s *api.TrackerValidationSubject) { s.Source = "CAM" },
			rule:   "lst_prohibited_source",
			status: api.MetadataEvidenceStatusComplete,
		},
		{
			name:   "missing review",
			change: func(s *api.TrackerValidationSubject) { s.QuestionnaireAnswers = nil },
		},
		{
			name: "wrong rate control",
			change: func(s *api.TrackerValidationSubject) {
				s.QuestionnaireAnswers[sourceQuestionKey(*s, "encode_rate_control")] = "other"
			},
		},
		{
			name: "uncropped",
			change: func(s *api.TrackerValidationSubject) {
				s.QuestionnaireAnswers[sourceQuestionKey(*s, "encode_crop")] = "entirely_uncropped"
			},
		},
		{name: "imperfect crop permitted", change: func(s *api.TrackerValidationSubject) {
			s.QuestionnaireAnswers[sourceQuestionKey(*s, "encode_crop")] = "imperfect_crop"
		}},
		{
			name: "settings missing",
			change: func(s *api.TrackerValidationSubject) {
				s.Assessments.MediaInfoEncodeSettings = api.EncodeSettingsStatusMissing
			},
			rule:   "lst_encode_settings",
			status: api.MetadataEvidenceStatusComplete,
		},
		{
			name: "settings unknown",
			change: func(s *api.TrackerValidationSubject) {
				s.Assessments.MediaInfoEncodeSettings = api.EncodeSettingsStatusUnknown
			},
		},
		{
			name:   "720p x265",
			change: func(s *api.TrackerValidationSubject) { s.Release.Resolution = "720p"; s.VideoEncoder = "x265" },
			rule:   "lst_encode_resolution_codec",
			status: api.MetadataEvidenceStatusComplete,
		},
		{
			name:   "unsupported encoder",
			change: func(s *api.TrackerValidationSubject) { s.VideoEncoder = "NVENC" },
			rule:   "lst_encode_encoder",
			status: api.MetadataEvidenceStatusComplete,
		},
		{
			name:   "codec cannot prove encoder",
			change: func(s *api.TrackerValidationSubject) { s.VideoEncoder = "H.264" },
		},
		{name: "legacy preservation encoder", change: func(s *api.TrackerValidationSubject) { s.VideoEncoder = "XviD"; s.Release.Resolution = "480p" }},
		{name: "remux excludes encode checks", change: func(s *api.TrackerValidationSubject) { s.Type = "REMUX"; s.QuestionnaireAnswers = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subject := reviewedLSTEncode(t)
			if tc.change != nil {
				tc.change(&subject)
			}
			failures := requiredSourceFailures(t, subject)
			if tc.rule == "" {
				if len(failures) != 0 {
					t.Fatalf("failures = %#v", failures)
				}
				return
			}
			if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
				return f.Rule == tc.rule && f.EvidenceStatus == tc.status && (f.Disposition == api.RuleDispositionWaivable || tc.rule == "lst_prohibited_source" && f.Disposition == api.RuleDispositionStrict)
			}) {
				t.Fatalf("failures = %#v", failures)
			}
		})
	}
}

func TestLSTRetailWorkprintAndBelowHDSource(t *testing.T) {
	subject := exceptionTestSubject(t, "mkv", "Workprint", "")
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("unknown workprint = %#v", failures)
	}
	subject.QuestionnaireAnswers[sourceQuestionKey(subject, "workprint_retail")] = "official_retail"
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("retail workprint = %#v", failures)
	}
	subject = reviewedLSTEncode(t)
	subject.Release.Resolution = "576p"
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("below-HD source = %#v", failures)
	}
	subject.QuestionnaireAnswers[sourceQuestionKey(subject, "encode_source_resolution")] = "source_supports_hd"
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("HD source = %#v", failures)
	}
}

func TestLSTFinishedSeasonEvidenceIsSourceBound(t *testing.T) {
	subject := exceptionTestSubject(t, "mkv", "WEB-DL", "")
	subject.Identity.Category = api.CanonicalCategoryTV
	subject.EpisodeInt = 1
	subject.ProviderMetadata = api.SourceScopedMetadata{
		SourcePath: subject.SourcePath,
		Generation: subject.Identity.Generation,
		TVDB:       &api.TVDBMetadata{Status: "Ended"},
	}
	failures := requiredSourceFailures(t, subject)
	if len(failures) != 1 || failures[0].Rule != "lst_finished_season_episode" {
		t.Fatalf("ended = %#v", failures)
	}
	subject.ProviderMetadata.Generation++
	failures = requiredSourceFailures(t, subject)
	if len(failures) != 0 {
		t.Fatalf("stale metadata = %#v", failures)
	}
	subject.TVPack = true
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("season pack = %#v", failures)
	}
}

func TestLSTSourceReviewBindsEveryResource(t *testing.T) {
	subject := reviewedLSTEncode(t)
	subject.MediaFileFacts = api.MediaFileFacts{ExpectedFileCount: 2, Files: []api.MediaFileFact{{
		Container:           "mkv",
		Source:              "Blu-ray",
		VideoEncoder:        "x264",
		Resolution:          "1080p",
		EncodeSettingsKnown: true,
		HasEncodeSettings:   true,
	}, {
		Container:           "mkv",
		Source:              "CAM",
		VideoEncoder:        "x264",
		Resolution:          "1080p",
		EncodeSettingsKnown: true,
		HasEncodeSettings:   true,
	}}}
	failures := requiredSourceFailures(t, subject)
	if !slices.ContainsFunc(failures, func(f api.RuleFailure) bool {
		return f.Rule == "lst_resource_prohibited_source" && f.EvidenceStatus == api.MetadataEvidenceStatusComplete
	}) {
		t.Fatalf("secondary prohibited source = %#v", failures)
	}
	if slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.QuestionnaireInput }) {
		t.Fatalf("resource changes recreated a retired question: %#v", failures)
	}
	subject.MediaFileFacts.Files[1].Source = "Blu-ray"
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("reviewed pack = %#v", failures)
	}
	subject.MediaFileFacts.Files[1].Resolution = "720p"
	subject.MediaFileFacts.Files[1].VideoEncoder = "x265"
	if failures := requiredSourceFailures(t, subject); !slices.ContainsFunc(failures, func(f api.RuleFailure) bool { return f.Rule == "lst_resource_encode_resolution_codec" }) {
		t.Fatalf("secondary encode violation = %#v", failures)
	}
	subject.AnimeKnown = true
	subject.MediaFileFacts.Files[1].Resolution = "1080p"
	subject.MediaFileFacts.Files[1].VideoEncoder = "av1"
	subject.MediaFileFacts.Files[1].VideoCodec = "AV1"
	requireLSTValidationFailure(t, requiredSourceFailures(t, subject), "lst_resource_encode_av1_anime", api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete)
}

func TestLSTMeasuredEncoderAndAV1Settings(t *testing.T) {
	subject := reviewedLSTEncode(t)
	subject.VideoEncoder = ""
	subject.VideoEncode = "x264"
	failures := requiredSourceFailures(t, subject)
	if len(failures) != 0 {
		t.Fatalf("unknown encoder became a violation: %#v", failures)
	}
	if !slices.ContainsFunc(sourceValidationFailures(subject), func(f api.RuleFailure) bool {
		return f.Rule == "guidance_lst_encode_encoder_evidence" && f.Disposition == api.RuleDispositionAdvisory
	}) {
		t.Fatal("naming encoder suppressed unknown-identity guidance")
	}
	subject.VideoEncoder = "AV1"
	subject.VideoCodec = "AV1"
	subject.HasEncodeSettings = true
	subject.Assessments.MediaInfoEncodeSettings = api.EncodeSettingsStatusNotApplicable
	if failures := requiredSourceFailures(t, subject); len(failures) != 0 {
		t.Fatalf("measured AV1 settings rejected: %#v", failures)
	}
	if !slices.ContainsFunc(sourceValidationFailures(subject), func(f api.RuleFailure) bool {
		return f.Rule == "guidance_lst_encode_av1_anime_evidence" && f.Disposition == api.RuleDispositionAdvisory && f.EvidenceStatus == api.MetadataEvidenceStatusPartial
	}) {
		t.Fatalf("unknown-anime AV1 encode omitted classification guidance: %#v", sourceValidationFailures(subject))
	}
}

func TestLSTAV1EncodeAnimeOnlyBoundaries(t *testing.T) {
	t.Parallel()

	subject := reviewedLSTEncode(t)
	subject.VideoEncoder = "av1"
	subject.VideoCodec = "AV1"
	subject.AnimeKnown = true
	subject.Anime = false

	failures := requiredSourceFailures(t, subject)
	requireLSTValidationFailure(t, failures, "lst_encode_av1_anime", api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete)

	nonAnimeKey := sourceQuestionKey(subject, "encode_av1_anime")
	subject.Anime = true
	if got := sourceValidationFailures(subject); slices.ContainsFunc(got, func(f api.RuleFailure) bool {
		return f.Rule == "lst_encode_av1_anime" || f.Rule == "guidance_lst_encode_av1_anime_evidence"
	}) {
		t.Fatalf("anime 1080p AV1 encode rejected or flagged: %#v", got)
	}
	if nonAnimeKey == sourceQuestionKey(subject, "encode_av1_anime") {
		t.Fatal("sourceQuestionKey did not bind anime classification")
	}
	subject.Anime = false
	subject.Release.Resolution = "2160p"
	requireLSTValidationFailure(t, requiredSourceFailures(t, subject), "lst_encode_av1_anime", api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete)

	// 720p AV1 remains disallowed even for anime, without spurious anime-unknown guidance.
	for _, animeKnown := range []bool{true, false} {
		s := reviewedLSTEncode(t)
		s.Release.Resolution = "720p"
		s.VideoEncoder = "av1"
		s.VideoCodec = "AV1"
		s.AnimeKnown = animeKnown
		s.Anime = animeKnown
		all := sourceValidationFailures(s)
		requireLSTValidationFailure(t, all, "lst_encode_resolution_codec", api.RuleDispositionWaivable, api.MetadataEvidenceStatusComplete)
		if slices.ContainsFunc(all, func(f api.RuleFailure) bool {
			return f.Rule == "lst_encode_av1_anime" || f.Rule == "guidance_lst_encode_av1_anime_evidence"
		}) {
			t.Fatalf("720p AV1 (animeKnown=%t) emitted redundant anime finding: %#v", animeKnown, all)
		}
	}

	// WEB-DL AV1 remains allowed for non-anime titles.
	webdl := reviewedLSTEncode(t)
	webdl.Type = "WEBDL"
	webdl.Source = "WEB-DL"
	webdl.VideoEncoder = ""
	webdl.VideoCodec = "AV1"
	webdl.AnimeKnown = true
	webdl.Anime = false
	if got := requiredSourceFailures(t, webdl); len(got) != 0 {
		t.Fatalf("non-anime AV1 WEB-DL rejected: %#v", got)
	}
}

// Known or conflicting finale evidence belongs to the shared season rule, so an
// ended series must not add a second local warning.
func TestLSTEndedSeriesFallbackDefersToSeasonFinale(t *testing.T) {
	t.Parallel()

	const ended, guidance = "lst_finished_season_episode", "guidance_lst_episode_season"
	partialFolder := func(s *api.TrackerValidationSubject) {
		s.TVPack = true
		s.EpisodeInt = 0
		s.EpisodeCoverage = api.EpisodeCoverage{
			Status:   api.MetadataEvidenceStatusComplete,
			Part:     "Part.1",
			Episodes: []int{1, 2, 3, 4},
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*api.TrackerValidationSubject)
		want   string
	}{
		{"confirmed finale", func(*api.TrackerValidationSubject) {}, ""},
		{"conflicting finale", func(s *api.TrackerValidationSubject) {
			s.SeasonFinale = api.SeasonFinaleEvidence{Status: api.MetadataEvidenceStatusContradictory, Season: 1}
		}, ""},
		{"complete season", func(s *api.TrackerValidationSubject) { s.EpisodeCoverage.CompleteSeason = true }, ""},
		{"conflicting coverage", func(s *api.TrackerValidationSubject) {
			s.EpisodeCoverage.Status = api.MetadataEvidenceStatusContradictory
		}, guidance},
		{"date-only finale", func(s *api.TrackerValidationSubject) { s.SeasonFinale.Status = api.MetadataEvidenceStatusPartial }, ended},
		{"other season finale", func(s *api.TrackerValidationSubject) { s.SeasonFinale.Season = 2 }, ended},
		{"partial season folder with confirmed finale", partialFolder, ""},
		{"partial season folder with ended series fallback", func(s *api.TrackerValidationSubject) {
			partialFolder(s)
			s.SeasonFinale.Status = api.MetadataEvidenceStatusPartial
		}, ended},
		{"whole season pack exempt", func(s *api.TrackerValidationSubject) {
			s.TVPack = true
			s.EpisodeInt = 0
			s.SeasonFinale = api.SeasonFinaleEvidence{}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := exceptionTestSubject(t, "mkv", "WEB-DL", "")
			subject.Identity.Category = api.CanonicalCategoryTV
			subject.SeasonInt, subject.EpisodeInt = 1, 3
			subject.ProviderMetadata = api.SourceScopedMetadata{
				SourcePath: subject.SourcePath,
				Generation: subject.Identity.Generation,
				TVDB:       &api.TVDBMetadata{Status: "Ended"},
			}
			subject.SeasonFinale = api.SeasonFinaleEvidence{
				Status:  api.MetadataEvidenceStatusComplete,
				Season:  1,
				Episode: 10,
			}
			tc.mutate(&subject)
			var got []string
			for _, failure := range sourceValidationFailures(subject) {
				if failure.Rule == ended || failure.Rule == guidance {
					got = append(got, failure.Rule)
				}
			}
			if strings.Join(got, ",") != tc.want {
				t.Fatalf("season findings = %q, want %q", got, tc.want)
			}
		})
	}
}

func requiredSourceFailures(t *testing.T, subject api.TrackerValidationSubject) []api.RuleFailure {
	t.Helper()
	return slices.DeleteFunc(withoutLSTStreamProcessingGuidance(t, sourceValidationFailures(subject)), func(f api.RuleFailure) bool { return f.Disposition == api.RuleDispositionAdvisory })
}
