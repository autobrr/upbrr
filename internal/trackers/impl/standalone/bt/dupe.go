// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/html"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/cookies"
	"github.com/autobrr/upbrr/internal/logging"
	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/pkg/api"
)

type dupeSearcher struct {
	cfg    config.Config
	http   *http.Client
	logger api.Logger
}

// NewDuplicateAdapter returns a duplicate-search adapter bound to one immutable dependency set.
func newDuplicateAdapter(deps dupe.Dependencies) dupe.Adapter {
	cfg := deps.BoundConfig()
	httpClient := deps.HTTPClient()
	logger := deps.Logger()
	_ = logger
	return &dupeSearcher{
		cfg:    cfg,
		http:   httpClient,
		logger: logger,
	}
}

func (h dupeSearcher) Search(ctx context.Context, meta api.DuplicateSubject) dupe.AdapterResult {
	h.logger = logging.FromContext(ctx, h.logger)

	cookies, err := loadTrackerCookies(ctx, h.cfg, "BT", trackerHost(trackerBaseURL(h.cfg, "BT", "https://brasiltracker.org"), "brasiltracker.org"))
	if err != nil {
		return dupe.NotRun(dupe.NotRunMissingCredentials, "missing valid BT cookies", nil)
	}

	imdbID := resolveBTIMDbIDText(meta)

	if imdbID == "" && !meta.Anime {
		return dupe.NotRun(dupe.NotRunMissingMetadata, "missing IMDb ID for BT dupe search", nil)
	}

	searchStr := imdbID
	workScope := dupe.WorkScopeProviderID
	if meta.Anime {
		workScope = dupe.WorkScopeTitle
		searchStr = animeSearchTitle(meta)
	}

	if searchStr == "" {
		return dupe.NotRun(dupe.NotRunMissingMetadata, "missing search term for BT dupe search", nil)
	}

	baseURL := trackerBaseURL(h.cfg, "BT", "https://brasiltracker.org")

	resp, stringBody, err := doTextGet(ctx, h.http, baseURL+"/torrents.php", url.Values{"searchstr": {searchStr}}, nil, cookies)
	if isBTLoginURL(resp.FinalURL) {
		return dupe.Failed(dupe.FailureAuthentication, "BT authentication required", nil)
	}
	if err != nil || !resp.ok() {
		return dupe.Failed(dupe.FailureRequest, "BT search request failed", err)
	}

	node, err := html.Parse(strings.NewReader(stringBody))
	if err != nil {
		return dupe.Failed(dupe.FailureResponseParse, "BT search html parse failed", err)
	}
	if hasBTLoginForm(node) {
		return dupe.Failed(dupe.FailureAuthentication, "BT authentication required", nil)
	}

	query, validURL := btResponseQuery(resp.FinalURL, "/torrents.php")
	matchesSearch := validURL && !query.Has("page") &&
		len(query["searchstr"]) == 1 && query.Get("searchstr") == searchStr

	torrentTable := findBTNodeByID(node, "torrent_table")
	if torrentTable == nil {
		return btResolved(nil, workScope, matchesSearch && btExplicitEmptySearch(node))
	}

	groups := make(map[int][]string)
	findBTGroupIDs(torrentTable, groups)

	if len(groups) == 0 {
		return btResolved(nil, workScope, false)
	}

	var foundItems []string
	var renderedGroups int

	var mu sync.Mutex
	var wg sync.WaitGroup
	var needsLogin bool
	sem := make(chan struct{}, 5)
linkLoop:
	for groupID := range groups {
		select {
		case <-ctx.Done():
			break linkLoop
		case sem <- struct{}{}:
		}

		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			defer func() { <-sem }()

			link := "torrents.php?id=" + strconv.Itoa(id)
			groupResp, groupBody, groupErr := doTextGet(ctx, h.http, baseURL+"/"+link, nil, nil, cookies)
			if isBTLoginURL(groupResp.FinalURL) {
				mu.Lock()
				needsLogin = true
				mu.Unlock()
				return
			}
			if groupErr != nil {
				if h.logger != nil {
					h.logger.Debugf("BT group link request failed for %s: %v", link, groupErr)
				}
				return
			}
			if !groupResp.ok() {
				if h.logger != nil {
					h.logger.Debugf("BT group link request returned non-success status %d for %s", groupResp.StatusCode, link)
				}
				return
			}

			groupNode, nodeErr := html.Parse(strings.NewReader(groupBody))
			if nodeErr != nil {
				if h.logger != nil {
					h.logger.Debugf("BT group link html parse failed for %s: %v", link, nodeErr)
				}
				return
			}
			if hasBTLoginForm(groupNode) {
				mu.Lock()
				needsLogin = true
				mu.Unlock()
				return
			}

			finalID, _ := btGroupLink(groupResp.FinalURL)
			if groupResp.FinalURL != "" && finalID != id {
				return
			}
			groupQuery, validURL := btResponseQuery(groupResp.FinalURL, "/torrents.php")
			var localFound []string
			rendered := processBTGroupPage(groupNode, &localFound, groups[id]...) &&
				validURL && !groupQuery.Has("page") &&
				finalID == id && btHasSignedInHeader(groupNode) && !btHasPageLinks(groupNode)

			mu.Lock()
			foundItems = append(foundItems, localFound...)
			if rendered {
				renderedGroups++
			}
			mu.Unlock()
		}(groupID)
	}
	wg.Wait()
	if needsLogin {
		return dupe.Failed(dupe.FailureAuthentication, "BT session expired during duplicate search", nil)
	}

	var entries []api.DupeEntry
	for _, item := range foundItems {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			entries = append(entries, api.DupeEntry{Name: trimmed})
		}
	}

	if err := ctx.Err(); err != nil {
		return dupe.Failed(dupe.FailureRequest, "BT search canceled", err)
	}
	complete := matchesSearch && renderedGroups == len(groups) && btSearchGroupCountMatches(node, len(groups))
	return btResolved(entries, workScope, complete)
}

