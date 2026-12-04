package postgres

import (
	"context"
	"database/sql"

	p "github.com/StuHelper/stuhelper-profiles"
)

func (r *Repository) DirectoryPage(ctx context.Context, query, prefix, after string, limit int) ([]p.DirectoryRecord, error) {
	rows, err := r.DB.QueryContext(ctx, `
		SELECT issuer, subject, nickname, public_id
		FROM profiles.profiles
		WHERE account_state='active' AND public_id > $3
		  AND (strpos(casefold(nickname COLLATE pg_catalog.pg_unicode_fast), casefold($1::text COLLATE pg_catalog.pg_unicode_fast)) > 0
		       OR ($2 <> '' AND public_id LIKE $2 || '%'))
		ORDER BY public_id LIMIT $4`, query, prefix, after, limit)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	return scanDirectoryRows(rows)
}

func (r *Repository) DirectoryByPrincipals(ctx context.Context, owners []p.Principal) ([]p.DirectoryRecord, error) {
	issuers := make([]string, len(owners))
	subjects := make([]string, len(owners))
	for i, owner := range owners {
		issuers[i], subjects[i] = owner.Issuer, owner.Subject
	}
	rows, err := r.DB.QueryContext(ctx, `
		SELECT p.issuer, p.subject, p.nickname, p.public_id
		FROM unnest($1::text[], $2::text[]) AS requested(issuer, subject)
		JOIN profiles.profiles p USING (issuer, subject)
		WHERE p.account_state='active'`, issuers, subjects)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	return scanDirectoryRows(rows)
}

func scanDirectoryRows(rows *sql.Rows) ([]p.DirectoryRecord, error) {
	defer rows.Close()
	out := []p.DirectoryRecord{}
	for rows.Next() {
		var record p.DirectoryRecord
		if err := rows.Scan(&record.Owner.Issuer, &record.Owner.Subject, &record.Nickname, &record.PublicID); err != nil {
			return nil, p.ErrUnavailable
		}
		out = append(out, record)
	}
	if rows.Err() != nil {
		return nil, p.ErrUnavailable
	}
	return out, nil
}
