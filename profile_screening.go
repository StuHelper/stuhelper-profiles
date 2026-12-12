package profiles

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

type ScreeningOutcome string

const (
	ScreeningPass   ScreeningOutcome = "pass"
	ScreeningReject ScreeningOutcome = "reject"
	ScreeningRefer  ScreeningOutcome = "refer"
)

const (
	ScreeningManagePermission = "profiles.screening.manage"
	NicknameReviewPermission  = "profiles.nicknames.review"
)

type ProfileScreeningRule struct {
	Enabled   bool             `json:"enabled"`
	LocalRule ScreeningOutcome `json:"local_rule"`
}

type ProfileScreeningSettings struct {
	Revision int64                `json:"revision"`
	Nickname ProfileScreeningRule `json:"nickname"`
	Avatar   ProfileScreeningRule `json:"avatar"`
}

type ProfileScreeningInput struct {
	Owner       Principal
	Kind        string
	Nickname    string
	VersionID   string
	ContentType string
	Size        int64
	Content     func(context.Context) ([]byte, error)
}

type ProfileScreeningEngine interface {
	ScreenProfile(ctx context.Context, input ProfileScreeningInput, rule ScreeningOutcome) (ScreeningOutcome, error)
}

// The current engine returns the configured local rule. When types of
// screening suppliers are added they can consume the same canonical input.
type localProfileScreening struct{}

func (localProfileScreening) ScreenProfile(_ context.Context, _ ProfileScreeningInput, rule ScreeningOutcome) (ScreeningOutcome, error) {
	return rule, nil
}

type ScreeningAuthority interface {
	AuthorizeProfileScreening(ctx context.Context, actor Principal, permission string) error
}

type NicknameReviewItem struct {
	ID          string    `json:"id"`
	ProfileID   string    `json:"profile_id"`
	Nickname    string    `json:"nickname"`
	SubmittedAt time.Time `json:"submitted_at"`
}

type NicknameReviewPage struct {
	Items      []NicknameReviewItem `json:"items"`
	NextCursor string               `json:"next_cursor,omitempty"`
}

type NicknameReviewReceipt struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
}

type NicknameChoice struct {
	ID          string
	Value       string
	State       string
	SubmittedAt time.Time
}

type screeningRepository interface {
	ProfileScreening(ctx context.Context) (ProfileScreeningSettings, error)
	UpdateProfileScreening(ctx context.Context, actor Principal, key string, settings ProfileScreeningSettings, at time.Time) (ProfileScreeningSettings, error)
	EnsureWithNickname(ctx context.Context, actor Principal, name string, proposal NicknameChoice) (Profile, error)
	NicknameReviews(ctx context.Context, after string, limit int) (NicknameReviewPage, error)
	DecideNicknameReview(ctx context.Context, actor Principal, key, reviewID, decision string, at time.Time) (NicknameReviewReceipt, error)
}

func defaultScreeningSettings() ProfileScreeningSettings {
	return ProfileScreeningSettings{
		Revision: 1,
		Nickname: ProfileScreeningRule{LocalRule: ScreeningPass},
		Avatar:   ProfileScreeningRule{LocalRule: ScreeningPass},
	}
}

func validScreeningOutcome(outcome ScreeningOutcome) bool {
	return outcome == ScreeningPass || outcome == ScreeningReject || outcome == ScreeningRefer
}

func (s *Service) screenProfile(ctx context.Context, input ProfileScreeningInput) (ScreeningOutcome, error) {
	settings := defaultScreeningSettings()
	if repo, ok := s.repo.(screeningRepository); ok {
		var err error
		settings, err = repo.ProfileScreening(ctx)
		if err != nil {
			return "", ErrUnavailable
		}
	}
	rule := settings.Nickname
	if input.Kind == "avatar" {
		rule = settings.Avatar
	}
	if !rule.Enabled {
		return ScreeningPass, nil
	}
	if !validScreeningOutcome(rule.LocalRule) {
		return "", ErrUnavailable
	}
	engine := s.ScreeningEngine
	if engine == nil {
		engine = localProfileScreening{}
	}
	result, err := engine.ScreenProfile(ctx, input, rule.LocalRule)
	if err != nil || !validScreeningOutcome(result) {
		return "", ErrUnavailable
	}
	return result, nil
}

// ScreenAvatar checks the same policy used for nickname proposals. Media supplies
// a bounded reader for an owner-verified quarantined object. The current engine
// makes its decision without reading the object.
func (s *Service) ScreenAvatar(ctx context.Context, actor Principal, versionID, contentType string, size int64, content func(context.Context) ([]byte, error)) (ScreeningOutcome, error) {
	if !actor.Valid() || !ValidAvatarVersionID(versionID) || contentType == "" || size < 1 || content == nil {
		return "", ErrInput
	}
	return s.screenProfile(ctx, ProfileScreeningInput{Owner: actor, Kind: "avatar", VersionID: versionID, ContentType: contentType, Size: size, Content: content})
}

