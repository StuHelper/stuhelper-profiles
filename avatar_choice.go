package profiles

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
)

type QQAdoption struct {
	OfferToken  string `json:"offer_token"`
	UseNickname bool   `json:"use_nickname"`
	UseAvatar   bool   `json:"use_avatar"`
	Revision    int64  `json:"revision"`
}

type AvatarChange struct {
	AvatarVersionID string `json:"avatar_version_id"`
	Revision        int64  `json:"revision"`
}

type QQProfileOffer struct {
	Nickname          string
	AvatarContentType string
	Avatar            []byte
}

type QQProfileOffers interface {
	ResolveQQOffer(ctx context.Context, actor Principal, sessionBinding, token string, nickname, avatar bool) (QQProfileOffer, error)
}

type QQAvatarUploads interface {
	SubmitQQAvatar(ctx context.Context, actor Principal, key, contentType string, data []byte) (string, error)
}

type AvatarCandidateState string

const (
	AvatarCandidatePending  AvatarCandidateState = "pending"
	AvatarCandidateReady    AvatarCandidateState = "ready"
	AvatarCandidateRejected AvatarCandidateState = "rejected"
)

type AvatarCandidateStatus interface {
	AvatarCandidateStatus(ctx context.Context, actor Principal, versionID string) (AvatarCandidateState, error)
}

// AvatarChoice is private selection state. VersionID is only present while pending.
type AvatarChoice struct {
	VersionID string
	State     string
}

type avatarChoicesRepository interface {
	AvatarRepository
	PendingAvatarChoices(ctx context.Context, after Principal, limit int) ([]Principal, error)
	PendingAvatarChoice(ctx context.Context, actor Principal) (string, error)
}

func (in Update) UpdatesNickname() bool { return !in.preserveNickname }

func (in Update) AvatarChoiceChange() (AvatarChoice, bool) {
	if in.avatarChoice != nil {
		return *in.avatarChoice, true
	}
	return AvatarChoice{}, in.AvatarVersionID != nil
}

func (in Update) PendingAvatarMatch() string { return in.pendingMatch }

func (in Update) RequestDigest() string {
	if in.requestDigest != "" {
		return in.requestDigest
	}
	return profileDigest(in)
}

