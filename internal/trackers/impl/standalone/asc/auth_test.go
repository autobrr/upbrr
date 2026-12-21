// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	trackerauth "github.com/autobrr/upbrr/internal/trackers/auth"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestASCAuthUsesOnlyTheIntegrationKey(t *testing.T) {
	t.Parallel()

	profile := Profile()
	keyed := config.TrackerConfig{APIKey: "synthetic-key"}
	if !profile.AuthCapability.RequiresAPIKey || profile.AuthCapability.SupportsCookieFile || profile.ConnectionProbe.StoredCookies {
		t.Fatalf("ASC must authenticate by integration key only: %+v", profile.AuthCapability)
	}
	if draft := profile.ConnectionProbe.DraftConfig(config.TrackerConfig{APIKey: "synthetic-key", Username: "synthetic"}); draft.APIKey != "synthetic-key" || draft.Username != "" {
		t.Error("the Settings check must receive only the draft integration key")
	}

	for _, tc := range []struct {
		cfg   config.TrackerConfig
		ready bool
	}{
		{keyed, true},
		{config.TrackerConfig{}, false},
	} {
		registry := trackers.NewRegistry()
		if err := registry.Register(New()); err != nil {
			t.Fatal(err)
		}
		service := trackerauth.NewServiceWithRegistryAndLogger(config.Config{
			MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")},
			Trackers:     config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ASC": tc.cfg}},
		}, registry, api.NopLogger{})
		status, err := service.Status(t.Context(), "ASC")
		if err != nil || trackerauth.IsReadyStatus(status) != tc.ready {
			t.Errorf("ASC auth with key=%t: status=%+v err=%v", tc.cfg.APIKey != "", status, err)
		}
	}

	// A canceled check proves the resolver went to the API with the key.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := resolveAuthSession(ctx, keyed, filepath.Join(t.TempDir(), "upbrr.db"), api.TrackerAuthLoginRequest{})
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
		{"accepted", http.StatusOK, `{"data":{"id":7,"name":"Synthetic"}}`, "success"},
		{"unknown key", http.StatusUnauthorized, "", "authentication_required"},
		{"requirements not met", http.StatusForbidden, "", "authentication_required"},
		{"no account", http.StatusOK, `{"data":{}}`, "unexpected_response"},
		{"no key", 0, "", "missing_configuration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: ascTestTransport(func(r *http.Request) (*http.Response, error) {
				if tc.status == 0 || r.Method != http.MethodGet || r.URL.Host != siteHost || r.URL.Path != "/api/v1/me" {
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
			input := trackers.ConnectionProbeInput{Config: config.TrackerConfig{APIKey: "synthetic-key"}}
			if tc.status == 0 {
				input.Config.APIKey = ""
			}
			if got := testConnection(t.Context(), input, client); got.Code != tc.want {
				t.Fatalf("connection check = %q (%s), want %q", got.Code, got.Message, tc.want)
			}
		})
	}
}
