// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package torrentclient injects uploads into configured torrent clients and
// searches those clients for already-pathed torrents.
package torrentclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/logging"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"

	qbittorrent "github.com/autobrr/go-qbittorrent"
	"golang.org/x/mod/semver"
)

// Service coordinates torrent-client injection and search operations.
type Service struct {
	liveTest        *api.LiveTestPolicy
	cfg             config.Config
	logger          api.Logger
	trackerPatterns map[string]trackerPattern
	trackerPriority []string
}

// qbit injection HTTP uses a short, single-attempt client so a dead WebUI or
// Qui proxy fails quickly without timing out local link staging first.
const (
	qbitInjectHTTPTimeout       = 30 * time.Second
	qbitInjectHTTPRetryAttempts = 1
	qbitVersionProbeTimeout     = 3 * time.Second
	qbitLoginResponseMaxBytes   = 4 << 10
)

// errQbitLoginRejected marks a qBittorrent login that the client refused.
var errQbitLoginRejected = errors.New("qbit login rejected")

// qbitLoginTracker records successful logins and the status of a rejected
// login seen by qbitLoginValidatingTransport.
type qbitLoginTracker struct {
	succeeded      atomic.Int32
	rejectedStatus atomic.Int32
}

// qbitLoginValidatingTransport verifies direct qBittorrent login responses
// before net/http can persist response cookies in the client's jar, and
// records login outcomes in logins.
type qbitLoginValidatingTransport struct {
	base   http.RoundTripper
	logins *qbitLoginTracker
}