func profileDigest(input any) string {
	body, _ := json.Marshal(input)
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// Avatar-only changes and QQ adoption use distinct request digests so one
// idempotency key cannot be reused for a different profile mutation.
func profileMutationDigest(operation string, input any) string {
	return profileDigest(struct {
		Operation string
		Input     any
	}{operation, input})
}

func validProfileMutation(actor Principal, key string, revision int64) bool {
	return actor.Valid() && validIdempotencyKey(key) && revision >= 1 && revision <= 9007199254740991
}

func (s *Service) AdoptQQProfile(ctx context.Context, actor Principal, sessionBinding, key string, request QQAdoption) (Profile, error) {
	if !validProfileMutation(actor, key, request.Revision) || !validIdempotencyKey(sessionBinding) ||
		len(request.OfferToken) == 0 || len(request.OfferToken) > 2048 || (!request.UseNickname && !request.UseAvatar) {
		return Profile{}, ErrInput
	}
	in := Update{
		Revision: request.Revision, preserveNickname: !request.UseNickname,
		requestDigest: profileMutationDigest("qq-adoption", struct {
			Session string
			Request QQAdoption
		}{sessionBinding, request}),
	}
	return s.withProfileChoice(ctx, actor, key, in, func(locked context.Context, repo AvatarRepository, current Profile, update Update) (Profile, error) {
		if s.QQOffers == nil {
			return Profile{}, ErrUnavailable
		}
		call, cancel := context.WithTimeout(locked, 3*time.Second)
		offer, err := s.QQOffers.ResolveQQOffer(call, actor, sessionBinding, request.OfferToken, request.UseNickname, request.UseAvatar)
		cancel()
		if err != nil {
			return Profile{}, err
		}
		if request.UseNickname {
			if err := ValidateNickname(offer.Nickname); err != nil {
				return Profile{}, err
			}
			update.Nickname = offer.Nickname
			if err := s.applyNicknamePolicy(locked, actor, current, &update, true); err != nil {
				return Profile{}, err
			}
		}
		if request.UseAvatar {
			choice := AvatarChoice{State: "failed"}
			if s.QQAvatarUploads != nil && s.AvatarMedia != nil && s.AvatarCandidates != nil &&
				len(offer.Avatar) > 0 && offer.AvatarContentType != "" {
				call, cancel := context.WithTimeout(locked, 4*time.Second)
				version, err := s.QQAvatarUploads.SubmitQQAvatar(call, actor, update.requestDigest, offer.AvatarContentType, offer.Avatar)
				cancel()
				if err == nil && ValidAvatarVersionID(version) {
					choice = AvatarChoice{VersionID: version, State: string(AvatarCandidatePending)}
				}
			}
			update.avatarChoice = &choice
		}
		return s.saveUpdate(locked, actor, key, update)
	})
}

func (s *Service) ChangeAvatar(ctx context.Context, actor Principal, key string, request AvatarChange) (Profile, error) {
	if !validProfileMutation(actor, key, request.Revision) || (request.AvatarVersionID != "" && !ValidAvatarVersionID(request.AvatarVersionID)) {
		return Profile{}, ErrInput
	}
	in := Update{Revision: request.Revision, preserveNickname: true, requestDigest: profileMutationDigest("avatar-choice", request)}
	return s.withProfileChoice(ctx, actor, key, in, func(locked context.Context, repo AvatarRepository, current Profile, update Update) (Profile, error) {
		if request.AvatarVersionID == "" || request.AvatarVersionID == current.AvatarVersionID {
			update.AvatarVersionID = &request.AvatarVersionID
			return s.applyAvatarUpdate(locked, repo, actor, key, update)
		}
		state, err := s.avatarChoiceStatus(locked, actor, request.AvatarVersionID)
		if err != nil {
			return Profile{}, err
		}
		switch state {
		case AvatarCandidateReady:
			update.AvatarVersionID = &request.AvatarVersionID
			return s.applyAvatarUpdate(locked, repo, actor, key, update)
		case AvatarCandidatePending:
			update.avatarChoice = &AvatarChoice{VersionID: request.AvatarVersionID, State: string(AvatarCandidatePending)}
			return s.saveUpdate(locked, actor, key, update)
		default:
			return Profile{}, ErrInput
		}
	})
}

func (s *Service) avatarChoiceStatus(ctx context.Context, actor Principal, versionID string) (AvatarCandidateState, error) {
	if s.AvatarMedia == nil || s.AvatarCandidates == nil {
		return "", ErrUnavailable
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	state, err := s.AvatarCandidates.AvatarCandidateStatus(call, actor, versionID)
	return state, avatarError(err)
}

func (s *Service) withProfileChoice(ctx context.Context, actor Principal, key string, in Update, save func(context.Context, AvatarRepository, Profile, Update) (Profile, error)) (Profile, error) {
	repo, ok := s.repo.(AvatarRepository)
	if !ok {
		return Profile{}, ErrUnavailable
	}
	var profile Profile
	err := repo.WithAvatarOwner(ctx, actor, func(locked context.Context) error {
		if replay, hit, err := repo.ReplayUpdate(locked, actor, key, in, s.now()); hit || err != nil {
			profile = replay
			return err
		}
		if err := s.AccountAccess(locked, actor); err != nil {
			return err
		}
		current, err := s.repo.Get(locked, actor)
		if err != nil {
			return err
		}
		if current.Revision != in.Revision {
			profile = current
			return ErrConflict
		}
		profile, err = save(locked, repo, current, in)
		return err
	})
	return profile, err
}

// FlushPendingAvatarChoices rechecks a bounded page of selected avatars. It
// preserves the current published version while the new version is under review.
func (s *Service) FlushPendingAvatarChoices(ctx context.Context, after Principal, limit int) (Principal, error) {
	if (after != (Principal{}) && !after.Valid()) || limit < 1 || limit > 100 {
		return after, ErrInput
	}
	repo, ok := s.repo.(avatarChoicesRepository)
	if !ok || s.AvatarMedia == nil || s.AvatarCandidates == nil {
		return after, ErrUnavailable
	}
	call, cancel := context.WithTimeout(ctx, 3*time.Second)
	owners, err := repo.PendingAvatarChoices(call, after, limit)
	cancel()
	if err != nil {
		return after, err
	}
	next := after
	for _, owner := range owners {
		if ctx.Err() != nil {
			return next, errors.Join(err, ctx.Err())
		}
		next = owner
		err = errors.Join(err, repo.WithAvatarOwner(ctx, owner, func(locked context.Context) error {
			return s.flushAvatarChoice(locked, repo, owner)
		}))
	}
	if len(owners) < limit {
		next = Principal{}
	}
	return next, err
}

func (s *Service) flushAvatarChoice(ctx context.Context, repo avatarChoicesRepository, actor Principal) error {
	version, err := repo.PendingAvatarChoice(ctx, actor)
	if err != nil || version == "" {
		return err
	}
	state, err := s.avatarChoiceStatus(ctx, actor, version)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
		state, err = AvatarCandidateRejected, nil
	}
	if err != nil || state == AvatarCandidatePending {
		return err
	}
	in := Update{preserveNickname: true, pendingMatch: version}
	key := "avatar-worker-" + rand.Text()
	switch state {
	case AvatarCandidateReady:
		in.AvatarVersionID = &version
		_, err = s.applyAvatarUpdate(ctx, repo, actor, key, in)
	case AvatarCandidateRejected:
		in.avatarChoice = &AvatarChoice{State: string(AvatarCandidateRejected)}
		_, err = s.saveUpdate(ctx, actor, key, in)
	default:
		return ErrUnavailable
	}
	if errors.Is(err, ErrClosed) || errors.Is(err, ErrConflict) {
		return nil
	}
	return err
}
