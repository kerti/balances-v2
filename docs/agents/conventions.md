# Codebase conventions

Tactical rules that are load-bearing but don't rise to an ADR: if you break one, something quietly
stops working or a future change gets harder. ADRs (`docs/adr/`) hold the decisions with alternatives
and consequences; `CONTEXT.md` holds the domain language; this file holds the "when you touch X, also
do Y" knowledge that has nowhere else to live.

Split out of `HANDOFF.md` (ADR-0029 amendment, 2026-08-04) — these are project instruction, not live
working state, and they belong next to the other `docs/agents/*` references CLAUDE.md indexes.

## Conventions to keep, not to break

Not ADRs because they're tactical, but load-bearing:

- **One snapshot table per position group** (ADR-0022). Don't merge them or build a polymorphic
  snapshot table.
- **Belt + suspenders tenancy.** Every SQL query touching a position-related table filters by
  `household_id` *in SQL*, not just middleware. Snapshot queries JOIN the parent table to verify
  ownership. Pattern: `backend/queries/asset_snapshots.sql`. A query that takes an **array of ids**
  (`= ANY(...)`) filters the household too, through the parent join, even when the caller built the
  list from a household-scoped read; write the household scalar *before* the array (ADR-0060 R5,
  INV-TENANCY-14).
- **Name lists order `lower(name) COLLATE "C", id`** (ADR-0060 R5, INV-PRESENTATION-40): ASCII
  case-insensitive, `id` breaks ties, non-ASCII names after `z`. Never a bare `ORDER BY display_name`,
  whose result depends on the database's locale.
- **Subtype guards.** For entities in a shared table (`assets`, `investments`), `Delete{Subtype}` and
  `Update{Subtype}` must verify the subtype before mutating. See `DeleteBankAccount` calling
  `GetBankAccount` first, `DeleteStock` calling `GetStock` first.
- **Investment subtype→snapshot-shape validation lives in the repo, not the DB.**
  `validateInvestmentSnapshotShape(subtype, quantity, pricePerUnit, accruedInterest)` switches on
  subtype and returns `ErrInvalidSnapshotShape` on a wrong value-column combo. The DB CHECK only
  enforces "exactly one shape." Adding a subtype: update both this switch and the `subtype` CHECK in
  the baseline migration's investments table.
- **Transaction wrapping.** No `pool.Begin` in `Create{Liability|Receivable}` (no extension table to
  also write). **Wrap when there is** (e.g. `CreateBankAccount` writes assets + bank_account_details).
  Applies to all five investment subtypes.
