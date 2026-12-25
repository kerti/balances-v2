# Local dev, lint, and tests

Operational recipes for running balances-v2 locally and checking work before pushing. The domain and
conventions live in `CONTEXT.md` and `docs/agents/conventions.md`; this file is just the
how-to-run reference.

`make help` lists every target. The common loop uses the **background dev-server** targets so the
servers keep running across edits.

## First clone

```bash
make setup            # git hooks (PII guard) + frontend deps + seed .env from .env.dev.example
```

Bundles `hooks-install` and `frontend-install` so neither is missable on a fresh clone; idempotent,
safe to re-run.

## Running locally

```bash
make up               # start the dev stack (Mailpit) in the background; the database is a file
make restart          # (re)start both background dev servers — backend + frontend
make servers-status   # show which dev servers are running
make logs             # follow compose logs   (server logs: /tmp/balances-{backend,frontend}.log)
```

Foreground equivalents when you want a single attached process: `make backend-run`,
`make frontend-dev`. Migrations auto-run on backend `serve` startup; run them manually with
`make backend-migrate-up` / `-down` / `-status`.

**The dev database is one SQLite file**, `balances.db` at the repo root (gitignored), created on first
`serve` or `migrate`. `BALANCES_DATABASE_PATH` in `.env` moves it (an absolute path, in a directory that
exists and is writable: boot refuses otherwise). To reset it, stop the backend and delete `balances.db`
and its `-wal` / `-shm` siblings; the next start recreates it empty. To look inside, `sqlite3 balances.db`
works while the server runs (WAL). The e2e (`.e2e/balances_e2e.db`), preview (`.preview/`) and
upgrade-contract (`.upgrade/`) databases are their own files in gitignored directories, never this one.
Every setting is a `BALANCES_` name; a pre-rename one in `.env` stops boot with the new name and the upgrade
section of SELF-HOSTING.md, so move an old `.env` over by renaming, not by copying it back.

**Restart the backend after Go edits — `make backend-restart`.** The dev server runs a *built binary*
and does **not** auto-reload (no air/CompileDaemon wired). File edits don't take effect until the
binary is rebuilt, and the auto-migrate-on-`serve` masks this — migrations apply but stale Go code
keeps running. If a backend test passes locally but the dev server shows old behavior, restart first;
don't go hunting for a code bug. `make restart` bounces both servers.

### The release build, locally: `make preview`

`make preview` builds what a release ships (SPA with `BALANCES_VITE_APP_VERSION`, Go binary with the
`-ldflags` version, the SPA served from `WEB_DIR`) and runs it in the background on
**`http://localhost:16714`** (grid role 4). Use it before a tag: Vite runs no service worker and
sends none of the binary's headers, so dev can't show those.

- **Its own database**, the SQLite file `.preview/balances_preview.db`, created on first run and **kept between runs**.
  `make preview-reset` stops the preview and wipes it. Never the dev or e2e database.
- **Local sign-in only** (Google off), so it works from a phone too. Found the first household by
  registering.
- `make preview` rebuilds and restarts; `make preview-stop` stops it; `make servers-status` lists it.
  Log: `/tmp/balances-preview.log`. It refuses to start if something else holds `16714`.
- `BALANCES_APP_URL` is `http://localhost:16714`. To reach it from a phone through a tunnel, run
  `make preview PREVIEW_URL=https://<tunnel-host>` so the origin checks match.

## Exposing the dev server (tunnel / reverse proxy)

Dev is split-origin — Vite serves the SPA and proxies `/api` + `/healthz` to the backend on `BALANCES_PORT` —
but Vite is the *only* origin a browser touches, and the backend ships no CORS middleware. So point
the tunnel at **Vite (16710)**, never the backend (16711): that also mirrors the single-domain shape the
Docker image serves (ADR-0037).

Three settings in `.env` need the external hostname:

```bash
BALANCES_VITE_DEV_ALLOWED_HOSTS=dev.example.com   # else Vite answers "Blocked request. This host is not allowed."
BALANCES_APP_URL=https://dev.example.com   # derives BALANCES_FRONTEND_URL, _BACKEND_URL, _OAUTH_REDIRECT_URL
BALANCES_COOKIE_SECURE=true
```

**Comment out `BALANCES_OAUTH_REDIRECT_URL` / `BALANCES_FRONTEND_URL` / `BALANCES_BACKEND_URL` first.** `applyURLDefaults` only
fills fields left *unset*, and `.env.dev.example` ships all three pinned to localhost — leave them and
`BALANCES_APP_URL` is silently ignored. `make restart` is enough to pick everything up; the Makefile's bare
`export` is what carries `BALANCES_VITE_DEV_ALLOWED_HOSTS` from `.env` into the vite child process.

`BALANCES_COOKIE_SECURE=true` stops the session cookie riding plain `http://localhost:16710`, so while exposed,
use the external URL only. Reverting is the same edit backwards.

