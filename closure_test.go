package profiles_test

import (
	"context"
	"errors"
	"fmt"
	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"sync"
	"testing"
	"time"
)

type closureAuthority struct{}

func (closureAuthority) AuthorizeClosure(_ context.Context, who p.Principal) error {
	if who.Subject != "admin" {
		return p.ErrForbidden
	}
	return nil
}

type closureEffects struct {
	mu        sync.Mutex
	blocked   string
	skipped   []string
	stepSkips map[string][]string
	seen      map[string]bool
	effects   map[string]int
}

func (f *closureEffects) step(name, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.blocked == name {
		return p.ErrUnavailable
	}
	key := name + id
	if !f.seen[key] {
		f.seen[key] = true
		f.effects[name]++
	}
	return nil
}
func (f *closureEffects) ClearAssets(_ context.Context, _ p.Principal, id string) error {
	return f.step("assets", id)
}
func (f *closureEffects) RevokeSessions(_ context.Context, _ p.Principal, id string) error {
	return f.step("sessions", id)
}
func (f *closureEffects) RevokeAuthorizations(_ context.Context, _ p.Principal, id string) error {
	return f.step("authorizations", id)
}
func (f *closureEffects) AnonymizeContent(_ context.Context, _ p.Principal, id string) error {
	return f.step("content", id)
}
func (f *closureEffects) AnonymizeContentResult(ctx context.Context, who p.Principal, id string) ([]string, error) {
	return f.skipped, f.AnonymizeContent(ctx, who, id)
}
func TestClosureCoolingCancellationSettlementFailureAndConcurrentRecovery(t *testing.T) {
	dsn := os.Getenv("STUHELPER_PROFILES_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated database required")
	}
	ctx := context.Background()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	name := fmt.Sprintf("closures_%d", time.Now().UnixNano())
	if _, e = db.Exec(ctx, `CREATE DATABASE `+name); e != nil {
		t.Fatal(e)
	}
	defer db.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`)
	owner, e := pgxpool.New(ctx, dsn+" dbname="+name)
	if e != nil {
		t.Fatal(e)
	}
	defer owner.Close()
	if e = postgres.Migrate(ctx, owner); e != nil {
		t.Fatal(e)
	}
	role := name + "_runtime"
	if _, e = owner.Exec(ctx, runtimeRoleSQL(role)+`CREATE SCHEMA foreign_data;CREATE TABLE foreign_data.secret(value text);`); e != nil {
		t.Fatal(e)
	}
	defer func() {
		owner.Close()
		db.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`)
		db.Exec(ctx, `DROP ROLE `+role)
	}()
	runtime, e := pgxpool.New(ctx, dsn+" dbname="+name+" user="+role)
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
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
	s.ClosureAuthority = closureAuthority{}
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	bob := p.Principal{Issuer: alice.Issuer, Subject: "bob"}
	admin := p.Principal{Issuer: alice.Issuer, Subject: "admin"}
	profile, e := s.Ensure(ctx, alice, "Alice")
	if e != nil {
		t.Fatal(e)
	}
	s.Ensure(ctx, bob, "Bob")
	if _, e = s.RequestClosure(ctx, alice, "no-consent", false); !errors.Is(e, p.ErrInput) {
		t.Fatal("consent", e)
	}
	v, e := s.RequestClosure(ctx, alice, "request", true)
	if e != nil || v.State != "cooling" || !v.CoolingEndsAt.Equal(now.Add(7*24*time.Hour)) {
		t.Fatal(v, e)
	}
	replay, e := s.RequestClosure(ctx, alice, "request", true)
	if e != nil || replay.ID != v.ID {
		t.Fatal(replay, e)
	}
	if _, e = s.CancelClosure(ctx, bob, "cancel", v.ID); !errors.Is(e, p.ErrNotFound) {
		t.Fatal("foreign cancellation", e)
	}
	if _, e = s.ProcessClosure(ctx, bob, "process", v.ID); !errors.Is(e, p.ErrForbidden) {
		t.Fatal("foreign approval", e)
	}
	if _, e = s.ProcessClosure(ctx, admin, "process", v.ID); !errors.Is(e, p.ErrConflict) {
		t.Fatal("early processing", e)
	}
	now = v.CoolingEndsAt.Add(-time.Nanosecond)
	if _, e = s.CancelClosure(ctx, alice, "cancel", v.ID); e != nil {
		t.Fatal(e)
	}
	if e = s.AccountAccess(ctx, alice); e != nil {
		t.Fatal(e)
	}
	now = now.Add(time.Second)
	v, e = s.RequestClosure(ctx, alice, "second", true)
	if e != nil {
		t.Fatal(e)
	}
	now = v.CoolingEndsAt
	if _, e = s.CancelClosure(ctx, alice, "late-cancel", v.ID); !errors.Is(e, p.ErrConflict) {
		t.Fatal("deadline cancellation", e)
	}
	v, e = s.ProcessClosure(ctx, admin, "process", v.ID)
	if e != nil || v.State != "awaiting_assets" || v.Blocker != "assets_unavailable" || len(v.CompletedSteps) != 0 {
		t.Fatal(v, e)
	}
	if e = s.AccountAccess(ctx, alice); e != nil {
		t.Fatal("unknown assets locked owner", e)
	}
	f := &closureEffects{blocked: "authorizations", seen: map[string]bool{}, effects: map[string]int{}}
	s.ClosureEffects = f
	v, e = s.ProcessClosure(ctx, admin, "process", v.ID)
	if e != nil || v.State != "processing" || len(v.CompletedSteps) != 2 || v.Blocker != "authorizations_unavailable" {
		t.Fatal(v, e)
	}
	if e = s.AccountAccess(ctx, alice); !errors.Is(e, p.ErrClosed) {
		t.Fatal(e)
	}
	if _, e = s.Ensure(ctx, alice, "Reopened"); !errors.Is(e, p.ErrClosed) {
		t.Fatal("automatic reopen", e)
	}
	if _, e = s.Save(ctx, alice, "edit", profile.Revision, "Reopened"); !errors.Is(e, p.ErrClosed) {
		t.Fatal("mutation while processing", e)
	}
	if _, e = s.Public(ctx, profile.ID); !errors.Is(e, p.ErrNotFound) {
		t.Fatal("closed public profile", e)
	}
	pending, err := s.ProcessDueClosures(ctx, 10)
	if err != nil || len(pending) != 1 || pending[0].State != "processing" || pending[0].Blocker != "authorizations_unavailable" {
		t.Fatal("retry must retain an unresolved blocker", pending, err)
	}
	f.blocked = "content"
	f.skipped = []string{"reviews"}
	v, e = s.ProcessClosure(ctx, admin, "process", v.ID)
	if e != nil || v.Blocker != "content_unavailable" || len(v.SkippedModules) != 1 || v.SkippedModules[0] != "reviews" {
		t.Fatal("skipped module progress not persisted", v, e)
	}
	if _, e = s.ProcessClosure(ctx, bob, "unauthorized-recovery", v.ID); !errors.Is(e, p.ErrForbidden) {
		t.Fatal("manual recovery bypassed current administrator permission", e)
	}
	// The retry no longer reports the earlier skip, for example because the content
	// dependency cannot read installation history now; the recorded skip must survive.
	f.blocked = ""
	f.skipped = nil
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			result, e := s.ProcessClosure(ctx, admin, "process", v.ID)
			if e == nil && result.State != "closed" {
				e = fmt.Errorf("incomplete: %s", result.State)
			}
			errs <- e
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	closedPage, err := s.Public(ctx, profile.ID)
	if err != nil || closedPage.Nickname != "已注销用户" || closedPage.Bio != "" || closedPage.AvatarVersionID != "" || len(closedPage.Affiliations) != 0 {
		t.Fatalf("expected a minimal closed page: %+v %v", closedPage, err)
	}
	for _, step := range []string{"assets", "sessions", "authorizations", "content"} {
		if f.effects[step] != 1 {
			t.Fatalf("duplicate %s: %v", step, f.effects)
		}
	}
	result, e := s.OwnClosure(ctx, alice)
	if e != nil || result.State != "closed" || len(result.CompletedSteps) != 4 || result.CompletedAt == nil || len(result.SkippedModules) != 1 || result.SkippedModules[0] != "reviews" {
		t.Fatal(result, e)
	}
	if _, e = s.Ensure(ctx, alice, "Reopened"); !errors.Is(e, p.ErrClosed) {
		t.Fatal(e)
	}
	if e = s.AccountAccess(ctx, bob); e != nil {
		t.Fatal("unrelated account", e)
	}
	var nickname, bio, state string
	if e = owner.QueryRow(ctx, `SELECT nickname,bio,account_state FROM profiles.profiles WHERE subject='alice'`).Scan(&nickname, &bio, &state); e != nil || nickname != "" || bio != "" || state != "closed" {
		t.Fatal(nickname, bio, state, e)
	}
	if e = postgres.Migrate(ctx, owner); e != nil {
		t.Fatal("repeat migration", e)
	}
	page, e := s.QueryClosures(ctx, admin, p.ClosureFilter{Limit: 1})
	if e != nil || len(page.Items) != 1 || page.NextCursor != page.Items[0].ID {
		t.Fatal(page, e)
	}
	next, e := s.QueryClosures(ctx, admin, p.ClosureFilter{After: page.NextCursor, Limit: 1})
	if e != nil || len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID {
		t.Fatal(next, e)
	}
}

