# Release runbook: cutting a batched release

Releases are **tag-driven SemVer** (ADR-0029): pre-releases within a milestone, a bare tag to close
one. Several merged PRs accumulate on `main`, then one tag cuts a release: pushing the tag triggers
`deploy.yml`, which builds the single-origin image and rolls it out to `demo` (ADR-0030), where the
app migrates and seeds its own fresh database at boot (ADR-0060 R6).
The first alpha (`v0.6.0-alpha.1`) was hand-written; every cut **from `v0.6.0-alpha.2` onward** follows
this runbook and auto-generates notes from merged PRs.

Tag → environment routing (`deploy.yml`, ADR-0049 as amended 2026-12-23): **one deployed
environment, `demo`**, the same as Uruni and Afloat. `preview` is retired.

| Trigger | Environment |
|---|---|
| push any release tag (`vX.Y.Z`, `*-alpha.N`, `*-beta.N`, `*-rc.N`) | `demo`, automatically |
| `workflow_dispatch` with an existing tag | `demo` (redeploy / roll back, reuses the tag's GHCR image, no rebuild) |

`demo` is public and disposable: it has no volume, seeds the sample household at
every boot and restarts itself hourly (ADR-0060 R6), so nothing entered there lasts longer than an hour.
Maturity (`alpha`/`rc`/`beta`/bare) shapes only the **release notes**. An `rc` means only
"feature-frozen candidate". Cut one when that's true. `make preview` is unrelated: it is the
release build run locally (see step 5).

## Pick the version

- Within a milestone, advance the `alpha.N` counter (`v0.6.0-alpha.1` → `v0.6.0-alpha.2`).
- Milestone close → drop the suffix (`v0.9.0`); the next milestone starts at the next minor's alpha
  (`v0.10.0-alpha.1`). "Milestone = minor" is a convention; **the version is the public contract.**
  After the bare tag is live, move the milestone's open issues on and close it.

## Pre-flight checklist

Run from a clean, up-to-date `main`.

1. **Enumerate the batch.** List what landed since the last tag:
   ```sh
   PREV=$(git describe --tags --abbrev=0)
   git log "$PREV"..main --oneline
   gh pr list --state merged --base main --search "merged:>$(git log -1 --format=%cI $PREV)" \
     --json number,title,labels,mergedAt
   ```
   Squash-merge means one commit ≈ one PR. Note dependabot PRs that merged *before* the prev tag —
   they belong to the earlier batch, not this one.

2. **Verify every PR in the batch is labelled** — this step is a safety net, not where labelling
   happens. The type label goes on **at merge time** (SDLC phase 7), so a well-run batch needs no
   edits here; backfilling at release is THE recurring trap, because unlabeled PRs land under "Other
   Changes". Auto-notes group by the label map in `.github/release.yml`:

   | Label         | Section            |
   |---------------|--------------------|
   | `enhancement` | ✨ Added            |
   | `bug`         | 🐛 Fixed            |
   | `documentation` | 📝 Documentation  |
   | `dependencies`| ⬆️ Dependencies     |

   Each PR carries **one** type label (rides the conventional-commit prefix: `feat`→enhancement,
   `fix`→bug, `docs`→documentation, `build(deps)`→dependencies). **Test-only and CI/dev/build tooling
   PRs (`test`/`ci`/`build`/`chore`) go under `enhancement`** — there's no dedicated `chore`/`test`
   label (decided 2026-06-17).
   ```sh
   for n in <pr numbers>; do
     printf "#%s: " "$n"; gh pr view $n --json labels --jq '[.labels[].name]|join(",")'
   done
   gh pr edit <n> --add-label enhancement   # backfill any blanks
   ```

3. **Review the diff for surprises.**
   ```sh
   git diff --stat "$PREV"..main
   ```
   Read anything touching backend repo/query/handler code, auth, or wire types.

4. **Check for DB migrations — and whether they're breaking.**
   ```sh
   git diff --stat "$PREV"..main -- backend/internal/migrations/
   ```
   - New `NNNNN_*.sql` files are applied at boot, on `demo` to an empty database, so the
     deploy never exercises an upgrade of existing data (`scripts/upgrade-contract.sh` does).
   - **Breaking?** Flag any column drop/rename, `NOT NULL` on existing tables, type narrowing, or
     destructive backfill. Demo's data is disposable (gone within the hour), but a breaking migration
     still needs a deliberate call before tagging: it is irreversible for every self-hoster who
     upgrades. Confirm forward + `migrate down` both apply
     cleanly against a scratch DB before tagging.
   - No migration files changed → safe; `migrate up` is a no-op on deploy.

   **Numbering — renumber at merge (not timestamps).** Goose reads the version from the
   `NNNNN_` filename prefix; `migrations.go` is a bare `//go:embed *.sql` glob with no registry,
   so a migration's number lives only in its filename. Author against the next free number at
   branch time; if it's taken by the time you merge (two `NNNNN_*` files share a prefix in the
   diff), bump the later one — `git mv 00002_foo.sql 00003_foo.sql`, nothing else to touch. Keeps
   apply-order == merge-order. The human squash-merge is the serialization point where this surfaces.

