// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package preparedrelease

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/sourcelayout"
	"github.com/autobrr/upbrr/pkg/api"
)

type normalizedPrepareInput struct {
	input     api.PrepareInput
	sourceKey string
}

// normalizePrepareInput canonicalizes fact-producing values before inspection
// and compatibility hashing while preserving one-shot controls unchanged.
func normalizePrepareInput(input api.PrepareInput) (normalizedPrepareInput, error) {
	primary, err := normalizeSourcePath(input.SourcePath)
	if err != nil {
		return normalizedPrepareInput{}, err
	}
	input.SourcePath = primary
	if input.Policy.IncludeSRT && !input.Policy.KeepFolder {
		return normalizedPrepareInput{}, fmt.Errorf("prepared release: including SRT subtitles requires keeping the source folder: %w", internalerrors.ErrInvalidInput)
	}
	input.Instructions.Bluray, err = input.Instructions.Bluray.Normalize()
	if err != nil {
		return normalizedPrepareInput{}, fmt.Errorf("prepared release: normalize Blu-ray selection: %w", err)
	}
	input.Instructions.SourceLookup = strings.TrimSpace(input.Instructions.SourceLookup)
	input.Instructions.Playlist.Selected = normalizePlaylistSelection(input.Instructions.Playlist.Selected)
	input.Instructions.TrackerIDs = normalizeTrackerIDs(input.Instructions.TrackerIDs)
	input.Search.Client = normalizeOptionalString(input.Search.Client)
	input.Search.InfoHash = strings.TrimSpace(input.Search.InfoHash)
	if input.Search.InfoHash != "" {
		normalizedHash, ok := providerid.ParseInfoHash(input.Search.InfoHash)
		if !ok {
			return normalizedPrepareInput{}, fmt.Errorf(
				"prepared release: infohash must be a 40-character hexadecimal v1 hash: %w",
				internalerrors.ErrInvalidInput,
			)
		}
		input.Search.InfoHash = normalizedHash
	}
	input.MetadataRequirements, err = input.MetadataRequirements.Normalize()
	if err != nil {
		return normalizedPrepareInput{}, fmt.Errorf("prepared release: normalize metadata requirements: %w", err)
	}
	return normalizedPrepareInput{input: input, sourceKey: canonicalSourceKey(primary)}, nil
}

// effectivePrepareInput routes a v1 infohash supplied through SourceLookup to
// the effective client search policy without erasing the caller's SourceLookup
// from EffectiveInstructions or workflow state.
func effectivePrepareInput(input api.PrepareInput) api.PrepareInput {
	if hash, ok := providerid.ParseInfoHash(input.Instructions.SourceLookup); ok {
		if input.Search.InfoHash == "" {
			input.Search.InfoHash = hash
		}
		input.Instructions.SourceLookup = ""
	}
	return input
}

// normalizeTrackerIDs lowercases tracker keys and drops blank keys and values.
func normalizeTrackerIDs(values map[string]string) map[string]string {
	if values == nil {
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

// normalizeOptionalString trims a present value without collapsing it to nil.
func normalizeOptionalString(value *string) *string {
	if value == nil {
		return nil
	}
	normalized := strings.TrimSpace(*value)
	return &normalized
}

func normalizeSourcePath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", internalerrors.ErrInvalidInput
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", fmt.Errorf("prepared release: normalize source path: %w", err)
	}
	return filepath.Clean(abs), nil
}

func canonicalSourceKey(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = filepath.Clean(value)
	if runtime.GOOS == "windows" {
		value = strings.ToLower(value)
	}
	return value
}

// CanonicalSourceKey returns the normalized source key used for prepared
// release ownership and source-scoped persistence.
func CanonicalSourceKey(value string) string {
	return canonicalSourceKey(value)
}