func animeSearchTitle(meta api.DuplicateSubject) string {
	if meta.EffectiveMetadata.TitleProvenance.IsManual() {
		title := strings.TrimSpace(meta.EffectiveMetadata.PreferredTitle(""))
		// The shared projector fills an empty search name with the upload name.
		// An explicitly cleared title still leaves anime search ineligible.
		if title == "" || meta.Projection == nil {
			return title
		}
	}
	if meta.Projection != nil {
		return dupe.ProjectedSearchName(meta)
	}
	tvdbNameEnglish := ""
	tvdbName := ""
	if meta.ProviderMetadata.TVDB != nil {
		tvdbNameEnglish = strings.TrimSpace(meta.ProviderMetadata.TVDB.NameEnglish)
		tvdbName = meta.ProviderMetadata.TVDB.DisplayName()
	}
	tmdbTitle := ""
	tmdbOriginalTitle := ""
	if meta.ProviderMetadata.TMDB != nil {
		tmdbTitle = strings.TrimSpace(meta.ProviderMetadata.TMDB.Title)
		tmdbOriginalTitle = strings.TrimSpace(meta.ProviderMetadata.TMDB.OriginalTitle)
	}
	imdbTitle := ""
	if meta.ProviderMetadata.IMDB != nil {
		imdbTitle = strings.TrimSpace(meta.ProviderMetadata.IMDB.Title)
	}
	switch {
	case strings.TrimSpace(meta.Release.Title) != "":
		return strings.TrimSpace(meta.Release.Title)
	case tvdbNameEnglish != "":
		return tvdbNameEnglish
	case tmdbTitle != "":
		return tmdbTitle
	case imdbTitle != "":
		return imdbTitle
	case tvdbName != "":
		return tvdbName
	case tmdbOriginalTitle != "":
		return tmdbOriginalTitle
	default:
		return dupe.ProjectedSearchName(meta)
	}
}

var btSeasonRangePattern = regexp.MustCompile(`(?i)\bS[0-9]{1,4}(?:` +
	`[.\s+&–-]*S[0-9]{1,4}|` +
	`(?:[.\s]*[-–+&][.\s]*|[.\s]+(?:to|through|and)[.\s]+)[0-9]{1,3})(?:\b|E[0-9])`)

var btSeasonCoordinatePattern = regexp.MustCompile(`(?i)\bS([0-9]{1,4})(?:\b|E[0-9])`)

