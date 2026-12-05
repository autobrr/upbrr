// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { allGoShards } from "./checks-scope.mjs";
import { selectPRChecks } from "./select-pr-checks.mjs";

const repository = "example/upbrr";
const ref = "refs/pull/42/merge";
const headRef = "feature";
const selector = "Select checks / Base main";
const scopeStep = "Select CI inputs";

function fixture(
  t,
  initialFiles = {},
  firstEdit = ["internal/core/feature.go", "package core\n"],
) {
  const cwd = process.cwd();
  const dir = mkdtempSync(join(tmpdir(), "upbrr-pr-scope-"));
  process.chdir(dir);
  t.after(() => {
    process.chdir(cwd);
    rmSync(dir, { recursive: true, force: true });
  });
  const git = (...args) =>
    execFileSync(
      "git",
      ["-c", "user.name=CI", "-c", "user.email=ci@example.invalid", ...args],
      { encoding: "utf8", stdio: "pipe" },
    ).trim();
  git("init", "-q");
  git("config", "core.hooksPath", join(dir, "no-hooks"));
  git("config", "commit.gpgsign", "false");
  const commit = (path, contents) => {
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, contents);
    git("add", "--", path);
    git("commit", "-qm", path);
    return git("rev-parse", "HEAD");
  };
  const spec = "webui/e2e/web-full-upload.spec.ts";
  commit(spec, "initial spec\n");
  for (const [path, contents] of Object.entries(initialFiles)) {
    commit(path, contents);
  }
  const base = commit(
    "Makefile",
    "lint:\n\techo lint\ne2e-build:\n\techo build\n",
  );
  const priorHead = commit(...firstEdit);
  const merge = (head, parent = base) =>
    git(
      "commit-tree",
      git("merge-tree", "--write-tree", parent, head),
      "-p",
      parent,
      "-p",
      head,
      "-m",
      "PR merge",
    );
  const priorMerge = merge(priorHead);
  return { base, priorHead, priorMerge, commit, git, merge, spec };
}

function priorRun(kind, id, head, merge) {
  return {
    id,
    workflow_id: 500,
    run_attempt: 1,
    run_number: id,
    event: "pull_request",
    status: "completed",
    conclusion: "success",
    path: `.github/workflows/${kind}.yml`,
    repository: { id: 100 },
    head_repository: { id: 200 },
    head_branch: headRef,
    head_sha: head,
    // Fork runs can lack pull_requests. The resolved local reference binds the PR.
    pull_requests: [],
    referenced_workflows: [
      {
        ref,
        sha: merge,
        path: `${repository}/.github/workflows/select-pr-checks.yml@${merge}`,
      },
    ],
  };
}

function job(run, name, ...steps) {
  return {
    name,
    run_id: run.id,
    run_attempt: 1,
    head_sha: run.head_sha,
    status: "completed",
    conclusion: "success",
    steps: steps.map((name) => ({
      name,
      status: "completed",
      conclusion: "success",
    })),
  };
}

function requestFor(runs, jobsByRun) {
  return async (path) => {
    if (path.includes("/workflows/")) return { workflow_runs: [...runs] };
    const id = Number(/\/runs\/(\d+)\/attempts\/1/.exec(path)?.[1]);
    if (path.includes("/jobs?")) return jobsByRun[id];
    return runs.find((run) => run.id === id);
  };
}

function jobList(jobs) {
  return { jobs, total_count: jobs.length };
}

function checkout(fixture, head, kind, base = fixture.base) {
  const merge = fixture.merge(head, base);
  fixture.git("checkout", "-q", "--detach", merge);
  const event = {
    number: 42,
    pull_request: {
      number: 42,
      base: { sha: base, ref: "main", repo: { id: 100 } },
      head: { sha: head, ref: headRef, repo: { id: 200 } },
    },
  };
  const env = {
    GITHUB_EVENT_NAME: "pull_request",
    GITHUB_REF: ref,
    GITHUB_SHA: merge,
    GITHUB_WORKFLOW_REF: `${repository}/.github/workflows/${kind}.yml@${ref}`,
    GITHUB_REPOSITORY: repository,
    GITHUB_REPOSITORY_ID: "100",
    GITHUB_RUN_NUMBER: "10",
    GITHUB_RUN_ATTEMPT: "1",
  };
  return (request, envOverrides) =>
    selectPRChecks(kind, event, { ...env, ...envOverrides }, request);
}

