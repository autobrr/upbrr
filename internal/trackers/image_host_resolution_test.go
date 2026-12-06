// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package trackers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/mediafacts"
	dbsvc "github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestDescriptionSlotImageNameUsesURLIdentity(t *testing.T) {
	firstURL := "https://host-a.example/shot.png"
	secondURL := "https://host-b.example/shot.png"
	first := buildDescriptionSlotImageName(firstURL, 0)
	second := buildDescriptionSlotImageName(secondURL, 0)
	if first == second {
		t.Fatalf("different image URLs share cache file %q", first)
	}
	if screenshotSourceMatchKey(first) != screenshotURLMatchKey(firstURL) ||
		screenshotSourceMatchKey(second) != screenshotURLMatchKey(secondURL) {
		t.Fatalf("hashed cache files do not match their source URLs: first=%q second=%q", first, second)
	}
	if buildDescriptionSlotImageName(firstURL, 0) != first {
		t.Fatalf("same image URL did not reuse cache identity %q", first)
	}
}

func TestLocalScreenshotTrackerUsesSelectedCapturesWithoutHosting(t *testing.T) {
	t.Parallel()
	registry := imageHostPolicyTestRegistry(t)
	if err := registry.RegisterDescriptor(Descriptor{
		Name:          "LOCAL",
		Definition:    stubDefinition{name: "LOCAL"},
		WorkflowMedia: &WorkflowMediaRequirements{LocalScreenshotCount: 2},
	}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		ImageHosting: config.ImageHostingConfig{Host1: "imgbb"},
		Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{
			"LOCAL": {ImageHost: "imgbb"},
		}},
	}
	trackerNames := []string{"LOCAL", "AITHER"}
	for _, requestedHost := range []string{"", "imgbb"} {
		targets, err := NeededImageUploadTargetsWithRegistry(registry, cfg, trackerNames, requestedHost)
		if err != nil || len(targets) != 1 || !reflect.DeepEqual(targets[0].Trackers, []string{"AITHER"}) {
			t.Fatalf("host %q targets = %#v, error = %v", requestedHost, targets, err)
		}
	}
	targets, err := ExplicitImageUploadTargetsForMetadataExcludingWithRegistry(
		registry, cfg, []string{"LOCAL"}, "imgbb", nil, api.UploadSubject{},
	)
	if err != nil || len(targets) != 0 {
		t.Fatalf("explicit local-only targets = %#v, error = %v", targets, err)
	}
	targets, err = NeededImageUploadTargetsWithRegistry(registry, cfg, []string{"LOCAL", " "}, "imgbb")
	if err != nil || len(targets) != 0 {
		t.Fatalf("local-only targets with blank tracker = %#v, error = %v", targets, err)
	}
	targets, err = NeededImageUploadTargetsWithRegistry(registry, cfg, []string{" "}, "imgbb")
	if err != nil || len(targets) != 1 || targets[0].Host != "imgbb" {
		t.Fatalf("explicit host with empty tracker selection = %#v, error = %v", targets, err)
	}

	pathValue := filepath.Join(t.TempDir(), "capture.png")
	subject := api.UploadSubject{ExactMedia: &api.ExactMediaAssets{Screenshots: []api.ScreenshotImage{{
		Path:    pathValue,
		Purpose: api.ScreenshotPurposeFinal,
		RawURL:  "https://i.ibb.co/capture.png",
	}}}}
	resolution, err := ensureDescriptionImageHostWithRegistry(t.Context(), "LOCAL", subject, cfg, config.TrackerConfig{}, nil, nil, registry)
	if err != nil || resolution.blocking || len(resolution.screenshots) != 1 ||
		resolution.screenshots[0].Path != pathValue || resolution.screenshots[0].RawURL != "" {
		t.Fatalf("local screenshot resolution = %#v, error = %v", resolution, err)
	}
	if subject.ExactMedia.Screenshots[0].RawURL == "" {
		t.Fatal("local projection modified shared screenshot evidence")
	}
}

