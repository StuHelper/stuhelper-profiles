package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/outbox"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedProfilesDB(t *testing.T, prefix string) (context.Context, *pgxpool.Pool, *pgxpool.Pool, string, string) {
	t.Helper()
	dsn := os.Getenv("STUHELPER_PROFILES_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated database required")
	}
	ctx := context.Background()
	adminPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	if _, err := adminPool.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		adminPool.Close()
		t.Fatal(err)
	}
	role := name + "_runtime"
	ownerPool, err := pgxpool.New(ctx, dsn+" dbname="+name)
	if err != nil {
		_, _ = adminPool.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`)
		adminPool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ownerPool.Close()
		_, _ = adminPool.Exec(ctx, `DROP DATABASE `+name+` WITH (FORCE)`)
		_, _ = adminPool.Exec(ctx, `DROP ROLE IF EXISTS `+role)
		adminPool.Close()
	})
	return ctx, adminPool, ownerPool, name, role
}

func grantProfilesRuntimeRole(t *testing.T, ctx context.Context, ownerPool *pgxpool.Pool, role string) {
	t.Helper()
	sql := `CREATE ROLE ` + role + ` LOGIN;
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
	if _, err := ownerPool.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateGooseUpgradeFromLegacyV0140Schema(t *testing.T) {
	ctx, _, ownerPool, dbName, role := openIsolatedProfilesDB(t, "profiles_migrate")
	legacyDDL, err := os.ReadFile(filepath.Join("testdata", "legacy_v0140_schema.ddl"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ownerPool.Exec(ctx, string(legacyDDL)); err != nil {
		t.Fatalf("apply legacy v0.1.40 DDL: %v", err)
	}
	// Seed pre-Goose user profile so upgrade preserves existing rows.
	if _, err := ownerPool.Exec(ctx,
		`INSERT INTO profiles.profiles(issuer,subject,nickname,revision,bio) VALUES($1,$2,$3,2,$4)`,
		"https://issuer.invalid", "legacy-user", "LegacyNick", "legacy bio",
	); err != nil {
		t.Fatal(err)
	}

	// Run Goose migration twice to verify legacy upgrade + idempotency.
	for i := range 2 {
		if err := postgres.Migrate(ctx, ownerPool); err != nil {
			t.Fatalf("Migrate pass %d: %v", i+1, err)
		}
	}

	var appliedVersions, checksumCount int
	if err := ownerPool.QueryRow(ctx, `SELECT count(*) FROM profiles.goose_db_version WHERE version_id > 0 AND is_applied`).Scan(&appliedVersions); err != nil {
		t.Fatal(err)
	}
	if err := ownerPool.QueryRow(ctx, `SELECT count(*) FROM profiles.schema_migration_checksums`).Scan(&checksumCount); err != nil {
		t.Fatal(err)
	}
	if appliedVersions != 3 || checksumCount != 3 {
		t.Fatalf("expected 3 applied versions and 3 checksums, got versions=%d checksums=%d", appliedVersions, checksumCount)
	}

	grantProfilesRuntimeRole(t, ctx, ownerPool, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_PROFILES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := postgres.New(runtimePool)
	if err := repo.CheckRuntime(ctx); err != nil {
		t.Fatalf("CheckRuntime under runtime role: %v", err)
	}
	// Verify CheckRuntime rejects writable goose_db_version or schema_migration_checksums.
	for _, table := range []string{"profiles.goose_db_version", "profiles.schema_migration_checksums"} {
		if _, err := ownerPool.Exec(ctx, "GRANT INSERT ON "+table+" TO "+role); err != nil {
			t.Fatal(err)
		}
		if err := repo.CheckRuntime(ctx); err == nil {
			t.Fatalf("CheckRuntime accepted INSERT privilege on %s", table)
		}
		if _, err := ownerPool.Exec(ctx, "REVOKE INSERT ON "+table+" FROM "+role); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.CheckRuntime(ctx); err != nil {
		t.Fatalf("CheckRuntime after revoking migration table write grant: %v", err)
	}

	// Existing pre-Goose row survived intact.
	got, err := repo.Get(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: "legacy-user"})
	if err != nil || got.Nickname != "LegacyNick" || got.Revision != 2 || got.Bio != "legacy bio" {
		t.Fatalf("legacy profile after upgrade: %+v err=%v", got, err)
	}

	// Same-tx outbox enqueue + two-phase lease relay under runtime role.
	created, err := repo.Ensure(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: "new-user"}, "NewNick")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	var delivered []outbox.Event
	n, err := repo.Outbox().RelayBatch(ctx, runtimePool, 10, func(_ context.Context, ev outbox.Event) error {
		delivered = append(delivered, ev)
		return nil
	})
	if err != nil || n != 1 || len(delivered) != 1 {
		t.Fatalf("RelayBatch: n=%d delivered=%d err=%v", n, len(delivered), err)
	}
	if delivered[0].Topic != "profiles.profile.created" || delivered[0].AggregateID != created.ID || delivered[0].Revision != 1 {
		t.Fatalf("unexpected outbox event: %+v", delivered[0])
	}

	// Verify CleanupExpired prunes delivered outbox rows older than 90 days under runtime role.
	if _, err := ownerPool.Exec(ctx, `UPDATE profiles.outbox_events SET sent_at = now() - interval '91 days' WHERE id = $1`, delivered[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CleanupExpired(ctx, time.Now().UTC(), 100); err != nil {
		t.Fatalf("CleanupExpired under runtime role: %v", err)
	}
	var remaining int
	if err := ownerPool.QueryRow(ctx, `SELECT count(*) FROM profiles.outbox_events WHERE id = $1`, delivered[0].ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("expected delivered outbox event pruned by CleanupExpired, got remaining=%d err=%v", remaining, err)
	}
}

func TestSQLSafetySquirrelInjectionResistance(t *testing.T) {
	ctx, _, ownerPool, dbName, role := openIsolatedProfilesDB(t, "profiles_sql_safety")
	if err := postgres.Migrate(ctx, ownerPool); err != nil {
		t.Fatal(err)
	}
	grantProfilesRuntimeRole(t, ctx, ownerPool, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_PROFILES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := postgres.New(runtimePool)
	if _, err := repo.Ensure(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: "victim"}, "SafeUser"); err != nil {
		t.Fatal(err)
	}

	payloads := []string{
		"' OR '1'='1",
		"'; DROP TABLE profiles.profiles; --",
		"cooling' UNION SELECT NULL,NULL,NULL,NULL,NULL --",
	}
	now := time.Now().UTC()
	for _, inj := range payloads {
		page, err := repo.QueryClosures(ctx, p.ClosureFilter{
			State:   inj,
			Blocker: inj,
			Limit:   10,
		}, now)
		if err != nil {
			t.Fatalf("QueryClosures(%q) error: %v", inj, err)
		}
		if len(page.Items) != 0 {
			t.Fatalf("QueryClosures(%q) leaked %d rows", inj, len(page.Items))
		}
		evPage, err := repo.QueryClosureEvents(ctx, inj, false, time.Time{}, 0, 10)
		if err != nil {
			t.Fatalf("QueryClosureEvents(%q) error: %v", inj, err)
		}
		if len(evPage.Items) != 0 {
			t.Fatalf("QueryClosureEvents(%q) leaked %d rows", inj, len(evPage.Items))
		}
	}
	got, err := repo.Get(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: "victim"})
	if err != nil || got.Nickname != "SafeUser" {
		t.Fatalf("profiles table affected after injection attempts: %+v err=%v", got, err)
	}
}

func TestProfilesOutboxSkipLockedLeaseExpiryAndDeadLetter(t *testing.T) {
	ctx, _, ownerPool, dbName, role := openIsolatedProfilesDB(t, "profiles_outbox_lease")
	if err := postgres.Migrate(ctx, ownerPool); err != nil {
		t.Fatal(err)
	}
	grantProfilesRuntimeRole(t, ctx, ownerPool, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_PROFILES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	repo := postgres.New(runtimePool)
	for i := range 4 {
		if _, err := repo.Ensure(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: fmt.Sprintf("u-%d", i)}, fmt.Sprintf("Nick%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Concurrent SKIP LOCKED relays deliver distinct events and persist inbox receipts without error.
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for w := range 2 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			q, err := outbox.New("profiles")
			if err != nil {
				errs <- err
				return
			}
			q.WorkerID = fmt.Sprintf("worker-%d", worker)
			_, err = q.RelayBatch(ctx, runtimePool, 10, func(cbCtx context.Context, ev outbox.Event) error {
				if err := pgx.BeginFunc(cbCtx, runtimePool, func(tx pgx.Tx) error {
					dup, err := q.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
					if err != nil || dup {
						return fmt.Errorf("RecordInbox first failed: dup=%v err=%v", dup, err)
					}
					dup2, err := q.RecordInbox(cbCtx, tx, ev.ID, ev.AggregateID, ev.Revision)
					if err != nil || !dup2 {
						return fmt.Errorf("RecordInbox duplicate failed: dup=%v err=%v", dup2, err)
					}
					return nil
				}); err != nil {
					return err
				}
				mu.Lock()
				seen[ev.ID]++
				mu.Unlock()
				return nil
			})
			errs <- err
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(seen) != 4 {
		t.Fatalf("expected 4 unique delivered events, got %d", len(seen))
	}
	for id, count := range seen {
		if count != 1 {
			t.Fatalf("event %s delivered %d times", id, count)
		}
	}

	// 2. Expired lease takeover + dead-letter transition + RequeueDeadLetter recovery.
	created, err := repo.Ensure(ctx, p.Principal{Issuer: "https://issuer.invalid", Subject: "lease-user"}, "LeaseNick")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a crashed worker holding an expired lease on this pending event.
	if _, err := ownerPool.Exec(ctx,
		`UPDATE profiles.outbox_events SET status = 'delivering', lease_owner = 'crashed-worker', lease_until = clock_timestamp() - interval '1 minute', next_attempt_at = clock_timestamp() - interval '1 minute' WHERE aggregate_id = $1`,
		created.ID,
	); err != nil {
		t.Fatal(err)
	}
	q2, err := outbox.New("profiles")
	if err != nil {
		t.Fatal(err)
	}
	q2.WorkerID = "takeover-worker"
	// Force repeated failures to verify dead-letter transition.
	for attempt := 0; attempt < 25; attempt++ {
		if _, err := ownerPool.Exec(ctx,
			`UPDATE profiles.outbox_events SET next_attempt_at = clock_timestamp() - interval '1 second', first_failed_at = COALESCE(first_failed_at, clock_timestamp() - interval '25 hours') WHERE aggregate_id = $1 AND status IN ('pending', 'delivering')`,
			created.ID,
		); err != nil {
			t.Fatal(err)
		}
		n, err := q2.RelayBatch(ctx, runtimePool, 10, func(context.Context, outbox.Event) error {
			return errors.New("downstream_unavailable")
		})
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	deadLetters, err := q2.ListDeadLetters(ctx, runtimePool, 10)
	if err != nil || len(deadLetters) != 1 || deadLetters[0].AggregateID != created.ID {
		t.Fatalf("expected 1 dead letter for %s, got %+v err=%v", created.ID, deadLetters, err)
	}
	if err := q2.RequeueDeadLetter(ctx, runtimePool, deadLetters[0].ID); err != nil {
		t.Fatalf("RequeueDeadLetter: %v", err)
	}
	var recovered int
	n, err := q2.RelayBatch(ctx, runtimePool, 10, func(_ context.Context, ev outbox.Event) error {
		if ev.ID == deadLetters[0].ID {
			recovered++
		}
		return nil
	})
	if err != nil || n != 1 || recovered != 1 {
		t.Fatalf("requeued dead letter delivery failed: n=%d recovered=%d err=%v", n, recovered, err)
	}
}

func TestProfilesCrossInstanceClosureInvalidatesCacheAndETag(t *testing.T) {
	ctx, _, ownerPool, dbName, role := openIsolatedProfilesDB(t, "profiles_cross_inst")
	if err := postgres.Migrate(ctx, ownerPool); err != nil {
		t.Fatal(err)
	}
	grantProfilesRuntimeRole(t, ctx, ownerPool, role)
	runtimePool, err := pgxpool.New(ctx, os.Getenv("STUHELPER_PROFILES_TEST_DSN")+" dbname="+dbName+" user="+role)
	if err != nil {
		t.Fatal(err)
	}
	defer runtimePool.Close()

	svcA, err := p.New(postgres.New(runtimePool))
	if err != nil {
		t.Fatal(err)
	}
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice-cross"}
	created, err := svcA.Ensure(ctx, alice, "VisibleNick")
	if err != nil {
		t.Fatal(err)
	}

	// Warm both single-profile and batch caches on instance A.
	pub, err := svcA.Public(ctx, created.ID)
	if err != nil || pub.Nickname != "VisibleNick" {
		t.Fatalf("initial Public failed: %+v err=%v", pub, err)
	}
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/lookup", nil)
	if err := svcA.ServeLookupPublicProfiles(rec1, req1, "profiles:lookup:v1", []string{created.ID}); err != nil {
		t.Fatal(err)
	}
	etag1 := rec1.Header().Get("ETag")
	if rec1.Code != http.StatusOK || etag1 == "" {
		t.Fatalf("initial lookup status=%d etag=%q", rec1.Code, etag1)
	}

	// Another instance transitions the account into processing without touching svcA's local cache.
	if _, err := ownerPool.Exec(ctx, `UPDATE profiles.profiles SET account_state = 'processing' WHERE public_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}

	// Instance A must immediately hide the profile on single read and return 200 with missing_ids (not 304!) on batch lookup.
	if _, err := svcA.Public(ctx, created.ID); !errors.Is(err, p.ErrNotFound) {
		t.Fatalf("cross-instance processing account still returned by cached Public: err=%v", err)
	}
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/lookup", nil)
	req2.Header.Set("If-None-Match", etag1)
	if err := svcA.ServeLookupPublicProfiles(rec2, req2, "profiles:lookup:v1", []string{created.ID}); err != nil {
		t.Fatal(err)
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("revoked account returned status=%d instead of fresh 200", rec2.Code)
	}
	var lookup p.PublicProfileLookup
	if err := json.Unmarshal(rec2.Body.Bytes(), &lookup); err != nil {
		t.Fatal(err)
	}
	if len(lookup.Items) != 0 || len(lookup.MissingIDs) != 1 || lookup.MissingIDs[0] != created.ID {
		t.Fatalf("expected account moved to missing_ids, got %+v", lookup)
	}
}
