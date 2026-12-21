// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/connectiontest"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

const maxSearchPages = 5

type searchPage struct {
	CurrentPage int         `json:"current_page"`
	LastPage    int         `json:"last_page"`
	Rows        []searchRow `json:"data"`
}

type searchRow struct {
	ID       int           `json:"id"`
	Name     string        `json:"name"`
	Size     int64         `json:"size"`
	Internal bool          `json:"internal"`
	Badges   []searchBadge `json:"badges"`
}

type searchBadge struct {
	Kind  string `json:"kind"`
	Label string `json:"label"`
}

type dupeSearcher struct {
	cfg    config.Config
	http   *http.Client
	logger api.Logger
}

func newDuplicateAdapter(deps dupe.Dependencies) dupe.Adapter {
	return &dupeSearcher{
		cfg:    deps.BoundConfig(),
		http:   deps.HTTPClient(),
		logger: deps.Logger(),
	}
}

func (h dupeSearcher) Search(ctx context.Context, meta api.DuplicateSubject) dupe.AdapterResult {
	if h.http == nil {
		return dupe.Failed(dupe.FailureInternal, "ASC handler misconfigured: no HTTP client", nil)
	}
	if key := ascAPIKey(h.cfg); key != "" {
		h.logger = logging.FromContext(ctx, h.logger)
		return h.searchAPI(ctx, meta, key)
	}

	query, scope := resolveASCIMDb(meta), dupe.WorkScopeProviderID
	if meta.Anime {
		query, scope = resolveASCTitle(meta), dupe.WorkScopeTitle
	}
	if query == "" {
		return dupe.NotRun(dupe.NotRunMissingMetadata, "missing IMDb ID or anime title for ASC dupe search", nil)
	}
	cookies, err := loadSessionCookies(ctx, h.cfg.MainSettings.DBPath)
	if cause := ctx.Err(); cause != nil {
		return dupe.Failed(dupe.FailureRequest, "ASC search canceled", cause)
	}
	if err != nil || len(cookies) == 0 {
		return dupe.NotRun(dupe.NotRunMissingCredentials, "import a current ASC session cookie", nil)
	}

	evidence := dupe.SearchEvidence{WorkScope: scope, Scope: "broad_work_query"}
	var entries []api.DupeEntry
	seen := make(map[int]bool)
	lastPage := 0
	for page := 1; page <= maxSearchPages; page++ {
		result, failure := readSearchPage(ctx, h.http, cookies, query, page)
		if cause := ctx.Err(); cause != nil {
			return dupe.Failed(dupe.FailureRequest, "ASC search canceled", cause)
		}
		switch failure.Code {
		case "":
		case "authentication_required":
			return dupe.NotRun(dupe.NotRunMissingCredentials, failure.Message, nil)
		case "unexpected_response":
			return dupe.Failed(dupe.FailureResponseParse, failure.Message, nil)
		default:
			return dupe.Failed(dupe.FailureRequest, failure.Message, nil)
		}
		if page > 1 && result.LastPage != lastPage {
			return dupe.Failed(dupe.FailureResponseParse, "ASC pagination changed during search", nil)
		}
		lastPage = result.LastPage
		for _, row := range result.Rows {
			if seen[row.ID] {
				return dupe.Failed(dupe.FailureResponseParse, "ASC search repeated a torrent", nil)
			}
			seen[row.ID] = true
			entries = append(entries, row.entry())
		}
		evidence.Pages = page
		if page == lastPage {
			evidence.Complete = true
			break
		}
	}
	if !evidence.Complete {
		evidence.Warnings = []string{"ASC search reached its page limit"}
	}
	return dupe.ResolvedWithSearch(entries, nil, evidence)
}

const (
	apiSearchPath    = "/api/v1/torrents"
	apiSearchPerPage = "100"
	maxAPIPageBytes  = 16 << 20
)

type apiSearchPage struct {
	Rows []apiSearchRow `json:"data"`
	Meta struct {
		HasMore    bool   `json:"has_more"`
		NextCursor string `json:"next_cursor"`
	} `json:"meta"`
}

type apiSearchRow struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Title      string `json:"title"`
	Resolution string `json:"resolution"`
	Size       int64  `json:"size"`
	NumFiles   int    `json:"num_files"`
	Internal   bool   `json:"internal"`
	Files      []struct {
		Path string `json:"path"`
	} `json:"files"`
}

func ascAPIKey(cfg config.Config) string {
	for name, entry := range cfg.Trackers.Trackers {
		if strings.EqualFold(strings.TrimSpace(name), sourceFlag) {
			return strings.TrimSpace(entry.APIKey)
		}
	}
	return ""
}

