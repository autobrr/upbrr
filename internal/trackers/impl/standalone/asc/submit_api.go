// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/upbrr/internal/httpclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	ascUploadPath      = "/torrents"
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
	if rejection := ascRejection(result, fields, attachments); rejection != nil {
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

// ascRejection returns a definite rejection, or nil when the outcome is not
// known to be a rejection.
func ascRejection(result commonhttp.UploadExecution, fields map[string][]string, files []commonhttp.FileField) error {
	switch {
	case !result.BodyComplete:
		return nil
	case result.StatusCode == http.StatusUnauthorized:
		return submission.NewError(submission.Rejected, fmt.Errorf("trackers: ASC rejected the upload (status %d)", result.StatusCode))
	case result.StatusCode == http.StatusUnprocessableEntity:
		invalid := ascInvalidFields(result.ProtocolBody, fields, files)
		if len(invalid) == 0 {
			return nil
		}
		return submission.NewError(submission.Rejected,
			fmt.Errorf("trackers: ASC rejected the upload (status %d): check %s", result.StatusCode, strings.Join(invalid, ", ")))
	default:
		return nil
	}
}

func ascInvalidFields(body []byte, fields map[string][]string, files []commonhttp.FileField) []string {
	var validation struct {
		Errors map[string][]string `json:"errors"`
	}
	if json.Unmarshal(body, &validation) != nil {
		return nil
	}

	// Report only fields from the multipart request, never error text or unexpected keys from ASC.
	invalid := make(map[string]struct{})
	for key, messages := range validation.Errors {
		if len(messages) == 0 {
			continue
		}
		field, index, indexed := strings.Cut(key, ".")
		if indexed {
			_, repeated := fields[field+"[]"]
			repeated = repeated || slices.ContainsFunc(files, func(file commonhttp.FileField) bool { return file.FieldName == field+"[]" })
			if _, err := strconv.ParseUint(index, 10, 64); repeated && err == nil {
				invalid[field] = struct{}{}
			}
			continue
		}
		_, scalar := fields[field]
		_, repeated := fields[field+"[]"]
		if scalar || repeated || slices.ContainsFunc(files, func(file commonhttp.FileField) bool {
			return file.FieldName == field || file.FieldName == field+"[]"
		}) {
			invalid[strings.TrimSuffix(field, "[]")] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(invalid))
}

func ascAcceptedUpload(id, registeredPath string) api.UploadSummary {
	// Client injection requires the exact registered torrent.
	return api.UploadSummary{
		Uploaded: 1,
		UploadedTorrents: []api.UploadedTorrent{{
			Tracker:     "ASC",
			TorrentID:   id,
			TorrentURL:  siteURL + ascUploadPath + "/" + id,
			TorrentPath: registeredPath,
		}},
	}
}