func TestExactMediaForTrackerHostKeepsCompatibleSavedScreenshots(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	for _, target := range []struct {
		name string
		host string
	}{
		{name: "ALPHA", host: "pixhost"},
		{name: "BETA", host: "imgbb"},
	} {
		if err := registry.RegisterDescriptor(Descriptor{
			Name:       target.name,
			Definition: stubDefinition{name: target.name},
			ImageHost:  &ImageHostPolicy{AllowedHosts: []string{target.host}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	exact := &api.ExactMediaAssets{}
	for index, host := range []string{"pixhost", "pixhost", "imgbb", "imgbb"} {
		pathValue := filepath.Join(root, fmt.Sprintf("image-%d.png", index))
		url := fmt.Sprintf("https://%s.example.invalid/image-%d.png", host, index)
		exact.Screenshots = append(exact.Screenshots, api.ScreenshotImage{Path: pathValue, Purpose: api.ScreenshotPurposeFinal})
		exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
			ImagePath:  pathValue,
			Host:       host,
			UsageScope: "global",
			RawURL:     url,
		})
	}
	for _, target := range []struct {
		name string
		host string
	}{
		{name: "ALPHA", host: "pixhost"},
		{name: "BETA", host: "imgbb"},
	} {
		filtered, err := exactMediaForTrackerHost(target.name, api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
		if err != nil {
			t.Fatal(err)
		}
		if len(filtered.Screenshots) != 2 || len(filtered.ScreenshotUploads) != 2 {
			t.Fatalf("%s exact media = %#v", target.name, filtered)
		}
		for _, link := range filtered.ScreenshotUploads {
			if link.Host != target.host {
				t.Fatalf("%s received incompatible upload %#v", target.name, link)
			}
		}
		preloaded, err := preloadDescriptionAssetData(t.Context(), api.UploadSubject{ExactMedia: filtered}, nil, registry)
		if err != nil || len(preloaded.screenshotSlots) != 2 {
			t.Fatalf("%s screenshot slots = %#v err=%v", target.name, preloaded, err)
		}
	}
}

func TestExactMediaForTrackerHostKeepsAllowedExistingHost(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		tracker string
		host    string
		allowed []string
	}{
		{
			tracker: "BHD",
			host:    "imgbb",
			allowed: []string{"imgbox", "imgbb", "pixhost", "bhd", "passtheimage"},
		},
		{
			tracker: "BHD",
			host:    "bhd",
			allowed: []string{"imgbox", "imgbb", "pixhost", "bhd", "passtheimage"},
		},
		{
			tracker: "DC",
			host:    "postimg",
			allowed: []string{"imgbox", "imgbb", "bhd", "imgur", "postimg", "sharex"},
		},
	} {
		t.Run(test.tracker+"-"+test.host, func(t *testing.T) {
			t.Parallel()
			registry := NewRegistry()
			if err := registry.RegisterDescriptor(Descriptor{
				Name:       test.tracker,
				Definition: stubDefinition{name: test.tracker},
				ImageHost:  &ImageHostPolicy{AllowedHosts: test.allowed},
			}); err != nil {
				t.Fatal(err)
			}
			allowed, err := ReusableImageHostAllowedWithRegistry(registry, config.Config{}, test.tracker, test.host, api.ImageHostOverrides{})
			if err != nil || !allowed {
				t.Fatalf("existing %s host accepted = %t err=%v", test.host, allowed, err)
			}
			pathValue := filepath.Join(t.TempDir(), "saved.png")
			exact := &api.ExactMediaAssets{
				Screenshots: []api.ScreenshotImage{{Path: pathValue, Purpose: api.ScreenshotPurposeFinal}},
				ScreenshotUploads: []api.UploadedImageLink{{
					ImagePath:  pathValue,
					Host:       test.host,
					UsageScope: "global",
					RawURL:     "https://images.example.invalid/saved.png",
				}},
			}
			filtered, err := exactMediaForTrackerHost(test.tracker, api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
			if err != nil || len(filtered.Screenshots) != 1 || len(filtered.ScreenshotUploads) != 1 {
				t.Fatalf("existing %s exact media = %#v err=%v", test.host, filtered, err)
			}
		})
	}
}

func TestExactMediaForTrackerHostPreservesPreferredHost(t *testing.T) {
	t.Parallel()

	registry := imageHostPolicyTestRegistry(t)
	pathValue := filepath.Join(t.TempDir(), "example.png")
	exact := &api.ExactMediaAssets{
		Screenshots: []api.ScreenshotImage{{Path: pathValue, Purpose: api.ScreenshotPurposeFinal}},
	}
	for _, host := range []string{"imgbb", "onlyimage"} {
		exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
			ImagePath:  pathValue,
			Host:       host,
			UsageScope: "global",
			RawURL:     "https://images.example.invalid/" + host + ".png",
		})
	}
	for _, test := range []struct {
		name               string
		configured         string
		preferred          string
		failed             []string
		want               string
		extraFallbackImage bool
	}{
		{
			name:       "tracker preference",
			configured: "onlyimage",
			want:       "onlyimage",
		},
		{
			name:      "resolved target preference",
			preferred: "onlyimage",
			want:      "onlyimage",
		},
		{
			name:               "configured host with accepted partial coverage",
			configured:         "onlyimage",
			extraFallbackImage: true,
			want:               "onlyimage",
		},
		{
			name:               "unconfigured reuse keeps greater coverage",
			extraFallbackImage: true,
			want:               "imgbb",
		},
		{
			name:       "failed preferred host",
			configured: "onlyimage",
			failed:     []string{"onlyimage"},
			want:       "imgbb",
		},
		{name: "unconfigured existing host", want: "imgbb"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assets := exact.Clone()
			if test.extraFallbackImage {
				extraPath := filepath.Join(t.TempDir(), "extra.png")
				assets.Screenshots = append(assets.Screenshots, api.ScreenshotImage{Path: extraPath, Purpose: api.ScreenshotPurposeFinal})
				assets.ScreenshotUploads[0], assets.ScreenshotUploads[1] = assets.ScreenshotUploads[1], assets.ScreenshotUploads[0]
				assets.ScreenshotUploads = append(assets.ScreenshotUploads, api.UploadedImageLink{
					ImagePath:  extraPath,
					Host:       "imgbb",
					UsageScope: "global",
					RawURL:     "https://images.example.invalid/extra.png",
				})
			}
			filtered, err := exactMediaForTrackerHost("OE", api.UploadSubject{
				ExactMedia:         assets,
				ImageHostOverrides: api.ImageHostOverrides{FailedHosts: test.failed},
			}, config.Config{}, config.TrackerConfig{ImageHost: test.configured}, registry, test.preferred)
			if err != nil {
				t.Fatal(err)
			}
			wantImages := 1
			if test.extraFallbackImage && test.want == "imgbb" {
				wantImages = 2
			}
			if len(filtered.Screenshots) != wantImages || len(filtered.ScreenshotUploads) != wantImages || filtered.ScreenshotUploads[0].Host != test.want {
				t.Fatalf("selected image host: got %#v, want %s", filtered, test.want)
			}
		})
	}
}

func TestExactMediaForOptionalTrackerExcludesAnotherTrackersOwnedHost(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	for _, descriptor := range []Descriptor{
		{Name: "ALPHA", Definition: stubDefinition{name: "ALPHA"}},
		{
			Name:       "LST",
			Definition: stubDefinition{name: "LST"},
			ImageHost:  &ImageHostPolicy{OwnedHosts: []string{"lostimg"}},
		},
	} {
		if err := registry.RegisterDescriptor(descriptor); err != nil {
			t.Fatal(err)
		}
	}
	root := t.TempDir()
	globalPath := filepath.Join(root, "global.png")
	ownedPath := filepath.Join(root, "owned.png")
	exact := &api.ExactMediaAssets{
		Screenshots: []api.ScreenshotImage{
			{Path: globalPath, Purpose: api.ScreenshotPurposeFinal},
			{Path: ownedPath, Purpose: api.ScreenshotPurposeFinal},
		},
		ScreenshotUploads: []api.UploadedImageLink{
			{
				ImagePath:  globalPath,
				Host:       "imgbb",
				UsageScope: "global",
				RawURL:     "https://i.ibb.co/global.png",
			},
			{
				ImagePath:  ownedPath,
				Host:       "lostimg",
				UsageScope: "tracker:LST",
				RawURL:     "https://lostimg.example.invalid/owned.png",
			},
		},
	}
	filtered, err := exactMediaForTrackerHost("ALPHA", api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Screenshots) != 1 || filtered.Screenshots[0].Path != globalPath ||
		len(filtered.ScreenshotUploads) != 1 || filtered.ScreenshotUploads[0].Host != "imgbb" {
		t.Fatalf("optional tracker received another tracker's owned image: %#v", filtered)
	}
}

func TestExactMediaForOptionalTrackerDropsSourceOnlyLegacyUpload(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	if err := registry.RegisterDescriptor(Descriptor{Name: "ALPHA", Definition: stubDefinition{name: "ALPHA"}}); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(t.TempDir(), "local.png")
	exact := &api.ExactMediaAssets{
		Screenshots: []api.ScreenshotImage{{Path: imagePath, Purpose: api.ScreenshotPurposeFinal}},
		ScreenshotUploads: []api.UploadedImageLink{{
			ImagePath: imagePath,
			Host:      "imgbb",
			RawURL:    "https://passthepopcorn.me/static/shot.jpg",
		}},
	}
	filtered, err := exactMediaForTrackerHost("ALPHA", api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Screenshots) != 1 || len(filtered.ScreenshotUploads) != 0 {
		t.Fatalf("optional tracker retained source-only legacy upload: %#v", filtered)
	}
}

