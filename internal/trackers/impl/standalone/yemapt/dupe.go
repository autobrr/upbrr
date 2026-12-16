// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/autobrr/upbrr/internal/providerid"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/pkg/api"
)

type searcher struct {
	client *http.Client
	key    string
	pages  int
}

func newDuplicateAdapter(deps dupe.Dependencies) dupe.Adapter {
	return searcher{deps.HTTPClient(), strings.TrimSpace(deps.TrackerConfig().APIKey), deps.MaxPages(5)}
}

type rss struct {
	XMLName xml.Name `xml:"rss"`
	Channel *struct {
		Response *struct {
			Total int `xml:"total,attr"`
		} `xml:"response"`
		Items []struct {
			Title string `xml:"title"`
			Size  int64  `xml:"size"`
			Attrs []struct {
				Name  string `xml:"name,attr"`
				Value string `xml:"value,attr"`
			} `xml:"attr"`
		} `xml:"item"`
	} `xml:"channel"`
}

func (s searcher) Search(ctx context.Context, meta api.DuplicateSubject) dupe.AdapterResult {
	if s.key == "" {
		return dupe.NotRun(dupe.NotRunMissingCredentials, "Missing API Auth Key", nil)
	}
	params := url.Values{
		"apikey": {s.key},
		"t":      {"search"},
		"limit":  {"100"},
	}
	evidence := dupe.SearchEvidence{WorkScope: dupe.WorkScopeTitle, Scope: "torznab"}
	if meta.Identity.IMDBID > 0 {
		params.Set("t", "movie")
		if meta.Identity.Category == api.CanonicalCategoryTV {
			params.Set("t", "tvsearch")
		}
		params.Set("imdbid", providerid.IMDb(meta.Identity.IMDBID).Digits())
		evidence.WorkScope = dupe.WorkScopeProviderID
	} else {
		title := strings.TrimSpace(meta.EffectiveMetadata.PreferredTitle(meta.Release.Title))
		if title == "" {
			return dupe.NotRun(dupe.NotRunMissingMetadata, "Missing title or IMDb ID", nil)
		}
		params.Set("q", title)
	}
	var hits []api.DupeEntry
	seen := map[string]bool{}
	for page := 0; page < s.pages; page++ {
		params.Set("offset", strconv.Itoa(page*100))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/openApi/torznab/api?"+params.Encode(), nil)
		if err != nil {
			return dupe.Failed(dupe.FailureRequest, "Cannot build search", nil)
		}
		resp, err := s.client.Do(req)
		if err != nil {
			return dupe.Failed(dupe.FailureRequest, "Torznab request failed", nil)
		}
		var feed rss
		err = xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&feed)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return dupe.Failed(dupe.FailureResponseStatus, "Torznab refused search", nil)
		}
		if err != nil || feed.Channel == nil {
			return dupe.Failed(dupe.FailureResponseParse, "Invalid RSS", nil)
		}
		evidence.Pages++
		before := len(hits)
		for _, item := range feed.Channel.Items {
			id := ""
			for _, attr := range item.Attrs {
				if attr.Name == "torrentid" {
					id = attr.Value
				}
			}
			if n, err := strconv.ParseInt(id, 10, 64); err != nil || n <= 0 || strings.TrimSpace(item.Title) == "" {
				return dupe.Failed(dupe.FailureResponseParse, "Invalid RSS entry", nil)
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			hits = append(hits, api.DupeEntry{
				ID:        id,
				Name:      item.Title,
				SizeBytes: item.Size,
				SizeKnown: item.Size > 0,
				Link:      detailURL + id,
			})
		}
		if feed.Channel.Response != nil {
			evidence.Complete = len(hits) >= feed.Channel.Response.Total
		} else {
			evidence.Complete = len(feed.Channel.Items) < 100
		}
		if evidence.Complete || len(hits) == before {
			break
		}
	}
	if !evidence.Complete {
		evidence.Warnings = []string{"Torznab search did not reach the final page"}
	}
	return dupe.ResolvedWithSearch(hits, nil, evidence)
}
