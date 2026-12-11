// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/autobrr/upbrr/internal/webserver"
	"github.com/autobrr/upbrr/pkg/api"
)

func TestParseCLIOptionsCompatibilityFlags(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"-ua", "-uac", "-sdc", "-sda", "--tmdb", "123", "--imdb", "tt456", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !opts.Unattended || !opts.UnattendedConfirm || !opts.SkipDupeCheck || !opts.SkipDupeAsActual {
		t.Fatalf("expected compatibility flags parsed: %#v", opts)
	}
	if len(paths) != 1 || paths[0] != "movie.mkv" {
		t.Fatalf("unexpected paths: %#v", paths)
	}
	if !visited["unattended"] || !visited["unattended_confirm"] || !visited["skip-dupe-check"] || !visited["skip-dupe-asking"] {
		t.Fatalf("unexpected visited flags: %#v", visited)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.Options.InteractionMode != api.InteractionModeUnattendedConfirm {
		t.Fatalf("expected unattended confirm interaction mode, got %q", req.Options.InteractionMode)
	}
	if !req.SkipDupeCheck || !req.SkipDupeAsActual {
		t.Fatalf("expected dupe flags to propagate into request, got %#v", req)
	}
	if req.ExternalIDOverrides.TMDBID == nil || *req.ExternalIDOverrides.TMDBID != 123 {
		t.Fatalf("expected tmdb override 123, got %#v", req.ExternalIDOverrides.TMDBID)
	}
	if req.ExternalIDOverrides.IMDBID == nil || *req.ExternalIDOverrides.IMDBID != 456 {
		t.Fatalf("expected imdb override 456, got %#v", req.ExternalIDOverrides.IMDBID)
	}
}

func TestParseCLIOptionsRejectsRemovedDoubleDupeFlags(t *testing.T) {
	for _, flag := range []string{"--double-dupe-check", "-double-dupe-check", "-ddc", "--ddc"} {
		t.Run(flag, func(t *testing.T) {
			_, _, _, err := parseCLIOptions([]string{flag, "Example.Release.2026.mkv"})
			if err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
				t.Fatalf("parse = %v, want unknown flag for %s", err, flag)
			}
		})
	}
}

func TestParseCLIOptionsPreservesLegacyDashAndChangedSemantics(t *testing.T) {
	args := []string{
		"-category", "MOVIE",
		"Example.Release.2026.1080p-GRP",
		"--screens=0",
		"-debug=false",
		"--",
		"-literal-path",
	}
	original := slices.Clone(args)
	opts, visited, paths, err := parseCLIOptions(args)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.Category != "MOVIE" || opts.Screens != 0 || opts.Debug {
		t.Fatalf("options = %#v", opts)
	}
	for _, name := range []string{"category", "screens", "debug"} {
		if !visited[name] {
			t.Fatalf("changed flags = %#v, missing %q", visited, name)
		}
	}
	if !slices.Equal(paths, []string{"Example.Release.2026.1080p-GRP", "-literal-path"}) {
		t.Fatalf("paths = %#v", paths)
	}
	if !slices.Equal(args, original) {
		t.Fatalf("input mutated: got %#v want %#v", args, original)
	}
}

func TestParseCLIOptionsOpaqueFlagValueAndAliasLastWins(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"-config", "-sc", "--screens=2", "-s=3", "Example.Release.2026.1080p-GRP"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.ConfigPath != "-sc" || opts.SiteCheck || opts.Screens != 3 {
		t.Fatalf("options = %#v", opts)
	}
	if !visited["config"] || visited["site-check"] || !visited["screens"] {
		t.Fatalf("changed flags = %#v", visited)
	}
	if !slices.Equal(paths, []string{"Example.Release.2026.1080p-GRP"}) {
		t.Fatalf("paths = %#v", paths)
	}
}

func TestParseCLIOptionsRejectsMalformedThreeDashFlag(t *testing.T) {
	_, _, _, err := parseCLIOptions([]string{"---debug", "Example.Release.2026.1080p-GRP"})
	if err == nil || !strings.Contains(err.Error(), "bad flag syntax") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseServeOptionsDevNoAuth(t *testing.T) {
	opts, visited, err := parseServeOptions([]string{"--dev-no-auth"})
	if err != nil {
		t.Fatalf("parse serve options: %v", err)
	}
	if !opts.DevNoAuth {
		t.Fatalf("expected dev-no-auth to parse, got %#v", opts)
	}
	if !visited["dev-no-auth"] {
		t.Fatalf("expected dev-no-auth visited flag, got %#v", visited)
	}
}

func TestParseServeOptionsStopsAtFirstPositional(t *testing.T) {
	opts, visited, err := parseServeOptions([]string{"extra", "--host", "127.0.0.1"})
	if err != nil {
		t.Fatalf("parse serve options: %v", err)
	}
	if opts.Host != "" || visited["host"] {
		t.Fatalf("trailing host flag was parsed: opts=%#v visited=%#v", opts, visited)
	}
}

func TestParseServeOptionsAddressHostPort(t *testing.T) {
	opts, visited, err := parseServeOptions([]string{"--addr", "0.0.0.0:9090", "--host", "localhost", "--port", "7481", "--base-url", "https://example.test/upbrr/", "--persist-listen", "--persist-web-config"})
	if err != nil {
		t.Fatalf("parse serve options: %v", err)
	}
	if opts.Addr != "0.0.0.0:9090" || opts.Host != "localhost" || opts.Port != 7481 || opts.BaseURL != "https://example.test/upbrr/" || !opts.PersistListen || !opts.PersistWebConfig {
		t.Fatalf("unexpected serve options: %#v", opts)
	}
	for _, name := range []string{"addr", "host", "port", "base-url", "persist-listen", "persist-web-config"} {
		if !visited[name] {
			t.Fatalf("expected %s visited flag, got %#v", name, visited)
		}
	}
}

func TestParseServeOptionsPortUsesDecimalSyntax(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want int
	}{
		{
			name: "separate value",
			args: []string{"--port", "080"},
			want: 80,
		},
		{
			name: "equals value",
			args: []string{"--port=010"},
			want: 10,
		},
		{
			name: "leading zero nine",
			args: []string{"--port", "009"},
			want: 9,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, visited, err := parseServeOptions(tc.args)
			if err != nil {
				t.Fatalf("parse serve options: %v", err)
			}
			if opts.Port != tc.want {
				t.Fatalf("port = %d, want %d", opts.Port, tc.want)
			}
			if !visited["port"] {
				t.Fatalf("expected port visited flag, got %#v", visited)
			}
		})
	}
}

func TestParseServeOptionsRejectsNonDecimalPort(t *testing.T) {
	_, _, err := parseServeOptions([]string{"--port", "0x50"})
	if err == nil || !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("expected invalid port error, got %v", err)
	}
}

func TestApplyServeOptionOverridesAddress(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Addr: "0.0.0.0:9090"}, map[string]bool{"addr": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "0.0.0.0" || cfg.Port != 9090 {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
}

func TestApplyServeOptionOverridesAddressWithBaseURL(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{
		Addr:    "0.0.0.0:9090",
		BaseURL: " https://example.test/upbrr/ ",
	}, map[string]bool{"addr": true, "base-url": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "0.0.0.0" || cfg.Port != 9090 || cfg.BaseURL != "https://example.test/upbrr/" {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
}

func TestApplyServeOptionOverridesAddressMatrix(t *testing.T) {
	cases := []struct {
		name string
		addr string
		host string
		port int
	}{
		{
			name: "host port",
			addr: "localhost:9090",
			host: "localhost",
			port: 9090,
		},
		{
			name: "colon port shorthand",
			addr: ":9091",
			host: "0.0.0.0",
			port: 9091,
		},
		{
			name: "bracketed ipv6",
			addr: "[::1]:9092",
			host: "::1",
			port: 9092,
		},
		{
			name: "scoped ipv6",
			addr: "[fe80::1%zone]:9093",
			host: "fe80::1%zone",
			port: 9093,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Addr: tc.addr}, map[string]bool{"addr": true})
			if err != nil {
				t.Fatalf("apply serve overrides: %v", err)
			}
			if cfg.Host != tc.host || cfg.Port != tc.port {
				t.Fatalf("unexpected web config: %#v", cfg)
			}
		})
	}
}

