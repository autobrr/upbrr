// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package description

import (
	"html"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/frustra/bbcode"
	xhtml "golang.org/x/net/html"

	"github.com/autobrr/upbrr/internal/bbcode/comparison"
	"github.com/autobrr/upbrr/internal/config"
)

func renderBBCode(value string) string {
	compiler := bbcode.NewCompiler(true, true)
	compiler.SetTag("img", compileImg)
	compiler.SetTag("spoiler", compileSpoiler)
	compiler.SetTag("hide", compileSpoiler)
	compiler.SetTag("quote", compileQuote)
	compiler.SetTag("list", compileList)
	compiler.SetTag("*", compileListItem)
	compiler.SetTag("li", compileListItem)
	compiler.SetTag("left", compileAlign)
	compiler.SetTag("right", compileAlign)
	compiler.SetTag("center", compileAlign)
	compiler.SetTag("align", compileAlign)
	compiler.SetTag("comparison", compileComparison)
	normalized, blocks := extractLiteralBlocks(strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n")))
	normalized, htmlLiteralBlocks := extractHTMLLiteralBlocks(normalized)
	for i := range htmlLiteralBlocks {
		for _, block := range blocks {
			htmlLiteralBlocks[i].value = strings.ReplaceAll(htmlLiteralBlocks[i].value, block.token, block.raw)
		}
	}
	normalized = normalizeImgTags(normalized)
	normalized, htmlTags := extractHTMLTags(normalized)
	normalized, htmlEntities := extractHTMLEntities(normalized)
	rendered := compiler.Compile(normalized)
	rendered = replaceHTMLTagPlaceholders(rendered, htmlTags)
	rendered = replaceHTMLTagPlaceholders(rendered, htmlEntities)
	rendered = replaceLiteralBlockPlaceholders(rendered, blocks)
	return replaceHTMLTagPlaceholders(rendered, htmlLiteralBlocks)
}

var leadingDiscReports = regexp.MustCompile(`(?is)^(?:\[spoiler=BDInfo - Disc [0-9]+\]\[code\].*?\[/code\]\[/spoiler\]\s*)+`)

// SplitLeadingDiscReports separates the generated report prefix from retained
// description text so builders can place it before their normal gallery.
func SplitLeadingDiscReports(value string) (body, reports string) {
	trimmed := strings.TrimSpace(value)
	if match := leadingDiscReports.FindStringIndex(trimmed); match != nil {
		return trimmed[match[1]:], strings.TrimSpace(trimmed[:match[1]])
	}
	return value, ""
}

var analysisSpoilerTagPattern = regexp.MustCompile(`(?i)\[(?:spoiler(?:\s*=\s*[^\]]*)?|/spoiler)\]`)

func maskDescriptionLiterals(value string) (string, func(string) string) {
	value, literals := extractLiteralBlocks(value)
	value, htmlLiterals := extractHTMLLiteralBlocks(value)
	return value, func(part string) string {
		part = replaceHTMLTagPlaceholders(part, htmlLiterals)
		for _, block := range literals {
			part = strings.ReplaceAll(part, block.token, block.raw)
		}
		return part
	}
}

func topLevelSpoilers(value string) [][2]int {
	var spans [][2]int
	depth, opening := 0, 0
	for _, tag := range analysisSpoilerTagPattern.FindAllStringIndex(value, -1) {
		if value[tag[0]+1] != '/' {
			if depth == 0 {
				opening = tag[0]
			}
			depth++
		} else if depth > 0 {
			depth--
			if depth == 0 {
				spans = append(spans, [2]int{opening, tag[1]})
			}
		}
	}
	return spans
}

// SplitTrailingSourceAudioSpoiler separates complete top-level audio and HDR markup so
// description builders can place it before their screenshot sections. The
// generated comparison wrapper may follow or precede the analysis spoilers.
func SplitTrailingSourceAudioSpoiler(value string) (string, string) {
	body, sections := splitTrailingAnalysis(value)
	plots := make([]string, 0, len(sections))
	for _, section := range sections {
		plots = append(plots, section.Text)
	}
	return body, strings.Join(plots, "\n\n")
}

// SplitAnalysisSections separates the trailing audio and HDR spoilers before
// tracker-specific rendering can change their tags or headings.
func SplitAnalysisSections(value string) (string, []Section) {
	body, plots := splitTrailingAnalysis(value)
	sections := plots[:0]
	for _, plot := range plots {
		i := slices.IndexFunc(sections, func(section Section) bool { return section.ID == plot.ID })
		if i >= 0 {
			sections[i].Text += "\n\n" + plot.Text
		} else {
			sections = append(sections, plot)
		}
	}
	return body, sections
}

func splitTrailingAnalysis(value string) (string, []Section) {
	masked, restore := maskDescriptionLiterals(value)
	trimmed := strings.TrimSpace(masked)
	start, comparisonBlock, spoilers := findTrailingAnalysis(trimmed)
	if len(spoilers) == 0 {
		return restore(trimmed), nil
	}
	body := strings.TrimSpace(trimmed[:start])
	if comparisonBlock != "" {
		body = strings.TrimSpace(body + "\n\n" + comparisonBlock)
	}
	plots := make([]Section, 0, len(spoilers))
	for _, spoiler := range spoilers {
		plots = append(plots, Section{ID: spoiler.id, Text: restore(trimmed[spoiler.start:spoiler.end])})
	}
	return restore(body), plots
}

// RelabelTrailingAnalysis updates analysis headings in place for composers that
// keep generated analysis in the same layout section as the description text.
func RelabelTrailingAnalysis(value, audio, hdr string) string {
	if strings.TrimSpace(audio) == "" && strings.TrimSpace(hdr) == "" {
		return value
	}
	masked, restore := maskDescriptionLiterals(value)
	_, _, spoilers := findTrailingAnalysis(masked)
	if len(spoilers) == 0 {
		return value
	}
	var out strings.Builder
	offset := 0
	for _, spoiler := range spoilers {
		out.WriteString(masked[offset:spoiler.start])
		out.WriteString(RelabelGeneratedAnalysis(masked[spoiler.start:spoiler.end], audio, hdr))
		offset = spoiler.end
	}
	out.WriteString(masked[offset:])
	return restore(out.String())
}

type analysisSpoiler struct {
	id         string
	start, end int
}

func findTrailingAnalysis(value string) (int, string, []analysisSpoiler) {
	ranges := comparison.BlockRanges(value)
	starts := make(map[int]int)
	for _, span := range topLevelSpoilers(value) {
		starts[span[1]] = span[0]
	}
	var plots []analysisSpoiler
	var comparisonBlock string
	end := len(value)
tail:
	for end > 0 {
		prefix := strings.TrimRightFunc(value[:end], unicode.IsSpace)
		index, ok := starts[len(prefix)]
		if !ok || index > 0 && prefix[index-1] != '\n' {
			break
		}
		if slices.ContainsFunc(ranges, func(span [2]int) bool { return index >= span[0] && index < span[1] }) {
			break
		}
		block := prefix[index:]
		var id string
		switch {
		case strings.HasPrefix(block, "[spoiler=source_audio]"), strings.HasPrefix(block, "[spoiler=Audio Plots]"):
			id = config.DescriptionAudioPlots
		case strings.HasPrefix(block, "[spoiler=source_hdr]"), strings.HasPrefix(block, "[spoiler=HDR plots]"):
			id = config.DescriptionHDRPlots
		case comparisonBlock == "" && strings.HasPrefix(block, "[spoiler=source_comparisons]\n[comparison=") &&
			strings.HasSuffix(block, "[/comparison]\n[/spoiler]"):
			comparisonBlock = block
		default:
			break tail
		}
		if id != "" {
			plots = append(plots, analysisSpoiler{
				id:    id,
				start: index,
				end:   len(prefix),
			})
		}
		end = index
	}
	slices.Reverse(plots)
	return end, comparisonBlock, plots
}

func compileImg(node *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	url := ""
	width := ""
	if opening := node.GetOpeningTag(); opening != nil {
		url = bbcodeImageURL(opening.Raw)
		if arg, ok := opening.Args["width"]; ok {
			width = strings.TrimSpace(arg)
		}
	}
	if url == "" {
		url = strings.TrimSpace(bbcode.CompileText(node))
	}
	if url == "" {
		return bbcode.NewHTMLTag(""), true
	}
	img := bbcode.NewHTMLTag("")
	img.Name = "img"
	img.Attrs["src"] = url
	if size := normalizeImageWidth(node.GetOpeningTag().Value, width); size != "" {
		img.Attrs["width"] = size
	}
	return img, true
}

func renderCodeBBCode(value string) string {
	escaped := html.EscapeString(value)
	escaped = renderCodeColorTags(escaped)
	escaped = renderCodeSimplePairTag(escaped, "b", "b")
	escaped = renderCodeSimplePairTag(escaped, "i", "i")
	escaped = renderCodeSimplePairTag(escaped, "u", "u")
	escaped = renderCodeSimplePairTag(escaped, "s", "s")
	return escaped
}

var codeBlockPattern = regexp.MustCompile(`(?is)\[code\]([\s\S]*?)\[/code\]`)
var preBlockPattern = regexp.MustCompile(`(?is)\[pre\]([\s\S]*?)\[/pre\]`)
var noparseBlockPattern = regexp.MustCompile(`(?is)\[noparse\](.*?)\[/noparse\]`)

type codeBlockPlaceholder struct {
	token string
	value string
	raw   string
	pre   bool
}

// MapOutsideLiteralBlocks transforms BBCode outside complete code, pre and
// noparse blocks. The transform must preserve the opaque placeholders in its input.
func MapOutsideLiteralBlocks(value string, transform func(string) string) string {
	normalized, blocks := extractLiteralBlocks(value, noparseBlockPattern)
	replacements := make([]string, 0, 2*len(blocks))
	for _, block := range blocks {
		replacements = append(replacements, block.token, block.raw)
	}
	return strings.NewReplacer(replacements...).Replace(transform(normalized))
}

func extractLiteralBlocks(value string, extraPatterns ...*regexp.Regexp) (string, []codeBlockPlaceholder) {
	placeholderPrefix := nextCodeBlockPlaceholderPrefix(value)
	htmlTags := htmlTagRanges(value)
	blocks := make([]codeBlockPlaceholder, 0)
	patterns := append([]*regexp.Regexp{codeBlockPattern, preBlockPattern}, extraPatterns...)
	// Cache each pattern's next match until offset passes it; nil means none remain.
	matches := make([][]int, len(patterns))
	var normalized strings.Builder
	for offset := 0; offset < len(value); {
		var selected []int
		isPre := false
		for i, pattern := range patterns {
			if offset == 0 || (matches[i] != nil && matches[i][0] < offset) {
				matches[i] = pattern.FindStringSubmatchIndex(value[offset:])
				for j := range matches[i] {
					matches[i][j] += offset
				}
			}
			if matches[i] != nil && (selected == nil || matches[i][0] < selected[0]) {
				selected = matches[i]
				isPre = pattern == preBlockPattern
			}
		}
		if selected == nil {
			normalized.WriteString(value[offset:])
			break
		}
		if end := htmlTagEndAt(htmlTags, selected[0]); end > 0 {
			normalized.WriteString(value[offset:end])
			offset = end
			continue
		}
		normalized.WriteString(value[offset:selected[0]])
		token := placeholderPrefix + strconv.Itoa(len(blocks)) + "_END"
		blocks = append(blocks, codeBlockPlaceholder{
			token: token,
			value: value[selected[2]:selected[3]],
			raw:   value[selected[0]:selected[1]],
			pre:   isPre,
		})
		normalized.WriteString(token)
		offset = selected[1]
	}
	return normalized.String(), blocks
}

type htmlTagRange struct{ start, end int }

func htmlTagRanges(value string) []htmlTagRange {
	tokenizer := xhtml.NewTokenizer(strings.NewReader(value))
	ranges := make([]htmlTagRange, 0)
	offset := 0
	for kind := tokenizer.Next(); kind != xhtml.ErrorToken; kind = tokenizer.Next() {
		raw := tokenizer.Raw()
		if kind == xhtml.StartTagToken || kind == xhtml.EndTagToken || kind == xhtml.SelfClosingTagToken ||
			kind == xhtml.CommentToken || kind == xhtml.DoctypeToken {
			ranges = append(ranges, htmlTagRange{start: offset, end: offset + len(raw)})
		}
		offset += len(raw)
	}
	return ranges
}

func htmlTagEndAt(ranges []htmlTagRange, offset int) int {
	for _, tag := range ranges {
		if offset < tag.start {
			break
		}
		if offset < tag.end {
			return tag.end
		}
	}
	return 0
}

func nextCodeBlockPlaceholderPrefix(value string) string {
	for attempt := 0; ; attempt++ {
		prefix := "UPBRR_CODE_BLOCK_PLACEHOLDER_" + strconv.Itoa(attempt) + "_"
		if !strings.Contains(value, prefix) {
			return prefix
		}
	}
}

func replaceLiteralBlockPlaceholders(value string, blocks []codeBlockPlaceholder) string {
	if len(blocks) == 0 {
		return value
	}
	replacements := make([]string, 0, len(blocks)*2)
	for _, block := range blocks {
		rendered := renderCodeBlockHTML(block.value)
		if block.pre {
			rendered = "<pre>" + html.EscapeString(block.value) + "</pre>"
		}
		replacements = append(replacements, block.token, rendered)
	}
	return strings.NewReplacer(replacements...).Replace(value)
}

func renderCodeBlockHTML(value string) string {
	return "<pre><code>" + renderCodeBBCode(value) + "</code></pre>"
}

func extractHTMLTags(value string) (string, []codeBlockPlaceholder) {
	placeholderPrefix := "UPBRR_HTML_TAG_PLACEHOLDER_"
	for strings.Contains(value, placeholderPrefix) {
		placeholderPrefix += "_"
	}
	tags := make([]codeBlockPlaceholder, 0)
	var normalized strings.Builder
	tokenizer := xhtml.NewTokenizer(strings.NewReader(value))
	offset := 0
	for kind := tokenizer.Next(); kind != xhtml.ErrorToken; kind = tokenizer.Next() {
		raw := string(tokenizer.Raw())
		offset += len(raw)
		switch kind {
		case xhtml.StartTagToken, xhtml.EndTagToken, xhtml.SelfClosingTagToken, xhtml.CommentToken, xhtml.DoctypeToken:
			token := placeholderPrefix + strconv.Itoa(len(tags)) + "_END"
			tags = append(tags, codeBlockPlaceholder{token: token, value: raw})
			normalized.WriteString(token)
		case xhtml.TextToken:
			normalized.WriteString(raw)
		case xhtml.ErrorToken:
		}
	}
	normalized.WriteString(value[offset:])
	return normalized.String(), tags
}

func extractHTMLLiteralBlocks(value string) (string, []codeBlockPlaceholder) {
	placeholderPrefix := "UPBRR_HTML_LITERAL_PLACEHOLDER_"
	for strings.Contains(value, placeholderPrefix) {
		placeholderPrefix += "_"
	}
	blocks := make([]codeBlockPlaceholder, 0)
	var normalized strings.Builder
	tokenizer := xhtml.NewTokenizer(strings.NewReader(value))
	offset, copied, start, depth := 0, 0, 0, 0
	active := ""
	for kind := tokenizer.Next(); kind != xhtml.ErrorToken; kind = tokenizer.Next() {
		raw := tokenizer.Raw()
		tokenStart := offset
		offset += len(raw)
		if kind != xhtml.StartTagToken && kind != xhtml.EndTagToken {
			continue
		}
		name, _ := tokenizer.TagName()
		tag := strings.ToLower(string(name))
		if active == "" {
			if kind == xhtml.StartTagToken && (tag == "pre" || tag == "code") {
				active, start, depth = tag, tokenStart, 1
			}
			continue
		}
		if tag != active {
			continue
		}
		if kind == xhtml.StartTagToken {
			depth++
		} else if depth--; depth == 0 {
			normalized.WriteString(value[copied:start])
			token := placeholderPrefix + strconv.Itoa(len(blocks)) + "_END"
			blocks = append(blocks, codeBlockPlaceholder{token: token, value: value[start:offset]})
			normalized.WriteString(token)
			copied, active = offset, ""
		}
	}
	if active != "" {
		normalized.WriteString(value[copied:start])
		token := placeholderPrefix + strconv.Itoa(len(blocks)) + "_END"
		blocks = append(blocks, codeBlockPlaceholder{token: token, value: value[start:]})
		normalized.WriteString(token)
		return normalized.String(), blocks
	}
	normalized.WriteString(value[copied:])
	return normalized.String(), blocks
}

func replaceHTMLTagPlaceholders(value string, tags []codeBlockPlaceholder) string {
	for _, tag := range tags {
		value = strings.ReplaceAll(value, tag.token, tag.value)
	}
	return value
}

var htmlEntityPattern = regexp.MustCompile(`&(?:#[0-9]+|#x[0-9a-fA-F]+|[a-zA-Z][a-zA-Z0-9]+);`)

func extractHTMLEntities(value string) (string, []codeBlockPlaceholder) {
	placeholderPrefix := "UPBRR_HTML_ENTITY_PLACEHOLDER_"
	for strings.Contains(value, placeholderPrefix) {
		placeholderPrefix += "_"
	}
	entities := make([]codeBlockPlaceholder, 0)
	tokens := make(map[string]string)
	normalized := htmlEntityPattern.ReplaceAllStringFunc(value, func(match string) string {
		// Repeated entities must compare as equal in labels before restoration.
		if token, ok := tokens[match]; ok {
			return token
		}
		token := placeholderPrefix + strconv.Itoa(len(entities)) + "_END"
		tokens[match] = token
		entities = append(entities, codeBlockPlaceholder{token: token, value: match})
		return token
	})
	return normalized, entities
}

var codeColorTagPattern = regexp.MustCompile(`(?is)\[color=([#a-z0-9(),.%\s]+)\]([\s\S]*?)\[/color\]`)

func renderCodeColorTags(value string) string {
	return codeColorTagPattern.ReplaceAllStringFunc(value, func(match string) string {
		parts := codeColorTagPattern.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		color := sanitizeColor(parts[1])
		if color == "" {
			return parts[2]
		}
		return `<span style="color: ` + color + `">` + parts[2] + `</span>`
	})
}

func renderCodeSimplePairTag(value string, bbcodeTag string, htmlTag string) string {
	pattern := regexp.MustCompile(`(?is)\[` + regexp.QuoteMeta(bbcodeTag) + `\]([\s\S]*?)\[/` + regexp.QuoteMeta(bbcodeTag) + `\]`)
	return pattern.ReplaceAllString(value, "<"+htmlTag+">$1</"+htmlTag+">")
}

var imgTagPattern = regexp.MustCompile(`(?is)\[img([^\]]*)\]([\s\S]*?)\[/img\]`)
var imgWidthPattern = regexp.MustCompile(`(?i)\bwidth\s*=\s*(\d+)`)
var imgAttributeEscapePattern = regexp.MustCompile(`[%\x{0080}-\x{10FFFF}]+`)

// bbcodeImageURL returns the explicit URL attribute of an image opening tag.
func bbcodeImageURL(tag string) string {
	if !strings.ContainsAny(tag, " \t\n") {
		return ""
	}
	// The lexer reads quoted values byte by byte as runes. Protect UTF-8 and
	// existing percent escapes while leaving the BBCode syntax intact.
	quoted := strings.ContainsAny(tag, `"'`)
	if quoted {
		tag = imgAttributeEscapePattern.ReplaceAllStringFunc(tag, url.PathEscape)
	}
	var src string
	for token := range bbcode.Lex(tag) {
		if opening, ok := token.Value.(bbcode.BBOpeningTag); ok && opening.Name == "img" {
			src = opening.Args["url"]
		}
	}
	if quoted {
		src, _ = url.PathUnescape(src)
	}
	return strings.TrimSpace(src)
}

func normalizeImgTags(value string) string {
	return imgTagPattern.ReplaceAllStringFunc(value, func(match string) string {
		parts := imgTagPattern.FindStringSubmatch(match)
		if len(parts) < 3 {
			return match
		}
		url := strings.TrimSpace(parts[2])
		if url == "" || bbcodeImageURL("[img"+parts[1]+"]") != "" {
			return match
		}
		size := parseImageWidth(parts[1])
		if size != "" {
			return "[img=" + size + " url=" + url + "][/img]"
		}
		return "[img url=" + url + "][/img]"
	})
}

func parseImageWidth(attrs string) string {
	trimmed := strings.TrimSpace(attrs)
	if trimmed == "" {
		return ""
	}
	if after, ok := strings.CutPrefix(trimmed, "="); ok {
		return strings.TrimSpace(after)
	}
	match := imgWidthPattern.FindStringSubmatch(trimmed)
	if len(match) == 2 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

func normalizeImageWidth(value string, widthArg string) string {
	for _, candidate := range []string{strings.TrimSpace(value), strings.TrimSpace(widthArg)} {
		if candidate == "" {
			continue
		}
		if size, err := strconv.Atoi(candidate); err == nil && size > 0 {
			return strconv.Itoa(size)
		}
	}
	return ""
}

func compileSpoiler(node *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	if rendered := compileCollapsedComparison(node); rendered != nil {
		return rendered, false
	}
	out := bbcode.NewHTMLTag("")
	out.Name = "details"
	summary := bbcode.NewHTMLTag("")
	summary.Name = "summary"
	label := descriptionTagLabel(node.GetOpeningTag())
	if label == "" {
		label = "Spoiler"
	}
	summary.AppendChild(bbcode.NewHTMLTag(label))
	out.AppendChild(summary)
	return out, true
}

func compileList(node *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	out := bbcode.NewHTMLTag("")
	listType := strings.TrimSpace(strings.ToLower(node.GetOpeningTag().Value))
	if listType == "1" || listType == "a" || listType == "i" {
		out.Name = "ol"
	} else {
		out.Name = "ul"
	}
	return out, true
}

func compileListItem(_ *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	out := bbcode.NewHTMLTag("")
	out.Name = "li"
	return out, true
}

func compileAlign(node *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	if rendered := compileCenteredComparison(node); rendered != nil {
		return rendered, false
	}
	out := bbcode.NewHTMLTag("")
	out.Name = "div"
	align := resolveAlignment(node)
	if align == "" {
		align = "left"
	}
	out.Attrs["style"] = "text-align: " + align + ";"
	return out, true
}

func resolveAlignment(node *bbcode.BBCodeNode) string {
	opening := node.GetOpeningTag()
	if opening == nil {
		return ""
	}
	for _, candidate := range []string{
		strings.ToLower(strings.TrimSpace(opening.Name)),
		strings.ToLower(strings.TrimSpace(opening.Value)),
		strings.ToLower(strings.TrimSpace(opening.Args["align"])),
	} {
		switch candidate {
		case "left", "right", "center":
			return candidate
		}
	}
	return ""
}

func compileQuote(node *bbcode.BBCodeNode) (*bbcode.HTMLTag, bool) {
	out := bbcode.NewHTMLTag("")
	out.Name = "blockquote"
	label := "Quote"
	if opening := node.GetOpeningTag(); opening != nil {
		if name, ok := opening.Args["name"]; ok && name != "" {
			label = name + " said:"
		} else if name := descriptionTagLabel(opening); name != "" {
			label = name + " said:"
		}
	}
	cite := bbcode.NewHTMLTag("")
	cite.Name = "cite"
	cite.AppendChild(bbcode.NewHTMLTag(label))
	out.AppendChild(cite)
	out.AppendChild(bbcode.NewlineTag())
	for _, child := range node.Children {
		out.AppendChild(node.Compiler.CompileTree(child))
	}
	return out, false
}

// MarkupLabel reduces a heading to plain text suitable for a BBCode argument.
func MarkupLabel(value string) string {
	value = strings.NewReplacer("[", "(", "]", ")", "<", "‹", ">", "›").Replace(value)
	return strings.Join(strings.Fields(value), " ")
}

// Heading returns a tracker-owned default unless a plain-text replacement exists.
func Heading(labels map[string]string, key, standard string) string {
	if label := MarkupLabel(labels[key]); label != "" {
		return label
	}
	return standard
}

var analysisHeadings = regexp.MustCompile(`\[spoiler=(source_audio|Audio Plots|source_hdr|HDR plots)\]`)

// RelabelAnalysis updates the display headings of isolated analysis spoilers.
// The report text and image values inside the spoilers are unchanged.
func RelabelAnalysis(blocks, audio, hdr string) string {
	return formatAnalysisHeadings(blocks, audio, hdr, func(_, label string) string {
		return "[spoiler=" + label + "]"
	})
}

// MarkGeneratedSpoiler preserves section ownership when a configured heading
// replaces the built-in name. Empty inline formatting leaves its display unchanged.
func MarkGeneratedSpoiler(block string) string {
	return generatedSpoilerMarker + block
}

const generatedSpoilerMarker = "[b][i][u][/u][/i][/b]"

// RelabelGeneratedAnalysis keeps renamed analysis replaceable when the tracker retains spoiler markup.
func RelabelGeneratedAnalysis(blocks, audio, hdr string) string {
	return formatAnalysisHeadings(blocks, audio, hdr, func(_, label string) string {
		return MarkGeneratedSpoiler("[spoiler=" + label + "]")
	})
}

// RemoveMarkedGeneratedSpoilers removes only complete application-owned media
// blocks, preserving imported spoilers and literal examples.
func RemoveMarkedGeneratedSpoilers(value string) string {
	if !strings.Contains(value, generatedSpoilerMarker) {
		return value
	}
	masked, restore := maskDescriptionLiterals(value)
	var out strings.Builder
	last := 0
	for _, span := range topLevelSpoilers(masked) {
		mark := span[0] - len(generatedSpoilerMarker)
		if mark < last || mark > 0 && masked[mark-1] != '\n' || masked[mark:span[0]] != generatedSpoilerMarker {
			continue
		}
		out.WriteString(masked[last:mark])
		last = span[1]
	}
	out.WriteString(masked[last:])
	return restore(out.String())
}

// LabelAnalysisWithoutSpoilers emits configured headings as visible BBCode
// for a tracker that strips unsupported spoiler tags or their names.
func LabelAnalysisWithoutSpoilers(blocks, audio, hdr string) string {
	return formatAnalysisHeadings(blocks, audio, hdr, func(tag, label string) string {
		return "[b]" + label + "[/b]\n" + tag
	})
}

func formatAnalysisHeadings(blocks, audio, hdr string, format func(string, string) string) string {
	audio, hdr = MarkupLabel(audio), MarkupLabel(hdr)
	if audio == "" && hdr == "" {
		return blocks
	}
	return MapOutsideLiteralBlocks(blocks, func(fragment string) string {
		return analysisHeadings.ReplaceAllStringFunc(fragment, func(tag string) string {
			label := hdr
			if tag == "[spoiler=source_audio]" || tag == "[spoiler=Audio Plots]" {
				label = audio
			}
			if label == "" {
				return tag
			}
			return format(tag, label)
		})
	})
}