// RoundTrip requires the exact qBittorrent success body for HTTP 200 login
// responses. It bounds the body read and restores valid bodies for LoginCtx.
func (t qbitLoginValidatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, fmt.Errorf("qbit HTTP request: %w", err)
	}
	if !strings.HasSuffix(req.URL.Path, "/api/v2/auth/login") {
		return resp, nil
	}
	// qBittorrent 5.2+ accepts with 204 and refuses credentials with 401; any
	// version answers a banned address with 403. Older versions answer 200
	// "Ok." or "Fails.".
	switch resp.StatusCode {
	case http.StatusNoContent:
		t.logins.succeeded.Add(1)
	case http.StatusUnauthorized, http.StatusForbidden:
		t.logins.rejectedStatus.Store(int32(resp.StatusCode))
	}
	if resp.StatusCode != http.StatusOK {
		return resp, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, qbitLoginResponseMaxBytes+1))
	if err != nil {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("read qbit login response: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return nil, fmt.Errorf("close qbit login response: %w", err)
	}
	if len(body) > qbitLoginResponseMaxBytes {
		return nil, errors.New("qbit login response exceeds limit")
	}
	if string(body) != "Ok." {
		t.logins.rejectedStatus.Store(http.StatusOK)
		return nil, errors.New("qbit login response was not successful")
	}
	t.logins.succeeded.Add(1)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

// NewService returns a torrent-client service without tracker-specific search policies.
func NewService(cfg config.Config, logger api.Logger) *Service {
	return NewServiceWithRegistry(cfg, logger, nil)
}

// NewServiceWithRegistry returns a torrent-client service backed by registry.
// A nil registry selects an empty registry, and a nil logger selects
// [api.NopLogger]. Registry-derived policy is copied during construction.
// An optional live-test policy blocks injection and force-recheck requests.
func NewServiceWithRegistry(cfg config.Config, logger api.Logger, registry *trackers.Registry, liveTest ...*api.LiveTestPolicy) *Service {
	if logger == nil {
		logger = api.NopLogger{}
	}
	if registry == nil {
		registry = trackers.NewRegistry()
	}
	service := &Service{
		cfg:             cfg,
		logger:          logger,
		trackerPatterns: buildTrackerIDPatterns(registry),
		trackerPriority: registry.Priority(),
	}
	if len(liveTest) > 0 {
		service.liveTest = liveTest[0]
	}
	return service
}

// Inject dispatches a prepared torrent to selected clients in sorted name order
// and applies per-client delay, path mapping, link staging, category, and tag
// policy. URL-only describes the torrent artifact delivery mode; the prepared
// content source remains required for qBittorrent save-path resolution. URL-only
// torrents require a URL-capable client unless global/default fallback can select
// one; explicit tracker or caller selections that resolve only to watch-folder
// clients return [internalerrors.ErrInvalidInput].
//
// qBittorrent adds set skip_checking=true for both linked and original-path
// injection. The first client error stops dispatch; prior watch-folder copies or
// client adds are not rolled back, while staging created for the failed
// qBittorrent add is removed when owned by that attempt.
// VerifyInjection requires readback of the local artifact's infohash and announce
// URLs. Uncertain adds retain staging and return ErrReleaseWorkflowEffectOutcomeUnknown.
// ExpectedContentSHA256 requires the bytes dispatched to match the admitted digest.
func (s *Service) Inject(ctx context.Context, meta api.ClientSubject, torrent api.TorrentResult) (err error) {
	if err := s.liveTest.RejectMutation(api.OperationKindClientInjection); err != nil {
		s.logger.Warnf("clients: injection state=blocked reason=live_test")
		return fmt.Errorf("live-test client injection: %w", err)
	}
	logger := logging.FromContext(ctx, s.logger)
	defer func() {
		if err != nil {
			logger.Warnf("clients: injection blocked err=%s", redaction.RedactValue(err.Error(), nil))
		}
	}()

	select {
	case <-ctx.Done():
		return fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	logger.Debugf("clients: injecting torrent for %s", meta.SourcePath)

	torrentPath := strings.TrimSpace(torrent.Path)
	torrentURL := strings.TrimSpace(torrent.URL)
	if torrentPath == "" && torrentURL == "" {
		logger.Debugf("clients: skipping injection for %s: no torrent file or URL", meta.SourcePath)
		return internalerrors.ErrInvalidInput
	}
	logger.Tracef(
		"clients: injection input source=%s tracker=%s has_file=%t has_url=%t configured_clients=%d",
		meta.SourcePath,
		strings.TrimSpace(torrent.Tracker),
		torrentPath != "",
		torrentURL != "",
		len(s.cfg.TorrentClients),
	)

	if len(s.cfg.TorrentClients) == 0 {
		logger.Debugf("clients: no torrent clients configured, skipping injection")
		return nil
	}

	clientOverrides, clients := s.resolveInjectionDestinations(meta, torrent)
	effectiveClientOverride := clientOverrides.Client != nil && strings.TrimSpace(*clientOverrides.Client) != ""
	if len(clients) == 0 {
		logger.Debugf("clients: no matching torrent clients selected, skipping injection")
		return nil
	}
	logger.Debugf("clients: selected %d torrent client(s) for injection", len(clients))

	clientNames := make([]string, 0, len(clients))
	for name := range clients {
		clientNames = append(clientNames, name)
	}
	sort.Strings(clientNames)

	injected := false
	defer func() {
		if torrent.VerifyInjection && injected && err != nil {
			// A later client failure cannot undo an earlier dispatch.
			err = fmt.Errorf("clients: partial injection: %w: %w", api.ErrReleaseWorkflowEffectOutcomeUnknown, err)
		}
	}()
	skippedURLOnlyClients := 0
	delayApplied := false
	for _, name := range clientNames {
		client := applyClientOverrides(clients[name], clientOverrides)
		clientType := strings.ToLower(strings.TrimSpace(client.ClientType()))
		logger.Debugf("clients: processing client name=%s type=%s", name, clientType)
		// Watch folders can still consume a local torrent file when URL metadata
		// is also present. Skip only URL-only input before any injection delay so
		// a skipped client cannot fail a successful URL add.
		if clientType == "watch" && torrentPath == "" && torrentURL != "" {
			logger.Debugf("clients: skipping watch folder client %s for URL injection", name)
			skippedURLOnlyClients++
			continue
		}
		if !delayApplied && (clientType == "watch" || clientType == "qbit" || clientType == "qbittorrent" || clientType == "qui") {
			if err := s.waitInjectDelay(ctx, torrent); err != nil {
				return err
			}
			delayApplied = true
		}
		switch clientType {
		case "none", "disabled":
			logger.Debugf("clients: skipping disabled client %s", name)
			continue
		case "watch":
			if err := s.injectWatchFolder(ctx, name, client.WatchFolder, torrentPath, torrent.ExpectedContentSHA256); err != nil {
				return err
			}
			injected = true
		case "qbit", "qbittorrent", "qui":
			if err := s.injectQbit(ctx, name, client, meta, torrent); err != nil {
				return err
			}
			injected = true
		case "":
			return fmt.Errorf("clients: %s type is required", name)
		default:
			return fmt.Errorf("clients: type %q not yet supported: %w", client.ClientType(), internalerrors.ErrNotImplemented)
		}
	}

	if effectiveClientOverride && torrentPath == "" && torrentURL != "" && skippedURLOnlyClients > 0 && !injected {
		return fmt.Errorf("clients: no selected torrent client supports URL injection: %w", internalerrors.ErrInvalidInput)
	}

	logger.Debugf("clients: injection dispatch complete for %s", meta.SourcePath)
	return nil
}

// InjectionDestinationFingerprint binds receipts to the same resolved clients
// and effective configuration used by Inject, excluding disabled destinations.
// Secret-bearing configuration is hashed in memory; only its digest is returned,
// without client I/O.
func (s *Service) InjectionDestinationFingerprint(meta api.ClientSubject, torrent api.TorrentResult) (api.WorkflowFingerprint, error) {
	overrides, clients := s.resolveInjectionDestinations(meta, torrent)
	for name, client := range clients {
		clients[name] = applyClientOverrides(client, overrides)
		switch strings.ToLower(strings.TrimSpace(clients[name].ClientType())) {
		case "none", "disabled":
			delete(clients, name)
		}
	}
	if len(clients) == 0 {
		return "", api.ErrNoClientInjectionDestination
	}
	fingerprint, err := api.CanonicalWorkflowFingerprint(clients)
	if err != nil {
		return "", fmt.Errorf("clients: injection destination fingerprint: %w", err)
	}
	return fingerprint, nil
}

func (s *Service) resolveInjectionDestinations(meta api.ClientSubject, torrent api.TorrentResult) (api.ClientOverrides, map[string]config.TorrentClientConfig) {
	overrides, trackerOverride := s.resolveInjectClientOverrides(meta.ClientOverrides, torrent.Tracker)
	clients := resolveInjectClients(s.cfg, overrides, trackerOverride)
	// Tracker-scoped torrent_client is an effective client override; URL
	// fallback is only for global/default selections that cannot consume URLs.
	explicit := overrides.Client != nil && strings.TrimSpace(*overrides.Client) != ""
	if strings.TrimSpace(torrent.Path) == "" && strings.TrimSpace(torrent.URL) != "" && !explicit {
		clients = withURLCapableInjectFallback(clients, s.cfg.TorrentClients)
		// Default watch-only URL dispatch is an intentional no-op. Resolve it
		// here so workflow callers do not admit a successful delivery receipt.
		for name, client := range clients {
			if strings.EqualFold(strings.TrimSpace(client.ClientType()), "watch") {
				delete(clients, name)
			}
		}
	}
	return overrides, clients
}

func (s *Service) resolveInjectClientOverrides(overrides api.ClientOverrides, tracker string) (api.ClientOverrides, bool) {
	if overrides.Client != nil && strings.TrimSpace(*overrides.Client) != "" {
		return overrides, false
	}
	trackerClient := s.trackerTorrentClient(tracker)
	if trackerClient == "" {
		return overrides, false
	}
	overrides.Client = &trackerClient
	return overrides, true
}

func (s *Service) trackerTorrentClient(tracker string) string {
	trackerCfg, ok := s.trackerConfig(tracker)
	if !ok {
		return ""
	}
	return trackerCfg.TorrentClient
}

func (s *Service) trackerConfig(tracker string) (config.TrackerConfig, bool) {
	trackerName := strings.TrimSpace(tracker)
	if trackerName == "" {
		return config.TrackerConfig{}, false
	}
	for name, trackerCfg := range s.cfg.Trackers.Trackers {
		if strings.EqualFold(strings.TrimSpace(name), trackerName) {
			return trackerCfg, true
		}
	}
	return config.TrackerConfig{}, false
}

func (s *Service) waitInjectDelay(ctx context.Context, torrent api.TorrentResult) error {
	logger := logging.FromContext(ctx, s.logger)
	delay := float64(s.cfg.PostUpload.InjectDelay)
	if trackerCfg, ok := s.trackerConfig(torrent.Tracker); ok && trackerCfg.InjectDelay != nil {
		delay = *trackerCfg.InjectDelay
	}
	if delay <= 0 {
		return nil
	}
	nanoseconds := delay * float64(time.Second)
	if !(nanoseconds < float64(1<<63)) {
		return fmt.Errorf("clients: injection delay is out of range: %w", internalerrors.ErrInvalidInput)
	}
	remaining := time.Duration(nanoseconds)
	if !torrent.UploadAcceptedAt.IsZero() {
		remaining = time.Until(torrent.UploadAcceptedAt.Add(remaining))
	}
	if remaining <= 0 {
		return nil
	}

	logger.Debugf("clients: waiting %s before injection for tracker %s", remaining, strings.TrimSpace(torrent.Tracker))
	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return fmt.Errorf("context canceled: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}

func (s *Service) injectWatchFolder(ctx context.Context, name, folder, torrentPath, expectedDigest string) error {
	logger := logging.FromContext(ctx, s.logger)
	if strings.TrimSpace(folder) == "" {
		return fmt.Errorf("clients: %s watch_folder is required", name)
	}
	logger.Debugf("clients: writing torrent to watch folder for %s", name)

	absTorrent, err := filepath.Abs(torrentPath)
	if err != nil {
		return fmt.Errorf("clients: %s torrent: %w", name, err)
	}

	info, err := os.Stat(folder)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("clients: %s watch_folder: %w", name, internalerrors.ErrNotFound)
		}
		return fmt.Errorf("clients: %s watch_folder: %w", name, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("clients: %s watch_folder is not a directory", name)
	}

	select {
	case <-ctx.Done():
		return fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	var source io.Reader
	if expectedDigest != "" {
		payload, err := readAdmittedTorrent(ctx, absTorrent, expectedDigest)
		if err != nil {
			return err
		}
		source = bytes.NewReader(payload)
	} else {
		file, err := os.Open(absTorrent)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("clients: %s torrent: %w", name, internalerrors.ErrNotFound)
			}
			return fmt.Errorf("clients: %s torrent: %w", name, err)
		}
		defer file.Close()
		source = file
	}

	destPath := filepath.Join(folder, filepath.Base(absTorrent))
	dest, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("clients: %s write torrent: %w", name, err)
	}
	defer func() {
		_ = dest.Close()
	}()

	if _, err := io.Copy(dest, source); err != nil {
		return fmt.Errorf("clients: %s write torrent: %w", name, err)
	}
	select {
	case <-ctx.Done():
		return fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	logger.Debugf("clients: copied torrent to watch folder path=%s", destPath)
	return nil
}

// readAdmittedTorrent retains only the exact bytes associated with the durable effect.
func readAdmittedTorrent(ctx context.Context, path, expectedDigest string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("clients: read admitted torrent: %w", err)
	}
	payload, err := os.ReadFile(strings.TrimSpace(path))
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, fmt.Errorf("clients: read admitted torrent: %w", contextErr)
	}
	if err != nil {
		return nil, fmt.Errorf("clients: read admitted torrent: %w: %w", api.ErrClientInjectionArtifactChanged, err)
	}
	sum := sha256.Sum256(payload)
	if hex.EncodeToString(sum[:]) != expectedDigest {
		return nil, api.ErrClientInjectionArtifactChanged
	}
	return payload, nil
}

