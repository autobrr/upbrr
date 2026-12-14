// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"net/url"
	"path" //nolint:depguard // The extension is from a slash-delimited URL path.
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/pkg/api"
)

var (
	descriptionImages      = regexp.MustCompile(`(?is)(?:\[url(?:=[^\]]+)?\]\s*)?\[img(?:=[^\]]+)?\].*?\[/img\](?:\s*\[/url\])?`)
	descriptionComparisons = regexp.MustCompile(
		`(?is)\[comparison(?:=[^\]]+)?\]\s*[^\s\[].*?\[/comparison\]|\[comparison(?:=[^\]]+)?\]\s*\[(?:img|url)[^\]]*\].*?\[/comparison\]`,
	)
	descriptionFormatting  = regexp.MustCompile(`(?i)\[/?(?:b|i|u|size|color|align|center|left|right|quote|url|comparison)(?:=[^\]]*)?\]`)
	emptyDocumentationLine = regexp.MustCompile(`(?i)[:=]\s*(?:none|n/a|unavailable|unknown|not (?:available|provided|included))\s*[.!]?$`)
	sourceReferenceClue    = regexp.MustCompile(
		`(?i)\b(?:sources?(?:\(s\))?\s*[:=]\s*\S|sourced\s+from\s+\S|(?:from|using|used|video\s*:|audio\s*:|subtitles?\s*:)[^\n]{0,120}\b(?:blu[ .-]?ray|dvd|web[ .-]?dl|uhd disc)\b)`,
	)
	comparisonClue    = regexp.MustCompile(`(?i)\bcompar(?:isons?|ed|ing)\b`)
	eac3toClue        = regexp.MustCompile(`(?i)\beac3to\b`)
	encodeLogClue     = regexp.MustCompile(`(?i)\b(?:encode|encoding|encoder)\s+logs?\b|\b(?:x26[45]|svt[ -]?av1|rav1e|aomenc)\s*\[(?:info|warning)\]`)
	documentationLink = regexp.MustCompile(`(?i)https?://[^\s\[\]<>"']+`)
)

func sourceDocumentationFindings(subject api.TrackerValidationSubject) []api.RuleFailure {
	reason := "Include exact source references, source comparisons, processing logs and any relevant release notes. Verify that the evidence corresponds to this release."
	if strings.EqualFold(strings.TrimSpace(subject.Type), "REMUX") {
		reason += " Remux logs must be eac3to logs."
	}
	failures := []api.RuleFailure{presentationFinding(subject, "source_documentation", reason, api.MetadataEvidenceStatusPartial)}
	if subject.DescriptionGroupsFinal {
		if missing := missingSourceDocumentation(subject.Type, subject.DescriptionOverride); len(missing) > 0 {
			failures = append(failures, presentationFinding(subject, "source_documentation",
				"the final description is missing "+strings.Join(missing, ", "), api.MetadataEvidenceStatusComplete))
		}
	}
	return failures
}

// ponytail: cues identify possible evidence in free-form BBCode. Require typed,
// source-bound artifacts before automatically verifying applicability or quality.
func missingSourceDocumentation(releaseType, description string) []string {
	remux := strings.EqualFold(strings.TrimSpace(releaseType), "REMUX")
	if !remux && !strings.EqualFold(strings.TrimSpace(releaseType), "ENCODE") {
		return nil
	}
	display := descriptionImages.ReplaceAllString(descriptionComparisons.ReplaceAllString(description, ""), "")
	var lines []string
	for line := range strings.Lines(display) {
		line = strings.TrimSpace(descriptionFormatting.ReplaceAllString(line, ""))
		if line != "" && !emptyDocumentationLine.MatchString(line) {
			lines = append(lines, line)
		}
	}
	body := strings.Join(lines, "\n")
	comparisons := comparisonClue.MatchString(body) || descriptionComparisons.MatchString(description)
	for _, raw := range documentationLink.FindAllString(display, -1) {
		link, err := url.Parse(raw)
		if err != nil {
			return nil
		}
		host := strings.TrimPrefix(strings.ToLower(link.Hostname()), "www.")
		if host == "slow.pics" && strings.HasPrefix(link.Path, "/c/") {
			comparisons = true
			continue
		}
		if slices.Contains([]string{"imdb.com", "themoviedb.org", "tvmaze.com", "thetvdb.com"}, host) ||
			slices.Contains([]string{".gif", ".jpeg", ".jpg", ".png", ".webp"}, strings.ToLower(path.Ext(link.Path))) {
			continue
		}
		return nil
	}
	var missing []string
	if !sourceReferenceClue.MatchString(body) {
		missing = append(missing, "source references")
	}
	if !comparisons {
		missing = append(missing, "source comparisons")
	}
	if remux && !eac3toClue.MatchString(body) {
		missing = append(missing, "eac3to logs")
	} else if !remux && !encodeLogClue.MatchString(body) {
		missing = append(missing, "encode logs")
	}
	return missing
}