func TestApplyServeOptionOverridesHostPort(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Host: "[::1]", Port: 9091}, map[string]bool{"host": true, "port": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "::1" || cfg.Port != 9091 {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
}

func TestApplyServeOptionOverridesBaseURL(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{BaseURL: " https://example.test/upbrr/ "}, map[string]bool{"base-url": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.BaseURL != "https://example.test/upbrr/" {
		t.Fatalf("base url = %q, want trimmed configured URL", cfg.BaseURL)
	}
}

func TestApplyServeEnvOverrides(t *testing.T) {
	cfg, err := applyServeEnvOverrides(
		webserver.DefaultCLIConfig(),
		serveEnvOptions{
			Host:           "0.0.0.0",
			Port:           "9090",
			BaseURL:        " /upbrr/?token=secret#frag ",
			OpenBrowser:    "false",
			TrustedProxies: "127.0.0.1, 10.0.0.0/8",
		},
		map[string]bool{
			"host":            true,
			"port":            true,
			"base-url":        true,
			"open-browser":    true,
			"trusted-proxies": true,
		},
	)
	if err != nil {
		t.Fatalf("apply serve env overrides: %v", err)
	}
	if cfg.Host != "0.0.0.0" || cfg.Port != 9090 || cfg.BaseURL != "/upbrr" || cfg.OpenBrowser {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
	if len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[0] != "127.0.0.1" || cfg.TrustedProxies[1] != "10.0.0.0/8" {
		t.Fatalf("trusted proxies = %#v", cfg.TrustedProxies)
	}
}

func TestApplyServeEnvOverridesRejectsEmptyBaseURL(t *testing.T) {
	stored := webserver.DefaultCLIConfig()
	stored.BaseURL = "/stored/"

	_, err := applyServeEnvOverrides(
		stored,
		serveEnvOptions{BaseURL: " \t "},
		map[string]bool{"base-url": true},
	)
	if err == nil || !strings.Contains(err.Error(), "UPBRR_WEB_BASE_URL cannot be empty") {
		t.Fatalf("expected empty UPBRR_WEB_BASE_URL error, got %v", err)
	}
}

func TestApplyServeOptionOverridesCLIOverridesEnv(t *testing.T) {
	envCfg, err := applyServeEnvOverrides(
		webserver.DefaultCLIConfig(),
		serveEnvOptions{
			Host:    "0.0.0.0",
			Port:    "9090",
			BaseURL: "/env/",
		},
		map[string]bool{
			"host":     true,
			"port":     true,
			"base-url": true,
		},
	)
	if err != nil {
		t.Fatalf("apply serve env overrides: %v", err)
	}
	cfg, err := applyServeOptionOverrides(
		envCfg,
		serveOptions{
			Host:    "127.0.0.1",
			Port:    9191,
			BaseURL: "/cli/",
		},
		map[string]bool{
			"host":     true,
			"port":     true,
			"base-url": true,
		},
	)
	if err != nil {
		t.Fatalf("apply serve option overrides: %v", err)
	}
	if cfg.Host != "127.0.0.1" || cfg.Port != 9191 || cfg.BaseURL != "/cli" {
		t.Fatalf("CLI did not override env config: %#v", cfg)
	}
}

func TestApplyServeOverridesReplaceInvalidPersistedBaseURL(t *testing.T) {
	persisted := webserver.DefaultCLIConfig()
	persisted.BaseURL = "javascript:alert(1)"

	envCfg, err := applyServeEnvOverrides(
		persisted,
		serveEnvOptions{BaseURL: "/env/"},
		map[string]bool{"base-url": true},
	)
	if err != nil {
		t.Fatalf("apply serve env overrides: %v", err)
	}
	if envCfg.BaseURL != "/env" {
		t.Fatalf("env base URL override = %q, want /env", envCfg.BaseURL)
	}

	cliCfg, err := applyServeOptionOverrides(
		persisted,
		serveOptions{BaseURL: "/cli/"},
		map[string]bool{"base-url": true},
	)
	if err != nil {
		t.Fatalf("apply serve option overrides: %v", err)
	}
	if cliCfg.BaseURL != "/cli" {
		t.Fatalf("CLI base URL override = %q, want /cli", cliCfg.BaseURL)
	}
}

func TestApplyServeOptionOverridesHostPortScopedIPv6(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Host: "[fe80::1%zone]", Port: 9091}, map[string]bool{"host": true, "port": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "fe80::1%zone" || cfg.Port != 9091 {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
	if got := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)); got != "[fe80::1%zone]:9091" {
		t.Fatalf("unexpected bind address: %q", got)
	}
}

func TestApplyServeOptionOverridesHostPortIPv4MappedIPv6(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Host: "[::ffff:127.0.0.1]", Port: 9091}, map[string]bool{"host": true, "port": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "::ffff:127.0.0.1" || cfg.Port != 9091 {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
	if got := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)); got != "[::ffff:127.0.0.1]:9091" {
		t.Fatalf("unexpected bind address: %q", got)
	}
}

func TestApplyServeOptionOverridesAddressScopedIPv6ProducesValidBindAddress(t *testing.T) {
	cfg, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), serveOptions{Addr: "[fe80::1%zone]:9093"}, map[string]bool{"addr": true})
	if err != nil {
		t.Fatalf("apply serve overrides: %v", err)
	}
	if cfg.Host != "fe80::1%zone" || cfg.Port != 9093 {
		t.Fatalf("unexpected web config: %#v", cfg)
	}
	if got := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)); got != "[fe80::1%zone]:9093" {
		t.Fatalf("unexpected bind address: %q", got)
	}
}

func TestApplyServeOptionOverridesRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name    string
		opts    serveOptions
		visited map[string]bool
		want    string
	}{
		{
			name:    "addr with host",
			opts:    serveOptions{Addr: "localhost:7480", Host: "localhost"},
			visited: map[string]bool{"addr": true, "host": true},
			want:    "--addr cannot be used",
		},
		{
			name:    "empty host",
			opts:    serveOptions{Host: " "},
			visited: map[string]bool{"host": true},
			want:    "--host cannot be empty",
		},
		{
			name:    "host includes port",
			opts:    serveOptions{Host: "localhost:7480"},
			visited: map[string]bool{"host": true},
			want:    "--host cannot include a port",
		},
		{
			name:    "scoped ipv6 hostport",
			opts:    serveOptions{Host: "fe80::1%zone:9090"},
			visited: map[string]bool{"host": true},
			want:    "--host cannot include a port",
		},
		{
			name:    "invalid port",
			opts:    serveOptions{Port: 70000},
			visited: map[string]bool{"port": true},
			want:    "invalid port",
		},
		{
			name:    "invalid addr",
			opts:    serveOptions{Addr: "localhost"},
			visited: map[string]bool{"addr": true},
			want:    "--addr must be host:port",
		},
		{
			name:    "unbracketed ipv6 addr",
			opts:    serveOptions{Addr: "::1:9090"},
			visited: map[string]bool{"addr": true},
			want:    "--addr must be host:port",
		},
		{
			name:    "empty base url",
			opts:    serveOptions{BaseURL: " "},
			visited: map[string]bool{"base-url": true},
			want:    "--base-url cannot be empty",
		},
		{
			name:    "invalid base url",
			opts:    serveOptions{BaseURL: "javascript:alert(1)"},
			visited: map[string]bool{"base-url": true},
			want:    "http or https",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := applyServeOptionOverrides(webserver.DefaultCLIConfig(), tc.opts, tc.visited)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestParseServeHostRejectsMalformedBrackets(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		host string
		want string
	}{
		{
			name: "leading bracket only",
			host: "[::1",
			want: "invalid bracket syntax",
		},
		{
			name: "trailing bracket only",
			host: "::1]",
			want: "invalid bracket syntax",
		},
		{
			name: "nested brackets",
			host: "[[::1]]",
			want: "invalid bracket syntax",
		},
		{
			name: "empty brackets",
			host: "[]",
			want: "invalid bracket syntax",
		},
		{
			name: "bracketed hostname",
			host: "[localhost]",
			want: "IPv6 literals",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := parseServeHost(tc.host)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parseServeHost(%q) error = %v, want substring %q", tc.host, err, tc.want)
			}
		})
	}
}

func TestParseServeHostRejectsInvalidColonHosts(t *testing.T) {
	t.Parallel()

	for _, host := range []string{"foo:bar:baz", "::1:http", "fe80::1%zone:9090", "::ffff:127.0.0.1:9090", "::ffff:127.0.0.999", "localhost:"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			_, err := parseServeHost(host)
			if err == nil || !strings.Contains(err.Error(), "cannot include a port") {
				t.Fatalf("parseServeHost(%q) error = %v, want port rejection", host, err)
			}
		})
	}
}

func TestParseServeHostPreservesValidIPv6(t *testing.T) {
	t.Parallel()

	cases := []struct {
		host string
		want string
	}{
		{host: "::1", want: "::1"},
		{host: "::1:9090", want: "::1:9090"},
		{host: "2001:db8::1234", want: "2001:db8::1234"},
		{host: "[2001:db8::1234]", want: "2001:db8::1234"},
		{host: "[::1]", want: "::1"},
		{host: "::ffff:127.0.0.1", want: "::ffff:127.0.0.1"},
		{host: "[::ffff:127.0.0.1]", want: "::ffff:127.0.0.1"},
		{host: "fe80::1%zone", want: "fe80::1%zone"},
		{host: "[fe80::1%zone]", want: "fe80::1%zone"},
	}

	for _, tc := range cases {
		t.Run(tc.host, func(t *testing.T) {
			t.Parallel()
			got, err := parseServeHost(tc.host)
			if err != nil {
				t.Fatalf("parseServeHost(%q): %v", tc.host, err)
			}
			if got != tc.want {
				t.Fatalf("parseServeHost(%q) = %q, want %q", tc.host, got, tc.want)
			}
		})
	}
}