func (s *Service) injectQbit(
	ctx context.Context,
	name string,
	client config.TorrentClientConfig,
	meta api.ClientSubject,
	torrent api.TorrentResult,
) (err error) {
	defer func() { err = safeClientError(err, client.QbitHost()) }()
	var payload []byte
	if torrent.ExpectedContentSHA256 != "" {
		payload, err = readAdmittedTorrent(ctx, torrent.Path, torrent.ExpectedContentSHA256)
		if err != nil {
			return err
		}
	}
	var verification *qbitInjectionArtifact
	if torrent.VerifyInjection {
		verification, err = loadQbitInjectionArtifact(torrent.Path, payload)
		if err != nil {
			return err
		}
	}
	logger := logging.FromContext(ctx, s.logger)
	host := strings.TrimSpace(client.QbitHost())
	if host == "" {
		return fmt.Errorf("clients: %s qbit host is required", name)
	}
	username := strings.TrimSpace(client.QbitUsername())
	password := strings.TrimSpace(client.QbitPassword())

	select {
	case <-ctx.Done():
		return fmt.Errorf("context canceled: %w", ctx.Err())
	default:
	}

	qbit := qbittorrent.NewClient(qbitInjectClientConfig(host, username, password, client))
	qbitHTTP := qbit.GetHTTPClient()
	baseTransport := qbitHTTP.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	// The transport sees the response before http.Client stores Set-Cookie
	// values, so a transient body cannot create an authenticated session.
	var qbitLogins qbitLoginTracker
	qbitHTTP.Transport = qbitLoginValidatingTransport{base: baseTransport, logins: &qbitLogins}

	qbitCtx, cancel := context.WithTimeout(ctx, qbitInjectHTTPTimeout)
	defer cancel()

	logger.Debugf(
		"clients: connecting to qbit client=%s timeout=%s retries=%d",
		name,
		qbitInjectHTTPTimeout,
		qbitInjectHTTPRetryAttempts,
	)
	if !client.UsesQuiProxy() {
		if err := qbit.LoginCtx(qbitCtx); err != nil {
			return fmt.Errorf("clients: %s qbit login: %w", name, err)
		}
		logger.Debugf("clients: connected to qbit client %s", name)
	} else {
		logger.Debugf("clients: using qbit proxy for client %s", name)
	}

	contentLayout := qbittorrent.ContentLayoutOriginal
	if client.LinkingMode() != "" {
		contentLayout = s.qbitContentLayout(ctx, name, torrent.Tracker, qbit)
	}

	if verification != nil {
		// Reuse installed state before creating any staging for a new add.
		if installed, _ := verification.installed(qbitCtx, qbit); installed {
			logger.Debugf("clients: qbit injection verification client=%s tracker=%s state=reused", name, logTracker(torrent.Tracker))
			return nil
		}
	}

	// Local staging must not consume the add/readback HTTP deadline. Keep the
	// session: go-qbittorrent logs in again if a request gets HTTP 403.
	cancel()
	staging, err := s.prepareLinkStaging(ctx, name, client, meta, torrent, payload, contentLayout)
	if err != nil {
		return err
	}
	qbitCtx, cancel = context.WithTimeout(ctx, qbitInjectHTTPTimeout)
	defer cancel()

	options := qbittorrent.TorrentAddOptions{}
	logger.Debugf("clients: preparing qbit add options client=%s tracker=%s cross_seed=%t", name, strings.TrimSpace(torrent.Tracker), torrent.CrossSeed)
	optionsStart := time.Now()
	options.SkipHashCheck = true
	if staging.Linked {
		options.SavePath = staging.SavePath
		options.ContentLayout = staging.ContentLayout
		logger.Debugf(
			"clients: qbit link staging selected client=%s tracker=%s layout=%s files=%d layout_validated=%t save_path=[REDACTED]",
			name,
			strings.TrimSpace(torrent.Tracker),
			staging.ContentLayout,
			staging.FileCount,
			staging.LayoutValidated,
		)
	} else {
		// Without link staging, save beside the prepared source unless a
		// local_path/remote_path pair maps that location to the client host.
		savePath, mapped, err := qbitSavePathForSource(meta, client.LocalPath, client.RemotePath)
		if err != nil {
			return fmt.Errorf("clients: %s resolve qBittorrent save path: %w", name, err)
		}
		options.SavePath = savePath
		logger.Debugf("clients: qbit save path ready client=%s mapped=%t save_path=[REDACTED]", name, mapped)
	}
	if category := strings.TrimSpace(client.QbitCrossCategory); torrent.CrossSeed && category != "" {
		options.Category = category
	} else if category := strings.TrimSpace(client.QbitCategory()); category != "" {
		options.Category = category
	}
	if tags := strings.TrimSpace(client.QbitCrossTag); torrent.CrossSeed && tags != "" {
		options.Tags = tags
	} else if tags := strings.TrimSpace(client.QbitTags()); tags != "" {
		options.Tags = tags
	} else if client.UseTrackerAsTag {
		options.Tags = strings.TrimSpace(torrent.Tracker)
	}
	autoManagement := !staging.Linked && qbitAutomaticManagementEnabled(meta, client.AutomaticManagementPaths)
	addOptions := options.Prepare()
	if staging.Linked {
		addOptions["contentLayout"] = string(staging.ContentLayout)
	}
	addOptions["autoTMM"] = strconv.FormatBool(autoManagement)
	if options.SkipHashCheck {
		// Link staging and the installed-state check can outlive the login session.
		sessionMayBeStale := (verification != nil || client.LinkingMode() != "") && !client.UsesQuiProxy()
		version, loginErr := qbitWebAPIVersion(qbitCtx, qbitVersionProbeTimeout, qbit, &qbitLogins, sessionMayBeStale)
		if loginErr != nil {
			// No add was sent. Stop here rather than send it on a dead session
			// or spend more failed logins toward the client's ban threshold.
			if verification == nil {
				s.cleanupFailedLinkStaging(ctx, name, torrent.Tracker, staging)
			}
			return fmt.Errorf("clients: %s qbit login: %w", name, loginErr)
		}
		if semver.Compare("v"+version, "v2.16.0") >= 0 {
			delete(addOptions, "skip_checking")
			addOptions["seedMode"] = "true"
		}
		// Keep the legacy form if the version cannot be determined. Do not
		// try a second add with a different field after a client response.
	}
	logger.Debugf(
		"clients: qbit add options ready client=%s auto_tmm=%t skip_hash_check=%t elapsed=%s",
		name,
		autoManagement,
		options.SkipHashCheck,
		time.Since(optionsStart).Round(time.Millisecond),
	)

	// Nothing has reached the client yet, so a cancellation or expired deadline
	// here is a plain failure rather than an unknown add outcome.
	if err := qbitCtx.Err(); err != nil {
		if verification == nil {
			s.cleanupFailedLinkStaging(ctx, name, torrent.Tracker, staging)
		}
		return fmt.Errorf("clients: %s qbit add not sent: %w", name, err)
	}

	if torrentPath := strings.TrimSpace(torrent.Path); torrentPath != "" {
		logger.Debugf("clients: adding torrent file to qbit client %s for %s", name, meta.SourcePath)
		var response *qbittorrent.TorrentAddResponse
		var addErr error
		if payload != nil {
			response, addErr = qbit.AddTorrentFromMemoryCtx(qbitCtx, payload, addOptions)
		} else {
			response, addErr = qbit.AddTorrentFromFileCtx(qbitCtx, torrentPath, addOptions)
		}
		logQbitAddResponse(logger, name, torrent.Tracker, response, safeClientError(addErr, host))
		if verification != nil {
			// Neither an HTTP success nor a duplicate-add failure proves which
			// trackers the client retained. Never resubmit while verifying.
			err := verification.waitInstalled(qbitCtx, qbit)
			state := "verified"
			if err != nil {
				state = "unconfirmed"
			}
			logger.Debugf("clients: qbit injection verification client=%s tracker=%s state=%s", name, logTracker(torrent.Tracker), state)
			return err
		}
		if addErr != nil {
			s.cleanupFailedLinkStaging(ctx, name, torrent.Tracker, staging)
			return fmt.Errorf("clients: %s qbit add torrent file: %w", name, addErr)
		}

		logger.Debugf(
			"clients: added torrent file to qbit client=%s tracker=%s linked=%t qbit_hash_check=%t",
			name,
			logTracker(torrent.Tracker),
			staging.Linked,
			!options.SkipHashCheck,
		)
		return nil
	}

	if torrentURL := strings.TrimSpace(torrent.URL); torrentURL != "" {
		logger.Debugf("clients: adding tracker torrent URL to qbit client %s for %s", name, meta.SourcePath)
		response, err := qbit.AddTorrentFromUrlCtx(qbitCtx, torrentURL, addOptions)
		logQbitAddResponse(logger, name, torrent.Tracker, response, safeClientError(err, host))
		if err != nil {
			s.cleanupFailedLinkStaging(ctx, name, torrent.Tracker, staging)
			return fmt.Errorf("clients: %s qbit add torrent URL: %w", name, err)
		}
		logger.Debugf(
			"clients: added tracker torrent URL to qbit client=%s tracker=%s linked=%t qbit_hash_check=%t",
			name,
			logTracker(torrent.Tracker),
			staging.Linked,
			!options.SkipHashCheck,
		)
		return nil
	}

	return internalerrors.ErrInvalidInput
}

