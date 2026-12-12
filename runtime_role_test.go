package profiles_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func openTestPool(t *testing.T, dsn string, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if maxConns > 0 {
		cfg.MaxConns = maxConns
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

// Match the deployed runtime privileges on the tables used by closure,
// retention, outbox, and migrations. Migration owns the security-definer
// functions and restricts PUBLIC.
func runtimeRoleSQL(role string) string {
	return `CREATE ROLE ` + role + ` LOGIN;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT USAGE ON SCHEMA profiles TO ` + role + `;
GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA profiles TO ` + role + `;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA profiles TO ` + role + `;
REVOKE UPDATE,DELETE ON profiles.requests,profiles.events,profiles.closure_requests,profiles.closure_events,profiles.screening_changes,profiles.nickname_review_decisions FROM ` + role + `;
REVOKE UPDATE,DELETE,TRUNCATE ON profiles.closure_completions FROM ` + role + `;
REVOKE DELETE ON profiles.closures FROM ` + role + `;
REVOKE INSERT,UPDATE,DELETE,TRUNCATE ON profiles.goose_db_version,profiles.schema_migration_checksums FROM PUBLIC,` + role + `;
REVOKE DELETE,TRUNCATE ON profiles.outbox_events,profiles.inbox_revisions FROM PUBLIC,` + role + `;
REVOKE UPDATE,DELETE,TRUNCATE ON profiles.inbox_receipts FROM PUBLIC,` + role + `;
GRANT EXECUTE ON FUNCTION profiles.expire_profile_request(text,text,text,timestamptz),
profiles.expire_closure_request(text,text,text,timestamptz),profiles.erase_closed_account_requests(text,text),
profiles.cleanup_expired(timestamptz,integer),profiles.ack_closure_completion(text),
profiles.prune_delivered_outbox(timestamptz,integer) TO ` + role + `;`
}
