// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ptp

import (
	"regexp"
	"slices"
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode"
)

const (
	ptpOpenBracket  = `(?:\[|&#0*91;|&#[xX]0*5[bB];|&(?:lbrack|lsqb);)`
	ptpCloseBracket = `(?:\]|&#0*93;|&#[xX]0*5[dD];|&(?:rbrack|rsqb);)`
	ptpEquals       = `(?:=|&#0*61;|&#[xX]0*3[dD];|&equals;)`
)

var (
	ptpRawPreservedBlockPattern     = compilePTPPreservedBlockPattern(`\[`, `\]`, `=`)
	ptpEncodedPreservedBlockPattern = compilePTPPreservedBlockPattern(ptpOpenBracket, ptpCloseBracket, ptpEquals)
	ptpFontTagPattern               = regexp.MustCompile(
		`(?i)` + ptpOpenBracket + `(?:font(?:(?:[ \t]*` + ptpEquals + `|[ \t]+)[^\[\]\r\n]*?)?|/font[ \t]*)` + ptpCloseBracket,
	)
)

func compilePTPPreservedBlockPattern(openBracket, closeBracket, equals string) *regexp.Regexp {
	// ponytail: non-greedy [comparison] matching does not balance nested
	// [comparison] blocks; upgrade to a balanced scanner if PTP confirms nested
	// comparisons are supported.
	return regexp.MustCompile(
		`(?is)` +
			openBracket + `code(?:(?:[ \t]*` + equals + `|[ \t]+)[^\]\r\n]*?)?` + closeBracket + `.*?` + openBracket + `/code[ \t]*` + closeBracket + `|` +
			openBracket + `pre[ \t]*` + closeBracket + `.*?` + openBracket + `/pre[ \t]*` + closeBracket + `|` +
			openBracket + `comparison(?:` + equals + `[^\]\r\n]*?)?` + closeBracket + `.*?` + openBracket + `/comparison[ \t]*` + closeBracket,
	)
}

// CleanDescription removes PTP-specific description markup and returns the
// cleaned text together with extracted non-comparison images.
func CleanDescription(description string, discType string) bbcode.Report {
	return bbcode.CleanPTPDescription(description, discType)
}

// stripFontTags removes raw or HTML-entity-encoded BBCode font wrappers while
// preserving inner text, PTP literal blocks ([code], [pre]), and [comparison]
// blocks. Raw blocks are matched first; encoded blocks that start or close
// inside a raw block are rejected, while complete encoded blocks enclosing raw
// blocks stay intact.
func stripFontTags(value string) string {
	if !ptpFontTagPattern.MatchString(value) {
		return value
	}
	blocks := preservedBlockSpans(value)
	if len(blocks) == 0 {
		return ptpFontTagPattern.ReplaceAllString(value, "")
	}
	var out strings.Builder
	out.Grow(len(value))
	pos := 0
	for _, block := range blocks {
		if block[1] <= pos {
			continue
		}
		if block[0] > pos {
			out.WriteString(ptpFontTagPattern.ReplaceAllString(value[pos:block[0]], ""))
			pos = block[0]
		}
		out.WriteString(value[pos:block[1]])
		pos = block[1]
	}
	out.WriteString(ptpFontTagPattern.ReplaceAllString(value[pos:], ""))
	return out.String()
}

func preservedBlockSpans(value string) [][]int {
	raw := ptpRawPreservedBlockPattern.FindAllStringIndex(value, -1)
	if len(raw) == 0 {
		return ptpEncodedPreservedBlockPattern.FindAllStringIndex(value, -1)
	}
	blocks := raw
	for pos, rawIdx := 0, 0; pos < len(value); {
		loc := ptpEncodedPreservedBlockPattern.FindStringIndex(value[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		for rawIdx < len(raw) && raw[rawIdx][1] <= start {
			rawIdx++
		}
		if rawIdx < len(raw) && raw[rawIdx][0] <= start {
			pos = raw[rawIdx][1]
			continue
		}
		endIdx := rawIdx
		for endIdx < len(raw) && raw[endIdx][1] < end {
			endIdx++
		}
		if endIdx < len(raw) && raw[endIdx][0] < end {
			pos = raw[endIdx][1]
			continue
		}
		blocks = append(blocks, []int{start, end})
		pos = end
	}
	if len(blocks) > len(raw) {
		slices.SortFunc(blocks, slices.Compare[[]int])
	}
	return blocks
}
