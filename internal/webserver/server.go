// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pkg/browser"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/pkg/api"
)

var openBrowserURL = browser.OpenURL

// Options configures the embedded web UI server.
type Options struct {
	// LiveTest preserves process-owned effect restrictions across runtime changes.
	LiveTest *api.LiveTestPolicy
	// Config supplies the application configuration used by the backend.
	Config config.Config
	// CLIConfig supplies persisted or command-line web server settings.
	CLIConfig CLIConfig
	// DevelopmentNoAuth enables the development-only auth bypass for loopback hosts.
	DevelopmentNoAuth bool
	// APITokens supplies optional runtime-only compatibility credentials for /api/v1.
	// Persisted credentials are loaded from web-auth.json.
	APITokens []APITokenCredential
}

// Server owns the embedded web UI HTTP server, backend services, auth stores, and event hub.
type Server struct {
	cfg                config.Config
	cliCfg             CLIConfig
	backend            *Backend
	auth               *authStore
	sessions           *sessionManager
	hub                *eventHub
	authLimiter        *fixedWindowLimiter
	generalLimiter     *fixedWindowLimiter
	browseRequests     browseRequestLimiter
	apiTokens          *apiTokenStore
	trustedProxies     []*net.IPNet
	server             *http.Server
	assets             fs.FS
	developmentNoAuth  bool
	proxyAuth          *proxyAuthConfig
	developmentSession session
	// logoutRecordedHook runs in Logout after the session is recorded as ended
	// and before it is deleted. Tests use it to hold that moment open.
	logoutRecordedHook func()
}

var (
	newBackendWithContextForServer = NewBackendWithContext
	resolveWebAssetsForServer      = resolveWebAssets
	newSessionManagerForServer     = newSessionManager
	randomStringForServer          = randomString
)

// New constructs a server from application and web CLI configuration.
// It rejects development no-auth mode for non-loopback hosts.
func New(opts Options) (*Server, error) {
	cfg := opts.Config
	cliCfg, err := normalizeCLIConfig(opts.CLIConfig)
	if err != nil {
		return nil, fmt.Errorf("webserver: %w", err)
	}
	if opts.LiveTest != nil && !isDevelopmentNoAuthHost(cliCfg.Host) {
		return nil, fmt.Errorf("webserver: --live-test requires a loopback host, got %q", cliCfg.Host)
	}
	if opts.DevelopmentNoAuth && !isDevelopmentNoAuthHost(cliCfg.Host) {
		return nil, fmt.Errorf("webserver: --dev-no-auth requires a loopback host, got %q", cliCfg.Host)
	}

	hub := newEventHub()
	authStore, err := newAuthStore(cfg.MainSettings.DBPath)
	if err != nil {
		return nil, err
	}
	var backend *Backend
	if opts.LiveTest != nil {
		backend, err = newBackendWithLiveTest(context.Background(), cfg, hub, opts.LiveTest)
	} else {
		backend, err = newBackendWithContextForServer(context.Background(), cfg, hub)
	}
	if err != nil {
		return nil, err
	}
	backendClosed := false
	defer func() {
		if !backendClosed {
			_ = backend.Close()
		}
	}()
	hub.SetLogger(backend.currentLogger())
	assets, err := resolveWebAssetsForServer()
	if err != nil {
		return nil, err
	}
	sessions, err := newSessionManagerForServer(cliCfg.SessionTTL, cfg.MainSettings.DBPath)
	if err != nil {
		return nil, err
	}
	sessionsClosed := false
	defer func() {
		if !sessionsClosed {
			sessions.Close()
		}
	}()
	apiTokens, err := newAPITokenStore(opts.APITokens, authStore)
	if err != nil {
		return nil, err
	}
	srv := &Server{
		cfg:            cfg,
		cliCfg:         cliCfg,
		backend:        backend,
		auth:           authStore,
		sessions:       sessions,
		hub:            hub,
		authLimiter:    newFixedWindowLimiter(10, 5*time.Minute),
		generalLimiter: newFixedWindowLimiter(300, time.Minute),
		apiTokens:      apiTokens,
		trustedProxies: parseTrustedProxies(cliCfg.TrustedProxies),
		assets:         assets,
		proxyAuth:      proxyAuthFromEnv(nil),
	}
	if opts.DevelopmentNoAuth {
		csrf, err := randomStringForServer(24)
		if err != nil {
			return nil, err
		}
		srv.developmentNoAuth = true
		srv.developmentSession = session{
			ID:        "dev-no-auth",
			Username:  "dev",
			CSRFToken: csrf,
			ExpiresAt: time.Now().UTC().Add(24 * time.Hour),
		}
	}
	sessions.SetLogger(func(format string, args ...any) {
		backend.logWarnf(format, args...)
	})
	mux := http.NewServeMux()
	srv.registerRoutes(mux)
	srv.server = &http.Server{
		Addr:              net.JoinHostPort(cliCfg.Host, strconv.Itoa(cliCfg.Port)),
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	backendClosed = true
	sessionsClosed = true
	return srv, nil
}

func isDevelopmentNoAuthHost(host string) bool {
	return isLoopbackHostPort(host)
}

// Close releases session and backend resources owned by the server.
func (s *Server) Close() error {
	return s.CloseContext(context.Background())
}

// CloseContext releases session and backend resources owned by the server.
func (s *Server) CloseContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("webserver: close context is required")
	}
	if s.sessions != nil {
		s.sessions.Close()
	}
	if s.backend != nil {
		_ = s.backend.CloseContext(ctx)
	}
	return nil
}

