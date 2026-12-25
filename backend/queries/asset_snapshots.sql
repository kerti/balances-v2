-- All snapshot queries verify the parent asset belongs to the requesting
-- Household. This is belt + suspenders on top of the application-layer
-- tenancy middleware: even if a handler forgets to filter, SQL will not
-- expose or mutate snapshots from another Household.

-- `supersedes` is written only by the close-snapshot machinery (ADR-0052 section 2):
-- on a 0-value close row it names the snapshot that row displaced. Every
-- user-facing create leaves it NULL.
-- name: CreateAssetSnapshot :one
INSERT INTO asset_snapshots (
    id, asset_id, year_month, amount, currency, as_of_date, description,
    created_by, updated_by, supersedes, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_asset.aid, ?2, ?3, ?4, ?5, ?6, ?7, ?7, sqlc.narg('supersedes'), sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT a.id AS aid
    FROM assets a
    WHERE a.id = ?1 AND a.household_id = sqlc.arg('household_id') AND a.deleted_at IS NULL
) AS owned_asset
RETURNING *;

-- name: ListAssetSnapshotsForAsset :many
SELECT s.*
FROM asset_snapshots s
JOIN assets a ON a.id = s.asset_id
WHERE s.asset_id = ?1
  AND a.household_id = ?2
  AND a.deleted_at IS NULL
  AND s.deleted_at IS NULL
ORDER BY s.year_month DESC;

-- name: GetAssetSnapshotByID :one
SELECT s.*
FROM asset_snapshots s
JOIN assets a ON a.id = s.asset_id
WHERE s.id = ?1
  AND a.household_id = ?2
  AND a.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- name: UpdateAssetSnapshot :one
UPDATE asset_snapshots
SET amount      = ?3,
    currency    = ?4,
    as_of_date  = ?5,
    description = ?6,
    updated_by  = ?7,
    updated_at  = sqlc.arg(now)
WHERE asset_snapshots.id = ?1
  AND asset_snapshots.deleted_at IS NULL
  AND asset_snapshots.asset_id IN (
      SELECT a.id FROM assets a
      WHERE a.household_id = ?2 AND a.deleted_at IS NULL)
RETURNING *;

