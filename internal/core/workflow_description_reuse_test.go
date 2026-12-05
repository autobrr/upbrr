// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerimpl "github.com/autobrr/upbrr/internal/trackers/impl"
	"github.com/autobrr/upbrr/pkg/api"
)

type workflowDescriptionReuseRepositoryFake struct {
	sourcePath string
	value      api.ReusableDescription
	saves      int
	loads      int
}

func (r *workflowDescriptionReuseRepositoryFake) store(sourcePath string, value api.ReusableDescription) {
	r.sourcePath = sourcePath
	r.value = value
	r.saves++
}

func (r *workflowDescriptionReuseRepositoryFake) LoadReusableDescription(
	_ context.Context,
	sourcePath string,
) (api.ReusableDescription, bool, error) {
	r.loads++
	if sourcePath != r.sourcePath || !r.value.Valid() {
		return api.ReusableDescription{}, false, nil
	}
	return r.value, true, nil
}

type workflowDescriptionReuseResolverFake struct {
	subject        api.UploadSubject
	inputs         []api.UploadSubjectInput
	useInputGroups bool
}

func (r *workflowDescriptionReuseResolverFake) ResolveUploadSubject(
	_ context.Context,
	input api.UploadSubjectInput,
) (api.UploadSubject, error) {
	r.inputs = append(r.inputs, input)
	subject := r.subject
	if r.useInputGroups {
		subject.DescriptionGroups = input.DescriptionGroups
	}
	return subject, nil
}

type workflowDescriptionReuseFixture struct {
	builder        workflowDescriptionBuilder
	repository     *workflowDescriptionReuseRepositoryFake
	resolver       *workflowDescriptionReuseResolverFake
	service        *workflowDescriptionServiceFake
	oldRelease     api.ReleaseRef
	currentRelease api.ReleaseRef
	projections    api.TrackerReleaseProjectionSet
	oldMedia       api.MediaArtifactSet
	currentMedia   api.MediaArtifactSet
	oldPrivate     workflowMediaPrivateArtifacts
	currentPrivate workflowMediaPrivateArtifacts
	instructions   api.DescriptionInstructions
	snapshot       api.DescriptionSet
	currentScreen  string
}

// recordReusableDescriptions simulates the repository commit after preparation;
// preparation itself must never publish cache state ahead of the workflow save.
func (f *workflowDescriptionReuseFixture) recordReusableDescriptions(t *testing.T, release api.ReleaseRef,
	media api.MediaArtifactSet, private any, snapshot api.DescriptionSet,
) error {
	t.Helper()
	saves := f.repository.saves
	record, err := f.builder.PrepareReusableDescriptions(t.Context(), release, f.projections, media, private, f.instructions, snapshot)
	if f.repository.saves != saves {
		t.Fatal("reuse preparation wrote cache before workflow commit")
	}
	if err != nil || record == nil {
		return err
	}
	f.repository.store(record.SourcePath, record.Description)
	return nil
}

func TestWorkflowDescriptionReuseRestoresCurrentGenerationWithoutBuilding(t *testing.T) {
	t.Parallel()

	fixture := newWorkflowDescriptionReuseFixture(t)
	ctx := t.Context()
	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
		t.Fatalf("record reusable descriptions: %v", err)
	}
	if fixture.repository.saves != 1 {
		t.Fatalf("reusable description saves = %d, want 1", fixture.repository.saves)
	}

	fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
	currentInstructions := fixture.instructions
	currentInstructions.Overrides = nil
	restored, restoredInstructions, err := fixture.builder.RestoreCompatibleDescriptions(
		ctx,
		fixture.currentRelease,
		fixture.projections,
		fixture.currentMedia,
		fixture.currentPrivate,
		currentInstructions,
	)
	if err != nil {
		t.Fatalf("restore reusable descriptions: %v", err)
	}
	if fixture.service.builds != 0 {
		t.Fatalf("description preparation builds = %d, want 0", fixture.service.builds)
	}
	if !reflect.DeepEqual(restored.Descriptions, fixture.snapshot.Descriptions) ||
		!reflect.DeepEqual(restored.TrackerResults, fixture.snapshot.TrackerResults) {
		t.Fatalf("restored descriptions = %#v", restored)
	}
	if !reflect.DeepEqual(restoredInstructions.Overrides, fixture.instructions.Overrides) {
		t.Fatalf("restored overrides = %#v, want %#v", restoredInstructions.Overrides, fixture.instructions.Overrides)
	}
	if restoredInstructions.Options != currentInstructions.Options || restoredInstructions.TemplateVersion != currentInstructions.TemplateVersion ||
		!reflect.DeepEqual(restoredInstructions.QuestionnaireAnswers, currentInstructions.QuestionnaireAnswers) {
		t.Fatalf("restored instructions changed current settings = %#v", restoredInstructions)
	}
	wantInput, wantTemplate, err := fixture.builder.Fingerprints(
		ctx,
		fixture.currentRelease,
		fixture.projections,
		fixture.currentMedia,
		fixture.currentPrivate,
		restoredInstructions,
	)
	if err != nil {
		t.Fatalf("current fingerprints: %v", err)
	}
	if restored.InputFingerprint != wantInput || restored.TemplateFingerprint != wantTemplate {
		t.Fatalf("restored fingerprints input=%s template=%s, want input=%s template=%s",
			restored.InputFingerprint, restored.TemplateFingerprint, wantInput, wantTemplate)
	}
	if restored.InputFingerprint == fixture.snapshot.InputFingerprint {
		t.Fatal("restored description retained prior workflow fingerprint")
	}
}

func TestWorkflowDescriptionReuseRejectsChangedDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(*workflowDescriptionReuseFixture)
	}{
		{
			name: "facts",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				fixture.resolver.subject.EffectiveMetadata.Title = "Changed title"
			},
		},
		{
			name: "template",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				fixture.resolver.subject.DescriptionTemplate = "Changed template"
			},
		},
		{
			name: "config",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				fixture.builder.config.ScreenshotHandling.ToneMap = !fixture.builder.config.ScreenshotHandling.ToneMap
			},
		},
		{
			name: "image bytes",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				if err := os.WriteFile(fixture.currentScreen, []byte("changed screenshot"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "image order",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				fixture.currentMedia.Artifacts[0].Order, fixture.currentMedia.Artifacts[1].Order =
					fixture.currentMedia.Artifacts[1].Order, fixture.currentMedia.Artifacts[0].Order
			},
		},
		{
			name: "hosted processing evidence",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				link := fixture.currentPrivate.HostedImages["host-screen-one"]
				link.Tonemapping = api.ScreenshotTonemapped
				fixture.currentPrivate.HostedImages["host-screen-one"] = link
			},
		},
		{
			name: "hosted account binding",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				link := fixture.currentPrivate.HostedImages["host-screen-one"]
				link.AccountScope = "different-account"
				fixture.currentPrivate.HostedImages["host-screen-one"] = link
			},
		},
		{
			name: "hosted URL",
			mutate: func(fixture *workflowDescriptionReuseFixture) {
				fixture.currentPrivate.HostedImages["host-screen-one"] = api.UploadedImageLink{
					ImagePath:    fixture.currentPrivate.Screenshots[0].Path,
					Host:         "images.example",
					UsageScope:   "global",
					AccountScope: "account-one",
					RawURL:       "https://images.example/changed-screen-one.png",
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newWorkflowDescriptionReuseFixture(t)
			ctx := t.Context()
			if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
				t.Fatalf("record reusable descriptions: %v", err)
			}
			fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
			test.mutate(&fixture)
			instructions := fixture.instructions
			instructions.Overrides = nil
			restored, _, err := fixture.builder.RestoreCompatibleDescriptions(
				ctx,
				fixture.currentRelease,
				fixture.projections,
				fixture.currentMedia,
				fixture.currentPrivate,
				instructions,
			)
			if err != nil {
				t.Fatalf("restore reusable descriptions: %v", err)
			}
			if len(restored.Descriptions) != 0 {
				t.Fatalf("restored changed dependency = %#v", restored)
			}
			if fixture.service.builds != 0 {
				t.Fatalf("cache rejection built descriptions = %d", fixture.service.builds)
			}
		})
	}
}

