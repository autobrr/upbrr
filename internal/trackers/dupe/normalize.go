// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package dupe

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/autobrr/rls"

	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/metadata/seasonep"
	trackerspkg "github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/pkg/api"
)

// GeneralPolicyID identifies the always-on structural comparison policy.
const GeneralPolicyID = trackerspkg.GeneralDuplicatePolicyID

// FactStatus records evidence completeness for one normalized dimension.
type FactStatus string

const (
	// FactComplete indicates the normalized value is fully evidenced.
	FactComplete FactStatus = "complete"
	// FactPartial indicates only partial evidence supports the normalized value.
	FactPartial FactStatus = "partial"
	// FactMissing indicates no usable evidence supports the normalized value.
	FactMissing FactStatus = "missing"
	// FactContradictory indicates available evidence conflicts.
	FactContradictory FactStatus = "contradictory"
)

// FactOrigin identifies the strongest source used for one normalized fact.
type FactOrigin string

const (
	// FactOriginTargetMedia identifies prepared target media evidence.
	FactOriginTargetMedia FactOrigin = "target_media"
	// FactOriginTrackerAPI identifies tracker API evidence.
	FactOriginTrackerAPI FactOrigin = "tracker_api"
	// FactOriginTrackerTitle identifies tracker-title evidence.
	FactOriginTrackerTitle FactOrigin = "tracker_title"
	// FactOriginContentName identifies release/content-name evidence.
	FactOriginContentName FactOrigin = "content_name"
	// FactOriginTrackerPolicy identifies tracker-policy evidence.
	FactOriginTrackerPolicy FactOrigin = "tracker_policy"
	// FactOriginUnknown identifies an unclassified evidence source.
	FactOriginUnknown FactOrigin = "unknown"
)

// Fact preserves a normalized value and its provenance without raw protocol
// payloads or private URLs.
type Fact struct {
	Value          string
	Status         FactStatus
	Origin         FactOrigin
	SourceFields   []string
	Contradictions []string
}

// DimensionComparison is the four-state result for one fact dimension.
type DimensionComparison string

const (
	// DimensionEqual indicates both sides have the same known value.
	DimensionEqual DimensionComparison = "equal"
	// DimensionDifferent indicates both sides have different known values.
	DimensionDifferent DimensionComparison = "different"
	// DimensionUnknown indicates the comparison lacks sufficient evidence.
	DimensionUnknown DimensionComparison = "unknown"
	// DimensionNotApplicable indicates this dimension does not apply.
	DimensionNotApplicable DimensionComparison = "not_applicable"
)

type mediaKind string

const (
	mediaKindFullDisc    mediaKind = "full_disc"
	mediaKindRemux       mediaKind = "remux"
	mediaKindDiscEncode  mediaKind = "disc_encode"
	mediaKindWEBDL       mediaKind = "web_dl"
	mediaKindWEBRip      mediaKind = "web_rip"
	mediaKindHDTV        mediaKind = "hdtv"
	mediaKindSDTV        mediaKind = "sdtv"
	mediaKindDVDRip      mediaKind = "dvd_rip"
	mediaKindOtherEncode mediaKind = "other_encode"
	mediaKindUnknown     mediaKind = "unknown"
)

type mediaClass string

const (
	mediaClassFullDisc  mediaClass = "full_disc"
	mediaClassRemux     mediaClass = "remux"
	mediaClassEncode    mediaClass = "encode"
	mediaClassWEB       mediaClass = "web"
	mediaClassBroadcast mediaClass = "broadcast"
	mediaClassUnknown   mediaClass = "unknown"
)

type sourceFamily string

const (
	sourceFamilyDisc      sourceFamily = "disc"
	sourceFamilyWEB       sourceFamily = "web"
	sourceFamilyBroadcast sourceFamily = "broadcast"
	sourceFamilyOther     sourceFamily = "other"
	sourceFamilyUnknown   sourceFamily = "unknown"
)

type contentScopeKind string

const (
	contentScopeWork           contentScopeKind = "work"
	contentScopeDaily          contentScopeKind = "daily_date"
	contentScopeEpisode        contentScopeKind = "episode"
	contentScopeEpisodeRange   contentScopeKind = "episode_range"
	contentScopeSeasonPack     contentScopeKind = "season_pack"
	contentScopeSeasonPart     contentScopeKind = "season_part"
	contentScopeCompleteSeries contentScopeKind = "complete_series"
	contentScopeUnknownTV      contentScopeKind = "unknown_tv"
)

type contentOverlap string

const (
	contentDefinitelyDisjoint contentOverlap = "disjoint"
	contentOverlaps           contentOverlap = "overlaps"
	contentEqual              contentOverlap = "equal"
	contentUnknown            contentOverlap = "unknown"
)

type contentScope struct {
	SeasonKnown  bool
	Episodes     []int
	Kind         contentScopeKind
	Season       int
	EpisodeStart int
	EpisodeEnd   int
	Date         string
	Origin       FactOrigin
	Coverage     api.EpisodeCoverage
}

type normalizedFacts struct {
	Type          Fact
	Source        Fact
	Resolution    Fact
	Codec         Fact
	Container     Fact
	Provider      Fact
	Group         Fact
	ReleaseOrigin Fact
	Pack          Fact
	Edition       Fact
	Region        Fact
	ThreeD        Fact
	Repack        Fact
	Size          Fact
	Files         Fact
	MediaKind     mediaKind
	MediaClass    mediaClass
	SourceFamily  sourceFamily
	Content       contentScope
	HDR           api.HDRFacts
}

type parsedTitleFacts struct {
	Resolution string
	MediaKind  mediaKind
	Source     string
	Codec      string
	Container  string
	Provider   string
	Group      string
	Edition    string
	Metadata   string
	Region     string
	Repack     string
	ThreeD     Fact
	Content    contentScope
	HDR        api.HDRFacts
}

var (
	titleEpisodeRangePattern = regexp.MustCompile(
		`(?i)\bS(\d+)E(\d+)(?:v\d+)?(?:-(?:S(\d+))?E?(\d+)(?:v\d+)?)?((?:[ ._-]*(?:S\d+)?E\d+(?:v\d+)?|\s*[-+&]\s*(?:S\d+)?E?\d+(?:v\d+)?)*)\b`,
	)
	titleAdditionalEpisodePattern = regexp.MustCompile(`(?i)\bE\d{1,4}`)
	titleSeasonPackPattern        = regexp.MustCompile(`(?i)\bS(\d{1,3})(?:[.\-_ ]|$)`)
)

