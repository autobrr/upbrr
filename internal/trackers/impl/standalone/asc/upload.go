// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/httpclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	minScreenshots  = 2
	maxScreenshots  = 6
	maxImageBytes   = 5 << 20
	screenshotField = "screenshot_paths[]"
)

func prepareUpload(ctx context.Context, req trackers.PreparationInput) (trackers.PreparedOperation, error) {
	if err := standalone.ValidatePreparation(ctx, req, validationPolicy()); err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: validate preparation: %w", err)
	}
	torrentFile, err := trackers.PreparedUploadTorrentPath(req.Meta)
	if err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: %w", err)
	}
	releaseName, err := req.ReviewedUploadName()
	if err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: ASC release name: %w", err)
	}
	assets, _ := trackers.PreparedDescriptionAssets(req.Assets)
	description := buildDescription(ctx, req.Meta, req.Runtime.DescriptionConfig(), assets)
	mediaInfo := ascUploadMediaInfo(buildMediaInfo(req.Meta, req.Runtime.DBPath))
	coverURL := resolvePoster(req.Meta)
	payload := buildPayload(req.Meta, req.TrackerConfig, description, releaseName, mediaInfo)
	apiKey := strings.TrimSpace(req.TrackerConfig.APIKey)
	var apiFields map[string][]string
	if apiKey != "" {
		apiFields = apiUploadFields(req.Meta, payload)
	}

	paths := screenshotPaths(assets)
	var cookies map[string]string
	var cookieErr error
	if apiFields == nil {
		cookies, cookieErr = loadSessionCookies(ctx, req.Runtime.DBPath)
	}
	if err := ctx.Err(); err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: ASC preparation canceled: %w", err)
	}
	reason := validatePayloadFields(req.Meta, payload, apiFields, len(paths), coverURL)
	if apiFields == nil && (cookieErr != nil || len(cookies) == 0) {
		reason = "import a current ASC session cookie"
	}
	// Without a cover, the API takes the linked work's cover or its TMDB poster.
	if reason == "" && (apiFields == nil || coverURL != "") && !validCoverURL(coverURL) {
		reason = "ASC cover must use an HTTPS metadata image host"
	}

	preview := buildUploadPreview(projectionQuestionnaire(req), payload, releaseName, description, torrentFile, coverURL, paths, reason)
	if apiFields != nil {
		applyAPIUploadPreview(&preview, apiFields)
	}
	if reason != "" {
		return blockedUploadPreview(req, preview, reason)
	}
	torrentBytes, screenshots, err := readUploadFiles(torrentFile, preview.Files, mediaInfo, req.Meta.DiscType)
	if err != nil {
		return blockedUploadPreview(req, preview, err.Error())
	}
	if req.Intent != trackers.PreparationIntentUpload || req.ExecutionMode == api.WorkflowExecutionModeDebug {
		return trackers.NewPreparedOperation(preview, nil, nil), nil
	}

	client := httpclient.New(httpclient.DefaultTimeout)
	files := []commonhttp.FileField{{
		FieldName: "torrent",
		FileName:  filepath.Base(torrentFile),
		Content:   torrentBytes,
	}}
	if coverURL != "" {
		cover, err := fetchCover(ctx, client, coverURL)
		if err != nil {
			return trackers.PreparedOperation{}, err
		}
		files = append(files, cover)
	}
	artifactPath, err := trackers.ResolveTrackerTorrentArtifactPath(req.Meta, req.Runtime.DBPath, "ASC")
	if err != nil {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: ASC registered torrent path: %w", err)
	}
	fields := payload.multipartFields(nil)
	return trackers.NewPreparedOperation(preview, func(submitCtx context.Context) (api.UploadSummary, error) {
		var summary api.UploadSummary
		var err error
		if apiFields != nil {
			summary, err = submitASCAPI(submitCtx, client, apiKey, apiFields, files, screenshots, artifactPath)
		} else {
			summary, err = submitASC(submitCtx, client, cookies, fields, files, screenshots, artifactPath)
		}
		if summary.Uploaded > 0 && len(summary.UploadedTorrents) > 0 && summary.UploadedTorrents[0].TorrentPath == "" {
			trackers.LogRegisteredTorrentUnavailable(req.Logger, "ASC")
		}
		return summary, err
	}, nil), nil
}

