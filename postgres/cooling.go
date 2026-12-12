package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func (r *Repository) LookupCoolingIntent(ctx context.Context, owner p.Principal, key string) (p.CoolingIntent, bool, error) {
	item := p.CoolingIntent{Owner: owner, Key: key}
	q := db.New(r.Pool)
	state, err := q.GetAccountState(ctx, db.GetAccountStateParams{
		Issuer:  owner.Issuer,
		Subject: owner.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, p.ErrUnavailable
	}
	if state != "active" {
		return item, true, p.ErrClosed
	}
	row, err := q.GetActiveCoolingIntent(ctx, db.GetActiveCoolingIntentParams{
		Issuer:  owner.Issuer,
		Subject: owner.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, p.ErrUnavailable
	}
	if row.RequestKey != key {
		return item, true, p.ErrConflict
	}
	item.ClosureID = row.ClosureID
	item.CoolingSeconds = int(row.CoolingSeconds)
	return item, true, nil
}

func (r *Repository) PrepareCooling(ctx context.Context, owner p.Principal, key string, now time.Time) (p.CoolingIntent, error) {
	item := p.CoolingIntent{Owner: owner, Key: key}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return item, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	actor, _ := json.Marshal(owner)
	if err = q.LockClosureActor(ctx, string(actor)); err != nil {
		return item, p.ErrUnavailable
	}
	if err = q.ExpireClosureRequest(ctx, db.ExpireClosureRequestParams{
		OwnerIssuer:  owner.Issuer,
		OwnerSubject: owner.Subject,
		RequestKey:   key,
		RequestedAt:  pgTime(now),
	}); err != nil {
		return item, p.ErrUnavailable
	}
	prior, err := q.ClosureRequestExists(ctx, db.ClosureRequestExistsParams{
		ActorIssuer:  owner.Issuer,
		ActorSubject: owner.Subject,
		Key:          key,
	})
	if err != nil {
		return item, p.ErrUnavailable
	}
	if prior {
		return item, nil
	}
	state, err := q.GetAccountStateForUpdate(ctx, db.GetAccountStateForUpdateParams{
		Issuer:  owner.Issuer,
		Subject: owner.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return item, p.ErrNotFound
	}
	if err != nil {
		return item, p.ErrUnavailable
	}
	if state != "active" {
		return item, p.ErrClosed
	}
	activeClosure, err := q.ActiveClosureExists(ctx, db.ActiveClosureExistsParams{
		Issuer:  owner.Issuer,
		Subject: owner.Subject,
	})
	if err != nil {
		return item, p.ErrUnavailable
	}
	if activeClosure {
		return item, p.ErrConflict
	}
	existing, err := q.GetActiveCoolingIntentForUpdate(ctx, db.GetActiveCoolingIntentForUpdateParams{
		Issuer:  owner.Issuer,
		Subject: owner.Subject,
	})
	if err == nil {
		if existing.RequestKey != key {
			return item, p.ErrConflict
		}
		item.ClosureID = existing.ClosureID
		item.CoolingSeconds = int(existing.CoolingSeconds)
		if err := tx.Commit(ctx); err != nil {
			return item, p.ErrUnavailable
		}
		return item, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return item, p.ErrUnavailable
	}
	if coolErr := p.ClosureCoolingErrorFor(ctx); coolErr != nil {
		return item, coolErr
	}
	coolingSeconds := int32(p.ClosureCoolingDurationFor(ctx) / time.Second)
	upserted, err := q.UpsertCoolingIntent(ctx, db.UpsertCoolingIntentParams{
		Issuer:         owner.Issuer,
		Subject:        owner.Subject,
		RequestKey:     key,
		CoolingSeconds: pgtype.Int4{Int32: coolingSeconds, Valid: true},
	})
	if err != nil {
		return item, p.ErrUnavailable
	}
	if upserted.RequestKey != key {
		return item, p.ErrConflict
	}
	item.ClosureID = upserted.ClosureID
	item.CoolingSeconds = int(upserted.CoolingSeconds)
	if err := tx.Commit(ctx); err != nil {
		return item, p.ErrUnavailable
	}
	return item, nil
}

func (r *Repository) PendingCooling(ctx context.Context, limit int) ([]p.CoolingIntent, error) {
	rows, err := db.New(r.Pool).ClaimPendingCoolingIntents(ctx, int32(limit))
	if err != nil {
		return nil, p.ErrUnavailable
	}
	items := make([]p.CoolingIntent, 0, len(rows))
	for _, row := range rows {
		items = append(items, p.CoolingIntent{
			Owner:          p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			ClosureID:      row.ClosureID,
			Key:            row.RequestKey,
			Cancelled:      row.Cancelled,
			CoolingSeconds: int(row.CoolingSeconds),
		})
	}
	return items, nil
}

func (r *Repository) AcknowledgeCooling(ctx context.Context, item p.CoolingIntent) error {
	err := db.New(r.Pool).DeleteCancelledCoolingIntent(ctx, db.DeleteCancelledCoolingIntentParams{
		ClosureID: item.ClosureID,
		Issuer:    item.Owner.Issuer,
		Subject:   item.Owner.Subject,
	})
	if err != nil {
		return p.ErrUnavailable
	}
	return nil
}
