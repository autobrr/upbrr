# Contributing to upbrr

Thanks for taking interest in contributing! We welcome anyone who wants to help move the project forward.

If you have an idea for a bigger feature or a change, it is usually a good idea to discuss it first to make sure it aligns with the project. Open an issue or post in the [autobrr Discord](https://discord.autobrr.com).

This document is a guide to help you through the process of contributing to upbrr.

## Become a contributor

- **Code** — new features, bug fixes, improvements
- **Report bugs** — with clear reproduction steps and environment details
- **Tracker implementations** — support for new private trackers lives under
  `internal/trackers/impl`; follow [`ADDING_TRACKERS.md`](./ADDING_TRACKERS.md) for the required
  module, auth, naming, registry, config, and validation contracts
- **Documentation** — public guides under `documentation/`, this file, the README, or inline Go/TS docs

## Reporting bugs and requesting features

Use the [bug report template](.github/ISSUE_TEMPLATE/bug_report.md) for unexpected behavior and the [feature request template](.github/ISSUE_TEMPLATE/feature_request.md) for new capabilities. Search open and closed issues first. For development or PR builds, check the relevant Markdown documentation in this repository at the build's commit or branch; the public introduction identifies the version covered by the site.

### Automated bug-report completeness check

Newly opened, human-authored bug reports are checked once by the default-branch workflow. A report is explicitly identified by its `[Bug]` title prefix (case-insensitive) or the `<!-- upbrr-bug-report:v1 -->` marker. A `[Feature]` prefix or `<!-- upbrr-feature-request:v1 -->` marker exempts it, even if it also contains bug identification. Unclassified issues are left for manual triage. All issues authored by Audionut's numeric GitHub account ID `13182387` are exempt; the event sender and display name do not grant this exemption.

“Significantly different” means any of these specific structural failures:

- Missing a required heading: **What happened?**, **Version and environment**, **Steps to reproduce**, **Expected behavior**, or **Actual behavior**. Heading case, level, and closing Markdown hashes may vary.
- Empty **What happened?**, **Expected behavior**, or **Actual behavior** content after removing comments and Markdown scaffolding, or a placeholder-only answer (`N/A`, `NA`, `none`, `unknown`, `TODO`, `TBD`, or ellipses; case-insensitive). Answers must contain at least one letter or number; this is a completeness check, not semantic validation.
- Missing or unfilled **upbrr version and build**, **Installation method**, or **Operating system and architecture** bullets under **Version and environment**. Keep those field names and put each answer after its colon on the same line; the same placeholder rules apply.
- No numbered reproduction step with a non-placeholder answer on the same line.

Additional details, subsections, screenshots, logs, and reordered sections are allowed. Optional sections may be removed or left blank. Checklist wording and checkbox state are not automatic rejection criteria; reporters are still expected to complete the prerequisites, including checking repository documentation for development builds. Headings inside comments or fenced code do not satisfy the required structure.

An incomplete report receives the `invalid` label, a GitHub Actions bot comment listing missing information, and closure as not planned. The reporter's text is never edited or deleted. Correct the report and ask a maintainer to reopen it. There is no automatic reopening, validation on edits/reopening/label changes, historical sweep, or validation on manually rerun workflow attempts. A report changed while the workflow was queued is left for manual triage.

The repository must have an `invalid` label. Failure to apply it or publish the explanation stops the workflow before closure. The issue job uses only default-branch code with `contents: read` and `issues: write`; issue text is read as JSON data, never interpolated into a shell command. Pull-request runs only execute the offline test job with read-only permissions. No live issue is changed by the tests:

```sh
python3 -m unittest discover -s scripts/issue_reports -v
```

## Developer guide

### Dependencies

Install the following on your machine:

- [Git](https://git-scm.com/)
- [Go](https://golang.org/dl/) — see [go.mod](./go.mod) for the required version
- [Node.js](https://nodejs.org) (`>=24` for the frontend and public documentation; Node 26 is within this range, while CI stays on Node 24 for a consistent baseline)
- [pnpm](https://pnpm.io/installation) — use the version pinned in `webui/package.json` and `documentation/package.json` via `packageManager`
- [GNU Make](https://www.gnu.org/software/make/) — top-level shortcuts for builds, checks, and formatting
- [golangci-lint](https://golangci-lint.run/) — use the version pinned in the [CI workflow](./.github/workflows/golangci-lint.yml) for local checks

### Supported platforms

Local builds and contributor checks support native tooling on macOS, Linux, and Windows.

- **macOS 13 Ventura or newer** — zsh or bash (required by Go 1.27).
- **Linux** — bash.
- **Windows** — PowerShell 7+ or Git Bash. WSL works but is not required.

Notes:

- CLI binaries are named `upbrr` on Unix and `upbrr.exe` on Windows. The Makefile picks the right suffix automatically for `make backend`.
- Prefer `make build` for full local builds. It dispatches to `scripts/build.sh` on macOS/Linux and `scripts/build.ps1` on Windows; use the scripts directly only when debugging script behavior.
- Line endings are normalised via `.gitattributes` and `.editorconfig`.

Pull-request Go checks use six shards on Linux, Windows, and macOS: general
core, comparison core, HDR/native/decoded core, workflow, combined media/metadata/config/database, and
the remaining packages. Core tests are partitioned by their top-level names; all
other packages enter exactly one shard. New packages default to the remaining
packages shard unless they match an existing owner. List the packages for a shard with
`pwsh -NoProfile -File scripts/ci/go-test-packages.ps1 -Shard <name>`. Linux shards use the race detector; Windows and macOS shards run native tests. `make test-go` still runs the full race suite locally.
Pull-request jobs start with the complete merge-base diff, including deletions and
both sides of renames. The [checks workflow](.github/workflows/checks.yml)
selects Go, frontend, documentation and vulnerability-monitor jobs. Frontend
checks share one dependency install. Formatting config, ESLint config and
the loopback test script select the checks that consume them. TS/TSX, unit
tests, dependencies and generated inputs keep the full frontend set.

Each PR workflow can reuse a check that passed on an earlier merge tree for
the same PR, target branch and source repository. The selector verifies the
merge parents and the successful jobs and steps through GitHub Actions. The
earlier base and PR head must be ancestors of their current counterparts, so
coverage can survive a fast-forward of the target branch even when the PR head
stays the same. The selector compares the full tested merge trees so changes
from either branch count toward the checks that need to run.

A skipped job or step adds no coverage. The selector can look back past an
intervening failed, canceled or skipped run and still checks the whole delta
from the proven tree. Historical proof is limited to first attempts, unchanged
trusted CI definitions, unchanged dependency configuration and up to 12
recent successful runs per workflow. When the selector finds no usable proof,
it uses the complete PR diff. Changed-file Go formatting always uses the
complete PR diff when selected. The selector logs the run, attempt and merge
commit used as evidence.

Go PRs can narrow the matrix for edits to existing production Go files and
their accompanying tests. For the first run, the selector compares the target
tree with the PR merge tree. For incremental runs, it also compares each
verified prior merge tree with the current merge tree. It uses Go's package and
test dependencies from both sides of each comparison for Linux amd64 (including
race), Windows amd64 and macOS arm64. Changes that only edit existing tests can
narrow through the package list in [the checks selector](scripts/ci/checks-scope.mjs).

A selected shard runs on all three platforms. Changes affecting core select all
three core shards, and narrowed Go runs include the remaining-packages shard for
repository-wide tests. Fixtures, shared inputs, Go file additions, deletions,
renames and inputs that the selector cannot attribute use the full Go matrix. Missing
or failed dependency graphs also use the full matrix. When changing the Go
matrix's platforms or build flags, update the [graph contexts](scripts/ci/go-test-impact.mjs)
to match. Main pushes still warm every Go shard's caches.

Go lint and repository policies share one runner. Go test-only edits select
Go lint, changed-file formatting, architecture, path and literal checks.
Go tests under `internal/` and `cmd/upbrr/` also select logging policy.
Frontend TS/TSX selects architecture. Frontend `.test.ts` and `.test.tsx`
files also select logging policy. Generated transport types and correction
choices select their generation checks. Logging reporter edits run the
publisher tests without setting up Go. The trusted logging count report still
follows each completed PR logging-policy workflow.

Shared or unclassified paths use conservative defaults. Unreadable diffs or
failed selectors run the applicable checks in full, and manual runs cover all
suites. Selected frontend checks and Go policies can still report results
after another check fails.

## How to contribute

- **Fork and clone:** [Fork the upbrr repository](https://github.com/autobrr/upbrr/fork) and clone it to start working on your changes.
- **Branching:** Create a descriptively named branch.
  - Example: `git checkout -b fix/bt-dupe-check` or `git checkout -b feat/playlist-selection`
- **Coding:** Keep changes narrow and match the surrounding style. For Go, follow [the backend guidance](internal/AGENTS.md) and run the applicable checks. For frontend work, see the [Web UI development guide](./webui/README.md) and [`webui/AGENTS.md`](./webui/AGENTS.md), and run the applicable Prettier and ESLint checks.
- **Commit messages:** Follow [Conventional Commits](https://www.conventionalcommits.org/); a repo-local validator is available. See [Commit message format](#commit-message-format) below.
  - No need to force-push or rebase — we squash on merge.
- **Pull requests:** Use the [pull request template](.github/pull_request_template.md) unless a maintainer explicitly specifies another format. Mark it _Draft_ if still in progress. Reference related issues. Update public documentation for user-visible changes.
- **Code review:** Be open to feedback during review.

### Pull request Docker images

Docker CI validates every pull request on Linux amd64. Same-repository, non-Dependabot pull requests also publish `ghcr.io/autobrr/upbrr:pr<number>` after a successful build. Fork and Dependabot pull requests remain build-only. The build job has read-only repository access; a separate job publishes the exported image without checking out or running pull request code. See the [installation guide](documentation/docs/getting-started/installation.md#test-a-pull-request-image) for testing instructions.

### Public documentation

The Docusaurus site under `documentation/` is published at [upbrr.com](https://upbrr.com). Keep affected pages, navigation, and cross-links synchronized with user-visible CLI, configuration, Web UI, workflow, tracker, installation, upgrade, and API changes.

```powershell
pnpm --dir documentation install --frozen-lockfile
pnpm --dir documentation run check
```

Production documentation is built from the exact release tag and published only by the release workflow. Never commit `documentation/build/`.

### Temporary dependency exceptions

#### WebUI glob matcher resolution

The WebUI pins minimatch 11.0.3 for the exact ESLint 10.4.0,
`@eslint/config-array` 0.23.5 and TypeScript-ESLint estree 8.60.0 consumers to
address GHSA-g3hv-75wg-m249. Published parent upgrades still require affected
minimatch 10 releases. The override is limited to their retained matching APIs;
minimatch 11 removes APIs such as `makeRe` and changes some glob semantics.
Reassess the override when updating these parents, and remove it once their
declared ranges resolve a patched version. Keep frozen installs, cache-free lint,
frontend checks and embedded E2E validation; no advisory is excluded from scans.

#### Documentation tooling resolutions

The documentation workspace scopes advisory fixes to exact installed parents:
`docusaurus-plugin-llms@0.5.1` uses minimatch 11.0.1 and yaml 2.8.3;
`copy-webpack-plugin@11.0.0` and `css-minimizer-webpack-plugin@5.0.1` use
serialize-javascript 7.1.3; `@docusaurus/core@3.10.2` uses tinypool 2.1.2; and
`sockjs@0.3.24` uses uuid 11.1.1. The unused deepmerge dependency edge is removed
only from `@svgr/plugin-svgo@8.1.0`, whose shipped entrypoint does not load it.

Several resolutions cross the parents' declared major ranges. Compatibility is
limited to their retained consumers: the plugin's glob matching, webpack cache
keys and CSS worker serialization, Docusaurus pooled SSG, SockJS's buffer-free
`uuid.v4()` call, and SVGR optimization. Node 24 remains the supported baseline;
these overrides do not grant compatibility with unused or removed dependency APIs.
Reassess the resolutions when updating their exact parents, and remove them once
upstream declarations resolve patched versions or drop unused edges. Keep frozen
installs, cache-free documentation checks, affected consumer validation and
unignored scans; no advisory is excluded from scanning.

#### Blu-ray collector compatibility baseline

Native HDR analysis uses upstream `github.com/autobrr/go-bdinfo`
`v0.4.3-0.20261116065354-69b06c7c9f7d`, containing the merged collector API
from [PR #46](https://github.com/autobrr/go-bdinfo/pull/46) and the selected-SSIF
MVC/reporting and scan-progress fixes from
[PR #59](https://github.com/autobrr/go-bdinfo/pull/59). The go-bdinfo development-fork
replacement is no longer needed.

The HDR bridge remains at `2fff01f2f5bc`, the root HDR10+ library at
`34d94903fa8c`, and go-dovi-extract at `2f59342e05cb`. The bridge and native
consumers use the first entry in each nonempty `Angles` list, the scanner's
supported default. This does not provide configurable angle selection or separate
Dolby Vision base/enhancement-layer support. Preserve strict clock, packet, range
and completion validation when updating these dependencies.

[Issue #829](https://github.com/autobrr/upbrr/issues/829) records the pre-merge
compatibility foundation; [issue #754](https://github.com/autobrr/upbrr/issues/754)
tracks merged upstream adoption. Review the full change from the previous pin and
test the actual module graph, including the companion bridge, without local
replacement overlays. Reconcile dependent stacked work before advancing it.

#### Vulnerability workflow history

The scheduled vulnerability workflow scans `go.mod`, `webui/pnpm-lock.yaml` and
`documentation/pnpm-lock.yaml` explicitly. Documentation dependency matches include
build/SSG and local development/preview tooling; a package match does not establish
exposure in the deployed static site. Scan and lookup failures remain failures and
reach the existing failure-reporting job, without advisory suppressions.

The workflow retains Stylelint and all CSS checks. The former
WebUI-only exception for GHSA-vfj7-8cjw-p6xm was removed after the advisory was withdrawn
and a full WebUI scan without exceptions passed. The earlier
[temporary risk acceptance](https://github.com/autobrr/upbrr/issues/585) was not remediation;
[the cleanup](https://github.com/autobrr/upbrr/issues/770) does not establish that braces was patched.
All advisories remain scanned without that exception.

If a braces exception is present, the workflow checks OSV and npm for a confirmed published
stable fix and checks every resolved braces version in the WebUI lockfile. Lookup failures
fail monitoring explicitly, and a withdrawn advisory requires reassessment rather than being
treated as a fixed release. Expiry restores failure and is never extended automatically.
With no exception, the remediation monitor exits without upstream lookups or follow-up issues;
the scheduled vulnerability scan still runs. A bot-created follow-up is deduplicated across open and closed
issues, including later fixed-version or cleanup-only observations. Update every affected
copy, verify a scan without exceptions passes, and remove the exception. An already-clean
lockfile produces a cleanup-only follow-up after that unignored scan passes.

Run the monitor's offline regression tests with Python 3.12 and PyYAML 6.0.3:

```sh
python -m unittest discover -s scripts/vulnerability -v
```

## Local checks

Choose checks based on the affected behavior and its callers; see [Other checks](#other-checks) and the scoped `AGENTS.md` files. Run `git diff --check` before committing. CI runs its own checks and does not replace local validation. If you previously installed Lefthook in an existing clone, run `lefthook uninstall` using your installed version to remove its Git hooks; the repository no longer installs or runs them.

## Commit message format

Use [Conventional Commits](https://www.conventionalcommits.org/):

```
<type>(<scope>): <subject>

[optional body]
[optional footer(s)]
```

- **Allowed types:** `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`.
- **Scope** is optional (e.g. `config`, `ci`, `webui`, `cli`, or a tracker acronym like `bt`, `asc`).
- **Subject** is imperative, lower-case, no trailing period, **115 characters max** (derived from history + 30% headroom).
- **Breaking change:** append `!` after type/scope (`feat!: drop Go 1.19`) or add a `BREAKING CHANGE:` footer.

Examples:

```
feat(config): add YAML import
fix(bt): correct duplicate search payload
chore(ci): switch to pnpm action v6
```

To validate a message file locally, run `go run ./cmd/commitmsgcheck <message-file>`; to validate a commit range, use `go run ./cmd/commitmsgcheck --from <base> --to <head>`.

## Development environment

Clone the project and change directory:

```sh
git clone https://github.com/<your-user>/upbrr && cd upbrr
```

### Frontend

```sh
pnpm --dir webui install --frozen-lockfile
make dev-frontend      # Vite dev server
pnpm --dir webui run lint
pnpm --dir webui run lint:dead
pnpm --dir webui run typecheck
pnpm --dir webui run test:unit
pnpm --dir webui run format:check

# CSS changes:
pnpm --dir webui run lint:style

# Bundle/runtime changes:
pnpm --dir webui run build
```

For embedded web visual checks, test the embedded build rather than the Vite-only server. Rebuild the frontend, sync it into embedded assets, rebuild the CLI, then run the auth-disabled embedded server on the main port:

```sh
make build
./dist/upbrr serve --dev-no-auth
```

On Windows, run `./dist/upbrr.exe serve --dev-no-auth` instead.

The manually launched embedded server defaults to `http://localhost:7480`. Use that server for embedded parity checks. Managed Playwright runs start their own embedded servers on dynamically allocated loopback ports.

Stop the embedded server after inspection so later runs do not reuse an old process.

For theme, page layout, and rendered-description changes, check the embedded UI at desktop and mobile widths in the supported light and dark modes. `make e2e` covers representative theme, MediaInfo, and description states; the separate visual suites sweep more routes and palette combinations. The [Web UI development guide](./webui/README.md) describes the styling and rendering owners, and [Playwright guidance](./webui/e2e/AGENTS.md) lists the visual commands.

Input correction suggestions are generated from the backend's metadata dictionaries. After changing supported service, region, resolution, or distributor values, run `make correction-choices` and include the updated `webui/src/pages/input/correctionChoices.json`. `make correction-choices-check` (also part of `make lint`) checks for drift. Category, Type, Source, and Resolution controls accept only the generated choices; Service, Region, and Distributor retain custom entry.

### Backend

```sh
# Run the CLI:
go run ./cmd/upbrr

# Run the embedded web server:
go run ./cmd/upbrr serve

# Run the embedded web server without web auth for local frontend development:
go run ./cmd/upbrr serve --dev-no-auth

```

By default the database is `~/.upbrr/db.sqlite`. With `XDG_CONFIG_HOME` set, the canonical path is `upbrr/db.sqlite` beneath that directory. An existing `.upbrr/db.sqlite` under the same directory is the fallback when the canonical database is absent.

### Build

Full build (CLI with embedded WebUI):

```sh
make build
```

`make build` runs the platform build script, installs frontend deps, builds the React frontend, syncs it into `internal/webserver/assets`, then builds `dist/upbrr[.exe]`.

Individual pieces:

```sh
make backend          # CLI only
make frontend         # Typecheck + frontend bundle
make frontend-bundle  # Vite bundle only
```

## Tests and checks

### End-to-end checks

One job selects the Ubuntu Playwright shards from the PR diff and any verified earlier E2E results. Go unit tests, Vitest specs and their known test-only helpers can skip Playwright while their owning unit checks run. Edits to existing, known E2E specs select shard 1 for the four projects it owns, all three web-full-upload shards for that project's spec, or both groups when both are affected. Runtime, build, shared harness and unclassified E2E inputs use all four shards, as do spec additions, deletions and renames. Manual runs, unreadable PR diffs and selector failures run the full suite. See [the E2E selector](scripts/ci/e2e-scope.mjs) for path selection. A trusted main job seeds the shared compilation, FFmpeg and Chromium caches used by the PR shards.

Before local E2E validation, fetch the PR target branch and inspect the branch diff from its merge base, staged changes, unstaged changes, and untracked files. For a target of `origin/main` (use `upstream/main` for a fork when appropriate):

```sh
git fetch origin main
git diff --name-only --no-renames "$(git merge-base HEAD origin/main)" HEAD
git diff --cached --name-only --no-renames
git diff --name-only --no-renames
git ls-files --others --exclude-standard
```

Skip local E2E for documentation-only or unrelated changes. Run the affected project or `--grep` for a narrow browser/test change; shared runtime, workflow/API, build, and dependency changes need all five projects. A unit-test-only edit needs its unit checks and E2E only when its behavior also warrants an integration check. Selector-only changes need `node --test scripts/ci/e2e-scope.test.mjs` and workflow validation. These are selection guidelines: an explicit `make e2e`, full validation request, or benchmark command still runs the complete requested suite, even with no diff.

`make e2e` builds the embedded application and runs all five projects against isolated local fake services. Install FFmpeg on `PATH` for media scenarios. No real service credentials are needed. Normal local runs default to eight fully parallel workers. CI splits the web-full-upload project across three Ubuntu jobs and runs the other projects together on a fourth. Each job has two workers and its own embedded build. Developers on smaller or busy systems may need fewer workers: after `make e2e-build`, use `pnpm --dir webui exec playwright test --workers=2` or `--workers=1`. Rebuild when runtime, embedded assets, or build inputs change; test-only runs may reuse a matching build. The [E2E workflow](.github/workflows/e2e.yml) uploads JSON test timings from each completed shard, plus uniquely named reports and test results on failure. The separate visual suites retain their own configuration.

Linux CI runs the Go, Vitest, and Playwright suites with loopback-only networking after dependency setup. The guard counts blocked outbound packets and fails the run even if the test ignores a connection error. To use the same guard on Linux, install `nftables`, warm the dependencies, and prefix the test command with `bash scripts/ci/test-loopback.sh`. The guard uses noninteractive sudo to set up private Linux network and mount namespaces, then runs the tests as the calling user. Native Windows and macOS tests use the same service fakes. The opt-in live runner and CLI parity check remain separate.

### Other checks

For opt-in checks against configured services and local media, see the [live testing runner](scripts/live-testing/README.md). It uses an isolated profile and production build, blocks tracker submission and client writes, and defaults to no image uploads. Private media, credentials, screenshots, and run evidence stay outside the repository. These checks are separate from ordinary tests and CI.

Run checks for the areas you touched:

```sh
# Backend/Go packages:
go test -timeout 20m <package>

# CLI changes:
go test -timeout 20m ./cmd/upbrr ./internal/core ./pkg/api
make backend

# WebUI/API contracts:
go test -timeout 20m ./internal/webserver/... ./pkg/api

# Frontend TS/TSX:
pnpm --dir webui run lint
pnpm --dir webui run lint:dead
pnpm --dir webui run typecheck
pnpm --dir webui run test:unit
pnpm --dir webui run format:check

# CSS:
pnpm --dir webui run lint:style

# Public documentation:
pnpm --dir documentation run check

# Broad Go regression, lint, and policy sweeps:
make test-go-fast
make test-go
make architecturepolicy
make lint
make logpolicy
make pathpolicy
```

Start tests with affected packages and callers. Add `-race` when concurrency or synchronization is affected; expand to `make test-go-fast` or `make test-go` when reach, risk, or an explicit request warrants it. Run `make lint` for Go changes, even small ones. CI runs broader platform checks for Go changes.

`make lint` runs its five independent policy checks concurrently before Go lint. Set `LINT_JOBS=1` for a serial run on a constrained machine; the default is five. Go and golangci-lint caches make subsequent runs faster.

`make test-go` bounds package concurrency (`-p=4`) and each race-enabled test
binary (`-cpu=4 -parallel=4`) so concurrently running packages do not
oversubscribe the host with `GOMAXPROCS * 4` race-instrumented workers. Override
`GO_TEST_SCHEDULER_FLAGS` when benchmarking another limit, or set it empty to
use Go defaults:

```sh
make test-go GO_TEST_SCHEDULER_FLAGS="-p=2 -cpu=2 -parallel=2"
make test-go GO_TEST_SCHEDULER_FLAGS=
```

For Go modernization, check changed-package drift with `make gofix-check-changed`; apply reviewed fixes with `make gofix-changed`. Both keep `omitzero` disabled until JSON semantics are reviewed.

Format every changed Go file, including `_test.go`, with `gofmt -w <files>`; verify with `gofmt -l <files>` (no output means success). The configured `golangci-lint fmt` excludes tests, so `make fmt-go` and `make lint` alone do not check their formatting. PR CI checks `gofmt` on changed Go files, including tests.

### Native comparison authoring checks

The reproducible DVD/Blu-ray comparison integration test authors synthetic media
with FFmpeg, dvdauthor 0.7.2 and tsMuxeR 2.7.0. These are test-only prerequisites;
they are not additional upbrr runtime dependencies. Install the authoring tools
from their upstream distributions before opting in. Set executable paths when
they are not on `PATH`:

```powershell
$env:UPBRR_TEST_DISC_AUTHORING = '1'
$env:UPBRR_TEST_DVDAUTHOR = 'C:\Tools\dvdauthor\dvdauthor.exe'
$env:UPBRR_TEST_TSMUXER = 'C:\Tools\tsMuxeR\tsMuxeR.exe'
go test -count=1 -v ./internal/core -run TestComparisonAuthoredDiscFastAcceptance -timeout 20m
```

With the opt-in enabled, missing prerequisites fail the test. It verifies both
file/disc pairs and a three-column set with a 24000/1001-to-25 playback-rate
relationship, independent original-frame checks and retained native replay.
Ordinary tests do not require private media. dvdauthor is only required for the
opt-in authored-disc integration test.

## Project conventions

- The CLI and embedded WebUI share core services/config under `internal/`; frontend output is embedded from `internal/webserver/assets`.
- `internal/preparedrelease` owns canonical prepared generations and display projections; `internal/externalidentity`, `internal/sourcelayout` and `internal/clientdiscovery` own external identity, source resources and torrent-client discovery.
- `internal/webserver` owns runtime activation and workflow HTTP adapters; `internal/releaseworkflow` owns durable coordination; `webui/src/releaseSession` owns frontend release state and operation coordination. `pkg/api` holds shared request/response contracts.
- Tracker families live under `internal/trackers/impl/{unit3d,azfamily,standalone}`. `internal/trackers/impl/registry.go` is the sole supported manifest; generic auth/dupe/data coordination lives under `internal/trackers/{auth,dupe,data}`, and encrypted cookies under `internal/cookies`.
- Before tracker changes, follow [`ADDING_TRACKERS.md`](ADDING_TRACKERS.md) for semantic file ownership, registration/config, auth, naming, questions, immutable upload preparation and validation contracts. Do not duplicate those algorithms in generic infrastructure or UI.
- Metadata producers resolve parser/provider/media/user precedence before publishing a generation. Trackers consume [finalized facts](ADDING_TRACKERS.md#finalized-metadata-source-of-truth), preserving provider overrides and presentation-independent facts. Changes need producer-to-projection coverage, conflicting/empty parser cases and a prepared-contract version bump when cached semantics change.
- Generic release policy, paths, clients and metainfo live under `internal/releasepolicy`, `internal/pathing`, `internal/torrentclient` and `internal/torrent/metainfo`. Follow the root [torrent structure and content-name rules](AGENTS.md#torrent-structure-and-content-names) when changing torrent creation, reuse, or validation. Generic BBCode, descriptions and image hosting live under `internal/{bbcode,description,imagehosting}`; tracker policy stays tracker-owned.
- Managed release files share the `internal/pathing/layout.ReleaseTempDirFor` owner under application `tmp`; feature outputs may nest inside it. Source fingerprints and verified-content identity govern reuse independently of names. Artifact layout changes require coordinated producers, persistence/hydration, consumers, History cleanup and upgrade docs; never add automatic legacy cache discovery or migration.
- `make architecturepolicy` enforces release artifact roots, tracker semantic ownership and reviewed-name boundaries; `make pathpolicy` checks filesystem portability and containment conventions. Generated frontend bundles, populated embedded assets, Playwright output and local binaries remain uncommitted local artifacts.

### Shareable fixtures and examples

Examples, docs, diagnostics, test fixtures, and failure artifacts should be safe to copy into issues, CI logs, and AI tools. Do not use real release names, real movie/show titles, or real provider IDs in shareable material.

Use synthetic placeholders instead:

- `Example Release 2026`
- `Example.Release.2026.1080p-GRP`
- `C:\path\to\release`
- `tt1234567`

Production domain data may keep real values when behavior depends on them, such as tracker banned-group lists or official tracker constants.
Prefer generic group tags such as `GRP` when the group is incidental; real group names are fine when they are relevant to behavior.

### Logging levels

Keep log levels purposeful.

- `INFO` should provide concise, relevant progress or outcome details for end users during uploads and other top-level workflows.
- `DEBUG` should include richer decision-making context useful for developer troubleshooting.
- `TRACE` should capture near-complete operational flow for high-fidelity execution reporting.

The [logging count reporter](.github/workflows/logpolicy-report.yml) posts a
`github-actions[bot]` PR comment only when the analysis
finds added Go logging statements. It refreshes the same comment when counts
change, including a return to zero. Each report shows the counts by level and
the analyzed head/base commits. It counts the added side of the complete
merge-base diff, including edited multiline calls once; removals never
subtract. Comments and string contents alone do not count. A trailing-comment
edit re-adds its code line, so an actual logging call on that line counts.
These are source-statement counts, not runtime volume. Analysis errors fail
the reporting workflow without changing the comment; the separate policy
check still reports its own result.

The separate `workflow_run` reporter builds its analyzer from the trusted
default-branch revision and type-checks PR source in a read-only job without
running PR tests or binaries. Only a separate serialized publisher has comment
write access; it consumes validated numeric results, not PR artifacts or code.
Both fork and repository PRs use the same path. Head/base and rerun checks stop
older results replacing newer reports. GitHub has no atomic head condition for
comment updates, so a concurrent push can briefly stale a report; a post-write
check marks it outdated and removes its counts. The report starts operating once
its workflow is on the default branch. Rerunning `logpolicy` recomputes it.

For a local added-statement report, check out the head and run:

```sh
go run ./cmd/logpolicy --source . --added-base <full-base-sha> --added-head <full-head-sha>
node --test scripts/ci/logpolicy-report.test.cjs
```

The analyzer uses Go's type information to recognize the project logger
contract, including narrower logging-only interfaces, rather than
matching arbitrary `Infof`/`Errorf` methods. Shared files remain available in each
matching build context; a call recognized in any context counts once. Changed Go
sources must type-check in a supported Linux, Windows or macOS build context,
with the repository’s `e2e`
tag included. A changed file excluded by every analyzed context (including
unsupported-platform and other custom-tag-only files) makes the entire report
unavailable; it is never silently dropped from a supposedly complete total.
Unavailable dependencies and type errors also fail analysis. Workflow logs
identify the failed stage and a safe error category. Analyzer failures include
the build OS/tag and error count where available; raw subprocess diagnostics
and source text are deliberately withheld.

### Sensitive information

- Redact credentials at the logging boundary. Before sharing logs or failure artifacts, inspect them and remove remaining credentials, cookies, tokens, private URLs and unrelated personal information; automatic redaction is not a guarantee.
- Test assertion output is treated as CI-visible log material. Do not print raw cookies, auth headers, API keys, passkeys, passwords, CSRF tokens, OTP secrets, tracker announce URLs, or unredacted request/response bodies in tests, application logs, CLI output, or checker failure text.
- Pay particular attention in API/HTTP/cookie type handling, ensuring redaction of headers and response bodies.
- Fix redaction gaps at the shared boundary (`internal/redaction/redaction.go`) and enforce logging policy with `internal/logpolicy/checker.go`.
- Config values should be encrypted where appropriate, and only ever displayed in a redacted state.
- When the protocol supports it, prefer credentials in request headers or bodies over URL query parameters; keep HTTPS and redaction in either case.

### Path portability

upbrr targets Windows, Linux, and macOS. Do not assume POSIX path behavior in Go code or tests unless the value is explicitly a torrent-internal path, URL path, or remote API payload path.

- Use `filepath.Join`, `filepath.Clean`, `filepath.Rel`, `filepath.Separator`, and related `filepath` APIs for local filesystem paths.
- Use `path` only for slash-delimited data formats, such as torrent-internal file names, URLs, or API payloads defined to use `/`.
- At boundaries between torrent/API paths and local filesystem paths, normalize deliberately: validate slash paths first, then convert with `filepath.FromSlash`.
- Security/path traversal checks must reject both POSIX and Windows absolute or escaping forms on every OS: leading `/`, leading `\`, drive-letter paths, UNC paths, and `..` segments.
- Use `internal/pathing.IsWithinRoot` and `internal/pathing.SamePath` for local root containment and path equality. Do not add ad-hoc `filepath.Rel` plus string-prefix guards; `pathpolicy` rejects those helper names outside `internal/pathing`.
- Tests should not assert raw `"/foo/"` substrings against local filesystem paths. Use `filepath.ToSlash(path)` for cross-platform assertions, or build expected paths with `filepath.Join`.
- Tests should not pass hardcoded OS-rooted literals such as `C:\...`, `\\server\share`, or `/tmp/...` into `filepath` calls. Use `t.TempDir` or existing path variables.
- Do not build local filesystem paths with string concatenation, `fmt.Sprintf`, or `strings.Join(..., "/")`. Use `filepath.Join`.
- Use `path.Base`, `path.Ext`, and related `path` APIs for URL/API paths. Use `filepath.Base`, `filepath.Ext`, and related `filepath` APIs for local paths. Legit stdlib `path` imports need import-local `//nolint:depguard // <slash-data reason>`.

`make pathpolicy` runs the repo-local AST checker for hardcoded OS-rooted literals in `filepath` calls, string-built local paths, wrong `path`/`filepath` package use, slash-data filesystem calls, slash assertions without `filepath.ToSlash`, and ad-hoc local path guard helpers outside `internal/pathing`. Rare intentional checker exceptions need `//pathpolicy:allow <reason>` on the same or previous line. `make lint` runs it as part of the full sweep.

## AI agent instructions

[`AGENTS.md`](./AGENTS.md) contains cross-cutting repository rules and links to area guidance. Keep commands and contracts near their owner; do not repeat an ancestor's rules in every scoped file. Read the applicable ancestor chain and any explicitly required cross-area references before editing.

- Go across the repository is covered by [`internal/AGENTS.md`](internal/AGENTS.md).
- MediaInfo artifact ownership is covered by [`internal/metadata/AGENTS.md`](internal/metadata/AGENTS.md).
- CLI: [`cmd/upbrr/AGENTS.md`](cmd/upbrr/AGENTS.md); shared contracts: [`pkg/api/AGENTS.md`](pkg/api/AGENTS.md).
- Tracker contracts: [`internal/trackers/AGENTS.md`](internal/trackers/AGENTS.md); duplicate evaluation: [`internal/trackers/dupe/AGENTS.md`](internal/trackers/dupe/AGENTS.md).
- Browser transport/runtime: [`internal/webserver/AGENTS.md`](internal/webserver/AGENTS.md).
- Frontend checks: [`webui/AGENTS.md`](webui/AGENTS.md); React, styling and workflow ownership: [`webui/src/AGENTS.md`](webui/src/AGENTS.md); browser tests: [`webui/e2e/AGENTS.md`](webui/e2e/AGENTS.md).
- Signal fidelity: [`internal/services/audioanalysis/AGENTS.md`](internal/services/audioanalysis/AGENTS.md).
- Public site: [`documentation/AGENTS.md`](documentation/AGENTS.md); opt-in live harness: [`scripts/live-testing/AGENTS.md`](scripts/live-testing/AGENTS.md).

Discovery depends on the agent. [Codex](https://developers.openai.com/codex/guides/agents-md) loads the root-to-working-directory chain at startup; cross-area references still need explicit reading. `GUIDANCE.md` is not a default Codex discovery name, and none exists here. Existing `CLAUDE.md` symlinks point to the corresponding guidance for Claude Code.

When maintaining these files, keep the root small and route to scoped instructions or existing contributor documentation. Retain non-obvious repository invariants and verified commands rather than generic advice or copies of configuration. This follows [OpenAI's progressive-disclosure guidance](https://openai.com/index/harness-engineering/); it is not a line or token quota.
