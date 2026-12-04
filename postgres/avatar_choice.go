package postgres

import (
	"context"
	"database/sql"
	"errors"

	p "github.com/StuHelper/stuhelper-profiles"
)

const avatarChoiceSchema = `
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS avatar_pending_version_id text CHECK(avatar_pending_version_id IS NULL OR char_length(avatar_pending_version_id) BETWEEN 1 AND 128);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS avatar_submission_state text NOT NULL DEFAULT '' CHECK(
	avatar_submission_state IN ('','pending','rejected','failed') AND
	(avatar_submission_state='pending')=(avatar_pending_version_id IS NOT NULL));
CREATE INDEX IF NOT EXISTS profile_avatar_pending_choice_idx ON profiles.profiles(issuer,subject) WHERE account_state='active' AND avatar_submission_state='pending';
`

func (r *Repository) PendingAvatarChoices(ctx context.Context, after p.Principal, limit int) ([]p.Principal, error) {
	if (after != (p.Principal{}) && !after.Valid()) || limit < 1 || limit > 100 {
		return nil, p.ErrInput
	}
	rows, err := r.DB.QueryContext(ctx, `
		SELECT issuer,subject FROM profiles.profiles
		WHERE account_state='active' AND avatar_submission_state='pending' AND (issuer,subject)>($1,$2)
		ORDER BY issuer,subject LIMIT $3`, after.Issuer, after.Subject, limit)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	defer rows.Close()
	var owners []p.Principal
	for rows.Next() {
		var actor p.Principal
		if err := rows.Scan(&actor.Issuer, &actor.Subject); err != nil || !actor.Valid() {
			return nil, p.ErrUnavailable
		}
		owners = append(owners, actor)
	}
	if rows.Err() != nil {
		return nil, p.ErrUnavailable
	}
	return owners, nil
}

func (r *Repository) PendingAvatarChoice(ctx context.Context, actor p.Principal) (string, error) {
	var candidate string
	err := r.avatarDB(ctx).QueryRowContext(ctx, `
		SELECT avatar_pending_version_id FROM profiles.profiles
		WHERE issuer=$1 AND subject=$2 AND account_state='active' AND avatar_submission_state='pending'`,
		actor.Issuer, actor.Subject).Scan(&candidate)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", p.ErrUnavailable
	}
	return candidate, nil
}