func TestExactMediaForTrackerHostDropsSourceOnlyDVDMenuUpload(t *testing.T) {
	t.Parallel()
	menuPath := filepath.Join(t.TempDir(), "menu.png")
	exact := &api.ExactMediaAssets{
		DVDMenus: []api.DVDMenuCaptureImage{{
			Path: menuPath, RawURL: "https://wsrv.nl/?url=https%3A%2F%2Fexample.org%2Fmenu.png"}},
		DVDMenuUploads: []api.UploadedImageLink{{
			ImagePath: menuPath,
			Host:      "imgbox",
			RawURL:    "https://passthepopcorn.me/static/menu.png",
		}},
	}
	filtered, err := exactMediaForTrackerHost("BTN", api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, nil)
	if err != nil || len(filtered.DVDMenuUploads) != 0 {
		t.Fatalf("legacy DVD menu upload = %#v, err=%v", filtered, err)
	}
	menus, _ := exactDescriptionMedia("BTN", api.UploadSubject{ExactMedia: filtered}, nil)
	if len(menus) != 1 || menus[0].RawURL != "" || menus[0].Path != menuPath {
		t.Fatalf("legacy DVD menu image = %#v", menus)
	}
}

func TestPreparedExactMediaExcludesFailedHosts(t *testing.T) {
	t.Parallel()
	for _, required := range []bool{false, true} {
		t.Run(fmt.Sprintf("required=%t", required), func(t *testing.T) {
			t.Parallel()
			registry := NewRegistry()
			descriptor := Descriptor{
				Name:              "ALPHA",
				Definition:        menuScreenshotTestDefinition{menuImageTestDefinition{stubDefinition{name: "ALPHA"}}},
				UploadContentMode: UploadContentModeScreenshots,
			}
			if required {
				descriptor.ImageHost = &ImageHostPolicy{AllowedHosts: []string{"onlyimage"}}
			}
			if err := registry.RegisterDescriptor(descriptor); err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			imagePath := filepath.Join(root, "screen.png")
			menuPath := filepath.Join(root, "menu.png")
			uploads := func(path string) []api.UploadedImageLink {
				return []api.UploadedImageLink{
					{
						ImagePath:  path,
						Host:       "imgbb",
						UsageScope: "global",
						RawURL:     "https://images.example.invalid/failed.png",
					},
					{
						ImagePath:  path,
						Host:       "pixhost",
						UsageScope: "global",
						RawURL:     "https://passthepopcorn.me/static/source.png",
					},
					{
						ImagePath:  path,
						Host:       "onlyimage",
						UsageScope: "global",
						RawURL:     "https://images.example.invalid/ready.png",
					},
				}
			}
			exact := &api.ExactMediaAssets{
				Screenshots:       []api.ScreenshotImage{{Path: imagePath, Purpose: api.ScreenshotPurposeFinal}},
				ScreenshotUploads: uploads(imagePath),
				DVDMenus:          []api.DVDMenuCaptureImage{{Path: menuPath, Purpose: api.ScreenshotPurposeMenu}},
				DVDMenuUploads:    uploads(menuPath),
			}
			subject := api.UploadSubject{
				SourcePath:         filepath.Join(root, "Example.Release.2026-GRP.mkv"),
				ExactMedia:         exact,
				ImageHostOverrides: api.ImageHostOverrides{SkipUpload: new(true), FailedHosts: []string{" IMGBB "}},
			}
			subject.MediaBinding = trackerTestMediaBinding(subject.SourcePath)
			original := exact.Clone()
			service := NewServiceWithRegistry(trackerTestConfig(t, config.Config{}), api.NopLogger{}, &stubRepo{}, registry)
			prepared := service.prepareUploadContent(t.Context(), "ALPHA", subject, config.TrackerConfig{}, nil, nil)
			if prepared.State != preparedUploadContentReady || prepared.Assets == nil ||
				len(prepared.Assets.MenuImages) != 1 || len(prepared.Assets.Screenshots) != 1 {
				t.Fatalf("prepared exact media = %#v", prepared)
			}
			for _, image := range append(prepared.Assets.MenuImages, prepared.Assets.Screenshots...) {
				if image.Host != "onlyimage" || image.RawURL != "https://images.example.invalid/ready.png" {
					t.Fatalf("prepared asset retained an unavailable host: %#v", image)
				}
			}
			if !reflect.DeepEqual(exact, original) {
				t.Fatal("tracker preparation mutated the shared exact media")
			}
		})
	}
}

func TestOptionalTrackerRehostsSourceOnlyScreenshotFromExactMedia(t *testing.T) {
	for _, alias := range []string{"original", "symlink", "windows case"} {
		t.Run(alias, func(t *testing.T) {
			for _, tone := range []api.ScreenshotTonemapping{api.ScreenshotTonemapped, api.ScreenshotNotTonemapped, ""} {
				t.Run(string(tone), func(t *testing.T) {
					root := t.TempDir()
					sourcePath := filepath.Join(root, "source.mkv")
					imagePath := filepath.Join(root, "image.png")
					if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
						t.Fatal(err)
					}
					repo := &stubRepo{}
					images := &stubImageService{repo: repo}
					skipUpload := true
					meta := api.UploadSubject{
						SourcePath:   sourcePath,
						MediaBinding: trackerTestMediaBinding(sourcePath),
						ExactMedia: &api.ExactMediaAssets{Screenshots: []api.ScreenshotImage{{
							Tonemapping:   tone,
							ContentSHA256: "6105d6cc76af400325e94d588ce511be5bfdbb73b437dc51eca43917d7a43e3d",
							Path:          imagePath,
							Purpose:       api.ScreenshotPurposeFinal,
							RawURL:        "https://passthepopcorn.me/static/shot.png",
						}}},
						Options:            api.UploadOptions{KeepImages: true},
						ImageHostOverrides: api.ImageHostOverrides{SkipUpload: &skipUpload},
					}
					registry := NewRegistry()
					if err := registry.RegisterDescriptor(Descriptor{Name: "TL", Definition: stubDefinition{name: "TL"}}); err != nil {
						t.Fatal(err)
					}
					cfg := config.Config{
						MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")},
						ImageHosting: config.ImageHostingConfig{Host1: "imgbox"},
					}
					preloaded, err := preloadDescriptionAssetData(t.Context(), meta, repo, registry)
					if err != nil {
						t.Fatal(err)
					}
					switch alias {
					case "symlink":
						aliasPath := filepath.Join(root, "alias.png")
						if err := os.Symlink(imagePath, aliasPath); err != nil {
							t.Skipf("symlink unavailable on this host: %v", err)
						}
						preloaded.screenshotSlots[0].ImagePath = aliasPath
					case "windows case":
						if runtime.GOOS != "windows" {
							t.Skip("case-insensitive paths require Windows")
						}
						preloaded.screenshotSlots[0].ImagePath = strings.ToUpper(imagePath)
					}
					resolution, err := ensureDescriptionImageHostWithDataAndRegistry(t.Context(), "TL", meta, cfg, config.TrackerConfig{}, repo, images, api.NopLogger{}, registry, preloaded)
					if err != nil || len(resolution.screenshots) != 1 || len(images.calls) != 1 || images.calls[0] != "imgbox" {
						t.Fatalf("optional source-only rehost = %#v, calls=%#v, err=%v", resolution, images.calls, err)
					}

					assets := DescriptionAssets{}
					applyResolvedDescriptionScreenshots(t.Context(), "TL", meta, repo, preloaded, &assets, resolution.uploads, resolution.screenshots)
					if len(resolution.uploads) != 1 || resolution.uploads[0].Tonemapping != tone || len(assets.Screenshots) != 1 || assets.Screenshots[0].Tonemapping != tone {
						t.Fatalf("rehost processing lost: uploads=%+v assets=%+v", resolution.uploads, assets.Screenshots)
					}
				})
			}
		})
	}
}

