package postgres

import (
	"context"
	"encoding/json"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Avatar operations run on the session that owns the PostgreSQL advisory lock.
// Reusing that connection also permits a runtime pool limited to one connection.
type avatarConnectionKey struct{ pool *pgxpool.Pool }

type avatarExecutor interface {
	db.DBTX
	Begin(context.Context) (pgx.Tx, error)
}

func (r *Repository) avatarDB(ctx context.Context) avatarExecutor {
	if conn, ok := ctx.Value(avatarConnectionKey{r.Pool}).(*pgxpool.Conn); ok {
		return conn
	}
	return r.Pool
}

// WithAvatarOwner serializes activation and release across application instances.
// The session lock allows recovery intent to commit before the external call.
func (r *Repository) WithAvatarOwner(ctx context.Context, who p.Principal, work func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := r.Pool.Acquire(ctx)
	if err != nil {
		return p.ErrUnavailable
	}
	defer conn.Release()

	key, err := json.Marshal([]string{who.Issuer, who.Subject})
	if err != nil {
		return p.ErrInput
	}
	discard := func() {
		closeCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		_ = conn.Conn().Close(closeCtx)
	}
	if err = db.New(conn).AcquireAvatarAdvisoryLock(ctx, string(key)); err != nil {
		discard()
		return p.ErrUnavailable
	}
	defer func() {
		release, stop := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer stop()
		unlocked, unlockErr := db.New(conn).ReleaseAvatarAdvisoryLock(release, string(key))
		if unlockErr != nil || !unlocked {
			discard()
		}
	}()
	return work(context.WithValue(ctx, avatarConnectionKey{r.Pool}, conn))
}
