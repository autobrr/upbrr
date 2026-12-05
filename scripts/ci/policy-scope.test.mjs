// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { selectPolicies } from "./policy-scope.mjs";

const lint = [
  "go_lint",
  "go_format",
  "architecture",
  "go_policies",
  "workflow_contract",
  "correction_choices",
];
const logging = ["logpolicy", "logcheck"];
const allPolicies = [...lint, ...logging];

test("selects policies that consume the changed paths, with a full fallback", () => {
  for (const [paths, policies] of [
    [["CONTRIBUTING.md", "docs/guide.md", "documentation/package.json"], []],
    [["internal/core/core.go"], allPolicies],
    [
      ["internal/core/core_test.go"],
      ["go_lint", "go_format", "architecture", "go_policies", ...logging],
    ],
    [
      ["pkg/api/types_test.go"],
      ["go_lint", "go_format", "architecture", "go_policies"],
    ],
    [["webui/src/pages/input/index.tsx"], ["architecture"]],
    [["webui/src/hooks/logs.test.tsx"], ["architecture", ...logging]],
    [["webui/src/hooks/logs.spec.tsx"], ["architecture"]],
    [
      ["webui/src/api/generated/release-workflow.ts"],
      ["architecture", "workflow_contract"],
    ],
    [["webui/src/pages/input/correctionChoices.json"], ["correction_choices"]],
    [["internal/webserver/openapi/release-workflow-v1.json"], allPolicies],
    [
      ["internal/architecturepolicy/provider_metadata_reviews.json"],
      allPolicies,
    ],
    [
      [
        "webui/src/themes/palettes.css",
        "webui/eslint.config.js",
        "scripts/ci/test-loopback.sh",
      ],
      [],
    ],
    [[".golangci.yml"], ["go_lint"]],
    [["scripts/ci/check-gofmt.test.mjs"], ["go_format"]],
    [[".github/workflows/golangci-lint.yml"], lint],
    [[".github/workflows/logpolicy.yml"], logging],
    [[".github/workflows/logpolicy-report.yml"], ["logpolicy"]],
    [["scripts/ci/logpolicy-report.test.cjs"], ["logpolicy"]],
    [["scripts/ci/changed-paths.mjs"], allPolicies],
    [["go.mod"], allPolicies],
    [["unknown/input.fixture"], allPolicies],
    [
      [".golangci.yml", "scripts/ci/logpolicy-report.cjs"],
      ["go_lint", "logpolicy"],
    ],
  ]) {
    assert.deepEqual(selectPolicies(paths), new Set(policies), String(paths));
  }
});

test("emits full policy selection for manual or unreadable diffs", () => {
  const script = fileURLToPath(new URL("./policy-scope.mjs", import.meta.url));
  const select = (...refs) =>
    execFileSync(process.execPath, [script, ...refs], {
      encoding: "utf8",
      stdio: "pipe",
    }).trim();
  const outputs = ["lint", ...allPolicies];
  const full = outputs.map((policy) => `${policy}=true`).join("\n");
  assert.equal(select(), full);
  assert.equal(select("missing-base", "HEAD"), full);
  assert.equal(
    select("HEAD", "HEAD"),
    outputs.map((policy) => `${policy}=false`).join("\n"),
  );
});
