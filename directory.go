package profiles

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DirectoryMatch is the minimal label returned to the authorized host.
type DirectoryMatch struct {
	Owner    Principal
	Nickname string
	ShortID  string
}

// DirectoryRecord is the profile projection used by the directory repository.
type DirectoryRecord struct {
	Owner    Principal
	Nickname string
	PublicID string
}

type directoryRepository interface {
	DirectoryPage(context.Context, string, string, string, int) ([]DirectoryRecord, error)
	DirectoryByPrincipals(context.Context, []Principal) ([]DirectoryRecord, error)
}

// SearchDirectory applies the host's current object scope to every match before
// filling the result page. Has-more counts authorized matches only. The host
// authorizes the lookup operation itself before calling this port.
func (s *Service) SearchDirectory(ctx context.Context, query string, limit int, allowed func(context.Context, Principal) (bool, error)) ([]DirectoryMatch, bool, error) {
	query = strings.TrimSpace(query)
	if query == "" || !utf8.ValidString(query) || utf8.RuneCountInString(query) > 256 ||
		strings.ContainsFunc(query, func(r rune) bool { return unicode.IsControl(r) || isBidiControl(r) }) ||
		limit < 1 || limit > 50 {
		return nil, false, ErrInput
	}
	repo, ok := s.repo.(directoryRepository)
	if !ok || allowed == nil {
		return nil, false, ErrUnavailable
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	const batch = 64
	prefix, after := directoryIDPrefix(query), ""
	out := make([]DirectoryMatch, 0, limit)
	for {
		rows, err := repo.DirectoryPage(ctx, query, prefix, after, batch)
		if err != nil {
			return nil, false, err
		}
		for _, row := range rows {
			if ctx.Err() != nil || !validUUID(row.PublicID) || !row.Owner.Valid() {
				return nil, false, ErrUnavailable
			}
			admitted, err := allowed(ctx, row.Owner)
			if err != nil {
				return nil, false, ErrUnavailable
			}
			if admitted {
				if len(out) == limit {
					return out, true, nil
				}
				out = append(out, row.label())
			}
		}
		if len(rows) < batch {
			return out, false, nil
		}
		after = rows[len(rows)-1].PublicID
	}
}

// DirectoryByPrincipals returns labels for already authorized target accounts.
// It includes active accounts that have yet to choose a nickname.
func (s *Service) DirectoryByPrincipals(ctx context.Context, owners []Principal) (map[Principal]DirectoryMatch, error) {
	unique := make([]Principal, 0, min(len(owners), maxPublicBatchSize))
	seen := make(map[Principal]struct{}, min(len(owners), maxPublicBatchSize))
	for _, owner := range owners {
		if !owner.Valid() {
			return nil, ErrInput
		}
		if _, ok := seen[owner]; !ok {
			seen[owner] = struct{}{}
			unique = append(unique, owner)
			if len(unique) > maxPublicBatchSize {
				return nil, ErrInput
			}
		}
	}
	out := make(map[Principal]DirectoryMatch, len(unique))
	if len(unique) == 0 {
		return out, nil
	}
	repo, ok := s.repo.(directoryRepository)
	if !ok {
		return nil, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	rows, err := repo.DirectoryByPrincipals(ctx, unique)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if _, requested := seen[row.Owner]; !requested || !validUUID(row.PublicID) {
			return nil, ErrUnavailable
		}
		out[row.Owner] = row.label()
	}
	return out, nil
}

func (r DirectoryRecord) label() DirectoryMatch {
	return DirectoryMatch{Owner: r.Owner, Nickname: r.Nickname, ShortID: r.PublicID[:8]}
}

// Accept an unhyphenated hex prefix or the UUID's normal display format.
func directoryIDPrefix(query string) string {
	query = strings.ToLower(query)
	if len(query) > 36 {
		return ""
	}
	compact := strings.ReplaceAll(query, "-", "")
	if len(compact) < 8 || len(compact) > 32 {
		return ""
	}
	var canonical strings.Builder
	for i, ch := range compact {
		if !(ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'f') {
			return ""
		}
		switch i {
		case 8, 12, 16, 20:
			canonical.WriteByte('-')
		}
		canonical.WriteRune(ch)
	}
	prefix := canonical.String()
	if compact != query && prefix != query {
		return ""
	}
	return prefix
}
