// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package metadata

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/autobrr/upbrr/internal/languageutil"
	pathutil "github.com/autobrr/upbrr/internal/pathing"
	"github.com/autobrr/upbrr/pkg/api"
)

func filesWithSRT(manifest api.SourceManifest, videos []string, discOrPack bool) ([]string, error) {
	if discOrPack || len(videos) != 1 || !pathutil.SamePath(filepath.Dir(videos[0]), manifest.SourcePath) {
		return nil, errors.New("metadata: include-srt requires a directory containing one selected movie or episode video")
	}
	video := strings.ToLower(filepath.Base(videos[0]))
	stem := strings.TrimSuffix(video, filepath.Ext(video))
	files := []string{videos[0]}
	for _, entry := range manifest.Entries {
		if entry.Type != api.SourceEntryTypeFile || !pathutil.SamePath(filepath.Dir(entry.Path), manifest.SourcePath) {
			continue
		}
		name := strings.ToLower(filepath.Base(entry.Path))
		if !strings.HasSuffix(name, ".srt") {
			continue
		}
		base := strings.TrimSuffix(name, ".srt")
		suffix, hasLanguage := strings.CutPrefix(base, stem+".")
		_, recognized := languageutil.LanguageTag(suffix)
		if base == stem || hasLanguage && recognized {
			files = append(files, entry.Path)
		}
	}
	if len(files) == 1 {
		return nil, errors.New("metadata: include-srt found no matching SRT subtitle beside the selected video")
	}
	return files, nil
}