// qbitWebAPIVersion returns the WebAPI version, or "" when it is unknown, with
// each request bounded by probeTimeout. go-qbittorrent logs in again when a
// request gets HTTP 403 but, with one HTTP attempt, never resends it. When
// sessionMayBeStale and the first probe is inconclusive without a completed
// re-login, log in under ctx before sending the add. After a re-login, probe
// once more under a separate deadline to leave time for the add. A non-nil
// error means a rejected login (errQbitLoginRejected) or a failed explicit login.
func qbitWebAPIVersion(
	ctx context.Context,
	probeTimeout time.Duration,
	qbit *qbittorrent.Client,
	logins *qbitLoginTracker,
	sessionMayBeStale bool,
) (string, error) {
	probe := func() string {
		probeCtx, stop := context.WithTimeout(ctx, probeTimeout)
		defer stop()
		version, err := qbit.GetWebAPIVersionCtx(probeCtx)
		version = strings.TrimSpace(version)
		if err != nil || !semver.IsValid("v"+version) {
			return ""
		}
		return version
	}
	succeeded := logins.succeeded.Load()
	// Ignore login responses from the earlier installed-state check.
	logins.rejectedStatus.Store(0)
	version := probe()
	if version == "" && sessionMayBeStale && logins.rejectedStatus.Load() == 0 && ctx.Err() == nil {
		if logins.succeeded.Load() == succeeded {
			// A live qBittorrent 5.2+ session answers 204 without a cookie,
			// which go-qbittorrent reports as an error; the transport saw it succeed.
			if loginErr := qbit.LoginCtx(ctx); loginErr != nil && logins.succeeded.Load() == succeeded && logins.rejectedStatus.Load() == 0 {
				return "", fmt.Errorf("refresh session: %w", loginErr)
			}
		}
		if logins.rejectedStatus.Load() == 0 {
			version = probe()
		}
	}
	switch logins.rejectedStatus.Load() {
	case 0:
		return version, nil
	case http.StatusForbidden:
		return "", fmt.Errorf("%w: %w", errQbitLoginRejected, qbittorrent.ErrIPBanned)
	default:
		return "", errQbitLoginRejected
	}
}