func TestParseCLIOptionsExportConfigPlaintext(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--export-config", "out.yaml", "--export-config-plaintext"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !opts.ExportConfigPlaintext {
		t.Fatalf("expected export-config-plaintext to parse, got %#v", opts)
	}
	if !visited["export-config"] || !visited["export-config-plaintext"] {
		t.Fatalf("unexpected visited flags: %#v", visited)
	}
	if len(paths) != 0 {
		t.Fatalf("expected no positional paths, got %#v", paths)
	}
}

func TestParseCLIOptionsRejectsExportConfigPlaintextWithoutExportConfig(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--export-config-plaintext"}); err == nil {
		t.Fatal("expected --export-config-plaintext without --export-config to fail")
	}
}

func TestParseCLIOptionsRejectsExportConfigPlaintextWithEmptyExportConfig(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--export-config", "", "--export-config-plaintext"}); err == nil {
		t.Fatal("expected --export-config-plaintext with empty --export-config value to fail")
	}
}

func TestParseCLIOptionsPythonAliases(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"-s", "6",
		"-c", "tv",
		"-t", "webdl",
		"-res", "1080p",
		"-g", "NTb",
		"-serv", "NF",
		"-ns",
		"-reg", "A",
		"-year", "2024",
		"-cll", "trace",
		"-met", "Pilot",
		"--repack", "REPACK",
		"show.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(paths) != 1 || paths[0] != "show.mkv" {
		t.Fatalf("unexpected paths: %#v", paths)
	}
	if opts.Screens != 6 || opts.Category != "tv" || opts.Type != "webdl" || opts.Resolution != "1080p" {
		t.Fatalf("unexpected parsed aliases: %#v", opts)
	}
	if opts.Tag != "NTb" || opts.Service != "NF" || !opts.NoSeed || opts.Region != "A" {
		t.Fatalf("unexpected parsed alias values: %#v", opts)
	}
	if opts.ManualYear != 2024 || opts.EpisodeTitle != "Pilot" || opts.Edition != "REPACK" {
		t.Fatalf("expected python alias values to populate canonical fields: %#v", opts)
	}
	if opts.ConsoleLogLevel != "trace" {
		t.Fatalf("expected console log level alias to populate canonical field, got %q", opts.ConsoleLogLevel)
	}
	for _, name := range []string{"screens", "category", "type", "resolution", "tag", "service", "no-seed", "region", "manual-year", "console-log-level", "episode-title", "edition"} {
		if !visited[name] {
			t.Fatalf("expected alias %q to resolve to canonical visited key, got %#v", name, visited)
		}
	}
}

func TestBuildCLIRequestKeepsDebugAdapterLocalAndPropagatesOnlyID(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--debug", "--onlyID", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if !opts.Debug {
		t.Fatal("expected CLI debug mode enabled")
	}
	if !req.Options.OnlyID {
		t.Fatalf("expected onlyID to propagate, got %#v", req.Options)
	}
	if req.Options.RunLogLevel != "" {
		t.Fatalf("expected run log level unset when flag omitted, got %q", req.Options.RunLogLevel)
	}
}

func TestParseCLIOptionsFlagsAfterPath(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"movie.mkv", "--debug", "-dtmp"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(paths) != 1 || paths[0] != "movie.mkv" {
		t.Fatalf("unexpected paths: %#v", paths)
	}
	if !opts.Debug || !opts.DeleteTmp {
		t.Fatalf("expected trailing flags to parse, got %#v", opts)
	}
	if !visited["debug"] || !visited["delete-tmp"] {
		t.Fatalf("expected trailing flags visited, got %#v", visited)
	}
	if _, err := buildCLIRequest(opts, visited, paths, 4); err != nil {
		t.Fatalf("build request: %v", err)
	}
	if !opts.Debug {
		t.Fatal("expected trailing debug to remain adapter-local")
	}
}

func TestParseCLIOptionsRejectsUnknownFlagAfterPath(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"movie.mkv", "--typo-flag"}); err == nil {
		t.Fatal("expected unknown trailing flag to fail")
	}
}

func TestParseCLIOptionsLogLevel(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--log-level", "trace", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !visited["log-level"] {
		t.Fatalf("expected log-level visited flag, got %#v", visited)
	}
	if opts.LogLevel != "trace" {
		t.Fatalf("expected normalized log level trace, got %q", opts.LogLevel)
	}
}

func TestParseCLIOptionsRejectsInvalidLogLevel(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--log-level", "verbose", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid log level to fail")
	}
}

func TestParseCLIOptionsConsoleLogLevel(t *testing.T) {
	opts, visited, _, err := parseCLIOptions([]string{"--console-log-level=", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !visited["console-log-level"] {
		t.Fatalf("expected console-log-level visited flag, got %#v", visited)
	}
	if opts.ConsoleLogLevel != "info" {
		t.Fatalf("expected explicit empty console log level to normalize to info, got %q", opts.ConsoleLogLevel)
	}
}

func TestParseCLIOptionsRejectsInvalidConsoleLogLevel(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--console-log-level", "verbose", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid console log level to fail")
	}
}

func TestParseCLIOptionsRejectsSingleDashConsoleLogLevel(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"-console-log-level", "trace", "movie.mkv"}); err == nil {
		t.Fatal("expected single-dash console log level to fail")
	}
}

func TestBuildCLIRequestPropagatesRunLogLevel(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--debug", "--log-level", "trace", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.Options.RunLogLevel != "trace" {
		t.Fatalf("expected run log level trace, got %q", req.Options.RunLogLevel)
	}
	if !opts.Debug {
		t.Fatal("expected CLI debug mode enabled")
	}
}

func TestBuildCLIRequestPreservesCombinedDebugModifiers(t *testing.T) {
	for _, test := range []struct {
		name       string
		args       []string
		wantNoSeed bool
	}{
		{name: "default injection", args: []string{"--debug", "-siu", "-s", "0", "movie.mkv"}},
		{
			name:       "no seed",
			args:       []string{"--debug", "-ns", "-siu", "-s", "0", "movie.mkv"},
			wantNoSeed: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts, visited, paths, err := parseCLIOptions(test.args)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			req, err := buildCLIRequest(opts, visited, paths, opts.Screens)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			if !opts.Debug {
				t.Fatal("expected debug to remain an adapter-local operation choice")
			}
			if req.Options.NoSeed != test.wantNoSeed || req.Options.Screens != 0 {
				t.Fatalf("combined debug modifiers lost from upload options: %#v", req.Options)
			}
			if req.ImageHostOverrides.SkipUpload == nil || !*req.ImageHostOverrides.SkipUpload {
				t.Fatalf("combined debug image-host override lost: %#v", req.ImageHostOverrides)
			}
		})
	}
}

func TestBuildCLIRequestSkipAutoTorrent(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--skip_auto_torrent", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if !req.Options.SkipAutoTorrent {
		t.Fatalf("expected skip_auto_torrent to propagate, got %#v", req.Options)
	}
}

func TestBuildCLIRequestCaptureDVDMenus(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--get-dvd-menus", "Example.Release.2026.1080p-GRP"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !visited["get-dvd-menus"] {
		t.Fatalf("expected get-dvd-menus visited, got %#v", visited)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if !req.Options.CaptureDVDMenus {
		t.Fatalf("expected capture option, got %#v", req.Options)
	}
}

