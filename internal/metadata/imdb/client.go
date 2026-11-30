// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package imdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/autobrr/rls"
	"golang.org/x/text/unicode/norm"

	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/internal/redaction"

	"github.com/autobrr/upbrr/internal/metadata/evidence"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	defaultBaseURL         = "https://caching.graphql.imdb.com/"
	imdbOrigin             = "https://www.imdb.com"
	imdbClientName         = "imdb-web-next-localized"
	imdbUserCountry        = "US"
	maxGraphQLResponseSize = 32 << 20
)

// Client queries IMDb's public GraphQL endpoint for title, search, and episode
// metadata.
type Client struct {
	baseURL               string
	http                  *http.Client
	logger                api.Logger
	knownPersistedQueries sync.Map
}

// NewClient substitutes a 15-second HTTP client and no-op logger for nil
// dependencies.
func NewClient(httpClient *http.Client, logger api.Logger) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if logger == nil {
		logger = api.NopLogger{}
	}
	return &Client{
		baseURL: defaultBaseURL,
		http:    httpClient,
		logger:  logger,
	}
}

// GetInfo returns normalized title metadata for imdbID. Empty or zero IDs and
// missing titles return an empty result without error; request or decode failures
// return no partial result. Missing runtime and plot values default to 60 minutes
// and "No plot available", and episode data is limited to the first 500 entries.
func (c *Client) GetInfo(ctx context.Context, imdbID string, manualLanguage string, _ bool) (Info, error) {
	logger := logging.FromContext(ctx, c.logger)

	info := Info{}
	id := metautil.NormalizeIMDbID(imdbID)
	if id == "" {
		return info, nil
	}

	const query = `query GetTitleInfo($id: ID!) { title(id: $id) { id titleText { text isOriginalTitle country { text } } originalTitleText { text } releaseYear { year endYear } titleType { id } plot { plotText { plainText } } ratingsSummary { aggregateRating voteCount } primaryImage { url } runtime { displayableProperty { value { plainText } } seconds } titleGenres { genres { genre { text } } } principalCredits { category { text id } credits { name { id nameText { text } } } } episodes { episodes(first: 500) { edges { node { id series { displayableEpisodeNumber { displayableSeason { season } episodeNumber { text } } } titleText { text } releaseYear { year } releaseDate { year month day } } } pageInfo { hasNextPage hasPreviousPage } total } } runtimes(first: 10) { edges { node { id seconds displayableProperty { value { plainText } } attributes { text } } } pageInfo { hasNextPage } } technicalSpecifications { soundMixes { items { text attributes { text } } } } akas(first: 100) { edges { node { text country { text } language { text } attributes { text } } } } countriesOfOrigin { countries { text } } spokenLanguages { spokenLanguages { text } } } }`

	var response map[string]any
	if err := c.postGraphQL(ctx, "GetTitleInfo", query, map[string]any{"id": id}, &response); err != nil {
		return info, err
	}

	titleData := getMap(response, "data", "title")
	if len(titleData) == 0 {
		return info, nil
	}

	if actual := getString(titleData, "id"); actual != "" && metautil.NormalizeIMDbID(actual) != id {
		return info, errors.New("imdb: title resource does not match requested ID")
	}
	info.IMDbID = id
	info.IMDbURL = "https://www.imdb.com/title/" + id
	info.Title = getString(titleData, "titleText", "text")
	countries := getList(titleData, "countriesOfOrigin", "countries")
	if len(countries) > 0 {
		firstCountry := getStringFromMap(countries[0], "text")
		info.Country = firstCountry
		countryNames := make([]string, 0, len(countries))
		for _, item := range countries {
			name := getStringFromMap(item, "text")
			if name != "" {
				countryNames = append(countryNames, name)
			}
		}
		info.CountryList = strings.Join(countryNames, ", ")
	}

	info.Year = getInt(titleData, "releaseYear", "year")
	info.EndYear = getInt(titleData, "releaseYear", "endYear")
	info.AKA = getString(titleData, "originalTitleText", "text")
	isOriginalTitle, _ := getMap(titleData, "titleText")["isOriginalTitle"].(bool)
	if info.AKA == "" && isOriginalTitle {
		info.AKA = info.Title
	}
	info.Type = getString(titleData, "titleType", "id")

	runtimeSeconds := getInt(titleData, "runtime", "seconds")
	if runtimeSeconds == 0 {
		runtimeSeconds = 60 * 60
	}
	info.RuntimeMinutes = runtimeSeconds / 60
	info.RuntimeText = strconv.Itoa(info.RuntimeMinutes)

	info.Cover = getString(titleData, "primaryImage", "url")
	plot := getString(titleData, "plot", "plotText", "plainText")
	if plot == "" {
		plot = "No plot available"
	}
	info.Plot = plot

	genres := getList(titleData, "titleGenres", "genres")
	genreNames := make([]string, 0, len(genres))
	for _, genre := range genres {
		name := getStringFromMap(getMapFromMap(genre, "genre"), "text")
		if name != "" {
			genreNames = append(genreNames, name)
		}
	}
	info.Genres = strings.Join(genreNames, ", ")

	for _, item := range getList(titleData, "spokenLanguages", "spokenLanguages") {
		if name := strings.TrimSpace(getStringFromMap(item, "text")); name != "" {
			info.SpokenLanguages = append(info.SpokenLanguages, name)
		}
	}

	rating := getFloat(titleData, "ratingsSummary", "aggregateRating")
	if rating == 0 {
		info.RatingText = "N/A"
	} else {
		info.Rating = rating
		info.RatingText = fmt.Sprintf("%.1f", rating)
	}
	info.RatingCount = getInt(titleData, "ratingsSummary", "voteCount")

	info.Directors = collectCredits(titleData, "Direct")
	info.Creators = collectCredits(titleData, "Creat")
	info.Writers = collectCredits(titleData, "Writ")
	info.Stars = collectCredits(titleData, "Star")

	edges := getList(titleData, "runtimes", "edges")
	hasNextPage, pageKnown := getMap(titleData, "runtimes", "pageInfo")["hasNextPage"].(bool)
	if len(edges) > 0 {
		info.EditionDetails = make(map[string]EditionDetail)
		for _, edge := range edges {
			node := getMapFromMap(edge, "node")
			seconds := getIntFromMap(node, "seconds")
			display := getStringFromMap(node, "displayableProperty", "value", "plainText")
			attrs := getListFromMap(node, "attributes")
			attrTexts := make([]string, 0)
			for _, attr := range attrs {
				text := getStringFromMap(attr, "text")
				if text != "" {
					attrTexts = append(attrTexts, text)
				}
			}
			if seconds != 0 && display != "" {
				minutes := seconds / 60
				editionDisplay := fmt.Sprintf("%s (%d min)", display, minutes)
				if len(attrTexts) > 0 {
					editionDisplay = editionDisplay + " [" + strings.Join(attrTexts, ", ") + "]"
				}
				info.Editions = append(info.Editions, editionDisplay)
				runtimeKey := strconv.Itoa(minutes)
				detail := EditionDetail{
					DisplayName: display,
					Seconds:     seconds,
					Minutes:     minutes,
					Attributes:  attrTexts,
				}
				info.EditionDetails[runtimeKey] = detail
			}
			if pageKnown && !hasNextPage && seconds > 0 {
				info.EditionRuntimes = append(info.EditionRuntimes, EditionDetail{Seconds: seconds, Attributes: attrTexts})
			}
		}
	}

	akaEdges := getList(titleData, "akas", "edges")
	info.Akas = make([]AKA, 0, len(akaEdges))
	for _, edge := range akaEdges {
		node := getMapFromMap(edge, "node")
		info.Akas = append(info.Akas, AKA{
			Title:      getStringFromMap(node, "text"),
			Country:    getStringFromMap(node, "country", "text"),
			Language:   getStringFromMap(node, "language", "text"),
			Attributes: getStringSlice(node, "attributes"),
		})
	}

	if manualLanguage != "" {
		info.OriginalLanguage = manualLanguage
	}

	info.Episodes = make([]Episode, 0)
	episodesData := getMap(titleData, "episodes", "episodes")
	if len(episodesData) > 0 {
		edges := getListFromMap(episodesData, "edges")
		for _, edge := range edges {
			node := getMapFromMap(edge, "node")
			series := getMapFromMap(node, "series", "displayableEpisodeNumber")
			seasonInfo := getMapFromMap(series, "displayableSeason")
			episodeInfo := getMapFromMap(series, "episodeNumber")
			season := getIntFromMap(seasonInfo, "season")
			releaseYear := getIntFromMap(node, "releaseYear", "year")
			releaseDate := ReleaseDate{
				Year:  getIntFromMap(node, "releaseDate", "year"),
				Month: getIntFromMap(node, "releaseDate", "month"),
				Day:   getIntFromMap(node, "releaseDate", "day"),
			}
			info.Episodes = append(info.Episodes, Episode{
				ID:          getStringFromMap(node, "id"),
				Title:       metautil.FirstNonEmpty(getStringFromMap(node, "titleText", "text"), "Unknown Title"),
				ReleaseYear: releaseYear,
				ReleaseDate: releaseDate,
				Season:      season,
				SeasonKnown: episodeSeasonKnown(seasonInfo["season"], season),
				EpisodeText: getStringFromMap(episodeInfo, "text"),
			})
		}
	}

	if len(info.Episodes) > 0 {
		seasonYears := make(map[int]map[int]struct{})
		for _, ep := range info.Episodes {
			if ep.Season == 0 || ep.ReleaseYear == 0 {
				continue
			}
			if seasonYears[ep.Season] == nil {
				seasonYears[ep.Season] = make(map[int]struct{})
			}
			seasonYears[ep.Season][ep.ReleaseYear] = struct{}{}
		}
		seasons := make([]int, 0, len(seasonYears))
		for season := range seasonYears {
			seasons = append(seasons, season)
		}
		sort.Ints(seasons)
		for _, season := range seasons {
			years := make([]int, 0, len(seasonYears[season]))
			for year := range seasonYears[season] {
				years = append(years, year)
			}
			sort.Ints(years)
			entry := SeasonSummary{
				Season: season,
				Year:   years[0],
			}
			if len(years) == 1 {
				entry.YearRange = strconv.Itoa(years[0])
			} else {
				entry.YearRange = fmt.Sprintf("%d-%d", years[0], years[len(years)-1])
			}
			info.SeasonsSummary = append(info.SeasonsSummary, entry)
		}
	}

	soundMixes := getList(titleData, "technicalSpecifications", "soundMixes", "items")
	for _, mix := range soundMixes {
		text := getStringFromMap(mix, "text")
		if text != "" {
			info.SoundMixes = append(info.SoundMixes, text)
		}
	}

	if info.EndYear != 0 {
		info.TVYear = info.EndYear
	} else if len(info.Episodes) > 0 {
		nowYear := time.Now().UTC().Year()
		closest := 0
		for _, ep := range info.Episodes {
			if ep.ReleaseYear == 0 {
				continue
			}
			if closest == 0 || metautil.AbsInt(ep.ReleaseYear-nowYear) < metautil.AbsInt(closest-nowYear) {
				closest = ep.ReleaseYear
			}
		}
		info.TVYear = closest
	}

	logger.Debugf("imdb: info loaded id=%s title=%q year=%d type=%s", id, info.Title, info.Year, info.Type)

	return info, nil
}