func logQbitAddResponse(logger api.Logger, name, tracker string, response *qbittorrent.TorrentAddResponse, err error) {
	if err != nil {
		logger.Debugf("clients: qbit add response client=%s tracker=%s error=%q", name, logTracker(tracker), logging.SanitizeMessage(err.Error()))
	}
	if response != nil {
		logger.Debugf("clients: qbit add response client=%s tracker=%s success_count=%d pending_count=%d failure_count=%d",
			name, logTracker(tracker), response.SuccessCount, response.PendingCount, response.FailureCount)
	}
}

// qbitAutomaticManagementEnabled reports whether the original local save path
// is a configured automatic-management root or one of its descendants after
// trimming and filepath cleaning. Containment uses host semantics: Windows
// comparisons ignore case, while case-sensitive systems preserve it. Linked
// staging is excluded by the caller.
func qbitAutomaticManagementEnabled(meta api.ClientSubject, configuredPaths config.StringList) bool {
	if len(configuredPaths) == 0 {
		return false
	}

	source, err := sourcePathForQbitSavePath(meta)
	if err != nil {
		return false
	}
	localSavePath := filepath.Clean(filepath.Dir(source))
	for _, configuredPath := range configuredPaths {
		configuredPath = strings.TrimSpace(configuredPath)
		if configuredPath == "" {
			continue
		}
		configuredPath = filepath.Clean(configuredPath)
		if pathutil.IsWithinRoot(configuredPath, localSavePath) {
			return true
		}
	}
	return false
}

