# Self-hosting Balances

Balances runs as a small Docker Compose stack: the published application image, its
database in one SQLite file, and — optionally — a reverse proxy for HTTPS. There is nothing to build. You pull a
released image and bring it up.

This guide is the operator's entry point. It covers three ways to run the stack, how users sign in
(Google, local email+password, or both), how upgrades work, how to back up your data, and what to do
when something goes wrong.

> **This guide is for `v0.11` and later.** Running `v0.10` or earlier? Start with
> [Upgrading from Postgres](#upgrading-from-postgres-v010-and-earlier). To keep running `v0.10`, use
> [its own guide](https://github.com/kerti/balances-v2/blob/v0.10.0/SELF-HOSTING.md), but take its files
> from the `v0.10.0` tag, not from `main`. The files and settings below do not work with it.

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
- [Upgrading](#upgrading)
  - [Upgrading from Postgres (v0.10 and earlier)](#upgrading-from-postgres-v010-and-earlier)
  - [The upgrade contract](#the-upgrade-contract)
  - [Verifying an image](#verifying-an-image)
- [Backup and restore](#backup-and-restore)
  - [Database copy](#database-copy)
- [Data ownership and legal responsibility](#data-ownership-and-legal-responsibility)
- [Troubleshooting](#troubleshooting)
- [Reference: configuration](#reference-configuration)

## What you need

- A machine with **Docker** and the **Docker Compose v2** plugin (`docker compose`, not the old
  `docker-compose`). A 1 GB / 1 vCPU VM is comfortable.
- The two stack files from this repository: **`docker-compose.yml`** and **`Caddyfile`**, plus
  **`.env.example`**. Download them, from the release you are going to run, into an empty directory:

  ```sh
  mkdir balances && cd balances
  tag=v0.11.0-alpha.1
  base=https://raw.githubusercontent.com/kerti/balances-v2/$tag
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
  `ghcr.io/kerti/balances:<tag>` (e.g. `v0.11.0-alpha.1`). **No `latest` tag is published** — you always pin a
  real version so upgrades are deliberate. Browse releases at
  <https://github.com/kerti/balances-v2/releases>. Compose treats `BALANCES_TAG` as **required**: leave
  it unset and `docker compose up` refuses to start with `required variable BALANCES_TAG is missing a
  value`, rather than chasing an image tag that will never exist.

Everything else is in the compose file. The database is one SQLite file in the `balances_data` volume;
keep Docker's storage on a local disk, because SQLite does not work safely over a network share (NFS,
SMB). The application always speaks plain
HTTP; TLS is terminated in front of it (by your proxy or the bundled Caddy), exactly as it is in the
hosted deployment.

## Quickstart: three topologies

All three start from the same `.env`. Open it and set, at minimum:

```sh
BALANCES_TAG=v0.11.0-alpha.1  # the release you want to run
BALANCES_GOOGLE_CLIENT_ID=...  # see "Google OAuth client" below
BALANCES_GOOGLE_CLIENT_SECRET=...
```

The only knob that differs between topologies is **how Balances is reached** — `BALANCES_APP_URL`,
`BALANCES_COOKIE_SECURE`, and whether a proxy is in front. `BALANCES_APP_URL` is the single source of truth: it derives
the frontend URL, the backend URL, **and** the OAuth callback. Set it correctly and there is nothing
else to keep in sync.

### 1. Localhost trial (http, no proxy)

The fastest way to kick the tyres on the machine itself. No TLS, no domain.

```ini
BALANCES_APP_URL=http://localhost:16710
BALANCES_COOKIE_SECURE=false
```

```sh
docker compose up -d
```

Compose runs the one-shot `migrate` service, which creates the database and applies all migrations, then
starts the app. Open <http://localhost:16710>.

For the OAuth client, the redirect URI is `http://localhost:16710/api/auth/google/callback` (Google
permits `http` **only** for `localhost`).

The compose file publishes the app on `127.0.0.1` only (`APP_PORT`, default `16710`), so even on a
machine with open network interfaces nothing else can reach it directly. No proxy is in front, so no
forwarding header is present: the login rate limiter keys every request on the address Docker
connects from (the bridge gateway, which `BALANCES_TRUSTED_PROXIES`'s preset covers) — all your browsers on this
machine share one key. That is fine for one person trying it out.

> A localhost trial is not reachable from other machines and has no HTTPS. Do not use it for real
> data shared with your household — use one of the two topologies below.

### 2. Bring your own proxy

You already run a reverse proxy (Nginx, Traefik, Caddy, a homelab/Proxmox setup with your own
certificates) or a **tunnel** (Cloudflare Tunnel, Tailscale Funnel, ngrok). Balances stays plain HTTP
on its published port; your proxy or the tunnel's edge terminates TLS and forwards to it. This path is
fully supported — it is simply the bundled proxy profile left off.

```ini
BALANCES_APP_URL=https://balances.example.com
BALANCES_COOKIE_SECURE=true
```

```sh
docker compose up -d
```

The app is published on `127.0.0.1:APP_PORT` (default `16710`) — loopback only. Run your proxy on the
**same machine**, point it at `http://127.0.0.1:16710`, and have it serve `https://balances.example.com`.
Forward the `Host`, `X-Forwarded-Proto`, and `X-Forwarded-For` headers as usual. A tunnel client
(`cloudflared`, `tailscale funnel`, `ngrok`) running on the same machine is exactly this case.

**Rate limiting and `BALANCES_TRUSTED_PROXIES`.** The login/reset rate limiter keys on the client's address.
It believes `X-Forwarded-For` **only when the connection comes from a proxy you listed** in
`BALANCES_TRUSTED_PROXIES`; from anyone else the header is ignored, so nobody can dodge the limiter by forging
it. The compose file presets `BALANCES_TRUSTED_PROXIES` to the Docker private ranges
(`172.16.0.0/12,10.0.0.0/8,192.168.0.0/16`). A proxy on the same machine reaches the published port
through Docker's gateway, which is inside that range, so **a same-host proxy needs no setting at all**.

Two cases need you to act:

- **Your proxy runs on another machine** (a separate VM or host). Loopback is not reachable from it, so
  change the `ports:` line in `docker-compose.yml` (or a `docker-compose.override.yml`) to publish on an
  address that machine can reach, and set `BALANCES_TRUSTED_PROXIES` in `.env` to that proxy's address
  (`BALANCES_TRUSTED_PROXIES=192.168.1.10`, or a CIDR). It replaces the preset, so list every proxy that is in
  the chain (see below). Keep the port off the open internet — anything that can connect to it directly
  and is *inside* a trusted range can choose its own rate-limit key.
- **Two proxies in a row** (for example Cloudflare, then your own proxy): list the inner proxy's range
  too. The limiter walks `X-Forwarded-For` from the right, skips every trusted hop, and keys on the
  first address that is not one of yours — the real visitor.

Leave `BALANCES_TRUSTED_PROXIES` empty and the limiter keys on whoever connected, which behind a proxy means
every household member shares your proxy's one key (one attacker's failed logins would throttle
everyone).

`BALANCES_COOKIE_SECURE=true` is required: the session cookie is then marked `Secure` and is only sent over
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
BALANCES_APP_URL=https://balances.example.com
BALANCES_COOKIE_SECURE=true
CADDY_DOMAIN=balances.example.com
```

```sh
docker compose --profile proxy up -d
```

`CADDY_DOMAIN` is read by the bundled `Caddyfile`; you do not edit the file. Caddy fetches a
certificate on first boot (a few seconds) and proxies to the app. Issued certificates persist in the
`caddy_data` volume, so restarts do not re-request them (which matters — Let's Encrypt rate-limits).

Nothing to set for rate limiting: the compose file's `BALANCES_TRUSTED_PROXIES` preset already covers Caddy (it
reaches the app over the compose network, inside the Docker private ranges), so the login/reset rate
limiter keys on each visitor's real address from the `X-Forwarded-For` Caddy writes. The app's own port
is bound to `127.0.0.1`, so the only way in from the network is through Caddy. See
[`BALANCES_TRUSTED_PROXIES`](#2-bring-your-own-proxy) under option 2 if you also put something (Cloudflare, say)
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
     <BALANCES_APP_URL>/api/auth/google/callback
     ```

     Substitute your `BALANCES_APP_URL` verbatim. Examples:

     | Topology | `BALANCES_APP_URL` | Authorised redirect URI |
     |---|---|---|
     | Localhost trial | `http://localhost:16710` | `http://localhost:16710/api/auth/google/callback` |
     | Proxy / Caddy | `https://balances.example.com` | `https://balances.example.com/api/auth/google/callback` |

     It must match scheme, host, port, and path **exactly** — no trailing slash, no `www` it doesn't
     have. A mismatch is the most common setup failure; see [Troubleshooting](#troubleshooting).
4. Copy the generated **Client ID** and **Client secret** into `.env`:

   ```ini
   BALANCES_GOOGLE_CLIENT_ID=....apps.googleusercontent.com
   BALANCES_GOOGLE_CLIENT_SECRET=...
   ```

5. Recreate the app so it picks up the new values: `docker compose up -d`.

The first person to sign in **founds** the household; everyone else joins by invitation from inside
the app.

## Local accounts (no Google)

If you'd rather not create a Google OAuth client, turn on **local email + password** accounts. Two
flags select which sign-in methods are live:

```env
BALANCES_AUTH_GOOGLE_ENABLED=false    # default true
BALANCES_AUTH_LOCAL_ENABLED=true      # default false
```

With Google off and local on — the recommended posture for a home server on a Raspberry Pi — the app
needs **no Google credentials** and makes **no outbound calls to Google** at all. Combined with
`BALANCES_EMAIL_ENABLED=false`, this is a fully self-contained instance with no third-party dependency: founder
registers and logs in locally, members join via the copy-invite-link panel, and there is nothing
external to configure. You can also leave **both** providers on (`BALANCES_AUTH_GOOGLE_ENABLED=true` and
`BALANCES_AUTH_LOCAL_ENABLED=true`) — the sign-in screen then shows the Google button **and** the email/password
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
*Forgot password?* flow (needs `BALANCES_EMAIL_ENABLED=true`) nor the in-app founder-assisted reactivation is
available — including resetting an **active** member, which the in-app path deliberately refuses — mint
a one-time set-password link straight from the server:

```bash
docker compose run --rm --no-deps app reset-password member@example.com
```

It prints a single `.../reset?token=…` link (the surrounding lines go to stderr). Hand that link to the
member out-of-band; following it sets a new password and signs them in. The link is single-use,
short-lived, and never logged — treat it like a password. This works whether or not `BALANCES_EMAIL_ENABLED` is
set, but requires `BALANCES_AUTH_LOCAL_ENABLED=true` (a set-password link is useless on a Google-only instance),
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
> Once you've founded every household this instance is meant to host, set `BALANCES_FOUNDING_DISABLED=true`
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

Email is **off by default** (`BALANCES_EMAIL_ENABLED=false`). The stack runs perfectly with no mail server:

- **Invitations** show a **"copy invite link"** button — copy the link and send it however you like.
- **Welcome** and **backup/restore-complete** notifications silently do nothing.

To turn email on, set `BALANCES_EMAIL_ENABLED=true` and either point the `BALANCES_SMTP_*` variables at your own relay
or bring up the bundled [Mailpit](https://mailpit.axllent.org/) sink for testing:

```sh
docker compose --profile mail up -d        # adds the mailpit service
```

```ini
BALANCES_EMAIL_ENABLED=true
BALANCES_SMTP_HOST=mailpit
BALANCES_SMTP_PORT=1025
BALANCES_EMAIL_FROM_ADDRESS=noreply@balances.local
```

Mailpit's web UI (captured mail) is at `http://<host>:16717`. For real outbound mail, use your own
provider's SMTP credentials instead and set `BALANCES_EMAIL_FROM_ADDRESS` to an address that provider is
authorised to send from.

## Upgrading

### Upgrading from Postgres (v0.10 and earlier)

`v0.11` keeps its data in a SQLite file instead of Postgres, and every setting has a new name. The new
version cannot read your old database, so **your household moves by the app's own Backup and Restore**.
Changing `BALANCES_TAG` alone does not work.

What to expect:

- **The app is down while you do this.**
- **The household's founder should do it**, because only the founder can bring the other members back.
- **A Backup holds one household.** If your instance has several, take one Backup from each, and repeat
  steps 4 and 5 for each, one at a time.
- **Everyone has to sign in again.** Sessions, pending invitations and password-reset links do not move.
- **Members with a password need a new one.** Everyone except the person doing the Restore is
  deactivated until the founder reactivates them. Members who use Google just sign in again.
- **Your old data stays put** in the `postgres_data` volume until you delete it in the last step, so you
  can go back.

**Using the bundled Caddy?** Add `--profile proxy` to **every** `docker compose` command below, `down`
included: `docker compose --profile proxy down`, `docker compose --profile proxy up -d`. Without it Caddy
is not stopped or started.

**1. Take a Backup on the old version.** You need to be on `v0.10.x`. From anything older, first upgrade to
`v0.10.0` with [its guide](https://github.com/kerti/balances-v2/blob/v0.10.0/SELF-HOSTING.md), taking
`docker-compose.yml` and `Caddyfile` from
`https://raw.githubusercontent.com/kerti/balances-v2/v0.10.0/` (that guide says `main`, which now holds
the new files). Then sign in, find **Backup** in **Settings**, choose **Everything (recommended)** and
download the file. Write down the net worth of a few months, to compare at the end.

**2. Stop the old version and switch the files.** Keep copies of the old ones: they are your way back.

```sh
docker compose down                  # keeps the data volumes; never add -v here
mkdir v0.10-files && cp docker-compose.yml Caddyfile .env v0.10-files/

tag=v0.11.0-alpha.1
base=https://raw.githubusercontent.com/kerti/balances-v2/$tag
curl -fsSLO "$base/docker-compose.yml"
curl -fsSLO "$base/Caddyfile"
curl -fsSL  "$base/.env.example" -o .env
```

If you had changed `docker-compose.yml` or the `Caddyfile` yourself, make those changes again. If your
own proxy or tunnel points at a different port than `16710`, set `APP_PORT` to that port.

**3. Fill in the new `.env`** from `v0.10-files/.env`, using the [table of new names](#new-names-for-every-setting)
below. Two settings matter for the move:

- `BALANCES_FOUNDING_DISABLED=false`, even if it was `true` before. The next step has to create an account.
- `BALANCES_AUTH_LOCAL_ENABLED=true` if any member signs in with a password.

If strangers can reach the app through your proxy or tunnel, block that until step 5 is done: on a new
instance, the first person to register owns it. Then start it:

```sh
docker compose up -d
docker compose logs migrate app
```

If an old name is still in `.env`, the app refuses to start and the log lists each one.

**4. Create an account, the same way you signed in before.** That is how the Restore recognises you.

- You used a **password**: create an account with the **same email address** and a password. Do not use
  the Google button, even if the address is the same.
- You used **Google**: sign in with the **same Google account**.

This creates an empty household, which the Restore replaces. If you picked the wrong way, the Restore
says you can only restore your own household. Nothing is lost: delete the empty household in
**Settings** and do this step again.

**5. Restore your Backup** with **Restore from backup** in **Settings**, then compare the months you wrote
down in step 1. If the Restore refuses the file, nothing has been changed, and the message says why. For
a problem with an entry in the file, go back to the old version (below), correct that entry and take a
new Backup. When you return to this version, sign in with the account you made in step 4 instead of
creating it again.

**6. Bring everyone back.** Each member who uses a password needs a sign-in link. The founder makes one
under **Settings**, in the menu beside the member's name (**Create sign-in link**), and sends it to them.
If someone other than the founder did the Restore, make the founder's link on the server first, with
[`reset-password`](#local-accounts-no-google). Send pending invitations again. Set
`BALANCES_FOUNDING_DISABLED=true` again if you use it, and run `docker compose up -d`. Download a new
Backup from the new version and keep it with the old one.

**7. Delete the old database** once you are sure. **This cannot be undone.** `docker volume ls` shows the
name; it starts with your `COMPOSE_PROJECT_NAME`, which is `balances` unless you changed it.

```sh
docker volume rm balances_postgres_data
```

**Going back before step 7.** The old version starts with the data it had in step 2. Anything entered in
the new version stays there.

```sh
docker compose down
cp v0.10-files/docker-compose.yml v0.10-files/Caddyfile v0.10-files/.env .
docker compose up -d
```

To move forward again, repeat step 2 from the `tag=` line, keeping `v0.10-files` as it is.

#### New names for every setting

The app refuses to start while an old name in this table is set, even if it is empty. The one exception
is `PORT`.

| Old name | New name |
|---|---|
| `LOG_FORMAT` | `BALANCES_LOG_FORMAT` |
| `WEB_DIR` | `BALANCES_WEB_DIR` |
| `SHUTDOWN_TIMEOUT` | `BALANCES_SHUTDOWN_TIMEOUT` |
| `HTTP_READ_TIMEOUT` | `BALANCES_HTTP_READ_TIMEOUT` |
| `HTTP_WRITE_TIMEOUT` | `BALANCES_HTTP_WRITE_TIMEOUT` |
| `HTTP_IDLE_TIMEOUT` | `BALANCES_HTTP_IDLE_TIMEOUT` |
| `GOOGLE_CLIENT_ID` | `BALANCES_GOOGLE_CLIENT_ID` |
| `GOOGLE_CLIENT_SECRET` | `BALANCES_GOOGLE_CLIENT_SECRET` |
| `OIDC_ISSUER_URL` | `BALANCES_OIDC_ISSUER_URL` |
| `AUTH_GOOGLE_ENABLED` | `BALANCES_AUTH_GOOGLE_ENABLED` |
| `AUTH_LOCAL_ENABLED` | `BALANCES_AUTH_LOCAL_ENABLED` |
| `FOUNDING_DISABLED` | `BALANCES_FOUNDING_DISABLED` |
| `APP_URL` | `BALANCES_APP_URL` |
| `OAUTH_REDIRECT_URL` | `BALANCES_OAUTH_REDIRECT_URL` |
| `FRONTEND_URL` | `BALANCES_FRONTEND_URL` |
| `BACKEND_URL` | `BALANCES_BACKEND_URL` |
| `SESSION_TTL` | `BALANCES_SESSION_TTL` |
| `COOKIE_SECURE` | `BALANCES_COOKIE_SECURE` |
| `TRUSTED_PROXIES` | `BALANCES_TRUSTED_PROXIES` |
| `EMAIL_ENABLED` | `BALANCES_EMAIL_ENABLED` |
| `SMTP_HOST` | `BALANCES_SMTP_HOST` |
| `SMTP_PORT` | `BALANCES_SMTP_PORT` |
| `SMTP_USERNAME` | `BALANCES_SMTP_USERNAME` |
| `SMTP_PASSWORD` | `BALANCES_SMTP_PASSWORD` |
| `EMAIL_FROM_ADDRESS` | `BALANCES_EMAIL_FROM_ADDRESS` |
| `DEPLOY_ENV` | `BALANCES_DEPLOY_ENV` |
| `DEMO_MODE` | `BALANCES_DEMO_MODE` |
| `DEMO_EMAIL` | `BALANCES_DEMO_EMAIL` |
| `DEMO_PASSWORD` | `BALANCES_DEMO_PASSWORD` |
| `TRUST_PROXY_HEADERS` | Delete it. `BALANCES_TRUSTED_PROXIES` replaces it, and its default already covers the bundled Caddy and a proxy on the same machine ([option 2](#2-bring-your-own-proxy)) |
| `DATABASE_URL`, `POSTGRES_USER`, `POSTGRES_PASSWORD`, `POSTGRES_DB` and any other `POSTGRES_*` | Delete them. The compose file sets where the database file is |
| `DB_MAX_CONNS`, `DB_STATEMENT_TIMEOUT` | Delete them. SQLite has no equivalent |
| `PORT` | Delete it. It is ignored. The app always listens on `16710` inside the container |

These keep their names, because only Docker Compose reads them: `APP_PORT`, `CADDY_DOMAIN`,
`MAILPIT_SMTP_PORT`, `MAILPIT_HTTP_PORT`, `COMPOSE_PROJECT_NAME`. `BALANCES_TAG` had its prefix already.

### The upgrade contract

The version number tells you what an upgrade will cost. This is a deliberate contract — see
[ADR-0033](docs/adr/0033-versioning-the-upgrade-contract-and-migration-immutability.md). Releases follow
[SemVer](https://semver.org/) (`MAJOR.MINOR.PATCH`), and the contract starts at `v1.0.0`. Before that, a
minor release can break things, as `v0.11` did: read its release notes first.

| Release | Meaning | What you do |
|---|---|---|
| **patch** (`v1.0.0` → `v1.0.1`) | bug/hotfix, no migration | drop-in: bump `BALANCES_TAG`, `pull && up -d` |
| **minor** (`v1.0.0` → `v1.1.0`) | additive feature + additive migration | drop-in: `pull && up -d`; the migration runs automatically on boot |
| **major** (`v1.0.0` → `v2.0.0`) | breaking but **your data survives** — a destructive/irreversible migration, a required config change, or a dropped upgrade path | **read the release notes first**; expect manual steps |
| **new repo** | data **cannot** forward-migrate | a fresh install of the next generation |

For a routine patch or minor upgrade:

```sh
# 1. Take a database copy first (see below) — always, even for a patch.
# 2. Edit .env: BALANCES_TAG=v1.1.0
docker compose pull
docker compose up -d
```

`pull` fetches the new image; `up -d` runs the one-shot `migrate` service (applying any new
migrations) and then restarts the app on the new version.

> Always read the [release notes](https://github.com/kerti/balances-v2/releases) for the version
> you're moving to. A **major** bump means there is something there you need to act on.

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

There are **two** different things here; don't confuse them:

- **In-app Household Backup/Restore** — a feature inside Balances (Settings) that exports your
  household's data as a portable file. Good for moving a household between instances. This is a
  product feature, not an ops task.
- **[Database copy](#database-copy)** (below) — a copy of the whole instance's database file, every
  household in it, that you take on the server. This is your disaster-recovery safety net and what you
  take before every upgrade.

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
  `reset-password` operator command, or via the emailed *Forgot password?* flow if `BALANCES_EMAIL_ENABLED=true`.
  This is expected, and is the price of keeping password hashes out of a file you copy around.
- **Restoring onto a Google-only instance is refused** if the backup has local (password) members:
  with `BALANCES_AUTH_LOCAL_ENABLED=false` those members would have no way to ever sign in. Set
  `BALANCES_AUTH_LOCAL_ENABLED=true` before restoring so they can be reactivated. (A Google-origin backup
  restored onto a local-only instance is fine — those members reactivate by email.)

### Database copy

The database is one file, `balances.db`, in the Docker volume `balances_balances_data`. While the app
runs, SQLite keeps recent changes in two files beside it (`balances.db-wal` and `balances.db-shm`), so
**stop the app before you copy**: a copy taken while it runs can be damaged or miss changes, and you
would only find out when you need it. The image has no `sqlite3` tool that could copy it safely while
running. The volume has to be on a local disk: those two files need shared memory, which a network share
does not give.

**Copy** (stop, copy the files, start):

```sh
docker compose stop app
docker run --rm -v balances_balances_data:/data:ro -v "$PWD":/copy alpine sh -c \
  'umask 077 && test -f /data/balances.db && tar czf "/copy/$1" -C /data . && tar tzf "/copy/$1"' \
  sh "balances-db-$(date +%F-%H%M).tar.gz"
docker compose start app
```

It lists what it copied. **If the list does not show `./balances.db`, you have no copy**: check the volume
name with `docker volume ls`. It is `<project>_balances_data`, where the project is your
`COMPOSE_PROJECT_NAME`.

**Put a copy back.** This **replaces everything** in the current database. Change the file name at the end:

```sh
docker compose stop app
docker run --rm -v balances_balances_data:/data -v "$PWD":/copy:ro alpine sh -c \
  'tar tzf "/copy/$1" | grep -qx ./balances.db && rm -f /data/balances.db* && tar xzf "/copy/$1" -C /data && echo done' \
  sh balances-db-2027-01-31-0900.tar.gz
docker compose up -d
```

If it does not print `done`, the file is missing or is not a database copy, and the current database was
left alone.

Notes:

- Use the copy with the version that made it, or a newer one. To undo an upgrade, set `BALANCES_TAG` back
  to the old version and put back the copy you took before it.
- Take one **before every upgrade**, including patches.
- Keep copies off the server. A copy on the disk that dies is no help.
- A copy contains everything, including password hashes, so only `root` can read the file. Store it as
  carefully as the server itself.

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
(usually a setting from `v0.10` or earlier still in `.env`, which the log names, or a full disk), then
`docker compose up -d` to retry. The database is never left half-migrated.

**After a host reboot the site returns 502 and `app` keeps restarting.**
`app` and `caddy` are `restart: unless-stopped`, so they come back on their own after a reboot or Docker
upgrade; `migrate` is one-shot and stays exited, which is expected. If `app` keeps restarting, `docker
compose logs app` says why.

**I can sign in but get bounced straight back to the login page (or the cookie won't stick).**
Almost always `BALANCES_COOKIE_SECURE=true` while the site is served over plain HTTP. A `Secure` cookie is
dropped by the browser on non-HTTPS connections, so the session never persists. Either put HTTPS in
front (topologies 2 and 3) or set `BALANCES_COOKIE_SECURE=false` for an http localhost trial. Recreate the app
after changing it: `docker compose up -d`.

**Google says `redirect_uri_mismatch` (or "Error 400: redirect_uri_mismatch").**
The Authorised redirect URI on your OAuth client does not byte-for-byte match what the app sends. The
app always sends `<BALANCES_APP_URL>/api/auth/google/callback`. Check, in the Google Cloud Console:

- scheme matches (`http` vs `https`),
- host matches exactly (no stray `www`, no IP-vs-hostname mismatch),
- port matches (`:16710` for the localhost trial, none for a standard `https` domain),
- path is exactly `/api/auth/google/callback` with **no trailing slash**.

Update `BALANCES_APP_URL` and the redirect URI together so they agree, then `docker compose up -d`.

**"Access blocked: this app's request is invalid" / "has not completed verification".**
Your Google account isn't on the consent screen's **Test users** list while the app is in *Testing*
status. Add it (or publish the app). See [Google OAuth client](#google-oauth-client) step 2.

**Inviting someone does nothing / no email arrives.**
Expected with `BALANCES_EMAIL_ENABLED=false` — use the **copy invite link** button on the invitation and send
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
| `BALANCES_TAG` | `v0.11.0-alpha.1` | Released image tag to run. Pin a real version; bump to upgrade. |
| `APP_PORT` | `16710` | Host port the single origin (SPA + `/api`) is published on. |
| `BALANCES_APP_URL` | `http://localhost:16710` | The one origin the app is reached on. Derives frontend/backend URLs and the OAuth callback. |
| `BALANCES_COOKIE_SECURE` | `false` | `true` once HTTPS is in front; `false` only for an http localhost trial. |
| `CADDY_DOMAIN` | _(empty)_ | Domain for the bundled Caddy proxy profile. Leave empty unless using `--profile proxy`. |
| `BALANCES_TRUSTED_PROXIES` | Docker private ranges (set by `docker-compose.yml`) | Comma-separated CIDRs (or bare IPs) of the proxies whose `X-Forwarded-For` the login/reset rate limiter believes; anything else is keyed on its own address. Overriding it **replaces** the preset. Empty = trust nothing. The literal `fly` is for Fly.io only. |
| `BALANCES_AUTH_GOOGLE_ENABLED` | `true` | Google sign-in. Set `false` to run without a Google OAuth client. |
| `BALANCES_AUTH_LOCAL_ENABLED` | `false` | `true` to enable local email + password accounts. The server refuses to start if both providers are disabled. |
| `BALANCES_FOUNDING_DISABLED` | `false` | `true` to stop the instance from founding any *new* household — the next defense-in-depth layer after "found the household before exposing the instance" below. Inviting members into an existing household is unaffected. |
| `BALANCES_GOOGLE_CLIENT_ID` / `BALANCES_GOOGLE_CLIENT_SECRET` | _(empty)_ | Your Google OAuth client. Required when `BALANCES_AUTH_GOOGLE_ENABLED=true`. |
| `BALANCES_EMAIL_ENABLED` | `false` | `true` to send mail (then set `BALANCES_SMTP_*`). Off = copy-invite-link fallback. |
| `BALANCES_SESSION_TTL` | `720h` | How long a sign-in lasts (default 30 days). |
| `BALANCES_LOG_FORMAT` | `json` | `json` or `text` application logs. |

Out of scope for self-hosting (per [issue #116](https://github.com/kerti/balances-v2/issues/116)):
Kubernetes/Helm, multi-tenant SaaS infrastructure, and non-Docker install paths. The supported
artifact is this Compose stack.
