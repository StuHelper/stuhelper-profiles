package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) ReplayUpdate(ctx context.Context, who p.Principal, key string, in p.Update, now time.Time) (p.Profile, bool, error) {
	row, err := db.New(r.avatarDB(ctx)).GetProfileRequestSince(ctx, db.GetProfileRequestSinceParams{
		Issuer:    who.Issuer,
		Subject:   who.Subject,
		Key:       key,
		CreatedAt: pgTime(now.Add(-24 * time.Hour)),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return p.Profile{}, false, nil
	}
	if err != nil {
		return p.Profile{}, false, p.ErrUnavailable
	}
	current, ce := r.Get(ctx, who)
	if ce != nil {
		return current, true, ce
	}
	if row.Digest != in.RequestDigest() {
		return current, true, p.ErrConflict
	}
	var out p.Profile
	if json.Unmarshal(row.Result, &out) != nil {
		return out, true, p.ErrUnavailable
	}
	return out, true, nil
}

func (r *Repository) PendingAvatarReleaseOwners(ctx context.Context, after p.Principal, limit int) ([]p.Principal, error) {
	if (after != (p.Principal{}) && !after.Valid()) || limit < 1 || limit > 100 {
		return nil, p.ErrInput
	}
	rows, err := db.New(r.Pool).PendingAvatarReleaseOwners(ctx, db.PendingAvatarReleaseOwnersParams{
		Column1: after.Issuer,
		Column2: after.Subject,
		Limit:   int32(limit),
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	var owners []p.Principal
	for _, row := range rows {
		owner := p.Principal{Issuer: row.Issuer, Subject: row.Subject}
		if !owner.Valid() {
			return nil, p.ErrUnavailable
		}
		owners = append(owners, owner)
	}
	return owners, nil
}

func (r *Repository) PendingAvatarReleases(ctx context.Context, who p.Principal) ([]p.AvatarRelease, error) {
	rows, err := db.New(r.avatarDB(ctx)).PendingAvatarReleases(ctx, db.PendingAvatarReleasesParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	var out []p.AvatarRelease
	for _, row := range rows {
		out = append(out, p.AvatarRelease{ProfileID: row.ProfileID, VersionID: row.VersionID})
	}
	return out, nil
}

func (r *Repository) ClosureAvatarReleases(ctx context.Context, who p.Principal) ([]p.AvatarRelease, error) {
	pending, err := r.PendingAvatarReleases(ctx, who)
	if err != nil {
		return nil, err
	}
	row, err := db.New(r.avatarDB(ctx)).GetProfileAvatarVersions(ctx, db.GetProfileAvatarVersionsParams{
		Issuer:  who.Issuer,
		Subject: who.Subject,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return pending, nil
	}
	if err != nil {
		return nil, p.ErrUnavailable
	}
	for _, version := range []string{row.AvatarVersionID, row.AvatarPendingVersionID} {
		if version == "" {
			continue
		}
		seen := false
		for _, item := range pending {
			if item.VersionID == version {
				seen = true
				break
			}
		}
		if !seen {
			pending = append(pending, p.AvatarRelease{ProfileID: row.PublicID, VersionID: version})
		}
	}
	return pending, nil
}

func (r *Repository) ConfirmAvatarReleased(ctx context.Context, who p.Principal, versionID string) error {
	if err := db.New(r.avatarDB(ctx)).DeleteAvatarRelease(ctx, db.DeleteAvatarReleaseParams{
		Issuer:    who.Issuer,
		Subject:   who.Subject,
		VersionID: versionID,
	}); err != nil {
		return p.ErrUnavailable
	}
	return nil
}

func (r *Repository) QueueAvatarRelease(ctx context.Context, who p.Principal, profileID, versionID string) (bool, error) {
	n, err := db.New(r.avatarDB(ctx)).InsertAvatarRelease(ctx, db.InsertAvatarReleaseParams{
		Issuer:    who.Issuer,
		Subject:   who.Subject,
		ProfileID: profileID,
		VersionID: versionID,
	})
	if err != nil {
		return false, p.ErrUnavailable
	}
	return n != 0, nil
}
