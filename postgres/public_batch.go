package postgres

import (
	"context"
	"errors"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (r *Repository) PublicRevision(ctx context.Context, publicID string) (int64, error) {
	rev, err := db.New(r.Pool).GetPublicProfileRevision(ctx, publicID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, p.ErrNotFound
	}
	if err != nil {
		return 0, p.ErrUnavailable
	}
	return rev, nil
}

func (r *Repository) PublicRevisionsByIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	out := make(map[string]int64, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.New(r.Pool).ListPublicProfileRevisions(ctx, ids)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	for _, row := range rows {
		out[row.PublicID] = row.Revision
	}
	return out, nil
}

func (r *Repository) PublicByPrincipals(ctx context.Context, owners []p.Principal) ([]p.PublicRecord, error) {
	if len(owners) == 0 {
		return []p.PublicRecord{}, nil
	}
	issuers := make([]string, len(owners))
	subjects := make([]string, len(owners))
	for i, o := range owners {
		issuers[i] = o.Issuer
		subjects[i] = o.Subject
	}
	rows, err := db.New(r.Pool).PublicByPrincipals(ctx, db.PublicByPrincipalsParams{
		Issuers:  issuers,
		Subjects: subjects,
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	out := make([]p.PublicRecord, 0, len(rows))
	for _, row := range rows {
		v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
		if err != nil {
			return nil, err
		}
		out = append(out, p.PublicRecord{
			Owner:   p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			Profile: v,
		})
	}
	return out, nil
}

func (r *Repository) PublicByIDs(ctx context.Context, ids []string) ([]p.PublicRecord, error) {
	if len(ids) == 0 {
		return []p.PublicRecord{}, nil
	}
	rows, err := db.New(r.Pool).PublicByIDs(ctx, ids)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	out := make([]p.PublicRecord, 0, len(rows))
	for _, row := range rows {
		v, err := decodeProfileFields(row.PublicID, row.Nickname, row.Revision, row.Bio, row.Visibility, row.GroupCardConsent, row.AvatarVersionID)
		if err != nil {
			return nil, err
		}
		out = append(out, p.PublicRecord{
			Owner:   p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			Profile: v,
		})
	}
	return out, nil
}

func (r *Repository) ReviewAuthors(ctx context.Context, owners []p.Principal) (map[p.Principal]p.ReviewAuthor, error) {
	out := make(map[p.Principal]p.ReviewAuthor, len(owners))
	if len(owners) == 0 {
		return out, nil
	}
	issuers, subjects := make([]string, len(owners)), make([]string, len(owners))
	for i, o := range owners {
		issuers[i], subjects[i] = o.Issuer, o.Subject
	}
	rows, err := db.New(r.Pool).ReviewAuthors(ctx, db.ReviewAuthorsParams{
		Issuers:  issuers,
		Subjects: subjects,
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	for _, row := range rows {
		out[p.Principal{Issuer: row.Issuer, Subject: row.Subject}] = p.ReviewAuthor{
			Nickname:   row.Nickname,
			Revision:   row.Revision,
			Department: row.Department,
			Closed:     row.Closed,
		}
	}
	return out, nil
}
