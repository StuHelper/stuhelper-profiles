package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) AccountState(ctx context.Context, who p.Principal) (string, error) {
	state, err := db.New(r.avatarDB(ctx)).GetAccountState(ctx, db.GetAccountStateParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", p.ErrNotFound
	}
	if err != nil {
		return "", p.ErrUnavailable
	}
	return state, nil
}

func decodeClosureRow(owner p.Principal, raw []byte) (p.ClosureRecord, error) {
	v := p.ClosureRecord{Owner: owner}
	if json.Unmarshal(raw, &v.Closure) != nil || !p.ValidClosureProgress(v.Closure) {
		return v, p.ErrUnavailable
	}
	return v, nil
}

func (r *Repository) Closure(ctx context.Context, id string) (p.ClosureRecord, error) {
	row, err := db.New(r.Pool).GetClosureByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p.ClosureRecord{}, p.ErrNotFound
	}
	if err != nil {
		return p.ClosureRecord{}, p.ErrUnavailable
	}
	record, err := decodeClosureRow(p.Principal{Issuer: row.Issuer, Subject: row.Subject}, row.Result)
	if err == nil && record.Closure.ID != id {
		return p.ClosureRecord{}, p.ErrUnavailable
	}
	return record, err
}

func (r *Repository) CurrentClosure(ctx context.Context, who p.Principal) (p.Closure, error) {
	row, err := db.New(r.Pool).GetLatestClosureByOwner(ctx, db.GetLatestClosureByOwnerParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Closure{}, p.ErrNotFound
	}
	if err != nil {
		return p.Closure{}, p.ErrUnavailable
	}
	v, err := decodeClosureRow(p.Principal{Issuer: row.Issuer, Subject: row.Subject}, row.Result)
	return v.Closure, err
}

