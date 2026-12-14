// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package impl

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestPTPDescriptionPreviewKeepsPackAndDiscCaptureScopesSeparate(t *testing.T) {
	for _, disc := range []string{"", "BDMV"} {
		label := "non-disc pack"
		if disc != "" {
			label = "multi-stream disc"
		}
		t.Run(label, func(t *testing.T) {
			testPTPDescriptionCaptureScope(t, disc, nil)
		})
	}
	t.Run("three discs", func(t *testing.T) {
		testPTPDescriptionCaptureScope(t, "BDMV", []string{"first", "first", "first", "second", "second", "third", "third", "third"})
	})
}

func testPTPDescriptionCaptureScope(t *testing.T, disc string, frameDiscs []string) {
	t.Helper()
	root := t.TempDir()
	files := []string{filepath.Join(root, "Movie.cd1.mkv"), filepath.Join(root, "Movie.cd2.mkv")}
	exact := &api.ExactMediaAssets{}
	captureFiles := []string{files[0], files[0], files[1], files[1], ""}
	wantCount := 4
	if disc != "" {
		files = []string{"00001.m2ts", "00002.m2ts", "00003.m2ts", "00004.m2ts"}
		captureFiles = make([]string, 3)
		wantCount = 3
	}
	var discs []api.DiscEvidenceResource
	var facts api.DiscFacts
	trackerIDs := []string{"PTP"}
	if len(frameDiscs) > 0 {
		captureFiles = make([]string, len(frameDiscs))
		wantCount = 7
		trackerIDs = append(trackerIDs, "HHD", "HDB", "BJS")
		for index, id := range []string{"first", "second", "third"} {
			discs = append(discs, api.DiscEvidenceResource{ID: id, Type: "BDMV"})
			facts.Items = append(facts.Items, api.DiscItemFacts{
				ID:      id,
				Name:    fmt.Sprintf("Disc %d", index+1),
				Reports: []api.DiscReportFacts{{Summary: fmt.Sprintf("BDInfo report %d", index+1)}},
			})
		}
		facts.Items[0].Reports = append(facts.Items[0].Reports, api.DiscReportFacts{
			Playlist: api.PlaylistInfo{File: "00002.MPLS"},
			Summary:  "Another playlist on disc 1",
		})
	}
	for index, file := range captureFiles {
		imagePath := filepath.Join(root, fmt.Sprintf("frame-%d.png", index))
		url := fmt.Sprintf("https://i.ibb.co/synthetic/frame-%d.png", index)
		image := api.ScreenshotImage{Path: imagePath, Purpose: api.ScreenshotPurposeFinal}
		if index < len(frameDiscs) {
			image.DiscID = frameDiscs[index]
			image.AdditionalDisc = image.DiscID != "first"
		}
		if file != "" {
			image.PackMemberID = mediafacts.TrackResourceID(file)
		}
		exact.Screenshots = append(exact.Screenshots, image)
		exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
			ImagePath:  imagePath,
			Host:       "imgbb",
			UsageScope: "global",
			RawURL:     url,
			ImgURL:     url,
			WebURL:     url,
		})
	}
	meta := api.UploadSubject{
		SourcePath:         root,
		DiscType:           disc,
		Discs:              discs,
		Disc:               facts,
		FileList:           files,
		Trackers:           trackerIDs,
		ExactMedia:         exact,
		ImageHostOverrides: api.ImageHostOverrides{SkipUpload: new(true)},
	}
	cfg := config.Config{
		MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(root, "upbrr.db")},
		ImageHosting: config.ImageHostingConfig{Host1: "imgbb"},
		Description:  config.DescriptionSettingsConfig{CustomDescriptionHeader: "Release notes", ScreenshotHeader: "[b]Screenshots[/b]"},
	}
	service := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, descriptionPreviewPersistence{}, MustNewRegistry())
	preview, err := service.BuildPreparation(t.Context(), api.NewDescriptionSubject(meta), trackerIDs)
	if err != nil || len(preview.ContentFailures) != 0 || len(preview.Descriptions) != len(trackerIDs) {
		t.Fatalf("pack preview = %+v, err = %v", preview, err)
	}
	var body string
	ordinary := make(map[string]string)
	for _, desc := range preview.Descriptions {
		if slices.Contains(desc.Trackers, "PTP") {
			body = desc.RawDescription
		} else {
			for _, tracker := range desc.Trackers {
				ordinary[tracker] = desc.RawDescription
			}
		}
	}
	if len(discs) > 1 {
		groups := strings.Split(body, "\n\n\n")
		if len(groups) != 3 || strings.Count(body, "[mediainfo]") != 3 || strings.Contains(body, "[b]Disc ") ||
			!strings.Contains(groups[0], "BDInfo report 1\n\nDisc 1 — 00002.MPLS\nAnother playlist on disc 1[/mediainfo]") {
			t.Fatalf("disc galleries did not have one unlabelled MediaInfo block per disc: %s", body)
		}
		for index, firstFrame := range []int{0, 3, 5} {
			if !strings.HasPrefix(groups[index], "[mediainfo]"+[]string{"Disc 1", "BDInfo report 2", "BDInfo report 3"}[index]) ||
				!strings.Contains(groups[index], "[/mediainfo]\n[img]"+exact.ScreenshotUploads[firstFrame].RawURL) {
				t.Fatalf("disc %d report did not immediately precede its own screenshots: %s", index+1, groups[index])
			}
		}
	}
	if len(discs) > 1 {
		hhd := ordinary["HHD"]
		notes, reports, header := strings.Index(hhd, "Release notes"), strings.Index(hhd, "[spoiler=BDInfo - Disc 2]"), strings.Index(hhd, "[b]Screenshots[/b]")
		if notes < 0 || reports <= notes || header <= reports ||
			!strings.Contains(hhd, "[/code][/spoiler]\n\n[b]Screenshots[/b]") || strings.Contains(hhd, "[b]Disc 1[/b]") {
			t.Errorf("HHD should put extra disc reports between other description data and the existing screenshot header: %s", hhd)
		}
		hdb := ordinary["HDB"]
		if !strings.Contains(hdb, "[/font][/hide]\n\n[center][url=") || strings.Contains(hdb, "[b]Disc 1[/b]") {
			t.Errorf("HDB should put converted reports directly above the gallery, without a disc label: %s", hdb)
		}
		for tracker, tags := range map[string][2]string{
			"HHD": {"[spoiler=BDInfo - Disc %d][code]", "[/code][/spoiler]"},
			"HDB": {"[hide=BDInfo - Disc %d][font=monospace]", "[/font][/hide]"},
			"BJS": {"[hide=BDInfo - Disc %d][pre]", "[/pre][/hide]"},
		} {
			text := ordinary[tracker]
			for _, discNumber := range []int{2, 3} {
				report := fmt.Sprintf("BDInfo report %d", discNumber)
				want := fmt.Sprintf(tags[0], discNumber) + report + tags[1]
				if !strings.Contains(text, want) || strings.Count(text, report) != 1 {
					t.Errorf("%s did not render disc %d once in its own markup: %s", tracker, discNumber, text)
				}
			}
			if strings.Contains(text, "BDInfo - Disc 1") {
				t.Errorf("%s rendered the first disc as an additional report: %s", tracker, text)
			}
		}
	}
	for index, image := range exact.ScreenshotUploads {
		if got := strings.Contains(body, image.RawURL); got != (index < wantCount) {
			t.Errorf("PTP description used the wrong screenshot set: frame %d present=%t; %s", index, got, body)
		}
		if hhd, ok := ordinary["HHD"]; ok && strings.Contains(hhd, image.RawURL) != (index < 3) {
			t.Errorf("ordinary description used the wrong screenshot set: frame %d; %s", index, hhd)
		}
		for tracker, text := range ordinary {
			if index >= 3 && strings.Contains(text, image.RawURL) {
				t.Errorf("%s received an extra-disc screenshot: frame %d; %s", tracker, index, text)
			}
		}
	}
}