func TestOriginTrackerKeepsSourceOnlyScreenshotFromExactMedia(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.mkv")
	imagePath := filepath.Join(root, "image.png")
	if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	const rawURL = "https://wsrv.aither.cc/?url=https%3A%2F%2Fexample.org%2Fshot.png"
	skipUpload := true
	meta := api.UploadSubject{
		SourcePath:   sourcePath,
		MediaBinding: trackerTestMediaBinding(sourcePath),
		ExactMedia: &api.ExactMediaAssets{Screenshots: []api.ScreenshotImage{{
			Path:    imagePath,
			RawURL:  rawURL,
			ImgURL:  rawURL,
			Host:    "wsrv.aither.cc",
			Purpose: api.ScreenshotPurposeFinal,
		}}},
		Options:            api.UploadOptions{KeepImages: true},
		ImageHostOverrides: api.ImageHostOverrides{SkipUpload: &skipUpload},
	}
	registry := NewRegistry()
	if err := registry.RegisterDescriptor(Descriptor{
		Name:       "AITHER",
		Definition: nativeSourceImageTestDefinition{stubDefinition: stubDefinition{name: "AITHER"}, reusableURL: rawURL},
	}); err != nil {
		t.Fatal(err)
	}
	repo := &stubRepo{}
	preloaded, err := preloadDescriptionAssetData(t.Context(), meta, repo, registry)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")}}
	resolution, err := ensureDescriptionImageHostWithDataAndRegistry(t.Context(), "AITHER", meta, cfg, config.TrackerConfig{}, repo, nil, api.NopLogger{}, registry, preloaded)
	if err != nil || resolution.blocking || len(resolution.screenshots) != 1 || resolution.screenshots[0].RawURL != "https://example.org/shot.png" ||
		resolution.screenshots[0].Host != "example.org" {
		t.Fatalf("origin screenshot = %#v, err=%v", resolution, err)
	}

	otherRegistry := NewRegistry()
	if err := otherRegistry.RegisterDescriptor(Descriptor{Name: "TL", Definition: stubDefinition{name: "TL"}}); err != nil {
		t.Fatal(err)
	}
	otherPreloaded, err := preloadDescriptionAssetData(t.Context(), meta, repo, otherRegistry)
	if err != nil {
		t.Fatal(err)
	}
	other, err := ensureDescriptionImageHostWithDataAndRegistry(t.Context(), "TL", meta, cfg, config.TrackerConfig{}, repo, nil, api.NopLogger{}, otherRegistry, otherPreloaded)
	if err != nil || len(other.screenshots) != 1 || other.screenshots[0].RawURL != "https://example.org/shot.png" {
		t.Fatalf("cross-tracker direct source screenshot = %#v, err=%v", other, err)
	}
}

func TestOriginTrackerMatchesSelectedLocalSourceScreenshot(t *testing.T) {
	t.Parallel()
	const rawURL = "https://wsrv.nl/?url=https%3A%2F%2Fexample.org%2Fshot.png"
	imagePath := localTrackerArtifactPaths(filepath.Join(t.TempDir(), "aither"), rawURL, 0)[0]
	slots := buildSelectionSlots("source.mkv", []api.ScreenshotFinalSelection{{ImagePath: imagePath}})
	policy := imageHostPolicy{sourceOnlyAllowed: func(candidate string) bool { return candidate == rawURL }}
	if !attachNativeSourceURLsToSlots(slots, []api.TrackerMetadata{{Tracker: "AITHER", ImageURLs: []string{rawURL}}}, policy) {
		t.Fatal("native source URL was not matched to selected local image")
	}
	slots[0].Variants = []api.ScreenshotSlotVariant{{
		Host:   "wsrv.nl",
		RawURL: rawURL,
		ImgURL: rawURL,
	}}
	selected, _, _, err := selectScreenshotsFromSlots("AITHER", slots, policy)
	if err != nil || len(selected) != 1 || selected[0].RawURL != "https://example.org/shot.png" || selected[0].Path != imagePath {
		t.Fatalf("selected native screenshot = %#v, err=%v", selected, err)
	}
	other, _, _, err := selectScreenshotsFromSlots("TL", slots, imageHostPolicy{})
	if err != nil || len(other) != 1 || other[0].RawURL != "https://example.org/shot.png" {
		t.Fatalf("another tracker did not reuse the direct image link: %#v, err=%v", other, err)
	}
}

func TestOriginTrackerSelectsAuthorizedProxyWhenDirectScreenshotIsPrivate(t *testing.T) {
	t.Parallel()
	const rawURL = "https://wsrv.nl/?url=https%3A%2F%2Fpassthepopcorn.me%2Fstatic%2Fshot.jpg"
	imagePath := localTrackerArtifactPaths(filepath.Join(t.TempDir(), "aither"), rawURL, 0)[0]
	slots := buildSelectionSlots("source.mkv", []api.ScreenshotFinalSelection{{ImagePath: imagePath}})
	policy := imageHostPolicy{sourceOnlyAllowed: func(candidate string) bool { return candidate == rawURL }}
	if !attachNativeSourceURLsToSlots(slots, []api.TrackerMetadata{{Tracker: "AITHER", ImageURLs: []string{rawURL}}}, policy) {
		t.Fatal("native proxy URL was not matched to selected local image")
	}
	slots[0].Variants = []api.ScreenshotSlotVariant{{
		Host:       "imgbb",
		UsageScope: "global",
		RawURL:     rawURL,
		ImgURL:     rawURL,
	}}
	selected, host, _, err := selectScreenshotsFromSlots("AITHER", slots, policy)
	if err != nil || len(selected) != 1 || selected[0].RawURL != rawURL || selected[0].Path != imagePath || host != "wsrv.nl" {
		t.Fatalf("selected authorized proxy = %#v, host=%q, err=%v", selected, host, err)
	}
	if _, _, _, ok := selectSlotImageForTracker(slots[0], "TL", imageHostPolicy{}); ok {
		t.Fatal("cross-tracker proxy was selected")
	}
}

