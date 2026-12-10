package postgres

import (
	"context"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
)

const defaultDeliveredOutboxRetention = 90 * 24 * time.Hour

func (r *Repository) PruneDeliveredOutbox(ctx context.Context, before time.Time, limit int) (int64, error) {
	if r == nil || r.Pool == nil {
		return 0, p.ErrUnavailable
	}
	if before.IsZero() || limit < 1 || limit > 1000 {
		return 0, p.ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	n, err := db.New(r.Pool).CallPruneDeliveredOutbox(ctx, db.CallPruneDeliveredOutboxParams{
		Column1: pgTime(before),
		Column2: int32(limit),
	})
	if err != nil {
		return 0, p.ErrUnavailable
	}
	return n, nil
}

func (r *Repository) CleanupExpired(ctx context.Context, now time.Time, batchLimit int) (p.CleanupResult, error) {
	if now.IsZero() || batchLimit < 1 || batchLimit > 1000 {
		return p.CleanupResult{}, p.ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	q := db.New(r.Pool)
	row, err := q.CleanupExpired(ctx, db.CleanupExpiredParams{
		Column1: pgTime(now),
		Column2: int32(batchLimit),
	})
	if err != nil {
		return p.CleanupResult{}, p.ErrUnavailable
	}
	if _, err := q.CallPruneDeliveredOutbox(ctx, db.CallPruneDeliveredOutboxParams{
		Column1: pgTime(now.UTC().Add(-defaultDeliveredOutboxRetention)),
		Column2: int32(batchLimit),
	}); err != nil {
		return p.CleanupResult{}, p.ErrUnavailable
	}
	return p.CleanupResult{
		RequestsDeleted:        int(row.RequestsDeleted),
		ClosureRequestsDeleted: int(row.ClosureRequestsDeleted),
		ClosuresDeleted:        int(row.ClosuresDeleted),
		ClosureEventsDeleted:   int(row.ClosureEventsDeleted),
	}, nil
}