test("scopes production edits using platform and test imports on the PR and prior merge trees", {
  skip: process.env.GO_IMPACT_AVAILABLE === "false",
}, async (t) => {
  const leaf = "internal/leaf/leaf.go";
  const isolated = "internal/isolated/isolated.go";
  const isolatedTest = "internal/isolated/isolated_test.go";
  const inactive = "internal/isolated/inactive.go";
  const repo = fixture(
    t,
    {
      "go.mod": "module example.invalid/ci\n\ngo 1.23\n",
      [leaf]: "package leaf\nconst Version = 1\n",
      [isolated]: "package isolated\n",
      [isolatedTest]: "package isolated\n",
      [inactive]: "//go:build e2e\n\npackage isolated\n",
      "internal/bridge/bridge.go":
        'package bridge\nimport _ "example.invalid/ci/internal/leaf"\n',
      "internal/core/core.go": "package core\n",
      "internal/metadata/meta.go": "package metadata\n",
      "internal/core/leaf_linux_test.go":
        '//go:build race\n\npackage core\nimport _ "example.invalid/ci/internal/leaf"\n',
      "internal/releaseworkflow/flow.go": "package releaseworkflow\n",
      "internal/releaseworkflow/leaf_windows_test.go":
        'package releaseworkflow_test\nimport _ "example.invalid/ci/internal/bridge"\n',
    },
    [leaf, "package leaf\nconst Version = 2\n"],
  );
  repo.commit(isolated, "package isolated\nconst Version = 2\n");
  const head = repo.commit(
    isolatedTest,
    "package isolated\nconst testVersion = 2\n",
  );
  const select = checkout(repo, head, "checks");
  const old = priorRun("checks", 1, repo.priorHead, repo.priorMerge);
  const consumers = ["core", "core-comparisons", "core-hdr", "workflow"];
  const jobs = [
    job(old, selector, scopeStep),
    ...consumers.flatMap((shard) =>
      ["ubuntu-latest", "windows-latest", "macos-latest"].map((platform) =>
        job(old, `Go tests (${platform} / ${shard})`, "Run Go tests"),
      ),
    ),
  ];
  const fresh = await select(requestFor([], {}));
  assert.deepEqual(JSON.parse(fresh.go_shards), [...consumers, "other"]);
  repo.git("checkout", "-q", "--detach", repo.base);
  const advancedBase = repo.commit(
    "internal/metadata/meta.go",
    "package metadata\nconst Version = 2\n",
  );
  const incremental = await checkout(repo, head, "checks", advancedBase)(
    requestFor([old], { 1: jobList(jobs) }),
  );
  assert.deepEqual(JSON.parse(incremental.go_shards), ["media-metadata", "other"]);

  repo.git("checkout", "-q", "--detach", head);
  const activated = repo.commit(inactive, "package isolated\n");
  const missingOldOwner = await checkout(repo, activated, "checks")(
    requestFor([], {}),
  );
  assert.deepEqual(JSON.parse(missingOldOwner.go_shards), allGoShards);

  // Start from the same head so the old graph supports all changed paths.
  repo.git("checkout", "-q", "--detach", head);
  const broken = repo.commit(
    isolated,
    'package isolated\nimport _ "example.invalid/missing"\n',
  );
  const failedGraph = await checkout(repo, broken, "checks")(requestFor([], {}));
  assert.deepEqual(JSON.parse(failedGraph.go_shards), allGoShards);
});

test("reuses each Go shard only after all platforms passed, including across a no-op run", async (t) => {
  const repo = fixture(t);
  const testedHead = repo.commit(
    "webui/src/sample.ts",
    "export const ready = true;\n",
  );
  const noOpHead = repo.commit("docs/guide.md", "no checks\n");
  const head = repo.commit("documentation/guide.md", "documentation check\n");
  const select = checkout(repo, head, "checks");
  const old = priorRun("checks", 1, testedHead, repo.merge(testedHead));
  const noOp = priorRun("checks", 2, noOpHead, repo.merge(noOpHead));
  const jobs = [job(old, selector, scopeStep)];
  for (const shard of allGoShards) {
    for (const platform of [
      "ubuntu-latest",
      "windows-latest",
      "macos-latest",
    ]) {
      jobs.push(job(old, `Go tests (${platform} / ${shard})`, "Run Go tests"));
    }
  }
  const frontend = job(
    old,
    "Frontend checks",
    "Run frontend lint",
    "Run frontend typecheck",
  );
  frontend.steps[1].conclusion = "skipped";
  jobs.push(frontend);
  const priorJobs = {
    1: jobList(jobs),
    2: jobList([job(noOp, selector, scopeStep)]),
  };
  const request = requestFor([noOp, old], priorJobs);
  const selection = await select(request);
  assert.equal(selection.go, false);
  assert.equal(selection.docs, true);
  assert.equal(selection.frontend_lint, false);
  assert.equal(selection.frontend_types, true);
  jobs.find(
    ({ name }) => name === "Go tests (windows-latest / workflow)",
  ).steps[0].conclusion = "skipped";
  assert.deepEqual(JSON.parse((await select(request)).go_shards), ["workflow"]);
});

