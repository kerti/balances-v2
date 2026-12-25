-- All snapshot queries verify the parent receivable belongs to the requesting
-- Household. This is belt + suspenders on top of the application-layer
-- tenancy middleware: even if a handler forgets to filter, SQL will not
-- expose or mutate snapshots from another Household.

-- name: CreateReceivableSnapshot :one
INSERT INTO receivable_snapshots (
    id, receivable_id, year_month, amount, currency, as_of_date, description,
    created_by, updated_by, supersedes, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_receivable.rid, ?2, ?3, ?4, ?5, ?6, ?7, ?7, sqlc.narg('supersedes'), sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT r.id AS rid
    FROM receivables r
    WHERE r.id = ?1 AND r.household_id = sqlc.arg('household_id') AND r.deleted_at IS NULL
) AS owned_receivable
RETURNING *;

-- name: ListReceivableSnapshotsForReceivable :many
SELECT s.*
FROM receivable_snapshots s
JOIN receivables r ON r.id = s.receivable_id
WHERE s.receivable_id = ?1
  AND r.household_id = ?2
  AND r.deleted_at IS NULL
  AND s.deleted_at IS NULL
ORDER BY s.year_month DESC;

-- name: GetReceivableSnapshotByID :one
SELECT s.*
FROM receivable_snapshots s
JOIN receivables r ON r.id = s.receivable_id
WHERE s.id = ?1
  AND r.household_id = ?2
  AND r.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- name: UpdateReceivableSnapshot :one
UPDATE receivable_snapshots
SET amount      = ?3,
    currency    = ?4,
    as_of_date  = ?5,
    description = ?6,
    updated_by  = ?7,
    updated_at  = sqlc.arg(now)
WHERE receivable_snapshots.id = ?1
  AND receivable_snapshots.deleted_at IS NULL
  AND receivable_snapshots.receivable_id IN (
      SELECT r.id FROM receivables r
      WHERE r.household_id = ?2 AND r.deleted_at IS NULL)
RETURNING *;