func TestPTPPackRequirementIsOwnedByPTPAndUsesOnlyEligibleFiles(t *testing.T) {
	projector, err := trackers.NewWorkflowProjector(MustNewRegistry(), config.Config{
		ScreenshotHandling: config.ScreenshotHandlingConfig{Screens: 5},
	}, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, disc string
		files      []string
		members    []string
		discs      []api.DiscEvidenceResource
	}{
		{
			name:    "mixed targets",
			files:   []string{"Movie.Sampler.cd1.mkv", "sample.mkv", "Movie.!sample.cd2.MP4", "Movie-sample.mkv", "Movie.srt", "Movie.Sampler.cd1.mkv"},
			members: []string{mediafacts.TrackResourceID("Movie.Sampler.cd1.mkv"), mediafacts.TrackResourceID("Movie.!sample.cd2.MP4")},
		},
		{name: "single video", files: []string{"Movie.mkv", "Movie.srt"}},
		{
			name:  "multi-disc quota belongs to PTP only",
			disc:  "BDMV",
			discs: []api.DiscEvidenceResource{{ID: "one"}, {ID: "two"}, {ID: "three"}},
		},
		{
			name:  "disc stays on normal capture",
			disc:  "DVD",
			files: []string{"Title1.mkv", "Title2.mkv"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, result, err := projector.Build(t.Context(), api.ReleaseSnapshot{}, api.UploadSubject{
				ReleaseName: "Example.Movie.2026.1080p-GRP",
				DiscType:    tc.disc,
				Discs:       tc.discs,
				FileList:    tc.files,
			}, []api.TrackerID{"PTP", "AITHER"}, nil, nil, api.WorkflowExecutionModeNormal)
			if err != nil || len(result.Projections) != 2 {
				t.Fatalf("projection = %+v, error = %v", result, err)
			}
			for _, p := range result.Projections {
				normalCount := 5
				if p.TrackerID == "PTP" && len(tc.members) > 0 {
					normalCount = 0
				}
				if p.Artifacts.ScreenshotCount != normalCount {
					t.Errorf("normal screenshot count changed for %s: %d", p.TrackerID, p.Artifacts.ScreenshotCount)
				}
				discs := p.Artifacts.DiscScreenshots
				if p.TrackerID == "PTP" && len(tc.discs) > 1 {
					if discs == nil || discs.AdditionalCount != 2 || !slices.Equal(discs.DiscIDs, []string{"one", "two", "three"}) {
						t.Errorf("PTP multi-disc quota = %+v", discs)
					}
				} else if discs != nil {
					t.Errorf("unexpected multi-disc quota for %s: %+v", p.TrackerID, discs)
				}
				pack := p.Artifacts.PackScreenshots
				if p.TrackerID != "PTP" || len(tc.members) == 0 {
					if pack != nil {
						t.Errorf("unexpected pack requirement for %s: %+v", p.TrackerID, pack)
					}
				} else if pack == nil || pack.CountPerMember != 2 || !slices.Equal(pack.MemberIDs, tc.members) {
					t.Errorf("PTP pack requirement = %+v, want two captures for each of %v", pack, tc.members)
				}
			}
		})
	}
}

func TestNameProvidersFollowTrackerMetadataAuthority(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	for _, name := range registry.NamesByFamily(trackers.FamilyUnit3D) {
		wantTitle, wantYear := api.IdentityProviderTMDB, api.IdentityProviderTMDB
		switch name {
		case "HHD", "ULCX":
			wantTitle, wantYear = api.IdentityProviderIMDB, api.IdentityProviderIMDB
		case "YUS":
			wantTitle = api.IdentityProviderIMDB
		case "SP":
			wantTitle, wantYear = "", ""
		case "OTW", "RMC":
			wantTitle = ""
		}
		descriptor, ok := registry.LookupDescriptor(name)
		if !ok || descriptor.ReleaseNamePolicy.TitleProvider != wantTitle || descriptor.ReleaseNamePolicy.MovieYearProvider != wantYear {
			t.Fatalf("%s name providers = title %q year %q, want title %q year %q", name,
				descriptor.ReleaseNamePolicy.TitleProvider, descriptor.ReleaseNamePolicy.MovieYearProvider, wantTitle, wantYear)
		}
	}
	for name, provider := range map[string]api.IdentityProvider{
		"ANT": api.IdentityProviderTMDB,
		"AZ":  api.IdentityProviderTMDB,
		"BJS": api.IdentityProviderTMDB,
		"BHD": api.IdentityProviderIMDB,
		"CZ":  api.IdentityProviderIMDB,
		"CZT": api.IdentityProviderIMDB,
		"HDB": api.IdentityProviderIMDB,
		"PHD": api.IdentityProviderTMDB,
		"PTP": api.IdentityProviderIMDB,
	} {
		descriptor, ok := registry.LookupDescriptor(name)
		if !ok || descriptor.ReleaseNamePolicy.MovieYearProvider != provider {
			t.Fatalf("%s movie-year provider = %q, want %q", name, descriptor.ReleaseNamePolicy.MovieYearProvider, provider)
		}
	}
}

func TestDescriptionCleanupRespectsTrackerOwnership(t *testing.T) {
	registry := MustNewRegistry()
	const body = "[center][spoiler=Scene NFO:][code]scene nfo[/code][/spoiler][/center]\n\nBody\n[right]Created by Upload Assistant[/right]"
	for _, tracker := range registry.Names() {
		t.Run(tracker, func(t *testing.T) {
			assets, err := trackers.ResolveDescriptionAssets(t.Context(), tracker, api.UploadSubject{DescriptionOverride: body}, nil, api.NopLogger{}, registry)
			if err != nil {
				t.Fatal(err)
			}
			want := body
			family, _ := registry.LookupFamily(tracker)
			if family == trackers.FamilyUnit3D && tracker != "ACM" && tracker != "OE" {
				want = "Body"
			}
			if assets.Description != want {
				t.Fatalf("description input = %q, want %q", assets.Description, want)
			}
		})
	}
}

func TestDescriptionDefinitionsPreserveFinalReviewedDescription(t *testing.T) {
	t.Parallel()

	registry := MustNewRegistry()
	const finalDescription = "Reviewed body\n\n[right][url=https://github.com/autobrr/upbrr]Uploaded by upbrr[/url][/right]"

	for _, tracker := range registry.Names() {
		mode, ok := registry.LookupUploadContentMode(tracker)
		if !ok || !mode.UsesDescription() {
			continue
		}
		definition, ok := registry.Lookup(tracker)
		if !ok {
			t.Fatalf("description definition missing tracker=%s", tracker)
		}
		t.Run(tracker, func(t *testing.T) {
			plan, failure := definition.Prepare(context.Background(), trackers.PreparationInput{
				Intent:  trackers.PreparationIntentDescriptionPreview,
				Tracker: tracker,
				Assets: &trackers.DescriptionAssets{
					Description: finalDescription,
					Final:       true,
					Screenshots: []api.ScreenshotImage{{RawURL: "https://images.example/screen.png"}},
					MenuImages:  []api.ScreenshotImage{{RawURL: "https://images.example/menu.png"}},
				},
			})
			if failure != nil {
				t.Fatalf("prepare final description: %v", failure)
			}
			defer func() {
				if err := plan.Release(); err != nil {
					t.Fatalf("release description plan: %v", err)
				}
			}()

			if got := plan.Description().Description; got != finalDescription {
				t.Fatalf("final description changed:\nwant %q\ngot  %q", finalDescription, got)
			}
		})
	}
}

