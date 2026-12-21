// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/html"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/connectiontest"
	cookiepkg "github.com/autobrr/upbrr/internal/cookies"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	siteHost  = "amigos-share.club"
	siteURL   = "https://" + siteHost
	apiMePath = "/api/v1/me"
)

func loadSessionCookies(ctx context.Context, dbPath string) (map[string]string, error) {
	loaded, err := cookiepkg.LoadTrackerHTTPCookies(ctx, dbPath, sourceFlag, siteHost)
	if err != nil {
		return nil, fmt.Errorf("load ASC session cookies: %w", err)
	}
	cookies := make(map[string]string, len(loaded))
	for _, cookie := range loaded {
		cookies[cookie.Name] = cookie.Value
	}
	return cookies, nil
}

func ascXSRFToken(client *http.Client, target *url.URL) string {
	for _, cookie := range client.Jar.Cookies(target) {
		if cookie.Name == "XSRF-TOKEN" {
			value, err := url.QueryUnescape(cookie.Value)
			if err == nil {
				return strings.TrimSpace(value)
			}
			break
		}
	}
	return ""
}

func resolveAuthSession(ctx context.Context, cfg config.TrackerConfig, dbPath string, _ api.TrackerAuthLoginRequest) error {
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		return authResolution(connectiontest.Run(ctx, func(ctx context.Context, client *http.Client) api.ConnectionTestResult {
			return testAPIKey(ctx, client, key)
		}))
	}
	cookies, err := loadSessionCookies(ctx, dbPath)
	if errors.Is(err, cookiepkg.ErrTrackerCookiesNotFound) || (err == nil && len(cookies) == 0) {
		return &trackers.AuthResolutionError{Reason: "ASC cookies missing", AuthRequired: true}
	}
	if err != nil {
		return errors.Join(&trackers.AuthResolutionError{Reason: "could not read ASC cookies", Transient: true}, err)
	}
	return authResolution(connectiontest.Run(ctx, func(ctx context.Context, client *http.Client) api.ConnectionTestResult {
		return testConnection(ctx, trackers.ConnectionProbeInput{Cookies: cookies}, client)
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
	if key := strings.TrimSpace(input.Config.APIKey); key != "" {
		return testAPIKey(ctx, client, key)
	}
	if len(input.Cookies) == 0 {
		return api.ConnectionTestResult{
			Code:    "missing_configuration",
			Message: "Enter an ASC integration key or import a current ASC session cookie before testing.",
		}
	}
	page, failure := readPageData(ctx, client, input.Cookies, siteURL+"/dashboard")
	if failure.Code != "" {
		return failure
	}
	var payload struct {
		Props struct {
			Auth struct {
				User json.RawMessage `json:"user"`
			} `json:"auth"`
		} `json:"props"`
	}
	if err := json.Unmarshal([]byte(page), &payload); err != nil {
		return connectiontest.UnexpectedResponse()
	}
	if string(payload.Props.Auth.User) == "null" {
		return ascAuthenticationRequired()
	}
	var user struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal(payload.Props.Auth.User, &user); err != nil || user.ID <= 0 {
		return connectiontest.UnexpectedResponse()
	}
	return api.ConnectionTestResult{Code: "success", Message: "ASC returned its authenticated dashboard."}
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

func readPageData(ctx context.Context, client *http.Client, cookies map[string]string, endpoint string) (string, api.ConnectionTestResult) {
	readClient := *client
	readClient.Jar = nil
	var loginRedirect bool
	readClient.CheckRedirect = func(next *http.Request, _ []*http.Request) error {
		target := next.URL
		port := target.Port()
		loginRedirect = target.Scheme == "https" && strings.EqualFold(target.Hostname(), siteHost) &&
			target.User == nil && (port == "" || port == "443") && target.EscapedPath() == "/login"
		return http.ErrUseLastResponse
	}
	headers := connectiontest.CookieHeaders(cookies)
	headers.Set("Accept", "text/html")
	body, failure := connectiontest.Request(ctx, &readClient, http.MethodGet, endpoint, nil, headers)
	if loginRedirect {
		return "", ascAuthenticationRequired()
	}
	if failure.Code != "" {
		return "", failure
	}
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return "", connectiontest.UnexpectedResponse()
	}
	script := commonhttp.FirstNode(doc, func(node *html.Node) bool {
		return node.Type == html.ElementNode && node.Data == "script" &&
			commonhttp.Attr(node, "data-page") == "app" && commonhttp.Attr(node, "type") == "application/json"
	})
	if script == nil || script.FirstChild == nil {
		return "", connectiontest.UnexpectedResponse()
	}
	return script.FirstChild.Data, api.ConnectionTestResult{}
}

func ascAuthenticationRequired() api.ConnectionTestResult {
	return api.ConnectionTestResult{
		Code:    "authentication_required",
		Message: "ASC requires authentication. Import a current ASC session cookie.",
	}
}
