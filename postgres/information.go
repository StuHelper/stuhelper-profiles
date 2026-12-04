package postgres

import (
	"context"
	"database/sql"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
)

// InformationProfile reads the profile, account state and latest event from one snapshot.
func (r *Repository) InformationProfile(ctx context.Context, target p.Principal) (p.Profile, string, time.Time, error) {
	row := r.DB.QueryRowContext(ctx, `SELECT account_state,`+columns+`,
		(SELECT created_at FROM profiles.events
		 WHERE issuer=profile.issuer AND subject=profile.subject ORDER BY id DESC LIMIT 1)
		FROM profiles.profiles AS profile WHERE issuer=$1 AND subject=$2`, target.Issuer, target.Subject)
	var changedAt sql.NullTime
	v, state, err := scanWithState(row, &changedAt)
	return v, state, changedAt.Time.UTC(), err
}