-- Batch fetch of the most-recent snapshot per asset, for list views. The window
-- ranks each asset's live snapshots newest month first (id breaks a tie) and
-- keeps rank 1; it is valid on both engines (ADR-0060 R5). The household filter
-- is in SQL even though callers pass ids from a household-scoped list.
-- name: ListLatestSnapshotsByAssetIDs :many
SELECT id, asset_id, year_month, amount, currency, as_of_date, description, created_by, created_at, updated_by, updated_at, deleted_at, supersedes
FROM (
    SELECT s.*, ROW_NUMBER() OVER (PARTITION BY s.asset_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM asset_snapshots s
    JOIN assets a ON a.id = s.asset_id
    WHERE a.household_id = sqlc.arg('household_id')
      AND s.asset_id IN (sqlc.slice('asset_ids'))
      AND s.deleted_at IS NULL
) ranked
WHERE rn = 1
ORDER BY asset_id;

-- Full ascending value series per asset, for the Assets Home time graphs
-- (epic #204). Ascending order is what AssetTimeSeries' carry-forward sampling
-- relies on; mirrors ListInvestmentSnapshotsByInvestmentIDs.
-- name: ListAssetSnapshotsByAssetIDs :many
SELECT s.*
FROM asset_snapshots s
JOIN assets a ON a.id = s.asset_id
WHERE a.household_id = sqlc.arg('household_id')
  AND s.asset_id IN (sqlc.slice('asset_ids'))
  AND s.deleted_at IS NULL
ORDER BY s.asset_id, s.year_month;

-- name: SoftDeleteAssetSnapshot :execrows
UPDATE asset_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE asset_snapshots.id = ?1
  AND asset_snapshots.deleted_at IS NULL
  AND asset_snapshots.asset_id IN (
      SELECT a.id FROM assets a
      WHERE a.household_id = ?2 AND a.deleted_at IS NULL);

-- CascadeSoftDeleteAssetSnapshots tombstones every live snapshot of one asset,
-- the child half of the position delete (INV-SOFT-DELETE-05). It runs inside
-- softDeleteAsset's transaction and *before* the parent UPDATE, so the parent
-- is still live here and this keeps the same `a.deleted_at IS NULL` +
-- household guard as the single-snapshot delete above. `AND s.deleted_at IS
-- NULL` means a snapshot the user already deleted keeps its original timestamp
-- rather than being re-stamped (INV-SOFT-DELETE-01). The position undo
-- un-cascades with CascadeRestoreAssetSnapshots, using the parent's
-- `deleted_at` as the discriminator so it cannot resurrect children the user
-- deleted by hand (INV-SOFT-DELETE-12).
-- name: CascadeSoftDeleteAssetSnapshots :execrows
UPDATE asset_snapshots
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE asset_snapshots.asset_id = ?1
  AND asset_snapshots.deleted_at IS NULL
  AND asset_snapshots.asset_id IN (
      SELECT a.id FROM assets a
      WHERE a.household_id = ?2 AND a.deleted_at IS NULL);

-- GetAssetForImport returns the display name + native currency of an owned
-- asset. Doubles as the ownership/existence check for the snapshot importer:
-- ErrNoRows means the asset doesn't exist in this household (or is deleted),
-- which the repo maps to ErrNotFound -> 404.
-- name: GetAssetForImport :one
SELECT a.display_name, a.native_currency
FROM assets a
WHERE a.id = ?1 AND a.household_id = ?2 AND a.deleted_at IS NULL;

-- ListEligibleAssetIDsForMonth returns the ids of the household's assets that
-- may legitimately hold a snapshot for the given target month (ADR-0046
-- month-aware eligibility): owned, not deleted, and either still active or
-- terminated in the target month or later. An asset terminated *before* the
-- target month never appears - its forward contribution is already frozen by
-- the carry-forward rule. There is deliberately no created_at guard: created_at
-- is a record timestamp, not economic existence, and gating on it would block
-- legitimate backfill of pre-creation months (the importer) and onboarding
-- (enter last month for an account added today) - the per-position dialog has
-- no such guard either.
-- name: ListEligibleAssetIDsForMonth :many
SELECT id
FROM assets
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'));

-- ListEligibleAssetsForMonth is ListEligibleAssetIDsForMonth plus the display
-- fields the bulk monthly-entry list needs (ADR-0046): name, native currency,
-- and subtype so the entry view can group by type (bank account / property /
-- vehicle). Ordered by subtype then display name so rows arrive pre-grouped  - 
-- the subtype strings sort bank_account < property < vehicle, the order the
-- entry view presents.
-- name: ListEligibleAssetsForMonth :many
SELECT id, display_name, native_currency, subtype, ownership_type, sole_owner_user_id
FROM assets
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND (terminated_at IS NULL OR terminated_at >= sqlc.arg('year_month'))
ORDER BY subtype, display_name COLLATE NOCASE, id;

-- ListLatestSnapshotsByAssetIDsAsOfMonth returns, per asset, the most-recent
-- snapshot at or before the target month - the carry-forward prefill for the
-- entry list. Month-bounded so a value entered ahead of the target does not
-- leak backwards as the prefill.
-- name: ListLatestSnapshotsByAssetIDsAsOfMonth :many
SELECT asset_id, amount, year_month
FROM (
    SELECT s.asset_id, s.amount, s.year_month,
           ROW_NUMBER() OVER (PARTITION BY s.asset_id ORDER BY s.year_month DESC, s.id) AS rn
    FROM asset_snapshots s
    JOIN assets a ON a.id = s.asset_id
    WHERE a.household_id = sqlc.arg('household_id')
      AND s.deleted_at IS NULL
      AND s.year_month <= sqlc.arg('year_month')
      AND s.asset_id IN (sqlc.slice('asset_ids'))
) ranked
WHERE rn = 1
ORDER BY asset_id;

-- UpsertAssetSnapshot inserts a snapshot or, when one already exists for the
-- (asset_id, year_month) pair, overwrites it (last-write-wins) - the importer
-- needs idempotent re-runs of a multi-year backfill. ON CONFLICT targets the
-- partial unique index, so its predicate (deleted_at IS NULL) is repeated.
-- created_by is only set on insert; updated_by always.
-- name: UpsertAssetSnapshot :one
INSERT INTO asset_snapshots (
    id, asset_id, year_month, amount, currency, as_of_date, description,
    created_by, updated_by, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_asset.aid, ?2, ?3, ?4, ?5, ?6, ?7, ?7, sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT a.id AS aid
    FROM assets a
    WHERE a.id = ?1 AND a.household_id = sqlc.arg('household_id') AND a.deleted_at IS NULL
) AS owned_asset
WHERE true
ON CONFLICT (asset_id, year_month) WHERE deleted_at IS NULL
DO UPDATE SET
    amount      = EXCLUDED.amount,
    currency    = EXCLUDED.currency,
    as_of_date  = EXCLUDED.as_of_date,
    description = EXCLUDED.description,
    updated_by  = EXCLUDED.updated_by,
    updated_at  = EXCLUDED.updated_at
RETURNING *;

-- ---------------------------------------------------------------------------
-- Close-snapshot displacement (ADR-0052 section 2). Terminating a Position writes a
-- truthful 0-value snapshot at the termination month, but the month may already
-- hold one the user recorded. Rather than overwrite it (the #25 mechanism, which
-- destroyed it unrecoverably), the live row is soft-deleted and the 0 row
-- inserted alongside: the partial unique index on this table is
-- `(asset_id, year_month) WHERE deleted_at IS NULL`, so the archived row and the
-- close row coexist. Un-terminate reverses it. The same pair exists verbatim on
-- the other three snapshot tables.
--
-- The close row names what it displaced in its `supersedes` column (#602). That
-- link used to be inferred - the archive UPDATE and the close INSERT share one
-- transaction, so the archived row's deleted_at equalled the close row's
-- created_at - which meant nothing in the row itself distinguished a displaced
-- snapshot from one the user threw away, and a compacted backup dropped it. The
-- link runs close -> displaced rather than the other way round because the
-- unique index forces the archive to happen first, so only the second write can
-- carry the other's id.

-- GetAssetSnapshotAtMonth returns the single live snapshot at a month, if any.
-- Read before a terminal flip (to archive it) and before an un-terminate - where
-- it both tells our 0-value close row apart from a value the user re-recorded
-- while the Position was terminated, and yields, in `supersedes`, the row to put
-- back.
-- name: GetAssetSnapshotAtMonth :one
SELECT s.*
FROM asset_snapshots s
JOIN assets a ON a.id = s.asset_id
WHERE s.asset_id = sqlc.arg('asset_id')
  AND s.year_month = sqlc.arg('year_month')
  AND a.household_id = sqlc.arg('household_id')
  AND a.deleted_at IS NULL
  AND s.deleted_at IS NULL;

-- RestoreAssetSnapshot lifts the tombstone off an archived snapshot. Two callers
-- share it, for all four groups (the other three have no comment, same query):
-- the close machinery restores the row a close row's `supersedes` names in the
-- transaction that soft-deleted that close row, so the partial unique index
-- cannot be violated there; the Undo endpoints (ADR-0058 section 2) call it on a row
-- the user deleted or replaced, where a violation is the "slot was re-filled"
-- answer and the repo maps it to ErrUndoSlotTaken.
-- name: RestoreAssetSnapshot :execrows
UPDATE asset_snapshots
SET deleted_at = NULL,
    updated_by = sqlc.arg('updated_by'),
    updated_at = sqlc.arg(now)
WHERE asset_snapshots.id = sqlc.arg('id')
  AND asset_snapshots.deleted_at IS NOT NULL
  AND asset_snapshots.asset_id IN (
      SELECT a.id FROM assets a
      WHERE a.household_id = sqlc.arg('household_id') AND a.deleted_at IS NULL);

-- GetAssetSnapshotAnyState reads one snapshot, live or archived, household-scoped
-- through its parent. The undo-replace path needs it to tell "no such row in this
-- household" (not found) from "exists but is no longer live" (conflict).
-- name: GetAssetSnapshotAnyState :one
SELECT s.*
FROM asset_snapshots s
JOIN assets p ON p.id = s.asset_id
WHERE s.id = ?1
  AND p.household_id = ?2;

-- CascadeRestoreAssetSnapshots is the child half of a position undo-delete. It
-- restores exactly the snapshots the position delete cascaded: those whose
-- `deleted_at` equals the parent's (both stamped from one clock reading). A
-- snapshot the user deleted or replaced earlier carries a different timestamp
-- and stays archived. Runs *before* the parent UPDATE, while the parent is still
-- deleted: the mirror of CascadeSoftDeleteAssetSnapshots.
-- name: CascadeRestoreAssetSnapshots :execrows
UPDATE asset_snapshots
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE asset_snapshots.asset_id = ?1
  AND EXISTS (SELECT 1 FROM assets p
              WHERE p.id = asset_snapshots.asset_id AND p.household_id = ?2 AND p.deleted_at IS NOT NULL AND p.deleted_at = asset_snapshots.deleted_at);
