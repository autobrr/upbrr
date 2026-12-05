// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { changedPaths } from "./changed-paths.mjs";

export const lintPolicies = [
  "go_lint",
  "go_format",
  "architecture",
  "go_policies",
  "workflow_contract",
  "correction_choices",
];
export const loggingPolicies = ["logpolicy", "logcheck"];
const allPolicies = [...lintPolicies, ...loggingPolicies];
const goFormatOnly = new Set([
  "scripts/ci/check-gofmt.mjs",
  "scripts/ci/check-gofmt.test.mjs",
]);
const logReportOnly = new Set([
  ".github/workflows/logpolicy-report.yml",
  "scripts/ci/logpolicy-report.cjs",
  "scripts/ci/logpolicy-report.test.cjs",
]);
const frontendTools = new Set([
  "scripts/ci/test-loopback.sh",
  "webui/.prettierignore",
  "webui/.prettierrc.json",
  "webui/eslint.config.js",
  "webui/knip.ts",
]);

function policiesFor(path) {
  // The generators build production packages. Logging policy also scans test
  // source under internal and cmd/upbrr for unsafe diagnostic output.
  if (path.endsWith("_test.go")) {
    const checks = ["go_lint", "go_format", "architecture", "go_policies"];
    return /^(internal|cmd\/upbrr)\//.test(path)
      ? [...checks, ...loggingPolicies]
      : checks;
  }
  if (path.endsWith(".go")) return allPolicies;
  if (/^(documentation\/|(?:docs\/.*|[^/]+)\.md$)/.test(path)) return [];
  if (path === ".golangci.yml") return ["go_lint"];
  if (goFormatOnly.has(path)) return ["go_format"];
  if (path === ".github/workflows/golangci-lint.yml") return lintPolicies;
  if (path === ".github/workflows/logpolicy.yml") return loggingPolicies;
  if (logReportOnly.has(path)) return ["logpolicy"];
  if (path === "webui/src/pages/input/correctionChoices.json") {
    return ["correction_choices"];
  }
  if (path === "webui/src/api/generated/release-workflow.ts") {
    return ["architecture", "workflow_contract"];
  }
  if (/^webui\/src\/.*\.test\.tsx?$/.test(path)) {
    return ["architecture", ...loggingPolicies];
  }
  if (/^webui\/src\/.*\.tsx?$/.test(path)) return ["architecture"];
  if (frontendTools.has(path) || /^webui\/src\/.*\.css$/.test(path)) return [];
  // Shared inputs include Go embeds such as the OpenAPI contract and the
  // review ledger. Unclassified paths also keep every check enabled.
  return allPolicies;
}

export function selectPolicies(paths) {
  return new Set(paths === null ? allPolicies : paths.flatMap(policiesFor));
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const selected = selectPolicies(changedPaths(...process.argv.slice(2)));
  console.log(`lint=${lintPolicies.some((policy) => selected.has(policy))}`);
  for (const policy of allPolicies)
    console.log(`${policy}=${selected.has(policy)}`);
}
