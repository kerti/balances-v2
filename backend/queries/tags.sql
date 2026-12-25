-- name: CreateTag :one
INSERT INTO tags (
    id, household_id, name, color, created_by, updated_by, created_at, updated_at
) VALUES (
    sqlc.arg(new_id), $1, $2, $3, $4, $4, sqlc.arg(now), sqlc.arg(now)
)
RETURNING *;

-- name: GetTagByID :one
SELECT *
FROM tags
WHERE id = $1 AND household_id = $2 AND deleted_at IS NULL;

-- name: ListTagsByHousehold :many
SELECT *
FROM tags
WHERE household_id = $1 AND deleted_at IS NULL
ORDER BY lower(name) COLLATE "C", id;

-- name: UpdateTag :one
UPDATE tags
SET name       = $3,
    color      = $4,
    updated_by = $5,
    updated_at = sqlc.arg(now)
WHERE id = $1 AND household_id = $2 AND deleted_at IS NULL
RETURNING *;

-- name: SoftDeleteTag :execrows
UPDATE tags
SET deleted_at = sqlc.arg(now),
    updated_by = $3,
    updated_at = sqlc.arg(now)
WHERE id = $1 AND household_id = $2 AND deleted_at IS NULL;

-- ----- assignment (one per shared Position table) -------------------------
-- tag_id ($1) is nullable: a NULL unassigns. The caller validates the Tag's
-- household ownership before these run; the household_id filter here is the
-- belt-and-suspenders Position-side guard (ADR-0028 tenancy).

-- name: AssignAssetTag :execrows
UPDATE assets
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = $2 AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignLiabilityTag :execrows
UPDATE liabilities
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = $2 AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignReceivableTag :execrows
UPDATE receivables
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = $2 AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignInvestmentTag :execrows
UPDATE investments
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = $2 AND household_id = $3 AND deleted_at IS NULL;

