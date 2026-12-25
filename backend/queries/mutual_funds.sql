-- name: CreateMutualFundDetails :one
INSERT INTO mutual_fund_details (
    investment_id, fund_code, fund_manager, fund_type
) VALUES (
    $1, $2, $3, $4
)
RETURNING *;

-- name: GetMutualFundDetailsByInvestmentID :one
SELECT *
FROM mutual_fund_details
WHERE investment_id = $1;

-- name: ListMutualFundDetailsByInvestmentIDs :many
SELECT d.*
FROM mutual_fund_details d
JOIN investments p ON p.id = d.investment_id
WHERE p.household_id = sqlc.arg('household_id')::uuid
  AND d.investment_id = ANY(sqlc.arg('investment_ids')::uuid[]);

-- name: UpdateMutualFundDetails :one
UPDATE mutual_fund_details
SET fund_code    = $2,
    fund_manager = $3,
    fund_type    = $4
WHERE investment_id = $1
RETURNING *;
