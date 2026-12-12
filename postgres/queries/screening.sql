-- name: GetScreeningSettings :one
SELECT revision, nickname_enabled, nickname_rule, avatar_enabled, avatar_rule
FROM profiles.screening_settings
WHERE singleton;

-- name: GetScreeningSettingsForUpdate :one
SELECT revision, nickname_enabled, nickname_rule, avatar_enabled, avatar_rule
FROM profiles.screening_settings
WHERE singleton
FOR UPDATE;

-- name: LookupScreeningChange :one
SELECT request, response
FROM profiles.screening_changes
WHERE actor_issuer = $1 AND actor_subject = $2 AND key_hash = $3
 AND created_at >= LEAST($4::timestamptz, statement_timestamp()) - interval '24 hours'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: UpdateScreeningSettings :exec
UPDATE profiles.screening_settings
SET revision = $1, nickname_enabled = $2, nickname_rule = $3, avatar_enabled = $4, avatar_rule = $5
WHERE singleton;

-- name: InsertScreeningChange :exec
INSERT INTO profiles.screening_changes (actor_issuer, actor_subject, key_hash, request, response, created_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListPendingNicknameReviews :many
SELECT nickname_pending_id, public_id, nickname_pending_value, nickname_submitted_at
FROM profiles.profiles
WHERE account_state = 'active' AND nickname_submission_state = 'pending' AND nickname_pending_id > $1::text
ORDER BY nickname_pending_id
LIMIT $2;

-- name: LockNicknameReviewKey :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 992741));

-- name: LookupNicknameReviewDecision :one
SELECT proposal_id, decision
FROM profiles.nickname_review_decisions
WHERE actor_issuer = $1 AND actor_subject = $2 AND key_hash = $3
 AND created_at >= LEAST($4::timestamptz, statement_timestamp()) - interval '24 hours'
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: GetPendingNicknameForUpdate :one
SELECT public_id, issuer, subject, nickname, nickname_pending_value, revision
FROM profiles.profiles
WHERE nickname_pending_id = $1 AND account_state = 'active' AND nickname_submission_state = 'pending'
FOR UPDATE;

-- name: ApplyNicknameDecision :exec
UPDATE profiles.profiles
SET nickname = $3,
 revision = $4,
 nickname_submission_state = $5,
 nickname_pending_id = NULL,
 nickname_pending_value = NULL,
 nickname_submitted_at = NULL
WHERE issuer = $1 AND subject = $2;

-- name: InsertNicknameReviewDecision :exec
INSERT INTO profiles.nickname_review_decisions (actor_issuer, actor_subject, key_hash, profile_id, proposal_id, decision, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);
