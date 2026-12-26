-- Create-from-file import (issue #828): the positions a workbook's Detail sheet
-- would duplicate. A match is the same subtype and the same display name
-- (case-insensitive, trimmed) in the caller's household; a bank account must
-- also carry the same account number. Terminated positions are included (a
-- closed account is still the same account); soft-deleted rows are not.

-- name: FindAssetImportMatches :many
SELECT a.id, a.display_name, a.status, a.subtype, a.created_at
FROM assets a
LEFT JOIN bank_account_details b ON b.asset_id = a.id
WHERE a.household_id = sqlc.arg('household_id')
  AND a.subtype = sqlc.arg('subtype')
  AND a.deleted_at IS NULL
  AND lower(trim(a.display_name)) = lower(trim(sqlc.arg('display_name')))
  -- NULL for subtypes with no identifier; for a bank account the (possibly
  -- blank) number must equal the stored one.
  AND (CAST(sqlc.narg('account_number') AS TEXT) IS NULL
       OR trim(b.account_number) = trim(sqlc.narg('account_number')))
ORDER BY a.created_at, a.id;

-- name: FindInvestmentImportMatches :many
SELECT id, display_name, status, subtype, created_at
FROM investments
WHERE household_id = sqlc.arg('household_id')
  AND subtype = sqlc.arg('subtype')
  AND deleted_at IS NULL
  AND lower(trim(display_name)) = lower(trim(sqlc.arg('display_name')))
ORDER BY created_at, id;

-- name: FindLiabilityImportMatches :many
SELECT id, display_name, status, subtype, created_at
FROM liabilities
WHERE household_id = sqlc.arg('household_id')
  AND subtype = sqlc.arg('subtype')
  AND deleted_at IS NULL
  AND lower(trim(display_name)) = lower(trim(sqlc.arg('display_name')))
ORDER BY created_at, id;

-- name: FindReceivableImportMatches :many
SELECT id, display_name, status, created_at
FROM receivables
WHERE household_id = sqlc.arg('household_id')
  AND deleted_at IS NULL
  AND lower(trim(display_name)) = lower(trim(sqlc.arg('display_name')))
ORDER BY created_at, id;