func TestOERequiredEvidenceUsesTrackerProjection(t *testing.T) {
	registry := MustNewRegistry()
	subject := api.UploadSubject{
		ReleaseName: "Example.Movie.2026.1080p.AV1-GRP",
		Type:        "ENCODE",
		VideoCodec:  "AV1",
		Tag:         "-SM737",
		Identity: api.ExternalIdentity{
			Category: api.CanonicalCategoryMovie,
			TMDBID:   123,
			IMDBID:   123,
		},
		ProviderMetadata:  api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{TMDBID: 123}},
		MediaInfoTextPath: filepath.Join(t.TempDir(), "mediainfo.txt"),
		Assessments:       api.ReleaseAssessments{MediaInfoEncodeSettings: api.EncodeSettingsStatusNotApplicable},
	}
	for _, answered := range []bool{false, true} {
		if answered {
			subject.TrackerQuestionnaireAnswers = map[string]map[string]string{"OE": {
				"encoding_settings": "SVT-AV1 preset=4 crf=20",
				"source_notes":      "Example BluRay source; original HDR10 only",
			}}
		}
		evaluation, err := trackers.EvaluateInputReadiness(registry, []api.TrackerID{"OE"}, subject)
		if err != nil {
			t.Fatal(err)
		}
		if len(evaluation.Schemas) != 0 {
			t.Fatalf("tracker controls leaked into Input: %+v", evaluation.Schemas)
		}
		projection, failure := registry.ProjectRelease(t.Context(), trackers.PreparationInput{Tracker: "OE", Meta: subject}, "input", "catalog", "config")
		if failure != nil {
			t.Fatal(failure)
		}
		if len(projection.Questionnaire) != 2 {
			t.Fatalf("OE projection questionnaire = %+v; decisions=%+v", projection.Questionnaire, projection.PolicyDecisions)
		}
		for _, field := range projection.Questionnaire {
			if !field.Required || (field.Value != "") != answered {
				t.Errorf("answered=%t field=%+v", answered, field)
			}
		}
		pending := slices.ContainsFunc(
			projection.RequiredActions,
			func(action api.RequiredAction) bool { return action.Kind == api.RequiredActionAnswerQuestionnaire },
		)
		if pending == answered {
			t.Fatalf("answered=%t questionnaire action=%t", answered, pending)
		}
	}
}

type descriptionPreviewPersistence struct {
	trackers.UploadPersistence
}

func (descriptionPreviewPersistence) ListTrackerMetadataByPath(context.Context, string) ([]api.TrackerMetadata, error) {
	return nil, nil
}

func (descriptionPreviewPersistence) ListDescriptionOverridesByPath(context.Context, string) ([]api.DescriptionOverride, error) {
	return nil, nil
}

func TestCustomDescriptionGroupsIncludeTrackerScreenshots(t *testing.T) {
	t.Parallel()

	registry := MustNewRegistry()
	for _, tracker := range []string{"BHD", "AITHER", "PTP", "ACM", "OE"} {
		t.Run(tracker, func(t *testing.T) {
			const body = "[b]User supplied release notes.[/b]"
			source := filepath.Join(t.TempDir(), "Example.Release.2026.mkv")
			media := &api.ExactMediaAssets{}
			imageHost := "pixhost"
			if tracker == "OE" {
				imageHost = "imgbb"
			}
			for index := range 6 {
				imagePath := filepath.Join(t.TempDir(), fmt.Sprintf("screen-%d.png", index))
				imageURL := fmt.Sprintf("https://images.example/screen-%d.png", index)
				media.Screenshots = append(media.Screenshots, api.ScreenshotImage{
					Path:    imagePath,
					Purpose: api.ScreenshotPurposeFinal,
				})
				media.ScreenshotUploads = append(media.ScreenshotUploads, api.UploadedImageLink{
					ImagePath:  imagePath,
					Host:       imageHost,
					UsageScope: "global",
					RawURL:     imageURL,
					ImgURL:     imageURL,
					WebURL:     imageURL,
				})
			}
			meta := api.UploadSubject{
				SourcePath:         source,
				Options:            api.UploadOptions{Screens: 6},
				ExactMedia:         media,
				ImageHostOverrides: api.ImageHostOverrides{SkipUpload: new(true)},
				DescriptionGroups: []api.DescriptionBuilderGroup{{
					GroupKey:       trackers.DescriptionOverrideGroupForTrackerWithRegistry(tracker, registry),
					Trackers:       []string{tracker},
					RawDescription: body,
					HasOverride:    true,
				}},
			}
			if tracker == "OE" {
				meta.Type = "ENCODE"
				meta.VideoCodec = "AV1"
				meta.Tag = "SM737"
				meta.TrackerQuestionnaireAnswers = map[string]map[string]string{"OE": {
					"encoding_settings": "SVT-AV1 preset=4 crf=20",
					"source_notes":      "Example BluRay source",
				}}
			}
			cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")}, ImageHosting: config.ImageHostingConfig{Host1: imageHost}}
			service := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, descriptionPreviewPersistence{}, registry)
			preview, err := service.BuildPreparation(t.Context(), api.NewDescriptionSubject(meta), []string{tracker})
			if err != nil || len(preview.ContentFailures) != 0 || len(preview.Descriptions) != 1 {
				t.Fatalf("build custom description: preview=%+v err=%v", preview, err)
			}
			got := preview.Descriptions[0].RawDescription
			if tracker == "OE" || tracker == "ACM" {
				if !strings.HasPrefix(preview.Descriptions[0].GroupKey, strings.ToLower(tracker)) {
					t.Fatalf("custom description shared the generic group: %q", preview.Descriptions[0].GroupKey)
				}
			}
			if tracker == "OE" {
				for _, answer := range meta.TrackerQuestionnaireAnswers["OE"] {
					if !strings.Contains(got, answer) {
						t.Fatalf("description preview dropped required evidence %q: %s", answer, got)
					}
				}
				withMediaInfo := meta
				withMediaInfo.HasEncodeSettings = true
				withMediaInfo.TrackerQuestionnaireAnswers = map[string]map[string]string{"OE": {"source_notes": "Example BluRay source"}}
				withSettings, settingsErr := service.BuildPreparation(t.Context(), api.NewDescriptionSubject(withMediaInfo), []string{tracker})
				if settingsErr != nil || len(withSettings.ContentFailures) != 0 {
					t.Fatalf("MediaInfo settings were dropped before description composition: %+v %v", withSettings, settingsErr)
				}
			}
			bodyIndex := strings.Index(got, "User supplied release notes.")
			if bodyIndex < 0 {
				t.Fatalf("custom body missing: %q", got)
			}
			previous := bodyIndex
			for index := range 6 {
				image := fmt.Sprintf("screen-%d.png", index)
				position := strings.Index(got, image)
				if position <= previous {
					t.Fatalf("screenshot %s missing or out of order after custom body: %q", image, got)
				}
				previous = position
			}

			meta.DescriptionGroups[0].RawDescription = got
			meta.DescriptionGroupsFinal = true
			assets, err := trackers.ResolveDescriptionAssets(t.Context(), tracker, meta, nil, api.NopLogger{}, registry)
			if err != nil {
				t.Fatalf("resolve retained description: %v", err)
			}
			definition, _ := registry.Lookup(tracker)
			plan, failure := definition.Prepare(t.Context(), trackers.PreparationInput{
				Intent:  trackers.PreparationIntentDescriptionPreview,
				Tracker: tracker,
				Meta:    meta,
				Assets:  &assets,
			})
			if failure != nil {
				t.Fatalf("prepare retained description: %v", failure)
			}
			defer func() {
				if err := plan.Release(); err != nil {
					t.Errorf("release retained description: %v", err)
				}
			}()
			if plan.Description().Description != got {
				t.Fatalf("retained description rebuilt: %q", plan.Description().Description)
			}
		})
	}
}

func TestRegistryProjectsARNamesBeforeDuplicateChecking(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	tests := []struct {
		tracker       string
		subject       api.UploadSubject
		wantUpload    string
		wantDuplicate string
	}{
		{
			tracker: "AR",
			subject: api.UploadSubject{
				SourcePath:  `C:\Media\Example Release 2026.mkv`,
				ReleaseName: "Canonical.Release.Name.2026-GRP",
				Tag:         "GRP",
				Release: api.ReleaseInfo{
					Title: "Example Release",
					Year:  2026,
				},
			},
			wantUpload:    "Example Release 2026",
			wantDuplicate: "Example Release 2026",
		},
	}
	for _, test := range tests {
		t.Run(test.tracker, func(t *testing.T) {
			t.Parallel()
			projection, failure := registry.ProjectRelease(context.Background(), trackers.PreparationInput{
				Tracker: test.tracker,
				Meta:    test.subject,
			}, "", "", "")
			if failure != nil {
				t.Fatalf("project %s: %v", test.tracker, failure)
			}
			if projection.UploadReleaseName != test.wantUpload {
				t.Fatalf("upload name = %q, want %q", projection.UploadReleaseName, test.wantUpload)
			}
			if projection.DuplicateCriteria.Name != test.wantDuplicate {
				t.Fatalf("duplicate name = %q, want %q", projection.DuplicateCriteria.Name, test.wantDuplicate)
			}
			if projection.UploadReleaseName != projection.DuplicateCriteria.Name &&
				!slices.ContainsFunc(projection.AdditionalNames, func(name api.TrackerReleaseName) bool {
					return name.Role == api.TrackerReleaseNameRoleSearch && name.Value == projection.DuplicateCriteria.Name
				}) {
				t.Fatalf("explicit search name missing from projection: %#v", projection.AdditionalNames)
			}
		})
	}
}

