package postgres

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/StuHelper/stuhelper-platform/migrate"
	"github.com/StuHelper/stuhelper-platform/outbox"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type Repository struct {
	Pool *pgxpool.Pool

	captureClosureCompletions bool
	outboxOnce                sync.Once
	outboxQueue               *outbox.Queue
}

func New(pool *pgxpool.Pool) *Repository {
	return &Repository{Pool: pool}
}

func (r *Repository) Outbox() *outbox.Queue {
	r.outboxOnce.Do(func() {
		q, err := outbox.New("profiles")
		if err == nil {
			r.outboxQueue = q
		}
	})
	return r.outboxQueue
}

func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return migrate.Up(ctx, pool, migrate.Options{
		Schema: "profiles",
		FS:     migrationsFS,
		Dir:    "migrations",
	})
}

func (r *Repository) Ready(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return p.ErrUnavailable
	}
	return r.Pool.Ping(ctx)
}

func (r *Repository) CheckRuntime(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return p.ErrUnavailable
	}
	unsafe, err := db.New(r.Pool).CheckRuntimePrivileges(ctx)
	if err != nil || unsafe {
		return p.ErrUnavailable
	}
	return r.Ready(ctx)
}

func pgTime(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgNullableTime(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t.UTC(), Valid: true}
}

func pgText(s string) pgtype.Text {
	if s == "" {
		return pgtype.Text{}
	}
	return pgtype.Text{String: s, Valid: true}
}

func decodeProfileFields(id, nickname string, revision int64, bio string, rawVis, rawConsent []byte, avatarVersionID string) (p.Profile, error) {
	v := p.Profile{
		ID:              id,
		Nickname:        nickname,
		Revision:        revision,
		Bio:             bio,
		AvatarVersionID: avatarVersionID,
	}
	if json.Unmarshal(rawVis, &v.Visibility) != nil || json.Unmarshal(rawConsent, &v.GroupCardConsent) != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	v.NicknameRequired = v.Nickname == ""
	return v, nil
}

func decodeOwnRow(row db.GetOwnProfileRow) (p.Profile, string, error) {
	v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
	if err != nil {
		return p.Profile{}, "", err
	}
	v.AvatarSubmissionState = row.AvatarSubmissionState
	v.NicknameSubmissionState = row.NicknameSubmissionState
	return v, row.AccountState, nil
}

func decodeOwnForUpdateRow(row db.GetOwnProfileForUpdateRow) (p.Profile, string, string, error) {
	v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
	if err != nil {
		return p.Profile{}, "", "", err
	}
	v.AvatarSubmissionState = row.AvatarSubmissionState
	v.NicknameSubmissionState = row.NicknameSubmissionState
	return v, row.AccountState, row.AvatarPendingVersionID, nil
}