type titleSearchScope uint8

const (
	titleSearchConstrained titleSearchScope = iota
	titleSearchWide
	titleSearchAlternate
)

type titleSearchHit struct {
	edge          map[string]any
	fromAlternate bool
}

// Search tries increasingly broad title variants in order, pausing one second
// between remote attempts. Individual request failures are treated as no results.
// Context cancellation stops the search and returns the context error.
// A sufficiently confident result is selected. Weak matches, including a lone
// weak result, remain tentative candidates. Quickie validates only the first result.
func (c *Client) Search(ctx context.Context, input SearchInput) (SearchResult, error) {
	logger := logging.FromContext(ctx, c.logger)

	attempted := 0

	input = applyReleaseHints(input)
	filename := strings.TrimSpace(input.Filename)
	if filename == "" {
		return SearchResult{}, nil
	}

	category := strings.ToUpper(strings.TrimSpace(input.Category))
	if category == "" {
		category = "MOVIE"
	}

	searchYear := input.SearchYear
	alternate := strings.TrimSpace(input.AlternateTitle)
	subtitle := strings.TrimSpace(input.Subtitle)
	secondary := metautil.FirstNonEmpty(alternate, subtitle)
	parsedTitle := strings.TrimSpace(input.ParsedTitle)
	if parsedTitle == "" {
		parsedTitle = fallbackParsedTitle(input.UntouchedFilename)
	}

	run := func(name string, scope titleSearchScope) []titleSearchHit {
		if attempted > 0 && ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		attempted++
		edges := c.runSearch(ctx, name, searchYear, category, input.DurationMinutes, scope != titleSearchConstrained)
		hits := make([]titleSearchHit, 0, len(edges))
		for _, edge := range edges {
			if typeMatches(category, getStringFromMap(edge, "node", "title", "titleType", "text")) {
				hits = append(hits, titleSearchHit{edge: edge, fromAlternate: scope == titleSearchAlternate})
			}
		}
		return hits
	}

	primary := filename
	if input.ParsedTitle == "" && strings.EqualFold(primary, subtitle) {
		primary = ""
	}
	results := run(filename, titleSearchConstrained)
	searchedSecondary := len(results) == 0 && secondary != "" && !strings.EqualFold(secondary, filename)
	if searchedSecondary {
		scope := titleSearchWide
		if alternate != "" {
			scope = titleSearchAlternate
		}
		results = run(secondary, scope)
	}
	if len(results) == 0 {
		if trimmed := trimLeadingThe(filename); trimmed != "" && trimmed != filename {
			results = run(trimmed, titleSearchConstrained)
		}
	}
	if len(results) == 0 {
		results = run(filename, titleSearchWide)
	}
	if len(results) == 0 && parsedTitle != "" {
		results = run(parsedTitle, titleSearchWide)
	}
	if len(results) == 0 {
		if reduced := metautil.ReduceTitle(filename, 1); reduced != "" {
			results = run(reduced, titleSearchWide)
		}
	}
	if len(results) == 0 {
		if reduced := metautil.ReduceTitle(filename, 2); reduced != "" {
			results = run(reduced, titleSearchWide)
		}
	}
	if err := ctx.Err(); err != nil {
		return SearchResult{}, fmt.Errorf("imdb: title search canceled: %w", err)
	}

	if input.Quickie {
		if len(results) == 0 {
			return SearchResult{}, nil
		}
		first := results[0].edge
		node := getMapFromMap(first, "node")
		title := getMapFromMap(node, "title")
		typeInfo := strings.ToLower(getStringFromMap(title, "titleType", "text"))
		year := getIntFromMap(title, "releaseYear", "year")
		id := getStringFromMap(title, "id")
		titleText := getStringFromMap(title, "titleText", "text")
		imdbID := 0
		if typeMatches(category, typeInfo) {
			if searchYear > 0 && year != 0 && year != searchYear {
				return SearchResult{}, nil
			}
			imdbID = metautil.ParseIMDbNumeric(id)
		}
		if imdbID != 0 {
			logger.Infof("imdb: search auto-selected id=%d title=%q year=%d category=%s", imdbID, titleText, year, category)
			return SearchResult{IMDbID: imdbID, AutoSelected: true}, nil
		}
		return SearchResult{}, nil
	}

	candidates := rankCandidates(results, primary, alternate, searchYear)
	if !searchedSecondary && alternate != "" && !strings.EqualFold(alternate, filename) && !confidentIMDbCandidate(candidates) {
		results = append(results, run(alternate, titleSearchAlternate)...)
		if err := ctx.Err(); err != nil {
			return SearchResult{}, fmt.Errorf("imdb: title search canceled: %w", err)
		}
		candidates = rankCandidates(results, primary, alternate, searchYear)
	}
	if len(candidates) == 0 {
		return SearchResult{}, nil
	}
	if confidentIMDbCandidate(candidates) {
		best := candidates[0]
		logger.Infof("imdb: search auto-selected id=%d similarity=%.2f", best.IMDbID, best.Similarity)
		if len(candidates) == 1 && len(results) == 1 {
			return SearchResult{IMDbID: best.IMDbID, AutoSelected: true}, nil
		}
		return SearchResult{
			IMDbID:       best.IMDbID,
			Candidates:   candidates,
			AutoSelected: true,
		}, nil
	}
	return SearchResult{Candidates: candidates, Tentative: true}, nil
}

