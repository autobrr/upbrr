# Web UI development

The Vite application is embedded into the Go binary for production. Use Node.js 24 or newer and the pnpm version in `package.json`.

```powershell
pnpm --dir webui install --frozen-lockfile
pnpm --dir webui run dev
pnpm --dir webui run build
make test-frontend
pnpm --dir webui run lint:style
make e2e-web
```

`dev` and `build` generate the small appearance bootstrap script from the shared TypeScript theme rules. The generated `webui/public/appearance-bootstrap.js` is ignored. `build` writes `webui/dist/`, which is also ignored. The embedded HTTP tests build and sync those assets into the Go host; use them for route, auth, and base path changes.

The Vitest integration harness starts embedded upbrr on isolated loopback ports with `UPBRR_WEB_OPEN_BROWSER=false`. It exercises the native CLI and real HTTP routes against local fixtures.

## Ownership

| Area                                                   | Owner                                                                                                                                                                             |
| ------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Sign-in, session expiry, dirty settings logout warning | `src/webRoot.tsx`                                                                                                                                                                 |
| Browser routes and base path                           | `src/router.tsx`, `src/routes/RouteViews.tsx`; the Go host mirrors paths in `internal/webserver/routes.go`                                                                        |
| Page frame and navigation                              | `src/layouts/AppLayout.tsx`, composed in `src/app.tsx`                                                                                                                            |
| Appearance and persistence                             | `src/themes/` with one pre-paint bootstrap                                                                                                                                        |
| Ordinary resource reads                                | Session-scoped TanStack Query client in `src/app.tsx`                                                                                                                             |
| Settings configuration and drafts                      | `src/hooks/useSettingsState.tsx`; `src/settings/` owns masking, save transforms, and field rendering; `src/routes/SettingsRoutes.tsx` owns the settings and logging route actions |
| Release workflow, polling, and recovery                | `src/releaseSession/`; pure projections in `projections.ts`; route components consume its facets                                                                                  |

The router is mounted inside the authenticated release provider so changing pages preserves release state. Settings drafts also live above the route outlet. Query holds ordinary reads; workflow snapshots and commands stay in `releaseSession`. Logging's live stream keeps its own bounded subscription.

Tracker questionnaires, required fields, defaults, and reviewed upload/search names come from backend projections. Render those contracts through the release-session facets; do not derive tracker-specific rules in React. Questionnaire answers remain tracker-local, while canonical metadata and language corrections stay in Input. See [the tracker extension contract](../ADDING_TRACKERS.md#tracker-questions).

Each browser route must also be listed in the Go host's UI fallback allowlist. Test direct links and reloads at `/` and a configured prefix such as `/upbrr/`; the host rewrites Vite's relative entry assets for nested routes. Never treat missing assets as UI routes.

Theme palettes are static free assets. Appearance is browser local, applies before React mounts, and does not add a server configuration field. Add a theme through the catalog, palette, bootstrap, and theme tests together.

## Styling and description previews

Use Tailwind utilities and shared UI components for page layout. `src/styles.css` owns the theme token mapping and shared shell styles; `src/themes/palettes.css` owns bundled palette values. Keep generated tracker markup within `src/components/rendered-description.css`, which scopes its rules to `RenderedDescription`. The Go `internal/description` package converts mixed BBCode and HTML to sanitized preview HTML; the browser displays that result rather than parsing tracker markup. Input's source MediaInfo preview uses the same renderer, while tracker descriptions retain only the technical blocks each tracker includes.

`make test-frontend` runs the Vitest component and session tests with a simulated DOM. For layout, resolved colors and contrast, focus, touch, image presentation and startup paint, inspect the embedded app at desktop and mobile widths in the affected palettes and modes. See [integration guidance](e2e/AGENTS.md) for the native test commands.
