// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestASCSearchDoesNotUseSourcePathAsTitle(t *testing.T) {
	t.Parallel()
	meta := api.DuplicateSubject{Anime: true, SourcePath: `C:\private\Example.Release.2026.mkv`}
	if got := resolveASCTitle(meta); got != "" {
		t.Fatalf("source path became a search title: %q", got)
	}
	keyed := config.Config{Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ASC": {APIKey: "synthetic-key"}}}}
	result := (dupeSearcher{cfg: keyed, http: &http.Client{}}).Search(t.Context(), meta)
	if result.Disposition() != dupe.DispositionNotRun || result.Code() != dupe.NotRunMissingMetadata {
		t.Fatalf("missing title outcome = %v/%s", result.Disposition(), result.Code())
	}
}

func TestResolveASCTitleHonorsManualTitle(t *testing.T) {
	t.Parallel()

	projection := &api.TrackerReleaseProjection{DuplicateCriteria: api.TrackerDuplicateCriteria{Name: "Projected Release"}}
	manual := api.DuplicateSubject{
		Release:    api.ReleaseInfo{Title: "Automatic Release"},
		Projection: projection,
		EffectiveMetadata: api.EffectiveMetadata{
			Title:           "Manual Release",
			TitleProvenance: api.FactProvenanceManual,
		},
	}
	if got := resolveASCTitle(manual); got != "Manual Release" {
		t.Fatalf("manual ASC search title = %q", got)
	}
	manual.EffectiveMetadata = api.EffectiveMetadata{TitleProvenance: api.FactProvenanceManualEmpty}
	if got := resolveASCTitle(manual); got != "" {
		t.Fatalf("manual-empty ASC search title = %q", got)
	}
	if got := resolveASCTitle(api.DuplicateSubject{Projection: projection}); got != "Projected Release" {
		t.Fatalf("automatic ASC search title = %q", got)
	}
}

type ascTestTransport func(*http.Request) (*http.Response, error)

func (f ascTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type ascTraceLogger struct {
	api.NopLogger
	trace []string
}

func (l *ascTraceLogger) Tracef(format string, args ...any) {
	l.trace = append(l.trace, fmt.Sprintf(format, args...))
}

func TestASCSearchUsesIntegrationAPI(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		subject api.DuplicateSubject
		want    url.Values
		scope   dupe.WorkScope
		pages   int
		status  int
	}{
		{
			// ASC finds the work by any of the codes sent together.
			name: "series codes",
			subject: api.DuplicateSubject{Identity: api.ExternalIdentity{
				Category: api.CanonicalCategoryTV,
				IMDBID:   1234567,
				TMDBID:   99,
				TVDBID:   77,
			}},
			want: url.Values{
				"imdb":         {"tt1234567"},
				"tvdb":         {"77"},
				"tmdb":         {"99"},
				"categories[]": {categorySeries},
			},
			scope: dupe.WorkScopeProviderID,
			pages: 2,
		},
		{
			name:    "tmdb series",
			subject: api.DuplicateSubject{Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV, TMDBID: 99}},
			want:    url.Values{"tmdb": {"99"}, "categories[]": {categorySeries}},
			scope:   dupe.WorkScopeProviderID,
			pages:   1,
		},
		{
			name: "film codes",
			subject: api.DuplicateSubject{Identity: api.ExternalIdentity{
				Category: api.CanonicalCategoryMovie,
				TMDBID:   99,
				TVDBID:   77,
			}},
			want:  url.Values{"tmdb": {"99"}, "categories[]": {categoryMovie}},
			scope: dupe.WorkScopeProviderID,
			pages: 1,
		},
		{
			name:    "anime title",
			subject: api.DuplicateSubject{Anime: true, Release: api.ReleaseInfo{Title: "Synthetic Anime"}},
			want:    url.Values{"q": {"Synthetic Anime"}},
			scope:   dupe.WorkScopeTitle,
			pages:   1,
		},
		{
			name:    "rejected key",
			subject: api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 1234567}},
			want:    url.Values{"imdb": {"tt1234567"}},
			pages:   1,
			status:  http.StatusForbidden,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			client := &http.Client{Transport: ascTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Host != siteHost || r.URL.Path != "/api/v1/torrents" ||
					r.Header.Get("Authorization") != "Bearer synthetic-key" || r.Header.Get("Cookie") != "" {
					t.Fatalf("unexpected search request: %s %s", r.Method, r.URL.Path)
				}
				if query.Get("include") != "files" || query.Get("per_page") != "100" || query.Get("cursor") != map[bool]string{true: "", false: "next-1"}[calls == 1] {
					t.Errorf("request %d has include=%q per_page=%q cursor=%q", calls, query.Get("include"), query.Get("per_page"), query.Get("cursor"))
				}
				for _, key := range []string{"include", "per_page", "cursor"} {
					query.Del(key)
				}
				if query.Encode() != tc.want.Encode() {
					t.Errorf("request %d filters = %s, want %s", calls, query.Encode(), tc.want.Encode())
				}
				w := httptest.NewRecorder()
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					return w.Result(), nil
				}
				next := "null"
				if calls < tc.pages {
					next = fmt.Sprintf("%q", fmt.Sprintf("next-%d", calls))
				}
				_, _ = fmt.Fprintf(w, `{"data":[{"id":%d,"name":"Série Sintética","title":"Synthetic.Series.S02E03.DUAL.2160p.WEB-DL-GRP",
					"resolution":"2160p","size":1024,"num_files":2,"internal":true,
					"files":[{"path":"Synthetic.Series.S02E03.2160p.WEB-DL-GRP.mkv","size":1000},{"path":"Synthetic.nfo","size":24}]}],
					"meta":{"has_more":%t,"next_cursor":%s}}`, calls, calls < tc.pages, next)
				return w.Result(), nil
			})}
			logger := &ascTraceLogger{}
			result := (dupeSearcher{
				cfg: config.Config{
					MainSettings: config.MainSettingsConfig{DBPath: filepath.Join(t.TempDir(), "upbrr.db")},
					Trackers:     config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ASC": {APIKey: "synthetic-key"}}},
				},
				http:   client,
				logger: logger,
			}).Search(t.Context(), tc.subject)
			if len(logger.trace) != calls || slices.ContainsFunc(logger.trace, func(line string) bool { return strings.Contains(line, "synthetic-key") }) {
				t.Errorf("trace must log each request without the key: %q", logger.trace)
			}
			if tc.status != 0 {
				if result.Code() != dupe.NotRunMissingCredentials {
					t.Fatalf("rejected key outcome = %s", result.Code())
				}
				return
			}
			entries, evidence := result.Entries(), result.SearchEvidence()
			if calls != tc.pages || len(entries) != tc.pages || evidence.Pages != tc.pages || !evidence.Complete ||
				evidence.EffectiveComplete() == (tc.scope == dupe.WorkScopeTitle) || evidence.WorkScope != tc.scope {
				t.Fatalf("calls=%d entries=%d evidence=%+v outcome=%s", calls, len(entries), evidence, result.Code())
			}
			entry := entries[0]
			if entry.Name != "Synthetic.Series.S02E03.DUAL.2160p.WEB-DL-GRP" || !entry.DisplayNameOnly || entry.Res != "2160p" ||
				entry.Link != siteURL+"/torrents/1" || !entry.Internal || entry.SizeBytes != 1024 || entry.FileCount != 2 ||
				!slices.Equal(entry.Files, []string{"Synthetic.Series.S02E03.2160p.WEB-DL-GRP.mkv", "Synthetic.nfo"}) {
				t.Fatalf("unexpected duplicate entry: %+v", entry)
			}
		})
	}
}

