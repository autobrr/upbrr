// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package aither

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/metadata"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestAitherRemuxLanguageMarkerUsesProgrammeFacts(t *testing.T) {
	for _, test := range []struct {
		name, releaseType, discType string
		aggregate, programme        []string
		want                        string
	}{
		{"remux uses finalized programme facts", "REMUX", "", []string{"English"}, []string{"Japanese"}, "JAPANESE"},
		{"disc-sourced remux uses programme facts", "REMUX", "BDMV", []string{"English"}, []string{"Japanese"}, "JAPANESE"},
		{"disc-sourced silent remux keeps marker", "REMUX", "DVD", nil, []string{"ZXX"}, "ZXX"},
	} {
		t.Run(test.name, func(t *testing.T) {
			subject := api.UploadSubject{
				Type:           test.releaseType,
				DiscType:       test.discType,
				AudioLanguages: test.aggregate,
				LanguageFacts:  aitherTestLanguageFacts("Japanese", test.programme, nil),
			}
			if got := aitherLanguage(subject); got != test.want {
				t.Fatalf("language marker = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAitherStructuredReleaseNamePolicy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		request   api.ReleaseNameRequest
		languages []string
		configure func(*api.UploadSubject)
		want      string
	}{
		{
			name: "language marker has its own role when title collides",
			request: api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "ENCODE",
				Title:       "JAPANESE 1080p Cut Tales",
				Year:        2026,
				Resolution:  "1080p",
				Source:      "BluRay",
				Edition:     "Collector's",
				Audio:       "DD 5.1",
				VideoEncode: "x264",
				Tag:         "-GRP",
			},
			languages: []string{"Japanese"},
			want:      "JAPANESE 1080p Cut Tales 2026 JAPANESE 1080p BluRay DD 5.1 x264-GRP",
		},
		{
			name: "DVD rip moves structured resolution and video encode",
			request: api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "DVDRIP",
				Title:       "Example Release",
				Year:        2026,
				Resolution:  "480p",
				Source:      "DVD",
				Audio:       "DD 1.0",
				VideoEncode: "x264",
				Tag:         "-GRP",
			},
			want: "Example Release 2026 480p DVDRip DD 1.0 x264-GRP",
		},
		{
			name:      "DVD rip moves suffixed dual audio marker before audio",
			languages: []string{"Japanese", "English"},
			request: api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "DVDRIP",
				Title:       "Example Release",
				Year:        2026,
				Resolution:  "480p",
				Source:      "DVD",
				Audio:       "DD 1.0 Dual-Audio",
				VideoEncode: "x264",
				Tag:         "-GRP",
			},
			want: "Example Release 2026 480p DVDRip Dual-Audio DD 1.0 x264-GRP",
		},
		{
			name:      "DVD remux keeps dual audio marker between video codec and audio",
			languages: []string{"Japanese", "English"},
			request: api.ReleaseNameRequest{
				Category:   "MOVIE",
				Type:       "REMUX",
				Title:      "Example Release",
				Year:       2026,
				Resolution: "480p",
				Source:     "NTSC DVD",
				Audio:      "Dual-Audio DD 1.0",
				VideoCodec: "MPEG-2",
				Tag:        "-GRP",
			},
			want: "Example Release 2026 480p NTSC DVD REMUX MPEG-2 Dual-Audio DD 1.0-GRP",
		},
		{
			name: "DVD rip omits video encode when audio marker is absent",
			request: api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "DVDRIP",
				Title:       "Example Release",
				Year:        2026,
				Resolution:  "480p",
				Source:      "DVD",
				VideoEncode: "x264",
				Tag:         "-GRP",
			},
			want: "Example Release 2026 480p DVDRip-GRP",
		},
		{
			name: "DVD disc anchors resolution on DVD system when source is absent",
			request: api.ReleaseNameRequest{
				Category:   "MOVIE",
				Type:       "DISC",
				DiscType:   "DVD",
				Title:      "Example Release",
				Year:       2026,
				Resolution: "480p",
				Source:     "PAL DVD",
				DVDSize:    "DVD5",
				Audio:      "DD 1.0",
				VideoCodec: "MPEG-2",
				Tag:        "-GRP",
			},
			want: "Example Release 2026 480p PAL DVD5 MPEG-2 DD 1.0-GRP",
		},
		{
			name: "DVD disc retains cut and presentation before repack",
			request: api.ReleaseNameRequest{
				Category:     "MOVIE",
				Type:         "DISC",
				DiscType:     "DVD",
				Title:        "Example Release",
				Year:         2026,
				Cut:          "Extended Cut",
				Edition:      "Collector's",
				Presentation: "Open Matte",
				Repack:       "REPACK",
				Resolution:   "480p",
				Source:       "PAL DVD",
				DVDSize:      "DVD5",
				Audio:        "DD 1.0",
				VideoCodec:   "MPEG-2",
				Tag:          "-GRP",
			},
			want: "Example Release 2026 Extended Cut Open Matte REPACK 480p PAL DVD5 MPEG-2 DD 1.0-GRP",
		},
		{
			name: "TVDB locale and year are independent structured components",
			request: api.ReleaseNameRequest{
				Category:    "TV",
				Type:        "WEBDL",
				Title:       "Canonical Name",
				AltTitle:    "AKA Original Name",
				Year:        2024,
				Season:      "S01",
				Episode:     "E01",
				Resolution:  "1080p",
				Audio:       "DD+ 5.1",
				VideoEncode: "H.264",
				Tag:         "-GRP",
			},
			languages: []string{"English"},
			configure: func(subject *api.UploadSubject) {
				subject.ProviderMetadata.TVDB = &api.TVDBMetadata{
					TVDBID:      1,
					NameEnglish: "TVDB Series",
					NameDisambiguation: api.TVDBNameDisambiguation{
						CanonicalName: "TVDB Canonical Name",
						Status:        api.MetadataEvidenceStatusComplete,
						Source:        "tvdb-name/v1",
						SeriesYear:    2026,
						Locale:        "US",
						IncludeYear:   true,
						IncludeLocale: true,
					},
				}
			},
			want: "Canonical Name AKA Original Name US 2026 S01E01 1080p WEB-DL DD+ 5.1 H.264-GRP",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			subject := aitherGeneratedSubject(t, test.request, test.languages)
			if test.configure != nil {
				test.configure(&subject)
			}
			if got := aitherReviewedName(t, subject, nil); got != test.want {
				t.Fatalf("reviewed name = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAitherStructuredPolicyPreservesManualAndOpaqueNames(t *testing.T) {
	t.Parallel()
	subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "DVDRIP",
		Title:       "Example Release",
		Year:        2026,
		Resolution:  "480p",
		Source:      "PAL DVD",
		Audio:       "DD 1.0",
		VideoEncode: "x264",
		Tag:         "-GRP",
	}, []string{"Japanese"})
	override := "Exact Manual AITHER Name-GRP"
	if got := aitherReviewedName(t, subject, &override); got != override {
		t.Fatalf("opaque override = %q, want %q", got, override)
	}
	manual := subject
	manual.GeneratedName = manual.GeneratedName.Clone()
	markAitherManual(t, manual.GeneratedName, api.NameRoleSource)
	for index := range manual.GeneratedName.Components {
		if manual.GeneratedName.Components[index].Role == api.NameRoleSource {
			manual.GeneratedName.Components[index].Present = true
		}
	}
	manual.ReleaseName = manual.GeneratedName.Render().Name
	if got := aitherReviewedName(t, manual, nil); !strings.Contains(got, "PAL DVD") {
		t.Fatalf("manual source was changed: %q", got)
	}
	manualDualAudio := aitherGeneratedSubject(t, api.ReleaseNameRequest{
		Category:    "MOVIE",
		Type:        "DVDRIP",
		Title:       "Example Release",
		Year:        2026,
		Resolution:  "480p",
		Source:      "DVD",
		Audio:       "DD 1.0 Dual-Audio",
		VideoEncode: "x264",
		Tag:         "-GRP",
	}, nil)
	manualDualAudio.GeneratedName = manualDualAudio.GeneratedName.Clone()
	markAitherManual(t, manualDualAudio.GeneratedName, api.NameRoleDualAudio)
	manualDualAudio.ReleaseName = manualDualAudio.GeneratedName.Render().Name
	if got, want := aitherReviewedName(t, manualDualAudio, nil), "Example Release 2026 480p DVDRip DD 1.0 Dual-Audio x264-GRP"; got != want {
		t.Fatalf("manual dual-audio name = %q, want %q", got, want)
	}
}

func TestAitherCanonicalCutPresentationAndEdition(t *testing.T) {
	t.Parallel()
	request := api.ReleaseNameRequest{
		Category:     "MOVIE",
		Type:         "WEBDL",
		Title:        "Collector's Cut IMAX Story",
		Year:         2026,
		Cut:          "Extended Cut",
		Edition:      "Collector's Cut",
		Presentation: "Open Matte IMAX",
		Resolution:   "1080p",
		VideoEncode:  "H.264",
		Tag:          "-GRP",
	}
	subject := aitherGeneratedSubject(t, request, []string{"Japanese"})
	if got, want := aitherReviewedName(t, subject, nil), "Collector's Cut IMAX Story 2026 JAPANESE Extended Cut Open Matte IMAX 1080p WEB-DL H.264-GRP"; got != want {
		t.Fatalf("canonical modifiers = %q, want %q", got, want)
	}
	if edition, ok := subject.GeneratedName.Component(api.NameRoleEdition); !ok || !edition.Present || edition.AvailableValue != request.Edition {
		t.Fatalf("tracker projection changed canonical edition: %+v", edition)
	}
	manual := subject
	manual.GeneratedName = subject.GeneratedName.Clone()
	markAitherManual(t, manual.GeneratedName, api.NameRoleEdition)
	for index := range manual.GeneratedName.Components {
		component := &manual.GeneratedName.Components[index]
		if component.Role == api.NameRoleCut || component.Role == api.NameRolePresentation {
			component.Manual, component.Present = true, false
		}
	}
	manual.ReleaseName = manual.GeneratedName.Render().Name
	if got, want := aitherReviewedName(t, manual, nil), "Collector's Cut IMAX Story 2026 JAPANESE Collector's Cut 1080p WEB-DL H.264-GRP"; got != want {
		t.Fatalf("manual modifier choices = %q, want %q", got, want)
	}
	opaque := subject
	opaque.GeneratedName = nil
	if got := aitherReviewedName(t, opaque, nil); got != opaque.ReleaseName {
		t.Fatalf("opaque name = %q, want %q", got, opaque.ReleaseName)
	}
}

func TestAitherCanonicalEditionSet(t *testing.T) {
	t.Parallel()
	request := api.ReleaseNameRequest{
		Category:     "MOVIE",
		Type:         "WEBDL",
		Title:        "2in1 Extended Collector's Open Matte Story",
		Year:         2026,
		EditionSet:   "2in1",
		Cut:          "Extended",
		Edition:      "Collector's",
		Presentation: "Open Matte",
		Resolution:   "1080p",
		VideoEncode:  "H.264",
		Tag:          "-GRP",
	}
	subject := aitherGeneratedSubject(t, request, []string{"Japanese"})
	if got, want := aitherReviewedName(t, subject, nil), "2in1 Extended Collector's Open Matte Story 2026 JAPANESE 2in1 1080p WEB-DL H.264-GRP"; got != want {
		t.Fatalf("WEB edition set = %q, want %q", got, want)
	}
	request.Type, request.DiscType = "DISC", "DVD"
	request.Repack, request.Resolution, request.Source = "REPACK", "480p", "PAL DVD"
	request.DVDSize, request.Audio, request.VideoCodec, request.VideoEncode = "DVD5", "DD 1.0", "MPEG-2", ""
	subject = aitherGeneratedSubject(t, request, nil)
	if got, want := aitherReviewedName(t, subject, nil), "2in1 Extended Collector's Open Matte Story 2026 2in1 REPACK 480p PAL DVD5 MPEG-2 DD 1.0-GRP"; got != want {
		t.Fatalf("DVD edition set = %q, want %q", got, want)
	}
}

func TestAitherTVDBDisambiguationRequiresCurrentMatchingIdentity(t *testing.T) {
	t.Parallel()
	request := api.ReleaseNameRequest{
		Category:    "TV",
		Type:        "WEBDL",
		Title:       "Example Series",
		AltTitle:    "AKA Original",
		Year:        2024,
		Season:      "S01",
		Episode:     "E01",
		Resolution:  "1080p",
		Audio:       "DD+ 5.1",
		VideoEncode: "H.264",
		Tag:         "-GRP",
	}
	tests := []struct {
		name      string
		configure func(*api.UploadSubject)
	}{
		{name: "missing evidence", configure: func(*api.UploadSubject) {}},
		{name: "stale snapshot", configure: func(subject *api.UploadSubject) {
			subject.SourcePath, subject.Identity.SourcePath, subject.ProviderMetadata.SourcePath = "current", "current", "stale"
			subject.ProviderMetadata.TVDB = aitherTVDBEvidence()
		}},
		{name: "conflicting TVDB identity", configure: func(subject *api.UploadSubject) {
			subject.ProviderMetadata.TVDB = &api.TVDBMetadata{
				TVDBID:      2,
				NameEnglish: "TVDB Series",
				NameDisambiguation: api.TVDBNameDisambiguation{
					CanonicalName: "Other Series",
					Status:        api.MetadataEvidenceStatusComplete,
					Source:        "tvdb-name/v1",
					SeriesYear:    2030,
					Locale:        "US",
					IncludeYear:   true,
					IncludeLocale: true,
				},
			}
		}},
		{
			name: "manual title",
			configure: func(subject *api.UploadSubject) {
				markAitherManual(t, subject.GeneratedName, api.NameRoleTitle)
				subject.ReleaseName = subject.GeneratedName.Render().Name
				subject.ProviderMetadata.TVDB = aitherTVDBEvidence()
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			subject := aitherGeneratedSubject(t, request, []string{"English"})
			want := subject.ReleaseName
			test.configure(&subject)
			if got := aitherReviewedName(t, subject, nil); got != want {
				t.Fatalf("reviewed name = %q, want unchanged %q", got, want)
			}
		})
	}
}

func aitherTVDBEvidence() *api.TVDBMetadata {
	return &api.TVDBMetadata{
		TVDBID:      1,
		NameEnglish: "TVDB Series",
		NameDisambiguation: api.TVDBNameDisambiguation{
			CanonicalName: "TVDB Series",
			Status:        api.MetadataEvidenceStatusComplete,
			Source:        "tvdb-name/v1",
			SeriesYear:    2030,
			Locale:        "US",
			IncludeYear:   true,
			IncludeLocale: true,
		},
	}
}

func TestAitherProfileUsesStructuredPolicy(t *testing.T) {
	t.Parallel()
	policy := unit3d.NewWithProfile(Profile()).ReleaseNamePolicy()
	if policy.Structured == nil || policy.Resolver != nil {
		t.Fatalf("AITHER policy = %#v", policy)
	}
}

func TestAitherHDDVDNumbering(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, category, season, episode, want string
		manualOmission                        bool
	}{
		{
			name:     "TV episode",
			category: "TV",
			season:   "S02",
			episode:  "E03",
			want:     "Example Release S02E03 1080p HDDVD VC-1 DD+ 5.1-GRP",
		},
		{
			name:     "TV season",
			category: "TV",
			season:   "S02",
			want:     "Example Release S02 1080p HDDVD VC-1 DD+ 5.1-GRP",
		},
		{
			name:     "unknown numbering",
			category: "TV",
			want:     "Example Release 1080p HDDVD VC-1 DD+ 5.1-GRP",
		},
		{
			name:           "manual omission",
			category:       "TV",
			season:         "S02",
			episode:        "E03",
			manualOmission: true,
			want:           "Example Release 1080p HDDVD VC-1 DD+ 5.1-GRP",
		},
		{
			name:     "movie",
			category: "MOVIE",
			season:   "S02",
			episode:  "E03",
			want:     "Example Release 1080p HDDVD VC-1 DD+ 5.1-GRP",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
				Category:   test.category,
				Type:       "DISC",
				DiscType:   "HDDVD",
				Source:     "HDDVD",
				Title:      "Example Release",
				Season:     test.season,
				Episode:    test.episode,
				Resolution: "1080p",
				VideoCodec: "VC-1",
				Audio:      "DD+ 5.1",
				Tag:        "-GRP",
			}, []string{"English"})
			if test.manualOmission {
				markAitherManual(t, subject.GeneratedName, api.NameRoleSeason)
				markAitherManual(t, subject.GeneratedName, api.NameRoleEpisode)
				for index := range subject.GeneratedName.Components {
					component := &subject.GeneratedName.Components[index]
					if component.Role == api.NameRoleSeason || component.Role == api.NameRoleEpisode {
						component.Present = false
					}
				}
				rendered := subject.GeneratedName.Render()
				subject.ReleaseName, subject.ReleaseNameNoTag = rendered.Name, rendered.NameNoTag
			}
			if got := aitherReviewedName(t, subject, nil); got != test.want {
				t.Fatalf("reviewed name = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAitherAbsentAudioPreservesManualAndUnknownNames(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, audio, want string
		absent, manual    bool
	}{
		{name: "unknown audio", want: "Example Film 2026 576p WEB-DL H.264-GRP"},
		{
			name:   "manual audio",
			audio:  "Custom Audio 2.0",
			absent: true,
			manual: true,
			want:   "Example Film 2026 576p WEB-DL Custom Audio 2.0 H.264-GRP",
		},
		{
			name:   "manual omission",
			absent: true,
			manual: true,
			want:   "Example Film 2026 576p WEB-DL H.264-GRP",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "WEBDL",
				Title:       "Example Film",
				Year:        2026,
				Resolution:  "576p",
				Audio:       test.audio,
				VideoEncode: "H.264",
				Tag:         "-GRP",
			}, nil)
			subject.LanguageFacts.AudioAbsent = test.absent
			if test.manual {
				markAitherManual(t, subject.GeneratedName, api.NameRoleAudio)
			}
			if got := aitherReviewedName(t, subject, nil); got != test.want {
				t.Fatalf("reviewed name = %q, want %q", got, test.want)
			}
			override := "Exact Manual Name-GRP"
			if got := aitherReviewedName(t, subject, &override); got != override {
				t.Fatalf("manual name = %q, want %q", got, override)
			}
		})
	}
}