func btHasAmbiguousSeasonCoverage(entry api.DupeEntry) bool {
	name := strings.ReplaceAll(entry.Name, "_", ".")
	if btSeasonRangePattern.MatchString(name) {
		return true
	}
	coordinates := btSeasonCoordinatePattern.FindAllStringSubmatch(name, -1)
	for i := 1; i < len(coordinates); i++ {
		if strings.TrimLeft(coordinates[i][1], "0") != strings.TrimLeft(coordinates[0][1], "0") {
			return true
		}
	}
	return false
}

func btResolved(entries []api.DupeEntry, workScope dupe.WorkScope, complete bool) dupe.AdapterResult {
	var warnings []string
	if !complete {
		warnings = []string{"BT search pagination completeness is not evidenced"}
	} else if slices.ContainsFunc(entries, btHasAmbiguousSeasonCoverage) {
		// The evaluator cannot prove that a range's later seasons are disjoint.
		complete = false
		warnings = []string{"BT search includes a torrent with ambiguous multi-season coverage"}
	}
	return dupe.ResolvedWithSearch(entries, nil, dupe.SearchEvidence{
		Complete:  complete,
		WorkScope: workScope,
		Pages:     1,
		Scope:     "provider_group",
		Warnings:  warnings,
	})
}

// btExplicitEmptySearch requires the signed-in header and both empty-state
// markers. An omitted results table alone also occurs on unexpected pages.
func btExplicitEmptySearch(root *html.Node) bool {
	if !btSearchGroupCountMatches(root, 0) {
		return false
	}
	emptyMessage := findBTNode(root, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "h2" &&
			strings.Join(strings.Fields(extractBTText(n)), " ") == "Sua pesquisa não retornou nenhum resultado."
	})
	unexpectedGroup := findBTNode(root, func(n *html.Node) bool {
		if n.Type != html.ElementNode || n.Data != "a" {
			return false
		}
		link, err := url.Parse(commonhttp.Attr(n, "href"))
		return err == nil && (link.Path == "" || strings.TrimPrefix(link.Path, "/") == "torrents.php") &&
			link.Query().Has("id")
	})
	return emptyMessage != nil && unexpectedGroup == nil
}

func isBTLoginURL(raw string) bool {
	return btResponseEndpoint(raw, "/login.php") != nil
}

func btResponseQuery(raw, path string) (url.Values, bool) {
	u := btResponseEndpoint(raw, path)
	if u == nil {
		return nil, false
	}
	query, err := url.ParseQuery(u.RawQuery)
	return query, err == nil
}

func btResponseEndpoint(raw, path string) *url.URL {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Hostname(), siteHost) ||
		(u.Port() != "" && u.Port() != "443") || u.User != nil || u.EscapedPath() != path {
		return nil
	}
	return u
}

func resolveBTIMDbIDText(meta api.DuplicateSubject) string {
	if meta.Identity.IMDBID > 0 {
		return providerid.IMDb(meta.Identity.IMDBID).Prefixed()
	}
	return ""
}

func hasBTLoginForm(root *html.Node) bool {
	return findBTNode(root, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "input" &&
			strings.EqualFold(commonhttp.Attr(n, "type"), "password") &&
			strings.EqualFold(commonhttp.Attr(n, "name"), "password")
	}) != nil
}

