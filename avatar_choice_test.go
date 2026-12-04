package profiles_test

import (
	"context"
	"errors"
	"testing"

	p "github.com/StuHelper/stuhelper-profiles"
)

type profileOfferFake struct {
	calls int
	offer p.QQProfileOffer
	err   error
}

func (f *profileOfferFake) ResolveQQOffer(_ context.Context, _ p.Principal, _, _ string, nickname, avatar bool) (p.QQProfileOffer, error) {
	f.calls++
	result := f.offer
	if !nickname {
		result.Nickname = ""
	}
	if !avatar {
		result.Avatar = nil
		result.AvatarContentType = ""
	}
	return result, f.err
}

type avatarIntakeFake struct {
	calls int
	id    string
	err   error
}

func (f *avatarIntakeFake) SubmitQQAvatar(_ context.Context, _ p.Principal, _, _ string, _ []byte) (string, error) {
	f.calls++
	return f.id, f.err
}

type avatarCandidateFake struct {
	states map[string]p.AvatarCandidateState
}

func (f *avatarCandidateFake) AvatarCandidateStatus(_ context.Context, _ p.Principal, version string) (p.AvatarCandidateState, error) {
	state, ok := f.states[version]
	if !ok {
		return "", p.ErrForbidden
	}
	return state, nil
}

func TestQQProfileSelectionReplaysAndAppliesNicknameDespiteAvatarFailure(t *testing.T) {
	ctx := context.Background()
	service, _ := p.New(avatarRepository(t))
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	start, err := service.Ensure(ctx, alice, "Alice")
	if err != nil {
		t.Fatal(err)
	}
	offers := &profileOfferFake{offer: p.QQProfileOffer{
		Nickname: "新昵称", AvatarContentType: "image/png", Avatar: []byte("synthetic avatar"),
	}}
	intake := &avatarIntakeFake{err: p.ErrUnavailable}
	service.QQOffers = offers
	service.QQAvatarUploads = intake
	service.AvatarMedia = newRaceAvatarMedia(alice)
	service.AvatarCandidates = &avatarCandidateFake{}
	in := p.QQAdoption{OfferToken: "synthetic-grant", UseNickname: true, UseAvatar: true, Revision: start.Revision}
	const session = "synthetic-session"
	saved, err := service.AdoptQQProfile(ctx, alice, session, "take", in)
	if err != nil || saved.Nickname != "新昵称" || saved.AvatarSubmissionState != "failed" || saved.AvatarVersionID != "" {
		t.Fatalf("partial submission: %+v, %v", saved, err)
	}
	offers.err = p.ErrNotFound
	replay, err := service.AdoptQQProfile(ctx, alice, session, "take", in)
	if err != nil || replay != saved || offers.calls != 1 || intake.calls != 1 {
		t.Fatalf("same-key replay contacted an expired offer: %+v, %v (offer %d, intake %d)", replay, err, offers.calls, intake.calls)
	}
	if _, err := service.AdoptQQProfile(ctx, alice, "other-session", "take", in); !errors.Is(err, p.ErrConflict) {
		t.Fatalf("different session replay matched original receipt: %v", err)
	}
	in.UseAvatar = false
	if _, err := service.AdoptQQProfile(ctx, alice, session, "take", in); !errors.Is(err, p.ErrConflict) {
		t.Fatalf("changed selection reused receipt: %v", err)
	}
	if _, err := service.AdoptQQProfile(ctx, alice, session, "stale", in); !errors.Is(err, p.ErrConflict) || offers.calls != 1 {
		t.Fatalf("stale revision fetched provider offer: %v (%d calls)", err, offers.calls)
	}
	in.Revision = saved.Revision
	if _, err := service.AdoptQQProfile(ctx, alice, session, "expired", in); !errors.Is(err, p.ErrNotFound) {
		t.Fatalf("expired offer returned %v", err)
	}
	current, err := service.Get(ctx, alice)
	if err != nil || current != saved {
		t.Fatalf("invalid offer mutated profile: %+v, %v", current, err)
	}
}

