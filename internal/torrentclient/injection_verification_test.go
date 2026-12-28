// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"github.com/autobrr/go-torrent/metainfo"
	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestVerifiedQbitInjectionRejectsUnverifiableArtifactBeforeClientIO(t *testing.T) {
	t.Parallel()
	for _, artifact := range []string{"URL only", "invalid metainfo", "v2 only"} {
		t.Run(artifact, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(server.Close)
			torrent := api.TorrentResult{URL: "https://registered.example/download", VerifyInjection: true}
			if artifact != "URL only" {
				torrent.Path = filepath.Join(t.TempDir(), "registered.torrent")
				payload := []byte("invalid torrent")
				if artifact == "v2 only" {
					payload = []byte("d4:infod12:meta versioni2e4:name1:x12:piece lengthi16384eee")
				}
				if err := os.WriteFile(torrent.Path, payload, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			service := NewService(config.Config{TorrentClients: map[string]config.TorrentClientConfig{
				"qbit": {Type: "qbit", URL: server.URL},
			}}, nil)
			if err := service.Inject(t.Context(), api.ClientSubject{}, torrent); err == nil || requests.Load() != 0 {
				t.Fatalf("unverifiable injection error=%v client requests=%d", err, requests.Load())
			}
		})
	}
}

func TestVerifiedQbitInjectionStagesOnlyForAnAdd(t *testing.T) {
	t.Parallel()
	outcomes := []string{
		"already installed", "fresh add", "unconfirmed add", "expired session",
		"expired session without version", "expired session with invalid version", "refresh login failed", "canceled after staging",
	}
	for _, outcome := range outcomes {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			injectCtx, cancelInject := context.WithCancel(t.Context())
			defer cancelInject()
			root := t.TempDir()
			source := filepath.Join(root, "Example.Release.2026.mkv")
			if err := os.WriteFile(source, []byte("synthetic media"), 0o600); err != nil {
				t.Fatal(err)
			}
			torrentPath := filepath.Join(root, "registered.torrent")
			writeQbitTestTorrentForSource(t, torrentPath, source)
			meta, err := metainfo.LoadFromFile(torrentPath)
			if err != nil {
				t.Fatal(err)
			}
			var adds atomic.Int32
			var logins atomic.Int32
			var sessions atomic.Int32
			var liveSID atomic.Value
			var addSavePath atomic.Value
			var addHashForm atomic.Value
			sessionLive := func(r *http.Request) bool {
				cookie, cookieErr := r.Cookie("SID")
				current, _ := liveSID.Load().(string)
				return cookieErr == nil && current != "" && cookie.Value == current
			}
			versionFallback := outcome == "expired session without version" || outcome == "expired session with invalid version"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// A reverse proxy fallback can mask the expired session.
				if r.URL.Path == "/api/v2/app/webapiVersion" && versionFallback {
					if outcome == "expired session without version" {
						w.WriteHeader(http.StatusNotFound)
					} else {
						_, _ = w.Write([]byte("version unavailable"))
					}
					return
				}
				if r.URL.Path != "/api/v2/auth/login" && !sessionLive(r) {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				switch r.URL.Path {
				case "/api/v2/auth/login":
					// Mirror qBittorrent 5.2+: a live SID gets 204 without a cookie,
					// a new session gets 204 with one, and a rejected login gets 401.
					if logins.Add(1) > 1 && outcome == "refresh login failed" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					if !sessionLive(r) {
						value := "fixture-session-" + strconv.Itoa(int(sessions.Add(1)))
						liveSID.Store(value)
						http.SetCookie(w, &http.Cookie{
							Name:  "SID",
							Value: value,
							Path:  "/",
						})
					}
					w.WriteHeader(http.StatusNoContent)
				case "/api/v2/torrents/info":
					switch {
					case adds.Load() > 0 && outcome == "unconfirmed add":
						w.WriteHeader(http.StatusServiceUnavailable)
					case adds.Load() > 0 || outcome == "already installed":
						_ = json.NewEncoder(w).Encode([]map[string]string{{"hash": meta.HashInfoBytes().HexString()}})
					default:
						if strings.HasPrefix(outcome, "expired session") || outcome == "refresh login failed" {
							// The session expires while links are staged.
							liveSID.Store("")
						}
						_, _ = w.Write([]byte("[]"))
					}
				case "/api/v2/app/preferences":
					_, _ = w.Write([]byte(`{"torrent_content_layout":"Original"}`))
				case "/api/v2/app/webapiVersion":
					if outcome == "already installed" {
						t.Error("unexpected version probe without an attempted add")
					}
					if outcome == "canceled after staging" {
						// The upload is canceled after staging, while the probe is in flight.
						cancelInject()
						select {
						case <-r.Context().Done():
						case <-t.Context().Done():
						}
						return
					}
					_, _ = w.Write([]byte("2.16.0"))
				case "/api/v2/torrents/add":
					if err := r.ParseMultipartForm(1 << 20); err != nil {
						t.Errorf("parse add form: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					defer func() { _ = r.MultipartForm.RemoveAll() }()
					addSavePath.Store(r.FormValue("savepath"))
					addHashForm.Store("seedMode=" + r.FormValue("seedMode") + " skip_checking=" + r.FormValue("skip_checking"))
					adds.Add(1)
					if outcome == "fresh add" {
						w.WriteHeader(http.StatusConflict)
						return
					}
					_, _ = w.Write([]byte("Ok."))
				default:
					t.Errorf("unexpected client request: %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			linkRoot := t.TempDir()
			// Existing client data must survive reuse and uncertain add outcomes.
			retained := filepath.Join(linkRoot, "retained.mkv")
			if err := os.WriteFile(retained, []byte("existing data"), 0o600); err != nil {
				t.Fatal(err)
			}
			service := NewService(config.Config{
				Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ALPHA": {LinkDirName: "alpha"}}},
				TorrentClients: map[string]config.TorrentClientConfig{"qbit": {
					Type:         "qbit",
					URL:          server.URL,
					Username:     "fixture",
					Password:     "fixture-password",
					Linking:      "hardlink",
					LinkedFolder: config.StringList{linkRoot},
				}},
			}, nil)
			logger := &captureLogger{}
			ctx := logging.WithOperationLogger(injectCtx, logger)
			err = service.Inject(ctx, api.ClientSubject{SourcePath: source, FileList: []string{source}},
				api.TorrentResult{
					Path:            torrentPath,
					Tracker:         "ALPHA",
					VerifyInjection: true,
				})
			logs := strings.Join(logger.debug, "\n")
			switch outcome {
			case "already installed":
				if !strings.Contains(logs, "state=reused") || strings.Contains(logs, "qbit add response") {
					t.Fatalf("reuse diagnostics = %s", logs)
				}
			case "fresh add":
				if !strings.Contains(logs, "qbit add response client=qbit tracker=ALPHA error=") ||
					!strings.Contains(logs, "conflicts detected") || !strings.Contains(logs, "state=verified") {
					t.Fatalf("verified add diagnostics = %s", logs)
				}
			case "unconfirmed add":
				if !strings.Contains(logs, "state=unconfirmed") {
					t.Fatalf("unconfirmed add diagnostics = %s", logs)
				}
			}
			switch {
			case outcome == "unconfirmed add":
				if !errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
					t.Fatalf("unconfirmed injection = %v", err)
				}
			case outcome == "refresh login failed":
				// A rejected re-login stops before the add, so the outcome is known.
				if !errors.Is(err, errQbitLoginRejected) || errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
					t.Fatalf("refresh login failure = %v", err)
				}
			case outcome == "canceled after staging":
				// No add reached the client, so cancellation must not block a retry.
				if !errors.Is(err, context.Canceled) || errors.Is(err, api.ErrReleaseWorkflowEffectOutcomeUnknown) {
					t.Fatalf("canceled injection = %v", err)
				}
			case err != nil:
				t.Fatal(err)
			}
			linked := filepath.Join(linkRoot, "alpha", filepath.Base(source))
			_, statErr := os.Stat(linked)
			switch outcome {
			case "already installed":
				if adds.Load() != 0 || !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("installed reuse created staging or sent an add: adds=%d staging=%v", adds.Load(), statErr)
				}
			case "refresh login failed", "canceled after staging":
				if adds.Load() != 0 || statErr != nil {
					t.Fatalf("failure before the add lost staging or sent an add: adds=%d staging=%v", adds.Load(), statErr)
				}
			default:
				if adds.Load() != 1 || statErr != nil {
					t.Fatalf("new add lost staging: adds=%d staging=%v", adds.Load(), statErr)
				}
			}
			// A live session is reused; only a session that expired during
			// staging logs in again, and a rejected re-login is not repeated
			// toward the ban threshold.
			wantLogins := int32(1)
			if strings.HasPrefix(outcome, "expired session") || outcome == "refresh login failed" {
				wantLogins = 2
			}
			if logins.Load() != wantLogins {
				t.Fatalf("qbit logins = %d, want %d", logins.Load(), wantLogins)
			}
			if outcome == "fresh add" || outcome == "expired session" {
				gotSavePath, _ := addSavePath.Load().(string)
				wantSavePath := filepath.ToSlash(filepath.Join(linkRoot, "alpha")) + "/"
				if gotSavePath != wantSavePath {
					t.Fatalf("fresh add savepath = %q, want %q", gotSavePath, wantSavePath)
				}
				// Session recovery must not demote a WebAPI 2.16+ add to the legacy form.
				if gotHashForm, _ := addHashForm.Load().(string); gotHashForm != "seedMode=true skip_checking=" {
					t.Fatalf("fresh add hash-check form = %q", gotHashForm)
				}
			}
			// An unknown version keeps the legacy form on a refreshed session.
			if gotHashForm, _ := addHashForm.Load().(string); versionFallback && gotHashForm != "seedMode= skip_checking=true" {
				t.Fatalf("unknown-version add hash-check form = %q", gotHashForm)
			}
			if payload, err := os.ReadFile(retained); err != nil || string(payload) != "existing data" {
				t.Fatalf("existing client data changed: %v", err)
			}
		})
	}
}

func TestUnverifiedQbitInjectionRecoversSessionExpiredDuringStaging(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	source := filepath.Join(root, "Example.Release.2026.mkv")
	if err := os.WriteFile(source, []byte("synthetic media"), 0o600); err != nil {
		t.Fatal(err)
	}
	torrentPath := filepath.Join(root, "sample.torrent")
	writeQbitTestTorrentForSource(t, torrentPath, source)

	var logins atomic.Int32
	var liveSID atomic.Value
	var addForm atomic.Value
	sessionLive := func(r *http.Request) bool {
		cookie, err := r.Cookie("SID")
		current, _ := liveSID.Load().(string)
		return err == nil && current != "" && cookie.Value == current
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/auth/login" && !sessionLive(r) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/api/v2/auth/login":
			value := "fixture-session-" + strconv.Itoa(int(logins.Add(1)))
			liveSID.Store(value)
			http.SetCookie(w, &http.Cookie{
				Name:  "SID",
				Value: value,
				Path:  "/",
			})
			w.WriteHeader(http.StatusNoContent)
		case "/api/v2/app/preferences":
			_, _ = w.Write([]byte(`{"torrent_content_layout":"Original"}`))
			// Simulate the session expiring while links are staged after prefs.
			liveSID.Store("")
		case "/api/v2/app/webapiVersion":
			_, _ = w.Write([]byte("2.16.0"))
		case "/api/v2/torrents/add":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse add form: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			defer func() { _ = r.MultipartForm.RemoveAll() }()
			addForm.Store("seedMode=" + r.FormValue("seedMode") + " skip_checking=" + r.FormValue("skip_checking"))
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	linkRoot := t.TempDir()
	service := NewService(config.Config{
		Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ALPHA": {LinkDirName: "alpha"}}},
		TorrentClients: map[string]config.TorrentClientConfig{"qbit": {
			Type:         "qbit",
			URL:          server.URL,
			Username:     "fixture",
			Password:     "fixture-password",
			Linking:      "hardlink",
			LinkedFolder: config.StringList{linkRoot},
		}},
	}, nil)
	if err := service.Inject(context.Background(), api.ClientSubject{SourcePath: source, FileList: []string{source}},
		api.TorrentResult{Path: torrentPath, Tracker: "ALPHA"}); err != nil {
		t.Fatalf("inject: %v", err)
	}
	if logins.Load() != 2 {
		t.Fatalf("qbit logins = %d, want 2", logins.Load())
	}
	if got, _ := addForm.Load().(string); got != "seedMode=true skip_checking=" {
		t.Fatalf("add form = %q, want seedMode=true skip_checking=", got)
	}
	if _, err := os.Stat(filepath.Join(linkRoot, "alpha", filepath.Base(source))); err != nil {
		t.Fatalf("staged link missing after recovery: %v", err)
	}
}

// After link staging, the version probe meets an expired session first. A
// re-login that the probe deadline cuts short must still finish so the add
// keeps seedMode; a version endpoint that stalls after a prompt re-login must
// fall back to the legacy form within the probe deadline; and a rejected
// re-login must stop without more failed logins toward the ban threshold.
func TestQbitWebAPIVersionAfterSessionExpiry(t *testing.T) {
	t.Parallel()
	for _, relogin := range []string{"cut short", "version stalls", "legacy rejected", "IP banned"} {
		t.Run(relogin, func(t *testing.T) {
			t.Parallel()
			var serverLogins atomic.Int32
			var liveSID atomic.Value
			stall := func(r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-t.Context().Done():
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				cookie, cookieErr := r.Cookie("SID")
				current, _ := liveSID.Load().(string)
				live := cookieErr == nil && current != "" && cookie.Value == current
				switch {
				case r.URL.Path == "/api/v2/auth/login":
					login := serverLogins.Add(1)
					switch {
					case login == 2 && relogin == "cut short":
						// Outlast the probe deadline.
						stall(r)
						return
					case login == 2 && relogin == "legacy rejected":
						_, _ = w.Write([]byte("Fails."))
						return
					case login == 2 && relogin == "IP banned":
						w.WriteHeader(http.StatusForbidden)
						return
					}
					value := "fixture-session-" + strconv.Itoa(int(login))
					liveSID.Store(value)
					http.SetCookie(w, &http.Cookie{
						Name:  "SID",
						Value: value,
						Path:  "/",
					})
					w.WriteHeader(http.StatusNoContent)
				case !live:
					w.WriteHeader(http.StatusForbidden)
				case r.URL.Path == "/api/v2/app/webapiVersion" && relogin == "version stalls":
					stall(r)
				case r.URL.Path == "/api/v2/app/webapiVersion":
					_, _ = w.Write([]byte("2.16.0"))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)

			qbit := qbittorrent.NewClient(qbitInjectClientConfig(server.URL, "fixture", "fixture-password", config.TorrentClientConfig{Type: "qbit"}))
			qbitHTTP := qbit.GetHTTPClient()
			var clientLogins qbitLoginTracker
			qbitHTTP.Transport = qbitLoginValidatingTransport{base: qbitHTTP.Transport, logins: &clientLogins}
			if err := qbit.LoginCtx(t.Context()); err != nil {
				t.Fatal(err)
			}
			liveSID.Store("")

			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			version, err := qbitWebAPIVersion(ctx, 200*time.Millisecond, qbit, &clientLogins, true)
			switch relogin {
			case "cut short":
				if err != nil || version != "2.16.0" || serverLogins.Load() != 3 {
					t.Fatalf("probe after cut-short re-login: version=%q logins=%d err=%v", version, serverLogins.Load(), err)
				}
			case "version stalls":
				if err != nil || version != "" || serverLogins.Load() != 2 {
					t.Fatalf("probe with stalled version: version=%q logins=%d err=%v", version, serverLogins.Load(), err)
				}
				if err := ctx.Err(); err != nil {
					t.Fatalf("stalled probe exhausted the add context: %v", err)
				}
			default:
				if !errors.Is(err, errQbitLoginRejected) || serverLogins.Load() != 2 {
					t.Fatalf("probe after rejected re-login: logins=%d err=%v", serverLogins.Load(), err)
				}
				if relogin == "IP banned" && !errors.Is(err, qbittorrent.ErrIPBanned) {
					t.Fatalf("probe lost the IP-ban cause: %v", err)
				}
			}
		})
	}
}
