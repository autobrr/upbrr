// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"context"
	"fmt"
	"strings"

	"github.com/autobrr/upbrr/internal/clientdiscovery"
	"github.com/autobrr/upbrr/internal/filesystem"
	"github.com/autobrr/upbrr/internal/metadata/progress"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/pkg/api"
)

// collectClientEvidence performs the preparation-owned client search and
// retains its explicit disposition with the detached result.
func (s *Service) collectClientEvidence(
	ctx context.Context,
	input api.PrepareInput,
	state preparationstate.State,
) (preparationstate.State, error) {
	step := progress.Begin(ctx, "Search configured torrent clients")
	files := state.FileList
	var duplicateVideo string
	if input.Policy.IncludeSRT {
		files = state.PackageInventory.Files
		duplicateVideo = state.VideoPath
	}
	evidence, err := s.discoverClientEvidence(ctx, input, state.SourcePath, files, state.DiscType, duplicateVideo)
	unavailable := err != nil || evidence.Disposition == clientdiscovery.DispositionUnavailable
	message := "Client discovery complete."
	if err != nil {
		message = "Client discovery failed."
	} else if unavailable {
		message = "Client evidence unavailable."
	}
	step.Finish(message, unavailable)
	if err != nil {
		return preparationstate.State{}, err
	}
	applyClientEvidence(&state, input, evidence)
	return state, nil
}

func (s *Service) discoverClientEvidence(
	ctx context.Context,
	input api.PrepareInput,
	sourcePath string,
	fileList []string,
	discType string,
	duplicateVideo string,
) (clientdiscovery.Evidence, error) {
	discovery := s.clients
	if discovery == nil {
		discovery = clientdiscovery.New(nil, s.logger)
	}
	evidence, err := discovery.Discover(ctx, clientdiscovery.SearchInput{
		SourcePath:         sourcePath,
		FileList:           fileList,
		DiscType:           discType,
		KeepFolder:         input.Policy.KeepFolder,
		Policy:             input.Search,
		ForceRecheck:       input.Controls.ForceRecheck,
		CompareSourceSizes: true,
		DuplicateVideoPath: duplicateVideo,
	})
	if err != nil {
		return clientdiscovery.Evidence{}, fmt.Errorf("metadata: discover client evidence: %w", err)
	}
	evidence, differing, err := clientdiscovery.ResolveSources(evidence, input.Search)
	if err != nil {
		return clientdiscovery.Evidence{}, fmt.Errorf("metadata: resolve client torrent source: %w", err)
	}
	if differing > 0 {
		s.logger.Warnf("client discovery: decision=keep source=pinned excluded=%d reason=size_mismatch", differing)
	}
	return evidence, nil
}

// applyClientEvidence merges a detached client snapshot into preparation state.
// Explicit tracker IDs already present in state take precedence over discovered IDs.
func applyClientEvidence(state *preparationstate.State, input api.PrepareInput, evidence clientdiscovery.Evidence) {
	applyClientEvidenceSnapshot(state, clientEvidenceSnapshot(input, evidence))
}

func applyClientEvidenceSnapshot(state *preparationstate.State, snapshot preparationstate.ClientEvidenceSnapshot) {
	if state == nil {
		return
	}
	state.ClientEvidence = preparationstate.CloneClientEvidenceSnapshot(snapshot)
	evidence := state.ClientEvidence.Result
	if evidence.InfoHash != "" {
		state.InfoHash = evidence.InfoHash
	}
	if evidence.TorrentPath != "" {
		state.DiscoveredTorrentPath = evidence.TorrentPath
	}
	if state.TrackerIDs == nil && len(evidence.TrackerIDs) > 0 {
		state.TrackerIDs = make(map[string]string, len(evidence.TrackerIDs))
	}
	for key, value := range evidence.TrackerIDs {
		if _, exists := state.TrackerIDs[key]; !exists {
			state.TrackerIDs[key] = value
		}
	}
	state.FoundTrackerMatch = evidence.FoundTrackerMatch
	state.TorrentComments = cloneTorrentMatches(evidence.TorrentComments)
	state.PieceSizeConstraint = evidence.PieceSizeConstraint
	state.FoundPreferredPiece = evidence.FoundPreferredPiece
	metadataTrackers := evidence.MatchedTrackers
	if evidence.SourceSizeInventory != "" {
		metadataTrackers = evidence.MetadataMatchedTrackers
	}
	state.MatchedEvidenceTrackers = mergeNormalizedTrackers(state.MatchedEvidenceTrackers, metadataTrackers)
	state.EvidenceTrackers = mergeNormalizedTrackers(state.EvidenceTrackers, metadataTrackers)
}