func TestBuildCLIRequestKeepFolderWithSRT(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"-kf", "--include-srt", "movie-folder"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !visited["keep-folder"] {
		t.Fatalf("expected keep-folder visited, got %#v", visited)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if !req.Options.KeepFolder || !req.Options.IncludeSRT {
		t.Fatalf("expected keep-folder and include-srt to propagate, got %#v", req.Options)
	}
}

func TestBuildCLIRequestExecutionOptions(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--queue", "daily",
		"--limit-queue", "3",
		"--site-check",
		"--site-upload", "blu",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.Execution.QueueName != "daily" {
		t.Fatalf("expected queue name daily, got %q", req.Execution.QueueName)
	}
	if req.Execution.QueueLimit != 3 {
		t.Fatalf("expected queue limit 3, got %d", req.Execution.QueueLimit)
	}
	if !req.Execution.SiteCheck {
		t.Fatalf("expected site-check enabled, got %#v", req.Execution)
	}
	if req.Execution.SiteUploadTracker != "BLU" {
		t.Fatalf("expected site upload tracker BLU, got %q", req.Execution.SiteUploadTracker)
	}
	if len(req.Trackers) != 1 || req.Trackers[0] != "BLU" {
		t.Fatalf("expected site-upload tracker to override request trackers, got %#v", req.Trackers)
	}
}

func TestCLIRejectsRemovedFlags(t *testing.T) {
	for _, flag := range []string{"--dry-run", "--not-anime", "--not-anime=false", "-not-anime"} {
		t.Run(flag, func(t *testing.T) {
			if _, _, _, err := parseCLIOptions([]string{flag, "movie.mkv"}); err == nil {
				t.Fatal("removed flag was accepted")
			}
			result := executeCLIForTest(t.Context(), t, []string{flag, "--help"})
			if result.err == nil || !strings.Contains(result.stderr, "flag provided but not defined") {
				t.Fatalf("command returned %v, stderr %q; want unknown flag", result.err, result.stderr)
			}
		})
	}
}

func TestCLIAnimeCorrection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		want  *bool
	}{
		{name: "automatic"},
		{
			name:  "anime",
			flags: []string{"--anime"},
			want:  boolPtr(true),
		},
		{
			name:  "non-anime",
			flags: []string{"--anime=false"},
			want:  boolPtr(false),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, visited, paths, err := parseCLIOptions(append(tc.flags, "movie.mkv"))
			if err != nil {
				t.Fatal(err)
			}
			req, err := buildCLIRequest(opts, visited, paths, 4)
			if err != nil {
				t.Fatal(err)
			}
			values, err := buildCLIInputCorrectionValues(opts, visited)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []*bool{req.MetadataOverrides.Anime, values.Metadata.Anime} {
				if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
					t.Fatalf("anime correction = %v; want %v", got, tc.want)
				}
			}
		})
	}
}

func TestCLIPlainSeasonEpisodeCorrections(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
		want  api.ReleaseNameOverrides
	}{
		{"season only", []string{"--season", "2"}, api.ReleaseNameOverrides{Season: new("2")}},
		{"episode only", []string{"--episode", "5"}, api.ReleaseNameOverrides{Episode: new("5")}},
		{"both", []string{"--season", "5", "--episode", "5"}, api.ReleaseNameOverrides{Season: new("5"), Episode: new("5")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, visited, paths, err := parseCLIOptions(append(tc.flags, "Example.Series.S01E01.mkv"))
			if err != nil {
				t.Fatal(err)
			}
			req, err := buildCLIRequest(opts, visited, paths, 4)
			if err != nil {
				t.Fatal(err)
			}
			values, err := buildCLIInputCorrectionValues(opts, visited)
			if err != nil {
				t.Fatal(err)
			}
			for _, got := range []api.ReleaseNameOverrides{req.ReleaseNameOverrides, values.ReleaseName} {
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("episode coordinate corrections = %#v, want %#v", got, tc.want)
				}
			}
		})
	}
}

func TestParseCLIOptionsRejectsNegativeQueueLimit(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--limit-queue", "-1", "movie.mkv"}); err == nil {
		t.Fatal("expected negative limit-queue to fail")
	}
}

func TestParseCLIOptionsWhitespaceQueueRejected(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--queue", "   ", "movie.mkv"}); err == nil {
		t.Fatal("expected whitespace-only --queue to fail")
	}
}

func TestParseCLIOptionsQueueTrimsAndStores(t *testing.T) {
	opts, _, _, err := parseCLIOptions([]string{"--queue", "  daily  ", "root"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if opts.QueueName != "daily" {
		t.Fatalf("expected trimmed queue name %q, got %q", "daily", opts.QueueName)
	}
}

func TestBuildCLIRequestTMDBCompatibilityParsing(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--tmdb", "movie/123", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ExternalIDOverrides.TMDBID == nil || *req.ExternalIDOverrides.TMDBID != 123 {
		t.Fatalf("expected tmdb override 123, got %#v", req.ExternalIDOverrides.TMDBID)
	}
	if req.ReleaseNameOverrides.Category == nil || *req.ReleaseNameOverrides.Category != "MOVIE" {
		t.Fatalf("expected tmdb category inference, got %#v", req.ReleaseNameOverrides.Category)
	}
}

func TestCLIExplicitCategoryOverridesTMDBHint(t *testing.T) {
	for _, category := range []string{"TV", ""} {
		for _, flag := range []string{"--category", "-c"} {
			t.Run(flag+"/"+category, func(t *testing.T) {
				opts, visited, paths, err := parseCLIOptions([]string{"--tmdb=movie/123", flag + "=" + category, "example.mkv"})
				if err != nil {
					t.Fatal(err)
				}
				request, err := buildCLIRequest(opts, visited, paths, 4)
				if err != nil {
					t.Fatal(err)
				}
				values, err := buildCLIInputCorrectionValues(opts, visited)
				if err != nil {
					t.Fatal(err)
				}
				for _, value := range []*string{request.ReleaseNameOverrides.Category, values.ReleaseName.Category} {
					if value == nil || *value != category {
						t.Fatalf("TMDB hint replaced explicit category %q: %v", category, value)
					}
				}
			})
		}
	}
}

func TestCLIProviderIDOverrides(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"tmdb", "imdb", "tvdb", "tvmaze", "mal"} {
		for _, tc := range []struct {
			name  string
			value string
			want  int
		}{
			{name: "blank"},
			{name: "zero", value: "0"},
			{
				name:  "positive",
				value: "123",
				want:  123,
			},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				args := []string{"--" + provider + "=" + tc.value, "Example.Release.2026.1080p-GRP.mkv"}
				opts, visited, paths, err := parseCLIOptions(args)
				if err != nil {
					t.Fatalf("parse: %v", err)
				}
				req, err := buildCLIRequest(opts, visited, paths, 4)
				if err != nil {
					t.Fatalf("build request: %v", err)
				}
				for name, id := range map[string]*int{
					"tmdb":   req.ExternalIDOverrides.TMDBID,
					"imdb":   req.ExternalIDOverrides.IMDBID,
					"tvdb":   req.ExternalIDOverrides.TVDBID,
					"tvmaze": req.ExternalIDOverrides.TVmazeID,
					"mal":    req.ExternalIDOverrides.MALID,
				} {
					if name == provider {
						if id == nil || *id != tc.want {
							t.Fatalf("%s override = %v, want %d", name, id, tc.want)
						}
					} else if id != nil {
						t.Fatalf("omitted %s override = %d, want unset", name, *id)
					}
				}
				if req.ReleaseNameOverrides.Category != nil {
					t.Fatalf("provider ID set category unexpectedly: %q", *req.ReleaseNameOverrides.Category)
				}
			})
		}
	}
}

func TestCLIProviderIDsRejectInvalidValues(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"tmdb", "imdb", "tvdb", "tvmaze", "mal"} {
		for _, value := range []string{"not-an-id", "18446744073709551616"} {
			t.Run(provider+"/"+value, func(t *testing.T) {
				result := executeCLIForTest(t.Context(), t, []string{"--" + provider + "=" + value, "--version"})
				if result.code != 2 || !strings.Contains(result.stderr, "invalid "+provider+" id") {
					t.Fatalf("invalid provider ID result: %#v", result)
				}
			})
		}
	}
}

func TestCLIProviderIDsRejectNegativeNumericValues(t *testing.T) {
	t.Parallel()
	for _, provider := range []string{"tvdb", "tvmaze", "mal"} {
		for _, value := range []string{"-1", "-0x1", " -1 "} {
			t.Run(provider+"/"+value, func(t *testing.T) {
				result := executeCLIForTest(t.Context(), t, []string{"--" + provider + "=" + value, "--version"})
				if result.code != 2 || !strings.Contains(result.stderr, "invalid "+provider+" id") {
					t.Fatalf("negative provider ID result: %#v", result)
				}
			})
		}
	}
}

func TestCLIProviderIDsBlankRootFlags(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--tmdb=", "--imdb=", "--tvdb=", "--tvmaze=", "--mal=", "--version"},
		{"--tmdb", "", "--imdb", "", "--tvdb", "", "--tvmaze", "", "--mal", "", "--version"},
	} {
		result := executeCLIForTest(t.Context(), t, args)
		if result.code != 0 || result.stderr != "" || result.stdout == "" {
			t.Fatalf("args %v: blank provider ID result: %#v", args, result)
		}
	}
}

func TestParseCLIOptionsRejectsInvalidTMDBCompatibilityValue(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--tmdb", "movie/not-a-number", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid tmdb compatibility input to fail")
	}
}

func TestBuildCLIRequestTrackerIDOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--aither", "https://aither.cc/torrents/12345",
		"--ptp", "https://passthepopcorn.me/torrents.php?id=10&torrentid=67890",
		"--hdb", "https://hdbits.org/details.php?id=2468&other=1",
		"--bhd", "https://beyond-hd.me/torrents/The.Movie.2024.98765",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if got := req.TrackerIDOverrides["aither"]; got != "12345" {
		t.Fatalf("expected aither tracker id 12345, got %q", got)
	}
	if got := req.TrackerIDOverrides["ptp"]; got != "67890" {
		t.Fatalf("expected ptp tracker id 67890, got %q", got)
	}
	if got := req.TrackerIDOverrides["hdb"]; got != "2468" {
		t.Fatalf("expected hdb tracker id 2468, got %q", got)
	}
	if got := req.TrackerIDOverrides["bhd"]; got != "98765" {
		t.Fatalf("expected bhd tracker id 98765, got %q", got)
	}
}

