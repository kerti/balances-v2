-- name: CreateGoldDetails :one
INSERT INTO gold_details (
    investment_id, form, purity
) VALUES (
    $1, $2, $3
)
RETURNING *;

-- name: GetGoldDetailsByInvestmentID :one
SELECT *
FROM gold_details
WHERE investment_id = $1;

-- name: ListGoldDetailsByInvestmentIDs :many
SELECT d.*
FROM gold_details d
JOIN investments p ON p.id = d.investment_id
WHERE p.household_id = sqlc.arg('household_id')::uuid
  AND d.investment_id = ANY(sqlc.arg('investment_ids')::uuid[]);

-- name: UpdateGoldDetails :one
UPDATE gold_details
SET form   = $2,
    purity = $3
WHERE investment_id = $1
RETURNING *;
