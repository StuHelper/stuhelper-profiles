package postgres

import (
	"context"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
)

// EnableClosureCompletions validates the host's grants and activates durable
// completion capture. Call during assembly, before processing any closures.
func (r *Repository) EnableClosureCompletions(ctx context.Context) error {
	if err := r.CheckRuntime(ctx); err != nil {
		return err
	}
	permitted, err := db.New(r.Pool).CheckClosureCompletionPrivileges(ctx)
	if err != nil || !permitted {
		return p.ErrUnavailable
	}
	r.captureClosureCompletions = true
	return nil
}

// PendingClosureCompletions returns at most 100 unacknowledged facts ordered by
// closure ID, strictly after the optional cursor. Restart from the first page
// after each pass to pick up new or previously failed events.
func (r *Repository) PendingClosureCompletions(ctx context.Context, after string, limit int) ([]p.ClosureCompletion, error) {
	if limit < 1 || limit > 100 || (after != "" && len(after) != 36) {
		return nil, p.ErrInput
	}
	if !r.captureClosureCompletions {
		return nil, p.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	rows, err := db.New(r.Pool).PendingClosureCompletions(ctx, db.PendingClosureCompletionsParams{
		Column1: after,
		Limit:   int32(limit),
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	out := make([]p.ClosureCompletion, 0, len(rows))
	for _, row := range rows {
		out = append(out, p.ClosureCompletion{
			ClosureID:   row.ClosureID,
			Owner:       p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			CompletedAt: row.CompletedAt.Time.UTC(),
		})
	}
	return out, nil
}

// AcknowledgeClosureCompletion removes a fact after the consumer has durably
// handled it. Repeating a successful acknowledgement has the same outcome.
func (r *Repository) AcknowledgeClosureCompletion(ctx context.Context, id string) error {
	if len(id) != 36 {
		return p.ErrInput
	}
	if !r.captureClosureCompletions {
		return p.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.New(r.Pool).AckClosureCompletion(ctx, id); err != nil {
		return p.ErrUnavailable
	}
	return nil
}
