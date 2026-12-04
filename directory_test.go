package profiles_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	p "github.com/StuHelper/stuhelper-profiles"
)

func TestAdminDirectoryChecksCurrentScopeBeforeLimit(t *testing.T) {
	repo := avatarRepository(t)
	ctx := t.Context()
	service, err := p.New(repo)
	if err != nil {
		t.Fatal(err)
	}
	const issuer = "https://issuer.invalid"
	makeOwner := func(subject string) p.Principal { return p.Principal{Issuer: issuer, Subject: subject} }
	insert := func(subject, id, nickname, state string) {
		t.Helper()
		if _, err := repo.DB.ExecContext(ctx, `INSERT INTO profiles.profiles(issuer,subject,public_id,nickname,revision,account_state)
			VALUES ($1,$2,$3,$4,1,$5)`, issuer, subject, id, nickname, state); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 70 {
		insert(fmt.Sprintf("outside-%02d", i), fmt.Sprintf("00000000-0000-0000-0000-%012x", i), "Ming", "active")
	}
	insert("inside", "abcdbeef-1234-4000-8000-000000000001", "Ming %_", "active")
	insert("collision", "abcdbeef-2345-4000-8000-000000000002", "Another Ming", "active")
	insert("closed", "abcdbeef-3456-4000-8000-000000000003", "Ming", "closed")
	insert("processing", "abcdbeef-4567-4000-8000-000000000004", "Ming", "processing")
	insert("unicode", "eeeeeeee-1234-4000-8000-000000000006", "Élodie", "active")
	insert("no-nickname", "f0000000-1234-4000-8000-000000000005", "", "active")

	all := func(context.Context, p.Principal) (bool, error) { return true, nil }
	onlyInside := func(_ context.Context, owner p.Principal) (bool, error) { return owner == makeOwner("inside"), nil }
	rows, more, err := service.SearchDirectory(ctx, "mInG", 1, onlyInside)
	if err != nil || len(rows) != 1 || more || rows[0].Owner != makeOwner("inside") || rows[0].ShortID != "abcdbeef" {
		t.Fatalf("outside objects consumed or changed the scoped result: rows=%v more=%v err=%v", len(rows), more, err)
	}
	rows, more, err = service.SearchDirectory(ctx, "ABCDBEEF", 2, all)
	if err != nil || len(rows) != 2 || more || rows[0].Owner != makeOwner("inside") || rows[1].Owner != makeOwner("collision") {
		t.Fatalf("short ID collisions or account state mishandled: rows=%v more=%v err=%v", len(rows), more, err)
	}
	rows, more, err = service.SearchDirectory(ctx, "abcdbeef2345", 1, all)
	if err != nil || len(rows) != 1 || more || rows[0].Owner != makeOwner("collision") {
		t.Fatalf("longer compact short ID did not resolve: rows=%v more=%v err=%v", len(rows), more, err)
	}
	rows, more, err = service.SearchDirectory(ctx, "abcdbeef-1234-4000-8000-000000000001", 1, all)
	if err != nil || len(rows) != 1 || more || rows[0].Owner != makeOwner("inside") {
		t.Fatalf("full public ID did not resolve: rows=%v more=%v err=%v", len(rows), more, err)
	}
	rows, more, err = service.SearchDirectory(ctx, "abcdbee", 2, all)
	if err != nil || len(rows) != 0 || more {
		t.Fatalf("partial UUID shorter than eight hex digits resolved: rows=%v more=%v err=%v", len(rows), more, err)
	}
	for _, query := range []string{"%", "_"} {
		rows, more, err = service.SearchDirectory(ctx, query, 2, all)
		if err != nil || len(rows) != 1 || more || rows[0].Owner != makeOwner("inside") {
			t.Fatalf("literal pattern %q matched wrong results: rows=%v more=%v err=%v", query, len(rows), more, err)
		}
	}
	rows, more, err = service.SearchDirectory(ctx, "ÉLODIE", 1, all)
	if err != nil || len(rows) != 1 || more || rows[0].Owner != makeOwner("unicode") {
		t.Fatalf("Unicode nickname casing did not match: rows=%v more=%v err=%v", len(rows), more, err)
	}
	rows, more, err = service.SearchDirectory(ctx, "abcdbeef", 1, all)
	if err != nil || len(rows) != 1 || !more {
		t.Fatalf("second authorized match not signaled: rows=%v more=%v err=%v", len(rows), more, err)
	}
	failAfterFirst := func(_ context.Context, owner p.Principal) (bool, error) {
		if owner == makeOwner("inside") {
			return true, nil
		}
		return false, errors.New("fixture scope unavailable")
	}
	rows, more, err = service.SearchDirectory(ctx, "abcdbeef", 2, failAfterFirst)
	if !errors.Is(err, p.ErrUnavailable) || len(rows) != 0 || more {
		t.Fatalf("scope failure exposed partial results: rows=%v more=%v err=%v", len(rows), more, err)
	}
	labels, err := service.DirectoryByPrincipals(ctx, []p.Principal{makeOwner("inside"), makeOwner("inside"), makeOwner("closed"), makeOwner("processing"), makeOwner("no-nickname")})
	if err != nil || len(labels) != 2 || labels[makeOwner("inside")].Nickname != "Ming %_" || labels[makeOwner("no-nickname")].ShortID != "f0000000" {
		t.Fatalf("principal enrichment mishandled account states or duplicates: labels=%v err=%v", len(labels), err)
	}
}
