-- name: CreateIncome :one
INSERT INTO income (
    id, household_id, date, amount, currency, category, description,
    ownership_type, sole_owner_user_id, regularity,
    created_by, updated_by, created_at, updated_at
) VALUES (
    sqlc.arg(new_id), ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?10, sqlc.arg(now), sqlc.arg(now)
)
RETURNING *;

-- name: GetIncomeByID :one
SELECT *
FROM income
WHERE id = ?1 AND household_id = ?2 AND deleted_at IS NULL;

-- name: ListIncomeByHousehold :many
SELECT *
FROM income
WHERE household_id = ?1
  AND deleted_at IS NULL
ORDER BY date DESC, created_at DESC, id;

-- name: UpdateIncome :one
UPDATE income
SET date               = ?3,
    amount             = ?4,
    currency           = ?5,
    category           = ?6,
    description        = ?7,
    ownership_type     = ?8,
    sole_owner_user_id = ?9,
    regularity         = ?10,
    updated_by         = ?11,
    updated_at         = sqlc.arg(now)
WHERE id = ?1 AND household_id = ?2 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteIncome :execrows
UPDATE income
SET deleted_at = sqlc.arg(now),
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE id = ?1 AND household_id = ?2 AND deleted_at IS NULL;

-- RestoreIncome undoes a single-row delete (ADR-0058 section 2). `updated_at` moves so
-- the report watermark picks the restore up.
-- name: RestoreIncome :execrows
UPDATE income
SET deleted_at = NULL,
    updated_by = ?3,
    updated_at = sqlc.arg(now)
WHERE id = ?1 AND household_id = ?2 AND deleted_at IS NOT NULL;
