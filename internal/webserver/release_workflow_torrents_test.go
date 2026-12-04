// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package webserver

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/autobrr/upbrr/internal/config"
	"github.com/autobrr/upbrr/internal/redaction"
	"github.com/autobrr/upbrr/internal/releaseworkflow"
	"github.com/autobrr/upbrr/internal/torrentclient"
	"github.com/autobrr/upbrr/pkg/api"
)

type clientTorrentWorkflowCore struct {
	ReleaseWorkflowCapability
	activeInputCapability
	result api.ReleaseWorkflowCurrent
}

func (c clientTorrentWorkflowCore) CurrentReleaseWorkflow(context.Context, string, api.WorkflowID) (releaseworkflow.CommandResult, error) {
	return c.result, nil
}

func (c clientTorrentWorkflowCore) ContinueReleaseWorkflow(context.Context, string, api.ContinueReleaseWorkflowRequest) (releaseworkflow.CommandResult, error) {
	return c.result, nil
}

func TestReleaseWorkflowResponsesHideClientSavePathsOutsideBrowseRoots(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	server := testServerWithBackend(t, nil, config.Config{})
	parent := t.TempDir()
	root := filepath.Join(parent, "media")
	outside := filepath.Join(parent, "media-private")
	for _, path := range []string{root, outside} {
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	setTestBrowsePolicy(t, server, dbPath, joinBrowsePolicyRoots([]string{t.TempDir(), root}), false)
	allowed := api.ClientTorrentLocation{
		Client:   "Library",
		Name:     "Example.Release",
		InfoHash: "aaaa",
		SavePath: root,
	}
	hidden := api.ClientTorrentLocation{
		Client:   "Seedbox",
		Name:     "Example.Release from " + outside,
		InfoHash: "bbbb",
		SavePath: outside + string(filepath.Separator), // The client may include a trailing separator.
	}
	mapped := api.ClientTorrentLocation{
		Client:   "Mapped",
		Name:     "Example.Alternate",
		InfoHash: "cccc",
		SavePath: filepath.Join(root, "Example"),
	}
	windows := api.ClientTorrentLocation{
		Client:   "Remote",
		Name:     "Example.Release from z:/private/library",
		InfoHash: "dddd",
		SavePath: `Z:\Private\Library\`,
	}
	rawPrefix := filepath.Join(root, strings.Repeat("a", 32))
	rawSavePath := filepath.Join(rawPrefix, "private-library")
	redacted := api.ClientTorrentLocation{
		Client:   "Redacted",
		Name:     redaction.RedactValue("Example.Release from "+rawSavePath, nil),
		InfoHash: "eeee",
		SavePath: redaction.RedactValue(rawSavePath, nil),
	}
	torrents := []api.ClientTorrentLocation{allowed, hidden, mapped, windows, redacted}
	clients := map[string]config.TorrentClientConfig{
		"Library": {URL: "http://library.invalid"},
		"Seedbox": {},
		"Mapped": {
			URL:        "http://original.invalid",
			RemotePath: config.StringList{root},
			LocalPath:  config.StringList{outside},
		},
		"Remote":   {RemotePath: config.StringList{windows.SavePath}, LocalPath: config.StringList{root}},
		"Redacted": {RemotePath: config.StringList{rawPrefix}, LocalPath: config.StringList{outside}},
	}
	difference := api.TorrentSourceSizeDifference{
		Path:         "Extras/Trailer.mkv",
		LocalBytes:   10,
		TorrentBytes: 11,
	}
	sources := &api.ClientTorrentSources{Groups: []api.ClientTorrentGroup{
		{
			Status:   api.TorrentSourceSizeMatched,
			Reusable: true,
			Torrents: slices.Clone(torrents),
		},
		{Status: api.TorrentSourceSizeMismatched, Differences: []api.TorrentSourceSizeDifference{difference}},
	}}
	sources.SavePathAuthorities = make(map[string]api.WorkflowFingerprint)
	for _, torrent := range torrents[:4] {
		sources.SavePathAuthorities[api.TorrentSourceOptionValue(torrent.Client, torrent.InfoHash)] = torrentclient.SavePathAuthority(clients[torrent.Client], torrent.SavePath)
	}
	choices := []api.RequiredActionOption{
		{Value: "bbbb:Seedbox", Label: "Use " + hidden.Name + " on Seedbox at " + hidden.SavePath + " (bbbb)"},
		{Value: "cccc:Mapped", Label: "Use Example.Alternate on Mapped at " + mapped.SavePath + " (cccc)"},
		{Value: "dddd:Remote", Label: "Use " + windows.Name + " on Remote at " + windows.SavePath + " (dddd)"},
	}
	actions := []api.RequiredAction{{
		Kind:           api.RequiredActionSelectTorrentSource,
		TorrentSources: sources,
		Options:        slices.Clone(choices),
	}}
	release := api.ReleaseSnapshot{
		ID:               "release",
		WorkflowID:       "workflow",
		Revision:         1,
		FactInstructions: api.ReleaseFactInstructionSnapshotRef{ID: "facts", Revision: 1},
		Release: api.PreparedRelease{
			Generation: 1,
			Source:     api.SourceManifest{SourcePath: filepath.Join(root, "Example.mkv")},
		},
		Display:   api.PreparedReleaseDisplay{ClientTorrents: sources},
		CreatedAt: time.Now(),
	}
	var err error
	release.Fingerprint, err = release.ComputeFingerprint()
	if err != nil {
		t.Fatal(err)
	}
	canonicalFingerprint := release.Fingerprint
	core := clientTorrentWorkflowCore{result: api.ReleaseWorkflowCurrent{
		Release: &release,
		Workflow: api.ReleaseWorkflow{
			ID:              "workflow",
			Revision:        1,
			RequiredActions: actions,
		},
		Continuation: api.WorkflowContinuation{RequiredActions: actions},
	}}
	retained, err := json.Marshal(core.result)
	if err != nil {
		t.Fatal(err)
	}
	core.result = api.ReleaseWorkflowCurrent{}
	if err := json.Unmarshal(retained, &core.result); err != nil {
		t.Fatal(err)
	}
	core.activeInputCapability = &activeInputRouteFake{get: api.ActiveInputSnapshot{
		State:    api.ActiveInputActive,
		Revision: 1,
		Current:  &core.result,
	}}
	server.backend.replaceRuntime(config.Config{TorrentClients: clients}, CoreCapabilities{ReleaseWorkflow: core}, nil)
	tokens, err := newAPITokenStore([]APITokenCredential{{
		Token:   apiV1TestToken,
		OwnerID: "reader",
		Scopes:  []APITokenScope{APITokenScopeWorkflowRead},
	}})
	if err != nil {
		t.Fatal(err)
	}
	server.apiTokens = tokens
	mux := http.NewServeMux()
	server.registerReleaseWorkflowAppRoutes(mux)
	server.registerV1Routes(mux)

	const reloadPath = "/api/app/GetActiveInput"
	check := func(t *testing.T, method, path, body, wantInside string, unrestricted bool) {
		t.Helper()
		request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		request.Header.Set("Origin", "http://example.com")
		request.Header.Set("X-Csrf-Token", "test-csrf")
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "test-session"})
		request.Header.Set("Authorization", "Bearer "+apiV1TestToken)
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s returned %d", method, path, response.Code)
		}
		var active api.ActiveInputSnapshot
		var payload any = &active.Current
		if path == reloadPath {
			payload = &active
		}
		if err := json.Unmarshal(response.Body.Bytes(), payload); err != nil {
			t.Fatal(err)
		}
		result := active.Current
		if result == nil || result.Release == nil {
			t.Fatal("missing current release")
		}
		if err := result.Release.Validate(); err != nil {
			t.Error(err)
		}
		if gotCanonical := result.Release.Fingerprint == canonicalFingerprint; gotCanonical != unrestricted {
			t.Errorf("response has canonical fingerprint = %t, want %t", gotCanonical, unrestricted)
		}
		wantTorrents := slices.Clone(torrents)
		wantChoices := slices.Clone(choices)
		if !unrestricted {
			wantTorrents[0].SavePath = wantInside
			for i := 1; i < len(wantTorrents); i++ {
				wantTorrents[i].SavePath = ""
			}
			wantTorrents[1].Name = "Example.Release from [REDACTED]"
			wantTorrents[3].Name = wantTorrents[1].Name
			wantTorrents[4].Name = wantTorrents[1].Name
			wantChoices[0].Label = "Use Example.Release from [REDACTED] on Seedbox (bbbb)"
			wantChoices[1].Label = "Use Example.Alternate on Mapped (cccc)"
			wantChoices[2].Label = "Use Example.Release from [REDACTED] on Remote (dddd)"
		}
		actions := []api.RequiredAction{result.Workflow.RequiredActions[0], result.Continuation.RequiredActions[0]}
		for _, comparison := range []*api.ClientTorrentSources{result.Release.Display.ClientTorrents, actions[0].TorrentSources, actions[1].TorrentSources} {
			if len(comparison.SavePathAuthorities) != 0 {
				t.Error("response included private save path authority")
			}
			if got := comparison.Groups[0].Torrents; !slices.Equal(got, wantTorrents) {
				t.Errorf("torrent locations = %+v, want %+v", got, wantTorrents)
			}
			if comparison.Groups[1].Differences[0] != difference {
				t.Error("comparison changed torrent-relative evidence")
			}
		}
		for _, action := range actions {
			if !slices.Equal(action.Options, wantChoices) {
				t.Errorf("source options = %+v, want %+v", action.Options, wantChoices)
			}
		}
	}
	const currentPath = "/api/app/GetReleaseWorkflow"
	const currentBody = `{"workflowId":"workflow"}`
	t.Run("workflow", func(t *testing.T) { check(t, http.MethodPost, currentPath, currentBody, root, false) })
	t.Run("active input reload", func(t *testing.T) { check(t, http.MethodGet, reloadPath, "", root, false) })
	t.Run("active input reload after client replacement", func(t *testing.T) {
		replacement := maps.Clone(clients)
		replacement["Library"] = config.TorrentClientConfig{URL: "http://replacement.invalid"}
		replacement["Mapped"] = config.TorrentClientConfig{URL: clients["Mapped"].URL}
		server.backend.replaceRuntime(config.Config{TorrentClients: replacement}, CoreCapabilities{ReleaseWorkflow: core}, nil)
		check(t, http.MethodGet, reloadPath, "", "", false)
		server.backend.replaceRuntime(config.Config{TorrentClients: clients}, CoreCapabilities{ReleaseWorkflow: core}, nil)
	})
	t.Run("token", func(t *testing.T) { check(t, http.MethodGet, "/api/v1/workflows/workflow", "", root, false) })
	t.Run("continuation", func(t *testing.T) {
		check(t, http.MethodPost, "/api/app/ContinueReleaseWorkflow",
			`{"idempotencyKey":"test-key","goal":"prepared","authority":{"workflowId":"workflow","expectedRevision":1},"intent":{}}`, root, false)
	})
	t.Run("empty roots", func(t *testing.T) {
		setTestBrowsePolicy(t, server, dbPath, "", false)
		check(t, http.MethodPost, currentPath, currentBody, "", false)
	})
	t.Run("unrestricted", func(t *testing.T) {
		setTestBrowsePolicy(t, server, dbPath, "", true)
		check(t, http.MethodPost, currentPath, currentBody, root, true)
	})
}

func TestBrowseClientSavePathRejectsSymlinkAndTraversalEscapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	link := filepath.Join(root, "link")
	traversal := strings.Join([]string{link, "..", "missing"}, string(filepath.Separator)) // Preserve traversal components for the check.
	for _, path := range []string{traversal, filepath.Join("media", "release")} {
		if browseAllowsClientSavePath([]string{root}, path) {
			t.Fatal("save path with untrusted containment was allowed")
		}
	}
	t.Run("symlink", func(t *testing.T) {
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if browseAllowsClientSavePath([]string{root}, filepath.Join(link, "missing")) {
			t.Fatal("save path through an escaping symlink was allowed")
		}
	})
}
