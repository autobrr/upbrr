// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrentclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	slashpath "path" //nolint:depguard // Normalizes client-visible slash-delimited paths independently of the host OS.
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/autobrr/upbrr/internal/config"
	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/logging"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/services/db"
	"github.com/autobrr/upbrr/internal/torrent"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"

	"github.com/autobrr/go-torrent/metainfo"

	qbittorrent "github.com/autobrr/go-qbittorrent"
)

const (
	max16PieceSize     = 16 * 1024 * 1024
	proxySearchTimeout = 15 * time.Second
)

// trackerPattern associates a tracker endpoint with the expression used to
// extract its torrent identifier.
type trackerPattern struct {
	trackerURLs      []string
	commentURLs      []string
	pattern          *regexp.Regexp
	workingTrackerID string
	inferMatchFromID bool
}

func buildTrackerIDPatterns(registry *trackers.Registry) map[string]trackerPattern {
	patterns := make(map[string]trackerPattern)
	for _, tracker := range registry.Names() {
		policy, ok := registry.LookupTorrentIdentityPolicy(tracker)
		if !ok {
			continue
		}
		var pattern *regexp.Regexp
		if policy.DetailIDPattern != "" {
			pattern = regexp.MustCompile(policy.DetailIDPattern)
		}
		patterns[strings.ToLower(tracker)] = trackerPattern{
			trackerURLs:      append([]string(nil), policy.TrackerURLPatterns...),
			commentURLs:      append([]string(nil), policy.CommentURLPatterns...),
			pattern:          pattern,
			workingTrackerID: policy.WorkingTrackerID,
			inferMatchFromID: policy.InferMatchFromResolvedID,
		}
	}
	return patterns
}

// proxySearchResponse models the torrent list returned by the Qui search proxy.
type proxySearchResponse struct {
	Torrents []qbittorrent.Torrent `json:"torrents"`
}

// validatedTorrentSelection records validated client matches and the single
// torrent file, if any, that is safe to reuse for the searched source.
type validatedTorrentSelection struct {
	infoHash            string
	torrentPath         string
	torrentDataVerified bool
	foundPreferred      string
	matches             []api.TorrentMatch
	metadataMatches     []api.TorrentMatch
	candidates          []api.ClientTorrentCandidate
	sizes               []api.TorrentSourceSizeEvidence
}

// torrentDataValidation classifies exported torrent metadata separately for
// tracker provenance and for saving as this source's reusable torrent file.
type torrentDataValidation struct {
	needsTailHash bool
	// reusable means the exported torrent file can be saved and used for this source.
	reusable bool
	// clientMatch means the client torrent is valid for tracker provenance. Some
	// path mismatches intentionally set this without allowing torrent-file reuse.
	clientMatch bool
	pieceSize   int64
	infoHash    string
	reason      string
}

const primaryVideoOnly = "primary_video_only"

func (v torrentDataValidation) matchesSourceContent() bool {
	return v.reusable || v.reason == "single_file_extraction" || v.reason == "single_file_alternative" || v.reason == primaryVideoOnly
}

// SearchPathedTorrents searches selected qBittorrent or Qui clients in
// configured order, retaining tracker metadata independently of artifact
// selection and preferring compatible torrents by the active piece-size policy.
// An explicit InfoHash first selects evidence whose exported file layout matches
// the local source or can safely shed a single-file folder wrapper, independently
// of client save paths and without hashing media bytes. A miss is reported and falls back to ordinary discovery.
//
// A reusable export is stripped of announce, comment, and web-seed metadata and
// retained as a content-addressed mode-0600 snapshot below the configured DB
// temporary directory, alongside the generic export cache. A requested
// force recheck also mutates direct qBittorrent state and waits for checking to
// finish. Client-level failures abort ordinary search; exact-hash lookup and its
// policy retries try other clients first. Property or tracker lookup
// failures degrade individual records, while export failures retain available
// client metadata.
func (s *Service) SearchPathedTorrents(ctx context.Context, meta api.ClientSubject) (result api.ClientSearchResult, err error) {
	view := *s
	view.logger = logging.FromContext(ctx, s.logger)
	s = &view

	if shouldForceRecheck(meta.ClientOverrides) {
		if err := s.liveTest.RejectMutation(api.OperationKindClientInjection); err != nil {
			s.logger.Warnf("clients: recheck state=blocked reason=live_test")
			return api.ClientSearchResult{}, fmt.Errorf("live-test client recheck: %w", err)
		}
	}
	defer func() {
		if err != nil {
			s.logger.Warnf("clients: pathed search blocked err=%s", redaction.RedactValue(err.Error(), nil))
		}
	}()

	if strings.TrimSpace(meta.SourcePath) == "" {
		return api.ClientSearchResult{}, internalerrors.ErrInvalidInput
	}
	meta.InfoHash = normalizeQbitHash(meta.InfoHash)
	if meta.CompareSourceSizes {
		meta.FindAllCandidates = true
	}
	if meta.InfoHash != "" && !meta.FindAllCandidates {
		if selected, found, lookupErr := s.searchRequestedTorrent(ctx, meta); lookupErr != nil {
			return api.ClientSearchResult{}, lookupErr
		} else if found {
			return selected, nil
		}
		if name := namedSearchClient(meta.ClientOverrides); name != "" {
			s.logger.Errorf(
				"clients: requested infohash could not be matched to source content in selected client %q; ignoring it and continuing ordinary discovery",
				redaction.RedactValue(name, nil),
			)
		} else {
			s.logger.Errorf(
				"clients: requested infohash could not be matched to source content in available clients; ignoring it and continuing ordinary discovery",
			)
		}
	}
	clients, usedFallback := resolveSearchClients(s.cfg, meta.ClientOverrides)
	infoHashRetry := meta.InfoHash != "" && meta.FindAllCandidates
	if infoHashRetry {
		clients = resolveInfoHashSearchClients(s.cfg, meta.ClientOverrides)
	}
	// A size comparison searches the pinned hash exactly and its name-matched
	// siblings. Policy-driven retries keep the lookup's client scope but remove
	// its hash filter when the preferred artifact cannot satisfy tracker limits.
	pinned := ""
	forcePinRecheck := meta.ClientOverrides.ForceRecheck
	if meta.CompareSourceSizes {
		pinned = meta.InfoHash
		if pinned != "" {
			meta.ClientOverrides.ForceRecheck = nil
		}
	}
	meta.InfoHash = ""

	result = api.ClientSearchResult{PieceSizeConstraint: "16MiB"}
	var inventory *torrent.SubmissionContentInventory
	if meta.CompareSourceSizes {
		local, fingerprint, err := torrent.ResolveSourceSizeInventory(api.TorrentSubject{
			SourcePath: meta.SourcePath,
			FileList:   meta.FileList,
			DiscType:   meta.DiscType,
			KeepFolder: meta.KeepFolder,
		})
		if err != nil {
			return api.ClientSearchResult{}, fmt.Errorf("clients: source size inventory: %w", err)
		}
		if fingerprint != "" {
			result.SourceSizeInventory = fingerprint
			inventory = &local
		}
	}
	s.logger.Tracef("clients: pathed search start source=%s constraints=%q", meta.SourcePath, "16MiB")

	if len(clients) == 0 {
		s.logger.Debugf("clients: no search clients configured (default_torrent_client/searching_client_list), skipping pathed search")
		return result, nil
	}
	if usedFallback {
		s.logger.Debugf("clients: no default search client set; searching all qBittorrent clients (%d)", len(clients))
	}
	s.logger.Tracef("clients: pathed search clients=%s", strings.Join(clients, ","))
	s.logger.Debugf("clients: pathed search for %s (clients=%d constraints=%q)", meta.SourcePath, len(clients), "16MiB")

	allMatches := make([]api.TorrentMatch, 0)
	var metadataMatches []api.TorrentMatch
	pinFound := false
	var bestPiece int64

	for _, name := range clients {
		select {
		case <-ctx.Done():
			return api.ClientSearchResult{}, fmt.Errorf("context canceled: %w", ctx.Err())
		default:
		}

		s.logger.Tracef("clients: pathed search running for client %s", name)

		clientCfg, ok := s.cfg.TorrentClients[name]
		if !ok {
			s.logger.Debugf("clients: search client %s not found in config", name)
			continue
		}

		clientType := strings.ToLower(strings.TrimSpace(clientCfg.ClientType()))
		if clientType != "qbit" && clientType != "qbittorrent" && clientType != "qui" {
			s.logger.Debugf("clients: search client %s is not qBittorrent (type=%s)", name, clientType)
			continue
		}

		previousPinFound := pinFound
		var pinnedResult api.ClientSearchResult
		var pinnedMatches []api.TorrentMatch
		exactLookedUp := false
		if pinned != "" {
			pinnedMeta := meta
			pinnedMeta.InfoHash = pinned
			if !pinFound {
				pinnedMeta.ClientOverrides.ForceRecheck = forcePinRecheck
			}
			var pinErr error
			pinnedResult, pinnedMatches, pinErr = s.searchQbitClient(ctx, name, clientCfg, pinnedMeta, inventory)
			switch {
			case pinErr == nil:
				exactLookedUp = true
				if !pinFound && len(pinnedResult.TorrentCandidates) > 0 {
					pinFound = true
					metadataMatches = pinnedMatches
				}
			case ctx.Err() != nil || errors.Is(pinErr, internalerrors.ErrClientRecheckFailed):
				return api.ClientSearchResult{}, pinErr
			default:
				result.SourceSizeSearchIncomplete = true
				s.logger.Debugf("clients: pinned torrent lookup unavailable client=%s", name)
			}
		}
		clientResult, matches, err := s.searchQbitClient(ctx, name, clientCfg, meta, inventory)
		if err != nil {
			if (!infoHashRetry && !meta.CompareSourceSizes) || ctx.Err() != nil || errors.Is(err, internalerrors.ErrClientRecheckFailed) {
				return api.ClientSearchResult{}, err
			}
			result.SourceSizeSearchIncomplete = result.SourceSizeSearchIncomplete || meta.CompareSourceSizes
			s.logger.Debugf("clients: candidate search unavailable client=%s", name)
		}
		if exactLookedUp {
			clientResult, matches = mergePinnedClientResult(pinned, pinnedResult, pinnedMatches, clientResult, matches)
		} else if pinned != "" {
			clientResult.TorrentCandidates = slices.DeleteFunc(clientResult.TorrentCandidates, func(candidate api.ClientTorrentCandidate) bool {
				return strings.EqualFold(candidate.InfoHash, pinned)
			})
		}
		if pinned == "" {
			for _, match := range clientResult.TorrentComments {
				if !slices.ContainsFunc(clientResult.TorrentSourceSizes, func(item api.TorrentSourceSizeEvidence) bool {
					return strings.EqualFold(item.InfoHash, match.Hash) && item.Status == api.TorrentSourceSizeMismatched
				}) {
					metadataMatches = append(metadataMatches, match)
				}
			}
		}
		s.logger.Tracef(
			"clients: pathed search client %s results matches=%d trackerMatch=%t preferred=%q",
			name,
			len(matches),
			clientResult.FoundTrackerMatch,
			clientResult.FoundPreferredPiece,
		)
		result.TorrentSourceSizes = append(result.TorrentSourceSizes, clientResult.TorrentSourceSizes...)
		result.SourceSizeSearchIncomplete = result.SourceSizeSearchIncomplete || clientResult.SourceSizeSearchIncomplete ||
			slices.ContainsFunc(clientResult.TorrentSourceSizes, func(item api.TorrentSourceSizeEvidence) bool {
				return item.Status == api.TorrentSourceSizeUnavailable
			})
		if len(matches) == 0 {
			s.logger.Debugf("clients: no torrent matches found in %s", name)
			continue
		}

		if clientResult.TorrentPath != "" {
			if candidate, err := metainfo.LoadFromFile(clientResult.TorrentPath); err == nil {
				// A pinned exact torrent outranks siblings with better piece sizes.
				pinnedPath := !previousPinFound && pinFound
				if info, err := candidate.UnmarshalInfo(); err == nil && !previousPinFound &&
					(result.TorrentPath == "" || pinnedPath || shouldReplaceBest(info.PieceLength, bestPiece)) {
					bestPiece = info.PieceLength
					result.InfoHash = clientResult.InfoHash
					result.TorrentPath = clientResult.TorrentPath
					result.TorrentDataVerified = clientResult.TorrentDataVerified
					result.FoundPreferredPiece = clientResult.FoundPreferredPiece
				}
			}
		}
		result.TorrentCandidates = append(result.TorrentCandidates, clientResult.TorrentCandidates...)
		if result.TorrentPath == "" && clientResult.FoundPreferredPiece != "" {
			result.FoundPreferredPiece = clientResult.FoundPreferredPiece
		}
		allMatches = append(allMatches, matches...)

		preferred := strings.ToLower(strings.TrimSpace(s.cfg.Trackers.PreferredTracker))
		_, knownPreferred := s.trackerPatterns[preferred]
		metadataSatisfied := preferred == "" || !knownPreferred ||
			collectTrackerIDs(allMatches, []string{preferred})[preferred] != "" ||
			hasMatchedTracker(collectMatchedTrackers(allMatches, s.trackerPatterns), preferred)
		if !meta.FindAllCandidates && metadataSatisfied && shouldStopSearch(clientResult.FoundPreferredPiece) {
			s.logger.Tracef("clients: stopping pathed search after %s (preferred=%q)", name, clientResult.FoundPreferredPiece)
			break
		}
	}

	if len(allMatches) == 0 {
		s.logger.Debugf("clients: pathed search yielded no matches")
		return result, nil
	}

	priority := effectiveTrackerPriority(s.cfg, s.trackerPriority)
	sortMatchingTorrents(allMatches, priority)
	sortMatchingTorrents(metadataMatches, priority)
	result.TorrentComments = metadataMatches
	result.TrackerIDs = collectTrackerIDs(metadataMatches, priority)
	result.MatchedTrackers = ensureMatchedTrackersForKnownIDs(
		collectMatchedTrackers(allMatches, s.trackerPatterns), collectTrackerIDs(allMatches, priority), s.trackerPatterns,
	)
	result.MetadataMatchedTrackers = ensureMatchedTrackersForKnownIDs(
		collectMatchedTrackers(metadataMatches, s.trackerPatterns),
		result.TrackerIDs,
		s.trackerPatterns,
	)
	result.FoundTrackerMatch = hasTrackerIDMatch(metadataMatches) || len(result.MetadataMatchedTrackers) > 0
	s.logger.Debugf("clients: pathed search found %d matches", len(allMatches))
	logPathedSearchMatches(s.logger, allMatches)

	return result, nil
}