func TestParseCLIOptionsRejectsInvalidTrackerURL(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--ptp", "https://passthepopcorn.me/torrents.php?id=10", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid tracker url to fail")
	}
}

func TestBuildCLIRequestDescriptionOverrides(t *testing.T) {
	dir := t.TempDir()
	descPath := filepath.Join(dir, "desc.txt")
	if err := os.WriteFile(descPath, []byte("custom description"), 0o600); err != nil {
		t.Fatalf("write desc file: %v", err)
	}

	opts, visited, paths, err := parseCLIOptions([]string{
		"--descfile", descPath,
		"--desclink", "https://example.com/description.txt",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.DescriptionOverrideRaw != "custom description" {
		t.Fatalf("expected descfile contents in request, got %q", req.DescriptionOverrideRaw)
	}
	if req.DescriptionOverrideURL != "https://example.com/description.txt" {
		t.Fatalf("expected desclink in request, got %q", req.DescriptionOverrideURL)
	}
}

func TestBuildCLIRequestMetadataOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--distributor", "Criterion",
		"--original-language", "ja",
		"--commentary",
		"--personalrelease",
		"--stream",
		"--webdv",
		"--anime=false",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.MetadataOverrides.Distributor == nil || *req.MetadataOverrides.Distributor != "Criterion" {
		t.Fatalf("expected distributor override, got %#v", req.MetadataOverrides.Distributor)
	}
	if req.MetadataOverrides.OriginalLanguage == nil || *req.MetadataOverrides.OriginalLanguage != "ja" {
		t.Fatalf("expected original language override, got %#v", req.MetadataOverrides.OriginalLanguage)
	}
	if req.MetadataOverrides.Commentary == nil || !*req.MetadataOverrides.Commentary {
		t.Fatalf("expected commentary override, got %#v", req.MetadataOverrides.Commentary)
	}
	if req.MetadataOverrides.PersonalRelease == nil || !*req.MetadataOverrides.PersonalRelease {
		t.Fatalf("expected personal release override, got %#v", req.MetadataOverrides.PersonalRelease)
	}
	if req.MetadataOverrides.StreamOptimized == nil || !*req.MetadataOverrides.StreamOptimized {
		t.Fatalf("expected stream override, got %#v", req.MetadataOverrides.StreamOptimized)
	}
	if req.MetadataOverrides.WebDV == nil || !*req.MetadataOverrides.WebDV {
		t.Fatalf("expected webdv override, got %#v", req.MetadataOverrides.WebDV)
	}
	if req.MetadataOverrides.Anime == nil || *req.MetadataOverrides.Anime {
		t.Fatalf("expected anime=false correction, got %#v", req.MetadataOverrides.Anime)
	}
}

func TestBuildCLIRequestOmissionAliases(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"-net", "-ndist", "-ne", "show.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ReleaseNameOverrides.NoEpisodeTitle == nil || !*req.ReleaseNameOverrides.NoEpisodeTitle ||
		req.ReleaseNameOverrides.NoDistributor == nil || !*req.ReleaseNameOverrides.NoDistributor ||
		req.ReleaseNameOverrides.NoEdition == nil || !*req.ReleaseNameOverrides.NoEdition {
		t.Fatalf("expected omission overrides, got %#v", req.ReleaseNameOverrides)
	}
}

func TestBuildCLIRequestTrackerConfigOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--anon",
		"--draft",
		"--modq",
		"--channel", "spd",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.TrackerConfigOverrides.Anon == nil || !*req.TrackerConfigOverrides.Anon {
		t.Fatalf("expected anon override, got %#v", req.TrackerConfigOverrides.Anon)
	}
	if req.TrackerConfigOverrides.Draft == nil || !*req.TrackerConfigOverrides.Draft {
		t.Fatalf("expected draft override, got %#v", req.TrackerConfigOverrides.Draft)
	}
	if req.TrackerConfigOverrides.ModQ == nil || !*req.TrackerConfigOverrides.ModQ {
		t.Fatalf("expected modq override, got %#v", req.TrackerConfigOverrides.ModQ)
	}
	if req.TrackerConfigOverrides.Channel == nil || *req.TrackerConfigOverrides.Channel != "spd" {
		t.Fatalf("expected channel override, got %#v", req.TrackerConfigOverrides.Channel)
	}
}

func TestBuildCLIRequestClientOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--client", "qbit",
		"--qbit-tag", "mytag",
		"--qbit-cat", "mycat",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ClientOverrides.Client == nil || *req.ClientOverrides.Client != "qbit" {
		t.Fatalf("expected client override, got %#v", req.ClientOverrides.Client)
	}
	if req.ClientOverrides.QbitTag == nil || *req.ClientOverrides.QbitTag != "mytag" {
		t.Fatalf("expected qbit tag override, got %#v", req.ClientOverrides.QbitTag)
	}
	if req.ClientOverrides.QbitCategory == nil || *req.ClientOverrides.QbitCategory != "mycat" {
		t.Fatalf("expected qbit category override, got %#v", req.ClientOverrides.QbitCategory)
	}
}

func TestBuildCLIRequestImageHostOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--imghost", "pixhost",
		"--skip-imagehost-upload",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ImageHostOverrides.PreferredHost == nil || *req.ImageHostOverrides.PreferredHost != "pixhost" {
		t.Fatalf("expected preferred image host override, got %#v", req.ImageHostOverrides.PreferredHost)
	}
	if req.ImageHostOverrides.SkipUpload == nil || !*req.ImageHostOverrides.SkipUpload {
		t.Fatalf("expected skip image-host upload override, got %#v", req.ImageHostOverrides.SkipUpload)
	}
}

func TestPrintMetadataPreviewShowsRichReleaseDetails(t *testing.T) {
	var outputBuffer bytes.Buffer
	printMetadataPreview(&outputBuffer, api.MetadataPreview{
		SourcePath:  "C:\\path\\to\\Example.Release.2026.S01.1080p.WEB-DL-GRP",
		ReleaseName: "Example Release 2026 S01 1080p WEB-DL H.264-GRP",
		TrackerName: "LST",
		Identity: api.ExternalIdentity{
			TMDBID:   123456,
			IMDBID:   7654321,
			TVDBID:   234567,
			TVmazeID: 34567,
			Category: api.CanonicalCategoryTV,
		},
		Display: api.PreparedReleaseDisplay{Providers: []api.ProviderDisplay{{
			Provider:         api.IdentityProviderTMDB,
			ID:               123456,
			SummaryAvailable: true,
			Summary: api.ProviderDisplaySummary{
				Title:          "Example Release",
				Year:           2026,
				Overview:       "Example overview for a fictional series used in CLI preview output.",
				Genres:         "Drama, Mystery",
				Category:       "TV",
				Date:           "2026-02-22",
				RuntimeMinutes: 55,
			},
		}}},
		Diagnostics: []api.PreparationDiagnostic{{
			Severity: api.DiagnosticSeverityWarning,
			Message:  "Season pack contains mixed group tags (ALT, GRP); trackers with mixed-origin support will use Mixed.",
		}},
	}, api.PreparedRelease{Media: api.MediaFacts{Type: "ENCODE", Source: "BluRay"}, Naming: api.NamingFacts{Resolution: "720p"}}, true)
	output := outputBuffer.String()

	for _, expected := range []string{
		"Release details",
		"Debug mode: validates the end-to-end workflow while suppressing tracker submission.",
		"Path: [local path]\nType: ENCODE\nResolution: 720p\nSource: BluRay\n\nUpload name:",
		"Upload name: Example Release 2026 S01 1080p WEB-DL H.264-GRP",
		"Database info",
		"Title: Example Release (2026)",
		"Overview: Example overview for a fictional series used in CLI preview output.",
		"Genres: Drama, Mystery",
		"Category: TV",
		"Date: 2026-02-22",
		"Runtime: 55 min",
		"Tracker data from: LST",
		"External IDs",
		"TMDB: 123456",
		"IMDb: tt7654321",
		"TVDB: 234567",
		"TVmaze: 34567",
		"Warnings:",
		"- Season pack contains mixed group tags (ALT, GRP); trackers with mixed-origin support will use Mixed.",
	} {
		if !strings.Contains(output, expected) {
			t.Fatalf("expected output to contain %q, got %q", expected, output)
		}
	}
}

