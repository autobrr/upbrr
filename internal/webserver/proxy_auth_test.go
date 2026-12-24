// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/authmaterial"
)

const proxyAuthTestSecret = "0123456789abcdef0123456789abcdef0123456789abcdef"

func proxyAuthTestEnv(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func newProxyAuthTestServer(t *testing.T, logoutURL string) *Server {
	t.Helper()

	server := newAuthTestServer(t, filepath.Join(t.TempDir(), "state", "db.sqlite"))
	body := `{"username":"admin","password":"very-secure-password","retainLogin":false}`
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/bootstrap", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Host = "127.0.0.1:7480"
	req.RemoteAddr = "127.0.0.1:5000"
	recorder := httptest.NewRecorder()
	server.handleBootstrap(recorder, req, session{})
	if recorder.Code != http.StatusOK {
		t.Fatalf("handleBootstrap returned %d", recorder.Code)
	}
	server.proxyAuth = proxyAuthFromEnv(proxyAuthTestEnv(map[string]string{
		"UPBRR_WEB_PROXY_AUTH_SECRET":     proxyAuthTestSecret,
		"UPBRR_WEB_PROXY_AUTH_USERS":      "Alice, bob",
		"UPBRR_WEB_PROXY_AUTH_LOGOUT_URL": logoutURL,
	}))
	if server.proxyAuth == nil {
		t.Fatal("proxyAuthFromEnv returned nil for a complete configuration")
	}
	return server
}

func proxyAuthStatus(t *testing.T, server *Server, headers map[string]string, cookies ...*http.Cookie) (map[string]any, []*http.Cookie) {
	t.Helper()

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/auth/status", nil)
	req.Host = "upbrr.example.test"
	req.RemoteAddr = "172.16.0.2:40000"
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	server.handleAuthStatus(recorder, req, session{})
	if recorder.Code != http.StatusOK {
		t.Fatalf("handleAuthStatus returned %d", recorder.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return payload, recorder.Result().Cookies()
}

func TestProxyAuthFromEnvIsOffUnlessSecretAndUsersAreSet(t *testing.T) {
	cases := map[string]map[string]string{
		"nothing":      {},
		"short secret": {"UPBRR_WEB_PROXY_AUTH_SECRET": "short", "UPBRR_WEB_PROXY_AUTH_USERS": "alice"},
		"no users":     {"UPBRR_WEB_PROXY_AUTH_SECRET": proxyAuthTestSecret, "UPBRR_WEB_PROXY_AUTH_USERS": " , "},
	}
	for name, env := range cases {
		if cfg := proxyAuthFromEnv(proxyAuthTestEnv(env)); cfg != nil {
			t.Errorf("%s: expected the feature to be off", name)
		}
	}
}

func TestProxyAuthVerify(t *testing.T) {
	cfg := proxyAuthFromEnv(proxyAuthTestEnv(map[string]string{
		"UPBRR_WEB_PROXY_AUTH_SECRET": proxyAuthTestSecret,
		"UPBRR_WEB_PROXY_AUTH_USERS":  "Alice, bob",
	}))
	cases := []struct {
		name    string
		headers map[string]string
		wantOK  bool
	}{
		{"allowed user, right secret, case-insensitive", map[string]string{proxyAuthSecretHeader: proxyAuthTestSecret, "X-Authentik-Username": "ALICE"}, true},
		{"username without the secret", map[string]string{"X-Authentik-Username": "alice"}, false},
		{"wrong secret", map[string]string{proxyAuthSecretHeader: strings.Repeat("x", 48), "X-Authentik-Username": "alice"}, false},
		{"secret without a user", map[string]string{proxyAuthSecretHeader: proxyAuthTestSecret}, false},
		{"user not on the list", map[string]string{proxyAuthSecretHeader: proxyAuthTestSecret, "X-Authentik-Username": "mallory"}, false},
	}
	for _, tc := range cases {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		for name, value := range tc.headers {
			req.Header.Set(name, value)
		}
		if ok := cfg.verify(req); ok != tc.wantOK {
			t.Errorf("%s: verify ok = %v, want %v", tc.name, ok, tc.wantOK)
		}
	}
}

func TestProxyAuthStatusMintsSessionForAllowedUser(t *testing.T) {
	server := newProxyAuthTestServer(t, "")

	payload, cookies := proxyAuthStatus(t, server, map[string]string{
		proxyAuthSecretHeader:  proxyAuthTestSecret,
		"X-Authentik-Username": "alice",
	})
	if payload["authenticated"] != true {
		t.Fatalf("authenticated = %v, want true", payload["authenticated"])
	}
	// The session belongs to the app's own account, not to the proxy username.
	if payload["username"] != "admin" {
		t.Fatalf("username = %v, want admin", payload["username"])
	}
	if token, _ := payload["csrfToken"].(string); token == "" {
		t.Fatal("expected a CSRF token for the minted session")
	}
	var sessionCookie *http.Cookie
	for _, cookie := range cookies {
		if cookie.Name == sessionCookieName {
			sessionCookie = cookie
		}
	}
	if sessionCookie == nil || sessionCookie.Value == "" {
		t.Fatal("expected a session cookie")
	}
	if _, ok := server.sessions.Get(sessionCookie.Value); !ok {
		t.Fatal("the session cookie does not name a live session")
	}
}

func TestProxyAuthStatusRefusesWithoutTheSecret(t *testing.T) {
	server := newProxyAuthTestServer(t, "")

	payload, cookies := proxyAuthStatus(t, server, map[string]string{"X-Authentik-Username": "alice"})
	if payload["authenticated"] != false {
		t.Fatalf("authenticated = %v, want false", payload["authenticated"])
	}
	if len(cookies) != 0 {
		t.Fatalf("expected no cookie, got %d", len(cookies))
	}
}

func TestProxyAuthLogoutReturnsProxySignOutAddress(t *testing.T) {
	server := newProxyAuthTestServer(t, "/outpost.goauthentik.io/sign_out")
	current, err := server.sessions.Create("admin", false)
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
	recorder := httptest.NewRecorder()
	server.handleLogout(recorder, req, current)

	if recorder.Code != http.StatusOK {
		t.Fatalf("handleLogout returned %d", recorder.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode logout: %v", err)
	}
	if payload["redirect"] != "/outpost.goauthentik.io/sign_out" {
		t.Fatalf("redirect = %v", payload["redirect"])
	}
}

func TestProxyAuthLogoutWithoutAddressKeepsTheLoginFormUp(t *testing.T) {
	server := newProxyAuthTestServer(t, "")
	current, err := server.sessions.Create("admin", false)
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
	recorder := httptest.NewRecorder()
	server.handleLogout(recorder, req, current)

	var marker *http.Cookie
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == proxyAuthSignedOutCookie {
			marker = cookie
		}
	}
	if marker == nil {
		t.Fatal("expected the signed-out marker cookie")
	}
	payload, _ := proxyAuthStatus(t, server, map[string]string{
		proxyAuthSecretHeader:  proxyAuthTestSecret,
		"X-Authentik-Username": "alice",
	}, marker)
	if payload["authenticated"] != false {
		t.Fatalf("authenticated = %v, want false right after Logout", payload["authenticated"])
	}
}

func TestProxyAuthDoesNotReplaceASessionEndedByLogout(t *testing.T) {
	// A status call from another tab can still be in flight, carrying the old
	// cookie and no marker, when Logout ends the session.
	for _, logoutURL := range []string{"", "/outpost.goauthentik.io/sign_out"} {
		server := newProxyAuthTestServer(t, logoutURL)
		current, err := server.sessions.Create("admin", false)
		if err != nil {
			t.Fatalf("Create session: %v", err)
		}
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
		recorder := httptest.NewRecorder()
		server.handleLogout(recorder, req, current)
		if recorder.Code != http.StatusOK {
			t.Fatalf("handleLogout returned %d", recorder.Code)
		}

		headers := map[string]string{
			proxyAuthSecretHeader:  proxyAuthTestSecret,
			"X-Authentik-Username": "alice",
		}
		payload, cookies := proxyAuthStatus(t, server, headers, &http.Cookie{Name: sessionCookieName, Value: current.ID})
		if payload["authenticated"] != false {
			t.Fatalf("logout address %q: a request with the ended session's cookie was signed in again", logoutURL)
		}
		if len(cookies) != 0 {
			t.Fatalf("logout address %q: expected no cookie, got %d", logoutURL, len(cookies))
		}
	}
}

func TestProxyAuthStatusDuringLogoutNeverMints(t *testing.T) {
	// A status call from another tab lands while Logout is ending the session
	// it carries. The hook holds Logout at that point: the session is recorded
	// as ended and not yet deleted. Recording it after the delete would leave a
	// moment where the call finds neither and is given a new session.
	server := newProxyAuthTestServer(t, "")
	current, err := server.sessions.Create("admin", false)
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	headers := map[string]string{
		proxyAuthSecretHeader:  proxyAuthTestSecret,
		"X-Authentik-Username": "alice",
	}
	replaced := 0
	hookRan := false
	server.logoutRecordedHook = func() {
		hookRan = true
		_, cookies := proxyAuthStatus(t, server, headers, &http.Cookie{Name: sessionCookieName, Value: current.ID})
		for _, cookie := range cookies {
			if cookie.Name == sessionCookieName && cookie.Value != "" && cookie.Value != current.ID {
				replaced++
			}
		}
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
	recorder := httptest.NewRecorder()
	server.handleLogout(recorder, req, current)
	server.logoutRecordedHook = nil

	if !hookRan {
		t.Fatal("Logout did not reach the point between recording and deleting the session")
	}
	if replaced != 0 {
		t.Fatal("a status call during Logout was given a new session")
	}
	// And once Logout has finished, the same call is still refused.
	payload, cookies := proxyAuthStatus(t, server, headers, &http.Cookie{Name: sessionCookieName, Value: current.ID})
	if payload["authenticated"] != false || len(cookies) != 0 {
		t.Fatal("a status call after Logout was signed in with the ended session's cookie")
	}
}

func TestProxyAuthLogoutCanBeRepeatedAfterALostResponse(t *testing.T) {
	server := newProxyAuthTestServer(t, "/outpost.goauthentik.io/sign_out")
	handler := server.proxyAuthLogoutRetry(server.requireSession(server.handleLogout))
	current, err := server.sessions.Create("admin", false)
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	logout := func(sessionID string, withToken bool) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
		req.Host = "upbrr.example.test"
		req.RemoteAddr = "172.16.0.2:40000"
		req.Header.Set("Origin", "http://upbrr.example.test")
		if withToken {
			req.Header.Set("X-Csrf-Token", current.CSRFToken)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionID})
		recorder := httptest.NewRecorder()
		handler(recorder, req)
		return recorder
	}
	if first := logout(current.ID, true); first.Code != http.StatusOK {
		t.Fatalf("first Logout returned %d", first.Code)
	}
	// The browser never saw that answer and asks again with the same cookie.
	second := logout(current.ID, true)
	if second.Code != http.StatusOK {
		t.Fatalf("repeated Logout returned %d", second.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(second.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode repeated logout: %v", err)
	}
	if payload["redirect"] != "/outpost.goauthentik.io/sign_out" {
		t.Fatal("repeated Logout did not return the proxy sign-out address")
	}
	// A cookie that Logout never ended gets the ordinary refusal.
	if other := logout("no-such-session", false); other.Code != http.StatusUnauthorized {
		t.Fatalf("Logout with an unknown session returned %d", other.Code)
	}
}

func TestProxyAuthLogoutRetryStillEndsALiveSession(t *testing.T) {
	// Logout records the session before deleting it, and the delete can fail
	// and leave the session live. The repeated Logout must then run the normal
	// handler, checks included, and end the session.
	server := newProxyAuthTestServer(t, "/outpost.goauthentik.io/sign_out")
	handler := server.proxyAuthLogoutRetry(server.requireSession(server.handleLogout))
	current, err := server.sessions.Create("admin", false)
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	server.proxyAuth.rememberSignedOut(current.ID)

	logout := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/auth/logout", nil)
		req.Host = "upbrr.example.test"
		req.RemoteAddr = "172.16.0.2:40000"
		req.Header.Set("Origin", "http://upbrr.example.test")
		if token != "" {
			req.Header.Set("X-Csrf-Token", token)
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: current.ID})
		recorder := httptest.NewRecorder()
		handler(recorder, req)
		return recorder
	}
	if unchecked := logout(""); unchecked.Code == http.StatusOK {
		t.Fatal("a repeated Logout for a live session skipped the normal checks")
	}
	if _, live := server.sessions.Get(current.ID); !live {
		t.Fatal("the refused Logout must leave the session as it was")
	}
	if checked := logout(current.CSRFToken); checked.Code != http.StatusOK {
		t.Fatalf("repeated Logout returned %d", checked.Code)
	}
	if _, live := server.sessions.Get(current.ID); live {
		t.Fatal("the repeated Logout returned success and left the session live")
	}
}

func TestProxyAuthLeavesAnEndedSessionToTheRefreshCall(t *testing.T) {
	server := newProxyAuthTestServer(t, "")
	headers := map[string]string{
		proxyAuthSecretHeader:  proxyAuthTestSecret,
		"X-Authentik-Username": "alice",
		proxyAuthRefreshHeader: "1",
	}
	// An expired or unknown session cookie on the Web UI's refresh call.
	payload, cookies := proxyAuthStatus(t, server, headers, &http.Cookie{Name: sessionCookieName, Value: "no-such-session"})
	if payload["authenticated"] != false {
		t.Fatal("the refresh call must report the ended session, not mint a new one")
	}
	if len(cookies) != 0 {
		t.Fatalf("expected no cookie, got %d", len(cookies))
	}

	// The next page load, without the refresh header, signs in again.
	delete(headers, proxyAuthRefreshHeader)
	payload, _ = proxyAuthStatus(t, server, headers, &http.Cookie{Name: sessionCookieName, Value: "no-such-session"})
	if payload["authenticated"] != true {
		t.Fatal("a page load after the session ended should sign in through the proxy")
	}
}

func TestProxyAuthBoundsSessionsForAClientThatDropsItsCookie(t *testing.T) {
	server := newProxyAuthTestServer(t, "")
	headers := map[string]string{
		proxyAuthSecretHeader:  proxyAuthTestSecret,
		"X-Authentik-Username": "alice",
	}
	const extra = 3
	issued := make([]string, 0, proxyAuthMaxSessions+extra)
	for attempt := 1; attempt <= proxyAuthMaxSessions+extra; attempt++ {
		payload, cookies := proxyAuthStatus(t, server, headers)
		if payload["authenticated"] != true {
			t.Fatalf("status call %d should have been signed in", attempt)
		}
		for _, cookie := range cookies {
			if cookie.Name == sessionCookieName {
				issued = append(issued, cookie.Value)
			}
		}
	}
	if len(issued) != proxyAuthMaxSessions+extra {
		t.Fatalf("expected %d session cookies, got %d", proxyAuthMaxSessions+extra, len(issued))
	}
	live := 0
	for index, id := range issued {
		_, found := server.sessions.Get(id)
		if found {
			live++
		}
		if index < extra && found {
			t.Fatalf("session %d should have been ended when the bound was passed", index+1)
		}
	}
	if live != proxyAuthMaxSessions {
		t.Fatalf("live proxy sessions = %d, want %d", live, proxyAuthMaxSessions)
	}
}

func TestProxyAuthStatusIsNotCacheable(t *testing.T) {
	server := newProxyAuthTestServer(t, "")
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/auth/status", nil)
	recorder := httptest.NewRecorder()
	server.handleAuthStatus(recorder, req, session{})
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestHealthAnswersWithoutASession(t *testing.T) {
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/health", nil)
	recorder := httptest.NewRecorder()
	handleHealth(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("handleHealth returned %d", recorder.Code)
	}
	if len(recorder.Result().Cookies()) != 0 {
		t.Fatal("the health probe must not set a cookie")
	}
}

func TestProxyAuthLeavesUpgradesToPasswordLogin(t *testing.T) {
	server := newProxyAuthTestServer(t, "")
	cases := map[string]authRecord{
		"pending upgrade": {
			Username:          "admin",
			EncryptionKeySeed: "seed",
			PendingUpgrade:    &authmaterial.PendingUpgrade{},
		},
		"no encryption seed": {
			Username: "admin",
		},
	}
	for name, record := range cases {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/auth/status", nil)
		req.Header.Set(proxyAuthSecretHeader, proxyAuthTestSecret)
		req.Header.Set("X-Authentik-Username", "alice")
		recorder := httptest.NewRecorder()
		if _, ok := server.proxyAuthSession(recorder, req, record); ok {
			t.Errorf("%s: proxy sign-in must wait for a password login", name)
		}
		if len(recorder.Result().Cookies()) != 0 {
			t.Errorf("%s: no cookie may be set", name)
		}
	}
}
