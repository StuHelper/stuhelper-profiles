package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

func (s *Service) Query(ctx context.Context, p Principal, q Query) ([]Record, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if e := informationInput(q, 100); e != nil {
		return nil, e
	}
	target, ok := informationAccount(q.Value)
	if q.Kind != "account" || !ok {
		return nil, ErrInput
	}
	if len(q.Expand) > 0 {
		return nil, ErrInput
	}
	if e := s.informationAuthorize(ctx, p, "information-query", q.Scope, ""); e != nil {
		return nil, e
	}
	if e := s.informationAuthorize(ctx, p, "information-query", q.Scope, q.Value); errors.Is(e, ErrForbidden) {
		return []Record{}, nil
	} else if e != nil {
		return nil, e
	}
	repo, ok := s.repo.(interface {
		InformationProfile(context.Context, Principal) (Profile, string, time.Time, error)
	})
	if !ok {
		return nil, ErrUnavailable
	}
	profile, accountState, changedAt, err := repo.InformationProfile(ctx, target)
	if errors.Is(err, ErrNotFound) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	if profile.ID <= q.After {
		return []Record{}, nil
	}
	visibility, _ := json.Marshal(profile.Visibility)
	consent, _ := json.Marshal(profile.GroupCardConsent)
	scope := q.Scope
	scope.Module = "profiles"
	out := []Record{{
		ID:        profile.ID,
		Subject:   q.Value,
		Scope:     scope,
		Source:    "profiles",
		Current:   accountState == "active",
		ChangedAt: changedAt,
		Fields: []Field{
			{Name: "nickname", Category: "business", Value: profile.Nickname},
			{Name: "avatar_version_id", Category: "business", Value: profile.AvatarVersionID},
			{Name: "bio", Category: "business", Value: profile.Bio},
			{Name: "visibility", Category: "business", Value: string(visibility)},
			{Name: "group_card_consent", Category: "business", Value: string(consent)},
		},
	}}
	return filterInformationFields(q, out)
}
