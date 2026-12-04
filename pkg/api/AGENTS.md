# API Contract Guidelines

Shared API contract rules under `pkg/api`. Root + `internal/AGENTS.md` rules still apply.

## Entry Points

- CLI: `cmd/upbrr`
- Core: `internal/core`
- Browser `/api/app/*` and public `/api/v1` adapters: `internal/webserver`
- Browser clients/types: `webui/src`

Preserve CLI/WebUI behavior unless intentionally changing entrypoint. Provider override contracts retain the root manual-provider authority rule: independently supplied IDs do not require cross-provider agreement. Keep selection, explicit clear and Auto/reset distinct; reconciliation belongs to the shared metadata owner in `internal/AGENTS.md`.

## Contract Changes

Changes require entrypoint parity review:

- `Request`
- `UploadOptions`
- `PreparedRelease`, `PrepareResult`, grouped canonical facts
- operation inputs + exact `ReleaseRef` generations
- dry-run/upload review payloads
- questionnaire answers
- description groups
- tracker overrides + retry/skip flags
- tracker decision modes, approval actions, snapshots, refs, exact candidate/approved tracker sets
- `UploadSummary` / `UploadedTorrent` registration artifacts + direct tracker-page links
- upload status/history rows
- `PreparationProgressUpdate` + `ImageUploadProgressUpdate`
- `OperationFailure` codes + recovery metadata

Check affected CLI builders, `/api/app/*` routes, browser request shapes and TypeScript types, and public `/api/v1` mappings. Preserve API token scopes and workflow ownership when a shared contract crosses public routes.

## Canonical / Presentation Boundaries

- Canonical request/preparation contracts single-source; operation inputs reference one exact `ReleaseRef` generation.
- Keep prepared facts typed/reusable; no presentation correlation or workflow state in canonical inputs/facts.
- Backend-owned shared contracts: tracker auth capabilities/status/preflight failures, questionnaire schemas/answers, reviewed upload/search-name projections. Upload preflight uses shared automatic session validation/recovery, which may authenticate and mutate stored auth state. Explicit login and manual 2FA remain on dedicated Tracker Auth; upload workflows do not accept auth/2FA continuation feedback. Retained v1 auth action/feedback shapes support decoding compatibility only. Transport DTOs must not derive tracker-specific auth, taxonomy, description, media, questionnaire, or naming semantics.
- Post-dupe tracker approval binds one explicit ordered subset to exact candidate, duplicate-evidence, and input-fingerprint authority. Downstream contracts carry exact snapshot ref unchanged; WebUI workflows use persisted stage controls. Never infer/widen either tracker set in transport code.
- `UploadedTorrent.TorrentURL` = direct tracker-page link. `TorrentPath` + `DownloadURL` = private registered-artifact authority for retention/client injection; never expose secret-bearing download URLs in public projections/diagnostics.
- Auth requirement resolution stays internal + secret-free. Never add cookie values, API keys, passkeys, OTP secrets, auth keys, or HTTP clients to shared status/projection contracts.
- WebUI transport injects progress correlation IDs/timestamps. Progress payloads must be frontend-safe; image-host updates are absolute snapshots for one host attempt.
- Recovery decisions use structured `OperationFailure` codes/metadata, never error-message substring matching.

## Checks

- CLI/core: test affected packages among `./cmd/upbrr ./internal/core ./pkg/api`.
- Browser and public API adapters: test affected packages among `./internal/webserver/... ./pkg/api`.
- Workflow transport contract changes: run `make workflow-contracts` to regenerate the public OpenAPI document and browser TypeScript types, then run `make workflow-contracts-check`.
- Browser clients/types: `pnpm --dir webui run typecheck` + `pnpm --dir webui run test:unit`.
- Embedded runtime/UI: build frontend, sync embedded assets, rebuild CLI, inspect embedded web on `http://localhost:7480`.
- Cross-entrypoint behavior: test the affected CLI, core, API and browser callers plus relevant frontend checks; expand to `make test-go` when the change warrants a full sweep.
