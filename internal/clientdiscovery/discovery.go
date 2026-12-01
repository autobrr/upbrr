// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

// Package clientdiscovery owns normalized, source-scoped torrent-client
// discovery for canonical preparation.
package clientdiscovery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/pkg/api"
)

// SearchInput contains only source facts and search choices needed for one
// client-discovery operation.
type SearchInput struct {
	// SourcePath is the canonical local source path supplied to the client adapter.
	SourcePath string
	// FileList contains source-relative or local file evidence used for matching.
	FileList []string
	// DiscType identifies disc layouts whose files require client-specific matching.
	DiscType string
	// KeepFolder preserves a supplied directory in the requested torrent layout.
	KeepFolder bool
	// Policy controls skipping and optional client selection.
	Policy api.ClientSearchPolicy
	// ForceRecheck forwards an explicit hash-recheck choice to the selected client.
	ForceRecheck *bool
	// FindAllCandidates requests additional exports after existing artifacts fail policy.
	FindAllCandidates  bool
	CompareSourceSizes bool
	// RequireInfoHash prevents a pinned client lookup from falling back to ordinary search.
	RequireInfoHash bool
}

// Disposition identifies whether a discovery request searched, was explicitly
// skipped, or could not search because no usable client adapter was available.
type Disposition string

const (
	DispositionSearched    Disposition = "searched"
	DispositionSkipped     Disposition = "skipped"
	DispositionUnavailable Disposition = "unavailable"
)

// Evidence is a detached normalized client snapshot. Callers decide which
// fields become private preparation evidence or operation-local state.
type Evidence struct {
	// Disposition distinguishes an empty search result from no search.
	Disposition Disposition
	// InfoHash is the normalized hash of the matched local torrent.
	InfoHash string
	// TorrentPath is the reusable local metainfo path returned by the client search.
	TorrentPath string
	// TorrentCandidates carries captured alternatives with their own infohashes.
	TorrentCandidates          []api.ClientTorrentCandidate
	SourceSizeInventory        api.WorkflowFingerprint
	SourceSizeScannedAt        time.Time
	TorrentSourceSizes         []api.TorrentSourceSizeEvidence
	SourceSizeSearchIncomplete bool
	// TorrentDataVerified reports that TorrentPath belongs to a complete client
	// record whose content path exactly matched the searched source.
	TorrentDataVerified bool
	// TrackerIDs maps normalized tracker names to IDs extracted from the matched torrent.
	TrackerIDs map[string]string
	// FoundTrackerMatch reports whether any configured tracker matched.
	FoundTrackerMatch bool
	// TorrentComments contains detached tracker comment evidence.
	TorrentComments []api.TorrentMatch
	// PieceSizeConstraint carries any client-derived piece-size requirement.
	PieceSizeConstraint string
	// FoundPreferredPiece records the preferred reusable piece size when found.
	FoundPreferredPiece string
	// MatchedTrackers contains deduplicated, uppercase tracker names in sorted order.
	MatchedTrackers []string
}

// Module hides client availability, skip semantics, normalization, and error
// wrapping behind one operation-shaped interface.
type Module struct {
	clients api.ClientService
	logger  api.Logger
}

// New constructs a client-discovery module. A nil client adapter represents a
// runtime without local client discovery and produces unavailable evidence.
func New(clients api.ClientService, logger api.Logger) *Module {
	if logger == nil {
		logger = api.NopLogger{}
	}
	return &Module{clients: clients, logger: logger}
}