// qbitContentLayout reads the client's torrent content layout preference so
// staged links match the tree qBittorrent expects when it adds the torrent.
// Unavailable, unknown, or blank answers keep the original metainfo layout.
func (s *Service) qbitContentLayout(ctx context.Context, name string, tracker string, qbit *qbittorrent.Client) qbittorrent.ContentLayout {
	logger := logging.FromContext(ctx, s.logger)
	probeCtx, stop := context.WithTimeout(ctx, qbitVersionProbeTimeout)
	defer stop()
	source := "client"
	layout := qbittorrent.ContentLayoutOriginal
	prefs, err := qbit.GetAppPreferencesCtx(probeCtx)
	if err != nil {
		source = "default"
	} else {
		value, normalizeErr := normalizeTorrentContentLayout(qbittorrent.ContentLayout(strings.TrimSpace(prefs.TorrentContentLayout)))
		if normalizeErr != nil {
			source = "default"
		} else {
			layout = value
		}
	}
	logger.Debugf(
		"clients: qbit content layout client=%s tracker=%s layout=%s layout_source=%s",
		name,
		logTracker(tracker),
		layout,
		source,
	)
	return layout
}

func logTracker(tracker string) string {
	tracker = strings.TrimSpace(tracker)
	if tracker == "" {
		return "none"
	}
	return tracker
}