func TestLocalTrackerArtifactPathsUseProxySourceIdentity(t *testing.T) {
	t.Parallel()
	const proxyURL = "https://wsrv.aither.cc/?w=350&url=https%3A%2F%2Fimg.blutopia.cc%2Ffull.png"
	const directURL = "https://img.blutopia.cc/full.png"
	dir := t.TempDir()
	paths := localTrackerArtifactPaths(dir, proxyURL, 0)
	if len(paths) == 0 || paths[0] != filepath.Join(dir, buildTrackerArtifactImageName(directURL, 0)) {
		t.Fatalf("proxy artifact paths = %#v", paths)
	}
	if paths := localTrackerArtifactPaths(dir, "https://wsrv.nl/?url=invalid", 0); len(paths) != 0 {
		t.Fatalf("invalid proxy artifact paths = %#v", paths)
	}
	registry := NewRegistry()
	if err := registry.RegisterDescriptor(Descriptor{
		Name:       "BHD",
		Definition: stubDefinition{name: "BHD"},
		DataPolicy: &DataLookupPolicy{LegacyImageAssetsNeedProvenance: true},
	}); err != nil {
		t.Fatal(err)
	}
	records := []api.TrackerMetadata{{Tracker: "BHD", ImageURLs: []string{proxyURL}}}
	directPath := filepath.Join(dir, "bhd", buildTrackerArtifactImageName(directURL, 0))
	legacyPath := filepath.Join(dir, "bhd", buildTrackerArtifactImageName(proxyURL, 0))
	if !trackerArtifactPathAllowed(directPath, records, registry) || trackerArtifactPathAllowed(legacyPath, records, registry) {
		t.Fatalf("proxy artifact provenance: direct=%t legacy=%t",
			trackerArtifactPathAllowed(directPath, records, registry), trackerArtifactPathAllowed(legacyPath, records, registry))
	}
}

func TestOptionalTrackerRehostsSelectedScreenshotWithLegacySourceOnlyUpload(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.mkv")
	imagePath := filepath.Join(root, "image.png")
	if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := &stubRepo{
		selections: []api.ScreenshotFinalSelection{{SourcePath: sourcePath, ImagePath: imagePath}},
		uploads: []api.UploadedImageLink{{
			SourcePath: sourcePath,
			ImagePath:  imagePath,
			Host:       "imgbox",
			ImgURL:     "https://passthepopcorn.me/static/shot.png",
			RawURL:     "https://passthepopcorn.me/static/shot.png",
		}},
	}
	images := &stubImageService{repo: repo}
	meta := api.UploadSubject{
		SourcePath:   sourcePath,
		MediaBinding: trackerTestMediaBinding(sourcePath),
		Options:      api.UploadOptions{KeepImages: true},
	}
	registry := NewRegistry()
	if err := registry.RegisterDescriptor(Descriptor{Name: "TL", Definition: stubDefinition{name: "TL"}}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")},
		ImageHosting: config.ImageHostingConfig{Host1: "imgbox"},
	}
	resolution, err := ensureDescriptionImageHostWithDataAndRegistry(t.Context(), "TL", meta, cfg, config.TrackerConfig{}, repo, images, api.NopLogger{}, registry, nil)
	if err != nil || len(resolution.screenshots) != 1 || len(images.calls) != 1 || images.calls[0] != "imgbox" || resolution.screenshots[0].ImgURL == "https://passthepopcorn.me/static/shot.png" {
		t.Fatalf("legacy selected screenshot rehost = %#v, calls=%#v, err=%v", resolution, images.calls, err)
	}
}

func TestExactMediaForRequiredTrackerDropsUnusableHostedLinks(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	for _, descriptor := range []Descriptor{
		{
			Name:       "ALPHA",
			Definition: stubDefinition{name: "ALPHA"},
			ImageHost:  &ImageHostPolicy{AllowedHosts: []string{"imgbb"}},
		},
		{
			Name:       "LST",
			Definition: stubDefinition{name: "LST"},
			ImageHost:  &ImageHostPolicy{OwnedHosts: []string{"lostimg"}},
		},
	} {
		if err := registry.RegisterDescriptor(descriptor); err != nil {
			t.Fatal(err)
		}
	}
	pathValue := filepath.Join(t.TempDir(), "owned.png")
	exact := &api.ExactMediaAssets{
		Screenshots: []api.ScreenshotImage{{Path: pathValue, Purpose: api.ScreenshotPurposeFinal}},
		ScreenshotUploads: []api.UploadedImageLink{{
			ImagePath:  pathValue,
			Host:       "lostimg",
			UsageScope: "tracker:LST",
			RawURL:     "https://lostimg.example.invalid/owned.png",
		}},
	}
	filtered, err := exactMediaForTrackerHost("ALPHA", api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Screenshots) != 1 || len(filtered.ScreenshotUploads) != 0 {
		t.Fatalf("required tracker retained unusable hosted link: %#v", filtered)
	}
}

func TestExactMediaPreservesLocalScreenshotWhenAnotherHasUsableHost(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()
	if err := registry.RegisterDescriptor(Descriptor{
		Name:       "ALPHA",
		Definition: stubDefinition{name: "ALPHA"},
		ImageHost:  &ImageHostPolicy{AllowedHosts: []string{"imgbb"}},
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sourcePath := filepath.Join(root, "source.mkv")
	first := filepath.Join(root, "first.png")
	second := filepath.Join(root, "second.png")
	for _, pathValue := range []string{first, second} {
		if err := os.WriteFile(pathValue, []byte("image"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, legacyUpload := range []bool{false, true} {
		name := "local without upload"
		if legacyUpload {
			name = "legacy source-only upload"
		}
		t.Run(name, func(t *testing.T) {
			exact := &api.ExactMediaAssets{
				Screenshots: []api.ScreenshotImage{
					{Path: first, Purpose: api.ScreenshotPurposeFinal},
					{Path: second, Purpose: api.ScreenshotPurposeFinal},
				},
				ScreenshotUploads: []api.UploadedImageLink{{
					ImagePath:  first,
					Host:       "imgbb",
					UsageScope: "global",
					ImgURL:     "https://i.ibb.co/first.png",
					RawURL:     "https://i.ibb.co/first.png",
				}},
			}
			if legacyUpload {
				exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
					ImagePath:  second,
					Host:       "imgbb",
					UsageScope: "global",
					ImgURL:     "https://passthepopcorn.me/static/second.png",
					RawURL:     "https://passthepopcorn.me/static/second.png",
				})
			}
			filtered, err := exactMediaForTrackerHost("ALPHA", api.UploadSubject{ExactMedia: exact}, config.Config{}, config.TrackerConfig{}, registry)
			if err != nil || len(filtered.Screenshots) != 2 || len(filtered.ScreenshotUploads) != 1 {
				t.Fatalf("partly hosted exact media = %#v, err=%v", filtered, err)
			}
			meta := api.UploadSubject{
				SourcePath:   sourcePath,
				MediaBinding: trackerTestMediaBinding(sourcePath),
				ExactMedia:   filtered,
			}
			repo := &stubRepo{}
			preloaded, err := preloadDescriptionAssetData(t.Context(), meta, repo, registry)
			if err != nil {
				t.Fatal(err)
			}
			images := &stubImageService{repo: repo}
			cfg := config.Config{
				MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "db.sqlite")},
				ImageHosting: config.ImageHostingConfig{Host1: "imgbb"},
			}
			resolution, err := ensureDescriptionImageHostWithDataAndRegistry(t.Context(), "ALPHA", meta, cfg, config.TrackerConfig{}, repo, images, api.NopLogger{}, registry, preloaded)
			if err != nil || len(resolution.screenshots) != 2 || len(images.calls) != 1 || images.calls[0] != "imgbb" {
				t.Fatalf("partly hosted screenshot rehost = %#v, calls=%#v, err=%v", resolution, images.calls, err)
			}
		})
	}
}

func TestDescriptionSlotImageFailureReasonOmitsURLDetails(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		err    error
		reason string
	}{
		{
			name:   "status",
			err:    errors.New("status 403"),
			reason: "http_status_403",
		},
		{
			name:   "content type",
			err:    errors.New("invalid content-type \"text/html\""),
			reason: "non_image_content_type",
		},
		{
			name:   "private",
			err:    errors.New("blocked private image host \"localhost\""),
			reason: "invalid_or_nonpublic_url",
		},
		{
			name:   "request with secret URL",
			err:    errors.New("execute request: Get \"https://img.example/secret?token=sample\": refused"),
			reason: "request_failed",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if got := descriptionSlotImageFailureReason(testCase.err); got != testCase.reason {
				t.Fatalf("reason = %q, want %q", got, testCase.reason)
			}
		})
	}
}

