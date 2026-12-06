// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/pkg/api"
)

const (
	cliTorrentMatchingHash    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cliTorrentSecondMatchHash = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	cliTorrentRenamedHash     = "cccccccccccccccccccccccccccccccccccccccc"
	cliTorrentMismatchedHash  = "dddddddddddddddddddddddddddddddddddddddd"
)

func cliTorrentChoiceTestAction() api.RequiredAction {
	return api.RequiredAction{
		ID:               "choose-torrent",
		WorkflowRevision: 7,
		Kind:             api.RequiredActionSelectTorrentSource,
		Status:           api.RequiredActionStatusPending,
		Prompt:           "Compare the selected files and client torrents.",
		TorrentSources: &api.ClientTorrentSources{
			SearchIncomplete: true,
			Groups: []api.ClientTorrentGroup{
				{
					Status:   api.TorrentSourceSizeMatched,
					Reusable: true,
					Torrents: []api.ClientTorrentLocation{
						{
							Client:      "remote",
							Name:        "Example.Remote.mkv",
							InfoHash:    strings.ToUpper(cliTorrentSecondMatchHash),
							SavePath:    "https://client.example/library?passkey=synthetic-torrent-secret",
							Reusable:    true,
							PieceLength: 2 << 20,
						},
						{
							Client:      "local",
							Name:        "Example.Film.mkv",
							InfoHash:    cliTorrentMatchingHash,
							SavePath:    filepath.Join("library", "local"),
							PieceLength: 1 << 20,
							DataLink:    api.TorrentDataHardlink,
							Reusable:    true,
						},
					},
				},
				{
					Status: api.TorrentSourceSizeMatched,
					Torrents: []api.ClientTorrentLocation{{
						Client:     "local",
						Name:       "Example.Renamed.mkv",
						InfoHash:   cliTorrentRenamedHash,
						SavePath:   filepath.Join("library", "renamed"),
						ReuseIssue: `file name differs: "Example  Film" versus "Example Film"`,
					}},
				},
				{
					Status: api.TorrentSourceSizeMismatched,
					Differences: []api.TorrentSourceSizeDifference{{
						Path:         "Example.Film.mkv",
						LocalBytes:   90,
						TorrentBytes: 100,
					}},
					Torrents: []api.ClientTorrentLocation{{
						Client:   "unavailable",
						Name:     "Comparison.Only.mkv",
						InfoHash: cliTorrentMismatchedHash,
					}},
				},
			},
		},
		Options: []api.RequiredActionOption{
			{Value: api.TorrentSourceOptionValue("remote", cliTorrentSecondMatchHash), Label: "Use Example.Remote.mkv on remote"},
			{Value: api.TorrentSourceOptionValue("local", cliTorrentMatchingHash), Label: "Use Example.Film.mkv on local"},
			{Value: api.TorrentSourceIgnoreClients, Label: "Ignore"},
			{Value: api.TorrentSourceConflictCancel, Label: "Cancel"},
		},
	}
}

