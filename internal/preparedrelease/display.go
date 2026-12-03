// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package preparedrelease

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/description"
	preparationstate "github.com/autobrr/upbrr/internal/preparedrelease/state"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/pkg/api"
)

// ResolveDisplay validates and projects one exact prepared generation into its
// canonical provider presentation.
func (m *Module) ResolveDisplay(ctx context.Context, ref api.ReleaseRef) (api.PreparedReleaseDisplay, error) {
	owned, err := m.resolveEnvelope(ctx, ref)
	if err != nil {
		return api.PreparedReleaseDisplay{}, err
	}
	display, err := ProjectDisplay(owned.result.Release)
	if err != nil {
		return api.PreparedReleaseDisplay{}, err
	}
	resources := owned.resources
	for _, disc := range resources.discs {
		if disc.BluRayISO {
			display.ComparisonSourceCapabilities.ProgrammeSelectionRequired = false
			break
		}
	}
	display.CanKeepFolder = canKeepSourceFolder(owned)
	display.ClientTorrents = clientTorrentDisplay(resources.clientEvidence)
	for _, target := range hdrTargetSubjects(owned) {
		display.HDRTargets = append(display.HDRTargets, target.Target)
	}
	var mediaInfo string
	if strings.EqualFold(firstNonEmpty(owned.result.Release.Disc.Type, owned.result.Release.Source.Classification.DiscType), "DVD") {
		mediaInfo = api.AggregateDVDVOBMediaInfo(projectDiscResources(resources.discs), resources.dvdVOBMediaInfoText)
	}
	if mediaInfo == "" && strings.TrimSpace(resources.mediaInfoTextPath) != "" {
		if payload, readErr := os.ReadFile(resources.mediaInfoTextPath); readErr == nil {
			mediaInfo = string(payload)
		}
	}
	display.MediaInfoHTML = description.RenderMediaInfo(mediaInfo)
	return display, nil
}

// clientTorrentDisplay lists compared client torrents by declared sizes and
// marks the pinned torrent that preparation carries to upload.
func clientTorrentDisplay(evidence preparationstate.ClientEvidenceSnapshot) *api.ClientTorrentSources {
	if evidence.Disposition != preparationstate.ClientEvidenceDispositionSearched ||
		(len(evidence.Result.TorrentSourceSizes) == 0 && !evidence.Result.SourceSizeSearchIncomplete) {
		return nil
	}
	client, hash := "", ""
	if evidence.Policy.InfoHash != "" && len(evidence.Result.TorrentCandidates) == 1 {
		client, hash = evidence.Result.TorrentCandidates[0].Client, evidence.Result.TorrentCandidates[0].InfoHash
	}
	sources := api.GroupClientTorrents(
		evidence.Result.TorrentSourceSizes, evidence.Result.TorrentCandidates, client, hash, evidence.Result.SourceSizeSearchIncomplete,
	)
	return &sources
}

