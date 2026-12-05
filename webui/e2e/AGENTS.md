# E2E Guidelines

Playwright E2E rules scoped to `webui/e2e`. Root + frontend rules apply.

## Commands

```bash
make e2e
make e2e-web
make e2e-cli
pnpm --dir webui run test:e2e:web
pnpm --dir webui run test:e2e:full
```

`make e2e` is preferred full local command. Installs frontend deps, builds frontend, syncs embedded assets, builds `dist/upbrr-e2e` (`.exe` on Windows) with `e2e` tag, runs all Playwright projects.

CI splits the full suite across four Playwright test shards, each fully parallel with two workers; the local default is eight workers. Developers on smaller or busy systems should reduce workers with `--workers=2` or `--workers=1`. The audio-analysis scenarios require FFmpeg on `PATH` (`ffmpeg -version`). See the [E2E workflow](../../.github/workflows/e2e.yml) for the pinned CI build and its verification. To compare test-level parallel execution locally, build once with `make e2e-build`, then run these commands separately:

```bash
pnpm --dir webui exec playwright test --workers=1
pnpm --dir webui exec playwright test --workers=2 --fully-parallel
```

Each test owns its app process, local fakes, ports, and temp workspace. Do not run builds or separate Playwright invocations concurrently: they share the binary and report directories. Compare full browser runs on the target OS when changing worker counts; API/CLI-only timings do not establish browser stability. Local Windows runs remain supported. The crash-recovery scenario intentionally waits for the production 60-second lease to expire.

## Selecting local checks

Follow `CONTRIBUTING.md` before automatically running E2E: inspect the diff from the fetched PR-target merge base, plus staged, unstaged, and untracked changes. Skip unrelated/docs-only work. Narrow UI/spec edits use relevant projects or `--grep`; shared runtime, API/workflow, dependency, asset, and build changes use all five projects. Rebuild embedded assets/binary when those inputs change. Explicit full-suite requests and benchmark commands remain full even when the diff is empty. Separate visual-only changes use their visual config.

Missing Playwright browsers:

```bash
pnpm --dir webui exec playwright install chromium
```

Use Node 24 to reproduce the CI runtime; the package supports Node `>=24`, including Node 26. After updating Playwright and its lockfile, install the matching browser binaries with the command above before validating. Do not reuse an older browser revision for a new Playwright version.

Open HTML report from repo root:

```bash
pnpm --dir webui exec playwright show-report
```

## Projects

- `web-smoke`: embedded server coverage for navigation, settings, invalid input, and authenticated appearance, including palette contrast and mobile overflow.
- `web-base-path-smoke`: embedded server under configured base path; asset, navigation, API, event-stream routing coverage.
- `web-full-upload`: metadata, screenshot/image upload, tracker dry-run/upload, history, source MediaInfo, and mixed BBCode/HTML description preview and recovery through embedded Web UI.
- `cli-full-upload`: full CLI upload path against local fakes + temp config/DB.
- `api-full-upload`: authenticated composite API uploads, authority/idempotency, continuation/restart, cancellation, client-effect recovery.

## Visual checks

The route/theme/description capture and mobile touch specs use separate Playwright configs; `make e2e` does not include them. Build the embedded E2E binary first, then run the relevant suite from the repo root:

```powershell
make e2e-build
pnpm --dir webui exec playwright test --config visual-quality.config.ts
pnpm --dir webui exec playwright test --config visual-quality-touch.config.ts
```

Use `--grep` to run a focused visual scenario while iterating. The capture suite writes local evidence under ignored `docs/plans/visual-quality-evidence/`; inspect relevant screenshots and audit records, and never commit them.

## Harness Rules

- Web UI E2E uses embedded app as source of truth, not Vite.
- Use isolated temp workspace per test: config YAML, SQLite DB, media/torrent/screenshot fixtures.
- Use only local fake tracker/image-host/torrent/metadata services.
- The embedded E2E server serves synthetic tracker icons from both icon endpoints when fake services are enabled.
- Fake-service scenarios cover auth-blocked preflight lanes, questionnaire schemas/answers, reviewed upload/search names, WebUI stage controls, CLI/composite post-dupe tracker approval, tracker-lane isolation when one lane is blocked.
- Exercise explicit login and manual 2FA through dedicated Tracker Auth. Upload preflight may perform shared automatic credential login, configured TOTP and session persistence/deletion; use local fake services for those paths. Upload workflows must not issue or accept auth/2FA continuation feedback.
- Auth/questionnaire failure blocks only affected tracker; other runnable lanes continue. Across continuation/restart, assert downstream work uses exact approved or stage-controlled tracker subset. Never implement tracker semantics in fake frontend.
- No real tracker, image host, torrent client, TMDB, or credentials in E2E.
- Service seams test-only or config/test fixture driven; production defaults unchanged.
- The harness starts and cleans up the native E2E binary with an isolated config and a dynamically allocated `127.0.0.1` port. It adds `--dev-no-auth` only for scenarios that bypass web authentication. Use the origin returned by the harness.

## Generated Artifacts

Ignored outputs:

- `webui/playwright-report/`
- `webui/test-results/`

Never commit Playwright traces, videos, screenshots, reports, temp DBs, or `dist/upbrr-e2e` binaries.

## CI

[`.github/workflows/e2e.yml`](../../.github/workflows/e2e.yml) owns runner versions, shards, timeouts and artifacts. Preserve these contracts when changing it:

- A preflight job tests the selector and reads the complete merge-base diff before scheduling shards. Edits to existing, known specs select shard 1 or all three web-full-upload shards, or both groups when both are affected. Keep spec ownership aligned with the Playwright config and workflow. Shared, unclassified, added, deleted or renamed E2E inputs select all four shards. Unrelated changes skip the matrix. Unreadable diffs or selector failures run the full suite. Cancellation stays canceled. Manual dispatch runs all projects.
- Each shard builds embedded assets and the E2E CLI, installs matching Chromium and verifies FFmpeg. Three shards split web-full-upload and one runs the remaining projects with `fullyParallel`. All shards finish even if another fails.
- Repository permissions are read-only; local fakes require no repository secrets, including fork PRs. Preserve per-shard timing/failure evidence and cancellation of obsolete runs for the same PR.
