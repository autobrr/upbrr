// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dupe

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/rls"

	"github.com/autobrr/upbrr/internal/mediafacts"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/pkg/api"
)

var (
	candidateResolutionPattern = regexp.MustCompile(`(?i)\b(8640p|4320p|2160p|1080[pi]|720p|576[pi]|540p|480[pi])\b`)
	candidateEpisodePattern    = regexp.MustCompile(`(?i)\bS(\d{1,3})(?:E(\d{1,4}))?\b`)
	candidateDailyDatePattern  = regexp.MustCompile(`\b(20\d{2})[.\-_ ](\d{2})[.\-_ ](\d{2})\b`)
)

// TrackerCandidate is protocol-independent private candidate evidence.
type TrackerCandidate struct {
	TVScope           *api.DupeTVScope
	Evidence          api.DupeReleaseEvidence
	SourceFingerprint api.WorkflowFingerprint
	ProviderIDs       []api.TrackerProviderID
	providerConflicts []string

	// ResolutionConflicts preserves conflicting structured values without choosing a resolution.
	ResolutionConflicts []string `json:",omitempty"`

	// TrackerSlot preserves the adapter's opaque native evidence, including unknown components.
	TrackerSlot      string
	ID               string
	Name             string
	DisplayNameOnly  bool `json:",omitempty"`
	Files            []string
	FileCount        int
	SizeBytes        int64
	SizeKnown        bool
	Category         string
	Type             string
	CanonicalType    string
	Source           string
	Resolution       string
	Codec            string
	Container        string
	Provider         string
	Group            string
	ReleaseOrigin    string
	Edition          string
	Region           string
	ThreeD           string
	Repack           string
	Season           int
	Episode          int
	Date             string
	Pack             bool
	Internal         bool
	Trumpable        bool
	Flags            []string
	HDR              api.HDRFacts
	DetailsLink      string
	privateDownload  string
	contentFromTitle bool
}

// NormalizeCandidate converts one adapter entry without exposing private
// download evidence to public evaluation projections.
func NormalizeCandidate(entry api.DupeEntry, _ string) TrackerCandidate {
	source := entry
	source.Download, source.Link = "", ""
	sourceFingerprint, _ := api.CanonicalWorkflowFingerprint(source)
	candidate := TrackerCandidate{
		TVScope:           entry.TVScope.Clone(),
		ProviderIDs:       slices.Clone(entry.ProviderIDs),
		SourceFingerprint: sourceFingerprint,
		Evidence:          entry.Evidence,
		TrackerSlot:       entry.TrackerSlot,
		ID:                strings.TrimSpace(entry.ID),
		Name:              strings.TrimSpace(entry.Name),
		DisplayNameOnly:   entry.DisplayNameOnly,
		Files:             append([]string(nil), entry.Files...),
		FileCount:         entry.FileCount,
		SizeBytes:         entry.SizeBytes,
		SizeKnown:         entry.SizeKnown,
		Category:          strings.TrimSpace(entry.Category),
		Type:              strings.TrimSpace(entry.Type),
		CanonicalType:     strings.TrimSpace(entry.CanonicalType),
		Source:            strings.TrimSpace(entry.Source),
		Resolution:        strings.TrimSpace(entry.Res),
		Codec:             strings.TrimSpace(entry.Codec),
		Container:         strings.TrimSpace(entry.Container),
		Provider:          strings.TrimSpace(entry.Provider),
		Group:             strings.TrimSpace(entry.Group),
		ReleaseOrigin:     strings.TrimSpace(entry.ReleaseOrigin),
		Edition:           strings.TrimSpace(entry.Edition),
		Region:            strings.TrimSpace(entry.Region),
		ThreeD:            strings.TrimSpace(entry.ThreeD),
		Repack:            strings.TrimSpace(entry.Repack),
		Season:            entry.Season,
		Episode:           entry.Episode,
		Pack:              entry.Pack,
		Internal:          entry.Internal,
		Trumpable:         entry.Trumpable,
		Flags:             append([]string(nil), entry.Flags...),
		HDR:               cloneHDRFacts(entry.HDR),
		DetailsLink:       strings.TrimSpace(entry.Link),
		privateDownload:   strings.TrimSpace(entry.Download),

		ResolutionConflicts: slices.Clone(entry.ResolutionConflicts),
	}
	if candidate.FileCount == 0 {
		candidate.FileCount = len(candidate.Files)
	}
	if candidate.TVScope != nil {
		candidate.Pack = false
		if candidate.TVScope.Season != nil {
			candidate.Season = *candidate.TVScope.Season
		}
		if len(candidate.TVScope.Episodes) > 0 {
			candidate.Episode = candidate.TVScope.Episodes[0]
		}
	}
	if candidate.HDR.Status == "" {
		candidate.HDR = NormalizeTrackerHDRFlags(entry.Flags, entry.FlagsPresent, entry.FlagsComplete)
	}
	enrichCandidateCoordinatesFromTitle(&candidate)
	candidate.contentFromTitle = candidate.Season != entry.Season || candidate.Episode != entry.Episode || candidate.Pack != entry.Pack || candidate.Date != ""
	if candidate.HDR.Status == api.HDREvidenceMissing {
		if titleHDR := hdrFactsFromCandidateTitle(candidate.Name); titleHDR.Status != api.HDREvidenceMissing {
			candidate.HDR = titleHDR
		}
	}
	return candidate
}

