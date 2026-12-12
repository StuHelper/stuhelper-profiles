-- +goose Up
CREATE SCHEMA IF NOT EXISTS profiles;
REVOKE ALL ON SCHEMA profiles FROM PUBLIC;

CREATE TABLE IF NOT EXISTS profiles.profiles (
 issuer text NOT NULL,
 subject text NOT NULL,
 nickname text NOT NULL CHECK (char_length(nickname) <= 20),
 revision bigint NOT NULL CHECK (revision > 0),
 public_id text NOT NULL UNIQUE DEFAULT gen_random_uuid()::text,
 bio text NOT NULL DEFAULT '' CHECK (char_length(bio) <= 120),
 visibility jsonb NOT NULL DEFAULT '{"school":true,"badge":true,"department":true,"grade":false,"reviews":true,"resources":true}',
 account_state text NOT NULL DEFAULT 'active' CHECK (account_state IN ('active', 'processing', 'closed')),
 group_card_consent jsonb NOT NULL DEFAULT '{"school":false,"grade":false,"department":false,"name":false,"student_id":false,"gender":false,"nickname":false}',
 avatar_version_id text CHECK (avatar_version_id IS NULL OR (char_length(avatar_version_id) >= 1 AND char_length(avatar_version_id) <= 128)),
 avatar_pending_version_id text CHECK (avatar_pending_version_id IS NULL OR char_length(avatar_pending_version_id) BETWEEN 1 AND 128),
 avatar_submission_state text NOT NULL DEFAULT '' CHECK (
  avatar_submission_state IN ('', 'pending', 'rejected', 'failed') AND
  (avatar_submission_state = 'pending') = (avatar_pending_version_id IS NOT NULL)
 ),
 nickname_pending_id text,
 nickname_pending_value text CHECK (nickname_pending_value IS NULL OR char_length(nickname_pending_value) BETWEEN 1 AND 20),
 nickname_submitted_at timestamptz,
 nickname_submission_state text NOT NULL DEFAULT '' CHECK (
  nickname_submission_state IN ('', 'pending', 'rejected') AND
  (nickname_submission_state = 'pending') = (nickname_pending_id IS NOT NULL AND nickname_pending_value IS NOT NULL AND nickname_submitted_at IS NOT NULL)
 ),
 closed_account_at timestamptz,
 PRIMARY KEY (issuer, subject)
);

ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS group_card_consent jsonb NOT NULL DEFAULT '{"school":false,"grade":false,"department":false,"name":false,"student_id":false,"gender":false,"nickname":false}';
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS avatar_version_id text CHECK (avatar_version_id IS NULL OR (char_length(avatar_version_id) >= 1 AND char_length(avatar_version_id) <= 128));
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS avatar_pending_version_id text CHECK (avatar_pending_version_id IS NULL OR char_length(avatar_pending_version_id) BETWEEN 1 AND 128);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS avatar_submission_state text NOT NULL DEFAULT '' CHECK (
 avatar_submission_state IN ('', 'pending', 'rejected', 'failed') AND
 (avatar_submission_state = 'pending') = (avatar_pending_version_id IS NOT NULL)
);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_pending_id text;
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_pending_value text CHECK (nickname_pending_value IS NULL OR char_length(nickname_pending_value) BETWEEN 1 AND 20);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_submitted_at timestamptz;
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS nickname_submission_state text NOT NULL DEFAULT '' CHECK (
 nickname_submission_state IN ('', 'pending', 'rejected') AND
 (nickname_submission_state = 'pending') = (nickname_pending_id IS NOT NULL AND nickname_pending_value IS NOT NULL AND nickname_submitted_at IS NOT NULL)
);
ALTER TABLE profiles.profiles ADD COLUMN IF NOT EXISTS closed_account_at timestamptz;

