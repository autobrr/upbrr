// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package azfamily

import (
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/config"
)

func TestBuildDescriptionRemovesImportedUpbrrSignature(t *testing.T) {
	got := buildDescription("Release notes\n[right][url=https://github.com/autobrr/upbrr][size=4]Uploaded by upbrr[/size][/url][/right]", config.DescriptionSettingsConfig{})
	if got != "Release notes" {
		t.Fatalf("unexpected description: %q", got)
	}
}

func TestBuildDescriptionRendersAudioAnalysisAfterNotes(t *testing.T) {
	t.Parallel()
	got := buildDescription("Release notes\n\n[spoiler=Audio Plots]\n[img]https://images.example.invalid/audio.png[/img]\n[code]Peak: -1 dB[/code]\n[/spoiler]", config.DescriptionSettingsConfig{})
	for _, token := range []string{"Release notes", "<details>", "<img", "https://images.example.invalid/audio.png", "<pre><code>Peak: -1 dB</code></pre>"} {
		if !strings.Contains(got, token) {
			t.Fatalf("missing %q in description %q", token, got)
		}
	}
	if strings.Index(got, "Release notes") > strings.Index(got, "<details>") {
		t.Fatalf("audio precedes notes: %q", got)
	}
}

func TestBuildDescriptionAudioPayload(t *testing.T) {
	t.Parallel()
	got := buildDescription("Release notes\n\n[spoiler=Audio Plots]\n[img]https://images.example.invalid/audio.png[/img]\n[code]Peak: -1 dB[/code]\n[/spoiler]", config.DescriptionSettingsConfig{})
	want := "Release notes<br>\n<details><summary>Audio Plots</summary><br /><img src=\"https://images.example.invalid/audio.png\" /><br /><pre><code>Peak: -1 dB</code></pre><br /></details>"
	if got != want {
		t.Fatalf("audio payload changed:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestAZDescriptionPreservesInternalBlankLines(t *testing.T) {
	const source = "First paragraph.\r\n \t\r\nSecond paragraph.\r\n\r\n\r\nThird paragraph."
	const wanted = "First paragraph.<br>\n<br>\nSecond paragraph.<br>\n<br>\n<br>\nThird paragraph."
	if got := buildDescription(source, config.DescriptionSettingsConfig{}); got != wanted {
		t.Fatalf("built AZ description = %q, want %q", got, wanted)
	}
}
