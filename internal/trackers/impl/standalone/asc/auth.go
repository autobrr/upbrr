// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/connectiontest"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	siteHost  = "amigos-share.club"
	siteURL   = "https://" + siteHost
	apiMePath = "/api/v1/me"
)

func resolveAuthSession(ctx context.Context, cfg config.TrackerConfig, _ string, _ api.TrackerAuthLoginRequest) error {
	key := strings.TrimSpace(cfg.APIKey)
	if key == "" {
		return &trackers.AuthResolutionError{Reason: "ASC integration key missing", AuthRequired: true}
	}
	return authResolution(connectiontest.Run(ctx, func(ctx context.Context, client *http.Client) api.ConnectionTestResult {
		return testAPIKey(ctx, client, key)
	}))
}

func authResolution(result api.ConnectionTestResult) error {
	switch result.Code {
	case "success":
		return nil
	case "authentication_required":
		return &trackers.AuthResolutionError{Reason: result.Message, AuthRequired: true}
	default:
		return &trackers.AuthResolutionError{Reason: result.Message, Transient: true}
	}
}

func testConnection(ctx context.Context, input trackers.ConnectionProbeInput, client *http.Client) api.ConnectionTestResult {
	key := strings.TrimSpace(input.Config.APIKey)
	if key == "" {
		return api.ConnectionTestResult{
			Code:    "missing_configuration",
			Message: "Enter an ASC integration key before testing.",
		}
	}
	return testAPIKey(ctx, client, key)
}

// testAPIKey reads the key's own account. A 403 means the account no longer
// meets the key's requirements, such as two-factor authentication.
func testAPIKey(ctx context.Context, client *http.Client, key string) api.ConnectionTestResult {
	body, failure := connectiontest.Request(ctx, client, http.MethodGet, siteURL+apiMePath, nil, apiHeaders(key))
	switch failure.Code {
	case "":
	case "authentication_required", "access_denied":
		return api.ConnectionTestResult{
			Code:    "authentication_required",
			Message: "ASC refused the integration key. Check it and its requirements under Configurações > Integrações.",
		}
	default:
		return failure
	}
	var payload struct {
		Data struct {
			ID int `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Data.ID <= 0 {
		return connectiontest.UnexpectedResponse()
	}
	return api.ConnectionTestResult{Code: "success", Message: "ASC accepted the integration key."}
}

func apiHeaders(key string) http.Header {
	return http.Header{
		"Accept":        {"application/json"},
		"Authorization": {"Bearer " + key},
		"User-Agent":    {userAgent},
	}
}
