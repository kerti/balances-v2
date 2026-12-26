# Handoff — pick this up cold

You are an agent resuming work on **balances-v2**. This document is a **pointer to live state**:
where the cursor is right now, and the standing decisions that have no other home. Deliberately short.

**What does _not_ live here** (ADR-0029, amended 2026-08-04):

| Looking for | Go to |
|---|---|
| What shipped in a release | the **GitHub Release** notes for that tag |
| Why a change was made / its detail | the **closed issue + PR** |
| A design decision with alternatives | `docs/adr/` (index: `docs/adr/README.md`) |
| Domain language | `CONTEXT.md` |
| Codebase conventions ("touch X, also do Y") | `docs/agents/conventions.md` |
| Milestone goals + close criteria | `docs/ROADMAP.md` |
| How to run / lint / test | `docs/agents/dev.md` |
| Backlog | GitHub labels [`backlog`](https://github.com/kerti/balances-v2/labels/backlog) / [`security`](https://github.com/kerti/balances-v2/labels/security) |

The pre-alpha journal is frozen at `docs/history/CHANGELOG-pre-alpha.md`.

Read these first, in order:
1. `CLAUDE.md` (project instructions; indexes `docs/agents/*`)
2. `docs/ROADMAP.md` (eight milestones)
3. `CONTEXT.md` (domain language)
4. This document
5. `docs/adr/README.md` (one-line ADR index — open the ones touching your task)
6. `docs/agents/conventions.md` (before editing code in an area it covers)
7. `git log --oneline -20` + the closed issues it references (most recent direction)

## Where we are now

**M1–M10 closed; M11 (SQLite, ADR-0060) is the active milestone** (M9 skipped to realign milestone = minor). CI is green.

- **Latest release:** `v0.11.0-alpha.1` (first SQLite release, M11), on `demo`. The last Postgres
  release is `v0.10.0`.
- **Unreleased on `main`:** `git log v0.11.0-alpha.1..main` — the merged PRs and their closed issues
  are the record. Highlights carry into the next tag's release notes, not into this file.
- **Deployment shape:** single-origin. One Fly app, `balances-demo` (region `sin`), serves the SPA +
  `/api` from one SQLite file with no volume: it seeds itself at boot and restarts hourly (ADR-0060
  R6). Resend mail, Google + optional local sign-in. Custom domain on Cloudflare DNS-only with
  Fly-managed TLS. **Every release tag auto-deploys to `demo`**; `workflow_dispatch`
  redeploys an existing tag. `preview` is retired (ADR-0049 amendment, 2026-12-23), the same shape
  as Uruni and Afloat. (ADR-0029/0030/0031/0049; runbook in `docs/agents/release.md`.)

Per-milestone history — what each tag contained — is in the GitHub Releases, one entry per tag.

## What's next

**Next: the SQLite swap (M11, epic #1069, ADR-0060).** The Postgres groundwork (slices 0–5) shipped in
`v0.10.0`; the swap, its dev loop/CI, self-host and the self-seeding demo (slices 6 to 9)
shipped in `v0.11.0-alpha.1`. Left in the cutover (slice 10, #1080): move the maintainer's instance,
delete `.github/workflows/demo-reset.yml`, check the upgrade-contract job now runs, retire Neon about a
week after the tag. Ask the user before starting each.

**Both demo UI/UX audits are built.** The 2026-11-04 audit (#779–#853) shipped through alpha.10; the
2026-11-16 audit shipped in alpha.12 (through #994). Still open: #936 (one monthly check-in flow;
needs a grill and an ADR, with #371/#373 folded in), and #608/#954 (backlogged for a finance grill).

Standing carry-forwards:

- **Production Resend domain** — the one M7 bullet that didn't literally close. Moves with prod's
  eventual standup; tracked via #218 and #299's remaining GDPR scope, not its own milestone.
- Smaller open items ride a convenient batch, not their own cut. Hardening follow-up:
  the foreground `cloudflared` dev-tunnel target (#571).

## Standing decisions

Live calls that aren't an ADR and aren't captured by an open issue. Everything else has moved to the
issue, PR, or ADR that owns it.

- **Production is deferred indefinitely** (2026-07-02). Demo is the active public-facing line. First
  prod is **not** pinned to `v1.0.0` (ADR-0033 amended) — it lands on whatever `0.x` minor is current
  when prod unparks; migration immutability and major-vs-minor discipline switch on at *first
  production deploy*, not at a number. Milestone-close still rolls to the next minor's alpha unless it
  happens to coincide with dropping the suffix for a real production cut.
- **Production SaaS data protection** (2026-07-02): ordinary GDPR compliance is sufficient — #222
  (zero-knowledge encryption) closed as disproportionate; it conflicts with core server-side
  aggregation. Rescoped into #299 (privacy policy, open) and #300 (household erasure, shipped,
  ADR-0040). Access/portability is already satisfied by the backup/export epic (#52). Self-host (#116)
  is the zero-exposure option for anyone unwilling to accept hosted SaaS.
- **Subdomain scheme** (#215, decided): nested product subtree — `app.balances.<domain>` for prod
  (unmarked), `balances.<domain>` for the landing, `demo.` as a sibling (`preview.` retired
  2026-12-23). **DNS-only, never proxied.**
- **Release labels:** every PR carries exactly one type label at merge —
  `enhancement` / `bug` / `documentation` / `dependencies`. Test-only and CI/dev/build tooling PRs go
  under **`enhancement`** (decided 2026-06-17 — no dedicated `chore`/`test` label).

## Updating this document

Keep it a **pointer**, not a journal. It should stay roughly this length; if it's growing, the growth
almost certainly belongs in an issue, a PR description, an ADR, or the release notes.

- **Don't** add a bullet for something you shipped — the closed issue and the release notes hold it.
  A release is no longer a pruning checkpoint for this file, because there is nothing to prune.
- **Do** update it when the *cursor* moves: a milestone opens or closes, a release is cut, the active
  line changes, or a standing decision is made or reversed.
- Fold the update into the same commit as the change that caused it. Hard-wrap prose at ~100 columns.
