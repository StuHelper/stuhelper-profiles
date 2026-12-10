package postgres

import (
	"context"

	p "github.com/StuHelper/stuhelper-profiles"
	"github.com/StuHelper/stuhelper-profiles/postgres/internal/db"
)

func (r *Repository) DirectoryPage(ctx context.Context, query, prefix, after string, limit int) ([]p.DirectoryRecord, error) {
	rows, err := db.New(r.Pool).DirectoryPage(ctx, db.DirectoryPageParams{
		Column1: query,
		Column2: prefix,
		Column3: after,
		Limit:   int32(limit),
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	out := make([]p.DirectoryRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, p.DirectoryRecord{
			Owner:    p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			Nickname: row.Nickname,
			PublicID: row.PublicID,
		})
	}
	return out, nil
}

func (r *Repository) DirectoryByPrincipals(ctx context.Context, owners []p.Principal) ([]p.DirectoryRecord, error) {
	issuers := make([]string, len(owners))
	subjects := make([]string, len(owners))
	for i, owner := range owners {
		issuers[i], subjects[i] = owner.Issuer, owner.Subject
	}
	rows, err := db.New(r.Pool).DirectoryByPrincipals(ctx, db.DirectoryByPrincipalsParams{
		Issuers:  issuers,
		Subjects: subjects,
	})
	if err != nil {
		return nil, p.ErrUnavailable
	}
	out := make([]p.DirectoryRecord, 0, len(rows))
	for _, row := range rows {
		out = append(out, p.DirectoryRecord{
			Owner:    p.Principal{Issuer: row.Issuer, Subject: row.Subject},
			Nickname: row.Nickname,
			PublicID: row.PublicID,
		})
	}
	return out, nil
}
