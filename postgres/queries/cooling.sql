-- name: GetActiveCoolingIntent :one
SELECT closure_id, request_key, COALESCE(cooling_seconds, 0)::integer AS cooling_seconds
FROM profiles.cooling_intents
WHERE issuer = $1 AND subject = $2 AND NOT cancelled;

-- name: GetActiveCoolingIntentForUpdate :one
SELECT closure_id, request_key, COALESCE(cooling_seconds, 0)::integer AS cooling_seconds
FROM profiles.cooling_intents
WHERE issuer = $1 AND subject = $2 AND NOT cancelled
FOR UPDATE;

-- name: UpsertCoolingIntent :one
INSERT INTO profiles.cooling_intents (closure_id, issuer, subject, request_key, cooling_seconds)
VALUES (gen_random_uuid()::text, $1, $2, $3, $4)
ON CONFLICT (issuer, subject) WHERE NOT cancelled
DO UPDATE SET issuer = excluded.issuer
RETURNING closure_id, request_key, COALESCE(cooling_seconds, 0)::integer AS cooling_seconds;

-- name: ConsumeCoolingIntent :one
DELETE FROM profiles.cooling_intents
WHERE issuer = $1 AND subject = $2 AND request_key = $3 AND NOT cancelled
RETURNING closure_id;

-- name: InsertCancelledCoolingIntent :exec
INSERT INTO profiles.cooling_intents (closure_id, issuer, subject, request_key, cancelled)
VALUES ($1, $2, $3, $4, true);

-- name: ClaimPendingCoolingIntents :many
WITH due AS (
 SELECT closure_id FROM profiles.cooling_intents
 WHERE retry_at <= statement_timestamp()
 ORDER BY retry_at, closure_id
 LIMIT $1
 FOR UPDATE SKIP LOCKED
)
UPDATE profiles.cooling_intents i
SET retry_at = statement_timestamp() + interval '1 minute'
FROM due
WHERE i.closure_id = due.closure_id
RETURNING i.issuer, i.subject, i.closure_id, i.request_key, i.cancelled, COALESCE(i.cooling_seconds, 0)::integer AS cooling_seconds;

-- name: DeleteCancelledCoolingIntent :exec
DELETE FROM profiles.cooling_intents
WHERE closure_id = $1 AND issuer = $2 AND subject = $3 AND cancelled;