func (s *Service) classifyNickname(ctx context.Context, actor Principal, nickname string) (NicknameChoice, error) {
	decision, err := s.screenProfile(ctx, ProfileScreeningInput{Owner: actor, Kind: "nickname", Nickname: nickname})
	if err != nil {
		return NicknameChoice{}, err
	}
	switch decision {
	case ScreeningPass:
		return NicknameChoice{}, nil
	case ScreeningReject:
		return NicknameChoice{State: "rejected"}, nil
	case ScreeningRefer:
		return NicknameChoice{ID: uuid.NewString(), Value: nickname, State: "pending", SubmittedAt: s.now()}, nil
	default:
		return NicknameChoice{}, ErrUnavailable
	}
}

func (s *Service) applyNicknamePolicy(ctx context.Context, actor Principal, current Profile, in *Update, explicit bool) error {
	if in.preserveNickname {
		return nil
	}
	if in.Nickname == current.Nickname {
		in.preserveNickname = true
		if explicit && current.NicknameSubmissionState != "" {
			in.nicknameChoice = &NicknameChoice{}
		}
		return nil
	}
	if err := ValidateNickname(in.Nickname); err != nil {
		return err
	}
	choice, err := s.classifyNickname(ctx, actor, in.Nickname)
	if err != nil {
		return err
	}
	in.nicknameChoice = &choice
	if choice.State != "" {
		in.preserveNickname = true
	}
	return nil
}

func (in Update) NicknameChoiceChange() (NicknameChoice, bool) {
	if in.nicknameChoice == nil {
		return NicknameChoice{}, false
	}
	return *in.nicknameChoice, true
}

func (s *Service) checkScreeningAuthority(ctx context.Context, actor Principal, permission string) (screeningRepository, error) {
	if !actor.Valid() {
		return nil, ErrInput
	}
	if s.ScreeningAuthority == nil {
		return nil, ErrUnavailable
	}
	if err := s.ScreeningAuthority.AuthorizeProfileScreening(ctx, actor, permission); err != nil {
		if errors.Is(err, ErrForbidden) {
			return nil, ErrForbidden
		}
		return nil, ErrUnavailable
	}
	repo, ok := s.repo.(screeningRepository)
	if !ok {
		return nil, ErrUnavailable
	}
	return repo, nil
}

func (s *Service) GetProfileScreening(ctx context.Context, actor Principal) (ProfileScreeningSettings, error) {
	repo, err := s.checkScreeningAuthority(ctx, actor, ScreeningManagePermission)
	if err != nil {
		return ProfileScreeningSettings{}, err
	}
	return repo.ProfileScreening(ctx)
}

func (s *Service) UpdateProfileScreening(ctx context.Context, actor Principal, key string, in ProfileScreeningSettings) (ProfileScreeningSettings, error) {
	repo, err := s.checkScreeningAuthority(ctx, actor, ScreeningManagePermission)
	if err != nil {
		return ProfileScreeningSettings{}, err
	}
	if !validProfileMutation(actor, key, in.Revision) || !validScreeningOutcome(in.Nickname.LocalRule) || !validScreeningOutcome(in.Avatar.LocalRule) {
		return ProfileScreeningSettings{}, ErrInput
	}
	return repo.UpdateProfileScreening(ctx, actor, key, in, s.now())
}

func (s *Service) ListNicknameReviews(ctx context.Context, actor Principal, after string, limit int) (NicknameReviewPage, error) {
	repo, err := s.checkScreeningAuthority(ctx, actor, NicknameReviewPermission)
	if err != nil {
		return NicknameReviewPage{}, err
	}
	if (after != "" && !validUUID(after)) || limit < 1 || limit > 100 {
		return NicknameReviewPage{}, ErrInput
	}
	return repo.NicknameReviews(ctx, after, limit)
}

func (s *Service) DecideNicknameReview(ctx context.Context, actor Principal, key, reviewID, decision string) (NicknameReviewReceipt, error) {
	repo, err := s.checkScreeningAuthority(ctx, actor, NicknameReviewPermission)
	if err != nil {
		return NicknameReviewReceipt{}, err
	}
	if !validIdempotencyKey(key) || !validUUID(reviewID) || (decision != "approve" && decision != "reject") {
		return NicknameReviewReceipt{}, ErrInput
	}
	receipt, err := repo.DecideNicknameReview(ctx, actor, key, reviewID, decision, s.now())
	if err == nil {
		s.purgePublicCache()
	}
	return receipt, err
}
