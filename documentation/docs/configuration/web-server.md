---
title: Web server and reverse proxy
description: Configure the embedded Web UI listener, environment variables, browse policy, and reverse proxy base path.
---

# Web server and reverse proxy

Start the embedded Web UI with:

```powershell
.\upbrr.exe serve
```

Defaults:

| Setting            | Default       |
| ------------------ | ------------- |
| Host               | `localhost`   |
| Port               | `7480`        |
| Open browser       | enabled       |
| External base path | `/`           |
| Session lifetime   | 1,440 minutes |

## Precedence

Serve settings resolve in this order:

1. CLI flags;
2. `UPBRR_WEB_*` environment variables;
3. `web-config.json` beside the active database;
4. defaults.

Supported environment variables:

| Variable                    | Purpose                                             |
| --------------------------- | --------------------------------------------------- |
| `UPBRR_WEB_HOST`            | Listen host                                         |
| `UPBRR_WEB_PORT`            | Listen port                                         |
| `UPBRR_WEB_BASE_URL`        | External URL or path prefix                         |
| `UPBRR_WEB_OPEN_BROWSER`    | Whether to open a browser at startup                |
| `UPBRR_WEB_TRUSTED_PROXIES` | Comma-separated trusted proxy addresses or networks |
| `UPBRR_WEB_PROXY_AUTH_SECRET` | Turns on reverse-proxy sign-in. At least 32 characters; the proxy must send it as `X-Proxy-Auth-Secret` |
| `UPBRR_WEB_PROXY_AUTH_USERS` | Comma-separated usernames the proxy may sign in, matched exactly, capitals included (required with the secret) |
| `UPBRR_WEB_PROXY_AUTH_USER_HEADER` | Header carrying the signed-in user; default `X-Authentik-Username` |
| `UPBRR_WEB_PROXY_AUTH_LOGOUT_URL` | Where Logout sends the browser so the proxy session ends too |

Use `--persist-web-config` to save the full effective `serve` configuration, including listen settings and the base URL. With `--persist-listen` alone, only explicitly supplied `--addr`, `--host`, or `--port` settings are updated, and the saved `base_url` is cleared. This clears any saved path prefix even when `--base-url` is supplied for the current run. To save a base URL with the listen settings, use `--persist-web-config` with `--base-url`.

Persistence happens after the listener binds successfully. `--persist-listen` requires an explicit listen flag; `--persist-web-config` requires a supplied listen/base setting or one of the supported environment variables. Supplying either persistence flag as `false` still applies these checks and saves settings. Omit both persistence flags to avoid saving settings.

The persisted `web-config.json` keys are `host`, `port`, `open_browser`, `trusted_proxies` (an array), `base_url`, and `session_ttl` (minutes). Only `session_ttl` has no CLI/environment override; a missing or nonpositive value uses 1,440 minutes. Stop the server before editing this file manually, then restart to load it. Listener state is separate from application configuration import/export.

```powershell
.\upbrr.exe serve --host 127.0.0.1 --port 7480 --persist-listen
```

`--base-url` accepts an absolute `http://` or `https://` URL without user information, or a path prefix. `/` selects the root deployment; an explicitly empty CLI or environment value is rejected. An omitted setting can use the stored/default root deployment. Query strings and fragments are discarded; do not use them to configure routing. Protocol-relative URLs and path traversal are rejected.

## First-run authentication and browse policy

The first browser connection creates an administrator account and establishes the initial browse policy. After that setup, browse-policy and password changes are intentionally unavailable through the Web UI.

Browse roots restrict browser-driven folder selection and file import. They do not restrict a direct CLI input path. Store them in `web-auth.json`, separate from imported application configuration.

To replace the initial policy later, stop the server and set one or more existing directories with the local binary:

```powershell
.\upbrr.exe auth browse-roots "D:\Media" "E:\Downloads"
```

