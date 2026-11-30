// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"fmt"
	"slices"
	"strings"
	"time"

	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"

	internalerrors "github.com/autobrr/upbrr/internal/errors"
	"github.com/autobrr/upbrr/internal/metadata/seasonep"
	"github.com/autobrr/upbrr/pkg/api"
)

func hasReleaseNameOverrides(overrides api.ReleaseNameOverrides) bool {
	return overrides.Category != nil ||
		overrides.Type != nil ||
		overrides.Source != nil ||
		overrides.Resolution != nil ||
		overrides.Tag != nil ||
		overrides.Service != nil ||
		overrides.Edition != nil ||
		overrides.Repack != nil ||
		overrides.ThreeD != nil ||
		overrides.Presentation != nil ||
		overrides.ReleaseFeatures != nil ||
		overrides.Season != nil ||
		overrides.Episode != nil ||
		overrides.EpisodeTitle != nil ||
		overrides.ManualYear != nil ||
		overrides.ManualDate != nil ||
		overrides.UseSeasonEpisode != nil ||
		overrides.NoSeason != nil ||
		overrides.NoYear != nil ||
		overrides.NoAKA != nil ||
		overrides.NoTag != nil ||
		overrides.NoEpisodeTitle != nil ||
		overrides.NoDistributor != nil ||
		overrides.NoEdition != nil ||
		overrides.NoDub != nil ||
		overrides.NoDual != nil ||
		overrides.DualAudio != nil ||
		overrides.Region != nil
}

// validateReleaseNameFactInstructions rejects malformed release-version, season, episode, and
// daily-date instruction values with a typed invalid-input error before any
// instruction becomes an effective metadata fact.
func validateReleaseNameFactInstructions(overrides api.ReleaseNameOverrides) error {
	if overrides.Repack != nil && !api.IsSupportedReleaseVersion(*overrides.Repack) {
		return fmt.Errorf("metadata: unsupported release version %q: %w", *overrides.Repack, internalerrors.ErrInvalidInput)
	}
	if overrides.Presentation != nil {
		if _, ok := api.NormalizeReleasePresentation(*overrides.Presentation); !ok {
			return fmt.Errorf("metadata: unsupported presentation %q: %w", *overrides.Presentation, internalerrors.ErrInvalidInput)
		}
	}
	if overrides.ReleaseFeatures != nil {
		for _, feature := range *overrides.ReleaseFeatures {
			if api.ReleaseFeatureLabel(feature) == "" {
				return fmt.Errorf("metadata: unsupported release feature %q: %w", feature, internalerrors.ErrInvalidInput)
			}
		}
	}
	if overrides.Season != nil {
		if _, err := seasonep.ParseSeasonInstruction(*overrides.Season); err != nil {
			return fmt.Errorf("metadata: %w", err)
		}
	}
	if overrides.Episode != nil {
		if _, err := seasonep.ParseEpisodeInstruction(*overrides.Episode); err != nil {
			return fmt.Errorf("metadata: %w", err)
		}
	}
	if overrides.ManualDate != nil {
		if date := strings.TrimSpace(*overrides.ManualDate); date != "" {
			if _, err := time.Parse("2006-01-02", date); err != nil {
				return fmt.Errorf("metadata: daily date instruction %q: expected YYYY-MM-DD: %w", date, internalerrors.ErrInvalidInput)
			}
		}
	}
	return nil
}

// manualSeasonEpisodeInstructionValues preserves explicit season zero separately
// from missing, cleared, or invalid instructions. Episodes remain positive-only.
func manualSeasonEpisodeInstructionValues(overrides api.ReleaseNameOverrides) (int, int, bool) {
	season, episode := 0, 0
	seasonSet := false
	if overrides.Season != nil && strings.TrimSpace(*overrides.Season) != "" {
		if value, err := seasonep.ParseSeasonInstruction(*overrides.Season); err == nil {
			season = value
			seasonSet = true
		}
	}
	if overrides.Episode != nil {
		if value, err := seasonep.ParseEpisodeInstruction(*overrides.Episode); err == nil {
			episode = value
		}
	}
	return season, episode, seasonSet
}

// tvDiscSeasonPack scopes a disc to a positive season with no effective episode.
func tvDiscSeasonPack(season, episode int) bool {
	return season > 0 && episode == 0
}

