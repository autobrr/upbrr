// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { changedFiles } from "./changed-paths.mjs";
import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

const runtimeRoots = [
  "cmd/upbrr/",
  "internal/",
  "pkg/",
  "config/",
  "webui/src/",
  "webui/public/",
  "webui/scripts/",
  "webui/e2e/",
  ".github/actions/prepare-e2e/",
];
const buildFiles = new Set([
  "go.mod",
  "go.sum",
  "go.work",
  "go.work.sum",
  "package.json",
  "pnpm-lock.yaml",
  "pnpm-workspace.yaml",
  ".npmrc",
  ".gitattributes",
  "Makefile",
  "webui/package.json",
  "webui/pnpm-lock.yaml",
  "webui/pnpm-workspace.yaml",
  "webui/.npmrc",
  "webui/index.html",
  "webui/knip.ts",
  "scripts/build.sh",
  "scripts/build.ps1",
  "scripts/ci/test-loopback.sh",
  "scripts/ci/test-loopback.test.sh",
  "scripts/sync-webui-assets.sh",
  "scripts/sync-webui-assets.ps1",
  ".github/workflows/e2e.yml",
  ".github/workflows/select-pr-checks.yml",
  "scripts/ci/changed-paths.mjs",
  "scripts/ci/select-pr-checks.mjs",
]);
const specShards = new Map([
  ["webui/e2e/api-full-upload.spec.ts", [1]],
  ["webui/e2e/cli-full-upload.spec.ts", [1]],
  ["webui/e2e/web-base-path-smoke.spec.ts", [1]],
  ["webui/e2e/web-smoke.spec.ts", [1]],
  ["webui/e2e/web-full-upload.spec.ts", [2, 3, 4]],
]);
const allShards = [1, 2, 3, 4];

export function isFrontendUnitTest(path) {
  return (
    /^webui\/src\/.*\.(test|spec)\.tsx?$/.test(path) ||
    path === "webui/src/test/setup.ts" ||
    path === "webui/src/test/appRequestMock.ts"
  );
}

// Only discard explicitly known local-check targets. Any unfamiliar Makefile
// change is an E2E input, including shared variables and build dependencies.
function buildRelevantMakefile(text) {
  const ignored = new Set(["help", "lint", "precommit", "prepush"]);
  const kept = [];
  let skipping = false;
  for (const line of text.split("\n")) {
    if (/^\.PHONY:/.test(line)) {
      kept.push(
        line
          .split(/\s+/)
          .filter((word) => !ignored.has(word))
          .join(" "),
      );
      continue;
    }
    if (/^LINT_JOBS\s*\?=/.test(line)) continue;
    const target = /^([A-Za-z0-9_-]+):(?:\s|$)/.exec(line);
    if (target) skipping = ignored.has(target[1]);
    else if (line && !/^\s/.test(line) && !line.startsWith("#"))
      skipping = false;
    if (!skipping) kept.push(line);
  }
  const relevant = kept.join("\n");
  // A supposedly local target or variable may itself be used by the build.
  // In that case compare the entire file rather than guessing its effects.
  if (
    /\$[({]LINT_JOBS[)}]/.test(relevant) ||
    relevant
      .split("\n")
      .some((line) =>
        /^(?:[\w-]+\s*:[^#]*|\s*.*(?:\$\(MAKE\)|\bmake)\s+.*)\b(?:help|lint|precommit|prepush)\b/.test(
          line,
        ),
      )
  )
    return text;
  return relevant;
}

function makefileAffectsE2E(base, head, trees) {
  try {
    const from = trees
      ? base
      : execFileSync("git", ["merge-base", base, head], {
          encoding: "utf8",
        }).trim();
    const read = (ref) =>
      execFileSync("git", ["show", `${ref}:Makefile`], { encoding: "utf8" });
    return (
      buildRelevantMakefile(read(from)) !== buildRelevantMakefile(read(head))
    );
  } catch {
    return true;
  }
}

function affectsE2E(path) {
  if (path.endsWith("_test.go") || isFrontendUnitTest(path)) return false;
  if (/(^|\/)(AGENTS|CLAUDE|README)\.md$/.test(path)) return false;
  if (
    /^internal\/(architecturepolicy|literalpolicy|logpolicy|pathing\/policy)\//.test(
      path,
    )
  ) {
    return false;
  }
  if (
    /^webui\/(e2e\/visual-quality[^/]*\.spec\.ts|visual-quality[^/]*\.config\.ts)$/.test(
      path,
    )
  ) {
    return false;
  }
  return (
    runtimeRoots.some((root) => path.startsWith(root)) ||
    buildFiles.has(path) ||
    /^webui\/(\.env[^/]*|tsconfig[^/]*\.json|(vite|vitest|playwright)\.config\.[^/]+)$/.test(
      path,
    )
  );
}

export function selectE2EShards(files, { base, head, trees } = {}) {
  if (files === null) return allShards;
  const shards = new Set();
  for (const { status, path } of files) {
    if (!affectsE2E(path)) continue;
    if (path === "Makefile" && base && !makefileAffectsE2E(base, head, trees))
      continue;
    const selected = specShards.get(path);
    // Playwright can redistribute the full-upload tests across all three jobs.
    if (status !== "M" || !selected) return allShards;
    for (const shard of selected) shards.add(shard);
  }
  return allShards.filter((shard) => shards.has(shard));
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const [base, head] = process.argv.slice(2);
  const files = changedFiles(base, head);
  console.log(JSON.stringify(selectE2EShards(files, { base, head })));
}