func TestCLIPlainTorrentSourceChoiceUsesOfferedClientAndHash(t *testing.T) {
	action := cliTorrentChoiceTestAction()
	var output strings.Builder
	reader := bufio.NewReader(strings.NewReader("1\n" + action.Options[1].Value + "\n" + api.TorrentSourceIgnoreClients + "\n4\n"))
	presenter := &cliPlainPresenter{reader: reader, output: &output}
	session := &cliWorkflowSession{
		streams: cliIO{out: &cliPresentationWriter{Writer: &output, presenter: presenter}, presenter: presenter},
		intent:  cliWorkflowIntent{interaction: api.InteractionModeUnattendedConfirm},
	}
	for _, option := range action.Options {
		output.Reset()
		feedback, declined, err := session.collectCompositeUploadFeedback(t.Context(), reader, config.Config{}, api.NopLogger{}, action)
		answer := feedback.Response.TorrentSourceSelection
		if err != nil || declined || answer == nil || answer.Selection != option.Value ||
			feedback.Response.Kind != api.ReleaseWorkflowUploadFeedbackTorrentSourceSelection || feedback.Action.ID != action.ID ||
			feedback.Action.WorkflowRevision != action.WorkflowRevision {
			t.Fatalf("feedback = %+v, declined = %t, error = %v; want choice %q", feedback, declined, err, option.Value)
		}
	}
	transcript := output.String()
	for _, evidence := range []string{
		"Torrents unavailable for selection:",
		"- Example.Renamed.mkv on local",
		`file name differs: "Example  Film" versus "Example Film"`,
		"local 90 B; torrent 100 B (difference +10 B)",
		"- Comparison.Only.mkv on unavailable",
		"Some clients or torrents could not be checked.",
		"1. Example.Remote.mkv on remote\n     Keeps the selected input and pins this client torrent.",
		"2. Example.Film.mkv on local\n     Keeps the selected input and pins this client torrent.",
		"Save location: " + filepath.Join("library", "local"),
		"piece 1 MiB",
		"hardlink of the selected source",
		"3. Create a new torrent from the selected files\n     Keeps the selected input without using a client torrent.",
		"4. Cancel the workflow",
	} {
		if !strings.Contains(transcript, evidence) {
			t.Errorf("missing %q from torrent prompt:\n%s", evidence, transcript)
		}
	}
	if strings.Count(transcript, "Example.Remote.mkv on remote") != 1 || strings.Contains(transcript, "synthetic-torrent-secret") {
		t.Fatalf("torrent prompt repeated evidence or exposed a passkey:\n%s", transcript)
	}
}

func TestCLITUITorrentSourceDetailsFollowKeyboardSelection(t *testing.T) {
	action := cliTorrentChoiceTestAction()
	prompt := safeCLIPrompt(cliTorrentSourcePrompt(action))
	model := newCLITUIModel(t.Context(), newCLITUIBridge(), func() {}, nil, nil, false, false, true)
	model.Update(tea.WindowSizeMsg{Width: 160, Height: 48})
	reply := make(chan cliAnswer, 1)
	model.Update(cliPromptRequest{
		prompt: prompt,
		reply:  reply,
		done:   t.Context().Done(),
	})
	initial := ansi.Strip(model.View().Content)
	if !strings.Contains(initial, "1. Example.Remote.mkv on remote") ||
		!strings.Contains(initial, "piece 2 MiB") ||
		strings.Contains(initial, "synthetic-torrent-secret") {
		t.Fatalf("initial torrent evidence:\n%s", initial)
	}

	model.Update(modelKey(tea.KeyDown))
	selected := ansi.Strip(model.View().Content)
	if !strings.Contains(selected, "2. Example.Film.mkv on local") ||
		!strings.Contains(selected, "Save location: "+filepath.Join("library", "local")) ||
		strings.Contains(selected, "piece 2 MiB") {
		t.Fatal("torrent evidence after navigating did not match the selected option")
	}
	model.Update(modelKey(tea.KeyEnter))
	select {
	case answer := <-reply:
		if answer.Text != "2" {
			t.Fatal("TUI did not return option 2")
		}
	default:
		t.Fatal("TUI did not answer the highlighted torrent choice")
	}
}

func TestCLIUnattendedPreparationPrintsTorrentComparisonWithoutPrompting(t *testing.T) {
	action := cliTorrentChoiceTestAction()
	var output strings.Builder
	session := &cliWorkflowSession{
		current: releaseworkflow.CommandResult{Workflow: api.ReleaseWorkflow{RequiredActions: []api.RequiredAction{action}}},
		streams: cliIO{out: &output},
		intent:  cliWorkflowIntent{interaction: api.InteractionModeUnattended},
	}
	err := session.resolveTorrentSourceAction(t.Context(), api.PrepareInput{}, nil)
	transcript := output.String()
	if !errors.Is(err, errUnattendedTorrentSource) || !strings.Contains(transcript, "Example.Remote.mkv on remote") ||
		!strings.Contains(transcript, "local 90 B; torrent 100 B (difference +10 B)") ||
		!strings.Contains(transcript, "Some clients or torrents could not be checked.") ||
		strings.Contains(transcript, "Torrent source number") || strings.Contains(transcript, "synthetic-torrent-secret") {
		t.Fatalf("unattended preparation = %v, output:\n%s", err, transcript)
	}
}