// applyReleaseNameValueOverrides folds fact-producing release-name
// instructions into canonical prepared state exactly once, after provider,
// media, and scene evidence resolution and before the final release-name
// rebuild, so the rebuilt name and every downstream fact projection consume
// the same effective values. Naming-only controls (NoSeason, NoYear, NoAKA,
// and the daily-date/season naming mode) stay in applyReleaseNameOverrides;
// category stays on the typed instruction path into canonical identity.
func applyReleaseNameValueOverrides(meta *preparationstate.State) {
	if meta == nil {
		return
	}
	overrides := meta.ReleaseNameOverrides

	if overrides.Type != nil {
		value := strings.TrimSpace(*overrides.Type)
		meta.Type = value
		meta.Release.Type = value
	}
	if overrides.Source != nil {
		value := strings.TrimSpace(*overrides.Source)
		meta.Source = value
		meta.Release.Source = value
	}
	if overrides.Resolution != nil {
		meta.Release.Resolution = strings.TrimSpace(*overrides.Resolution)
	}
	if overrides.Service != nil {
		value := strings.TrimSpace(*overrides.Service)
		service, longName := resolveServiceValue(value)
		if service == "" {
			service = value
		}
		meta.Service = service
		meta.ServiceLongName = longName
	}
	if overrides.Region != nil {
		value := strings.TrimSpace(*overrides.Region)
		meta.Region = value
		meta.Release.Region = value
	}
	if overrides.EpisodeTitle != nil {
		meta.EpisodeTitle = strings.TrimSpace(*overrides.EpisodeTitle)
	}
	if overrides.NoEpisodeTitle != nil && *overrides.NoEpisodeTitle {
		meta.EpisodeTitle = ""
	}
	if overrides.NoDistributor != nil && *overrides.NoDistributor {
		meta.Distributor = ""
	}
	if overrides.ManualYear != nil && (resolveCategoryPreference(*meta) != "TV" || !matchingTVDBMetadataForNaming(*meta)) {
		meta.Release.Year = *overrides.ManualYear
	}
	if overrides.ManualDate != nil {
		if date := strings.TrimSpace(*overrides.ManualDate); date != "" {
			meta.DailyEpisodeDate = date
		}
	}

	if overrides.Edition != nil {
		applyManualEdition(meta, *overrides.Edition)
	}
	if overrides.NoEdition != nil && *overrides.NoEdition {
		meta.ReleaseFeatures = slices.DeleteFunc(slices.Clone(meta.ReleaseFeatures), func(feature api.ReleaseFeature) bool {
			return !api.IsThreeDSubtype(feature)
		})
		meta.EditionDisplay = slices.DeleteFunc(slices.Clone(meta.EditionDisplay), func(part api.EditionDisplayPart) bool {
			return !api.IsThreeDSubtype(part.Feature)
		})
		meta.Edition = ""
		meta.EditionSet = ""
		meta.Cut = ""
		meta.Presentation = ""
		meta.Release.Cut = nil
		meta.Release.Edition = nil
		meta.Repack = ""
	}
	// Independent explicit controls win over legacy NoEdition suppression.
	if overrides.Presentation != nil {
		meta.Presentation, _ = api.NormalizeReleasePresentation(*overrides.Presentation)
	}
	if overrides.ReleaseFeatures != nil {
		applyManualReleaseFeatures(meta, *overrides.ReleaseFeatures)
	}
	if overrides.ThreeD != nil {
		if !*overrides.ThreeD {
			meta.Is3D = ""
			meta.ReleaseFeatures = slices.DeleteFunc(slices.Clone(meta.ReleaseFeatures), api.IsThreeDSubtype)
			meta.EditionDisplay = api.EditionDisplayWithoutThreeD(meta.EditionDisplay)
		} else if strings.TrimSpace(meta.Is3D) == "" {
			meta.Is3D = "3D"
		}
	}
	// Explicit version corrections take precedence over legacy NoEdition suppression.
	if overrides.Repack != nil {
		meta.Repack = strings.ToUpper(strings.TrimSpace(*overrides.Repack))
	}

	parts := ignoreSolitaryTheatrical(releaseEditionParts{
		Set:          meta.EditionSet,
		Cut:          meta.Cut,
		Edition:      meta.Edition,
		Presentation: meta.Presentation,
	})
	meta.Cut, meta.Edition, meta.Presentation = parts.Cut, parts.Edition, parts.Presentation

	// Malformed values cannot reach this point: the merged instructions were
	// validated when collection state was built.
	if overrides.Season != nil {
		if season, err := seasonep.ParseSeasonInstruction(*overrides.Season); err == nil {
			meta.SeasonInt = season
			meta.SeasonStr = seasonep.FormatSeason(season)
			if season == 0 && strings.TrimSpace(*overrides.Season) != "" {
				meta.SeasonStr = "S00"
			}
		}
	}
	if overrides.Episode != nil {
		if episode, err := seasonep.ParseEpisodeInstruction(*overrides.Episode); err == nil {
			meta.EpisodeInt = episode
			meta.EpisodeStr = seasonep.FormatEpisode(episode)
		}
	}
	// Disc pack scope follows the effective TV season and episode rather than
	// filename-only detection. Coverage is rebuilt from the inventory for packs.
	if meta.DiscType != "" && meta.Identity.Category == api.CanonicalCategoryTV {
		meta.TVPack = tvDiscSeasonPack(meta.SeasonInt, meta.EpisodeInt)
		if !meta.TVPack {
			part, contradictory := seasonep.SourcePart(meta.SourcePath)
			if contradictory {
				part = ""
			}
			meta.EpisodeCoverage = api.EpisodeCoverage{Part: part}
		}
	}
	// An explicit special is episode-scoped even when its source or corrections
	// carry a date. Persist the same scope used by its generated release name.
	if meta.HasExplicitSeasonZero() {
		meta.DailyEpisodeDate = ""
	}

	meta.Audio = applyAudioOverrides(meta.Audio, overrides)

	// Release.Group moves with the tag: group consumers such as banned-group
	// and internal-group checks prefer it over meta.Tag, so leaving it behind
	// would keep the parsed group in effect.
	if overrides.Tag != nil {
		tag := strings.TrimSpace(*overrides.Tag)
		if tag != "" && !strings.HasPrefix(tag, "-") {
			tag = "-" + tag
		}
		meta.Tag = tag
		meta.Release.Group = strings.TrimPrefix(tag, "-")
	}
	if overrides.NoTag != nil && *overrides.NoTag {
		meta.Tag = ""
		meta.Release.Group = ""
	}
}

