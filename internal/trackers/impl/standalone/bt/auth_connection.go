// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"golang.org/x/net/html"

	"github.com/autobrr/upbrr/internal/connectiontest"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

// testConnection reads the protected form used by fetchAuth with the selected
// stored session. It does not submit the form or save returned cookies.
func testConnection(ctx context.Context, input trackers.ConnectionProbeInput, client *http.Client) api.ConnectionTestResult {
	if len(input.Cookies) == 0 {
		return api.ConnectionTestResult{Code: "missing_configuration", Message: "Import this tracker's browser cookies before testing its session."}
	}
	readClient := *client
	readClient.Jar = nil
	var loginRedirect bool
	readClient.CheckRedirect = func(next *http.Request, _ []*http.Request) error {
		loginRedirect = isBTLoginURL(next.URL.String())
		return http.ErrUseLastResponse
	}
	headers := connectiontest.CookieHeaders(input.Cookies)
	headers.Set("Accept", "text/html")
	body, failure := connectiontest.Request(ctx, &readClient, http.MethodGet, uploadURL, nil, headers)
	if loginRedirect {
		return btAuthenticationRequired()
	}
	if failure.Code != "" {
		return failure
	}
	lower := strings.ToLower(string(body))
	if strings.Contains(lower, "cf-chl-") || strings.Contains(lower, "challenge-platform") {
		return connectiontest.UnexpectedResponse()
	}
	node, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return connectiontest.UnexpectedResponse()
	}
	if hasBTLoginForm(node) {
		return btAuthenticationRequired()
	}
	match := authPattern.FindSubmatch(body)
	if len(match) < 2 || strings.TrimSpace(string(match[1])) == "" {
		return connectiontest.UnexpectedResponse()
	}
	return api.ConnectionTestResult{
		Code:    "success",
		Message: "The tracker returned its protected upload form using the stored browser session. No upload was attempted; announce credentials were not tested.",
	}
}

func btAuthenticationRequired() api.ConnectionTestResult {
	return api.ConnectionTestResult{
		Code:    "authentication_required",
		Message: "BrasilTracker requires authentication. Import a current browser session.",
	}
}

func isBTLoginURL(raw string) bool {
	return btResponseEndpoint(raw, "/login.php") != nil
}

func hasBTLoginForm(root *html.Node) bool {
	return findBTNode(root, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "input" &&
			strings.EqualFold(commonhttp.Attr(n, "type"), "password") &&
			strings.EqualFold(commonhttp.Attr(n, "name"), "password")
	}) != nil
}
