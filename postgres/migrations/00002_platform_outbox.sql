-- +goose Up
CREATE TABLE IF NOT EXISTS profiles.outbox_events (
 seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE NOT NULL,
 id uuid PRIMARY KEY DEFAULT pg_catalog.uuidv7(),
 topic text NOT NULL,
 aggregate_id text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivering', 'delivered', 'dead_letter')),
 attempts integer NOT NULL DEFAULT 0,
 first_failed_at timestamptz,
 next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_owner text,
 lease_until timestamptz,
 sent_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX IF NOT EXISTS outbox_ready ON profiles.outbox_events (next_attempt_at, seq)
 WHERE status IN ('pending', 'delivering');
CREATE INDEX IF NOT EXISTS outbox_aggregate_order ON profiles.outbox_events (aggregate_id, seq)
 WHERE status IN ('pending', 'delivering', 'dead_letter');

CREATE TABLE IF NOT EXISTS profiles.inbox_receipts (
 event_id uuid PRIMARY KEY,
 aggregate_key text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS profiles.inbox_revisions (
 aggregate_key text PRIMARY KEY,
 revision bigint NOT NULL CHECK (revision > 0)
);

REVOKE ALL ON TABLE profiles.outbox_events, profiles.inbox_receipts, profiles.inbox_revisions FROM PUBLIC;