// qbitInjectClientConfig preserves configured auth and TLS behavior while
// applying the bounded HTTP policy used only for torrent injection requests.
func qbitInjectClientConfig(host, username, password string, client config.TorrentClientConfig) qbittorrent.Config {
	return qbittorrent.Config{
		Host:          host,
		Username:      username,
		Password:      password,
		TLSSkipVerify: client.QbitTLSSkipVerify(),
		Timeout:       int(qbitInjectHTTPTimeout / time.Second),
		RetryAttempts: qbitInjectHTTPRetryAttempts,
	}
}

func (s *Service) cleanupFailedLinkStaging(ctx context.Context, clientName string, tracker string, staging linkStagingResult) {
	logger := logging.FromContext(ctx, s.logger)
	if staging.Cleanup == nil {
		return
	}
	if err := staging.Cleanup.Run(); err != nil {
		logger.Warnf("clients: %s cleanup failed after qbit injection error tracker=%s: %v", clientName, strings.TrimSpace(tracker), err)
		return
	}
	logger.Debugf("clients: %s cleaned staged links after qbit injection error tracker=%s", clientName, strings.TrimSpace(tracker))
}

// resolveInjectClients selects the configured torrent clients that should receive
// an injected torrent. Explicit client overrides take precedence, then a
// non-empty injecting_client_list, then default_torrent_client. Configured
// selectors are authoritative: if a non-empty selector set resolves to no
// clients, lower-priority fallbacks are skipped.
func resolveInjectClients(cfg config.Config, overrides api.ClientOverrides, trackerClientOverride bool) map[string]config.TorrentClientConfig {
	clients := cfg.TorrentClients
	if len(clients) == 0 {
		return nil
	}

	if overrides.Client != nil && strings.TrimSpace(*overrides.Client) != "" {
		if isDisableSelector(*overrides.Client) && !trackerClientOverride {
			return disabledTorrentClientSelection()
		}
		return selectTorrentClients(clients, []string{*overrides.Client}, trackerClientOverride)
	}

	if hasDisableOnlySelector(cfg.ClientSetup.InjectClients) {
		return disabledTorrentClientSelection()
	}
	if hasNonBlankSelector(cfg.ClientSetup.InjectClients) {
		return selectTorrentClients(clients, cfg.ClientSetup.InjectClients, false)
	}

	if strings.TrimSpace(cfg.ClientSetup.DefaultClient) != "" {
		if isDisableSelector(cfg.ClientSetup.DefaultClient) {
			return disabledTorrentClientSelection()
		}
		return selectTorrentClients(clients, []string{cfg.ClientSetup.DefaultClient}, false)
	}

	if len(clients) == 1 {
		for name, client := range clients {
			return map[string]config.TorrentClientConfig{name: client}
		}
	}

	return nil
}

// hasNonBlankSelector reports whether a selector list contains at least one
// real client name. A lone "none" selector is handled separately as an
// explicit disable sentinel.
func hasNonBlankSelector(selected []string) bool {
	for _, value := range selected {
		if strings.TrimSpace(value) != "" && !isDisableSelector(value) {
			return true
		}
	}
	return false
}

// hasDisableOnlySelector reports whether the selector list contains only blank
// values and "none", with at least one "none" entry.
func hasDisableOnlySelector(selected []string) bool {
	hasDisable := false
	for _, value := range selected {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if !isDisableSelector(trimmed) {
			return false
		}
		hasDisable = true
	}
	return hasDisable
}