test("reuses only the same workflow's passing checks and keeps Go formatting on the full PR diff", async (t) => {
  const repo = fixture(t);
  const head = repo.commit("docs/guide.md", "new guide\n");
  const select = checkout(repo, head, "golangci-lint");
  const prior = priorRun("golangci-lint", 1, repo.priorHead, repo.priorMerge);
  const jobs = jobList([
    job(prior, selector, scopeStep),
    job(
      prior,
      "golangci-lint",
      "Run golangci-lint",
      "Check changed Go formatting",
    ),
  ]);
  const selection = await select(requestFor([prior], { 1: jobs }));
  assert.equal(selection.go_lint, false);
  assert.equal(selection.go_format, true);
  assert.equal(selection.go_policies, true);

  const selectLog = checkout(repo, head, "logpolicy");
  const log = priorRun("logpolicy", 2, repo.priorHead, repo.priorMerge);
  const publisher = job(log, "logpolicy", "Test logging report publisher");
  const logSelection = await selectLog(
    requestFor([log], {
      2: jobList([job(log, selector, scopeStep), publisher]),
    }),
  );
  assert.deepEqual(logSelection, { logpolicy: true, logcheck: true });
});

test("fetches an earlier tested merge quietly after the base advances with the same PR head", async (t) => {
  const repo = fixture(t);
  repo.git("checkout", "-q", "--detach", repo.base);
  const advancedBase = repo.commit("docs/guide.md", "new guide\n");
  repo.git("branch", "current", repo.merge(repo.priorHead, advancedBase));
  repo.git("update-ref", "refs/ci-fixtures/prior", repo.priorMerge);
  repo.git(
    "clone", "-q", "--no-local", "--single-branch", "--branch", "current", ".", "checkout",
  );
  process.chdir("checkout");

  const kind = "golangci-lint";
  const select = checkout(repo, repo.priorHead, kind, advancedBase);
  const run = priorRun(kind, 1, repo.priorHead, repo.priorMerge);
  const jobs = jobList([
    job(run, selector, scopeStep),
    job(run, "golangci-lint", "Run golangci-lint"),
  ]);
  const full = await select(requestFor([], {}));
  assert.equal(full.go_lint, true);

  const stderr = t.mock.method(process.stderr, "write", () => true);
  for (const [name, merge, expected] of [
    ["fast-forwarded base", repo.priorMerge, { ...full, go_lint: false }],
    ["unavailable merge", "f".repeat(40), full],
  ]) {
    assert.throws(() => repo.git("cat-file", "-e", `${merge}^{commit}`), name);
    const candidate = priorRun(kind, 1, repo.priorHead, merge);
    assert.deepEqual(
      await select(requestFor([candidate], { 1: jobs })),
      expected,
      name,
    );
  }
  repo.git("cat-file", "-e", `${repo.priorMerge}^{commit}`);
  const diagnostics = stderr.mock.calls
    .map(({ arguments: [chunk] }) => String(chunk))
    .join("");
  assert.match(diagnostics, /Verified golangci-lint coverage:/);
  assert.doesNotMatch(diagnostics, /fatal:/i);
});

