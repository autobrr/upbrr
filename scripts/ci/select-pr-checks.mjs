// Copyright (c) 2025-2026, Audionut and the autobrr contributors.
// SPDX-License-Identifier: GPL-2.0-or-later

import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { changedFiles } from "./changed-paths.mjs";
import {
  allGoShards,
  frontendChecks,
  selectChecks,
  selectGoTestShards,
} from "./checks-scope.mjs";
import { selectE2EShards } from "./e2e-scope.mjs";
import { goTestGraphs } from "./go-test-impact.mjs";
import {
  lintPolicies,
  loggingPolicies,
  selectPolicies,
} from "./policy-scope.mjs";

const selectorPath = ".github/workflows/select-pr-checks.yml";
const platforms = ["ubuntu-latest", "windows-latest", "macos-latest"];
const coverageInputs = [
  ".gitattributes",
  ".golangci.yml",
  "go.mod",
  "go.sum",
  "go.work",
  "go.work.sum",
  ":(glob)**/.npmrc",
  ":(glob)**/package.json",
  ":(glob)**/pnpm-lock.yaml",
  ":(glob)**/pnpm-workspace.yaml",
  ":(glob)webui/*config.*",
  ":(glob)webui/tsconfig*.json",
];
const jobSteps = {
  checks: {
    frontend_lint: ["Frontend checks", "Run frontend lint"],
    frontend_knip: ["Frontend checks", "Run frontend dead-code lint"],
    frontend_types: ["Frontend checks", "Run frontend typecheck"],
    frontend_unit: ["Frontend checks", "Run frontend unit tests"],
    frontend_format: ["Frontend checks", "Check frontend formatting"],
    docs: ["Documentation checks", "Check documentation"],
    monitor: ["Vulnerability monitor tests", "Run vulnerability monitor tests"],
  },
  "golangci-lint": {
    go_lint: ["golangci-lint", "Run golangci-lint"],
    architecture: ["golangci-lint", "Run architecture ownership policy"],
    go_policies: [
      "golangci-lint",
      "Run path portability policy",
      "Run composite literal layout policy",
    ],
    workflow_contract: ["golangci-lint", "Validate release workflow contracts"],
    correction_choices: ["golangci-lint", "Validate Input correction choices"],
  },
  logpolicy: {
    logpolicy: ["logpolicy", "Test logging report publisher"],
    logcheck: ["logpolicy", "Run logging policy checker"],
  },
};

function select(kind, files, range) {
  if (kind === "e2e") return new Set(selectE2EShards(files, range));
  const paths = files?.map(({ path }) => path) ?? null;
  if (kind === "checks") {
    const suites = selectChecks(paths);
    if (suites.delete("go")) {
      for (const shard of selectGoTestShards(files, range) ?? allGoShards)
        suites.add(shard);
    }
    return suites;
  }
  const policies = kind === "golangci-lint" ? lintPolicies : loggingPolicies;
  const selected = selectPolicies(paths);
  return new Set(policies.filter((policy) => selected.has(policy)));
}

function outputs(kind, selected) {
  const has = (key) => selected.has(key);
  const flags = (keys) =>
    Object.fromEntries(keys.map((key) => [key, has(key)]));
  if (kind === "e2e")
    return { shards: JSON.stringify([1, 2, 3, 4].filter(has)) };
  if (kind === "checks") {
    const shards = allGoShards.filter(has);
    return {
      go: shards.length > 0,
      go_shards: JSON.stringify(shards),
      frontend: frontendChecks.some(has),
      ...flags([...frontendChecks, "docs", "monitor"]),
    };
  }
  if (kind === "golangci-lint")
    return { lint: lintPolicies.some(has), ...flags(lintPolicies) };
  return { logpolicy: selected.size > 0, logcheck: has("logcheck") };
}

function git(args, stdio) {
  return execFileSync("git", args, {
    encoding: "utf8",
    timeout: 15_000,
    stdio,
  }).trim();
}

function sha(value) {
  return typeof value === "string" && /^[0-9a-f]{40}$/.test(value);
}

function passed(record) {
  return record?.status === "completed" && record.conclusion === "success";
}