// Run binds the configured TCP address and serves until ctx is cancelled or a shutdown signal arrives.
func (s *Server) Run(ctx context.Context) error {
	return s.run(ctx, nil)
}

// RunAfterListen runs the server and calls afterListen once the TCP listener
// has bound successfully, before HTTP serving starts. If afterListen fails,
// the listener is closed and the server does not start accepting requests.
func (s *Server) RunAfterListen(ctx context.Context, afterListen func() error) error {
	if afterListen == nil {
		return s.Run(ctx)
	}
	return s.run(ctx, afterListen)
}

func (s *Server) run(ctx context.Context, afterListen func() error) error {
	if ctx == nil {
		return errors.New("webserver: context is required")
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	listenConfig := net.ListenConfig{}
	listener, err := listenConfig.Listen(ctx, "tcp", s.server.Addr)
	if err != nil {
		return fmt.Errorf("webserver: listen %s: %w", s.server.Addr, err)
	}
	if afterListen != nil {
		if err := afterListen(); err != nil {
			_ = listener.Close()
			return err
		}
	}
	return s.serve(ctx, listener)
}

func (s *Server) serve(ctx context.Context, listener net.Listener) error {
	errCh := make(chan error, 1)
	browserCtx, cancelBrowser := context.WithCancel(ctx)
	defer cancelBrowser()
	s.server.BaseContext = func(net.Listener) context.Context {
		return ctx
	}
	go func() {
		errCh <- s.server.Serve(listener)
	}()
	browserURL := s.baseURL(listener.Addr())
	s.logServeAddress(listener.Addr(), browserURL)

	if s.cliCfg.OpenBrowser {
		go func() {
			timer := time.NewTimer(300 * time.Millisecond)
			defer timer.Stop()

			select {
			case <-browserCtx.Done():
				return
			case <-timer.C:
			}

			if browserCtx.Err() != nil {
				return
			}
			_ = openBrowserURL(browserURL)
		}()
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := s.server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("webserver: shutdown HTTP server: %w", err)
		}
		return nil
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// logServeAddress records the effective listener address after a successful
// bind, along with a redacted browser URL when one is available. It writes
// while holding the backend runtime read lock so runtime replacement cannot
// close the selected logger during the log call.
func (s *Server) logServeAddress(addr net.Addr, browserURL string) {
	if addr == nil {
		return
	}
	addrText := addr.String()
	loggedBrowserURL := redactLoggedBrowserURL(browserURL)
	if s == nil || s.backend == nil {
		return
	}

	if loggedBrowserURL == "" {
		s.backend.logInfof("web: serving web UI on %s", addrText)
		return
	}
	s.backend.logInfof("web: serving web UI on %s (browser URL %s)", addrText, loggedBrowserURL)
}

// redactLoggedBrowserURL returns a log-safe browser URL, removing userinfo and
// query values while keeping the scheme, host, path, and query keys visible.
func redactLoggedBrowserURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return redaction.RedactValue(trimmed, nil)
	}

	safe := *parsed
	safe.User = nil
	if safe.RawQuery != "" {
		safe.RawQuery = redactLoggedBrowserURLQuery(safe.Query()).Encode()
	}

	return redaction.RedactValue(safe.String(), nil)
}

