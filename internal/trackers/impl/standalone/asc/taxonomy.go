// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package asc

import (
	"strings"

	"golang.org/x/text/language"

	"github.com/autobrr/upbrr/internal/languageutil"

	"github.com/autobrr/upbrr/internal/metadata/metautil"
	"github.com/autobrr/upbrr/pkg/api"
)

// Category IDs from the upload page `categories` prop. Anime uploads must use
// the matching leaf category.
const (
	categoryMovie       = "4"
	categorySeries      = "3"
	categoryAnimeMovie  = "59"
	categoryAnimeSeries = "61"
)

// Subtitle values from the upload page `subtitles` prop.
const (
	subtitleEmbedded = "embedded"
	subtitleNone     = "none"
)

// Audio attribute IDs (`audio_channels` profile attribute).
const (
	audioDual      = "199"
	audioDubbed    = "200"
	audioSubtitled = "198"
	audioNational  = "201"
	audioOriginal  = "204"
)

const containerOther = "103"

func resolveCategoryID(meta api.UploadSubject) string {
	category := categoryOf(meta)
	if category != "MOVIE" && category != "TV" {
		return ""
	}
	tv := category == "TV"
	switch {
	case meta.Anime && tv:
		return categoryAnimeSeries
	case meta.Anime:
		return categoryAnimeMovie
	case tv:
		return categorySeries
	default:
		return categoryMovie
	}
}

func resolveAPICategory(meta api.UploadSubject) (id string, mediaType string) {
	if categoryOf(meta) == "MOVIE" {
		return categoryMovie, "movie"
	}
	return categorySeries, "tv"
}

// resolveQualityID maps the resolved release type to the site `resolution`
// attribute, which carries source/disc class rather than pixel height.
func resolveQualityID(meta api.UploadSubject) string {
	switch strings.ToUpper(strings.TrimSpace(meta.Type)) {
	case "DISC":
		return resolveDiscQualityID(meta)
	case "REMUX":
		return "74"
	case "WEBDL":
		return "59"
	case "WEBRIP":
		return "73"
	case "HDTV":
		return "53"
	case "DVDRIP":
		return "44"
	case "BDRIP":
		return "48"
	case "ENCODE":
		switch source := strings.ToUpper(strings.TrimSpace(meta.Source)); {
		case source == "DVD", source == "PAL DVD", source == "NTSC DVD":
			return "44"
		case strings.Contains(source, "BLURAY") || strings.Contains(source, "BLU-RAY"):
			return "48"
		}
	}
	return ""
}

// resolveDiscQualityID picks the smallest Blu-ray class that fits the payload.
// Blu-Disc Studio documents the usable capacities at https://blu-disc.net/help/toolbar.htm.
func resolveDiscQualityID(meta api.UploadSubject) string {
	const (
		bd25Capacity = 25_025_314_816
		bd50Capacity = 50_050_629_632
		bd66Capacity = 66_735_570_944
	)
	if meta.SourceSize <= 0 {
		return ""
	}
	switch strings.ToUpper(strings.TrimSpace(meta.DiscType)) {
	case "DVD":
		if meta.SourceSize > 4_700_000_000 {
			return "81"
		}
		return "80"
	case "HDDVD":
		return "52"
	case "BDMV":
	default:
		return ""
	}
	switch size := meta.SourceSize; {
	case size > bd66Capacity:
		return "78"
	case size > bd50Capacity:
		return "77"
	case size > bd25Capacity:
		return "76"
	default:
		return "75"
	}
}

func resolveContainer(meta api.UploadSubject) string {
	switch strings.ToUpper(strings.TrimSpace(meta.DiscType)) {
	case "BDMV":
		return "91"
	case "DVD":
		return "101"
	case "HDDVD":
		return containerOther
	}
	ext := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(meta.Container)), ".")
	if ext == "" {
		return ""
	}
	switch ext {
	case "mkv":
		return "92"
	case "mp4":
		return "94"
	case "avi":
		return "89"
	case "m2ts":
		return "91"
	case "ts":
		return "100"
	case "iso":
		return "105"
	case "m4v":
		return "136"
	case "mov":
		return "93"
	case "wmv":
		return "102"
	case "vob":
		return "101"
	default:
		return containerOther
	}
}

