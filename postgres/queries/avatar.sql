-- name: AcquireAvatarAdvisoryLock :exec
SELECT pg_advisory_lock(hashtextextended($1::text, 485973));

-- name: ReleaseAvatarAdvisoryLock :one
SELECT pg_advisory_unlock(hashtextextended($1::text, 485973))::boolean AS unlocked;

-- name: DeleteAvatarRelease :exec
DELETE FROM profiles.avatar_releases
WHERE issuer = $1 AND subject = $2 AND version_id = $3;

-- name: InsertAvatarRelease :execrows
INSERT INTO profiles.avatar_releases (issuer, subject, profile_id, version_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT (issuer, subject, version_id) DO NOTHING;

-- name: PendingAvatarReleaseOwners :many
SELECT DISTINCT a.issuer, a.subject
FROM profiles.avatar_releases a
WHERE (a.issuer, a.subject) > ($1::text, $2::text)
 AND NOT EXISTS (
  SELECT 1 FROM profiles.profiles v
  WHERE v.issuer = a.issuer AND v.subject = a.subject
   AND (v.avatar_version_id = a.version_id OR (v.account_state = 'active' AND v.avatar_pending_version_id = a.version_id))
 )
ORDER BY a.issuer, a.subject
LIMIT $3;

-- name: PendingAvatarReleases :many
SELECT a.profile_id, a.version_id
FROM profiles.avatar_releases a
WHERE a.issuer = $1 AND a.subject = $2
 AND NOT EXISTS (
  SELECT 1 FROM profiles.profiles v
  WHERE v.issuer = a.issuer AND v.subject = a.subject
   AND (v.avatar_version_id = a.version_id OR (v.account_state = 'active' AND v.avatar_pending_version_id = a.version_id))
 )
ORDER BY a.created_at, a.version_id
LIMIT 101;

-- name: GetProfileAvatarVersions :one
SELECT public_id,
 COALESCE(avatar_version_id, '')::text AS avatar_version_id,
 COALESCE(avatar_pending_version_id, '')::text AS avatar_pending_version_id
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2;

-- name: PendingAvatarChoices :many
SELECT issuer, subject
FROM profiles.profiles
WHERE account_state = 'active' AND avatar_submission_state = 'pending'
 AND (issuer, subject) > ($1::text, $2::text)
ORDER BY issuer, subject
LIMIT $3;

-- name: PendingAvatarChoice :one
SELECT COALESCE(avatar_pending_version_id, '')::text AS avatar_pending_version_id
FROM profiles.profiles
WHERE issuer = $1 AND subject = $2 AND account_state = 'active' AND avatar_submission_state = 'pending';
