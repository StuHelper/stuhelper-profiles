package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	p "github.com/StuHelper/stuhelper-profiles"
	"time"
)

const Schema = `CREATE SCHEMA IF NOT EXISTS profiles;
CREATE TABLE IF NOT EXISTS profiles.profiles(
 issuer text NOT NULL,subject text NOT NULL,
 nickname text NOT NULL CHECK(char_length(nickname)<=20),
 revision bigint NOT NULL CHECK(revision>0),
 public_id text NOT NULL UNIQUE DEFAULT gen_random_uuid()::text,
 bio text NOT NULL DEFAULT '' CHECK(char_length(bio)<=120),
 visibility jsonb NOT NULL DEFAULT '{"school":true,"badge":true,"department":true,"grade":false,"reviews":true,"resources":true}',
 account_state text NOT NULL DEFAULT 'active' CHECK(account_state IN('active','processing','closed')),
 PRIMARY KEY(issuer,subject));
CREATE TABLE IF NOT EXISTS profiles.requests(issuer text NOT NULL,subject text NOT NULL,key text NOT NULL,digest text NOT NULL,result jsonb NOT NULL,PRIMARY KEY(issuer,subject,key));
CREATE TABLE IF NOT EXISTS profiles.events(id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,issuer text NOT NULL,subject text NOT NULL,revision bigint NOT NULL,kind text NOT NULL,created_at timestamptz NOT NULL DEFAULT now());
CREATE INDEX IF NOT EXISTS profiles_events_owner_created_idx ON profiles.events(issuer,subject,created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_events_owner_id_idx ON profiles.events(issuer,subject,id DESC);`

type Repository struct {
	DB *sql.DB

	captureClosureCompletions bool
}

