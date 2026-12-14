# CLI Guidelines

Scope: `cmd/upbrr`. Root + `internal/AGENTS.md` rules apply.

## Commands

Test `./cmd/upbrr` and affected service, core, tracker or API packages. Run `make backend` when build or CLI wiring changes; run `make logpolicy` or `make pathpolicy` when logging or filesystem behavior changes. Add `-race` for concurrency-sensitive changes.

## Unattended Modes

- Shared tracker auth owns upload-preflight session validation and automatic recovery, including supported credential login, configured TOTP, refreshed-session persistence and confirmed-invalid session deletion. Dedicated Tracker Auth owns explicit login/import/delete and manual 2FA. CLI never prompts for tracker credentials or manual 2FA or submits auth/2FA continuation feedback. If automatic recovery cannot complete, retain a retryable blocked lane with structured recovery.
- Questionnaire modules: never prompt or inspect CLI flags; return central typed questionnaire actions. CLI owns presentation + interaction policy.
- `--unattended` / `--ua`: no prompts. Tracker-scoped manual prerequisites: skip tracker, continue viable lanes. Auth failures that automatic session recovery cannot resolve stay blocked in every interaction mode. Workflow-global missing data/unsafe ambiguity: clear error.
- `--unattended_confirm` / `--uac`: unattended defaults; required confirmation/manual prompts allowed.
- Post-dupe tracker approval: workflow-global. Show candidate duplicate evidence + reviewed upload names; record the exact non-empty tracker subset through existing workflow feedback. Completed clear checks and explicit `--skip-dupe-check` remote-search waivers with ready preflight default Yes (`[Y/n]`); strict unattended applies that default without reading input. Stored remote results and decisions cannot veto an explicit waiver; changing remote-search mode requires a matching new assessment. Preserve in-client duplicate blocks. Duplicate overrides and other incomplete/failed checks never gain automatic Yes. `--uac` may prompt. Never ask obsolete final upload approval.
- `--skip-dupe-asking` / `-sda`: block duplicate evidence without prompting; continue clear trackers. Preserve separate explicit duplicate overrides, staff-token requirements and authoritative in-client blocks.
- Code/tests: `api.InteractionModeUnattended` for no-prompt behavior; `api.InteractionModeUnattendedConfirm` only when prompts expected.
- No-prompt error text: say `unattended`; mention `unattended_confirm`/`--uac` only for prompt opt-in.
- Preserve unattended safety: no hidden prompts/confirms or ambiguous fallthrough.
- One tracker blocked by auth/required questionnaire input must not stop other runnable tracker lanes.

## CLI Output / Logging

- Follow root log-level guidance for CLI logs + stdout/stderr. Keep meaningful measured source progress at INFO and unknown-total source-inspection bookkeeping at DEBUG; failed inspection remains WARN. Log bounded command/phase/state changes at DEBUG and detailed lifecycle/scope/counters at TRACE.
- User-facing stdout/stderr may enter issues. Never print credentials, usernames, passwords, tokens, API keys, auth keys, passkeys, cookie values, 2FA codes, challenge IDs, refreshed API tokens, or secret payloads.
- CLI debug payload stdout is shareable diagnostics: redact endpoints + payload values via existing safe dry-run helpers before printing.
- Shared preflight owns auth-readiness logging. Use stable secret-free fields: `tracker`, `state`, `decision=blocked`. CLI renders retained workflow outcomes only.
- Stable searchable decisions: `ready`, `keep`, `skip`, `blocked`.
- Non-fatal filtering details—e.g., auth validation omitted because projection rules excluded tracker—log at debug level.
- Auth-not-ready blocked lanes: warning level; omit status messages, remote errors, secret-bearing detail.
- Redact every free-form status/error field before logging. Represent empty fields with stable readable value such as `none`.
- Run `make logpolicy` after CLI debug payload or auth-sensitive output/logging changes.

## Parity

- `--keep-folder` retains the supplied folder around one selected movie or episode video and excludes sidecars. Pass the shared layout choice through preparation, torrent reuse and creation, and client injection. See the root [torrent structure and content-name rules](../../AGENTS.md#torrent-structure-and-content-names).

- CLI request/options behavior shares WebUI workflow contracts. Provider flags preserve the root manual-provider authority rule; do not reject independent selections because provider cross-links disagree. Use the shared metadata reconciliation boundary.
- Request-shape changes usually require checking `pkg/api`, `internal/core`, `internal/webserver`, and `webui/src`.