func TestWorkflowDescriptionReuseSkipsIncompleteSnapshotsAndFreshOverrides(t *testing.T) {
	t.Parallel()

	fixture := newWorkflowDescriptionReuseFixture(t)
	ctx := t.Context()
	incomplete := fixture.snapshot
	incomplete.Failures = []api.WorkflowFailure{{}}
	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, incomplete); err != nil {
		t.Fatalf("record incomplete reusable descriptions: %v", err)
	}
	if fixture.repository.saves != 0 {
		t.Fatalf("incomplete snapshot saved %d reusable records", fixture.repository.saves)
	}

	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
		t.Fatalf("record reusable descriptions: %v", err)
	}
	fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
	fresh := fixture.instructions
	fresh.Overrides = []api.DescriptionOverrideInput{{GroupKey: "alpha", Source: "fresh edit"}}
	restored, returnedInstructions, err := fixture.builder.RestoreCompatibleDescriptions(
		ctx,
		fixture.currentRelease,
		fixture.projections,
		fixture.currentMedia,
		fixture.currentPrivate,
		fresh,
	)
	if err != nil {
		t.Fatalf("restore with fresh override: %v", err)
	}
	if len(restored.Descriptions) != 0 || !reflect.DeepEqual(returnedInstructions.Overrides, fresh.Overrides) {
		t.Fatalf("fresh override cache result descriptions=%#v instructions=%#v", restored, returnedInstructions)
	}

	fixture.resolver.subject.MediaBinding.CompatibilityKey = ""
	if err := fixture.recordReusableDescriptions(t, fixture.currentRelease, fixture.currentMedia, fixture.currentPrivate, fixture.snapshot); err != nil {
		t.Fatalf("record legacy binding: %v", err)
	}
	if fixture.repository.saves != 1 {
		t.Fatalf("legacy binding unexpectedly saved reusable record count=%d", fixture.repository.saves)
	}
}

func TestWorkflowDescriptionReuseRetainsOptionalEmptyText(t *testing.T) {
	t.Parallel()
	fixture := newWorkflowDescriptionReuseFixture(t)
	fixture.snapshot.Descriptions[0].Source = ""
	fixture.snapshot.Descriptions[0].Rendered = ""
	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	if fixture.repository.saves != 0 {
		t.Fatal("required empty description was reused")
	}
	fixture.projections.Projections[1].Artifacts.AllowEmptyDescription = true
	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	if fixture.repository.saves != 1 {
		t.Fatal("optional empty description was not saved")
	}
	fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
	instructions := fixture.instructions
	instructions.Overrides = nil
	restored, _, err := fixture.builder.RestoreCompatibleDescriptions(t.Context(), fixture.currentRelease, fixture.projections,
		fixture.currentMedia, fixture.currentPrivate, instructions)
	if err != nil || len(restored.Descriptions) != 2 || restored.Descriptions[0].Source != "" || restored.Descriptions[0].Rendered != "" {
		t.Fatalf("optional empty description restore = %+v, err=%v", restored, err)
	}
}

func newWorkflowDescriptionReuseFixture(t *testing.T) workflowDescriptionReuseFixture {
	t.Helper()
	root := t.TempDir()
	sourcePath := filepath.Join(root, "Example.Release.2026.mkv")
	compatibilityKey := api.MediaCompatibilityKey(strings.Repeat("a", 64))
	oldRelease := api.ReleaseRef{SourcePath: sourcePath, Generation: 1}
	currentRelease := api.ReleaseRef{SourcePath: sourcePath, Generation: 2}
	oldPrivate := reusableDescriptionPrivateMedia(t, root, "old")
	currentPrivate := reusableDescriptionPrivateMedia(t, root, "current")
	oldMedia := reusableDescriptionMediaSet("old", 1)
	currentMedia := reusableDescriptionMediaSet("current", 2)
	resolver := &workflowDescriptionReuseResolverFake{
		subject: reusableDescriptionSubjectForFixture(oldRelease, 1),
	}
	resolver.subject.MediaBinding.CompatibilityKey = compatibilityKey
	repository := &workflowDescriptionReuseRepositoryFake{}
	service := &workflowDescriptionServiceFake{}
	builder := workflowDescriptionBuilder{
		config: config.Config{
			MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(root, "upbrr.db")},
			Description: config.DescriptionSettingsConfig{
				CustomSignature: "Signature",
				ThumbnailSize:   350,
			},
		},
		resolver: resolver,
		trackers: service,
		reuse:    repository,
	}
	instructions := api.DescriptionInstructions{
		Overrides: []api.DescriptionOverrideInput{{GroupKey: "alpha", Source: "saved edit"}},
		QuestionnaireAnswers: map[api.TrackerID]map[string]string{
			"ALPHA": {"edition": "theatrical"},
		},
		Options:         api.UploadOptions{Screens: 2, InteractionMode: api.InteractionModeInteractive},
		TemplateVersion: "workflow-v1",
	}
	snapshot := api.DescriptionSet{
		InputFingerprint:    workflowTestFingerprint(t, "old-description-input"),
		TemplateFingerprint: workflowTestFingerprint(t, "old-description-template"),
		Descriptions: []api.RenderedDescription{
			{
				GroupKey:           "beta",
				TrackerIDs:         []api.TrackerID{"BETA"},
				Source:             "saved beta source",
				Rendered:           "<p>saved beta source</p>",
				ContentFingerprint: workflowTestFingerprint(t, "beta-description"),
			},
			{
				GroupKey:           "alpha",
				TrackerIDs:         []api.TrackerID{"ALPHA"},
				Source:             "saved alpha source",
				Rendered:           "<p>saved alpha source</p>",
				ContentFingerprint: workflowTestFingerprint(t, "alpha-description"),
			},
		},
		TrackerResults: []api.DescriptionTrackerResult{
			{TrackerID: "BETA", Status: api.StageStatusCompleted},
			{TrackerID: "ALPHA", Status: api.StageStatusCompleted},
		},
		Status: api.StageStatusCompleted,
	}
	projections := api.TrackerReleaseProjectionSet{Projections: []api.TrackerReleaseProjection{
		{
			TrackerID:        "ALPHA",
			DisplayName:      "Alpha",
			DescriptionGroup: "alpha",
			Artifacts:        api.TrackerArtifactRequirements{Description: true},
			NamingPolicyID:   "alpha-v1",
		},
		{
			TrackerID:        "BETA",
			DisplayName:      "Beta",
			DescriptionGroup: "beta",
			Artifacts:        api.TrackerArtifactRequirements{Description: true},
			NamingPolicyID:   "beta-v1",
		},
	}}
	return workflowDescriptionReuseFixture{
		builder:        builder,
		repository:     repository,
		resolver:       resolver,
		service:        service,
		oldRelease:     oldRelease,
		currentRelease: currentRelease,
		projections:    projections,
		oldMedia:       oldMedia,
		currentMedia:   currentMedia,
		oldPrivate:     oldPrivate,
		currentPrivate: currentPrivate,
		instructions:   instructions,
		snapshot:       snapshot,
		currentScreen:  currentPrivate.Screenshots[0].Path,
	}
}

func reusableDescriptionSubjectForFixture(release api.ReleaseRef, generation api.PreparedGeneration) api.UploadSubject {
	return api.UploadSubject{
		SourcePath:          release.SourcePath,
		DescriptionTemplate: "Template v1",
		MediaBinding: api.PreparedMediaBinding{
			SourcePath:               release.SourcePath,
			PreparedMediaFingerprint: "prepared-media-" + string(rune('0'+generation)),
			PreparedGeneration:       generation,
			CompatibilityKey:         api.MediaCompatibilityKey(strings.Repeat("a", 64)),
		},
		EffectiveMetadata: api.EffectiveMetadata{Title: "Example Title", Year: 2026},
		Identity: api.ExternalIdentity{
			SourcePath: release.SourcePath,
			Generation: generation,
			TMDBID:     42,
			ResolvedAt: time.Date(2026, time.January, int(generation), 0, 0, 0, 0, time.UTC),
			Resolution: api.IdentityResolutionKey{SourceFingerprint: "old-generation"},
			Dependencies: api.IdentityDependencySet{
				TMDB: api.IdentityDependency{ID: 42, IMDBID: 7},
			},
		},
		ProviderMetadata: api.SourceScopedMetadata{
			SourcePath: release.SourcePath,
			Generation: generation,
			UpdatedAt:  time.Date(2026, time.January, int(generation), 1, 0, 0, 0, time.UTC),
		},
		TrackerData: []api.TrackerMetadata{{
			Tracker:   "ALPHA",
			TMDBID:    42,
			UpdatedAt: time.Date(2026, time.January, int(generation), 2, 0, 0, 0, time.UTC),
		}},
	}
}