func TestRegistryProjectsVersionedReleaseNamesForEveryBuiltIn(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	subject := api.UploadSubject{
		SourcePath:       `C:\Media\Example.Release.2026.1080p.WEB-DL.H.264-GRP.mkv`,
		Filename:         "Example.Release.2026.1080p.WEB-DL.H.264-GRP.mkv",
		ReleaseName:      "Example.Release.2026.1080p.WEB-DL.H.264-GRP",
		ReleaseNameNoTag: "Example.Release.2026.1080p.WEB-DL.H.264",
		SceneName:        "Example.Release.2026.1080p.WEB-DL.H.264-GRP",
		Tag:              "-GRP",
		Type:             "WEBDL",
		Source:           "WEB",
		VideoCodec:       "H.264",
		Audio:            "DDP 5.1",
		Identity: api.ExternalIdentity{
			Category: "MOVIE",
			IMDBID:   1234567,
			TMDBID:   12345,
		},
		Release: api.ReleaseInfo{
			Title:      "Example Release",
			Year:       2026,
			Resolution: "1080p",
			Type:       "WEBDL",
		},
		ProviderMetadata: api.SourceScopedMetadata{
			IMDB: &api.IMDBMetadata{
				IMDBID: 1234567,
				Title:  "Example Release",
				AKA:    "Example Release",
				Year:   2026,
			},
			TMDB: &api.TMDBMetadata{
				TMDBID:           12345,
				Title:            "Example Release",
				OriginalTitle:    "Example Release",
				OriginalLanguage: "en",
				Year:             2026,
			},
		},
	}
	for _, name := range registry.Names() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			descriptor, ok := registry.LookupDescriptor(name)
			if !ok {
				t.Fatalf("descriptor missing")
			}
			projection, failure := registry.ProjectRelease(context.Background(), trackers.PreparationInput{
				Tracker: name,
				Meta:    subject,
			}, "", "", "")
			if failure != nil {
				t.Fatalf("project release: %v", failure)
			}
			if strings.TrimSpace(projection.UploadReleaseName) == "" || strings.TrimSpace(projection.DuplicateCriteria.Name) == "" {
				t.Fatalf("projected names = upload %q, search %q", projection.UploadReleaseName, projection.DuplicateCriteria.Name)
			}
			wantEpisodeTitleMode := api.EpisodeTitleModeInclude
			if name == "BLU" || name == "HDB" {
				wantEpisodeTitleMode = api.EpisodeTitleModeOmit
			}
			if projection.NamingElementPolicyVersion != api.ReleaseNameElementPolicyVersionV1 ||
				projection.EpisodeTitleMode != wantEpisodeTitleMode {
				t.Fatalf(
					"element policy = version %q mode %q, want version %q mode %q",
					projection.NamingElementPolicyVersion,
					projection.EpisodeTitleMode,
					api.ReleaseNameElementPolicyVersionV1,
					wantEpisodeTitleMode,
				)
			}
			if !slices.ContainsFunc(projection.PolicyDecisions, func(decision api.TrackerPolicyDecision) bool {
				return decision.Code == "release_name_policy" && decision.Decision == descriptor.ReleaseNamePolicy.ID
			}) {
				t.Fatalf("release-name policy provenance missing: %#v", projection.PolicyDecisions)
			}
			if projection.DuplicateCriteria.Name != projection.UploadReleaseName &&
				!slices.ContainsFunc(projection.AdditionalNames, func(candidate api.TrackerReleaseName) bool {
					return candidate.Role == api.TrackerReleaseNameRoleSearch && candidate.Value == projection.DuplicateCriteria.Name
				}) {
				t.Fatalf("distinct duplicate-search name is undeclared: %#v", projection)
			}
		})
	}
}

func TestRegistryOmitsGeneratedEpisodeTitleForBLU(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	descriptor, ok := registry.LookupDescriptor("BLU")
	if !ok {
		t.Fatal("BLU descriptor missing")
	}
	const included = "Example.Show.S01E02.Example.Episode.1080p.WEB-DL-GRP"
	const omitted = "Example.Show.S01E02.1080p.WEB-DL-GRP"
	input, failure := trackers.PrepareInputWithReleaseNamePolicy(trackers.PreparationInput{
		Tracker: "BLU",
		Meta: api.UploadSubject{
			SourcePath: "blu-source",
			Identity: api.ExternalIdentity{
				SourcePath: "blu-source",
				Generation: 1,
				TMDBID:     12345,
				Category:   api.CanonicalCategoryTV,
			},
			ProviderMetadata: api.SourceScopedMetadata{
				SourcePath: "blu-source",
				Generation: 1,
				TMDB: &api.TMDBMetadata{
					TMDBID:   12345,
					Category: "TV",
					Title:    "Example.Show",
				},
			},
			ReleaseName: included,
			GeneratedName: &api.ReleaseNameDocument{
				Version: api.ReleaseNameDocumentVersionV1,
				Components: []api.ReleaseNameComponent{
					{
						Role:    api.NameRoleTitle,
						Value:   "Example.Show",
						Present: true,
					},
					{
						Role:    api.NameRoleSeason,
						Value:   "S01",
						Present: true,
						Join:    ".",
					},
					{
						Role:     api.NameRoleEpisode,
						Value:    "E02",
						Present:  true,
						Join:     ".",
						AttachTo: []api.ReleaseNameRole{api.NameRoleSeason},
					},
					{
						Role:    api.NameRoleEpisodeTitle,
						Value:   "Example.Episode",
						Present: true,
						Join:    ".",
					},
					{
						Role:    api.NameRoleResolution,
						Value:   "1080p",
						Present: true,
						Join:    ".",
					},
					{
						Role:    api.NameRoleVideoFormat,
						Value:   "WEB-DL",
						Present: true,
						Join:    ".",
					},
					{
						Role:    api.NameRoleGroup,
						Value:   "-GRP",
						Present: true,
					},
				},
			},
			GeneratedReleaseNames: api.GeneratedReleaseNameVariants{
				IncludeEpisodeTitle: api.ReleaseNameVariant{Name: included},
				OmitEpisodeTitle:    api.ReleaseNameVariant{Name: omitted},
			},
		},
	}, descriptor.ReleaseNamePolicy)
	if failure != nil {
		t.Fatalf("prepare BLU name: %v", failure)
	}
	name, err := input.ReviewedUploadName()
	if err != nil {
		t.Fatalf("reviewed BLU name: %v", err)
	}
	if name != omitted {
		t.Fatalf("BLU release name = %q, want %q", name, omitted)
	}
}

func TestEveryTrackerProjectsScreenshotDefaultAndOverride(t *testing.T) {
	t.Parallel()

	registry := MustNewRegistry()
	const configuredCount = 7
	projector, err := trackers.NewWorkflowProjector(registry, config.Config{
		ScreenshotHandling: config.ScreenshotHandlingConfig{Screens: configuredCount},
	}, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	names := registry.Names()
	ids := make([]api.TrackerID, len(names))
	for index, name := range names {
		ids[index] = api.TrackerID(name)
	}
	for _, test := range []struct {
		name  string
		count *int
		want  int
	}{
		{name: "configured default", want: configuredCount},
		{
			name:  "lower override",
			count: new(2),
			want:  2,
		},
		{name: "zero override", count: new(0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			instructions := make(map[api.TrackerID]api.TrackerProjectionInstructions, len(ids))
			for _, id := range ids {
				instructions[id] = api.TrackerProjectionInstructions{ScreenshotCount: test.count}
			}
			_, _, _, result, err := projector.Build(t.Context(), api.ReleaseSnapshot{}, api.UploadSubject{
				ReleaseName: "Example.Release.2026.1080p-GRP",
			}, ids, instructions, nil, api.WorkflowExecutionModeNormal)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Projections) != len(names) {
				t.Fatalf("projected %d trackers, want %d", len(result.Projections), len(names))
			}
			for _, projection := range result.Projections {
				mode, ok := registry.LookupUploadContentMode(string(projection.TrackerID))
				if !ok {
					t.Fatalf("unknown projected tracker %s", projection.TrackerID)
				}
				want := 0
				if mode.UsesImages() {
					want = test.want
				}
				localOnly := projection.TrackerID == "ASC"
				if localOnly {
					want = max(want, 2)
				}
				if projection.Artifacts.LocalScreenshotsOnly != localOnly {
					t.Errorf("tracker %s local screenshots only = %t, want %t", projection.TrackerID, projection.Artifacts.LocalScreenshotsOnly, localOnly)
				}
				if projection.Artifacts.ScreenshotCount != want {
					t.Errorf("tracker %s screenshot count = %d, want %d", projection.TrackerID, projection.Artifacts.ScreenshotCount, want)
				}
			}
		})
	}
}