// WithoutCandidates excludes disproven IDs without relaxing the confidence gate.
func (r SearchResult) WithoutCandidates(excluded map[int]bool) SearchResult {
	if len(excluded) == 0 {
		return r
	}
	priorCount := len(r.Candidates)
	r.Candidates = slices.DeleteFunc(slices.Clone(r.Candidates), func(candidate Candidate) bool { return excluded[candidate.IMDbID] })
	if excluded[r.IMDbID] || r.IMDbID == 0 && len(r.Candidates) < priorCount {
		r.IMDbID, r.AutoSelected = 0, false
		if confidentIMDbCandidate(r.Candidates) {
			r.IMDbID, r.AutoSelected = r.Candidates[0].IMDbID, true
		}
		r.Tentative = r.IMDbID == 0 && len(r.Candidates) > 0
	}
	return r
}

func confidentIMDbCandidate(candidates []Candidate) bool {
	if len(candidates) == 0 || candidates[0].IMDbID == 0 || candidates[0].Confidence < 0.85 {
		return false
	}
	for _, other := range candidates[1:] {
		if candidates[0].Confidence-other.Confidence < 0.10 {
			return false
		}
	}
	return true
}

func applyReleaseHints(input SearchInput) SearchInput {
	base := strings.TrimSpace(input.UntouchedFilename)
	if base == "" {
		base = strings.TrimSpace(input.Filename)
	}
	if base == "" {
		return input
	}
	release := metautil.ParseRelease(base)

	if title := metautil.FirstNonEmpty(release.Title, release.Subtitle); title != "" {
		input.Filename = title
	}
	if release.Alt != "" && !strings.EqualFold(release.Alt, release.Title) {
		input.AlternateTitle = release.Alt
	}
	if release.Subtitle != "" {
		input.Subtitle = release.Subtitle
	}
	if strings.TrimSpace(input.Category) == "" && release.Category != "" {
		input.Category = release.Category
	}
	if input.SearchYear == 0 && release.Year != 0 {
		input.SearchYear = release.Year
	}
	if strings.TrimSpace(input.ParsedTitle) == "" {
		input.ParsedTitle = release.Title
	}
	return input
}