-- ----- batch assignment (Tags page, #853) ----------------------------------
-- Same guards as the single-item queries above, over a set of ids. The repo
-- runs all four in one transaction and compares each group's row count with
-- the ids it sent, so a foreign or deleted id rolls the whole batch back.

-- name: AssignAssetsTag :execrows
UPDATE assets
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = ANY($2::uuid[]) AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignLiabilitiesTag :execrows
UPDATE liabilities
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = ANY($2::uuid[]) AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignReceivablesTag :execrows
UPDATE receivables
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = ANY($2::uuid[]) AND household_id = $3 AND deleted_at IS NULL;

-- name: AssignInvestmentsTag :execrows
UPDATE investments
SET tag_id = $1, updated_by = $4, updated_at = sqlc.arg(now)
WHERE id = ANY($2::uuid[]) AND household_id = $3 AND deleted_at IS NULL;

-- ----- taggable items (Tags page expand + picker) ---------------------------
-- Every Position the breakdown could count (same active-or-terminated-this-
-- month rule), tagged or not, with its latest snapshot value when it has one.
-- A Position with no snapshot yet still lists (has_value false; the repo turns
-- currency/amount into nulls, since sqlc cannot see a LEFT JOIN null through a
-- UNION) so it can
-- be tagged before its first month is recorded.

-- name: ListTaggableItemsByHousehold :many
-- The latest snapshot's currency and amount are correlated scalar subselects,
-- one per column, each served by the snapshot table's (parent, year_month)
-- index and bounded to this Position's own rows; has_value is an EXISTS on the
-- same predicate. Valid on both engines (ADR-0060 R5).
SELECT grp, id, subtype, display_name, tag_id, currency, amount, has_value, terminated_at FROM (
    SELECT 'asset'::text AS grp, a.id AS id, a.subtype AS subtype, a.display_name AS display_name,
           a.tag_id AS tag_id,
           COALESCE((SELECT s.currency FROM asset_snapshots s
              WHERE s.asset_id = a.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), '')::text AS currency,
           COALESCE((SELECT s.amount FROM asset_snapshots s
              WHERE s.asset_id = a.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), 0)::numeric AS amount,
           EXISTS (SELECT 1 FROM asset_snapshots s
                  WHERE s.asset_id = a.id AND s.deleted_at IS NULL
                    AND s.year_month <= sqlc.arg(month_start)::date)::boolean AS has_value,
           a.terminated_at AS terminated_at
    FROM assets a
    WHERE a.household_id = $1 AND a.deleted_at IS NULL
      AND (a.terminated_at IS NULL OR a.terminated_at >= sqlc.arg(month_start)::date)

    UNION ALL

    SELECT 'liability'::text, l.id, l.subtype, l.display_name,
           l.tag_id,
           COALESCE((SELECT s.currency FROM liability_snapshots s
              WHERE s.liability_id = l.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), '')::text,
           COALESCE((SELECT s.amount FROM liability_snapshots s
              WHERE s.liability_id = l.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), 0)::numeric,
           EXISTS (SELECT 1 FROM liability_snapshots s
                  WHERE s.liability_id = l.id AND s.deleted_at IS NULL
                    AND s.year_month <= sqlc.arg(month_start)::date)::boolean,
           l.terminated_at
    FROM liabilities l
    WHERE l.household_id = $1 AND l.deleted_at IS NULL
      AND (l.terminated_at IS NULL OR l.terminated_at >= sqlc.arg(month_start)::date)

    UNION ALL

    SELECT 'receivable'::text, r.id, 'receivable'::text, r.display_name,
           r.tag_id,
           COALESCE((SELECT s.currency FROM receivable_snapshots s
              WHERE s.receivable_id = r.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), '')::text,
           COALESCE((SELECT s.amount FROM receivable_snapshots s
              WHERE s.receivable_id = r.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), 0)::numeric,
           EXISTS (SELECT 1 FROM receivable_snapshots s
                  WHERE s.receivable_id = r.id AND s.deleted_at IS NULL
                    AND s.year_month <= sqlc.arg(month_start)::date)::boolean,
           r.terminated_at
    FROM receivables r
    WHERE r.household_id = $1 AND r.deleted_at IS NULL
      AND (r.terminated_at IS NULL OR r.terminated_at >= sqlc.arg(month_start)::date)

    UNION ALL

    SELECT 'investment'::text, i.id, i.subtype, i.display_name,
           i.tag_id,
           COALESCE((SELECT s.currency FROM investment_snapshots s
              WHERE s.investment_id = i.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), '')::text,
           COALESCE((SELECT s.amount FROM investment_snapshots s
              WHERE s.investment_id = i.id AND s.deleted_at IS NULL
                AND s.year_month <= sqlc.arg(month_start)::date
              ORDER BY s.year_month DESC LIMIT 1), 0)::numeric,
           EXISTS (SELECT 1 FROM investment_snapshots s
                  WHERE s.investment_id = i.id AND s.deleted_at IS NULL
                    AND s.year_month <= sqlc.arg(month_start)::date)::boolean,
           i.terminated_at
    FROM investments i
    WHERE i.household_id = $1 AND i.deleted_at IS NULL
      AND (i.terminated_at IS NULL OR i.terminated_at >= sqlc.arg(month_start)::date)
) items
ORDER BY lower(display_name) COLLATE "C", id;

-- ----- unassign-on-delete (clear references so the Position reads Untagged) -
-- Soft-deleting a Tag clears it everywhere in the same transaction, so no
-- Position is left pointing at a dead Tag (ADR-0028).

-- name: ClearAssetTag :exec
UPDATE assets SET tag_id = NULL WHERE tag_id = $1 AND household_id = $2;

-- name: ClearLiabilityTag :exec
UPDATE liabilities SET tag_id = NULL WHERE tag_id = $1 AND household_id = $2;

-- name: ClearReceivableTag :exec
UPDATE receivables SET tag_id = NULL WHERE tag_id = $1 AND household_id = $2;

-- name: ClearInvestmentTag :exec
UPDATE investments SET tag_id = NULL WHERE tag_id = $1 AND household_id = $2;
