// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/authmaterial/authfixture"
	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/cookies"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestBTRegistersRemoteSessionValidation(t *testing.T) {
	t.Parallel()
	resolve := New().AuthSessionResolver()
	if resolve == nil {
		t.Fatal("BT upload preflight has no session validator")
	}
	err := resolve(t.Context(), config.TrackerConfig{}, filepath.Join(t.TempDir(), "upbrr.db"), api.TrackerAuthLoginRequest{})
	if failure, ok := errors.AsType[*trackers.AuthResolutionError](err); !ok || !failure.AuthRequired || failure.Transient {
		t.Fatalf("missing BT cookies returned %v", err)
	}
}

func TestBTConnectionChecksStoredSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, location, body, want string
		status                     int
	}{
		{"protected form", "", `<input name="auth" value="synthetic">`, "success", http.StatusOK},
		{"login redirect", "/login.php?return=upload.php", "", "authentication_required", http.StatusFound},
		{"login form", "", `<input name="password" type="password">`, "authentication_required", http.StatusOK},
		{"unrelated redirect", "/maintenance.php?next=login.php", "", "unexpected_response", http.StatusFound},
		{"foreign redirect", "https://example.invalid/login.php", "", "unexpected_response", http.StatusFound},
		{"unavailable", "", "", "unavailable", http.StatusServiceUnavailable},
		{"forbidden", "", "", "access_denied", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if req.Method != http.MethodGet || req.URL.String() != uploadURL {
					t.Fatal("BT probe contacted an unexpected endpoint")
				}
				if cookie, err := req.Cookie("session"); err != nil || cookie.Value != "synthetic" {
					t.Fatal("BT probe did not use the selected session")
				}
				headers := make(http.Header)
				headers.Set("Location", tc.location)
				return &http.Response{
					StatusCode: tc.status,
					Header:     headers,
					Body:       io.NopCloser(strings.NewReader(tc.body)),
				}, nil
			})}
			input := trackers.ConnectionProbeInput{Cookies: map[string]string{"session": "synthetic"}}
			got := testConnection(t.Context(), input, client)
			if got.Code != tc.want || requests != 1 {
				t.Fatalf("probe code=%q, requests=%d; want %q and one request", got.Code, requests, tc.want)
			}

			dbPath := filepath.Join(t.TempDir(), "upbrr.db")
			authfixture.Write(t, dbPath)
			repo, err := db.OpenContext(t.Context(), dbPath)
			if err != nil {
				t.Fatal(err)
			}
			err = repo.MigrateContext(t.Context())
			if err := errors.Join(err, repo.Close()); err != nil {
				t.Fatal(err)
			}
			if err := cookies.SaveImportedTrackerCookieMap(t.Context(), dbPath, "BT", input.Cookies); err != nil {
				t.Fatal(err)
			}
			err = validateStoredSession(t.Context(), dbPath, client)
			switch tc.want {
			case "success":
				if err != nil {
					t.Fatalf("stored session returned %v", err)
				}
			default:
				failure, ok := errors.AsType[*trackers.AuthResolutionError](err)
				needsLogin := tc.want == "authentication_required"
				if !ok || failure.AuthRequired != needsLogin || failure.Transient == needsLogin || failure.ConfirmedInvalid {
					t.Fatalf("unexpected auth resolution for %q: %v", tc.want, err)
				}
			}
			if requests != 2 {
				t.Fatalf("session validation made %d requests, want one after the direct probe", requests-1)
			}
		})
	}
}
