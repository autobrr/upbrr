// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package bt

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func TestProcessBTGroupPageKeepsAmbiguousFlatFiles(t *testing.T) {
	t.Parallel()

	const fileList = `
<table>
  <tr id="torrent42"><td><a onclick="gtoggle()">Episodes</a></td></tr>
  {{other}}
</table>
<div id="files_42">
  <table class="filelist_table">
    <tr class="colhead_dark"><td>File</td></tr>
    <tr><td>Example.Show.S01E01.1080p-GRP.mkv</td></tr>
    <tr><td>Example.Show.S01E02.1080p-GRP.mkv</td></tr>
  </table>
</div>`

	const unparsedRelease = `<tr id="torrent43"><td><a onclick="gtoggle()">Unparsed release</a></td></tr>`
	for _, tc := range []struct {
		name  string
		other string
	}{
		{"multiple flat filenames", ""},
		{"multiple filenames cannot stand in for an unparsed release", unparsedRelease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, err := html.Parse(strings.NewReader(strings.Replace(fileList, "{{other}}", tc.other, 1)))
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}

			var found []string
			if processBTGroupPage(root, &found) {
				t.Error("an ambiguous file list cannot establish completeness")
			}
			want := []string{"Example.Show.S01E01.1080p-GRP.mkv", "Example.Show.S01E02.1080p-GRP.mkv"}
			if !slices.Equal(found, want) {
				t.Fatalf("found items = %v, want %v", found, want)
			}
		})
	}
}