test("selects E2E impact from both sides of a base advance and rejects changed proof inputs", async (t) => {
  const apiSpec = "webui/e2e/api-full-upload.spec.ts";
  const repo = fixture(t, { [apiSpec]: "initial spec\n" });
  const head = repo.commit(repo.spec, "updated PR spec\n");
  repo.git("checkout", "-q", "--detach", repo.base);
  const advancedBase = repo.commit(apiSpec, "updated base spec\n");
  const kind = "e2e";
  const run = priorRun(kind, 1, repo.priorHead, repo.priorMerge);
  const request = requestFor([run], {
    1: jobList([
      job(run, selector, scopeStep),
      job(run, "Playwright E2E (1/4)", "Verify test network isolation", "Run E2E"),
      ...[2, 3, 4].map((shard) =>
        job(run, `Playwright E2E (${shard}/4)`, "Run E2E"),
      ),
    ]),
  });
  for (const [currentHead, base, expected] of [
    [head, repo.base, "[2,3,4]"],
    [repo.priorHead, advancedBase, "[1]"],
    [head, advancedBase, "[1,2,3,4]"],
  ]) {
    const select = checkout(repo, currentHead, kind, base);
    assert.equal((await select(request)).shards, expected);
  }

  for (const path of [
    ".github/actions/shared/action.yml",
    "documentation/package.json",
  ]) {
    repo.git("checkout", "-q", "--detach", advancedBase);
    const changedBase = repo.commit(path, "{}\n");
    const select = checkout(repo, repo.priorHead, kind, changedBase);
    assert.equal((await select(request)).shards, "[1,2,3,4]", path);
  }
});

test("uses tested merge trees for the E2E delta and falls back without verifiable provenance", async (t) => {
  const repo = fixture(t);
  repo.commit(repo.spec, "updated spec\n");
  const head = repo.commit(
    "Makefile",
    "lint:\n\techo updated lint\ne2e-build:\n\techo build\n",
  );
  const select = checkout(repo, head, "e2e");
  const run = priorRun("e2e", 1, repo.priorHead, repo.priorMerge);
  const verifiedJobs = jobList([
    job(run, selector, scopeStep),
    job(
      run,
      "Playwright E2E (1/4)",
      "Verify test network isolation",
      "Run E2E",
    ),
  ]);
  assert.equal(
    (await select(requestFor([run], { 1: verifiedJobs }))).shards,
    "[2,3,4]",
  );
  const rolledBackBase = repo.merge(repo.priorHead, head);
  const replacedBase = repo.git(
    "commit-tree",
    `${repo.base}^{tree}`,
    "-p",
    `${repo.base}^`,
    "-m",
    "rewritten base",
  );
  const unrelated = repo.merge(repo.base, repo.priorHead);
  const divergent = repo.git(
    "commit-tree",
    `${repo.priorHead}^{tree}`,
    "-p",
    repo.base,
    "-m",
    "diverged",
  );
  const cases = [
    ["failure", { conclusion: "failure" }],
    ["cancelled", { conclusion: "cancelled" }],
    ["concurrent run", { status: "in_progress" }],
    ["partial rerun", { run_attempt: 2 }],
    ["different workflow", { path: ".github/workflows/checks.yml" }],
    ["different fork", { head_repository: { id: 201 } }],
    [
      "different PR",
      {
        referenced_workflows: [
          { ...run.referenced_workflows[0], ref: "refs/pull/43/merge" },
        ],
      },
    ],
    ["missing merge provenance", { referenced_workflows: [] }],
    ["base rollback", priorRun("e2e", 1, repo.priorHead, rolledBackBase)],
    [
      "divergent base force push",
      priorRun("e2e", 1, repo.priorHead, repo.merge(repo.priorHead, replacedBase)),
    ],
    ["wrong merge parents", priorRun("e2e", 1, repo.priorHead, unrelated)],
    [
      "divergent PR force push",
      priorRun("e2e", 1, divergent, repo.merge(divergent)),
    ],
  ];
  for (const [name, overrides] of cases) {
    const candidate = { ...run, ...overrides };
    const selection = await select(
      requestFor([candidate], {
        1: jobList(
          verifiedJobs.jobs.map((job) => ({ ...job, head_sha: candidate.head_sha })),
        ),
      }),
    );
    assert.equal(selection.shards, "[1,2,3,4]", name);
  }
  const rerun = await select(requestFor([run], { 1: verifiedJobs }), {
    GITHUB_RUN_ATTEMPT: "2",
  });
  assert.equal(rerun.shards, "[1,2,3,4]");
  assert.equal(
    (
      await select(
        requestFor([run], { 1: { ...verifiedJobs, total_count: 3 } }),
      )
    ).shards,
    "[1,2,3,4]",
  );
  assert.equal(
    (
      await select(async () => {
        throw new Error("denied");
      })
    ).shards,
    "[1,2,3,4]",
  );
  verifiedJobs.jobs[0].name = "Select checks / Base release";
  assert.equal(
    (await select(requestFor([run], { 1: verifiedJobs }))).shards,
    "[1,2,3,4]",
  );
});