func TestAitherOrdinaryTVFormats(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, releaseType, discType, source, want string
	}{
		{"WEB download", "WEBDL", "", "", "1080p WEB-DL DD 5.1 x264"},
		{"WEB rip", "WEBRIP", "", "", "1080p WEBRip DD 5.1 x264"},
		{"encode", "ENCODE", "", "BluRay", "1080p BluRay DD 5.1 x264"},
		{"Blu-ray remux", "REMUX", "", "BluRay", "1080p BluRay REMUX AVC DD 5.1"},
		{"HDDVD remux", "REMUX", "", "HDDVD", "1080p HDDVD REMUX AVC DD 5.1"},
		{"Blu-ray disc", "DISC", "BDMV", "BluRay", "1080p BluRay AVC DD 5.1"},
		{"DVD remux", "REMUX", "", "PAL DVD", "576p PAL DVD REMUX MPEG-2 DD 5.1"},
		{"DVD disc", "DISC", "DVD", "PAL DVD", "576p PAL DVD9 MPEG-2 DD 5.1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolution, codec := "1080p", "AVC"
			if test.source == "PAL DVD" {
				resolution, codec = "576p", "MPEG-2"
			}
			subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
				Category:    "TV",
				Type:        test.releaseType,
				DiscType:    test.discType,
				Source:      test.source,
				Title:       "Example Series",
				Season:      "S02",
				Episode:     "E03",
				Resolution:  resolution,
				DVDSize:     "DVD9",
				VideoCodec:  codec,
				VideoEncode: "x264",
				Audio:       "DD 5.1",
				Tag:         "-GRP",
			}, []string{"English"})
			if got, want := aitherReviewedName(t, subject, nil), "Example Series S02E03 "+test.want+"-GRP"; got != want {
				t.Fatalf("reviewed name = %q, want %q", got, want)
			}
		})
	}
}

