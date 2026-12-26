-- All snapshot queries verify the parent investment belongs to the requesting
-- Household. This is belt + suspenders on top of the application-layer
-- tenancy middleware: even if a handler forgets to filter, SQL will not
-- expose or mutate snapshots from another Household. The XOR shape
-- (quantity+price vs accrued_interest) is enforced at the column level by
-- the table's CHECK constraint and at the subtype level by the repository
-- (per ADR-0022).

-- name: CreateInvestmentSnapshot :one
INSERT INTO investment_snapshots (
    id, investment_id, year_month, amount, currency,
    quantity, price_per_unit, accrued_interest,
    as_of_date, description,
    created_by, updated_by, supersedes, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_investment.iid, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?10, sqlc.narg('supersedes'), sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT i.id AS iid
    FROM investments i
    WHERE i.id = ?1 AND i.household_id = sqlc.arg('household_id') AND i.deleted_at IS NULL
) AS owned_investment
RETURNING *;

-- name: ListInvestmentSnapshotsForInvestment :many
SELECT s.*
FROM investment_snapshots s
JOIN investments i ON i.id = s.investment_id
WHERE s.investment_id = ?1
  AND i.household_id = ?2
  AND i.deleted_at IS NULL
  AND s.deleted_at IS NULL
ORDER BY s.year_month DESC;

-- name: GetInvestmentSnapshotByID :one
SELECT s.*
FROM investment_snapshots s
JOIN investments i ON i.id = s.investment_id
WHERE s.id = ?1
  AND i.household_id = ?2
  AND i.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- name: UpdateInvestmentSnapshot :one
UPDATE investment_snapshots
SET amount           = ?3,
    currency         = ?4,
    quantity         = ?5,
    price_per_unit   = ?6,
    accrued_interest = ?7,
    as_of_date       = ?8,
    description      = ?9,
    updated_by       = ?10,
    updated_at       = sqlc.arg(now)
WHERE investment_snapshots.id = ?1
  AND investment_snapshots.deleted_at IS NULL
  AND investment_snapshots.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL)
RETURNING *;

-- Batch fetch of the most-recent snapshot per investment, for list views. The
-- household filter is in SQL even though callers pass ids from a
-- household-scoped list (ADR-0060 R5).
-- name: ListLatestInvestmentSnapshotsByInvestmentIDs :many
SELECT id, investment_id, year_month, amount, currency, quantity, price_per_unit, accrued_interest, as_of_date, description, created_by, created_at, updated_by, updated_at, deleted_at, supersedes
FROM (
    SELECT s.*, ROW_NUMBER() OVER (PARTITION BY s.investment_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM investment_snapshots s
    JOIN investments i ON i.id = s.investment_id
    WHERE i.household_id = sqlc.arg('household_id')
      AND s.investment_id IN (sqlc.slice('investment_ids'))
      AND s.deleted_at IS NULL
) ranked
WHERE rn = 1
ORDER BY investment_id;

-- Batch fetch of every (non-deleted) snapshot across many investments, for the
-- list/home time-graph value + cost series (issue #22). Household-scoped IDs
-- supplied by the caller (mirrors ListLatestInvestmentSnapshotsByInvestmentIDs).
-- Ascending by year_month so the repo can build each series in order.
-- name: ListInvestmentSnapshotsByInvestmentIDs :many
SELECT s.*
FROM investment_snapshots s
JOIN investments i ON i.id = s.investment_id
WHERE i.household_id = sqlc.arg('household_id')
  AND s.investment_id IN (sqlc.slice('investment_ids'))
  AND s.deleted_at IS NULL
ORDER BY s.investment_id, s.year_month;

-- name: SoftDeleteInvestmentSnapshot :execrows
UPDATE investment_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_snapshots.id = ?1
  AND investment_snapshots.deleted_at IS NULL
  AND investment_snapshots.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL);

-- CascadeSoftDeleteInvestmentSnapshots tombstones every live snapshot of one
-- investment - see CascadeSoftDeleteAssetSnapshots for the ordering contract
-- and why the already-deleted child is left alone (INV-SOFT-DELETE-05).
-- Investment is the one group with a second child table; the cascade is only
-- complete alongside CascadeSoftDeleteInvestmentTransactions.
-- name: CascadeSoftDeleteInvestmentSnapshots :execrows
UPDATE investment_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_snapshots.investment_id = ?1
  AND investment_snapshots.deleted_at IS NULL
  AND investment_snapshots.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL);