func TestASCSearchNeedsIntegrationKey(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: ascTestTransport(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("search without a key sent %s %s", r.Method, r.URL.Path)
		return nil, errors.New("unexpected request")
	})}
	result := (dupeSearcher{http: client}).Search(t.Context(), api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 1234567}})
	if result.Code() != dupe.NotRunMissingCredentials {
		t.Fatalf("search without a key = %s", result.Code())
	}
}

func TestASCSearchPagingBoundaries(t *testing.T) {
	t.Parallel()
	keyed := config.Config{Trackers: config.TrackersConfig{Trackers: map[string]config.TrackerConfig{"ASC": {APIKey: "synthetic-key"}}}}
	subject := api.DuplicateSubject{Identity: api.ExternalIdentity{IMDBID: 1234567}}
	for _, tc := range []struct {
		name   string
		body   string
		cancel bool
	}{
		{name: "page limit", body: `{"data":[{"id":%d,"name":"Série Sintética","size":1}],"meta":{"has_more":true,"next_cursor":"next"}}`},
		{name: "canceled", cancel: true},
		{name: "no paging", body: `{"data":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			client := &http.Client{Transport: ascTestTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if tc.cancel {
					cancel()
					return nil, r.Context().Err()
				}
				w := httptest.NewRecorder()
				_, _ = w.WriteString(strings.ReplaceAll(tc.body, "%d", strconv.Itoa(calls)))
				return w.Result(), nil
			})}
			result := (dupeSearcher{cfg: keyed, http: client}).Search(ctx, subject)
			switch tc.name {
			case "page limit":
				evidence := result.SearchEvidence()
				if calls != maxSearchPages || len(result.Entries()) != maxSearchPages || evidence.Complete || len(evidence.Warnings) == 0 {
					t.Fatalf("calls=%d entries=%d evidence=%+v", calls, len(result.Entries()), evidence)
				}
			case "canceled":
				if calls != 1 || !errors.Is(result.Cause(), context.Canceled) {
					t.Fatalf("calls=%d cause=%v", calls, result.Cause())
				}
			default:
				if result.Code() != dupe.FailureResponseParse {
					t.Fatalf("a page without paging data = %s", result.Code())
				}
			}
		})
	}
}
