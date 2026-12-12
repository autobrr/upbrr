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

type subtitlePackage struct {
	files            []string
	languages        []string
	unknownLanguages bool
}

func filesWithSRT(manifest api.SourceManifest, videos []string, discOrPack bool) (subtitlePackage, error) {
	if discOrPack || len(videos) != 1 || !pathutil.SamePath(filepath.Dir(videos[0]), manifest.SourcePath) {
		return subtitlePackage{}, errors.New("metadata: include-srt requires a directory containing one selected movie or episode video")
	}
	video := strings.ToLower(filepath.Base(videos[0]))
	stem := strings.TrimSuffix(video, filepath.Ext(video))
	selection := subtitlePackage{files: []string{videos[0]}}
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
		tag, recognized := languageutil.LanguageTag(suffix)
		if base != stem && !(hasLanguage && recognized) {
			continue
		}
		selection.files = append(selection.files, entry.Path)
		if hasLanguage && recognized && languageutil.IsIdentifiedLanguage(tag.String()) {
			selection.languages = append(selection.languages, tag.String())
		} else {
			selection.unknownLanguages = true
		}
	}
	if len(selection.files) == 1 {
		return subtitlePackage{}, errors.New("metadata: include-srt found no matching SRT subtitle beside the selected video")
	}
	return selection, nil
}
