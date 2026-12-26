-- Backup export reads (ADR-0036, issue #174).
--
-- Every query is scoped to one Household and takes an include_deleted flag:
--   full fidelity  -> include_deleted = true  (carry soft-deleted rows verbatim)
--   compacted      -> include_deleted = false (rows the user deleted are dropped)
-- "Compacted" means *the user's* Recycle Bin is left behind. A snapshot a live
-- close row supersedes was never thrown away by anyone - the termination
-- displaced it, and un-terminate hands it back (ADR-0052 section 2, INV-LIFECYCLE-04)  - 
-- so the four snapshot queries carry it even when compacting, or a household
-- restored from the file would silently lose its undo (#602).
-- Detail tables (1:1 with their position, no own deleted_at/household_id) and
-- snapshot/transaction tables are scoped by joining their parent on
-- household_id; their liveness follows the parent's deleted_at too, so a
-- compacted backup never carries orphaned history of a deleted position.
-- Deterministic ORDER BY keeps exports stable (round-trip + test friendliness).

-- name: GetHouseholdForExport :one
SELECT * FROM households WHERE id = sqlc.arg(household_id);

-- name: ListUsersForExport :many
SELECT * FROM users
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListTagsForExport :many
SELECT * FROM tags
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListAssetsForExport :many
SELECT * FROM assets
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListLiabilitiesForExport :many
SELECT * FROM liabilities
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListReceivablesForExport :many
SELECT * FROM receivables
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListInvestmentsForExport :many
SELECT * FROM investments
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY created_at, id;

-- name: ListIncomeForExport :many
SELECT * FROM income
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY date, id;

-- name: ListFxRatesForExport :many
SELECT * FROM fx_rates
WHERE household_id = sqlc.arg(household_id)
  AND (deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY year_month, currency, id;

-- ----- Asset detail tables (scoped via assets) ----------------------------

-- name: ListBankAccountsForExport :many
SELECT d.* FROM bank_account_details d
JOIN assets a ON a.id = d.asset_id
WHERE a.household_id = sqlc.arg(household_id)
  AND (a.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.asset_id;

-- name: ListPropertiesForExport :many
SELECT d.* FROM property_details d
JOIN assets a ON a.id = d.asset_id
WHERE a.household_id = sqlc.arg(household_id)
  AND (a.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.asset_id;

-- name: ListVehiclesForExport :many
SELECT d.* FROM vehicle_details d
JOIN assets a ON a.id = d.asset_id
WHERE a.household_id = sqlc.arg(household_id)
  AND (a.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.asset_id;

-- ----- Investment detail tables (scoped via investments) ------------------

-- name: ListStocksForExport :many
SELECT d.* FROM stock_details d
JOIN investments i ON i.id = d.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (i.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.investment_id;

-- name: ListMutualFundsForExport :many
SELECT d.* FROM mutual_fund_details d
JOIN investments i ON i.id = d.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (i.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.investment_id;

-- name: ListBondsForExport :many
SELECT d.* FROM bond_details d
JOIN investments i ON i.id = d.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (i.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.investment_id;

-- name: ListGoldsForExport :many
SELECT d.* FROM gold_details d
JOIN investments i ON i.id = d.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (i.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.investment_id;

-- name: ListTimeDepositsForExport :many
SELECT d.* FROM time_deposit_details d
JOIN investments i ON i.id = d.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (i.deleted_at IS NULL OR CAST(sqlc.arg(include_deleted) AS BOOLEAN))
ORDER BY d.investment_id;

-- ----- Snapshots + ledger (scoped via parent; liveness follows parent) -----
--
-- The snapshot queries carry one class of soft-deleted row when compacting: one
-- a *live* close row supersedes. The referrer must be live - once un-terminate
-- archives a close row, the row it displaced is live again and needs no
-- exception. This also keeps the file's foreign keys closed: every carried close
-- row's `supersedes` target is carried with it.

-- name: ListAssetSnapshotsForExport :many
SELECT s.* FROM asset_snapshots s
JOIN assets a ON a.id = s.asset_id
WHERE a.household_id = sqlc.arg(household_id)
  AND (CAST(sqlc.arg(include_deleted) AS BOOLEAN) OR (a.deleted_at IS NULL AND (
        s.deleted_at IS NULL
     OR EXISTS (SELECT 1 FROM asset_snapshots c
                 WHERE c.supersedes = s.id AND c.deleted_at IS NULL))))
ORDER BY s.asset_id, s.year_month, s.id;

-- name: ListLiabilitySnapshotsForExport :many
SELECT s.* FROM liability_snapshots s
JOIN liabilities l ON l.id = s.liability_id
WHERE l.household_id = sqlc.arg(household_id)
  AND (CAST(sqlc.arg(include_deleted) AS BOOLEAN) OR (l.deleted_at IS NULL AND (
        s.deleted_at IS NULL
     OR EXISTS (SELECT 1 FROM liability_snapshots c
                 WHERE c.supersedes = s.id AND c.deleted_at IS NULL))))
ORDER BY s.liability_id, s.year_month, s.id;

-- name: ListReceivableSnapshotsForExport :many
SELECT s.* FROM receivable_snapshots s
JOIN receivables r ON r.id = s.receivable_id
WHERE r.household_id = sqlc.arg(household_id)
  AND (CAST(sqlc.arg(include_deleted) AS BOOLEAN) OR (r.deleted_at IS NULL AND (
        s.deleted_at IS NULL
     OR EXISTS (SELECT 1 FROM receivable_snapshots c
                 WHERE c.supersedes = s.id AND c.deleted_at IS NULL))))
ORDER BY s.receivable_id, s.year_month, s.id;

-- name: ListInvestmentSnapshotsForExport :many
SELECT s.* FROM investment_snapshots s
JOIN investments i ON i.id = s.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (CAST(sqlc.arg(include_deleted) AS BOOLEAN) OR (i.deleted_at IS NULL AND (
        s.deleted_at IS NULL
     OR EXISTS (SELECT 1 FROM investment_snapshots c
                 WHERE c.supersedes = s.id AND c.deleted_at IS NULL))))
ORDER BY s.investment_id, s.year_month, s.id;

-- name: ListInvestmentTransactionsForExport :many
SELECT t.* FROM investment_transactions t
JOIN investments i ON i.id = t.investment_id
WHERE i.household_id = sqlc.arg(household_id)
  AND (CAST(sqlc.arg(include_deleted) AS BOOLEAN) OR (t.deleted_at IS NULL AND i.deleted_at IS NULL))
ORDER BY t.investment_id, t.transaction_date, t.id;