-- Batch fetch of the most-recent snapshot per receivable, for list views.
-- name: ListLatestReceivableSnapshotsByReceivableIDs :many
SELECT id, receivable_id, year_month, amount, currency, as_of_date, description, created_by, created_at, updated_by, updated_at, deleted_at, supersedes
FROM (
    SELECT s.*, ROW_NUMBER() OVER (PARTITION BY s.receivable_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM receivable_snapshots s
    JOIN receivables rc ON rc.id = s.receivable_id
    WHERE rc.household_id = sqlc.arg('household_id')
      AND s.receivable_id IN (sqlc.slice('receivable_ids'))
      AND s.deleted_at IS NULL
) ranked
WHERE rn = 1
ORDER BY receivable_id;

-- Full ascending value series per receivable, for the Receivables list
-- total-over-time chart (epic #204). Ascending order is what
-- ReceivableTimeSeries' carry-forward sampling relies on; mirrors
-- ListAssetSnapshotsByAssetIDs.
-- name: ListReceivableSnapshotsByReceivableIDs :many
SELECT s.*
FROM receivable_snapshots s
JOIN receivables rc ON rc.id = s.receivable_id
WHERE rc.household_id = sqlc.arg('household_id')
  AND s.receivable_id IN (sqlc.slice('receivable_ids'))
  AND s.deleted_at IS NULL
ORDER BY s.receivable_id, s.year_month;

-- name: SoftDeleteReceivableSnapshot :execrows
UPDATE receivable_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE receivable_snapshots.id = ?1
  AND receivable_snapshots.deleted_at IS NULL
  AND receivable_snapshots.receivable_id IN (
      SELECT r.id FROM receivables r
      WHERE r.household_id = ?2 AND r.deleted_at IS NULL);

-- CascadeSoftDeleteReceivableSnapshots tombstones every live snapshot of one
-- receivable - see CascadeSoftDeleteAssetSnapshots for the ordering contract
-- and why the already-deleted child is left alone (INV-SOFT-DELETE-05).
-- name: CascadeSoftDeleteReceivableSnapshots :execrows
UPDATE receivable_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE receivable_snapshots.receivable_id = ?1
  AND receivable_snapshots.deleted_at IS NULL
  AND receivable_snapshots.receivable_id IN (
      SELECT r.id FROM receivables r
      WHERE r.household_id = ?2 AND r.deleted_at IS NULL);

-- GetReceivableForImport returns the display name + native currency of an
-- owned receivable. Doubles as the ownership/existence check for the snapshot
-- importer: ErrNoRows means the receivable doesn't exist in this household (or
-- is deleted), which the repo maps to ErrNotFound -> 404.
-- name: GetReceivableForImport :one
SELECT r.display_name, r.native_currency
FROM receivables r
WHERE r.id = ?1 AND r.household_id = ?2 AND r.deleted_at IS NULL;

-- UpsertReceivableSnapshot inserts a snapshot or, when one already exists for
-- the (receivable_id, year_month) pair, overwrites it (last-write-wins) - the
-- importer needs idempotent re-runs of a multi-year backfill. ON CONFLICT
-- targets the partial unique index, so its predicate (deleted_at IS NULL) is
-- repeated. created_by is only set on insert; updated_by always.
-- name: UpsertReceivableSnapshot :one
INSERT INTO receivable_snapshots (
    id, receivable_id, year_month, amount, currency, as_of_date, description,
    created_by, updated_by, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_receivable.rid, ?2, ?3, ?4, ?5, ?6, ?7, ?7, sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT r.id AS rid
    FROM receivables r
    WHERE r.id = ?1 AND r.household_id = sqlc.arg('household_id') AND r.deleted_at IS NULL
) AS owned_receivable
WHERE true
ON CONFLICT (receivable_id, year_month) WHERE deleted_at IS NULL
DO UPDATE SET
    amount      = EXCLUDED.amount,
    currency    = EXCLUDED.currency,
    as_of_date  = EXCLUDED.as_of_date,
    description = EXCLUDED.description,
    updated_by  = EXCLUDED.updated_by,
    updated_at  = EXCLUDED.updated_at
RETURNING *;

-- ListEligibleReceivableIDsForMonth returns the ids of the household's
-- receivables that may legitimately hold a snapshot for the given target month
-- (ADR-0046 month-aware eligibility): owned, not deleted, and either still
-- active or terminated in the target month or later. A receivable terminated
-- *before* the target month never appears - its forward contribution is already
-- frozen by the carry-forward rule. No created_at guard, for the same reason as
-- the Asset entry list: created_at is a record timestamp, not economic
-- existence, and gating on it would block legitimate backfill/onboarding.
-- name: ListEligibleReceivableIDsForMonth :many
SELECT id
FROM receivables
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'));

-- ListEligibleReceivablesForMonth is ListEligibleReceivableIDsForMonth plus the
-- display fields the bulk monthly-entry list needs (ADR-0046): name and native
-- currency. Receivables are a flat group with no subtype, so the entry view
-- renders one ungrouped list; rows are ordered by display name.
-- name: ListEligibleReceivablesForMonth :many
SELECT id, display_name, native_currency, ownership_type, sole_owner_user_id
FROM receivables
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'))
ORDER BY display_name COLLATE NOCASE, id;

-- ListLatestSnapshotsByReceivableIDsAsOfMonth returns, per receivable, the
-- most-recent snapshot at or before the target month - the carry-forward
-- prefill for the entry list. Month-bounded so a value entered ahead of the
-- target does not leak backwards as the prefill.
-- name: ListLatestSnapshotsByReceivableIDsAsOfMonth :many
SELECT receivable_id, amount, year_month
FROM (
    SELECT s.receivable_id, s.amount, s.year_month,
           ROW_NUMBER() OVER (PARTITION BY s.receivable_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM receivable_snapshots s
    JOIN receivables rc ON rc.id = s.receivable_id
    WHERE rc.household_id = sqlc.arg('household_id')
      AND s.deleted_at IS NULL
      AND s.year_month <= sqlc.arg('year_month')
      AND s.receivable_id IN (sqlc.slice('receivable_ids'))
) ranked
WHERE rn = 1
ORDER BY receivable_id;

-- Close-snapshot displacement (ADR-0052 section 2) - see asset_snapshots.sql for the
-- mechanism and the reasoning behind each guard.

-- name: GetReceivableSnapshotAtMonth :one
SELECT s.*
FROM receivable_snapshots s
JOIN receivables rc ON rc.id = s.receivable_id
WHERE s.receivable_id = sqlc.arg('receivable_id')
  AND s.year_month = sqlc.arg('year_month')
  AND rc.household_id = sqlc.arg('household_id')
  AND rc.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- name: RestoreReceivableSnapshot :execrows
UPDATE receivable_snapshots
SET deleted_at = NULL,
    updated_by = sqlc.arg('updated_by'),
    updated_at = sqlc.arg(now)
WHERE receivable_snapshots.id = sqlc.arg('id')
  AND receivable_snapshots.deleted_at IS NOT NULL
  AND receivable_snapshots.receivable_id IN (
      SELECT rc.id FROM receivables rc
      WHERE rc.household_id = sqlc.arg('household_id') AND rc.deleted_at IS NULL);

-- GetReceivableSnapshotAnyState reads one snapshot, live or archived, household-scoped
-- through its parent. The undo-replace path needs it to tell "no such row in this
-- household" (not found) from "exists but is no longer live" (conflict).
-- name: GetReceivableSnapshotAnyState :one
SELECT s.*
FROM receivable_snapshots s
JOIN receivables p ON p.id = s.receivable_id
WHERE s.id = ?1
  AND p.household_id = ?2;

-- CascadeRestoreReceivableSnapshots is the child half of a position undo-delete. It
-- restores exactly the snapshots the position delete cascaded: those whose
-- `deleted_at` equals the parent's (both stamped from one clock reading). A
-- snapshot the user deleted or replaced earlier carries a different timestamp
-- and stays archived. Runs *before* the parent UPDATE, while the parent is still
-- deleted: the mirror of CascadeSoftDeleteReceivableSnapshots.
-- name: CascadeRestoreReceivableSnapshots :execrows
UPDATE receivable_snapshots
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE receivable_snapshots.receivable_id = ?1
  AND EXISTS (SELECT 1 FROM receivables p
              WHERE p.id = receivable_snapshots.receivable_id AND p.household_id = ?2 AND p.deleted_at IS NOT NULL AND p.deleted_at = receivable_snapshots.deleted_at);