func (f *closureEffects) ClearAssetsResult(ctx context.Context, who p.Principal, id string) ([]string, error) {
	return f.stepSkips["assets"], f.ClearAssets(ctx, who, id)
}
func (f *closureEffects) RevokeAuthorizationsResult(ctx context.Context, who p.Principal, id string) ([]string, error) {
	return f.stepSkips["authorizations"], f.RevokeAuthorizations(ctx, who, id)
}
func TestClosurePersistsSkipsForEveryStep(t *testing.T) {
	ctx := context.Background()
	dsn := os.Getenv("STUHELPER_PROFILES_TEST_DSN")
	if dsn == "" {
		t.Fatal("isolated database required")
	}
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	name := fmt.Sprintf("closure_skips_%d", time.Now().UnixNano())
	if _, err = db.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(ctx, `DROP DATABASE `+name+` WITH(FORCE)`)
	owner, err := pgxpool.New(ctx, dsn+" dbname="+name)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	if err = postgres.Migrate(ctx, owner); err != nil {
		t.Fatal(err)
	}
	repo := &postgres.Repository{Pool: owner}
	svc, _ := p.New(repo)
	svc.ClosureAuthority = closureAuthority{}
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	svc.Now = func() time.Time { return now }
	who := p.Principal{Issuer: "https://issuer.invalid", Subject: "skip-owner"}
	admin := p.Principal{Issuer: who.Issuer, Subject: "admin"}
	if _, err = svc.Ensure(ctx, who, "Owner"); err != nil {
		t.Fatal(err)
	}
	v, err := svc.RequestClosure(ctx, who, "request", true)
	if err != nil {
		t.Fatal(err)
	}
	now = v.CoolingEndsAt
	f := &closureEffects{
		blocked:   "sessions",
		seen:      map[string]bool{},
		effects:   map[string]int{},
		stepSkips: map[string][]string{"assets": {"billing"}, "authorizations": {"open-platform"}},
		skipped:   []string{"qq-binding", "legal", "notifications"},
	}
	svc.ClosureEffects = f
	v, err = svc.ProcessClosure(ctx, admin, "process", v.ID)
	if err != nil || v.Blocker != "sessions_unavailable" || len(v.SkippedModules) != 1 || v.SkippedModules[0] != "billing" {
		t.Fatal("asset skip not persisted before later failure", v, err)
	}
	stored, err := repo.Closure(ctx, v.ID)
	if err != nil || len(stored.Closure.SkippedModules) != 1 {
		t.Fatal("skip missing from database", stored, err)
	}
	for _, invalid := range []string{"billing", "unknown-module"} {
		if _, err = repo.AdvanceClosure(ctx, v.ID, 1, "", []string{invalid}, now); !errors.Is(err, p.ErrInput) {
			t.Fatal("invalid step skip accepted", invalid, err)
		}
	}
	after, err := repo.Closure(ctx, v.ID)
	if err != nil || after.Closure.Revision != v.Revision {
		t.Fatal("rejected skip changed record", after, err)
	}
	f.blocked = ""
	v, err = svc.ProcessClosure(ctx, admin, "retry", v.ID)
	if err != nil || v.State != "closed" || len(v.SkippedModules) != 5 {
		t.Fatal("all step skips must survive retry", v, err)
	}
	for _, module := range []string{"billing", "open-platform", "qq-binding", "legal", "notifications"} {
		found := false
		for _, got := range v.SkippedModules {
			found = found || got == module
		}
		if !found {
			t.Fatal("missing skip", module)
		}
	}
	if f.effects["assets"] != 1 || f.effects["authorizations"] != 1 {
		t.Fatal("repeated completed step", f.effects)
	}
}

func TestClosureNameReservation(t *testing.T) {
	for _, name := range []string{"已注销用户", "已注销用户#1234", "已注销用户０００１", "已注销用户＃ 123"} {
		if !errors.Is(p.ValidateNickname(name), p.ErrInput) {
			t.Errorf("accepted %q", name)
		}
	}
}