-- UpsertInvestmentSnapshot inserts a snapshot or, when one already exists for
-- the (investment_id, year_month) pair, overwrites it (last-write-wins) - the
-- importer needs idempotent re-runs of a multi-year backfill. ON CONFLICT
-- targets the partial unique index, so its predicate (deleted_at IS NULL) is
-- repeated. The repo validates the value-column shape against the parent's
-- subtype before calling this; the DB CHECK is the final backstop.
-- created_by is only set on insert; updated_by always.
-- name: UpsertInvestmentSnapshot :one
INSERT INTO investment_snapshots (
    id, investment_id, year_month, amount, currency,
    quantity, price_per_unit, accrued_interest,
    as_of_date, description,
    created_by, updated_by, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_investment.iid, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?10, sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT i.id AS iid
    FROM investments i
    WHERE i.id = ?1 AND i.household_id = sqlc.arg('household_id') AND i.deleted_at IS NULL
) AS owned_investment
WHERE true
ON CONFLICT (investment_id, year_month) WHERE deleted_at IS NULL
DO UPDATE SET
    amount           = EXCLUDED.amount,
    currency         = EXCLUDED.currency,
    quantity         = EXCLUDED.quantity,
    price_per_unit   = EXCLUDED.price_per_unit,
    accrued_interest = EXCLUDED.accrued_interest,
    as_of_date       = EXCLUDED.as_of_date,
    description      = EXCLUDED.description,
    updated_by       = EXCLUDED.updated_by,
    updated_at       = EXCLUDED.updated_at
RETURNING *;