// applyReleaseNameOverrides applies naming-only controls to one release-name
// request. Fact-producing values are folded into canonical prepared state by
// applyReleaseNameValueOverrides before the final rebuild, so the request
// already carries them through the regular fact fields.
func applyReleaseNameOverrides(req api.ReleaseNameRequest, overrides api.ReleaseNameOverrides, logger api.Logger) api.ReleaseNameRequest {
	if logger == nil {
		logger = api.NopLogger{}
	}

	if overrides.Category != nil {
		req.Category = strings.TrimSpace(*overrides.Category)
	}
	if overrides.EpisodeTitle != nil {
		req.EpisodeTitle = strings.TrimSpace(*overrides.EpisodeTitle)
		req.ManualEpisodeTitle = true
	}
	if overrides.ManualDate != nil {
		req.ManualDate = strings.TrimSpace(*overrides.ManualDate) != "" && !strings.EqualFold(req.Season, "S00")
	}
	if overrides.UseSeasonEpisode != nil {
		if *overrides.UseSeasonEpisode {
			hasManualSeason := overrides.Season != nil && strings.TrimSpace(*overrides.Season) != ""
			hasManualEpisode := overrides.Episode != nil && strings.TrimSpace(*overrides.Episode) != ""
			switch {
			case hasManualSeason || hasManualEpisode:
				req.ManualDate = false
			case req.TMDBDateMatch:
				req.ManualDate = false
			case strings.TrimSpace(req.DailyDate) == "":
				req.ManualDate = false
			default:
				logger.Warnf("metadata: season/episode naming requested but TMDB season/episode not available; keeping daily-date naming")
				req.ManualDate = true
			}
		} else if strings.TrimSpace(req.DailyDate) != "" {
			req.ManualDate = true
		}
	}
	if overrides.NoSeason != nil {
		req.NoSeason = *overrides.NoSeason
	}
	if overrides.NoYear != nil && !req.TVDBNamingAvailable {
		req.NoYear = *overrides.NoYear
	}
	if overrides.NoAKA != nil {
		req.NoAKA = *overrides.NoAKA
	}
	if overrides.NoTag != nil && *overrides.NoTag {
		req.Tag = ""
	}
	if overrides.NoEpisodeTitle != nil && *overrides.NoEpisodeTitle {
		req.EpisodeTitle = ""
	}
	if overrides.NoEdition != nil && *overrides.NoEdition {
		req.Edition = ""
		if overrides.ReleaseFeatures == nil {
			req.EditionDisplay = ""
		}
		req.EditionSet = ""
		req.Cut = ""
		if overrides.Presentation == nil {
			req.Presentation = ""
		}
		if overrides.ReleaseFeatures == nil {
			req.Hybrid = false
			req.WebDV = false
		}
	}
	return req
}

func applyAudioOverrides(value string, overrides api.ReleaseNameOverrides) string {
	base, markers := splitReleaseNameAudioMarkers(value)
	if overrides.NoDub != nil && *overrides.NoDub {
		markers.Dubbed = false
	}
	if overrides.NoDual != nil && *overrides.NoDual {
		markers.DualAudio = false
		markers.DualAudioFirst = false
	}
	if overrides.DualAudio != nil && *overrides.DualAudio {
		markers.DualAudio = true
		markers.DualAudioFirst = false
	}
	return renderReleaseNameAudioMarkers(base, markers)
}