func resolveVideoCodecID(meta api.UploadSubject) string {
	codec := strings.ToUpper(strings.TrimSpace(metautil.FirstNonEmptyTrimmed(meta.VideoEncode, meta.VideoCodec)))
	hdr := strings.ToUpper(strings.TrimSpace(meta.HDR))
	isHEVC := strings.Contains(codec, "265") || strings.Contains(codec, "HEVC")
	isAVC := strings.Contains(codec, "264") || strings.Contains(codec, "AVC")
	switch {
	case isHEVC && strings.Contains(hdr, "HDR"):
		return "191"
	case isHEVC && hdr != "":
		return "193"
	case isAVC && hdr != "":
		return "197"
	case strings.Contains(codec, "AV1"):
		return "194"
	case strings.Contains(codec, "HEVC"):
		return "192"
	case strings.Contains(codec, "265"):
		return "185"
	case strings.Contains(codec, "AVC"):
		return "195"
	case strings.Contains(codec, "264"):
		return "184"
	case strings.Contains(codec, "VC-1"), strings.Contains(codec, "VC1"):
		return "187"
	case strings.Contains(codec, "MPEG-2"), strings.Contains(codec, "MPEG2"):
		return "178"
	case strings.Contains(codec, "XVID"):
		return "182"
	case strings.Contains(codec, "DIVX"):
		return "180"
	case strings.Contains(codec, "VP9"):
		return "189"
	default:
		return "183"
	}
}

func resolveAudioCodecID(meta api.UploadSubject) string {
	audio := strings.ToUpper(strings.TrimSpace(meta.Audio))
	switch {
	case strings.Contains(audio, "DTS:X"), strings.Contains(audio, "DTS-X"):
		return "160"
	case strings.Contains(audio, "DTS-HD MA"), strings.Contains(audio, "DTS-HD-MA"):
		return "159"
	case strings.Contains(audio, "DTS-HD"):
		return "158"
	case strings.Contains(audio, "TRUEHD"):
		return "164"
	case strings.Contains(audio, "DD+"), strings.Contains(audio, "DDP"), strings.Contains(audio, "E-AC-3"), strings.Contains(audio, "EAC3"):
		return "161"
	case strings.Contains(audio, "DD"), strings.Contains(audio, "AC3"), strings.Contains(audio, "AC-3"):
		return "150"
	case strings.Contains(audio, "DTS"):
		return "149"
	case strings.Contains(audio, "FLAC"):
		return "148"
	case strings.Contains(audio, "LPCM"):
		return "156"
	case strings.Contains(audio, "PCM"):
		return "163"
	case strings.Contains(audio, "AAC"):
		return "151"
	case strings.Contains(audio, "OPUS"):
		return "162"
	case strings.Contains(audio, "MP3"), strings.Contains(audio, "MPEG"):
		return "152"
	case strings.Contains(audio, "VORBIS"):
		return "165"
	default:
		return "155"
	}
}

func resolveAudio(meta api.UploadSubject) string {
	original := strings.ToLower(strings.TrimSpace(resolveOriginalLanguage(meta)))
	audioLangs := lowerStrings(meta.AudioLanguages)
	hasPTAudio := languageutil.ContainsLanguage(audioLangs, "pt") || containsAny(audioLangs, []string{"português"})
	hasPTSubs := hasPortugueseSubtitles(meta)
	isOriginalPT := languageutil.SameLanguage(original, "pt") || original == "português"
	switch {
	case hasPTAudio && isOriginalPT:
		return audioNational
	case hasPTAudio && countNonPortuguese(audioLangs) > 0:
		return audioDual
	case hasPTAudio:
		return audioDubbed
	case hasPTSubs:
		return audioSubtitled
	default:
		return audioOriginal
	}
}

func resolveSubtitle(meta api.UploadSubject, audioID string) string {
	if audioID != audioDual && audioID != audioSubtitled {
		return ""
	}
	if hasPortugueseSubtitles(meta) {
		return subtitleEmbedded
	}
	return subtitleNone
}

func hasPortugueseSubtitles(meta api.UploadSubject) bool {
	return languageutil.ContainsLanguage(meta.SubtitleLanguages, "pt") ||
		containsAny(lowerStrings(meta.SubtitleLanguages), []string{"português"})
}

func resolveLanguage(meta api.UploadSubject) string {
	return mapLanguage(resolveOriginalLanguage(meta), map[string]string{
		"bg": "15",
		"da": "12",
		"de": "3",
		"en": "1",
		"es": "6",
		"fi": "14",
		"fr": "2",
		"hi": "22",
		"it": "4",
		"ja": "5",
		"ko": "19",
		"nl": "17",
		"no": "16",
		"pl": "18",
		"pt": "8",
		"ru": "7",
		"sv": "13",
		"th": "20",
		"tr": "23",
		"zh": "10",
	}, "11")
}