func TestPrintMetadataPreviewListsClientTorrentsForSizeIssues(t *testing.T) {
	const torrentName = "Example.Client.mkv"
	for _, tc := range []struct {
		name       string
		status     api.TorrentSourceSizeStatus
		incomplete bool
		wantList   bool
	}{
		{
			name:   "ordinary match",
			status: api.TorrentSourceSizeMatched,
		},
		{
			name:       "incomplete search with a match",
			status:     api.TorrentSourceSizeMatched,
			incomplete: true,
		},
		{
			name:     "different sizes",
			status:   api.TorrentSourceSizeMismatched,
			wantList: true,
		},
		{
			name:       "unavailable sizes",
			status:     api.TorrentSourceSizeUnavailable,
			incomplete: true,
			wantList:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := api.GroupClientTorrents([]api.TorrentSourceSizeEvidence{{
				Client:   "example-client",
				Name:     torrentName,
				InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Status:   tc.status,
			}}, nil, "", "", tc.incomplete)
			var output strings.Builder
			printMetadataPreview(&output, api.MetadataPreview{Display: api.PreparedReleaseDisplay{ClientTorrents: &sources}}, api.PreparedRelease{}, false)
			transcript := output.String()
			if strings.Contains(transcript, "Client torrents") != tc.wantList || strings.Contains(transcript, torrentName) != tc.wantList {
				t.Errorf("torrent list visibility = %t, want %t:\n%s", strings.Contains(transcript, torrentName), tc.wantList, transcript)
			}
			if strings.Contains(transcript, "Some clients or torrents could not be checked.") != tc.incomplete {
				t.Errorf("unexpected incomplete-search warning output:\n%s", transcript)
			}
		})
	}
}

func TestFormatPathLabelKeepsDBRelativePath(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "windows db tmp path",
			input: `C:\Users\Tester\.upbrr\tmp\file.torrent`,
			want:  ".upbrr/tmp/file.torrent",
		},
		{
			name:  "unix db cache path",
			input: "/home/tester/.upbrr/cache/banned/file.json",
			want:  ".upbrr/cache/banned/file.json",
		},
		{
			name:  "outside db path",
			input: `D:\media\Example.Release.2026-GRP`,
			want:  "[local path]",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatPathLabel(tt.input); got != tt.want {
				t.Fatalf("expected %q, got %q", tt.want, got)
			}
		})
	}
}

func TestBuildCLIRequestTrackerSiteOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--foreign",
		"--opera",
		"--asian",
		"--disctype", "bd50",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.TrackerSiteOverrides.TIK.Foreign == nil || !*req.TrackerSiteOverrides.TIK.Foreign {
		t.Fatalf("expected foreign override, got %#v", req.TrackerSiteOverrides.TIK.Foreign)
	}
	if req.TrackerSiteOverrides.TIK.Opera == nil || !*req.TrackerSiteOverrides.TIK.Opera {
		t.Fatalf("expected opera override, got %#v", req.TrackerSiteOverrides.TIK.Opera)
	}
	if req.TrackerSiteOverrides.TIK.Asian == nil || !*req.TrackerSiteOverrides.TIK.Asian {
		t.Fatalf("expected asian override, got %#v", req.TrackerSiteOverrides.TIK.Asian)
	}
	if req.TrackerSiteOverrides.TIK.DiscType == nil || *req.TrackerSiteOverrides.TIK.DiscType != "BD50" {
		t.Fatalf("expected disctype override, got %#v", req.TrackerSiteOverrides.TIK.DiscType)
	}
}

func TestParseCLIOptionsRejectsInvalidTIKDiscType(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--disctype", "dvd7", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid disctype to fail")
	}
}

func TestParseCLIOptionsRejectsInvalidImageHost(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--imghost", "not-a-host", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid imghost to fail")
	}
	if _, _, _, err := parseCLIOptions([]string{"--imghost", "hdb", "movie.mkv"}); err == nil {
		t.Fatal("expected tracker-owned hdb imghost to fail")
	}
}

func TestBuildCLIRequestInfoHashOverrides(t *testing.T) {
	for _, test := range []struct {
		name   string
		flags  []string
		onlyID bool
		skip   bool
		client *string
	}{
		{name: "infohash only"},
		{
			name:   "explicit independent choices",
			flags:  []string{"--skip_auto_torrent", "--client", "none", "--onlyID"},
			onlyID: true,
			skip:   true,
			client: new("none"),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			args := append([]string{"--infohash", "ABCDEF0123456789ABCDEF0123456789ABCDEF01"}, test.flags...)
			opts, visited, paths, err := parseCLIOptions(append(args, "movie.mkv"))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			req, err := buildCLIRequest(opts, visited, paths, 4)
			if err != nil {
				t.Fatalf("build request: %v", err)
			}
			if req.TorrentOverrides.InfoHash == nil || *req.TorrentOverrides.InfoHash != "abcdef0123456789abcdef0123456789abcdef01" {
				t.Fatalf("expected normalized infohash override, got %#v", req.TorrentOverrides.InfoHash)
			}
			input, err := api.MapPreparationRequest(req, api.PreparationIntentUpload)
			if err != nil || input.Policy.OnlyID != test.onlyID || input.Policy.KeepImages || input.Search.Skip != test.skip ||
				input.Search.InfoHash != *req.TorrentOverrides.InfoHash || !reflect.DeepEqual(req.ClientOverrides.Client, test.client) {
				t.Fatalf("infohash changed independent request choices: input=%+v client=%+v err=%v", input, req.ClientOverrides, err)
			}
		})
	}
}

func TestInfoHashHasOneCLIFlag(t *testing.T) {
	for _, alias := range []string{"--torrenthash", "-th"} {
		if _, _, _, err := parseCLIOptions([]string{alias, strings.Repeat("a", 40), "Example.Release.2026.mkv"}); err == nil {
			t.Errorf("obsolete alias %s remains accepted", alias)
		}
	}
}

func TestParseCLIOptionsRejectsInvalidInfoHash(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--infohash", "not-a-hash", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid infohash to fail")
	}
}

func TestBuildCLIRequestMaxPieceSizeOverride(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--max-piece-size", "16", "movie.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.TorrentOverrides.MaxPieceSizeMiB == nil || *req.TorrentOverrides.MaxPieceSizeMiB != 16 {
		t.Fatalf("expected max piece size override, got %#v", req.TorrentOverrides.MaxPieceSizeMiB)
	}
}

func TestParseCLIOptionsRejectsInvalidMaxPieceSize(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--max-piece-size", "3", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid max-piece-size to fail")
	}
}

func TestBuildCLIRequestMALOverride(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--mal", "321", "anime.mkv"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ExternalIDOverrides.MALID == nil || *req.ExternalIDOverrides.MALID != 321 {
		t.Fatalf("expected mal override 321, got %#v", req.ExternalIDOverrides.MALID)
	}
}

func TestBuildCLIRequestScreenshotOverrides(t *testing.T) {
	comparisonDir := t.TempDir()

	opts, visited, paths, err := parseCLIOptions([]string{
		"--manual_frames", "100,250,500",
		"--comparison", comparisonDir,
		"--comparison_index", "2",
		"--comparison-use-main-screenshots",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if got := req.ScreenshotOverrides.ManualFrames; len(got) != 3 || got[0] != 100 || got[1] != 250 || got[2] != 500 {
		t.Fatalf("expected manual frame overrides, got %#v", got)
	}
	if got := req.ScreenshotOverrides.ComparisonPaths; len(got) != 1 || got[0] != comparisonDir {
		t.Fatalf("expected comparison path override, got %#v", got)
	}
	if req.ScreenshotOverrides.ComparisonPrimaryIndex == nil || *req.ScreenshotOverrides.ComparisonPrimaryIndex != 2 {
		t.Fatalf("expected comparison primary index override, got %#v", req.ScreenshotOverrides.ComparisonPrimaryIndex)
	}
	if !req.ScreenshotOverrides.ComparisonReuseMain {
		t.Fatal("comparison main screenshot opt-in was dropped")
	}
}

func TestParseCLIOptionsRejectsInvalidManualFrames(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--manual_frames", "10,nope,30", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid manual_frames to fail")
	}
}

func TestParseCLIOptionsRejectsInvalidComparisonIndex(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--comparison_index", "0", "movie.mkv"}); err == nil {
		t.Fatal("expected invalid comparison_index to fail")
	}
}