5. **CI is green on `main`.** `gh run list --branch main --limit 5`. The tag deploys whatever `main`
   points at — never tag a red `main`. Then run `make preview` and click through the release build
   at `http://localhost:16714`: service worker, real version string, the binary's own headers, none
   of which dev (Vite) or the headless e2e shows. A bug found here costs a commit; found on the
   public `demo`, it costs another tag. `make preview-stop` when done.

6. **Bump the self-host operator default tag — BEFORE the tag, not after.** If this cut is the new
   recommended self-hostable version, point `BALANCES_TAG` at it in **four** places:
   `.env.example`, and the three mirrors in `SELF-HOSTING.md` (image-tag example ~L55, quickstart
   snippet ~L68, config-reference table ~L459). Leave the generic `v1.0.0`/`v1.1.0` illustrations in
   the upgrade-contract section alone — they're examples, not the pinned default.

   **Why pre-tag:** the tag is a checkout an operator can land on, and `README.md` tells them to
   `cp .env.example .env`. Bumping after the tag guarantees the tagged tree recommends the *previous*
   release. This drifted for four releases — `v0.9.0-alpha.3` shipped `.env.example` pinned at
   `v0.7.0-rc.2` — which is the regression #353 was closed on. You know the tag's name before you
   push it, so there is no ordering excuse. Verify with
   `git show <tag>:.env.example | grep BALANCES_TAG` after cutting.

7. **Update HANDOFF.md's cursor** — one line, not a prune. Since the ADR-0029 amendment (2026-08-04)
   `HANDOFF.md` carries no per-tag ledger and no shipped detail, so there is nothing to prune at a
   tag. Move the "Latest release" line to the new tag, and update "What's next" only if the active
   line actually changed. Fold it into the same commit as steps 6's bump — that commit is the one the
   tag points at.

## Back up the database (migration-bearing cuts only)

**Trigger:** step 4 found one or more `NNNNN_*.sql` in the batch, **or** the batch carries a
schema/data change you couldn't reproduce by replaying migrations. A **no-migration cut** needs no
snapshot. Skip this section.

The only deployed database is `demo`'s, and it holds nothing worth keeping: it is a fresh
sample household at every boot. So the snapshot is a convenience for a fast rollback, not a data-safety step.
Before pushing the tag, branch the demo's Neon database as a named restore point (Neon console, or
the CLI if it's set up):
```sh
neonctl branches create --name "demo-pre-<tag>" --parent <demo-branch>   # e.g. demo-pre-v0.10.0-alpha.1
```
If the migration goes wrong, reset the demo branch to it (Neon console → *Restore*). Without one, a
broken demo is fixed forward, or by restarting its machine, which starts from a fresh database.