// NormalizeTrackerHDRFlags maps fixture-backed tracker flags while preserving
// partial and missing evidence semantics.
func NormalizeTrackerHDRFlags(flags []string, present bool, complete bool) api.HDRFacts {
	facts := api.HDRFacts{
		Origin: api.HDREvidenceTrackerAPI,
		Status: api.HDREvidencePartial,
	}
	if present {
		facts.SourceFields = []string{"flags"}
	}
	for _, flag := range flags {
		normalized := strings.ToUpper(strings.TrimSpace(flag))
		switch normalized {
		case "DV", "DOVI", "DOLBY VISION":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatDolbyVision)
		case "HDR10+":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDR10Plus)
		case "HDR", "HDR10":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDR10)
		case "HLG":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHLG)
		case "PQ10":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatPQ10)
		case "HDR VIVID", "HDRVIVID":
			mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDRVivid)
		}
	}
	switch {
	case complete && present && len(flags) == 0:
		facts.Formats = []api.HDRFormat{api.HDRFormatSDR}
		facts.Status = api.HDREvidenceComplete
	case complete && len(facts.Formats) > 0:
		facts.Status = api.HDREvidenceComplete
	case len(facts.Formats) == 0:
		facts.Origin = api.HDREvidenceUnknown
		facts.Status = api.HDREvidenceMissing
	}
	mediafacts.AddHDRFallbacks(&facts)
	return facts
}

func enrichCandidateCoordinatesFromTitle(candidate *TrackerCandidate) {
	if candidate == nil || candidate.TVScope != nil {
		return
	}
	if candidate.Season == 0 || (!candidate.Pack && candidate.Episode == 0) {
		if match := candidateEpisodePattern.FindStringSubmatch(strings.ReplaceAll(candidate.Name, "_", ".")); len(match) >= 2 {
			if candidate.Season == 0 {
				candidate.Season, _ = strconv.Atoi(match[1])
			}
			if len(match) == 3 && match[2] != "" && candidate.Episode == 0 {
				candidate.Episode, _ = strconv.Atoi(match[2])
			} else if len(match) < 3 || match[2] == "" {
				candidate.Pack = true
			}
		}
	}
	if candidate.Date == "" {
		if scope := contentScopeFromTitle(candidate.Name, FactOriginTrackerTitle); scope.Kind == contentScopeDaily {
			candidate.Date = scope.Date
		}
	}
}

// hdrFactsFromCandidateTitle excludes work-title and group tokens when a
// release-name metadata boundary is available.
func hdrFactsFromCandidateTitle(name string) api.HDRFacts {
	if metadata, bounded := TrackerTitleMetadata(rls.ParseString(name)); bounded {
		name = metadata
	}
	return NormalizeTrackerTitleHDR(name)
}

