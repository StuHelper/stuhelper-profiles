package postgres

import (
	"context"
	"encoding/json"
	p "github.com/StuHelper/stuhelper-profiles"
)

func scanPublicRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]p.PublicRecord, error) {
	var out []p.PublicRecord
	for rows.Next() {
		var rec p.PublicRecord
		var raw, consent []byte
		v := &rec.Profile
		if e := rows.Scan(&rec.Owner.Issuer, &rec.Owner.Subject, &v.ID, &v.Nickname, &v.Revision, &v.Bio, &raw, &consent, &v.AvatarVersionID); e != nil {
			return nil, p.ErrUnavailable
		}
		if json.Unmarshal(raw, &v.Visibility) != nil || json.Unmarshal(consent, &v.GroupCardConsent) != nil {
			return nil, p.ErrUnavailable
		}
		v.NicknameRequired = v.Nickname == ""
		out = append(out, rec)
	}
	if rows.Err() != nil {
		return nil, p.ErrUnavailable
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
	rows, e := r.DB.QueryContext(ctx, `SELECT p.issuer,p.subject,`+columns+` FROM unnest($1::text[],$2::text[]) AS u(issuer,subject) JOIN profiles.profiles p USING(issuer,subject) WHERE p.nickname<>'' AND p.account_state='active'`, issuers, subjects)
	if e != nil {
		return nil, p.ErrUnavailable
	}
	defer rows.Close()
	return scanPublicRows(rows)
}

func (r *Repository) PublicByIDs(ctx context.Context, ids []string) ([]p.PublicRecord, error) {
	if len(ids) == 0 {
		return []p.PublicRecord{}, nil
	}
	rows, e := r.DB.QueryContext(ctx, `SELECT issuer,subject,`+columns+` FROM profiles.profiles WHERE public_id=ANY($1::text[]) AND nickname<>'' AND account_state='active'`, ids)
	if e != nil {
		return nil, p.ErrUnavailable
	}
	defer rows.Close()
	return scanPublicRows(rows)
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
	rows, err := r.DB.QueryContext(ctx, `SELECT p.issuer,p.subject,p.account_state<>'active',
 CASE WHEN p.account_state='active' THEN p.nickname ELSE '' END,
 CASE WHEN p.account_state='active' THEN p.revision ELSE 0 END,
 CASE WHEN p.account_state='active' THEN COALESCE((p.visibility->>'department')::boolean,false) ELSE false END
 FROM unnest($1::text[],$2::text[]) AS u(issuer,subject)
 JOIN profiles.profiles p USING(issuer,subject)`, issuers, subjects)
	if err != nil {
		return nil, p.ErrUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		var owner p.Principal
		var author p.ReviewAuthor
		if err = rows.Scan(&owner.Issuer, &owner.Subject, &author.Closed, &author.Nickname, &author.Revision, &author.Department); err != nil {
			return nil, p.ErrUnavailable
		}
		out[owner] = author
	}
	if rows.Err() != nil {
		return nil, p.ErrUnavailable
	}
	return out, nil
}