func reusableDescriptionMediaSet(prefix string, revision api.WorkflowRevision) api.MediaArtifactSet {
	return api.MediaArtifactSet{
		ID:       api.MediaArtifactSetID(prefix + "-media"),
		Revision: revision,
		Artifacts: []api.MediaArtifact{
			{
				ID:       "screen-one",
				Kind:     api.MediaArtifactScreenshot,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
				Order:    0,
			},
			{
				ID:       "screen-two",
				Kind:     api.MediaArtifactScreenshot,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
				Order:    1,
			},
			{
				ID:       "menu-one",
				Kind:     api.MediaArtifactDVDMenu,
				Purpose:  api.ScreenshotPurposeMenu,
				Selected: true,
				Order:    0,
			},
			{
				ID:       "host-screen-one",
				Kind:     api.MediaArtifactHostedImage,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
				Source:   "screen-one",
				Order:    0,
			},
			{
				ID:       "host-screen-two",
				Kind:     api.MediaArtifactHostedImage,
				Purpose:  api.ScreenshotPurposeFinal,
				Selected: true,
				Source:   "screen-two",
				Order:    1,
			},
			{
				ID:       "host-menu-one",
				Kind:     api.MediaArtifactHostedImage,
				Purpose:  api.ScreenshotPurposeMenu,
				Selected: true,
				Source:   "menu-one",
				Order:    0,
			},
		},
	}
}

func reusableDescriptionPrivateMedia(t *testing.T, root, prefix string) workflowMediaPrivateArtifacts {
	t.Helper()
	write := func(name, contents string) string {
		t.Helper()
		pathValue := filepath.Join(root, prefix+"-"+name)
		if err := os.WriteFile(pathValue, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		return pathValue
	}
	screenOne := write("screen-one.png", "screen one")
	screenTwo := write("screen-two.png", "screen two")
	menu := write("menu-one.png", "menu one")
	return workflowMediaPrivateArtifacts{
		Screenshots: []api.ScreenshotImage{
			{
				Path:             screenOne,
				Purpose:          api.ScreenshotPurposeFinal,
				Index:            1,
				TimestampSeconds: 1.5,
				Width:            1920,
				Height:           1080,
			},
			{
				Path:             screenTwo,
				Purpose:          api.ScreenshotPurposeFinal,
				Index:            2,
				TimestampSeconds: 3.5,
				Width:            1920,
				Height:           1080,
			},
		},
		DVDMenus: []api.DVDMenuCaptureImage{{
			Path:    menu,
			Purpose: api.ScreenshotPurposeMenu,
			Index:   1,
			Width:   720,
			Height:  480,
		}},
		HostedImages: map[api.PublicResourceID]api.UploadedImageLink{
			"host-screen-one": {
				ImagePath:    screenOne,
				Host:         "images.example",
				UsageScope:   "global",
				AccountScope: "account-one",
				RawURL:       "https://images.example/screen-one.png",
				UploadedAt:   time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
			},
			"host-screen-two": {
				ImagePath:    screenTwo,
				Host:         "images.example",
				UsageScope:   "global",
				AccountScope: "account-one",
				RawURL:       "https://images.example/screen-two.png",
				UploadedAt:   time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
			},
			"host-menu-one": {
				ImagePath:    menu,
				Host:         "images.example",
				UsageScope:   "global",
				AccountScope: "account-one",
				RawURL:       "https://images.example/menu-one.png",
				UploadedAt:   time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
			},
		},
		HostedSources: map[api.PublicResourceID]api.PublicResourceID{
			"host-screen-one": "screen-one",
			"host-screen-two": "screen-two",
			"host-menu-one":   "menu-one",
		},
	}
}

func TestWorkflowDescriptionReuseRefreshesLegacyRendererAndKeepsFinalEdits(t *testing.T) {
	for _, renderer := range []string{
		"",
		"description-renderer-v1",
		"description-renderer-v2",
		"description-renderer-v4",
		"description-renderer-v5",
		"description-renderer-v6-bhd-primary-bdinfo",
		"description-renderer-v7-comparison-urls",
		"description-renderer-v8-bhd-primary-bdinfo",
		"description-renderer-v9-comparison-previews",
		"description-renderer-v10-comparison-previews",
		"description-renderer-v11-comparison-previews",
		"description-renderer-v18-split-analysis",
		"section layout change",
		"legacy compatibility",
		"logo language change",
		"legacy logo language change",
	} {
		for _, mode := range []string{"generated", "mixed", "final"} {
			t.Run(renderer+"/"+mode, func(t *testing.T) {
				f := newWorkflowDescriptionReuseFixture(t)
				names := []api.TrackerID{"AITHER", "STC"}
				layoutChange := renderer == "section layout change"
				if layoutChange {
					names[1] = "BLU"
					f.builder.config.Description.CustomDescriptionHeader = "Configured header"
				}
				if renderer == "logo language change" || renderer == "legacy logo language change" {
					f.builder.config.Description.LogoLanguage = "en"
					f.resolver.subject.ProviderMetadata.TMDB = &api.TMDBMetadata{
						Logo:                   "https://images.example.invalid/fallback.png",
						LogoLanguagePreference: "en",
						LogoLookupAttempted:    true,
					}
				}
				for i, name := range names {
					f.projections.Projections[i].TrackerID = name
					f.projections.Projections[i].DescriptionGroup = "unit3d"
					f.snapshot.Descriptions[i].TrackerIDs = []api.TrackerID{name}
					f.snapshot.Descriptions[i].GroupKey = "unit3d|" + strings.ToLower(string(name))
					f.snapshot.TrackerResults[i].TrackerID = name
				}
				f.instructions.Overrides = nil
				if mode != "generated" {
					f.snapshot.Descriptions[0].Source = "Final AITHER text"
					f.snapshot.Descriptions[0].Rendered = "<p>Final AITHER text</p>"
					f.instructions.Overrides = append(f.instructions.Overrides, api.DescriptionOverrideInput{
						GroupKey:   "unit3d|aither",
						TrackerIDs: []api.TrackerID{"AITHER"},
						Source:     "Final AITHER text",
						Final:      true,
					})
				}
				if mode == "final" {
					f.snapshot.Descriptions[1].Source = "Final " + string(names[1]) + " text"
					f.snapshot.Descriptions[1].Rendered = "<p>" + f.snapshot.Descriptions[1].Source + "</p>"
					f.instructions.Overrides = append(f.instructions.Overrides, api.DescriptionOverrideInput{
						GroupKey:   "unit3d|" + strings.ToLower(string(names[1])),
						TrackerIDs: names[1:],
						Source:     f.snapshot.Descriptions[1].Source,
						Final:      true,
					})
				}
				if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
					t.Fatal(err)
				}
				// Older output must rebuild without discarding final edits.
				previousLogo := f.resolver.subject.ProviderMetadata.TMDB
				switch renderer {
				case "section layout change":
					f.builder.config.Description.CustomDescriptionHeader = "Revised introduction"
					f.builder.config.Description.TrackerSectionOrders = map[string]config.DescriptionSectionOrder{
						"BLU": {"custom_header", "template"},
					}
				case "legacy compatibility", "legacy logo language change":
					if renderer == "legacy compatibility" {
						f.builder.config.Description.CustomSignature = "Previous signature"
					}
					_, _, legacy, available, err := f.builder.reusableDescriptionInputs(
						t.Context(), f.oldRelease, f.projections, f.oldMedia, f.oldPrivate, f.instructions,
					)
					if err != nil || !available || len(legacy) == 0 {
						t.Fatalf("legacy compatibility unavailable: %v", err)
					}
					f.repository.value.CompatibilityFingerprint = legacy[len(legacy)-1]
					f.repository.value.RendererVersion = "description-renderer-v13-disc-report-sections"
					f.builder.legacyDefaults = new(f.builder.config.Description)
					if renderer == "legacy compatibility" {
						f.builder.config.Description.CustomSignature = "New signature"
					} else {
						f.builder.config.Description.LogoLanguage = "pt"
					}
				case "logo language change":
					f.builder.config.Description.LogoLanguage = "pt"
				default:
					f.repository.value.RendererVersion = renderer
				}
				f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
				if previousLogo != nil {
					retained := *previousLogo
					retained.LogoLanguagePreference = "pt"
					f.resolver.subject.ProviderMetadata.TMDB = &retained
				}
				f.resolver.useInputGroups = true
				f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())
				current := f.instructions
				current.Overrides = nil
				got, restored, err := f.builder.RestoreCompatibleDescriptions(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current)
				if err != nil || got.Status != api.StageStatusCompleted || !reflect.DeepEqual(restored.Overrides, f.instructions.Overrides) {
					t.Fatalf("refresh=%+v instructions=%+v err=%v", got, restored, err)
				}
				for _, output := range got.Descriptions {
					for _, tracker := range output.TrackerIDs {
						final := mode == "final" || mode == "mixed" && tracker == "AITHER"
						if final && output.Source != "Final "+string(tracker)+" text" {
							t.Fatalf("final edit changed: %+v", output)
						}
						if !final && (!strings.Contains(output.Source, "Template v1") || strings.Contains(output.Source, "saved beta source") || strings.Contains(output.Source, "saved alpha source")) {
							t.Fatalf("generated text not refreshed: %+v", output)
						}
						if layoutChange && !final && tracker == "BLU" && !strings.HasPrefix(output.Source, "Revised introduction") {
							t.Fatalf("generated text did not adopt the new layout: %+v", output)
						}
						if layoutChange && !final && tracker == "AITHER" && !strings.HasPrefix(output.Source, "Template v1") {
							t.Fatalf("generated sibling text changed order: %+v", output)
						}
					}
				}
				record, err := f.builder.PrepareReusableDescriptions(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, restored, got)
				if err != nil || record == nil || record.Description.RendererVersion == "" {
					t.Fatalf("refreshed record=%+v err=%v", record, err)
				}
			})
		}
	}
}

