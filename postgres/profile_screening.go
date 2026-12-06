package postgres

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
)

const profileScreeningSchema = `
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_pending_id text;
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_pending_value text CHECK(nickname_pending_value IS NULL OR char_length(nickname_pending_value) BETWEEN 1 AND 20);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_submitted_at timestamptz;
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_submission_state text NOT NULL DEFAULT '' CHECK(
	nickname_submission_state IN ('','pending','rejected') AND
	(nickname_submission_state='pending')=(nickname_pending_id IS NOT NULL AND nickname_pending_value IS NOT NULL AND nickname_submitted_at IS NOT NULL));
CREATE UNIQUE INDEX IF NOT EXISTS profile_nickname_pending_choice_idx ON profiles.profiles(nickname_pending_id) WHERE nickname_submission_state='pending';

CREATE TABLE IF NOT EXISTS profiles.screening_settings(
	singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),
	revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
	nickname_enabled boolean NOT NULL DEFAULT false,
	nickname_rule text NOT NULL DEFAULT 'pass' CHECK(nickname_rule IN('pass','reject','refer')),
	avatar_enabled boolean NOT NULL DEFAULT false,
	avatar_rule text NOT NULL DEFAULT 'pass' CHECK(avatar_rule IN('pass','reject','refer')));
INSERT INTO profiles.screening_settings(singleton) VALUES (true) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS profiles.screening_changes(
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	actor_issuer text NOT NULL, actor_subject text NOT NULL, key_hash text NOT NULL,
	request jsonb NOT NULL, response jsonb NOT NULL, created_at timestamptz NOT NULL);
CREATE INDEX IF NOT EXISTS profiles_screening_changes_replay_idx ON profiles.screening_changes(actor_issuer,actor_subject,key_hash,created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_screening_changes_retention_idx ON profiles.screening_changes(created_at,id);

CREATE TABLE IF NOT EXISTS profiles.nickname_review_decisions(
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	actor_issuer text NOT NULL, actor_subject text NOT NULL, key_hash text NOT NULL,
	profile_id text NOT NULL, proposal_id text NOT NULL UNIQUE,
	decision text NOT NULL CHECK(decision IN ('approve','reject')), created_at timestamptz NOT NULL);
CREATE INDEX IF NOT EXISTS profiles_nickname_review_replay_idx ON profiles.nickname_review_decisions(actor_issuer,actor_subject,key_hash,created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_nickname_review_retention_idx ON profiles.nickname_review_decisions(created_at,id);
`

func auditKeyHash(key string) string {
	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])
}

const screeningSettingsSQL = `SELECT revision,nickname_enabled,nickname_rule,avatar_enabled,avatar_rule FROM profiles.screening_settings WHERE singleton`

func scanScreeningSettings(row scanner) (p.ProfileScreeningSettings, error) {
	var out p.ProfileScreeningSettings
	if err := row.Scan(&out.Revision, &out.Nickname.Enabled, &out.Nickname.LocalRule, &out.Avatar.Enabled, &out.Avatar.LocalRule); err != nil {
		return out, p.ErrUnavailable
	}
	return out, nil
}

func (r *Repository) ProfileScreening(ctx context.Context) (p.ProfileScreeningSettings, error) {
	return scanScreeningSettings(r.avatarDB(ctx).QueryRowContext(ctx, screeningSettingsSQL))
}

