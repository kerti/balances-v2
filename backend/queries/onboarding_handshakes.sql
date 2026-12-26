-- name: CreateOnboardingHandshake :one
INSERT INTO onboarding_handshakes (
    id, google_sub, email, display_name, picture_url, seed_locale, hint_invitation_id, password_hash, expires_at, created_at
) VALUES (
    ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, sqlc.arg(now)
)
RETURNING *;

-- name: GetOnboardingHandshake :one
SELECT *
FROM onboarding_handshakes
WHERE id = ?1 AND expires_at > sqlc.arg(now);

-- name: DeleteOnboardingHandshake :exec
DELETE FROM onboarding_handshakes WHERE id = ?1;

-- name: DeleteExpiredOnboardingHandshakes :exec
DELETE FROM onboarding_handshakes WHERE expires_at <= sqlc.arg(now);
