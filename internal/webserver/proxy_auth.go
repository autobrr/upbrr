// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Sign-in delegated to an authenticating reverse proxy (Authentik, Authelia,
// oauth2-proxy and similar). Off unless UPBRR_WEB_PROXY_AUTH_SECRET and
// UPBRR_WEB_PROXY_AUTH_USERS are both set.
//
// A request is believed only when it carries the shared secret the proxy adds
// AND reports a username on the allow list. A client that reaches the server
// directly cannot forge a sign-in by sending the username header itself.
const (
	proxyAuthSecretHeader     = "X-Proxy-Auth-Secret" //nolint:gosec // Header name; the secret itself comes from the environment.
	proxyAuthDefaultUserField = "X-Authentik-Username"
	proxyAuthSecretMinLength  = 32
	// proxyAuthSignedOutCookie stops the next status call from signing straight
	// back in after Logout when no proxy sign-out address is configured.
	proxyAuthSignedOutCookie = "upbrr_proxy_signed_out"
	proxyAuthSignedOutMaxAge = 300
	// proxyAuthRefreshHeader marks the Web UI's status call that follows a
	// rejected request. A session that ended while a tab was open is reported as
	// ended there, not silently replaced; the next page load signs in again.
	proxyAuthRefreshHeader = "X-Upbrr-Session-Refresh"
	// Sessions minted per client address in one window. A browser needs one per
	// start; the limit bounds a client that discards the cookie it is given.
	proxyAuthMintLimit  = 10
	proxyAuthMintWindow = 5 * time.Minute
)

type proxyAuthConfig struct {
	secret     string
	users      map[string]struct{}
	userHeader string
	logoutURL  string

	// mintLimiter is separate from the login limiter so status calls cannot
	// spend the password-login budget of the same client address.
	mintLimiter *fixedWindowLimiter

	// signedOut remembers sessions ended by Logout for a few minutes, keyed by
	// a digest of the session ID, so a request still in flight with the revoked
	// cookie cannot mint a replacement.
	signedOutMu sync.Mutex
	signedOut   map[[sha256.Size]byte]time.Time
}

// proxyAuthFromEnv returns nil when the feature is off: no secret, a secret
// shorter than the minimum, or an empty allow list.
func proxyAuthFromEnv(getenv func(string) string) *proxyAuthConfig {
	if getenv == nil {
		getenv = os.Getenv
	}
	secret := getenv("UPBRR_WEB_PROXY_AUTH_SECRET")
	if len(secret) < proxyAuthSecretMinLength {
		return nil
	}
	users := map[string]struct{}{}
	for name := range strings.SplitSeq(getenv("UPBRR_WEB_PROXY_AUTH_USERS"), ",") {
		if trimmed := strings.ToLower(strings.TrimSpace(name)); trimmed != "" {
			users[trimmed] = struct{}{}
		}
	}
	if len(users) == 0 {
		return nil
	}
	header := strings.TrimSpace(getenv("UPBRR_WEB_PROXY_AUTH_USER_HEADER"))
	if header == "" {
		header = proxyAuthDefaultUserField
	}
	return &proxyAuthConfig{
		secret:      secret,
		users:       users,
		userHeader:  header,
		logoutURL:   strings.TrimSpace(getenv("UPBRR_WEB_PROXY_AUTH_LOGOUT_URL")),
		mintLimiter: newFixedWindowLimiter(proxyAuthMintLimit, proxyAuthMintWindow),
		signedOut:   make(map[[sha256.Size]byte]time.Time),
	}
}

// rememberSignedOut records a session ended by Logout and drops old entries.
func (c *proxyAuthConfig) rememberSignedOut(sessionID string) {
	if c == nil || sessionID == "" {
		return
	}
	now := time.Now().UTC()
	c.signedOutMu.Lock()
	defer c.signedOutMu.Unlock()
	for key, until := range c.signedOut {
		if now.After(until) {
			delete(c.signedOut, key)
		}
	}
	c.signedOut[sha256.Sum256([]byte(sessionID))] = now.Add(proxyAuthSignedOutMaxAge * time.Second)
}

