// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/cookies"
	"github.com/autobrr/upbrr/internal/httpclient"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

const siteHost = "brasiltracker.org"

var authPattern = regexp.MustCompile(`name="auth"\s+value="([^"]+)"`)

func loadCookies(ctx context.Context, dbPath string) ([]*http.Cookie, error) {
	values, err := cookies.LoadTrackerHTTPCookies(ctx, dbPath, "BT", siteHost)
	if err != nil {
		return values, fmt.Errorf("trackers: BT load cookies: %w", err)
	}
	return values, nil
}

func resolveAuthSession(ctx context.Context, _ config.TrackerConfig, dbPath string, _ api.TrackerAuthLoginRequest) error {
	return validateStoredSession(ctx, dbPath, &http.Client{Timeout: httpclient.DefaultTimeout})
}

func validateStoredSession(ctx context.Context, dbPath string, client *http.Client) error {
	stored, err := loadCookies(ctx, dbPath)
	if errors.Is(err, cookies.ErrTrackerCookiesNotFound) || (err == nil && len(stored) == 0) {
		return &trackers.AuthResolutionError{Reason: "BT cookies missing", AuthRequired: true}
	}
	if err != nil {
		return errors.Join(&trackers.AuthResolutionError{Reason: "could not read BT cookies", Transient: true}, err)
	}
	values := make(map[string]string, len(stored))
	for _, cookie := range stored {
		values[cookie.Name] = cookie.Value
	}
	result := testConnection(ctx, trackers.ConnectionProbeInput{Cookies: values}, client)
	switch result.Code {
	case "success":
		return nil
	case "authentication_required":
		return &trackers.AuthResolutionError{Reason: result.Message, AuthRequired: true}
	default:
		return &trackers.AuthResolutionError{Reason: result.Message, Transient: true}
	}
}

func fetchAuth(ctx context.Context, cookies []*http.Cookie) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uploadURL, nil)
	if err != nil {
		return "", fmt.Errorf("trackers: BT auth token request build: %w", err)
	}
	req.Header.Set("User-Agent", "upbrr")
	commonhttp.ApplyCookies(req, cookies)
	resp, err := httpclient.New(httpclient.DefaultTimeout).Do(req)
	if err != nil {
		return "", fmt.Errorf("trackers: BT auth token request: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	match := authPattern.FindStringSubmatch(string(body))
	if len(match) < 2 {
		return "", errors.New("trackers: BT auth token not found")
	}
	return strings.TrimSpace(match[1]), nil
}
