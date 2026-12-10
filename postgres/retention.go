package postgres

import (
	"context"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
)

func (r *Repository) CleanupExpired(ctx context.Context, now time.Time, batchLimit int) (p.CleanupResult, error) {
	if now.IsZero() || batchLimit < 1 || batchLimit > 1000 {
		return p.CleanupResult{}, p.ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	row, err := db.New(r.Pool).CleanupExpired(ctx, db.CleanupExpiredParams{
		Column1: pgTime(now),
		Column2: int32(batchLimit),
	})
	if err != nil {
		return p.CleanupResult{}, p.ErrUnavailable
	}
	return p.CleanupResult{
		RequestsDeleted:        int(row.RequestsDeleted),
		ClosureRequestsDeleted: int(row.ClosureRequestsDeleted),
		ClosuresDeleted:        int(row.ClosuresDeleted),
		ClosureEventsDeleted:   int(row.ClosureEventsDeleted),
	}, nil
}