func TestWorkflowDescriptionFingerprintsInvalidateLegacyRenderer(t *testing.T) {
	f := newWorkflowDescriptionReuseFixture(t)
	_, current, err := f.builder.Fingerprints(t.Context(), f.oldRelease, f.projections, f.oldMedia, f.oldPrivate, f.instructions)
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := api.CanonicalWorkflowFingerprint(struct {
		Template string
		Version  string
	}{f.resolver.subject.DescriptionTemplate, strings.TrimSpace(f.instructions.TemplateVersion)})
	if err != nil {
		t.Fatal(err)
	}
	if current == legacy {
		t.Fatal("active snapshot from old renderer remains compatible")
	}
}

func TestWorkflowDescriptionReusePreservesEditsWhenUnknownImageDigestIsRecorded(t *testing.T) {
	for _, mode := range []string{"local", "hosted", "both"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newWorkflowDescriptionReuseFixture(t)
			fixture.instructions.Overrides[0].Final = true
			if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
				t.Fatal(err)
			}
			// Reusable-media persistence records identity without inventing processing.
			for index := range fixture.currentPrivate.Screenshots {
				image := &fixture.currentPrivate.Screenshots[index]
				digest, err := workflowMediaContentSHA256(t.Context(), image.Path)
				if err != nil {
					t.Fatal(err)
				}
				if mode != "hosted" {
					image.ContentSHA256 = digest
				}
				if image.Tonemapping != "" {
					t.Fatal("legacy fixture must remain unknown")
				}
			}
			if mode != "hosted" {
				for index := range fixture.currentPrivate.DVDMenus {
					menu := &fixture.currentPrivate.DVDMenus[index]
					digest, err := workflowMediaContentSHA256(t.Context(), menu.Path)
					if err != nil {
						t.Fatal(err)
					}
					menu.ContentSHA256 = digest
				}
			}
			if mode != "local" {
				for id, link := range fixture.currentPrivate.HostedImages {
					digest, err := workflowMediaContentSHA256(t.Context(), link.ImagePath)
					if err != nil {
						t.Fatal(err)
					}
					link.ContentSHA256 = digest
					fixture.currentPrivate.HostedImages[id] = link
				}
			}
			fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
			current := fixture.instructions
			current.Overrides = nil
			restored, instructions, err := fixture.builder.RestoreCompatibleDescriptions(t.Context(), fixture.currentRelease,
				fixture.projections, fixture.currentMedia, fixture.currentPrivate, current)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(restored.Descriptions, fixture.snapshot.Descriptions) ||
				!reflect.DeepEqual(instructions.Overrides, fixture.instructions.Overrides) || fixture.service.builds != 0 {
				t.Fatalf("unchanged image bytes lost saved edits: descriptions=%+v overrides=%+v builds=%d", restored.Descriptions, instructions.Overrides, fixture.service.builds)
			}
		})
	}
}