func TestNewRegistryCapabilityInventory(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	names := registry.Names()
	if !slices.IsSorted(names) {
		t.Fatalf("registry names are not deterministic: %v", names)
	}
	schemas, err := config.OrderedTrackerSchemas()
	if err != nil {
		t.Fatalf("ordered tracker schemas: %v", err)
	}
	want := make([]string, 0, len(schemas))
	for _, schema := range schemas {
		want = append(want, schema.Name)
	}
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Fatalf("registered trackers = %v, want %v", names, want)
	}
	for _, excluded := range []string{"MANUAL", "MTV", "THR"} {
		if slices.Contains(names, excluded) {
			t.Fatalf("%s must not be registered", excluded)
		}
	}
	specialModes := map[string]trackers.UploadContentMode{
		"ANT":    trackers.UploadContentModeOptionalDescription,
		"BTN":    trackers.UploadContentModeNone,
		"NBL":    trackers.UploadContentModeNone,
		"YEMAPT": trackers.UploadContentModeNone,
		"RTF":    trackers.UploadContentModeScreenshots,
	}
	for _, name := range names {
		descriptor, ok := registry.LookupDescriptor(name)
		if !ok || !validationPolicyIDIsVersioned(descriptor.Validation.ID) {
			t.Fatalf("%s validation policy is not explicitly versioned: %q", name, descriptor.Validation.ID)
		}
		if policy, ok := registry.LookupDupePolicy(name); !ok || strings.TrimSpace(policy.ID) == "" {
			t.Fatalf("%s versioned duplicate policy missing", name)
		}
		mode, ok := registry.LookupUploadContentMode(name)
		if !ok || !mode.Valid() {
			t.Fatalf("%s upload content mode = %q, %t", name, mode, ok)
		}
		want := trackers.UploadContentModeDescription
		if special, exists := specialModes[name]; exists {
			want = special
		}
		if mode != want {
			t.Fatalf("%s upload content mode = %q, want %q", name, mode, want)
		}
	}
	if definition, ok := registry.Lookup("BHDTV"); !ok {
		t.Fatal("expected BHDTV definition")
	} else if _, ok := definition.(dupe.Factory); !ok {
		t.Fatal("expected BHDTV tracker-owned dupe capability")
	}
	if definition, ok := registry.Lookup("ANT"); !ok {
		t.Fatal("expected ANT definition")
	} else if _, ok := definition.(dupe.Factory); !ok {
		t.Fatal("expected ANT tracker-owned dupe factory")
	}
	if _, ok := registry.LookupDataFactory("ANT"); !ok {
		t.Fatal("expected ANT tracker-owned data factory")
	}
	if policy, ok := registry.LookupArtifactPolicy("ANT"); !ok || policy.MaxTorrentBytes != 250<<10 {
		t.Fatalf("ANT artifact policy = %#v, %t", policy, ok)
	}
	if _, ok := registry.LookupRules("ANT"); !ok {
		t.Fatal("expected ANT tracker-owned rules")
	}
	if groups, ok := registry.LookupBannedGroups("ANT"); !ok || len(groups) != 57 || !slices.Contains(groups, "Flights") || slices.Contains(groups, "ZMNT") {
		t.Fatalf("ANT banned groups = %#v, %t", groups, ok)
	}
	if policy, ok := registry.LookupUploadArtifactPolicy("ANT"); !ok || policy.Source != "ANT" || !policy.RequireAnnounce {
		t.Fatalf("ANT upload artifact policy = %#v, %t", policy, ok)
	}
	if _, ok := registry.LookupMetadataPolicy("ANT"); !ok {
		t.Fatal("expected ANT tracker-owned metadata policy")
	}
	if policy, ok := registry.LookupDupePolicy("ANT"); !ok || policy.ID != "ant/duplicate/v11" ||
		policy.EvidenceID != "ant-slots-staff-overrides" || policy.TargetSlot == nil || !policy.StaffTokenOverride ||
		policy.Questionnaire == nil || policy.StaffTokenOverrideRequired == nil {
		t.Fatalf("ANT dupe policy = %#v, %t", policy, ok)
	}
}

func TestANTNativeSlotPolicyInvalidatesRetainedV8Catalog(t *testing.T) {
	registry := MustNewRegistry()
	legacy := trackers.NewRegistry()
	for _, name := range registry.Names() {
		descriptor, _ := registry.LookupDescriptor(name)
		if name == "ANT" {
			legacyPolicy := *descriptor.DupePolicy
			legacyPolicy.ID = "ant/duplicate/v8"
			descriptor.DupePolicy = &legacyPolicy
		}
		if err := legacy.RegisterDescriptor(descriptor); err != nil {
			t.Fatal(err)
		}
	}
	oldProjector, err := trackers.NewWorkflowProjector(legacy, config.Config{}, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	selected := []api.TrackerID{"ANT", "BHD"}
	catalog, _, _, _, err := oldProjector.Build(t.Context(), api.ReleaseSnapshot{}, api.UploadSubject{}, selected, nil, nil, api.WorkflowExecutionModeDebug)
	if err != nil {
		t.Fatal(err)
	}
	projector, err := trackers.NewWorkflowProjector(registry, config.Config{}, api.NopLogger{})
	if err != nil {
		t.Fatal(err)
	}
	current, err := projector.CatalogCurrent(catalog)
	if err != nil || current {
		t.Fatalf("old ANT policy catalog was treated as current: %t, %v", current, err)
	}
	stale, err := projector.StaleTrackerPolicies(catalog, selected)
	if err != nil || !slices.Equal(stale, []api.TrackerID{"ANT"}) {
		t.Fatalf("catalog refresh should invalidate only ANT: %v, %v", stale, err)
	}
}

func TestNewRegistryEveryBuiltInPublishesTypedProjectionOutcome(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint("registry-projection-contract")
	if err != nil {
		t.Fatalf("projection fingerprint: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, name := range registry.Names() {
		projection, failure := registry.ProjectRelease(ctx, trackers.PreparationInput{
			Tracker: name,
			Meta: api.UploadSubject{
				ReleaseName: "Example.Release.2026.1080p-GRP",
			},
		}, fingerprint, fingerprint, fingerprint)
		if failure == nil {
			t.Errorf("%s canceled projection returned no typed failure", name)
		}
		if projection.TrackerID != api.TrackerID(name) || projection.UploadReleaseName == "" {
			t.Errorf("%s projection identity/name = %#v", name, projection)
		}
		if projection.InputFingerprint != fingerprint || projection.CatalogFingerprint != fingerprint ||
			projection.ConfigFingerprint != fingerprint || projection.ProjectorFingerprint == "" || projection.CriteriaFingerprint == "" {
			t.Errorf("%s projection fingerprints (failure=%v cause=%v) = %#v", name, failure, failure.Unwrap(), projection)
		}
		if projection.Readiness != api.ReadinessStatusBlocked || projection.DupeReady || projection.UploadReady {
			t.Errorf("%s canceled projection readiness = %#v", name, projection)
		}
	}
}

func TestNewRegistryOwnsUploadArtifactPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	want := map[string]trackers.UploadArtifactPolicy{
		"ACM": {Source: "AsianCinema"},
		"AR":  {Source: "AlphaRatio", RequireAnnounce: true},
		"ASC": {Source: "ASC", RequireAnnounce: true},
		"AZ":  {Source: "AvistaZ", DefaultAnnounce: "https://tracker.avistaz.to/announce"},
		"BHDTV": {
			Source:          "BIT-HDTV",
			UseMyAnnounce:   true,
			RequireAnnounce: true,
		},
		"BJS": {Source: "BJ", RequireAnnounce: true},
		"BT":  {Source: "BT", RequireAnnounce: true},
		"CZ":  {Source: "CinemaZ", DefaultAnnounce: "https://tracker.cinemaz.to/announce"},
		"CZT": {Source: "CzT"},
		"DC":  {Source: "DigitalCore.club"},
		"FF":  {Source: "FunFile", RequireAnnounce: true},
		"FL":  {Source: "FL"},
		"GPW": {Source: "GreatPosterWall", RequireAnnounce: true},
		"HDS": {Source: "HD-Space", RequireAnnounce: true},
		"HDT": {Source: "hd-torrents.org", RequireAnnounce: true},
		"IS":  {Source: "https://immortalseed.me", RequireAnnounce: true},
		"NBL": {Source: "NBL", RequireAnnounce: true},
		"PHD": {Source: "PrivateHD", DefaultAnnounce: "https://tracker.privatehd.to/announce"},
		"PTS": {Source: "[www.ptskit.org] PTSKIT", RequireAnnounce: true},
		"RTF": {Source: "sunshine", RequireAnnounce: true},
		"TOS": {Source: "TheOldSchool"},
		"TVC": {Source: "TVCHAOS", RequireAnnounce: true},
	}
	for name, expected := range want {
		got, ok := registry.LookupUploadArtifactPolicy(name)
		if !ok || got != expected {
			t.Errorf("%s upload artifact policy = %#v, %t; want %#v", name, got, ok, expected)
		}
	}
}

func TestNewRegistryOwnsMetadataPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	for _, name := range []string{"AR", "AZ", "BJS", "CZ", "CZT", "NBL", "PHD", "PTP", "SPD", "TL", "TVC", "AITHER"} {
		if _, ok := registry.LookupMetadataPolicy(name); !ok {
			t.Errorf("expected %s tracker-owned metadata policy", name)
		}
	}
}