// mergePinnedClientResult replaces name-search evidence for the pinned hash with
// the exact lookup, whose export validation is strict about the source layout.
func mergePinnedClientResult(
	pinned string,
	exact api.ClientSearchResult,
	exactMatches []api.TorrentMatch,
	scanned api.ClientSearchResult,
	scannedMatches []api.TorrentMatch,
) (api.ClientSearchResult, []api.TorrentMatch) {
	samePinned := func(hash string) bool { return strings.EqualFold(normalizeQbitHash(hash), pinned) }
	scanned.TorrentSourceSizes = append(slices.Clone(exact.TorrentSourceSizes), slices.DeleteFunc(
		slices.Clone(scanned.TorrentSourceSizes),
		func(item api.TorrentSourceSizeEvidence) bool { return samePinned(item.InfoHash) },
	)...)
	scanned.TorrentCandidates = append(slices.Clone(exact.TorrentCandidates), slices.DeleteFunc(
		slices.Clone(scanned.TorrentCandidates),
		func(item api.ClientTorrentCandidate) bool { return samePinned(item.InfoHash) },
	)...)
	if exact.TorrentPath != "" || samePinned(scanned.InfoHash) {
		scanned.InfoHash, scanned.TorrentPath, scanned.TorrentDataVerified = exact.InfoHash, exact.TorrentPath, exact.TorrentDataVerified
	}
	matches := append(slices.Clone(exactMatches), slices.DeleteFunc(
		slices.Clone(scannedMatches),
		func(match api.TorrentMatch) bool { return samePinned(match.Hash) },
	)...)
	return scanned, matches
}

// searchRequestedTorrent tries the default client before other available clients.
// An explicitly named client remains authoritative. Export validation is shared
// with ordinary discovery and checks source file names, sizes and layout without
// hashing media bytes. Transport failures do not prevent trying another client,
// while cancellation stops the lookup.
func (s *Service) searchRequestedTorrent(ctx context.Context, meta api.ClientSubject) (api.ClientSearchResult, bool, error) {
	for _, name := range resolveInfoHashSearchClients(s.cfg, meta.ClientOverrides) {
		clientCfg := s.cfg.TorrentClients[name]
		clientType := strings.ToLower(strings.TrimSpace(clientCfg.ClientType()))
		if clientType != "qbit" && clientType != "qbittorrent" && clientType != "qui" {
			continue
		}
		selected, matches, err := s.searchQbitClient(ctx, name, clientCfg, meta, nil)
		if ctx.Err() != nil {
			return api.ClientSearchResult{}, false, fmt.Errorf("clients: requested infohash lookup canceled: %w", ctx.Err())
		}
		if err != nil {
			if errors.Is(err, internalerrors.ErrClientRecheckFailed) {
				return api.ClientSearchResult{}, false, err
			}
			s.logger.Debugf("clients: requested infohash lookup unavailable client=%s", name)
			continue
		}
		if len(matches) == 0 {
			continue
		}
		if selected.TorrentPath != "" || (selected.InfoHash == meta.InfoHash && len(selected.TorrentCandidates) > 0) {
			return selected, true, nil
		}
	}
	return api.ClientSearchResult{}, false, nil
}

// resolveInfoHashSearchClients keeps exact lookup and policy retries in the same
// client scope, overriding configured search lists and disabled selectors.
func resolveInfoHashSearchClients(cfg config.Config, overrides api.ClientOverrides) []string {
	if namedSearchClient(overrides) != "" {
		clients, _ := resolveSearchClients(cfg, overrides)
		return clients
	}
	preferred := selectSearchClientNames(cfg.TorrentClients, []string{cfg.ClientSetup.DefaultClient})
	return dedupeStrings(append(preferred, slices.Sorted(maps.Keys(cfg.TorrentClients))...))
}

func namedSearchClient(overrides api.ClientOverrides) string {
	if overrides.Client == nil {
		return ""
	}
	name := strings.TrimSpace(*overrides.Client)
	if strings.EqualFold(name, "none") {
		return ""
	}
	return name
}

func logPathedSearchMatches(logger api.Logger, matches []api.TorrentMatch) {
	if logger == nil {
		return
	}
	for idx, match := range matches {
		logger.Tracef(
			"clients: pathed search match #%d name=%q hash=[REDACTED] size=%d seeders=[REDACTED] category=%q working_tracker=%t tracker_ids=%q save_path=[REDACTED] content_path=%q",
			idx+1,
			match.Name,
			match.Size,
			match.Category,
			match.HasWorkingTracker,
			formatTrackerMatches(match.TrackerURLs),
			pathutil.Base(match.ContentPath),
		)
	}
}

func formatTrackerMatches(matches []api.TrackerMatch) string {
	if len(matches) == 0 {
		return ""
	}
	formatted := make([]string, 0, len(matches))
	for _, match := range matches {
		id := strings.ToUpper(strings.TrimSpace(match.ID))
		if id == "" {
			continue
		}
		trackerID := strings.TrimSpace(match.TrackerID)
		if trackerID != "" {
			formatted = append(formatted, id+":[REDACTED]")
			continue
		}
		formatted = append(formatted, id)
	}
	sort.Strings(formatted)
	return strings.Join(formatted, ",")
}

// resolveSearchClients returns configured qbit/qui client names for pathed
// search. Explicit overrides, searching_client_list, and default_torrent_client
// are authoritative after normalization. Blank search list entries do not block
// default_torrent_client, while "none" disables implicit fallback. The boolean
// reports only whether the implicit all qbit/qui fallback was used.
func resolveSearchClients(cfg config.Config, overrides api.ClientOverrides) ([]string, bool) {
	if overrides.Client != nil {
		requested := strings.TrimSpace(*overrides.Client)
		if requested == "" || strings.EqualFold(requested, "none") {
			return nil, false
		}
		if name, _, ok := lookupTorrentClientConfig(cfg.TorrentClients, *overrides.Client); ok {
			return []string{name}, false
		}
		return nil, false
	}

	values := make([]string, 0)
	if hasSearchDisableSelector(cfg.ClientSetup.SearchClients) {
		return selectSearchClientNames(cfg.TorrentClients, cfg.ClientSetup.SearchClients), false
	}
	if hasNonBlankSearchSelector(cfg.ClientSetup.SearchClients) {
		values = append(values, cfg.ClientSetup.SearchClients...)
	} else if strings.TrimSpace(cfg.ClientSetup.DefaultClient) != "" {
		values = append(values, cfg.ClientSetup.DefaultClient)
	}

	if hasSearchDisableSelector(values) {
		return selectSearchClientNames(cfg.TorrentClients, values), false
	}
	if hasNonBlankSearchSelector(values) {
		return selectSearchClientNames(cfg.TorrentClients, values), false
	}

	clientNames := make([]string, 0, len(cfg.TorrentClients))
	for name := range cfg.TorrentClients {
		clientNames = append(clientNames, name)
	}
	sort.Strings(clientNames)
	result := make([]string, 0, len(clientNames))
	for _, name := range clientNames {
		clientType := strings.ToLower(strings.TrimSpace(cfg.TorrentClients[name].ClientType()))
		if clientType != "qbit" && clientType != "qbittorrent" && clientType != "qui" {
			continue
		}
		result = append(result, name)
	}

	return result, len(result) > 0
}

