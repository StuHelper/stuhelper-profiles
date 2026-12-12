package postgres

import (
	"context"
	"errors"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

var psql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

func (r *Repository) lookupClosureCursor(ctx context.Context, after string) (time.Time, error) {
	createdAt, err := db.New(r.Pool).GetClosureCreatedAtByID(ctx, after)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, p.ErrInput
	}
	if err != nil {
		return time.Time{}, p.ErrUnavailable
	}
	return createdAt.Time.UTC(), nil
}

func (r *Repository) QueryClosures(ctx context.Context, filter p.ClosureFilter, now time.Time) (p.ClosurePage, error) {
	now = now.UTC()
	hasCursor := filter.After != ""
	var cursorAt time.Time
	cursorID := filter.After
	if hasCursor {
		var err error
		cursorAt, err = r.lookupClosureCursor(ctx, cursorID)
		if err != nil {
			return p.ClosurePage{}, err
		}
	}

	target := filter.Limit + 1
	items := make([]p.Closure, 0, target)
	for len(items) < target {
		batchSize := target - len(items)
		sb := psql.Select("created_at", "id", "issuer", "subject", "result").
			From("profiles.closures")
		if hasCursor {
			sb = sb.Where(sq.Expr("(created_at, id) > (?, ?)", cursorAt, cursorID))
		}
		if filter.State != "" {
			sb = sb.Where(sq.Eq{"state": filter.State})
		}
		if filter.Blocker != "" {
			sb = sb.Where(sq.Expr("COALESCE(result->>'blocker', '') = ?", filter.Blocker))
		}
		if filter.Actionable {
			// Include 1ms slack on PostgreSQL microsecond created_at, then verify exact CoolingEndsAt in Go.
			cutoff := now.Add(-7*24*time.Hour + time.Millisecond)
			sb = sb.Where(sq.Expr("(state IN ('awaiting_assets','processing') OR (state = 'cooling' AND created_at <= ?))", cutoff))
		}
		query, args, err := sb.OrderBy("created_at ASC", "id ASC").Limit(uint64(batchSize)).ToSql()
		if err != nil {
			return p.ClosurePage{}, p.ErrUnavailable
		}

		rows, err := r.Pool.Query(ctx, query, args...)
		if err != nil {
			return p.ClosurePage{}, p.ErrUnavailable
		}
		fetched := 0
		for rows.Next() {
			fetched++
			var rowAt time.Time
			var rowID string
			var v p.ClosureRecord
			var raw []byte
			if err := rows.Scan(&rowAt, &rowID, &v.Owner.Issuer, &v.Owner.Subject, &raw); err != nil {
				rows.Close()
				return p.ClosurePage{}, p.ErrUnavailable
			}
			v, err = decodeClosureRow(v.Owner, raw)
			if err != nil {
				rows.Close()
				return p.ClosurePage{}, p.ErrUnavailable
			}
			cursorAt = rowAt
			cursorID = rowID
			hasCursor = true
			if filter.Actionable && v.Closure.State == "cooling" && now.Before(v.Closure.CoolingEndsAt) {
				continue
			}
			items = append(items, v.Closure)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return p.ClosurePage{}, p.ErrUnavailable
		}
		rows.Close()
		if fetched < batchSize {
			break
		}
	}

	out := p.ClosurePage{Items: items}
	if len(items) > filter.Limit {
		out.Items = items[:filter.Limit]
		out.NextCursor = out.Items[len(out.Items)-1].ID
	}
	return out, nil
}

func parseStoredClosureAction(stored string) (action, blocker string) {
	idx := strings.IndexByte(stored, ':')
	if idx < 0 {
		return stored, ""
	}
	return stored[:idx], stored[idx+1:]
}

func (r *Repository) QueryClosureEvents(ctx context.Context, closureID string, hasCursor bool, cursorAt time.Time, cursorID int64, limit int) (p.ClosureEventPage, error) {
	sb := psql.Select(
		"e.id",
		"e.closure_id",
		"COALESCE(c.result->>'profile_id', '')",
		"e.action",
		"e.actor_issuer",
		"e.actor_subject",
		"e.created_at",
	).
		From("profiles.closure_events e").
		LeftJoin("profiles.closures c ON c.id = e.closure_id")
	if closureID != "" {
		sb = sb.Where(sq.Eq{"e.closure_id": closureID})
	}
	if hasCursor {
		sb = sb.Where(sq.Expr("(e.created_at, e.id) < (?, ?)", cursorAt, cursorID))
	}
	query, args, err := sb.OrderBy("e.created_at DESC", "e.id DESC").Limit(uint64(limit + 1)).ToSql()
	if err != nil {
		return p.ClosureEventPage{}, p.ErrUnavailable
	}

	rows, err := r.Pool.Query(ctx, query, args...)
	if err != nil {
		return p.ClosureEventPage{}, p.ErrUnavailable
	}
	defer rows.Close()
	items := make([]p.ClosureAuditEvent, 0, limit+1)
	for rows.Next() {
		var item p.ClosureAuditEvent
		var rawAction string
		if err := rows.Scan(&item.ID, &item.ClosureID, &item.ProfileID, &rawAction, &item.Actor.Issuer, &item.Actor.Subject, &item.CreatedAt); err != nil {
			return p.ClosureEventPage{}, p.ErrUnavailable
		}
		item.Action, item.Blocker = parseStoredClosureAction(rawAction)
		item.CreatedAt = item.CreatedAt.UTC()
		items = append(items, item)
	}
	if rows.Err() != nil {
		return p.ClosureEventPage{}, p.ErrUnavailable
	}
	out := p.ClosureEventPage{Items: items}
	if len(items) > limit {
		out.Items = items[:limit]
		last := out.Items[len(out.Items)-1]
		out.NextCursor = p.EncodeClosureEventCursor(last.CreatedAt, last.ID)
	}
	return out, nil
}

// ClosureAlerts returns only the presence of unresolved, due blockers.
func (r *Repository) ClosureAlerts(ctx context.Context) (assets, dependencies bool, err error) {
	row, err := db.New(r.Pool).ClosureAlerts(ctx)
	if err != nil {
		return false, false, err
	}
	return row.Assets, row.Dependencies, nil
}
