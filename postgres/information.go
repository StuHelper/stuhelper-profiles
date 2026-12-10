package postgres

import (
	"context"
	"errors"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

// InformationProfile reads the profile, account state and latest event from one snapshot.
func (r *Repository) InformationProfile(ctx context.Context, target p.Principal) (p.Profile, string, time.Time, error) {
	row, err := db.New(r.Pool).GetInformationProfile(ctx, db.GetInformationProfileParams{
		Issuer:  target.Issuer,
		Subject: target.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Profile{}, "", time.Time{}, p.ErrNotFound
	}
	if err != nil {
		return p.Profile{}, "", time.Time{}, p.ErrUnavailable
	}
	v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
	if err != nil {
		return p.Profile{}, "", time.Time{}, err
	}
	var changedAt time.Time
	if row.ChangedAt.Valid {
		changedAt = row.ChangedAt.Time.UTC()
	}
	return v, row.AccountState, changedAt, nil
}
