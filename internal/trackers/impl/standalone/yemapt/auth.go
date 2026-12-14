// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/autobrr/upbrr/internal/connectiontest"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func testConnection(ctx context.Context, input trackers.ConnectionProbeInput, client *http.Client) api.ConnectionTestResult {
	key := strings.TrimSpace(input.Config.APIKey)
	if !connectiontest.CredentialPresent(key) {
		return api.ConnectionTestResult{Code: "missing_configuration", Message: "Enter the API Auth Key."}
	}
	body, failure := connectiontest.Request(ctx, client, http.MethodPost, baseURL+"/openApi/user/fetchBasicInfo.json", nil, http.Header{"Authorization": {key}})
	if failure.Code != "" {
		return failure
	}
	var profile struct {
		Success bool
		Data    struct{ ID int64 }
	}
	if json.Unmarshal(body, &profile) != nil || !profile.Success || profile.Data.ID <= 0 {
		return connectiontest.UnexpectedResponse()
	}
	return api.ConnectionTestResult{Code: "success", Message: "Account verified. Upload permissions were not tested."}
}
