// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package impl

import (
	"regexp"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/metadata"
	"github.com/autobrr/upbrr/pkg/api"
)

var audioLanguageMarkerPattern = regexp.MustCompile(`(?i)\b(?:dual|dubbed|multi|portuguese|japanese|por|jpn)\b`)

func TestFullDiscNamesOmitAutomaticAudioLanguageMarkers(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, discType := range []string{"", "BDMV", "DVD"} {
		generated := metadata.BuildReleaseName(api.ReleaseNameRequest{
			Category:   "MOVIE",
			Type:       "DISC",
			DiscType:   "BDMV",
			Title:      "Example Film",
			Year:       2026,
			Resolution: "1080p",
			Source:     "BluRay",
			Audio:      "Dubbed DD 5.1 Dual-Audio",
			VideoCodec: "AVC",
			Tag:        "-GRP",
		}, api.NopLogger{})
		subject := api.UploadSubject{
			SourcePath: "example",
			Identity: api.ExternalIdentity{
				SourcePath: "example",
				Generation: 1,
				Category:   api.CanonicalCategoryMovie,
				TMDBID:     1,
				IMDBID:     2,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: "example",
				Generation: 1,
				TMDB: &api.TMDBMetadata{
					TMDBID:           1,
					Category:         "MOVIE",
					Title:            "Example Film",
					Year:             2026,
					OriginalLanguage: "ja",
				},
				IMDB: &api.IMDBMetadata{
					IMDBID: 2,
					Title:  "Example Film",
					Year:   2026,
				},
			},
			Release: api.ReleaseInfo{
				Title:      "Example Film",
				Year:       2026,
				Resolution: "1080p",
				Category:   "MOVIE",
			},
			ReleaseName:      generated.Name,
			ReleaseNameNoTag: generated.NameNoTag,
			GeneratedName:    generated.GeneratedName,
			Type:             "DISC",
			DiscType:         discType,
			Source:           "BluRay",
			VideoCodec:       "AVC",
			Tag:              "-GRP",
			AudioLanguages:   []string{"Portuguese", "Japanese"},
			LanguageFacts: api.LanguageFacts{
				OriginalLanguages:      []string{"Japanese"},
				OriginalLanguagesKnown: true,
				ProgrammeLanguages:     []string{"Portuguese", "Japanese"},
				ProgrammeStatus:        api.MetadataEvidenceStatusComplete,
			},
		}
		manual := subject
		manual.GeneratedName = subject.GeneratedName.Clone()
		for i := range manual.GeneratedName.Components {
			if manual.GeneratedName.Components[i].Role == api.NameRoleDualAudio {
				manual.GeneratedName.Components[i].Manual = true
			}
		}
		for _, tracker := range registry.Names() {
			descriptor, _ := registry.LookupDescriptor(tracker)
			if descriptor.ReleaseNamePolicy.Structured == nil {
				continue
			}
			t.Run(tracker+"/"+discType, func(t *testing.T) {
				if name := reviewedTrackerName(t, descriptor.ReleaseNamePolicy, descriptor.Name, subject, nil); audioLanguageMarkerPattern.MatchString(name) {
					t.Fatalf("full-disc name retained an automatic audio language marker: %q", name)
				}
				if name := reviewedTrackerName(t, descriptor.ReleaseNamePolicy, descriptor.Name, manual, nil); !strings.Contains(name, "Dual-Audio") {
					t.Fatalf("full-disc name dropped the manual marker: %q", name)
				}
			})
		}
	}
}