func TestNewRegistryIncludesUnit3DRuleCapabilities(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}

	trackersWithRules := []string{
		"AITHER", "BLU", "DP", "HHD", "LST", "LUME", "MNS", "OE", "OTW", "RAS",
		"RF", "RHD", "SHRI", "SP", "STC", "TIK", "TOS", "TTR", "ULCX", "ZNTH",
	}
	for _, name := range trackersWithRules {
		if _, ok := registry.LookupRules(name); !ok {
			t.Errorf("expected %s tracker-owned rule capability", name)
		}
	}
	if baseURL, ok := registry.LookupBaseURL("AITHER"); !ok || baseURL != "https://aither.cc" {
		t.Fatalf("AITHER base URL = %q, %t", baseURL, ok)
	}
	if groups, ok := registry.LookupBannedGroups("MNS"); !ok || !slices.Contains(groups, "4K4U") || !slices.Contains(groups, "ZMNT") {
		t.Fatalf("MNS banned groups = %#v, %t", groups, ok)
	}
	if policy, ok := registry.LookupBannedGroupPolicy("ULCX"); !ok || policy.EndpointPath != "/api/blocked-groups" ||
		!policy.RequireAPIKey || policy.RawAPIKeyFallback {
		t.Fatalf("ULCX banned-group policy = %#v, %t", policy, ok)
	}
	if groups, _ := registry.LookupBannedGroups("ULCX"); len(groups) != 0 {
		t.Fatalf("ULCX static bans would override API removals: %v", groups)
	}
}

func TestNewRegistryIncludesBHDPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if _, ok := registry.LookupRules("BHD"); !ok {
		t.Fatal("expected BHD rules")
	}
	if _, ok := registry.LookupMetadataPolicy("BHD"); !ok {
		t.Fatal("expected BHD metadata policy")
	}
	if policy, ok := registry.LookupUploadArtifactPolicy("BHD"); !ok || policy.Source != "BHD" || !policy.RequireAnnounce {
		t.Fatalf("BHD upload artifact policy = %#v, %t", policy, ok)
	}
	if policy, ok := registry.LookupAudioPolicy("BHD"); !ok || !policy.BlockEnglishOriginalWithForeign {
		t.Fatalf("BHD audio policy = %#v, %t", policy, ok)
	}
	if groups, ok := registry.LookupBannedGroups("BHD"); !ok || !slices.Contains(groups, "TGS") {
		t.Fatalf("BHD banned groups = %#v, %t", groups, ok)
	}
	if policy, ok := registry.LookupDupePolicy("BHD"); !ok || policy.ID != "bhd/duplicate/v3" || policy.SizeVariancePercent != 0 ||
		!slices.Equal(policy.SlotDimensions, []trackers.DupeDimension{
			trackers.DupeDimensionMediaKind, trackers.DupeDimensionResolution,
		}) {
		t.Fatalf("BHD dupe policy = %#v, %t", policy, ok)
	}
	if definition, ok := registry.Lookup("BHD"); !ok {
		t.Fatal("expected BHD definition")
	} else if _, ok := definition.(dupe.Factory); !ok {
		t.Fatal("expected BHD dupe factory")
	}
	if _, ok := registry.LookupDataFactory("BHD"); !ok {
		t.Fatal("expected BHD data factory")
	}
}

func TestNewRegistryIncludesBTNPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if _, ok := registry.LookupMetadataPolicy("BTN"); !ok {
		t.Fatal("expected BTN metadata policy")
	}
	if policy, ok := registry.LookupUploadArtifactPolicy("BTN"); !ok || policy.Source != "BTN" || !policy.RequireAnnounce {
		t.Fatalf("BTN upload artifact policy = %#v, %t", policy, ok)
	}
	if groups, ok := registry.LookupBannedGroups("BTN"); !ok || !slices.Contains(groups, "ZMNT") {
		t.Fatalf("BTN banned groups = %#v, %t", groups, ok)
	}
	if definition, ok := registry.Lookup("BTN"); !ok {
		t.Fatal("expected BTN definition")
	} else if _, ok := definition.(dupe.Factory); !ok {
		t.Fatal("expected BTN dupe factory")
	}
	if _, ok := registry.LookupDataFactory("BTN"); !ok {
		t.Fatal("expected BTN data factory")
	}
	if _, ok := registry.LookupClaimCheckerFactory("BTN"); !ok {
		t.Fatal("expected BTN claim checker factory")
	}
	btnConfig := config.Config{Metadata: config.MetadataConfig{BTNAPI: strings.Repeat("x", 25)}}
	if ready, owned := registry.DataLookupConfigured("BTN", btnConfig); !owned || !ready {
		t.Fatalf("BTN lookup readiness = %t, %t", ready, owned)
	}
}

func TestNewRegistryIncludesHDBPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if _, ok := registry.LookupMetadataPolicy("HDB"); !ok {
		t.Fatal("expected HDB metadata policy")
	}
	if policy, ok := registry.LookupUploadArtifactPolicy("HDB"); !ok || policy.Source != "HDBits" {
		t.Fatalf("HDB upload artifact policy = %#v, %t", policy, ok)
	}
	if policy, ok := registry.LookupArtifactPolicy("HDB"); !ok || policy.MaxPieceSizeMiB != 32 {
		t.Fatalf("HDB artifact policy = %#v, %t", policy, ok)
	}
	if _, ok := registry.LookupDataFactory("HDB"); !ok {
		t.Fatal("expected HDB data factory")
	}
	if _, ok := registry.LookupClaimCheckerFactory("HDB"); !ok {
		t.Fatal("expected HDB-owned claim checker factory")
	}
	cfg := config.Config{Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"HDB": {Username: "user", Passkey: "pass"}}}}
	if ready, owned := registry.DataLookupConfigured("HDB", cfg); !owned || !ready {
		t.Fatalf("HDB lookup readiness = %t, %t", ready, owned)
	}
}

func TestNewRegistryIncludesHDTArtifactPolicy(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if policy, ok := registry.LookupArtifactPolicy("HDT"); !ok || policy.MaxPieceSizeMiB != 16 {
		t.Fatalf("HDT artifact policy = %#v, %t; want 16 MiB maximum", policy, ok)
	}
}

func TestNewRegistryIncludesPTPPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	uploadPolicy, ok := registry.LookupUploadArtifactPolicy("PTP")
	if !ok || uploadPolicy.Source != "PTP" || !uploadPolicy.RequireAnnounce {
		t.Fatalf("PTP upload artifact policy = %#v, %t", uploadPolicy, ok)
	}
	policy, ok := registry.LookupDataPolicy("PTP")
	if !ok || policy.Cooldown != time.Minute {
		t.Fatalf("PTP data policy = %#v, %t", policy, ok)
	}
}

func TestNewRegistryIncludesImageHostPolicies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	tests := []struct {
		tracker              string
		host                 string
		conditionalHost      string
		disableWithoutRehost bool
	}{
		{
			tracker:              "HDB",
			host:                 "hdb",
			disableWithoutRehost: true,
		},
		{tracker: "PTP", host: "passtheimage"},
		{tracker: "LST", conditionalHost: "lostimg"},
		{tracker: "RF", conditionalHost: "reelflix"},
	}
	for _, test := range tests {
		policy, ok := registry.LookupImageHostPolicy(test.tracker)
		if !ok || (test.host != "" && !slices.Contains(policy.AllowedHosts, test.host)) {
			t.Errorf("%s image policy = %#v, %t", test.tracker, policy, ok)
			continue
		}
		if policy.DisableWithoutRehost != test.disableWithoutRehost {
			t.Errorf("%s image policy flags = %#v", test.tracker, policy)
		}
		if policy.ConditionalHost != test.conditionalHost {
			t.Errorf("%s conditional image host = %q", test.tracker, policy.ConditionalHost)
		}
	}
	bhdPolicy, ok := registry.LookupImageHostPolicy("BHD")
	if !ok ||
		!slices.Equal(bhdPolicy.AllowedHosts, []string{"imgbox", "imgbb", "pixhost", "bhd", "passtheimage"}) ||
		bhdPolicy.DisableWithoutRehost || bhdPolicy.ConditionalHost != "" {
		t.Errorf("BHD image policy = %#v, %t", bhdPolicy, ok)
	}
}

func TestNewRegistryIncludesAuthResolvers(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	for _, tracker := range registry.Names() {
		wantMode := "api_key"
		switch tracker {
		case "AZ", "CZ", "PHD":
			wantMode = "form"
		case "AR", "FF", "FL":
			wantMode = "cookies_or_login"
		case "ASC", "BJS", "BT", "HDS", "HDT", "IS", "PTS":
			wantMode = "cookies"
		case "BTN", "PTP":
			wantMode = "api_and_upload_session"
		case "CZT":
			wantMode = "passkey"
		case "HDB":
			wantMode = "passkey_cookie"
		case "RTF":
			wantMode = "api_key_or_refresh"
		case "TL":
			wantMode = "form_upload"
		}
		wantLogin := slices.Contains([]string{"AR", "BTN", "FF", "FL", "PTP", "RTF", "TL"}, tracker)
		wantResolver := slices.Contains([]string{"AR", "ASC", "AZ", "BT", "BTN", "CZ", "FF", "FL", "HDB", "HDT", "PHD", "PTP", "RTF", "TL"}, tracker)
		want2FA := tracker == "BTN" || tracker == "PTP" || tracker == "TL"
		capability, ok := registry.LookupAuthCapability(tracker)
		if !ok || capability.TrackerID != tracker || capability.SupportsLogin != wantLogin {
			t.Errorf("%s auth capability = %#v, %t", tracker, capability, ok)
		}
		requirements, ok := registry.ResolveEffectiveAuthRequirements(tracker, config.Config{}, config.TrackerConfig{})
		if !ok || len(requirements.Alternatives) == 0 || requirements.Mode != wantMode || requirements.Supports2FA != want2FA {
			t.Errorf("%s effective auth requirements = %#v, %t", tracker, requirements, ok)
		}
		if _, ok := registry.LookupAuthSessionResolver(tracker); ok != wantResolver {
			t.Errorf("%s auth resolver = %t, want %t", tracker, ok, wantResolver)
		}
	}
}

func TestNewRegistryResolvesHybridAuthRequirements(t *testing.T) {
	t.Parallel()

	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	tests := []struct {
		name       string
		tracker    string
		cfg        config.TrackerConfig
		wantMode   string
		want2FA    bool
		wantFirst  []trackers.AuthRequirement
		wantSecond []trackers.AuthRequirement
	}{
		{
			name:      "BTN API and cookie",
			tracker:   "BTN",
			wantMode:  "api_and_upload_session",
			want2FA:   true,
			wantFirst: []trackers.AuthRequirement{trackers.AuthRequirementAPIKey, trackers.AuthRequirementStoredCookie},
			wantSecond: []trackers.AuthRequirement{
				trackers.AuthRequirementAPIKey,
				trackers.AuthRequirementCredentialLogin,
			},
		},
		{
			name:     "HDB username passkey cookie",
			tracker:  "HDB",
			wantMode: "passkey_cookie",
			wantFirst: []trackers.AuthRequirement{
				trackers.AuthRequirementUsername,
				trackers.AuthRequirementPasskey,
				trackers.AuthRequirementStoredCookie,
			},
		},
		{
			name:     "PTP API and upload session",
			tracker:  "PTP",
			wantMode: "api_and_upload_session",
			want2FA:  true,
			wantFirst: []trackers.AuthRequirement{
				trackers.AuthRequirementAPIUser,
				trackers.AuthRequirementAPIKey,
				trackers.AuthRequirementStoredCookie,
			},
		},
		{
			name:      "RTF API key or credential refresh",
			tracker:   "RTF",
			wantMode:  "api_key_or_refresh",
			wantFirst: []trackers.AuthRequirement{trackers.AuthRequirementAPIKey},
			wantSecond: []trackers.AuthRequirement{
				trackers.AuthRequirementCredentialLogin,
			},
		},
		{
			name:      "TL API upload",
			tracker:   "TL",
			cfg:       config.TrackerConfig{APIUpload: true},
			wantMode:  "api_upload",
			wantFirst: []trackers.AuthRequirement{trackers.AuthRequirementPasskey},
		},
		{
			name:     "TL form upload",
			tracker:  "TL",
			wantMode: "form_upload",
			want2FA:  true,
			wantFirst: []trackers.AuthRequirement{
				trackers.AuthRequirementStoredCookie,
				trackers.AuthRequirementPasskey,
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requirements, ok := registry.ResolveEffectiveAuthRequirements(test.tracker, config.Config{}, test.cfg)
			if !ok {
				t.Fatalf("%s requirements missing", test.tracker)
			}
			if requirements.Mode != test.wantMode || requirements.Supports2FA != test.want2FA {
				t.Fatalf("%s requirements = %#v", test.tracker, requirements)
			}
			if len(requirements.Alternatives) == 0 || !slices.Equal(requirements.Alternatives[0].AllOf, test.wantFirst) {
				t.Fatalf("%s first alternative = %#v, want %#v", test.tracker, requirements.Alternatives, test.wantFirst)
			}
			if test.wantSecond != nil &&
				(len(requirements.Alternatives) < 2 || !slices.Equal(requirements.Alternatives[1].AllOf, test.wantSecond)) {
				t.Fatalf("%s second alternative = %#v, want %#v", test.tracker, requirements.Alternatives, test.wantSecond)
			}
		})
	}
}

func TestNewRegistryClassifiesTrackerFamilies(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if family, ok := registry.LookupFamily("AITHER"); !ok || family != trackers.FamilyUnit3D {
		t.Fatalf("AITHER family = %q, %t", family, ok)
	}
	if family, ok := registry.LookupFamily("AZ"); !ok || family != trackers.FamilyAZFamily {
		t.Fatalf("AZ family = %q, %t", family, ok)
	}
	if family, ok := registry.LookupFamily("PTP"); !ok || family != trackers.FamilyStandalone {
		t.Fatalf("PTP family = %q, %t", family, ok)
	}
	if !slices.Contains(registry.NamesByFamily(trackers.FamilyUnit3D), "AITHER") {
		t.Fatal("expected AITHER in Unit3D registry names")
	}
}

