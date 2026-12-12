package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func auditKeyHash(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

func toScreeningSettings(revision int64, nicknameEnabled bool, nicknameRule string, avatarEnabled bool, avatarRule string) p.ProfileScreeningSettings {
	return p.ProfileScreeningSettings{
		Revision: revision,
		Nickname: p.ProfileScreeningRule{
			Enabled:   nicknameEnabled,
			LocalRule: p.ScreeningOutcome(nicknameRule),
		},
		Avatar: p.ProfileScreeningRule{
			Enabled:   avatarEnabled,
			LocalRule: p.ScreeningOutcome(avatarRule),
		},
	}
}

func (r *Repository) ProfileScreening(ctx context.Context) (p.ProfileScreeningSettings, error) {
	row, err := db.New(r.avatarDB(ctx)).GetScreeningSettings(ctx)
	if err != nil {
		return p.ProfileScreeningSettings{}, p.ErrUnavailable
	}
	return toScreeningSettings(row.Revision, row.NicknameEnabled, row.NicknameRule, row.AvatarEnabled, row.AvatarRule), nil
}

func (r *Repository) UpdateProfileScreening(ctx context.Context, actor p.Principal, key string, in p.ProfileScreeningSettings, at time.Time) (p.ProfileScreeningSettings, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return p.ProfileScreeningSettings{}, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	row, err := q.GetScreeningSettingsForUpdate(ctx)
	if err != nil {
		return p.ProfileScreeningSettings{}, p.ErrUnavailable
	}
	current := toScreeningSettings(row.Revision, row.NicknameEnabled, row.NicknameRule, row.AvatarEnabled, row.AvatarRule)

	keyHash := auditKeyHash(key)
	prior, err := q.LookupScreeningChange(ctx, db.LookupScreeningChangeParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		KeyHash:      keyHash,
		Column4:      pgTime(at),
	})
	if err == nil {
		var previous, response p.ProfileScreeningSettings
		if json.Unmarshal(prior.Request, &previous) != nil || json.Unmarshal(prior.Response, &response) != nil {
			return current, p.ErrUnavailable
		}
		if previous != in {
			return current, p.ErrConflict
		}
		return response, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return current, p.ErrUnavailable
	}
	if current.Revision != in.Revision {
		return current, p.ErrConflict
	}
	out := in
	out.Revision++
	if err = q.UpdateScreeningSettings(ctx, db.UpdateScreeningSettingsParams{
		Revision:        out.Revision,
		NicknameEnabled: out.Nickname.Enabled,
		NicknameRule:    string(out.Nickname.LocalRule),
		AvatarEnabled:   out.Avatar.Enabled,
		AvatarRule:      string(out.Avatar.LocalRule),
	}); err != nil {
		return current, p.ErrUnavailable
	}
	requestBytes, _ := json.Marshal(in)
	responseBytes, _ := json.Marshal(out)
	if err = q.InsertScreeningChange(ctx, db.InsertScreeningChangeParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		KeyHash:      keyHash,
		Request:      requestBytes,
		Response:     responseBytes,
		CreatedAt:    pgTime(at),
	}); err != nil {
		return current, p.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return current, p.ErrUnavailable
	}
	return out, nil
}

func (r *Repository) NicknameReviews(ctx context.Context, after string, limit int) (p.NicknameReviewPage, error) {
	out := p.NicknameReviewPage{Items: []p.NicknameReviewItem{}}
	rows, err := db.New(r.Pool).ListPendingNicknameReviews(ctx, db.ListPendingNicknameReviewsParams{
		Column1: after,
		Limit:   int32(limit + 1),
	})
	if err != nil {
		return out, p.ErrUnavailable
	}
	for _, row := range rows {
		out.Items = append(out.Items, p.NicknameReviewItem{
			ID:          row.NicknamePendingID.String,
			ProfileID:   row.PublicID,
			Nickname:    row.NicknamePendingValue.String,
			SubmittedAt: row.NicknameSubmittedAt.Time.UTC(),
		})
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		out.NextCursor = out.Items[limit-1].ID
	}
	return out, nil
}

func (r *Repository) DecideNicknameReview(ctx context.Context, actor p.Principal, key, proposal, decision string, at time.Time) (p.NicknameReviewReceipt, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	keyHash := auditKeyHash(key)
	replayKey, _ := json.Marshal([]string{actor.Issuer, actor.Subject, keyHash})
	if err = q.LockNicknameReviewKey(ctx, string(replayKey)); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	prior, err := q.LookupNicknameReviewDecision(ctx, db.LookupNicknameReviewDecisionParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		KeyHash:      keyHash,
		Column4:      pgTime(at),
	})
	if err == nil {
		if prior.ProposalID != proposal || prior.Decision != decision {
			return p.NicknameReviewReceipt{}, p.ErrConflict
		}
		return p.NicknameReviewReceipt{ID: prior.ProposalID, Decision: prior.Decision}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	pending, err := q.GetPendingNicknameForUpdate(ctx, pgText(proposal))
	if errors.Is(err, pgx.ErrNoRows) {
		return p.NicknameReviewReceipt{}, p.ErrConflict
	}
	if err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	visibleName, state := pending.Nickname, "rejected"
	if decision == "approve" {
		visibleName, state = pending.NicknamePendingValue.String, ""
	}
	if err = q.ApplyNicknameDecision(ctx, db.ApplyNicknameDecisionParams{
		Issuer:                  pending.Issuer,
		Subject:                 pending.Subject,
		Nickname:                visibleName,
		Revision:                pending.Revision + 1,
		NicknameSubmissionState: state,
	}); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if err = q.InsertProfileEvent(ctx, db.InsertProfileEventParams{
		Issuer:   pending.Issuer,
		Subject:  pending.Subject,
		Revision: pending.Revision + 1,
		Kind:     "updated",
	}); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if err = q.InsertNicknameReviewDecision(ctx, db.InsertNicknameReviewDecisionParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		KeyHash:      keyHash,
		ProfileID:    pending.PublicID,
		ProposalID:   proposal,
		Decision:     decision,
		CreatedAt:    pgTime(at),
	}); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if err = r.enqueueProfileEvent(ctx, tx, "profiles.profile.updated", pending.PublicID, pending.Revision+1, map[string]any{
		"public_id": pending.PublicID,
		"revision":  pending.Revision + 1,
	}); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	return p.NicknameReviewReceipt{ID: proposal, Decision: decision}, nil
}
