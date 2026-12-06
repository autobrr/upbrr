# Process integration guidelines

Root and frontend rules apply. These Vitest specs run the real native application with isolated temporary databases, loopback fake services and synthetic source fixtures.

```bash
make e2e
make e2e-web
make e2e-cli
```

`make e2e` builds and syncs the embedded frontend, builds `dist/upbrr-e2e` (`.exe` on Windows) with the `e2e` tag, then runs the API, CLI and embedded HTTP specs. Use Node 24 to reproduce CI and put FFmpeg on `PATH` for media analysis. Reuse a matching build for focused test-only runs:

```bash
pnpm --dir webui run test:integration api-full-upload -t 'restart interrupts'
```

The real lease-expiry test waits for the production 60-second lease. Constrain parallelism with `--maxWorkers=1` on smaller machines. Check the full suite for shared runtime, API, asset and build changes. Follow [CONTRIBUTING.md](../../CONTRIBUTING.md) for selection and validation.

- Start and stop only test-owned processes and services. Give each case its own config, DB, media and loopback port. Use the URL returned by the harness.
- Fake remote tracker, metadata, image and torrent-client calls. Keep service seams test-only and use synthetic credentials. Never use live tracker or client configuration.
- Assert exact tracker authority, effect counts, retained evidence, and downstream isolation on the native CLI or HTTP path that owns the behavior.
- The frontend Vitest suite covers component interaction, requests and state transitions in a simulated DOM. Use the real embedded UI for paint, focus, overflow, touch, actual browser navigation, cross-tab behavior and media presentation.
- [CI](../../.github/workflows/e2e.yml) uses a read-only token and an enforced loopback-only network after dependency setup. Missing or unreadable change scope runs the complete suite. Keep generated JSON reports under ignored `webui/test-results/`.