// genreIDs maps lowercase Portuguese genre names to ASC genre option IDs, as
// the upload profile lists them. ASC keeps near-duplicate sport and children's
// options with separate IDs; each is mapped as listed.
// `talk` covers the TMDB TV genre the shared translator does not.
var genreIDs = map[string]string{
	"animação":          "225",
	"aventura":          "206",
	"ação":              "205",
	"biografia":         "226",
	"comédia":           "227",
	"crime":             "228",
	"curta-metragem":    "229",
	"documentário":      "230",
	"drama":             "231",
	"esporte":           "232",
	"esportes":          "219", //nolint:misspell // Portuguese genre name.
	"família":           "233",
	"fantasia":          "234",
	"faroeste":          "235",
	"ficção científica": "236",
	"filme de tv":       "237",
	"cinema tv":         "237",
	"telefilme":         "237",
	"game show":         "238",
	"guerra":            "210",
	"história":          "239",
	"humor":             "214",
	"infantil":          "240",
	"infantis":          "213", //nolint:misspell // Portuguese genre name.
	"mistério":          "241",
	"musical":           "220",
	"música":            "242",
	"novela":            "243",
	"programa de tv":    "244",
	"reality show":      "245",
	"romance":           "246",
	"seriados":          "247",
	"suspense":          "248",
	"talk show":         "249",
	"talk":              "249",
	"terror":            "250",
	"thriller":          "251",
	"tokusatsu":         "252",
}

// resolveGenreIDs maps comma-separated genre names to ASC genre IDs. Names
// missing from genreIDs go through the shared English-to-Portuguese genre
// translator, which covers TMDB TV genres that pt-BR leaves in English.
// Compound genres ("Ação e Aventura", "Sci-Fi & Fantasy") map through their
// parts; unknown genres are dropped.
func resolveGenreIDs(genres string) []string {
	ids, _ := resolveGenreOptions(genres)
	return ids
}

func resolveGenreOptions(genres string) (ids, names []string) {
	seen := make(map[string]struct{})
	add := func(name string) bool {
		id, ok := genreIDs[name]
		if !ok {
			name = strings.ToLower(metautil.TranslateGenreToPortugueseStrict(name))
			id, ok = genreIDs[name]
			if !ok {
				return false
			}
		}
		if _, dup := seen[id]; !dup {
			seen[id] = struct{}{}
			ids = append(ids, id)
			if apiName := apiGenreName(name); apiName != "" {
				names = append(names, apiName)
			}
		}
		return true
	}
	for raw := range strings.SplitSeq(genres, ",") {
		key := strings.ToLower(strings.TrimSpace(raw))
		if key == "" || add(key) {
			continue
		}
		translated := strings.ToLower(metautil.TranslateGenreToPortugueseStrict(key))
		if translated != "" && add(translated) {
			continue
		}
		compound := metautil.FirstNonEmptyTrimmed(translated, key)
		for part := range strings.SplitSeq(strings.ReplaceAll(compound, " e ", "&"), "&") {
			add(strings.TrimSpace(part))
		}
	}
	return ids, names
}

// apiGenreName preserves the spelling of the integration API's genre options.
func apiGenreName(name string) string {
	switch name {
	case "curta-metragem":
		return "Curta-Metragem"
	case "ficção científica":
		return "Ficção Científica"
	case "filme de tv", "cinema tv", "telefilme":
		return "Filme de TV"
	case "game show":
		return "Game Show"
	case "programa de tv":
		return "Programa de TV"
	case "reality show":
		return "Reality Show"
	case "talk show", "talk":
		return "Talk Show"
	case "esportes", "humor", "infantis", "seriados": //nolint:misspell // Portuguese names supported only by the browser form.
		return ""
	default:
		return metautil.CapitalizeGenre(name)
	}
}

func categoryOf(meta api.UploadSubject) string {
	category, err := meta.Identity.RequireCategory()
	if err != nil {
		return ""
	}
	return strings.ToUpper(string(category))
}

func mapLanguage(value string, mappings map[string]string, fallback string) string {
	key := strings.ToLower(strings.TrimSpace(value))
	if tag, ok := languageutil.LanguageTag(value); ok {
		tag, _ = language.All.Canonicalize(tag)
		base, _, _ := tag.Raw()
		key = base.String()
	}
	if mapped, ok := mappings[key]; ok {
		return mapped
	}
	return fallback
}

func lowerStrings(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			continue
		}
		out = append(out, strings.ToLower(strings.TrimSpace(value)))
	}
	return out
}

func countNonPortuguese(values []string) int {
	count := 0
	for _, value := range values {
		if languageutil.IsIdentifiedLanguage(value) && !languageutil.SameLanguage(value, "pt") {
			count++
		}
	}
	return count
}

func containsAny(values []string, targets []string) bool {
	for _, value := range values {
		for _, target := range targets {
			if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(target)) {
				return true
			}
		}
	}
	return false
}