func normalizeTargetFacts(target api.TrackerDuplicateTarget) normalizedFacts {
	title := parseBestTitle(target.Names)
	facts := normalizedFacts{
		Type: mergeStructuredAndTitleFact(
			target.Type,
			"type",
			"",
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Source: mergeSourceFact(
			target.Source,
			title.Source,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Resolution: mergeResolutionFact(
			canonicalResolution(target.Resolution),
			title.Resolution,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Codec: mergeStructuredAndTitleFact(
			canonicalCodec(firstNonEmpty(target.VideoEncode, target.VideoCodec)),
			"videoCodec",
			title.Codec,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Container: mergeStructuredAndTitleFact(
			canonicalContainer(target.Container),
			"container",
			title.Container,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Provider: mergeStructuredAndTitleFact(
			canonicalProvider(target.Provider),
			"provider",
			title.Provider,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Group: mergeStructuredAndTitleFact(
			canonicalGroup(target.Group),
			"group",
			title.Group,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		ReleaseOrigin: completeFact(canonicalReleaseOrigin(target.ReleaseOrigin), FactOriginTargetMedia, "release_origin"),
		Pack:          boolFact(target.Pack),
		Edition: mergeStructuredAndTitleFact(
			canonicalEdition(target.Edition),
			"edition",
			title.Edition,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		Region: mergeStructuredAndTitleFact(
			canonicalRegion(target.Region),
			"region",
			title.Region,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		ThreeD: mergeThreeDTitleFact(
			completeFact(canonicalThreeD(target.ThreeD), FactOriginTargetMedia, "threeD"),
			title.ThreeD,
		),
		Repack: mergeStructuredAndTitleFact(
			target.Repack,
			"repack",
			title.Repack,
			FactOriginTargetMedia,
			FactOriginContentName,
		),
		HDR: cloneHDRFacts(target.HDR),
		Content: contentScopeFromValues(
			target.Season,
			target.Episode,
			target.Date,
			target.Pack,
			title.Content,
			FactOriginTargetMedia,
		),
	}
	if target.Pack && (target.Coverage.Status != "" || target.Coverage.Part != "" || target.Coverage.CompleteSeason) {
		if facts.Content.Kind == contentScopeDaily && len(target.Coverage.Episodes) == 0 && !target.Coverage.CompleteSeason {
			facts.Content.Coverage = target.Coverage
		} else {
			facts.Content = packCoverageScope(target.Season, target.Coverage, FactOriginTargetMedia)
		}
	}
	if target.TVScope != nil {
		coverage := facts.Content.Coverage
		facts.Content = numberedTVScope(target.TVScope, FactOriginTargetMedia)
		facts.Content.Coverage = coverage
	}
	if target.VideoEncode != "" && target.VideoCodec != "" && canonicalCodec(target.VideoEncode) != canonicalCodec(target.VideoCodec) {
		facts.Codec.Status = FactContradictory
		facts.Codec.Contradictions = append(facts.Codec.Contradictions, canonicalCodec(target.VideoCodec))
	}
	if target.SizeBytes > 0 {
		facts.Size = Fact{
			Value:        strconv.FormatInt(target.SizeBytes, 10),
			Status:       FactComplete,
			Origin:       FactOriginTargetMedia,
			SourceFields: []string{"sizeBytes"},
		}
	} else {
		facts.Size = missingFact()
	}
	if len(target.FileNames) > 0 {
		facts.Files = Fact{
			Value:        strconv.Itoa(len(target.FileNames)),
			Status:       FactComplete,
			Origin:       FactOriginTargetMedia,
			SourceFields: []string{"fileNames"},
		}
	} else {
		facts.Files = missingFact()
	}
	facts.MediaKind, facts.MediaClass, facts.SourceFamily = deriveMediaFacts(
		facts.Type.Value, facts.Source.Value, facts.Container.Value, target.VideoEncode, title.MediaKind,
	)
	facts.HDR = mergeHDRWithTitle(facts.HDR, title.HDR)
	return facts
}

func normalizeCandidateFacts(candidate TrackerCandidate) normalizedFacts {
	title := parseReleaseTitle(candidate.Name, FactOriginTrackerTitle)
	if candidate.DisplayNameOnly {
		// A display title's suffix is not release-group evidence.
		title.Group = ""
	}
	typeValue := candidate.Type
	typeSourceField := "type"
	if candidate.CanonicalType != "" {
		typeValue = candidate.CanonicalType
		typeSourceField = "canonicalType"
	}
	facts := normalizedFacts{
		Type: mergeStructuredAndTitleFact(
			typeValue,
			typeSourceField,
			"",
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Source: mergeSourceFact(
			candidate.Source,
			title.Source,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Resolution: candidateResolutionFact(candidate, title.Resolution),
		Codec: mergeStructuredAndTitleFact(
			canonicalCodec(candidate.Codec),
			"codec",
			title.Codec,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Container: mergeStructuredAndTitleFact(
			canonicalContainer(candidate.Container),
			"container",
			title.Container,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Provider: mergeStructuredAndTitleFact(
			canonicalProvider(candidate.Provider),
			"provider",
			title.Provider,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Group: mergeStructuredAndTitleFact(
			canonicalGroup(candidate.Group),
			"group",
			title.Group,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		ReleaseOrigin: completeFact(canonicalReleaseOrigin(candidate.ReleaseOrigin), FactOriginTrackerAPI, "release_origin"),
		Pack:          boolFact(candidate.Pack),
		Edition: mergeStructuredAndTitleFact(
			canonicalEdition(candidate.Edition),
			"edition",
			title.Edition,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		Region: mergeStructuredAndTitleFact(
			canonicalRegion(candidate.Region),
			"region",
			title.Region,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		ThreeD: candidateThreeDFact(candidate, title.ThreeD),
		Repack: mergeStructuredAndTitleFact(
			candidate.Repack,
			"repack",
			title.Repack,
			FactOriginTrackerAPI,
			FactOriginTrackerTitle,
		),
		HDR: cloneHDRFacts(candidate.HDR),
		Content: contentScopeFromValues(
			candidate.Season,
			candidate.Episode,
			candidate.Date,
			candidate.Pack,
			title.Content,
			FactOriginTrackerAPI,
		),
	}
	if candidate.Pack || candidate.TVScope != nil {
		status := api.MetadataEvidenceStatusPartial
		if candidate.FileCount == len(candidate.Files) {
			status = api.MetadataEvidenceStatusComplete
		}
		seasonKnown := candidate.Season > 0 || candidate.TVScope != nil && candidate.TVScope.Season != nil
		coverage := seasonep.Coverage(candidate.Season, seasonKnown, candidate.Name, candidate.Files, status)
		if coverage.Part != "" || len(coverage.Episodes) > 0 || coverage.CompleteSeason || coverage.Status == api.MetadataEvidenceStatusContradictory {
			switch {
			case facts.Content.Kind == contentScopeDaily && len(coverage.Episodes) == 0 && !coverage.CompleteSeason:
				facts.Content.Coverage = coverage
			case facts.Content.Kind == contentScopeSeasonPack && coverage.Part == "" && coverage.Status != api.MetadataEvidenceStatusContradictory:
				// Optional filenames do not revoke the tracker's season-pack assertion.
				facts.Content.Coverage = coverage
			case facts.Content.Kind == contentScopeSeasonPart && facts.Content.Coverage.Status == api.MetadataEvidenceStatusComplete && coverage.Status != api.MetadataEvidenceStatusContradictory:
				// Partial file enumeration cannot narrow an explicit source range.
			default:
				facts.Content = packCoverageScope(candidate.Season, coverage, FactOriginTrackerAPI)
			}
		}
	}
	// Coordinate enrichment remains useful for scope comparison, but a title
	// cannot prove complete collection membership for an automatic vacant slot.
	if candidate.TVScope != nil {
		coverage := facts.Content.Coverage
		facts.Content = numberedTVScope(candidate.TVScope, FactOriginTrackerAPI)
		if numberedScopeContradictsCoverage(facts.Content.Episodes, coverage) {
			coverage.Status = api.MetadataEvidenceStatusContradictory
		}
		facts.Content.Coverage = coverage
	} else if candidate.contentFromTitle {
		facts.Content.Origin = FactOriginTrackerTitle
	}
	if candidate.SizeKnown && candidate.SizeBytes > 0 {
		facts.Size = Fact{
			Value:        strconv.FormatInt(candidate.SizeBytes, 10),
			Status:       FactComplete,
			Origin:       FactOriginTrackerAPI,
			SourceFields: []string{"size"},
		}
	} else {
		facts.Size = missingFact()
	}
	switch {
	case len(candidate.Files) > 0 && (candidate.FileCount == 0 || candidate.FileCount == len(candidate.Files)):
		facts.Files = Fact{
			Value:        strconv.Itoa(len(candidate.Files)),
			Status:       FactComplete,
			Origin:       FactOriginTrackerAPI,
			SourceFields: []string{"files"},
		}
	case len(candidate.Files) > 0:
		facts.Files = Fact{
			Value:        strconv.Itoa(len(candidate.Files)),
			Status:       FactPartial,
			Origin:       FactOriginTrackerAPI,
			SourceFields: []string{"files"},
		}
	default:
		facts.Files = missingFact()
	}
	facts.MediaKind, facts.MediaClass, facts.SourceFamily = deriveMediaFacts(
		facts.Type.Value, facts.Source.Value, facts.Container.Value, "", title.MediaKind,
	)
	facts.HDR = mergeHDRWithTitle(facts.HDR, title.HDR)
	return facts
}

// editionFromNamingContract completes title-derived cuts or supplies the declared
// omitted cut. Recognition requires source, codec, media kind, and resolution
// after a date or series boundary. DVD before REMUX with complete normalized
// resolution evidence permits omitted codec and resolution tokens.
// Unbounded title-only cuts remain unavailable. Recognized complete cuts and
// contradictory facts are preserved; generic editions and framing markers remain
// partial. An empty default leaves all evidence unchanged.
func editionFromNamingContract(fact Fact, names []string, resolution Fact, defaultEdition string) Fact {
	if defaultEdition == "" || fact.Status == FactContradictory {
		return fact
	}
	if fact.Value != "" {
		for marker := range strings.SplitSeq(fact.Value, "+") {
			if marker == "open_matte" || marker == "oar" || marker == "imax" || marker == "mar" ||
				(marker != "extended" && marker != "theatrical" && canonicalTitleEdition(nil, nil, marker) == "") {
				fact.Status = FactPartial
				return fact
			}
		}
	}
	if fact.Status == FactComplete {
		return fact
	}
	title := parseBestTitle(names)
	titleDerived := fact.Origin == FactOriginTrackerTitle || fact.Origin == FactOriginContentName
	if title.Metadata == "" {
		if titleDerived {
			return missingFact()
		}
		return fact
	}
	metadata := strings.ToUpper(title.Metadata)
	fields := strings.FieldsFunc(metadata, func(r rune) bool {
		return r == '.' || r == ' ' || r == '_' || r == '-' || r == '[' || r == ']'
	})
	dvd, remux := slices.Index(fields, "DVD"), slices.Index(fields, "REMUX")
	dvdRemux := dvd >= 0 && remux > dvd && resolution.Status == FactComplete
	if !dvdRemux && !TrackerTitleHasSourceAndCodec(metadata) {
		return fact
	}
	kind := mediaKindFromText(metadata)
	if (kind == mediaKindUnknown && !hasBareWEBTitleMarker(metadata)) || (kind == mediaKindRemux && remux < 0) ||
		(candidateResolutionPattern.FindString(metadata) == "" && !dvdRemux) {
		return fact
	}
	if fact.Status == FactMissing {
		return completeFact(canonicalEdition(defaultEdition), FactOriginTrackerTitle, "title")
	}
	if titleDerived {
		fact.Status = FactComplete
	}
	return fact
}

func parseBestTitle(names []string) parsedTitleFacts {
	for _, name := range names {
		if parsed := parseReleaseTitle(name, FactOriginContentName); parsed.hasEvidence() ||
			parsed.Content.Kind != contentScopeWork || parsed.Repack != "" || parsed.ThreeD.Value != "" || parsed.ThreeD.Status == FactContradictory ||
			parsed.HDR.Status != api.HDREvidenceMissing {
			return parsed
		}
	}
	return parsedTitleFacts{MediaKind: mediaKindUnknown, Content: contentScope{Kind: contentScopeWork}}
}

// TrackerTitleMetadata returns tokens after the first date or series marker,
// excluding the release group. The boolean reports whether that boundary exists.
// Compound titles with an earlier year before a slash have no single boundary.
// Series text before the first resolution or source token is ambiguous and also
// has no boundary: cut and HDR words there may belong to an episode or extras title.
// Cut aliases are normalized; other captures and delimiters retain their original
// spelling so resolution, HDR10+, and HDR profile evidence are not synthesized or lost.
func TrackerTitleMetadata(release rls.Release) (string, bool) {
	var metadata strings.Builder
	name := release.String()
	groupSeparator := -1
	rawGroupSeparator := -1
	rawOffset := 0
	bounded := false
	yearPrefix := false
	seriesPrefix := false
	for _, tag := range release.Tags() {
		original := fmt.Sprintf("%o", tag)
		tagOffset := rawOffset
		rawOffset += len(original)
		if tag.Is(rls.TagTypeDate) || tag.Is(rls.TagTypeSeries) {
			bounded = true
			if tag.Is(rls.TagTypeSeries) {
				seriesPrefix = true
			}
			continue
		}
		if tag.Is(rls.TagTypeGroup) {
			break
		}
		if tag.Is(rls.TagTypeExt) {
			name = strings.TrimSuffix(name, original)
		} else if tag.Is(rls.TagTypeContainer) {
			name = strings.TrimSuffix(name, "."+original)
		}
		if !bounded {
			if tag.Is(rls.TagTypeText) && len(original) == 4 {
				if _, err := strconv.Atoi(original); err == nil {
					yearPrefix = true
				}
			}
			if yearPrefix && tag.Is(rls.TagTypeDelim) && strings.Contains(original, "/") {
				return "", false
			}
			continue
		}
		if seriesPrefix {
			if tag.Is(rls.TagTypeResolution) || tag.Is(rls.TagTypeSource) {
				seriesPrefix = false
			} else if !tag.Is(rls.TagTypeDelim) {
				return "", false
			}
		}
		if tag.Is(rls.TagTypeDelim) && tag.Delim() == "-" {
			groupSeparator = metadata.Len()
			rawGroupSeparator = tagOffset
		}
		if tag.Is(rls.TagTypeCut) {
			metadata.WriteString(tag.Normalize())
		} else {
			metadata.WriteString(original)
		}
	}
	text := metadata.String()
	// Known tag words can obscure a final group from the parser. Use the same
	// explicit suffix fallback as group normalization, only at a delimiter tag.
	if release.Group == "" && groupSeparator >= 0 && rawGroupSeparator == strings.LastIndex(name, "-") && groupFromTitle(name) != "" {
		text = text[:groupSeparator]
	}
	return text, bounded
}

// TrackerTitleHasSourceAndCodec reports whether bounded release metadata has
// a recognized source followed by a video codec. Source-like group suffixes
// after the codec cannot satisfy this naming prerequisite.
func TrackerTitleHasSourceAndCodec(metadata string) bool {
	sourceSeen := false
	for _, tag := range rls.ParseString(metadata).Tags() {
		if tag.Is(rls.TagTypeSource) {
			sourceSeen = true
		}
		if tag.Is(rls.TagTypeCodec) {
			return sourceSeen
		}
	}
	return false
}

func parseReleaseTitle(name string, origin FactOrigin) parsedTitleFacts {
	name = strings.TrimSpace(name)
	upper := strings.ToUpper(name)
	release := rls.ParseString(name)
	mediaKind := mediaKindFromText(upper)
	if mediaKind == mediaKindUnknown && hasBareWEBTitleMarker(upper) {
		mediaKind = mediaKindWEBDL
	}
	metadata, bounded := TrackerTitleMetadata(release)
	edition := canonicalTitleEdition(release.Cut, release.Edition, name)
	if bounded {
		edition = canonicalTitleEdition(nil, nil, metadata)
	}
	parsed := parsedTitleFacts{
		Resolution: canonicalResolution(candidateResolutionPattern.FindString(name)),
		MediaKind:  mediaKind,
		Source:     canonicalSource(release.Source),
		Codec:      canonicalCodec(firstNonEmpty(release.Codec...)),
		Container:  canonicalContainer(firstNonEmpty(release.Container, release.Ext)),
		Provider:   titleProvider(release),
		Group:      canonicalGroup(release.Group),
		Edition:    edition,
		Metadata:   metadata,
		Region:     canonicalRegion(release.Region),
		Content:    contentScopeFromTitle(name, origin),
		HDR:        hdrFactsFromCandidateTitle(name),
	}
	if parsed.Source == "" {
		parsed.Source = sourceFromTitle(upper)
	}
	if parsed.Codec == "" {
		parsed.Codec = codecFromTitle(upper)
	}
	if parsed.Container == "" {
		parsed.Container = containerFromTitle(upper)
	}
	if parsed.Group == "" {
		parsed.Group = groupFromTitle(name)
	}
	if parsed.Region == "" {
		parsed.Region = regionFromTitle(upper)
	}
	if tokenPresent(upper, "REPACK") || tokenPresent(upper, "PROPER") || tokenPresent(upper, "RERIP") ||
		tokenPresent(upper, "REISSUE") {
		for _, value := range []string{"REPACK", "PROPER", "RERIP", "REISSUE"} {
			if tokenPresent(upper, value) {
				parsed.Repack = strings.ToLower(value)
				break
			}
		}
	}
	if bounded {
		parsed.ThreeD = threeDFromTitle(metadata, origin)
	}
	return parsed
}

func contentScopeFromTitle(name string, origin FactOrigin) contentScope {
	upper := strings.ToUpper(name)
	// Underscores delimit release tokens but are word characters to the regexp.
	// Normalize only the episode view so complete range endpoints remain visible.
	episodeName := strings.ReplaceAll(name, "_", ".")
	episodeMatches := titleEpisodeRangePattern.FindAllStringSubmatch(episodeName, 2)
	var episodeMatch []string
	season, start := 0, 0
	ambiguousEpisodes := len(episodeMatches) > 1
	if len(episodeMatches) > 0 {
		episodeMatch = episodeMatches[0]
		// Consume the whole raw expression before applying supported coordinate
		// widths; unsupported members cannot prove a disjoint matching prefix.
		ambiguousEpisodes = ambiguousEpisodes || len(episodeMatch[1]) > 3 || len(episodeMatch[2]) > 4 ||
			len(episodeMatch[3]) > 3 || len(episodeMatch[4]) > 4
		season, _ = strconv.Atoi(episodeMatch[1])
		start, _ = strconv.Atoi(episodeMatch[2])
		ambiguousEpisodes = ambiguousEpisodes || episodeMatch[5] != ""
		// Bare episode tokens outside this expression also retain membership,
		// regardless of their delimiter or an endpoint's version suffix.
		matchStart := strings.Index(episodeName, episodeMatch[0])
		matchEnd := matchStart + len(episodeMatch[0])
		ambiguousEpisodes = ambiguousEpisodes || titleAdditionalEpisodePattern.MatchString(episodeName[:matchStart]) ||
			titleAdditionalEpisodePattern.MatchString(episodeName[matchEnd:])
		if episodeMatch[3] != "" {
			endSeason, _ := strconv.Atoi(episodeMatch[3])
			ambiguousEpisodes = ambiguousEpisodes || endSeason != season
		}
	}
	// Canonical S00 episodes use coordinates; their dates are annotations.
	// Other dated titles retain daily scope, including unresolved season packs.
	special := len(episodeMatch) > 0 && episodeMatch[1] == "00" && start > 0 && !ambiguousEpisodes
	if match := candidateDailyDatePattern.FindStringSubmatch(name); len(match) == 4 && !special {
		return contentScope{
			Kind:   contentScopeDaily,
			Date:   strings.Join(match[1:], "-"),
			Origin: origin,
		}
	}
	if strings.Contains(upper, "COMPLETE") && strings.Contains(upper, "SERIES") {
		return contentScope{Kind: contentScopeCompleteSeries, Origin: origin}
	}
	// One season and one contiguous range cannot represent mixed seasons or
	// additional members. Do not use a matching prefix to prove disjointness.
	if ambiguousEpisodes {
		return contentScope{Kind: contentScopeUnknownTV, Origin: origin}
	}
	if match := episodeMatch; len(match) > 0 {
		end := start
		kind := contentScopeEpisode
		if match[4] != "" {
			end, _ = strconv.Atoi(match[4])
			kind = contentScopeEpisodeRange
		}
		return contentScope{
			Kind:         kind,
			Season:       season,
			EpisodeStart: start,
			EpisodeEnd:   end,
			Origin:       origin,
		}
	}
	if match := titleSeasonPackPattern.FindStringSubmatch(name); len(match) == 2 {
		season, _ := strconv.Atoi(match[1])
		coverage := seasonep.Coverage(season, true, name, nil, api.MetadataEvidenceStatusUnavailable)
		if coverage.Part != "" {
			return packCoverageScope(season, coverage, origin)
		}
		return contentScope{
			Kind:   contentScopeSeasonPack,
			Season: season,
			Origin: origin,
		}
	}
	return contentScope{Kind: contentScopeWork, Origin: origin}
}

func (facts parsedTitleFacts) hasEvidence() bool {
	return facts.Resolution != "" || facts.MediaKind != mediaKindUnknown || facts.Source != "" || facts.Codec != "" ||
		facts.Container != "" || facts.Provider != "" || facts.Group != "" || facts.Edition != "" || facts.Region != ""
}

func hasBareWEBTitleMarker(value string) bool {
	tokens := strings.FieldsFunc(value, func(r rune) bool {
		return r == '.' || r == ' ' || r == '_' || r == '-' || r == '[' || r == ']'
	})
	resolutionSeen := false
	for index, token := range tokens {
		switch {
		case candidateResolutionPattern.MatchString(token):
			resolutionSeen = true
		case resolutionSeen && token == "WEB" && webCodecTokenFollows(tokens, index+1):
			return true
		}
	}
	return false
}

func webCodecTokenFollows(tokens []string, start int) bool {
	if start >= len(tokens) {
		return false
	}
	switch tokens[start] {
	case "H264", "H265", "X264", "X265", "AVC", "HEVC", "AV1":
		return true
	case "H":
		return start+1 < len(tokens) && (tokens[start+1] == "264" || tokens[start+1] == "265")
	default:
		return false
	}
}

func mediaKindFromText(value string) mediaKind {
	normalized := strings.NewReplacer(".", " ", "_", " ", "-", " ").Replace(strings.ToUpper(value))
	compact := compactAlphaNumeric(value)
	switch {
	case strings.Contains(normalized, "REMUX"):
		return mediaKindRemux
	case strings.Contains(normalized, "WEB DL"), strings.Contains(normalized, "WEBDL"):
		return mediaKindWEBDL
	case strings.Contains(normalized, "WEB RIP"), strings.Contains(normalized, "WEBRIP"):
		return mediaKindWEBRip
	case strings.Contains(normalized, "HDTV"):
		return mediaKindHDTV
	case strings.Contains(normalized, "SDTV"):
		return mediaKindSDTV
	case strings.Contains(normalized, "DVD RIP"), strings.Contains(normalized, "DVDRIP"):
		return mediaKindDVDRip
	case strings.Contains(compact, "bd25"), strings.Contains(compact, "bd50"), strings.Contains(compact, "bd66"),
		strings.Contains(compact, "bd100"), strings.Contains(normalized, "FULL DISC"), strings.Contains(normalized, "BLU RAY DISC"),
		strings.Contains(normalized, "UHD DISC"), strings.Contains(normalized, "BLURAY RAW"), strings.Contains(compact, "dvd5"),
		strings.Contains(compact, "dvd9"):
		return mediaKindFullDisc
	case strings.Contains(normalized, "BD RIP"), strings.Contains(normalized, "BDRIP"),
		(strings.Contains(normalized, "BLU RAY") || strings.Contains(normalized, "BLURAY")) &&
			(strings.Contains(compact, "x264") || strings.Contains(compact, "x265") || strings.Contains(compact, "xvid") ||
				strings.Contains(compact, "divx")):
		return mediaKindDiscEncode
	default:
		return mediaKindUnknown
	}
}

// deriveMediaFacts classifies media from structured type and container evidence before falling back to title and source evidence.
func deriveMediaFacts(
	typeValue string,
	sourceValue string,
	containerValue string,
	encodeValue string,
	titleKind mediaKind,
) (mediaKind, mediaClass, sourceFamily) {
	kind := mediaKindFromText(strings.Join([]string{typeValue, encodeValue}, " "))
	if strings.Contains(strings.ToUpper(typeValue), "DISC") {
		kind = mediaKindFullDisc
	}
	if kind == mediaKindUnknown {
		switch canonicalContainer(containerValue) {
		case "m2ts", "vob_ifo":
			kind = mediaKindFullDisc
		case "iso":
			if family := canonicalSource(sourceValue); family == "bluray" || family == "uhd_bluray" || family == "hd_dvd" || family == "dvd" {
				kind = mediaKindFullDisc
			}
		}
	}
	if kind == mediaKindUnknown {
		kind = titleKind
	}
	if kind == mediaKindUnknown {
		kind = mediaKindFromText(sourceValue)
	}
	if kind == mediaKindUnknown {
		switch {
		case strings.Contains(strings.ToUpper(typeValue), "DISC"):
			kind = mediaKindFullDisc
		case strings.Contains(strings.ToUpper(sourceValue), "BLURAY"), strings.Contains(strings.ToUpper(sourceValue), "BLU-RAY"),
			strings.Contains(strings.ToUpper(sourceValue), "UHD"), strings.Contains(strings.ToUpper(sourceValue), "DVD"):
			if strings.TrimSpace(encodeValue) != "" || strings.Contains(strings.ToUpper(typeValue), "ENCODE") {
				kind = mediaKindDiscEncode
			}
		}
	}
	if kind == mediaKindUnknown &&
		(strings.Contains(strings.ToUpper(typeValue), "ENCODE") || strings.TrimSpace(encodeValue) != "") {
		kind = mediaKindOtherEncode
	}
	switch kind {
	case mediaKindFullDisc:
		return kind, mediaClassFullDisc, sourceFamilyDisc
	case mediaKindRemux:
		return kind, mediaClassRemux, sourceFamilyDisc
	case mediaKindDiscEncode, mediaKindDVDRip, mediaKindOtherEncode:
		family := sourceFamilyOther
		if kind == mediaKindDiscEncode || kind == mediaKindDVDRip {
			family = sourceFamilyDisc
		}
		return kind, mediaClassEncode, family
	case mediaKindWEBDL:
		return kind, mediaClassWEB, sourceFamilyWEB
	case mediaKindWEBRip:
		return kind, mediaClassEncode, sourceFamilyWEB
	case mediaKindHDTV, mediaKindSDTV:
		return kind, mediaClassBroadcast, sourceFamilyBroadcast
	case mediaKindUnknown:
		return mediaKindUnknown, mediaClassUnknown, sourceFamilyUnknown
	}
	return mediaKindUnknown, mediaClassUnknown, sourceFamilyUnknown
}

func canonicalSource(value string) string {
	normalized := compactAlphaNumeric(value)
	switch {
	case strings.Contains(normalized, "uhdbluray"), strings.Contains(normalized, "uhdbd"):
		return "uhd_bluray"
	case strings.Contains(normalized, "bluray"), strings.Contains(normalized, "bdrip"):
		return "bluray"
	case strings.Contains(normalized, "hddvd"):
		return "hd_dvd"
	case strings.Contains(normalized, "web"):
		return "web"
	case strings.Contains(normalized, "hdtv"):
		return "hdtv"
	case strings.Contains(normalized, "sdtv"):
		return "sdtv"
	case strings.Contains(normalized, "dvd"):
		return "dvd"
	case normalized == "":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func canonicalResolution(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	switch normalized {
	case "uhd", "4k":
		return "2160p"
	case "fhd":
		return "1080p"
	case "hd":
		return "720p"
	case "sd":
		return "sd"
	default:
		return normalized
	}
}

func canonicalCodec(value string) string {
	normalized := compactAlphaNumeric(value)
	switch normalized {
	case "x264", "h264", "avc", "avc1", "hi10px264", "hi10ph264", "hi10pavc":
		return "h264"
	case "x265", "h265", "hevc", "hevc1":
		return "h265"
	case "xvid", "divx":
		return "xvid"
	case "av1", "vp9", "mpeg2", "mpeg4":
		return normalized
	case "":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func canonicalContainer(value string) string {
	normalized := compactAlphaNumeric(value)
	switch normalized {
	case "matroska", "mkv":
		return "mkv"
	case "mpeg4", "mp4":
		return "mp4"
	case "vobifo", "videots":
		return "vob_ifo"
	case "bluray", "bdmv", "m2ts":
		return "m2ts"
	case "transportstream", "ts":
		return "ts"
	case "iso", "avi":
		return normalized
	case "", "torrent":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

var providerServiceCodes = metautil.ServiceCodeMap()

// titleProvider accepts only recognized services from parsed collection tags.
// Other collections, including IMAX, remain available as presentation evidence.
func titleProvider(release rls.Release) string {
	for _, tag := range release.Tags() {
		if tag.Is(rls.TagTypeGroup) {
			break
		}
		if !tag.Is(rls.TagTypeCollection) {
			continue
		}
		// Preserve explicit service codes before the parser rewrites aliases.
		if service := providerService(fmt.Sprintf("%o", tag)); service != "" {
			return canonicalProvider(service)
		}
		info := tag.Info()
		if info == nil {
			continue
		}
		for alias, service := range providerServiceCodes {
			if info.Match(alias) || info.Match(service) {
				return canonicalProvider(tag.Normalize())
			}
		}
	}
	return ""
}

// providerService resolves known services without discarding meaningful punctuation.
// Canonical codes take precedence over case-insensitive aliases; unknown values are empty.
func providerService(value string) string {
	value = strings.TrimSpace(value)
	for _, service := range providerServiceCodes {
		if strings.EqualFold(value, service) {
			return service
		}
	}
	for alias, service := range providerServiceCodes {
		if strings.EqualFold(value, alias) {
			return service
		}
	}
	// These rls collection spellings are absent from the service dictionary.
	switch strings.ToLower(value) {
	case "bravo":
		return "BRAV"
	case "iplayer":
		return "iP"
	case "youtube":
		return "YT"
	case "criterion.collection":
		return "CRIT"
	default:
		return ""
	}
}

// canonicalProvider gives title and structured aliases one identity while preserving
// custom structured codes that are absent from the service dictionary.
func canonicalProvider(value string) string {
	if service := providerService(value); service != "" {
		value = service
	}
	normalized := compactAlphaNumeric(value)
	switch normalized {
	//nolint:misspell // ADN is the Animation Digital Network provider code.
	case "and", "adn":
		//nolint:misspell // ADN is the Animation Digital Network provider code.
		return "adn"
	case "hotstar", "hstr", "htsr":
		return "htsr"
	default:
		return normalized
	}
}

func canonicalGroup(value string) string {
	return strings.TrimLeft(strings.TrimSpace(value), "-")
}

func canonicalReleaseOrigin(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "scene":
		return "scene"
	case "p2p":
		return "p2p"
	case "mixed":
		return "mixed"
	case "none":
		return "none"
	default:
		return ""
	}
}

func canonicalEdition(value string) string {
	if canonical := canonicalTitleEdition(nil, []string{value}, value); canonical != "" {
		return canonical
	}
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

// canonicalTitleEdition returns a sorted signature of recognized cut and
// presentation markers, or an empty string when none are recognized.
func canonicalTitleEdition(cuts []string, editions []string, title string) string {
	joined := strings.Join(append(append([]string(nil), cuts...), editions...), " ") + " " + title
	normalized := strings.NewReplacer(".", " ", "_", " ", "-", " ", "'", "").Replace(strings.ToLower(joined))
	normalized = strings.Join(strings.Fields(normalized), " ")
	searchable := " " + normalized + " "
	values := make([]string, 0, 4)
	for _, marker := range []struct {
		phrase string
		value  string
	}{
		{phrase: "directors cut", value: "directors_cut"},
		{phrase: "director s cut", value: "directors_cut"},
		{phrase: "extended cut", value: "extended"},
		{phrase: "extended edition", value: "extended"},
		{phrase: "special edition", value: "special_edition"},
		{phrase: "super duper cut", value: "super_duper_cut"},
		{phrase: "theatrical cut", value: "theatrical"},
		{phrase: "theatrical edition", value: "theatrical"},
		{phrase: "final cut", value: "final_cut"},
		{phrase: "international cut", value: "international_cut"},
		{phrase: "alternate cut", value: "alternate_cut"},
		{phrase: "open matte", value: "open_matte"},
		{phrase: "oar", value: "oar"},
		{phrase: "imax", value: "imax"},
		{phrase: "mar", value: "mar"},
		{phrase: "uncut", value: "uncut"},
		{phrase: "unrated", value: "unrated"},
	} {
		if strings.Contains(searchable, " "+marker.phrase+" ") && !slices.Contains(values, marker.value) {
			values = append(values, marker.value)
		}
	}
	slices.Sort(values)
	return strings.Join(values, "+")
}

func canonicalRegion(value string) string {
	normalized := compactAlphaNumeric(value)
	switch {
	case strings.Contains(normalized, "pal"):
		return "pal"
	case strings.Contains(normalized, "ntsc"):
		return "ntsc"
	case normalized == "":
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}

func sourceFromTitle(upper string) string {
	for _, marker := range []struct {
		tokens []string
		value  string
	}{
		{tokens: []string{"UHD BLURAY", "UHD BLU-RAY", "UHD.BLU-RAY", "UHDBD"}, value: "uhd_bluray"},
		{tokens: []string{"BLURAY", "BLU-RAY", "BLU.RAY", "BDRIP"}, value: "bluray"},
		{tokens: []string{"HD-DVD", "HDDVD"}, value: "hd_dvd"},
		{tokens: []string{"WEB-DL", "WEBDL", "WEBRIP", "WEB-RIP", "WEB.RIP"}, value: "web"},
		{tokens: []string{"HDTV"}, value: "hdtv"},
		{tokens: []string{"SDTV"}, value: "sdtv"},
		{tokens: []string{"DVD", "DVDRIP"}, value: "dvd"},
	} {
		for _, token := range marker.tokens {
			if tokenPresent(upper, token) || strings.Contains(upper, token) {
				return marker.value
			}
		}
	}
	return ""
}

func codecFromTitle(upper string) string {
	for _, token := range []string{"X265", "H265", "H.265", "HEVC", "X264", "H264", "H.264", "AVC", "XVID", "AV1", "VP9", "MPEG2"} {
		if tokenPresent(upper, token) || strings.Contains(upper, token) {
			return canonicalCodec(token)
		}
	}
	return ""
}

func containerFromTitle(upper string) string {
	for _, token := range []string{"MKV", "MP4", "M2TS", "VOBIFO", "VOB_IFO", "VIDEO_TS", "ISO", "AVI"} {
		if tokenPresent(upper, token) || strings.HasSuffix(upper, "."+token) {
			return canonicalContainer(token)
		}
	}
	return ""
}

func groupFromTitle(name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(name), ".mkv")
	name = strings.TrimSuffix(name, ".mp4")
	separator := strings.LastIndex(name, "-")
	if separator < 0 || separator == len(name)-1 {
		return ""
	}
	group := name[separator+1:]
	if strings.ContainsAny(group, ". _[]()") {
		return ""
	}
	return canonicalGroup(group)
}

// titleProvesDifferentGroup accepts only a parser-recognized release group.
// It keeps candidates ending in the configured group because a generic parser
// may otherwise split a valid hyphenated group at its last separator.
func titleProvesDifferentGroup(name string, targetGroup string) bool {
	name = strings.TrimSpace(name)
	for _, extension := range []string{".mkv", ".mp4"} {
		if strings.HasSuffix(strings.ToLower(name), extension) {
			name = name[:len(name)-len(extension)]
			break
		}
	}
	targetSuffix := "-" + targetGroup
	if len(name) >= len(targetSuffix) && strings.EqualFold(name[len(name)-len(targetSuffix):], targetSuffix) {
		return false
	}
	candidateGroup := trackerspkg.NormalizeTrackerReleaseGroup(rls.ParseString(name).Group)
	return candidateGroup != "" && !strings.EqualFold(candidateGroup, targetGroup)
}

func regionFromTitle(upper string) string {
	for _, value := range []string{"PAL", "NTSC"} {
		if tokenPresent(upper, value) {
			return strings.ToLower(value)
		}
	}
	return ""
}

func compactAlphaNumeric(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, strings.TrimSpace(value))
}

func contentScopeFromValues(
	season int,
	episode int,
	date string,
	pack bool,
	fallback contentScope,
	origin FactOrigin,
) contentScope {
	if date = strings.TrimSpace(date); date != "" {
		return contentScope{
			Kind:   contentScopeDaily,
			Date:   date,
			Origin: origin,
		}
	}
	// Title-only adapters may enrich just the first episode. That coordinate
	// cannot resolve membership the title parser explicitly left unknown.
	if fallback.Kind == contentScopeUnknownTV {
		return fallback
	}
	switch {
	case pack && fallback.Season == season && fallback.Kind == contentScopeSeasonPart:
		return fallback
	case pack && fallback.Season == season && fallback.Kind == contentScopeEpisodeRange:
		episodes := make([]int, 0, max(0, fallback.EpisodeEnd-fallback.EpisodeStart+1))
		for episode := fallback.EpisodeStart; episode <= fallback.EpisodeEnd; episode++ {
			episodes = append(episodes, episode)
		}
		return packCoverageScope(season, api.EpisodeCoverage{Episodes: episodes, Status: api.MetadataEvidenceStatusComplete}, fallback.Origin)
	case pack && season > 0:
		return contentScope{
			Kind:   contentScopeSeasonPack,
			Season: season,
			Origin: origin,
		}
	case pack && (fallback.Kind == contentScopeSeasonPack || fallback.Kind == contentScopeCompleteSeries):
		return fallback
	case pack:
		return contentScope{Kind: contentScopeUnknownTV, Origin: origin}
	case episode > 0:
		// Adapters retain the first episode. A matching title range supplies
		// membership without overriding a conflicting season or first episode.
		if fallback.Kind == contentScopeEpisodeRange && season == fallback.Season &&
			episode == fallback.EpisodeStart && fallback.EpisodeEnd >= episode {
			return fallback
		}
		return contentScope{
			Kind:         contentScopeEpisode,
			Season:       season,
			EpisodeStart: episode,
			EpisodeEnd:   episode,
			Origin:       origin,
		}
	case season > 0:
		return contentScope{
			Kind:   contentScopeUnknownTV,
			Season: season,
			Origin: origin,
		}
	case fallback.Kind != "":
		return fallback
	default:
		return contentScope{Kind: contentScopeWork, Origin: origin}
	}
}

func compareContentScopes(target contentScope, candidate contentScope) contentOverlap {
	if target.Kind == contentScopeDaily || candidate.Kind == contentScopeDaily {
		if target.Kind != contentScopeDaily || candidate.Kind != contentScopeDaily || target.Date == "" || candidate.Date == "" {
			return contentUnknown
		}
		if strings.EqualFold(target.Date, candidate.Date) {
			return contentEqual
		}
		return contentDefinitelyDisjoint
	}
	if target.Kind == contentScopeWork && candidate.Kind == contentScopeWork {
		return contentEqual
	}
	if target.Kind == contentScopeCompleteSeries || candidate.Kind == contentScopeCompleteSeries {
		return contentOverlaps
	}
	if contentSeasonKnown(target) && contentSeasonKnown(candidate) && target.Season != candidate.Season {
		return contentDefinitelyDisjoint
	}
	if target.Kind == contentScopeSeasonPart || candidate.Kind == contentScopeSeasonPart {
		return comparePackCoverage(target, candidate)
	}
	if target.Kind == contentScopeSeasonPack || candidate.Kind == contentScopeSeasonPack {
		if target.Season > 0 && candidate.Season > 0 {
			return contentOverlaps
		}
		return contentUnknown
	}
	if target.EpisodeStart > 0 && candidate.EpisodeStart > 0 {
		return compareEpisodeMembership(target, candidate)
	}
	if target.Kind == contentScopeUnknownTV || candidate.Kind == contentScopeUnknownTV {
		return contentUnknown
	}
	return contentUnknown
}

func contentSeasonKnown(scope contentScope) bool {
	switch scope.Kind {
	case contentScopeEpisode, contentScopeEpisodeRange, contentScopeSeasonPack:
		return true
	case contentScopeSeasonPart, contentScopeUnknownTV:
		return scope.SeasonKnown || scope.Season > 0 || scope.Coverage.SeasonKnown
	case contentScopeWork, contentScopeDaily, contentScopeCompleteSeries:
		return false
	}
	return false
}

func mergeSourceFact(structured, title string, structuredOrigin, titleOrigin FactOrigin) Fact {
	structured = canonicalSource(structured)
	// Blu-ray identifies the source family; a UHD qualifier in either form
	// does not contradict the family's name in the other. Keep the structured
	// value so a title does not upgrade authoritative source evidence.
	if compatibleBluRaySources(structured, title) {
		title = structured
	}
	return mergeStructuredAndTitleFact(structured, "source", title, structuredOrigin, titleOrigin)
}

func compatibleBluRaySources(left, right string) bool {
	return left == "bluray" && right == "uhd_bluray" || left == "uhd_bluray" && right == "bluray"
}

func mergeStructuredAndTitleFact(
	structured string,
	sourceField string,
	title string,
	structuredOrigin FactOrigin,
	titleOrigin FactOrigin,
) Fact {
	structured = strings.TrimSpace(structured)
	title = strings.TrimSpace(title)
	switch {
	case structured == "" && title == "":
		return missingFact()
	case structured == "":
		return Fact{
			Value:        title,
			Status:       FactPartial,
			Origin:       titleOrigin,
			SourceFields: []string{"title"},
		}
	case title == "", strings.EqualFold(structured, title):
		return Fact{
			Value:        structured,
			Status:       FactComplete,
			Origin:       structuredOrigin,
			SourceFields: []string{sourceField},
		}
	default:
		return Fact{
			Value:          structured,
			Status:         FactContradictory,
			Origin:         structuredOrigin,
			SourceFields:   []string{sourceField, "title"},
			Contradictions: []string{title},
		}
	}
}

type resolutionComparison uint8

const (
	resolutionExact resolutionComparison = iota
	resolutionOverlapping
	resolutionDisjoint
)

func candidateResolutionFact(candidate TrackerCandidate, title string) Fact {
	if len(candidate.ResolutionConflicts) > 0 {
		return Fact{
			Status:         FactContradictory,
			Origin:         FactOriginTrackerAPI,
			SourceFields:   []string{"resolution"},
			Contradictions: slices.Clone(candidate.ResolutionConflicts),
		}
	}
	return mergeResolutionFact(canonicalResolution(candidate.Resolution), title, FactOriginTrackerAPI, FactOriginTrackerTitle)
}

func mergeResolutionFact(structured string, title string, structuredOrigin FactOrigin, titleOrigin FactOrigin) Fact {
	structured = strings.TrimSpace(structured)
	title = strings.TrimSpace(title)
	if structured == "" || title == "" {
		return mergeStructuredAndTitleFact(structured, "resolution", title, structuredOrigin, titleOrigin)
	}
	if compareResolutionValues(structured, title) != resolutionOverlapping {
		return mergeStructuredAndTitleFact(structured, "resolution", title, structuredOrigin, titleOrigin)
	}
	return Fact{
		Value:        title,
		Status:       FactPartial,
		Origin:       titleOrigin,
		SourceFields: []string{"resolution", "title"},
	}
}

func compareResolutionValues(left string, right string) resolutionComparison {
	left = canonicalResolution(left)
	right = canonicalResolution(right)
	if strings.EqualFold(left, right) {
		return resolutionExact
	}
	if left == "sd" && isConcreteSDResolution(right) || right == "sd" && isConcreteSDResolution(left) {
		return resolutionOverlapping
	}
	return resolutionDisjoint
}

func isConcreteSDResolution(value string) bool {
	switch canonicalResolution(value) {
	case "480i", "480p", "576i", "576p":
		return true
	default:
		return false
	}
}

func completeFact(value string, origin FactOrigin, sourceField string) Fact {
	value = strings.TrimSpace(value)
	if value == "" {
		return missingFact()
	}
	return Fact{
		Value:        value,
		Status:       FactComplete,
		Origin:       origin,
		SourceFields: []string{sourceField},
	}
}

func missingFact() Fact {
	return Fact{Status: FactMissing, Origin: FactOriginUnknown}
}

func compareFacts(target Fact, candidate Fact) DimensionComparison {
	if target.Status == FactMissing && candidate.Status == FactMissing {
		return DimensionNotApplicable
	}
	if target.Status == FactMissing || candidate.Status == FactMissing ||
		target.Status == FactContradictory || candidate.Status == FactContradictory {
		return DimensionUnknown
	}
	if strings.EqualFold(strings.TrimSpace(target.Value), strings.TrimSpace(candidate.Value)) {
		return DimensionEqual
	}
	return DimensionDifferent
}

func compareDimensionFacts(dimension trackerspkg.DupeDimension, target Fact, candidate Fact) DimensionComparison {
	// Title-only presentation markers cannot establish distinct release slots.
	if dimension == trackerspkg.DupeDimensionThreeD && (target.Status == FactPartial || candidate.Status == FactPartial) {
		return DimensionUnknown
	}
	if dimension != trackerspkg.DupeDimensionResolution {
		comparison := compareFacts(target, candidate)
		if dimension == trackerspkg.DupeDimensionSource && comparison == DimensionDifferent &&
			compatibleBluRaySources(target.Value, candidate.Value) {
			return DimensionEqual
		}
		return comparison
	}
	if target.Status == FactMissing && candidate.Status == FactMissing {
		return DimensionNotApplicable
	}
	if target.Status == FactMissing || candidate.Status == FactMissing ||
		target.Status == FactContradictory || candidate.Status == FactContradictory {
		return DimensionUnknown
	}
	switch compareResolutionValues(target.Value, candidate.Value) {
	case resolutionExact:
		return DimensionEqual
	case resolutionOverlapping:
		return DimensionUnknown
	case resolutionDisjoint:
		return DimensionDifferent
	}
	return DimensionUnknown
}

func mergeHDRWithTitle(structured api.HDRFacts, title api.HDRFacts) api.HDRFacts {
	if structured.Status == "" {
		structured.Status = api.HDREvidenceMissing
		structured.Origin = api.HDREvidenceUnknown
	}
	if title.Status == api.HDREvidenceMissing {
		return structured
	}
	if structured.Status == api.HDREvidenceMissing {
		return title
	}
	if !sameCandidateHDR(hdrCompatibility(structured), hdrCompatibility(title)) && len(title.Formats) > 0 {
		structured.Status = api.HDREvidenceContradictory
		structured.Contradictions = append(structured.Contradictions, "explicit title HDR differs from structured HDR")
		if !containsFold(structured.SourceFields, "title") {
			structured.SourceFields = append(structured.SourceFields, "title")
		}
	}
	return structured
}

func dimensionFact(facts normalizedFacts, dimension trackerspkg.DupeDimension) Fact {
	switch dimension {
	case trackerspkg.DupeDimensionType:
		return facts.Type
	case trackerspkg.DupeDimensionSource:
		return facts.Source
	case trackerspkg.DupeDimensionMediaKind:
		return derivedMediaFact(facts, dimension, string(facts.MediaKind))
	case trackerspkg.DupeDimensionMediaClass:
		return derivedMediaFact(facts, dimension, string(facts.MediaClass))
	case trackerspkg.DupeDimensionSourceFamily:
		return derivedMediaFact(facts, dimension, string(facts.SourceFamily))
	case trackerspkg.DupeDimensionResolution:
		return facts.Resolution
	case trackerspkg.DupeDimensionCodec:
		return facts.Codec
	case trackerspkg.DupeDimensionContainer:
		return facts.Container
	case trackerspkg.DupeDimensionEdition:
		return facts.Edition
	case trackerspkg.DupeDimensionRegion:
		return facts.Region
	case trackerspkg.DupeDimensionThreeD:
		return facts.ThreeD
	case trackerspkg.DupeDimensionProvider:
		return facts.Provider
	case trackerspkg.DupeDimensionGroup:
		return facts.Group
	case trackerspkg.DupeDimensionReleaseOrigin:
		return facts.ReleaseOrigin
	case trackerspkg.DupeDimensionRepack:
		return facts.Repack
	case trackerspkg.DupeDimensionSize:
		return facts.Size
	case trackerspkg.DupeDimensionPack:
		return facts.Pack
	case trackerspkg.DupeDimensionSeason:
		return contentSeasonFact(facts.Content)
	case trackerspkg.DupeDimensionEpisode:
		return contentEpisodeFact(facts.Content)
	case trackerspkg.DupeDimensionDate:
		return completeFact(facts.Content.Date, facts.Content.Origin, "date")
	case trackerspkg.DupeDimensionHDR:
		return missingFact()
	}
	return missingFact()
}

func canonicalFact(value string) Fact {
	if value == "" || value == string(mediaKindUnknown) || value == string(mediaClassUnknown) || value == string(sourceFamilyUnknown) {
		return missingFact()
	}
	return Fact{
		Value:  value,
		Status: FactComplete,
		Origin: FactOriginTrackerPolicy,
	}
}

// derivedMediaFact retains partial provenance when classification depends on a
// title. Only independently sufficient structured facts establish completeness.
func derivedMediaFact(facts normalizedFacts, dimension trackerspkg.DupeDimension, value string) Fact {
	result := canonicalFact(value)
	if result.Status == FactMissing {
		return result
	}
	for _, fact := range []Fact{facts.Type, facts.Source, facts.Container} {
		if fact.Status == FactContradictory {
			result.Status = FactContradictory
			return result
		}
	}
	structured := func(fact Fact) string {
		if fact.Status == FactComplete {
			return fact.Value
		}
		return ""
	}
	kind, class, family := deriveMediaFacts(structured(facts.Type), structured(facts.Source), structured(facts.Container), "", mediaKindUnknown)
	var authoritative string
	if dimension == trackerspkg.DupeDimensionMediaKind {
		authoritative = string(kind)
	}
	if dimension == trackerspkg.DupeDimensionMediaClass {
		authoritative = string(class)
	}
	if dimension == trackerspkg.DupeDimensionSourceFamily {
		authoritative = string(family)
	}
	if authoritative != value {
		result.Status = FactPartial
		result.Origin = FactOriginTrackerTitle
	}
	return result
}

func packCoverageScope(season int, coverage api.EpisodeCoverage, origin FactOrigin) contentScope {
	kind := contentScopeSeasonPart
	if coverage.CompleteSeason && coverage.Status != api.MetadataEvidenceStatusContradictory && (season > 0 || coverage.SeasonKnown) {
		kind = contentScopeSeasonPack
	}
	return contentScope{
		Kind:     kind,
		Season:   season,
		Origin:   origin,
		Coverage: coverage,
	}
}

func scopeMembers(scope contentScope) ([]int, bool) {
	if scope.Kind == contentScopeSeasonPart {
		return scope.Coverage.Episodes, scope.Coverage.Status == api.MetadataEvidenceStatusComplete
	}
	if scope.Kind == contentScopeEpisode || scope.Kind == contentScopeEpisodeRange {
		if len(scope.Episodes) > 0 {
			return scope.Episodes, true
		}
		if scope.EpisodeStart <= 0 || scope.EpisodeEnd < scope.EpisodeStart {
			return nil, false
		}
		members := make([]int, 0, scope.EpisodeEnd-scope.EpisodeStart+1)
		for episode := scope.EpisodeStart; episode <= scope.EpisodeEnd; episode++ {
			members = append(members, episode)
		}
		return members, true
	}
	return nil, false
}

func comparePackCoverage(target, candidate contentScope) contentOverlap {
	if !contentSeasonKnown(target) || !contentSeasonKnown(candidate) || target.Season != candidate.Season {
		return contentUnknown
	}
	if target.Coverage.Status == api.MetadataEvidenceStatusContradictory || candidate.Coverage.Status == api.MetadataEvidenceStatusContradictory {
		return contentUnknown
	}
	if target.Kind == contentScopeSeasonPack || candidate.Kind == contentScopeSeasonPack {
		return contentOverlaps
	}
	left, leftComplete := scopeMembers(target)
	right, rightComplete := scopeMembers(candidate)
	for _, episode := range left {
		if slices.Contains(right, episode) {
			if leftComplete && rightComplete && slices.Equal(left, right) {
				return contentEqual
			}
			return contentOverlaps
		}
	}
	if leftComplete && rightComplete && len(left) > 0 && len(right) > 0 {
		return contentDefinitelyDisjoint
	}
	return contentUnknown
}