// hasNonBlankSearchSelector reports whether configured search selectors should
// suppress lower-priority selectors after blank and "none" entries are ignored.
func hasNonBlankSearchSelector(selected []string) bool {
	for _, value := range selected {
		trimmed := strings.TrimSpace(value)
		if trimmed != "" && !strings.EqualFold(trimmed, "none") {
			return true
		}
	}
	return false
}

// hasSearchDisableSelector reports whether a selector list explicitly disables
// search. "none" is authoritative when no usable client selector accompanies it.
func hasSearchDisableSelector(selected []string) bool {
	hasNone := false
	for _, value := range selected {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if !strings.EqualFold(trimmed, "none") {
			return false
		}
		hasNone = true
	}
	return hasNone
}

// selectSearchClientNames resolves configured search selectors to canonical map
// keys. Unknown and ambiguous selectors are ignored rather than returned as raw
// names for callers to skip later.
func selectSearchClientNames(clients map[string]config.TorrentClientConfig, selected []string) []string {
	if len(clients) == 0 || len(selected) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(selected))
	result := make([]string, 0, len(selected))
	for _, value := range selected {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || strings.EqualFold(trimmed, "none") {
			continue
		}
		name, _, ok := lookupTorrentClientConfig(clients, value)
		if !ok {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		result = append(result, name)
	}
	return result
}

func (s *Service) searchQbitClient(
	ctx context.Context,
	name string,
	clientCfg config.TorrentClientConfig,
	meta api.ClientSubject,
	inventory *torrent.SubmissionContentInventory,
) (searchResult api.ClientSearchResult, matchesResult []api.TorrentMatch, err error) {
	defer func() { err = safeClientError(err, clientCfg.QbitHost()) }()
	searchTerms := buildSearchTerms(meta)
	if len(searchTerms) == 0 {
		s.logger.Debugf("clients: %s search term empty for source=%s", name, meta.SourcePath)
		return api.ClientSearchResult{}, nil, internalerrors.ErrInvalidInput
	}

	s.logger.Tracef("clients: searching qBittorrent client %s for %s", name, strings.Join(searchTerms, ", "))

	useProxy := clientCfg.UsesQuiProxy()
	var (
		qbitClient   *qbittorrent.Client
		httpClient   *http.Client
		proxyBaseURL string
	)

	if useProxy {
		proxyBaseURL = strings.TrimRight(strings.TrimSpace(clientCfg.QuiProxyURL), "/")
		if proxyBaseURL == "" {
			return api.ClientSearchResult{}, nil, fmt.Errorf("clients: %s proxy url is required", name)
		}
		s.logger.Tracef("clients: %s searching via qBittorrent proxy", name)
		httpClient = qbittorrent.NewClient(qbittorrent.Config{
			Host:          proxyBaseURL,
			Timeout:       int(proxySearchTimeout.Seconds()),
			TLSSkipVerify: clientCfg.QbitTLSSkipVerify(),
		}).GetHTTPClient()
	} else {
		host := strings.TrimSpace(clientCfg.QbitHost())
		if host == "" {
			return api.ClientSearchResult{}, nil, fmt.Errorf("clients: %s qbit host is required", name)
		}
		s.logger.Tracef("clients: %s searching via qBittorrent WebAPI", name)
		qbitClient = qbittorrent.NewClient(qbittorrent.Config{
			Host:          host,
			Username:      strings.TrimSpace(clientCfg.QbitUsername()),
			Password:      strings.TrimSpace(clientCfg.QbitPassword()),
			TLSSkipVerify: clientCfg.QbitTLSSkipVerify(),
		})
		if err := qbitClient.LoginCtx(ctx); err != nil {
			return api.ClientSearchResult{}, nil, fmt.Errorf("clients: %s qbit login: %w", name, err)
		}
	}

	// Size comparison also finds renamed packages and video-only duplicates.
	// The export must still establish the selected content.
	var sourceBytes, primaryVideoBytes int64
	if inventory != nil {
		for _, file := range inventory.Files {
			sourceBytes += file.Size
			if file.LocalPath == meta.DuplicateVideoPath {
				primaryVideoBytes = file.Size
			}
		}
	}
	sizeMatches := func(torrent qbittorrent.Torrent) bool {
		total := torrent.TotalSize
		if total <= 0 {
			total = torrent.Size
		}
		return total > 0 && (total == sourceBytes || total == primaryVideoBytes)
	}

	var torrents []qbittorrent.Torrent
	var sizeSearchIncomplete bool
	if useProxy {
		var items []qbittorrent.Torrent
		var err error
		if meta.InfoHash != "" {
			parsed, buildErr := buildProxySearchURL(proxyBaseURL, "")
			if buildErr != nil {
				return api.ClientSearchResult{}, nil, buildErr
			}
			parsed.Path = strings.TrimSuffix(parsed.Path, "/search") + "/info"
			query := parsed.Query()
			query.Del("filter")
			query.Del("search")
			query.Set("hashes", meta.InfoHash)
			parsed.RawQuery = query.Encode()
			items, err = fetchProxyTorrents(ctx, httpClient, parsed.String())
			if errors.Is(err, qbittorrent.ErrTorrentNotFound) {
				err = nil
			}
		} else {
			items, err = searchProxyTorrentTerms(ctx, httpClient, proxyBaseURL, searchTerms)
			if sourceBytes > 0 {
				listed, listErr := appendProxyMatches(ctx, httpClient, proxyBaseURL, items, func(candidate qbittorrent.Torrent) bool {
					return sizeMatches(candidate) || torrentMatchesMeta(candidate, meta)
				})
				if listErr == nil {
					items, err = listed, nil
				} else {
					sizeSearchIncomplete = true
				}
			}
		}
		if err != nil {
			return api.ClientSearchResult{}, nil, err
		}
		torrents = items
	} else {
		// Native WebAPI cannot filter by release name. Keep the full list so
		// older compatible candidates can reach the local matching gates.
		options := qbittorrent.TorrentFilterOptions{Sort: "added_on", Reverse: true}
		if meta.InfoHash != "" {
			options.Hashes = []string{meta.InfoHash}
		}
		items, err := qbitClient.GetTorrentsCtx(ctx, options)
		// The client's retry error need not retain the request's cancellation.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return api.ClientSearchResult{}, nil, fmt.Errorf("clients: %s qbit list: %w", name, ctxErr)
		}
		if err != nil {
			return api.ClientSearchResult{}, nil, fmt.Errorf("clients: %s qbit list: %w", name, err)
		}
		torrents = items
	}
	s.logger.Tracef("clients: %s fetched %d torrents", name, len(torrents))

	if len(torrents) == 0 {
		return api.ClientSearchResult{SourceSizeSearchIncomplete: sizeSearchIncomplete}, nil, nil
	}

	priorityOrder := effectiveTrackerPriority(s.cfg, s.trackerPriority)
	matches := make([]api.TorrentMatch, 0)
	dataVerifiedByHash := make(map[string]bool)
	nameMatched := 0
	sizeMatched := 0

	for _, torrent := range torrents {
		select {
		case <-ctx.Done():
			return api.ClientSearchResult{}, nil, fmt.Errorf("context canceled: %w", ctx.Err())
		default:
		}

		if meta.InfoHash != "" {
			if normalizeQbitHash(torrent.Hash) != meta.InfoHash {
				continue
			}
		} else if !torrentMatchesMeta(torrent, meta) {
			if !sizeMatches(torrent) {
				continue
			}
			sizeMatched++
		}
		nameMatched++

		comment := strings.TrimSpace(torrent.Comment)
		props, err := fetchTorrentProperties(ctx, qbitClient, httpClient, proxyBaseURL, torrent.Hash, useProxy)
		if err != nil {
			s.logger.Debugf("clients: %s properties lookup failed for %s: %v", name, torrent.Name, safeClientError(err, clientCfg.QbitHost()))
		} else if comment == "" {
			comment = strings.TrimSpace(props.Comment)
		}

		trackers, err := fetchTorrentTrackers(ctx, qbitClient, httpClient, proxyBaseURL, torrent.Hash, useProxy, torrent.Trackers)
		if err != nil {
			s.logger.Debugf("clients: %s trackers lookup failed for %s: %v", name, torrent.Name, safeClientError(err, clientCfg.QbitHost()))
		}

		trackerURLs := collectTrackerURLs(torrent.Tracker, trackers)

		hasWorkingTracker := useProxy
		if !useProxy {
			for _, tracker := range trackers {
				if tracker.Status == qbittorrent.TrackerStatusOK {
					hasWorkingTracker = true
					break
				}
			}
		}

		trackerMatches, trackerFound := extractTrackerMatchesWithPatterns(comment, trackerURLs, hasWorkingTracker, priorityOrder, s.trackerPatterns)

		match := api.TorrentMatch{
			Hash:              torrent.Hash,
			Name:              torrent.Name,
			SavePath:          torrent.SavePath,
			ContentPath:       torrent.ContentPath,
			Size:              torrent.Size,
			Category:          torrent.Category,
			Seeders:           torrent.NumComplete,
			Tracker:           torrent.Tracker,
			HasWorkingTracker: hasWorkingTracker,
			Comment:           comment,
			TrackerURLsRaw:    trackerURLs,
			TrackerURLs:       trackerMatches,
			MatchedTrackers:   matchTrackerURLs(trackerURLs, s.trackerPatterns),
			HasTracker:        trackerFound,
		}
		matches = append(matches, match)
		if hash := normalizeQbitHash(torrent.Hash); hash != "" {
			verified := !shouldForceRecheck(meta.ClientOverrides) && qbitTorrentDataVerified(torrent, meta, clientCfg)
			dataVerifiedByHash[hash] = dataVerifiedByHash[hash] || verified
		}
	}

	s.logger.Tracef("clients: %s name-matched %d of %d torrents (size-only=%d)", name, nameMatched, len(torrents), sizeMatched)

	if len(matches) == 0 {
		s.logger.Debugf("clients: %s no matching torrent names (checked %d)", name, len(torrents))
		return api.ClientSearchResult{SourceSizeSearchIncomplete: sizeSearchIncomplete}, nil, nil
	}
	s.logger.Tracef("clients: %s matched %d torrents", name, len(matches))

	clientEndpoint := proxyBaseURL
	if !useProxy {
		clientEndpoint = clientCfg.QbitHost()
	}
	selection, err := s.selectValidTorrent(ctx, meta, matches, dataVerifiedByHash, qbitClient, httpClient, clientEndpoint, useProxy, inventory, clientCfg)
	if err != nil {
		return api.ClientSearchResult{}, nil, err
	}
	if meta.CompareSourceSizes {
		for i := range selection.sizes {
			selection.sizes[i].Client = name
		}
		for i := range selection.candidates {
			selection.candidates[i].Client = name
		}
	}
	sortMatchingTorrents(selection.matches, priorityOrder)
	sortMatchingTorrents(selection.metadataMatches, priorityOrder)
	s.logger.Tracef("clients: %s validated %d of %d matched torrents", name, len(selection.matches), len(matches))

	trackerIDs := collectTrackerIDs(selection.metadataMatches, priorityOrder)
	metadataMatchedTrackers := ensureMatchedTrackersForKnownIDs(
		collectMatchedTrackers(selection.metadataMatches, s.trackerPatterns), trackerIDs, s.trackerPatterns,
	)
	matchedTrackers := ensureMatchedTrackersForKnownIDs(
		collectMatchedTrackers(selection.matches, s.trackerPatterns), collectTrackerIDs(selection.matches, priorityOrder), s.trackerPatterns,
	)

	result := api.ClientSearchResult{
		InfoHash:                   selection.infoHash,
		TrackerIDs:                 trackerIDs,
		FoundTrackerMatch:          hasTrackerIDMatch(selection.metadataMatches) || len(metadataMatchedTrackers) > 0,
		TorrentComments:            selection.metadataMatches,
		PieceSizeConstraint:        "16MiB",
		FoundPreferredPiece:        selection.foundPreferred,
		MatchedTrackers:            matchedTrackers,
		TorrentPath:                selection.torrentPath,
		TorrentCandidates:          selection.candidates,
		TorrentSourceSizes:         selection.sizes,
		SourceSizeSearchIncomplete: sizeSearchIncomplete,
		TorrentDataVerified:        selection.torrentDataVerified,
	}

	return result, selection.matches, nil
}