func Migrate(ctx context.Context, db *sql.DB) error {
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(726391840107)`); e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, Schema+groupCardSchema+closureSchema+closureCompletionSchema+avatarSchema+avatarChoiceSchema+profileScreeningSchema+retentionSchema+coolingSchema); e != nil {
		return e
	}
	return tx.Commit()
}
func (r *Repository) Ready(ctx context.Context) error { return r.DB.PingContext(ctx) }
func (r *Repository) CheckRuntime(ctx context.Context) error {
	var unsafe bool
	e := r.DB.QueryRowContext(ctx, `SELECT rolsuper OR rolcreaterole OR rolcreatedb
 OR has_schema_privilege(current_user,'profiles','CREATE') OR EXISTS (
  SELECT 1 FROM (VALUES
   ('profiles.expire_profile_request(text,text,text,timestamptz)'),
   ('profiles.expire_closure_request(text,text,text,timestamptz)'),
   ('profiles.erase_closed_account_requests(text,text)'),
   ('profiles.cleanup_expired(timestamptz,integer)')
  ) AS required(signature)
  WHERE has_function_privilege(to_regprocedure(signature),'EXECUTE') IS NOT TRUE
 )
 FROM pg_roles WHERE rolname=current_user`).Scan(&unsafe)
	if e != nil || unsafe {
		return p.ErrUnavailable
	}
	return r.Ready(ctx)
}

type scanner interface{ Scan(...any) error }

func scanWithState(row scanner, extra ...any) (p.Profile, string, error) {
	var v p.Profile
	var state string
	var raw, consent []byte
	targets := []any{&state, &v.ID, &v.Nickname, &v.Revision, &v.Bio, &raw, &consent, &v.AvatarVersionID}
	e := row.Scan(append(targets, extra...)...)
	if errors.Is(e, sql.ErrNoRows) {
		return v, "", p.ErrNotFound
	}
	if e != nil {
		return v, "", p.ErrUnavailable
	}
	if json.Unmarshal(raw, &v.Visibility) != nil || json.Unmarshal(consent, &v.GroupCardConsent) != nil {
		return v, "", p.ErrUnavailable
	}
	v.NicknameRequired = v.Nickname == ""
	return v, state, nil
}

const columns = "public_id,nickname,revision,bio,visibility,group_card_consent,COALESCE(avatar_version_id,'')"
const ownColumns = columns + ",avatar_submission_state,nickname_submission_state"

func scanOwnState(row scanner, extra ...any) (p.Profile, string, error) {
	var avatarSubmission, nicknameSubmission string
	result, state, err := scanWithState(row, append([]any{&avatarSubmission, &nicknameSubmission}, extra...)...)
	result.AvatarSubmissionState = avatarSubmission
	result.NicknameSubmissionState = nicknameSubmission
	return result, state, err
}

func (r *Repository) Get(ctx context.Context, who p.Principal) (p.Profile, error) {
	v, state, e := scanOwnState(r.avatarDB(ctx).QueryRowContext(ctx, `SELECT account_state,`+ownColumns+` FROM profiles.profiles WHERE issuer=$1 AND subject=$2`, who.Issuer, who.Subject))
	if e != nil {
		return v, e
	}
	if state != "active" {
		return p.Profile{}, p.ErrClosed
	}
	return v, nil
}
func (r *Repository) Public(ctx context.Context, id string) (p.PublicRecord, error) {
	var out p.PublicRecord
	var raw, consent []byte
	v := &out.Profile
	e := r.DB.QueryRowContext(ctx, `SELECT issuer,subject,`+columns+` FROM profiles.profiles WHERE public_id=$1 AND nickname<>'' AND account_state='active'`, id).Scan(&out.Owner.Issuer, &out.Owner.Subject, &v.ID, &v.Nickname, &v.Revision, &v.Bio, &raw, &consent, &v.AvatarVersionID)
	if errors.Is(e, sql.ErrNoRows) {
		return out, p.ErrNotFound
	}
	if e != nil || json.Unmarshal(raw, &v.Visibility) != nil || json.Unmarshal(consent, &v.GroupCardConsent) != nil {
		return out, p.ErrUnavailable
	}
	return out, nil
}
func (r *Repository) Ensure(ctx context.Context, who p.Principal, name string) (p.Profile, error) {
	return r.EnsureWithNickname(ctx, who, name, p.NicknameChoice{})
}

func (r *Repository) EnsureWithNickname(ctx context.Context, who p.Principal, name string, choice p.NicknameChoice) (p.Profile, error) {
	tx, e := r.DB.BeginTx(ctx, nil)
	if e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	defer tx.Rollback()
	result, e := tx.ExecContext(ctx, `INSERT INTO profiles.profiles(
		issuer,subject,nickname,revision,nickname_submission_state,nickname_pending_id,nickname_pending_value,nickname_submitted_at)
		VALUES($1,$2,$3,1,$4,NULLIF($5,''),NULLIF($6,''),$7) ON CONFLICT(issuer,subject) DO NOTHING`,
		who.Issuer, who.Subject, name, choice.State, choice.ID, choice.Value, nicknameSubmissionTime(choice))
	if e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	n, e := result.RowsAffected()
	if e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	if n > 0 {
		if _, e = tx.ExecContext(ctx, `INSERT INTO profiles.events(issuer,subject,revision,kind) VALUES($1,$2,1,'created')`, who.Issuer, who.Subject); e != nil {
			return p.Profile{}, p.ErrUnavailable
		}
	}
	out, state, e := scanOwnState(tx.QueryRowContext(ctx, `SELECT account_state,`+ownColumns+` FROM profiles.profiles WHERE issuer=$1 AND subject=$2 FOR UPDATE`, who.Issuer, who.Subject))
	if e != nil {
		return out, e
	}
	if state != "active" {
		return p.Profile{}, p.ErrClosed
	}
	if e = tx.Commit(); e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	return out, nil
}
func (r *Repository) Update(ctx context.Context, who p.Principal, key string, in p.Update) (p.Profile, error) {
	return r.UpdateAt(ctx, who, key, in, time.Now().UTC())
}
func (r *Repository) UpdateAt(ctx context.Context, who p.Principal, key string, in p.Update, now time.Time) (p.Profile, error) {
	now = now.UTC()
	tx, e := r.avatarDB(ctx).BeginTx(ctx, nil)
	if e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	defer tx.Rollback()
	var pending string
	current, state, e := scanOwnState(tx.QueryRowContext(ctx, `SELECT account_state,`+ownColumns+`,COALESCE(avatar_pending_version_id,'') FROM profiles.profiles WHERE issuer=$1 AND subject=$2 FOR UPDATE`, who.Issuer, who.Subject), &pending)
	if e != nil {
		return current, e
	}
	if state != "active" {
		return current, p.ErrClosed
	}
	if _, e = tx.ExecContext(ctx, `SELECT profiles.expire_profile_request($1,$2,$3,$4)`, who.Issuer, who.Subject, key, now); e != nil {
		return current, p.ErrUnavailable
	}
	digest := in.RequestDigest()
	var previous string
	var saved []byte
	e = tx.QueryRowContext(ctx, `SELECT digest,result FROM profiles.requests WHERE issuer=$1 AND subject=$2 AND key=$3`, who.Issuer, who.Subject, key).Scan(&previous, &saved)
	if e == nil {
		if previous != digest {
			return current, p.ErrConflict
		}
		var out p.Profile
		if json.Unmarshal(saved, &out) != nil {
			return out, p.ErrUnavailable
		}
		return out, nil
	}
	if !errors.Is(e, sql.ErrNoRows) {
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
	saved, _ = json.Marshal(out)
	if _, e = tx.ExecContext(ctx, `UPDATE profiles.profiles SET nickname=$3,revision=$4,bio=$5,visibility=$6,group_card_consent=$7,
		avatar_version_id=NULLIF($8,''),avatar_pending_version_id=NULLIF($9,''),avatar_submission_state=$10,nickname_submission_state=$11,
		nickname_pending_id=CASE WHEN $12 THEN NULLIF($13,'') ELSE nickname_pending_id END,
		nickname_pending_value=CASE WHEN $12 THEN NULLIF($14,'') ELSE nickname_pending_value END,
		nickname_submitted_at=CASE WHEN $12 THEN $15 ELSE nickname_submitted_at END WHERE issuer=$1 AND subject=$2`,
		who.Issuer, who.Subject, out.Nickname, out.Revision, out.Bio, visibility, consent, out.AvatarVersionID, pending, out.AvatarSubmissionState,
		out.NicknameSubmissionState, changesNicknameChoice, nicknameChoice.ID, nicknameChoice.Value, nicknameSubmissionTime(nicknameChoice)); e != nil {
		return out, p.ErrUnavailable
	}
	if out.AvatarVersionID != "" {
		if _, e = tx.ExecContext(ctx, `DELETE FROM profiles.avatar_releases WHERE issuer=$1 AND subject=$2 AND version_id=$3`, who.Issuer, who.Subject, out.AvatarVersionID); e != nil {
			return out, p.ErrUnavailable
		}
	}
	if current.AvatarVersionID != "" && current.AvatarVersionID != out.AvatarVersionID {
		if _, e = tx.ExecContext(ctx, `INSERT INTO profiles.avatar_releases(issuer,subject,profile_id,version_id) VALUES($1,$2,$3,$4) ON CONFLICT(issuer,subject,version_id) DO NOTHING`, who.Issuer, who.Subject, out.ID, current.AvatarVersionID); e != nil {
			return out, p.ErrUnavailable
		}
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO profiles.requests(issuer,subject,key,digest,result,created_at) VALUES($1,$2,$3,$4,$5,$6)`, who.Issuer, who.Subject, key, digest, saved, now); e != nil {
		return out, p.ErrUnavailable
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO profiles.events(issuer,subject,revision,kind) VALUES($1,$2,$3,'updated')`, who.Issuer, who.Subject, out.Revision); e != nil {
		return out, p.ErrUnavailable
	}
	if e = tx.Commit(); e != nil {
		return p.Profile{}, p.ErrUnavailable
	}
	return out, nil
}

const groupCardSchema = `ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS group_card_consent jsonb NOT NULL DEFAULT '{"school":false,"grade":false,"department":false,"name":false,"student_id":false,"gender":false,"nickname":false}';`
