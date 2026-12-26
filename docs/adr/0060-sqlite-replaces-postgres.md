# SQLite replaces PostgreSQL

**Status:** Accepted (2026-12-24) by the maintainer. Proposed 2026-12-23 and revised 2026-12-24 for
the maintainer's rulings and the grill's findings on #1063. Every point the first draft left open (P1
to P9) is ruled and written into the Decision, and so are the four smaller questions the revision
raised (Q1 to Q4) and the env-var prefix (R10) (*Rulings of 2026-12-24*). Until each slice lands, the
ADRs in *What it supersedes* describe the code as it is. Counts are by grep of
`backend/queries/`, `backend/internal/migrations/` and the Go tree on `main` at `c89338d`.

Balances' store becomes one SQLite file the app owns, opened through the pure-Go `modernc.org/sqlite`
driver behind `database/sql`. A self-hosted stack is the app (plus Caddy, if wanted); `demo` is the
app on one Fly machine that seeds itself at boot and restarts hourly; Neon is retired. Household
tenancy, the wire contract, the domain and the Backup's shape do not change; the engine under them,
and every rule written in its dialect, does. The Postgres migration chain cannot run on SQLite, so
the move is also a forced squash (R8). The swap ships in its own milestone, **M11 — SQLite**, first
tag `v0.11.0-alpha.1`, after M10 has shipped `v0.10.0` on Postgres (M9 was skipped to realign
milestone and minor version, #1067).

## Context

[ADR-0013](0013-postgresql-with-docker-portability-hosting-deferred.md) chose PostgreSQL and rejected SQLite for three reasons, re-tested here against the code:

| 0013's reason against SQLite | What the code shows |
|---|---|
| JSON support weaker than JSONB | 7 `jsonb` columns, all on `monthly_reports`, read and written as opaque `[]byte`; **no** JSON operator or function in any of the 264 queries. The one in-SQL JSON use is Restore's `json_populate_recordset` (R7) |
| No real `DECIMAL` | **No SQL-side arithmetic exists**; sums and ratios are `shopspring/decimal` in Go. The columns hold exact scaled integers (R1) |
| Single writer conflicts with [ADR-0005](0005-single-db-row-level-multi-tenancy.md)'s tenancy | Tenancy is a `household_id` filter in every query, not a connection or schema. A Household writes at the pace of a monthly ritual; serialising Households' writes is a stated cost, not a load problem |

SQLite has the **partial indexes** 0013 valued (30 of the chain's 36 indexes). The Row-Level Security
0013 kept "available later" was deferred in [ADR-0005](0005-single-db-row-level-multi-tenancy.md) and never adopted; SQLite has none, so that
optional layer goes away.

The maintainer's reasons: **a self-hosted Household should run the app, not the app and a database
server** (no `POSTGRES_*` credentials, `pg_isready` or `postgres_data` volume, [ADR-0037](0037-self-hostable-docker-compose-stack.md)); **Neon
leaves with `preview`** ([ADR-0049](0049-decouple-deployment-target-from-release-maturity.md)'s 2026-12-23 amendment left `demo` as its last user); **`make
check` should not need Docker** (the Go suite's one Docker dependency is the `testcontainers-go`
Postgres, [ADR-0021](0021-testing-strategy.md); port-grid role 9, `16719`, is freed); and **one stack across the siblings**,
Afloat and Uruni, which already run `modernc.org/sqlite` (this ADR copies what applies and names each
departure; the sources are Afloat's ADR-0006 and Uruni ADR-004, ADR-024 and ADR-045). Footprint is an
expectation, not a measurement; the first SQLite release measures it.

**Unchanged:** `household_id` tenancy in SQL; the error envelope ([ADR-0027](0027-backend-error-code-envelope.md)); decimals as strings
on the wire and in the Backup ([ADR-0011](0011-decimal-precision-for-amounts-quantities-and-fx-rates.md)); soft-delete ([ADR-0007](0007-soft-delete-for-domain-mutations.md)); the Backup's section order
and shape ([ADR-0036](0036-comprehensive-household-backup-and-restore.md); whether its `format_version` moves is #1065's, R7); the upgrade contract
([ADR-0033](0033-versioning-the-upgrade-contract-and-migration-immutability.md)). **`CONTEXT.md` gains one term**, *Database copy* (R9), with a line under *Flagged
ambiguities*; its one citation of a migration file (`00004`) now names the constraint instead, since
the squash (R8) replaces the chain. Nothing else in the glossary changes.

## Decision

Each ruling below is the maintainer's of 2026-12-24 unless it says otherwise.

### R0. SQLite only; no dual-engine support; Neon retired

Through `0.x` Balances is SQLite-only: no dialect abstraction, nothing written to be portable, no
second engine in CI. Postgres returns only through a superseding ADR with real demand behind it; the
sanctioned way off SQLite is the Backup ([ADR-0036](0036-comprehensive-household-backup-and-restore.md)). A portable schema was weighed and rejected:
sqlc generates per engine, goose migrations do not port, and nothing in `make check` would run the
second engine, so the promise would never be verified. `DATABASE_URL` is not merely unused: a build
that finds it set refuses to start (R4).

### R1. Decimals are scaled `INTEGER`, Afloat-style

Balances has 67 numeric columns: 56 `numeric(20,4)` (money), 8 `numeric(20,8)` (2 `quantity`, the FX
`rate`, and 5 percentage rates: `coupon_rate`, two `interest_rate`, `annual_appreciation_rate`,
`annual_depreciation_rate`), 1 `numeric(5,4)` (`gold_details.purity`) and 2 `numeric(9,4)`
(`inflation_rates.rate`, `households.assumed_annual_inflation`); 42 are materialised figures on
`monthly_reports`. SQLite has no exact decimal type, and `NUMERIC` affinity or `REAL` are floats
([ADR-0011](0011-decimal-precision-for-amounts-quantities-and-fx-rates.md), [ADR-0036](0036-comprehensive-household-backup-and-restore.md)'s "decimals are strings" rider). **Ruled:** every one of them is an
`INTEGER` holding `value × 10^scale`, as in Afloat's ADR-0006, with `STRICT` refusing a fraction or
text in the column (a float can never be stored).

| Scale | Columns | Range `CHECK` (stored integer) |
|---|---|---|
| 10^4 | the 56 `numeric(20,4)` money columns, **except** the 42 on `monthly_reports` | 12 integer digits, ±9,999,999,999,999,999 |
| 10^4 | the 42 materialised `monthly_reports` figures | 14 integer digits, ±999,999,999,999,999,999 (the widest that always fits `int64`) |
| 10^4 | `inflation_rates.rate`, `households.assumed_annual_inflation` (`numeric(9,4)`) | 5 integer digits, ±999,999,999 |
| 10^4 | `gold_details.purity` (`numeric(5,4)`) | the existing rule: `0 < x <= 1`, stored `1` to `10000` |
| 10^8 | the 8 `numeric(20,8)` columns | 10 integer digits, ±999,999,999,999,999,999 (the widest that always fits) |

Every column gets its own range `CHECK` (the money columns' two tiers are the same type with two
ranges). Ranges are written `x BETWEEN lo AND hi`, never `abs(x) <= n`: `abs()` of the smallest
`int64` raises *integer overflow* before the `CHECK` runs (Afloat's ADR-0006, slice 4 findings). The
two existing numeric rules carry over as plain integer tests: `income.amount > 0`, and purity above.

- **One Go type per scale** (a scale-4 and a scale-8 type, named in slice 1), wired to the columns by
  `sqlc.yaml` overrides and converting to and from `shopspring/decimal` at the edge. All arithmetic
  stays `shopspring/decimal` in Go; the types only quantise on the way in (half away from zero, as
  `NUMERIC` did) and refuse what does not fit.
- **Contract.** Decimals stay strings on the wire and in the Backup, so the frontend's value format
  does not move. What moves is the *input* range: from 16 and 12 integer digits to 12 and 10. The
  OpenAPI input patterns, the validators and the frontend's input check narrow together in slice 1,
  which runs on Postgres first so the old engine is the oracle. A user can only ever produce
  `VALUE_OUT_OF_RANGE` (422, INV-CONTRACT-06), never a `CHECK`-failure 500; which layer answers a value
  between the input cap and a column's range is slice 1's to pin. Today `VALUE_OUT_OF_RANGE` is the
  *database's* `numeric` overflow, SQLSTATE `22003`, mapped in `httperr.WriteRepo` with no
  application-side range check; after this it is raised from Go.
- **Restore.** A v6 Backup holds decimal strings. Each of the 67 columns is parsed and scaled on
  Restore; a value outside the column's range, or with more decimals than its scale, is **refused with
  an error naming the section and field, never truncated or rounded**. The check runs with the rest of
  the envelope's validation, before any wipe, so a refused Restore changes nothing. A valid-today 13- to
  16-digit amount in an old file is the case this exists for.
- **Materialised figures.** The 42 `monthly_reports` columns are sums of capped inputs, so a Household
  can exceed 12 digits by holding several Positions near the cap. They take the widest range `int64`
  holds, which leaves headroom for 100 terms at the input cap. A sum that still overflows fails that
  report's regeneration with nothing stored (a `500` for that Household's reports, never a wrapped or
  rounded figure), pinned by a test; it takes deliberate input at the cap and clears when it is edited.
  Afloat's ADR-0006 (P3) accepts the same shape.
- **What integer storage needs in place of a text guard.** (1) A round-trip test per scale: decimal to
  stored integer to decimal is exact, half-away-from-zero quantising, refusal one past each range and
  one past the scale. (2) A schema test that every scaled column has a range `CHECK` and that each
  accepts its boundary and refuses boundary-plus-one, both signs. (3) The only `int64` arithmetic is
  the conversion's multiply by `10^scale`, written overflow-checked; no other Go code touches the
  stored integers. (4) **SQL does not multiply or divide scaled columns** (the product's scale is no
  column's): products, ratios and FX conversion stay in Go. Comparison and `ORDER BY` on one column are
  fine, and a SQL `SUM` is allowed but raises *integer overflow* past `int64`, an error and never a
  wrap. No query does any of this today (the evidence of the first draft stands: no `SUM`, `AVG`,
  comparison, `ORDER BY`, `GROUP BY` or index on any of the 67 columns; the one expression is
  `COALESCE(ls.amount, 0)::numeric` on four lines of `tags.sql`; `MAX`/`GREATEST` are over `updated_at`,
  never money), so (4) goes in `conventions.md`, not behind a guard test.

Canonical `TEXT` was weighed and rejected (*Alternatives*).

### R2. The application's clock replaces `now()`; Go supplies ids

The database's clock is never asked. **113 clock reads in executable SQL** (105 `now()` across 21
query files, 8 `CURRENT_DATE`, all `tags.sql`), **38 `DEFAULT now()`** in the chain (32 baseline, 6
later) and `SELECT now()` in `/healthz` go: every `INSERT` and `UPDATE` that sets an instant is given
it, `to_timestamp(0)` in `MaxReportInputUpdatedAt` becomes a constant, and `CURRENT_DATE` becomes a
Go-supplied month start. **That month start is computed in the requesting User's `time_zone`**
(`CONTEXT.md`, *User*), through the same `MonthlyReportRepo.currentMonth` the reports already use
(`monthly_reports.go:456`); Postgres' `CURRENT_DATE` is the *database session's* zone, so near a month
boundary the answer can change for a few hours by design, and a test with a fake clock on the
boundary pins it. A test can fake the app's clock; SQLite's cannot be.

**One clock reading per unit of work, shared by every statement in it, is load-bearing, in two
places.** (1) Five queries un-cascade a soft-delete by `s.deleted_at = p.deleted_at` (the four
snapshot tables and `investment_transactions`): they find a parent's children by the identical instant
Postgres' transaction-scoped `now()` gave every row of a cascade. (2) `repo/undo.go`'s `archivedWith`
(`undo.go:424`) treats a displaced Snapshot as archived by a replacement only when its `deleted_at`
equals the replacement's `created_at`, the same property from the other side; the Undo of a replace
and of a move (`undo.go:478`, `:626`, `:636`) depends on it. A reading per statement would break both
silently. The mechanism is **one transaction helper** that takes the lock (`BEGIN IMMEDIATE`), *then*
reads the clock once, and hands that value to every statement in the unit. After the lock, because a
reading taken before a wait of up to `busy_timeout` would date a row earlier than one a competing
transaction committed meanwhile, and instant order must agree with commit order. The test clock
advances once per unit of work, not per call. The cascade-undo tests ([ADR-0058](0058-feedback-undo-and-recoverable-replace.md)) are the oracle and
run on Postgres first (slice 2).

**Instants are milliseconds, so equal instants are ordinary** (R3). Two consequences are fixed here.
Stable ordering comes from an `id` tie-break, never from precision: every `ORDER BY` on an instant
that lacks one gets `, id` (slice 2; 22 `ORDER BY` lines in `backend/queries/` name an instant today,
10 of them with no `id` after it). And the comparisons that read "newer than" are re-checked: the
report staleness watermark ([ADR-0006](0006-materialized-monthly-net-worth-reports.md)) regenerates only when `generated_at` is
*strictly before* the input watermark (`needsRegen`, `monthly_reports.go:237`), so a regeneration and
an input write in the same millisecond would read as fresh. Slice 2 makes equality count as stale (at
worst one extra regeneration); session expiry compares instants as strings, which R3's fixed width
makes correct and for which equality does not matter.

The 17 `gen_random_uuid()` column defaults go with it: ids are generated in Go (`uuid.New()`, the
same v4) and each of the 34 `INSERT` statements that relies on the default supplies one.

### R3. `STRICT` tables; `TEXT` for ids, dates and instants; scaled `INTEGER` for decimals

Every table is `STRICT` (SQLite 3.37 or later; a test asserts the bundled version). `STRICT` forbids
the declared types `UUID`, `BOOLEAN`, `DATE`, `TIMESTAMP` and `NUMERIC`, so each column says what it
stores and sqlc is told the Go type per column (`sqlc.yaml` overrides).

| Postgres (columns) | SQLite `STRICT` | Go type |
|---|---|---|
| `uuid` (about 90) | `TEXT`, lowercase canonical 36 characters; `CHECK` on each primary key (every other uuid column is a foreign key to one, bar the onboarding handshake's `hint_invitation_id`) | `uuid.UUID` (already `Scan`/`Value` over text) |
| `numeric` (67) | `INTEGER`, `value × 10^scale`, range `CHECK` per column (R1); `STRICT` still coerces a lossless `2.0` or `'12'` into it (slice 0), so the Go types own refusing non-integral and non-numeric input | one type per scale, wrapping `decimal.Decimal` |
| `date` (24) | `TEXT 'YYYY-MM-DD'`, `CHECK (date(x) IS NOT NULL AND date(x) = x)`, on a nullable column `CHECK (x IS NULL OR (...))` (slice 0: the bare form refuses `NULL`, and the `IS NOT NULL` leg cannot be dropped); `year_month` stays first-of-month | repo-owned `Date` |
| `timestamptz` (59) | `TEXT`, UTC, fixed width to the **millisecond**, `YYYY-MM-DDTHH:MM:SS.sssZ`: string order is time order. `CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', x) IS NOT NULL AND x = strftime('%Y-%m-%dT%H:%M:%fZ', x))`, which refuses a `+07:00` offset (it sorts wrong against `Z`), a missing fraction and an impossible date; nullable columns take the same `x IS NULL OR (...)` wrapper | repo-owned `Instant` |
| `boolean` (1) | `INTEGER`, `CHECK (x IN (0, 1))` | `bool` |
| `jsonb` (7) | `TEXT`, `CHECK (json_valid(x))`; defaults `'{}'`/`'[]'` stay strings | `[]byte` (unchanged) |
| `= ANY (ARRAY[...])` enum `CHECK`s (47), `date_trunc` in 4 `CHECK`s (00003), `char_length` in 1 | `IN (...)`, `date(x, 'start of month')`, `length()`; **every enum `CHECK` is kept** (R8) | — |

**Instants are milliseconds** (ruled; Afloat's ADR-0006 P2 uses this exact text form; Uruni ADR-024
stores unix seconds as `INTEGER`, so only Afloat matches), not Postgres' microseconds. `Instant`
**truncates** to the millisecond on write, and a v6 Backup's microseconds truncate the same way on
Restore. **Truncation starts with the swap** (ruled): on Postgres, slice 4's `Instant` normalises the
form but keeps the full precision, so the M10 alphas' Backups lose nothing. Equal instants stay equal
under truncation, so a restored displaced-Snapshot pair still satisfies `archivedWith` (R2); the only case that collapses is
two separate soft-deletes less than a millisecond apart, which no person produces. `Date` and
`Instant` exist because `database/sql` cannot scan text into `time.Time` and `STRICT` forbids the
declared types that make a driver do it. Their parsers accept any RFC 3339 offset and precision (an old
file's `+07:00` and microseconds) and normalise; what they write is one form. **Decimals marshal to the
string forms the wire and v6 files already carry**; the golden fixtures (INV-BACKUP-11) are the proof,
run in slice 1 on Postgres where today's forms are the reference. Whether the instants' new JSON form
and the lost microseconds bump `format_version` is decided under #1065 (R7), not here. The schema,
queries and Go SQL contain no enums, sequences, triggers, functions, extensions, advisory locks,
`FOR UPDATE`, `SERIALIZABLE` transactions or array columns.

### R4. Driver, handle, pragmas, concurrency, health

- **`modernc.org/sqlite` through `database/sql`, `CGO_ENABLED=0`:** the Dockerfile builds a
  `distroless/static` image and cross-compiles `amd64` and `arm64` without emulation, which
  `mattn/go-sqlite3` (cgo) would break. `modernc.org/libc` moves with it: one group in
  `.github/dependabot.yml`, and a test that the pair has not drifted. `make licenses` is rerun.
- **sqlc** `engine: sqlite`, `sql_package: database/sql`, schema still `internal/migrations`. Two
  silent traps known from the siblings: query files must be **pure ASCII** (the SQLite engine slices
  source by bytes but measures in runes, so a non-ASCII character garbles every later statement in
  the file with a green build (slice 0); **23 of 31 query files carry 88 non-ASCII lines today**, in comments; a guard test
  and the clean-up land with the port) and every aggregate is cast (sqlc has been seen to emit
  `interface{}` for one; slice 0 confirmed it for `MAX`) **and, where the set can be empty,
  `COALESCE`d or read as nullable**: a cast drops the column's type override, and a cast `MAX` over
  no rows fails to scan `NULL`. **Three query shapes are not supported by
  sqlc 1.31.1's SQLite engine at all** (the grill's finding, R5): `UPDATE ... FROM` (25 queries,
  including the snapshot and transaction tenancy guards and the cascades), `RETURNING s.*` (5) and a
  CTE-fed `INSERT ... SELECT` (9). Spellings that compile exist; slice 0 proves each against the
  matching tenancy suite before anything else is built on the claim.
- **goose** stays ([ADR-0019](0019-goose-for-migrations-embedded-in-the-app-binary.md)), dialect `sqlite3`, same `balances migrate` surface. `pgx`,
  `pgconn`, `pgxpool`, `testcontainers-go` and `lib/pq` (slice 4's generated `pq.Array`, which `sqlc.slice` replaces) leave `go.mod`. **82 Go files import pgx** (45 non-test
  outside `internal/db`, 9 generated, 28 tests); the sweep is mechanical (slice 4): `pgxpool` (39
  files) and `pgx.Tx` to `*sql.DB`/`*sql.Tx`, `pgx.ErrNoRows` (107 non-test uses) to `sql.ErrNoRows`,
  `pgtype.Timestamptz` (59 model fields, 14 non-test files) to `Instant`.
- **One connection, one writer, no read pool** (ruled): `SetMaxOpenConns(1)`, every write transaction
  `BEGIN IMMEDIATE` (`_txlock=immediate` in the DSN, proved by a test that a second connection is
  refused at its own `BEGIN`; slice 0: the refusal arrives after the full 5 s `busy_timeout`, which is
  the intended failure for a second process against a busy server, and accepted). A read pool is not added: a read inside a write transaction would not
  see its own rows, and Balances' write rate does not warrant it (Uruni ADR-004 names the same
  upgrade path if a stall is ever measured). The cost: a function holding a transaction owns the only
  connection, so a call inside it that goes to the pool waits on a connection its own caller holds and
  **nothing fails; the request hangs**. **28 non-test files open transactions**; a context-marking
  guard around the pool-bound `Queries` (Uruni's `txguard`) makes the mistake fail fast. **It stays on
  in production, not only in tests**: the failure it prevents is a hung server, and the check is one
  context lookup per call.
- **`/healthz` runs no SQL** (ruled). A probe that took the only connection would queue behind a
  Restore or any long write and miss Fly's 2-second check (`fly.toml`). It answers `200` with the
  build version when the configured path still names the file this process opened (Uruni's
  `FileIdentity` check: `os.SameFile` on the path's `stat`, which catches a file deleted or swapped
  under a running server, where SQLite would keep writing to the orphaned inode) and `503` otherwise.
  The cost, accepted: it cannot see a corrupt or locked database. The deploy workflow's check that the
  rolled-out `version` matches the tag is unchanged. **It lands with the swap (slice 6), not before**
  (ruled): on Postgres the `SELECT now()` probe is the only thing that sees a database that is down,
  and the alphas before the swap keep it.
- **Pragmas on every connection, through the DSN:** `journal_mode(WAL)`, `busy_timeout(5000)`,
  `foreign_keys(ON)`, `synchronous(FULL)` (ruled: Afloat's ADR-0006 choice; Uruni ADR-004 chose `NORMAL`
  and is asked to follow). Under WAL `NORMAL` can lose the last commits to a power loss, and a
  self-hosted instance holds real data; `FULL`'s `fsync` per commit is unnoticeable at household write
  rates. `foreign_keys` is
  **off by default, per connection**, and Restore's wipe and Erasure rely on `ON DELETE CASCADE` for
  `local_credentials` and `password_reset_tokens`, which does nothing without it. So a test reads every
  pragma back **on a connection obtained through the constructor `serve` itself uses**, not a test-only
  DSN, and `PRAGMA foreign_key_check` is asserted empty after a Restore and after a migration.
- **A second process on the file** (`balances reset-password`, `session-token`, `seed-e2e`) is not
  serialised by the pool; WAL and `busy_timeout` cover it.
- **Config:** `DATABASE_URL` becomes **`BALANCES_DATABASE_PATH`** (R10), default `/data/balances.db` in the image and
  `./balances.db` in dev (gitignored); `DB_MAX_CONNS` and `DB_STATEMENT_TIMEOUT` (#360) retire; an
  unwritable directory is refused at boot. **A build that finds `DATABASE_URL` or any `POSTGRES_*`
  variable set refuses to start** (as it does for every pre-R10 name), with an error that names the upgrade section of `SELF-HOSTING.md`.
  Otherwise an operator who runs `docker compose pull && up -d` on an old compose file (which assembles
  `DATABASE_URL` for the app and passes `.env` through `env_file`) would come up as an empty instance
  with no warning. `migrate` refuses the same way.
- **Tests:** each test gets its own migrated SQLite file (a migrated template copied per test if
  goose each time is slow), replacing truncate-between ([ADR-0021](0021-testing-strategy.md)); no Docker; `t.Parallel`
  becomes possible. **94 test files** use `testutil`, **31** carry raw SQL, 28 import pgx.

### R5. Postgres-only SQL, construct by construct

Counts are executable lines in `backend/queries/` (264 queries, 31 files) unless stated. The **slice**
column says where each rewrite lands: anything with a form that runs on both engines moves into slices
2 and 3 with Postgres as the oracle, so the swap itself is mechanical.

| Construct | Count | Rewrite | Slice |
|---|---|---|---|
| `now()`, `CURRENT_DATE`, `DEFAULT now()`, `gen_random_uuid()` | 105, 8, 38 (chain), 17 (chain) | R2: parameters from Go (month start in the User's `time_zone`); no defaults | 2 |
| `= ANY($n::uuid[])` | 27 in 14 files | **20 of the 27 carry no `household_id` filter in SQL today** (the id list is trusted from a caller that already checked ownership): each gets one in slice 3, the belt-and-suspenders rule of `conventions.md`, with the tenancy suites as oracle. At the swap it becomes `sqlc.slice` (`IN (?,?,...)`; an empty slice matches nothing, as an empty array did; the variable limit is far above a Household's position count). **Slice 0:** a `sqlc.arg` written after a `sqlc.slice` binds to the wrong value and returns wrong rows with no error, and about 10 of the 27 are written that way; the rule is every scalar parameter before the slice, or plain `?` throughout, and a guard test in slice 6 fails any query that breaks it | 3, then 6 |
| `DISTINCT ON (k)` | 10 queries in 5 files (latest Snapshot per Position, latest Invitation per Household) | `ROW_NUMBER() OVER (PARTITION BY k ORDER BY ...) = 1` in a subselect, valid on both engines | 3 |
| `LEFT JOIN LATERAL (... ORDER BY year_month DESC LIMIT 1)` | 4, all `ListTaggableItemsByHousehold` | correlated scalar subselects per column, or a window CTE, valid on both | 3 |
| `GREATEST(...)` over 12 `MAX` operands | 1 | no portable multi-argument form, and SQLite's scalar `max(a, b, ...)` returns `NULL` if **any** operand is `NULL` where `GREATEST` ignores them: return the 12 aggregates as columns and take the largest in Go, nulls ignored (slice 3 chooses) | 3 |
| `date_trunc('month', x)::date` | 16 in 2 files | the 8 on `CURRENT_DATE` go with R2; the rest become `date(x, 'start of month')` | 2, then 6 |
| `ON CONFLICT (k) WHERE deleted_at IS NULL DO UPDATE` | 4 snapshot upserts (+2 plain) | supported; the 4 are `WITH ... INSERT ... SELECT ... ON CONFLICT`, which needs `WHERE true` on the `SELECT` or the parser reads `ON` as a join | 6 |
| `UPDATE ... FROM` | 25 | **sqlc's SQLite engine rejects it** (R4), and any alias on the `UPDATE` target too. **Settled by slice 0:** an unaliased target with a table-qualified `WHERE ... id IN (SELECT ...)` guard, and a correlated `EXISTS` for the cascade restores, where the guard compares rows; recorded in `conventions.md` in slice 6. These carry the tenancy guards, so each is proved against its `*_tenancy_test.go` | 0, 6 |
| `RETURNING s.*` | 5 | rejected by sqlc; **settled by slice 0:** plain `RETURNING *` | 0, 6 |
| CTE-fed `INSERT ... SELECT` (`WITH owned_x AS (...)` tenancy guards) | 9 | rejected by sqlc in the form used; **settled by slice 0:** the guard keeps its name as a derived table, `FROM (...) AS owned_x`, so its shape (load-bearing, `conventions.md`) survives | 0, 6 |
| `RETURNING` (elsewhere) | 62 | supported | 6 |
| `::type` casts | about 160 (`::date` 45, `::text` 31, `::uuid` 28, `::uuid[]` 27, `::bool` 22) | dropped; column overrides carry the Go type; a parameter with no column takes a pseudo-type `CAST` | 6 |
| `btrim(x)`; `lower()` | 10, all `import_matches.sql`; 10 (8 there, 2 `ORDER BY` in `tags.sql`) plus the `tags_household_name_live` index | `trim(x)`; SQLite's `lower` is **ASCII-only**, so two Tag names or an import match between two Position names differing only in a non-ASCII letter's case stop being equal (accepted) | 6 |
| `ORDER BY` a name column | 7 queries in 6 files | **`ORDER BY name COLLATE NOCASE, id`** for every user-visible name list (ruled). Postgres' locale collation becomes `NOCASE` (ASCII-only case folding, otherwise byte order): non-ASCII names (`É`) sort **after** `z`, accepted. A test in slice 3 pins the order (ASCII case-insensitive, `id` tie-break, non-ASCII last) on Postgres, where it is spelt `ORDER BY lower(name) COLLATE "C", id`; slice 6 re-spells it and the same test passes unchanged | 3, then 6 |
| SQLSTATE `23505` (5 files), `23514`, `22003` | 6 non-test files | extended codes (`2067` unique, `1555` primary key, `275` check, `787` foreign key) via the driver's error `Code()`; `22003` leaves: `VALUE_OUT_OF_RANGE` is raised from Go (R1) | 4, then 6 |
| Constraint-**name** matching | 2 helpers, `repo/snapshot_check.go` | SQLite carries no constraint name and message text is never matched: the as-of-in-month rule is checked in Go, the one-Snapshot-per-month rule by a read inside the same `BEGIN IMMEDIATE` transaction; the constraint stays the backstop (an unexpected hit is a 500, never a guessed `409`) | 4 |
| `json_populate_recordset`/`_record` | 24 statements, Restore | typed inserts, two passes (R7) | 5 |
| `NOT VALID` `CHECK`s; `pg_tables`, `TRUNCATE ... RESTART IDENTITY` | 5 (00003, 00004); test helper and `seed-e2e` | gone with the squash (R8); fresh file per test, `sqlite_schema` and `DELETE` | 6 |

### R6. Deployment

- **`demo` seeds itself at boot, with no volume** (ruled; this is Uruni ADR-045, copied as closely as
  Balances' shape allows). `balances-demo` stays one machine, but **`min_machines_running = 1` with
  `auto_start_machines = true`** replaces scale-to-zero (`fly.toml` today is `0` with
  `auto_stop_machines = "stop"`): Uruni found scale-to-zero fails a live demo, because Fly's idle stop
  fires minutes after the last open connection and every start is a fresh demo, so a visitor who
  paused to read lost what they had entered. The cost is a small standing one (Uruni ADR-045 states
  it). `[[restart]] policy = "on-failure"` is added.
- **Under the existing `DEMO_MODE` setting** ([ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md); `BALANCES_DEMO_MODE` after R10), `serve`
  gains four behaviours, and with the setting unset none of them exists:
  1. **It seeds an empty database at boot**: founds the demo Household and its credentialed User and
     writes the toy history before the server listens. Today the Household is founded by hand once and
     the reset endpoint reseeds an existing one (`reset.go`: "has the demo household been founded?"),
     so the boot path founds as well and reuses the seed (`backup/demo_seed.go`).
  2. **It refuses to boot on a database that is not the demo's**: one holding a login other than the
     demo's stops `serve` with an error naming `DEMO_MODE`, so the setting cannot be turned on over a
     real Household by accident. The exact test is slice 9's.
  3. **It exits 0 after one hour of uptime**, gracefully. Under the `on-failure` policy Fly leaves a
     machine that exited 0 stopped, and the next request starts a fresh one from the image, whose
     root filesystem is rebuilt at every start (`persist_rootfs = "never"`). **No demo state outlives
     an hour.** Uruni ADR-045 records that Fly treats exit 0 as a stop and auto-starts cleanly with no
     restart loop, confirmed against its running demo; slice 9 confirms it for Balances.
  4. **It sends `X-Robots-Tag: noindex, nofollow` on every response**, as Uruni does (below).
- **This replaces the nightly demo reset and supersedes [ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md) on it** (*What it supersedes*):
  the `demo-reset` workflow, `POST /api/admin/demo-reset`, `DEMO_RESET_TOKEN` and its boot-time
  requirement (`config.go:155`) go, and so does the repo secret. [ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md) rejected an in-process
  reset because it "couples reset timing to process uptime"; that coupling is now the point, as in
  Uruni (no state may outlive an hour). What stands from [ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md): one shared Household,
  `FOUNDING_DISABLED`, Erasure blocked, the credentials pre-filled and the sign-in notice, `restore`
  left live. The notice's "nightly wipe" wording (en and id) becomes "at most hourly".
- **Uruni's demo list against Balances today:**
  - the login screen offers the credentials: already so (`/api/auth/methods` carries `demo_mode`,
    [ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md)); nothing to copy.
  - the demo login cannot be changed: nothing to lock, since no password- or email-change route exists
    (`PATCH /me` takes nickname, locale and theme, `auth/handlers.go:614`); the emailed reset is the
    one other route to the login and is inert if the demo sends no mail ([ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md)), confirmed in
    slice 9.
  - **`X-Robots-Tag: noindex, nofollow` on every response: absent today, to copy**, set by `serve`
    under `DEMO_MODE` and not in `fly.toml` (Uruni's reason: `serve` is tested in Go, Fly's header
    rewriting is not).
  - off-site backup settings and encrypted-restore uploads refused in the demo (Uruni ADR-045's
    2026-12-13 amendment: a published login plus an endpoint the visitor types is an open door to the
    server's network): applies once #352 builds them; recorded for that slice, not built here.
  - the shipped image deployed by reference with the rolled-out version checked, `TRUSTED_PROXIES`:
    already so (`deploy.yml`, `fly.toml`).
- **`release_command = "migrate up"` is removed.** Nothing durable is left to migrate: `serve`
  applies migrations to the fresh file at every boot, and a failed one fails the boot and its health
  check. [ADR-0030](0030-hosting-and-deployment-for-alpha.md) chose Fly specifically for `release_command` ("the deciding factor for a
  DB-backed app"); the demo is no longer DB-backed in that sense, so the factor falls away for it. A
  self-host keeps its `migrate` service. The demo therefore never exercises the upgrade contract
  (the nightly `scripts/upgrade-contract.sh` job stays, and does).
- **Self-host.** `docker-compose.yml` loses `postgres`, `postgres_data` and `POSTGRES_*` and gains a
  `balances_data` volume at `/data`; [ADR-0037](0037-self-hostable-docker-compose-stack.md)'s one-shot `migrate` service stays (its reason, a
  visible failure rather than a crash-loop on a shell-less image, is untouched). The image gains a
  `/data` owned by the nonroot user (a build stage creates it, `COPY --chown` carries it; a named
  volume is seeded from the image path, ownership included). The directory must be local: WAL needs
  shared memory a network filesystem does not give. On the demo `/data` is simply part of the
  rebuilt root filesystem, so there is no volume ownership to prove.
- **Neon is deleted by the maintainer about a week after the swap is verified on `demo` and on the
  maintainer's own self-hosted instance**; `DATABASE_URL` and the `PG*` secrets go with it. That is the
  maintainer's act, not a slice.

### R7. Data moves by the Backup; no SQL-level converter, no `import-postgres`

An existing Household moves by the Backup and Restore it already has ([ADR-0036](0036-comprehensive-household-backup-and-restore.md)); no migration
script is committed and no Postgres-to-SQLite tool exists, **including no `import-postgres`
command** (*Alternatives*). The path, which `SELF-HOSTING.md` states before anything else about
upgrading:

1. On the last Postgres release (`v0.10.x`), a member takes a **full-fidelity** Backup (so the Recycle
   Bin and a termination's Undo survive).
2. Fetch the new compose file; remove `DATABASE_URL` and every `POSTGRES_*` line from `.env` (R4
   refuses to start while any is set); start.
3. Create an account, founding the throwaway Household Restore replaces.
4. Restore; verify the per-month figures against the old instance.
5. Remove the Postgres container and `postgres_data` volume.

The consequences are all existing [ADR-0036](0036-comprehensive-household-backup-and-restore.md)/[ADR-0039](0039-optional-local-password-auth-for-self-hosting.md) behaviour: sessions, pending Invitations
and reset tokens do not travel; every local-password member other than the restorer is **dormant**
until the founder reactivates them; Google members re-link by `sub`; a Backup is per Household, so an
instance holding several is moved one by one. The maintainer's own instance holds real data and moves
this way, with a Backup downloaded by hand before and after.

**The Backup's format.** The Backup stays a logical JSON artifact and its section order and shape do
not change, but two things a v6 file feels do: instants lose their microseconds (R3) and a value past
a column's range is refused (R1). Whether the instants' new `Z`-millisecond form and the truncation
bump `format_version` (a change that "can't represent something an older version could" always bumps,
[ADR-0036](0036-comprehensive-household-backup-and-restore.md)'s format-versioning rule) or ride a pre-release squash of the format is **decided under
#1065, not here**. This ADR needs neither answer: a v6 file Restores either way.

**Restore's load path is rewritten.** It round-trips 22 sections through
`json_populate_recordset(NULL::table, $1::json)`, which maps JSON keys to columns by name with no
column list to drift, and leans on Postgres checking foreign keys at statement end. The replacement
is **typed inserts from the already-decoded envelope** (it embeds the generated row structs and
validation already runs on them), in section order inside a single transaction (`BEGIN IMMEDIATE` on
SQLite). Typed values canonicalise every instant, date and decimal on the way in, which SQL over raw
JSON text could not.

- **Two passes, which work on both engines.** `defer_foreign_keys` is SQLite-only, so row order is
  not left to a deferral. Pass 1 inserts every row with its self-referential or cyclic foreign-key
  column `NULL`; pass 2 sets those columns with a statement that touches *only* that column (no
  `updated_at` moves: it is the report watermark's only trigger, [ADR-0006](0006-materialized-monthly-net-worth-reports.md)). The grill counted six:
  the four `supersedes` columns (one per snapshot table), `investments.rolled_from_investment_id`, and
  the `households`/`users` audit cycle; reading the baseline, `users.created_by` and `updated_by` are
  self-references too, so a test enumerates `pragma_foreign_key_list` and fails on any self-referential
  or cyclic foreign key that is not on the two-pass list, instead of trusting a count.
- **A reflection test that every column reaches its INSERT.** Losing `json_populate_recordset` loses
  the property that a new column cannot drift out of Restore; the test walks each row struct and the
  statement that inserts it and fails on a field no placeholder binds. **This amends [ADR-0036](0036-comprehensive-household-backup-and-restore.md)**
  (a pointer is added in that slice); the Backup's shape does not move.
- The guard against the round trip stays: Backup, Restore, Backup again must be exact (INV-BACKUP-10)
  and the golden fixtures hold (INV-BACKUP-11), now with the truncation of R3 declared. The wipe is
  plain `DELETE ... IN (SELECT ...)` and ports unchanged, on `foreign_keys=ON` (R4). This lands in
  slice 5, on both engines, before the swap. **Proof before cutover:** a toy Household goes through
  old build, Backup, new build, Restore, and its per-month report figures are compared before and
  after.

### R8. The move is the pre-1.0 squash

The 18-file chain (`00001_baseline.sql`, `00002` to `00018`) is Postgres dialect and cannot run on
SQLite. It is replaced by **one hand-written SQLite `00001_baseline.sql`**: a squash forced by
dialect, not generated from a `pg_dump` as [ADR-0031](0031-baseline-migration-squash-at-alpha.md) did (its rule stands, its tool does not).
**Every persistent database is dropped and recreated** (a developer's, the demo's, a self-hoster's)
and `goose_db_version` starts at 1. [ADR-0033](0033-versioning-the-upgrade-contract-and-migration-immutability.md) allows it: it permits squashing migrations that only
ever ran in resettable environments, `0.x` promises nothing, and the Household data survives by R7.
That reading holds because the data moves by Backup, including the maintainer's own instance, which
holds real data and is **not "production" in [ADR-0033](0033-versioning-the-upgrade-contract-and-migration-immutability.md)'s sense** (ruled): it is upgraded by a
manual Backup before every breaking change, which the maintainer takes when prompted. It
does **not** spend the last in-repo squash that [ADR-0033](0033-versioning-the-upgrade-contract-and-migration-immutability.md) reserves for right before the first
production tag; that one stays available.

- **Enum `CHECK`s are kept** (ruled; Uruni ADR-024's "`CHECK` on every enum"), and each constraint is
  **named as the chain names it**. The `oneof` validators duplicate them, but the database check is the
  second layer `conventions.md` relies on.
- **The parity test is wider than the first draft's.** It compares the SQLite baseline against a golden
  inventory extracted once from the chain's final schema by a throwaway script (the script is not
  committed; its output is, as test data): tables, columns and nullability **and** `CHECK` names per
  table, indexes (name, uniqueness, columns, partial predicate) and foreign keys (columns, target,
  `ON DELETE`/`ON UPDATE`). The first draft's inventory stopped at columns, which is how a rebuild
  that silently drops a `CHECK`, an index or a cascade passes.
- **After first production the chain is append-only, with one new SQLite cost: widening an enum
  `CHECK` (as 00012 and 00016 did) is a table rebuild, not an `ALTER`.** The rebuild has a sharp edge:
  with `foreign_keys` on, `DROP TABLE x` performs an implicit `DELETE FROM x`, which fires `ON DELETE
  CASCADE` and **silently deletes the rows that cascade from it** (`local_credentials` hangs off
  `users`). The safe recipe, recorded in `conventions.md` in slice 7:
  1. the migration file is marked `-- +goose NO TRANSACTION`, because `PRAGMA foreign_keys` is a no-op
     inside a transaction;
  2. `PRAGMA foreign_keys = OFF`;
  3. in one explicit transaction: create `x_new` with the widened `CHECK`, copy the rows, drop `x`,
     rename `x_new` to `x`, recreate its indexes;
  4. `PRAGMA foreign_key_check` returns no rows, else roll back;
  5. commit, then `PRAGMA foreign_keys = ON` (the pool's one connection keeps the setting, and the DSN
     only applies it to new connections), read back by a test.

### R9. Off-site backups (#352) are the shared design and do not gate the swap

#352 was filed around a weekly `pg_dump -Fc` to off-vendor storage; that proposal is dropped. It now
covers **adopting the shared sibling-project backup design** (Uruni ADR-057), through Balances' own
ADR (#1064), with wire instants in #1065 and alerts and backups by mail in #1066. This ADR does not
redesign or restate it. It records only what the engine change needs from it:

- **The design is engine-neutral.** Its backups are per-Household logical JSON built on [ADR-0036](0036-comprehensive-household-backup-and-restore.md)'s
  Backup, so the swap needs nothing from it.
- **It does not gate the swap tag. It gates only the first production use.** The maintainer's
  self-hosted instance holds real data and is upgraded by a manual Backup download before and after
  (R7); `demo` is disposable. Until #352 lands, a Household's safety net is that Backup.
- **A "database copy" is a different thing, and gets its own name** (`CONTEXT.md`, *Database copy*):
  the whole-instance, operator-side, file-level copy, not the per-Household artifact the app writes.
  On SQLite it is stop, copy `.db`, `-wal` and `-shm`, start: a live copy of a WAL file is not a
  database copy (torn pages, a missing `-wal`), and the distroless image has no `sqlite3` to take one
  safely. `SELF-HOSTING.md` replaces its `pg_dump` recipe with it. "Backup", "Restore" and "snapshot"
  (the monthly Snapshot) are not reused for it.
- **What goes with the swap, and is not replaced:** Neon's recovery window, the runbook's Neon
  restore-point branch (`release.md`), and the `pg_dump` recipe. The demo needs none of them (R6).

### R10. Every environment variable takes the `BALANCES_` prefix, in the same breaking upgrade

The sibling projects ruled that every env var carries its app's prefix (kerti/uruni#1005, Uruni
ADR-058): the shared backup and mail settings arrive as `BALANCES_SCHEDULE_MINUTE`,
`BALANCES_SMTP_*` and the like, and a mix of prefixed and bare names in one `.env` is the confusion the
rule exists to stop. **Ruled:** every environment variable Balances defines is renamed at once,
wherever it is read: the runtime settings in `config.go`, the ones read outside it (`PORT` in the
healthcheck and the Vite config, `DEPLOY_ENV`), and the dev and test tooling's (`MOCK_OIDC_*`,
`E2E_*`, `MINT_GOLDEN`, `API_PROXY_TARGET`). `PORT` becomes `BALANCES_PORT`, `SMTP_HOST` becomes
`BALANCES_SMTP_HOST`, `EMAIL_ENABLED` becomes `BALANCES_EMAIL_ENABLED`, `DEMO_MODE` becomes
`BALANCES_DEMO_MODE`, `E2E_DATABASE_URL` becomes `BALANCES_E2E_DATABASE_PATH`, and so on; the names
this ADR retires (`DATABASE_URL`, `DB_MAX_CONNS`, `DB_STATEMENT_TIMEOUT`, `DEMO_RESET_TOKEN`) are not
renamed but go.

- **What is not ours keeps its name:** variables a platform sets (`CI`, Vite's `DEV`) and `make`
  variables that are never exported to a process (`E2E_ARGS`). So do the names only Docker Compose
  reads (`APP_PORT`, `CADDY_DOMAIN`, `MAILPIT_*_PORT`; slice 8): the app never sees them, so it could not
  refuse the old name, and a rename would silently move an operator's port. Variables Vite exposes to the bundle
  become `BALANCES_VITE_*` with `envPrefix: 'BALANCES_VITE_'`, **never `envPrefix: 'BALANCES_'`**,
  which would put every server secret into the shipped JavaScript.

- **It rides the swap.** One breaking upgrade, in `v0.11.0-alpha.1`: the operator already edits
  `.env` and the compose file for R6 and R7, so the rename costs no second break.
- **An old name is refused at boot, never read** (ruled, the same as `DATABASE_URL` in R4): a build
  that finds any pre-rename name set stops with an error naming it, its new name and the upgrade
  section of `SELF-HOSTING.md`. Accepting both for a while was rejected: a silent fallback would let an
  old `.env` keep half-working, and the refusal list is the one place the old names live. `migrate`
  and the CLI commands refuse the same way. The dev and test tooling has no refusal list: an old name
  there fails the run loudly, and nobody's data is behind it.
  **Except `PORT` (ruled 2026-12-26):** it is ignored, not refused, because hosting platforms set
  `PORT` for every process and refusing it would stop Balances booting there. `BALANCES_PORT` is the
  name Balances reads. **`DEMO_RESET_TOKEN` is ignored too** (slice 9): nothing reads it and nothing
  replaces it, so a demo that still has the secret set boots.
- **Where the names live** changes with them: `.env.example`, `docker-compose.yml`,
  `docker-compose.dev.yml`, the `Makefile`, `ci.yml` and the end-to-end setup, the Vite and Playwright
  configs, `fly.toml` and the demo's Fly secrets, `SELF-HOSTING.md`, `dev.md` and `release.md`. A test
  asserts that every `env:` tag in `config.go` starts with `BALANCES_`, and that every refused
  name maps to a current one or is marked retired.

## What it supersedes

A superseded ADR keeps its body. A pointer or amendment is added **in the slice PR that makes each
statement false**, not now, so nothing is silently rewritten while this ADR is Proposed.

- **[ADR-0013](0013-postgresql-with-docker-portability-hosting-deferred.md)**, as to the engine, in full; Docker packaging stands.
- **[ADR-0018](0018-pgx-and-sqlc-for-typed-postgres-access.md)**, in part: pgx and its native API, the `postgresql` engine, the JSONB and
  `pg_catalog.numeric` mapping. **Stands:** no ORM, sqlc and why, `backend/queries/`, committed
  generated code, repositories own tenancy.
- **[ADR-0019](0019-goose-for-migrations-embedded-in-the-app-binary.md)**, in part: the `postgres` dialect and migrate-on-deploy via `release_command`.
  **Stands:** goose, embedded files, the `balances migrate` surface.
- **[ADR-0021](0021-testing-strategy.md)**, in part: `testcontainers-go`, the shared container, truncate-between, "needs
  Docker", sequential tests. **Stands:** a real database never fakes, tenancy leak tests.
- **[ADR-0030](0030-hosting-and-deployment-for-alpha.md)**, in part: PostgreSQL on Neon, and `release_command` as Fly's deciding reason.
  **[ADR-0031](0031-baseline-migration-squash-at-alpha.md):** the `pg_dump` procedure. **[ADR-0037](0037-self-hostable-docker-compose-stack.md)**, in part: the `postgres` service, volume
  and variables. **[ADR-0012](0012-monthly-report-row-hybrid-column-layout.md):** `jsonb` becomes `TEXT` JSON; the layout stands.
- **[ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md)**, in part: **the nightly demo reset** (the `demo-reset` workflow, the reset
  endpoint, `DEMO_RESET_TOKEN`) and its rejection of an in-process reset, replaced by the boot seed
  and one-hour exit of R6. **Stands:** the shared Household, `DEMO_MODE` as the umbrella setting,
  Erasure blocked, credentials pre-filled with the sign-in notice, `FOUNDING_DISABLED`, `restore`
  live.
- **[ADR-0036](0036-comprehensive-household-backup-and-restore.md)**, in part: Restore's `json_populate_recordset` load path and the property that it
  has no column list to drift (R7). **Stands:** the Backup's shape, section order, fidelity and
  membership rules. Its format-versioning question for this change is #1065's.
- **[ADR-0011](0011-decimal-precision-for-amounts-quantities-and-fx-rates.md)** is **amended**, not superseded: the column *types* (R1). The precision contract
  (4 and 8 decimals, half-up at display, one explicit rounding of a derived product) stands, now
  enforced by the Go type and the column's range `CHECK`; the input range narrows to 12 and 10 integer
  digits.
- **[ADR-0059](0059-port-allocation.md)**'s role 9 (`16719`, host Postgres) is freed when Postgres leaves the dev stack
  (slice 7). [ADR-0059](0059-port-allocation.md) is itself superseded by Uruni ADR-052, whose 2026-12-16 amendment made role 9
  "the database's host port, for now"; that amendment is edited in Uruni's repository to say the role
  is spare again.

## Consequences

- **A database copy is stop-copy-start, and the Backup is the Household's net** (R9). A copy of a
  running database is not a database copy; until #352 lands the safety net is a Backup downloaded by
  hand before and after an upgrade.
- **Two Households' writes serialise** through one connection, with no read pool; stated so
  `SetMaxOpenConns(1)` is a decision on the page and not a surprise. Revisit only on a measured
  stall.
- **`/healthz` proves the process is up and its file is the one it opened, nothing more** (R4): a
  corrupt or locked database is invisible to it.
- **A migration failure no longer blocks a Fly rollout**, and does not need to: the demo has nothing
  durable to protect (R6). The nightly upgrade-contract job (`scripts/upgrade-contract.sh`) cannot
  build a Postgres-era previous tag against SQLite; it is guarded off until the first SQLite tag
  exists, then its baseline moves.
- **The database stores exact integers and checks their range; scale, rounding and arithmetic are the
  Go types'** (R1). Hand-written SQL in a `sqlite3` shell can store what the app would refuse inside
  the range; `STRICT` and the `CHECK`s are the net. No Row-Level Security layer is ever available
  behind [ADR-0005](0005-single-db-row-level-multi-tenancy.md). Name ordering and case folding are ASCII-only (R5, accepted); enum-widening
  migrations after first production are table rebuilds with a recipe (R8).
- **Instants are milliseconds.** Equal instants are ordinary; ordering uses an `id` tie-break and the
  staleness comparison counts equality as stale (R2); a v6 Backup's microseconds truncate (R3).
- **Risks:** *equal-instant dependencies* (R2: cascade-undo and `archivedWith`; mitigated by one
  reading per unit of work, taken after the lock, and the oracle on both engines); *self-deadlock on
  the one connection* (R4; a hang, not an error; the guard, on in production); *sqlc on SQLite is less
  exercised* (three shapes rejected outright, plus windows, `sqlc.slice` and `INSERT ... SELECT ... ON
  CONFLICT`; slice 0 proves them first); *a Restore that mishandles a cyclic foreign key or drops a
  column* (R7; the two-pass and the reflection test); *a table rebuild that cascades* (R8; the
  recipe); *a legacy Postgres self-host that upgrades blind* (R4's refusal); *the cutover loses
  non-Backup state* (R7); *the always-on demo machine and the hourly exit* (R6; Uruni runs the same).
- **`make check` and the Go suite need no Docker;** CI drops `services: postgres` from the end-to-end
  and upgrade jobs. THIRD-PARTY-NOTICES gains the `modernc.org/*` tree.
- **Docs rewritten in the slice that falsifies each:** `conventions.md` (decimals, the SQL-arithmetic
  rule of R1, transaction wrapping, `pgxpool.Tx.Rollback`, baseline-`CHECK` rules, the table-rebuild
  recipe of R8, and its note that `WriteRepo` maps `22003`), `dev.md`, `release.md` (the Neon
  restore-point section goes), `SELF-HOSTING.md`, `architecture.md`, and the invariants naming
  Postgres (INV-CONTRACT-06, the `pgtype.Numeric` note).

## Alternatives considered

- **Keep PostgreSQL.** The status quo, with real arguments: server-side numeric types, row locks,
  `pg_dump`, headroom for load Balances does not have. Rejected on the maintainer's reasons; the cost
  of leaving is counted in R4 and R5.
- **Canonical `TEXT` decimals** (`'1500000.5'`, `decimal.Decimal.String()`): exact too, and it would
  have kept 16 integer digits and needed no conversion on Restore. Rejected: SQLite compares it as
  text (`'10' < '9'`), so there is no `SUM`, `ORDER BY` or range comparison, a numeric `CHECK` becomes
  a `GLOB` shape test plus a cast, and no sibling does it. **`NUMERIC`/`REAL` money:** floats.
- **An `import-postgres` command** (read a Postgres database, write a SQLite file): a second data
  path to build and keep correct for a single move, against the Backup that already carries the data
  and is tested on every release.
- **`mattn/go-sqlite3`:** needs cgo; breaks the static multi-arch image. **`ncruces/go-sqlite3`**
  (SQLite as WebAssembly under `wazero`): cgo-free and credible; not rejected on a defect, but
  unproven here, a second runtime in the binary, and the siblings run `modernc` in production. The
  driver sits behind `database/sql`, so a later swap is contained.
- **A Fly volume for the demo, with the nightly reset kept** (the first draft). A volume attaches to
  one machine, needs snapshots in the release runbook, raises a nonroot-ownership question, and keeps a
  reset workflow, a token and an endpoint; Uruni's shape has none of them and bounds a demo's life to an
  hour instead of a day.
- **A scale-to-zero demo without a volume.** Blank at every wake, so a visitor loses their work in
  the middle of using it (Uruni's finding, R6).
- **Dropping the enum `CHECK`s** to avoid table rebuilds. Rejected (R8): the rebuild has a recipe, and
  the database check is a second layer.
- **A read pool beside the write connection.** Rejected (R4): a read inside a write transaction would
  not see its own rows, and the write rate does not call for it.

## Rollout

Tracer-bullet order, each slice its own PR and each leaving `main` releasable on Postgres until the
swap. **Acceptance comes before code** (`docs/agents/sdlc.md`, phase 3; the maintainer's act,
[ADR-0057](0057-agent-operating-model.md)): slice 0 is a spike that can falsify R5 and runs first; this ADR is accepted before
slice 1; each later slice amends or points from the ADRs it falsifies in its own PR. The swap pair
(slices 6 and 7) does not merge until M10 has shipped `v0.10.0` on Postgres, so the last Postgres
release is a clean Backup source; the work is **M11 — SQLite**, first tag `v0.11.0-alpha.1`. Slices
1 to 5 are Postgres-releasable and **merge as they are ready** (ruled), possibly inside M10's alpha
tags; only the swap pair waits. A proposal, not filed work.

0. **Spike, nothing merged:** sqlc 1.31.x plus `modernc` on the three rejected shapes (`UPDATE ...
   FROM`, `RETURNING s.*`, the CTE-fed `INSERT ... SELECT`), each rewrite proved against its
   `*_tenancy_test.go` suite **ported first** (they are the oracle for the guards), then the
   `ON CONFLICT` upsert, a `DISTINCT ON` window rewrite, a `LATERAL` rewrite, the `STRICT`/`CHECK`
   forms, the pragma read-backs through the production constructor, `_txlock=immediate`, and
   `foreign_keys=ON` proved. Findings are appended here.
1. **Decimal storage on Postgres:** the two Go types and their range and scale refusals,
   `VALUE_OUT_OF_RANGE` raised from Go instead of `22003`, the narrowed input patterns and frontend
   check, Restore's range refusal before any wipe, the golden-fixture check that forms are unchanged,
   the round-trip and range tests of R1, the [ADR-0011](0011-decimal-precision-for-amounts-quantities-and-fx-rates.md) amendment.
2. **Clock and ids on Postgres:** the clock and the User-zone month start as parameters,
   Go-supplied ids, the one transaction helper (one reading per unit of work), the `id` tie-break on
   instant `ORDER BY`s and `needsRegen` counting equality as stale, the
   cascade-undo and `archivedWith` oracle.
3. **Portable SQL on Postgres:** the rewrites that run on both engines with Postgres as the oracle
   (`DISTINCT ON`, `LATERAL`, `GREATEST`), `household_id` added to the 20 `ANY` queries, the name
   ordering and its test.
4. **`database/sql` on Postgres:** sqlc `sql_package` to `database/sql` (pgx's stdlib driver), `Date`
   and `Instant`, `sql.ErrNoRows`, error classification and the two pre-checks; the 82-file sweep.
5. **Restore and wipe without `json_populate_recordset`** (R7), on both engines: typed inserts, two
   passes, the foreign-key enumeration and reflection tests, the [ADR-0036](0036-comprehensive-household-backup-and-restore.md) pointer.
6. **The swap:** the hand-written SQLite baseline and the widened parity test (R8), sqlc `sqlite`, the
   remaining R5 rewrites, `modernc`, pragmas, `BEGIN IMMEDIATE` and the guard on in production,
   the `BALANCES_` rename and its refusal list with `DATABASE_URL` and `POSTGRES_*` (R10), the test
   harness, `/healthz` without SQL and its file identity (R4), the CLI commands.
7. **Dev loop and CI, merged with slice 6 as a pair** (neither goes green alone; ruled: two issues,
   **one PR**, no integration branch): `Makefile` and
   `dev.md` (`make up` keeps only Mailpit), the end-to-end seed's path guard in place of the
   `balances_e2e` name, the upgrade-contract guard, `ci.yml`, the Dependabot group, **port-grid role 9
   freed (`docker-compose.dev.yml`'s `POSTGRES_PORT`) and Uruni ADR-052's amendment edited**,
   `conventions.md` (including the rebuild recipe), invariant wording.
8. **Self-host image, compose and docs:** `Dockerfile` `/data` owned by the nonroot user,
   `docker-compose.yml` (`balances_data`, no Postgres, the `BALANCES_` names), `.env.example`, `SELF-HOSTING.md` (the Backup-first upgrade of
   R7, the database-copy recipe), `release.md`, the `CONTEXT.md` pointer.
9. **Demo on Fly:** `fly.toml` (one machine, `min_machines_running = 1`, `auto_start_machines`,
   `on-failure`, no `release_command`, no volume, the Fly secrets renamed), under `DEMO_MODE` the boot seed, the refusal on a
   foreign database, the one-hour exit and `noindex`, the sign-in notice's wording in en and id, and
   the reset workflow, endpoint and `DEMO_RESET_TOKEN` removed with the [ADR-0041](0041-demo-environment-shared-account-and-nightly-reset.md) pointer.
10. **Cutover (M11):** the toy-Household round trip, a `make preview` rehearsal of the release
    build, the first SQLite tag `v0.11.0-alpha.1` whose notes lead with Backup first (a tag deploys to
    `demo`, [ADR-0049](0049-decouple-deployment-target-from-release-maturity.md)), `/healthz` version verified, the maintainer's own instance upgraded by the
    R7 path with a Backup before and after (the maintainer is prompted for it before the tag), and, about a week after both are verified, Neon deleted by
    the maintainer. Supersession pointers were added slice by slice, not here.

No tag is cut between slices 6 and 9: a tag deploys to `demo`, and the swap, the image and the demo
posture must be ready together.

## Rulings of 2026-12-24

The questions this revision raised, as the maintainer ruled them; each is written into the Decision.

- **Q1. Caps (R1):** 12 integer digits for money inputs, 14 for the `monthly_reports` figures, 10 for
  the 8-decimal columns. A derived sum that still overflows is a `500` on that Household's reports,
  pinned by a test.
- **Q2. `noindex` on the demo (R6):** copied from Uruni, `X-Robots-Tag: noindex, nofollow` under
  `DEMO_MODE`.
- **Q3. The maintainer's instance (R8, R9):** not "production" for [ADR-0033](0033-versioning-the-upgrade-contract-and-migration-immutability.md); upgraded by a manual
  Backup before every breaking change.
- **Q4. Slices 1 to 5 (Rollout):** merge as ready, possibly inside M10's alphas; only the swap pair
  waits for `v0.10.0`.
- **Env-var prefix (R10):** every variable Balances defines renamed to `BALANCES_` in the swap,
  `EMAIL_ENABLED` and the dev and test tooling's included; old runtime names refused at boot.
- **`/healthz` timing (R4):** the no-SQL probe lands with the swap, not in slice 2.
- **The swap pair (Rollout):** slices 6 and 7 are two issues and one PR.
- **`Instant` precision (R3):** truncation to the millisecond starts with the swap, not in slice 4.

## Slice 0 findings (2026-12-24)

*Appended by the slice 0 spike (#1070). The five amendments under* Amendments *were accepted by the
maintainer on 2026-12-24 and are written into R3, R4 and R5 above, each marked "slice 0". The spike is throwaway: its code, `go.mod` and generated files are not
merged, and the commit is not linked here.*

**Verdict.** R5 is not falsified. Each of the three shapes sqlc 1.31.1's SQLite engine rejects has a
spelling that compiles, keeps the tenancy guard's shape and passes the ported oracle. Slice 0 did
turn up five places where the Decision is too loose to implement as written; none of them changes a
ruling's direction.

**Versions recorded.** SQLite **3.54.1**, bundled by `modernc.org/sqlite` v1.64.0 (its `go.mod`
requires `modernc.org/libc` v1.80.1 exactly, so the pair R4 wants guarded is already one resolved
version); sqlc 1.31.1; Go 1.27.5. A `CGO_ENABLED=0` test binary builds for `linux/amd64` and
`linux/arm64` (compiled, not run). The spike's suite is 30 top-level tests, all green; the evidence
names below are those tests.

### The oracle

**Ported first.** Query-layer ports, not repo-layer: the sqlc-generated SQLite `Queries` are called
directly, because the `repo.*` wrappers belong to the slice-4 sweep. From
`assets_tenancy_test.go` and `liabilities_tenancy_test.go`: the snapshot half (a foreign Household's
create, update, delete, list and get are refused and change nothing; the owner's happy paths). From
`investments_tenancy_test.go` and `investment_transactions_tenancy_test.go`: create, update, delete
under a foreign parent, and the transaction shape `CHECK`. From `lifecycle_tenancy_test.go`: the
cascade pair and its parent-`deleted_at` discriminator (INV-SOFT-DELETE-05, -12), and every write
under a soft-deleted parent. Receivables share liabilities' shape and run through the same table of
four families. **Not ported:** the position CRUD halves, the bulk, group and tag breakdown, report,
FX, income, inflation, property and vehicle suites (no `UPDATE ... FROM` among them, and slice 6 ports
them with the repo). Every mutation is checked with a raw `COUNT(*)` or a raw column read, never only
through a guarded getter.

**It can fail.** Twenty-one deliberate breaks, each reverted with `cp` from a backup and each turning
a test red: a guard weakened to `OR true` in `UpdateAssetSnapshot`, `CreateAssetSnapshot`,
`UpsertAssetSnapshot`, `RestoreAssetSnapshot`, the investment transaction update and cascade delete,
and the three `CascadeRestore*` guards; the parent-live condition dropped from a create;
`deleted_at IS NULL` dropped from a soft delete (it re-stamps); the cascade restore's discriminator
dropped; the archived-row filter or the month bound dropped from the two rewrites; and the DSN
without `foreign_keys`, `journal_mode` or `_txlock`, the instant `CHECK` without its `IS NOT NULL`,
the money range off by one, the uuid `CHECK` without its character class. **One break survived the
first draft:** `OR true` on the household test of `CascadeRestoreReceivableSnapshots` stayed green
because the suite never asked a foreign Household to cascade-restore. The case was added
(`TestSnapshotCascadeDiscriminator`) and all three cascade-restore breaks now go red. Whether today's Postgres suites
have the case was not checked; slice 6 should carry it across either way.

### Criteria

| # | Criterion | Result | Evidence |
|---|---|---|---|
| 1 | Tenancy suites ported first | **pass** | `TestSnapshotTenancyIsolation`, `TestSnapshotCascadeDiscriminator`, `TestInvestmentTransaction_TenancyAndCRUD` (above) |
| 2 | `UPDATE ... FROM` | **pass** | `TestSnapshotTenancyIsolation`, `TestSnapshotCascadeDiscriminator`; `TestSqlcRejectsTheThreeShapes`, `TestSqlcAcceptsTheSpellings` |
| 3 | `RETURNING s.*` | **pass** | same, `UpdateAssetSnapshot` returns the updated row |
| 4 | CTE-fed `INSERT ... SELECT`, guard shape kept | **pass** | `TestSnapshotTenancyIsolation` ("bob create ... writes nothing"), `TestSqlcRejectsTheThreeShapes` |
| 5 | `ON CONFLICT ... WHERE deleted_at IS NULL` upsert, `WHERE true` | **pass** | `TestUpsert_PartialIndexConflictTarget`, `TestUpsert_WhereTrueIsNeededByTheSQLiteParser` |
| 6 | `DISTINCT ON` and `LATERAL` rewrites | **pass** | `TestDistinctOnRewrite_LatestSnapshotPerAsset`, `TestLateralRewrite_ListTaggableItems` |
| 7 | `sqlc.slice`, windows, aggregate cast | **pass, with a trap** | `TestSqlcSlice`, `TestSqlcSlice_MixedWithScalar`, `TestSqlcSlice_NumberedAfterSliceMisbinds`, `TestAggregateCast_*` |
| 8 | Pure-ASCII trap reproduced | **pass** | `TestPureASCIITrap_Reproduced`, `TestQueriesArePureASCII` |
| 9 | R3 forms under `STRICT`; R1 range `CHECK` | **pass, with amendments** | `TestStrict_*`, `TestCheck_*`, `TestErrorCodes` |
| 10 | Bundled SQLite 3.37 or later | **pass** (3.54.1) | `TestSQLiteVersion` |
| 11 | Pragma read-backs, `_txlock=immediate`, `foreign_keys` cascade | **pass, with amendments** | `TestPragmas_ReadBackThroughProductionConstructor`, `TestTxLockImmediate_SecondConnectionRefusedAtBegin`, `TestForeignKeysOn_CascadeFires` |
| 12 | Amendment section, not a silent rewrite | this section | |
| 13 | PR is documentation only | n/a to the spike; holds for the PR that appends this | |

### 2. `UPDATE ... FROM`: IN-subselect, or a correlated `EXISTS` where the guard compares rows

All 25 compile. The guard moves from the joined parent into a subselect on the parent, and the target
carries **no alias**:

```sql
UPDATE asset_snapshots
SET deleted_at = sqlc.arg('now'), updated_by = sqlc.arg('by'), updated_at = sqlc.arg('now')
WHERE asset_snapshots.id = sqlc.arg('id')
  AND asset_snapshots.asset_id IN (
      SELECT a.id FROM assets a
      WHERE a.household_id = sqlc.arg('household_id') AND a.deleted_at IS NULL)
  AND asset_snapshots.deleted_at IS NULL;
```

The cascade restores compare the child's `deleted_at` with the **parent's** (the discriminator,
INV-SOFT-DELETE-12), a per-row comparison an `IN` cannot carry, so they are a correlated `EXISTS`:

```sql
  AND EXISTS (SELECT 1 FROM assets p
              WHERE p.id = asset_snapshots.asset_id AND p.household_id = sqlc.arg('household_id')
                AND p.deleted_at IS NOT NULL AND p.deleted_at = asset_snapshots.deleted_at)
```

Chosen: **IN-subselect for every guard, `EXISTS` for the cascade restore (five queries: the four
snapshot families and investment transactions).** Three things the Decision
did not say, all reproduced against sqlc itself (`TestSqlcRejectsTheThreeShapes`):

- `FROM` in an `UPDATE` is a parse error, with or without an alias.
- The SQLite grammar sqlc ships does not accept an alias on an `UPDATE` target at all: `UPDATE t s`
  is `no viable alternative at input 'UPDATE asset_snapshots s'`, and `UPDATE t AS s` is mis-read as the
  relation `asset_snapshotsass`. The 25 aliased `UPDATE` targets in `backend/queries/` are exactly
  the 25 `UPDATE ... FROM` queries, so the rewrite is also a de-aliasing.
- With a subselect present, an unqualified target column is `column reference "id" is ambiguous`;
  every target column in the `WHERE` is written `table.column`. This is a compile error, so it cannot
  be missed.

### 3. `RETURNING s.*`: plain `RETURNING *`

`RETURNING s.*`, and the unaliased `RETURNING asset_snapshots.*`, do not parse. With the alias and the
joined table gone there is nothing for `*` to be ambiguous with, so `RETURNING *` is the spelling, and
sqlc expands it to the explicit column list in the generated SQL (the model struct comes back
unchanged). The explicit-column-list candidate is not needed.

### 4. CTE-fed `INSERT ... SELECT`: the guard becomes a derived table of the same name

sqlc cannot see a CTE from the `INSERT` side, whether the `WITH` is in front of the `INSERT` or inside
its `SELECT` (`relation "owned_asset" does not exist`, both forms). The guard keeps its name and its
body and moves into `FROM`:

```sql
INSERT INTO asset_snapshots (id, asset_id, year_month, amount, currency, created_at, updated_at, ...)
SELECT sqlc.arg('id'), owned_asset.aid, sqlc.arg('year_month'), ...
FROM (
    SELECT a.id AS aid FROM assets a
    WHERE a.id = sqlc.arg('asset_id') AND a.household_id = sqlc.arg('household_id') AND a.deleted_at IS NULL
) AS owned_asset
RETURNING *;
```

A foreign Household, a soft-deleted parent and a missing parent each yield no row, `sql.ErrNoRows`
and no write (raw `COUNT(*)`), which is what the repo maps to `ErrNotFound`. The literal Postgres form,
`WITH` in front, **is valid SQLite at run time**; only sqlc cannot compile it
(`TestUpsert_WhereTrueIsNeededByTheSQLiteParser`), so a hand-written exception outside sqlc remains
available and is not needed.

### 5. The snapshot upserts

The derived-table form takes `ON CONFLICT (asset_id, year_month) WHERE deleted_at IS NULL DO UPDATE SET
... = excluded....` with `WHERE true` after the derived table. The conflict target's partial predicate
matches the partial unique index: an upsert beside an **archived** row inserts a new row and leaves the
archived one untouched; an upsert onto the live row overwrites in place, keeps its `id` and
`created_at`, and moves `updated_at`. **sqlc compiles the form with or without `WHERE true`**; SQLite
refuses it without, at run time, with `a JOIN clause is required before ON`, and also when the `FROM`
is a derived table. The `WHERE true` is therefore not caught by `sqlc generate`: each of the four
upserts needs a run-time test (it has one here).

### 6. `DISTINCT ON` and `LATERAL`

`DISTINCT ON (k) ... ORDER BY k, year_month DESC` becomes
`ROW_NUMBER() OVER (PARTITION BY k ORDER BY year_month DESC, id)` in a subselect, filtered on
`rn = 1`; the outer select lists the table's columns, so sqlc still returns the model struct. The `id`
tie-break is an addition (R2's rule for instant orderings) and makes the pick deterministic. Proved for
the latest-per-Position query and its as-of-month variant: an archived newest row falls back to the
previous month, a Position with no snapshot is absent, an unrelated Position is excluded, and the
month bound holds.

`ListTaggableItemsByHousehold`'s four `LEFT JOIN LATERAL` blocks were written both ways and return
identical rows on one fixture (a future-month snapshot ignored, an archived newest snapshot skipped,
a Position with no snapshot present with `has_value` false, a second currency, a tagged Position, a
terminated-early and a deleted Position excluded, another Household excluded):

- **Correlated scalar subselects**, one per column (`currency`, `amount`, the `has_value` test), each
  `ORDER BY year_month DESC LIMIT 1` on the snapshot's own index.
- **A window CTE per group**, left-joined. A `SELECT`-side `WITH` compiles; only the `INSERT` side
  does not.

Chosen: **the correlated scalar subselects.** They are served per Position by the unique index
`(parent_id, year_month) WHERE deleted_at IS NULL` and never read another Household's rows; the
window form ranks every snapshot in the table before the join discards them. Performance was not
measured here; at household scale either is cheap, so the call rests on the tenancy shape. Both need
`CAST(... AS TEXT)` on the `COALESCE`d currency, `CAST(... AS INTEGER)` on the amount and on the
`has_value` test, or sqlc types them `interface{}`. A `CAST` also drops a column override: the amount
comes back as a plain `int64`, wrapped into the scale-4 type in Go.

### 7. `sqlc.slice`, windows, aggregates

`IN (sqlc.slice('ids'))` generates `IN (?,?,...)`; **an empty or nil slice becomes `IN (NULL)` and
matches nothing, with no error**, as an empty array did; 1,505 ids work (SQLite's default variable
limit is 32,766, not stressed). Window functions generate and run.

**The trap the Decision does not mention.** sqlc writes `sqlc.arg` as a numbered `?N` and the slice as
anonymous `?`s. SQLite numbers an anonymous `?` one past the largest number so far, and the generated
code expands the slice in place, so a `sqlc.arg` written **after** a slice binds the wrong value, with
no error:

```sql
WHERE asset_id IN (sqlc.slice('asset_ids')) AND year_month <= sqlc.arg('year_month')
-- 3 ids, bound January: returns all 3 May rows, because ?2 is the second id, not year_month
```

It is hidden by luck at one id and by a lucky string comparison (a uuid sorts after any date). With an
empty slice the same query errors (`missing named argument "2"`), which is the loud half. Spellings
that bind correctly (`TestSqlcSlice_MixedWithScalar`): write every `sqlc.arg` **before** the slice in
the text, or use plain `?` for every scalar in that query. By a crude textual scan **10 of the 27**
`= ANY(...)` queries have a parameter after the array (the five `*AsOfMonth` latest-snapshot queries,
`ListTimeDepositPrincipalsByInvestmentIDs`, the four `Assign*Tag` queries). The trap is pinned by a
test that asserts the bug, so a future sqlc that fixes it turns the test red.

**Aggregates.** `MAX(amount)` and `MAX(updated_at)` are `interface{}` in sqlc 1.31.1, as R4
suspected. `CAST(MAX(x) AS INTEGER)` is `int64` and `AS TEXT` is `string`. A cast `MAX` over no rows
scans `NULL` into a non-pointer `int64` and **errors** (`converting NULL to int64 is unsupported`), so
a `MAX` that can be empty is cast and also wrapped in `COALESCE` or read into a nullable type. `COUNT`
and a `COALESCE`d `SUM` are `int64` without help.

### 8. The pure-ASCII trap

Reproduced by running sqlc on a throwaway copy: one `é` in a comment above a statement cut
`... LIMIT 1` to `... LIMIT` in the generated constant, and sqlc exited 0. With several accented or CJK
characters in a file the offset grows and **every later statement in it is shifted by the extra
bytes**: constants begin mid-statement, one statement's text appears inside the previous constant. The
The first draft's "chops a byte off a statement" understated the multi-character case (R4 now says so). The guard is a scan
for any byte at or above `0x80` over the query files (`TestQueriesArePureASCII`); recounted on `main`,
23 of 31 files and 88 lines carry them, as R4 says.

### 9. R3 and R1 forms under `STRICT`

All forms work. Spellings used, and what the Decision should carry:

```sql
id    TEXT NOT NULL PRIMARY KEY CHECK (length(id) = 36 AND id NOT GLOB '*[^0-9a-f-]*'
                                       AND id GLOB '????????-????-????-????-????????????'),
month TEXT NOT NULL CHECK (date(month) IS NOT NULL AND date(month) = month),
at    TEXT NOT NULL CHECK (strftime('%Y-%m-%dT%H:%M:%fZ', at) IS NOT NULL
                           AND at = strftime('%Y-%m-%dT%H:%M:%fZ', at)),
flag  INTEGER NOT NULL CHECK (flag IN (0, 1)),
doc   TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(doc)),
money INTEGER NOT NULL CHECK (money BETWEEN -9999999999999999 AND 9999999999999999)
```

- **Nullable columns need a guard.** `date(NULL) IS NOT NULL` is false, so the literal R3 form refuses
  `NULL`. Every nullable date and instant (`terminated_at`, `as_of_date`, every `deleted_at`) is
  written `x IS NULL OR (...)` (`TestCheck_NullableColumnsNeedAnIsNullGuard`).
- **The `IS NOT NULL` leg is load-bearing.** Without it `strftime` returns `NULL` for garbage, the
  comparison is `NULL`, and `CHECK` treats `NULL` as a pass: `''` and `'not a time'` were accepted
  until it was restored.
- The instant form refuses `+07:00`, a missing or short fraction, microseconds, an impossible date, a
  space separator and a missing `Z`; the date form refuses `2026-02-30`, `2026-5-01`, a timestamp and
  whitespace; the month-boundary as-of rule (`date(as_of, 'start of month') = year_month`) accepts the
  31st and refuses the 1st of the next month.
- **`STRICT` coerces losslessly.** `INTEGER` columns refuse `1.5`, `'abc'`, `'1.5'` and blobs
  (`SQLITE_CONSTRAINT_DATATYPE`, 3091) but **accept `2.0` and `'12'`** as the integers `2` and `12`,
  and a boolean column accepts the text `'1'`. A float can never be *stored* as one, as R1 says, but
  it can be *accepted*: the Go types must refuse a non-integral or non-numeric value themselves.
- **R1's range form.** `BETWEEN` accepts both boundaries and refuses boundary plus one, both signs,
  for the 12-digit, 18-digit and purity columns. The smallest `int64` against a symmetric `BETWEEN` is
  refused by the `CHECK` (275). The `abs(x) <= n` form raises `integer overflow` on the same value,
  confirming why R1 forbids it; a SQL `SUM` past `int64` also raises `integer overflow`.
- **Error classification (R5).** The driver's extended codes are exactly the ones R5 lists: `2067`
  (the partial unique index), `1555` (primary key), `787`, `275`, `1299` (not null) and `3091`
  (`STRICT` type). Messages name the columns or the `CHECK` text, never a constraint name, as R5
  expects. A soft-deleted row releases the partial index's slot.

### 11. Pragmas, `_txlock`, `foreign_keys`

All four pragmas read back (`wal`, `5000`, `1`, `2`) on **three simultaneous connections** obtained
through the constructor (the test lifts the one-connection pin on its own handle to hold three). A
bare `sql.Open` reads `foreign_keys=0` and `busy_timeout=0`, so the read-back is not vacuous;
`journal_mode=WAL` persists in the file. **`synchronous` is `FULL` by default in this build**, so
that read-back only discriminates against a different request (a DSN asking for `NORMAL` reads `1`).

`_txlock=immediate`: with one handle holding an open transaction and no statement run (only `BEGIN
IMMEDIATE` has taken the write lock), a second handle from the same constructor is refused **at its own
`BeginTx`** with `database is locked (5) (SQLITE_BUSY)`, **after 5.1 s**, the whole `busy_timeout`.
Under the default deferred lock the second `BEGIN` succeeds and the first write fails later. Release
the first, and the second `BEGIN` succeeds.

`foreign_keys(ON)` fires `ON DELETE CASCADE` (deleting a user removes its `local_credentials` row, raw
`COUNT(*)`), `PRAGMA foreign_key_check` is empty, and a dangling reference is refused. On a bare
connection the same delete leaves the credential orphaned and `foreign_key_check` reports it.

### Amendments (accepted 2026-12-24)

None falsifies an R-ruling. These amend or sharpen one; each recommendation below was accepted:

1. **R4/R5, `UPDATE`.** R5 lists `UPDATE ... FROM` as the problem; the engine also refuses any alias
   on an `UPDATE` target, so the rewrite is de-aliasing plus a table-qualified `WHERE`, not only a new
   guard shape. *Recommend:* amend the R5 row to name the IN-subselect, the `EXISTS` for the
   cascade restores, the unaliased target and `RETURNING *`, and state it in
   `conventions.md` at slice 6. Settles "slice 0 settles the shape".
2. **R5, `= ANY` to `sqlc.slice`.** A `sqlc.arg` after a `sqlc.slice` mis-binds silently, and 10 of the
   27 queries are written that way. *Recommend:* amend R5 with the rule "every scalar parameter before
   the slice, or plain `?` throughout" and add a guard test that fails any query with a `sqlc.arg`
   after a `sqlc.slice`, in slice 6; the Postgres-side `$n` numbering cannot catch it earlier.
3. **R3, `CHECK` forms.** The date and instant forms as written refuse `NULL`, and the `IS NOT NULL`
   leg cannot be dropped. *Recommend:* amend R3 to give the nullable form (`x IS NULL OR (...)`) and
   note that `STRICT` coerces `2.0` and `'12'`, so the Go types own refusing non-integral and
   non-numeric input (R1's round-trip test already covers the types).
4. **R4, aggregates.** Casting `MAX` fixes `interface{}`, but a cast drops the column's type override
   and a cast `MAX` over no rows fails to scan. *Recommend:* amend R4's "every aggregate is cast" to
   "cast and, where the set can be empty, `COALESCE`d or read as nullable".
5. **R4, `_txlock=immediate` and the busy timeout.** The refusal at `BEGIN` is correct but arrives
   after the full 5 s `busy_timeout`, so a second process (`reset-password`, `session-token`,
   `seed-e2e`) against a busy server waits 5 s and then fails at `BEGIN`; the proving test costs
   5 s. *Recommend:* accept as is (it is the intended failure mode) and say so in R4; a test hook
   for a shorter timeout is optional.

Smaller notes, no call needed: the pure-ASCII trap is worse than R4 says (every later statement in a
file is garbled, not one byte); `synchronous(FULL)` is also the driver's default, so the pragma pins
rather than changes it; sqlc infers a parameter's type from its first use, so `now` used first in
`deleted_at` comes out nullable and `month_start` is a date in one query and a nullable date in
another; the foreign-Household cascade-restore case the oracle needed (above) should be checked against
the Postgres suites; and a `libc`/`sqlite` drift test can compare `go list -m` against the `modernc.org/sqlite`
`go.mod`, where v1.64.0 pins `libc` v1.80.1.
