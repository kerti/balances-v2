# Port allocation: 16701 for the app, a 519x block for dev

Balances listened on the ports every project reaches for first: `8080` for the backend, Vite's
`5173`, Postgres's `5432`. On a machine running more than one project they collide, and the
failure is a confusing one (a dev server that "starts" but answers with someone else's app, or a
bind error that blames Balances). Working around it took an alternate set of ports by hand.

## Decision

| Port | What | Where |
|---|---|---|
| `16701` | Backend: the app (API, and the SPA when `WEB_DIR` is set) | development, Docker image, compose, Fly |
| `5191` | Vite dev server (`strictPort`) | development only |
| `5194` | Postgres, host side of `docker-compose.dev.yml` | development only |

Three rules choose the numbers, and they matter more than the numbers themselves:

1. **Never a service's default.** `8080`, `5173`, `5432`, `3000`, `8000` collide because everyone
   uses them.
2. **Never `5000` or `7000`.** macOS binds both for AirPlay Receiver.
3. **Between 1024 and 32767.** Above that is the ephemeral range (49152+ on macOS, 32768+ on Linux),
   where an outbound connection can briefly hold the port and a bind fails at random.

`16701` is **one port for every environment**: the Go binary serves the API and the SPA together
([[adr-0030]]), so the dev backend, the image's `EXPOSE`, the compose mapping, the `Caddyfile` and
Fly's `internal_port` all name the same number, and a proxy or tunnel in front of any of them points at
one fact. Vite's proxy follows `PORT`, so overriding the backend port in `.env` moves both.

The rules and the `167xx` / `51xx` shape follow the sibling project Afloat, which holds `16703` and
`5181`–`5187`. **This is Balances' own allocation, not a shared registry**: neither app depends on the
other, and every port here is overridable (`PORT`, `APP_PORT`, `POSTGRES_PORT`), so a collision with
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
  OAuth client's redirect URIs.
- **Existing dev `.env` files** keep their old explicit `PORT` / `POSTGRES_PORT` / `DATABASE_URL`
  values until edited; nothing breaks, they just don't move.
- Supersedes the port numbers in [[adr-0020]] (the `envDefault`) and [[adr-0037]] (the compose
  mapping); the rest of those decisions stand.
