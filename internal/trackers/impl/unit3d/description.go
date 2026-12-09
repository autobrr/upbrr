// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package unit3d

import (
	"context"
	"fmt"
	"maps"
	"slices"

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
	if profile.BuildDescription != nil {
		return profile.BuildDescription(ctx, meta, appConfig, trackerConfig, logger, keptDescription, menuImages, screenshots)
	}
	if profile.DescriptionThumbnailSize > 0 {
		appConfig.Description.ThumbnailSize = profile.DescriptionThumbnailSize
	}
	if profile.UseFullSizeImages {
		images := slices.Concat(menuImages, screenshots)
		// Match kept thumbnails to the full-size URLs so they are not added twice.
		keptDescription = descriptionunit3d.ReplaceThumbnailURLs(keptDescription, images, appConfig.Description.ThumbnailSize)
		meta.DescriptionTemplate = descriptionunit3d.ReplaceThumbnailURLs(meta.DescriptionTemplate, images, appConfig.Description.ThumbnailSize)
		menuImages = descriptionunit3d.FullSizeImages(menuImages)
		screenshots = descriptionunit3d.FullSizeImages(screenshots)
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
		return profile.FinalizeDescription(description, meta), nil
	}
	return description, nil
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