func blockedUploadPreview(req trackers.PreparationInput, preview api.TrackerDryRunEntry, reason string) (trackers.PreparedOperation, error) {
	if req.Intent == trackers.PreparationIntentUpload && req.ExecutionMode != api.WorkflowExecutionModeDebug {
		return trackers.PreparedOperation{}, fmt.Errorf("trackers: ASC %s", reason)
	}
	preview.Status = "blocked"
	preview.Message = reason
	return trackers.NewPreparedOperation(preview, nil, nil), nil
}

func buildUploadPreview(
	questionnaire *api.TrackerQuestionnaire,
	payload uploadPayload,
	name, description, torrentFile, coverURL string,
	paths []string,
	reason string,
) api.TrackerDryRunEntry {
	files := make([]api.TrackerDryRunFile, 0, 2+len(paths))
	files = append(files,
		api.TrackerDryRunFile{
			Field:   "torrent",
			Path:    torrentFile,
			Present: torrentFile != "",
		},
		api.TrackerDryRunFile{
			Field:   "cover",
			Path:    coverURL,
			Present: coverURL != "",
		},
	)
	for _, path := range paths {
		files = append(files, api.TrackerDryRunFile{
			Field:   screenshotField,
			Path:    path,
			Present: true,
		})
	}
	return standalone.BuildPreview(standalone.PreviewSpec{
		Tracker:          "ASC",
		BlockedReason:    reason,
		ReleaseName:      name,
		DescriptionGroup: "asc",
		Description:      description,
		Endpoint:         siteURL + ascUploadPath,
		Payload:          payload.previewFields(),
		Questionnaire:    questionnaire,
		Files:            files,
	})
}

func readUploadFiles(torrentFile string, files []api.TrackerDryRunFile, mediaInfo, discType string) ([]byte, []commonhttp.FileField, error) {
	torrentBytes, err := commonhttp.FileBytes(torrentFile)
	if err != nil {
		return nil, nil, errors.New("cannot read prepared torrent")
	}
	meta, err := metainfo.Load(bytes.NewReader(torrentBytes))
	if err != nil {
		return nil, nil, errors.New("invalid prepared torrent")
	}
	info, err := meta.UnmarshalInfo()
	if err != nil {
		return nil, nil, errors.New("invalid prepared torrent info")
	}
	if err := validateASCVideoNames(info, mediaInfo, discType); err != nil {
		return nil, nil, err
	}

	images := make([]commonhttp.FileField, 0, maxScreenshots)
	var screenshotErr error
	screenshotNumber := 0
	for i := range files {
		file := &files[i]
		if file.Field != screenshotField && file.Field != apiScreenshotField {
			continue
		}
		screenshotNumber++
		im, err := readScreenshot(file.Path)
		if err != nil {
			file.Present = !errors.Is(err, errMissingLocalImage)
			if screenshotErr == nil {
				screenshotErr = fmt.Errorf("screenshot %d: %w", screenshotNumber, err)
			}
			continue
		}
		images = append(images, im)
	}
	if screenshotErr != nil {
		return nil, nil, screenshotErr
	}
	return torrentBytes, images, nil
}

func applyAPIUploadPreview(preview *api.TrackerDryRunEntry, fields map[string][]string) {
	preview.Endpoint = siteURL + ascAPIUploadPath
	preview.Payload = make(map[string]string, len(fields)-2)
	for key, values := range fields {
		if key != "description" && key != "mediainfo" {
			preview.Payload[key] = strings.Join(values, ",")
		}
	}
	for i := range preview.Files {
		if preview.Files[i].Field == screenshotField {
			preview.Files[i].Field = apiScreenshotField
		}
	}
}