// buildSearchTerms returns distinct sanitized release-name and top-subfolder
// searches, including extensionless single-file variants when safe.
func buildSearchTerms(meta api.ClientSubject) []string {
	terms := make([]string, 0, 4)
	seen := make(map[string]struct{}, 4)
	add := func(base string, allowExtensionless bool) {
		addSearchTerm(&terms, seen, base)
		if !allowExtensionless {
			return
		}
		extensionless := extensionlessSearchBase(base)
		if extensionless == "" {
			return
		}
		addSearchTerm(&terms, seen, extensionless)
	}

	sourceBase := pathutil.Base(meta.SourcePath)
	fileBase := pathutil.Base(meta.DuplicateVideoPath)
	singleFile := meta.DiscType == "" && len(meta.FileList) == 1
	if singleFile {
		fileBase = pathutil.Base(meta.FileList[0])
	}

	allowSourceExtensionless := meta.DiscType == "" && (!singleFile || strings.EqualFold(sourceBase, fileBase))
	add(sourceBase, allowSourceExtensionless)
	if fileBase != "" && !strings.EqualFold(sourceBase, fileBase) {
		add(fileBase, true)
	}
	add(topSubfolderSearchBase(meta.SourcePath), false)

	return terms
}

// topSubfolderSearchBase skips the volume/root and its first directory. Only
// the next directory is a search hint; deeper directories and the leaf are not.
// POSIX paths are rooted at /; this lexical hint does not infer mount points.
func topSubfolderSearchBase(source string) string {
	cleaned := normalizeClientContentPath(source)
	var relative string
	switch {
	case strings.HasPrefix(cleaned, "//"):
		// A UNC server/share is the volume, rather than two directories.
		parts := strings.SplitN(strings.TrimPrefix(cleaned, "//"), "/", 3)
		if len(parts) != 3 {
			return ""
		}
		relative = parts[2]
	case windowsClientPath(cleaned):
		relative = strings.TrimPrefix(cleaned[2:], "/")
	case strings.HasPrefix(cleaned, "/"):
		relative = strings.TrimPrefix(cleaned, "/")
	default:
		return ""
	}
	parts := strings.Split(relative, "/")
	if len(parts) < 3 {
		return ""
	}
	return parts[1]
}

func addSearchTerm(terms *[]string, seen map[string]struct{}, base string) {
	term := normalizeSearchBase(base)
	if term == "" {
		return
	}
	key := strings.ToLower(term)
	if _, ok := seen[key]; ok {
		return
	}
	seen[key] = struct{}{}
	*terms = append(*terms, term)
}

func normalizeSearchBase(base string) string {
	if base == "." || base == "/" {
		return ""
	}
	search := strings.ReplaceAll(base, "[", ".")
	search = strings.ReplaceAll(search, "]", ".")
	return sanitizeSearchTerm(search)
}

// extensionlessSearchBase strips a file-like extension from base. It leaves
// release names with non-extension suffixes unchanged.
func extensionlessSearchBase(base string) string {
	trimmed := strings.TrimSpace(base)
	ext := filepath.Ext(trimmed)
	if !looksLikeFileExtension(ext) {
		return ""
	}
	extensionless := strings.TrimSpace(strings.TrimSuffix(trimmed, ext))
	if extensionless == "" || extensionless == trimmed {
		return ""
	}
	return extensionless
}

func looksLikeFileExtension(ext string) bool {
	trimmed := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(ext)), ".")
	if len(trimmed) < 2 || len(trimmed) > 8 {
		return false
	}
	hasLetter := false
	for idx, r := range trimmed {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r) && idx > 0:
		default:
			return false
		}
	}
	return hasLetter
}

func sanitizeSearchTerm(value string) string {
	var builder strings.Builder
	for _, r := range value {
		if unicode.IsSymbol(r) {
			continue
		}
		builder.WriteRune(r)
	}
	return strings.TrimSpace(builder.String())
}

func torrentMatchesMeta(torrent qbittorrent.Torrent, meta api.ClientSubject) bool {
	if torrentNameMatches(torrent.Name, meta) {
		return true
	}
	contentBase := pathutil.Base(torrent.ContentPath)
	if contentBase != "" && torrentNameMatches(contentBase, meta) {
		return true
	}
	if video := pathutil.Base(meta.DuplicateVideoPath); video != "" &&
		(torrentFileNameMatches(torrent.Name, video) || torrentFileNameMatches(contentBase, video)) {
		return true
	}
	folder := topSubfolderSearchBase(meta.SourcePath)
	return folder != "" && (torrentNameEquals(torrent.Name, folder) || torrentNameEquals(contentBase, folder))
}

func qbitTorrentDataVerified(torrent qbittorrent.Torrent, meta api.ClientSubject, clientCfg config.TorrentClientConfig) bool {
	if torrent.Progress < 1 || torrent.AmountLeft != 0 || torrent.Size <= 0 || torrent.Size != torrent.TotalSize ||
		!qbitTorrentUploadComplete(torrent.State) {
		return false
	}
	return qbitTorrentSourceMatches(torrent, meta, clientCfg)
}

func qbitTorrentSourceMatches(torrent qbittorrent.Torrent, meta api.ClientSubject, clientCfg config.TorrentClientConfig) bool {
	expectedPath, err := sourcePathForQbitSavePath(meta)
	if err != nil {
		return false
	}
	if mapped, ok := mappedRemotePath(expectedPath, clientCfg.LocalPath, clientCfg.RemotePath); ok {
		expectedPath = mapped
	}
	return clientContentPathsEqual(torrent.ContentPath, expectedPath)
}

func qbitTorrentUploadComplete(state qbittorrent.TorrentState) bool {
	//nolint:exhaustive // Only completed upload states establish reusable-data evidence.
	switch state {
	case qbittorrent.TorrentStateUploading,
		qbittorrent.TorrentStatePausedUp,
		qbittorrent.TorrentStateStoppedUp,
		qbittorrent.TorrentStateQueuedUp,
		qbittorrent.TorrentStateStalledUp,
		qbittorrent.TorrentStateForcedUp:
		return true
	default:
		return false
	}
}