func TestNewRegistryDeclaresLocalizedMetadataConsumers(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if !registry.NeedsLocalizedMetadata([]string{"ASC", "BJS", "BT"}, "pt-BR") {
		t.Fatal("expected pt-BR localized metadata consumers")
	}
	if registry.NeedsLocalizedMetadata([]string{"PTP"}, "pt-BR") {
		t.Fatal("did not expect PTP to consume pt-BR metadata")
	}
}

func TestNewRegistryDeclaresDescriptionGroups(t *testing.T) {
	registry, err := NewRegistry()
	if err != nil {
		t.Fatalf("new registry: %v", err)
	}
	if got := trackers.DescriptionOverrideGroupForTrackerWithRegistry("ACM", registry); got != "acm" {
		t.Fatalf("ACM description group = %q", got)
	}
	if got := trackers.DescriptionOverrideGroupForTrackerWithRegistry("AITHER", registry); got != "unit3d" {
		t.Fatalf("AITHER description group = %q", got)
	}
	for _, name := range registry.Names() {
		descriptor, _ := registry.LookupDescriptor(name)
		want := ""
		if descriptor.Family == trackers.FamilyStandalone || slices.Contains([]string{"ACM", "OE", "SP"}, name) {
			want = strings.ToLower(name)
		}
		if descriptor.DescriptionGroup != want {
			t.Errorf("%s description group = %q, want %q", name, descriptor.DescriptionGroup, want)
		}
	}
	if policy, ok := registry.LookupClaimPolicy("AITHER"); !ok || !policy.APIBacked {
		t.Fatalf("AITHER claim policy = %#v, %t", policy, ok)
	}
}

func validationPolicyIDIsVersioned(id string) bool {
	for component := range strings.SplitSeq(id, "+") {
		prefix, versionText, ok := strings.CutLast(component, "-v")
		version, err := strconv.Atoi(versionText)
		if !ok || prefix == "" || err != nil || version < 1 {
			return false
		}
	}
	return true
}

func TestSavedDescriptionGroupPreservesGeneratedContent(t *testing.T) {
	t.Parallel()
	registry := MustNewRegistry()
	const logo = "https://image.tmdb.org/t/p/original/example-logo.png"
	const synopsis = "Example episode synopsis."
	const signature = "[right][url=https://github.com/autobrr/upbrr][size=4]Uploaded by upbrr[/size][/url][/right]"
	media := &api.ExactMediaAssets{}
	images := make([]string, 0, 4)
	for index := range 4 {
		imagePath := filepath.Join(t.TempDir(), fmt.Sprintf("screen-%d.png", index))
		raw := fmt.Sprintf("https://img.ptscreens.com/example-screen-%d.png", index)
		thumb := fmt.Sprintf("https://img.ptscreens.com/example-screen-%d.md.png", index)
		web := fmt.Sprintf("https://ptscreens.com/image/example-screen-%d", index)
		media.Screenshots = append(media.Screenshots, api.ScreenshotImage{Path: imagePath, Purpose: api.ScreenshotPurposeFinal})
		media.ScreenshotUploads = append(media.ScreenshotUploads, api.UploadedImageLink{
			ImagePath:  imagePath,
			Host:       "ptscreens",
			UsageScope: "global",
			RawURL:     raw,
			ImgURL:     thumb,
			WebURL:     web,
		})
		images = append(images, fmt.Sprintf("[url=%s][img=500]%s[/img][/url]", web, thumb))
	}
	body := "[center][img=300]" + logo + "[/img][/center]\n\n[center]" + synopsis + "[/center]\n\n[center]\n" +
		strings.Join(images[:2], " ") + "\n" + strings.Join(images[2:], " ") + "\n[/center]\n\ntest\n\n" + signature
	meta := api.UploadSubject{
		SourcePath:         filepath.Join(t.TempDir(), "Example.Release.2026.mkv"),
		Options:            api.UploadOptions{Screens: 4},
		ExactMedia:         media,
		ImageHostOverrides: api.ImageHostOverrides{SkipUpload: new(true)},
		DescriptionGroups: []api.DescriptionBuilderGroup{{
			GroupKey:       "unit3d",
			Trackers:       []string{"AITHER"},
			RawDescription: body,
			HasOverride:    true,
			Final:          true,
		}},
		EpisodeOverview:  synopsis,
		ProviderMetadata: api.SourceScopedMetadata{TMDB: &api.TMDBMetadata{Logo: logo}},
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")}, ImageHosting: config.ImageHostingConfig{Host1: "ptscreens"}}
	cfg.Description.AddLogo = true
	cfg.Description.EpisodeOverview = true
	cfg.Description.LogoSize = 300
	service := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, descriptionPreviewPersistence{}, registry)
	for save := range 2 {
		preview, err := service.BuildPreparation(t.Context(), api.NewDescriptionSubject(meta), []string{"AITHER"})
		if err != nil || len(preview.ContentFailures) != 0 || len(preview.Descriptions) != 1 {
			t.Fatalf("save %d failed: preview=%+v err=%v", save, preview, err)
		}
		got := preview.Descriptions[0].RawDescription
		if got != body {
			t.Fatalf("save %d changed edited description:\nwant %s\ngot %s", save, body, got)
		}
		meta.DescriptionGroups[0].RawDescription = got
	}
}

func TestManualLanguageNoteKeepsAnalysisLayoutEffective(t *testing.T) {
	t.Parallel()
	registry := MustNewRegistry()
	meta := api.UploadSubject{
		SourcePath:          filepath.Join(t.TempDir(), "Example.Release.2026.mkv"),
		DescriptionTemplate: "Release notes",
		ManualLanguages:     api.ManualLanguageFacts{Audio: []string{"English"}},
		ExactMedia: &api.ExactMediaAssets{
			ImageHostUploadSkipped: true,
			AudioAnalysis:          &api.AudioAnalysisRef{ID: "audio", Revision: 1},
			AudioTracks:            []api.AudioDescriptionTrack{{Ordinal: 1, Stats: "Peak -1 dB"}},
		},
	}
	for _, hide := range []bool{false, true} {
		cfg := config.Config{Description: config.DescriptionSettingsConfig{
			AudioPlotsLabel: "Global audio heading",
			Labels:          map[string]string{"aither.audio_plots": "Audio evidence"},
			ItemOptions:     map[string]config.DescriptionItemOptions{"audio_analysis": {Hidden: hide}},
		}}
		service := trackers.NewServiceWithRegistry(cfg, api.NopLogger{}, descriptionPreviewPersistence{}, registry)
		preview, err := service.BuildPreparation(t.Context(), api.NewDescriptionSubject(meta), []string{"AITHER"})
		if err != nil || len(preview.ContentFailures) != 0 || len(preview.Descriptions) != 1 {
			t.Fatalf("could not build the release description: %+v, err=%v", preview, err)
		}
		raw := preview.Descriptions[0].RawDescription
		if !strings.Contains(raw, "Audio Language/s: English") ||
			strings.Contains(raw, "[spoiler=Audio evidence]") == hide || strings.Contains(raw, "Peak -1 dB") == hide {
			t.Fatalf("manual language note and analysis visibility disagree, hide=%t: %s", hide, raw)
		}
	}
}

func TestConnectionProbesRegisteredForVerifiedFamilies(t *testing.T) {
	t.Parallel()
	registry := MustNewRegistry()
	for _, family := range []trackers.Family{trackers.FamilyUnit3D, trackers.FamilyAZFamily} {
		for _, name := range registry.NamesByFamily(family) {
			descriptor, _ := registry.LookupDescriptor(name)
			if descriptor.ConnectionProbe.Test == nil || descriptor.ConnectionProbe.StoredCookies != (family == trackers.FamilyAZFamily) {
				t.Errorf("%s missing family-owned probe or wrong session source", name)
			}
			if family == trackers.FamilyUnit3D {
				if descriptor.ConnectionProbe.DraftConfig == nil {
					t.Errorf("%s missing unsaved-key selection", name)
					continue
				}
				selected := descriptor.ConnectionProbe.DraftConfig(config.TrackerConfig{
					APIKey:   "synthetic-api-key",
					Passkey:  "must-not-select",
					Username: "must-not-select",
					Password: "must-not-select",
				})
				if selected.APIKey != "synthetic-api-key" || selected.Passkey != "" || selected.Username != "" || selected.Password != "" {
					t.Errorf("%s lost the draft key or selected unrelated credentials", name)
				}
			}
		}
	}
}