func TestUnknownHostedProvenanceKeepsLegacyFingerprintShape(t *testing.T) {
	link := api.UploadedImageLink{
		ImagePath:    "image.png",
		Host:         "images.example",
		UsageScope:   "global",
		AccountScope: "account-one",
		RawURL:       "https://images.example/image.png",
	}
	normalized, err := normalizeReusableDescriptionHostedImages([]api.UploadedImageLink{link}, map[string]string{"image.png": "digest"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	// Exact normalized JSON produced before screenshot provenance was introduced.
	const legacy = `[{"ImageSHA256":"digest","Host":"images.example","UsageScope":"global","AccountScope":"account-one","ImgURL":"","RawURL":"https://images.example/image.png","WebURL":"","SizeBytes":0}]`
	if string(payload) != legacy {
		t.Fatalf("unknown evidence changed legacy compatibility: %s", payload)
	}
	link.Tonemapping = api.ScreenshotNotTonemapped
	normalized, err = normalizeReusableDescriptionHostedImages([]api.UploadedImageLink{link}, map[string]string{"image.png": "digest"})
	if err != nil {
		t.Fatal(err)
	}
	known, err := json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	if string(known) == legacy {
		t.Fatal("known processing status must change compatibility")
	}
}

func TestWorkflowDescriptionReusePreservesEditsAfterFormatReinspection(t *testing.T) {
	fixture := newWorkflowDescriptionReuseFixture(t)
	fixture.instructions.Overrides[0].Final = true
	fixture.instructions.Overrides[0].Source = "[b]Saved edit[/b]\n<blockquote>Keep this text.</blockquote>"
	fixture.snapshot.Descriptions[1].Source = fixture.instructions.Overrides[0].Source
	fixture.snapshot.Descriptions[1].Rendered = "<b>Saved edit</b><br /><blockquote>Keep this text.</blockquote>"
	payload := reusableFormatEvidenceBytes(t, "png")
	for _, private := range []workflowMediaPrivateArtifacts{fixture.oldPrivate, fixture.currentPrivate} {
		for _, image := range private.Screenshots {
			if err := os.WriteFile(image.Path, payload, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for _, menu := range private.DVDMenus {
			if err := os.WriteFile(menu.Path, payload, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
		t.Fatal(err)
	}
	fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
	before, _, err := fixture.builder.Fingerprints(
		t.Context(), fixture.currentRelease, fixture.projections, fixture.currentMedia, fixture.currentPrivate, fixture.instructions,
	)
	if err != nil {
		t.Fatal(err)
	}
	// Reopening verifies the same saved bytes; learning their format must not discard edits.
	for index := range fixture.currentPrivate.Screenshots {
		image := &fixture.currentPrivate.Screenshots[index]
		image.Format = reusableMediaImageFormat(image.Path)
		if image.Format != "png" {
			t.Fatalf("reinspection did not verify PNG: %q", image.Format)
		}
	}
	for index := range fixture.currentPrivate.DVDMenus {
		menu := &fixture.currentPrivate.DVDMenus[index]
		menu.Format = reusableMediaImageFormat(menu.Path)
		if menu.Format != "png" {
			t.Fatalf("menu reinspection did not verify PNG: %q", menu.Format)
		}
	}
	after, _, err := fixture.builder.Fingerprints(
		t.Context(), fixture.currentRelease, fixture.projections, fixture.currentMedia, fixture.currentPrivate, fixture.instructions,
	)
	if err != nil || before == after {
		t.Fatalf("current operation fingerprint ignored verified format: err=%v", err)
	}
	current := fixture.instructions
	current.Overrides = nil
	restored, instructions, err := fixture.builder.RestoreCompatibleDescriptions(t.Context(), fixture.currentRelease,
		fixture.projections, fixture.currentMedia, fixture.currentPrivate, current)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Descriptions, fixture.snapshot.Descriptions) ||
		!reflect.DeepEqual(instructions.Overrides, fixture.instructions.Overrides) || fixture.service.builds != 0 {
		t.Fatalf("format reinspection lost saved edits: descriptions=%+v overrides=%+v builds=%d", restored.Descriptions, instructions.Overrides, fixture.service.builds)
	}
}

func TestWorkflowDescriptionReuseMigratesExactLegacyFormatFingerprint(t *testing.T) {
	for _, change := range []string{"unchanged", "mixed", "truncated", "bytes", "config", "conflicting labels"} {
		t.Run(change, func(t *testing.T) {
			fixture := newWorkflowDescriptionReuseFixture(t)
			fixture.instructions.Overrides[0].Final = true
			format := "png"
			if change == "truncated" {
				format = "truncated"
			}
			payload := reusableFormatEvidenceBytes(t, format)
			for _, private := range []workflowMediaPrivateArtifacts{fixture.oldPrivate, fixture.currentPrivate} {
				for index := range private.Screenshots {
					image := &private.Screenshots[index]
					if err := os.WriteFile(image.Path, payload, 0o600); err != nil {
						t.Fatal(err)
					}
					image.Format = "png"
					if change == "mixed" && index == 1 {
						image.Format = ""
					}
				}
				for index := range private.DVDMenus {
					menu := &private.DVDMenus[index]
					if err := os.WriteFile(menu.Path, payload, 0o600); err != nil {
						t.Fatal(err)
					}
					menu.Format = "png"
				}
			}
			if err := fixture.recordReusableDescriptions(t, fixture.oldRelease, fixture.oldMedia, fixture.oldPrivate, fixture.snapshot); err != nil {
				t.Fatal(err)
			}
			_, currentFingerprint, legacyFingerprints, available, err := fixture.builder.reusableDescriptionInputs(
				t.Context(), fixture.oldRelease, fixture.projections, fixture.oldMedia, fixture.oldPrivate, fixture.instructions,
			)
			if err != nil || !available || len(legacyFingerprints) < 2 || slices.Contains(legacyFingerprints, currentFingerprint) ||
				fixture.repository.value.CompatibilityFingerprint != currentFingerprint {
				t.Fatalf("new record did not use format-independent compatibility: available=%v err=%v", available, err)
			}
			// Simulate a persisted pre-normalization record, retaining every other dependency.
			fixture.repository.value.CompatibilityFingerprint = legacyFingerprints[0]
			fixture.resolver.subject = reusableDescriptionSubjectForFixture(fixture.currentRelease, 2)
			switch change {
			case "truncated", "mixed", "conflicting labels":
				for index := range fixture.currentPrivate.Screenshots {
					image := &fixture.currentPrivate.Screenshots[index]
					recordLegacyImageFormat(&fixture.currentPrivate, image.Path, image.Format)
					if change == "conflicting labels" {
						recordLegacyImageFormat(&fixture.currentPrivate, image.Path, "contradictory")
					}
					image.Format = reusableMediaImageFormat(image.Path)
					if change == "truncated" && image.Format != "" {
						t.Fatal("truncated PNG did not separate current integrity from legacy header evidence")
					}
				}
				for index := range fixture.currentPrivate.DVDMenus {
					menu := &fixture.currentPrivate.DVDMenus[index]
					recordLegacyImageFormat(&fixture.currentPrivate, menu.Path, menu.Format)
					menu.Format = reusableMediaImageFormat(menu.Path)
					if change == "truncated" && menu.Format != "" {
						t.Fatal("truncated menu PNG did not separate current integrity from legacy header evidence")
					}
				}
			case "bytes":
				if err := os.WriteFile(fixture.currentScreen, []byte("changed screenshot"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "config":
				fixture.builder.config.Description.CustomSignature = "Changed signature"
			}
			current := fixture.instructions
			current.Overrides = nil
			restored, instructions, err := fixture.builder.RestoreCompatibleDescriptions(t.Context(), fixture.currentRelease,
				fixture.projections, fixture.currentMedia, fixture.currentPrivate, current)
			if err != nil {
				t.Fatal(err)
			}
			if change == "bytes" || change == "config" || change == "conflicting labels" {
				if restored.Status != "" || len(instructions.Overrides) != 0 {
					t.Fatal("legacy compatibility ignored a changed dependency")
				}
				return
			}
			if !reflect.DeepEqual(restored.Descriptions, fixture.snapshot.Descriptions) ||
				!reflect.DeepEqual(instructions.Overrides, fixture.instructions.Overrides) || fixture.service.builds != 0 {
				t.Fatal("exact legacy format fingerprint lost saved edits")
			}
			record, err := fixture.builder.PrepareReusableDescriptions(t.Context(), fixture.currentRelease,
				fixture.projections, fixture.currentMedia, fixture.currentPrivate, instructions, restored)
			if err != nil || record == nil || record.Description.CompatibilityFingerprint != currentFingerprint {
				t.Fatalf("legacy record was not migrated to byte-bound compatibility: err=%v", err)
			}
		})
	}
}

func TestWorkflowDescriptionReuseRefreshesPTPScreenshotSpacingAndKeepsEdits(t *testing.T) {
	for _, mode := range []string{"generated", "manual draft", "reviewed final"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkflowDescriptionReuseFixture(t)
			for i, tracker := range []api.TrackerID{"PTP", "AITHER"} {
				group := strings.ToLower(string(tracker))
				f.projections.Projections[i].TrackerID = tracker
				f.projections.Projections[i].DescriptionGroup = group
				f.snapshot.Descriptions[i].TrackerIDs = []api.TrackerID{tracker}
				f.snapshot.Descriptions[i].GroupKey = group
				f.snapshot.TrackerResults[i].TrackerID = tracker
			}
			f.instructions.Overrides = []api.DescriptionOverrideInput{{
				GroupKey:   "aither",
				TrackerIDs: []api.TrackerID{"AITHER"},
				Source:     "Final AITHER text",
				Final:      true,
			}}
			const edit = "Manual PTP paragraph.\n\n\nSecond manual paragraph."
			if mode != "generated" {
				f.instructions.Overrides = append(f.instructions.Overrides, api.DescriptionOverrideInput{
					GroupKey:   "ptp",
					TrackerIDs: []api.TrackerID{"PTP"},
					Source:     edit,
					Final:      mode == "reviewed final",
				})
			}
			report := filepath.Join(t.TempDir(), "mediainfo.txt")
			if err := os.WriteFile(report, []byte("Synthetic MediaInfo"), 0o600); err != nil {
				t.Fatal(err)
			}
			f.resolver.subject.MediaInfoTextPath = report
			f.builder.config.Trackers.Trackers = map[string]config.TrackerConfig{"PTP": {}}
			if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
				t.Fatal(err)
			}
			f.builder.config.Trackers.Trackers["PTP"] = config.TrackerConfig{ScreenshotBlankLine: new(false)}
			f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
			f.resolver.subject.MediaInfoTextPath = report
			f.resolver.useInputGroups = true
			f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())
			current := f.instructions
			current.Overrides = nil
			got, restored, err := f.builder.RestoreCompatibleDescriptions(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current)
			if err != nil || got.Status != api.StageStatusCompleted || !reflect.DeepEqual(restored.Overrides, f.instructions.Overrides) {
				t.Fatalf("spacing change did not rebuild with saved overrides: result=%+v overrides=%+v error=%v", got, restored.Overrides, err)
			}
			sources := map[api.TrackerID]string{}
			for _, output := range got.Descriptions {
				for _, tracker := range output.TrackerIDs {
					sources[tracker] = output.Source
				}
			}
			if sources["AITHER"] != "Final AITHER text" {
				t.Fatalf("other tracker final changed: %q", sources["AITHER"])
			}
			source := sources["PTP"]
			if mode == "reviewed final" {
				if source != edit {
					t.Fatalf("reviewed PTP text changed: %q", source)
				}
			} else if !strings.Contains(source, "[mediainfo]Synthetic MediaInfo[/mediainfo]") || strings.Contains(source, "saved beta source") {
				t.Fatalf("generated PTP description not rebuilt: %q", source)
			}
			if mode == "manual draft" && !strings.Contains(source, edit) {
				t.Fatalf("manual PTP text lost during recomposition: %q", source)
			}
		})
	}
}

func TestWorkflowDescriptionReuseMigratesDPGroupAndResetsCleanly(t *testing.T) {
	t.Parallel()

	t.Run("editor override", func(t *testing.T) {
		testWorkflowDescriptionReuseDPGroupMigration(t, "default", "default", []api.TrackerID{"AITHER", "DP"}, true)
	})
	t.Run("group-wide API notes on hosted descriptions", func(t *testing.T) {
		testWorkflowDescriptionReuseDPGroupMigration(t, "unit3d|pixhost|global", "unit3d", nil, false)
	})
	t.Run("overlapping group-wide note and DP final edit", func(t *testing.T) {
		f := newWorkflowDescriptionReuseFixture(t)
		f.projections.Projections = []api.TrackerReleaseProjection{
			{
				TrackerID:        "AITHER",
				DisplayName:      "Aither",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "aither-v1",
			},
			{
				TrackerID:        "DP",
				DisplayName:      "DP",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "dp-v1",
			},
		}
		const (
			groupNote = "Shared unit3d note"
			dpFinal   = "Saved DP final [img=800]https://img.example/dp.png[/img]"
			wantDP    = "Saved DP final [img=350]https://img.example/dp.png[/img]"
		)
		f.snapshot.Descriptions = []api.RenderedDescription{
			{
				GroupKey:           "unit3d|pixhost|global",
				TrackerIDs:         []api.TrackerID{"AITHER"},
				Source:             groupNote,
				Rendered:           "<p>" + groupNote + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-unit3d-aither"),
			},
			{
				GroupKey:           "unit3d|dp|tracker:DP",
				TrackerIDs:         []api.TrackerID{"DP"},
				Source:             dpFinal,
				Rendered:           "<p>" + dpFinal + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-unit3d-dp"),
			},
		}
		f.snapshot.TrackerResults = []api.DescriptionTrackerResult{
			{TrackerID: "AITHER", Status: api.StageStatusCompleted},
			{TrackerID: "DP", Status: api.StageStatusCompleted},
		}
		f.instructions.Overrides = []api.DescriptionOverrideInput{
			{
				GroupKey: "unit3d",
				Source:   groupNote,
				Final:    false,
			},
			{
				GroupKey:   "unit3d|dp|tracker:DP",
				TrackerIDs: []api.TrackerID{"DP"},
				Source:     dpFinal,
				Final:      true,
			},
		}
		if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
			t.Fatal(err)
		}
		f.repository.value.RendererVersion = "description-renderer-v19-paragraph-spacing"

		f.projections.Projections[1].DescriptionGroup = "dp"
		f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
		f.resolver.useInputGroups = true
		f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())

		current := f.instructions
		current.Overrides = nil
		got, restored, err := f.builder.RestoreCompatibleDescriptions(
			t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
		)
		if err != nil || got.Status != api.StageStatusCompleted || len(got.Descriptions) != 2 {
			t.Fatalf("overlapping DP restore = %+v, err=%v", got, err)
		}
		if err := restored.Validate(); err != nil {
			t.Fatalf("restored instructions invalid: %v (overrides=%+v)", err, restored.Overrides)
		}
		if len(restored.Overrides) != 2 {
			t.Fatalf("restored overrides = %+v, want 2 disjoint group overrides", restored.Overrides)
		}
		byTracker := make(map[api.TrackerID]api.RenderedDescription, 2)
		for _, desc := range got.Descriptions {
			for _, trackerID := range desc.TrackerIDs {
				byTracker[trackerID] = desc
			}
		}
		if gotAither := byTracker["AITHER"].Source; !strings.Contains(gotAither, groupNote) || strings.Contains(gotAither, "Saved DP final") {
			t.Fatalf("AITHER description = %q, want group note only", gotAither)
		}
		if dp := byTracker["DP"]; dp.Source != wantDP || !strings.HasPrefix(strings.ToLower(dp.GroupKey), "dp") {
			t.Fatalf("DP description = %+v, want exact final %q in dp group", dp, wantDP)
		}
	})
	t.Run("descfile default note on DP-only release", func(t *testing.T) {
		f := newWorkflowDescriptionReuseFixture(t)
		f.projections.Projections = []api.TrackerReleaseProjection{{
			TrackerID:        "DP",
			DisplayName:      "DP",
			DescriptionGroup: "",
			Artifacts:        api.TrackerArtifactRequirements{Description: true},
			NamingPolicyID:   "dp-v1",
		}}
		const (
			note   = "CLI descfile note [img=800]https://img.example/note.png[/img]"
			wantDP = "CLI descfile note [img=350]https://img.example/note.png[/img]"
		)
		f.snapshot.Descriptions = []api.RenderedDescription{{
			GroupKey:           "unit3d|pixhost|global",
			TrackerIDs:         []api.TrackerID{"DP"},
			Source:             note,
			Rendered:           "<p>" + note + "</p>",
			ContentFingerprint: workflowTestFingerprint(t, "legacy-unit3d-dp-only"),
		}}
		f.snapshot.TrackerResults = []api.DescriptionTrackerResult{{TrackerID: "DP", Status: api.StageStatusCompleted}}
		f.instructions.Overrides = []api.DescriptionOverrideInput{{
			GroupKey: "default",
			Source:   note,
			Final:    false,
		}}
		if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
			t.Fatal(err)
		}
		f.repository.value.RendererVersion = "description-renderer-v19-paragraph-spacing"

		f.projections.Projections[0].DescriptionGroup = "dp"
		f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
		f.resolver.useInputGroups = true
		f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())

		current := f.instructions
		current.Overrides = nil
		got, restored, err := f.builder.RestoreCompatibleDescriptions(
			t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
		)
		if err != nil || got.Status != api.StageStatusCompleted || len(got.Descriptions) != 1 {
			t.Fatalf("DP-only descfile restore = %+v, err=%v", got, err)
		}
		if err := restored.Validate(); err != nil {
			t.Fatalf("restored instructions invalid: %v (overrides=%+v)", err, restored.Overrides)
		}
		dp := got.Descriptions[0]
		if !strings.HasPrefix(strings.ToLower(dp.GroupKey), "dp") || !strings.Contains(dp.Source, wantDP) {
			t.Fatalf("migrated DP-only description = %+v, want %q in dp group", dp, wantDP)
		}
		f.resolver.subject.DescriptionTemplate = "Template v2"
		rebuilt, err := f.builder.Build(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, restored, time.Time{})
		if err != nil || rebuilt.Status != api.StageStatusCompleted || len(rebuilt.Descriptions) != 1 {
			t.Fatalf("rebuild after DP-only descfile restore = %+v, err=%v", rebuilt, err)
		}
		if !strings.Contains(rebuilt.Descriptions[0].Source, wantDP) || !strings.Contains(rebuilt.Descriptions[0].Source, "Template v2") {
			t.Fatalf("rebuilt DP-only description = %q, want note and updated template", rebuilt.Descriptions[0].Source)
		}
	})
	t.Run("merged sibling final edits survive subsequent rebuild", func(t *testing.T) {
		f := newWorkflowDescriptionReuseFixture(t)
		f.projections.Projections = []api.TrackerReleaseProjection{
			{
				TrackerID:        "AITHER",
				DisplayName:      "Aither",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "aither-v1",
			},
			{
				TrackerID:        "BLU",
				DisplayName:      "BLU",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "blu-v1",
			},
			{
				TrackerID:        "DP",
				DisplayName:      "DP",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "dp-v1",
			},
		}
		const (
			sharedFinal = "Shared sibling final edit"
			dpFinal     = "DP final [img=800]https://img.example/dp.png[/img]"
			wantDP      = "DP final [img=350]https://img.example/dp.png[/img]"
		)
		f.snapshot.Descriptions = []api.RenderedDescription{
			{
				GroupKey:           "unit3d|aither|tracker:AITHER",
				TrackerIDs:         []api.TrackerID{"AITHER"},
				Source:             sharedFinal,
				Rendered:           "<p>" + sharedFinal + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-aither-final"),
			},
			{
				GroupKey:           "unit3d|blu|tracker:BLU",
				TrackerIDs:         []api.TrackerID{"BLU"},
				Source:             sharedFinal,
				Rendered:           "<p>" + sharedFinal + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-blu-final"),
			},
			{
				GroupKey:           "unit3d|dp|tracker:DP",
				TrackerIDs:         []api.TrackerID{"DP"},
				Source:             dpFinal,
				Rendered:           "<p>" + dpFinal + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-dp-final"),
			},
		}
		f.snapshot.TrackerResults = []api.DescriptionTrackerResult{
			{TrackerID: "AITHER", Status: api.StageStatusCompleted},
			{TrackerID: "BLU", Status: api.StageStatusCompleted},
			{TrackerID: "DP", Status: api.StageStatusCompleted},
		}
		f.instructions.Overrides = []api.DescriptionOverrideInput{
			{
				GroupKey:   "unit3d|aither|tracker:AITHER",
				TrackerIDs: []api.TrackerID{"AITHER"},
				Source:     sharedFinal,
				Final:      true,
			},
			{
				GroupKey:   "unit3d|blu|tracker:BLU",
				TrackerIDs: []api.TrackerID{"BLU"},
				Source:     sharedFinal,
				Final:      true,
			},
			{
				GroupKey:   "unit3d|dp|tracker:DP",
				TrackerIDs: []api.TrackerID{"DP"},
				Source:     dpFinal,
				Final:      true,
			},
		}
		if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
			t.Fatal(err)
		}
		f.repository.value.RendererVersion = "description-renderer-v19-paragraph-spacing"

		f.projections.Projections[2].DescriptionGroup = "dp"
		f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
		f.resolver.useInputGroups = true
		f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())

		current := f.instructions
		current.Overrides = nil
		got, restored, err := f.builder.RestoreCompatibleDescriptions(
			t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
		)
		if err != nil || got.Status != api.StageStatusCompleted || len(got.Descriptions) != 2 {
			t.Fatalf("merged sibling restore = %+v, err=%v", got, err)
		}
		if err := restored.Validate(); err != nil {
			t.Fatalf("restored instructions invalid: %v (overrides=%+v)", err, restored.Overrides)
		}
		if len(restored.Overrides) != 2 {
			t.Fatalf("restored overrides = %+v, want 2 merged group overrides", restored.Overrides)
		}

		f.resolver.subject.DescriptionTemplate = "Template v2"
		rebuilt, err := f.builder.Build(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, restored, time.Time{})
		if err != nil || rebuilt.Status != api.StageStatusCompleted {
			t.Fatalf("subsequent rebuild = %+v, err=%v", rebuilt, err)
		}
		byTracker := make(map[api.TrackerID]api.RenderedDescription, 3)
		for _, desc := range rebuilt.Descriptions {
			for _, trackerID := range desc.TrackerIDs {
				byTracker[trackerID] = desc
			}
		}
		for _, id := range []api.TrackerID{"AITHER", "BLU"} {
			if byTracker[id].Source != sharedFinal {
				t.Fatalf("%s lost saved final edit on rebuild: %q", id, byTracker[id].Source)
			}
		}
		if byTracker["DP"].Source != wantDP {
			t.Fatalf("DP description on rebuild = %q, want %q", byTracker["DP"].Source, wantDP)
		}
	})
	t.Run("merged siblings with distinct override semantics preserve each on rebuild", func(t *testing.T) {
		f := newWorkflowDescriptionReuseFixture(t)
		f.projections.Projections = []api.TrackerReleaseProjection{
			{
				TrackerID:        "AITHER",
				DisplayName:      "Aither",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "aither-v1",
			},
			{
				TrackerID:        "BLU",
				DisplayName:      "BLU",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "blu-v1",
			},
			{
				TrackerID:        "DP",
				DisplayName:      "DP",
				DescriptionGroup: "",
				Artifacts:        api.TrackerArtifactRequirements{Description: true},
				NamingPolicyID:   "dp-v1",
			},
		}
		f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
		f.resolver.useInputGroups = true
		f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())

		const note = "Composed sibling note"
		probeInstructions := f.instructions
		probeInstructions.Overrides = []api.DescriptionOverrideInput{{
			GroupKey:   "unit3d|aither|tracker:AITHER",
			TrackerIDs: []api.TrackerID{"AITHER"},
			Source:     note,
			Final:      false,
		}}
		probe, err := f.builder.Build(t.Context(), f.currentRelease, api.TrackerReleaseProjectionSet{
			Release:     f.projections.Release,
			ReleaseRef:  f.projections.ReleaseRef,
			Projections: f.projections.Projections[:1],
		}, f.currentMedia, f.currentPrivate, probeInstructions, time.Time{})
		if err != nil || len(probe.Descriptions) != 1 {
			t.Fatalf("probe composed description = %+v, err=%v", probe, err)
		}
		composedV1 := probe.Descriptions[0].Source

		f.snapshot.Descriptions = []api.RenderedDescription{
			{
				GroupKey:           "unit3d|aither|tracker:AITHER",
				TrackerIDs:         []api.TrackerID{"AITHER"},
				Source:             composedV1,
				Rendered:           "<p>" + composedV1 + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-aither-note"),
			},
			{
				GroupKey:           "unit3d|blu|tracker:BLU",
				TrackerIDs:         []api.TrackerID{"BLU"},
				Source:             composedV1,
				Rendered:           "<p>" + composedV1 + "</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-blu-final"),
			},
			{
				GroupKey:           "unit3d|dp|tracker:DP",
				TrackerIDs:         []api.TrackerID{"DP"},
				Source:             "DP final",
				Rendered:           "<p>DP final</p>",
				ContentFingerprint: workflowTestFingerprint(t, "legacy-dp-distinct"),
			},
		}
		f.snapshot.TrackerResults = []api.DescriptionTrackerResult{
			{TrackerID: "AITHER", Status: api.StageStatusCompleted},
			{TrackerID: "BLU", Status: api.StageStatusCompleted},
			{TrackerID: "DP", Status: api.StageStatusCompleted},
		}
		f.instructions.Overrides = []api.DescriptionOverrideInput{
			{
				GroupKey:   "unit3d|aither|tracker:AITHER",
				TrackerIDs: []api.TrackerID{"AITHER"},
				Source:     note,
				Final:      false,
			},
			{
				GroupKey:   "unit3d|blu|tracker:BLU",
				TrackerIDs: []api.TrackerID{"BLU"},
				Source:     composedV1,
				Final:      true,
			},
			{
				GroupKey:   "unit3d|dp|tracker:DP",
				TrackerIDs: []api.TrackerID{"DP"},
				Source:     "DP final",
				Final:      true,
			},
		}
		if err := f.recordReusableDescriptions(t, f.oldRelease, f.oldMedia, f.oldPrivate, f.snapshot); err != nil {
			t.Fatal(err)
		}
		f.repository.value.RendererVersion = "description-renderer-v19-paragraph-spacing"

		f.projections.Projections[2].DescriptionGroup = "dp"
		current := f.instructions
		current.Overrides = nil
		got, restored, err := f.builder.RestoreCompatibleDescriptions(
			t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
		)
		if err != nil || got.Status != api.StageStatusCompleted || len(got.Descriptions) != 2 {
			t.Fatalf("distinct-semantics merged restore = %+v, err=%v", got, err)
		}
		if err := restored.Validate(); err != nil {
			t.Fatalf("restored instructions invalid: %v (overrides=%+v)", err, restored.Overrides)
		}
		if len(restored.Overrides) != 3 {
			t.Fatalf("restored overrides = %+v, want 3 distinct overrides", restored.Overrides)
		}

		f.resolver.subject.DescriptionTemplate = "Template v2"
		rebuilt, err := f.builder.Build(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, restored, time.Time{})
		if err != nil || rebuilt.Status != api.StageStatusCompleted {
			t.Fatalf("rebuild after distinct-semantics restore = %+v, err=%v", rebuilt, err)
		}
		byTracker := make(map[api.TrackerID]api.RenderedDescription, 3)
		for _, desc := range rebuilt.Descriptions {
			for _, trackerID := range desc.TrackerIDs {
				byTracker[trackerID] = desc
			}
		}
		if gotAither := byTracker["AITHER"].Source; !strings.Contains(gotAither, note) || !strings.Contains(gotAither, "Template v2") {
			t.Fatalf("AITHER note did not recompose with Template v2: %q", gotAither)
		}
		if gotBLU := byTracker["BLU"].Source; gotBLU != composedV1 {
			t.Fatalf("BLU final edit changed on rebuild: got=%q want=%q", gotBLU, composedV1)
		}
	})
}

