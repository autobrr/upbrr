// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/submission"
)

func TestSubmitASCAPI(t *testing.T) {
	t.Parallel()
	torrent := ascProtocolTorrent(t, "Synthetic Release", "", metainfo.FileInfo{Path: []string{"video.mkv"}, Length: 1})
	for _, tc := range []struct {
		name, receipt string
		status        int
		want          submission.Outcome
		download      bool
	}{
		{"created", `{"id":42,"download_url":"https://amigos-share.club/torrents/42/download?signature=synthetic"}`, http.StatusCreated, submission.Accepted, true},
		{"existing receipt", `{"id":"42"}`, http.StatusOK, submission.Accepted, false},
		{"foreign download", `{"id":42,"download_url":"https://example.invalid/torrent"}`, http.StatusCreated, submission.Accepted, false},
		{"absent id", `{"status":"pending"}`, http.StatusCreated, submission.Unknown, false},
		{"redirect", `{}`, http.StatusTemporaryRedirect, submission.Unknown, false},
		{"bad key", `{}`, http.StatusUnauthorized, submission.Rejected, false},
		{"invalid screenshot", `{"errors":{"screenshots.0":["synthetic private error"]}}`, http.StatusUnprocessableEntity, submission.Rejected, false},
		{"ambiguous validation response", `{}`, http.StatusUnprocessableEntity, submission.Unknown, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			postCount, getCount := 0, 0
			client := &http.Client{Transport: ascTestTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					getCount++
					if req.URL.Host != siteHost || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
						return nil, errors.New("unexpected download URL or credentials")
					}
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(bytes.NewReader(torrent)),
					}, nil
				}
				postCount++
				if req.Method != http.MethodPost || req.URL.Path != ascAPIUploadPath || req.URL.Host != siteHost ||
					req.Header.Get("Authorization") != "Bearer synthetic-key" || req.Header.Get("Cookie") != "" {
					return nil, errors.New("unexpected API request")
				}
				if err := req.ParseMultipartForm(1 << 20); err != nil {
					return nil, fmt.Errorf("parse mocked request: %w", err)
				}
				form := req.MultipartForm
				if len(form.File["torrent"]) != 1 || len(form.File[apiScreenshotField]) != 2 ||
					len(form.Value[apiGenreField]) != 1 || len(form.Value[screenshotField]) != 0 {
					return nil, errors.New("unexpected API payload")
				}
				headers := make(http.Header)
				if tc.status == http.StatusTemporaryRedirect {
					headers.Set("Location", "https://example.invalid/upload")
				}
				return &http.Response{
					StatusCode: tc.status,
					Header:     headers,
					Body:       io.NopCloser(strings.NewReader(tc.receipt)),
				}, nil
			})}
			files := []commonhttp.FileField{{
				FieldName: "torrent",
				FileName:  "synthetic.torrent",
				Content:   torrent,
			}}
			screens := []commonhttp.FileField{
				{FileName: "first.png", Content: []byte("first")},
				{FileName: "second.png", Content: []byte("second")},
			}
			path := filepath.Join(t.TempDir(), "registered.torrent")
			summary, err := submitASCAPI(t.Context(), client, "synthetic-key", map[string][]string{apiGenreField: {"Drama"}}, files, screens, path)
			if got := submission.OutcomeOf(err); got != tc.want {
				t.Fatalf("outcome %v != %v: %v", got, tc.want, err)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic private error") {
				t.Fatal("API error leaked the raw response")
			}
			if postCount != 1 || (getCount == 1) != tc.download || getCount > 1 {
				t.Fatalf("POSTs=%d, downloads=%d", postCount, getCount)
			}
			if tc.want == submission.Accepted {
				if summary.Uploaded != 1 || summary.UploadedTorrents[0].TorrentID != "42" {
					t.Fatalf("unexpected receipt: %+v", summary)
				}
				if (summary.UploadedTorrents[0].TorrentPath != "") != tc.download {
					t.Fatalf("unexpected registered file path: %+v", summary)
				}
				if tc.download {
					content, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(content, torrent) {
						t.Fatalf("registered file: %v", err)
					}
				}
			}
		})
	}
}
