// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process";

export function changedFiles(base, head, { trees = false } = {}) {
  if (!base || !head) return null;
  try {
    // Keep old and new rename paths, deletions, and every changed file without API pagination limits.
    const fields = execFileSync(
      "git",
      [
        "diff",
        "--name-status",
        "--no-renames",
        "-z",
        ...(trees ? [base, head] : [`${base}...${head}`]),
        "--",
      ],
      {
        encoding: "utf8",
      },
    ).split("\0");
    const files = [];
    for (let i = 0; i < fields.length - 1; i += 2) {
      files.push({ status: fields[i], path: fields[i + 1] });
    }
    return files;
  } catch {
    console.warn("Could not read the CI input diff.");
    return null;
  }
}

export function changedPaths(base, head) {
  return changedFiles(base, head)?.map(({ path }) => path) ?? null;
}
