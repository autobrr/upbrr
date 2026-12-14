// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSearchUsesReviewedAnimeCriterion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	cookieDir := filepath.Join(dir, "cookies")
	if err := os.MkdirAll(cookieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "BT.json"), []byte(`{"session":"synthetic-cookie"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	providers := api.SourceScopedMetadata{
		TMDB: &api.TMDBMetadata{Title: "Provider Signal"},
		TVDB: &api.TVDBMetadata{Aliases: []string{"Canonical Alias"}},
	}
	for _, test := range []struct {
		name      string
		anime     bool
		projected bool
		blank     bool
		effective api.EffectiveMetadata
		want      string
	}{
		{
			name:      "reviewed provider title",
			anime:     true,
			projected: true,
			want:      "Provider Signal",
		},
		{
			name:      "reviewed blank skips request",
			anime:     true,
			projected: true,
			blank:     true,
		},
		{
			name:      "manual clear skips projected upload name fallback",
			anime:     true,
			projected: true,
			effective: api.EffectiveMetadata{TitleProvenance: api.FactProvenanceManualEmpty},
		},
		{
			name:  "direct anime fallback",
			anime: true,
			want:  "Canonical Alias",
		},
		{
			name:      "anime title containing Login",
			anime:     true,
			effective: api.EffectiveMetadata{Title: "Login", TitleProvenance: api.FactProvenanceManual},
			want:      "Login",
		},
		{
			name:      "non-anime IMDb search",
			projected: true,
			want:      "tt0555002",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			meta := api.DuplicateSubject{
				Anime:             test.anime,
				Release:           api.ReleaseInfo{Title: providers.TVDB.DisplayName()},
				Identity:          api.ExternalIdentity{IMDBID: 555002},
				ProviderMetadata:  providers,
				EffectiveMetadata: test.effective,
			}
			if test.projected {
				subject := api.UploadSubject{
					Anime:             test.anime,
					ReleaseName:       meta.Release.Title,
					ProviderMetadata:  providers,
					EffectiveMetadata: test.effective,
				}
				prepared, failure := trackers.PrepareInputWithReleaseNamePolicy(
					trackers.PreparationInput{Tracker: "BT", Meta: subject}, New().ReleaseNamePolicy())
				if failure != nil {
					t.Fatal(failure)
				}
				meta.Projection = prepared.Projection
				meta.ReleaseName = prepared.Projection.DuplicateCriteria.Name
				if test.blank {
					meta.Projection.DuplicateCriteria.Name = ""
				}
			}
			var requested bool
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requested = true
				if req.Method != http.MethodGet || req.URL.Path != "/torrents.php" || req.URL.Query().Get("searchstr") != test.want {
					t.Errorf("unexpected BT search %s %s searchstr=%q", req.Method, req.URL.Path, req.URL.Query().Get("searchstr"))
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader("<html></html>")),
					Request:    req,
				}, nil
			})}
			adapter := dupeSearcher{cfg: config.Config{MainSettings: config.MainSettingsConfig{DBPath: dbPath}}, http: client}
			result := adapter.Search(t.Context(), meta)
			if test.want == "" {
				if requested || result.Code() != dupe.NotRunMissingMetadata {
					t.Fatalf("blank criterion requested=%t, code=%v", requested, result.Code())
				}
			} else if !requested || result.Code() != "" {
				t.Fatalf("search requested=%t, code=%v", requested, result.Code())
			}
		})
	}
}

func TestSearchFailsWhenAuthenticationIsRequired(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cookieDir := filepath.Join(dir, "cookies")
	if err := os.Mkdir(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "BT.json"), []byte(`{"session":"synthetic-cookie"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const login = `<form method="post" action="/login.php"><input name="username"><input type="password" name="password"></form>`
	const results = `<table id="torrent_table">
	<tr><td><a href="torrents.php?id=42">Synthetic Group A</a></td></tr>
	<tr><td><a href="torrents.php?id=43">Synthetic Group B</a></td></tr>
</table>`
	const matchingGroup = `<table><tr id="torrent42"><td><a onclick="gtoggle()">Synthetic Release</a></td></tr></table>
<div id="files_42"><table class="filelist_table"><tr><td>Example.Movie.1080p-GRP.mkv</td></tr></table></div>`
	for _, tc := range []struct {
		name     string
		page     string
		redirect bool
		status   int
	}{
		{name: "login form on results page", page: login},
		{
			name:   "forbidden login form on results page",
			page:   login,
			status: http.StatusForbidden,
		},
		{name: "redirect from results page to login", redirect: true},
		{name: "session expires during group search", page: results},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if tc.redirect && req.URL.Path == "/torrents.php" {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": {"/login.php"}},
						Body:       http.NoBody,
					}, nil
				}
				page := tc.page
				status := tc.status
				if status == 0 {
					status = http.StatusOK
				}
				switch req.URL.Query().Get("id") {
				case "42":
					page = matchingGroup
				case "43":
					page = login
				}
				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader(page)),
					Request:    req,
				}, nil
			})}
			adapter := dupeSearcher{
				cfg:  config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(dir, "upbrr.db")}},
				http: client,
			}
			meta := api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 555002}}
			if got := adapter.Search(t.Context(), meta); got.Code() != dupe.FailureAuthentication {
				t.Fatalf("search returned %q, want %q", got.Code(), dupe.FailureAuthentication)
			}
		})
	}
}