Restart `upbrr serve` after the command completes. Use `auth password` with the server stopped when the administrator password must change. See the [`auth` CLI reference](../cli/index.md#auth) for unrestricted browsing, custom config paths, and session behavior.

`--dev-no-auth` disables browser authentication only on loopback hosts and is intended for local development. Do not use it for a network-accessible deployment.

## Subdomain proxy

A dedicated subdomain keeps upbrr at the web root, so no base-path setting is needed:

```nginx
server {
  server_name upbrr.example.test;

  location / {
    proxy_pass http://localhost:7480/;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
  }
}
```

Start normally:

```powershell
.\upbrr.exe serve
```

## Path-prefix proxy

When the browser sees `https://example.test/upbrr/`, tell upbrr the same external base path:

```powershell
.\upbrr.exe serve --base-url https://example.test/upbrr/
```

For containers:

```yaml
environment:
  - UPBRR_WEB_BASE_URL=/upbrr/
  - UPBRR_HEALTHCHECK_URL=http://127.0.0.1:7480/upbrr/api/auth/status
```

Retain the prefix when proxying:

```nginx
server {
  server_name example.test;

  location = /upbrr {
    return 301 /upbrr/;
  }

  location /upbrr/ {
    proxy_pass http://localhost:7480/upbrr/;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_buffering off;
  }
}
```

The supported layout keeps `/upbrr/` on both sides. Rewriting only some HTML, API, event-stream, cookie, or asset paths causes partial failures.

## HTTPS termination

When a trusted reverse proxy terminates HTTPS and forwards HTTP to upbrr, add its address or network to `trusted_proxies` in `web-config.json` or `UPBRR_WEB_TRUSTED_PROXIES`. upbrr trusts forwarded scheme information only from configured proxies when deciding whether cookies require the secure flag.

Do not trust broad networks unless every host in them is under your control.

## Reverse-proxy sign-in

When an authenticating reverse proxy (Authentik, Authelia, oauth2-proxy and similar) already signs you in, upbrr can accept that sign-in instead of showing its own form. It is off unless both `UPBRR_WEB_PROXY_AUTH_SECRET` and `UPBRR_WEB_PROXY_AUTH_USERS` are set.

A request is believed only when it carries the shared secret in `X-Proxy-Auth-Secret` and a username on the allow list. The proxy must set **both** headers itself on every request it forwards: the secret, and the username header from the identity it has verified, each replacing any value a client sent. A proxy that adds the secret but passes a client-supplied username header through lets any visitor it admits name an allowed user. upbrr must also be reachable only through that proxy. The browser session that is created belongs to upbrr's own account; the proxy username only decides who may enter, and every allowed user has that account's full authority.

Usernames on the allow list are matched exactly, capitals included: write each one as the proxy reports it. The allow list is checked when a session is created. Removing a user at the proxy or from the list does not end a session that user already holds; it ends at Logout, at expiry, or when upbrr restarts.

A proxy sign-in is not accepted while the stored account still needs a password login to finish an authentication upgrade; sign in with the password once and the proxy sign-in resumes.

Logout ends the session it is called for. With `UPBRR_WEB_PROXY_AUTH_LOGOUT_URL` set it then returns that address and the Web UI sends the browser there, so the proxy session can end as well. Without one, upbrr keeps its login form up for five minutes for that browser instead of signing straight back in.

A session that ends while a tab is open is reported as ended in that tab; reloading the page signs in again through the proxy. Sessions created by proxy sign-in are bounded at 32: past that the oldest is ended, whichever browser holds it, so a client that discards its session cookie cannot pile them up. That browser is told its session ended and signs in again on reload. The bound is shared by everyone the proxy admits, and sign-ins in flight can exceed it for a moment. Send scripts and monitors to `/api/health` or give them an API token.

Set `UPBRR_WEB_PROXY_AUTH_LOGOUT_URL` where the proxy has a sign-out address. Logout ends upbrr's session first and then sends the browser there; the proxy session ends only when the browser has actually visited that address. If the answer to Logout is lost, upbrr's session is already gone: sign out at the proxy itself. Without an address, the login form covers the session that logged out: another tab that was still starting can hold a session of its own and stays signed in until it logs out too.

`/api/health` answers `{"ok":true}` without a login. Point monitors at it rather than at `/api/auth/status` when a proxy guards the app. Switch monitors to it after upgrading to a version that serves it, and back before rolling back to one that does not.