function priorMerge(run, current) {
  if (
    !passed(run) ||
    run.event !== "pull_request" ||
    run.path !== current.workflow ||
    run.repository?.id !== current.repositoryId ||
    run.head_repository?.id !== current.headRepositoryId ||
    run.head_branch !== current.headRef ||
    run.run_attempt !== 1 ||
    !sha(run.head_sha) ||
    !Number.isSafeInteger(run.id) ||
    !Number.isSafeInteger(run.workflow_id) ||
    !Number.isSafeInteger(run.run_number) ||
    run.run_number >= current.runNumber ||
    !Array.isArray(run.referenced_workflows) ||
    run.referenced_workflows.length !== 1
  )
    return;

  // A local reusable workflow is resolved at the caller's commit. Require the
  // provider's exact local-reference form and reject nested/external calls.
  const marker = run.referenced_workflows[0];
  if (
    sha(marker?.sha) &&
    marker.ref === current.ref &&
    marker.path === `${current.repository}/${selectorPath}@${marker.sha}`
  )
    return marker.sha;
}

function priorCoverage(kind, run, result, baseRef) {
  const { jobs, total_count: count } = result;
  if (
    !Array.isArray(jobs) ||
    jobs.length !== count ||
    jobs.some(
      (job) =>
        job.run_id !== run.id ||
        job.run_attempt !== run.run_attempt ||
        job.head_sha !== run.head_sha,
    )
  )
    return new Set();
  const byName = new Map(jobs.map((job) => [job.name, job]));
  if (byName.size !== jobs.length) return new Set();
  const succeeded = (name, ...steps) => {
    const job = byName.get(name);
    return (
      passed(job) &&
      Array.isArray(job.steps) &&
      steps.every((name) => {
        const matches = job.steps.filter((step) => step.name === name);
        return matches.length === 1 && passed(matches[0]);
      })
    );
  };
  if (!succeeded(`Select checks / Base ${baseRef}`, "Select CI inputs"))
    return new Set();

  const covered = new Set();
  if (kind === "e2e") {
    for (const shard of [1, 2, 3, 4]) {
      const steps =
        shard === 1
          ? ["Verify test network isolation", "Run E2E"]
          : ["Run E2E"];
      if (succeeded(`Playwright E2E (${shard}/4)`, ...steps))
        covered.add(shard);
    }
    return covered;
  }
  if (kind === "checks") {
    for (const shard of allGoShards) {
      if (
        platforms.every((os) =>
          succeeded(`Go tests (${os} / ${shard})`, "Run Go tests"),
        )
      ) {
        covered.add(shard);
      }
    }
  }
  for (const [check, steps] of Object.entries(jobSteps[kind])) {
    if (succeeded(...steps)) covered.add(check);
  }
  return covered;
}

async function githubRequest(path) {
  const response = await fetch(`${process.env.GITHUB_API_URL}${path}`, {
    headers: {
      Accept: "application/vnd.github+json",
      Authorization: `Bearer ${process.env.GITHUB_TOKEN}`,
    },
    redirect: "error",
    signal: AbortSignal.timeout(5_000),
  });
  if (!response.ok)
    throw new Error(`GitHub Actions API returned ${response.status}`);
  return response.json();
}

