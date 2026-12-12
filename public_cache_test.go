package profiles_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
)

type countingPublicRepo struct {
	mu          sync.Mutex
	profiles    map[p.Principal]p.Profile
	publicCalls atomic.Int32
	byIDsCalls  atomic.Int32
	gate        chan struct{}
}

func (r *countingPublicRepo) Ready(context.Context) error { return nil }

func (r *countingPublicRepo) Get(_ context.Context, who p.Principal) (p.Profile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v, ok := r.profiles[who]
	if !ok {
		return p.Profile{}, p.ErrNotFound
	}
	return v, nil
}

func (r *countingPublicRepo) Public(_ context.Context, id string) (p.PublicRecord, error) {
	r.publicCalls.Add(1)
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for owner, v := range r.profiles {
		if v.ID == id && v.Nickname != "" {
			return p.PublicRecord{Owner: owner, Profile: v}, nil
		}
	}
	return p.PublicRecord{}, p.ErrNotFound
}

func (r *countingPublicRepo) Ensure(_ context.Context, who p.Principal, name string) (p.Profile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if v, ok := r.profiles[who]; ok {
		return v, nil
	}
	v := p.Profile{
		ID:         "11111111-1111-4111-8111-111111111111",
		Nickname:   name,
		Revision:   1,
		Visibility: p.DefaultVisibility(),
	}
	r.profiles[who] = v
	return v, nil
}

func (r *countingPublicRepo) Update(_ context.Context, who p.Principal, _ string, in p.Update) (p.Profile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	v := r.profiles[who]
	if in.Nickname != "" {
		v.Nickname = in.Nickname
	}
	v.Revision++
	r.profiles[who] = v
	return v, nil
}

func (r *countingPublicRepo) PublicByPrincipals(_ context.Context, owners []p.Principal) ([]p.PublicRecord, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []p.PublicRecord
	for _, owner := range owners {
		if v, ok := r.profiles[owner]; ok && v.Nickname != "" {
			out = append(out, p.PublicRecord{Owner: owner, Profile: v})
		}
	}
	return out, nil
}

