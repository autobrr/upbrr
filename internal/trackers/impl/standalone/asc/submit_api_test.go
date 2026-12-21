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
	"time"

	"github.com/autobrr/go-torrent/bencode"
	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/submission"
)

func TestSubmitASCAPI(t *testing.T) {
	t.Parallel()
	torrent := ascProtocolTorrent(t, "Synthetic Release", "", metainfo.FileInfo{Path: []string{"video.mkv"}, Length: 1})
	for _, tc := range []struct {
		name, receipt  string
		status         int
		want           submission.Outcome
		downloadStatus int
	}{
		{"created", `{"id":42,"download_url":"https://amigos-share.club/torrents/42/download?signature=synthetic"}`, http.StatusCreated, submission.Accepted, http.StatusOK},
		{"download failed", `{"id":42,"download_url":"https://amigos-share.club/torrents/42/download?signature=synthetic"}`, http.StatusCreated, submission.Accepted, http.StatusNotFound},
		{"existing receipt", `{"id":"42"}`, http.StatusOK, submission.Accepted, 0},
		{"foreign download", `{"id":42,"download_url":"https://example.invalid/torrent"}`, http.StatusCreated, submission.Accepted, 0},
		{"absent id", `{"status":"pending"}`, http.StatusCreated, submission.Unknown, 0},
		{"redirect", `{}`, http.StatusTemporaryRedirect, submission.Unknown, 0},
		{"bad key", `{}`, http.StatusUnauthorized, submission.Rejected, 0},
		{"invalid screenshot", `{"errors":{"screenshots.0":["synthetic private error"]}}`, http.StatusUnprocessableEntity, submission.Rejected, 0},
		{"ambiguous validation response", `{}`, http.StatusUnprocessableEntity, submission.Unknown, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			postCount, getCount := 0, 0
			var downloadStartedAt time.Time
			client := &http.Client{Transport: ascTestTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodGet {
					getCount++
					downloadStartedAt = time.Now()
					if req.URL.Host != siteHost || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
						return nil, errors.New("unexpected download URL or credentials")
					}
					return &http.Response{
						StatusCode: tc.downloadStatus,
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
					len(form.Value["imdb_id"]) != 1 {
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
			summary, err := submitASCAPI(t.Context(), client, "synthetic-key", map[string][]string{"imdb_id": {"tt1234567"}}, files, screens, path)
			if got := submission.OutcomeOf(err); got != tc.want {
				t.Fatalf("outcome %v != %v: %v", got, tc.want, err)
			}
			if err != nil && strings.Contains(err.Error(), "synthetic private error") {
				t.Fatal("API error leaked the raw response")
			}
			if postCount != 1 || (getCount == 1) != (tc.downloadStatus != 0) || getCount > 1 {
				t.Fatalf("POSTs=%d, downloads=%d", postCount, getCount)
			}
			if tc.want == submission.Accepted {
				if summary.Uploaded != 1 || summary.UploadedTorrents[0].TorrentID != "42" {
					t.Fatalf("unexpected receipt: %+v", summary)
				}
				if summary.AcceptedAt.IsZero() || (!downloadStartedAt.IsZero() && summary.AcceptedAt.After(downloadStartedAt)) {
					t.Fatalf("acceptance time %v should be recorded before download %v", summary.AcceptedAt, downloadStartedAt)
				}
				downloaded := tc.downloadStatus == http.StatusOK
				if (summary.UploadedTorrents[0].TorrentPath != "") != downloaded {
					t.Fatalf("unexpected registered file path: %+v", summary)
				}
				if downloaded {
					content, err := os.ReadFile(path)
					if err != nil || !bytes.Equal(content, torrent) {
						t.Fatalf("registered file: %v", err)
					}
				}
			}
		})
	}
}

func ascProtocolTorrent(t *testing.T, root, source string, files ...metainfo.FileInfo) []byte {
	t.Helper()
	info := metainfo.Info{
		Name:        root,
		Source:      source,
		PieceLength: 4,
		Pieces:      make([]byte, metainfo.HashSize),
		Files:       files,
	}
	if len(files) == 0 {
		info.Length = 2
	}
	encoded, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	if err := (&metainfo.MetaInfo{InfoBytes: encoded}).Write(&payload); err != nil {
		t.Fatal(err)
	}
	return payload.Bytes()
}
