-- +goose Up
CREATE INDEX IF NOT EXISTS outbox_delivered_sent_at
 ON profiles.outbox_events (sent_at, seq)
 WHERE status = 'delivered' AND sent_at IS NOT NULL;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION profiles.prune_delivered_outbox(p_before timestamptz, p_limit integer)
 RETURNS integer
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path = pg_catalog
AS $$
DECLARE
 deleted_count integer := 0;
BEGIN
 IF p_before IS NULL OR p_limit IS NULL OR p_limit < 1 OR p_limit > 1000 THEN
  RAISE EXCEPTION 'invalid_prune_arguments';
 END IF;
 WITH due AS (
  SELECT seq
  FROM profiles.outbox_events
  WHERE status = 'delivered' AND sent_at IS NOT NULL AND sent_at < p_before
  ORDER BY sent_at, seq
  LIMIT p_limit
  FOR UPDATE SKIP LOCKED
 )
 DELETE FROM profiles.outbox_events o
 USING due
 WHERE o.seq = due.seq;
 GET DIAGNOSTICS deleted_count = ROW_COUNT;
 RETURN deleted_count;
END;
$$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION profiles.prune_delivered_outbox(timestamptz, integer) FROM PUBLIC;