func TestUploadSubjectForDescriptionPreservesPreparedMediaIdentity(t *testing.T) {
	t.Parallel()

	binding := trackerTestMediaBinding(filepath.Join(t.TempDir(), "source"))
	subject := api.DescriptionSubject{
		MediaBinding: binding,
		SourcePath:   binding.SourcePath,
		Disc:         api.DiscFacts{PrimaryDiscID: "disc-a"},
		Discs:        []api.DiscEvidenceResource{{ID: "disc-a", Name: "Disc 1"}},
	}

	projected := uploadSubjectForDescription(subject)
	if !projected.MediaBinding.Equal(binding) || projected.Disc.PrimaryDiscID != "disc-a" ||
		len(projected.Discs) != 1 || projected.Discs[0].ID != "disc-a" {
		t.Fatalf("upload subject = %#v", projected)
	}
}

func TestEnsureDescriptionImageHostRejectsInvalidPreparedMediaBinding(t *testing.T) {
	t.Parallel()

	sourcePath := filepath.Join(t.TempDir(), "source.mkv")
	_, err := ensureDescriptionImageHostWithDataAndRegistry(
		context.Background(),
		"BTN",
		api.UploadSubject{
			MediaBinding: api.PreparedMediaBinding{SourcePath: sourcePath},
			SourcePath:   sourcePath,
		},
		config.Config{},
		config.TrackerConfig{ImageHost: "imgbox"},
		&imageHostResolutionRepo{stubRepo: &stubRepo{}},
		&stubImageService{},
		api.NopLogger{},
		descriptionAssetsTestRegistry(t),
		nil,
	)
	if !errors.Is(err, internalerrors.ErrInvalidInput) {
		t.Fatalf("expected invalid input, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type imageHostResolutionRepo struct {
	*stubRepo
	replaceCalls int
}

func (r *imageHostResolutionRepo) ReplaceScreenshotSlots(
	ctx context.Context,
	binding api.PreparedMediaBinding,
	slots []api.ScreenshotSlot,
) error {
	r.replaceCalls++
	return r.stubRepo.ReplaceScreenshotSlots(ctx, binding, slots)
}

func TestEnsureDescriptionImageHostSkipUploadDoesNotMaterializeURLOnlySlots(t *testing.T) {
	originalFactory := newDescriptionSlotImageHTTPClient
	clientCalls := 0
	newDescriptionSlotImageHTTPClient = func() *http.Client {
		clientCalls++
		return &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("skip upload should not fetch description image slots")
			return nil, errors.New("unexpected request")
		})}
	}
	t.Cleanup(func() {
		newDescriptionSlotImageHTTPClient = originalFactory
	})

	skipUpload := true
	sourcePath := filepath.Join(t.TempDir(), "source.mkv")
	repo := &imageHostResolutionRepo{stubRepo: &stubRepo{}}
	meta := api.UploadSubject{
		MediaBinding:        trackerTestMediaBinding(sourcePath),
		SourcePath:          sourcePath,
		DescriptionOverride: "[center][img]http://8.8.8.8/image.gif[/img][/center]",
		ImageHostOverrides: api.ImageHostOverrides{
			SkipUpload: &skipUpload,
		},
	}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")}}
	trackerCfg := config.TrackerConfig{ImageHost: "imgbox"}

	resolution, err := ensureDescriptionImageHostWithDataAndRegistry(
		context.Background(), "BTN", meta, cfg, trackerCfg, repo, &stubImageService{}, api.NopLogger{}, descriptionAssetsTestRegistry(t), nil,
	)
	if err != nil {
		t.Fatalf("ensure image host: %v", err)
	}
	if resolution.feedback.Status != "warning" {
		t.Fatalf("expected warning feedback, got %#v", resolution.feedback)
	}
	if !strings.Contains(resolution.feedback.Message, "automatic image-host uploads are disabled") {
		t.Fatalf("expected skip-upload warning, got %q", resolution.feedback.Message)
	}
	if len(resolution.screenshots) != 0 {
		t.Fatalf("expected no resolved screenshots, got %#v", resolution.screenshots)
	}
	if clientCalls != 0 {
		t.Fatalf("expected no description image HTTP client creation, got %d", clientCalls)
	}
	if repo.replaceCalls != 0 {
		t.Fatalf("expected no screenshot slot persistence, got %d calls", repo.replaceCalls)
	}
	if len(repo.screenshotSlots) != 0 {
		t.Fatalf("expected synthesized URL-only slots to stay unpersisted, got %#v", repo.screenshotSlots)
	}
}

func TestOptionalImageHostPoliciesPreserveExistingPreferredHosts(t *testing.T) {
	t.Parallel()

	policy := imageHostPolicy{
		uploadHosts: []string{"imgbb", "pixhost"},
		preferred:   []string{"imgbb", "pixhost"},
	}

	selectionPolicy := optionalImageHostSelectionPolicy(policy)
	if got := strings.Join(selectionPolicy.preferred, ","); got != "imgbb,pixhost" {
		t.Fatalf("expected existing preferred hosts to be preserved, got %q", got)
	}

	uploadPolicy := optionalImageHostUploadPolicy(policy)
	if !uploadPolicy.required {
		t.Fatalf("expected upload policy to require preferred hosts, got %#v", uploadPolicy)
	}
	if got := strings.Join(uploadPolicy.preferred, ","); got != "imgbb,pixhost" {
		t.Fatalf("expected existing preferred hosts to drive upload policy, got %q", got)
	}
}