func findBTNodeByID(n *html.Node, id string) *html.Node {
	if n.Type == html.ElementNode {
		for _, a := range n.Attr {
			if a.Key == "id" && a.Val == id {
				return n
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if res := findBTNodeByID(c, id); res != nil {
			return res
		}
	}
	return nil
}

func findBTGroupIDs(n *html.Node, ids map[int][]string) {
	if n.Type == html.ElementNode && n.Data == "a" {
		if id, highlights := btGroupLink(commonhttp.Attr(n, "href")); id > 0 {
			ids[id] = append(ids[id], highlights...)
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		findBTGroupIDs(c, ids)
	}
}

func btGroupLink(href string) (int, []string) {
	link, err := url.Parse(href)
	if err != nil || strings.TrimPrefix(link.Path, "/") != "torrents.php" ||
		(link.Host != "" && !strings.EqualFold(link.Hostname(), siteHost)) ||
		(link.Port() != "" && link.Port() != "443") || link.User != nil ||
		(link.Scheme != "" && link.Scheme != "https") {
		return 0, nil
	}
	query := link.Query()
	if action := query.Get("action"); action != "" && action != "view" {
		return 0, nil
	}
	if len(query["id"]) != 1 {
		return 0, nil
	}
	id, err := strconv.Atoi(query.Get("id"))
	if err != nil || id <= 0 {
		return 0, nil
	}
	return id, query["torrentid"]
}

func btHasSignedInHeader(root *html.Node) bool {
	userInfo := findBTNodeByID(root, "userinfo")
	return userInfo != nil && findBTNode(userInfo, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "a" &&
			strings.HasPrefix(strings.TrimPrefix(commonhttp.Attr(n, "href"), "/"), "logout.php?auth=")
	}) != nil
}

func btHasPageLinks(root *html.Node) bool {
	return findBTNode(root, func(n *html.Node) bool {
		if n.Type != html.ElementNode || (n.Data != "a" && n.Data != "link") {
			return false
		}
		href, err := url.Parse(commonhttp.Attr(n, "href"))
		if err != nil || (href.Path != "" && strings.TrimPrefix(href.Path, "/") != "torrents.php") {
			return false
		}
		return href.Query().Has("page") || commonhttp.Attr(n, "rel") == "next"
	}) != nil
}

var btSearchGroupCountPattern = regexp.MustCompile(`^([0-9]+) Resultados \(Showing first ([0-9]+) matches\)$`)

func btSearchGroupCountMatches(root *html.Node, groups int) bool {
	if !btHasSignedInHeader(root) || btHasPageLinks(root) {
		return false
	}
	matched := false
	for _, count := range findBTAllNodes(root, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "span" && hasBTSearchCountContainer(n)
	}) {
		rendered := strings.Join(strings.Fields(extractBTText(count)), " ")
		parts := btSearchGroupCountPattern.FindStringSubmatch(rendered)
		if len(parts) == 0 {
			continue
		}
		want := strconv.Itoa(groups)
		if parts[1] != want || parts[2] != want {
			return false
		}
		matched = true
	}
	return matched
}

func hasBTSearchCountContainer(n *html.Node) bool {
	for parent := n.Parent; parent != nil; parent = parent.Parent {
		if commonhttp.Attr(parent, "id") == "search_group_results" || hasBTClass(parent, "ft_submit") {
			return true
		}
	}
	return false
}

func processBTGroupPage(n *html.Node, foundItems *[]string, highlights ...string) bool {
	trs := findBTAllNodes(n, func(node *html.Node) bool {
		if node.Type == html.ElementNode && node.Data == "tr" {
			for _, a := range node.Attr {
				if a.Key == "id" && strings.HasPrefix(a.Val, "torrent") {
					suffix := strings.TrimPrefix(a.Val, "torrent")
					if _, err := strconv.Atoi(suffix); err == nil {
						return true
					}
				}
			}
		}
		return false
	})

	represented := 0
	seen := make(map[string]struct{}, len(trs))
	for _, tr := range trs {
		id := commonhttp.Attr(tr, "id")
		if _, duplicate := seen[id]; duplicate {
			continue
		}
		seen[id] = struct{}{}
		descLink := findBTNode(tr, func(node *html.Node) bool {
			if node.Type == html.ElementNode && node.Data == "a" {
				for _, a := range node.Attr {
					if a.Key == "onclick" && strings.Contains(a.Val, "gtoggle") {
						return true
					}
				}
			}
			return false
		})

		if descLink == nil {
			continue
		}

		descText := strings.ToLower(extractBTText(descLink))
		isDisc := false
		for _, kw := range []string{"bd25", "bd50", "bd66", "bd100", "dvd5", "dvd9", "m2ts"} {
			if strings.Contains(descText, kw) {
				isDisc = true
				break
			}
		}

		torrentID := strings.TrimPrefix(id, "torrent")

		fileDiv := findBTNodeByID(n, "files_"+torrentID)
		if fileDiv == nil {
			continue
		}

		pathDiv := findBTNode(fileDiv, func(node *html.Node) bool {
			return node.Type == html.ElementNode && node.Data == "div" && hasBTClass(node, "filelist_path")
		})
		if pathDiv != nil {
			folderName := strings.TrimSpace(strings.Trim(strings.TrimSpace(extractBTText(pathDiv)), "/"))
			if folderName != "" {
				*foundItems = append(*foundItems, folderName)
				represented++
				continue
			}
		}
		if !isDisc {
			fileTable := findBTNode(fileDiv, func(node *html.Node) bool {
				return node.Type == html.ElementNode && node.Data == "table" && hasBTClass(node, "filelist_table")
			})
			if fileTable != nil {
				before := len(*foundItems)
				rows := findBTAllNodes(fileTable, func(node *html.Node) bool {
					return node.Type == html.ElementNode && node.Data == "tr"
				})
				for _, row := range rows {
					if hasBTClass(row, "colhead_dark") {
						continue
					}
					cell := findBTNode(row, func(node *html.Node) bool {
						return node.Type == html.ElementNode && node.Data == "td"
					})
					if cell != nil {
						filename := strings.TrimSpace(extractBTText(cell))
						if filename != "" {
							*foundItems = append(*foundItems, filename)
						}
					}
				}
				// Multiple flat filenames do not establish the release identity.
				if len(*foundItems)-before == 1 {
					represented++
				}
			}
		}
	}
	for _, torrentID := range highlights {
		if _, ok := seen["torrent"+torrentID]; !ok {
			return false
		}
	}
	return len(trs) > 0 && represented == len(trs)
}

func findBTNode(n *html.Node, match func(*html.Node) bool) *html.Node {
	if match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if res := findBTNode(c, match); res != nil {
			return res
		}
	}
	return nil
}

