// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process";
import { existsSync, mkdtempSync, realpathSync, rmdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, posix, relative, sep } from "node:path";

// Match the Go test matrix and its package inventory. Include both cgo modes
// on native runners, where Go's default depends on the installed compiler.
const builds = [
  ["linux", "amd64", "1", "-race"],
  ["linux", "amd64", "1"],
  ["windows", "amd64", "0"],
  ["windows", "amd64", "1"],
  ["darwin", "arm64", "0"],
  ["darwin", "arm64", "1"],
];

function readPackages(cwd, [GOOS, GOARCH, CGO_ENABLED, race], timeout) {
  const output = execFileSync(
    "go",
    [
      "list",
      // Dependency loading needs no VCS status scan of each temporary checkout.
      "-buildvcs=false",
      "-mod=readonly",
      "-test",
      "-json=Module,Dir,ImportPath,ForTest,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Deps,EmbedFiles,TestEmbedFiles,XTestEmbedFiles",
      ...(race ? [race] : []),
      "./...",
    ],
    {
      cwd,
      env: {
        ...process.env,
        GOENV: "off",
        GOFLAGS: "",
        GOTOOLCHAIN: "local",
        GOWORK: "off",
        GOOS,
        GOARCH,
        CGO_ENABLED,
      },
      encoding: "utf8",
      maxBuffer: 16 * 1024 * 1024,
      stdio: ["ignore", "pipe", "pipe"],
      timeout,
    },
  );
  return output
    .trim()
    .split(/\r?\n(?=\{)/)
    .map((record) => JSON.parse(record))
    // Normal packages and synthetic test mains each carry their transitive
    // dependencies. The test main includes internal and external test imports.
    .filter((pkg) => pkg.Module?.Main && !pkg.ForTest)
    .map((pkg) => {
      const dir = relative(cwd, pkg.Dir).split(sep).join("/");
      const sourcePaths = (files) =>
        files
          .filter((file) => !isAbsolute(file))
          .map((file) => posix.join(dir, file));
      const module = pkg.Module.Path;
      return {
        id: pkg.ImportPath,
        owner: posix.join(module, dir),
        sources: sourcePaths([...(pkg.GoFiles ?? []), ...(pkg.CgoFiles ?? [])]),
        tests: sourcePaths([
          ...(pkg.TestGoFiles ?? []),
          ...(pkg.XTestGoFiles ?? []),
        ]),
        embeds: sourcePaths(pkg.EmbedFiles ?? []),
        testEmbeds: sourcePaths([
          ...(pkg.TestEmbedFiles ?? []),
          ...(pkg.XTestEmbedFiles ?? []),
        ]),
        deps: (pkg.Deps ?? [])
          .map((path) => path.split(" ", 1)[0])
          .filter((path) => path === module || path.startsWith(`${module}/`)),
      };
    });
}

export function goTestGraphs() {
  const trees = new Map();
  let deadline;
  return (tree) => {
    if (!/^[0-9a-f]{40}$/.test(tree)) return null;
    if (trees.has(tree)) return trees.get(tree);
    deadline ??= Date.now() + 75_000;
    const remaining = () => Math.max(1, deadline - Date.now());
    trees.set(tree, null);
    if (remaining() === 1) return null;

    try {
      const temp = mkdtempSync(join(tmpdir(), "upbrr-go-scope-"));
      const cwd = join(temp, "tree");
      const worktree = (timeout, ...args) =>
        execFileSync(
          "git",
          ["-c", `core.hooksPath=${join(temp, "no-hooks")}`, "worktree", ...args],
          { stdio: "pipe", timeout },
        );
      let packages;
      try {
        worktree(remaining(), "add", "--quiet", "--detach", cwd, tree);
        if (
          !existsSync(join(cwd, "go.work")) &&
          !existsSync(join(cwd, "vendor"))
        ) {
          packages = builds.map((build) => readPackages(cwd, build, remaining()));
        }
      } finally {
        if (existsSync(join(cwd, ".git"))) {
          if (dirname(realpathSync(cwd)) !== realpathSync(temp)) {
            throw new Error("Go scope worktree moved outside its temporary directory");
          }
          worktree(10_000, "remove", "--force", cwd);
        }
        rmdirSync(temp);
      }
      if (packages?.every((build) => build.length)) trees.set(tree, packages);
    } catch {
      console.error(`Could not resolve Go test dependencies for tree ${tree}.`);
    }
    return trees.get(tree);
  };
}

export function goTestConsumers(paths, { base, head, graphs }) {
  const consumers = new Set();
  for (const tree of new Set([base, head])) {
    const builds = graphs(tree);
    if (!builds) return null;
    const found = new Set();
    for (const packages of builds) {
      const changedPackages = new Set();
      for (const pkg of packages) {
        const sources = pkg.sources.filter((path) => paths.has(path));
        for (const path of sources) found.add(path);
        if (sources.length || pkg.embeds.some((path) => paths.has(path)))
          changedPackages.add(pkg.id);
        for (const path of pkg.tests) {
          if (!paths.has(path)) continue;
          found.add(path);
          consumers.add(pkg.owner);
        }
      }
      for (const { id, owner, deps, testEmbeds } of packages) {
        if (
          changedPackages.has(id) ||
          deps.some((dep) => changedPackages.has(dep)) ||
          testEmbeds.some((path) => paths.has(path))
        ) {
          consumers.add(owner);
        }
      }
    }
    if (found.size !== paths.size) return null;
  }
  return consumers;
}