func TestOptionalImageHostPoliciesPrependExplicitPreferredHost(t *testing.T) {
	t.Parallel()

	policy := imageHostPolicy{
		uploadHosts: []string{"imgbb", "pixhost"},
		preferred:   []string{"imgbb", "pixhost"},
	}

	selectionPolicy := optionalImageHostSelectionPolicy(policy, "pixhost")
	if got := strings.Join(selectionPolicy.preferred, ","); got != "pixhost,imgbb" {
		t.Fatalf("expected explicit preferred host to prepend existing hosts, got %q", got)
	}

	uploadPolicy := optionalImageHostUploadPolicy(policy, "pixhost")
	if got := strings.Join(uploadPolicy.preferred, ","); got != "pixhost,imgbb" {
		t.Fatalf("expected upload policy to merge explicit and existing preferred hosts, got %q", got)
	}
}

func TestDownloadDescriptionSlotImageRejectsPrivateTargets(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("private target should be rejected before transport")
		return nil, errors.New("unexpected transport call")
	})}
	for _, rawURL := range []string{
		"http://127.0.0.1/image.png",
		"http://[::1]/image.png",
		"http://localhost/image.png",
		"http://10.0.0.1/image.png",
		"http://240.0.0.1/image.png",
	} {
		t.Run(rawURL, func(t *testing.T) {
			outPath := filepath.Join(t.TempDir(), "image.png")
			if err := downloadDescriptionSlotImage(ctx, client, rawURL, outPath); err == nil {
				t.Fatalf("expected %s to be rejected", rawURL)
			}
			if _, err := os.Stat(outPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected no output file, got stat err %v", err)
			}
		})
	}
}

func TestDownloadDescriptionSlotImageRejectsRedirectToDNSResolvedReservedIPv4(t *testing.T) {
	// Keep this test non-parallel: it overrides global resolver state.
	calls := 0
	originalLookup := descriptionSlotImageLookupIPAddrs
	descriptionSlotImageLookupIPAddrs = func(context.Context, string) ([]net.IPAddr, error) {
		calls++
		return []net.IPAddr{{IP: net.ParseIP("240.0.0.1")}}, nil
	}
	t.Cleanup(func() {
		descriptionSlotImageLookupIPAddrs = originalLookup
	})

	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case "8.8.8.8":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://reserved-slot.test/image.png"}},
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    req,
			}, nil
		case "reserved-slot.test":
			t.Fatal("DNS-resolved reserved redirect target should be rejected before transport")
		case "127.0.0.1":
			t.Fatal("private redirect target should be rejected before transport")
		default:
			t.Fatalf("unexpected host %q", req.URL.Host)
		}
		return nil, errors.New("unexpected transport call")
	})}

	err := downloadDescriptionSlotImage(context.Background(), client, "http://8.8.8.8/image.png", filepath.Join(t.TempDir(), "image.png"))
	if err == nil {
		t.Fatal("expected redirect DNS block rejection")
	}
	if calls != 1 {
		t.Fatalf("expected one blocked DNS resolution attempt, got %d", calls)
	}
}

func TestDownloadDescriptionSlotImageRejectsRedirectToPrivate(t *testing.T) {
	t.Parallel()

	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host == "127.0.0.1" {
			t.Fatal("private redirect target should be rejected before transport")
		}
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"http://127.0.0.1/private.png"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})}

	err := downloadDescriptionSlotImage(context.Background(), client, "http://8.8.8.8/image.png", filepath.Join(t.TempDir(), "image.png"))
	if err == nil {
		t.Fatalf("expected private redirect rejection")
	}
	if calls != 1 {
		t.Fatalf("expected one public request before redirect rejection, got %d", calls)
	}
}

func TestDownloadDescriptionSlotImageRejectsNonImagePayload(t *testing.T) {
	t.Parallel()

	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(strings.NewReader("not an image")),
			Request:    req,
		}, nil
	})}

	err := downloadDescriptionSlotImage(context.Background(), client, "http://8.8.8.8/image.png", filepath.Join(t.TempDir(), "image.png"))
	if err == nil {
		t.Fatalf("expected non-image payload rejection")
	}
}

func TestDownloadDescriptionSlotImageAcceptsPublicImage(t *testing.T) {
	t.Parallel()

	payload := []byte("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        http.Header{"Content-Type": []string{"image/gif"}},
			Body:          io.NopCloser(strings.NewReader(string(payload))),
			ContentLength: int64(len(payload)),
			Request:       req,
		}, nil
	})}
	outPath := filepath.Join(t.TempDir(), "image.gif")

	if err := downloadDescriptionSlotImage(context.Background(), client, "http://8.8.8.8/image.gif", outPath); err != nil {
		t.Fatalf("download public image: %v", err)
	}
	written, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(written) != string(payload) {
		t.Fatalf("unexpected payload written")
	}
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatalf("stat output: %v", err)
	}
	if mode := info.Mode().Perm(); runtime.GOOS != "windows" && mode != 0o600 {
		t.Fatalf("expected 0600 output mode, got %o", mode)
	}
}

func TestDownloadDescriptionSlotImageAcceptsAVIFPayload(t *testing.T) {
	t.Parallel()
	payload := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0, 'a', 'v', 'i', 'f'}
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
			Body:       io.NopCloser(strings.NewReader(string(payload))),
			Request:    req,
		}, nil
	})}
	outPath := filepath.Join(t.TempDir(), "image.avif")
	if err := downloadDescriptionSlotImage(t.Context(), client, "http://8.8.8.8/image.avif", outPath); err != nil {
		t.Fatalf("download AVIF image: %v", err)
	}
	written, err := os.ReadFile(outPath)
	if err != nil || string(written) != string(payload) {
		t.Fatalf("AVIF output = %q, err=%v", written, err)
	}
}

func TestMaterializeDescriptionSlotImagesKeepsRetryStateOnDownloadFailure(t *testing.T) {
	t.Parallel()

	originalURL := "http://127.0.0.1/image.png"
	slots := []api.ScreenshotSlot{{
		SourcePath:          "source.mkv",
		SlotOrder:           0,
		SourceKind:          screenshotSlotSourceDescription,
		OriginalKey:         originalURL,
		OriginalURL:         originalURL,
		SectionKind:         screenshotSectionWrapped,
		RenderInScreenshots: true,
	}}
	meta := api.UploadSubject{SourcePath: "source.mkv"}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")}}

	results, changed := materializeDescriptionSlotImages(context.Background(), meta, cfg, "AITHER", slots, api.NopLogger{})

	if changed {
		t.Fatalf("expected failed materialization to leave persisted slot state unchanged")
	}
	if len(results) != 0 {
		t.Fatalf("expected no materialized results, got %#v", results)
	}
	if !slots[0].RenderInScreenshots {
		t.Fatalf("expected renderable flag to remain set for retry")
	}
	if slots[0].OriginalURL != originalURL {
		t.Fatalf("expected original URL to be preserved, got %q", slots[0].OriginalURL)
	}
	if strings.TrimSpace(slots[0].ImagePath) != "" {
		t.Fatalf("expected no image path after failed materialization, got %q", slots[0].ImagePath)
	}
}

