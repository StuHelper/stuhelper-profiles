package profiles_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"testing"
	"time"
)

type informationAuthority struct{ denied bool }

func (a *informationAuthority) AuthorizeInformation(_ context.Context, principal p.Principal, cap string, scope p.Scope, target string) error {
	if principal.Subject != "admin" || a.denied || (target != "" && scope.School != "school") {
		return p.ErrForbidden
	}
	return nil
}
func (a *informationAuthority) AuditInformation(context.Context, p.Principal, string, p.Scope, []string, []string) error {
	return nil
}
func TestInformationProfileScopeAndSelection(t *testing.T) {
	dsn := os.Getenv("STUHELPER_PROFILES_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated database required")
	}
	ctx := context.Background()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { db.Close() })
	name := fmt.Sprintf("profiles_%d", time.Now().UnixNano())
	if _, e = db.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}

	owner, e := pgxpool.New(ctx, dsn+" dbname="+name)
	if e != nil {
		t.Fatal(e)
	}

	if e = postgres.Migrate(ctx, owner); e != nil {
		t.Fatal(e)
	}
	role := name + "_runtime"
	if _, e = owner.Exec(ctx, runtimeRoleSQL(role)+`CREATE SCHEMA foreign_data;CREATE TABLE foreign_data.secret(value text);`); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		owner.Close()
		db.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`)
		db.Exec(ctx, `DROP ROLE `+role)
	})
	runtime, e := pgxpool.New(ctx, dsn+" dbname="+name+" user="+role)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { runtime.Close() })
	repo := &postgres.Repository{Pool: runtime}
	if e = repo.CheckRuntime(ctx); e != nil {
		t.Fatal(e)
	}
	if e = (&postgres.Repository{Pool: owner}).CheckRuntime(ctx); e == nil {
		t.Fatal("migration identity accepted")
	}
	if _, e = runtime.Exec(ctx, `SELECT * FROM foreign_data.secret`); e == nil {
		t.Fatal("foreign schema readable")
	}

	s, _ := p.New(repo)
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	admin := p.Principal{Issuer: alice.Issuer, Subject: "admin"}
	profile, e := s.Ensure(ctx, alice, "Nickname")
	if e != nil {
		t.Fatal(e)
	}
	key := base64.RawURLEncoding.EncodeToString([]byte(alice.Issuer)) + ":" + base64.RawURLEncoding.EncodeToString([]byte(alice.Subject))
	q := p.Query{Kind: "account", Value: key, Scope: p.Scope{School: "school"}, Purpose: "support", Limit: 1, Fields: []string{"nickname", "visibility", "group_card_consent"}}
	if _, e = s.Query(ctx, admin, q); !errors.Is(e, p.ErrUnavailable) {
		t.Fatal(e)
	}
	auth := &informationAuthority{}
	s.Information = auth
	rows, e := s.Query(ctx, admin, q)
	if e != nil || len(rows) != 1 || rows[0].ID != profile.ID || len(rows[0].Fields) != 3 || rows[0].Fields[0].Value != "Nickname" {
		t.Fatal(rows, e)
	}
	q.After = profile.ID
	rows, e = s.Query(ctx, admin, q)
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	q.After = ""
	q.Scope.School = "outside"
	rows, e = s.Query(ctx, admin, q)
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	if _, e = s.Query(ctx, alice, q); !errors.Is(e, p.ErrForbidden) {
		t.Fatal(e)
	}
	q.Kind = "name"
	if _, e = s.Query(ctx, admin, q); !errors.Is(e, p.ErrInput) {
		t.Fatal(e)
	}
}

func TestInformationProfileReadsFieldsAndChangeTimeFromOneSnapshot(t *testing.T) {
	repo := avatarRepository(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := p.New(repo)
	if err != nil {
		t.Fatal(err)
	}
	s.Information = &informationAuthority{}
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	admin := p.Principal{Issuer: alice.Issuer, Subject: "admin"}
	if _, err := s.Ensure(ctx, alice, "Before update"); err != nil {
		t.Fatal(err)
	}
	key := base64.RawURLEncoding.EncodeToString([]byte(alice.Issuer)) + ":" + base64.RawURLEncoding.EncodeToString([]byte(alice.Subject))
	q := p.Query{Kind: "account", Value: key, Scope: p.Scope{School: "school"}, Purpose: "support", Limit: 1, Fields: []string{"nickname"}}
	before, err := s.Query(ctx, admin, q)
	if err != nil || len(before) != 1 || before[0].ChangedAt.IsZero() {
		t.Fatalf("could not obtain baseline: %+v, err=%v", before, err)
	}

	var database string
	if err := repo.Pool.QueryRow(ctx, "SELECT current_database()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	owner, err := pgxpool.New(ctx, os.Getenv("STUHELPER_PROFILES_TEST_DSN")+" dbname="+database)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	writer, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	if _, err := writer.Exec(ctx, "LOCK TABLE profiles.events IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	type result struct {
		records []p.Record
		err     error
	}
	read := make(chan result, 1)
	go func() {
		rows, err := s.Query(ctx, admin, q)
		read <- result{rows, err}
	}()
	wait := time.NewTicker(5 * time.Millisecond)
	defer wait.Stop()
	for {
		var blocked bool
		err := writer.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE database=(SELECT oid FROM pg_database WHERE datname=current_database())
			AND relation='profiles.events'::regclass AND mode='AccessShareLock' AND NOT granted)`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case got := <-read:
			t.Fatalf("read completed before reaching the events table: %+v", got)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-wait.C:
		}
	}
	// Both facts are committed together while the reader is waiting on events.
	updatedAt := before[0].ChangedAt.Add(time.Second)
	if _, err := writer.Exec(ctx, "UPDATE profiles.profiles SET nickname='After update',revision=2 WHERE issuer=$1 AND subject=$2", alice.Issuer, alice.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, "INSERT INTO profiles.events(issuer,subject,revision,kind,created_at) VALUES($1,$2,2,'updated',$3)", alice.Issuer, alice.Subject, updatedAt); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-read
	if got.err != nil || len(got.records) != 1 || len(got.records[0].Fields) != 1 {
		t.Fatalf("concurrent query: %+v, err=%v", got.records, got.err)
	}
	record := got.records[0]
	nickname := record.Fields[0].Value
	if !(nickname == "Before update" && record.ChangedAt.Equal(before[0].ChangedAt) ||
		nickname == "After update" && record.ChangedAt.Equal(updatedAt)) {
		t.Fatalf("profile nickname %q and change time %s came from different snapshots", nickname, record.ChangedAt)
	}
	after, err := s.Query(ctx, admin, q)
	if err != nil || len(after) != 1 || len(after[0].Fields) != 1 || after[0].Fields[0].Value != "After update" || !after[0].ChangedAt.Equal(updatedAt) {
		t.Fatalf("subsequent query did not read the committed update: %+v, err=%v", after, err)
	}
}