// AcquireClosureStep returns a lease token or the current record when a peer owns the lease.
func (r *Repository) AcquireClosureStep(ctx context.Context, id string, ttl time.Duration) (p.ClosureRecord, string, error) {
	ms := ttl.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	row, err := db.New(r.Pool).AcquireClosureStep(ctx, db.AcquireClosureStepParams{
		ID:      id,
		Column2: ms,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		rec, err := r.Closure(ctx, id)
		return rec, "", err
	}
	if err != nil {
		return p.ClosureRecord{}, "", p.ErrUnavailable
	}
	rec, err := decodeClosureRow(p.Principal{Issuer: row.Issuer, Subject: row.Subject}, row.Result)
	return rec, row.ProcessingLeaseID, err
}

func (r *Repository) ReleaseClosureStep(ctx context.Context, id, lease string) error {
	if err := db.New(r.Pool).ReleaseClosureStep(ctx, db.ReleaseClosureStepParams{
		ID:                id,
		ProcessingLeaseID: pgText(lease),
	}); err != nil {
		return p.ErrUnavailable
	}
	return nil
}

func (r *Repository) LookupClosureRequest(ctx context.Context, actor p.Principal, key, action, id string, now time.Time) (p.Closure, bool, error) {
	var out p.Closure
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return out, false, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	lockKey, _ := json.Marshal(actor)
	if err = q.LockClosureActor(ctx, string(lockKey)); err != nil {
		return out, false, p.ErrUnavailable
	}
	if err = q.ExpireClosureRequest(ctx, db.ExpireClosureRequestParams{
		OwnerIssuer:  actor.Issuer,
		OwnerSubject: actor.Subject,
		RequestKey:   key,
		RequestedAt:  pgTime(now),
	}); err != nil {
		return out, false, p.ErrUnavailable
	}
	reqRow, err := q.GetClosureRequest(ctx, db.GetClosureRequestParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		Key:          key,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, p.ErrUnavailable
	}
	if reqRow.Action != action || reqRow.Target != id {
		return out, true, p.ErrConflict
	}
	if json.Unmarshal(reqRow.Result, &out) != nil {
		return out, true, p.ErrUnavailable
	}
	cRow, err := q.GetClosureByID(ctx, out.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, true, p.ErrNotFound
	}
	if err != nil {
		return out, true, p.ErrUnavailable
	}
	v, err := decodeClosureRow(p.Principal{Issuer: cRow.Issuer, Subject: cRow.Subject}, cRow.Result)
	if err != nil {
		return out, true, err
	}
	if action != "approve" {
		state, err := q.GetAccountState(ctx, db.GetAccountStateParams{
			Issuer:  v.Owner.Issuer,
			Subject: v.Owner.Subject,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return out, true, p.ErrNotFound
		}
		if err != nil {
			return out, true, p.ErrUnavailable
		}
		if state != "active" {
			return out, true, p.ErrClosed
		}
	}
	return v.Closure, true, nil
}

func (r *Repository) ChangeClosure(ctx context.Context, actor p.Principal, key, action, id string, now time.Time) (p.Closure, error) {
	return r.changeClosure(ctx, actor, key, action, id, now, false)
}

func (r *Repository) ChangeCooling(ctx context.Context, actor p.Principal, key, action, id string, now time.Time) (p.Closure, error) {
	return r.changeClosure(ctx, actor, key, action, id, now, true)
}

func (r *Repository) changeClosure(ctx context.Context, actor p.Principal, key, action, id string, now time.Time, cooling bool) (p.Closure, error) {
	var out p.Closure
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return out, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	// Serialize each actor's key namespace, independently of the target account.
	lockKey, _ := json.Marshal(actor)
	if err = q.LockClosureActor(ctx, string(lockKey)); err != nil {
		return out, p.ErrUnavailable
	}
	if err = q.ExpireClosureRequest(ctx, db.ExpireClosureRequestParams{
		OwnerIssuer:  actor.Issuer,
		OwnerSubject: actor.Subject,
		RequestKey:   key,
		RequestedAt:  pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	reqRow, err := q.GetClosureRequest(ctx, db.GetClosureRequestParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		Key:          key,
	})
	if err == nil {
		if reqRow.Action != action || reqRow.Target != id {
			return out, p.ErrConflict
		}
		if json.Unmarshal(reqRow.Result, &out) != nil {
			return out, p.ErrUnavailable
		}
		cRow, err := q.GetClosureByID(ctx, out.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, p.ErrNotFound
		}
		if err != nil {
			return out, p.ErrUnavailable
		}
		v, err := decodeClosureRow(p.Principal{Issuer: cRow.Issuer, Subject: cRow.Subject}, cRow.Result)
		if err != nil {
			return out, err
		}
		if action != "approve" {
			state, err := q.GetAccountState(ctx, db.GetAccountStateParams{
				Issuer:  v.Owner.Issuer,
				Subject: v.Owner.Subject,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return out, p.ErrNotFound
			}
			if err != nil {
				return out, p.ErrUnavailable
			}
			if state != "active" {
				return out, p.ErrClosed
			}
		}
		return v.Closure, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, p.ErrUnavailable
	}
	var who p.Principal
	if action == "request" {
		who = actor
	} else {
		ownerRow, err := q.GetClosureOwnerByID(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, p.ErrNotFound
		}
		if err != nil {
			return out, p.ErrUnavailable
		}
		who = p.Principal{Issuer: ownerRow.Issuer, Subject: ownerRow.Subject}
		if action == "cancel" && who != actor {
			return out, p.ErrNotFound
		}
	}
	acctRow, err := q.GetAccountStateAndPublicIDForUpdate(ctx, db.GetAccountStateAndPublicIDForUpdateParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return out, p.ErrNotFound
	}
	if err != nil {
		return out, p.ErrUnavailable
	}
	eventAction := action
	updateClosure := true
	if action == "request" {
		if acctRow.AccountState != "active" {
			return out, p.ErrClosed
		}
		exists, err := q.ActiveClosureExists(ctx, db.ActiveClosureExistsParams{
			Issuer:  who.Issuer,
			Subject: who.Subject,
		})
		if err != nil {
			return out, p.ErrUnavailable
		}
		if exists {
			return out, p.ErrConflict
		}
		if cooling {
			out.ID, err = q.ConsumeCoolingIntent(ctx, db.ConsumeCoolingIntentParams{
				Issuer:     actor.Issuer,
				Subject:    actor.Subject,
				RequestKey: key,
			})
		} else {
			if coolErr := p.ClosureCoolingErrorFor(ctx); coolErr != nil {
				return out, coolErr
			}
			out.ID, err = q.NewRandomUUID(ctx)
		}
		if err != nil {
			return out, p.ErrUnavailable
		}
		out.ProfileID = acctRow.PublicID
		out.State = "cooling"
		out.Revision = 1
		out.RequestedAt = now
		out.CoolingEndsAt = now.Add(p.ClosureCoolingDurationFor(ctx))
		out.CompletedSteps = []string{}
		out.PointsPolicy = p.PointsPolicy
	} else {
		cRow, err := q.GetClosureByIDForUpdate(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return out, p.ErrNotFound
		}
		if err != nil {
			return out, p.ErrUnavailable
		}
		record, err := decodeClosureRow(p.Principal{Issuer: cRow.Issuer, Subject: cRow.Subject}, cRow.Result)
		if err != nil {
			return out, err
		}
		if record.Closure.ID != id {
			return out, p.ErrUnavailable
		}
		out = record.Closure
		switch action {
		case "cancel":
			if out.State != "cooling" || !now.Before(out.CoolingEndsAt) {
				return out, p.ErrConflict
			}
			out.State = "cancelled"
			out.Revision++
		case "approve":
			if out.State == "cancelled" || now.Before(out.CoolingEndsAt) {
				return out, p.ErrConflict
			}
			if out.State == "closed" {
				raw, _ := json.Marshal(out)
				if err = q.InsertClosureRequest(ctx, db.InsertClosureRequestParams{
					ActorIssuer:  actor.Issuer,
					ActorSubject: actor.Subject,
					Key:          key,
					Action:       action,
					Target:       id,
					Result:       raw,
					CreatedAt:    pgTime(now),
				}); err != nil {
					return out, p.ErrUnavailable
				}
				if err = tx.Commit(ctx); err != nil {
					return out, p.ErrUnavailable
				}
				return out, nil
			}
			if out.State == "cooling" {
				out.State = "awaiting_assets"
				out.Revision++
			} else {
				eventAction = "retry"
				updateClosure = false
			}
		default:
			return out, p.ErrInput
		}
	}
	raw, _ := json.Marshal(out)
	if action == "request" {
		err = q.InsertClosure(ctx, db.InsertClosureParams{
			ID:        out.ID,
			Issuer:    who.Issuer,
			Subject:   who.Subject,
			State:     out.State,
			Result:    raw,
			CreatedAt: pgTime(now),
		})
	} else if updateClosure {
		err = q.UpdateClosureState(ctx, db.UpdateClosureStateParams{
			ID:        id,
			State:     out.State,
			Result:    raw,
			UpdatedAt: pgTime(now),
		})
	}
	if err != nil {
		return out, p.ErrUnavailable
	}
	if err = q.InsertClosureRequest(ctx, db.InsertClosureRequestParams{
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		Key:          key,
		Action:       action,
		Target:       id,
		Result:       raw,
		CreatedAt:    pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if cooling && action == "cancel" {
		if err = q.InsertCancelledCoolingIntent(ctx, db.InsertCancelledCoolingIntentParams{
			ClosureID:  out.ID,
			Issuer:     actor.Issuer,
			Subject:    actor.Subject,
			RequestKey: key,
		}); err != nil {
			return out, p.ErrUnavailable
		}
	}
	if err = q.InsertClosureEvent(ctx, db.InsertClosureEventParams{
		ClosureID:    out.ID,
		Action:       eventAction,
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		CreatedAt:    pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return out, p.ErrUnavailable
	}
	return out, nil
}

func (r *Repository) AdvanceClosure(ctx context.Context, id string, step int, blocker string, skipped []string, now time.Time) (p.Closure, error) {
	return r.AdvanceClosureBy(ctx, p.Principal{Issuer: "urn:stuhelper:profiles-service", Subject: "closure"}, id, step, blocker, skipped, now)
}

func (r *Repository) AdvanceClosureBy(ctx context.Context, actor p.Principal, id string, step int, blocker string, skipped []string, now time.Time) (p.Closure, error) {
	return r.AdvanceClosureByWithReasons(ctx, actor, id, step, blocker, nil, skipped, now)
}

func (r *Repository) AdvanceClosureByWithReasons(ctx context.Context, actor p.Principal, id string, step int, blocker string, pendingReasons, skipped []string, now time.Time) (p.Closure, error) {
	return r.advanceClosure(ctx, actor, id, "", step, blocker, pendingReasons, skipped, now)
}

func (r *Repository) AdvanceLeasedClosureStep(ctx context.Context, actor p.Principal, id, lease string, step int, blocker string, pendingReasons, skipped []string, now time.Time) (p.Closure, error) {
	if lease == "" {
		return p.Closure{}, p.ErrInput
	}
	return r.advanceClosure(ctx, actor, id, lease, step, blocker, pendingReasons, skipped, now)
}

func (r *Repository) advanceClosure(ctx context.Context, actor p.Principal, id, lease string, step int, blocker string, pendingReasons, skipped []string, now time.Time) (p.Closure, error) {
	if actor.Issuer == "" || actor.Subject == "" {
		actor = p.Principal{Issuer: "urn:stuhelper:profiles-service", Subject: "closure"}
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return p.Closure{}, p.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := db.New(tx)
	// Same lock order as application mutations: account row, then closure row.
	ownerRow, err := q.GetClosureOwnerByID(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Closure{}, p.ErrNotFound
	}
	if err != nil {
		return p.Closure{}, p.ErrUnavailable
	}
	who := p.Principal{Issuer: ownerRow.Issuer, Subject: ownerRow.Subject}
	if err = q.LockProfileRow(ctx, db.LockProfileRowParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	}); err != nil {
		return p.Closure{}, p.ErrUnavailable
	}
	cRow, err := q.GetClosureByIDForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Closure{}, p.ErrNotFound
	}
	if err != nil {
		return p.Closure{}, p.ErrUnavailable
	}
	record, err := decodeClosureRow(p.Principal{Issuer: cRow.Issuer, Subject: cRow.Subject}, cRow.Result)
	if err != nil {
		return p.Closure{}, err
	}
	out := record.Closure
	authorized, err := q.CheckClosureLeaseAuthorized(ctx, db.CheckClosureLeaseAuthorizedParams{
		ID:      id,
		Column2: lease,
	})
	if err != nil {
		return out, p.ErrUnavailable
	}
	if !authorized {
		return out, p.ErrConflict
	}
	if len(out.CompletedSteps) != step || out.State == "closed" {
		if err = q.ClearClosureLease(ctx, id); err != nil {
			return out, p.ErrUnavailable
		}
		if err = tx.Commit(ctx); err != nil {
			return out, p.ErrUnavailable
		}
		return out, nil
	}
	if out.State != "awaiting_assets" && out.State != "processing" {
		return out, p.ErrConflict
	}
	steps := []string{"assets", "sessions", "authorizations", "content"}
	if step < 0 || step >= len(steps) {
		return out, p.ErrInput
	}
	allowed := [][]string{
		{"billing"},
		{},
		{"open-platform", "storage", "storage-contribution"},
		{"reviews", "resources", "favorites", "qq-binding", "verification", "legal", "notifications", "community"},
	}
	for _, name := range skipped {
		if !slices.Contains(allowed[step], name) {
			return out, p.ErrInput
		}
	}
	normalizedReasons, ok := p.NormalizePendingReasons(pendingReasons)
	if !ok || (len(normalizedReasons) > 0 && (step != 0 || blocker != "assets_pending")) {
		return out, p.ErrInput
	}
	for _, name := range skipped {
		if !slices.Contains(out.SkippedModules, name) {
			out.SkippedModules = append(out.SkippedModules, name)
		}
	}
	out.Blocker = blocker
	if blocker == "assets_pending" {
		out.PendingReasons = normalizedReasons
	} else {
		out.PendingReasons = nil
	}
	out.Revision++
	var closedPublicID string
	var closedRev int64
	if blocker == "" {
		out.CompletedSteps = append(out.CompletedSteps, steps[step])
		out.State = "processing"
		if len(out.CompletedSteps) == 4 {
			out.State = "closed"
			out.CompletedAt = &now
			visibility, _ := json.Marshal(p.DefaultVisibility())
			consent, _ := json.Marshal(p.GroupCardConsent{})
			closedRow, err := q.MarkProfileClosed(ctx, db.MarkProfileClosedParams{
				Issuer:           who.Issuer,
				Subject:          who.Subject,
				Visibility:       visibility,
				GroupCardConsent: consent,
				ClosedAccountAt:  pgTime(now),
			})
			if err != nil {
				return out, p.ErrUnavailable
			}
			closedPublicID = closedRow.PublicID
			closedRev = closedRow.Revision
			if err = q.InsertProfileEventAt(ctx, db.InsertProfileEventAtParams{
				Issuer:    who.Issuer,
				Subject:   who.Subject,
				Revision:  closedRow.Revision,
				Kind:      "closed",
				CreatedAt: pgTime(now),
			}); err != nil {
				return out, p.ErrUnavailable
			}
		} else {
			if err = q.UpdateProfileAccountState(ctx, db.UpdateProfileAccountStateParams{
				Issuer:       who.Issuer,
				Subject:      who.Subject,
				AccountState: out.State,
			}); err != nil {
				return out, p.ErrUnavailable
			}
		}
	}
	raw, _ := json.Marshal(out)
	if err = q.UpdateClosureAdvance(ctx, db.UpdateClosureAdvanceParams{
		ID:        id,
		State:     out.State,
		Result:    raw,
		UpdatedAt: pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if out.State == "closed" {
		if err = q.EraseClosedAccountRequests(ctx, db.EraseClosedAccountRequestsParams{
			OwnerIssuer:  who.Issuer,
			OwnerSubject: who.Subject,
		}); err != nil {
			return out, p.ErrUnavailable
		}
		if r.captureClosureCompletions {
			if err = q.InsertClosureCompletion(ctx, db.InsertClosureCompletionParams{
				ClosureID:   id,
				Issuer:      who.Issuer,
				Subject:     who.Subject,
				CompletedAt: pgTime(now),
			}); err != nil {
				return out, p.ErrUnavailable
			}
		}
		if err = r.enqueueProfileEvent(ctx, tx, "profiles.account.closed", closedPublicID, closedRev, map[string]any{
			"public_id":  closedPublicID,
			"closure_id": id,
			"revision":   closedRev,
		}); err != nil {
			return out, p.ErrUnavailable
		}
	}
	if err = q.InsertClosureEvent(ctx, db.InsertClosureEventParams{
		ClosureID:    id,
		Action:       steps[step] + ":" + blocker,
		ActorIssuer:  actor.Issuer,
		ActorSubject: actor.Subject,
		CreatedAt:    pgTime(now),
	}); err != nil {
		return out, p.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return out, p.ErrUnavailable
	}
	return out, nil
}