func normalizePlaylistSelection(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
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

// inspectSource inventories the validated layout and returns its canonical
// manifest plus a deterministic source fingerprint.
func inspectSource(ctx context.Context, input api.PrepareInput, layout sourcelayout.Layout) (api.SourceManifest, string, error) {
	normalized, err := normalizePrepareInput(input)
	if err != nil {
		return api.SourceManifest{}, "", err
	}
	input = normalized.input
	if canonicalSourceKey(layout.SourcePath) != canonicalSourceKey(input.SourcePath) {
		return api.SourceManifest{}, "", fmt.Errorf("prepared release: source layout differs from input: %w", internalerrors.ErrInvalidInput)
	}
	entries := make([]api.SourceManifestEntry, 0, 1)
	var total int64
	for _, root := range []string{input.SourcePath} {
		if err := ctx.Err(); err != nil {
			return api.SourceManifest{}, "", fmt.Errorf("prepared release: inventory canceled: %w", err)
		}
		info, err := os.Stat(root)
		if err != nil {
			return api.SourceManifest{}, "", fmt.Errorf("prepared release: inspect source %s: %w", root, err)
		}
		if !info.IsDir() {
			entry := manifestEntry(root, info, layout)
			entries = append(entries, entry)
			total += entry.Size
			continue
		}
		err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("prepared release: inventory walk canceled: %w", err)
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				return fmt.Errorf("prepared release: inspect inventory entry %q: %w", path, infoErr)
			}
			item := manifestEntry(path, info, layout)
			entries = append(entries, item)
			if item.Type == api.SourceEntryTypeFile || item.Type == api.SourceEntryTypePlaylist {
				total += item.Size
			}
			return nil
		})
		if err != nil {
			return api.SourceManifest{}, "", fmt.Errorf("prepared release: inventory source %s: %w", root, err)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		left := canonicalSourceKey(entries[i].Path)
		right := canonicalSourceKey(entries[j].Path)
		return left < right
	})

	manifest := api.SourceManifest{
		SourcePath:     input.SourcePath,
		Size:           total,
		Entries:        entries,
		Classification: classifyManifest(entries),
	}
	if manifest.Classification.DiscType == "" {
		manifest.Classification.DiscType = layout.DiscType
	}
	manifest.Classification.DiscCount = len(layout.Discs)
	fingerprint, err := fingerprintJSON(sourceFingerprintPayload{
		SourcePath: canonicalSourceKey(input.SourcePath),
		Entries:    canonicalFingerprintEntries(entries),
	})
	if err != nil {
		return api.SourceManifest{}, "", fmt.Errorf("prepared release: fingerprint source: %w", err)
	}
	return manifest, fingerprint, nil
}

