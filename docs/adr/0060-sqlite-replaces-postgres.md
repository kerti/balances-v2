# SQLite replaces PostgreSQL

**Status:** Proposed (2026-12-23). The direction is the maintainer's, decided before `1.0`; this
document records the rulings, the evidence and the order of work for the maintainer to accept, amend
or send back. **R1 (decimal storage) is an open fork with a recommendation, not a ruling.** Until the
ADR is accepted and each slice lands, the ADRs in *What it supersedes* describe the code as it is.
Counts are by grep of `backend/queries/`, `backend/internal/migrations/` and the Go tree on `main` at
`c89338d`.

Balances' store becomes one SQLite file the app owns, opened through the pure-Go `modernc.org/sqlite`
driver behind `database/sql`. A self-hosted stack is the app (plus Caddy, if wanted); `demo` is the
app plus a Fly volume; Neon is retired. Household tenancy, the wire contract, the domain and the
Backup format do not change; the engine under them, and every rule written in its dialect, does.
The Postgres migration chain cannot run on SQLite, so the move is also a forced squash (R8).

## Context

[[adr-0013]] chose PostgreSQL and rejected SQLite for three reasons, re-tested here against the code:

| 0013's reason against SQLite | What the code shows |
|---|---|
| JSON support weaker than JSONB | 7 `jsonb` columns, all on `monthly_reports`, read and written as opaque `[]byte`; **no** JSON operator or function in any of the 264 queries. The one in-SQL JSON use is Restore's `json_populate_recordset` (R7) |
| No real `DECIMAL` | **No SQL-side arithmetic exists** (R1); sums and ratios are `shopspring/decimal` in Go |
| Single writer conflicts with [[adr-0005]]'s tenancy | Tenancy is a `household_id` filter in every query, not a connection or schema. A Household writes at the pace of a monthly ritual; serialising Households' writes is a stated cost, not a load problem |