-- ----- bulk monthly-entry, qtyxprice shape (ADR-0046, #423) ------------------
--
-- Stock/MutualFund/Gold only: the three subtypes whose snapshots take the
-- quantity+price_per_unit branch of investment_snapshot_shape. Bond/TimeDeposit
-- (the accrued branch) are a separate slice (#424) with their own queries.
-- Eligibility mirrors the asset rule: owned, not deleted, and either still
-- active or terminated in the target month or later. created_at is deliberately
-- not gated (a record timestamp, not economic existence - see the asset notes).

-- name: ListEligibleQtyPriceInvestmentIDsForMonth :many
SELECT id
FROM investments
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND subtype IN ('stock', 'mutual_fund', 'gold')
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'));

-- ListEligibleQtyPriceInvestmentsForMonth is the ID query plus the display
-- fields the entry list needs (ADR-0046): name, native currency, and subtype so
-- the entry view groups by type. Ordered by subtype then name so rows arrive
-- pre-grouped; the entry view re-orders subtypes to its own preference.
-- name: ListEligibleQtyPriceInvestmentsForMonth :many
SELECT id, display_name, native_currency, subtype, ownership_type, sole_owner_user_id
FROM investments
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND subtype IN ('stock', 'mutual_fund', 'gold')
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'))
ORDER BY subtype, display_name COLLATE NOCASE, id;

-- ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonth returns, per investment,
-- the most-recent snapshot at or before the target month - the carry-forward
-- prefill for the entry list. Carries quantity + price_per_unit (the two
-- tab-stops), month-bounded so a value entered ahead of the target does not leak
-- backwards as the prefill.
-- name: ListLatestQtyPriceSnapshotsByInvestmentIDsAsOfMonth :many
SELECT investment_id, quantity, price_per_unit, year_month
FROM (
    SELECT s.investment_id, s.quantity, s.price_per_unit, s.year_month,
           ROW_NUMBER() OVER (PARTITION BY s.investment_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM investment_snapshots s
    JOIN investments i ON i.id = s.investment_id
    WHERE i.household_id = sqlc.arg('household_id')
      AND s.deleted_at IS NULL
      AND s.year_month <= sqlc.arg('year_month')
      AND s.investment_id IN (sqlc.slice('investment_ids'))
) ranked
WHERE rn = 1
ORDER BY investment_id;

-- ----- bulk monthly-entry, accrued shape (ADR-0046, #424) --------------------
--
-- Bond/TimeDeposit only: the two subtypes whose snapshots take the
-- accrued_interest branch of investment_snapshot_shape (accrued_interest set,
-- quantity/price null). Stock/MutualFund/Gold (the qtyxprice branch) are the
-- separate #423 slice above. A row carries the total value (amount) and the
-- accrued-interest component - the same two figures the per-position accrued
-- dialog takes - so, unlike qtyxprice, `amount` is entered directly (a bond's
-- total value already *is* its snapshot amount), not derived. Eligibility
-- mirrors the qtyxprice/asset rule (owned, not deleted, active or terminated in
-- the target month or later); created_at is deliberately not gated (a record
-- timestamp, not economic existence). A time deposit's snapshots are further
-- confined to its term window (placement month..maturity month, issue #62) - the
-- same repo-layer bound the per-position form applies - so an out-of-term month
-- excludes it from the list and rejects a hand-crafted write row. A bond's are
-- confined to its window too (#574): the earliest live Buy's month..maturity
-- month, with no lower bound while it has no Buy. The
-- coupon_disposition of a bond drives only the entry list's per-row accrued
-- default (empty vs 0), so it is joined in for the list; time deposits have no
-- bond_details row and default to 0.

-- name: ListEligibleAccruedInvestmentIDsForMonth :many
SELECT i.id
FROM investments i
LEFT JOIN time_deposit_details td ON td.investment_id = i.id
LEFT JOIN bond_details bd ON bd.investment_id = i.id
WHERE i.household_id = sqlc.arg('household_id')
  AND i.deleted_at IS NULL
  AND i.subtype IN ('bond', 'time_deposit')
  AND (i.terminated_at IS NULL OR i.terminated_at >= sqlc.arg('year_month'))
  AND (
    i.subtype <> 'time_deposit'
    OR (date(td.placement_date, 'start of month') <= sqlc.arg('year_month')
        AND date(td.maturity_date, 'start of month') >= sqlc.arg('year_month'))
  )
  AND (
    i.subtype <> 'bond'
    OR (date(bd.maturity_date, 'start of month') >= sqlc.arg('year_month')
        AND COALESCE(
          (SELECT date(min(t.transaction_date), 'start of month')
             FROM investment_transactions t
            WHERE t.investment_id = i.id
              AND t.transaction_type = 'buy'
              AND t.deleted_at IS NULL),
          sqlc.arg('year_month')) <= sqlc.arg('year_month'))
  );

-- ListEligibleAccruedInvestmentsForMonth is the ID query plus the display fields
-- the entry list needs (ADR-0046), and each bond's coupon_disposition (via a
-- LEFT JOIN on bond_details) so the entry view can seed the accrued default the
-- per-position form uses (accrues -> forced entry, pays_out/time-deposit -> 0).
-- A time deposit has no bond_details row, so coupon_disposition is NULL - the
-- repo treats NULL as pays_out. A time deposit's principal rides along (NULL for
-- a bond) so the entry row can show "of which interest" live (#844). Time
-- deposits and bonds are also confined to their term
-- window (same predicates as the ID query). Ordered by subtype then name so rows
-- arrive pre-grouped.
-- principal is NULLIF(x, NULL), which is x: a column override in sqlc.yaml ignores a
-- LEFT JOIN's nullability, so the wrapper makes sqlc read it as interface{}
-- (scaled.OptDec4 turns it into a pointer).
-- name: ListEligibleAccruedInvestmentsForMonth :many
SELECT i.id, i.display_name, i.native_currency, i.subtype, i.ownership_type,
       i.sole_owner_user_id, bd.coupon_disposition, NULLIF(td.principal, NULL) AS principal
FROM investments i
LEFT JOIN bond_details bd ON bd.investment_id = i.id
LEFT JOIN time_deposit_details td ON td.investment_id = i.id
WHERE i.household_id = sqlc.arg('household_id')
  AND i.deleted_at IS NULL
  AND i.subtype IN ('bond', 'time_deposit')
  AND (i.terminated_at IS NULL OR i.terminated_at >= sqlc.arg('year_month'))
  AND (
    i.subtype <> 'time_deposit'
    OR (date(td.placement_date, 'start of month') <= sqlc.arg('year_month')
        AND date(td.maturity_date, 'start of month') >= sqlc.arg('year_month'))
  )
  AND (
    i.subtype <> 'bond'
    OR (date(bd.maturity_date, 'start of month') >= sqlc.arg('year_month')
        AND COALESCE(
          (SELECT date(min(t.transaction_date), 'start of month')
             FROM investment_transactions t
            WHERE t.investment_id = i.id
              AND t.transaction_type = 'buy'
              AND t.deleted_at IS NULL),
          sqlc.arg('year_month')) <= sqlc.arg('year_month'))
  )
ORDER BY i.subtype, i.display_name COLLATE NOCASE, i.id;

-- ListTimeDepositPrincipalsByInvestmentIDs returns the principal in force for
-- each time deposit among the given investments (#844): the figure the server
-- subtracts from a submitted Value to derive accrued_interest. Household-scoped
-- through the parent so a foreign id yields nothing; a bond has no
-- time_deposit_details row and is simply absent from the result.
-- name: ListTimeDepositPrincipalsByInvestmentIDs :many
SELECT td.investment_id, td.principal
FROM time_deposit_details td
JOIN investments i ON i.id = td.investment_id
WHERE i.household_id = sqlc.arg('household_id')
  AND td.investment_id IN (sqlc.slice('investment_ids'))
  AND i.deleted_at IS NULL;

-- ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth returns, per investment,
-- the most-recent snapshot at or before the target month - the carry-forward
-- prefill for the accrued entry list. Carries amount (the total value tab-stop)
-- and accrued_interest (the second tab-stop), month-bounded so a value entered
-- ahead of the target does not leak backwards as the prefill.
-- name: ListLatestAccruedSnapshotsByInvestmentIDsAsOfMonth :many
SELECT investment_id, amount, accrued_interest, year_month
FROM (
    SELECT s.investment_id, s.amount, s.accrued_interest, s.year_month,
           ROW_NUMBER() OVER (PARTITION BY s.investment_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM investment_snapshots s
    JOIN investments i ON i.id = s.investment_id
    WHERE i.household_id = sqlc.arg('household_id')
      AND s.deleted_at IS NULL
      AND s.year_month <= sqlc.arg('year_month')
      AND s.investment_id IN (sqlc.slice('investment_ids'))
) ranked
WHERE rn = 1
ORDER BY investment_id;

-- Close-snapshot displacement (ADR-0052 section 2) - see asset_snapshots.sql for the
-- mechanism and the reasoning behind each guard. Investment is retrofitted onto
-- it: #25 wrote its close via UpsertInvestmentSnapshot, which overwrote the
-- user's termination-month row in place.

-- name: GetInvestmentSnapshotAtMonth :one
SELECT s.*
FROM investment_snapshots s
JOIN investments i ON i.id = s.investment_id
WHERE s.investment_id = sqlc.arg('investment_id')
  AND s.year_month = sqlc.arg('year_month')
  AND i.household_id = sqlc.arg('household_id')
  AND i.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- name: RestoreInvestmentSnapshot :execrows
UPDATE investment_snapshots
SET deleted_at = NULL,
    updated_by = sqlc.arg('updated_by'),
    updated_at = sqlc.arg(now)
WHERE investment_snapshots.id = sqlc.arg('id')
  AND investment_snapshots.deleted_at IS NOT NULL
  AND investment_snapshots.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = sqlc.arg('household_id') AND i.deleted_at IS NULL);

-- GetInvestmentSnapshotAnyState reads one snapshot, live or archived, household-scoped
-- through its parent. The undo-replace path needs it to tell "no such row in this
-- household" (not found) from "exists but is no longer live" (conflict).
-- name: GetInvestmentSnapshotAnyState :one
SELECT s.*
FROM investment_snapshots s
JOIN investments p ON p.id = s.investment_id
WHERE s.id = ?1
  AND p.household_id = ?2;

-- CascadeRestoreInvestmentSnapshots is the child half of a position undo-delete. It
-- restores exactly the snapshots the position delete cascaded: those whose
-- `deleted_at` equals the parent's (both stamped from one clock reading). A
-- snapshot the user deleted or replaced earlier carries a different timestamp
-- and stays archived. Runs *before* the parent UPDATE, while the parent is still
-- deleted: the mirror of CascadeSoftDeleteInvestmentSnapshots.
-- name: CascadeRestoreInvestmentSnapshots :execrows
UPDATE investment_snapshots
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_snapshots.investment_id = ?1
  AND EXISTS (SELECT 1 FROM investments p
              WHERE p.id = investment_snapshots.investment_id AND p.household_id = ?2 AND p.deleted_at IS NOT NULL AND p.deleted_at = investment_snapshots.deleted_at);