func TestProcessBTGroupPageKeepsFolderBasedPackName(t *testing.T) {
	t.Parallel()

	root, err := html.Parse(strings.NewReader(`
<table><tr id="torrent42"><td><a onclick="gtoggle()">Season Pack</a></td></tr></table>
<div id="files_42">
  <div class="filelist_path">/Example.Show.S01.1080p-GRP/</div>
  <table class="filelist_table"><tr><td>Example.Show.S01E01.1080p-GRP.mkv</td></tr></table>
</div>`))
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	var found []string
	processBTGroupPage(root, &found)
	if len(found) != 1 || found[0] != "Example.Show.S01.1080p-GRP" {
		t.Fatalf("found items = %#v", found)
	}
}

func TestSearchCompletenessRequiresExplicitAuthenticatedEmptyResults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cookieDir := filepath.Join(dir, "cookies")
	if err := os.Mkdir(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "BT.json"), []byte(`{"session":"synthetic-cookie"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	const session = `<div id="userinfo"><a href="logout.php?auth=fixture">Log out</a></div>`
	const zeroCount = `<div class="submit ft_submit"><span>0 Resultados (Showing first 0 matches)</span></div>`
	const noResults = `<div class="box pad"><h2>Sua pesquisa não retornou nenhum resultado.</h2></div>`
	for _, tc := range []struct {
		name       string
		page       string
		want       bool
		finalQuery string
	}{
		{"explicit empty result", session + zeroCount + noResults, true, ""},
		{"escaped equivalent query", session + zeroCount + noResults, true, "sort=time&searchstr=%74t0555002"},
		{"missing requested query", session + zeroCount + noResults, false, "sort=time"},
		{"changed requested query", session + zeroCount + noResults, false, "searchstr=tt0555003"},
		{"conflicting counts", session + zeroCount + noResults + `<div class="ft_submit"><span>1 Resultados (Showing first 1 matches)</span></div>`, false, ""},
		{"next-page link element", session + zeroCount + noResults + `<link rel="next" href="torrents.php?page=2">`, false, ""},
		{"no authenticated header", zeroCount + noResults, false, ""},
		{"missing result count", session + noResults, false, ""},
		{"missing empty result message", session + zeroCount, false, ""},
		{"next page links remain incomplete", session + zeroCount + noResults + `<a href="?page=2">Next</a>`, false, ""},
		{"unexpected result link remains incomplete", session + zeroCount + noResults + `<a href="torrents.php?id=42">Group</a>`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if tc.finalQuery != "" {
					req = req.Clone(req.Context())
					req.URL.RawQuery = tc.finalQuery
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(tc.page)),
					Request:    req,
				}, nil
			})}
			adapter := dupeSearcher{
				cfg:  config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(dir, "upbrr.db")}},
				http: client,
			}
			subject := api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 555002}}
			evidence := adapter.Search(t.Context(), subject).SearchEvidence()
			if got := evidence.EffectiveComplete(); got != tc.want {
				t.Fatalf("effective completeness = %t, want %t (evidence: %+v)", got, tc.want, evidence)
			}
		})
	}
}

func TestSearchCompletesOnlyExhaustedRenderedGroups(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cookieDir := filepath.Join(dir, "cookies")
	if err := os.Mkdir(cookieDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cookieDir, "BT.json"), []byte(`{"session":"synthetic-cookie"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	const signedIn = `<div id="userinfo"><a href="logout.php?auth=fixture">Log out</a></div>`
	const group42 = `<a href="torrents.php?id=42&amp;torrentid=100">Synthetic Group</a>`
	const group43 = `<a href="torrents.php?id=43">Another Synthetic Group</a>`
	const seasons = `<table>
	<tr id="torrent100"><td><a onclick="gtoggle()">Season Pack</a></td></tr>
	<tr id="torrent101"><td><a onclick="gtoggle()">Season Pack</a></td></tr>
</table>
<div id="files_100"><div class="filelist_path">/Example.Show.S02.1080p.WEB-DL-GRP/</div></div>
<div id="files_101"><div class="filelist_path">/Example.Show.S03.1080p.WEB-DL-GRP/</div></div>`
	const missingRow = `<table><tr id="torrent102"><td><a onclick="gtoggle()">Season Pack</a></td></tr></table>`

	for _, tc := range []struct {
		name             string
		count            string
		links            string
		extraHTML        string
		groupBody        string
		resultSignedOut  bool
		groupSignedOut   bool
		finalGroupURL    string
		finalSearchQuery string
		groupStatus      int
		wantCode         string
		seasonTwo        bool
		complete         bool
		blocks           bool
		entries          int
	}{
		{
			name:          "only other seasons",
			count:         "1 Resultados (Showing first 1 matches)",
			links:         group42,
			groupBody:     seasons,
			complete:      true,
			entries:       2,
			finalGroupURL: "https://brasiltracker.org:443/torrents.php?id=42",
		},
		{
			name:      "one highlighted torrent missing from an otherwise readable group",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42 + `<a href="torrents.php?id=42&amp;torrentid=102">Another torrent</a>`,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "query only highlight present",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     `<a href="?id=42&amp;torrentid=101">Another torrent</a>`,
			groupBody: seasons,
			entries:   2,
			complete:  true,
		},
		{
			name:      "query only highlight missing before a present highlight",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     `<a href="?id=42&amp;torrentid=102">Another torrent</a>` + group42,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "invalid escape in highlighted torrent ID",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42 + `<a href="torrents.php?id=42&amp;torrentid=%ZZ">Another torrent</a>`,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "four digit second season after and needs review",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.and.0002.", 1),
			seasonTwo: true,
			entries:   2,
		},
		{
			name:      "hyphenated resolution is not a second season",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01-", 1),
			seasonTwo: true,
			complete:  true,
			entries:   2,
		},
		{
			name:      "unprefixed second season after and needs review",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.and.02.", 1),
			seasonTwo: true,
			entries:   2,
		},
		{
			name:      "single season remains distinct from season two",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.", 1),
			seasonTwo: true,
			complete:  true,
			entries:   2,
		},
		{
			name:      "same season",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.", 1),
			complete:  true,
			blocks:    true,
			entries:   2,
		},
		{
			name:      "overlapping season range needs review",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01-S03.", 1),
			seasonTwo: true,
			entries:   2,
		},
		{
			name:      "season range with to needs review",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.to.S03.", 1),
			seasonTwo: true,
			entries:   2,
		},
		{
			name:      "unprefixed end season after through requires review",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, ".S02.", ".S01.through.03.", 1),
			seasonTwo: true,
			entries:   2,
		},
		{
			name:      "blank folder cannot establish completeness",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: strings.Replace(seasons, "/Example.Show.S02.1080p.WEB-DL-GRP/", "/ /", 1),
			entries:   1,
		},
		{
			name:  "blank folder falls back to the filename",
			count: "1 Resultados (Showing first 1 matches)",
			links: group42,
			groupBody: strings.Replace(seasons, "<div class=\"filelist_path\">/Example.Show.S02.1080p.WEB-DL-GRP/</div>",
				`<div class="filelist_path">/ /</div><table class="filelist_table"><tr><td>Example.Show.S02.1080p.WEB-DL-GRP.mkv</td></tr></table>`, 1),
			complete: true,
			entries:  2,
		},
		{
			name:            "otherwise readable results without sign-in",
			count:           "1 Resultados (Showing first 1 matches)",
			links:           group42,
			groupBody:       seasons,
			resultSignedOut: true,
			entries:         2,
		},
		{
			name:           "otherwise readable group without sign-in",
			count:          "1 Resultados (Showing first 1 matches)",
			links:          group42,
			groupBody:      seasons,
			groupSignedOut: true,
			entries:        2,
		},
		{
			name:          "group response ends at another group",
			count:         "1 Resultados (Showing first 1 matches)",
			links:         group42,
			groupBody:     seasons,
			finalGroupURL: "/torrents.php?id=99",
		},
		{
			name:          "group response ends at login URL",
			count:         "1 Resultados (Showing first 1 matches)",
			links:         group42,
			groupBody:     seasons,
			finalGroupURL: "/login.php",
		},
		{
			name:             "nonempty search drops requested term",
			count:            "1 Resultados (Showing first 1 matches)",
			links:            group42,
			groupBody:        seasons,
			finalSearchQuery: "sort=time",
			entries:          2,
		},
		{
			name:          "redirected group page is not the full group",
			count:         "1 Resultados (Showing first 1 matches)",
			links:         group42,
			groupBody:     seasons,
			finalGroupURL: "/torrents.php?id=42&page=2",
			entries:       2,
		},
		{
			name:           "forbidden login form fails authentication",
			count:          "1 Resultados (Showing first 1 matches)",
			links:          group42,
			groupBody:      `<form action="/login.php"><input type="password" name="password"></form>`,
			groupSignedOut: true,
			groupStatus:    http.StatusForbidden,
			wantCode:       dupe.FailureAuthentication,
		},
		{
			name:          "forbidden login redirect fails authentication",
			count:         "1 Resultados (Showing first 1 matches)",
			links:         group42,
			finalGroupURL: "/login.php",
			groupStatus:   http.StatusForbidden,
			wantCode:      dupe.FailureAuthentication,
		},
		{
			name:      "truncated count",
			count:     "2 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "aliased group IDs",
			count:     "2 Resultados (Showing first 2 matches)",
			links:     group42 + `<a href="torrents.php?id=42&amp;action=view">Alias</a>`,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "next page",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			extraHTML: `<a href="?page=2">Next</a>`,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:      "partial group response",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: seasons + missingRow,
			entries:   2,
		},
		{
			name:      "paginated group response",
			count:     "1 Resultados (Showing first 1 matches)",
			links:     group42,
			groupBody: seasons + `<a href="torrents.php?id=42&amp;page=2">Next</a>`,
			entries:   2,
		},
		{
			name:      "group request fails",
			count:     "2 Resultados (Showing first 2 matches)",
			links:     group42 + group43,
			groupBody: seasons,
			entries:   2,
		},
		{
			name:           "group returns a login page",
			count:          "1 Resultados (Showing first 1 matches)",
			links:          group42,
			groupBody:      `<form action="/login.php"><input type="password" name="password"></form>`,
			groupSignedOut: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := `<div class="submit ft_submit"><span>` + tc.count + `</span></div>` +
				`<table id="torrent_table"><tr id="search_group_results"><td></td></tr><tr><td>` + tc.links +
				`</td></tr></table>` + tc.extraHTML
			if !tc.resultSignedOut {
				results = signedIn + results
			}
			client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				page, status := results, http.StatusOK
				switch req.URL.Query().Get("id") {
				case "42":
					if tc.groupStatus != 0 {
						status = tc.groupStatus
					}
					page = tc.groupBody
					if !tc.groupSignedOut {
						page = signedIn + page
					}
					if tc.finalGroupURL != "" {
						finalURL, err := req.URL.Parse(tc.finalGroupURL)
						if err != nil {
							return nil, fmt.Errorf("parse fixture final URL: %w", err)
						}
						req = req.Clone(req.Context())
						req.URL = finalURL
					}
				case "43":
					page, status = "", http.StatusServiceUnavailable
				default:
					if tc.finalSearchQuery != "" {
						req = req.Clone(req.Context())
						req.URL.RawQuery = tc.finalSearchQuery
					}
				}
				return &http.Response{
					StatusCode: status,
					Body:       io.NopCloser(strings.NewReader(page)),
					Request:    req,
				}, nil
			})}
			searcher := dupeSearcher{
				cfg:  config.Config{MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(dir, "upbrr.db")}},
				http: client,
			}
			result := searcher.Search(t.Context(), api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 555002}})
			if tc.wantCode != "" && result.Code() != tc.wantCode {
				t.Fatalf("result code = %q, want %q", result.Code(), tc.wantCode)
			}
			entries := result.Entries()
			if len(entries) != tc.entries {
				t.Fatalf("entries = %v, want %d", entries, tc.entries)
			}
			candidates := make([]dupe.TrackerCandidate, 0, len(entries))
			for _, entry := range entries {
				candidates = append(candidates, dupe.NormalizeCandidate(entry, "BT"))
			}
			target := api.TrackerDuplicateTarget{
				Names:    []string{"Example.Show.S01.1080p.WEB-DL-GRP"},
				Category: "TV",
				Season:   1,
				Pack:     true,
			}
			if tc.seasonTwo {
				target.Names = []string{"Example.Show.S02.1080p.WEB-DL-GRP"}
				target.Season = 2
			}
			evaluation := dupe.Evaluate(target, candidates, *Profile().DupePolicy, result.SearchEvidence())
			if evaluation.Complete != tc.complete || evaluation.Blocks != tc.blocks {
				t.Fatalf("complete=%t blocks=%t, want complete=%t blocks=%t", evaluation.Complete, evaluation.Blocks, tc.complete, tc.blocks)
			}
			if !tc.blocks && evaluation.RequiresAction == tc.complete {
				t.Fatalf("requires review = %t, want %t", evaluation.RequiresAction, !tc.complete)
			}
		})
	}
}
