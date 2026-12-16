// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/dupe"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

const sample = "d4:infod6:lengthi1e4:name1:x12:piece lengthi16384e6:pieces20:01234567890123456789ee"

type transport func(*http.Request) string

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(f(req))),
		Header:     make(http.Header),
	}, nil
}

func TestUploadAndLookup(t *testing.T) {
	digest, err := piecesHash([]byte(sample))
	if err != nil || digest != "74d55b7a5cd178ebdf4548f18aaf618628bf9e6c" {
		t.Fatalf("digest %s: %v", digest, err)
	}
	for _, mode := range []string{"duplicate", "accepted", "rejected", "pending", "key error", "invalid torrent", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			state := upload{
				key:      "example",
				artifact: filepath.Join(t.TempDir(), "registered.torrent"),
				digest:   digest,
				torrent:  []byte(sample),
				fields:   map[string]string{"showName": "Example"},
			}
			uploads := 0
			client := &http.Client{Transport: transport(func(r *http.Request) string {
				if r.Method == http.MethodPost && r.Header.Get("Authorization") != "example" {
					t.Error("missing authorization")
				}
				switch r.URL.Path {
				case "/openApi/torrent/fetchTorrentIdWithPiecesHash.json":
					body, _ := io.ReadAll(r.Body)
					if !bytes.Contains(body, []byte(digest)) {
						t.Error("wrong piece hash")
					}
					if mode == "duplicate" {
						return fmt.Sprintf(`{"success":true,"data":{"%s":42}}`, digest)
					}
					return `{"success":true,"data":{}}`
				case "/openApi/torrent/uploadTorrent.json":
					uploads++
					if err := r.ParseMultipartForm(1024); err != nil {
						t.Fatal(err)
					}
					f, _, err := r.FormFile("file")
					if err != nil {
						t.Fatal(err)
					}
					defer f.Close()
					raw, _ := io.ReadAll(f)
					if string(raw) != sample || r.FormValue("showName") != "Example" {
						t.Error("invalid multipart")
					}
					if mode == "rejected" {
						return `{"success":false,"errorCode":2401,"errorMessage":"private"}`
					}
					if mode == "unknown" {
						return "invalid"
					}
					return `{"success":true,"data":42}`
				case "/openApi/torrent/generateDownloadKey.json":
					if r.URL.Query().Get("id") != "42" {
						t.Error("wrong id")
					}
					if mode == "pending" {
						return `{"success":false}`
					}
					if mode == "key error" {
						return `{"success":false,"errorCode":2401}`
					}
					return `{"success":true,"data":"+/="}`
				case "/api/torrent/download1":
					if r.Header.Get("Authorization") != "" || r.URL.Query().Get("token") != "+/=" || r.Method != http.MethodGet {
						t.Error("bad download authorization")
					}
					if mode == "invalid torrent" {
						return "invalid"
					}
					return sample
				default:
					t.Fatal("unexpected endpoint")
					return ""
				}
			})}
			summary, err := state.submit(t.Context(), client)
			if mode == "duplicate" {
				if uploads != 0 || submission.OutcomeOf(err) != submission.NotSent {
					t.Fatal("duplicate submitted")
				}
				return
			}
			if uploads != 1 {
				t.Fatal("submission count")
			}
			if mode == "rejected" || mode == "unknown" {
				want := submission.Rejected
				if mode == "unknown" {
					want = submission.Unknown
				}
				if submission.OutcomeOf(err) != want || strings.Contains(err.Error(), "private") {
					t.Fatal("unsafe outcome")
				}
				return
			}
			if err != nil || summary.Uploaded != 1 || summary.UploadedTorrents[0].TorrentID != "42" {
				t.Fatalf("result: %+v %v", summary, err)
			}
			if summary.PendingPublication != (mode == "pending") || summary.UploadedTorrents[0].TorrentURL != detailURL+"42" {
				t.Fatalf("unexpected publication state or detail link: %+v", summary)
			}
			if mode == "accepted" {
				raw, err := os.ReadFile(state.artifact)
				if err != nil || string(raw) != sample {
					t.Fatal("missing registered torrent")
				}
			} else if summary.UploadedTorrents[0].TorrentPath != "" {
				t.Fatal("unavailable download returned an artifact")
			}
		})
	}
}

func TestDryRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "example.torrent")
	if err := os.WriteFile(path, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	input := trackers.PreparationInput{
		Intent:        trackers.PreparationIntentDryRun,
		Tracker:       tracker,
		TrackerConfig: config.TrackerConfig{APIKey: "example", Anon: true},
		Meta: api.UploadSubject{
			TorrentPath: path,
			Identity:    api.ExternalIdentity{Category: api.CanonicalCategoryTV, IMDBID: 111161},
			SeasonInt:   1,
			Release:     api.ReleaseInfo{Title: "Example", Resolution: "1080p"},
		},
		Projection: &api.TrackerReleaseProjection{
			Readiness:         api.ReadinessStatusReady,
			UploadReady:       true,
			UploadReleaseName: "Example.S01.1080p",
		},
	}
	plan, fail := trackers.PrepareAdapter(t.Context(), input, nil, prepareUpload)
	if fail != nil {
		t.Fatal(fail)
	}
	fields := plan.DryRun().Payload
	for k, v := range map[string]string{
		"categoryId":          "5",
		"imdb":                "0111161",
		"season":              "1",
		"standard":            "4",
		"uploadUserAnonymous": "y",
		"showName":            "Example.S01.1080p",
	} {
		if fields[k] != v {
			t.Errorf("wrong field %s", k)
		}
	}
	if _, err := plan.Submit(t.Context()); err == nil {
		t.Error("dry run can submit")
	}
}

func TestDupeSearch(t *testing.T) {
	client := &http.Client{Transport: transport(func(r *http.Request) string {
		q := r.URL.Query()
		if q.Get("apikey") != "sample" || q.Get("t") != "tvsearch" || q.Get("imdbid") != "0111161" {
			t.Error("incorrect query")
		}
		return `<rss xmlns:torznab="http://torznab.com/schemas/2015/feed"><channel><item><title>Example</title><size>12</size><torznab:attr name="torrentid" value="7"/></item></channel></rss>`
	})}
	adapter := newDuplicateAdapter(dupe.NewDependencies(tracker, config.TrackerConfig{APIKey: "sample"}, "", client, nil))
	result := adapter.Search(t.Context(), api.DuplicateSubject{Identity: api.ExternalIdentity{Category: api.CanonicalCategoryTV, IMDBID: 111161}})
	if len(result.Entries()) != 1 || result.Entries()[0].Link != detailURL+"7" || !result.SearchEvidence().Complete {
		t.Fatal("missing match")
	}
}

func TestSeasonAndMediaInfo(t *testing.T) {
	for _, tc := range []struct {
		season      int
		label, want string
	}{
		{0, "", ""}, {0, "S00", "0"}, {2, "S02", "2"}, {-1, "", ""},
	} {
		meta := api.UploadSubject{
			SeasonInt: tc.season,
			SeasonStr: tc.label,
			Identity:  api.ExternalIdentity{Category: api.CanonicalCategoryTV, IMDBID: 111161},
		}
		fields, err := payload(meta, "Example", "sample media", false)
		if err != nil || fields["season"] != tc.want || fields["mediaInfo"] != "sample media" {
			t.Errorf("season %d %q: %v, %v", tc.season, tc.label, fields, err)
		}
	}
}

func TestFinalizedTechnicalFields(t *testing.T) {
	for _, tc := range []struct{ resolution, audio, standard, codec string }{
		{"480p", "AAC 2.0", "5", "1"},
		{"480i", "DTS-HD MA 5.1", "5", "4"},
		{"576i", "Dual-Audio DD+ 5.1 Atmos", "5", "5"},
		{"576p", "Dubbed DD EX 5.1", "5", "2"},
		{"1080p", "TrueHD 7.1 Atmos", "4", "7"},
		{"2160p", "DTS-HD HRA 5.1", "7", ""},
		{"", "", "", ""},
	} {
		fields, err := payload(api.UploadSubject{Release: api.ReleaseInfo{Resolution: tc.resolution}, Audio: tc.audio}, "Example", "", false)
		if err != nil || fields["standard"] != tc.standard || fields["audiocodec"] != tc.codec {
			t.Errorf("%+v: %v, %v", tc, fields, err)
		}
	}
}

func TestTitleValidation(t *testing.T) {
	for _, tc := range []struct {
		title, sub string
		valid      bool
	}{
		{"Example", "", true},
		{"Example\nPart 2", "", false},
		{strings.Repeat("a", 512), "", true},
		{strings.Repeat("a", 513), "", false},
		{"Example", strings.Repeat("a", 513), false},
		{"Example", strings.Repeat("🎥", 257), false},
	} {
		subject := api.TrackerValidationSubject{
			FinalizedUploadName: tc.title,
			ReleaseName:         "Original",
			Release:             api.ReleaseInfo{Title: tc.sub},
			Identity:            api.ExternalIdentity{Category: api.CanonicalCategoryMovie, IMDBID: 111161},
		}
		failures, err := validationPolicy().Check(t.Context(), subject, nil)
		if err != nil || (len(failures) == 0) != tc.valid {
			t.Errorf("validation for lengths %d/%d: %v, %v", len(tc.title), len(tc.sub), failures, err)
		}
		_, err = payload(api.UploadSubject{Release: subject.Release}, tc.title, "", false)
		if (err == nil) != tc.valid {
			t.Errorf("payload for lengths %d/%d: %v", len(tc.title), len(tc.sub), err)
		}
	}
}