// GetEpisodeInfo returns episode numbering, parent-series identity, and adjacent
// episode references. Empty IDs and missing titles return an empty result without
// error; request and decode failures return no partial result.
func (c *Client) GetEpisodeInfo(ctx context.Context, imdbID string, debug bool) (EpisodeLookup, error) {
	logger := logging.FromContext(ctx, c.logger)

	id := metautil.NormalizeIMDbID(imdbID)
	if id == "" {
		return EpisodeLookup{}, nil
	}

	const query = `query GetEpisodeInfo($id: ID!) { title(id: $id) { id titleText { text } series { displayableEpisodeNumber { displayableSeason { id season text } episodeNumber { id text } } nextEpisode { id titleText { text } } previousEpisode { id titleText { text } } series { id titleText { text } } } } }`
	var response map[string]any
	if err := c.postGraphQL(ctx, "GetEpisodeInfo", query, map[string]any{"id": id}, &response); err != nil {
		return EpisodeLookup{}, err
	}
	title := getMap(response, "data", "title")
	if len(title) == 0 {
		return EpisodeLookup{}, nil
	}

	lookup := EpisodeLookup{
		ID:    getStringFromMap(title, "id"),
		Title: getStringFromMap(title, "titleText", "text"),
	}
	series := getMapFromMap(title, "series")
	if len(series) == 0 {
		return lookup, nil
	}

	displayable := getMapFromMap(series, "displayableEpisodeNumber")
	seasonInfo := getMapFromMap(displayable, "displayableSeason")
	episodeInfo := getMapFromMap(displayable, "episodeNumber")
	lookup.Series.SeasonID = getStringFromMap(seasonInfo, "id")
	lookup.Series.Season = getStringFromMap(seasonInfo, "season")
	lookup.Series.SeasonText = getStringFromMap(seasonInfo, "text")
	lookup.Series.EpisodeID = getStringFromMap(episodeInfo, "id")
	lookup.Series.EpisodeText = getStringFromMap(episodeInfo, "text")

	next := getMapFromMap(series, "nextEpisode")
	lookup.NextEpisode = EpisodeRef{
		ID:    getStringFromMap(next, "id"),
		Title: getStringFromMap(next, "titleText", "text"),
	}
	prev := getMapFromMap(series, "previousEpisode")
	lookup.PreviousEpisode = EpisodeRef{
		ID:    getStringFromMap(prev, "id"),
		Title: getStringFromMap(prev, "titleText", "text"),
	}
	seriesObj := getMapFromMap(series, "series")
	lookup.Series.SeriesID = getStringFromMap(seriesObj, "id")
	lookup.Series.SeriesTitle = getStringFromMap(seriesObj, "titleText", "text")

	if debug {
		logger.Debugf("imdb: episode lookup loaded for %s", id)
	}
	logger.Tracef(
		"imdb: episode lookup loaded id=%s series=%q season=%s episode=%s",
		id,
		lookup.Series.SeriesTitle,
		lookup.Series.SeasonText,
		lookup.Series.EpisodeText,
	)

	return lookup, nil
}