// isDisableSelector recognizes the literal selector used in config to disable
// torrent injection or search fallback. Client configs with Type "disabled" are
// detected later after a real client has been selected.
func isDisableSelector(selected string) bool {
	return strings.EqualFold(strings.TrimSpace(selected), "none")
}

// disabledTorrentClientSelection returns a synthetic selected client set that
// carries the same no-op behavior as a configured client with Type "none".
func disabledTorrentClientSelection() map[string]config.TorrentClientConfig {
	return map[string]config.TorrentClientConfig{
		"none": {Type: "none"},
	}
}

// selectTorrentClients returns configured clients selected by name. Blank,
// unknown, and global disable selectors are ignored; tracker-scoped selectors
// may resolve a configured client named "none". Ambiguous case-insensitive
// selectors are ignored rather than letting map iteration order choose a target.
// Duplicate selectors are collapsed only after they resolve to the same configured
// client, so exact case-variant client names can both be selected.
func selectTorrentClients(clients map[string]config.TorrentClientConfig, selected []string, allowDisableSelector bool) map[string]config.TorrentClientConfig {
	if len(clients) == 0 || len(selected) == 0 {
		return nil
	}

	matches := make(map[string]config.TorrentClientConfig)
	seenClients := make(map[string]struct{}, len(selected))
	for _, value := range selected {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || isDisableSelector(value) && !allowDisableSelector {
			continue
		}
		name, client, ok := lookupTorrentClientConfig(clients, value)
		if !ok {
			continue
		}
		if _, ok := seenClients[name]; ok {
			continue
		}
		seenClients[name] = struct{}{}
		matches[name] = client
	}
	if len(matches) == 0 {
		return nil
	}
	return matches
}

// lookupTorrentClientConfig returns the configured client using the original map
// key casing when selected matches exactly or has exactly one case-insensitive
// match. Ambiguous exact or folded matches are rejected.
func lookupTorrentClientConfig(clients map[string]config.TorrentClientConfig, selected string) (string, config.TorrentClientConfig, bool) {
	name, ok := config.ResolveTorrentClientName(clients, selected)
	if !ok {
		return "", config.TorrentClientConfig{}, false
	}
	return name, clients[name], true
}

// withURLCapableInjectFallback replaces empty or URL-incompatible global/default
// selections with configured qbit/qui clients for URL-only injection. The
// original selection is not merged into the fallback set, so unsupported client
// types cannot fail an otherwise valid URL fallback. Selected none/disabled
// clients are authoritative and suppress fallback fanout.
func withURLCapableInjectFallback(selected, configured map[string]config.TorrentClientConfig) map[string]config.TorrentClientConfig {
	if hasDisabledTorrentClient(selected) {
		return selected
	}
	if hasURLCapableTorrentClient(selected) {
		return selected
	}

	fallback := urlCapableTorrentClients(configured)
	if len(fallback) == 0 {
		return selected
	}

	return maps.Clone(fallback)
}

// hasDisabledTorrentClient reports whether the selected set explicitly disables
// injection, which must not fan out into fallback clients.
func hasDisabledTorrentClient(clients map[string]config.TorrentClientConfig) bool {
	for _, client := range clients {
		switch strings.ToLower(strings.TrimSpace(client.ClientType())) {
		case "none", "disabled":
			return true
		}
	}
	return false
}

// hasURLCapableTorrentClient reports whether any selected client type can add a
// torrent by URL.
func hasURLCapableTorrentClient(clients map[string]config.TorrentClientConfig) bool {
	for _, client := range clients {
		if isURLCapableTorrentClient(client) {
			return true
		}
	}
	return false
}

// urlCapableTorrentClients returns every configured client that can add a
// torrent by URL and permits fallback fanout.
func urlCapableTorrentClients(clients map[string]config.TorrentClientConfig) map[string]config.TorrentClientConfig {
	matches := make(map[string]config.TorrentClientConfig)
	for name, client := range clients {
		if client.FallbackAllowed() && isURLCapableTorrentClient(client) {
			matches[name] = client
		}
	}
	if len(matches) == 0 {
		return nil
	}
	return matches
}

// isURLCapableTorrentClient reports whether a client type supports URL adds.
func isURLCapableTorrentClient(client config.TorrentClientConfig) bool {
	switch strings.ToLower(strings.TrimSpace(client.ClientType())) {
	case "qbit", "qbittorrent", "qui":
		return true
	default:
		return false
	}
}

func applyClientOverrides(client config.TorrentClientConfig, overrides api.ClientOverrides) config.TorrentClientConfig {
	if overrides.QbitCategory != nil {
		client.Category = strings.TrimSpace(*overrides.QbitCategory)
		client.QbitCategoryValue = strings.TrimSpace(*overrides.QbitCategory)
	}
	if overrides.QbitTag != nil {
		trimmed := strings.TrimSpace(*overrides.QbitTag)
		client.Tags = nil
		client.QbitTagsValue = nil
		client.QbitTag = trimmed
	}
	return client
}