func (r *countingPublicRepo) PublicByIDs(_ context.Context, ids []string) ([]p.PublicRecord, error) {
	r.byIDsCalls.Add(1)
	if r.gate != nil {
		<-r.gate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	var out []p.PublicRecord
	for owner, v := range r.profiles {
		if _, ok := want[v.ID]; ok && v.Nickname != "" {
			out = append(out, p.PublicRecord{Owner: owner, Profile: v})
		}
	}
	return out, nil
}

func TestPublicCacheL3SingleflightAndConditionalETag(t *testing.T) {
	ctx := context.Background()
	repo := &countingPublicRepo{
		profiles: make(map[p.Principal]p.Profile),
		gate:     make(chan struct{}),
	}
	svc, err := p.New(repo)
	if err != nil {
		t.Fatal(err)
	}
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	created, err := svc.Ensure(ctx, alice, "InitialNick")
	if err != nil {
		t.Fatal(err)
	}
	missingID := "22222222-2222-4222-8222-222222222222"

	// 1. Concurrent lookup requests coalesce into a single DB call via singleflight.
	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			_, callErr := svc.LookupPublicProfilesEncoded(ctx, []string{created.ID, missingID})
			errs <- callErr
		})
	}
	time.Sleep(25 * time.Millisecond)
	close(repo.gate)
	wg.Wait()
	close(errs)
	for callErr := range errs {
		if callErr != nil {
			t.Fatal(callErr)
		}
	}
	if got := repo.byIDsCalls.Load(); got != 1 {
		t.Fatalf("expected 1 singleflight DB load for %d concurrent lookups, got %d", callers, got)
	}

	// 2. ServeLookupPublicProfiles returns 200 with private, no-cache and strong ETag without hitting DB again.
	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/lookup", nil)
	rec1 := httptest.NewRecorder()
	if err := svc.ServeLookupPublicProfiles(rec1, req1, "profiles:lookup:v1", []string{created.ID, missingID}); err != nil {
		t.Fatal(err)
	}
	if rec1.Code != http.StatusOK {
		t.Fatalf("status=%d, want 200", rec1.Code)
	}
	if cc := rec1.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control=%q, want private, no-cache", cc)
	}
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag")
	}
	if repo.byIDsCalls.Load() != 1 {
		t.Fatalf("expected L3 cache hit (1 DB call total), got %d", repo.byIDsCalls.Load())
	}

	// 3. Matching If-None-Match short-circuits with 304 Not Modified and empty body.
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/lookup", nil)
	req2.Header.Set("If-None-Match", etag1)
	rec2 := httptest.NewRecorder()
	if err := svc.ServeLookupPublicProfiles(rec2, req2, "profiles:lookup:v1", []string{created.ID, missingID}); err != nil {
		t.Fatal(err)
	}
	if rec2.Code != http.StatusNotModified || rec2.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body, got status=%d len=%d", rec2.Code, rec2.Body.Len())
	}
	if repo.byIDsCalls.Load() != 1 {
		t.Fatalf("304 should not hit DB, got %d", repo.byIDsCalls.Load())
	}

	// 3b. LookupPublicProfiles shares the exact same L3 cache without hitting DB again.
	lookupGot, err := svc.LookupPublicProfiles(ctx, []string{created.ID, missingID})
	if err != nil {
		t.Fatal(err)
	}
	if len(lookupGot.Items) != 1 || lookupGot.Items[0].Nickname != "InitialNick" || len(lookupGot.MissingIDs) != 1 {
		t.Fatalf("unexpected LookupPublicProfiles result: %+v", lookupGot)
	}
	if repo.byIDsCalls.Load() != 1 {
		t.Fatalf("LookupPublicProfiles bypassed L3 cache: byIDsCalls=%d", repo.byIDsCalls.Load())
	}

	// 4. Updating the profile invalidates L3 cache immediately; old ETag returns 200 with new ETag and body.
	if _, err := svc.Save(ctx, alice, "rename-1", created.Revision, "RenamedNick"); err != nil {
		t.Fatal(err)
	}
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/lookup", nil)
	req3.Header.Set("If-None-Match", etag1)
	rec3 := httptest.NewRecorder()
	if err := svc.ServeLookupPublicProfiles(rec3, req3, "profiles:lookup:v1", []string{created.ID, missingID}); err != nil {
		t.Fatal(err)
	}
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 after invalidation, got %d", rec3.Code)
	}
	etag3 := rec3.Header().Get("ETag")
	if etag3 == "" || etag3 == etag1 {
		t.Fatalf("expected new ETag after write, got %q (prev %q)", etag3, etag1)
	}
	var body p.PublicProfileLookup
	if err := json.Unmarshal(rec3.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 1 || body.Items[0].Nickname != "RenamedNick" || len(body.MissingIDs) != 1 || body.MissingIDs[0] != missingID {
		t.Fatalf("unexpected lookup body after invalidation: %+v", body)
	}
	if repo.byIDsCalls.Load() != 2 {
		t.Fatalf("expected 2 DB calls after invalidation reload, got %d", repo.byIDsCalls.Load())
	}

	// 5. Public() also caches DB PublicRecord via L3 cache and invalidates on write.
	pub1, err := svc.Public(ctx, created.ID)
	if err != nil || pub1.Nickname != "RenamedNick" {
		t.Fatalf("Public 1: %+v err=%v", pub1, err)
	}
	pub2, err := svc.Public(ctx, created.ID)
	if err != nil || pub2.Nickname != "RenamedNick" {
		t.Fatalf("Public 2: %+v err=%v", pub2, err)
	}
	if repo.publicCalls.Load() != 1 {
		t.Fatalf("expected 1 DB call for cached Public(), got %d", repo.publicCalls.Load())
	}
	if _, err := svc.Save(ctx, alice, "rename-2", 2, "ThirdNick"); err != nil {
		t.Fatal(err)
	}
	pub3, err := svc.Public(ctx, created.ID)
	if err != nil || pub3.Nickname != "ThirdNick" || repo.publicCalls.Load() != 2 {
		t.Fatalf("expected invalidated Public() reload: %+v calls=%d err=%v", pub3, repo.publicCalls.Load(), err)
	}

	// 6. ServePublicProfile emits ETag and returns 304 without extra DB load when unchanged.
	pubRec1 := httptest.NewRecorder()
	pubReq1 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/"+created.ID, nil)
	if err := svc.ServePublicProfile(pubRec1, pubReq1, "profiles:public:"+created.ID, created.ID); err != nil {
		t.Fatalf("ServePublicProfile 1: %v", err)
	}
	pubETag1 := pubRec1.Header().Get("ETag")
	if pubRec1.Code != http.StatusOK || pubETag1 == "" {
		t.Fatalf("ServePublicProfile 1 status=%d etag=%q", pubRec1.Code, pubETag1)
	}
	pubRec2 := httptest.NewRecorder()
	pubReq2 := httptest.NewRequest(http.MethodGet, "/api/v1/profiles/"+created.ID, nil)
	pubReq2.Header.Set("If-None-Match", pubETag1)
	if err := svc.ServePublicProfile(pubRec2, pubReq2, "profiles:public:"+created.ID, created.ID); err != nil {
		t.Fatalf("ServePublicProfile 2: %v", err)
	}
	if pubRec2.Code != http.StatusNotModified {
		t.Fatalf("ServePublicProfile 2 expected 304, got %d", pubRec2.Code)
	}
	if repo.publicCalls.Load() != 2 {
		t.Fatalf("ServePublicProfile 304 should not hit DB again: publicCalls=%d", repo.publicCalls.Load())
	}
}

type changingRevisionRepo struct {
	*countingPublicRepo
	calls int
}

func (r *changingRevisionRepo) PublicRevision(context.Context, string) (int64, error) {
	r.calls++
	if r.calls == 1 {
		return 1, nil
	}
	return 2, nil
}
func (r *changingRevisionRepo) PublicRevisionsByIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	v, err := r.PublicRevision(ctx, ids[0])
	return map[string]int64{ids[0]: v}, err
}

func TestProfileValidatorMatchesLoadedVersion(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	for _, batch := range []bool{false, true} {
		repo := &changingRevisionRepo{countingPublicRepo: &countingPublicRepo{profiles: map[p.Principal]p.Profile{{Issuer: "https://issuer.invalid", Subject: "owner"}: {ID: id, Nickname: "Updated", Revision: 2, Visibility: p.DefaultVisibility()}}}}
		svc, err := p.New(repo)
		if err != nil {
			t.Fatal(err)
		}
		read := func() *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/", nil)
			var e error
			if batch {
				e = svc.ServeLookupPublicProfiles(w, req, "lookup", []string{id})
			} else {
				e = svc.ServePublicProfile(w, req, "single", id)
			}
			if e != nil || w.Code != 200 {
				t.Fatal(e, w.Code)
			}
			return w
		}
		a, b := read(), read()
		if a.Body.String() != b.Body.String() || a.Header().Get("ETag") != b.Header().Get("ETag") || repo.calls != 2 {
			t.Errorf("batch=%v: expected stable body and tag with two revision reads, got same body=%v same tag=%v reads=%d", batch, a.Body.String() == b.Body.String(), a.Header().Get("ETag") == b.Header().Get("ETag"), repo.calls)
		}
	}
}