SQLite has the **partial indexes** 0013 valued (30 of the chain's 36 indexes). The Row-Level Security
0013 kept "available later" was deferred in [[adr-0005]] and never adopted; SQLite has none, so that
optional layer goes away.

The maintainer's reasons: **a self-hosted Household should run the app, not the app and a database
server** (no `POSTGRES_*` credentials, `pg_isready` or `postgres_data` volume, [[adr-0037]]); **Neon
leaves with `preview`** ([[adr-0049]]'s 2026-12-23 amendment left `demo` as its last user); **`make
check` should not need Docker** (the Go suite's one Docker dependency is the `testcontainers-go`
Postgres, [[adr-0021]]; port-grid role 9, `16719`, is freed); and **one stack across the siblings**,
Afloat and Uruni, which already run `modernc.org/sqlite` (this ADR copies what applies and names each
departure). Footprint is an expectation, not a measurement; the first SQLite release measures it.

**Unchanged:** `household_id` tenancy in SQL; the error envelope ([[adr-0027]]); decimals as strings
on the wire ([[adr-0011]]); soft-delete ([[adr-0007]]); the Backup's `format_version` (6,
`backend/internal/backup/format.go`) and section order ([[adr-0036]]); the nightly demo reset
([[adr-0041]]); the upgrade contract ([[adr-0033]]). No `CONTEXT.md` change.

## Decision

### R0. SQLite only; no dual-engine support; Neon retired

Through `0.x` Balances is SQLite-only: no `DATABASE_URL`, no dialect abstraction, nothing written to
be portable, no second engine in CI. Postgres returns only through a superseding ADR with real demand
behind it; the sanctioned way off SQLite is the Backup ([[adr-0036]]). A portable schema was weighed
and rejected: sqlc generates per engine, goose migrations do not port, and nothing in `make check`
would run the second engine, so the promise would never be verified.

### R1. Decimal storage — the key fork, and the maintainer's decision

Balances has 67 numeric columns: 56 `numeric(20,4)` (money), 8 `numeric(20,8)` (quantities, FX rates),
1 `numeric(5,4)` (gold purity), 2 `numeric(9,4)` (inflation); 42 are materialised figures on
`monthly_reports`. SQLite has no exact decimal type, and `NUMERIC` affinity or `REAL` are floats
([[adr-0011]], [[adr-0036]]'s "decimals are strings" rider). The two exact options:

| | **(a) Canonical `TEXT` decimal string** | **(b) Scaled `INTEGER`** (Afloat, Uruni) |
|---|---|---|
| Stored as | `'1500000.5'`: plain digits, no exponent, no `+`, no trailing zeros — `decimal.Decimal.String()`, what its `MarshalJSON` already writes | `value × 10^scale` in an `int64`: scale 4 for the (20,4), (9,4), (5,4) columns, 8 for (20,8) |
| Range | Unchanged: 16 integer digits at 4 decimals, 12 at 8 | `int64` tops out at 922,337,203,685,477.5807 (scale 4) and 92,233,720,368.54775807 (scale 8): **14 and 10 integer digits are the widest that always fit**, two below today's columns |
| SQL `SUM`, compare, `ORDER BY` | Cannot (`'10' < '9'`) | Can |
| Restore (R7) | The decoded string is bound as it is | 67 columns parsed and scaled |
| Wire, frontend, Backup | Unchanged | Input patterns narrow; a v6 Backup holding a 15- or 16-digit amount (valid today) would refuse to Restore — destructive by [[adr-0036]]'s own rule |

**Evidence**, from the 264 queries in 31 files:

- **No SQL-side arithmetic, `SUM`, `AVG`, comparison, `ORDER BY`, `GROUP BY` or index on any of the 67
  columns.** They appear only in select lists, `INSERT`/`UPDATE` assignments and `EXCLUDED.*` in
  upserts; the single expression is `COALESCE(ls.amount, 0)::numeric` on four lines of `tags.sql`.
  `MAX`/`GREATEST` (12 operands in `MaxReportInputUpdatedAt`) are over `updated_at`, never money.
- Only two constraints compare a number: `income.amount > 0` and `gold_details.purity` in `(0, 1]`.
  Under (a) each becomes a sign test behind a `GLOB` shape `CHECK` (`CAST(x AS REAL) > 0`, never
  arithmetic) or a Go rule; slice 1 chooses.
- `VALUE_OUT_OF_RANGE` (INV-CONTRACT-06) is today the *database's* `numeric` overflow, SQLSTATE
  `22003`, mapped in `httperr.WriteRepo`; there is no application-side range check. On SQLite neither
  option has a column to refuse it, so a repo-owned decimal type per precision shape does: it
  quantises half away from zero (as `NUMERIC` did) and refuses past the precision. That cost is
  **common to both options** and does not discriminate.
- So (b) buys SQL-side arithmetic the code does not use, at the price of a contract cap, a conversion
  on every column at Restore and a v6-compatibility hole.

**Recommendation: (a)** — the maintainer's to overrule. The ADR is written so that slice 1 is the only
slice that changes under (b) (it would carry the cap and the contract change). A guard test fails on
`SUM(`, `AVG(` or an `ORDER BY` on a decimal column in `backend/queries/`, so (a)'s premise cannot rot
silently; a query that needs one is the signal to revisit R1.

### R2. The application's clock replaces `now()`; Go supplies ids

The database's clock is never asked. **113 clock reads in executable SQL** (105 `now()` across 21
query files, 8 `CURRENT_DATE`, all `tags.sql`), **38 `DEFAULT now()`** in the chain (32 baseline, 6
later) and `SELECT now()` in `/healthz` go: every `INSERT` and `UPDATE` that sets an instant is given
it, `to_timestamp(0)` in `MaxReportInputUpdatedAt` becomes a constant, `CURRENT_DATE` becomes a
Go-supplied month start. A test can fake the app's clock; SQLite's cannot be.

**One clock reading per unit of work, shared by every statement in it, is load-bearing.** Five
queries un-cascade a soft-delete by `s.deleted_at = p.deleted_at` (the four snapshot tables and
`investment_transactions`): they find a parent's children by the identical instant Postgres'
transaction-scoped `now()` gave every row of a cascade. A reading per statement would silently break
the Undo of a Position delete. The cascade-undo tests ([[adr-0058]]) are the oracle and run on
Postgres first (slice 2). The report staleness watermark ([[adr-0006]]) and session expiry compare
instants as strings, which R3's fixed-width form makes correct.

The 17 `gen_random_uuid()` column defaults go with it: ids are generated in Go (`uuid.New()`, the
same v4) and each of the 34 `INSERT` statements that relies on the default supplies one.

### R3. `STRICT` tables; `TEXT` for ids, dates and instants

Every table is `STRICT` (SQLite 3.37 or later; a test asserts the bundled version). `STRICT` forbids
the declared types `UUID`, `BOOLEAN`, `DATE`, `TIMESTAMP` and `NUMERIC`, so each column says what it
stores and sqlc is told the Go type per column (`sqlc.yaml` overrides).

| Postgres (columns) | SQLite `STRICT` | Go type |
|---|---|---|
| `uuid` (about 90) | `TEXT`, lowercase canonical 36 characters; `CHECK` on each primary key (every other uuid column is a foreign key to one, bar the onboarding handshake's `hint_invitation_id`) | `uuid.UUID` (already `Scan`/`Value` over text) |
| `numeric` (67) | `TEXT`, canonical decimal (R1), `CHECK` on shape | repo-owned decimal types wrapping `decimal.Decimal` |
| `date` (24) | `TEXT 'YYYY-MM-DD'`, `CHECK (date(x) IS NOT NULL AND date(x) = x)`; `year_month` stays first-of-month | repo-owned `Date` |
| `timestamptz` (59) | `TEXT`, UTC, fixed width to the microsecond, `YYYY-MM-DDTHH:MM:SS.ffffffZ`: string order is time order | repo-owned `Instant` |
| `boolean` (1) | `INTEGER`, `CHECK (x IN (0, 1))` | `bool` |
| `jsonb` (7) | `TEXT`, `CHECK (json_valid(x))`; defaults `'{}'`/`'[]'` stay strings | `[]byte` (unchanged) |
| `= ANY (ARRAY[...])` enum `CHECK`s (47), `date_trunc` in 4 `CHECK`s (00003), `char_length` in 1 | `IN (...)`, `date(x, 'start of month')`, `length()` | — |

Instants keep Postgres' microsecond precision, so restoring a v6 Backup truncates nothing (the
siblings use milliseconds; P5). `Date` and `Instant` exist because `database/sql` cannot scan text
into `time.Time` and `STRICT` forbids the declared types that make a driver do it. **Their JSON forms
reproduce what v6 files already carry**; the golden fixtures (INV-BACKUP-11) prove no `format_version`
bump is needed. The schema, queries and Go SQL contain no enums, sequences, triggers, functions,
extensions, advisory locks, `FOR UPDATE`, `SERIALIZABLE` transactions or array columns.

### R4. Driver, handle, pragmas, concurrency

- **`modernc.org/sqlite` through `database/sql`, `CGO_ENABLED=0`:** the Dockerfile builds a
  `distroless/static` image and cross-compiles `amd64` and `arm64` without emulation, which
  `mattn/go-sqlite3` (cgo) would break. `modernc.org/libc` moves with it: one group in
  `.github/dependabot.yml`, and a test that the pair has not drifted. `make licenses` is rerun.
- **sqlc** `engine: sqlite`, `sql_package: database/sql`, schema still `internal/migrations`. Two
  silent traps known from the siblings: query files must be **pure ASCII** (the SQLite engine slices
  source by bytes but measures in runes, so a non-ASCII character chops a byte off a statement with
  a green build; **23 of 31 query files carry 88 non-ASCII lines today**, in comments; a guard test
  and the clean-up land with the port) and every aggregate is cast (sqlc has been seen to emit
  `interface{}` for one; the spike confirms for `MAX`).
- **goose** stays ([[adr-0019]]), dialect `sqlite3`, same `balances migrate` surface. `pgx`,
  `pgconn`, `pgxpool` and `testcontainers-go` leave `go.mod`. **82 Go files import pgx** (45 non-test
  outside `internal/db`, 9 generated, 28 tests); the sweep is mechanical (slice 3): `pgxpool` (39
  files) and `pgx.Tx` to `*sql.DB`/`*sql.Tx`, `pgx.ErrNoRows` (107 non-test uses) to `sql.ErrNoRows`,
  `pgtype.Timestamptz` (59 model fields, 14 non-test files) to `Instant`.
- **One connection, one writer:** `SetMaxOpenConns(1)`, every write transaction `BEGIN IMMEDIATE`
  (`_txlock=immediate` in the DSN, proved by a test that a second connection is refused at its own
  `BEGIN`). The cost: a function holding a transaction owns the only connection, so a call inside it
  that goes to the pool waits on a connection its own caller holds and **nothing fails; the request
  hangs**. **28 non-test files open transactions**; a context-marking guard around the pool-bound
  `Queries` (Uruni's `txguard`) makes the mistake fail fast in tests.
- **Pragmas on every connection, through the DSN:** `journal_mode(WAL)`, `busy_timeout(5000)`,
  `foreign_keys(ON)`, `synchronous(FULL)`. `foreign_keys` is **off by default, per connection**, and
  the chain's foreign keys and two `ON DELETE CASCADE` rules (`local_credentials`,
  `password_reset_tokens`) mean nothing without it, so a test reads it back. `FULL` over the
  siblings' `NORMAL`: under WAL `NORMAL` can lose the last commits to a power loss, and `FULL`'s
  `fsync` is unnoticeable at a few writes a month (P5).
- **A second process on the file** (`balances reset-password`, `session-token`, `seed-e2e`) is not
  serialised by the pool; WAL and `busy_timeout` cover it.
- **Config:** `DATABASE_URL` becomes `DATABASE_PATH` (default `/data/balances.db`; P7);
  `DB_MAX_CONNS` and `DB_STATEMENT_TIMEOUT` (#360) retire; an unwritable directory is refused at boot.
- **Tests:** each test gets its own migrated SQLite file (a migrated template copied per test if
  goose each time is slow), replacing truncate-between ([[adr-0021]]); no Docker; `t.Parallel`
  becomes possible. **94 test files** use `testutil`, **31** carry raw SQL, 28 import pgx.

### R5. Postgres-only SQL, construct by construct

Counts are executable lines in `backend/queries/` (264 queries, 31 files) unless stated.

| Construct | Count | Rewrite |
|---|---|---|
| `now()`, `CURRENT_DATE`, `DEFAULT now()`, `gen_random_uuid()` | 105, 8, 38 (chain), 17 (chain) | R2: parameters from Go; no defaults |
| `= ANY($n::uuid[])` | 27 in 14 files | `sqlc.slice` (`IN (?,?,...)`); an empty slice matches nothing, as an empty array did; the variable limit is far above a Household's position count |
| `date_trunc('month', x)::date` | 16 in 2 files | `date(x, 'start of month')` |
| `DISTINCT ON (k)` | 10 queries in 5 files (latest Snapshot per Position, latest Invitation per Household) | `ROW_NUMBER() OVER (PARTITION BY k ORDER BY ...) = 1` in a subselect |
| `LEFT JOIN LATERAL (... ORDER BY year_month DESC LIMIT 1)` | 4, all `ListTaggableItemsByHousehold` | correlated scalar subselects per column, or a window CTE |
| `GREATEST(...)` over 12 `MAX` operands | 1 | scalar `max(a, b, ...)` returns `NULL` if **any** operand is `NULL`, where `GREATEST` ignores them: wrap each in `COALESCE(..., epoch)` |
| `ON CONFLICT (k) WHERE deleted_at IS NULL DO UPDATE` | 4 snapshot upserts (+2 plain) | supported as written; the 4 are `WITH ... INSERT ... SELECT ... ON CONFLICT`, which needs `WHERE true` on the `SELECT` or the parser reads `ON` as a join |
| `WITH owned_x AS (...)` tenancy guards; `RETURNING` | 9; 67 | supported; the guard shape is load-bearing (`conventions.md`) and stays |
| `::type` casts | about 160 (`::date` 45, `::text` 31, `::uuid` 28, `::uuid[]` 27, `::bool` 22) | dropped; column overrides carry the Go type; a parameter with no column takes a pseudo-type `CAST` |
| `btrim(x)`; `lower()` | 10, all `import_matches.sql`; 10 (8 there, 2 `ORDER BY` in `tags.sql`) plus the `tags_household_name_live` index | `trim(x)`; SQLite's `lower` is **ASCII-only**, so two Tag names or an import match between two Position names differing only in a non-ASCII letter's case stop being equal |
| `ORDER BY` a name column | 7 queries in 6 files | Postgres' collation becomes `BINARY` (uppercase first) unless explicit; one convention (`lower(x), x` or `COLLATE NOCASE`) is pinned by tests in slice 2 (P6) |
| SQLSTATE `23505` (5 files), `23514`, `22003` | 6 non-test files | extended codes (`2067` unique, `1555` primary key, `275` check, `787` foreign key) via the driver's error `Code()` |
| Constraint-**name** matching | 2 helpers, `repo/snapshot_check.go` | SQLite carries no constraint name and message text is never matched: the as-of-in-month rule is checked in Go, the one-Snapshot-per-month rule by a read inside the same `BEGIN IMMEDIATE` transaction; the constraint stays the backstop (an unexpected hit is a 500, never a guessed `409`) |
| `json_populate_recordset`/`_record` | 24 statements, Restore | typed inserts (R7) |
| `NOT VALID` `CHECK`s; `pg_tables`, `TRUNCATE ... RESTART IDENTITY` | 5 (00003, 00004); test helper and `seed-e2e` | gone with the squash (R8); fresh file per test, `sqlite_schema` and `DELETE` |

### R6. Deployment

- **`demo` on a Fly volume.** `balances-demo` mounts one volume at `/data`
  (`DATABASE_PATH=/data/balances.db`). **Exactly one machine:** a volume attaches to a single
  machine, and a second would be a second, different database. Scale-to-zero stays valid. Fly takes
  daily volume snapshots and keeps five days by default (1 to 60 configurable); a `fly volumes
  snapshots create` before a migration-bearing tag replaces the runbook's Neon branch.
- **`release_command = "migrate up"` is removed.** Fly runs it in a temporary machine with no volumes,
  so it would migrate an empty file and succeed. `serve` already applies migrations at boot, so no
  new code is needed, but a failed migration now fails the boot and its health check instead of
  blocking the rollout. [[adr-0030]] chose Fly *specifically* for `release_command` ("the deciding
  factor for a DB-backed app"); this ADR gives that up, accepted for a disposable demo. Standing in
  for it: the runbook's pre-flight `make preview` rehearsal of the release build before every tag.
- **The nightly `demo-reset` stays** ([[adr-0041]]); wipe-and-reseed runs unchanged on a file. This is
  where the ADR departs from Uruni's demo, which has no volume, rebuilds its root filesystem at each
  start and seeds an empty database at boot, so "reset" is "restart". Balances' demo depends on a
  founded Household and a reset endpoint, and a scale-to-zero machine with an empty disk would blank
  a visitor's work at every wake (*Alternatives*, P2).
- **Self-host.** `docker-compose.yml` loses `postgres`, `postgres_data` and `POSTGRES_*` and gains a
  `balances_data` volume at `/data`; [[adr-0037]]'s one-shot `migrate` service stays (its reason, a
  visible failure rather than a crash-loop on a shell-less image, is untouched). The image gains a
  `/data` owned by the nonroot user (a build stage creates it, `COPY --chown` carries it; a named
  volume is seeded from the image path, ownership included). The directory must be local: WAL needs
  shared memory a network filesystem does not give. **Open risk:** Fly's volume docs do not say who
  owns a mounted volume, so whether the nonroot user can write `/data` on Fly is proved in slice 7.
- **Neon is retired** once the demo has run one release on SQLite; `DATABASE_URL` and the `PG*`
  secrets go with it.

### R7. Data moves by the Backup — no SQL-level converter

An existing Household moves by the Backup and Restore it already has ([[adr-0036]]); no migration
script is committed and no Postgres-to-SQLite tool exists. The Backup is a logical JSON artifact,
`format_version` **6**, and **stays 6**: the engine change alters no shape. A member takes a
**full-fidelity** Backup on the old build (so the Recycle Bin and a termination's Undo survive),
stands up the new instance, signs in (founding the throwaway Household Restore replaces) and
Restores. Consequences, all existing [[adr-0036]]/[[adr-0039]] behaviour: sessions, pending
Invitations and reset tokens do not travel; every local-password member other than the restorer is
**dormant** until the founder reactivates them; Google members re-link by `sub`; a Backup is per
Household, so an instance holding several is moved one by one. `SELF-HOSTING.md` says so before
anything else about upgrading.

**Restore's load path is rewritten.** It round-trips 22 sections through
`json_populate_recordset(NULL::table, $1::json)`, which maps JSON keys to columns by name with no
column list to drift, and leans on Postgres checking foreign keys at statement end (the
self-referencing `investments.rolled_from_investment_id`, the `households`/`users` audit cycle). The
replacement is **typed inserts from the already-decoded envelope** (it embeds the generated row
structs and validation already runs on them), one `INSERT` per row in a single `BEGIN IMMEDIATE`
transaction with `defer_foreign_keys(ON)`, so row order cannot matter. Typed values also canonicalise
every instant and date on the way in, which SQL over raw JSON text could not. The cost, a column list
per table, is guarded by the round trip (Backup, Restore, Backup again must be exact, INV-BACKUP-10)
and the golden fixtures (INV-BACKUP-11). The wipe is plain `DELETE ... IN (SELECT ...)` and ports
unchanged. This lands in slice 4, on both engines, before the swap. **Proof before cutover:** a toy
Household goes through old build, Backup, new build, Restore, and its per-month report figures are
compared before and after.

### R8. The move is the pre-1.0 squash

The 18-file chain (`00001_baseline.sql`, `00002` to `00018`) is Postgres dialect and cannot run on
SQLite. It is replaced by **one hand-written SQLite `00001_baseline.sql`**: a squash forced by
dialect, not generated from a `pg_dump` as [[adr-0031]] did (its rule stands, its tool does not).
Parity with the chain is checked once by a test comparing table, column and nullability inventories;
the Postgres-side extraction is a throwaway and is not committed. **Every persistent database is
dropped and recreated** (a developer's, the demo's, a self-hoster's) and `goose_db_version` starts
at 1. [[adr-0033]] allows it: only `production` is non-resettable, none exists, `0.x` promises
nothing, and the data survives by R7. It does **not** spend the last in-repo squash that
[[adr-0033]] reserves for right before the first production tag; that one stays available. After
first production the chain is append-only, with one new SQLite cost: widening an enum `CHECK` (as
00012 and 00016 did) is a table rebuild, not an `ALTER` (P4).

### R9. Off-site backups (#352) become required

#352 was filed around a weekly `pg_dump -Fc` to off-vendor storage and Neon's day-scale,
vendor-coupled recovery window, as a gap to close before a real production tier. Both premises go.
It is now required because:

1. **Every safety net is Postgres-shaped and goes:** Neon's recovery window, the runbook's Neon
   restore-point branch, `SELF-HOSTING.md`'s `pg_dump` recipe.
2. **The whole database is one file on one disk** (on Fly one volume on one host, platform snapshots
   kept five days by default; on a self-host the operator's disk). A wrong wipe or a lost volume has
   nothing behind it.
3. **A live copy of a WAL file is not a backup** (`-wal`, `-shm`, torn pages) and the distroless
   image has no `sqlite3`, so an online-safe snapshot must live in the binary. The in-app Backup is
   per Household and needs a signed-in session, so a cron cannot drive it.
4. **The move itself rests on the Backup** (R7), as will the next squash or format bump.

#352 is re-scoped from `pg_dump` to an online-safe SQLite snapshot, an off-site copy and a rehearsed
Restore drill. The demo is exempt (disposable, reset nightly). What it gates, and whether an interim
stop-and-copy recipe suffices for the first tag, is P3; the destination stays the maintainer's.

## What it supersedes

A superseded ADR keeps its body. A pointer or amendment is added **in the slice PR that makes each
statement false**, not now, so nothing is silently rewritten while this ADR is Proposed.

- **[[adr-0013]]**, as to the engine, in full; Docker packaging stands.
- **[[adr-0018]]**, in part: pgx and its native API, the `postgresql` engine, the JSONB and
  `pg_catalog.numeric` mapping. **Stands:** no ORM, sqlc and why, `backend/queries/`, committed
  generated code, repositories own tenancy.
- **[[adr-0019]]**, in part: the `postgres` dialect and migrate-on-deploy via `release_command`.
  **Stands:** goose, embedded files, the `balances migrate` surface.
- **[[adr-0021]]**, in part: `testcontainers-go`, the shared container, truncate-between, "needs
  Docker", sequential tests. **Stands:** a real database never fakes, tenancy leak tests.
- **[[adr-0030]]**, in part: PostgreSQL on Neon, and `release_command` as Fly's deciding reason.
  **[[adr-0031]]:** the `pg_dump` procedure. **[[adr-0037]]**, in part: the `postgres` service, volume
  and variables. **[[adr-0012]]:** `jsonb` becomes `TEXT` JSON; the layout stands.
- **[[adr-0011]]** is **amended**, not superseded: the column *types* (R1). The precision contract
  (4 and 8 decimals, half-up at display, one explicit rounding of a derived product) stands, now
  enforced by the Go type rather than the column.
- **[[adr-0059]]**'s role 9 (`16719`, host Postgres) is freed when Postgres leaves the dev stack.

## Consequences

- **Backup is worse than `pg_dump` in one respect until #352 lands:** a copy of a running database is
  not a backup; the interim recipe is stop, copy `.db`, `-wal` and `-shm`, start.
- **Two Households' writes serialise** through one connection; stated so `SetMaxOpenConns(1)` is a
  decision on the page and not a surprise. A separate read pool is not proposed (a read inside a
  write transaction would not see its own rows); revisit only on a measured stall (P8).
- **A migration failure no longer blocks a Fly rollout** (R6). The nightly upgrade-contract job
  (`scripts/upgrade-contract.sh`) cannot build a Postgres-era previous tag against SQLite; it is
  guarded off until the first SQLite tag exists, then its baseline moves.
- **The database no longer enforces number range or scale;** the Go decimal type does (R1), and the
  two numeric `CHECK`s are re-expressed. Hand-written SQL in a `sqlite3` shell can store what the app
  would refuse; `STRICT` and the shape `CHECK`s are the net. No Row-Level Security layer is ever
  available behind [[adr-0005]]. Ordering and case-folding differences are user-visible until pinned
  (R5). Enum-widening migrations after first production are table rebuilds (R8).
- **Risks:** *same-instant cascade equality* (R2; mitigated by one reading per unit of work and the
  oracle on both engines); *self-deadlock on the one connection* (R4; a hang, not an error; the
  guard); *sqlc on SQLite is less exercised* (windows, `sqlc.slice`, `INSERT ... SELECT ... ON
  CONFLICT`; slice 0 proves the hardest three first); *Fly volume ownership, and a brief gap per
  deploy* since the machine is replaced in place (R6); *the cutover loses non-Backup state* (R7).
- **`make check` and the Go suite need no Docker;** CI drops `services: postgres` from the end-to-end
  and upgrade jobs. THIRD-PARTY-NOTICES gains the `modernc.org/*` tree.
- **Docs rewritten in the slice that falsifies each:** `conventions.md` (decimals, transaction
  wrapping, `pgxpool.Tx.Rollback`, baseline-CHECK rules), `dev.md`, `release.md`, `SELF-HOSTING.md`,
  `architecture.md`, and the invariants naming Postgres (INV-CONTRACT-06, the `pgtype.Numeric` note).

## Alternatives considered

- **Keep PostgreSQL.** The status quo, with real arguments: server-side numeric types, row locks,
  `pg_dump`, headroom for load Balances does not have. Rejected on the maintainer's reasons; the cost
  of leaving is counted in R4 and R5.
- **Scaled-`INTEGER` decimals** (R1 option b): the siblings' choice, right where SQL sums money.
  Balances does none, so it buys nothing and costs a contract cap. **`NUMERIC`/`REAL` money:** floats.
- **`mattn/go-sqlite3`:** needs cgo; breaks the static multi-arch image. **`ncruces/go-sqlite3`**
  (SQLite as WebAssembly under `wazero`): cgo-free and credible; not rejected on a defect, but
  unproven here, a second runtime in the binary, and the siblings run `modernc` in production. The
  driver sits behind `database/sql`, so a later swap is contained.
- **Demo without a volume** (Uruni's shape: ephemeral root filesystem, boot-time seed, reset by
  restart). No volume to snapshot, but new boot-seed code in the product, a retired `demo-reset`
  workflow ([[adr-0041]]) and a blank demo on every scale-to-zero wake (P2).
- **Dropping the enum `CHECK`s** to avoid table rebuilds. The `oneof` validators duplicate them, but
  the database check is the second layer `conventions.md` relies on (P4).

## Rollout

Tracer-bullet order, each slice its own PR and each leaving `main` releasable on Postgres until the
swap. Decimal storage is first because it is the one decision touching the wire, the Backup and 67
columns, and settling it on the old engine gives an oracle. A proposal, not filed work.

0. **Spike, nothing merged:** sqlc 1.31.x plus `modernc` on the three hardest queries (the CTE-fed
   upsert, a `DISTINCT ON` window rewrite, a `LATERAL` rewrite), the `STRICT`/`CHECK` forms, the
   pragma read-backs, `_txlock=immediate`. Findings are appended here.
1. **Decimal storage on Postgres:** the decimal types and canonical form, `VALUE_OUT_OF_RANGE` raised
   from Go instead of `22003`, the [[adr-0011]] amendment, the guard test. Under (b) it carries the
   cap and the frontend change instead.
2. **Portable SQL on Postgres:** clock and `CURRENT_DATE` as parameters, Go-supplied ids, `healthz`,
   one reading per unit of work, the cascade-undo oracle, the ordering and `lower()` convention.
3. **`database/sql` on Postgres:** sqlc `sql_package` to `database/sql` (pgx's stdlib driver), `Date`
   and `Instant`, `sql.ErrNoRows`, error classification and the two pre-checks; the 82-file sweep.
4. **Restore and wipe without `json_populate_recordset`** (R7), on both engines.
5. **The swap:** SQLite baseline, sqlc `sqlite`, the R5 rewrites, `modernc`, pragmas, `BEGIN
   IMMEDIATE` and the guard, `DATABASE_PATH`, test harness, `/healthz`, the CLI commands.
6. **Dev loop and CI, merged with slice 5 as a pair** (neither goes green alone): `Makefile` and
   `dev.md` (`make up` keeps only Mailpit), the end-to-end seed's path guard in place of the
   `balances_e2e` name, the upgrade-contract guard, `ci.yml`, Dependabot group, port role 9,
   `conventions.md`, invariant wording.
7. **Image, Fly, compose:** `Dockerfile` `/data`, `fly.toml` (volume, no `release_command`, one
   machine), `docker-compose.yml`, `SELF-HOSTING.md` (Backup-first upgrade, interim recipe),
   `release.md` (volume snapshot for the Neon branch); the nonroot volume write is proved here.
8. **Off-site backup** (#352, re-scoped: R9).
9. **Cutover:** the toy-Household round trip, a `make preview` rehearsal, the demo volume, deploy and
   `/healthz` verification, Neon retired by the maintainer, this ADR accepted and its supersession
   pointers added. The tag is a minor bump (`0.x`, [[adr-0033]]) whose notes lead with Backup first.

No tag is cut between slices 5 and 7.

## Points for the maintainer

Each carries a proposed answer; none is ruled.

- **P1. Decimal storage (R1):** `TEXT` (recommended) or scaled `INTEGER`.
- **P2. Demo persistence (R6):** a Fly volume (proposed) or Uruni's volume-less boot-seed. Uruni's demo
  ADR says "No Fly volume", so "like Uruni" and "on a volume" are two different shapes.
- **P3. What #352 gates (R9):** the release that ships the swap, with the interim recipe standing in
  until the automation lands, or the swap's first tag waits for it.
- **P4. Enum `CHECK`s:** kept and widened by table rebuild after first production (proposed), or
  dropped in favour of the Go validators.
- **P5. Instant precision and durability:** microsecond and `synchronous(FULL)` (proposed), against
  the siblings' millisecond and `NORMAL`.
- **P6. Name ordering:** one explicit convention for user-visible lists (`lower(x), x` or `COLLATE
  NOCASE`), and whether non-ASCII case-folding matters to any Household.
- **P7. Config name:** `DATABASE_PATH`, default `/data/balances.db`.
- **P8. A read pool:** not proposed.
- **P9. Version and Neon:** which tag carries the swap, and when Neon is deleted.
