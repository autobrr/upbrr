// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/description"
	descriptionunit3d "github.com/autobrr/upbrr/internal/description/unit3d"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func buildUnit3DDescription(
	ctx context.Context,
	_ string,
	meta api.UploadSubject,
	appConfig config.Config,
	trackerConfig config.TrackerConfig,
	logger api.Logger,
	keptDescription string,
	menuImages []api.ScreenshotImage,
	screenshots []api.ScreenshotImage,
	profiles ...SiteProfile,
) (string, error) {
	profile := firstSiteProfile(profiles)
	hdr := description.SectionOptions(config.DescriptionHDRPlots, appConfig.Description.ItemOptions)
	if hdr.Hidden && profile.KeepDescriptionHDR != nil && profile.KeepDescriptionHDR(meta) {
		appConfig.Description.ItemOptions = maps.Clone(appConfig.Description.ItemOptions)
		hdr.Hidden = false
		appConfig.Description.ItemOptions[config.DescriptionHDRPlots] = hdr
	}
	if profile.DescriptionThumbnailSize > 0 {
		appConfig.Description.ThumbnailSize = profile.DescriptionThumbnailSize
	}
	if appConfig.Description.ThumbnailSize <= 0 {
		appConfig.Description.ThumbnailSize = 350
	}
	width := appConfig.Description.ThumbnailSize
	// Rewrite existing tags first so composers recognize full-size duplicates.
	images := slices.Concat(menuImages, screenshots)
	keptDescription = descriptionunit3d.ReplaceThumbnailURLs(keptDescription, images, width)
	meta.DescriptionTemplate = descriptionunit3d.ReplaceThumbnailURLs(meta.DescriptionTemplate, images, width)
	menuImages, screenshots = fullSizeImages(menuImages), fullSizeImages(screenshots)
	if profile.BuildDescription != nil {
		return profile.BuildDescription(ctx, meta, appConfig, trackerConfig, logger, keptDescription, menuImages, screenshots)
	}
	description, err := descriptionunit3d.BuildDescription(
		ctx,
		api.NewDescriptionSubject(meta),
		appConfig,
		trackerConfig,
		logger,
		keptDescription,
		menuImages,
		screenshots,
	)
	if err != nil {
		return "", fmt.Errorf("trackers: %w", err)
	}
	if profile.FinalizeDescription != nil {
		return profile.FinalizeDescription(description, meta, width), nil
	}
	return description, nil
}

// fullSizeImages embeds each direct RawURL instead of its hosted thumbnail;
// images without one keep their ImgURL.
func fullSizeImages(images []api.ScreenshotImage) []api.ScreenshotImage {
	images = slices.Clone(images)
	for i := range images {
		images[i].ImgURL = cmp.Or(strings.TrimSpace(images[i].RawURL), images[i].ImgURL)
	}
	return images
}

func ensureUnit3DDVDVOBDescription(description string, meta api.UploadSubject, label string) string {
	return descriptionunit3d.AppendDVDVOBMediaInfoBlock(description, api.NewDescriptionSubject(meta), label)
}

// DescriptionLayout lists the movable groups owned by the Unit3D composer.
func (d *Definition) DescriptionLayout(_ config.TrackerConfig) []trackers.DescriptionLayoutItem {
	excluded := d.profile.Site.UnavailableDescriptionControls
	items := slices.DeleteFunc(trackers.SharedDescriptionLayout(), func(item trackers.DescriptionLayoutItem) bool {
		return slices.Contains(excluded, item.ID)
	})
	for i := range items {
		if items[i].ID == config.DescriptionHDRPlots {
			items[i].VisibilityNote = d.profile.Site.HDRVisibilityNote
		}
		items[i].Fields = slices.DeleteFunc(items[i].Fields, func(field string) bool {
			return slices.Contains(excluded, field)
		})
	}
	return items
}

// RenderDescriptionSample uses the site's production composer and formatting
// callbacks with synthetic media already in memory.
func (d *Definition) RenderDescriptionSample(
	ctx context.Context,
	sample trackers.DescriptionSample,
	defaults config.DescriptionSettingsConfig,
	site config.TrackerConfig,
) (string, error) {
	return buildUnit3DDescription(ctx, d.profile.Name, sample.Subject, config.Config{Description: defaults}, site, nil,
		sample.Assets.Description, sample.Assets.MenuImages, sample.Assets.Screenshots, d.profile.Site)
}
