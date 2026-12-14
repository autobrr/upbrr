// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/httpclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	ascAPIUploadPath   = "/api/v1/torrents"
	apiScreenshotField = "screenshots[]"
)

func submitASCAPI(
	ctx context.Context,
	client *http.Client,
	apiKey string,
	fields map[string][]string,
	files, screenshots []commonhttp.FileField,
	artifactPath string,
) (api.UploadSummary, error) {
	if client == nil || strings.TrimSpace(apiKey) == "" {
		return api.UploadSummary{}, submission.NewError(submission.NotSent, errors.New("trackers: ASC API upload requires an API key and HTTP client"))
	}
	attachments := make([]commonhttp.FileField, 0, len(files)+len(screenshots))
	attachments = append(attachments, files...)
	for _, screenshot := range screenshots {
		screenshot.FieldName = apiScreenshotField
		attachments = append(attachments, screenshot)
	}
	body, contentType, err := commonhttp.BuildMultipartPayloadMulti(fields, attachments)
	if err != nil {
		return api.UploadSummary{}, submission.NewError(submission.NotSent, fmt.Errorf("trackers: ASC API build upload: %w", err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, siteURL+ascAPIUploadPath, bytes.NewReader(body))
	if err != nil {
		return api.UploadSummary{}, submission.NewError(submission.NotSent, errors.New("trackers: ASC API could not build upload request"))
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+apiKey)
	transport := httpclient.CloneWithTimeout(client, httpclient.UploadTimeout)
	transport.Jar = nil
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	result, err := commonhttp.ExecuteUpload(transport, req, commonhttp.UploadExecutionOptions{Tracker: "ASC"})
	if err != nil && !result.BodyComplete {
		return api.UploadSummary{}, fmt.Errorf("trackers: ASC API submission outcome unknown: %w", err)
	}
	if rejection := ascRejection(result, "", fields, attachments); rejection != nil {
		return api.UploadSummary{}, rejection
	}
	// A 200 can repeat the receipt from a prior attempt. Require a positive ID
	// in either success response before recording acceptance.
	var receipt struct {
		ID          any
		DownloadURL string `json:"download_url"`
	}
	if result.BodyComplete && (result.StatusCode == http.StatusOK || result.StatusCode == http.StatusCreated) &&
		json.Unmarshal(result.ProtocolBody, &receipt) == nil {
		if id := commonhttp.PositiveTorrentID(receipt.ID); id != "" {
			acceptedAt := time.Now()
			registeredPath := downloadASCAPITorrent(ctx, transport, receipt.DownloadURL, artifactPath, files)
			summary := ascAcceptedUpload(id, registeredPath)
			summary.AcceptedAt = acceptedAt
			return summary, nil
		}
	}
	return api.UploadSummary{}, fmt.Errorf("trackers: ASC API upload outcome unknown (HTTP %d); check ASC before retrying", result.StatusCode)
}

func downloadASCAPITorrent(ctx context.Context, client *http.Client, signedURL, artifactPath string, files []commonhttp.FileField) string {
	if signedURL == "" || artifactPath == "" {
		return ""
	}
	target, err := url.Parse(signedURL)
	if err != nil || target.Scheme != "https" || !strings.EqualFold(target.Hostname(), siteHost) ||
		(target.Port() != "" && target.Port() != "443") || target.User != nil || target.Fragment != "" {
		return ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", userAgent)
	for _, file := range files {
		if file.FieldName == "torrent" && trackers.DownloadMatchingRegisteredTorrent(ctx, client, req, artifactPath, file.Content) == nil {
			return artifactPath
		}
	}
	return ""
}