func clientEvidenceSnapshot(input api.PrepareInput, evidence clientdiscovery.Evidence) preparationstate.ClientEvidenceSnapshot {
	result := api.ClientSearchResult{
		SourceSizeInventory:        evidence.SourceSizeInventory,
		TorrentSourceSizes:         evidence.TorrentSourceSizes,
		SourceSizeSearchIncomplete: evidence.SourceSizeSearchIncomplete,
		InfoHash:                   evidence.InfoHash,
		TorrentPath:                evidence.TorrentPath,
		TorrentCandidates:          append([]api.ClientTorrentCandidate(nil), evidence.TorrentCandidates...),
		TorrentDataVerified:        evidence.TorrentDataVerified,
		TrackerIDs:                 cloneTrackerIDs(evidence.TrackerIDs),
		FoundTrackerMatch:          evidence.FoundTrackerMatch,
		TorrentComments:            cloneTorrentMatches(evidence.TorrentComments),
		PieceSizeConstraint:        evidence.PieceSizeConstraint,
		FoundPreferredPiece:        evidence.FoundPreferredPiece,
		MatchedTrackers:            append([]string(nil), evidence.MatchedTrackers...),
		MetadataMatchedTrackers:    evidence.MetadataMatchedTrackers,
	}
	disposition := preparationstate.ClientEvidenceDispositionUnknown
	switch evidence.Disposition {
	case clientdiscovery.DispositionSearched:
		disposition = preparationstate.ClientEvidenceDispositionSearched
	case clientdiscovery.DispositionSkipped:
		disposition = preparationstate.ClientEvidenceDispositionSkipped
	case clientdiscovery.DispositionUnavailable:
		disposition = preparationstate.ClientEvidenceDispositionUnavailable
	}
	forced := input.Controls.ForceRecheck != nil &&
		*input.Controls.ForceRecheck && disposition == preparationstate.ClientEvidenceDispositionSearched
	return preparationstate.CloneClientEvidenceSnapshot(preparationstate.ClientEvidenceSnapshot{
		Disposition:   disposition,
		Policy:        input.Search,
		ForcedRecheck: forced,
		Result:        result,
	})
}

// HydrateClientEvidence rebuilds only the private client snapshot needed when
// a compatible persisted generation is first reused after process restart.
func (s *Service) HydrateClientEvidence(
	ctx context.Context,
	request preparationstate.Request,
) (preparationstate.ClientEvidenceSnapshot, error) {
	discType := request.Layout.DiscType
	if strings.TrimSpace(discType) == "" {
		discType = request.Manifest.Classification.DiscType
	}
	var files []string
	var duplicateVideo string
	if discType == "" {
		_, videos, err := filesystem.CollectVideoFiles(ctx, request.Manifest.SourcePath, false)
		if err != nil {
			return preparationstate.ClientEvidenceSnapshot{}, fmt.Errorf("metadata: hydrate client evidence video files: %w", err)
		}
		files = videos
	} else {
		for _, entry := range request.Manifest.Entries {
			if entry.Type == api.SourceEntryTypeFile || entry.Type == api.SourceEntryTypePlaylist {
				files = append(files, entry.Path)
			}
		}
	}
	if request.Input.Policy.IncludeSRT {
		selection, err := filesWithSRT(request.Manifest, files, discType != "")
		if err != nil {
			return preparationstate.ClientEvidenceSnapshot{}, err
		}
		duplicateVideo = files[0]
		files = selection.files
	}
	evidence, err := s.discoverClientEvidence(ctx, request.Input, request.Manifest.SourcePath, files, discType, duplicateVideo)
	if err != nil {
		return preparationstate.ClientEvidenceSnapshot{}, fmt.Errorf("metadata: hydrate client evidence: %w", err)
	}
	return clientEvidenceSnapshot(request.Input, evidence), nil
}

// mergeNormalizedTrackers preserves first-seen order while deduplicating uppercase names.
func mergeNormalizedTrackers(existing []string, additional []string) []string {
	seen := make(map[string]struct{}, len(existing)+len(additional))
	result := make([]string, 0, len(existing)+len(additional))
	for _, values := range [][]string{existing, additional} {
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
	}
	return result
}

// cloneTorrentMatches detaches nested URL slices before evidence enters mutable state.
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