func (c *Client) runSearch(ctx context.Context, filename string, searchYear int, category string, duration int, wide bool) []map[string]any {
	logger := logging.FromContext(ctx, c.logger)

	if filename == "" {
		return nil
	}
	if category == "MOVIE" {
		filename = strings.ReplaceAll(filename, "and", "&")
		filename = strings.ReplaceAll(filename, "And", "&")
		filename = strings.ReplaceAll(filename, "AND", "&")
	}

	constraints := map[string]any{
		"titleTextConstraint": map[string]any{"searchTerm": filename},
	}
	if !wide && searchYear > 0 {
		start := searchYear - 1
		end := searchYear + 1
		constraints["releaseDateConstraint"] = map[string]any{
			"releaseDateRange": map[string]any{
				"start": fmt.Sprintf("%d-01-01", start),
				"end":   fmt.Sprintf("%d-12-31", end),
			},
		}
	}
	if !wide && duration > 0 {
		constraints["runtimeConstraint"] = map[string]any{
			"runtimeRangeMinutes": map[string]any{
				"min": duration - 10,
				"max": duration + 10,
			},
		}
	}

	const query = `query SearchTitles($constraints: AdvancedTitleSearchConstraints!) { advancedTitleSearch(first: 10, constraints: $constraints) { total edges { node { title { id titleText { text } titleType { text } releaseYear { year } plot { plotText { plainText } } } } } } }`
	var response map[string]any
	if err := c.postGraphQL(ctx, "SearchTitles", query, map[string]any{"constraints": constraints}, &response); err != nil {
		logger.Debugf("imdb: title lookup failed year=%d wide=%t error=%s", searchYear, wide, redaction.RedactValue(err.Error(), nil))
		return nil
	}
	return getList(response, "data", "advancedTitleSearch", "edges")
}

