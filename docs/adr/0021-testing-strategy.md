# Testing strategy

The testing approach is shaped by two non-negotiable constraints: ADR-0005's tenancy threat model
requires multi-Household leak tests against a real database from day one, and the project's value is
concentrated in a handful of financial computations that must be correct. Everything else is
calibrated to maximise signal per minute of test maintenance — modest coverage on plumbing, heavy
coverage on calculations and tenancy.

## Backend

### Test database: `testcontainers-go`

Integration tests run against a real Postgres container, started once per test binary (Go
package) and shared by every test in it — `internal/testutil.NewTestDB`.

- Programmatic Docker management; same setup works on local OrbStack and on any CI runner with
  Docker available.
- The ~2–5s container startup **and** the migration run are paid once per package — a `sync.Once`
  in `internal/testutil` — not per test function.
- Tests are isolated by **truncating every application table between them**, not by
  transaction-wrapping. Each `NewTestDB` call runs `TRUNCATE … RESTART IDENTITY CASCADE` over all
  `public` tables except goose's `goose_db_version`, so every test opens on an empty but
  still-migrated schema. The table list is read from the catalog, so a new migration's tables are
  swept automatically with no test change. Tests within a package run sequentially (none call
  `t.Parallel`), so the shared pool needs no locking.
- Truncate-between rather than a per-test outer transaction is deliberate: the code under test is
  itself transactional (restore/erasure wipe-and-load, the reset set-password consume) and reaches
  for multiple pooled connections, both of which a wrapping `BEGIN…ROLLBACK` would mask or
  deadlock. The cost is that a test must not leak rows another relies on, which the blanket
  truncate makes moot.
- Migrations are applied to the fresh container at startup using the same goose runner (ADR-0019)
  the app uses, against the embedded migration FS the app ships — so tests run bit-identical schema.

**Considered alternatives:**
- A long-running docker-compose Postgres shared by all test runs. Faster local loop, but tests
  become responsible for their own cleanup, and a teardown bug silently pollutes later tests.
  Rejected for the flake risk.
- Schema-per-test in one DB. Mid-speed and clean, but more plumbing than testcontainers'
  programmatic API. Rejected as more work for the same result.

### Assertions: stdlib `testing` + `google/go-cmp`

> **Amended 2026-10-07:** the `go-cmp` half was never adopted — assertions are stdlib-only. See the
> amendment at the end.

Scalar checks use plain `if`-and-`t.Errorf`. Structural checks use `cmp.Diff(want, got)` — semantic
diffs are excellent for spotting wrong fields in financial calculation outputs.

**Considered alternatives:**
- `testify/assert` + `testify/require`. Most popular Go assertion library; ergonomic. Rejected —
  community has been migrating away since ~2020; the DSL hides line-of-failure details, and
  structural diffs are weaker than `cmp.Diff`'s. Defensible if a future maintainer strongly prefers,
  but starting plain is cleaner.

### What gets tested, in priority order

1. **Heavy — financial calculations.** Net worth aggregation, comprehensive-income identity
   (ADR-0008), investment-return formula, carry-forward semantics, FX conversions,
   materialized-report generation and staleness regeneration. These are the *value* of the app;
   they're pure functions that test cheaply. Target ~80%+ coverage of the calculation code —
   which lives in `internal/repo/monthly_reports_engine.go`, `internal/reports/`, and
   `internal/income/` (an `internal/finance/` package was anticipated here but never created).
2. **Heavy — tenancy isolation.** For every endpoint that touches per-Household data, a test
   verifies that requests authenticated as a different Household see zero rows. ADR-0005's threat
   model is a one-line failure away if a repository ever forgets its `household_id` filter.
3. **Medium — handlers.** Happy path plus a representative validation-failure case per endpoint.
   Don't aim for every error branch.
4. **Light — repositories.** Wrapping logic gets light coverage; covered transitively by handler
   integration tests.
5. **Skip — trivial getters, library wrappers, generated sqlc code** (sqlc is tested upstream).

## Frontend

### Unit / component tests: Vitest + React Testing Library + MSW

- **Vitest** is the Vite-native test runner; reuses our existing Vite config; near-instant feedback
  (ADR-0015).
- **React Testing Library** for component and hook tests — assert against rendered DOM, not
  implementation details.
- **MSW (Mock Service Worker)** for mocking API responses in tests. Pairs naturally with TanStack
  Query so tests exercise the actual data-fetching layer rather than a mocked client.

