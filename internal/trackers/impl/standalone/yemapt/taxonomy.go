// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package yemapt

import (
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

func category(meta api.UploadSubject) string {
	kind, err := meta.Identity.RequireCategory()
	if err != nil {
		return ""
	}
	switch {
	case meta.Anime:
		return "14"
	case kind == api.CanonicalCategoryMovie:
		return "4"
	case kind == api.CanonicalCategoryTV:
		return "5"
	default:
		return ""
	}
}

func technicalFields(meta api.UploadSubject, fields map[string]string) {
	standard := map[string]string{
		"720I":  "1",
		"720P":  "2",
		"1080I": "3",
		"1080P": "4",
		"SD":    "5",
		"1440P": "6",
		"2160P": "7",
		"4320P": "8",
	}
	media := map[string]string{
		"WEBDL":  "1",
		"WEB-DL": "1",
		"WEBRIP": "1",
		"REMUX":  "4",
		"ENCODE": "5",
		"HDTV":   "6",
		"DVDRIP": "7",
	}
	codec := map[string]string{
		"AVC":   "1",
		"H.264": "1",
		"H264":  "1",
		"X264":  "1",
		"HEVC":  "2",
		"H.265": "2",
		"H265":  "2",
		"X265":  "2",
		"AV1":   "8",
		"VP9":   "9",
	}
	audio := map[string]string{
		"AAC":       "1",
		"AC3":       "2",
		"DTS":       "3",
		"DTS-HD MA": "4",
		"E-AC3":     "5",
		"TRUEHD":    "7",
		"LPCM":      "9",
		"FLAC":      "10",
		"OPUS":      "14",
	}
	for field, value := range map[string]string{
		"standard":   standard[strings.ToUpper(meta.Release.Resolution)],
		"medium":     media[strings.ToUpper(meta.Type)],
		"codec":      codec[strings.ToUpper(meta.VideoCodec)],
		"audiocodec": audio[strings.ToUpper(meta.Audio)],
	} {
		if value != "" {
			fields[field] = value
		}
	}
}