type graphQLRequest struct {
	OperationName string            `json:"operationName"`
	Variables     map[string]any    `json:"variables"`
	Query         string            `json:"query,omitempty"`
	Extensions    graphQLExtensions `json:"extensions"`
}

type graphQLExtensions struct {
	PersistedQuery graphQLPersistedQuery `json:"persistedQuery"`
}

type graphQLPersistedQuery struct {
	Version    int    `json:"version"`
	SHA256Hash string `json:"sha256Hash"`
}

type persistedQueryCacheKey struct {
	endpoint string
	hash     string
}

type graphQLErrorEnvelope struct {
	Errors []struct {
		Message    string `json:"message"`
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	} `json:"errors"`
}

func (c *Client) postGraphQL(ctx context.Context, operationName string, query string, variables map[string]any, target any) error {
	if !evidence.Enabled(ctx) {
		return c.uncachedGraphQL(ctx, operationName, query, variables, target)
	}
	err := evidence.JSON(
		ctx,
		"imdb.graphql.v1",
		[]any{c.baseURL, operationName, query, variables},
		target,
		nil,
		nil,
		func() error { return c.uncachedGraphQL(ctx, operationName, query, variables, target) },
	)
	if err != nil {
		return fmt.Errorf("metadata evidence response: %w", err)
	}
	return nil
}

func (c *Client) uncachedGraphQL(ctx context.Context, operationName string, query string, variables map[string]any, target any) error {
	logger := logging.FromContext(ctx, c.logger)

	queryHash := sha256.Sum256([]byte(query))
	hash := hex.EncodeToString(queryHash[:])
	payload := graphQLRequest{
		OperationName: operationName,
		Variables:     variables,
		Extensions: graphQLExtensions{
			PersistedQuery: graphQLPersistedQuery{
				Version:    1,
				SHA256Hash: hash,
			},
		},
	}

	cacheKey := persistedQueryCacheKey{endpoint: c.baseURL, hash: hash}
	_, known := c.knownPersistedQueries.Load(cacheKey)
	method := http.MethodPost
	if known {
		method = http.MethodGet
	} else {
		payload.Query = query
	}

	responseBody, err := c.executeGraphQLRequest(ctx, method, payload)
	if err != nil {
		return err
	}
	if known && persistedQueryNotFound(responseBody) {
		c.knownPersistedQueries.Delete(cacheKey)
		logger.Debugf("imdb: persisted query cache miss operation=%s action=register", operationName)
		payload.Query = query
		responseBody, err = c.executeGraphQLRequest(ctx, http.MethodPost, payload)
		if err != nil {
			return err
		}
	}

	if err := graphQLResponseError(operationName, responseBody); err != nil {
		return err
	}
	if err := json.Unmarshal(responseBody, target); err != nil {
		return fmt.Errorf("imdb: decode GraphQL response: %w", err)
	}
	c.knownPersistedQueries.Store(cacheKey, struct{}{})
	return nil
}

func (c *Client) executeGraphQLRequest(ctx context.Context, method string, payload graphQLRequest) ([]byte, error) {
	endpoint := c.baseURL
	var body io.Reader

	if method == http.MethodGet {
		parsedURL, err := url.Parse(endpoint)
		if err != nil {
			return nil, fmt.Errorf("imdb: parse GraphQL endpoint: %w", err)
		}
		variables, err := json.Marshal(payload.Variables)
		if err != nil {
			return nil, fmt.Errorf("imdb: marshal GraphQL variables: %w", err)
		}
		extensions, err := json.Marshal(payload.Extensions)
		if err != nil {
			return nil, fmt.Errorf("imdb: marshal GraphQL extensions: %w", err)
		}
		params := parsedURL.Query()
		params.Set("operationName", payload.OperationName)
		params.Set("variables", string(variables))
		params.Set("extensions", string(extensions))
		parsedURL.RawQuery = params.Encode()
		endpoint = parsedURL.String()
	} else {
		requestBody, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("imdb: marshal GraphQL payload: %w", err)
		}
		body = bytes.NewReader(requestBody)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("imdb: build GraphQL request: %w", err)
	}
	req.Header.Set("Accept", "application/graphql+json, application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", imdbOrigin)
	req.Header.Set("X-Imdb-Client-Name", imdbClientName)
	req.Header.Set("X-Imdb-User-Country", imdbUserCountry)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("imdb: execute GraphQL request: %w", err)
	}
	defer resp.Body.Close()

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, maxGraphQLResponseSize+1))
	if err != nil {
		return nil, fmt.Errorf("imdb: read GraphQL response: %w", err)
	}
	if len(responseBody) > maxGraphQLResponseSize {
		return nil, fmt.Errorf("imdb: GraphQL response exceeds %d bytes", maxGraphQLResponseSize)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if method == http.MethodGet && persistedQueryNotFound(responseBody) {
			return responseBody, nil
		}
		return nil, fmt.Errorf(
			"imdb: http %d: %s",
			resp.StatusCode,
			strings.TrimSpace(redaction.RedactValue(string(responseBody), nil)),
		)
	}

	return responseBody, nil
}

