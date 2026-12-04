// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync, spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { test } from "node:test";
import assert from "node:assert/strict";

const script = fileURLToPath(new URL("./check-gofmt.mjs", import.meta.url));

test("checks changed Go tests and fails closed when the diff is unavailable", () => {
  const cwd = mkdtempSync(join(tmpdir(), "upbrr-gofmt-"));
  const git = (...args) =>
    execFileSync("git", args, {
      cwd,
      encoding: "utf8",
      stdio: ["ignore", "pipe", "pipe"],
    }).trim();
  const check = (base, head) =>
    spawnSync(process.execPath, [script, base, head], {
      cwd,
      encoding: "utf8",
    });
  try {
    git("init");
    git("config", "user.name", "Test");
    git("config", "user.email", "test@example.invalid");
    writeFileSync(join(cwd, "old.go"), "package example\n");
    git("add", ".");
    git("commit", "-m", "base");
    const base = git("rev-parse", "HEAD");
    writeFileSync(
      join(cwd, "example_test.go"),
      "package example\n\nfunc TestExample() {}\n",
    );
    git("rm", "old.go");
    git("add", ".");
    git("commit", "-m", "change");
    const head = git("rev-parse", "HEAD");
    assert.equal(check(base, head).status, 0);
    // CI may check out a merge where this head path was renamed on the base.
    git("mv", "example_test.go", "renamed_test.go");
    assert.equal(check(base, head).status, 0);
    git("mv", "renamed_test.go", "example_test.go");
    writeFileSync(
      join(cwd, "example_test.go"),
      "package example\nfunc TestExample(){println(1)}\n",
    );
    git("add", ".");
    git("commit", "-m", "unformatted");
    const bad = check(base, git("rev-parse", "HEAD"));
    assert.equal(bad.status, 1);
    assert.match(bad.stderr, /example_test\.go/);
    assert.equal(check("invalid-revision", head).status, 1);
  } finally {
    rmSync(cwd, { recursive: true, force: true });
  }
});