func findBTAllNodes(n *html.Node, match func(*html.Node) bool) []*html.Node {
	var nodes []*html.Node
	if match(n) {
		nodes = append(nodes, n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		nodes = append(nodes, findBTAllNodes(c, match)...)
	}
	return nodes
}

func hasBTClass(n *html.Node, class string) bool {
	for _, a := range n.Attr {
		if a.Key == "class" {
			classes := strings.Fields(a.Val)
			if slices.Contains(classes, class) {
				return true
			}
		}
	}
	return false
}

func extractBTText(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		b.WriteString(extractBTText(c))
	}
	return b.String()
}

type responseInfo struct {
	StatusCode int
	FinalURL   string
}

func (r responseInfo) ok() bool {
	return r.StatusCode >= http.StatusOK && r.StatusCode < http.StatusMultipleChoices
}
func trackerBaseURL(_ config.Config, _ string, fallback string) string {
	return strings.TrimRight(fallback, "/")
}
func trackerHost(baseURL, fallback string) string {
	parsed, err := url.Parse(baseURL)
	if err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return fallback
}
func loadTrackerCookies(ctx context.Context, cfg config.Config, tracker, domain string) ([]*http.Cookie, error) {
	loaded, err := cookies.LoadTrackerHTTPCookies(ctx, cfg.MainSettings.DBPath, tracker, domain)
	if err != nil {
		return nil, fmt.Errorf("bt: load tracker cookies: %w", err)
	}
	return loaded, nil
}

func doTextGet(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	params url.Values,
	headers map[string]string,
	trackerCookies []*http.Cookie,
) (responseInfo, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return responseInfo{}, "", fmt.Errorf("bt: create GET request: %w", err)
	}
	if len(params) > 0 {
		req.URL.RawQuery = params.Encode()
	}
	req.Header.Set("User-Agent", "upbrr")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	commonhttp.ApplyCookies(req, trackerCookies)
	resp, err := client.Do(req)
	if err != nil {
		return responseInfo{}, "", fmt.Errorf("bt: GET request: %w", err)
	}
	defer resp.Body.Close()
	info := responseInfo{StatusCode: resp.StatusCode}
	if resp.Request != nil && resp.Request.URL != nil {
		info.FinalURL = resp.Request.URL.String()
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return info, "", fmt.Errorf("bt: read response: %w", err)
	}
	return info, string(body), nil
}