// searchAPI lists the work's torrents with their file lists. The site's display
// names are localized titles, so the files carry the release identity.
func (h dupeSearcher) searchAPI(ctx context.Context, meta api.DuplicateSubject, key string) dupe.AdapterResult {
	params, scope := apiSearchParams(meta)
	if params == nil {
		return dupe.NotRun(dupe.NotRunMissingMetadata, "missing IMDb ID, TMDB ID or anime title for ASC dupe search", nil)
	}
	params.Set("include", "files")
	params.Set("per_page", apiSearchPerPage)

	evidence := dupe.SearchEvidence{WorkScope: scope, Scope: "broad_work_query"}
	var entries []api.DupeEntry
	seen := make(map[int]bool)
	for page := 1; page <= maxSearchPages; page++ {
		result, failure, ok := h.readAPIPage(ctx, key, params, page)
		if cause := ctx.Err(); cause != nil {
			return dupe.Failed(dupe.FailureRequest, "ASC search canceled", cause)
		}
		if !ok {
			return failure
		}
		for _, row := range result.Rows {
			if seen[row.ID] {
				return dupe.Failed(dupe.FailureResponseParse, "ASC search repeated a torrent", nil)
			}
			seen[row.ID] = true
			entries = append(entries, row.entry())
		}
		evidence.Pages = page
		if !result.Meta.HasMore {
			evidence.Complete = true
			break
		}
		if result.Meta.NextCursor == "" {
			return dupe.Failed(dupe.FailureResponseParse, "ASC search has more results without a cursor", nil)
		}
		params.Set("cursor", result.Meta.NextCursor)
	}
	if !evidence.Complete {
		evidence.Warnings = []string{"ASC search reached its page limit"}
	}
	return dupe.ResolvedWithSearch(entries, nil, evidence)
}

// apiSearchParams sends every known code: ASC finds the work by any of them.
func apiSearchParams(meta api.DuplicateSubject) (url.Values, dupe.WorkScope) {
	params := url.Values{}
	if imdbID := resolveASCIMDb(meta); imdbID != "" {
		params.Set("imdb", imdbID)
	}
	category := ""
	switch meta.Identity.Category {
	case api.CanonicalCategoryMovie:
		category = categoryMovie
	case api.CanonicalCategoryTV:
		category = categorySeries
		if meta.Identity.TVDBID > 0 {
			params.Set("tvdb", strconv.Itoa(meta.Identity.TVDBID))
		}
	case api.CanonicalCategoryUnknown:
	}
	if meta.Identity.TMDBID > 0 && category != "" {
		// TMDB numbers films and series apart, so the category keeps the other kind out.
		params.Set("tmdb", strconv.Itoa(meta.Identity.TMDBID))
		params.Set("categories[]", category)
	}
	if len(params) > 0 {
		return params, dupe.WorkScopeProviderID
	}
	if title := resolveASCTitle(meta); meta.Anime && title != "" {
		return url.Values{"q": {title}}, dupe.WorkScopeTitle
	}
	return nil, ""
}

func (h dupeSearcher) readAPIPage(ctx context.Context, key string, params url.Values, page int) (apiSearchPage, dupe.AdapterResult, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, siteURL+apiSearchPath+"?"+params.Encode(), nil)
	if err != nil {
		return apiSearchPage{}, dupe.Failed(dupe.FailureRequest, "ASC search request could not be built", nil), false
	}
	req.Header = apiHeaders(key)
	dupe.TraceSearchRequest(h.logger, "ASC", req.Method, apiSearchPath, map[string]any{
		"imdb":         params.Get("imdb"),
		"tvdb":         params.Get("tvdb"),
		"tmdb":         params.Get("tmdb"),
		"categories[]": params["categories[]"],
		"q":            params.Get("q"),
		"include":      params.Get("include"),
		"per_page":     params.Get("per_page"),
		"page":         page,
		"continuation": params.Get("cursor") != "",
	})
	client := *h.http
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return apiSearchPage{}, dupe.Failed(dupe.FailureRequest, "ASC search request failed", err), false
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return apiSearchPage{}, dupe.NotRun(dupe.NotRunMissingCredentials,
			"ASC refused the integration key. Check it and its requirements under Configurações > Integrações.", nil), false
	default:
		return apiSearchPage{}, dupe.Failed(dupe.FailureResponseStatus, fmt.Sprintf("ASC search returned HTTP %d", resp.StatusCode), nil), false
	}
	var result apiSearchPage
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIPageBytes+1))
	if err != nil {
		return apiSearchPage{}, dupe.Failed(dupe.FailureRequest, "ASC search response could not be read", err), false
	}
	if len(body) > maxAPIPageBytes || json.Unmarshal(body, &result) != nil || result.Rows == nil {
		return apiSearchPage{}, dupe.Failed(dupe.FailureResponseParse, "ASC search returned an unexpected response", nil), false
	}
	for _, row := range result.Rows {
		if row.ID <= 0 || strings.TrimSpace(row.Name) == "" || row.Size < 0 {
			return apiSearchPage{}, dupe.Failed(dupe.FailureResponseParse, "ASC search returned an unexpected response", nil), false
		}
	}
	return result, dupe.AdapterResult{}, true
}

