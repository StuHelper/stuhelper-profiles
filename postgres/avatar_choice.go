package postgres

import (
	"context"
	"errors"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) PendingAvatarChoices(ctx context.Context, after p.Principal, limit int) ([]p.Principal, error) {
	if (after != (p.Principal{}) && !after.Valid()) || limit < 1 || limit > 100 {
		return nil, p.ErrInput
	}
	rows, err := db.New(r.Pool).PendingAvatarChoices(ctx, db.PendingAvatarChoicesParams{
		Column1: after.Issuer,
		Column2: after.Subject,
		Limit:   int32(limit),
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	var owners []p.Principal
	for _, row := range rows {
		actor := p.Principal{Issuer: row.Issuer, Subject: row.Subject}
		if !actor.Valid() {
			return nil, p.ErrUnavailable
		}
		owners = append(owners, actor)
	}
	return owners, nil
}

func (r *Repository) PendingAvatarChoice(ctx context.Context, actor p.Principal) (string, error) {
	candidate, err := db.New(r.avatarDB(ctx)).PendingAvatarChoice(ctx, db.PendingAvatarChoiceParams{
		Issuer:  actor.Issuer,
		Subject: actor.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", p.ErrUnavailable
	}
	return candidate, nil
}