func TestMaterializePTPDescriptionSlotUsesWebSession(t *testing.T) {
	originalClient := newDescriptionSlotImageHTTPClient
	originalLookup := descriptionSlotImageLookupIPAddrs
	newDescriptionSlotImageHTTPClient = func() *http.Client {
		return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == "/upload.php" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Set-Cookie": []string{"img=test-image; Path=/; Secure"}},
					Body:       io.NopCloser(strings.NewReader("ok")),
					Request:    req,
				}, nil
			}
			imageCookie, err := req.Cookie("img")
			if req.URL.String() != "https://passthepopcorn.me/i/shot.gif" || err != nil || imageCookie.Value != "test-image" ||
				req.Header.Get("Apiuser") != "" || req.Header.Get("Apikey") != "" {
				t.Fatalf("PTP slot request = %s headers=%v", req.URL, req.Header)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"image/gif"}},
				Body:       io.NopCloser(strings.NewReader("GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;")),
				Request:    req,
			}, nil
		})}
	}
	descriptionSlotImageLookupIPAddrs = func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("8.8.8.8")}}, nil
	}
	t.Cleanup(func() {
		newDescriptionSlotImageHTTPClient = originalClient
		descriptionSlotImageLookupIPAddrs = originalLookup
	})

	root := t.TempDir()
	source := filepath.Join(root, "Example.Release.2026-GRP.mkv")
	slots := []api.ScreenshotSlot{{
		SourcePath:          source,
		OriginalURL:         "http://passthepopcorn.me/i/shot.gif",
		RenderInScreenshots: true,
	}}
	cfg := config.Config{
		MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(root, "upbrr.db")},
		Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{
			"PTP": {PTPAPIUser: "test-user", PTPAPIKey: "test-key"},
		}},
	}
	cookiePath, err := dbsvc.CookiePath(cfg.MainSettings.DBPath, "PTP.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cookiePath, []byte(`{"session":"test-session"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	images, changed := materializeDescriptionSlotImages(t.Context(), api.UploadSubject{SourcePath: source}, cfg, "BTN", slots, api.NopLogger{})
	if !changed || len(images) != 1 || slots[0].ImagePath == "" || images[0].Path != slots[0].ImagePath {
		t.Fatalf("PTP slot materialization: images=%#v changed=%t slot=%#v", images, changed, slots[0])
	}
}

func TestMaterializeDescriptionSlotImagesPreservesExistingLocalImagePath(t *testing.T) {
	t.Parallel()

	imagePath := filepath.Join(t.TempDir(), "existing.png")
	if err := os.WriteFile(imagePath, []byte("local"), 0o600); err != nil {
		t.Fatalf("write local image: %v", err)
	}
	slots := []api.ScreenshotSlot{{
		SourcePath:          "source.mkv",
		SlotOrder:           2,
		SourceKind:          screenshotSlotSourceSelection,
		OriginalKey:         imagePath,
		ImagePath:           imagePath,
		SectionKind:         screenshotSectionWrapped,
		RenderInScreenshots: true,
	}}
	meta := api.UploadSubject{SourcePath: "source.mkv"}
	cfg := config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")}}

	results, changed := materializeDescriptionSlotImages(context.Background(), meta, cfg, "AITHER", slots, api.NopLogger{})

	if changed {
		t.Fatalf("expected existing local image path to remain unchanged")
	}
	if len(results) != 1 || results[0].Path != imagePath {
		t.Fatalf("expected existing local image path result, got %#v", results)
	}
	if slots[0].ImagePath != imagePath {
		t.Fatalf("expected slot image path to be preserved, got %q", slots[0].ImagePath)
	}
}

func TestExactMediaPrefersCompleteScopedGalleryOverConfiguredPartialHost(t *testing.T) {
	for _, name := range []string{"pack", "discs"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			registry := NewRegistry()
			err := registry.RegisterDescriptor(Descriptor{
				Name:              "EXAMPLE",
				Definition:        stubDefinition{name: "EXAMPLE"},
				UploadContentMode: UploadContentModeScreenshots,
				ImageHost:         &ImageHostPolicy{AllowedHosts: []string{"imgbb", "onlyimage"}},
				WorkflowMedia:     &WorkflowMediaRequirements{PackScreenshotsPerMember: 2, AdditionalDiscScreenshots: 2},
			})
			if err != nil {
				t.Fatal(err)
			}
			exact := &api.ExactMediaAssets{}
			meta := api.UploadSubject{ExactMedia: exact}
			keys := []string{"first", "first", "first", "second", "second"}
			if name == "pack" {
				meta.FileList = []string{filepath.Join(root, "Example.cd1.mkv"), filepath.Join(root, "Example.cd2.mkv")}
				members := mediafacts.PackScreenshotMembers(meta.FileList)
				for i, key := range keys {
					if key == "first" {
						keys[i] = members[0].ID
					} else {
						keys[i] = members[1].ID
					}
				}
			} else {
				meta.DiscType = "BDMV"
				meta.Discs = []api.DiscEvidenceResource{{ID: "first"}, {ID: "second"}}
				meta.Options.Screens = 2
			}
			for i, key := range keys {
				shot := api.ScreenshotImage{Path: filepath.Join(root, fmt.Sprintf("shot-%d.png", i)), Purpose: api.ScreenshotPurposeFinal}
				if name == "pack" {
					shot.PackMemberID = key
				} else {
					shot.DiscID = key
				}
				exact.Screenshots = append(exact.Screenshots, shot)
				for _, host := range []string{"imgbb", "onlyimage"} {
					if host == "imgbb" && i == 2 || host == "onlyimage" && i == 4 {
						continue
					}
					exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
						ImagePath:  shot.Path,
						Host:       host,
						UsageScope: "global",
						RawURL:     fmt.Sprintf("https://images.example.invalid/%s/%d.png", host, i),
					})
				}
			}
			cfg := config.TrackerConfig{ImageHost: "onlyimage"}
			assertHost := func(want string) {
				t.Helper()
				got, err := exactMediaForTrackerHost("EXAMPLE", meta, config.Config{}, cfg, registry)
				if err != nil {
					t.Fatal(err)
				}
				if len(got.ScreenshotUploads) == 0 {
					t.Fatal("empty gallery")
				}
				for _, link := range got.ScreenshotUploads {
					if link.Host != want {
						t.Fatalf("selected %s instead of %s", link.Host, want)
					}
				}
			}
			assertHost("imgbb")
			exact.ScreenshotUploads = append(exact.ScreenshotUploads, api.UploadedImageLink{
				ImagePath:  exact.Screenshots[4].Path,
				Host:       "onlyimage",
				UsageScope: "global",
				RawURL:     "https://images.example.invalid/onlyimage/4.png",
			})
			assertHost("onlyimage")
		})
	}
}