func testWorkflowDescriptionReuseDPGroupMigration(t *testing.T, savedGroup, overrideGroup string, overrideTrackers []api.TrackerID, final bool) {
	t.Helper()
	f := newWorkflowDescriptionReuseFixture(t)
	// Use stable fingerprint inputs while leaving media files in the test directory.
	const sourcePath = "Example.Release.2026.mkv"
	f.currentRelease.SourcePath = sourcePath
	f.builder.config.MainSettings.DBPath = ""
	// Simulate a saved release from before DP had its own description group.
	f.projections.Projections = []api.TrackerReleaseProjection{
		{
			TrackerID:        "AITHER",
			DisplayName:      "Aither",
			DescriptionGroup: "",
			Artifacts:        api.TrackerArtifactRequirements{Description: true},
			NamingPolicyID:   "aither-v1",
		},
		{
			TrackerID:        "DP",
			DisplayName:      "DP",
			DescriptionGroup: "",
			Artifacts:        api.TrackerArtifactRequirements{Description: true},
			NamingPolicyID:   "dp-v1",
		},
	}
	const savedEdit = "Saved shared edit [img=800]https://img.example/saved.png[/img]"
	f.snapshot.Descriptions = []api.RenderedDescription{{
		GroupKey:           savedGroup,
		TrackerIDs:         []api.TrackerID{"AITHER", "DP"},
		Source:             savedEdit,
		Rendered:           "<p>" + savedEdit + "</p>",
		ContentFingerprint: workflowTestFingerprint(t, "legacy-default-dp"),
	}}
	f.snapshot.TrackerResults = []api.DescriptionTrackerResult{
		{TrackerID: "AITHER", Status: api.StageStatusCompleted},
		{TrackerID: "DP", Status: api.StageStatusCompleted},
	}
	f.instructions.Overrides = []api.DescriptionOverrideInput{{
		GroupKey:   overrideGroup,
		TrackerIDs: overrideTrackers,
		Source:     savedEdit,
		Final:      final,
	}}
	f.repository.store(sourcePath, api.ReusableDescription{
		RendererVersion: "description-renderer-v19-paragraph-spacing",
		// Captured with the v5 writer at b2b6fa854^ using these synthetic inputs.
		CompatibilityFingerprint: "1e53026504fc320f5bc3c841c2426746c07015f4f58891efb8675868c44acc42",
		Descriptions:             f.snapshot.Descriptions,
		TrackerResults:           f.snapshot.TrackerResults,
		Overrides:                f.instructions.Overrides,
	})

	// Upgrade: DP now carries its dedicated "dp" description group.
	f.projections.Projections[1].DescriptionGroup = "dp"
	f.resolver.subject = reusableDescriptionSubjectForFixture(f.currentRelease, 2)
	f.resolver.useInputGroups = true
	f.builder.trackers = trackers.NewServiceWithRegistry(f.builder.config, api.NopLogger{}, nil, trackerimpl.MustNewRegistry())

	// A changed dependency must still reject the legacy DP fingerprint.
	f.resolver.subject.EffectiveMetadata.Title = "Changed Title"
	current := f.instructions
	current.Overrides = nil
	rejected, rejectedInstructions, err := f.builder.RestoreCompatibleDescriptions(
		t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
	)
	if err != nil || len(rejected.Descriptions) != 0 || len(rejectedInstructions.Overrides) != 0 {
		t.Fatalf("changed dependency restored legacy DP record: descriptions=%+v overrides=%+v err=%v",
			rejected.Descriptions, rejectedInstructions.Overrides, err)
	}

	// With unchanged dependencies, restore migrates both AITHER and DP edits.
	f.resolver.subject.EffectiveMetadata.Title = "Example Title"
	got, restored, err := f.builder.RestoreCompatibleDescriptions(
		t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, current,
	)
	if err != nil || got.Status != api.StageStatusCompleted || len(got.Descriptions) != 2 {
		t.Fatalf("legacy DP restore = %+v, err=%v", got, err)
	}
	byTracker := make(map[api.TrackerID]api.RenderedDescription, 2)
	for _, desc := range got.Descriptions {
		for _, trackerID := range desc.TrackerIDs {
			byTracker[trackerID] = desc
		}
	}
	siblingSource := byTracker["AITHER"].Source
	if !strings.Contains(siblingSource, savedEdit) || final && siblingSource != savedEdit {
		t.Fatalf("sibling edit lost on DP migration: %q", siblingSource)
	}
	const wantDPEdit = "Saved shared edit [img=350]https://img.example/saved.png[/img]"
	dp := byTracker["DP"]
	if !strings.Contains(dp.Source, wantDPEdit) || final && dp.Source != wantDPEdit ||
		!strings.HasPrefix(strings.ToLower(dp.GroupKey), "dp") {
		t.Fatalf("migrated DP description = %+v, want source %q in dp group", dp, wantDPEdit)
	}
	wantInput, wantTemplate, err := f.builder.Fingerprints(
		t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, restored,
	)
	if err != nil || got.InputFingerprint != wantInput || got.TemplateFingerprint != wantTemplate {
		t.Fatalf("migrated fingerprints mismatch: got=(%s,%s) want=(%s,%s) err=%v",
			got.InputFingerprint, got.TemplateFingerprint, wantInput, wantTemplate, err)
	}

	// Resetting the migrated DP group must clear only DP and keep AITHER's saved edit.
	afterReset := restored
	afterReset.Overrides = slices.DeleteFunc(slices.Clone(restored.Overrides), func(ov api.DescriptionOverrideInput) bool {
		return strings.EqualFold(strings.TrimSpace(ov.GroupKey), strings.TrimSpace(dp.GroupKey))
	})
	if len(afterReset.Overrides) != 1 || len(afterReset.Overrides[0].TrackerIDs) != 1 || afterReset.Overrides[0].TrackerIDs[0] != "AITHER" {
		t.Fatalf("resetting migrated DP group left unexpected overrides: %+v", afterReset.Overrides)
	}
	rebuilt, err := f.builder.Build(t.Context(), f.currentRelease, f.projections, f.currentMedia, f.currentPrivate, afterReset, time.Time{})
	if err != nil || rebuilt.Status != api.StageStatusCompleted {
		t.Fatalf("rebuild after DP reset = %+v, err=%v", rebuilt, err)
	}
	clear(byTracker)
	for _, desc := range rebuilt.Descriptions {
		for _, trackerID := range desc.TrackerIDs {
			byTracker[trackerID] = desc
		}
	}
	if sibling, ok := byTracker["AITHER"]; !ok || sibling.Source != siblingSource {
		t.Fatalf("DP reset altered sibling edit: %q", sibling.Source)
	}
	if dp, ok := byTracker["DP"]; !ok || !strings.Contains(dp.Source, "Template v1") || strings.Contains(dp.Source, "Saved shared edit") {
		t.Fatalf("DP reset did not regenerate default description: %q", dp.Source)
	}
}

func TestAlignRestoredOverridesKeepsEditForFailedTracker(t *testing.T) {
	t.Parallel()
	overrides := []api.DescriptionOverrideInput{{
		GroupKey:   "unit3d",
		TrackerIDs: []api.TrackerID{"AITHER", "DP"},
		Source:     "Saved shared note",
	}}
	rendered := []api.RenderedDescription{{GroupKey: "unit3d", TrackerIDs: []api.TrackerID{"AITHER"}}}
	retained := alignRestoredOverridesToSnapshot(overrides, rendered)
	if err := (api.DescriptionInstructions{Overrides: retained}).Validate(); err != nil {
		t.Fatal(err)
	}
	if len(retained) != 2 ||
		retained[0].GroupKey != rendered[0].GroupKey ||
		!slices.Equal(retained[0].TrackerIDs, []api.TrackerID{"AITHER"}) ||
		!slices.Equal(retained[1].TrackerIDs, []api.TrackerID{"DP"}) ||
		retained[0].Source != overrides[0].Source || retained[1].Source != overrides[0].Source {
		t.Fatalf("partial rebuild lost or reassigned saved notes: %+v", retained)
	}
}
