// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package lst

import (
	"net/url"
	"path" //nolint:depguard // The extension is from a slash-delimited URL path.
	"regexp"
	"slices"
	"strings"

	descriptionunit3d "github.com/autobrr/upbrr/internal/description/unit3d"
	"github.com/autobrr/upbrr/pkg/api"
)

var (
	descriptionImages      = regexp.MustCompile(`(?is)(?:\[url(?:=[^\]]+)?\]\s*)?\[img(?:=[^\]]+)?\](.*?)\[/img\](?:\s*\[/url\])?`)
	descriptionComparisons = regexp.MustCompile(
		`(?is)\[comparison(?:=[^\]]+)?\]\s*[^\s\[].*?\[/comparison\]|\[comparison(?:=[^\]]+)?\]\s*\[(?:img|url)[^\]]*\].*?\[/comparison\]`,
	)
	comparisonSpoilers = regexp.MustCompile(
		`(?is)\[spoiler=[^\]]*\bsource[ \t]+(?:vs\.?|versus)[ \t]+(?:encode|remux)\b[^\]]*\](.*?)\[/spoiler\]`,
	)
	descriptionFormatting  = regexp.MustCompile(`(?i)\[/?(?:b|i|u|size|color|align|center|left|right|quote|url|comparison)(?:=[^\]]*)?\]`)
	emptyDocumentationLine = regexp.MustCompile(`(?i)(?:^|[:=])\s*(?:none|n/a|unavailable|unknown|not (?:available|provided|included))\s*[.!]?$`)
	sourceHeading          = regexp.MustCompile(`(?i)^(?:(?:video|audio|subtitles?)[ \t]+)?sources?(?:\(s\))?[ \t]*[:=]?$`)
	sourceGroupPrefix      = regexp.MustCompile(`^\[([[:alnum:]_.-]+(?: +[[:alnum:]_.-]+)*)\][ \t]*\S`)
	sourceCodeBlock        = regexp.MustCompile(`(?is)\[code\].*?\[/code\]`)
	otherSectionHeading    = regexp.MustCompile(
		`(?i)^(?:comparisons?|(?:release )?notes?|screenshots?|logs?|video|audio|subtitles?)(?:[ \t]*[:=]|$)|^(?:video|audio|subtitles?)[ \t]+[^:=]*[:=]`,
	)
	sourceReferenceClue = regexp.MustCompile(
		`(?i)\b(?:sources?(?:\(s\))?[ \t]*[:=][ \t]*\S|sourced\s+from\s+\S|(?:from|using|used|video\s*:|audio\s*:|subtitles?\s*:)[^\n]{0,120}\b(?:blu[ .-]?ray|dvd|web[ .-]?dl|uhd disc)\b)`,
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
	description = strings.ReplaceAll(description, descriptionunit3d.DefaultSignature, "")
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
	if !sourceReferenceClue.MatchString(body) && !hasSourceHeadingContent(description) {
		missing = append(missing, "source references")
	}
	if !comparisons && !hasComparisonImagePair(description) {
		missing = append(missing, "source comparisons")
	}
	if remux && !eac3toClue.MatchString(body) {
		missing = append(missing, "eac3to logs")
	} else if !remux && !encodeLogClue.MatchString(body) {
		missing = append(missing, "encode logs")
	}
	return missing
}

func hasSourceHeadingContent(description string) bool {
	description = sourceCodeBlock.ReplaceAllStringFunc(description, func(block string) string {
		content := strings.TrimSpace(block[len("[code]") : len(block)-len("[/code]")])
		if content == "" {
			return block
		}
		if rest, ok := strings.CutPrefix(content, "["); ok {
			// Keep the opening bracket literal during the markup scan.
			return "&#91;" + rest
		}
		return content
	})
	afterHeading := false
	for line := range strings.Lines(description) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Keep markup-only lines as boundaries even when their content is removed.
		line = descriptionComparisons.ReplaceAllString(line, "")
		line = strings.TrimSpace(descriptionFormatting.ReplaceAllString(line, ""))
		heading := sourceHeading.MatchString(line)
		if afterHeading && !heading && line != "" && !isSourceMarkupBoundary(line) &&
			!otherSectionHeading.MatchString(line) && !emptyDocumentationLine.MatchString(line) &&
			!encodeLogClue.MatchString(line) && !eac3toClue.MatchString(line) {
			return true
		}
		afterHeading = heading
	}
	return false
}

func isSourceMarkupBoundary(line string) bool {
	if !strings.HasPrefix(line, "[") {
		return false
	}
	group := sourceGroupPrefix.FindStringSubmatch(line)
	if group == nil {
		return true
	}
	tag := strings.ToLower(group[1])
	switch tag {
	case "code", "comparison", "hide", "hr", "img", "li", "list", "mediainfo", "noparse", "ol", "pre", "spoiler",
		"table", "td", "th", "tr", "ul", "video", "youtube":
		return true
	}
	return strings.Contains(strings.ToLower(line), "[/"+tag+"]")
}

func hasComparisonImagePair(description string) bool {
	for _, spoiler := range comparisonSpoilers.FindAllStringSubmatch(description, -1) {
		var first string
		for _, image := range descriptionImages.FindAllStringSubmatch(spoiler[1], -1) {
			raw := strings.TrimSpace(image[1])
			if !validScreenshotFullURL(raw) {
				continue
			}
			if first != "" && first != raw {
				return true
			}
			first = raw
		}
	}
	return false
}
