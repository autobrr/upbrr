// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  mkdtempSync,
  mkdirSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";
import { selectE2EShards } from "./e2e-scope.mjs";

const allShards = [1, 2, 3, 4];
const selectModified = (...paths) =>
  selectE2EShards(paths.map((path) => ({ status: "M", path })));

test("selects runtime, E2E, assets, manifests, and build inputs", () => {
  for (const path of [
    "cmd/upbrr/serve.go",
    "internal/core/core.go",
    "pkg/api/workflow.go",
    "config/example.yaml",
    "webui/src/App.tsx",
    "webui/src/test/newHelper.ts",
    "scripts/ci/changed-paths.mjs",
    ".github/actions/prepare-e2e/action.yml",
    "webui/public/help.md",
    "webui/scripts/build-appearance-bootstrap.mjs",
    "webui/e2e/helpers/e2eHarness.ts",
    "webui/e2e/new.spec.ts",
    "go.mod",
    "go.sum",
    "go.work",
    "go.work.sum",
    ".gitattributes",
    "package.json",
    "pnpm-lock.yaml",
    "pnpm-workspace.yaml",
    ".npmrc",
    "Makefile",
    "webui/package.json",
    "webui/pnpm-lock.yaml",
    "webui/pnpm-workspace.yaml",
    "webui/.npmrc",
    "webui/.env.production",
    "webui/index.html",
    "webui/tsconfig.json",
    "webui/vite.config.ts",
    "webui/vitest.config.ts",
    "webui/playwright.config.ts",
    "webui/knip.ts",
    "scripts/build.sh",
    "scripts/build.ps1",
    "scripts/ci/test-loopback.sh",
    "scripts/ci/test-loopback.test.sh",
    "scripts/sync-webui-assets.sh",
    "scripts/sync-webui-assets.ps1",
    ".github/workflows/e2e.yml",
  ]) {
    assert.deepEqual(selectModified(path), allShards, path);
  }
});

test("skips docs, separate visual suites, and unrelated tooling", () => {
  assert.deepEqual(
    selectModified(
      "internal/core/core_test.go",
      "webui/src/App.test.tsx",
      "webui/src/api/provider.spec.ts",
      "webui/src/test/setup.ts",
      "webui/src/test/appRequestMock.ts",
      "AGENTS.md",
      "CONTRIBUTING.md",
      "ADDING_TRACKERS.md",
      "internal/AGENTS.md",
      "pkg/api/README.md",
      "webui/AGENTS.md",
      "webui/e2e/CLAUDE.md",
      "docs/design.md",
      "documentation/package.json",
      "webui/visual-quality.config.ts",
      "webui/visual-quality-touch.config.ts",
      "webui/e2e/visual-quality-capture.spec.ts",
      "webui/e2e/visual-quality-touch.spec.ts",
      "Dockerfile",
      ".github/workflows/docker.yml",
      "cmd/pathpolicy/main.go",
      "internal/architecturepolicy/check.go",
      "internal/literalpolicy/check.go",
      "internal/logpolicy/check.go",
      "internal/pathing/policy/check.go",
      "scripts/ci/docker_test.go",
      "scripts/ci/e2e-scope.mjs",
      "scripts/ci/e2e-scope.test.mjs",
    ),
    [],
  );
  assert.deepEqual(selectE2EShards([]), []);
});

test("selects complete shard groups for existing Playwright spec edits", () => {
  const smoke = "webui/e2e/web-smoke.spec.ts";
  const full = "webui/e2e/web-full-upload.spec.ts";
  assert.deepEqual(selectModified(smoke, "docs/guide.md"), [1]);
  assert.deepEqual(selectModified(full), [2, 3, 4]);
  assert.deepEqual(selectModified(full, smoke), allShards);
  assert.deepEqual(
    selectModified(full, "webui/e2e/helpers/e2eHarness.ts"),
    allShards,
  );
});