func TestBuildCLIRequestTorrentHashModeOverrides(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{
		"--force-recheck",
		"--nohash",
		"movie.mkv",
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if req.ClientOverrides.ForceRecheck == nil || !*req.ClientOverrides.ForceRecheck {
		t.Fatalf("expected force-recheck override, got %#v", req.ClientOverrides.ForceRecheck)
	}
	if req.TorrentOverrides.NoHash == nil || !*req.TorrentOverrides.NoHash {
		t.Fatalf("expected nohash override, got %#v", req.TorrentOverrides.NoHash)
	}
	if req.TorrentOverrides.Rehash != nil {
		t.Fatalf("expected rehash to be unset, got %#v", req.TorrentOverrides.Rehash)
	}
}

func TestParseCLIOptionsRejectsConflictingHashModes(t *testing.T) {
	if _, _, _, err := parseCLIOptions([]string{"--nohash", "--rehash", "movie.mkv"}); err == nil {
		t.Fatal("expected conflicting nohash and rehash flags to fail")
	}
}

func TestCLIInputSourceLookup(t *testing.T) {
	opts, visited, paths, err := parseCLIOptions([]string{"--source-lookup", " https://tracker.example/torrents/123 ", "example.mkv"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 0)
	if err != nil {
		t.Fatal(err)
	}
	if req.SourceLookupURL != "https://tracker.example/torrents/123" {
		t.Fatalf("source lookup = %q", req.SourceLookupURL)
	}
}

func TestCLIInputFlagsMapTypedCorrections(t *testing.T) {
	t.Parallel()

	opts, visited, paths, err := parseCLIOptions([]string{
		"--alternate-title", "Alt", "--genres", "Drama, Mystery",
		"--audio-languages", "en, Spanish", "--subtitle-languages", "fr, English", "--hardcoded-subs", "--hardcoded-subtitle-languages", "es",
		"--anime", "--use-season-episode", "example.mkv",
	})
	if err != nil {
		t.Fatalf("parse input flags: %v", err)
	}
	req, err := buildCLIRequest(opts, visited, paths, 0)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	metadata := req.MetadataOverrides
	if metadata.Title != nil || metadata.OriginalTitle != nil || metadata.AlternateTitle == nil || *metadata.AlternateTitle != "Alt" {
		t.Fatalf("title overrides = %#v", metadata)
	}
	if metadata.Genres == nil || !slices.Equal(*metadata.Genres, []string{"Drama", "Mystery"}) {
		t.Fatalf("genres = %#v", metadata.Genres)
	}
	if metadata.AudioLanguages == nil || !slices.Equal(*metadata.AudioLanguages, []string{"English", "Spanish"}) || metadata.SubtitleLanguages == nil || !slices.Equal(*metadata.SubtitleLanguages, []string{"French", "English"}) {
		t.Fatalf("language overrides = %#v", metadata)
	}
	if metadata.HardcodedSubs == nil || !*metadata.HardcodedSubs || metadata.HardcodedSubtitleLanguages == nil || !slices.Equal(*metadata.HardcodedSubtitleLanguages, []string{"Spanish"}) || metadata.Anime == nil || !*metadata.Anime {
		t.Fatalf("metadata flags = %#v", metadata)
	}
	if req.ReleaseNameOverrides.UseSeasonEpisode == nil || !*req.ReleaseNameOverrides.UseSeasonEpisode {
		t.Fatalf("use season episode = %#v", req.ReleaseNameOverrides)
	}
}

func TestCLIInputFlagsRejectConflicts(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"--tracker-input", "PTP:feature=yes", "--alternate-title", "Example", "example.mkv"},
		{"--reset-input", "metadata.alternate_title", "--alternate-title", "Example", "example.mkv"},
		{"--track-languages", "a=English", "--track-languages", "a=Spanish", "example.mkv"},
		{"--alternate-title", "Example", "--alternate-title=Other", "example.mkv"},
		{"--audio-languages=en", "--audio-languages", "es", "example.mkv"},
		{"--hardcoded-subs=false", "--hc", "example.mkv"},
		{"-g", "GRP", "--tag", "OTHER", "example.mkv"},
		{"--year=2026", "--manual-year", "2025", "example.mkv"},
		{"--commentary", "--mc=false", "example.mkv"},
	} {
		if _, _, _, err := parseCLIOptions(args); err == nil {
			t.Fatalf("parse %v succeeded", args)
		}
	}
}

