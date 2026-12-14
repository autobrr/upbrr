// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package otw

import (
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

func releaseNamePolicy() trackers.ReleaseNamePolicyBinding {
	return trackers.NewReleaseNamePolicy("unit3d/otw/v20", func(input trackers.ReleaseNameInput) (trackers.ResolvedReleaseNames, error) {
		if input.RequestedName != nil {
			return trackers.ResolvedReleaseNames{Upload: *input.RequestedName}, nil
		}
		return trackers.ResolvedReleaseNames{Upload: buildName(input.Subject, input.TrackerConfig)}, nil
	})
}

func buildName(meta api.UploadSubject, _ config.TrackerConfig) string {
	title, year := currentOTWTMDBTitleYear(meta)
	if meta.EffectiveMetadata.TitleProvenance.IsManual() {
		title = meta.EffectiveMetadata.Title
	} else if title == "" {
		title = strings.TrimSpace(meta.Release.Title)
	}
	if meta.EffectiveMetadata.YearProvenance.IsManual() {
		year = meta.EffectiveMetadata.Year
	} else if year <= 0 {
		year = meta.Release.Year
	}
	parts := []string{title}
	if year > 0 {
		parts = append(parts, strconv.Itoa(year))
	}
	parts = append(parts, otwSeasonEpisode(meta), meta.EpisodeCoverage.Part, otwEpisodeTitle(meta, title))
	parts = append(parts, otwNameModifiers(meta)...)
	parts = append(parts, meta.Repack, meta.Release.Resolution)
	if isOTWCompleteDisc(meta) {
		parts = append(parts, meta.Distributor, meta.Region)
	}
	parts = append(parts,
		meta.Service,
		meta.ThreeDName(),
		otwSource(meta),
		otwType(meta),
	)
	if isOTWCompleteDisc(meta) || strings.EqualFold(strings.TrimSpace(meta.Type), "REMUX") {
		parts = append(parts, meta.HDR, otwVideoCodec(meta), otwAudio(meta))
	} else {
		parts = append(parts, otwAudio(meta), meta.HDR, otwVideoCodec(meta))
	}
	name := strings.Join(nonEmptyOTWElements(parts), " ")
	if tag := strings.TrimSpace(strings.TrimPrefix(meta.Tag, "-")); tag != "" {
		name = strings.TrimRight(name, " -") + "-" + tag
	}
	return strings.Join(strings.Fields(name), " ")
}

// otwNameModifiers follows AITHER's component order without resurrecting omitted
// aggregate-set details or manual omissions. Generic editions remain manual-only.
func otwNameModifiers(meta api.UploadSubject) []string {
	var values []string
	for _, role := range []api.ReleaseNameRole{
		api.NameRoleEditionSet, api.NameRoleCut, api.NameRoleEdition,
		api.NameRoleEditionDisplay, api.NameRolePresentation, api.NameRoleHybrid,
	} {
		component, ok := meta.GeneratedName.Component(role)
		if !ok || !component.Present {
			continue
		}
		if (role == api.NameRoleEdition || role == api.NameRoleEditionDisplay) && !component.Manual {
			continue
		}
		values = append(values, component.Value)
	}
	return values
}

func currentOTWTMDBTitleYear(meta api.UploadSubject) (string, int) {
	metadata := meta.ProviderMetadata.TMDB
	if metadata == nil || meta.Identity.TMDBID <= 0 || metadata.TMDBID != meta.Identity.TMDBID ||
		!otwProviderMetadataCurrent(meta) {
		return "", 0
	}
	return strings.TrimSpace(metadata.Title), metadata.Year
}

func otwProviderMetadataCurrent(meta api.UploadSubject) bool {
	return otwSourceMatches(meta.Identity.SourcePath, meta.SourcePath) &&
		otwSourceMatches(meta.ProviderMetadata.SourcePath, meta.SourcePath) &&
		otwGenerationMatches(meta.ProviderMetadata.Generation, meta.Identity.Generation)
}

func otwSourceMatches(scopedPath, currentPath string) bool {
	scopedPath = strings.TrimSpace(scopedPath)
	return scopedPath == "" || strings.EqualFold(scopedPath, strings.TrimSpace(currentPath))
}

func otwGenerationMatches(scoped, current api.PreparedGeneration) bool {
	if scoped == 0 && current == 0 {
		return true
	}
	return scoped > 0 && scoped == current
}

func otwSeasonEpisode(meta api.UploadSubject) string {
	if value := strings.TrimSpace(meta.DailyEpisodeDate); value != "" {
		return value
	}
	if value := strings.TrimSpace(meta.SeasonStr + meta.EpisodeStr); value != "" {
		return value
	}
	switch {
	case meta.SeasonInt > 0 && meta.EpisodeInt > 0:
		return "S" + otwTwoDigits(meta.SeasonInt) + "E" + otwTwoDigits(meta.EpisodeInt)
	case meta.SeasonInt > 0:
		return "S" + otwTwoDigits(meta.SeasonInt)
	default:
		return ""
	}
}

func otwEpisodeTitle(meta api.UploadSubject, title string) string {
	if meta.TVPack || strings.TrimSpace(meta.DailyEpisodeDate) != "" || meta.EpisodeInt <= 0 && strings.TrimSpace(meta.EpisodeStr) == "" {
		return ""
	}
	episode := strings.TrimSpace(meta.EpisodeTitle)
	component, _ := meta.GeneratedName.Component(api.NameRoleEpisodeTitle)
	if !component.Manual && meta.ReleaseNameOverrides.EpisodeTitle == nil && metautil.EpisodeTitleRepeatsName(episode, title, "") {
		return ""
	}
	return episode
}

func otwTwoDigits(value int) string {
	if value >= 0 && value < 10 {
		return "0" + strconv.Itoa(value)
	}
	return strconv.Itoa(value)
}

func isOTWCompleteDisc(meta api.UploadSubject) bool {
	return strings.EqualFold(strings.TrimSpace(meta.Type), "DISC") ||
		unit3d.IsDiscType(meta.DiscType) ||
		unit3d.IsDiscType(meta.Disc.Type)
}

func otwSource(meta api.UploadSubject) string {
	if strings.EqualFold(strings.TrimSpace(meta.Type), "DVDRIP") {
		return ""
	}
	source := strings.TrimSpace(meta.Source)
	if source == "" {
		source = strings.TrimSpace(meta.Release.Source)
	}
	if (strings.EqualFold(meta.Type, "WEBDL") || strings.EqualFold(meta.Type, "WEBRIP")) &&
		strings.EqualFold(source, "WEB") {
		return ""
	}
	return meta.ThreeDSourceName(source)
}

func otwType(meta api.UploadSubject) string {
	var typeValue string
	switch strings.ToUpper(strings.TrimSpace(meta.Type)) {
	case "", "DISC", "ENCODE", "HDTV":
		typeValue = ""
	case "WEBDL":
		typeValue = "WEB-DL"
	case "WEBRIP":
		typeValue = "WEBRip"
	case "DVDRIP":
		typeValue = "DVDRip"
	case "REMUX":
		typeValue = "REMUX"
	default:
		typeValue = strings.TrimSpace(meta.Type)
	}
	if strings.EqualFold(typeValue, otwSource(meta)) {
		return ""
	}
	return typeValue
}

func otwVideoCodec(meta api.UploadSubject) string {
	for _, value := range []string{meta.VideoEncode, meta.VideoCodec} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func otwLanguageFullDisc(meta api.UploadSubject) bool {
	return trackers.IsFullDiscUpload(meta.DiscType, meta.Type) || trackers.IsFullDiscUpload(meta.Disc.Type, meta.Type)
}

func otwAudio(meta api.UploadSubject) string {
	audio := strings.Join(strings.Fields(meta.Audio), " ")
	if !otwLanguageFullDisc(meta) {
		for {
			before := audio
			for _, label := range []string{"Dual-Audio", "Dubbed", "MULTI", "Dual Audio"} {
				audio = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(audio, label+" "), " "+label))
				if audio == label {
					audio = ""
				}
			}
			if audio == before {
				break
			}
		}
		marker := ""
		facts := meta.LanguageFacts
		programmeStatus := trackers.ProgrammeLanguageStatus(api.NewTrackerValidationSubject(meta, "OTW"))
		switch {
		case programmeStatus == api.MetadataEvidenceStatusContradictory:
		case trackers.KnownProgrammeLanguageCount(facts) >= 3:
			marker = "MULTI"
		case programmeStatus == api.MetadataEvidenceStatusComplete && facts.HasEnglishDub() && facts.HasOriginalAudio():
			marker = "Dual Audio"
		case programmeStatus == api.MetadataEvidenceStatusComplete && facts.HasEnglishDub() && trackers.KnownProgrammeLanguageCount(facts) == 1:
			marker = "Dubbed"
		}
		if value := meta.ReleaseNameOverrides.NoDual; value != nil && *value && slices.Contains([]string{"Dual Audio", "MULTI"}, marker) {
			marker = ""
		}
		if value := meta.ReleaseNameOverrides.NoDub; value != nil && *value && marker == "Dubbed" {
			marker = ""
		}
		if value := meta.ReleaseNameOverrides.DualAudio; value != nil && *value {
			marker = "Dual Audio"
		}
		audio = strings.TrimSpace(marker + " " + audio)
	} else {
		audio = metautil.FullDiscNameAudio(audio, meta.ReleaseNameOverrides.DualAudio, meta.GeneratedName)
	}
	channels := strings.Join(strings.Fields(meta.Channels), " ")
	if audio == "" {
		return channels
	}
	if channels == "" || strings.Contains(strings.ToUpper(audio), strings.ToUpper(channels)) {
		return audio
	}
	return audio + " " + channels
}

func nonEmptyOTWElements(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.Join(strings.Fields(value), " "); value != "" {
			result = append(result, value)
		}
	}
	return result
}
