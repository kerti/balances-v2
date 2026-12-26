-- All transaction queries verify the parent investment belongs to the
-- requesting Household. Belt + suspenders on top of the application-layer
-- tenancy middleware: even if a handler forgets to filter, SQL will not
-- expose or mutate transactions from another Household. The transaction_type
-- -> shape mapping is enforced at the column level by the table's CHECK
-- constraint and at the subtype level by the repository (per ADR-0003 +
-- ADR-0009 + ADR-0022).

-- name: CreateInvestmentTransaction :one
INSERT INTO investment_transactions (
    id, investment_id, transaction_type, transaction_date, currency, description,
    amount, quantity, price_per_unit,
    principal_amount, interest_amount,
    principal_disposition, interest_disposition,
    created_by, updated_by, created_at, updated_at
)
SELECT sqlc.arg(new_id), owned_investment.iid, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?13, sqlc.arg(now), sqlc.arg(now)
FROM (
    SELECT i.id AS iid
    FROM investments i
    WHERE i.id = ?1 AND i.household_id = sqlc.arg('household_id') AND i.deleted_at IS NULL
) AS owned_investment
RETURNING *;

-- name: ListInvestmentTransactionsForInvestment :many
SELECT t.*
FROM investment_transactions t
JOIN investments i ON i.id = t.investment_id
WHERE t.investment_id = ?1
  AND i.household_id = ?2
  AND i.deleted_at IS NULL
  AND t.deleted_at IS NULL
ORDER BY t.transaction_date DESC, t.created_at DESC, t.id;

-- Batch fetch of all (non-deleted) transactions across many investments, for
-- list-view cost-basis aggregates (issue #18). The caller supplies Household-
-- scoped IDs (built from ListInvestmentsByHousehold) and the query checks the
-- household again through the parent (ADR-0060 R5), as the snapshot batches do.
-- Ascending by date so the repo can replay the avg-cost ledger in order.
-- name: ListInvestmentTransactionsByInvestmentIDs :many
SELECT t.*
FROM investment_transactions t
JOIN investments i ON i.id = t.investment_id
WHERE i.household_id = sqlc.arg('household_id')
  AND t.investment_id IN (sqlc.slice('investment_ids'))
  AND t.deleted_at IS NULL
ORDER BY t.investment_id, t.transaction_date, t.created_at, t.id;

-- name: GetInvestmentTransactionByID :one
SELECT t.*
FROM investment_transactions t
JOIN investments i ON i.id = t.investment_id
WHERE t.id = ?1
  AND i.household_id = ?2
  AND i.deleted_at IS NULL
  AND t.deleted_at IS NULL;

-- name: UpdateInvestmentTransaction :one
UPDATE investment_transactions
SET transaction_date      = ?3,
    currency              = ?4,
    description           = ?5,
    amount                = ?6,
    quantity              = ?7,
    price_per_unit        = ?8,
    principal_amount      = ?9,
    interest_amount       = ?10,
    principal_disposition = ?11,
    interest_disposition  = ?12,
    updated_by            = ?13,
    updated_at            = sqlc.arg(now)
WHERE investment_transactions.id = ?1
  AND investment_transactions.deleted_at IS NULL
  AND investment_transactions.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL)
RETURNING *;

-- name: SoftDeleteInvestmentTransaction :execrows
UPDATE investment_transactions
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_transactions.id = ?1
  AND investment_transactions.deleted_at IS NULL
  AND investment_transactions.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL);

-- CascadeSoftDeleteInvestmentTransactions tombstones every live transaction of
-- one investment - see CascadeSoftDeleteAssetSnapshots for the ordering
-- contract and why the already-deleted child is left alone
-- (INV-SOFT-DELETE-05). This is the table the confirmed #575 orphan lived in:
-- a duplicate investment deleted 17s after creation kept its live `buy`.
-- name: CascadeSoftDeleteInvestmentTransactions :execrows
UPDATE investment_transactions
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_transactions.investment_id = ?1
  AND investment_transactions.deleted_at IS NULL
  AND investment_transactions.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL);

-- RestoreInvestmentTransaction undoes a single-transaction delete (ADR-0058 section 2).
-- The investment must still be live in the caller's household. `updated_at`
-- moves so the report watermark picks the restore up.
-- name: RestoreInvestmentTransaction :execrows
UPDATE investment_transactions
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_transactions.id = ?1
  AND investment_transactions.deleted_at IS NOT NULL
  AND investment_transactions.investment_id IN (
      SELECT i.id FROM investments i
      WHERE i.household_id = ?2 AND i.deleted_at IS NULL);

-- CascadeRestoreInvestmentTransactions is the transaction half of an investment
-- undo-delete: it restores the transactions the delete cascaded (same
-- `deleted_at` as the still-deleted parent) and leaves ones deleted earlier by
-- hand. See CascadeRestoreInvestmentSnapshots.
-- name: CascadeRestoreInvestmentTransactions :execrows
UPDATE investment_transactions
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE investment_transactions.investment_id = ?1
  AND EXISTS (SELECT 1 FROM investments i
              WHERE i.id = investment_transactions.investment_id AND i.household_id = ?2 AND i.deleted_at IS NOT NULL AND i.deleted_at = investment_transactions.deleted_at);
