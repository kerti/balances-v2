# Self-hosting Balances

Balances runs as a small Docker Compose stack: the published application image, a PostgreSQL
database, and — optionally — a reverse proxy for HTTPS. There is nothing to build. You pull a
released image and bring it up.

This guide is the operator's entry point. It covers three ways to run the stack, how users sign in
(Google, local email+password, or both), how upgrades work, how to back up your database, and what to
do when something goes wrong.

> **Two ways to sign in.** By default users sign in with a Google account, which means creating a
> Google OAuth client (the one manual step) — [Google OAuth client](#google-oauth-client). If you'd
> rather avoid Google entirely, turn on **local email + password** accounts and skip the OAuth client
> altogether — [Local accounts (no Google)](#local-accounts-no-google). You can run either or both.

## Contents

- [What you need](#what-you-need)
- [Quickstart: three topologies](#quickstart-three-topologies)
  - [1. Localhost trial (http, no proxy)](#1-localhost-trial-http-no-proxy)
  - [2. Bring your own proxy](#2-bring-your-own-proxy)
  - [3. Bundled turnkey HTTPS (Caddy)](#3-bundled-turnkey-https-caddy)
- [Google OAuth client](#google-oauth-client)
- [Local accounts (no Google)](#local-accounts-no-google)
- [Email (optional)](#email-optional)
- [The upgrade contract](#the-upgrade-contract)
  - [Verifying an image](#verifying-an-image)
- [Backup and restore](#backup-and-restore)
- [Data ownership and legal responsibility](#data-ownership-and-legal-responsibility)
- [Troubleshooting](#troubleshooting)
- [Reference: configuration](#reference-configuration)

## What you need

- A machine with **Docker** and the **Docker Compose v2** plugin (`docker compose`, not the old
  `docker-compose`). A 1 GB / 1 vCPU VM is comfortable.
- The two stack files from this repository: **`docker-compose.yml`** and **`Caddyfile`**, plus
  **`.env.example`**. Download them into an empty directory:

  ```sh
  mkdir balances && cd balances
  base=https://raw.githubusercontent.com/kerti/balances-v2/main
  curl -fsSLO "$base/docker-compose.yml"
  curl -fsSLO "$base/Caddyfile"
  curl -fsSL  "$base/.env.example" -o .env
  ```

  Use a directory **outside any clone of the source repository**. The stack pins
  `COMPOSE_PROJECT_NAME=balances` in `.env`, so it owns an isolated `balances_*`
  namespace regardless of where you run it — but running it from inside the
  checkout (which also carries a `docker-compose.dev.yml` for development) is
  asking for confusion. A dedicated directory keeps the operator stack cleanly
  separate.

- A pinned release tag. The image is published to the GitHub Container Registry as
  `ghcr.io/kerti/balances:<tag>` (e.g. `v0.9.0-alpha.15`). **No `latest` tag is published** — you always pin a
  real version so upgrades are deliberate. Browse releases at
  <https://github.com/kerti/balances-v2/releases>. Compose treats `BALANCES_TAG` as **required**: leave
  it unset and `docker compose up` refuses to start with `required variable BALANCES_TAG is missing a
  value`, rather than chasing an image tag that will never exist.

Everything else (PostgreSQL, migrations) is in the compose file. The application always speaks plain
HTTP; TLS is terminated in front of it (by your proxy or the bundled Caddy), exactly as it is in the
hosted deployment.

## Quickstart: three topologies

All three start from the same `.env`. Open it and set, at minimum:

```sh
BALANCES_TAG=v0.9.0-alpha.15 # the release you want to run
POSTGRES_PASSWORD=...        # change this for anything past a localhost trial
GOOGLE_CLIENT_ID=...         # see "Google OAuth client" below
GOOGLE_CLIENT_SECRET=...
```

The only knob that differs between topologies is **how Balances is reached** — `APP_URL`,
`COOKIE_SECURE`, and whether a proxy is in front. `APP_URL` is the single source of truth: it derives
the frontend URL, the backend URL, **and** the OAuth callback. Set it correctly and there is nothing
else to keep in sync.

### 1. Localhost trial (http, no proxy)

The fastest way to kick the tyres on the machine itself. No TLS, no domain.

```ini
APP_URL=http://localhost:16710
COOKIE_SECURE=false
```

```sh
docker compose up -d
```

Compose starts PostgreSQL, waits for it to be healthy, runs the one-shot `migrate` service to apply
all migrations, then starts the app. Open <http://localhost:16710>.

For the OAuth client, the redirect URI is `http://localhost:16710/api/auth/google/callback` (Google
permits `http` **only** for `localhost`).

The compose file publishes the app on `127.0.0.1` only (`APP_PORT`, default `16710`), so even on a
machine with open network interfaces nothing else can reach it directly. No proxy is in front, so no
forwarding header is present: the login rate limiter keys every request on the address Docker
connects from (the bridge gateway, which `TRUSTED_PROXIES`'s preset covers) — all your browsers on this
machine share one key. That is fine for one person trying it out.

> A localhost trial is not reachable from other machines and has no HTTPS. Do not use it for real
> data shared with your household — use one of the two topologies below.

### 2. Bring your own proxy

You already run a reverse proxy (Nginx, Traefik, Caddy, a homelab/Proxmox setup with your own
certificates) or a **tunnel** (Cloudflare Tunnel, Tailscale Funnel, ngrok). Balances stays plain HTTP
on its published port; your proxy or the tunnel's edge terminates TLS and forwards to it. This path is
fully supported — it is simply the bundled proxy profile left off.

```ini
APP_URL=https://balances.example.com
COOKIE_SECURE=true
```

```sh
docker compose up -d
```

The app is published on `127.0.0.1:APP_PORT` (default `16710`) — loopback only. Run your proxy on the
**same machine**, point it at `http://127.0.0.1:16710`, and have it serve `https://balances.example.com`.
Forward the `Host`, `X-Forwarded-Proto`, and `X-Forwarded-For` headers as usual. A tunnel client
(`cloudflared`, `tailscale funnel`, `ngrok`) running on the same machine is exactly this case.

**Rate limiting and `TRUSTED_PROXIES`.** The login/reset rate limiter keys on the client's address.
It believes `X-Forwarded-For` **only when the connection comes from a proxy you listed** in
`TRUSTED_PROXIES`; from anyone else the header is ignored, so nobody can dodge the limiter by forging
it. The compose file presets `TRUSTED_PROXIES` to the Docker private ranges
(`172.16.0.0/12,10.0.0.0/8,192.168.0.0/16`). A proxy on the same machine reaches the published port
through Docker's gateway, which is inside that range, so **a same-host proxy needs no setting at all**.

Two cases need you to act:

- **Your proxy runs on another machine** (a separate VM or host). Loopback is not reachable from it, so
  change the `ports:` line in `docker-compose.yml` (or a `docker-compose.override.yml`) to publish on an
  address that machine can reach, and set `TRUSTED_PROXIES` in `.env` to that proxy's address
  (`TRUSTED_PROXIES=192.168.1.10`, or a CIDR). It replaces the preset, so list every proxy that is in
  the chain (see below). Keep the port off the open internet — anything that can connect to it directly
  and is *inside* a trusted range can choose its own rate-limit key.
- **Two proxies in a row** (for example Cloudflare, then your own proxy): list the inner proxy's range
  too. The limiter walks `X-Forwarded-For` from the right, skips every trusted hop, and keys on the
  first address that is not one of yours — the real visitor.

Leave `TRUSTED_PROXIES` empty and the limiter keys on whoever connected, which behind a proxy means
every household member shares your proxy's one key (one attacker's failed logins would throttle
everyone).

`COOKIE_SECURE=true` is required: the session cookie is then marked `Secure` and is only sent over
HTTPS, which your proxy now provides. (Leaving it `false` behind HTTPS is harmless; setting it `true`
without HTTPS will lock you out — see [Troubleshooting](#troubleshooting).)

The OAuth redirect URI is `https://balances.example.com/api/auth/google/callback`.

### 3. Bundled turnkey HTTPS (Caddy)

No existing proxy? The stack ships an optional [Caddy](https://caddyserver.com) profile that obtains
and auto-renews a Let's Encrypt certificate for your domain. You get HTTPS with no certificate
handling of your own.

Prerequisites:

- A domain name whose DNS **A/AAAA record points at this machine's public IP**.
- **Ports 80 and 443 reachable from the internet** — Let's Encrypt validates over them.

> **Using a tunnel (Cloudflare Tunnel, Tailscale Funnel, ngrok)? Use [topology 2](#2-bring-your-own-proxy)
> instead.** A tunnel is outbound-only: there is no inbound port and no A/AAAA record pointing at your
> machine, so Caddy can never complete the certificate challenge. It retries until Let's Encrypt
> rate-limits it. The tunnel's edge already terminates TLS — point the tunnel at `http://<host>:16710`
> and use topology 2's settings as written.

```ini
APP_URL=https://balances.example.com
COOKIE_SECURE=true
CADDY_DOMAIN=balances.example.com
```

```sh
docker compose --profile proxy up -d
```

`CADDY_DOMAIN` is read by the bundled `Caddyfile`; you do not edit the file. Caddy fetches a
certificate on first boot (a few seconds) and proxies to the app. Issued certificates persist in the
`caddy_data` volume, so restarts do not re-request them (which matters — Let's Encrypt rate-limits).

Nothing to set for rate limiting: the compose file's `TRUSTED_PROXIES` preset already covers Caddy (it
reaches the app over the compose network, inside the Docker private ranges), so the login/reset rate
limiter keys on each visitor's real address from the `X-Forwarded-For` Caddy writes. The app's own port
is bound to `127.0.0.1`, so the only way in from the network is through Caddy. See
[`TRUSTED_PROXIES`](#2-bring-your-own-proxy) under option 2 if you also put something (Cloudflare, say)
in front of Caddy.

The OAuth redirect URI is `https://balances.example.com/api/auth/google/callback`.

## Google OAuth client

Balances signs users in with Google (see [ADR-0017](docs/adr/0017-google-oauth-server-side-sessions-and-email-token-invitations.md)). You create
one OAuth client in Google Cloud and paste its ID and secret into `.env`. This is the only step that
cannot be automated. It takes about five minutes and you never have to touch it again.

1. Go to the [Google Cloud Console](https://console.cloud.google.com/) and **create a project** (top
   bar → project picker → *New project*). Name it anything, e.g. `balances`.
2. **Configure the OAuth consent screen** — *APIs & Services → OAuth consent screen*.
   - User type: **External**.
   - App name, support email, developer contact: fill in your own.
   - Scopes: the defaults are enough (the app requests `openid`, `email`, `profile`). You do **not**
     need to add any.
   - Test users: while the consent screen is in *Testing* status, add every Google account that will
     sign in (yourself and your household members) under *Test users*. Without this, Google blocks
     sign-in with an "app not verified" / "access blocked" error. (Publishing the app removes the
     test-user requirement but is optional for a private household instance.)
3. **Create the OAuth client** — *APIs & Services → Credentials → Create credentials → OAuth client
   ID*.
   - Application type: **Web application**.
   - **Authorised redirect URI** — this is the value that must be exact. The formula is:

     ```
     <APP_URL>/api/auth/google/callback
     ```

     Substitute your `APP_URL` verbatim. Examples:

     | Topology | `APP_URL` | Authorised redirect URI |
     |---|---|---|
     | Localhost trial | `http://localhost:16710` | `http://localhost:16710/api/auth/google/callback` |
     | Proxy / Caddy | `https://balances.example.com` | `https://balances.example.com/api/auth/google/callback` |

     It must match scheme, host, port, and path **exactly** — no trailing slash, no `www` it doesn't
     have. A mismatch is the most common setup failure; see [Troubleshooting](#troubleshooting).
4. Copy the generated **Client ID** and **Client secret** into `.env`:

   ```ini
   GOOGLE_CLIENT_ID=....apps.googleusercontent.com
   GOOGLE_CLIENT_SECRET=...
   ```

5. Recreate the app so it picks up the new values: `docker compose up -d`.

The first person to sign in **founds** the household; everyone else joins by invitation from inside
the app.

## Local accounts (no Google)

If you'd rather not create a Google OAuth client, turn on **local email + password** accounts. Two
flags select which sign-in methods are live:

```env
AUTH_GOOGLE_ENABLED=false    # default true
AUTH_LOCAL_ENABLED=true      # default false
```

With Google off and local on — the recommended posture for a home server on a Raspberry Pi — the app
needs **no Google credentials** and makes **no outbound calls to Google** at all. Combined with
`EMAIL_ENABLED=false`, this is a fully self-contained instance with no third-party dependency: founder
registers and logs in locally, members join via the copy-invite-link panel, and there is nothing
external to configure. You can also leave **both** providers on (`AUTH_GOOGLE_ENABLED=true` and
`AUTH_LOCAL_ENABLED=true`) — the sign-in screen then shows the Google button **and** the email/password
form. The server refuses to start if you disable both (there would be no way to sign in).

Passwords are stored hashed with Argon2id (never in plaintext, never in a backup file) and must be at
least 10 characters and not a commonly-breached password. Login is rate-limited to slow down guessing,
but never hard-locks an account — you can't accidentally lock yourself or a housemate out.

**Inviting a member who has no Google account.** Send them their **invite link** (the "copy invite
link" button, or the invitation email when mail is on). Following the link lands them on a *set your
password* page bound to the email you invited — they pick a password and are signed straight in, no
Google needed. The link is **single-use and time-limited**: once it has been used (or it expires) it
can't create a second account, and a forwarded-after-use link is inert. If a link is spent or stale,
just send a fresh invitation.

**Resetting a password from the command line.** When a member is locked out and neither the emailed
*Forgot password?* flow (needs `EMAIL_ENABLED=true`) nor the in-app founder-assisted reactivation is
available — including resetting an **active** member, which the in-app path deliberately refuses — mint
a one-time set-password link straight from the server:

```bash
docker compose run --rm app reset-password member@example.com
```

It prints a single `.../reset?token=…` link (the surrounding lines go to stderr). Hand that link to the
member out-of-band; following it sets a new password and signs them in. The link is single-use,
short-lived, and never logged — treat it like a password. This works whether or not `EMAIL_ENABLED` is
set, but requires `AUTH_LOCAL_ENABLED=true` (a set-password link is useless on a Google-only instance),
and it only applies to local accounts — a Google member has no password to reset.

> ### ⚠️ Found the household before exposing the instance
>
> With local accounts, **the first person to register founds the household** — and on a fresh
> instance there is no way to verify that whoever reaches the sign-up page first actually owns the
> email address they type. This is a deliberate trade for zero-dependency bring-up, and it is a
> **first-run window only**: once the household exists, every further local account is invite-only.
>
> The safe sequence is: **stand the instance up privately (LAN / VPN / Tailscale), register the
> founder account immediately, and only then expose it** to any wider network. Do **not** put a
> freshly-deployed, unfounded local-auth instance on the public internet and walk away — register
> first. (Google-only deployments are not affected: Google verifies the email.)
>
> Once you've founded every household this instance is meant to host, set `FOUNDING_DISABLED=true`
> as the next layer of that same sequence: it freezes the instance's household population — no
> brand-new identity can found another one, for either provider — while inviting members into an
> existing household keeps working exactly as before.
>
> After a backup **restore**, the member who ran the restore stays signed in (their password is
> carried across on the same box — never through the file), but **other** local members land
> **dormant**: their identity and data are present, but their password did not travel in the backup
> file (secrets never do). Reactivate each one from the app (founder-assisted) or with the
> `reset-password` operator command. See [Backup and restore](#backup-and-restore) for the full
> local-restore behaviour. This is expected and is the price of keeping password hashes out of the
> portable backup.

## Email (optional)

Email is **off by default** (`EMAIL_ENABLED=false`). The stack runs perfectly with no mail server:

- **Invitations** show a **"copy invite link"** button — copy the link and send it however you like.
- **Welcome** and **backup/restore-complete** notifications silently do nothing.

To turn email on, set `EMAIL_ENABLED=true` and either point the `SMTP_*` variables at your own relay
or bring up the bundled [Mailpit](https://mailpit.axllent.org/) sink for testing:

```sh
docker compose --profile mail up -d        # adds the mailpit service
```

```ini
EMAIL_ENABLED=true
SMTP_HOST=mailpit
SMTP_PORT=1025
EMAIL_FROM_ADDRESS=noreply@balances.local
```

Mailpit's web UI (captured mail) is at `http://<host>:16717`. For real outbound mail, use your own
provider's SMTP credentials instead and set `EMAIL_FROM_ADDRESS` to an address that provider is
authorised to send from.

## The upgrade contract

The version number tells you what an upgrade will cost. This is a deliberate contract — see
[ADR-0033](docs/adr/0033-versioning-the-upgrade-contract-and-migration-immutability.md). Releases follow
[SemVer](https://semver.org/) (`MAJOR.MINOR.PATCH`):

| Release | Meaning | What you do |
|---|---|---|
| **patch** (`v1.0.0` → `v1.0.1`) | bug/hotfix, no migration | drop-in: bump `BALANCES_TAG`, `pull && up -d` |
| **minor** (`v1.0.0` → `v1.1.0`) | additive feature + additive migration | drop-in: `pull && up -d`; the migration runs automatically on boot |
| **major** (`v1.0.0` → `v2.0.0`) | breaking but **your data survives** — a destructive/irreversible migration, a required config change, or a dropped upgrade path | **read the release notes first**; expect manual steps |
| **new repo** | data **cannot** forward-migrate | a fresh install of the next generation |

For a routine patch or minor upgrade:

```sh
# 1. Back up first (see below) — always, even for a patch.
# 2. Edit .env: BALANCES_TAG=v1.1.0
docker compose pull
docker compose up -d
```

`pull` fetches the new image; `up -d` runs the one-shot `migrate` service (applying any new
migrations) and then restarts the app on the new version. The database volume is untouched by the
upgrade itself.

> Always read the [release notes](https://github.com/kerti/balances-v2/releases) for the version
> you're moving to. A **major** bump means there is something there you need to act on.

> **Upgrading from `v0.9.0-alpha.13` or earlier?** The app now listens on port `16710` inside the
> container, not `8080`. Bumping `BALANCES_TAG` alone leaves your old `docker-compose.yml` and
> `Caddyfile` pointing at `8080`, and the app becomes unreachable. Before `up -d`, pull the new
> `docker-compose.yml` and `Caddyfile` from the tag you're moving to (`git pull`, or `git checkout
> <tag>`). The other option is to keep your old files and add `PORT=8080` to `.env`. Your `APP_PORT`
> (the host side) still works as set. If you use the bundled Mailpit, check that `.env` sets
> `SMTP_PORT=1025`, because the built-in default is no longer `1025`.

> **Upgrading from a release that used `TRUST_PROXY_HEADERS`?** That variable is gone, and the server
> **refuses to start** while it is set (a one-line error says what to use instead). Delete the line
> from `.env`. With the bundled Caddy, or a proxy on the same machine, nothing replaces it — the compose
> file's `TRUSTED_PROXIES` default covers both. For a proxy on another machine, set `TRUSTED_PROXIES`
> to its address as described under [option 2](#2-bring-your-own-proxy). The app port is also now
> published on `127.0.0.1` only. On Fly, `fly.toml` sets `TRUSTED_PROXIES = "fly"`.

> **Upgrading from a release whose app listened on `16701`?** The container now listens on `16710`,
> on the port grid Balances shares with its sibling projects
> ([Uruni ADR-052](https://github.com/kerti/uruni/blob/main/docs/ADR/052-one-port-grid-across-sibling-projects.md),
> which supersedes [ADR-0059](docs/adr/0059-port-allocation.md)). Take the new `docker-compose.yml`
> (and `Caddyfile` if you use the bundled proxy) along with the new image. If your own `Caddyfile`,
> proxy or tunnel targets `:16701`, point it at `:16710`. To keep everything as it was instead, set
> `PORT=16701` and `APP_PORT=16701` in `.env`. The bundled Mailpit's host ports also moved, to
> `16716` (SMTP) and `16717` (web UI); inside the compose network it is still `mailpit:1025`.

> **Upgrading from a release whose app listened on `8080`?** The container then moved to `16701`
> ([ADR-0059](docs/adr/0059-port-allocation.md)) and has since moved to `16710` (note above). Take the new `docker-compose.yml` (and `Caddyfile`
> if you use the bundled proxy) along with the new image: an old compose file still maps to the
> container's `8080`, where nothing listens any more. The **host** port is `APP_PORT`: if your `.env`
> already sets `APP_PORT=8080`, your proxy and bookmarks keep working unchanged. To keep an old
> compose file working instead, set `PORT=8080` in `.env`.

### Verifying an image

Every release image is built by this repository's deploy workflow from the tagged commit, and
carries a signed attestation saying so. Before you pull a new `BALANCES_TAG`, check it with the
[GitHub CLI](https://cli.github.com) (signed in, `gh auth login`):

```sh
gh attestation verify oci://ghcr.io/kerti/balances:<tag> \
  --repo kerti/balances-v2 \
  --signer-workflow kerti/balances-v2/.github/workflows/deploy.yml
```

It succeeds only if the image's digest was attested by that workflow, and it names the commit and
the run. Anything else means the image did not come from this repository: do not run it. Images
from `v0.9.0-alpha.16` onward carry an attestation; earlier tags do not.

The image also carries its software bill of materials (the Go modules compiled into the binary and
the base image's packages, as SPDX) and its full build provenance:
`docker buildx imagetools inspect ghcr.io/kerti/balances:<tag> --format '{{ json .SBOM }}'` prints the
first, `--format '{{ json .Provenance }}'` the second.

## Backup and restore

There are **two** distinct kinds of backup; don't confuse them:

- **In-app Household Backup/Restore** — a feature inside Balances (Settings) that exports your
  household's data as a portable file. Good for moving a household between instances. This is a
  product feature, not an ops task.
- **PostgreSQL volume backup** (below) — a full database dump at the infrastructure level. This is
  your disaster-recovery safety net and what you take before every upgrade.

### In-app restore on a local-auth instance

The portable backup **never contains any password hash** — credentials are instance-local, so they
stay on the old box. That shapes what happens when you restore a household onto a fresh local-auth
instance:

- **You (the restorer) stay signed in.** Stand the new instance up, register a bootstrap account
  **with the same email** you used on the old box, then restore. The restore matches you to your row
  in the backup by that email, adopts the backup's data, and carries your just-set password across —
  so you land in the restored household still logged in, with the password you just chose. (On a
  Google instance the same happens automatically via your Google identity.)
- **Every other local member lands dormant** — their identity and data are present, but their password
  didn't travel in the file. Reactivate each one from the app (founder-assisted), with the
  `reset-password` operator command, or via the emailed *Forgot password?* flow if `EMAIL_ENABLED=true`.
  This is expected, and is the price of keeping password hashes out of a file you copy around.
- **Restoring onto a Google-only instance is refused** if the backup has local (password) members:
  with `AUTH_LOCAL_ENABLED=false` those members would have no way to ever sign in. Set
  `AUTH_LOCAL_ENABLED=true` before restoring so they can be reactivated. (A Google-origin backup
  restored onto a local-only instance is fine — those members reactivate by email.)

The database lives in the named Docker volume `postgres_data`. Dump and restore it through the running
`postgres` service so you never have to hand-write connection details.

**Back up** (writes a compressed custom-format dump to the host):

```sh
docker compose exec -T postgres \
  pg_dump -U "${POSTGRES_USER:-balances}" -d "${POSTGRES_DB:-balances}" -Fc \
  > balances-$(date +%F).dump
```

**Restore** into a fresh, empty database (this **replaces** current data — stop the app first):

```sh
docker compose stop app
docker compose exec -T postgres \
  pg_restore -U "${POSTGRES_USER:-balances}" -d "${POSTGRES_DB:-balances}" \
  --clean --if-exists < balances-2026-06-18.dump
docker compose up -d app
```

Notes:

- `-Fc` (custom format) pairs with `pg_restore` and supports `--clean --if-exists`, which drops and
  recreates objects so a restore is idempotent. For a plain SQL dump instead, drop `-Fc` from
  `pg_dump` and restore with `psql ... < file.sql`.
- The `-T` flag disables TTY allocation so the redirected input/output streams work over
  `docker compose exec`.
- Keep dumps off the server (copy them elsewhere). A backup on the same disk that dies with the disk
  is not a backup.
- Take a dump **before every upgrade**, including patches.

## Data ownership and legal responsibility

Running this stack makes **you** the operator, and the data controller, for whatever household data
lives on your instance — Balances ships software, not a hosted service. Any data-protection law that
applies to you and your users (GDPR, Indonesia's PDP Law, or your own jurisdiction's equivalent) is
yours to satisfy: lawful basis for processing, a privacy notice for household members who aren't you,
honoring access/erasure requests, and any local registration your jurisdiction requires of an
electronic system that processes personal data. The maintainers of this project are not a data
processor or controller for self-hosted instances and have no visibility into what you run.

## Troubleshooting

**The `migrate` container exited / the app never starts.**
A migration failed, and by design the app refuses to start half-migrated. Inspect it:

```sh
docker compose logs migrate
```

The `migrate` service runs `migrate up` once and exits `0` on success; the `app` service waits for
that success. A non-zero exit leaves a clearly failed `migrate` container and no app. Fix the cause
(usually a bad `DATABASE_URL`-derived password or an interrupted prior upgrade), then `docker compose
up -d` to retry. The database is never left half-migrated.

**After a host reboot the site returns 502 and `app` keeps restarting.**
`postgres`, `app` and `caddy` are `restart: unless-stopped`, so they come back on their own after a
reboot or Docker upgrade; `migrate` is one-shot and stays exited, which is expected. Stacks created
from `v0.9.0-alpha.11` or earlier had no restart policy on `postgres`: run `docker compose up -d` once
after upgrading so the container picks up the new policy (or start it by hand with
`docker compose up -d postgres`).

**I can sign in but get bounced straight back to the login page (or the cookie won't stick).**
Almost always `COOKIE_SECURE=true` while the site is served over plain HTTP. A `Secure` cookie is
dropped by the browser on non-HTTPS connections, so the session never persists. Either put HTTPS in
front (topologies 2 and 3) or set `COOKIE_SECURE=false` for an http localhost trial. Recreate the app
after changing it: `docker compose up -d`.

**Google says `redirect_uri_mismatch` (or "Error 400: redirect_uri_mismatch").**
The Authorised redirect URI on your OAuth client does not byte-for-byte match what the app sends. The
app always sends `<APP_URL>/api/auth/google/callback`. Check, in the Google Cloud Console:

- scheme matches (`http` vs `https`),
- host matches exactly (no stray `www`, no IP-vs-hostname mismatch),
- port matches (`:16710` for the localhost trial, none for a standard `https` domain),
- path is exactly `/api/auth/google/callback` with **no trailing slash**.

Update `APP_URL` and the redirect URI together so they agree, then `docker compose up -d`.

**"Access blocked: this app's request is invalid" / "has not completed verification".**
Your Google account isn't on the consent screen's **Test users** list while the app is in *Testing*
status. Add it (or publish the app). See [Google OAuth client](#google-oauth-client) step 2.

**Inviting someone does nothing / no email arrives.**
Expected with `EMAIL_ENABLED=false` — use the **copy invite link** button on the invitation and send
the link yourself. To send real mail, see [Email](#email-optional).

**Caddy won't get a certificate.**
Confirm the domain's DNS points at this machine and that ports 80 and 443 are open to the internet
(cloud firewall **and** host firewall). Watch `docker compose logs caddy` during first boot. Issued
certs are cached in `caddy_data`; repeated failures can hit Let's Encrypt rate limits, so fix DNS/
ports before retrying in a loop.

## Reference: configuration

Every variable lives in `.env`; `.env.example` is the annotated source of truth. The ones you'll
actually touch:

| Variable | Default | Purpose |
|---|---|---|
| `BALANCES_TAG` | `v0.9.0-alpha.15` | Released image tag to run. Pin a real version; bump to upgrade. |
| `APP_PORT` | `16710` | Host port the single origin (SPA + `/api`) is published on. |
| `APP_URL` | `http://localhost:16710` | The one origin the app is reached on. Derives frontend/backend URLs and the OAuth callback. |
| `COOKIE_SECURE` | `false` | `true` once HTTPS is in front; `false` only for an http localhost trial. |
| `CADDY_DOMAIN` | _(empty)_ | Domain for the bundled Caddy proxy profile. Leave empty unless using `--profile proxy`. |
| `TRUSTED_PROXIES` | Docker private ranges (set by `docker-compose.yml`) | Comma-separated CIDRs (or bare IPs) of the proxies whose `X-Forwarded-For` the login/reset rate limiter believes; anything else is keyed on its own address. Overriding it **replaces** the preset. Empty = trust nothing. The literal `fly` is for Fly.io only. Replaces `TRUST_PROXY_HEADERS`. |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` | `balances` | Bundled database credentials. **Change the password** beyond a trial. `DATABASE_URL` is assembled from these — you do not set it. |
| `AUTH_GOOGLE_ENABLED` | `true` | Google sign-in. Set `false` to run without a Google OAuth client. |
| `AUTH_LOCAL_ENABLED` | `false` | `true` to enable local email + password accounts. The server refuses to start if both providers are disabled. |
| `FOUNDING_DISABLED` | `false` | `true` to stop the instance from founding any *new* household — the next defense-in-depth layer after "found the household before exposing the instance" below. Inviting members into an existing household is unaffected. |
| `GOOGLE_CLIENT_ID` / `GOOGLE_CLIENT_SECRET` | _(empty)_ | Your Google OAuth client. Required when `AUTH_GOOGLE_ENABLED=true`. |
| `EMAIL_ENABLED` | `false` | `true` to send mail (then set `SMTP_*`). Off = copy-invite-link fallback. |
| `SESSION_TTL` | `720h` | How long a sign-in lasts (default 30 days). |
| `LOG_FORMAT` | `json` | `json` or `text` application logs. |

Out of scope for self-hosting (per [issue #116](https://github.com/kerti/balances-v2/issues/116)):
Kubernetes/Helm, multi-tenant SaaS infrastructure, and non-Docker install paths. The supported
artifact is this Compose stack.