func TestNewestAvatarChoiceWinsAndAutoActivatesOnlyAfterReady(t *testing.T) {
	ctx := context.Background()
	repo := avatarRepository(t)
	service, _ := p.New(repo)
	alice := p.Principal{Issuer: "https://issuer.invalid", Subject: "alice"}
	start, err := service.Ensure(ctx, alice, "")
	if err != nil {
		t.Fatal(err)
	}
	first, newest, rejected := "first", "newest", "rejected"
	media := newRaceAvatarMedia(alice)
	media.readyByOwner[first] = alice
	media.readyByOwner[newest] = alice
	media.readyByOwner[rejected] = alice
	candidates := &avatarCandidateFake{states: map[string]p.AvatarCandidateState{
		first: p.AvatarCandidatePending, newest: p.AvatarCandidatePending, rejected: p.AvatarCandidateRejected,
	}}
	service.AvatarMedia = media
	service.AvatarCandidates = candidates
	service.QQOffers = &profileOfferFake{offer: p.QQProfileOffer{AvatarContentType: "image/png", Avatar: []byte("synthetic avatar")}}
	service.QQAvatarUploads = &avatarIntakeFake{id: first}
	firstChoice, err := service.AdoptQQProfile(ctx, alice, "session", "take-avatar", p.QQAdoption{OfferToken: "grant", UseAvatar: true, Revision: start.Revision})
	if err != nil || !firstChoice.NicknameRequired || firstChoice.Nickname != "" || firstChoice.AvatarVersionID != "" || firstChoice.AvatarSubmissionState != "pending" {
		t.Fatalf("existing validation blocked avatar-only choice on incomplete profile: %+v, %v", firstChoice, err)
	}
	public, err := service.PublicAvatar(ctx, firstChoice.ID)
	if public != "" || !errors.Is(err, p.ErrNotFound) {
		t.Fatalf("unpublished pending avatar exposed: %q, %v", public, err)
	}
	next, err := service.ChangeAvatar(ctx, alice, "replace-before-review", p.AvatarChange{AvatarVersionID: newest, Revision: firstChoice.Revision})
	if err != nil || next.AvatarSubmissionState != "pending" || next.AvatarVersionID != "" {
		t.Fatalf("new choice: %+v, %v", next, err)
	}
	renamed, err := service.Save(ctx, alice, "complete-nickname", next.Revision, "Manual name")
	if err != nil || renamed.AvatarSubmissionState != "pending" {
		t.Fatalf("nickname-only edit cancelled avatar choice: %+v, %v", renamed, err)
	}

	restarted, _ := p.New(repo)
	restarted.AvatarMedia, restarted.AvatarCandidates = media, candidates
	candidates.states[first] = p.AvatarCandidateReady
	if _, err := restarted.FlushPendingAvatarChoices(ctx, p.Principal{}, 10); err != nil {
		t.Fatal(err)
	}
	waiting, err := restarted.Get(ctx, alice)
	if err != nil || waiting.AvatarVersionID != "" || waiting.AvatarSubmissionState != "pending" {
		t.Fatalf("superseded media became public: %+v, %v", waiting, err)
	}
	candidates.states[newest] = p.AvatarCandidateReady
	if _, err := restarted.FlushPendingAvatarChoices(ctx, p.Principal{}, 10); err != nil {
		t.Fatal(err)
	}
	ready, err := restarted.Get(ctx, alice)
	if err != nil || ready.AvatarVersionID != newest || ready.AvatarSubmissionState != "" || ready.Nickname != "Manual name" {
		t.Fatalf("ready choice didn't activate once: %+v, %v", ready, err)
	}
	if media.activated[ready.ID+":"+first] != 0 || media.activated[ready.ID+":"+newest] != 1 {
		t.Fatalf("wrong version activated: %v", media.activated)
	}
	if _, err := restarted.ChangeAvatar(ctx, alice, "reject-before-choice", p.AvatarChange{AvatarVersionID: rejected, Revision: ready.Revision}); !errors.Is(err, p.ErrInput) {
		t.Fatalf("already rejected media accepted: %v", err)
	}
	removed, err := restarted.ChangeAvatar(ctx, alice, "remove", p.AvatarChange{Revision: ready.Revision})
	if err != nil || removed.AvatarVersionID != "" || removed.AvatarSubmissionState != "" || removed.Nickname != "Manual name" {
		t.Fatalf("clear did not retain nickname: %+v, %v", removed, err)
	}
	if _, err := restarted.PublicAvatar(ctx, ready.ID); !errors.Is(err, p.ErrNotFound) {
		t.Fatalf("removed avatar remained public: %v", err)
	}
}