func (r *Repository) UpdateProfileScreening(ctx context.Context, actor p.Principal, key string, in p.ProfileScreeningSettings, at time.Time) (p.ProfileScreeningSettings, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return p.ProfileScreeningSettings{}, p.ErrUnavailable
	}
	defer tx.Rollback()
	current, err := scanScreeningSettings(tx.QueryRowContext(ctx, screeningSettingsSQL+` FOR UPDATE`))
	if err != nil {
		return current, err
	}
	var requestBytes, responseBytes []byte
	keyHash := auditKeyHash(key)
	err = tx.QueryRowContext(ctx, `
		SELECT request,response FROM profiles.screening_changes WHERE actor_issuer=$1 AND actor_subject=$2 AND key_hash=$3
		AND created_at>=LEAST($4,statement_timestamp())-interval '24 hours' ORDER BY created_at DESC,id DESC LIMIT 1`,
		actor.Issuer, actor.Subject, keyHash, at).Scan(&requestBytes, &responseBytes)
	if err == nil {
		var previous, response p.ProfileScreeningSettings
		if json.Unmarshal(requestBytes, &previous) != nil || json.Unmarshal(responseBytes, &response) != nil {
			return current, p.ErrUnavailable
		}
		if previous != in {
			return current, p.ErrConflict
		}
		return response, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return current, p.ErrUnavailable
	}
	if current.Revision != in.Revision {
		return current, p.ErrConflict
	}
	out := in
	out.Revision++
	if _, err := tx.ExecContext(ctx, `
		UPDATE profiles.screening_settings SET revision=$1,nickname_enabled=$2,nickname_rule=$3,avatar_enabled=$4,avatar_rule=$5
		WHERE singleton`, out.Revision, out.Nickname.Enabled, out.Nickname.LocalRule, out.Avatar.Enabled, out.Avatar.LocalRule); err != nil {
		return current, p.ErrUnavailable
	}
	requestBytes, _ = json.Marshal(in)
	responseBytes, _ = json.Marshal(out)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles.screening_changes(actor_issuer,actor_subject,key_hash,request,response,created_at) VALUES($1,$2,$3,$4,$5,$6)`,
		actor.Issuer, actor.Subject, keyHash, requestBytes, responseBytes, at); err != nil {
		return current, p.ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return current, p.ErrUnavailable
	}
	return out, nil
}

func nicknameSubmissionTime(choice p.NicknameChoice) any {
	if choice.SubmittedAt.IsZero() {
		return nil
	}
	return choice.SubmittedAt
}

func (r *Repository) NicknameReviews(ctx context.Context, after string, limit int) (p.NicknameReviewPage, error) {
	out := p.NicknameReviewPage{Items: []p.NicknameReviewItem{}}
	rows, err := r.DB.QueryContext(ctx, `
		SELECT nickname_pending_id,public_id,nickname_pending_value,nickname_submitted_at
		FROM profiles.profiles WHERE account_state='active' AND nickname_submission_state='pending' AND nickname_pending_id>$1
		ORDER BY nickname_pending_id LIMIT $2`, after, limit+1)
	if err != nil {
		return out, p.ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var item p.NicknameReviewItem
		if err := rows.Scan(&item.ID, &item.ProfileID, &item.Nickname, &item.SubmittedAt); err != nil {
			return p.NicknameReviewPage{}, p.ErrUnavailable
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return p.NicknameReviewPage{}, p.ErrUnavailable
	}
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		out.NextCursor = out.Items[limit-1].ID
	}
	return out, nil
}

func (r *Repository) DecideNicknameReview(ctx context.Context, actor p.Principal, key, proposal, decision string, at time.Time) (p.NicknameReviewReceipt, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	defer tx.Rollback()
	// Serialize idempotency for a reviewer and operation key independently of
	// which proposal the request mentions.
	keyHash := auditKeyHash(key)
	replayKey, _ := json.Marshal([]string{actor.Issuer, actor.Subject, keyHash})
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,992741))`, string(replayKey)); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	var receipt p.NicknameReviewReceipt
	err = tx.QueryRowContext(ctx, `
		SELECT proposal_id,decision FROM profiles.nickname_review_decisions WHERE actor_issuer=$1 AND actor_subject=$2 AND key_hash=$3
		AND created_at>=LEAST($4,statement_timestamp())-interval '24 hours' ORDER BY created_at DESC,id DESC LIMIT 1`,
		actor.Issuer, actor.Subject, keyHash, at).Scan(&receipt.ID, &receipt.Decision)
	if err == nil {
		if receipt.ID != proposal || receipt.Decision != decision {
			return p.NicknameReviewReceipt{}, p.ErrConflict
		}
		return receipt, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	var profileID, issuer, subject, current, candidate string
	var revision int64
	err = tx.QueryRowContext(ctx, `
		SELECT public_id,issuer,subject,nickname,nickname_pending_value,revision FROM profiles.profiles
		WHERE nickname_pending_id=$1 AND account_state='active' AND nickname_submission_state='pending' FOR UPDATE`,
		proposal).Scan(&profileID, &issuer, &subject, &current, &candidate, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return p.NicknameReviewReceipt{}, p.ErrConflict
	}
	if err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	visibleName, state := current, "rejected"
	if decision == "approve" {
		visibleName, state = candidate, ""
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE profiles.profiles
		SET nickname=$3,revision=$4,nickname_submission_state=$5,nickname_pending_id=NULL,nickname_pending_value=NULL,nickname_submitted_at=NULL
		WHERE issuer=$1 AND subject=$2`, issuer, subject, visibleName, revision+1, state); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles.events(issuer,subject,revision,kind) VALUES($1,$2,$3,'updated')`, issuer, subject, revision+1); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO profiles.nickname_review_decisions(actor_issuer,actor_subject,key_hash,profile_id,proposal_id,decision,created_at)
		VALUES($1,$2,$3,$4,$5,$6,$7)`, actor.Issuer, actor.Subject, keyHash, profileID, proposal, decision, at); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	if err := tx.Commit(); err != nil {
		return p.NicknameReviewReceipt{}, p.ErrUnavailable
	}
	return p.NicknameReviewReceipt{ID: proposal, Decision: decision}, nil
}