// ProjectDisplay builds the canonical provider presentation from stored prepared facts.
func ProjectDisplay(release api.PreparedRelease) (api.PreparedReleaseDisplay, error) {
	if reason := providerIdentityMismatch(release); reason != "" {
		return api.PreparedReleaseDisplay{}, &IncompatiblePreparationError{SourcePath: release.Source.SourcePath, Reason: reason}
	}
	detached, err := release.Clone()
	if err != nil {
		return api.PreparedReleaseDisplay{}, fmt.Errorf("prepared release: clone display source: %w", err)
	}
	release = detached
	hdr := release.Media.HDRFacts
	inspectedHDR := hdr.Origin == api.HDREvidenceMediaInfo || hdr.Origin == api.HDREvidenceBDInfo
	display := api.PreparedReleaseDisplay{
		ComparisonSourceCapabilities: &api.ComparisonSourceCapabilities{
			ProgrammeSelectionRequired: firstNonEmpty(release.Disc.Type, release.Source.Classification.DiscType) != "",
			ToneMappingAvailable:       inspectedHDR && hdr.SupportsToneMapping(),
		},
		TVDBNamingAvailable: release.Identity.Category == api.CanonicalCategoryTV &&
			release.ProviderMetadata.TVDBNamingAvailable(release.Source.SourcePath, release.Identity),
		ReleaseName: release.Naming.ReleaseName,
		Commentary:  release.Media.Commentary,
		Providers:   []api.ProviderDisplay{},
	}
	identity := release.Identity
	metadata := release.ProviderMetadata
	if value := metadata.TMDB; value != nil {
		summary := api.ProviderDisplaySummary{
			Title:            firstNonEmpty(value.Title, release.Naming.ReleaseName),
			OriginalTitle:    firstNonEmpty(value.OriginalTitle, value.Title),
			Year:             value.Year,
			Overview:         value.Overview,
			PosterURL:        value.Poster,
			BackdropURL:      value.Backdrop,
			Category:         firstNonEmpty(value.Category, displayIdentityCategory(identity), value.TMDBType),
			Date:             firstNonEmpty(value.ReleaseDate, value.FirstAirDate),
			EndDate:          value.LastAirDate,
			OriginalLanguage: value.OriginalLanguage,
			MediaType:        value.TMDBType,
			RuntimeMinutes:   value.Runtime,
			Genres:           value.Genres,
			Keywords:         value.Keywords,
			TrailerURL:       value.YouTube,
			Country:          strings.Join(value.OriginCountry, ", "),
		}
		display.Providers = append(display.Providers, providerDisplay(
			api.IdentityProviderTMDB,
			identity.TMDBID,
			identity.Provenance.TMDB,
			tmdbDisplayURL(identity.TMDBID, summary.Category),
			summary,
			api.ProviderDisplayDetails{TMDB: value},
		))
	}
	if value := metadata.IMDB; value != nil {
		summary := api.ProviderDisplaySummary{
			Title:            firstNonEmpty(value.Title, release.Naming.ReleaseName),
			Year:             value.Year,
			Overview:         value.Plot,
			PosterURL:        value.Cover,
			Category:         firstNonEmpty(displayIdentityCategory(identity), value.Type),
			OriginalLanguage: value.OriginalLanguage,
			MediaType:        value.Type,
			RuntimeMinutes:   value.RuntimeMinutes,
			Genres:           value.Genres,
			Rating:           value.Rating,
			RatingCount:      value.RatingCount,
			Country:          value.Country,
		}
		display.Providers = append(display.Providers, providerDisplay(
			api.IdentityProviderIMDB,
			identity.IMDBID,
			identity.Provenance.IMDB,
			providerid.IMDb(identity.IMDBID).URL(),
			summary,
			api.ProviderDisplayDetails{IMDB: value},
		))
	}
	if value := metadata.TVDB; value != nil {
		summary := api.ProviderDisplaySummary{
			Title:            firstNonEmpty(value.DisplayName(), release.Naming.ReleaseName),
			Year:             value.Year,
			Overview:         value.Overview,
			PosterURL:        value.Poster,
			Category:         firstNonEmpty(displayIdentityCategory(identity), value.Type),
			Date:             value.FirstAired,
			OriginalLanguage: value.OriginalLanguage,
			MediaType:        value.Type,
			Genres:           value.Genres,
			Country:          value.OriginalCountry,
		}
		display.Providers = append(display.Providers, providerDisplay(
			api.IdentityProviderTVDB,
			identity.TVDBID,
			identity.Provenance.TVDB,
			fmt.Sprintf("https://www.thetvdb.com/?id=%d&tab=series", identity.TVDBID),
			summary,
			api.ProviderDisplayDetails{TVDB: value},
		))
	}
	if value := metadata.TVmaze; value != nil {
		runtimeMinutes := value.Runtime
		if runtimeMinutes == 0 {
			runtimeMinutes = value.AverageRuntime
		}
		summary := api.ProviderDisplaySummary{
			Title:            firstNonEmpty(value.Name, release.Naming.ReleaseName),
			Overview:         value.Summary,
			PosterURL:        value.Poster,
			BackdropURL:      value.Backdrop,
			Category:         firstNonEmpty(displayIdentityCategory(identity), value.Type),
			Date:             value.Premiered,
			EndDate:          value.Ended,
			OriginalLanguage: value.Language,
			MediaType:        value.Type,
			RuntimeMinutes:   runtimeMinutes,
			Genres:           value.Genres,
			Rating:           value.Rating,
			RatingCount:      value.Weight,
			Country:          value.Country,
		}
		display.Providers = append(display.Providers, providerDisplay(
			api.IdentityProviderTVmaze,
			identity.TVmazeID,
			identity.Provenance.TVmaze,
			fmt.Sprintf("https://www.tvmaze.com/shows/%d", identity.TVmazeID),
			summary,
			api.ProviderDisplayDetails{TVmaze: value},
		))
	}
	if value := metadata.AniList; value != nil {
		summary := api.ProviderDisplaySummary{
			Title:            firstNonEmpty(value.TitleEnglish, value.TitleRomaji, release.Naming.ReleaseName),
			OriginalTitle:    value.TitleRomaji,
			Year:             value.SeasonYear,
			Overview:         value.Description,
			PosterURL:        firstNonEmpty(value.CoverExtraLarge, value.CoverLarge, value.CoverMedium),
			BackdropURL:      value.BannerImage,
			Category:         firstNonEmpty(value.Format, displayIdentityCategory(identity)),
			Date:             value.StartDate,
			EndDate:          value.EndDate,
			OriginalLanguage: strings.ToLower(value.CountryOfOrigin),
			MediaType:        value.Format,
			RuntimeMinutes:   value.Duration,
			Genres:           strings.Join(value.Genres, ", "),
			Rating:           float64(value.AverageScore) / 10,
			RatingCount:      value.Popularity,
		}
		display.Providers = append(display.Providers, providerDisplay(
			api.IdentityProviderMAL,
			identity.MALID,
			identity.Provenance.MAL,
			fmt.Sprintf("https://myanimelist.net/anime/%d", identity.MALID),
			summary,
			api.ProviderDisplayDetails{AniList: value},
		))
	}
	return display, nil
}