func (row apiSearchRow) entry() api.DupeEntry {
	id := strconv.Itoa(row.ID)
	// The title is the release file's name with the site's language words added,
	// so it describes the release without being its exact name.
	name := strings.TrimSpace(row.Title)
	if name == "" {
		name = strings.TrimSpace(row.Name)
	}
	files := make([]string, 0, len(row.Files))
	for _, file := range row.Files {
		if path := strings.TrimSpace(file.Path); path != "" {
			files = append(files, path)
		}
	}
	return api.DupeEntry{
		ID:              id,
		Name:            name,
		DisplayNameOnly: true,
		Link:            siteURL + "/torrents/" + id,
		SizeBytes:       row.Size,
		SizeKnown:       row.Size > 0,
		Files:           files,
		FileCount:       row.NumFiles,
		Internal:        row.Internal,
		Res:             normalizeResolution(row.Resolution),
	}
}

func readSearchPage(ctx context.Context, client *http.Client, cookies map[string]string, query string, page int) (searchPage, api.ConnectionTestResult) {
	data, failure := readPageData(ctx, client, cookies, buildASCSearchURL(query, page))
	if failure.Code != "" {
		return searchPage{}, failure
	}
	var payload struct {
		Props struct {
			Torrents searchPage `json:"torrents"`
		} `json:"props"`
	}
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return searchPage{}, connectiontest.UnexpectedResponse()
	}
	result := payload.Props.Torrents
	if result.CurrentPage != page || result.LastPage < page || result.Rows == nil ||
		(len(result.Rows) == 0 && page < result.LastPage) {
		return searchPage{}, connectiontest.UnexpectedResponse()
	}
	for _, row := range result.Rows {
		if row.ID <= 0 || strings.TrimSpace(row.Name) == "" || row.Size < 0 {
			return searchPage{}, connectiontest.UnexpectedResponse()
		}
	}
	return result, api.ConnectionTestResult{}
}

func buildASCSearchURL(query string, page int) string {
	values := url.Values{"q": {query}}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	return siteURL + "/torrents?" + values.Encode()
}

func (row searchRow) entry() api.DupeEntry {
	id := strconv.Itoa(row.ID)
	resolution, conflicts := resolutionBadge(row.Badges)
	return api.DupeEntry{
		ID:                  id,
		Name:                strings.TrimSpace(row.Name),
		DisplayNameOnly:     true,
		Link:                siteURL + "/torrents/" + id,
		SizeBytes:           row.Size,
		SizeKnown:           row.Size > 0,
		Internal:            row.Internal,
		Res:                 resolution,
		ResolutionConflicts: conflicts,
	}
}

func resolutionBadge(badges []searchBadge) (string, []string) {
	var resolutions []string
	for _, badge := range badges {
		if badge.Kind != "resolution" {
			continue
		}
		label := normalizeResolution(badge.Label)
		if label == "" {
			continue
		}
		if !slices.Contains(resolutions, label) {
			resolutions = append(resolutions, label)
		}
	}
	switch len(resolutions) {
	case 0:
		return "", nil
	case 1:
		return resolutions[0], nil
	default:
		slices.Sort(resolutions)
		return "", resolutions
	}
}

func normalizeResolution(label string) string {
	label = strings.ToLower(strings.TrimSpace(label))
	switch label {
	case "4k":
		return "2160p"
	case "2160p", "1080p", "1080i", "720p", "576p", "576i", "480p", "480i":
		return label
	default:
		return ""
	}
}

func resolveASCIMDb(meta api.DuplicateSubject) string {
	if meta.Identity.IMDBID > 0 {
		return providerid.IMDb(meta.Identity.IMDBID).Prefixed()
	}
	return ""
}

func resolveASCTitle(meta api.DuplicateSubject) string {
	title := strings.TrimSpace(meta.Release.Title)
	if title == "" && meta.Projection != nil {
		title = dupe.ProjectedSearchName(meta)
	}
	if title == "" {
		title = strings.TrimSpace(meta.ReleaseName)
	}
	return meta.EffectiveMetadata.PreferredTitle(title)
}
