// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

var (
	mediaInfoSection = regexp.MustCompile(`(?i)^(general|video|audio|text|subtitle|image|other|menu)(?:\s+#\d+)?$`)
	reportBitrate    = regexp.MustCompile(`(?i)^\d+(?:[ ,\x{00a0}\x{202f}]\d{3})*(?:\.\d+)?\s*(?:[kmg]?(?:b(?:it)?/s|bps))?$`)
)

func inspectMediaInfoBitrates(path string, doc mediaInfoDoc) (status api.MetadataEvidenceStatus, missing, unverified int) {
	file, err := os.Open(path)
	if err != nil {
		return api.MetadataEvidenceStatusUnavailable, 0, 0
	}
	defer file.Close()
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return api.MetadataEvidenceStatusUnavailable, 0, 0
	}
	return mediaInfoBitrates(string(data), doc)
}

func mediaInfoBitrates(report string, doc mediaInfoDoc) (status api.MetadataEvidenceStatus, missing, unverified int) {
	counts := make(map[string]int, 3)
	var current string
	var rateStatus api.MetadataEvidenceStatus
	finish := func() {
		if current == "" {
			return
		}
		counts[current]++
		switch {
		case rateStatus == "":
			missing++
		case rateStatus != api.MetadataEvidenceStatusComplete:
			unverified++
		}
	}
	for line := range strings.Lines(strings.TrimPrefix(report, "\ufeff")) {
		line = strings.TrimSpace(line)
		if section := mediaInfoSection.FindStringSubmatch(line); section != nil {
			finish()
			current, rateStatus = mediaInfoBitrateKind(section[1]), ""
			continue
		}
		if current == "" || rateStatus == api.MetadataEvidenceStatusComplete {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if found {
			rateStatus = reportedTrackBitrate(name, value, rateStatus)
		}
	}
	finish()

	expected := make(map[string]int, 3)
	for _, track := range doc.Media.Track {
		if kind := mediaInfoBitrateKind(trackString(track, "@type")); kind != "" {
			expected[kind]++
		}
	}
	if expected["video"] == 0 || counts["video"] != expected["video"] ||
		counts["audio"] != expected["audio"] || counts["text"] != expected["text"] {
		return api.MetadataEvidenceStatusPartial, 0, 0
	}
	return api.MetadataEvidenceStatusComplete, missing, unverified
}

func mediaInfoBitrateKind(value string) string {
	switch strings.ToLower(value) {
	case "video":
		return "video"
	case "audio":
		return "audio"
	case "text", "subtitle":
		return "text"
	default:
		return ""
	}
}

func reportedTrackBitrate(name, value string, previous api.MetadataEvidenceStatus) api.MetadataEvidenceStatus {
	name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
	positive := reportBitrate.MatchString(value) && strings.ContainsAny(value, "123456789")
	switch name {
	case "bit rate", "average bit rate":
		if positive {
			return api.MetadataEvidenceStatusComplete
		}
		switch strings.ToLower(value) {
		case "", "unknown", "n/a", "unavailable", "not available", "not reported", "-":
			return previous
		}
		if !reportBitrate.MatchString(value) {
			return api.MetadataEvidenceStatusPartial
		}
	case "minimum bit rate", "maximum bit rate", "nominal bit rate", "original bit rate":
		if positive {
			return api.MetadataEvidenceStatusPartial
		}
	}
	return previous
}