// NormalizeTrackerTitleHDR maps explicit markers anywhere in tracker-supplied
// text to partial HDR evidence. It accepts free-form remaster metadata and does
// not infer SDR from marker absence.
func NormalizeTrackerTitleHDR(name string) api.HDRFacts {
	upper := strings.ToUpper(name)
	facts := api.HDRFacts{
		Origin:       api.HDREvidenceTrackerTitle,
		Status:       api.HDREvidencePartial,
		SourceFields: []string{"title"},
	}
	if strings.Contains(upper, "DOLBY.VISION") || strings.Contains(upper, "DOLBY VISION") || strings.Contains(upper, "DOVI") ||
		tokenPresent(upper, "DV") || tokenPresent(upper, "DV5") {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatDolbyVision)
		if strings.Contains(upper, "DOLBY.VISION.PROFILE.5") || strings.Contains(upper, "DOLBY VISION PROFILE 5") ||
			strings.Contains(upper, "DOVI.P5") || tokenPresent(upper, "DV5") {
			facts.DolbyVisionProfile = "5"
		}
	}
	hdrVivid := tokenPresent(upper, "HDRVIVID") || strings.Contains(upper, "HDR.VIVID") || strings.Contains(upper, "HDR VIVID") ||
		strings.Contains(upper, "HDR-VIVID") || strings.Contains(upper, "HDR_VIVID")
	if hdrVivid {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDRVivid)
	}
	if tokenPresent(upper, "WCG") {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatWCG)
	}
	switch {
	case strings.Contains(upper, "HDR10+"), strings.Contains(upper, "HDR10PLUS"), tokenPresent(upper, "HDR10P"):
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDR10Plus)
	case tokenPresent(upper, "HDR10"), !hdrVivid && tokenPresent(upper, "HDR"):
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHDR10)
	}
	if tokenPresent(upper, "HLG") {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatHLG)
	}
	if tokenPresent(upper, "PQ10") {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatPQ10)
	}
	if len(facts.Formats) == 0 && tokenPresent(upper, "SDR") {
		mediafacts.AddHDRFormat(&facts.Formats, api.HDRFormatSDR)
	}
	if len(facts.Formats) == 0 {
		facts.Origin = api.HDREvidenceUnknown
		facts.Status = api.HDREvidenceMissing
		return facts
	}
	mediafacts.AddHDRFallbacks(&facts)
	return facts
}

func tokenPresent(value string, token string) bool {
	return slices.Contains(strings.FieldsFunc(value, func(r rune) bool {
		return r == '.' || r == ' ' || r == '_' || r == '-' || r == '[' || r == ']'
	}), token)
}

func cloneHDRFacts(facts api.HDRFacts) api.HDRFacts {
	facts.Formats = append([]api.HDRFormat(nil), facts.Formats...)
	facts.FallbackFormats = append([]api.HDRFormat(nil), facts.FallbackFormats...)
	facts.SourceFields = append([]string(nil), facts.SourceFields...)
	facts.Contradictions = append([]string(nil), facts.Contradictions...)
	return facts
}

// providerIdentityConflicts compares only known IDs; missing or malformed IDs
// do not establish disagreement with independently selected provider resources.
func providerIdentityConflicts(ids []api.TrackerProviderID, identity api.ExternalIdentity) []string {
	var conflicts []string
	for _, item := range ids {
		provider := api.IdentityProvider(strings.ToLower(strings.TrimSpace(item.Provider)))
		wanted, known := identity.ProviderID(provider)
		if !known {
			continue
		}
		value := strings.TrimSpace(item.Value)
		if provider == api.IdentityProviderIMDB {
			value = strings.TrimPrefix(strings.ToLower(value), "tt")
		}
		if id := providerid.ParseDecimal(value); id > 0 && id != wanted {
			conflicts = append(conflicts, string(provider))
		}
	}
	slices.Sort(conflicts)
	return slices.Compact(conflicts)
}
