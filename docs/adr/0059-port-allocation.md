# Port allocation: 16701 is the one front door, a 519x block for dev

> **Superseded** by [Uruni ADR-052](https://github.com/kerti/uruni/blob/main/docs/ADR/052-one-port-grid-across-sibling-projects.md)
> (one port grid across sibling projects; Balances owns `1671x`, front door `16710`), adopted in #1033.
> The rules below (never a service default, never 5000/7000, stay in 1024–32767) carry into ADR-052.
> Kept as history.

Balances listened on the ports every project reaches for first: `8080` for the backend, Vite's
`5173`, Postgres's `5432`. On a machine running more than one project they collide, and the
failure is a confusing one (a dev server that "starts" but answers with someone else's app, or a
bind error that blames Balances). Working around it took an alternate set of ports by hand.

## Decision

| Port | What | Where |
|---|---|---|
| `16701` | **The app's one origin.** Release: the Go binary (API + SPA). Development: the Vite dev server (`strictPort`), live code, proxying `/api` + `/healthz` to the dev backend | everywhere: dev, Docker image, compose, Fly, tunnels |
| `5192` | Go backend in development (`PORT`, defaulted by the Makefile) | development only |
| `5194` | Postgres, host side of `docker-compose.dev.yml` | development only |

Three rules choose the numbers, and they matter more than the numbers themselves:

1. **Never a service's default.** `8080`, `5173`, `5432`, `3000`, `8000` collide because everyone
   uses them.
2. **Never `5000` or `7000`.** macOS binds both for AirPlay Receiver.
3. **Between 1024 and 32767.** Above that is the ephemeral range (49152+ on macOS, 32768+ on Linux),
   where an outbound connection can briefly hold the port and a bind fails at random.

`16701` is **one front door for every environment**. In a release the Go binary serves the API and
the SPA together ([[adr-0030]]), so the image's `EXPOSE`, the compose mapping, the `Caddyfile` and
Fly's `internal_port` all name it. In development **Vite holds it**, so the browser, a dev tunnel
and every default URL (`FRONTEND_URL`, `BACKEND_URL`, the OAuth callback) see one origin, the same
shape a release serves, with live code and hot reload. A tunnel or proxy in front of any environment
points at `16701` and nothing else. The Go server's own `PORT` default stays `16701` (what a release
listens on); the Makefile sets `PORT ?= 5192` for development, and Vite's proxy follows `PORT`.
Running the dev backend outside `make` without `PORT` set collides with Vite on `16701`, so
`.env.dev.example` sets it explicitly.

The same convention gives each sibling project one `167xx` front door, which is what lets the dev
tunnels be one rule: Balances `16701`, Uruni `16702`, Afloat `16703`.

The rules and the `167xx` / `51xx` shape follow the sibling project Afloat, which holds `16703` and
`5181`–`5187`. Only the `167xx` front doors are shared across projects; the dev-only ports are
Balances' own. Neither app depends on the other, and every port here is overridable (`PORT`, `APP_PORT`, `POSTGRES_PORT`), so a collision with
something else on the machine is a setting, not a patch.

## Not changed

- **Postgres inside containers and on CI runners stays `5432`.** Those are not shared hosts.
- **Dedicated test ports stay**: the e2e backend `8099` and Vite `5273` (Playwright), the upgrade
  contract's `8098`.
- **Mailpit stays on `1025` / `8025`**: also defaults, left for a later change if they collide.

## Consequences

- **Self-host upgrade:** the container now listens on `16701`. An old `docker-compose.yml` maps to the
  container's `8080`, so operators take the new compose file (and `Caddyfile`) along with the image, or
  set `PORT=8080`. The **host** port is `APP_PORT`, so an `.env` that already sets `APP_PORT=8080`
  keeps every proxy and bookmark working. `SELF-HOSTING.md` carries the upgrade note.
- **Google OAuth in development** needs `http://localhost:16701/api/auth/google/callback` added to the
  OAuth client's redirect URIs (or `<APP_URL>/api/auth/google/callback` when a tunnel sets `APP_URL`).
  The callback now goes through Vite's proxy, so the session cookie is set on the same origin the SPA runs on.
- **Existing dev `.env` files** keep their old explicit `PORT` / `POSTGRES_PORT` / `DATABASE_URL`
  values until edited; nothing breaks, they just don't move.
- Supersedes the port numbers in [[adr-0020]] (the `envDefault`) and [[adr-0037]] (the compose
  mapping); the rest of those decisions stand.

## Amendment (2026-12-26): role 9 is spare again (ADR-0060, slice 7, #1077)

Postgres has left the dev stack, so grid role 9 (`16719`, the host Postgres port) is freed:
`docker-compose.dev.yml` no longer publishes it and `.env.dev.example` drops `POSTGRES_PORT`. This ADR
is superseded by Uruni ADR-052, whose 2026-12-16 amendment ("the database's host port, for now") is
edited in that repository to say the role is spare again; that edit is the maintainer's.
