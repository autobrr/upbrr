// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package torrent

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/autobrr/go-torrent/metainfo"

	"github.com/autobrr/upbrr/pkg/api"
)

// maxNameHunks bounds how many name differences one explanation lists.
const maxNameHunks = 3

// DescribeReuseMismatch explains why torrent metainfo cannot supply the
// selected source unchanged, mirroring ValidateTorrentLayout. Content names are
// never changed to fit a torrent, so a differing name is reported, not fixed.
// It returns "" when the layout matches.
func DescribeReuseMismatch(inventory SubmissionContentInventory, sourcePath string, info metainfo.Info) string {
	if err := ValidatePieceMetadata(info); err != nil {
		if !info.HasV1() || info.HasV2() {
			return "only v1 torrents can be reused"
		}
		return "its torrent metadata is invalid"
	}
	if len(inventory.Files) == 0 {
		return ""
	}
	files := torrentContentPaths(info)
	if inventory.Scope == api.SubmissionContentScopeSingleFile {
		want := inventory.Files[0].TorrentPath
		if len(info.Files) == 0 {
			return nameMismatch("file name", want, info.BestName())
		}
		issue := fmt.Sprintf("the torrent puts the file in the folder %q", info.BestName())
		if len(files) > 1 {
			return issue + " with " + countFiles(len(files)-1, "other")
		}
		if name := files[0].path[strings.LastIndexByte(files[0].path, '/')+1:]; name != want {
			issue += "; " + nameMismatch("file name", want, name)
		}
		return issue
	}
	root := filepath.Base(filepath.Clean(strings.TrimSpace(sourcePath)))
	if len(info.Files) == 0 {
		return fmt.Sprintf("the torrent is a single file, but the selected source is the folder %q", root)
	}
	if info.BestName() != root {
		return nameMismatch("folder name", root, info.BestName())
	}
	declared := make(map[string]struct{}, len(files))
	for _, file := range files {
		declared[file.path] = struct{}{}
	}
	var missing []string
	for _, file := range inventory.Files {
		if _, ok := declared[file.TorrentPath]; ok {
			delete(declared, file.TorrentPath)
		} else {
			missing = append(missing, file.TorrentPath)
		}
	}
	extra := make([]string, 0, len(declared))
	for path := range declared {
		extra = append(extra, path)
	}
	slices.Sort(extra)
	switch {
	case len(missing) == 1 && len(extra) == 1:
		return nameMismatch("file path", missing[0], extra[0])
	case len(missing) > 0 && len(extra) > 0:
		return fmt.Sprintf("%s have other paths in the torrent, such as %q", countFiles(len(missing), "selected"), missing[0])
	case len(extra) > 0:
		return fmt.Sprintf("the torrent also contains %s, such as %q", countFiles(len(extra), "other"), extra[0])
	case len(missing) > 0:
		return fmt.Sprintf("the torrent lacks %s, such as %q", countFiles(len(missing), "selected"), missing[0])
	}
	return ""
}

// countFiles counts files with an adjective, such as "1 other file".
func countFiles(count int, adjective string) string {
	if count == 1 {
		return "1 " + adjective + " file"
	}
	return fmt.Sprintf("%d %s files", count, adjective)
}

// nameMismatch describes where a torrent name differs from the selected name,
// showing each differing word and the characters that differ.
func nameMismatch(subject, selected, torrent string) string {
	hunks := nameHunks(selected, torrent)
	if len(hunks) == 0 {
		return ""
	}
	parts := make([]string, 0, min(len(hunks), maxNameHunks)+1)
	for _, hunk := range hunks[:min(len(hunks), maxNameHunks)] {
		parts = append(parts, fmt.Sprintf("%q → %q, %s", hunk.selected, hunk.torrent, hunk.change))
	}
	if len(hunks) > maxNameHunks {
		parts = append(parts, fmt.Sprintf("and %d more", len(hunks)-maxNameHunks))
	}
	return fmt.Sprintf("%s differs (selected → torrent): %s", subject, strings.Join(parts, "; "))
}

// nameHunk is one differing part of two names with its surrounding word.
type nameHunk struct {
	selected string
	torrent  string
	change   string
}

// nameHunks aligns two names by their longest common subsequence and returns
// each difference widened to the word around it. Very long names are reported
// whole rather than aligned.
func nameHunks(selected, torrent string) []nameHunk {
	if selected == torrent {
		return nil
	}
	a, b := []rune(selected), []rune(torrent)
	if len(a)*len(b) > 1<<20 {
		return []nameHunk{{
			selected: selected,
			torrent:  torrent,
			change:   "the names differ",
		}}
	}
	lcs := make([][]int, len(a)+1)
	for i := range lcs {
		lcs[i] = make([]int, len(b)+1)
	}
	for i, r := range slices.Backward(a) {
		for j := len(b) - 1; j >= 0; j-- {
			if r == b[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	type gap struct{ a0, a1, b0, b1 int }
	var gaps []gap
	i, j, ai, bj := 0, 0, 0, 0
	flush := func(ni, nj int) {
		if ni > ai || nj > bj {
			gaps = append(gaps, gap{
				a0: ai,
				a1: ni,
				b0: bj,
				b1: nj,
			})
		}
	}
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			flush(i, j)
			i, j = i+1, j+1
			ai, bj = i, j
		case lcs[i+1][j] >= lcs[i][j+1]:
			i++
		default:
			j++
		}
	}
	flush(len(a), len(b))
	// Differences within one word are reported together.
	merged := make([]gap, 0, len(gaps))
	for _, g := range gaps {
		if n := len(merged); n > 0 && !slices.ContainsFunc(a[merged[n-1].a1:g.a0], nameSeparator) {
			merged[n-1].a1, merged[n-1].b1 = g.a1, g.b1
			continue
		}
		merged = append(merged, g)
	}
	hunks := make([]nameHunk, 0, len(merged))
	for index, g := range merged {
		lowest, highest := 0, len(a)
		if index > 0 {
			lowest = merged[index-1].a1
		}
		if index+1 < len(merged) {
			highest = merged[index+1].a0
		}
		lo, hi := g.a0, g.a1
		for lo > lowest && g.a0-lo < 16 && !nameSeparator(a[lo-1]) {
			lo--
		}
		for hi < highest && hi-g.a1 < 16 && !nameSeparator(a[hi]) {
			hi++
		}
		// Equal runs around a gap are identical in both names.
		hunks = append(hunks, nameHunk{
			selected: string(a[lo:hi]),
			torrent:  string(b[g.b0-(g.a0-lo) : g.b1+(hi-g.a1)]),
			change:   describeChange(string(a[g.a0:g.a1]), string(b[g.b0:g.b1])),
		})
	}
	return hunks
}

// describeChange names the characters a torrent has in place of the selected ones.
func describeChange(selected, torrent string) string {
	switch {
	case selected == "":
		return "the torrent adds " + describeChars(torrent)
	case torrent == "":
		return "the torrent omits " + describeChars(selected)
	case strings.EqualFold(selected, torrent):
		return "letter case differs"
	default:
		return fmt.Sprintf("the torrent has %s where the selected name has %s", describeChars(torrent), describeChars(selected))
	}
}

// describeChars quotes characters, naming whitespace that quotes hide.
func describeChars(value string) string {
	if strings.TrimSpace(value) == "" {
		if value == " " {
			return "a space"
		}
		return "whitespace"
	}
	return fmt.Sprintf("%q", value)
}

func nameSeparator(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(".-_()[]/", r)
}
