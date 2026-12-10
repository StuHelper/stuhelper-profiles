-- name: DirectoryPage :many
SELECT issuer, subject, nickname, public_id
FROM profiles.profiles
WHERE account_state = 'active' AND public_id > $3::text
 AND (strpos(casefold(nickname COLLATE pg_catalog.pg_unicode_fast), casefold($1::text COLLATE pg_catalog.pg_unicode_fast)) > 0
      OR ($2::text <> '' AND public_id LIKE $2::text || '%'))
ORDER BY public_id
LIMIT $4;

-- name: DirectoryByPrincipals :many
WITH requested AS (
 SELECT unnest(sqlc.arg(issuers)::text[]) AS issuer, unnest(sqlc.arg(subjects)::text[]) AS subject
)
SELECT p.issuer, p.subject, p.nickname, p.public_id
FROM requested
JOIN profiles.profiles p USING (issuer, subject)
WHERE p.account_state = 'active';

-- name: PublicByPrincipals :many
WITH requested AS (
 SELECT unnest(sqlc.arg(issuers)::text[]) AS issuer, unnest(sqlc.arg(subjects)::text[]) AS subject
)
SELECT p.issuer, p.subject, p.public_id, p.nickname, p.revision, p.bio, p.visibility, p.group_card_consent,
 COALESCE(p.avatar_version_id, '')::text AS avatar_version_id
FROM requested
JOIN profiles.profiles p USING (issuer, subject)
WHERE p.nickname <> '' AND p.account_state = 'active';

-- name: PublicByIDs :many
SELECT issuer, subject, public_id, nickname, revision, bio, visibility, group_card_consent,
 COALESCE(avatar_version_id, '')::text AS avatar_version_id
FROM profiles.profiles
WHERE public_id = ANY($1::text[]) AND nickname <> '' AND account_state = 'active';

-- name: ListPublicProfileRevisions :many
SELECT public_id, revision
FROM profiles.profiles
WHERE public_id = ANY($1::text[]) AND nickname <> '' AND account_state = 'active';

-- name: ReviewAuthors :many
WITH requested AS (
 SELECT unnest(sqlc.arg(issuers)::text[]) AS issuer, unnest(sqlc.arg(subjects)::text[]) AS subject
)
SELECT p.issuer, p.subject,
 (p.account_state <> 'active')::boolean AS closed,
 (CASE WHEN p.account_state = 'active' THEN p.nickname ELSE '' END)::text AS nickname,
 (CASE WHEN p.account_state = 'active' THEN p.revision ELSE 0 END)::bigint AS revision,
 (CASE WHEN p.account_state = 'active' THEN COALESCE((p.visibility->>'department')::boolean, false) ELSE false END)::boolean AS department
FROM requested
JOIN profiles.profiles p USING (issuer, subject);