This is not the in-app **household** backup (ADR-0036), and it says nothing about self-hosters, whose
own pre-upgrade backup is in [SELF-HOSTING.md → The upgrade contract](../../SELF-HOSTING.md#the-upgrade-contract).

## Cut the release

1. **Tag and push** from `main` at the reviewed commit:
   ```sh
   git tag v0.10.0-alpha.1
   git push origin v0.10.0-alpha.1
   ```
   Pushing the tag is the trigger — `deploy.yml` fires on `push: tags: ['v*']`.

2. **Generate the auto-notes**, then **rewrite the body to the template below.** First capture the
   auto-generated PR list — you'll paste it into the fold:
   ```sh
   gh release create v0.10.0-alpha.1 --prerelease --generate-notes \
     --notes-start-tag v0.9.0
   gh release view v0.10.0-alpha.1 --json body --jq .body   # grab the `## What's Changed` block
   ```
   A bare tag drops `--prerelease`, and GitHub marks it *Latest*:
   ```sh
   gh release create v0.9.0 --generate-notes --notes-start-tag v0.9.0-alpha.15
   ```

   ### Release-notes template

   Every release from `v0.6.0-alpha.2` onward follows this shape (alpha.1 was a one-off product tour).
   Build the whole body, then publish it in one shot:
   ```sh
   gh release edit <tag> --notes "$(cat notes.md)"
   ```

   ```
   > **Alpha** release, live on the `demo` environment. Schema is not guaranteed stable
   > between alphas. <MIGRATION CLAUSE>

   <one-line, plain-language summary of what this release is — do NOT lead with the version number>

   ## ✨ Added
   - **Bold lead-in.** What the reader can now do, in their words — not how it's built.

   ## 🐛 Fixed
   - The fix from the user's point of view.

   ## 🔧 Behind the scenes
   - Tooling / docs / CI / refactors with no user-visible behavior change.

   ---

   <details>
   <summary>Full technical changelog</summary>


   <the captured `## What's Changed` block + `**Full Changelog**` link, verbatim>

   </details>
   ```

   **Rules:**
   - **Banner blockquote is always first**, carries the environment + the stability disclaimer. Wording
     swaps by channel: `*-alpha.N` → "**Alpha** release, live on the `demo` environment…"; `*-rc.N` /
     `*-beta.N` → "**Release candidate**, live on the `demo` environment."; `vX.Y.Z` → "**Release**,
     live on the `demo` environment." with no instability line, and a one-line note of the milestone
     it closes. Below `v1.0.0` the upgrade contract still promises nothing (ADR-0033).
   - **`<MIGRATION CLAUSE>`** ends the banner — one of "No schema changes this release." /
     "Includes database migrations, applied automatically on deploy." (from step 4).
   - **Never lead the body with the version number** — it's already the release title.
   - **Sections are `## ✨ Added`, `## 🐛 Fixed`, `## 🔧 Behind the scenes`** (add `## 🔁 Changed` only
     for a real behavior change that's neither). Omit any that's empty. No other headings/emoji.
   - **Digest voice:** bold lead-in + plain explanation for the non-technical household audience
     (ADR-0029). No PR numbers in the digest — they live in the fold.
   - **Tail:** `---`, then the `<details><summary>Full technical changelog</summary>` block. **Keep the
     blank line after `<summary>` and before `</details>`** — GitHub needs it to render the markdown
     inside. Summary text is exactly "Full technical changelog".
   - The product is **Balances** (capitalised) in all copy.

   > ⚠️ `gh release edit … --notes "<body>"` **replaces the entire body — it does not append.** Assemble
   > the full body (digest + fold) and pass it once. Dropping the PR list or the collapsible silently is
   > the trap (hit both on alpha.5; alpha.2–alpha.5 were later retrofitted to this template).

   > Note: the hand-written `docs/releases/v0.6.0-alpha.1.md` was a one-off for the first alpha.
   > From alpha.2 the GitHub Release is the artifact — no per-tag file under `docs/releases/` unless
   > we deliberately revive that.

## Verify the deploy

1. **Watch the pipeline:** `gh run watch` / `gh run list --workflow deploy.yml`. The `route` job
   validates the tag; `deploy` runs `flyctl deploy` (the tag's image, then the rollout; a failed migration
   or seed fails the boot and so the health check)
   and polls `https://balances-demo.fly.dev/healthz` until it reports the tag.
2. **Confirm the footer** on the demo shows the new tag + `Demo`. `APP_VERSION` is baked into the
   image; `BALANCES_DEPLOY_ENV` is read at runtime from `/healthz` (#354, `appInfo.ts`).
3. **Smoke-test** the headline flows for anything in the batch.

## Rolling back

A bad release is usually best **fixed forward**: revert the offending PR on `main` and cut the next
tag. Roll back only when waiting for a fix-forward is worse than losing the release, e.g. the
public `demo` or a self-host instance broken for visitors.

### Traps

- **Re-pushing an existing tag does nothing.** `git push origin <tag>` for a tag the remote already
  has is a no-op, so `deploy.yml` never fires. The intuitive rollback silently does nothing.
- **Never delete and re-create a tag.** That *does* fire `deploy.yml`, which rebuilds and overwrites
  `ghcr.io/kerti/balances:<tag>`, the image self-hosters have pinned. A published tag is immutable.
- **Never `migrate down` a deployed database.** Down-migrations are never exercised against real data
  and cannot restore what an up-migration dropped or rewrote. The way back is the pre-tag snapshot
  (see [Back up the database](#back-up-the-database-migration-bearing-cuts-only)).
- **An older image runs happily on a newer schema, which is the danger.** An older image migrates
  at boot against a database that is already ahead; goose reports "no migrations to run", so it starts.
  The old code then runs against the new schema, which is fine for additive changes and broken for
  anything else. This is a self-host danger: `demo` starts from an empty database every time.
- **`demo` cannot be rolled back across the SQLite cutover from Actions.** An image up to `v0.10.x` reads
  neither the `BALANCES_` settings in `fly.toml` nor a database of its own: it needs that tag's `fly.toml`
  and its Fly secrets (`DATABASE_URL` and the old names) back. Fix forward instead.

### Decision tree

Start by checking whether the bad release carried a migration (pre-flight step 4, or the
`needs-migration` / `migration:*` labels on its PRs).

1. **No migration.** Redeploy the previous image. Nothing in the database changed.
2. **Additive migration only** (`migration:additive`: new tables, nullable columns, new indexes).
   Redeploy the previous image and leave the schema in place; old code ignores what it doesn't know
   about. Check first that old code doesn't **write** to a table that gained a `NOT NULL` column
   without a default, or a `CHECK` its inserts would violate. If it does, treat the migration as
   destructive.
3. **Destructive or data-changing migration** (`migration:destructive`: drops, renames, type
   narrowing, backfills). Restore the pre-tag database snapshot **and** redeploy the previous image,
   together. Every write since the tag is lost; say so in the release notes. If no pre-tag snapshot
   exists, don't roll back: fix forward.

### Redeploying the previous image

Each tag's image is already on GHCR, so no rebuild is needed.

| Environment | How |
|---|---|
| `demo` | Actions → **deploy** → *Run workflow* with the previous tag. |
| self-host | Set `BALANCES_TAG=<prev-tag>` in `.env`, then `docker compose pull && docker compose up -d`. For case 3, restore the operator's pre-upgrade backup first ([SELF-HOSTING.md → The upgrade contract](../../SELF-HOSTING.md#the-upgrade-contract)). |

To restore the demo database in case 3, use Neon console → *Restore* on the demo branch from the
`demo-pre-<tag>` snapshot branch ([Back up the database](#back-up-the-database-migration-bearing-cuts-only)).
Restore **before** redeploying, so the old image never meets the new schema.

### After a rollback

- Confirm the demo serves the old version: `curl -s https://balances-demo.fly.dev/healthz | jq .version`.
- **Don't edit or delete the bad GitHub Release.** Prepend one line to its notes saying it was rolled
  back and why. The tag and image stay, since self-hosters may have pulled them.
- If the bad tag was the self-host default, move `BALANCES_TAG` in `.env.example` + `SELF-HOSTING.md`
  back to the previous tag in a PR.
- The fix ships as the **next** tag; never reuse the bad one.

## Post-release

- **Close any issues** the release finishes that weren't auto-closed by their PR `closes #n`.
- Confirm HANDOFF's "Latest release" line names the new tag.
- **Verify the self-host default landed inside the tag** (bumped in pre-flight step 6, not here):
  `git show <tag>:.env.example | grep BALANCES_TAG` must name the tag you just cut. If it names the
  previous release, the bump missed the pre-tag commit — move it and re-tag.