func (r *Repository) enqueueProfileEvent(ctx context.Context, tx pgx.Tx, topic, publicID string, revision int64, payload any) error {
	if r.Outbox() == nil {
		return nil
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = r.Outbox().Enqueue(ctx, tx, outbox.Event{
		Topic:       topic,
		AggregateID: publicID,
		Revision:    revision,
		Payload:     body,
	})
	return err
}

func (r *Repository) Get(ctx context.Context, who p.Principal) (p.Profile, error) {
	row, err := db.New(r.avatarDB(ctx)).GetOwnProfile(ctx, db.GetOwnProfileParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Profile{}, p.ErrNotFound
	}
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	v, state, err := decodeOwnRow(row)
	if err != nil {
		return v, err
	}
	if state != "active" {
		return p.Profile{}, p.ErrClosed
	}
	return v, nil
}

func (r *Repository) Public(ctx context.Context, id string) (p.PublicRecord, error) {
	row, err := db.New(r.Pool).GetPublicProfile(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p.PublicRecord{}, p.ErrNotFound
	}
	if err != nil {
		return p.PublicRecord{}, p.ErrUnavailable
	}
	if row.AccountState == "closed" {
		// The old public URL is a tombstone, never a lookup for the new display alias.
		return p.PublicRecord{Profile: p.Profile{ID: row.PublicID, Revision: row.Revision, Nickname: "已注销用户"}}, nil
	}
	v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
	if err != nil {
		return p.PublicRecord{}, err
	}
	return p.PublicRecord{
		Owner:   p.Principal{Issuer: row.Issuer, Subject: row.Subject},
		Profile: v,
	}, nil
}

func (r *Repository) Ensure(ctx context.Context, who p.Principal, name string) (p.Profile, error) {
	return r.EnsureWithNickname(ctx, who, name, p.NicknameChoice{})
}

func (r *Repository) EnsureWithNickname(ctx context.Context, who p.Principal, name string, choice p.NicknameChoice) (p.Profile, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	n, err := q.EnsureProfileInsert(ctx, db.EnsureProfileInsertParams{
		Issuer:                  who.Issuer,
		Subject:                 who.Subject,
		Nickname:                name,
		NicknameSubmissionState: choice.State,
		Column5:                 choice.ID,
		Column6:                 choice.Value,
		NicknameSubmittedAt:     pgNullableTime(choice.SubmittedAt),
	})
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	if n > 0 {
		if err = q.InsertProfileEvent(ctx, db.InsertProfileEventParams{
			Issuer:   who.Issuer,
			Subject:  who.Subject,
			Revision: 1,
			Kind:     "created",
		}); err != nil {
			return p.Profile{}, p.ErrUnavailable
		}
	}
	row, err := q.GetOwnProfileForUpdate(ctx, db.GetOwnProfileForUpdateParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Profile{}, p.ErrNotFound
	}
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	out, state, _, err := decodeOwnForUpdateRow(row)
	if err != nil {
		return out, err
	}
	if state != "active" {
		return p.Profile{}, p.ErrClosed
	}
	if n > 0 {
		if err = r.enqueueProfileEvent(ctx, tx, "profiles.profile.created", out.ID, out.Revision, map[string]any{
			"public_id": out.ID,
			"revision":  out.Revision,
		}); err != nil {
			return p.Profile{}, p.ErrUnavailable
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	return out, nil
}

func (r *Repository) Update(ctx context.Context, who p.Principal, key string, in p.Update) (p.Profile, error) {
	return r.UpdateAt(ctx, who, key, in, time.Now().UTC())
}

func (r *Repository) UpdateAt(ctx context.Context, who p.Principal, key string, in p.Update, now time.Time) (p.Profile, error) {
	now = now.UTC()
	tx, err := r.avatarDB(ctx).Begin(ctx)
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	row, err := q.GetOwnProfileForUpdate(ctx, db.GetOwnProfileForUpdateParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Profile{}, p.ErrNotFound
	}
	if err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	current, state, pending, err := decodeOwnForUpdateRow(row)
	if err != nil {
		return current, err
	}
	if state != "active" {
		return current, p.ErrClosed
	}
	if err = q.ExpireProfileRequest(ctx, db.ExpireProfileRequestParams{
		OwnerIssuer:  who.Issuer,
		OwnerSubject: who.Subject,
		RequestKey:   key,
		RequestedAt:  pgTime(now),
	}); err != nil {
		return current, p.ErrUnavailable
	}
	digest := in.RequestDigest()
	reqRow, err := q.GetProfileRequest(ctx, db.GetProfileRequestParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
		Key:     key,
	})
	if err == nil {
		if reqRow.Digest != digest {
			return current, p.ErrConflict
		}
		var out p.Profile
		if json.Unmarshal(reqRow.Result, &out) != nil {
			return out, p.ErrUnavailable
		}
		return out, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return current, p.ErrUnavailable
	}
	if match := in.PendingAvatarMatch(); match != "" {
		if match != pending {
			return current, p.ErrConflict
		}
	} else if current.Revision != in.Revision {
		return current, p.ErrConflict
	}
	out := current
	if in.UpdatesNickname() {
		out.Nickname = in.Nickname
		out.NicknameRequired = false
	}
	out.Revision++
	if in.Bio != nil {
		out.Bio = *in.Bio
	}
	if in.Visibility != nil {
		out.Visibility = *in.Visibility
	}
	if in.GroupCardConsent != nil {
		out.GroupCardConsent = *in.GroupCardConsent
	}
	if in.AvatarVersionID != nil {
		out.AvatarVersionID = *in.AvatarVersionID
	}
	choice, changesChoice := in.AvatarChoiceChange()
	if changesChoice {
		pending = choice.VersionID
		out.AvatarSubmissionState = choice.State
	}
	nicknameChoice, changesNicknameChoice := in.NicknameChoiceChange()
	if changesNicknameChoice {
		out.NicknameSubmissionState = nicknameChoice.State
	}
	consent, _ := json.Marshal(out.GroupCardConsent)
	visibility, _ := json.Marshal(out.Visibility)
	saved, _ := json.Marshal(out)

	if err = q.UpdateProfileRow(ctx, db.UpdateProfileRowParams{
		Issuer:                  who.Issuer,
		Subject:                 who.Subject,
		Nickname:                out.Nickname,
		Revision:                out.Revision,
		Bio:                     out.Bio,
		Visibility:              visibility,
		GroupCardConsent:        consent,
		Column8:                 out.AvatarVersionID,
		Column9:                 pending,
		AvatarSubmissionState:   out.AvatarSubmissionState,
		NicknameSubmissionState: out.NicknameSubmissionState,
		Column12:                changesNicknameChoice,
		Column13:                nicknameChoice.ID,
		Column14:                nicknameChoice.Value,
		NicknameSubmittedAt:     pgNullableTime(nicknameChoice.SubmittedAt),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if out.AvatarVersionID != "" {
		if err = q.DeleteAvatarRelease(ctx, db.DeleteAvatarReleaseParams{
			Issuer:    who.Issuer,
			Subject:   who.Subject,
			VersionID: out.AvatarVersionID,
		}); err != nil {
			return out, p.ErrUnavailable
		}
	}
	if current.AvatarVersionID != "" && current.AvatarVersionID != out.AvatarVersionID {
		if _, err = q.InsertAvatarRelease(ctx, db.InsertAvatarReleaseParams{
			Issuer:    who.Issuer,
			Subject:   who.Subject,
			ProfileID: out.ID,
			VersionID: current.AvatarVersionID,
		}); err != nil {
			return out, p.ErrUnavailable
		}
	}
	if err = q.InsertProfileRequest(ctx, db.InsertProfileRequestParams{
		Issuer:    who.Issuer,
		Subject:   who.Subject,
		Key:       key,
		Digest:    digest,
		Result:    saved,
		CreatedAt: pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if err = q.InsertProfileEvent(ctx, db.InsertProfileEventParams{
		Issuer:   who.Issuer,
		Subject:  who.Subject,
		Revision: out.Revision,
		Kind:     "updated",
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if err = r.enqueueProfileEvent(ctx, tx, "profiles.profile.updated", out.ID, out.Revision, map[string]any{
		"public_id": out.ID,
		"revision":  out.Revision,
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	return out, nil
}