func normalizeClientContentPath(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	normalized := strings.ReplaceAll(trimmed, `\`, "/")
	unc := strings.HasPrefix(normalized, "//")
	normalized = slashpath.Clean(normalized)
	if unc && !strings.HasPrefix(normalized, "//") {
		normalized = "/" + normalized
	}
	return normalized
}

func clientContentPathsEqual(left string, right string) bool {
	leftNormalized := normalizeClientContentPath(left)
	rightNormalized := normalizeClientContentPath(right)
	if leftNormalized == "" || rightNormalized == "" {
		return false
	}
	if windowsClientPath(leftNormalized) || windowsClientPath(rightNormalized) {
		return strings.EqualFold(leftNormalized, rightNormalized)
	}
	return leftNormalized == rightNormalized
}

func windowsClientPath(value string) bool {
	if strings.HasPrefix(value, "//") {
		return true
	}
	return len(value) >= 2 && value[1] == ':' && (len(value) == 2 || value[2] == '/') &&
		((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z'))
}

func torrentNameMatches(name string, meta api.ClientSubject) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	base := pathutil.Base(meta.SourcePath)
	if meta.DiscType == "" && len(meta.FileList) == 1 {
		return torrentFileNameMatches(name, pathutil.Base(meta.FileList[0])) || torrentFileNameMatches(name, base)
	}
	if meta.DiscType == "" && len(meta.FileList) == 0 {
		return torrentNameEquals(name, base) || torrentNameEqualsExtensionless(name, base)
	}
	return torrentNameEquals(name, base)
}

func torrentFileNameMatches(name, fileBase string) bool {
	return torrentNameEquals(name, fileBase) || torrentNameEqualsExtensionless(name, fileBase)
}

func torrentNameEquals(left string, right string) bool {
	if strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right)) {
		return true
	}
	leftCanonical := canonicalTorrentName(left)
	rightCanonical := canonicalTorrentName(right)
	return leftCanonical != "" && rightCanonical != "" && leftCanonical == rightCanonical
}

func torrentNameEqualsExtensionless(name string, sourceBase string) bool {
	sourceExtensionless := extensionlessSearchBase(sourceBase)
	return sourceExtensionless != "" && torrentNameEquals(name, sourceExtensionless)
}

func canonicalTorrentName(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(value)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

// searchProxyTorrentTerms searches each proxy term in order and deduplicates
// non-empty torrent hashes while preserving the first returned item.
func searchProxyTorrentTerms(ctx context.Context, client *http.Client, proxyBase string, searchTerms []string) ([]qbittorrent.Torrent, error) {
	torrents := make([]qbittorrent.Torrent, 0)
	seen := make(map[string]struct{}, len(searchTerms))
	for _, searchTerm := range searchTerms {
		items, err := searchProxyTorrents(ctx, client, proxyBase, searchTerm)
		if err != nil {
			return nil, err
		}
		for _, torrent := range items {
			hash := normalizeQbitHash(torrent.Hash)
			if hash != "" {
				if _, ok := seen[hash]; ok {
					continue
				}
				seen[hash] = struct{}{}
			}
			torrents = append(torrents, torrent)
		}
	}
	return torrents, nil
}

// appendProxyMatches supplements the bounded name search with matching records
// from the unfiltered client listing.
func appendProxyMatches(
	ctx context.Context,
	client *http.Client,
	proxyBase string,
	torrents []qbittorrent.Torrent,
	matches func(qbittorrent.Torrent) bool,
) ([]qbittorrent.Torrent, error) {
	parsed, err := buildProxySearchURL(proxyBase, "")
	if err != nil {
		return nil, err
	}
	parsed.Path = strings.TrimSuffix(parsed.Path, "/search") + "/info"
	parsed.RawQuery = ""
	all, err := fetchProxyTorrents(ctx, client, parsed.String())
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(torrents))
	for _, item := range torrents {
		seen[normalizeQbitHash(item.Hash)] = struct{}{}
	}
	for _, item := range all {
		hash := normalizeQbitHash(item.Hash)
		if _, ok := seen[hash]; ok || hash == "" || !matches(item) {
			continue
		}
		seen[hash] = struct{}{}
		torrents = append(torrents, item)
	}
	return torrents, nil
}

func searchProxyTorrents(ctx context.Context, client *http.Client, proxyBase, searchTerm string) ([]qbittorrent.Torrent, error) {
	proxyURL, err := buildProxySearchURL(proxyBase, searchTerm)
	if err != nil {
		return nil, err
	}
	torrents, err := fetchProxyTorrents(ctx, client, proxyURL.String())
	if errors.Is(err, qbittorrent.ErrTorrentNotFound) {
		return nil, nil
	}
	return torrents, err
}

func fetchProxyTorrents(ctx context.Context, client *http.Client, proxyURL string) ([]qbittorrent.Torrent, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxyURL, nil)
	if err != nil {
		return nil, fmt.Errorf("clients: proxy request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clients: proxy search: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, qbittorrent.ErrTorrentNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("clients: proxy search status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("clients: proxy search read: %w", err)
	}

	var torrents []qbittorrent.Torrent
	if err := json.Unmarshal(body, &torrents); err == nil {
		return torrents, nil
	}

	var wrapper proxySearchResponse
	if err := json.Unmarshal(body, &wrapper); err != nil {
		return nil, fmt.Errorf("clients: proxy search decode: %w", err)
	}

	return wrapper.Torrents, nil
}

func buildProxySearchURL(proxyBase, searchTerm string) (*url.URL, error) {
	parsed, err := url.Parse(proxyBase)
	if err != nil {
		return nil, fmt.Errorf("clients: proxy url parse: %w", err)
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/api/v2/torrents/search"
	query := parsed.Query()
	query.Set("search", searchTerm)
	query.Set("sort", "added_on")
	query.Set("reverse", "true")
	query.Set("limit", "100")
	query.Set("filter", "unregistered,tracker_down")
	parsed.RawQuery = query.Encode()
	return parsed, nil
}

func fetchTorrentProperties(
	ctx context.Context,
	client *qbittorrent.Client,
	httpClient *http.Client,
	proxyBase, hash string,
	useProxy bool,
) (qbittorrent.TorrentProperties, error) {
	if !useProxy {
		props, err := client.GetTorrentPropertiesCtx(ctx, hash)
		if err != nil {
			return qbittorrent.TorrentProperties{}, fmt.Errorf("clients: get qbit torrent properties: %w", err)
		}
		return props, nil
	}

	propertiesURL := strings.TrimRight(proxyBase, "/") + "/api/v2/torrents/properties"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, propertiesURL, nil)
	if err != nil {
		return qbittorrent.TorrentProperties{}, fmt.Errorf("clients: proxy properties request: %w", err)
	}
	q := req.URL.Query()
	q.Set("hash", hash)
	req.URL.RawQuery = q.Encode()

	resp, err := httpClient.Do(req)
	if err != nil {
		return qbittorrent.TorrentProperties{}, fmt.Errorf("clients: proxy properties: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return qbittorrent.TorrentProperties{}, qbittorrent.ErrTorrentNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return qbittorrent.TorrentProperties{}, fmt.Errorf("clients: proxy properties status %d", resp.StatusCode)
	}

	var props qbittorrent.TorrentProperties
	if err := json.NewDecoder(resp.Body).Decode(&props); err != nil {
		return qbittorrent.TorrentProperties{}, fmt.Errorf("clients: decode proxy torrent properties: %w", err)
	}
	return props, nil
}

func fetchTorrentTrackers(
	ctx context.Context,
	client *qbittorrent.Client,
	httpClient *http.Client,
	proxyBase, hash string,
	useProxy bool,
	fallback []qbittorrent.TorrentTracker,
) ([]qbittorrent.TorrentTracker, error) {
	if useProxy {
		if len(fallback) > 0 {
			return fallback, nil
		}
		trackersURL := strings.TrimRight(proxyBase, "/") + "/api/v2/torrents/trackers"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, trackersURL, nil)
		if err != nil {
			return nil, fmt.Errorf("clients: proxy trackers request: %w", err)
		}
		q := req.URL.Query()
		q.Set("hash", hash)
		req.URL.RawQuery = q.Encode()
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("clients: proxy trackers: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
			return nil, nil
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("clients: proxy trackers status %d", resp.StatusCode)
		}
		var trackers []qbittorrent.TorrentTracker
		if err := json.NewDecoder(resp.Body).Decode(&trackers); err != nil {
			return nil, fmt.Errorf("clients: decode proxy torrent trackers: %w", err)
		}
		return trackers, nil
	}

	trackers, err := client.GetTorrentTrackersCtx(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("clients: get qbit torrent trackers: %w", err)
	}
	return trackers, nil
}

func collectTrackerURLs(primary string, trackers []qbittorrent.TorrentTracker) []string {
	urls := make([]string, 0, len(trackers)+1)
	seen := make(map[string]struct{}, len(trackers)+1)
	appendURL := func(value string) {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return
		}
		if _, exists := seen[trimmed]; exists {
			return
		}
		seen[trimmed] = struct{}{}
		urls = append(urls, trimmed)
	}
	appendURL(primary)
	for _, tracker := range trackers {
		trimmed := strings.TrimSpace(tracker.Url)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "** [DHT]") || strings.HasPrefix(trimmed, "** [PeX]") || strings.HasPrefix(trimmed, "** [LSD]") {
			continue
		}
		appendURL(trimmed)
	}
	return urls
}

func extractTrackerMatchesWithPatterns(
	comment string,
	trackerURLs []string,
	hasWorkingTracker bool,
	priority []string,
	patterns map[string]trackerPattern,
) ([]api.TrackerMatch, bool) {
	matches := make([]api.TrackerMatch, 0)
	resolvedIDs := make(map[string]struct{})
	trackerFound := false
	lowerComment := strings.ToLower(comment)

	for _, trackerID := range trackerIDExtractionOrder(priority, patterns) {
		pattern, ok := patterns[trackerID]
		if !ok {
			continue
		}
		if !hasWorkingTracker || pattern.pattern == nil || !trackerPatternMatchesComment(lowerComment, pattern) {
			continue
		}
		match := pattern.pattern.FindStringSubmatch(comment)
		if len(match) < 2 {
			continue
		}
		matches = append(matches, api.TrackerMatch{ID: trackerID, TrackerID: match[1]})
		resolvedIDs[trackerID] = struct{}{}
		trackerFound = true
	}

	if hasWorkingTracker {
		for _, trackerID := range trackerIDExtractionOrder(priority, patterns) {
			pattern := patterns[trackerID]
			if pattern.workingTrackerID == "" || !trackerURLsMatch(trackerURLs, pattern.trackerURLs) {
				continue
			}
			if _, resolved := resolvedIDs[trackerID]; resolved {
				continue
			}
			matches = append(matches, api.TrackerMatch{ID: trackerID, TrackerID: pattern.workingTrackerID})
			trackerFound = true
		}
	}

	return matches, trackerFound
}

func trackerIDExtractionOrder(priority []string, patterns map[string]trackerPattern) []string {
	seen := make(map[string]struct{}, len(priority)+len(patterns))
	ordered := make([]string, 0, len(priority)+len(patterns))
	for _, trackerID := range priority {
		key := strings.ToLower(strings.TrimSpace(trackerID))
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, key)
	}

	keys := make([]string, 0, len(patterns))
	for key := range patterns {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, key)
	}
	return ordered
}

func trackerPatternMatchesComment(lowerComment string, pattern trackerPattern) bool {
	for _, commentURL := range pattern.commentURLs {
		if strings.Contains(lowerComment, strings.ToLower(strings.TrimSpace(commentURL))) {
			return true
		}
	}
	return false
}

func matchTrackerURLs(trackerURLs []string, patterns map[string]trackerPattern) []string {
	found := make(map[string]struct{})
	for _, trackerURL := range trackerURLs {
		lowerURL := strings.ToLower(strings.TrimSpace(trackerURL))
		if lowerURL == "" {
			continue
		}
		for id, identity := range patterns {
			for _, pattern := range identity.trackerURLs {
				if strings.Contains(lowerURL, pattern) {
					found[strings.ToUpper(id)] = struct{}{}
				}
			}
		}
	}
	return mapKeys(found)
}

func trackerURLsMatch(trackerURLs []string, patterns []string) bool {
	for _, trackerURL := range trackerURLs {
		lowerURL := strings.ToLower(strings.TrimSpace(trackerURL))
		for _, pattern := range patterns {
			if strings.Contains(lowerURL, strings.ToLower(strings.TrimSpace(pattern))) {
				return true
			}
		}
	}
	return false
}

func sortMatchingTorrents(matches []api.TorrentMatch, priority []string) {
	priorityIndex := make(map[string]int, len(priority))
	for idx, id := range priority {
		priorityIndex[id] = idx
	}

	sort.Slice(matches, func(i, j int) bool {
		left := matches[i]
		right := matches[j]

		leftPriority := trackerPriorityScore(left, priorityIndex)
		rightPriority := trackerPriorityScore(right, priorityIndex)

		if left.HasWorkingTracker != right.HasWorkingTracker {
			return left.HasWorkingTracker
		}
		if leftPriority != rightPriority {
			return leftPriority < rightPriority
		}
		if left.HasTracker != right.HasTracker {
			return left.HasTracker
		}
		return left.Seeders > right.Seeders
	})
}

func trackerPriorityScore(match api.TorrentMatch, priorityIndex map[string]int) int {
	score := 100
	for _, tracker := range match.TrackerURLs {
		if idx, ok := priorityIndex[tracker.ID]; ok {
			if idx < score {
				score = idx
			}
		}
	}
	return score
}

func collectTrackerIDs(matches []api.TorrentMatch, priority []string) map[string]string {
	trackerIDs := make(map[string]string)
	if len(matches) == 0 {
		return trackerIDs
	}

	for _, preferred := range priority {
		if _, ok := trackerIDs[preferred]; ok {
			continue
		}
		for _, match := range matches {
			for _, tracker := range match.TrackerURLs {
				if tracker.ID == "" || tracker.TrackerID == "" {
					continue
				}
				if !strings.EqualFold(tracker.ID, preferred) {
					continue
				}
				trackerIDs[strings.ToLower(tracker.ID)] = tracker.TrackerID
				break
			}
			if _, ok := trackerIDs[preferred]; ok {
				break
			}
		}
	}

	for _, match := range matches {
		for _, tracker := range match.TrackerURLs {
			if tracker.ID == "" || tracker.TrackerID == "" {
				continue
			}
			key := strings.ToLower(tracker.ID)
			if _, ok := trackerIDs[key]; ok {
				continue
			}
			trackerIDs[key] = tracker.TrackerID
		}
	}

	return trackerIDs
}

// collectMatchedTrackers derives matched tracker names from validated torrent
// announce URLs only.
func collectMatchedTrackers(matches []api.TorrentMatch, patterns map[string]trackerPattern) []string {
	matched := make([]string, 0, len(matches))
	for _, match := range matches {
		matched = append(matched, matchTrackerURLs(match.TrackerURLsRaw, patterns)...)
	}
	return dedupeStrings(matched)
}

// hasTrackerIDMatch reports whether any validated match produced a tracker ID.
func hasTrackerIDMatch(matches []api.TorrentMatch) bool {
	for _, match := range matches {
		if match.HasTracker {
			return true
		}
	}
	return false
}

func ensureMatchedTrackersForKnownIDs(
	matchedTrackers []string,
	trackerIDs map[string]string,
	patterns map[string]trackerPattern,
) []string {
	if len(trackerIDs) == 0 {
		return matchedTrackers
	}
	resolved := append([]string{}, matchedTrackers...)
	for tracker, id := range trackerIDs {
		if strings.TrimSpace(id) == "" {
			continue
		}
		normalized := strings.ToLower(strings.TrimSpace(tracker))
		pattern, ok := patterns[normalized]
		if ok && pattern.inferMatchFromID && !hasMatchedTracker(resolved, tracker) {
			resolved = append(resolved, strings.ToUpper(normalized))
		}
	}
	return resolved
}

func hasMatchedTracker(trackers []string, target string) bool {
	for _, tracker := range trackers {
		if strings.EqualFold(strings.TrimSpace(tracker), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func effectiveTrackerPriority(cfg config.Config, priority []string) []string {
	return applyPreferredTrackerPriority(priority, cfg.Trackers.PreferredTracker)
}

func applyPreferredTrackerPriority(priority []string, preferred string) []string {
	if len(priority) == 0 {
		return nil
	}

	ordered := make([]string, len(priority))
	copy(ordered, priority)

	preferred = strings.ToLower(strings.TrimSpace(preferred))
	if preferred == "" {
		return ordered
	}

	preferredIndex := -1
	for idx, tracker := range ordered {
		if strings.EqualFold(strings.TrimSpace(tracker), preferred) {
			preferredIndex = idx
			break
		}
	}
	if preferredIndex <= 0 {
		return ordered
	}

	selected := ordered[preferredIndex]
	copy(ordered[1:preferredIndex+1], ordered[0:preferredIndex])
	ordered[0] = selected
	return ordered
}

func shouldStopSearch(foundPreferred string) bool {
	return foundPreferred == "16MiB"
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		result = append(result, trimmed)
	}
	return result
}

// selectValidTorrent retains name-matched tracker metadata independently of
// export availability and selects reusable files only after validation.
func (s *Service) selectValidTorrent(
	ctx context.Context,
	meta api.ClientSubject,
	matches []api.TorrentMatch,
	dataVerifiedByHash map[string]bool,
	qbitClient *qbittorrent.Client,
	httpClient *http.Client,
	clientEndpoint string,
	useProxy bool,
	inventory *torrent.SubmissionContentInventory,
	clientCfg config.TorrentClientConfig,
) (validatedTorrentSelection, error) {
	selection := validatedTorrentSelection{}
	if len(matches) == 0 {
		return selection, nil
	}
	// recordSizes reports matched without an inventory so ordinary discovery is unchanged.
	recordSizes := func(match api.TorrentMatch, hash string, data []byte, reusable bool) api.TorrentSourceSizeStatus {
		if inventory == nil || len(inventory.Files) == 0 {
			return api.TorrentSourceSizeMatched
		}
		savePath := strings.TrimSpace(match.SavePath)
		evidence := api.TorrentSourceSizeEvidence{
			Name:     redaction.RedactValue(match.Name, nil),
			InfoHash: hash,
			SavePath: redaction.RedactValue(savePath, nil),
			Status:   api.TorrentSourceSizeUnavailable,
		}
		if savePath != "" && savePath == evidence.SavePath {
			evidence.SavePathAuthority = SavePathAuthority(clientCfg, savePath)
		}
		if len(data) > 0 {
			if artifact, err := metainfo.Load(bytes.NewReader(data)); err == nil && strings.EqualFold(artifact.HashInfoBytes().String(), hash) {
				if info, err := artifact.UnmarshalInfo(); err == nil {
					evidence.Status, evidence.Differences = torrent.CompareSourceFileSizes(*inventory, info)
					evidence.Reusable = reusable && evidence.Status == api.TorrentSourceSizeMatched
					evidence.PieceLength = info.PieceLength
					if evidence.Status == api.TorrentSourceSizeMatched {
						if local, ok := HostContentPath(match.ContentPath, clientCfg.LocalPath, clientCfg.RemotePath); ok {
							evidence.DataLink = torrent.SourceDataLink(*inventory, info, local)
						}
						if !evidence.Reusable {
							evidence.ReuseIssue = redaction.RedactValue(torrent.DescribeReuseMismatch(*inventory, meta.SourcePath, info), nil)
						}
					}
				}
			}
		}
		selection.sizes = append(selection.sizes, evidence)
		return evidence.Status
	}
	considerClientMatch := func(match api.TorrentMatch, validation torrentDataValidation) bool {
		// Folder-only hints identify a container, not the selected file. They
		// must establish usable content before contributing tracker metadata.
		if !validation.matchesSourceContent() && meta.InfoHash == "" && !torrentNameMatches(match.Name, meta) &&
			!torrentNameMatches(pathutil.Base(match.ContentPath), meta) {
			return false
		}
		selection.matches = append(selection.matches, match)
		if validation.reason != primaryVideoOnly {
			selection.metadataMatches = append(selection.metadataMatches, match)
		}
		return true
	}
	collectClientMatches := func(remaining []api.TorrentMatch, validatedHash string) error {
		for _, match := range remaining {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("clients: folder candidate lookup canceled: %w", err)
			}
			if considerClientMatch(match, torrentDataValidation{reusable: validatedHash != "" && strings.EqualFold(match.Hash, validatedHash)}) {
				continue
			}
			// A preferred artifact can finish piece selection, but folder-only
			// alternatives still need an export to establish source metadata.
			hash := normalizeQbitHash(match.Hash)
			if hash == "" {
				continue
			}
			data, err := exportTorrent(ctx, qbitClient, httpClient, clientEndpoint, hash, useProxy)
			if err != nil {
				if cancelErr := ctx.Err(); cancelErr != nil {
					return fmt.Errorf("clients: folder candidate lookup canceled: %w", cancelErr)
				}
				s.logger.Debugf("clients: export folder candidate failed for %s: %v", hash, safeClientError(err, clientEndpoint))
				continue
			}
			validation := validateTorrentData(meta, hash, data)
			if strings.EqualFold(validation.infoHash, hash) && validation.matchesSourceContent() {
				considerClientMatch(match, validation)
			}
		}
		return nil
	}
	tmpRoot, err := db.Subdir(s.cfg.MainSettings.DBPath, "tmp")
	if err != nil {
		return selection, fmt.Errorf("clients: tmp dir: %w", err)
	}
	outputPath, err := torrent.TempTorrentPath(tmpRoot, meta.SourcePath)
	if err != nil {
		return selection, fmt.Errorf("clients: %w", err)
	}
	if !meta.FindAllCandidates && !shouldForceRecheck(meta.ClientOverrides) {
		for _, localPath := range []string{outputPath, meta.SourcePath + ".torrent"} {
			data, readErr := os.ReadFile(localPath)
			if readErr != nil {
				continue
			}
			local, loadErr := metainfo.Load(bytes.NewReader(data))
			if loadErr != nil {
				continue
			}
			info, decodeErr := local.UnmarshalInfo()
			if decodeErr != nil || torrent.ValidateTorrentLayout(info, api.TorrentSubject{
				SourcePath: meta.SourcePath,
				FileList:   meta.FileList,
				DiscType:   meta.DiscType,
				KeepFolder: meta.KeepFolder,
			}) != nil {
				continue
			}
			label := preferredPieceLabel(info.PieceLength)
			if !shouldStopSearch(label) {
				continue
			}
			localHash := local.HashInfoBytes().String()
			if meta.InfoHash != "" && !strings.EqualFold(localHash, meta.InfoHash) {
				continue
			}
			matched := slices.IndexFunc(matches, func(match api.TorrentMatch) bool { return strings.EqualFold(match.Hash, localHash) })
			// The generic cache can alias another source with the same basename.
			// Only a matching client record binds that cache to this discovery.
			if localPath == outputPath && matched < 0 {
				continue
			}
			if err := collectClientMatches(matches, localHash); err != nil {
				return validatedTorrentSelection{}, err
			}
			selection.foundPreferred = label
			if matched >= 0 {
				match := matches[matched]
				path, writeErr := writeTorrentFile(outputPath, data)
				if writeErr != nil {
					return validatedTorrentSelection{}, writeErr
				}
				selection.infoHash, selection.torrentPath = localHash, path
				selection.torrentDataVerified = dataVerifiedByHash[normalizeQbitHash(match.Hash)]
				selection.candidates = []api.ClientTorrentCandidate{{
					Path:          path,
					InfoHash:      localHash,
					ContentSHA256: strings.TrimSuffix(filepath.Base(path), ".torrent"),
				}}
			}
			return selection, nil
		}
	}
	// Reuse the existing cache before exporting another matching client torrent.
	if cached, err := metainfo.LoadFromFile(outputPath); err == nil {
		cachedHash := cached.HashInfoBytes().String()
		matches = append([]api.TorrentMatch(nil), matches...)
		sort.SliceStable(matches, func(i, j int) bool {
			return strings.EqualFold(matches[i].Hash, cachedHash) && !strings.EqualFold(matches[j].Hash, cachedHash)
		})
	}

	bestHash := ""
	bestPath := ""
	var bestData []byte
	var bestPiece int64
	bestDataVerified := false
	rechecked := make(map[string]struct{})

	retainCandidate := func(hash string, path string, data []byte, validation torrentDataValidation) error {
		snapshotPath, err := writeTorrentSnapshot(path, data)
		if err != nil {
			return err
		}
		selection.candidates = append(selection.candidates, api.ClientTorrentCandidate{
			Path:              snapshotPath,
			InfoHash:          hash,
			ContentSHA256:     strings.TrimSuffix(filepath.Base(snapshotPath), ".torrent"),
			AlternativeLayout: !validation.reusable && validation.reason != "single_file_extraction",
			NeedsTailHash:     validation.needsTailHash,
		})
		if meta.InfoHash != "" {
			selection.infoHash = hash
		}

		return nil
	}

	considerReusable := func(hash string, path string, data []byte, pieceSize int64, dataVerified bool) error {
		if err := retainCandidate(hash, path, data, torrentDataValidation{reusable: true}); err != nil {
			return err
		}
		if bestHash == "" || shouldReplaceBest(pieceSize, bestPiece) {
			bestHash = hash
			bestPath = path
			bestData = data
			bestPiece = pieceSize
			bestDataVerified = dataVerified
		}
		return nil
	}

	forceRecheckValidated := func(hash string) error {
		if !shouldForceRecheck(meta.ClientOverrides) {
			return nil
		}
		if useProxy || qbitClient == nil {
			s.logger.Debugf("clients: force-recheck requested for %s but direct qBittorrent access is unavailable", hash)
			return nil
		}
		if _, ok := rechecked[hash]; ok {
			return nil
		}
		if err := forceRecheckTorrent(ctx, qbitClient, hash, s.logger); err != nil {
			return fmt.Errorf("%w: %w", internalerrors.ErrClientRecheckFailed, err)
		}
		rechecked[hash] = struct{}{}
		return nil
	}

	for matchIndex, match := range matches {
		select {
		case <-ctx.Done():
			return validatedTorrentSelection{}, fmt.Errorf("context canceled: %w", ctx.Err())
		default:
		}

		normalizedHash := normalizeQbitHash(match.Hash)
		if normalizedHash == "" {
			continue
		}

		if info, err := os.Stat(outputPath); !meta.CompareSourceSizes && err == nil && !info.IsDir() {
			data, err := os.ReadFile(outputPath)
			if err == nil {
				validation := validateTorrentData(meta, normalizedHash, data)
				if validation.clientMatch && strings.EqualFold(validation.infoHash, normalizedHash) {
					if !considerClientMatch(match, validation) || validation.reason == primaryVideoOnly {
						continue
					}
					if err := forceRecheckValidated(normalizedHash); err != nil {
						return validatedTorrentSelection{}, err
					}
					if validation.reason == "single_file_alternative" || validation.reason == "single_file_extraction" {
						if err := retainCandidate(normalizedHash, outputPath, data, validation); err != nil {
							return validatedTorrentSelection{}, err
						}
						continue
					}
				}
				if validation.reusable && strings.EqualFold(validation.infoHash, normalizedHash) {
					s.logger.Tracef("clients: validated existing torrent for %s (piece=%d)", normalizedHash, validation.pieceSize)
					if err := considerReusable(normalizedHash, outputPath, data, validation.pieceSize, dataVerifiedByHash[normalizedHash]); err != nil {
						return validatedTorrentSelection{}, err
					}
					if !meta.FindAllCandidates && !shouldForceRecheck(meta.ClientOverrides) &&
						shouldStopSearch(preferredPieceLabel(bestPiece)) {
						if err := collectClientMatches(matches[matchIndex+1:], ""); err != nil {
							return validatedTorrentSelection{}, err
						}
						break
					}
					continue
				}
				if validation.reason != "" {
					//logpolicy:allow expected per-candidate rejection; bounded search outcome remains at debug
					s.logger.Tracef("clients: existing torrent failed validation for %s: %s", normalizedHash, validation.reason)
				}
			}
		}

		data, err := exportTorrent(ctx, qbitClient, httpClient, clientEndpoint, normalizedHash, useProxy)
		if err != nil {
			recordSizes(match, normalizedHash, nil, false)
			s.logger.Debugf("clients: export torrent failed for %s: %v", normalizedHash, safeClientError(err, clientEndpoint))
			considerClientMatch(match, torrentDataValidation{})
			continue
		}
		if len(data) == 0 {
			recordSizes(match, normalizedHash, nil, false)
			s.logger.Debugf("clients: empty torrent export for %s", normalizedHash)
			considerClientMatch(match, torrentDataValidation{})
			continue
		}

		// A size mismatch still records existing-client duplicate evidence,
		// but the export can never become a reuse candidate.
		validation := validateTorrentData(meta, normalizedHash, data)
		if validation.reason == primaryVideoOnly {
			// The export proves a duplicate, but is outside the package size comparison.
			considerClientMatch(match, validation)
			continue
		}
		sizes := recordSizes(match, normalizedHash, data, validation.reusable || validation.reason == "single_file_extraction")
		if !validation.clientMatch {
			if validation.reason != "" {
				//logpolicy:allow expected per-candidate rejection; bounded search outcome remains at debug
				s.logger.Tracef("clients: exported torrent failed validation for %s: %s", normalizedHash, validation.reason)
			}
			continue
		}
		if !strings.EqualFold(validation.infoHash, normalizedHash) {
			s.logger.Tracef("clients: exported torrent infohash mismatch for %s", normalizedHash)
			continue
		}
		if !considerClientMatch(match, validation) || sizes != api.TorrentSourceSizeMatched {
			continue
		}
		if err := forceRecheckValidated(normalizedHash); err != nil {
			return validatedTorrentSelection{}, err
		}

		if !validation.reusable {
			s.logger.Tracef("clients: validated exported torrent as client match only for %s (reason=%s)", normalizedHash, validation.reason)
			if validation.reason == "path_mismatch" || validation.reason == "single_file_alternative" || validation.reason == "single_file_extraction" {
				if err := retainCandidate(normalizedHash, outputPath, data, validation); err != nil {
					return validatedTorrentSelection{}, err
				}
			}
			continue
		}
		s.logger.Tracef("clients: validated exported torrent for %s (piece=%d)", normalizedHash, validation.pieceSize)

		if err := considerReusable(normalizedHash, outputPath, data, validation.pieceSize, dataVerifiedByHash[normalizedHash]); err != nil {
			return validatedTorrentSelection{}, err
		}
		if !meta.FindAllCandidates && !shouldForceRecheck(meta.ClientOverrides) &&
			shouldStopSearch(preferredPieceLabel(bestPiece)) {
			if err := collectClientMatches(matches[matchIndex+1:], ""); err != nil {
				return validatedTorrentSelection{}, err
			}
			break
		}
	}

	if bestHash == "" {
		return selection, nil
	}
	bestPath, err = writeTorrentFile(bestPath, bestData)
	if err != nil {
		return validatedTorrentSelection{}, err
	}
	selection.infoHash = bestHash
	selection.torrentPath = bestPath
	selection.torrentDataVerified = bestDataVerified
	selection.foundPreferred = preferredPieceLabel(bestPiece)
	return selection, nil
}

func shouldForceRecheck(overrides api.ClientOverrides) bool {
	return overrides.ForceRecheck != nil && *overrides.ForceRecheck
}

func forceRecheckTorrent(ctx context.Context, client *qbittorrent.Client, hash string, logger api.Logger) error {
	if client == nil || strings.TrimSpace(hash) == "" {
		return nil
	}
	if logger != nil {
		logger.Debugf("clients: forcing qBittorrent recheck for %s", hash)
	}
	if err := client.RecheckCtx(ctx, []string{hash}); err != nil {
		return fmt.Errorf("clients: qbit recheck %s: %w", hash, err)
	}

	waitCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		torrents, err := client.GetTorrentsCtx(waitCtx, qbittorrent.TorrentFilterOptions{
			Hashes: []string{hash},
			Limit:  1,
		})
		if err != nil {
			return fmt.Errorf("clients: qbit recheck status %s: %w", hash, err)
		}
		if len(torrents) == 0 || !qbitTorrentChecking(torrents[0].State) {
			if logger != nil {
				logger.Debugf("clients: qBittorrent recheck completed for %s", hash)
			}
			return nil
		}

		select {
		case <-waitCtx.Done():
			return fmt.Errorf("clients: qbit recheck %s timed out: %w", hash, waitCtx.Err())
		case <-ticker.C:
		}
	}
}

func qbitTorrentChecking(state qbittorrent.TorrentState) bool {
	//nolint:exhaustive // This helper only classifies the checking states.
	switch state {
	case qbittorrent.TorrentStateCheckingUp,
		qbittorrent.TorrentStateCheckingDl,
		qbittorrent.TorrentStateCheckingResumeData:
		return true
	default:
		return false
	}
}

func normalizeQbitHash(hash string) string {
	return strings.ToLower(strings.TrimSpace(hash))
}

func exportTorrent(ctx context.Context, qbitClient *qbittorrent.Client, httpClient *http.Client, proxyBase, hash string, useProxy bool) ([]byte, error) {
	if !useProxy {
		if qbitClient == nil {
			return nil, errors.New("clients: qbit client is required")
		}
		data, err := qbitClient.ExportTorrentCtx(ctx, hash)
		if err != nil {
			return nil, fmt.Errorf("clients: export qbit torrent: %w", err)
		}
		return data, nil
	}

	proxyURL := strings.TrimRight(proxyBase, "/") + "/api/v2/torrents/export"
	data := url.Values{}
	data.Set("hash", hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, proxyURL, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, fmt.Errorf("clients: proxy export request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("clients: proxy export: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("clients: proxy export status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("clients: read proxy export body: %w", err)
	}
	return body, nil
}

// writeTorrentFile retains exact sanitized metainfo independently of the mutable
// generic cache. Both stay under the release directory's existing cleanup scope.
func writeTorrentFile(path string, data []byte) (string, error) {
	snapshotPath, err := writeTorrentSnapshot(path, data)
	if err != nil {
		return "", err
	}
	sanitized, err := sanitizeTorrentData(data)
	if err != nil {
		return "", fmt.Errorf("clients: sanitize torrent: %w", err)
	}
	if err := writeTorrentBytes(path, sanitized); err != nil {
		return "", err
	}
	return snapshotPath, nil
}

func writeTorrentSnapshot(path string, data []byte) (string, error) {
	sanitized, err := sanitizeTorrentData(data)
	if err != nil {
		return "", fmt.Errorf("clients: sanitize torrent: %w", err)
	}
	snapshotDir := filepath.Join(filepath.Dir(path), "client-torrents")
	if err := os.MkdirAll(snapshotDir, 0o700); err != nil {
		return "", fmt.Errorf("clients: create torrent snapshot directory: %w", err)
	}
	// Derive a filename-safe identity from the full sanitized metainfo, because
	// equal infohashes can still have different policy-relevant file sizes.
	snapshotPath := filepath.Join(snapshotDir, fmt.Sprintf("%x.torrent", sha256.Sum256(sanitized)))
	if err := writeTorrentBytes(snapshotPath, sanitized); err != nil {
		return "", err
	}
	return snapshotPath, nil
}

// writeTorrentBytes publishes a closed mode-0600 staged file, atomically where
// the platform supports rename replacement. Exact existing bytes are reused so
// readers do not block identical publication on Windows. Failed writes leave path untouched.
func writeTorrentBytes(path string, data []byte) error {
	if torrentBytesMatch(path, data) {
		return nil
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".torrent-*.tmp")
	if err != nil {
		return fmt.Errorf("clients: create staged torrent: %w", err)
	}
	defer func() { _ = os.Remove(file.Name()) }()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return fmt.Errorf("clients: write staged torrent: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("clients: close staged torrent: %w", err)
	}
	if err := os.Rename(file.Name(), path); err != nil {
		// A concurrent writer may have published the same bytes after our read.
		if torrentBytesMatch(path, data) {
			return nil
		}
		return fmt.Errorf("clients: publish torrent: %w", err)
	}
	return nil
}

func torrentBytesMatch(path string, data []byte) bool {
	existing, err := os.ReadFile(path)
	return err == nil && bytes.Equal(existing, data)
}

func sanitizeTorrentData(data []byte) ([]byte, error) {
	metaInfo, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("clients: parse torrent metadata: %w", err)
	}
	metaInfo.Comment = ""
	metaInfo.Announce = ""
	metaInfo.AnnounceList = nil
	metaInfo.UrlList = nil

	var buf bytes.Buffer
	if err := metaInfo.Write(&buf); err != nil {
		return nil, fmt.Errorf("clients: write sanitized torrent metadata: %w", err)
	}
	return buf.Bytes(), nil
}

// validateTorrentData parses torrent data and reports whether its hash, paths,
// and piece metadata are usable as a client match and/or a reusable torrent file.
func validateTorrentData(meta api.ClientSubject, hash string, data []byte) torrentDataValidation {
	metaInfo, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return torrentDataValidation{reason: "load_failed"}
	}
	info, err := metaInfo.UnmarshalInfo()
	if err != nil {
		return torrentDataValidation{reason: "info_unmarshal_failed"}
	}
	infoHash := metaInfo.HashInfoBytes().String()
	if strings.TrimSpace(hash) != "" && !strings.EqualFold(infoHash, hash) {
		return torrentDataValidation{infoHash: infoHash, reason: "hash_mismatch"}
	}

	valid, wrongFile := validateTorrentPaths(meta, info)
	subject := api.TorrentSubject{
		SourcePath: meta.SourcePath,
		FileList:   meta.FileList,
		DiscType:   meta.DiscType,
		KeepFolder: meta.KeepFolder,
	}
	var extractable, needsTailHash bool
	if !valid {
		extractable, needsTailHash = torrent.SingleFileExtraction(metaInfo.InfoBytes, subject)
	}
	if !valid && !wrongFile && !extractable {
		// A complete video-only export can identify a duplicate, but cannot supply
		// pieces or metadata for the larger package. A pinned hash stays strict.
		if meta.InfoHash == "" && meta.DiscType == "" && meta.DuplicateVideoPath != "" && len(meta.FileList) > 1 &&
			slices.Contains(meta.FileList, meta.DuplicateVideoPath) && matchesPrimaryVideo(info, meta.DuplicateVideoPath) {
			return torrentDataValidation{
				clientMatch: true,
				infoHash:    infoHash,
				reason:      primaryVideoOnly,
			}
		}
		return torrentDataValidation{infoHash: infoHash, reason: "path_mismatch"}
	}

	pieceSize := info.PieceLength
	if torrent.ValidatePieceMetadata(info) != nil {
		return torrentDataValidation{
			clientMatch: true,
			pieceSize:   pieceSize,
			infoHash:    infoHash,
			reason:      "piece_metadata_invalid",
		}
	}

	if err := torrent.ValidateTorrentLayout(info, subject); err == nil {
		return torrentDataValidation{
			reusable:    true,
			clientMatch: true,
			pieceSize:   pieceSize,
			infoHash:    infoHash,
		}
	}
	if extractable {
		return torrentDataValidation{
			needsTailHash: needsTailHash,
			clientMatch:   true,
			pieceSize:     pieceSize,
			infoHash:      infoHash,
			reason:        "single_file_extraction",
		}
	}
	// Requested hashes require a source-valid artifact, including safe wrapper
	// conversion. Ordinary discovery may retain weaker tracker provenance below.
	if meta.InfoHash != "" {
		return torrentDataValidation{infoHash: infoHash, reason: "content_layout"}
	}
	if meta.KeepFolder {
		subject.KeepFolder = false
		if err := torrent.ValidateTorrentLayout(info, subject); err == nil {
			return torrentDataValidation{
				clientMatch: true,
				pieceSize:   pieceSize,
				infoHash:    infoHash,
				reason:      "single_file_alternative",
			}
		}
	}
	if wrongFile {
		// Same-basename path mismatches are valid for tracker data, but not strict
		// enough to use the exported torrent file as this source's torrent file.
		return torrentDataValidation{
			clientMatch: true,
			pieceSize:   pieceSize,
			infoHash:    infoHash,
			reason:      "path_mismatch",
		}
	}
	return torrentDataValidation{
		clientMatch: true,
		pieceSize:   pieceSize,
		infoHash:    infoHash,
		reason:      "content_layout",
	}
}

// matchesPrimaryVideo checks the video independently of the torrent's top-level name.
func matchesPrimaryVideo(info metainfo.Info, video string) bool {
	if len(info.Files) > 1 || torrent.ValidatePieceMetadata(info) != nil {
		return false
	}
	name, size := info.BestName(), info.Length
	if len(info.Files) == 1 {
		file := info.Files[0]
		path := file.BestPath()
		if len(path) != 1 {
			return false
		}
		name, size = path[0], file.Length
	}
	if name != filepath.Base(video) {
		return false
	}
	local, err := os.Stat(video)
	return err == nil && local.Mode().IsRegular() && local.Size() == size
}

// validateTorrentPaths returns whether torrent paths strictly match the source
// and whether a same-basename layout mismatch can still identify provenance.
func validateTorrentPaths(meta api.ClientSubject, info metainfo.Info) (bool, bool) {
	fileList := meta.FileList
	metaPath := strings.TrimSpace(meta.SourcePath)
	wrongFile := false

	torrentFiles := buildTorrentFileList(info)
	if len(torrentFiles) == 0 {
		return false, false
	}

	if meta.DiscType != "" {
		common := commonPath(torrentFiles)
		base := pathutil.Base(metaPath)
		if torrentPathContainsSourceBase(common, base) {
			return true, false
		}
		return false, false
	}

	if len(torrentFiles) == 1 && len(fileList) == 1 {
		if strings.EqualFold(pathutil.Base(torrentFiles[0]), pathutil.Base(fileList[0])) {
			if pathutil.Base(torrentFiles[0]) == torrentFiles[0] {
				return true, false
			}
			// Folder-wrapped single-file torrents can still identify tracker
			// provenance, but their layout is wrong for torrent-file reuse.
			wrongFile = true
		}
		return false, wrongFile
	}

	if len(torrentFiles) == len(fileList) && len(fileList) > 0 {
		torrentCommon := commonPath(torrentFiles)
		actualCommon := commonPath(fileList)
		if strings.Contains(strings.ToLower(actualCommon), strings.ToLower(torrentCommon)) {
			return true, false
		}
	}

	return false, false
}

func torrentPathContainsSourceBase(path string, base string) bool {
	trimmedBase := strings.TrimSpace(base)
	if trimmedBase == "" {
		return false
	}
	if strings.Contains(strings.ToLower(path), strings.ToLower(trimmedBase)) {
		return true
	}
	canonicalPath := canonicalTorrentName(path)
	canonicalBase := canonicalTorrentName(trimmedBase)
	return canonicalPath != "" && canonicalBase != "" && strings.Contains(canonicalPath, canonicalBase)
}

func buildTorrentFileList(info metainfo.Info) []string {
	files := torrentV1Files(info)
	if len(files) == 0 {
		return nil
	}
	root := info.BestName()
	result := make([]string, 0, len(files))
	for _, file := range files {
		parts := file.BestPath()
		if len(parts) == 0 {
			result = append(result, root)
			continue
		}
		full := append([]string{root}, parts...)
		result = append(result, filepath.Join(full...))
	}
	return result
}

func torrentV1Files(info metainfo.Info) []metainfo.FileInfo {
	if !info.HasV1() {
		return nil
	}
	if len(info.Files) != 0 {
		return info.Files
	}
	return []metainfo.FileInfo{{Length: info.Length}}
}

func commonPath(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	parts := splitPath(paths[0])
	for _, value := range paths[1:] {
		candidate := splitPath(value)
		limit := min(len(candidate), len(parts))
		idx := 0
		for idx < limit {
			if parts[idx] != candidate[idx] {
				break
			}
			idx++
		}
		parts = parts[:idx]
		if len(parts) == 0 {
			return ""
		}
	}
	return strings.Join(parts, "/")
}

func splitPath(value string) []string {
	cleaned := filepath.ToSlash(filepath.Clean(value))
	trimmed := strings.Trim(cleaned, "/")
	if trimmed == "" {
		return nil
	}
	return strings.Split(trimmed, "/")
}

// preferredPieceLabel identifies reusable torrents meeting the automatic 16 MiB preference.
func preferredPieceLabel(pieceSize int64) string {
	if pieceSize > 0 && pieceSize <= max16PieceSize {
		return "16MiB"
	}
	return ""
}

func shouldReplaceBest(pieceSize int64, bestPiece int64) bool {
	return bestPiece == 0 || pieceSize < bestPiece
}

func mapKeys(values map[string]struct{}) []string {
	result := make([]string, 0, len(values))
	for key := range values {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}