func providerDisplay(
	provider api.IdentityProvider,
	id int,
	provenance api.IdentityProvenance,
	url string,
	summary api.ProviderDisplaySummary,
	details api.ProviderDisplayDetails,
) api.ProviderDisplay {
	displayID := strconv.Itoa(id)
	if provider == api.IdentityProviderIMDB {
		displayID = providerid.IMDb(id).Prefixed()
	}
	return api.ProviderDisplay{
		Provider:         provider,
		ID:               id,
		DisplayID:        displayID,
		URL:              url,
		Provenance:       provenance,
		SummaryAvailable: providerSummaryAvailable(summary),
		Summary:          summary,
		Details:          details,
	}
}

func providerSummaryAvailable(summary api.ProviderDisplaySummary) bool {
	return strings.TrimSpace(summary.Title) != "" ||
		strings.TrimSpace(summary.OriginalTitle) != "" ||
		summary.Year != 0 ||
		strings.TrimSpace(summary.Overview) != "" ||
		strings.TrimSpace(summary.PosterURL) != "" ||
		strings.TrimSpace(summary.BackdropURL) != "" ||
		strings.TrimSpace(summary.Category) != "" ||
		strings.TrimSpace(summary.Date) != "" ||
		strings.TrimSpace(summary.EndDate) != "" ||
		strings.TrimSpace(summary.OriginalLanguage) != "" ||
		strings.TrimSpace(summary.MediaType) != "" ||
		summary.RuntimeMinutes != 0 ||
		strings.TrimSpace(summary.Genres) != "" ||
		strings.TrimSpace(summary.Keywords) != "" ||
		strings.TrimSpace(summary.TrailerURL) != "" ||
		summary.Rating != 0 ||
		summary.RatingCount != 0 ||
		strings.TrimSpace(summary.Country) != ""
}

func displayIdentityCategory(identity api.ExternalIdentity) string {
	if identity.Category == api.CanonicalCategoryUnknown {
		return ""
	}
	return string(identity.Category)
}

func tmdbDisplayURL(id int, category string) string {
	kind := "movie"
	if strings.EqualFold(strings.TrimSpace(category), "tv") {
		kind = "tv"
	}
	return fmt.Sprintf("https://www.themoviedb.org/%s/%d", kind, id)
}
