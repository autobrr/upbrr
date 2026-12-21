// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerauth "github.com/autobrr/upbrr/internal/trackers/auth"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestASCAuthAcceptsIntegrationKeyAlone(t *testing.T) {
	t.Parallel()

	profile := Profile()
	keyed := config.TrackerConfig{APIKey: "synthetic-key"}
	for _, tc := range []struct {
		cfg  config.TrackerConfig
		want trackers.AuthRequirement
	}{
		{keyed, trackers.AuthRequirementAPIKey},
		{config.TrackerConfig{}, trackers.AuthRequirementStoredCookie},
	} {
		got := profile.AuthPolicy.ResolveRequirements(config.Config{}, tc.cfg)
		if len(got.Alternatives) != 1 || !slices.Equal(got.Alternatives[0].AllOf, []trackers.AuthRequirement{tc.want}) {
			t.Errorf("requirements with key=%t = %+v, want only %s", tc.cfg.APIKey != "", got.Alternatives, tc.want)
		}
	}
	if draft := profile.ConnectionProbe.DraftConfig(config.TrackerConfig{APIKey: "synthetic-key", Username: "synthetic"}); draft.APIKey != "synthetic-key" || draft.Username != "" {
		t.Error("the Settings check must receive only the draft integration key")
	}

	// No cookie store exists: the key alone must count as configured auth.
	registry := trackers.NewRegistry()
	if err := registry.Register(New()); err != nil {
		t.Fatal(err)
	}
	service := trackerauth.NewServiceWithRegistryAndLogger(config.Config{
		MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")},
		Trackers:     config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ASC": keyed}},
	}, registry, api.NopLogger{})
	status, err := service.Status(t.Context(), "ASC")
	if err != nil || !trackerauth.IsReadyStatus(status) {
		t.Fatalf("ASC with only an integration key: status=%+v err=%v", status, err)
	}

	// A canceled check proves the resolver went to the API instead of the missing cookies.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = resolveAuthSession(ctx, keyed, filepath.Join(t.TempDir(), "upbrr.db"), api.TrackerAuthLoginRequest{})
	failure, ok := errors.AsType[*trackers.AuthResolutionError](err)
	if !ok || failure.AuthRequired || !failure.Transient {
		t.Fatalf("ASC key check returned %v", err)
	}
}

func TestASCConnectionChecksIntegrationKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "accepted", status: http.StatusOK, body: `{"data":{"id":7,"name":"Synthetic"}}`, want: "success"},
		{name: "unknown key", status: http.StatusUnauthorized, want: "authentication_required"},
		{name: "requirements not met", status: http.StatusForbidden, want: "authentication_required"},
		{name: "no account", status: http.StatusOK, body: `{"data":{}}`, want: "unexpected_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: ascTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Host != siteHost || r.URL.Path != "/api/v1/me" {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer synthetic-key" || r.Header.Get("Cookie") != "" {
					t.Fatal("the key check must send the key and no session cookie")
				}
				w := httptest.NewRecorder()
				w.WriteHeader(tc.status)
				_, _ = w.WriteString(tc.body)
				return w.Result(), nil
			})}
			input := trackers.ConnectionProbeInput{
				Config:  config.TrackerConfig{APIKey: "synthetic-key"},
				Cookies: map[string]string{"amigos-share-club-session": "synthetic"},
			}
			if got := testConnection(t.Context(), input, client); got.Code != tc.want {
				t.Fatalf("connection check = %q (%s), want %q", got.Code, got.Message, tc.want)
			}
		})
	}
}