// Discover obtains one current client snapshot and always reports why a search
// did or did not execute. Client failures produce unavailable evidence, while
// request validation, cancellation and failed explicit rechecks remain fatal.
func (m *Module) Discover(ctx context.Context, input SearchInput) (Evidence, error) {
	if m == nil {
		return Evidence{}, errors.New("client discovery: module is not initialized")
	}
	if ctx == nil {
		return Evidence{}, errors.New("client discovery: context is required")
	}
	if strings.TrimSpace(input.SourcePath) == "" {
		return Evidence{}, fmt.Errorf("client discovery: source path is required: %w", internalerrors.ErrInvalidInput)
	}
	if err := ctx.Err(); err != nil {
		return Evidence{}, fmt.Errorf("client discovery: canceled before search: %w", err)
	}
	logger := logging.FromContext(ctx, m.logger)
	if input.Policy.Skip && strings.TrimSpace(input.Policy.InfoHash) == "" {
		logger.Debugf("client discovery: decision=skip reason=requested")
		return Evidence{Disposition: DispositionSkipped}, nil
	}
	if m.clients == nil {
		if input.Policy.InfoHash != "" {
			logger.Errorf("client discovery: requested infohash ignored because no client is available; continuing ordinary discovery")
		}
		logger.Debugf("client discovery: decision=skip reason=client_unavailable")
		return Evidence{Disposition: DispositionUnavailable}, nil
	}

	logger.Debugf("client discovery: decision=start files=%d disc=%t", len(input.FileList), strings.TrimSpace(input.DiscType) != "")
	started := time.Now()
	result, err := m.clients.SearchPathedTorrents(ctx, api.ClientSubject{
		InfoHash:           input.Policy.InfoHash,
		RequireInfoHash:    input.RequireInfoHash,
		SourcePath:         strings.TrimSpace(input.SourcePath),
		FileList:           append([]string(nil), input.FileList...),
		DiscType:           strings.TrimSpace(input.DiscType),
		KeepFolder:         input.KeepFolder,
		FindAllCandidates:  input.FindAllCandidates,
		CompareSourceSizes: input.CompareSourceSizes,
		ClientOverrides: api.ClientOverrides{
			Client:       cloneString(input.Policy.Client),
			ForceRecheck: cloneBool(input.ForceRecheck),
		},
	})
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Evidence{}, fmt.Errorf("client discovery: search canceled: %w", ctxErr)
	}
	if err != nil {
		if input.RequireInfoHash || errors.Is(err, internalerrors.ErrClientRecheckFailed) {
			return Evidence{}, fmt.Errorf("client discovery: %w", err)
		}
		logger.Debugf("client discovery: decision=degrade reason=search_failed")
		return Evidence{Disposition: DispositionUnavailable}, nil
	}
	evidence := normalizeEvidence(result)
	if input.ForceRecheck != nil && *input.ForceRecheck {
		evidence.TorrentDataVerified = false
	}
	evidence.Disposition = DispositionSearched
	if input.CompareSourceSizes && evidence.SourceSizeInventory != "" {
		evidence.SourceSizeScannedAt = started
	}
	logger.Debugf(
		"client discovery: decision=complete matched=%t trackers=%d ids=%d reusable_torrent=%t",
		evidence.FoundTrackerMatch,
		len(evidence.MatchedTrackers),
		len(evidence.TrackerIDs),
		evidence.TorrentPath != "",
	)
	return evidence, nil
}

// normalizeEvidence detaches slices and maps from the client result and applies
// the canonical tracker-name and whitespace normalization used by all callers.
func normalizeEvidence(value api.ClientSearchResult) Evidence {
	sizes := slices.Clone(value.TorrentSourceSizes)
	for i := range sizes {
		sizes[i].Differences = slices.Clone(sizes[i].Differences)
	}
	return Evidence{
		SourceSizeInventory:        value.SourceSizeInventory,
		TorrentSourceSizes:         sizes,
		SourceSizeSearchIncomplete: value.SourceSizeSearchIncomplete,
		InfoHash:                   strings.TrimSpace(value.InfoHash),
		TorrentPath:                strings.TrimSpace(value.TorrentPath),
		TorrentCandidates:          append([]api.ClientTorrentCandidate(nil), value.TorrentCandidates...),
		TorrentDataVerified:        value.TorrentDataVerified,
		TrackerIDs:                 normalizeTrackerIDs(value.TrackerIDs),
		FoundTrackerMatch:          value.FoundTrackerMatch,
		TorrentComments:            cloneTorrentMatches(value.TorrentComments),
		PieceSizeConstraint:        strings.TrimSpace(value.PieceSizeConstraint),
		FoundPreferredPiece:        strings.TrimSpace(value.FoundPreferredPiece),
		MatchedTrackers:            normalizeTrackers(value.MatchedTrackers),
	}
}

// normalizeTrackerIDs lowercases tracker keys and drops blank keys and values.
func normalizeTrackerIDs(values map[string]string) map[string]string {
	if len(values) == 0 {
		return nil
	}
	result := make(map[string]string, len(values))
	for key, value := range values {
		key = strings.ToLower(strings.TrimSpace(key))
		value = strings.TrimSpace(value)
		if key != "" && value != "" {
			result[key] = value
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// normalizeTrackers returns unique uppercase tracker names in deterministic order.
func normalizeTrackers(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToUpper(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// cloneTorrentMatches detaches nested tracker URL slices from client-owned results.
func cloneTorrentMatches(values []api.TorrentMatch) []api.TorrentMatch {
	if values == nil {
		return nil
	}
	result := make([]api.TorrentMatch, len(values))
	for index, value := range values {
		result[index] = value
		result[index].TrackerURLsRaw = append([]string(nil), value.TrackerURLsRaw...)
		result[index].TrackerURLs = append([]api.TrackerMatch(nil), value.TrackerURLs...)
		result[index].MatchedTrackers = append([]string(nil), value.MatchedTrackers...)
	}
	return result
}

// cloneString trims and detaches a non-empty optional client selector.
func cloneString(value *string) *string {
	if value == nil {
		return nil
	}
	cloned := strings.TrimSpace(*value)
	if cloned == "" {
		return nil
	}
	return &cloned
}

// cloneBool detaches an optional boolean override.
func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