- **Instants and ids come from Go, one clock reading per unit of work** (ADR-0060 R2). No query reads
  `now()` or `CURRENT_DATE` or relies on a `DEFAULT now()` / `gen_random_uuid()`: every `INSERT` supplies
  its `id` (`uuid.New()`) and its `created_at` / `updated_at`, every `UPDATE` that stamps an instant takes
  it as the `now` parameter, and `queries_guard_test.go` (`internal/dbtx`) fails a query that does not.
  **Open a transaction with `dbtx.Begin(ctx, pool, clock)`, never `pool.Begin`, and hand `tx.Now` to
  every statement in it**: the helper begins first (every write transaction is `BEGIN IMMEDIATE`, so
  the begin is the wait for the one writer's lock) and reads the clock once afterwards, because a reading taken
  *before* that wait would date a row earlier than one a competing transaction committed meanwhile. Never call the
  clock a second time inside a unit: the cascade-undo queries (`s.deleted_at = p.deleted_at`) and
  `archivedWith` (a displaced Snapshot's `deleted_at` equals its replacement's `created_at`) find rows by
  the **identical** instant. A helper called from inside a unit takes `now` as a parameter (see
  `snapshotUndoOps`, `closeSnapshotOps`, `assignTag`); a single-statement write reads `r.clock.Now()` once.
  A fixture or test that calls the generated queries directly passes `testutil.Now()`. Repos take
  `repo.WithClock(fn)` (default `time.Now`); a fake clock advances once per reading, so "once per unit of
  work" is checkable. Instants are coarse (milliseconds: `Instant` truncates on write), so equal instants are ordinary:
  every `ORDER BY` on an instant ends in `, id`, and a staleness check counts equality as stale
  (`needsRegen`). "This month" is `currentMonthIn`: the first of the month at the clock in the requesting
  User's `time_zone`, never the database session's.
- **The data layer is `database/sql`** (ADR-0018 amendment, ADR-0060 slice 4): repos hold a `*sql.DB`,
  a transaction is `*sql.Tx` (`dbtx.Tx` embeds one: hand `tx.Tx` to `Queries.WithTx`), no-row is
  `sql.ErrNoRows`. A column that holds an instant is `dbtime.Instant` (`{Time, Valid}`, always UTC, the
  `Valid` flag is NULL) and the clock hands one over as `dbtx.Timestamp` / `tx.Now`; never a bare
  `time.Time` for an instant. `dbtime.Date` is the calendar-day type for every date column (`{Time, Valid}`,
  midnight UTC, a `YYYY-MM-DD` text in the file; JSON and the Backup are unchanged). `Instant.Truncated()` is
  the millisecond cut `Instant.Value` applies on write. An id-array parameter is a `sqlc.slice`, and **every
  scalar parameter comes before it** (`sqlc.arg` after a slice silently mis-binds;
  `TestQueries_NoScalarParameterFollowsASlice`). `sqlc.yaml` has one override per typed column
  (`TestSqlcOverridesCoverEveryTypedColumn`): a **new column of a typed kind needs its override** in the same
  change, or it comes out a bare string or int64. A nullable `TEXT` is a pointer, a JSON column is
  `dbjson.Text` (a `[]byte` binds as a BLOB, which a STRICT TEXT column refuses). Inside an upsert's
  `DO UPDATE SET` write `EXCLUDED.col`, never `sqlc.arg(...)` (sqlc leaves it unexpanded and the statement
  fails to prepare); query files are pure ASCII; every aggregate is cast, and `COALESCE`d where the set can be
  empty. `TestEveryGeneratedQueryPreparesAgainstTheBaseline` catches the rest.
- **A transaction owns the only connection, and the guard enforces it** (ADR-0060 R4). The pool is one
  connection, so a call inside a unit of work that goes to the pool waits on a connection its own caller holds
  and nothing fails: the request hangs. `dbtx.Begin` returns a context marked as inside a transaction, and
  `dbtx.NewQueries(pool)` (the only way to build pool-bound `Queries`) panics the moment a marked context
  reaches it, in production as well as tests. Inside a unit, use `Queries.WithTx(tx.Tx)` and pass the
  returned `ctx` on; never `r.q.X(ctx, ...)` on the pool. The mark lifts at Commit or Rollback.
- **Every column is checked by the schema, and the rebuild is a recipe** (ADR-0060 R3, R8). A STRICT table, a
  range `CHECK` per scaled column, the date and instant form `CHECK`s and every enum `CHECK` (named as the
  Postgres chain named it) are the second layer behind the Go validators. SQLite has no `ALTER COLUMN`, so
  **widening an enum `CHECK` or changing a column is a table rebuild**, and a rebuild has a sharp edge: with
  `foreign_keys` on, `DROP TABLE x` runs an implicit `DELETE FROM x`, which fires `ON DELETE CASCADE` and
  silently deletes the rows that hang off it (`local_credentials` off `users`). The safe recipe:
  1. mark the migration file `-- +goose NO TRANSACTION` (`PRAGMA foreign_keys` is a no-op inside a transaction);
  2. `PRAGMA foreign_keys = OFF`;
  3. in one explicit transaction: create `x_new` with the new definition, copy the rows, drop `x`, rename
     `x_new` to `x`, recreate its indexes;
  4. `PRAGMA foreign_key_check` returns no rows, else roll back;
  5. commit, then `PRAGMA foreign_keys = ON` (the pool's one connection keeps the setting; the DSN only
     applies it to new connections). Update the table's override entries, the parity inventory and the
     `scaled.Columns` row if the change touches them. After the first production release the chain is
     append-only (ADR-0033).
- **Every environment variable takes the `BALANCES_` prefix** (ADR-0060 R10), wherever it is read: the
  settings in `config.go`, `BALANCES_PORT` in the healthcheck and the Vite config, the dev and test tooling's
  (`BALANCES_MOCK_OIDC_*`, `BALANCES_E2E_*`, `BALANCES_MINT_GOLDEN`). A new variable gets the prefix and an
  `env:"BALANCES_..."` tag (`TestConfig_EveryEnvTagIsPrefixed`); a variable renamed later keeps its old name in
  `internal/config/refused.go`, the **one** list of pre-rename names (boot refuses any that is set, naming the
  new name and the upgrade section of SELF-HOSTING.md; `TestRefusedNames_MapToACurrentNameOrAreRetired` holds it against
  `Config`). What Vite may copy into the bundle takes `BALANCES_VITE_` and `envPrefix` is exactly
  `'BALANCES_VITE_'`, **never `'BALANCES_'`** (it would publish every server secret; pinned by
  `viteEnvPrefix.test.ts`). Platform variables (`CI`) and `make`-only ones (`E2E_ARGS`) keep their names.
  `DEMO_RESET_TOKEN` keeps its name until the demo's reset endpoint goes (#1079).
- **A test database is a file** (ADR-0021 amendment). `testutil.NewTestDB(t)` copies a once-migrated template
  into `t.TempDir()` and opens it through `dbconn.Open`, the constructor `serve` uses, so the pragmas, the one
  connection and the pool guard are live in every test. Raw SQL in a test is SQLite's: `?N` parameters, no
  casts, `strftime`/`date()`, `pragma_table_info`. A raw `time.Time` argument binds badly: wrap it in
  `dbtime.NewInstant` / `dbtime.NewDate`, and read a decimal column through `scaled.Num4` / `Num8`. Instants
  are milliseconds, so two writes in one millisecond tie: a test that asserts an order or a staleness
  between back-to-back writes gives the repo a strictly increasing clock (`distinct()` in
  `internal/repo/ticker_test.go`) or waits a couple of milliseconds.
- **Database errors are read through `internal/dberr`, and nowhere else.** `dberr.Classify(err)` returns
  unique, primary key, check or foreign key (`dberr.IsUnique` for the common case); never match a SQLSTATE, a
  constraint's name or the message text, because SQLite's errors carry no constraint name (ADR-0060 R5). A rule
  that needs to know *which* unique index or CHECK fired is checked in Go before the write (the as-of-in-month
  rule is `checkAsOfInMonth`, the one-live-Snapshot-per-month rule is a read of `Get*SnapshotAtMonth` in the
  create's own transaction, both in `repo/snapshot_check.go`); the constraint stays as the backstop, and a
  violation nobody expected is a wrapped 500, never a guessed 409. A pre-check runs after the ownership read, so
  a foreign id is a 404 whatever the date or the month say. Mapping a violation to a sentinel is fine only where
  the table has exactly one constraint of that kind that can fire (a tag's name, an FX rate's month).
- **Snapshot UI is split by shape (three forks).** Amount-only (asset, liability, receivable) →
  `Create/EditSnapshotDialog` + `SnapshotRow`. Quantity+price (stock, mutual_fund, gold) →
  `Create/EditQuantityPriceSnapshotDialog` + `QuantityPriceSnapshotRow`. Accrued-interest (bond,
  time_deposit) → `Create/EditAccruedInterestSnapshotDialog` + `AccruedInterestSnapshotRow`. Each
  fork's `useMutation` is owned by the parent detail page and passed in as props. Convention: **name
  by shape, not by group** — new subtype sharing a shape reuses its dialog set; new shape forks.
  The `Create*SnapshotDialog` is the one **Record snapshot** button (#788): the parent passes the live
  `snapshots` plus **both** the create and the update mutation. An empty month writes through create;
  a month that already has a value is a replace and writes through the *update* mutation (the Edit
  `PATCH`, so ADR-0058's archive + Undo toast come for free), never a second POST. Month switching,
  prefill and "Same as last month" live in `useRecordSnapshotForm` + `lib/recordSnapshot.ts`; a new
  shape reuses them and the `LastRecordedHint` / replace notice in the form body. "Update {Mon}
  holding →" (a Buy/Sell toast, the quantity-mismatch banner; #830) reaches the dialog through
  `lib/recordSnapshotRequest` (a per-detail-page context; the dialog calls `useOnRecordRequest`): it only
  **opens** the dialog prefilled, never saves — a new snapshot shape wires the same hook. Within the accrued
  fork a **time deposit takes one Value** (#844): the parent passes `principal` (from the TD detail
  payload) and the form swaps to one input plus a read-only "of which interest"; the server derives
  `accrued_interest = Value − principal` (INV-SNAPSHOTS-17) and the client sends none. Bonds pass no
  `principal` and keep the total + accrued pair. The bulk accrued screen does the same per row
  (`EntryGroupConfig.shapeFor` → `timeDepositShape(row.principal)`; the entry list carries `principal`).
- **Phone snapshot history is an explicit exception to the labelled-card grammar (#952).** ADR-0050's
  "wide table → stacked cards" / #849 puts a label on every value, but the three `*SnapshotCard`
  renderers are compact divided rows instead (`CompactSnapshotRow`): `month · total value · ⋯`, a muted
  truncated `statement date · note` line only when either exists, and quantity × price / principal + accrued behind a tap
  (button with `aria-expanded`; plain rows don't expand). Don't "fix" them back to labelled cards;
  desktop tables are unchanged. INV-PRESENTATION-36.
- **Transaction UI is split by shape (four forks).** Trade (Buy/Sell) →
  `Create/EditTradeTransactionDialog`; CashIncome (Coupon/Dividend/Distribution) →
  `Create/EditCashIncomeTransactionDialog`; Fee → `Create/EditFeeTransactionDialog`; Maturity →
  `Create/EditMaturityTransactionDialog`. **One shared `TransactionRow`** routes to the right Edit
  dialog via switch on `transaction.transaction_type` (the backend update endpoint is unified — one
  route, one updateMutation per page). Dialogs covering multiple types take a `txnType` prop rather
  than splitting per type. New shape → fork + add a branch to `TransactionRow`.
- **Income is a flat flow event, distinct from positions.** No subtype, extension tables, snapshots,
  transactions, or lifecycle (`status`/`terminated_at`/`termination_note`). The mass-noun route is
  `/api/income` (singular collection) — diverges from the plural convention because "incomes" reads as
  a count noun we don't intend. Ownership defaults to **Sole + current user** in the Create dialog (vs
  the position-level Joint default) — the salary-dominant case argued for it (M4.5 grilling). Category
  is mutable post-create (all categories share one row shape, unlike
  `investment_transactions.transaction_type` which would invalidate the DB CHECK). Adding income
  categories: extend the income CHECK in the baseline migration, the validator `oneof=…` tag in both
  `createReq` and `updateReq` in `internal/income/income.go`, the `IncomeCategory` union in
  `api/types.ts`, and the `categoryOptions.<key>` labels in both locale catalogs
  (`locales/{en,id}/income.json`) — no `CATEGORY_LABEL` TS map anymore (i18n sweep, #11). Note
  `regularity` (`routine`/`incidental`) is an independent stored field with its own `oneof` validator,
  not derived from category.
- **Transaction validation is two-layer.** DB CHECK enforces type→shape integrity (`buy/sell` rows
  need quantity AND price_per_unit). The repo's `validateInvestmentTransactionType(subtype, type)`
  enforces the subtype→type matrix (`Coupon` only on Bond); `validateInvestmentTransactionShape`
  re-checks the shape combo with friendlier messages. Adding a type or subtype: update the type-enum
  CHECK in the baseline migration's investment_transactions table, the per-type WHEN branch in the
  same CHECK, and the `allowed` matrix + switch in the two repo helpers. Surfaces as
  `ErrInvalidTransactionType` or `ErrInvalidTransactionShape`, both 400.
- **`transaction_type` is immutable post-create.** Update payload omits it. To change a type, delete
  and re-create — changing it would invalidate the shape.
- **`SnapshotChart` is shared.** Don't fork per group — it's already generic over `{year_month,
  amount}[]`.
- **Title Case** for nav labels, page H1s, data-section card titles. **Sentence case** for
  descriptions, empty-state messages, verb-phrase button labels. See M4.1 close commit.
- **Routing is React Router** (ADR-0025). URLs mirror the domain hierarchy; every path comes from
  `src/lib/routes.ts` constants/builders, never a literal string — the deliberate link-safety
  convention (stand-in for a type-safe router). Screens/details stay router-unaware (their
  `onSelect`/`onBack`/id-prop contract is unchanged); the `ListRoute`/`DetailRoute` wrappers in
  `App.tsx` bridge them to `useNavigate`/`useParams`. Adding a route = a `routes.ts` entry + one
  wrapper line; don't reach for `useNavigate` inside a screen.
- **Nav is the shadcn Sidebar** (`AppSidebar`, data-driven from a single `NAV` array): persistent on
  desktop, drawer on phones. Subtyped groups (Assets, Liabilities, Investments) show always-expanded
  sub-items and get a **group home** page (`/assets`, `/liabilities`, `/investments`). `/investments`
  is a real dashboard (`InvestmentsHome`, cost-basis + time-series + pie/stack charts, #14); `/assets`
  + `/liabilities` are still placeholder stubs awaiting per-group dashboards. Flat groups (Receivables,
  Income) list at their root path, no home. Liability **detail nests under its subtype**
  (`/liabilities/personal/:id`) so the dynamic `:id` never overlaps the literal subtype segments. Add
  a destination = add it to `NAV`.
- **E2E navigates by URL.** Specs `goto('/path')` to enter a screen; for mid-test nav that must avoid
  a reload, click persistent sidebar `link`s (the old `getByRole('tab', …)` nav is gone). See
  `rebuild.spec` (preserves client-side `['reports']` invalidation) and `currency-display.spec`.
- **Reports auto-invalidate after every write.** A global `MutationCache` in `main.tsx` calls
  `invalidateQueries({ queryKey: ['reports'] })` on every successful mutation, so monthly reports +
  dashboard regenerate lazily on next read (ADR-0006) without each hook opting in. Don't hand-wire
  per-screen `['reports']` invalidation; keep report-feeding queries under the `['reports']` key
  prefix so they're swept.
- **React Query useEffect gotcha.** Never put a `useMutation` result in a `useEffect` deps array —
  it's recreated every render and will loop. Edit dialogs sidestep this (no `useEffect`; form state
  seeded from the entity prop with `key={entity.id}` remount); keep it that way.
- **Decimals are strings on the wire**, `decimal.Decimal` in Go, scaled `INTEGER` in the file (ADR-0060 R1).
  Three precision shapes (ADR-0011): 4 decimals for monetary amounts, 8 for instrument quantities **and**
  rates/FX. Lone exception: `gold_details.purity` is 4 decimals with a 0-1 range. A new quantity column takes
  8, not 4.
- **The application owns every decimal's range** (ADR-0060 R1, ADR-0011 amendment). `internal/scaled` holds
  the ranges once (`scaled.Columns`, one row per decimal column; a column the schema has that the table lacks,
  or a range that differs from its `BETWEEN` check, fails `TestColumns_matchTheSQLiteSchema` and
  `TestColumns_schemaRangesAreTheTableRanges`), the two scales (`Fixed4`, `Fixed8`) and the column types
  generated code uses (`Num4`, `Num8`: a `decimal.Decimal` that quantises on `Value`, so a figure the column
  cannot hold fails at the write, not as a CHECK message). A **new decimal
  column** gets a row there; a **new request field** carries the validator tag of its column's kind, `money`
  (12 integer digits, 4 decimals), `dec8` (10, 8) or `purity`, enforced by `TestEveryHandlerDecimalCarriesARangeTag`;
  `WriteValidation` answers a failed tag 422 `VALUE_OUT_OF_RANGE`. A figure **derived** from stored ones is
  range-checked where it is derived (`snapshotamount.QuantityPriceChecked`), never left for the database to refuse.
  A spreadsheet cell past its range is a row error, a Backup decimal outside its column or past its scale is
  refused before any wipe (`validateDecimals`), and a materialised report figure past 14 digits fails the
  regeneration with `ErrReportFigureOverflow` (a 500, nothing stored). Float never touches a stored or summed value.
- **Restore names every column, so a new column or a new self-referential foreign key is a Restore change**
  (ADR-0060 R7, ADR-0036 amendment). `internal/backup/restore_load.go` loads the decoded envelope as typed
  `INSERT`s, one `loadSections` row per section: its `columns` must be every field of the row struct (JSON name
  = column name) except that table's `twoPassColumns`. A **new column** goes in its section's list
  (`TestLoadSections_EveryFieldReachesAStatement` fails until it does); a **new foreign key to its own table, or
  round a cycle,** goes in `twoPassColumns` and out of the section's `columns`
  (`TestSchemaForeignKeys_EverySelfReferenceAndCycleIsTwoPass` fails until it does). Pass 2 sets only those
  columns, so `updated_at` (ADR-0006's watermark) never moves. The path is plain `INSERT`/`UPDATE` with `?n`
  placeholders and no engine-specific feature: keep it so. A **new NOT NULL column** is required of every row of a
  file as soon as sqlc generates its non-pointer field (`restore_required.go`; a nullable `Instant` goes in
  `nullableInstants`); one a transform backfills goes in `absentBefore` with its version, and its label in
  `errors.json` (`BACKUP_SECTION` / `BACKUP_FIELD`, pinned by `backupRequiredFields.json`).
- **SQL does not multiply or divide scaled columns** (ADR-0060 R1): the product of two scaled integers has
  no column's scale. Products, ratios and FX conversion stay in Go on `shopspring/decimal`. Comparison,
  `ORDER BY` and a `SUM` over one column are fine (a `SUM` past `int64` raises, never wraps). Nothing does this
  today; the rule is for the next query that wants to.
- **Rates are stored as percentage** (e.g. `5.5` for 5.5%), not a decimal fraction. Frontend
  reads/writes the same number the user sees — no client-side scaling. Applies to
  `liabilities.interest_rate`, `property_details.annual_appreciation_rate`,
  `vehicle_details.annual_depreciation_rate`, `bond_details.coupon_rate`,
  `time_deposit_details.interest_rate`.
- **Maturity urgency styling** (`lib/maturity.ts`): 4 states, 3 colour treatments — default (>90d,
  muted) and matured (<0d, muted + ⚠ prefix) share `text-muted-foreground`; approaching (≤90d, bold)
  and imminent (≤30d, bold + amber, countdown format) are the two distinct accents. States differ by
  label even where colour repeats. Used by **Bond + TimeDeposit list rows only** — detail pages
  dropped the inline urgency label (#55) and just show `formatDate(maturity_date)`. List rows
  **suppress the label when terminated** (`!terminated && …`). Don't reinvent the date-comparison
  logic inline.
- **Soft-delete everything**, including snapshots (ADR-0007). Hard-delete is not a UI feature — "can
  be undone via the database" is the line in confirm dialogs.
- **Every single-item DELETE route has an Undo twin, except tag delete** (ADR-0058 §2; a tag delete clears
  every Position's `tag_id` with no record, so it keeps its confirm dialog and has no undo): `POST …/{id}/undo-delete`
  clears `deleted_at` on that one row, and each snapshot group adds `POST …/snapshots/{snapshotID}/undo-replace`
  (body `{"replacement_id"}`). Both are mounted with `httpundo.Delete` / `httpundo.Replace` beside the
  DELETE route and answer 204. Moving a snapshot to another month (#791) is a replace across two slots,
  so it has its own pair, mounted with `httpmove.Move` / `httpmove.Undo`: `POST …/snapshots/{id}/move`
  (body `{"year_month"}`, 200 with the new row and `replaced_id` for the displaced target) and
  `POST …/snapshots/{originalId}/undo-move` (body `{"moved_id","displaced_id"?}`, 204). The client
  derives the group's routes and query keys from the row's parent id (`lib/snapshotMove.ts`), so the
  Edit dialogs of all three shapes mount one `MoveSnapshotDialog` without a fourth mutation prop. A new deletable entity needs a restore query that carries the same
  household filter and bumps `updated_at` (the report watermark's only trigger), a repo method that maps
  `unique_violation` to `ErrUndoSlotTaken`, and the route. A position undo un-cascades children by the
  parent's own `deleted_at`, never "all archived children". An investment snapshot or transaction restore re-checks the bond / time-deposit term window on the restored row inside the same transaction (`checkRestoredSnapshotMonths` / `checkRestoredTransaction`, #1002), so a new restore path on a window-bound position needs the same call. Mount must stay safe on a nil `*Handlers`
  (the httpserver test mounts without a repo), so pass `h.repository` plus a method expression, not
  `h.repo.Method`.
- **The demo household's history is hand-written, not generated** (`backend/internal/backup/demo_seed_data.go`,
  ADR-0041). Every series is a literal table of year rows (oldest first, "6 years ago" … "this year")
  by calendar month, read through `demoSlot`, so the 72-month window rolls forward nightly while THR stays
  in April and school fees in July; events are keyed `at(yearsBack, month)`. Money is whole IDR (USD tables
  in cents, inflation in hundredths of a percent) — no formulas. The Everyday Checking row is written to
  reconcile with every other table (INV-FINANCE-28): change income, a trade, a debt or savings balance and
  you must re-balance checking by the same amount, or `TestSeedDemoData_Reconciles` goes red (derived Living
  Expenses leave the plausible band). A position bought mid-history zeroes its table before its placement
  slot; its placement and maturity must stay inside the window for every month "now" can be. Stale,
  closed and matured positions go through the real paths, never raw rows: `demoNotUpdated` (name → trailing
  months with no snapshot, so the report flags it stale), a sold vehicle / stock closed with
  `UpdateAssetLifecycle` / `UpdateInvestmentLifecycle` (+ `InvestmentSettlement`), a rolled time deposit via a
  Maturity transaction (`rolled_to_new`) and a successor created with `RolledFromInvestmentID`, a paid-out one
  via the lifecycle flip with a settlement. Their tables are zero from the closing month on (the flip writes
  the zero close snapshot), and a cash settlement (sale proceeds, maturity payout) lands in the checking row.
- **Backend lint is enforced.** `golangci-lint run` from `backend/` must be clean. Config at repo
  root in `.golangci.yml`. `revive`'s `exported` and `package-comments` rules are deliberately
  disabled — don't reintroduce godoc-on-every-export expectations for application code. New shared
  blank imports (e.g. SQL drivers) need a justifying comment.
- **Frontend lint is enforced.** `npm run lint` from `frontend/` must be clean.
  `react-refresh/only-export-components` is disabled for `components/ui/**` (shadcn-generated).
  `react-hooks/set-state-in-effect` is enforced everywhere else — no `setState` inside `useEffect`
  body.
- **Indonesian copy follows `docs/glossary-id.md`** — the canonical EN↔ID dictionary
  (Liability→Liabilitas, Receivable→Piutang, Snapshot stays English, etc.). New term lands → extend
  the glossary in the same PR; don't decide translations inline in catalog JSON.
- **Pagination clamp is derived during render**, not in an effect: `const effectivePage =
  Math.min(page, totalPages)`. Use `effectivePage` for slicing and the `PaginationControls page`
  prop; keep raw `setPage` for click handlers. Don't reintroduce `useEffect(() => if (page >
  totalPages) setPage(totalPages))`.
- **Create and Edit share one form body per entity** (#840): `components/dialogs/forms/<Entity>Form.tsx`
  exports `<Entity>FormBody` taking `mode: "create" | "edit"`; the `Create*`/`Edit*` dialogs own only
  state, mutation and payload. Fields that can't change after creation (currency, liability subtype,
  snapshot month) stay in their slot, disabled in Edit; Create-only inputs (a bond's opening face value
  and placement date) are the sole layout difference. Rate/tag dialogs (`FxRateDialog`,
  `InflationRateDialog`, `TagDialog`) take `mode` the same way. Every row gets a `⋯` menu with icon items
  (`RowActionsMenu` and its snapshot/transaction/income siblings) — no icon-only pencil/trash and no
  inline create/edit forms.
- **Every form dialog is a `ValidatedForm`** (#824, ADR-0058 §5). Never disable submit for an invalid
  form; express rules as native constraints (`required`, `min`, `max`) or the `validate` prop, keyed by
  field `id`. A server code that belongs to a field goes in `FIELD_FOR_CODE` (`lib/formErrors.ts`);
  anything else renders through `<FormError />`, not a toast. Fields need an `id` to get a message.
- **Edit dialogs do not reset form state via `useEffect`.** Initial form state comes from the entity
  prop in `useState(() => toForm(entity))` or inline initializer. Parents pass `key={entity.id}` so
  React remounts on entity switch. Within the same entity, form state persists across
  open/cancel/reopen — by design.
- **Defer cleanup that returns an error must swallow it explicitly**: `defer func() { _ =
  tx.Rollback() }()`. Applies to `sql.Tx.Rollback` (which takes no context, unlike pgx's), `sql.DB.Close()`
  and `sql.Rows.Close()`. errcheck catches the bare form. `Rollback` after a successful `Commit` is a
  no-op returning `sql.ErrTxDone`, which is why the swallow is safe.
- **E2E selectors use `data-testid` over structural DOM traversal.** Specs target interacted/asserted
  elements via `page.getByTestId('...')` with a matching `data-testid` on the DOM node, never tag/CSS
  locators or `.filter({hasText})` chains. Test IDs are an explicit component↔spec contract that
  survives copy edits, restyling, and shadcn quirks (e.g. `CardTitle` is a `<div>`, not a heading).
  **No spec uses `page.locator()` structural selectors.** Stable role/label selectors
  (`getByRole('button'|'link')`, `getByLabel` on properly-associated inputs) and `getByText` for
  stable copy are fine; the point is to ban brittle structural traversal, not to testid every button.
  New structural-locator need → add a test id. **Lone exception:** `theme.spec.ts` uses
  `page.locator('html')` to assert the dark-mode class on the root element (can't carry a test id).
- **Tenancy test pattern**: every group's `*_tenancy_test.go` covers both the cross-tenant rejection
  path (bob attempts X, expects `ErrNotFound`) and the alice-side happy-path CRUD success (update +
  delete on entity and snapshot, then verify Get/List). Cross-tenant alone leaves
  `Update*`/`Delete*`/`softDeleteAsset` success branches uncovered (the rejection short-circuits at
  the GetX guard). **List must be tested with the entity still present** (alice creates entity +
  snapshot, lists, asserts shape) — testing only the post-delete empty list leaves the
  detail+snapshot join loop in `List*` unexercised.
- **HTTP error responses ship the ADR-0027 envelope.** Every 4xx/5xx from `internal/*` goes through
  `internal/httperr` (`Write` / `WriteRepo` / `WriteValidation`) and ships `{"code": "<CODE>", "args":
  {...}}` — never raw `http.Error(...)`. Codes are the wire contract; human copy lives in the FE i18n
  catalogs (`errors:code.<CODE>`); no `message` field on the wire. Sentinel error vars live in
  `internal/errs` (leaf, dependency-free); `internal/repo/errors.go` re-exports them via aliases so
  `repo.ErrFoo` keeps working at call sites. **Exceptions:** the OAuth callback flow in
  `internal/auth/handlers.go:handleCallback` (redirect-based) and the mock OIDC subcommand in
  `cmd/balances/mockoidc.go` (dev-only) keep plain `http.Error` bodies. New handlers reach for
  `httperr.Write(w, status, code, args)`, not `http.Error`. New validator-emitted errors need only the
  catalog entry — `WriteValidation` handles field/rule extraction via the JSON-tag-name func
  registered by `httperr.NewValidator()`. Repo's `ErrUnauthenticated` stays deliberately unmapped
  (RequireAuth gates every route, so a repo seeing no user is a server bug, not a client error — falls
  through to 500 INTERNAL). Adding a code: declare it in `internal/httperr/codes.go` + emit it + add
  the catalog entry in both locales. `WriteRepo` maps `errs.ErrValueOutOfRange` (raised from Go by the range check above, never read off a database
  CHECK message) to 422 `VALUE_OUT_OF_RANGE`; the clients that read a 422 as *data* (snapshot/create importers, bulk entry)
  check `isEnvelope` first and throw it, so a new 422 envelope code needs no further client wiring.

- **Files reach the user through `triggerDownload`, never an in-app link** (ADR-0055). Inside the
  installed iOS PWA a same-origin `<a href="/api/...">` replaces the app window (`download`/`target`
  ignored, no way back); a fetched `Blob` via `blob:` opens iOS's file viewer instead. The service
  worker caches the **shell only** — don't add `runtimeCaching`, and add any new server-owned path
  prefix to `navigateFallbackDenylist` in `vite.config.ts`.
- **No raw red/green/amber/emerald/rose Tailwind colour classes** outside `components/ui/` and the
  allowlisted palettes in `frontend/scripts/check-colour-classes.mjs` (run by `npm run lint`, so by
  `make check`). Use `text-positive`/`text-negative` (direction), `text-warning` / `<Callout>`
  (warning), `--primary` (changed). Extend the allowlist only for a category/tag palette.
- **Accessibility target is WCAG 2.1 AA** (#375). `frontend/e2e/axe.ts` gates the serious/critical
  A+AA violations on the @smoke screens; the rest of AA is the bar for review, not yet automated.
  A chart is an SVG a screen reader can't read, so every chart `*Impl.tsx` renders a
  `ChartDataTable` (visually hidden, every row regardless of zoom) with the figures the tooltip
  shows. A new chart gets one too.
