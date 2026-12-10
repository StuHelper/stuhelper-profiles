-- name: GetAccountState :one
SELECT account_state
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2;

-- name: GetAccountStateForUpdate :one
SELECT account_state
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2
FOR UPDATE;

-- name: GetAccountStateAndPublicIDForUpdate :one
SELECT account_state, public_id
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2
FOR UPDATE;

-- name: LockProfileRow :exec
SELECT 1 FROM profiles.profiles WHERE issuer = $1 AND subject = $2 FOR UPDATE;

-- name: GetClosureByID :one
SELECT issuer, subject, result
FROM profiles.closures
WHERE id = $1;

-- name: GetClosureOwnerByID :one
SELECT issuer, subject
FROM profiles.closures
WHERE id = $1;

-- name: GetClosureCreatedAtByID :one
SELECT created_at
FROM profiles.closures
WHERE id = $1;

-- name: GetClosureByIDForUpdate :one
SELECT issuer, subject, result
FROM profiles.closures
WHERE id = $1
FOR UPDATE;

-- name: GetLatestClosureByOwner :one
SELECT issuer, subject, result
FROM profiles.closures
WHERE issuer = $1 AND subject = $2
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: AcquireClosureStep :one
UPDATE profiles.closures
SET processing_until = clock_timestamp() + ($2::bigint * interval '1 millisecond'),
 processing_lease_id = gen_random_uuid()::text
WHERE id = $1
 AND state IN ('awaiting_assets', 'processing')
 AND (processing_until IS NULL OR processing_until <= clock_timestamp())
RETURNING issuer, subject, result, COALESCE(processing_lease_id, '')::text AS processing_lease_id;

-- name: ReleaseClosureStep :exec
UPDATE profiles.closures
SET processing_until = NULL, processing_lease_id = NULL
WHERE id = $1 AND processing_lease_id = $2;

-- name: ClearClosureLease :exec
UPDATE profiles.closures
SET processing_until = NULL, processing_lease_id = NULL
WHERE id = $1;

-- name: LockClosureActor :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 734125));

-- name: ExpireClosureRequest :exec
SELECT profiles.expire_closure_request($1, $2, $3, $4);

-- name: GetClosureRequest :one
SELECT action, target, result
FROM profiles.closure_requests
WHERE actor_issuer = $1 AND actor_subject = $2 AND key = $3;

-- name: ClosureRequestExists :one
SELECT EXISTS (
 SELECT 1 FROM profiles.closure_requests
 WHERE actor_issuer = $1 AND actor_subject = $2 AND key = $3
)::boolean AS exists;

-- name: ActiveClosureExists :one
SELECT EXISTS (
 SELECT 1 FROM profiles.closures
 WHERE issuer = $1 AND subject = $2 AND state <> 'cancelled'
)::boolean AS exists;

-- name: NewRandomUUID :one
SELECT gen_random_uuid()::text AS id;

-- name: InsertClosure :exec
INSERT INTO profiles.closures (id, issuer, subject, state, result, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6);

-- name: UpdateClosureState :exec
UPDATE profiles.closures
SET state = $2, result = $3, updated_at = $4
WHERE id = $1;

-- name: UpdateClosureAdvance :exec
UPDATE profiles.closures
SET state = $2, result = $3, updated_at = $4, processing_until = NULL, processing_lease_id = NULL
WHERE id = $1;

-- name: InsertClosureRequest :exec
INSERT INTO profiles.closure_requests (actor_issuer, actor_subject, key, action, target, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: InsertClosureEvent :exec
INSERT INTO profiles.closure_events (closure_id, action, actor_issuer, actor_subject, created_at)
VALUES ($1, $2, $3, $4, $5);

-- name: CheckClosureLeaseAuthorized :one
SELECT (
 CASE WHEN $2::text = '' THEN processing_until IS NULL OR processing_until <= clock_timestamp()
 ELSE COALESCE(processing_lease_id = $2::text AND processing_until > clock_timestamp(), false) END
)::boolean AS authorized
FROM profiles.closures
WHERE id = $1;

-- name: MarkProfileClosed :one
UPDATE profiles.profiles
SET account_state = 'closed',
 closed_account_at = $5,
 nickname = '',
 bio = '',
 avatar_version_id = NULL,
 avatar_pending_version_id = NULL,
 avatar_submission_state = '',
 nickname_submission_state = '',
 nickname_pending_id = NULL,
 nickname_pending_value = NULL,
 nickname_submitted_at = NULL,
 visibility = $3,
 group_card_consent = $4,
 revision = revision + 1
WHERE issuer = $1 AND subject = $2
RETURNING revision, public_id;

-- name: UpdateProfileAccountState :exec
UPDATE profiles.profiles
SET account_state = $3
WHERE issuer = $1 AND subject = $2;

-- name: EraseClosedAccountRequests :exec
SELECT profiles.erase_closed_account_requests($1, $2);

-- name: InsertClosureCompletion :exec
INSERT INTO profiles.closure_completions (closure_id, issuer, subject, completed_at)
VALUES ($1, $2, $3, $4);

-- name: CheckClosureCompletionPrivileges :one
SELECT (
 has_table_privilege(current_user, 'profiles.closure_completions', 'SELECT')
 AND has_table_privilege(current_user, 'profiles.closure_completions', 'INSERT')
 AND NOT has_table_privilege(current_user, 'profiles.closure_completions', 'UPDATE,DELETE,TRUNCATE')
 AND has_function_privilege(current_user, 'profiles.ack_closure_completion(text)', 'EXECUTE')
 AND NOT (SELECT rolbypassrls FROM pg_catalog.pg_roles WHERE rolname = current_user)
)::boolean AS permitted;

-- name: PendingClosureCompletions :many
SELECT closure_id, issuer, subject, completed_at
FROM profiles.closure_completions
WHERE closure_id > $1::text
ORDER BY closure_id
LIMIT $2;

-- name: AckClosureCompletion :exec
SELECT profiles.ack_closure_completion($1);

-- name: ClosureAlerts :one
SELECT
 EXISTS (SELECT 1 FROM profiles.closures WHERE state IN ('processing', 'awaiting_assets') AND result->>'blocker' = 'assets_pending')::boolean AS assets,
 EXISTS (SELECT 1 FROM profiles.closures WHERE state IN ('processing', 'awaiting_assets') AND coalesce(result->>'blocker', '') NOT IN ('', 'assets_pending', 'background_processing'))::boolean AS dependencies;