func manifestEntry(path string, info fs.FileInfo, layout sourcelayout.Layout) api.SourceManifestEntry {
	entryType := api.SourceEntryTypeUnknown
	switch {
	case info.IsDir():
		entryType = api.SourceEntryTypeDirectory
	case info.Mode().IsRegular():
		entryType = api.SourceEntryTypeFile
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".mpls" || ext == ".ifo" {
		entryType = api.SourceEntryTypePlaylist
	}
	disc := ""
	discID := ""
	for _, resource := range layout.Discs {
		if pathutil.IsWithinRoot(resource.Root, path) {
			disc = resource.Type
			discID = resource.ID
			break
		}
	}
	playlist := ""
	if entryType == api.SourceEntryTypePlaylist {
		playlist = filepath.Base(path)
	}
	return api.SourceManifestEntry{
		Path:       filepath.Clean(path),
		Type:       entryType,
		Size:       info.Size(),
		ModifiedAt: info.ModTime().UTC(),
		Disc:       disc,
		DiscID:     discID,
		Playlist:   playlist,
	}
}

func classifyManifest(entries []api.SourceManifestEntry) api.SourceClassification {
	classification := api.SourceClassification{}
	for _, entry := range entries {
		if classification.DiscType == "" && entry.Disc != "" {
			classification.DiscType = entry.Disc
		}
		if classification.Container == "" && entry.Type == api.SourceEntryTypeFile {
			classification.Container = strings.TrimPrefix(strings.ToLower(filepath.Ext(entry.Path)), ".")
		}
	}
	return classification
}

type sourceFingerprintPayload struct {
	SourcePath string
	Entries    []sourceFingerprintEntry
}

type sourceFingerprintEntry struct {
	Path         string
	Type         api.SourceEntryType
	Size         int64
	ModifiedNano int64
	Disc         string
	DiscID       string
	Playlist     string
}

func canonicalFingerprintEntries(entries []api.SourceManifestEntry) []sourceFingerprintEntry {
	result := make([]sourceFingerprintEntry, 0, len(entries))
	for _, entry := range entries {
		modifiedNano := entry.ModifiedAt.UTC().UnixNano()
		if entry.Type == api.SourceEntryTypeDirectory {
			modifiedNano = 0
		}
		result = append(result, sourceFingerprintEntry{
			Path:         canonicalSourceKey(entry.Path),
			Type:         entry.Type,
			Size:         entry.Size,
			ModifiedNano: modifiedNano,
			Disc:         entry.Disc,
			DiscID:       entry.DiscID,
			Playlist:     filepath.ToSlash(entry.Playlist),
		})
	}
	return result
}

// preparationCompatibility fingerprints fact instructions and reusable policy;
// intent and one-shot controls are deliberately excluded.
func preparationCompatibility(input api.PrepareInput, sourceFingerprint string, correctionRevision uint64) (api.PreparationCompatibility, error) {
	factInstructions, err := fingerprintJSON(struct {
		Instructions       api.ReleaseFactInstructions
		CorrectionRevision uint64
	}{input.Instructions, correctionRevision})
	if err != nil {
		return api.PreparationCompatibility{}, fmt.Errorf("prepared release: fingerprint fact instructions: %w", err)
	}
	infoHashPolicyVersion := 0
	if input.Search.InfoHash != "" {
		infoHashPolicyVersion = 2
	}
	packageSubtitleEvidenceVersion := 0
	if input.Policy.IncludeSRT {
		packageSubtitleEvidenceVersion = 2
	}
	policy, err := fingerprintJSON(struct {
		Policy               api.PreparationPolicy
		Search               api.ClientSearchPolicy
		MetadataRequirements api.MetadataRequirementSet
		// Refresh old requested-hash metadata for source validation and wrapper lookup.
		InfoHashPolicyVersion  int    `json:",omitempty"`
		LogoLanguagePreference string `json:",omitempty"`
		// Refresh opt-in packages prepared without subtitle coverage labels.
		PackageSubtitleEvidenceVersion int `json:",omitempty"`
	}{
		Policy:                         input.Policy,
		Search:                         input.Search,
		MetadataRequirements:           input.MetadataRequirements,
		InfoHashPolicyVersion:          infoHashPolicyVersion,
		LogoLanguagePreference:         input.LogoLanguagePreference,
		PackageSubtitleEvidenceVersion: packageSubtitleEvidenceVersion,
	})
	if err != nil {
		return api.PreparationCompatibility{}, fmt.Errorf("prepared release: fingerprint policy: %w", err)
	}
	return api.PreparationCompatibility{
		SourceFingerprint:          sourceFingerprint,
		FactInstructionFingerprint: factInstructions,
		PolicyFingerprint:          policy,
		ContractVersion:            ContractVersion,
	}, nil
}

// preparationCompatibilityForSource retires DVD generations whose root reports
// could have been written by a different disc than the canonical title.
func preparationCompatibilityForSource(
	input api.PrepareInput, sourceFingerprint string, revision uint64, discType string,
) (api.PreparationCompatibility, error) {
	compatibility, err := preparationCompatibility(input, sourceFingerprint, revision)
	if err == nil && discType == "DVD" {
		compatibility.PolicyFingerprint, err = fingerprintJSON([]string{"dvd-primary-report-v1", compatibility.PolicyFingerprint})
	}
	return compatibility, err
}

func fingerprintJSON(value any) (string, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("prepared release: marshal fingerprint input: %w", err)
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}

func preparedMediaBinding(release api.PreparedRelease) (api.PreparedMediaBinding, error) {
	fingerprint, err := release.MediaBinding()
	if err != nil {
		return api.PreparedMediaBinding{}, fmt.Errorf("prepared release: derive media binding: %w", err)
	}
	return fingerprint, nil
}