func TestCLIAudioAnalysisOptionsRequireEnablementAndNormalizeSelection(t *testing.T) {
	t.Parallel()

	if _, _, _, err := parseCLIOptions([]string{"--audio-tracks", "primary", "example.mkv"}); err == nil {
		t.Fatal("audio-tracks without audio-analysis succeeded")
	}
	if _, _, _, err := parseCLIOptions([]string{"--audio-images=both", "example.mkv"}); err == nil {
		t.Fatal("explicit default audio-images without audio-analysis succeeded")
	}
	opts, visited, paths, err := parseCLIOptions([]string{
		"--audio-analysis", "--audio-tracks", "3,1,3", "--audio-images", "spectrogram", "example.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	selection, ordinals, err := parseCLIAudioTrackSelection(opts.AudioTracks)
	if err != nil {
		t.Fatal(err)
	}
	variants, err := parseCLIAudioVariants(opts.AudioImages)
	if err != nil {
		t.Fatal(err)
	}
	if !opts.AudioAnalysis || !visited["audio-analysis"] || selection != api.AudioAnalysisSelectionSelected ||
		!slices.Equal(ordinals, []int{3, 1}) || !slices.Equal(variants, []api.AudioAnalysisVariant{api.AudioAnalysisSpectrogram}) ||
		!slices.Equal(paths, []string{"example.mkv"}) {
		t.Fatalf("audio options = %#v selection=%q ordinals=%v variants=%v visited=%v paths=%v", opts, selection, ordinals, variants, visited, paths)
	}
}

func TestCLIAudioAnalysisOptionsRejectMalformedSelection(t *testing.T) {
	t.Parallel()

	for _, value := range []string{"", "0", "-1", "1,,2", "all,2", "primary,2", "nope"} {
		if _, _, err := parseCLIAudioTrackSelection(value); err == nil {
			t.Fatalf("audio track selection %q succeeded", value)
		}
	}
	if _, err := parseCLIAudioVariants("jpeg"); err == nil {
		t.Fatal("unsupported audio image variant succeeded")
	}
}

func TestCLIInputFlagOccurrenceSkipsValuesAndLiteralPaths(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--alternate-title", "--alternate-title", "example.mkv"},
		{"--alternate-title=Example", "--", "--alternate-title=literal-path.mkv"},
		{"--alternate-title", "Example", "--genres", "Other", "example.mkv"},
	} {
		if _, _, _, err := parseCLIOptions(args); err != nil {
			t.Fatalf("parse %v: %v", args, err)
		}
	}
}

func TestCLIInputEditReplacesEarlierCorrection(t *testing.T) {
	t.Parallel()
	args, err := mergeCLIInputEditArgs([]string{"-g", "GRP", "--alternate-title=Old", "--commentary", "--keep-existing-ids", "example.mkv"},
		[]string{"--tag=OTHER", "--alternate-title", "New", "--mc=false", "--keep-existing-ids=false"})
	if err != nil {
		t.Fatal(err)
	}
	opts, visited, paths, err := parseCLIOptions(args)
	if err != nil {
		t.Fatal(err)
	}
	if opts.Tag != "OTHER" || opts.AlternateTitle != "New" || opts.Commentary || opts.KeepExistingIDs || !slices.Equal(paths, []string{"example.mkv"}) {
		t.Fatalf("edited options = %#v, paths = %v", opts, paths)
	}
	request, err := buildCLIRequest(opts, visited, paths, 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []*bool{request.ExternalIDOverrides.KeepTMDB, request.ExternalIDOverrides.KeepIMDB, request.ExternalIDOverrides.KeepTVDB,
		request.ExternalIDOverrides.KeepTVmaze, request.ExternalIDOverrides.KeepMAL} {
		if keep == nil || *keep {
			t.Fatal("interactive Keep-off did not reach the preparation request")
		}
	}
	if _, err := mergeCLIInputEditArgs(args, []string{"--alternate-title=A", "--alternate-title=B"}); err == nil {
		t.Fatal("duplicate correction within one edit was accepted")
	}
}

func TestCLITrackerInputAndTrackLanguageCorrection(t *testing.T) {
	t.Parallel()

	opts, visited, _, err := parseCLIOptions([]string{"--tracker-input", "ptp:feature=yes", "--tracker-input", "BTN:feature=auto", "example.mkv"})
	if err != nil {
		t.Fatalf("parse tracker input: %v", err)
	}
	answers, err := buildCLITrackerInput(opts.TrackerInput)
	if err != nil {
		t.Fatalf("build tracker input: %v", err)
	}
	if got := answers["PTP"]["feature"]; got != "yes" || answers["BTN"]["feature"] != "auto" || !visited["tracker-input"] {
		t.Fatalf("tracker answers = %#v", answers)
	}

	opts, visited, _, err = parseCLIOptions([]string{"--track-languages", "audio-1=en, Spanish", "--confirm-input", "metadata.title", "example.mkv"})
	if err != nil {
		t.Fatalf("parse correction input: %v", err)
	}
	patch, err := buildCLIInputCorrectionPatch(opts, visited, []api.MediaTrackFacts{{ID: "audio-1", ManifestFingerprint: "manifest-1"}})
	if err != nil {
		t.Fatalf("build correction patch: %v", err)
	}
	if patch == nil || patch.ExpectedRevision == nil || len(patch.Values.Metadata.TrackLanguages) != 1 {
		t.Fatalf("correction patch = %#v", patch)
	}
	track := patch.Values.Metadata.TrackLanguages[0]
	if track.TrackID != "audio-1" || track.ManifestFingerprint != "manifest-1" || !slices.Equal(track.Languages, []string{"English", "Spanish"}) {
		t.Fatalf("track correction = %#v", track)
	}
}

func TestCLITrackerInputPreservesTextEvidence(t *testing.T) {
	const settings = "SVT-AV1: preset=4, crf=20\nfilm-grain=8"
	const notes = "Source: Example WEB-DL; original HDR10, no injected DV"
	opts, _, _, err := parseCLIOptions([]string{
		"--tracker-input", "oe:encoding_settings=" + settings,
		"--tracker-input", "OE:source_notes=" + notes,
		"--tracker-input", "PTP:feature=YES",
		"example.mkv",
	})
	if err != nil {
		t.Fatal(err)
	}
	answers, err := buildCLITrackerInput(opts.TrackerInput)
	if err != nil {
		t.Fatal(err)
	}
	if answers["OE"]["encoding_settings"] != settings || answers["OE"]["source_notes"] != notes || answers["PTP"]["feature"] != "yes" {
		t.Fatalf("tracker evidence changed: %#v", answers)
	}
	for _, values := range [][]string{
		{"OE:source_notes= "},
		{"OE:source_notes"},
		{"OE:=notes"},
		{"OE:source_notes=first", "oe:source_notes=second"},
	} {
		if _, err := buildCLITrackerInput(values); err == nil {
			t.Errorf("expected invalid or duplicate input rejected: %q", values)
		}
	}
}

func TestHardcodedLanguageArgumentKeepsPathsAndLegacyBooleans(t *testing.T) {
	for _, tt := range []struct {
		name            string
		args, languages []string
		enabled         bool
		path            string
	}{
		{
			name:      "owner exact forced syntax",
			args:      []string{"-hc", "English", "Forced", "movie.mkv"},
			languages: []string{"English (Forced)"},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "Spanish",
			args:      []string{"-hc", "Spanish", "movie.mkv"},
			languages: []string{"Spanish"},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "quoted full",
			args:      []string{"-hc", "English Full", "movie.mkv"},
			languages: []string{"English (Full)"},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "custom quoted",
			args:      []string{"-hc=Custom Dialect", "movie.mkv"},
			languages: []string{"Custom Dialect"},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "custom attached",
			args:      []string{"-hc=Custom", "movie.mkv"},
			languages: []string{"Custom"},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "bare before path",
			args:      []string{"-hc", "Movie Name.mkv"},
			languages: []string{},
			enabled:   true,
			path:      "Movie Name.mkv",
		},
		{
			name:      "bare before flag",
			args:      []string{"-hc", "--unattended", "movie.mkv"},
			languages: []string{},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "empty value",
			args:      []string{"-hc", "", "movie.mkv"},
			languages: []string{},
			enabled:   true,
			path:      "movie.mkv",
		},
		{
			name:      "language-named source",
			args:      []string{"-hc", "--", "Spanish"},
			languages: []string{},
			enabled:   true,
			path:      "Spanish",
		},
		{
			name:    "explicit false",
			args:    []string{"-hc=false", "movie.mkv"},
			enabled: false,
			path:    "movie.mkv",
		},
		{
			name:    "long explicit false",
			args:    []string{"--hardcoded-subs=false", "movie.mkv"},
			enabled: false,
			path:    "movie.mkv",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			opts, visited, paths, err := parseCLIOptions(tt.args)
			if err != nil {
				t.Fatal(err)
			}
			if len(paths) != 1 || paths[0] != tt.path {
				t.Fatalf("paths=%#v want %s", paths, tt.path)
			}
			req, err := buildCLIRequest(opts, visited, paths, 0)
			if err != nil {
				t.Fatal(err)
			}
			meta := req.MetadataOverrides
			if meta.HardcodedSubs == nil || *meta.HardcodedSubs != tt.enabled {
				t.Fatalf("hardcoded=%v", meta.HardcodedSubs)
			}
			if tt.languages != nil && (meta.HardcodedSubtitleLanguages == nil || !slices.Equal(*meta.HardcodedSubtitleLanguages, tt.languages)) {
				t.Fatalf("languages=%#v want %#v", meta.HardcodedSubtitleLanguages, tt.languages)
			}
		})
	}
}

func TestBareHardcodedFlagRetainsMultipleSourceFolders(t *testing.T) {
	_, _, paths, err := parseCLIOptions([]string{"-hc", "Movie One", "Movie Two"})
	if err != nil || !slices.Equal(paths, []string{"Movie One", "Movie Two"}) {
		t.Fatalf("paths=%v err=%v", paths, err)
	}
}

func TestPrintMetadataPreviewAlwaysShowsEffectiveCommentary(t *testing.T) {
	t.Parallel()
	for _, commentary := range []bool{true, false} {
		var output strings.Builder
		printMetadataPreview(&output, api.MetadataPreview{Display: api.PreparedReleaseDisplay{Commentary: commentary}}, api.PreparedRelease{}, false)
		if !strings.Contains(output.String(), "Commentary: "+strconv.FormatBool(commentary)+"\n") {
			t.Fatalf("metadata preview omitted effective commentary: %q", output.String())
		}
	}
}

func TestPrintMetadataPreviewShowsSourceSeasonEvidence(t *testing.T) {
	t.Parallel()
	const warning = "Multiple seasons detected: S00, S01. Trackers that do not allow multiple seasons may reject this release during duplicate checking.\nAdditional season file: \"Example.Series.S00E01.mkv\" — S00"
	var output bytes.Buffer
	printMetadataPreview(&output, api.MetadataPreview{Diagnostics: []api.PreparationDiagnostic{{
		Code:     "multiple_source_seasons",
		Severity: api.DiagnosticSeverityWarning,
		Message:  warning,
	}}}, api.PreparedRelease{}, false)
	if !strings.Contains(output.String(), warning) {
		t.Fatalf("source season warning missing: %s", output.String())
	}
	output.Reset()
	printMetadataPreview(&output, api.MetadataPreview{}, api.PreparedRelease{}, false)
	if strings.Contains(output.String(), "Multiple seasons") {
		t.Fatalf("stale source season warning: %s", output.String())
	}
}

func TestCLIWorkflowMetadataPreviewReplacesIMDbEditionWarning(t *testing.T) {
	const title = "https://www.imdb.com/title/tt1234567"
	const message = "Selected edition Extended differs from IMDb's Director's Cut.\n" + title + "/technical/\n" + title + "/alternateversions/"
	current := api.ReleaseWorkflowCurrent{Release: &api.ReleaseSnapshot{
		Release: api.PreparedRelease{
			Generation: 1,
			Identity:   api.ExternalIdentity{IMDBID: 1234567},
		},
		Diagnostics: []api.PreparationDiagnostic{{
			Code:     "imdb_edition_mismatch",
			Severity: api.DiagnosticSeverityWarning,
			Message:  message,
		}},
	}}
	render := func(state api.ReleaseWorkflowCurrent) string {
		var output bytes.Buffer
		printMetadataPreview(&output, cliWorkflowMetadataPreview(state), state.Release.Release, false)
		return output.String()
	}
	if got := render(current); !strings.Contains(got, message) {
		t.Fatalf("warning or plain-title URLs missing: %s", got)
	}
	for _, imdbID := range []int{1234567, 1234568} {
		refreshed := api.ReleaseWorkflowCurrent{Release: &api.ReleaseSnapshot{Release: api.PreparedRelease{
			Generation: 2,
			Identity:   api.ExternalIdentity{IMDBID: imdbID},
		}}}
		if got := render(refreshed); strings.Contains(got, "/alternateversions/") || strings.Contains(got, "Selected edition") {
			t.Fatalf("stale warning remained in the next generation: %s", got)
		}
	}
}

func TestCLIRejectsProviderOwnedTitleFlags(t *testing.T) {
	for _, name := range []string{"title", "original-title"} {
		t.Run(name, func(t *testing.T) {
			for _, flag := range []string{"--" + name, "-" + name} {
				for _, args := range [][]string{{flag, "Example", "example.mkv"}, {"example.mkv", flag + "=Example"}} {
					if _, _, _, err := parseCLIOptions(args); err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -"+name) {
						t.Errorf("parse %v: got %v, want unknown flag", args, err)
					}
				}
				result := executeCLIForTest(t.Context(), t, []string{flag + "=Example", "--help"})
				if result.err == nil || !strings.Contains(result.stderr, "flag provided but not defined: -"+name) {
					t.Errorf("command %s: got %v, stderr %q, want unknown flag", flag, result.err, result.stderr)
				}
			}
		})
	}
	result := executeCLIForTest(t.Context(), t, []string{"--help"})
	if result.err != nil {
		t.Fatal(result.err)
	}
	for _, flag := range []string{"--title", "--original-title"} {
		if strings.Contains(result.stdout, flag) {
			t.Errorf("help advertises %s", flag)
		}
	}
	if !strings.Contains(result.stdout, "--alternate-title") {
		t.Error("help omits alternate-title")
	}
}