// redactLoggedBrowserURLQuery preserves query keys and value counts while
// replacing every query value with a redaction marker.
func redactLoggedBrowserURLQuery(values url.Values) url.Values {
	redacted := make(url.Values, len(values))
	for key, items := range values {
		if len(items) == 0 {
			redacted[key] = nil
			continue
		}
		redactedItems := make([]string, len(items))
		for i := range items {
			redactedItems[i] = "[REDACTED]"
		}
		redacted[key] = redactedItems
	}
	return redacted
}

// baseURL returns the URL opened in a browser. Absolute BaseURL values win;
// path-only BaseURL values reuse the effective local listener origin.
func (s *Server) baseURL(addr net.Addr) string {
	configuredBaseURL := strings.TrimSpace(s.cliCfg.BaseURL)
	if normalized, err := NormalizeBaseURL(configuredBaseURL); err == nil {
		configuredBaseURL = normalized
	}
	if configuredBaseURL != "" {
		parsed, err := url.Parse(configuredBaseURL)
		if err != nil || parsed.IsAbs() || parsed.Host != "" {
			return configuredBaseURL
		}
	}
	port := s.cliCfg.Port
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr.Port > 0 {
		port = tcpAddr.Port
	}
	host := browserHost(s.cliCfg.Host)
	hostPort := net.JoinHostPort(host, strconv.Itoa(port))
	browserPath := externalBasePath(configuredBaseURL)
	if browserPath != "" {
		browserPath += "/"
	}
	if needsBrowserURLHostEscaping(host) || browserPath != "" {
		return (&url.URL{
			Scheme: "http",
			Host:   hostPort,
			Path:   browserPath,
		}).String()
	}
	return "http://" + hostPort
}

// browserHost maps unspecified bind addresses to localhost because wildcard
// addresses are valid listen targets but not useful browser destinations.
func browserHost(host string) string {
	trimmed := strings.TrimSpace(host)
	if trimmed == "" {
		return "localhost"
	}

	normalized, ok := unwrapBrowserIPv6Host(trimmed)
	if ok {
		trimmed = normalized
	}

	if ip, err := netip.ParseAddr(trimmed); err == nil && ip.IsUnspecified() {
		return "localhost"
	}
	return trimmed
}

// needsBrowserURLHostEscaping reports whether URL construction must
// percent-encode an IPv6 zone before the host is embedded in a browser URL.
func needsBrowserURLHostEscaping(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is6() && addr.Zone() != ""
}

// unwrapBrowserIPv6Host removes balanced brackets only for valid IPv6
// literals, leaving malformed host text unchanged for the browser URL builder.
func unwrapBrowserIPv6Host(host string) (string, bool) {
	if !strings.ContainsAny(host, "[]") {
		return host, true
	}
	if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
		return host, false
	}
	inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	if inner == "" || strings.ContainsAny(inner, "[]") {
		return host, false
	}
	addr, err := netip.ParseAddr(inner)
	if err != nil || !addr.Is6() {
		return host, false
	}
	return inner, true
}

func resolveWebAssets() (fs.FS, error) {
	assets, err := resolveAssets(nil)
	if err == nil {
		return assets, nil
	}

	// Keep the repo-local fallback so local development can still serve
	// generated assets when embedding was skipped.
	distPath := filepath.Join("webui", "dist")
	if stat, statErr := os.Stat(filepath.Join(distPath, "index.html")); statErr == nil && !stat.IsDir() {
		return os.DirFS(distPath), nil
	}

	return nil, fmt.Errorf("web assets not found: %w", err)
}

func parseTrustedProxies(values []string) []*net.IPNet {
	result := make([]*net.IPNet, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if !strings.Contains(trimmed, "/") {
			if ip := net.ParseIP(trimmed); ip != nil {
				bits := 128
				if ip.To4() != nil {
					bits = 32
				}
				result = append(result, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			}
			continue
		}
		_, network, err := net.ParseCIDR(trimmed)
		if err == nil {
			result = append(result, network)
		}
	}
	return result
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	raw = append(raw, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(raw); err != nil {
		return
	}
}