func TestAvatarReviewKeepsPreviousImageUntilExplicitRemoval(t *testing.T) {
	ctx := context.Background()
	repo := avatarRepository(t)
	service, _ := p.New(repo)
	actor := p.Principal{Issuer: "https://issuer.invalid", Subject: "owner"}
	first, rejected, cancelled := "active", "under-review", "cancelled-choice"
	media := newRaceAvatarMedia(actor)
	for _, version := range []string{first, rejected, cancelled} {
		media.readyByOwner[version] = actor
	}
	candidates := &avatarCandidateFake{states: map[string]p.AvatarCandidateState{
		first: p.AvatarCandidateReady, rejected: p.AvatarCandidatePending, cancelled: p.AvatarCandidatePending,
	}}
	service.AvatarMedia, service.AvatarCandidates = media, candidates
	start, err := service.Ensure(ctx, actor, "Current")
	if err != nil {
		t.Fatal(err)
	}
	active, err := service.ChangeAvatar(ctx, actor, "first", p.AvatarChange{AvatarVersionID: first, Revision: start.Revision})
	if err != nil || active.AvatarVersionID != first {
		t.Fatal(active, err)
	}
	waiting, err := service.ChangeAvatar(ctx, actor, "waiting", p.AvatarChange{AvatarVersionID: rejected, Revision: active.Revision})
	if err != nil || waiting.AvatarVersionID != first || waiting.AvatarSubmissionState != "pending" {
		t.Fatal(waiting, err)
	}
	if published, err := service.PublicAvatar(ctx, active.ID); err != nil || published != first {
		t.Fatal(published, err)
	}

	candidates.states[rejected] = p.AvatarCandidateRejected
	if _, err = service.FlushPendingAvatarChoices(ctx, p.Principal{}, 10); err != nil {
		t.Fatal(err)
	}
	afterRejection, err := service.Get(ctx, actor)
	if err != nil || afterRejection.AvatarVersionID != first || afterRejection.AvatarSubmissionState != "rejected" {
		t.Fatal(afterRejection, err)
	}
	second, err := service.ChangeAvatar(ctx, actor, "to-cancel", p.AvatarChange{AvatarVersionID: cancelled, Revision: afterRejection.Revision})
	if err != nil || second.AvatarSubmissionState != "pending" {
		t.Fatal(second, err)
	}
	if _, err = service.ChangeAvatar(ctx, actor, "remove-any-choice", p.AvatarChange{Revision: second.Revision}); err != nil {
		t.Fatal(err)
	}
	candidates.states[cancelled] = p.AvatarCandidateReady
	if _, err = service.FlushPendingAvatarChoices(ctx, p.Principal{}, 10); err != nil {
		t.Fatal(err)
	}
	cleared, err := service.Get(ctx, actor)
	if err != nil || cleared.AvatarVersionID != "" || cleared.AvatarSubmissionState != "" || media.activated[active.ID+":"+cancelled] != 0 {
		t.Fatalf("cancelled avatar resurfaced: %+v, %v", cleared, err)
	}
}