// wasSignedOut reports whether Logout ended this session a short while ago.
func (c *proxyAuthConfig) wasSignedOut(sessionID string) bool {
	if c == nil || sessionID == "" {
		return false
	}
	c.signedOutMu.Lock()
	defer c.signedOutMu.Unlock()
	until, found := c.signedOut[sha256.Sum256([]byte(sessionID))]
	return found && !time.Now().UTC().After(until)
}

// verify reports whether the request carries the proxy secret and an allowed user.
func (c *proxyAuthConfig) verify(r *http.Request) bool {
	if c == nil || r == nil {
		return false
	}
	presented := r.Header.Get(proxyAuthSecretHeader)
	if presented == "" || subtle.ConstantTimeCompare([]byte(presented), []byte(c.secret)) != 1 {
		return false
	}
	user := strings.TrimSpace(r.Header.Get(c.userHeader))
	if user == "" {
		return false
	}
	_, allowed := c.users[strings.ToLower(user)]
	return allowed
}

// proxyAuthSession mints a browser session for the configured account when the
// request was authenticated by the reverse proxy. It never runs for a request
// that already has a session, not right after Logout (marker cookie, or a
// cookie naming a session Logout just ended), not for the Web UI's refresh
// after a rejected request, and not while the auth record still needs a
// password login to finish an upgrade.
func (s *Server) proxyAuthSession(w http.ResponseWriter, r *http.Request, record authRecord) (session, bool) {
	if s == nil || s.proxyAuth == nil || s.sessions == nil {
		return session{}, false
	}
	if _, err := r.Cookie(proxyAuthSignedOutCookie); err == nil {
		return session{}, false
	}
	if cookie, err := r.Cookie(sessionCookieName); err == nil && s.proxyAuth.wasSignedOut(cookie.Value) {
		return session{}, false
	}
	if r.Header.Get(proxyAuthRefreshHeader) != "" {
		return session{}, false
	}
	if !s.proxyAuth.verify(r) {
		return session{}, false
	}
	// Password login is where an interrupted auth-material upgrade is resumed and
	// where a legacy record gains its encryption seed; both need the password.
	// Until that has happened, keep the login form rather than admit a session
	// whose protected data may not decrypt.
	if record.PendingUpgrade != nil || strings.TrimSpace(record.EncryptionKeySeed) == "" {
		return session{}, false
	}
	username := strings.TrimSpace(record.Username)
	if username == "" {
		return session{}, false
	}
	if !s.proxyAuth.mintLimiter.Allow(s.clientIP(r)) {
		return session{}, false
	}
	current, err := s.sessions.Create(username, false)
	if err != nil {
		s.logErrorf("web: proxy sign-in could not create a session: %v", err)
		return session{}, false
	}
	s.writeSessionCookie(w, r, current)
	return current, true
}

// proxyAuthAfterLogout returns where the browser should go after Logout so the
// proxy's own session ends too. With no address configured it sets a short
// cookie that keeps the login form up instead of signing straight back in.
func (s *Server) proxyAuthAfterLogout(w http.ResponseWriter, r *http.Request) string {
	if s == nil || s.proxyAuth == nil {
		return ""
	}
	if s.proxyAuth.logoutURL != "" {
		return s.proxyAuth.logoutURL
	}
	//nolint:gosec // Marker cookie holds no credential; HttpOnly, SameSite, and Secure for HTTPS requests.
	http.SetCookie(w, &http.Cookie{
		Name:     proxyAuthSignedOutCookie,
		Value:    "1",
		Path:     s.sessionCookiePath(),
		MaxAge:   proxyAuthSignedOutMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.requestScheme(r) == "https",
	})
	return ""
}

// handleHealth answers liveness probes without touching sessions. A monitor
// that probes /api/auth/status through an authenticating proxy would either be
// refused or, on a path the proxy leaves open, hide the sign-in headers from
// the browser's own status call. This path carries no state and needs no login.
func handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
