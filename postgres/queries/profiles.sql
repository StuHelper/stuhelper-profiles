-- name: CheckRuntimePrivileges :one
SELECT (
 rolsuper OR rolcreaterole OR rolcreatedb
 OR has_schema_privilege(current_user, 'profiles', 'CREATE')
 OR has_any_column_privilege(current_user, 'profiles.goose_db_version', 'INSERT,UPDATE')
 OR has_table_privilege(current_user, 'profiles.goose_db_version', 'INSERT,UPDATE,DELETE,TRUNCATE')
 OR has_any_column_privilege(current_user, 'profiles.schema_migration_checksums', 'INSERT,UPDATE')
 OR has_table_privilege(current_user, 'profiles.schema_migration_checksums', 'INSERT,UPDATE,DELETE,TRUNCATE')
 OR EXISTS (
  SELECT 1 FROM (VALUES
   ('profiles.expire_profile_request(text,text,text,timestamptz)'),
   ('profiles.expire_closure_request(text,text,text,timestamptz)'),
   ('profiles.erase_closed_account_requests(text,text)'),
   ('profiles.cleanup_expired(timestamptz,integer)'),
   ('profiles.prune_delivered_outbox(timestamptz,integer)')
  ) AS required(signature)
  WHERE has_function_privilege(to_regprocedure(signature), 'EXECUTE') IS NOT TRUE
 )
)::boolean AS unsafe
FROM pg_catalog.pg_roles
WHERE rolname = current_user;

-- name: GetOwnProfile :one
SELECT account_state, public_id, nickname, revision, bio, visibility, group_card_consent,
 COALESCE(avatar_version_id, '')::text AS avatar_version_id,
 avatar_submission_state, nickname_submission_state
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2;

-- name: GetOwnProfileForUpdate :one
SELECT account_state, public_id, nickname, revision, bio, visibility, group_card_consent,
 COALESCE(avatar_version_id, '')::text AS avatar_version_id,
 avatar_submission_state, nickname_submission_state,
 COALESCE(avatar_pending_version_id, '')::text AS avatar_pending_version_id
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2
FOR UPDATE;

-- name: GetPublicProfile :one
SELECT account_state, issuer, subject, public_id, nickname, revision, bio, visibility, group_card_consent,
 COALESCE(avatar_version_id, '')::text AS avatar_version_id
FROM profiles.profiles
WHERE public_id = $1 AND ((nickname <> '' AND account_state = 'active') OR account_state = 'closed');

-- name: GetPublicProfileRevision :one
SELECT revision
FROM profiles.profiles
WHERE public_id = $1 AND ((nickname <> '' AND account_state = 'active') OR account_state = 'closed');

-- name: EnsureProfileInsert :execrows
INSERT INTO profiles.profiles (
 issuer, subject, nickname, revision, nickname_submission_state, nickname_pending_id, nickname_pending_value, nickname_submitted_at
)
VALUES ($1, $2, $3, 1, $4, NULLIF($5::text, ''), NULLIF($6::text, ''), $7)
ON CONFLICT (issuer, subject) DO NOTHING;

-- name: InsertProfileEvent :exec
INSERT INTO profiles.events (issuer, subject, revision, kind)
VALUES ($1, $2, $3, $4);

-- name: InsertProfileEventAt :exec
INSERT INTO profiles.events (issuer, subject, revision, kind, created_at)
VALUES ($1, $2, $3, $4, $5);

-- name: ExpireProfileRequest :exec
SELECT profiles.expire_profile_request($1, $2, $3, $4);

-- name: GetProfileRequest :one
SELECT digest, result
FROM profiles.requests
WHERE issuer = $1 AND subject = $2 AND key = $3;

-- name: GetProfileRequestSince :one
SELECT digest, result
FROM profiles.requests
WHERE issuer = $1 AND subject = $2 AND key = $3 AND created_at >= $4;

-- name: InsertProfileRequest :exec
INSERT INTO profiles.requests (issuer, subject, key, digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: UpdateProfileRow :exec
UPDATE profiles.profiles
SET nickname = $3,
 revision = $4,
 bio = $5,
 visibility = $6,
 group_card_consent = $7,
 avatar_version_id = NULLIF($8::text, ''),
 avatar_pending_version_id = NULLIF($9::text, ''),
 avatar_submission_state = $10,
 nickname_submission_state = $11,
 nickname_pending_id = CASE WHEN $12::boolean THEN NULLIF($13::text, '') ELSE nickname_pending_id END,
 nickname_pending_value = CASE WHEN $12::boolean THEN NULLIF($14::text, '') ELSE nickname_pending_value END,
 nickname_submitted_at = CASE WHEN $12::boolean THEN $15 ELSE nickname_submitted_at END
WHERE issuer = $1 AND subject = $2;

-- name: CleanupExpired :one
SELECT requests_deleted::integer, closure_requests_deleted::integer, closures_deleted::integer, closure_events_deleted::integer
FROM profiles.cleanup_expired($1::timestamptz, $2::integer);

-- name: CallPruneDeliveredOutbox :one
SELECT profiles.prune_delivered_outbox($1::timestamptz, $2::integer)::bigint;

-- name: GetInformationProfile :one
SELECT profile.account_state, profile.public_id, profile.nickname, profile.revision, profile.bio, profile.visibility, profile.group_card_consent,
 COALESCE(profile.avatar_version_id, '')::text AS avatar_version_id,
 (SELECT ev.created_at FROM profiles.events AS ev
  WHERE ev.issuer = profile.issuer AND ev.subject = profile.subject
  ORDER BY ev.id DESC LIMIT 1) AS changed_at
FROM profiles.profiles AS profile
WHERE profile.issuer = $1 AND profile.subject = $2;