### What gets tested

- **Heavy:** custom forms (date pickers, currency inputs, ownership selectors), custom hooks
  (especially around TanStack Query usage), derived calculations on the frontend (e.g., side-by-side
  currency display, Q15c).
- **Skip:** shadcn/ui components — they're library code, tested upstream.
- **Skip:** trivial display components.

### E2E tests (Playwright): adopted — see [[adr-0024]]

Real browser end-to-end tests are valuable but high-maintenance. They were originally deferred for
v1 of a solo-dev personal app — they pay off mainly once a UI flow has broken in a way E2E would
have caught, multiple developers need a regression net, or the UI is stable enough that tests don't
churn.

They are now being adopted as the app's UI surface has grown. **[[adr-0024]]** records the approach:
Playwright authenticating by injecting a pre-seeded server-side session cookie (no real Google
login), against a dedicated `balances_e2e` database. Tenancy and financial-calculation coverage stay
in the Go suites described above — E2E does not take them over.

## Consequences

- `internal/testutil/` exposes helpers for spinning up a test Postgres, applying migrations,
  creating fixture Households / Users / Positions. Tests don't repeat infrastructure code.
- A "leak test" pattern is established early — realized as the `*_tenancy_test.go` files in
  `internal/repo/`, each asserting one resource's cross-Household isolation (catalogued as the
  `INV-TENANCY-*` invariants in `docs/qa/invariants/`).
- ~~`go-cmp` is added as a dev dependency.~~ Not adopted — see the 2026-10-07 amendment.
- Frontend tests run via `vitest run` and `vitest --watch`; CI runs the non-watch command.
- The dev container (OrbStack on the user's machine) has Docker available, satisfying
  testcontainers' requirement; CI runners must too.
- Playwright is now adopted; see [[adr-0024]] for the session-injection approach and the dedicated
  `balances_e2e` database.

## Amendment — 2026-10-07: `go-cmp` was never adopted; assertions stay stdlib-only (#667)

The *Assertions* section named `google/go-cmp` for structural checks. That half of the decision was
never taken up: `go-cmp` is not in `backend/go.mod`, and no test calls `cmp.Diff`. The `testify`
rejection did hold — no test imports it (it is in `go.mod` only as an indirect dependency of
`testcontainers-go`). Unlike a statement that *became* false,
this one was never true; it is corrected the same way, by amendment, because the test is the same —
the ADR would have been written differently had we known.

**Why stdlib-only is the right call here, not just what happened:**

- **The suite doesn't compare whole structs.** As of this amendment, 176 test files and no
  `reflect.DeepEqual` anywhere: tests assert the specific fields that matter, through small
  helpers such as `assertDec(t, got, "12.50")`, whose failure message already names the wrong
  field — the benefit `cmp.Diff` was chosen for.
- **The money type fights `go-cmp`.** Financial values are `shopspring/decimal.Decimal`, which has
  unexported fields; `cmp.Diff` panics on those unless every call carries a custom
  `cmp.Comparer`. The domain the ADR wanted `go-cmp` for is the one where it is most awkward.

**Decision:** assertions are stdlib `testing` only — scalar and field-level `if`-and-`t.Errorf`, with
per-package helpers where a comparison repeats (`decimal` via `.Equal`, never `==`). The rejection of
`testify` stands.

**Revisit if** whole-struct comparisons become common (e.g. golden report outputs compared field by
field). Then adopt `go-cmp` with one shared `decimal` comparer in `internal/testutil`, not per call.

## Amendment (2026-12-26): a SQLite file per test, no Docker (ADR-0060, slice 6, #1076)

`testcontainers-go`, the shared Postgres container, truncate-between and "needs Docker" are gone. The
tenancy-leak and real-database principles stand: nothing fakes the database. `testutil.NewTestDB`
migrates one template database once per process and copies it into `t.TempDir()` for each test, opened
through the production constructor (`dbconn.Open`: the pragmas, one connection, the transaction pool
guard), so a test runs against the same engine, settings and guard the app does and tests can run in
parallel. `go test ./...` needs no running service. Raw SQL in a test is SQLite's (`?N` parameters,
`strftime`, `pragma_table_info`); a raw `time.Time` argument binds badly, so a test wraps it in
`dbtime.NewInstant` or `dbtime.NewDate`.