export async function selectPRChecks(
  kind,
  event,
  env,
  request = githubRequest,
) {
  if (kind !== "e2e" && !Object.hasOwn(jobSteps, kind)) {
    throw new Error("Unknown CI workflow");
  }
  const pr = event.pull_request;
  const base = pr?.base?.sha;
  const head = pr?.head?.sha;
  const fullFiles = sha(base) && sha(head) ? changedFiles(base, head) : null;
  let full = select(kind, fullFiles, { base, head });
  const workflow = `.github/workflows/${kind}.yml`;
  const ref = `refs/pull/${pr?.number}/merge`;
  const current = {
    workflow,
    ref,
    repository: env.GITHUB_REPOSITORY,
    repositoryId: Number(env.GITHUB_REPOSITORY_ID),
    headRepositoryId: pr?.head?.repo?.id,
    headRef: pr?.head?.ref,
    runNumber: Number(env.GITHUB_RUN_NUMBER),
  };
  const merge = env.GITHUB_SHA;
  if (
    fullFiles === null ||
    env.GITHUB_EVENT_NAME !== "pull_request" ||
    env.GITHUB_RUN_ATTEMPT !== "1" ||
    env.GITHUB_REF !== ref ||
    event.number !== pr?.number ||
    !Number.isSafeInteger(pr?.number) ||
    !sha(merge) ||
    !Number.isSafeInteger(current.repositoryId) ||
    !Number.isSafeInteger(current.runNumber) ||
    !Number.isSafeInteger(current.headRepositoryId) ||
    pr.base.repo?.id !== current.repositoryId ||
    !pr.base.ref ||
    !current.headRef ||
    env.GITHUB_WORKFLOW_REF !== `${current.repository}/${workflow}@${ref}`
  )
    return outputs(kind, full);

  try {
    // Only inherit results from the currently trusted workflow and selector
    // definitions. PR edits to a coverage-producing CI input use full scope.
    const trustedPaths = [
      workflow,
      selectorPath,
      ".github/actions",
      "scripts/ci",
    ];
    if (
      git(["rev-parse", "HEAD"]) !== merge ||
      git(["show", "-s", "--format=%P", merge]) !== `${base} ${head}`
    ) {
      return outputs(kind, full);
    }
    git(["diff", "--no-ext-diff", "--quiet", base, merge, "--", ...trustedPaths]);

    const graphs =
      kind === "checks" && env.GO_IMPACT_AVAILABLE !== "false"
        ? goTestGraphs()
        : undefined;
    if (kind === "checks") {
      // The Go matrix tests the provider's merge checkout, including any
      // package/import changes on the target branch after the PR forked.
      const mergedFiles = changedFiles(base, merge, { trees: true });
      full = select(kind, mergedFiles && [...fullFiles, ...mergedFiles], {
        base,
        head: merge,
        graphs,
      });
    }
    const api = `/repos/${current.repository}/actions`;
    const query = new URLSearchParams({
      event: "pull_request",
      branch: current.headRef,
      status: "success",
      per_page: "12",
    });
    const { workflow_runs: runs } = await request(
      `${api}/workflows/${kind}.yml/runs?${query}`,
    );
    const uncovered = new Set(full);
    let latestDelta;
    // ponytail: bound the lookback. Missing older proofs re-run their checks.
    for (const listed of runs.sort((a, b) => b.run_number - a.run_number)) {
      const olderMerge = priorMerge(listed, current);
      if (!olderMerge || olderMerge === merge) continue;
      const url = `${api}/runs/${listed.id}/attempts/1`;
      const run = await request(url);
      if (
        run.id !== listed.id ||
        run.workflow_id !== listed.workflow_id ||
        priorMerge(run, current) !== olderMerge
      )
        continue;

      try {
        // A checkout may lack an older synthetic merge even when origin serves it.
        const showParents = ["show", "-s", "--format=%P", olderMerge];
        let parents;
        try {
          parents = git(showParents, "pipe");
        } catch {
          git(["fetch", "--quiet", "--no-tags", "origin", olderMerge], "pipe");
          parents = git(showParents, "pipe");
        }
        const [olderBase, olderHead, extraParent] = parents.split(" ");
        if (!sha(olderBase) || olderHead !== run.head_sha || extraParent) continue;
        git(["merge-base", "--is-ancestor", olderBase, base], "pipe");
        git(["merge-base", "--is-ancestor", olderHead, head], "pipe");
        git([
          "diff",
          "--no-ext-diff",
          "--quiet",
          olderBase,
          olderMerge,
          "--",
          ...trustedPaths,
        ]);
        git([
          "diff",
          "--no-ext-diff",
          "--quiet",
          olderMerge,
          merge,
          "--",
          ...trustedPaths,
          ...coverageInputs,
        ]);
      } catch {
        continue;
      }
      const files = changedFiles(olderMerge, merge, { trees: true });
      if (files === null) continue;
      const coverage = priorCoverage(
        kind,
        run,
        await request(`${url}/jobs?per_page=100`),
        pr.base.ref,
      );
      if (!coverage.size) continue;
      const delta = select(kind, files, {
        base: olderMerge,
        head: merge,
        trees: true,
        graphs,
      });
      latestDelta ??= delta;
      for (const key of coverage) {
        if (!delta.has(key)) uncovered.delete(key);
      }
      console.error(
        `Verified ${kind} coverage: run=${run.id} attempt=1 merge=${olderMerge} checks=${[...coverage].join(",")}`,
      );
      if (
        [...uncovered].every(
          (key) => latestDelta.has(key) || key === "go_format",
        )
      )
        break;
    }
    return outputs(
      kind,
      latestDelta ? new Set([...latestDelta, ...uncovered]) : full,
    );
  } catch {
    console.error(
      `Unable to verify prior ${kind} coverage. Using full PR scope.`,
    );
    return outputs(kind, full);
  }
}

if (
  process.argv[1] &&
  resolve(process.argv[1]) === fileURLToPath(import.meta.url)
) {
  const event = JSON.parse(readFileSync(process.env.GITHUB_EVENT_PATH, "utf8"));
  const selected = await selectPRChecks(process.argv[2], event, process.env);
  for (const [key, value] of Object.entries(selected))
    console.log(`${key}=${value}`);
}
