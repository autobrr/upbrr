// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // The tracker indexes BitTorrent v1 pieces with SHA-1.
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/autobrr/go-torrent/bencode"
	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/internal/trackers"
	"github.com/autobrr/upbrr/internal/trackers/impl/commonhttp"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
	"github.com/autobrr/upbrr/internal/trackers/submission"
	"github.com/autobrr/upbrr/pkg/api"
)

type upload struct {
	key, artifact, digest string
	torrent               []byte
	fields                map[string]string
}

func piecesHash(raw []byte) (string, error) {
	meta, err := metainfo.Load(bytes.NewReader(raw))
	if err != nil {
		return "", errors.New("invalid torrent")
	}
	info, err := meta.UnmarshalInfo()
	if err != nil || len(info.Pieces) == 0 || len(info.Pieces)%sha1.Size != 0 {
		return "", errors.New("missing v1 torrent pieces")
	}
	// YemaPT hashes the bencoded byte string including its length prefix.
	encoded, err := bencode.Marshal(info.Pieces)
	if err != nil {
		return "", fmt.Errorf("encode torrent pieces: %w", err)
	}
	sum := sha1.Sum(encoded) //nolint:gosec // Protocol identifier only.
	return hex.EncodeToString(sum[:]), nil
}

func prepareUpload(ctx context.Context, req trackers.PreparationInput) (trackers.PreparedOperation, error) {
	var empty trackers.PreparedOperation
	if err := standalone.ValidatePreparation(ctx, req, validationPolicy()); err != nil {
		return empty, fmt.Errorf("YemaPT validate preparation: %w", err)
	}
	key := strings.TrimSpace(req.TrackerConfig.APIKey)
	if key == "" {
		return empty, errors.New("missing API Auth Key")
	}
	title, err := req.ReviewedUploadName()
	if err != nil {
		return empty, fmt.Errorf("YemaPT resolve reviewed title: %w", err)
	}
	path, err := trackers.PreparedUploadTorrentPath(req.Meta)
	if err != nil {
		return empty, fmt.Errorf("YemaPT resolve torrent path: %w", err)
	}
	raw, err := trackers.ReadRegisteredTorrent(path)
	if err != nil {
		return empty, fmt.Errorf("YemaPT read prepared torrent: %w", err)
	}
	digest, err := piecesHash(raw)
	if err != nil {
		return empty, fmt.Errorf("YemaPT hash pieces: %w", err)
	}
	fields, err := payload(req.Meta, title, mediaInfo(req.Meta), req.TrackerConfig.Anon)
	if err != nil {
		return empty, fmt.Errorf("YemaPT prepare fields: %w", err)
	}
	preview := standalone.BuildPreview(standalone.PreviewSpec{
		Tracker:          tracker,
		ReleaseName:      title,
		DescriptionGroup: "yemapt",
		Description:      fields["longDesc"],
		Endpoint:         uploadURL,
		Payload:          fields,
		Files: []api.TrackerDryRunFile{{
			Field:   "file",
			Path:    path,
			Present: true,
		}},
	})
	if req.Intent != trackers.PreparationIntentUpload {
		return trackers.NewPreparedOperation(preview, nil, nil), nil
	}
	artifact, err := trackers.ResolveTrackerTorrentArtifactPath(req.Meta, req.Runtime.DBPath, tracker)
	if err != nil {
		return empty, fmt.Errorf("YemaPT resolve registered torrent path: %w", err)
	}
	state := upload{
		key:      key,
		torrent:  raw,
		digest:   digest,
		fields:   fields,
		artifact: artifact,
	}
	return trackers.NewPreparedOperation(preview, func(ctx context.Context) (api.UploadSummary, error) {
		client := &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		return state.submit(ctx, client)
	}, nil), nil
}

type envelope[T any] struct {
	Success   *bool
	Data      T
	ErrorCode int
}

type requestError int

func (code requestError) Error() string {
	return fmt.Sprintf("YemaPT rejected request (code %d)", int(code))
}

func post[T any](ctx context.Context, client *http.Client, endpoint, key, contentType string, body []byte) (T, error) {
	var zero T
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return zero, errors.New("invalid YemaPT request")
	}
	req.Header.Set("Authorization", key)
	req.Header.Set("User-Agent", "upbrr")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := client.Do(req)
	if err != nil {
		return zero, errors.New("YemaPT request failed")
	}
	defer response.Body.Close()
	var result envelope[T]
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result) != nil || result.Success == nil {
		return zero, fmt.Errorf("invalid YemaPT response (HTTP %d)", response.StatusCode)
	}
	if !*result.Success {
		return zero, submission.NewError(submission.Rejected, requestError(result.ErrorCode))
	}
	return result.Data, nil
}

func (u upload) submit(ctx context.Context, client *http.Client) (api.UploadSummary, error) {
	var empty api.UploadSummary
	query, err := json.Marshal(map[string][]string{"piecesHashList": {u.digest}})
	if err != nil {
		return empty, submission.NewError(submission.NotSent, err)
	}
	matches, err := post[map[string]int64](ctx, client, torrentAPI+"fetchTorrentIdWithPiecesHash.json", u.key, "application/json", query)
	if err != nil || matches == nil {
		return empty, submission.NewError(submission.NotSent, errors.New("YemaPT piece lookup failed"))
	}
	if _, exists := matches[u.digest]; exists {
		return empty, submission.NewError(submission.NotSent, errors.New("YemaPT already has identical pieces"))
	}
	body, kind, err := commonhttp.BuildMultipartPayload(u.fields, []commonhttp.FileField{{
		FieldName:   "file",
		FileName:    "release.torrent",
		ContentType: "application/x-bittorrent",
		Content:     u.torrent,
	}})
	if err != nil {
		return empty, submission.NewError(submission.NotSent, err)
	}
	id, err := post[int64](ctx, client, uploadURL, u.key, kind, body)
	if err != nil {
		return empty, err
	}
	if id <= 0 {
		return empty, errors.New("YemaPT upload status unknown: no torrent ID")
	}
	accepted := time.Now()
	tid := strconv.FormatInt(id, 10)
	item := api.UploadedTorrent{
		Tracker:    tracker,
		TorrentID:  tid,
		TorrentURL: detailURL + tid,
	}
	// A pending review can delay download. Never retry an accepted upload.
	downloadErr := u.download(ctx, client, tid)
	if downloadErr == nil {
		item.TorrentPath = u.artifact
	}
	// Only an uncoded refusal of the download key indicates a possible delay.
	// Keep explicit errors and invalid registered torrents visible as failures.
	code, refused := errors.AsType[requestError](downloadErr)
	return api.UploadSummary{
		PendingPublication: refused && code == 0,
		AcceptedAt:         accepted,
		Uploaded:           1,
		UploadedTorrents:   []api.UploadedTorrent{item},
	}, nil
}

func (u upload) download(ctx context.Context, client *http.Client, id string) error {
	token, err := post[string](ctx, client, torrentAPI+"generateDownloadKey.json?id="+id, u.key, "", nil)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("download unavailable")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/torrent/download1?token="+url.QueryEscape(token), nil)
	if err != nil {
		return errors.New("invalid download request")
	}
	if err := trackers.DownloadMatchingRegisteredTorrent(ctx, client, req, u.artifact, u.torrent); err != nil {
		return errors.New("YemaPT registered torrent unavailable")
	}
	return nil
}
