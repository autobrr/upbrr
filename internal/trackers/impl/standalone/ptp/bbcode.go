// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package ptp

import (
	"regexp"
	"strings"

	"github.com/autobrr/upbrr/internal/bbcode"
)

const (
	ptpOpenBracket  = `(?:\[|&#0*91;|&#[xX]0*5[bB];|&(?:lbrack|lsqb);)`
	ptpCloseBracket = `(?:\]|&#0*93;|&#[xX]0*5[dD];|&(?:rbrack|rsqb);)`
	ptpEquals       = `(?:=|&#0*61;|&#[xX]0*3[dD];|&equals;)`
)

var (
	ptpPreservedBlockPattern = regexp.MustCompile(
		`(?is)` +
			ptpOpenBracket + `code(?:(?:[ \t]*` + ptpEquals + `|[ \t]+)[^\]\r\n]*?)?` + ptpCloseBracket + `.*?` + ptpOpenBracket + `/code[ \t]*` + ptpCloseBracket + `|` +
			ptpOpenBracket + `pre[ \t]*` + ptpCloseBracket + `.*?` + ptpOpenBracket + `/pre[ \t]*` + ptpCloseBracket + `|` +
			ptpOpenBracket + `comparison(?:` + ptpEquals + `[^\]\r\n]*?)?` + ptpCloseBracket + `.*?` + ptpOpenBracket + `/comparison[ \t]*` + ptpCloseBracket,
	)
	ptpFontTagPattern = regexp.MustCompile(
		`(?i)` + ptpOpenBracket + `(?:font(?:(?:[ \t]*` + ptpEquals + `|[ \t]+)[^\[\]\r\n]*?)?|/font[ \t]*)` + ptpCloseBracket,
	)
)

// CleanDescription removes PTP-specific description markup and returns the
// cleaned text together with extracted non-comparison images.
func CleanDescription(description string, discType string) bbcode.Report {
	return bbcode.CleanPTPDescription(description, discType)
}

// stripFontTags removes raw or HTML-entity-encoded BBCode font wrappers while
// preserving inner text, PTP literal blocks ([code], [pre]), and [comparison]
// blocks.
func stripFontTags(value string) string {
	if !ptpFontTagPattern.MatchString(value) {
		return value
	}
	blocks := ptpPreservedBlockPattern.FindAllStringIndex(value, -1)
	if len(blocks) == 0 {
		return ptpFontTagPattern.ReplaceAllString(value, "")
	}
	var out strings.Builder
	out.Grow(len(value))
	pos := 0
	for _, block := range blocks {
		out.WriteString(ptpFontTagPattern.ReplaceAllString(value[pos:block[0]], ""))
		out.WriteString(value[block[0]:block[1]])
		pos = block[1]
	}
	out.WriteString(ptpFontTagPattern.ReplaceAllString(value[pos:], ""))
	return out.String()
}
