// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { readFileSync } from "node:fs";
import { posix, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { changedFiles } from "./changed-paths.mjs";
import { isFrontendUnitTest } from "./e2e-scope.mjs";
import { goTestConsumers } from "./go-test-impact.mjs";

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
const packageOwners = Object.entries(
  JSON.parse(
    readFileSync(new URL("./go-test-owners.json", import.meta.url), "utf8"),
  ),
).map(([name, pattern]) => [name, new RegExp(pattern, "i")]);
const localGoTests = new Set([
  "internal/core",
  "internal/releaseworkflow",
  "internal/preparedrelease",
  "internal/webserver",
  "internal/metadata",
  "internal/services/hdranalysis",
  "cmd/upbrr",
  "pkg/api",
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

function addPackageShards(shards, pkg) {
  const [owner = "other"] =
    packageOwners.find(([, pattern]) => pattern.test(pkg)) ?? [];
  if (owner === "core") {
    for (const shard of ["core", "core-comparisons", "core-hdr"]) shards.add(shard);
  } else {
    shards.add(owner === "media" || owner === "metadata" ? "media-metadata" : owner);
  }
  // The other shard includes tests that inspect source across packages.
  shards.add("other");
}

export function selectGoTestShards(files, range) {
  if (files === null) return null;
  const paths = new Set();
  for (const { status, path } of files) {
    if (!suitesFor(path).includes("go")) continue;
    if (
      status !== "M" ||
      !/^(cmd|internal|pkg)\//.test(path) ||
      !/^[a-z0-9][a-z0-9_]*\.go$/i.test(posix.basename(path)) ||
      !path.endsWith(".go")
    ) {
      return null;
    }
    paths.add(path);
  }
  const shards = new Set();
  if ([...paths].some((path) => !path.endsWith("_test.go"))) {
    const consumers = range?.graphs && goTestConsumers(paths, range);
    if (!consumers) return null;
    for (const pkg of consumers) addPackageShards(shards, pkg);
  } else {
    for (const path of paths) {
      const dir = posix.dirname(path);
      if (!localGoTests.has(dir)) return null;
      addPackageShards(shards, `/${dir}`);
    }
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
