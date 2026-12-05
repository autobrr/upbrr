// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { posix, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { changedFiles } from "./changed-paths.mjs";
import { isFrontendUnitTest } from "./e2e-scope.mjs";

export const frontendChecks = [
  "frontend_lint",
  "frontend_knip",
  "frontend_types",
  "frontend_unit",
  "frontend_format",
];
export const allGoShards = [
  "core",
  "core-comparisons",
  "core-hdr",
  "workflow",
  "media-metadata",
  "other",
];
const allSuites = ["go", ...frontendChecks, "docs", "monitor"];
// Only these package directories qualify for test-only selection. Keep their
// ownership aligned with go-test-packages.ps1, which lists packages on each OS.
const goTestOwners = new Map([
  ["internal/core", ["core", "core-comparisons", "core-hdr"]],
  ["internal/releaseworkflow", ["workflow"]],
  ["internal/preparedrelease", ["workflow"]],
  ["internal/webserver", ["workflow"]],
  ["internal/metadata", ["media-metadata"]],
  ["internal/services/hdranalysis", ["media-metadata"]],
  ["cmd/upbrr", ["other"]],
  ["pkg/api", ["other"]],
]);
const frontendToolChecks = new Map([
  ["webui/.prettierignore", ["frontend_format"]],
  ["webui/.prettierrc.json", ["frontend_knip", "frontend_format"]],
  [
    "webui/eslint.config.js",
    ["frontend_lint", "frontend_knip", "frontend_format"],
  ],
  ["webui/knip.ts", ["frontend_knip", "frontend_types", "frontend_format"]],
]);

// Unknown and shared inputs select all suites. Go integration tests also read
// frontend source and repository configuration outside the Go packages.
function suitesFor(path) {
  if (path.startsWith("documentation/")) return ["docs"];
  if (path.startsWith("docs/") && path.endsWith(".md")) return [];
  if (isFrontendUnitTest(path)) return frontendChecks;
  const toolChecks = frontendToolChecks.get(path);
  if (toolChecks) return ["go", ...toolChecks];
  // Knip and the palette unit tests read CSS. ESLint only scans TS and TSX.
  if (/^webui\/src\/.*\.css$/.test(path)) {
    return [
      "go",
      "frontend_knip",
      "frontend_types",
      "frontend_unit",
      "frontend_format",
    ];
  }
  if (path === "webui/osv-scanner.toml" || path === "webui/pnpm-lock.yaml") {
    return [...frontendChecks, "go", "monitor"];
  }
  if (path.startsWith("pkg/api/testdata/") || path.startsWith("webui/")) {
    return [...frontendChecks, "go"];
  }
  if (/^(cmd|internal|pkg|config)\//.test(path) || path.endsWith(".go")) {
    return ["go"];
  }
  if (path === "scripts/ci/test-loopback.sh") return ["frontend_unit", "go"];
  if (path.startsWith("scripts/ci/go-test-")) return ["go"];
  if (
    path.startsWith("scripts/vulnerability/") ||
    path === ".github/workflows/vuln.yml"
  ) {
    return ["monitor", "go"];
  }
  return allSuites;
}

export function selectChecks(paths) {
  return new Set(paths === null ? allSuites : paths.flatMap(suitesFor));
}

export function selectGoTestShards(files) {
  if (files === null) return null;
  const shards = new Set();
  for (const { status, path } of files) {
    if (!suitesFor(path).includes("go")) continue;
    const owners = goTestOwners.get(posix.dirname(path));
    // ponytail: limit narrowing to existing package-local tests. Broaden only
    // with evidence for consumers of production, fixture and platform inputs.
    if (
      status !== "M" ||
      !owners ||
      !path.endsWith("_test.go") ||
      !/^[a-z0-9][a-z0-9_]*\.go$/i.test(posix.basename(path))
    ) {
      return null;
    }
    for (const owner of owners) shards.add(owner);
    // The other shard includes tests that inspect source across packages.
    shards.add("other");
  }
  return [...shards];
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const files = changedFiles(...process.argv.slice(2));
  const selected = selectChecks(files?.map(({ path }) => path) ?? null);
  const goShards = selectGoTestShards(files);
  if (goShards?.length) console.log(`go_shards=${JSON.stringify(goShards)}`);
  console.log(
    `frontend=${frontendChecks.some((check) => selected.has(check))}`,
  );
  for (const suite of allSuites) console.log(`${suite}=${selected.has(suite)}`);
}
