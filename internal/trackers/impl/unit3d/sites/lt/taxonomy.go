// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lt

import (
	"strings"

	"github.com/autobrr/upbrr/internal/trackers/impl/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

var ltAsianCountries = map[string]bool{
	"AE": true,
	"AF": true,
	"AM": true,
	"AZ": true,
	"BD": true,
	"BH": true,
	"BN": true,
	"BT": true,
	"CN": true,
	"CY": true,
	"GE": true,
	"HK": true,
	"ID": true,
	"IL": true,
	"IN": true,
	"IQ": true,
	"IR": true,
	"JO": true,
	"JP": true,
	"KG": true,
	"KH": true,
	"KP": true,
	"KR": true,
	"KW": true,
	"KZ": true,
	"LA": true,
	"LB": true,
	"LK": true,
	"MM": true,
	"MN": true,
	"MO": true,
	"MV": true,
	"MY": true,
	"NP": true,
	"OM": true,
	"PH": true,
	"PK": true,
	"PS": true,
	"QA": true,
	"SA": true,
	"SG": true,
	"SY": true,
	"TH": true,
	"TJ": true,
	"TL": true,
	"TM": true,
	"TR": true,
	"TW": true,
	"UZ": true,
	"VN": true,
	"YE": true,
}

var ltSoapKeywords = map[string]bool{
	"telenovela": true,
	"novela":     true,
	"soap":       true,
	"soap opera": true,
	"culebrón":   true,
	"culebron":   true,
}

func categoryIDs(category api.CanonicalCategory) []string {
	switch category {
	case api.CanonicalCategoryMovie:
		return []string{"1"}
	case api.CanonicalCategoryTV:
		return []string{"2", "5", "8", "20"}
	case api.CanonicalCategoryUnknown:
		return nil
	default:
		return nil
	}
}

func resolveCategoryID(meta api.UploadSubject) string {
	category := unit3d.Category(meta)

	categoryID := "1" // Default MOVIE
	if category == "TV" {
		categoryID = "2" // Default TV
		if meta.Anime {
			return "5"
		}

		// Read genres via unit3d.TMDBGenres so manual corrections and explicit
		// clears in EffectiveMetadata take precedence over the provider snapshot.
		genres := strings.ToLower(unit3d.TMDBGenres(meta))
		keywords := strings.ToLower(unit3d.Keywords(meta))

		var originCountries []string
		if meta.ProviderMetadata.IsCurrentFor(meta.SourcePath, meta.Identity) && meta.ProviderMetadata.TMDB != nil {
			originCountries = meta.ProviderMetadata.TMDB.OriginCountry
		}

		if hasSoapClassification(genres, keywords) {
			return "8"
		}

		hasAsianCountry := false
		for _, c := range originCountries {
			if ltAsianCountries[strings.ToUpper(c)] {
				hasAsianCountry = true
				break
			}
		}

		if strings.Contains(genres, "drama") && hasAsianCountry {
			return "20"
		}
	}

	return categoryID
}

func hasSoapClassification(genres, keywords string) bool {
	if strings.Contains(genres, "soap") {
		return true
	}
	for token := range strings.SplitSeq(keywords, ",") {
		if ltSoapKeywords[strings.TrimSpace(token)] {
			return true
		}
	}
	return false
}