func TestAitherAutomaticDualAudioPreservesManualComponents(t *testing.T) {
	t.Parallel()
	for _, role := range []api.ReleaseNameRole{api.NameRoleAudio, api.NameRoleDualAudio, api.NameRoleVideoEncode} {
		t.Run(string(role), func(t *testing.T) {
			subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
				Category:    "MOVIE",
				Type:        "DVDRIP",
				Title:       "Example Film",
				Year:        2026,
				Resolution:  "480p",
				Audio:       "Dual-Audio DD 5.1",
				VideoEncode: "x264",
				Tag:         "-GRP",
			}, []string{"Japanese", "English"})
			markAitherManual(t, subject.GeneratedName, role)
			if got, want := aitherReviewedName(t, subject, nil), "Example Film 2026 480p DVDRip Dual-Audio DD 5.1 x264-GRP"; got != want {
				t.Fatalf("reviewed name = %q, want %q", got, want)
			}
		})
	}
}

func aitherGeneratedSubject(t *testing.T, request api.ReleaseNameRequest, languages []string) api.UploadSubject {
	t.Helper()
	generated := metadata.BuildReleaseName(request, api.NopLogger{})
	if generated.GeneratedName == nil {
		t.Fatal("BuildReleaseName did not produce a structured document")
	}
	category, _ := api.NormalizeCanonicalCategory(request.Category)
	original := "English"
	if len(languages) > 0 {
		original = languages[0]
	}

	return api.UploadSubject{
		LanguageFacts:    aitherTestLanguageFacts(original, languages, []string{"English"}),
		ReleaseName:      generated.Name,
		ReleaseNameNoTag: generated.NameNoTag,
		GeneratedName:    generated.GeneratedName,
		SourcePath:       "aither",
		ProviderMetadata: api.SourceScopedMetadata{SourcePath: "aither", Generation: 1},
		Identity: api.ExternalIdentity{
			SourcePath: "aither",
			Generation: 1,
			TVDBID:     1,
			Category:   category,
		},
		Release: api.ReleaseInfo{
			Category:   request.Category,
			Title:      request.Title,
			Year:       request.Year,
			Resolution: request.Resolution,
			Size:       request.DVDSize,
		},
		AlternateTitle: request.AltTitle,
		Type:           request.Type,
		DiscType:       request.DiscType,
		Source:         request.Source,
		Audio:          request.Audio,
		VideoCodec:     request.VideoCodec,
		VideoEncode:    request.VideoEncode,
		AudioLanguages: languages,
		EditionSet:     request.EditionSet,
		Cut:            request.Cut,
		Edition:        request.Edition,
		Presentation:   request.Presentation,
		Repack:         request.Repack,
		Tag:            request.Tag,
		SeasonStr:      request.Season,
		EpisodeStr:     request.Episode,
		Region:         request.Region,
	}
}

