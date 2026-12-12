package profiles_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"testing"
	"time"

	"github.com/StuHelper/stuhelper-platform/policy"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres"
	"github.com/google/uuid"
)

type stubProfilePolicyRepo struct {
	policy.Repository
	values map[policy.Target]json.RawMessage
	err    error
}

func (r *stubProfilePolicyRepo) Effective(_ context.Context, target policy.Target) (policy.Persisted, error) {
	if r.err != nil {
		return policy.Persisted{}, r.err
	}
	if v, ok := r.values[target]; ok {
		return policy.Persisted{Target: target, Revision: policy.Revision{Revision: 1, Value: v}}, nil
	}
	return policy.Persisted{}, policy.ErrNotFound
}

type stubPublicFactsPanic struct {
	called int
}

func (f *stubPublicFactsPanic) ProfileFacts(context.Context, p.Principal, p.Visibility) ([]p.Affiliation, error) {
	f.called++
	return []p.Affiliation{{SchoolID: "s1", Department: "CS"}}, nil
}

type stubCoolingControl struct {
	onSet func()
}

func (c *stubCoolingControl) SetCooling(context.Context, p.Principal, string, bool) error {
	if c.onSet != nil {
		c.onSet()
	}
	return nil
}

func TestProfilesPolicyDescriptorsAndDynamicCoolingDays(t *testing.T) {
	reg := policy.NewPlatformRegistry()
	for _, d := range p.PolicyDescriptors() {
		if err := reg.Register(d); err != nil {
			t.Fatalf("register %s: %v", d.Key, err)
		}
	}
	repo := &stubProfilePolicyRepo{values: map[policy.Target]json.RawMessage{}}
	store := policy.NewStore(reg, repo, time.Minute)
	// Reject out-of-range cooling days at write time.
	for _, bad := range []string{`0`, `31`, `-1`} {
		if _, err := store.Update(t.Context(), policy.Change{
			Target: policy.Target{Key: p.PolicyAccountClosureCoolingDays}, Actor: "admin", IdempotencyKey: "bad-" + bad, Reason: "range check",
		}, json.RawMessage(bad)); !errors.Is(err, policy.ErrInvalid) {
			t.Fatalf("store.Update(%s) = %v, want ErrInvalid", bad, err)
		}
	}

	dsn := os.Getenv("STUHELPER_PROFILES_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated database required")
	}
	ctx := t.Context()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	name := fmt.Sprintf("profiles_policy_%d", time.Now().UnixNano())
	if _, err := db.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	owner, err := pgxpool.New(ctx, dsn+" dbname="+name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		owner.Close()
		_, _ = db.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`)
	})
	if err := postgres.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	pgRepo := &postgres.Repository{Pool: owner}
	svc, err := p.New(pgRepo)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return now }
	svc.Policies = store

	// Override cooling period to 14 days and verify RequestClosure persists 14-day CoolingEndsAt.
	repo.values[policy.Target{Key: p.PolicyAccountClosureCoolingDays}] = json.RawMessage(`14`)
	store.Invalidate("")
	user := p.Principal{Issuer: "https://issuer.test", Subject: "user-cooling"}
	prof, err := svc.Ensure(ctx, user, "测试用户")
	if err != nil {
		t.Fatal(err)
	}
	closure, err := svc.RequestClosure(ctx, user, "close-14d", true)
	if err != nil {
		t.Fatalf("RequestClosure: %v", err)
	}
	wantEnd := now.Add(14 * 24 * time.Hour)
	if !closure.CoolingEndsAt.Equal(wantEnd) {
		t.Fatalf("CoolingEndsAt = %v, want %v", closure.CoolingEndsAt, wantEnd)
	}

	// Verify LookupPublicProfiles returns deterministic lean summaries without invoking PublicFacts.
	facts := &stubPublicFactsPanic{}
	svc.Facts = facts
	missingID := uuid.NewString()
	lookup, err := svc.LookupPublicProfiles(ctx, []string{prof.ID, missingID, prof.ID})
	if err != nil {
		t.Fatalf("LookupPublicProfiles: %v", err)
	}
	if len(lookup.Items) != 1 || lookup.Items[0].ID != prof.ID || lookup.Items[0].Nickname != prof.Nickname || len(lookup.MissingIDs) != 1 || lookup.MissingIDs[0] != missingID {
		t.Fatalf("unexpected lookup result: %+v", lookup)
	}
	if facts.called != 0 {
		t.Fatalf("LookupPublicProfiles should not invoke PublicFacts, got %d calls", facts.called)
	}
	if _, err := svc.LookupPublicProfiles(ctx, nil); !errors.Is(err, p.ErrInput) {
		t.Fatalf("empty lookup = %v, want ErrInput", err)
	}
	if _, err := svc.LookupPublicProfiles(ctx, []string{"not-a-uuid"}); !errors.Is(err, p.ErrInput) {
		t.Fatalf("invalid uuid lookup = %v, want ErrInput", err)
	}
	overLimit := make([]string, 101)
	for i := range overLimit {
		overLimit[i] = uuid.NewString()
	}
	if _, err := svc.LookupPublicProfiles(ctx, overLimit); !errors.Is(err, p.ErrInput) {
		t.Fatalf("101-id lookup = %v, want ErrInput", err)
	}

	// Policy outage AFTER SetCooling succeeds must still finish RequestClosure using the snapshotted cooling duration.
	userSnapshot := p.Principal{Issuer: "https://issuer.test", Subject: "user-cooling-snapshot"}
	if _, err := svc.Ensure(ctx, userSnapshot, "测试快照"); err != nil {
		t.Fatal(err)
	}
	svc.CoolingControl = &stubCoolingControl{
		onSet: func() {
			repo.err = errors.New("policy db dropped after SetCooling")
			store.Invalidate("")
		},
	}
	snapClosure, err := svc.RequestClosure(ctx, userSnapshot, "close-snap-14d", true)
	if err != nil {
		t.Fatalf("RequestClosure after SetCooling policy drop = %v, want nil", err)
	}
	if !snapClosure.CoolingEndsAt.Equal(wantEnd) {
		t.Fatalf("snapshot CoolingEndsAt = %v, want %v", snapClosure.CoolingEndsAt, wantEnd)
	}
	svc.CoolingControl = nil

	// Policy store outage BEFORE SetCooling fails closed on closure request.
	repo.err = errors.New("db down")
	store.Invalidate("")
	user2 := p.Principal{Issuer: "https://issuer.test", Subject: "user-cooling-outage"}
	if _, err := svc.Ensure(ctx, user2, "测试用户二"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RequestClosure(ctx, user2, "close-outage", true); !errors.Is(err, p.ErrUnavailable) {
		t.Fatalf("outage RequestClosure = %v, want ErrUnavailable", err)
	}
}