test("selects Makefile build changes but skips local lint-only changes", (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "upbrr-make-scope-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const git = (...args) =>
    execFileSync("git", args, { cwd, encoding: "utf8", stdio: "pipe" }).trim();
  const select = (base, head) =>
    JSON.parse(
      execFileSync(
        process.execPath,
        [
          fileURLToPath(new URL("./e2e-scope.mjs", import.meta.url)),
          base,
          head,
        ],
        { cwd, encoding: "utf8" },
      ),
    );
  const commit = () => {
    git("add", ".");
    git(
      "-c",
      "user.name=Test",
      "-c",
      "user.email=test@example.invalid",
      "-c",
      "core.hooksPath=/dev/null",
      "commit",
      "-m",
      "fixture",
    );
    return git("rev-parse", "HEAD");
  };
  git("init");
  const file = join(cwd, "Makefile");
  writeFileSync(
    file,
    ".PHONY: lint e2e-build\nLINT_JOBS ?= 1\nlint:\n\techo lint\ne2e-build:\n\techo build\n",
  );
  const base = commit();
  writeFileSync(
    file,
    ".PHONY: lint e2e-build\nLINT_JOBS ?= 5\nlint:\n\techo faster\ne2e-build:\n\techo build\n",
  );
  const lintHead = commit();
  assert.deepEqual(select(base, lintHead), []);
  writeFileSync(
    file,
    ".PHONY: lint e2e-build\nLINT_JOBS ?= 5\nlint:\n\techo faster\ne2e-build: lint\n\techo build\n",
  );
  const dependent = commit();
  writeFileSync(
    file,
    ".PHONY: lint e2e-build\nLINT_JOBS ?= 5\nlint:\n\techo changed again\ne2e-build: lint\n\techo build\n",
  );
  assert.deepEqual(select(dependent, commit()), allShards);
  writeFileSync(
    file,
    ".PHONY: lint e2e-build\nLINT_JOBS ?= 5\nlint:\n\techo faster\ne2e-build:\n\techo changed\n",
  );
  assert.deepEqual(select(base, commit()), allShards);
});

test("does not truncate large changesets or split filenames on newlines", () => {
  const docs = Array.from({ length: 4_000 }, (_, index) => `docs/${index}.md`);
  assert.deepEqual(selectModified(...docs), []);
  assert.deepEqual(
    selectModified(...docs, "webui/src/name\nwith-newline.ts"),
    allShards,
  );
});

test("uses the merge base, includes deleted/renamed paths, and runs on unreadable or manual input", (t) => {
  const cwd = mkdtempSync(join(tmpdir(), "upbrr-e2e-scope-"));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  const env = {
    ...process.env,
    GIT_AUTHOR_NAME: "E2E Scope Test",
    GIT_AUTHOR_EMAIL: "e2e@example.invalid",
    GIT_COMMITTER_NAME: "E2E Scope Test",
    GIT_COMMITTER_EMAIL: "e2e@example.invalid",
  };
  const git = (...args) =>
    execFileSync("git", args, {
      cwd,
      env,
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    }).trim();
  const select = (...refs) =>
    JSON.parse(
      execFileSync(
        process.execPath,
        [fileURLToPath(new URL("./e2e-scope.mjs", import.meta.url)), ...refs],
        {
          cwd,
          encoding: "utf8",
          stdio: ["ignore", "pipe", "pipe"],
        },
      ),
    );
  const commit = (message) => {
    git("add", ".");
    git(
      "-c",
      `core.hooksPath=${hooks}`,
      "-c",
      "commit.gpgsign=false",
      "commit",
      "-m",
      message,
    );
    return git("rev-parse", "HEAD");
  };
  git("init");
  mkdirSync(join(cwd, "internal"));
  mkdirSync(join(cwd, "docs"));
  mkdirSync(join(cwd, "webui", "e2e"), { recursive: true });
  const hooks = join(cwd, "empty-hooks");
  mkdirSync(hooks);
  const spec = join(cwd, "webui", "e2e", "web-full-upload.spec.ts");
  writeFileSync(spec, "synthetic Playwright spec\n");
  writeFileSync(
    join(cwd, "internal", "runtime.go"),
    "synthetic runtime fixture\n",
  );
  const base = commit("fixture base");
  writeFileSync(join(cwd, "docs", "guide.md"), "synthetic documentation\n");
  const docsHead = commit("docs change");
  assert.deepEqual(select(base, docsHead), []);
  writeFileSync(spec, "modified Playwright spec\n");
  const specHead = commit("modify known spec");
  assert.deepEqual(select(docsHead, specHead), [2, 3, 4]);
  renameSync(spec, join(cwd, "docs", "removed-spec.txt"));
  assert.deepEqual(
    select(specHead, commit("rename spec outside E2E")),
    allShards,
  );
  renameSync(
    join(cwd, "internal", "runtime.go"),
    join(cwd, "internal", "runtime_test.go"),
  );
  assert.deepEqual(
    select(docsHead, commit("rename runtime to test")),
    allShards,
  );
  git("checkout", "--detach", base);
  rmSync(join(cwd, "internal", "runtime.go"));
  const newerBase = commit("delete runtime on base branch");
  assert.deepEqual(select(base, newerBase), allShards);
  assert.deepEqual(select(newerBase, docsHead), []);
  assert.deepEqual(select("missing-base", docsHead), allShards);
  assert.deepEqual(select(), allShards);
  assert.deepEqual(select("", ""), allShards);
});
