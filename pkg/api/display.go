// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package api

// PreparedReleaseDisplay is the canonical presentation projection for one
// exact prepared generation.
type PreparedReleaseDisplay struct {
	ComparisonSourceCapabilities *ComparisonSourceCapabilities `json:"comparisonSourceCapabilities,omitempty"`
	// TVDBNamingAvailable distinguishes usable TVDB naming data (even without a
	// year qualifier) from missing data where manual TV-year correction is allowed.
	TVDBNamingAvailable bool `json:",omitempty"`
	// CanKeepFolder identifies a supplied folder containing one selected movie or episode video, not a pack or disc.
	CanKeepFolder bool                `json:",omitempty"`
	HDRTargets    []HDRAnalysisTarget `json:"hdrTargets,omitempty"`
	// ClientTorrents lists the client torrents preparation compared with the selected files.
	ClientTorrents *ClientTorrentSources `json:"clientTorrents,omitempty"`
	// Commentary is the effective prepared value after explicit corrections.
	Commentary    bool `json:",omitempty"`
	ReleaseName   string
	Providers     []ProviderDisplay
	TrackerData   []TrackerPreview
	MediaInfoHTML string `json:",omitempty"`
}

// ProviderDisplay is one provider-local display projection. Details contains
// exactly one payload matching Provider.
type ProviderDisplay struct {
	Provider         IdentityProvider
	ID               int
	DisplayID        string
	URL              string
	Provenance       IdentityProvenance
	SummaryAvailable bool
	Summary          ProviderDisplaySummary
	Details          ProviderDisplayDetails
}

// ProviderDisplaySummary is the normalized provider presentation shared by
// CLI, WebUI preview, and history.
type ProviderDisplaySummary struct {
	Title            string
	OriginalTitle    string
	Year             int
	Overview         string
	PosterURL        string
	BackdropURL      string
	Category         string
	Date             string
	EndDate          string
	OriginalLanguage string
	MediaType        string
	RuntimeMinutes   int
	Genres           string
	Keywords         string
	TrailerURL       string
	Rating           float64
	RatingCount      int
	Country          string
}

// ProviderDisplayDetails is a closed typed provider payload union. Projection
// validation guarantees exactly one non-nil field matching Provider.
type ProviderDisplayDetails struct {
	TMDB    *TMDBMetadata    `json:",omitempty"`
	IMDB    *IMDBMetadata    `json:",omitempty"`
	TVDB    *TVDBMetadata    `json:",omitempty"`
	TVmaze  *TVmazeMetadata  `json:",omitempty"`
	AniList *AniListMetadata `json:",omitempty"`
}