func graphQLResponseError(operationName string, responseBody []byte) error {
	var envelope graphQLErrorEnvelope
	if err := json.Unmarshal(responseBody, &envelope); err != nil || len(envelope.Errors) == 0 {
		return nil
	}

	firstError := envelope.Errors[0]
	code := strings.TrimSpace(redaction.RedactValue(firstError.Extensions.Code, nil))
	message := strings.TrimSpace(redaction.RedactValue(firstError.Message, nil))
	switch {
	case code != "" && message != "":
		return fmt.Errorf("imdb: GraphQL error operation=%s code=%s message=%s", operationName, code, message)
	case code != "":
		return fmt.Errorf("imdb: GraphQL error operation=%s code=%s", operationName, code)
	case message != "":
		return fmt.Errorf("imdb: GraphQL error operation=%s message=%s", operationName, message)
	default:
		return fmt.Errorf("imdb: GraphQL response contains errors operation=%s count=%d", operationName, len(envelope.Errors))
	}
}

func persistedQueryNotFound(responseBody []byte) bool {
	var envelope graphQLErrorEnvelope
	if err := json.Unmarshal(responseBody, &envelope); err != nil {
		return false
	}
	for _, graphQLError := range envelope.Errors {
		if graphQLError.Extensions.Code == "PERSISTED_QUERY_NOT_FOUND" || graphQLError.Message == "PersistedQueryNotFound" {
			return true
		}
	}
	return false
}

func collectCredits(data map[string]any, keyword string) []Person {
	credits := getList(data, "principalCredits")
	for _, item := range credits {
		categoryText := getStringFromMap(item, "category", "text")
		if !strings.Contains(categoryText, keyword) {
			continue
		}
		entries := getListFromMap(item, "credits")
		people := make([]Person, 0, len(entries))
		for _, entry := range entries {
			nameObj := getMapFromMap(entry, "name")
			personID := getStringFromMap(nameObj, "id")
			personName := getStringFromMap(nameObj, "nameText", "text")
			if personID != "" && personName != "" {
				people = append(people, Person{ID: personID, Name: personName})
			}
		}
		return people
	}
	return nil
}

func rankCandidates(results []titleSearchHit, primary, alternate string, searchYear int) []Candidate {
	primary = strings.ToLower(norm.NFC.String(strings.TrimSpace(primary)))
	alternate = strings.ToLower(norm.NFC.String(strings.TrimSpace(alternate)))
	candidates := make([]Candidate, 0, len(results))

	for _, result := range results {
		node := getMapFromMap(result.edge, "node")
		title := getMapFromMap(node, "title")
		text := getStringFromMap(title, "titleText", "text")
		year := getIntFromMap(title, "releaseYear", "year")
		imdbID := metautil.ParseIMDbNumeric(getStringFromMap(title, "id"))
		plot := getStringFromMap(title, "plot", "plotText", "plainText")
		posterURL := getStringFromMap(title, "primaryImage", "url")
		titleNorm := strings.ToLower(norm.NFC.String(strings.TrimSpace(text)))
		similarity := metautil.SimilarityRatio(primary, titleNorm)
		compatibleYear := searchYear == 0 || (year > 0 && metautil.AbsInt(year-searchYear) <= 1)
		if alternate != "" && compatibleYear {
			similarity = max(similarity, metautil.SimilarityRatio(alternate, titleNorm))
		}
		confidenceScore := similarity
		if similarity >= 0.99 && searchYear > 0 && year > 0 {
			switch year {
			case searchYear:
				confidenceScore += 0.1
			case searchYear - 1:
				similarity += 0.05
				confidenceScore += 0.05
			}
		}
		if searchYear > 0 && year == searchYear {
			similarity += 0.2
		}
		if result.fromAlternate && searchYear > 0 && !compatibleYear {
			// Keep wide alternate results discoverable, without ranking them above a compatible match.
			similarity = min(similarity, 0.75)
			confidenceScore = min(confidenceScore, 0.75)
		}
		candidates = append(candidates, Candidate{
			IMDbID:     imdbID,
			Title:      text,
			Year:       year,
			Type:       getStringFromMap(title, "titleType", "text"),
			Plot:       plot,
			PosterURL:  posterURL,
			Similarity: similarity,
			Confidence: confidenceScore,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].Similarity > candidates[j].Similarity
	})

	if len(candidates) > 1 {
		seen := make(map[int]bool, len(candidates))
		candidates = slices.DeleteFunc(candidates, func(candidate Candidate) bool {
			duplicate := candidate.IMDbID > 0 && seen[candidate.IMDbID]
			seen[candidate.IMDbID] = true
			return duplicate
		})
	}

	if len(candidates) > 0 {
		best := candidates[0].Confidence
		if best >= 0.90 {
			filtered := make([]Candidate, 0, len(candidates))
			for _, cand := range candidates {
				if cand.Confidence >= 0.75 {
					filtered = append(filtered, cand)
				}
			}
			if len(filtered) > 0 {
				candidates = filtered
			}
		}
	}

	return candidates
}

