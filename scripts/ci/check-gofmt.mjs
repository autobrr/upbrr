// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process";

const [base, head] = process.argv.slice(2);
if (!base || !head) {
  console.error("Usage: node scripts/ci/check-gofmt.mjs <base> <head>");
  process.exit(2);
}

try {
  const paths = execFileSync(
    "git",
    [
      "diff",
      "--name-only",
      "--diff-filter=ACMRT",
      "--no-renames",
      "-z",
      `${base}...${head}`,
      "--",
    ],
    { encoding: "utf8" },
  )
    .split("\0")
    .filter((path) => path.endsWith(".go"));
  const unformatted = paths.flatMap((path) => {
    const source = execFileSync("git", ["show", `${head}:${path}`]);
    const output = execFileSync("gofmt", [], { input: source });
    return source.equals(output) ? [] : [path];
  });
  if (unformatted.length) {
    console.error(
      `Run gofmt on these changed files:\n${unformatted.join("\n")}`,
    );
    process.exitCode = 1;
  }
} catch (error) {
  console.error("Unable to check changed Go formatting:", error.message);
  process.exitCode = 1;
}
