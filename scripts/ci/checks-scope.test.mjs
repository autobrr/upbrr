// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict";
import test from "node:test";
import { selectChecks, selectGoTestShards } from "./checks-scope.mjs";

const frontend = [
  "frontend_lint",
  "frontend_knip",
  "frontend_types",
  "frontend_unit",
  "frontend_format",
];

test("routes changed inputs to their consuming suites", () => {
  for (const [paths, suites] of [
    [["internal/core/core_test.go"], ["go"]],
    [["webui/src/App.test.tsx"], frontend],
    [
      ["documentation/package.json", "pkg/api/server.go"],
      ["docs", "go"],
    ],
    [["webui/src/pages/settings/index.tsx"], [...frontend, "go"]],
    [["webui/pnpm-lock.yaml"], ["monitor", ...frontend, "go"]],
    [["webui/src/api/generated/release-workflow.ts"], [...frontend, "go"]],
    [["webui/src/pages/input/correctionChoices.json"], [...frontend, "go"]],
    [["pkg/api/testdata/prepared_release_display.json"], [...frontend, "go"]],
    [["webui/.prettierignore"], ["go", "frontend_format"]],
    [["webui/.prettierrc.json"], ["go", "frontend_knip", "frontend_format"]],
    [
      ["webui/eslint.config.js"],
      ["go", "frontend_lint", "frontend_knip", "frontend_format"],
    ],
    [
      ["webui/knip.ts"],
      ["go", "frontend_knip", "frontend_types", "frontend_format"],
    ],
    [
      ["webui/src/themes/palettes.css"],
      [
        "go",
        "frontend_knip",
        "frontend_types",
        "frontend_unit",
        "frontend_format",
      ],
    ],
    [["scripts/ci/test-loopback.sh"], ["go", "frontend_unit"]],
    [
      ["webui/.prettierignore", "scripts/ci/test-loopback.sh"],
      ["go", "frontend_format", "frontend_unit"],
    ],
    [[".github/workflows/vuln.yml"], ["monitor", "go"]],
    [[".github/workflows/checks.yml"], ["docs", ...frontend, "go", "monitor"]],
    [null, ["docs", ...frontend, "go", "monitor"]],
  ]) {
    assert.deepEqual(selectChecks(paths), new Set(suites), String(paths));
  }
});

test("narrows existing Go test edits to their owning shards and repository checks", () => {
  const modified = (...paths) => paths.map((path) => ({ status: "M", path }));
  assert.deepEqual(selectGoTestShards(modified("docs/design.md")), []);
  assert.deepEqual(
    selectGoTestShards(
      modified("internal/releaseworkflow/eligibility_test.go"),
    ),
    ["workflow", "other"],
  );
  assert.deepEqual(
    selectGoTestShards(
      modified(
        "internal/core/workflow_comparisons_test.go",
        "internal/services/hdranalysis/source_test.go",
        "docs/design.md",
      ),
    ),
    ["core", "core-comparisons", "core-hdr", "other", "media-metadata"],
  );
});

test("keeps the full Go matrix for ambiguous or shared inputs", () => {
  const path = "internal/core/core_test.go";
  for (const status of ["A", "D", "T"]) {
    assert.equal(selectGoTestShards([{ status, path }]), null, status);
  }
  for (const shared of [
    "internal/services/hdranalysis/testdata/source_test.go",
    "internal/services/hdranalysis/testdata/single-hybrid.hevc",
    "internal/webserver/embed_windows.go",
    "internal/trackers/unclassified_test.go",
    "go.mod",
    "webui/src/App.tsx",
  ]) {
    assert.equal(
      selectGoTestShards([
        { status: "M", path },
        { status: "M", path: shared },
      ]),
      null,
      shared,
    );
  }
  assert.equal(selectGoTestShards(null), null);
});