func aitherReviewedName(t *testing.T, subject api.UploadSubject, requested *string) string {
	t.Helper()
	prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{
		Tracker:             "AITHER",
		Meta:                subject,
		RequestedUploadName: requested,
	}, namePolicy())
	if failure != nil {
		t.Fatal(failure)
	}
	name, err := prepared.ReviewedUploadName()
	if err != nil {
		t.Fatal(err)
	}
	return name
}

func markAitherManual(t *testing.T, document *api.ReleaseNameDocument, role api.ReleaseNameRole) {
	t.Helper()
	for index := range document.Components {
		if document.Components[index].Role == role {
			document.Components[index].Manual = true
			return
		}
	}
	t.Fatalf("generated name is missing %s", role)
}

func TestAitherReleaseVersionAfterCut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		nameType string
		discType string
		source   string
		wantTail string
	}{
		{
			nameType: "ENCODE",
			source:   "BluRay",
			wantTail: "1080p BluRay-GRP",
		},
		{
			nameType: "REMUX",
			source:   "BluRay",
			wantTail: "1080p BluRay REMUX-GRP",
		},
		{nameType: "WEBDL", wantTail: "1080p WEB-DL-GRP"},
		{
			nameType: "DISC",
			discType: "BDMV",
			source:   "BluRay",
			wantTail: "1080p BluRay-GRP",
		},
		{
			nameType: "DISC",
			discType: "DVD",
			source:   "PAL DVD",
			wantTail: "1080p PAL DVD9-GRP",
		},
	} {
		t.Run(tc.nameType+tc.discType, func(t *testing.T) {
			for _, version := range []string{"REPACK", "PROPER", "REPACK2"} {
				subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
					Category:   "MOVIE",
					Type:       tc.nameType,
					DiscType:   tc.discType,
					Source:     tc.source,
					Title:      "Example Film",
					Year:       2026,
					Cut:        "Uncut",
					Repack:     version,
					Resolution: "1080p",
					DVDSize:    "DVD9",
					Tag:        "-GRP",
				}, []string{"English"})
				markAitherManual(t, subject.GeneratedName, api.NameRoleRepack)
				want := "Example Film 2026 Uncut " + version + " " + tc.wantTail
				if got := aitherReviewedName(t, subject, nil); got != want {
					t.Fatalf("name = %q, want %q", got, want)
				}
			}
		})
	}
}

func TestAitherDVDRipReleaseVersion(t *testing.T) {
	subject := aitherGeneratedSubject(t, api.ReleaseNameRequest{
		Category:   "MOVIE",
		Type:       "DVDRIP",
		Title:      "Example Film",
		Year:       2026,
		Repack:     "PROPER",
		Resolution: "480p",
		Source:     "DVD",
		Tag:        "-GRP",
	}, []string{"English"})
	markAitherManual(t, subject.GeneratedName, api.NameRoleRepack)
	if got, want := aitherReviewedName(t, subject, nil), "Example Film 2026 PROPER 480p DVDRip-GRP"; got != want {
		t.Fatalf("name = %q, want %q", got, want)
	}
}
