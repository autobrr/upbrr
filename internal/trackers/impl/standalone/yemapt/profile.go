// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"github.com/autobrr/upbrr/internal/trackers"
	authcontract "github.com/autobrr/upbrr/internal/trackers/auth/contract"
	"github.com/autobrr/upbrr/internal/trackers/impl/standalone"
)

const (
	tracker    = "YEMAPT"
	baseURL    = "https://www.yemapt.org"
	torrentAPI = baseURL + "/openApi/torrent/"
	uploadURL  = torrentAPI + "uploadTorrent.json"
	detailURL  = baseURL + "/#/torrent/detail/"
)

// Profile uses the site's structured media fields and plain Markdown synopsis.
func Profile() standalone.Profile {
	return standalone.Profile{
		Name:                tracker,
		BaseURL:             baseURL,
		DescriptionGroup:    "yemapt",
		ConnectionProbe:     trackers.ConnectionProbe{Test: testConnection, DraftConfig: trackers.APIKeyProbeConfig},
		AuthCapability:      authcontract.APIKeyCapability(tracker),
		UploadContentMode:   trackers.UploadContentModeNone,
		PrepareUpload:       prepareUpload,
		ValidationPolicy:    validationPolicy(),
		NewDuplicateAdapter: newDuplicateAdapter,
		MetadataPolicy:      &trackers.TrackerMetadataPolicy{RequireKnownCategory: true},
	}
}

// New creates the registered standalone definition.
func New() *standalone.Definition { return standalone.MustNew(Profile()) }
