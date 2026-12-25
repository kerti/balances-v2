-- id is SHA-256(bearer token) at rest (#361): a DB leak yields nothing usable,
-- matching HashToken's guarantee for every other credential-shaped secret.
-- Callers hash the cookie value before every read/write; the cookie itself
-- keeps the plaintext.

-- name: GetSessionByID :one
SELECT *
FROM sessions
WHERE id = $1 AND expires_at > sqlc.arg(now);

-- name: CreateSession :one
INSERT INTO sessions (
    id, user_id, expires_at, user_agent, created_at, last_seen_at
) VALUES (
    $1, $2, $3, $4, sqlc.arg(now), sqlc.arg(now)
)
RETURNING *;

-- name: TouchSession :exec
UPDATE sessions
SET last_seen_at = sqlc.arg(now), expires_at = $1
WHERE id = $2;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = $1;

-- name: DeleteSessionsForUser :exec
-- Revoke every session a user holds. Called on a successful password reset so
-- the reset boots any other (possibly attacker) session before the fresh one is
-- minted — the "reset because compromised" guarantee (ADR-0039, #282).
DELETE FROM sessions WHERE user_id = $1;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= sqlc.arg(now);