func typeMatches(category, titleType string) bool {
	switch strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(titleType)) {
	case "tvseries", "tvminiseries":
		return strings.EqualFold(category, "TV")
	case "movie", "tvmovie", "tvspecial", "short", "video", "tvshort":
		return strings.EqualFold(category, "MOVIE")
	default:
		return false
	}
}

func trimLeadingThe(value string) string {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return ""
	}
	if strings.EqualFold(fields[0], "the") {
		return strings.Join(fields[1:], " ")
	}
	return ""
}

func fallbackParsedTitle(untouched string) string {
	trimmed := strings.TrimSpace(untouched)
	if trimmed == "" {
		return ""
	}
	release := rls.ParseString(trimmed)
	return strings.TrimSpace(release.Title)
}

func getMap(root map[string]any, path ...string) map[string]any {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = m[key]
	}
	result, _ := value.(map[string]any)
	return result
}

func getList(root map[string]any, path ...string) []map[string]any {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = m[key]
	}
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	return mapsFromInterface(list)
}

func mapsFromInterface(list []any) []map[string]any {
	items := make([]map[string]any, 0, len(list))
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			items = append(items, m)
		}
	}
	return items
}

func getMapFromMap(root map[string]any, path ...string) map[string]any {
	return getMap(root, path...)
}

func getListFromMap(root map[string]any, key string) []map[string]any {
	value, ok := root[key]
	if !ok {
		return nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	return mapsFromInterface(list)
}

func getString(root map[string]any, path ...string) string {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		value = m[key]
	}
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func getStringFromMap(root map[string]any, path ...string) string {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		value = m[key]
	}
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case fmt.Stringer:
		return v.String()
	case float64:
		return strconv.Itoa(int(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	default:
		return ""
	}
}

func getInt(root map[string]any, path ...string) int {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return 0
		}
		value = m[key]
	}
	return toInt(value)
}

func getIntFromMap(root map[string]any, path ...string) int {
	return getInt(root, path...)
}

func getFloat(root map[string]any, path ...string) float64 {
	value := any(root)
	for _, key := range path {
		m, ok := value.(map[string]any)
		if !ok {
			return 0
		}
		value = m[key]
	}
	return toFloat(value)
}

func getStringSlice(root map[string]any, key string) []string {
	list := getListFromMap(root, key)
	items := make([]string, 0, len(list))
	for _, item := range list {
		text := getStringFromMap(item, "text")
		if text != "" {
			items = append(items, text)
		}
	}
	return items
}

// episodeSeasonKnown distinguishes exact provider integers, including zero,
// from missing or malformed season values that also normalize to zero.
func episodeSeasonKnown(value any, season int) bool {
	switch value := value.(type) {
	case int:
		return value == season
	case int64:
		return value == int64(season)
	case float64:
		return value == float64(season)
	case json.Number:
		parsed, err := value.Int64()
		return err == nil && parsed == int64(season)
	case string:
		parsed, err := strconv.Atoi(value)
		return err == nil && parsed == season
	}
	return false
}

func toInt(value any) int {
	switch v := value.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		if parsed, err := v.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return 0
}

func toFloat(value any) float64 {
	switch v := value.(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		if parsed, err := v.Float64(); err == nil {
			return parsed
		}
	case string:
		if parsed, err := strconv.ParseFloat(v, 64); err == nil {
			return parsed
		}
	}
	return 0
}
