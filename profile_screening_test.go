package profiles_test

import (
	"context"
	"errors"
	"testing"

	p "github.com/StuHelper/stuhelper-profiles"
)

type profileReviewGate struct{}

func (profileReviewGate) AuthorizeProfileScreening(_ context.Context, actor p.Principal, permission string) error {
	if actor.Subject == "staff" && (permission == p.ScreeningManagePermission || permission == p.NicknameReviewPermission) {
		return nil
	}
	return p.ErrForbidden
}

func TestProfileScreeningSettingsAndSharedLocalPolicy(t *testing.T) {
	ctx := context.Background()
	repo := avatarRepository(t)
	s, _ := p.New(repo)
	s.ScreeningAuthority = profileReviewGate{}
	staff := p.Principal{Issuer: "https://issuer.invalid", Subject: "staff"}
	member := p.Principal{Issuer: staff.Issuer, Subject: "student"}

	if _, err := s.GetProfileScreening(ctx, member); !errors.Is(err, p.ErrForbidden) {
		t.Fatalf("member read screening config: %v", err)
	}
	settings, err := s.GetProfileScreening(ctx, staff)
	if err != nil || settings.Revision != 1 || settings.Nickname.Enabled || settings.Avatar.Enabled {
		t.Fatal(settings, err)
	}
	noImageRead := func(context.Context) ([]byte, error) {
		t.Fatal("local rule read image bytes")
		return nil, nil
	}
	if out, err := s.ScreenAvatar(ctx, member, "avatar", "image/png", 20, noImageRead); err != nil || out != p.ScreeningPass {
		t.Fatal(out, err)
	}

	settings.Avatar = p.ProfileScreeningRule{Enabled: true, LocalRule: p.ScreeningReject}
	settings.Nickname = p.ProfileScreeningRule{Enabled: true, LocalRule: p.ScreeningRefer}
	configured, err := s.UpdateProfileScreening(ctx, staff, "screen-rules", settings)
	if err != nil || configured.Revision != 2 {
		t.Fatal(configured, err)
	}
	replay, err := s.UpdateProfileScreening(ctx, staff, "screen-rules", settings)
	if err != nil || replay != configured {
		t.Fatal(replay, err)
	}
	if _, err := s.UpdateProfileScreening(ctx, staff, "stale-config", settings); !errors.Is(err, p.ErrConflict) {
		t.Fatalf("stale admin edit changed rule: %v", err)
	}
	if out, err := s.ScreenAvatar(ctx, member, "avatar", "image/png", 20, noImageRead); err != nil || out != p.ScreeningReject {
		t.Fatal(out, err)
	}
	if _, err := s.ListNicknameReviews(ctx, member, "", 50); !errors.Is(err, p.ErrForbidden) {
		t.Fatalf("member read moderator queue: %v", err)
	}

	first, err := s.Ensure(ctx, member, "初次昵称")
	if err != nil || first.Nickname != "" || !first.NicknameRequired || first.NicknameSubmissionState != "pending" {
		t.Fatalf("onboarding bypassed review: %+v, %v", first, err)
	}
	reentered, err := s.Ensure(ctx, member, "另一个自动名称")
	if err != nil || reentered != first {
		t.Fatalf("ordinary login replaced a pending proposal: %+v, %v", reentered, err)
	}
	if _, err := s.Public(ctx, first.ID); !errors.Is(err, p.ErrNotFound) {
		t.Fatalf("pending initial nickname published: %v", err)
	}
	page, err := s.ListNicknameReviews(ctx, staff, "", 1)
	if err != nil || len(page.Items) != 1 || page.Items[0].Nickname != "初次昵称" {
		t.Fatalf("pending nickname absent: %+v, %v", page, err)
	}
	bio := "New bio"
	preferences, err := s.Update(ctx, member, "save-preferences", p.Update{Revision: first.Revision, Nickname: "", Bio: &bio})
	if err != nil || preferences.NicknameSubmissionState != "pending" || preferences.Bio != bio || !preferences.NicknameRequired {
		t.Fatalf("preference save changed pending nickname: %+v, %v", preferences, err)
	}

	second, err := s.Save(ctx, member, "newer-proposal", preferences.Revision, "较新昵称")
	if err != nil || second.NicknameSubmissionState != "pending" {
		t.Fatalf("newer proposal failed: %+v, %v", second, err)
	}
	if _, err := s.DecideNicknameReview(ctx, staff, "old-review", page.Items[0].ID, "approve"); !errors.Is(err, p.ErrConflict) {
		t.Fatalf("superseded proposal was approved: %v", err)
	}
	newQueue, err := s.ListNicknameReviews(ctx, staff, "", 50)
	if err != nil || len(newQueue.Items) != 1 || newQueue.Items[0].Nickname != "较新昵称" {
		t.Fatal(newQueue, err)
	}
	id := newQueue.Items[0].ID
	receipt, err := s.DecideNicknameReview(ctx, staff, "approve-new", id, "approve")
	if err != nil || receipt.ID != id || receipt.Decision != "approve" {
		t.Fatal(receipt, err)
	}
	reviewReplay, err := s.DecideNicknameReview(ctx, staff, "approve-new", id, "approve")
	if err != nil || reviewReplay != receipt {
		t.Fatal(reviewReplay, err)
	}
	if _, err := s.DecideNicknameReview(ctx, staff, "approve-new", id, "reject"); !errors.Is(err, p.ErrConflict) {
		t.Fatalf("changed review reused receipt: %v", err)
	}
	published, err := s.Public(ctx, first.ID)
	if err != nil || published.Nickname != "较新昵称" || published.Bio != bio {
		t.Fatal(published, err)
	}

	current, err := s.Get(ctx, member)
	if err != nil {
		t.Fatal(err)
	}
	oldProposal, err := s.Save(ctx, member, "old-alternative-nickname", current.Revision, "此前候选")
	if err != nil || oldProposal.NicknameSubmissionState != "pending" {
		t.Fatal(oldProposal, err)
	}
	s.QQOffers = &profileOfferFake{offer: p.QQProfileOffer{Nickname: current.Nickname}}
	same, err := s.AdoptQQProfile(ctx, member, "current-session", "keep-current-qq", p.QQAdoption{OfferToken: "offer", UseNickname: true, Revision: oldProposal.Revision})
	if err != nil || same.Nickname != current.Nickname || same.NicknameSubmissionState != "" {
		t.Fatalf("explicit QQ choice did not supersede pending alternative: %+v, %v", same, err)
	}
	queue, err := s.ListNicknameReviews(ctx, staff, "", 50)
	if err != nil || len(queue.Items) != 0 {
		t.Fatal(queue, err)
	}

	configured.Nickname.LocalRule = p.ScreeningReject
	if _, err := s.UpdateProfileScreening(ctx, staff, "reject-nickname", configured); err != nil {
		t.Fatal(err)
	}
	s.QQOffers = &profileOfferFake{offer: p.QQProfileOffer{Nickname: "新QQ昵称"}}
	current, _ = s.Get(ctx, member)
	adopted, err := s.AdoptQQProfile(ctx, member, "current-session", "reject-qq", p.QQAdoption{OfferToken: "offer", UseNickname: true, Revision: current.Revision})
	if err != nil || adopted.Nickname != "较新昵称" || adopted.NicknameSubmissionState != "rejected" {
		t.Fatalf("QQ path bypassed nickname screen: %+v, %v", adopted, err)
	}
}