Add `<BALANCES_APP_URL>/api/auth/google/callback` to the OAuth client's authorized redirect URIs in Google
Cloud Console, keeping the localhost entry so you can switch back. Leave `BALANCES_TRUSTED_PROXIES` unset
— Vite's proxy doesn't set `X-Forwarded-For`, so the backend sees `127.0.0.1` regardless.

Put an identity layer in front of anything that outlives the session. The dev database holds real
data and sign-in is real Google OAuth, so absent one, any Google account can reach the instance and
found a household on it; `BALANCES_FOUNDING_DISABLED=true` closes that specific hole, an authenticating proxy
in front of the hostname closes the rest.

## Codegen

```bash
make backend-sqlc            # regenerate backend/internal/db from queries/ + migrations
make backend-sqlc-check      # fail if internal/db differs from a fresh generate (CI gate)
make backend-gen-ts-types    # regenerate frontend/src/api/generated.types.ts from the Go structs
```

sqlc needs no separate install: it is pinned in its own tool modfile, `backend/tools/sqlc.mod`, and
run via `go tool -modfile=tools/sqlc.mod sqlc` (#668). It is kept out of `backend/go.mod` so its
transitive deps (incl. a cgo parser) don't join the app's module graph, which also
means Dependabot does not bump it. Upgrade deliberately — the command is in the Makefile comment above
`backend-sqlc` — then regenerate and commit `internal/db` in the same PR.

Run `backend-gen-ts-types` after a migration/sqlc regen changes a wire-facing struct's fields (see
`frontend/src/api/types.ts`'s header and `backend/tools/gen-ts-types`, issue #365). `make check` /
CI (`backend-gen-ts-types-check`) fails if the generated file is stale relative to the Go source.

## Auth and smoke-testing the API

The backend command is `serve`, not `server`. There is **no dev-login backdoor** — auth is real
Google OAuth. For backend smoke tests against authenticated endpoints, mint a session token and pass
it as a cookie:

```bash
make session-token EMAIL=you@example.com
# then: curl -H "Cookie: session=<token>" http://localhost:16710/api/...
```

**Don't try to read a token out of the `sessions` table.** Session ids are hashed at rest (#361), so
`SELECT id FROM sessions` returns the hash, not a usable token — the `session-token` subcommand mints
one and prints the plaintext once. It goes through the Go CLI against the database file
(`BALANCES_DATABASE_PATH`, default the dev file), which can run beside a live `serve` (WAL and the
busy timeout serialise the two).

## Lint (clean before pushing)

```bash
cd backend && golangci-lint run    # config: .golangci.yml (repo root)
cd frontend && npm run lint        # config: frontend/eslint.config.js
cd frontend && npm run format      # config: frontend/.prettierrc.json — npm run format:check for CI's read-only check
```

CI runs all three on every push. `revive`'s `exported` / `package-comments` are deliberately disabled for
application code; `react-refresh/only-export-components` is off for `components/ui/**` (shadcn);
`react-hooks/set-state-in-effect` is enforced everywhere else.

`make check` is the pre-push gate, printing one pass/fail line per step (full output in
`/tmp/balances-check/<checkout-dir>/*.log`, one dir per checkout so parallel worktrees don't clash;
read only on a ✗); e2e is excluded. Ten steps, not just the lints:
golangci-lint · eslint · prettier · tsc · go test · vitest · qa-matrix (advisory) · gen-ts-types ·
api-routes · licenses. The generated-artifact steps are the ones that bite — a stale
`docs/api-routes.md` or `generated.types.ts` blocks the push even when every lint and test passes.

## Tests (run the suite for the area you touched)

```bash
make backend-test                  # all Go tests   (or: cd backend && go test ./...  [-race])
cd frontend && npm run test:coverage   # vitest
make e2e                           # full Playwright run — create+seed db, mock OIDC, suite (ADR-0024)
```

Match the suite to the area touched; don't skip just because lint + build pass. The Codecov config
(`codecov.yml`) keeps coverage status informational-only — failing CI from coverage drops is a
deliberate non-goal until alpha.

## Pre-commit hook (PII guard)

Run **once per clone** (bundled into `make setup` — see "First clone" above):

```bash
make hooks-install
```

This sets `core.hooksPath=.githooks` and seeds a local, gitignored `.pii-patterns` denylist (from
`.pii-patterns.example` + your git identity). The `.githooks/pre-commit` guard then scans each
commit's staged **additions** against those rules (case-insensitive ERE, one per line) and blocks the
commit if any match, printing only the offending **filenames** — never the matched content, so a
blocked commit doesn't echo PII back into the terminal.

Add your real dev-data terms (account names, employer, figures you reuse) to `.pii-patterns`; it's
never committed, because the terms are themselves the PII. **Do not bypass with `--no-verify`** — the
guard is the backstop for the public repo. It complements, not replaces, scrubbing to neutral
fixtures + toy numbers before staging.