CREATE INDEX IF NOT EXISTS profile_avatar_pending_choice_idx ON profiles.profiles (issuer, subject) WHERE account_state = 'active' AND avatar_submission_state = 'pending';
CREATE UNIQUE INDEX IF NOT EXISTS profile_nickname_pending_choice_idx ON profiles.profiles (nickname_pending_id) WHERE nickname_submission_state = 'pending';
CREATE INDEX IF NOT EXISTS profiles_closed_expiry ON profiles.profiles (closed_account_at, issuer, subject) WHERE closed_account_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS profiles.requests (
 issuer text NOT NULL,
 subject text NOT NULL,
 key text NOT NULL,
 digest text NOT NULL,
 result jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (issuer, subject, key)
);
ALTER TABLE profiles.requests ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS profiles_requests_created_idx ON profiles.requests (created_at);

CREATE TABLE IF NOT EXISTS profiles.events (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 issuer text NOT NULL,
 subject text NOT NULL,
 revision bigint NOT NULL,
 kind text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS profiles_events_owner_created_idx ON profiles.events (issuer, subject, created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_events_owner_id_idx ON profiles.events (issuer, subject, id DESC);

CREATE TABLE IF NOT EXISTS profiles.avatar_releases (
 issuer text NOT NULL,
 subject text NOT NULL,
 profile_id text NOT NULL,
 version_id text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (issuer, subject, version_id)
);

CREATE TABLE IF NOT EXISTS profiles.closures (
 id text PRIMARY KEY,
 issuer text NOT NULL,
 subject text NOT NULL,
 state text NOT NULL CHECK (state IN ('cooling', 'cancelled', 'awaiting_assets', 'processing', 'closed')),
 result jsonb NOT NULL,
 created_at timestamptz NOT NULL,
 processing_until timestamptz,
 processing_lease_id text,
 updated_at timestamptz NOT NULL DEFAULT now(),
 retention_terminal_at timestamptz
);
ALTER TABLE profiles.closures ADD COLUMN IF NOT EXISTS processing_until timestamptz;
ALTER TABLE profiles.closures ADD COLUMN IF NOT EXISTS processing_lease_id text;
ALTER TABLE profiles.closures ADD COLUMN IF NOT EXISTS updated_at timestamptz;
ALTER TABLE profiles.closures ADD COLUMN IF NOT EXISTS retention_terminal_at timestamptz;

CREATE UNIQUE INDEX IF NOT EXISTS profiles_active_closure ON profiles.closures (issuer, subject) WHERE state <> 'cancelled';
CREATE INDEX IF NOT EXISTS profiles_closures_owner_created_idx ON profiles.closures (issuer, subject, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS profiles_closures_created_id_idx ON profiles.closures (created_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS profiles_closures_state_created_id_idx ON profiles.closures (state, created_at ASC, id ASC);
CREATE INDEX IF NOT EXISTS profiles_closures_due_idx ON profiles.closures (created_at ASC, id ASC) WHERE state IN ('cooling', 'awaiting_assets', 'processing');
CREATE INDEX IF NOT EXISTS profiles_closures_background_runnable_idx ON profiles.closures (created_at, id)
 WHERE state IN ('cooling', 'awaiting_assets', 'processing') AND COALESCE(result->>'blocker', '') IN ('', 'background_processing');
DROP INDEX IF EXISTS profiles.profiles_closures_retention_idx;
CREATE INDEX IF NOT EXISTS profiles_closures_terminal_retention_idx
 ON profiles.closures (retention_terminal_at, id) WHERE state IN ('closed', 'cancelled');

CREATE TABLE IF NOT EXISTS profiles.closure_requests (
 actor_issuer text NOT NULL,
 actor_subject text NOT NULL,
 key text NOT NULL,
 action text NOT NULL,
 target text NOT NULL,
 result jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (actor_issuer, actor_subject, key)
);
ALTER TABLE profiles.closure_requests ADD COLUMN IF NOT EXISTS created_at timestamptz NOT NULL DEFAULT now();
CREATE INDEX IF NOT EXISTS profiles_closure_requests_created_idx ON profiles.closure_requests (created_at);

CREATE TABLE IF NOT EXISTS profiles.closure_events (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 closure_id text NOT NULL,
 action text NOT NULL,
 actor_issuer text NOT NULL,
 actor_subject text NOT NULL,
 created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS profiles_closure_events_closure_idx ON profiles.closure_events (closure_id, id);
CREATE INDEX IF NOT EXISTS profiles_closure_events_created_id_idx ON profiles.closure_events (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS profiles_closure_events_closure_id_idx ON profiles.closure_events (closure_id, created_at DESC, id DESC);

CREATE TABLE IF NOT EXISTS profiles.closure_completions (
 closure_id text COLLATE "C" PRIMARY KEY CHECK (closure_id ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$'),
 issuer text NOT NULL,
 subject text NOT NULL,
 completed_at timestamptz NOT NULL CHECK (isfinite(completed_at))
);

CREATE TABLE IF NOT EXISTS profiles.screening_settings (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
 nickname_enabled boolean NOT NULL DEFAULT false,
 nickname_rule text NOT NULL DEFAULT 'pass' CHECK (nickname_rule IN ('pass', 'reject', 'refer')),
 avatar_enabled boolean NOT NULL DEFAULT false,
 avatar_rule text NOT NULL DEFAULT 'pass' CHECK (avatar_rule IN ('pass', 'reject', 'refer'))
);
INSERT INTO profiles.screening_settings (singleton) VALUES (true) ON CONFLICT DO NOTHING;

CREATE TABLE IF NOT EXISTS profiles.screening_changes (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 actor_issuer text NOT NULL,
 actor_subject text NOT NULL,
 key_hash text NOT NULL,
 request jsonb NOT NULL,
 response jsonb NOT NULL,
 created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS profiles_screening_changes_replay_idx ON profiles.screening_changes (actor_issuer, actor_subject, key_hash, created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_screening_changes_retention_idx ON profiles.screening_changes (created_at, id);

CREATE TABLE IF NOT EXISTS profiles.nickname_review_decisions (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 actor_issuer text NOT NULL,
 actor_subject text NOT NULL,
 key_hash text NOT NULL,
 profile_id text NOT NULL,
 proposal_id text NOT NULL UNIQUE,
 decision text NOT NULL CHECK (decision IN ('approve', 'reject')),
 created_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS profiles_nickname_review_replay_idx ON profiles.nickname_review_decisions (actor_issuer, actor_subject, key_hash, created_at DESC);
CREATE INDEX IF NOT EXISTS profiles_nickname_review_retention_idx ON profiles.nickname_review_decisions (created_at, id);

CREATE TABLE IF NOT EXISTS profiles.cooling_intents (
 closure_id text PRIMARY KEY,
 issuer text NOT NULL,
 subject text NOT NULL,
 request_key text NOT NULL,
 cancelled boolean NOT NULL DEFAULT false,
 retry_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 cooling_seconds integer
);
ALTER TABLE profiles.cooling_intents ADD COLUMN IF NOT EXISTS cooling_seconds integer;
CREATE UNIQUE INDEX IF NOT EXISTS cooling_preparation_owner ON profiles.cooling_intents (issuer, subject) WHERE NOT cancelled;
CREATE INDEX IF NOT EXISTS cooling_intent_due ON profiles.cooling_intents (retry_at, closure_id);

-- Backfill historical timestamps and closure completion records for pre-Goose upgrades.
UPDATE profiles.closures c SET updated_at = CASE WHEN c.state = 'cancelled' THEN
 COALESCE((SELECT max(e.created_at) FROM profiles.closure_events e WHERE e.closure_id = c.id AND e.action = 'cancel'), current_timestamp)
 ELSE COALESCE((c.result->>'completed_at')::timestamptz, c.created_at) END WHERE c.updated_at IS NULL;
ALTER TABLE profiles.closures ALTER COLUMN updated_at SET NOT NULL;
ALTER TABLE profiles.closures ALTER COLUMN updated_at SET DEFAULT now();

UPDATE profiles.closures SET retention_terminal_at = CASE WHEN isfinite(updated_at)
 THEN LEAST(updated_at, statement_timestamp()) ELSE statement_timestamp() END
 WHERE state IN ('closed', 'cancelled') AND retention_terminal_at IS NULL;

WITH recovered AS (
 UPDATE profiles.profiles p SET closed_account_at = (c.result->>'completed_at')::timestamptz FROM profiles.closures c
 WHERE p.account_state = 'closed' AND p.closed_account_at IS NULL AND p.issuer = c.issuer AND p.subject = c.subject
 AND c.state = 'closed' AND c.result->>'completed_at' IS NOT NULL
 RETURNING c.id, p.issuer, p.subject, p.closed_account_at
)
INSERT INTO profiles.closure_completions (closure_id, issuer, subject, completed_at)
 SELECT id, issuer, subject, closed_account_at FROM recovered ON CONFLICT DO NOTHING;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.ack_closure_completion(p_closure_id text)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 DELETE FROM profiles.closure_completions WHERE closure_id = p_closure_id;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION profiles.ack_closure_completion(text) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.guard_closure_row() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
 IF TG_OP = 'UPDATE' THEN
  IF (NEW.id, NEW.issuer, NEW.subject, NEW.created_at) IS DISTINCT FROM (OLD.id, OLD.issuer, OLD.subject, OLD.created_at) THEN
   RAISE EXCEPTION 'immutable_closure_identity' USING ERRCODE = '42501';
  END IF;
  IF NEW.retention_terminal_at IS DISTINCT FROM OLD.retention_terminal_at OR
     (OLD.retention_terminal_at IS NOT NULL AND NEW.state IS DISTINCT FROM OLD.state) THEN
   RAISE EXCEPTION 'immutable_closure_retention' USING ERRCODE = '42501';
  END IF;
 ELSIF NEW.retention_terminal_at IS NOT NULL THEN
  RAISE EXCEPTION 'database_owned_closure_retention' USING ERRCODE = '42501';
 END IF;
 IF NEW.state IN ('closed', 'cancelled') AND NEW.retention_terminal_at IS NULL THEN
  NEW.retention_terminal_at := statement_timestamp();
 END IF;
 RETURN NEW;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION profiles.guard_closure_row() FROM PUBLIC;
CREATE OR REPLACE TRIGGER profiles_closures_guard_row BEFORE INSERT OR UPDATE ON profiles.closures
 FOR EACH ROW EXECUTE FUNCTION profiles.guard_closure_row();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.expire_profile_request(owner_issuer text, owner_subject text, request_key text, requested_at timestamptz)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 DELETE FROM profiles.requests
 WHERE issuer = owner_issuer AND subject = owner_subject AND key = request_key
 AND created_at < LEAST(requested_at, statement_timestamp()) - interval '24 hours';
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION profiles.expire_profile_request(text, text, text, timestamptz) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.expire_closure_request(owner_issuer text, owner_subject text, request_key text, requested_at timestamptz)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 DELETE FROM profiles.closure_requests
 WHERE actor_issuer = owner_issuer AND actor_subject = owner_subject AND key = request_key
 AND created_at < LEAST(requested_at, statement_timestamp()) - interval '24 hours';
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION profiles.expire_closure_request(text, text, text, timestamptz) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.erase_closed_account_requests(owner_issuer text, owner_subject text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
 IF NOT EXISTS (
  SELECT 1 FROM profiles.profiles p JOIN profiles.closures c USING (issuer, subject)
  WHERE p.issuer = owner_issuer AND p.subject = owner_subject AND p.account_state = 'closed' AND c.state = 'closed'
 ) THEN
  RAISE EXCEPTION 'closure_required' USING ERRCODE = '22023';
 END IF;
 DELETE FROM profiles.requests WHERE issuer = owner_issuer AND subject = owner_subject;
 DELETE FROM profiles.closure_requests WHERE actor_issuer = owner_issuer AND actor_subject = owner_subject;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION profiles.erase_closed_account_requests(text, text) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.cleanup_expired(requested_at timestamptz, batch_limit integer)
RETURNS TABLE(requests_deleted integer, closure_requests_deleted integer, closures_deleted integer, closure_events_deleted integer)
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog SET TimeZone = 'UTC' AS $$
DECLARE
 effective_time timestamptz;
 expired_ids text[];
BEGIN
 IF requested_at IS NULL OR NOT isfinite(requested_at) OR batch_limit IS NULL OR batch_limit NOT BETWEEN 1 AND 1000 THEN
  RAISE EXCEPTION 'invalid_retention_input' USING ERRCODE = '22023';
 END IF;
 effective_time := LEAST(requested_at, statement_timestamp());

 DELETE FROM profiles.requests WHERE ctid IN (
  SELECT ctid FROM profiles.requests WHERE created_at < effective_time - interval '24 hours'
  ORDER BY created_at, issuer, subject, key LIMIT batch_limit FOR UPDATE SKIP LOCKED
 );
 GET DIAGNOSTICS requests_deleted = ROW_COUNT;

 DELETE FROM profiles.closure_requests WHERE ctid IN (
  SELECT ctid FROM profiles.closure_requests WHERE created_at < effective_time - interval '24 hours'
  ORDER BY created_at, actor_issuer, actor_subject, key LIMIT batch_limit FOR UPDATE SKIP LOCKED
 );
 GET DIAGNOSTICS closure_requests_deleted = ROW_COUNT;

 DELETE FROM profiles.screening_changes WHERE id IN (
  SELECT id FROM profiles.screening_changes WHERE created_at < effective_time - interval '12 months'
  ORDER BY created_at, id LIMIT batch_limit FOR UPDATE SKIP LOCKED
 );
 DELETE FROM profiles.nickname_review_decisions WHERE id IN (
  SELECT id FROM profiles.nickname_review_decisions WHERE created_at < effective_time - interval '12 months'
  ORDER BY created_at, id LIMIT batch_limit FOR UPDATE SKIP LOCKED
 );

 SELECT ARRAY(
  SELECT id FROM profiles.closures WHERE state IN ('closed', 'cancelled') AND retention_terminal_at < effective_time - interval '12 months'
  ORDER BY retention_terminal_at, id LIMIT batch_limit FOR UPDATE SKIP LOCKED
 ) INTO expired_ids;

 DELETE FROM profiles.closure_events WHERE id IN (
  SELECT id FROM profiles.closure_events WHERE closure_id = ANY(expired_ids)
  ORDER BY closure_id, id LIMIT batch_limit
 );
 GET DIAGNOSTICS closure_events_deleted = ROW_COUNT;
 DELETE FROM profiles.closures c WHERE c.id = ANY(expired_ids)
  AND NOT EXISTS (SELECT 1 FROM profiles.closure_events e WHERE e.closure_id = c.id);
 GET DIAGNOSTICS closures_deleted = ROW_COUNT;

 WITH due AS (
   SELECT issuer, subject FROM profiles.profiles p WHERE account_state = 'closed'
   AND ((closed_account_at AT TIME ZONE 'Asia/Shanghai') + interval '12 months') AT TIME ZONE 'Asia/Shanghai' <= effective_time
   AND NOT EXISTS (SELECT 1 FROM profiles.closure_completions c WHERE c.issuer = p.issuer AND c.subject = p.subject)
   AND NOT EXISTS (SELECT 1 FROM profiles.avatar_releases v WHERE v.issuer = p.issuer AND v.subject = p.subject)
   ORDER BY closed_account_at, issuer, subject LIMIT batch_limit FOR UPDATE SKIP LOCKED
 ), old_events AS (
   SELECT e.id FROM profiles.events e JOIN due USING (issuer, subject) ORDER BY e.id LIMIT batch_limit
 ), removed AS (DELETE FROM profiles.events e USING old_events WHERE e.id = old_events.id)
 DELETE FROM profiles.profiles p USING due WHERE p.issuer = due.issuer AND p.subject = due.subject
   AND NOT EXISTS (SELECT 1 FROM profiles.events e WHERE e.issuer = p.issuer AND e.subject = p.subject);
 RETURN NEXT;
END;
$$;
-- +goose StatementEnd
REVOKE EXECUTE ON FUNCTION profiles.cleanup_expired(timestamptz, integer) FROM PUBLIC;

REVOKE ALL ON ALL TABLES IN SCHEMA profiles FROM PUBLIC;
