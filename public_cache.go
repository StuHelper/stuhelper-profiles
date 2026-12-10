package profiles

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/StuHelper/stuhelper-platform/cache"
	"github.com/StuHelper/stuhelper-platform/transport"
)

const (
	defaultPublicRecordCacheSize = 4096
	defaultLookupCacheSize       = 2048
	defaultPublicCacheTTL        = 15 * time.Second
)

// PublicRevisionReader performs lightweight live visibility and revision checks
// before touching the L3 cache or conditional ETag matching so cross-instance
// account closures or visibility updates take effect immediately.
type PublicRevisionReader interface {
	PublicRevision(ctx context.Context, publicID string) (int64, error)
	PublicRevisionsByIDs(ctx context.Context, publicIDs []string) (map[string]int64, error)
}

type cachedLookupEntry struct {
	lookup  PublicProfileLookup
	payload transport.EncodedPayload
}

func (s *Service) initCaches() {
	s.cacheOnce.Do(func() {
		s.publicRecordCache = cache.New[string, PublicRecord](defaultPublicRecordCacheSize, defaultPublicCacheTTL)
		s.lookupCache = cache.New[string, cachedLookupEntry](defaultLookupCacheSize, defaultPublicCacheTTL)
	})
}

func (s *Service) invalidatePublicCache(publicID string) {
	if s == nil {
		return
	}
	s.initCaches()
	if publicID != "" {
		prefix := publicID + ":"
		s.publicRecordCache.InvalidateFunc(func(key string) bool {
			return key == publicID || strings.HasPrefix(key, prefix)
		})
		s.lookupCache.InvalidateFunc(func(key string) bool {
			return strings.Contains(key, publicID)
		})
	} else {
		s.publicRecordCache.InvalidateAll()
		s.lookupCache.InvalidateAll()
	}
}

func (s *Service) purgePublicCache() {
	if s == nil {
		return
	}
	s.initCaches()
	s.publicRecordCache.InvalidateAll()
	s.lookupCache.InvalidateAll()
}

type stalePublicRecord struct {
	rec PublicRecord
}

func (e *stalePublicRecord) Error() string { return "stale_public_record" }

type staleLookupSnapshot struct {
	entry cachedLookupEntry
}

func (e *staleLookupSnapshot) Error() string { return "stale_lookup_snapshot" }

func (s *Service) getPublicRecordCached(ctx context.Context, id string) (PublicRecord, error) {
	s.initCaches()
	cacheKey := id
	var expectedRev int64
	hasLiveRev := false
	if revReader, ok := s.repo.(PublicRevisionReader); ok {
		rev, err := revReader.PublicRevision(ctx, id)
		if err != nil {
			return PublicRecord{}, err
		}
		expectedRev = rev
		hasLiveRev = true
		cacheKey = id + ":" + strconv.FormatInt(rev, 10)
	}
	rec, err := s.publicRecordCache.Get(ctx, cacheKey, func(loadCtx context.Context) (PublicRecord, error) {
		loaded, loadErr := s.repo.Public(loadCtx, id)
		if loadErr != nil {
			return PublicRecord{}, loadErr
		}
		if hasLiveRev && loaded.Profile.Revision != expectedRev {
			// Return the fresh record without poisoning the cache under the older stamp key.
			return PublicRecord{}, &stalePublicRecord{rec: loaded}
		}
		return loaded, nil
	})
	if err != nil {
		var stale *stalePublicRecord
		if errors.As(err, &stale) {
			return stale.rec, nil
		}
		return PublicRecord{}, err
	}
	return rec, nil
}

func normalizeLookupIDs(ids []string) ([]string, error) {
	if len(ids) < 1 || len(ids) > maxPublicBatchSize {
		return nil, ErrInput
	}
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if !validUUID(id) {
			return nil, ErrInput
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	return unique, nil
}

func lookupRevisionDigest(unique []string, revByID map[string]int64) string {
	var revBuilder strings.Builder
	for i, id := range unique {
		if i > 0 {
			revBuilder.WriteByte(',')
		}
		revBuilder.WriteString(id)
		revBuilder.WriteByte(':')
		if rev, ok := revByID[id]; ok {
			revBuilder.WriteString(strconv.FormatInt(rev, 10))
		} else {
			revBuilder.WriteString("missing")
		}
	}
	digest := sha256.Sum256([]byte(revBuilder.String()))
	return hex.EncodeToString(digest[:16])
}

func buildLookupEntry(unique []string, records []PublicRecord) (cachedLookupEntry, error) {
	byID := make(map[string]PublicProfileSummary, len(records))
	revByID := make(map[string]int64, len(records))
	for _, rec := range records {
		byID[rec.Profile.ID] = PublicProfileSummary{
			ID:              rec.Profile.ID,
			Nickname:        rec.Profile.Nickname,
			AvatarVersionID: rec.Profile.AvatarVersionID,
		}
		revByID[rec.Profile.ID] = rec.Profile.Revision
	}
	out := PublicProfileLookup{
		Items:      make([]PublicProfileSummary, 0, len(byID)),
		MissingIDs: make([]string, 0),
	}
	for _, id := range unique {
		if summary, ok := byID[id]; ok {
			out.Items = append(out.Items, summary)
		} else {
			out.MissingIDs = append(out.MissingIDs, id)
		}
	}
	payload, err := transport.EncodeJSONPayload(lookupRevisionDigest(unique, revByID), out)
	if err != nil {
		return cachedLookupEntry{}, ErrUnavailable
	}
	return cachedLookupEntry{lookup: out, payload: payload}, nil
}

func (s *Service) lookupPublicProfilesCached(ctx context.Context, unique []string, liveRevDigest string) (cachedLookupEntry, error) {
	r, ok := s.repo.(PublicBatchRepository)
	if !ok {
		return cachedLookupEntry{}, ErrUnavailable
	}
	s.initCaches()
	cacheKey := strings.Join(unique, ",")
	if liveRevDigest != "" {
		cacheKey += "#" + liveRevDigest
	}
	entry, err := s.lookupCache.Get(ctx, cacheKey, func(loadCtx context.Context) (cachedLookupEntry, error) {
		dbCtx, cancel := context.WithTimeout(loadCtx, 3*time.Second)
		records, loadErr := r.PublicByIDs(dbCtx, unique)
		cancel()
		if loadErr != nil {
			return cachedLookupEntry{}, loadErr
		}
		built, encErr := buildLookupEntry(unique, records)
		if encErr != nil {
			return cachedLookupEntry{}, encErr
		}
		if liveRevDigest != "" && built.payload.ETagRevision != liveRevDigest {
			// Do not poison the cache key when visibility or revision changed mid-flight.
			return cachedLookupEntry{}, &staleLookupSnapshot{entry: built}
		}
		return built, nil
	})
	if err != nil {
		var stale *staleLookupSnapshot
		if errors.As(err, &stale) {
			return stale.entry, nil
		}
		return cachedLookupEntry{}, err
	}
	return entry, nil
}

func (s *Service) liveLookupRevisionDigest(ctx context.Context, unique []string) (string, bool, error) {
	revReader, ok := s.repo.(PublicRevisionReader)
	if !ok {
		return "", false, nil
	}
	dbCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	revs, err := revReader.PublicRevisionsByIDs(dbCtx, unique)
	cancel()
	if err != nil {
		return "", true, err
	}
	return lookupRevisionDigest(unique, revs), true, nil
}

// LookupPublicProfilesEncoded resolves 1..100 public profile summaries through a
// live visibility/revision check and the L3 ReadThroughCache (singleflight +
// expirable LRU), encoding JSON once per cache miss.
func (s *Service) LookupPublicProfilesEncoded(ctx context.Context, ids []string) (transport.EncodedPayload, error) {
	unique, err := normalizeLookupIDs(ids)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	liveDigest, _, err := s.liveLookupRevisionDigest(ctx, unique)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	entry, err := s.lookupPublicProfilesCached(ctx, unique, liveDigest)
	if err != nil {
		return transport.EncodedPayload{}, err
	}
	return entry.payload, nil
}

func matchesIfNoneMatchLine(line, tag string) bool {
	trimmed := strings.Trim(line, " \t")
	if trimmed == "*" {
		return true
	}
	line = trimmed
	for emptyElements := 0; line != ""; {
		line = strings.TrimLeft(line, " \t")
		if line == "" {
			return false
		}
		if line[0] == ',' {
			emptyElements++
			if emptyElements > 32 {
				return false
			}
			line = line[1:]
			continue
		}
		if strings.HasPrefix(line, "W/") {
			line = line[2:]
		}
		if !strings.HasPrefix(line, `"`) {
			return false
		}
		closeQuote := strings.IndexByte(line[1:], '"')
		if closeQuote < 0 {
			return false
		}
		token, rest := line[:closeQuote+2], strings.TrimLeft(line[closeQuote+2:], " \t")
		if rest != "" && rest[0] != ',' {
			return false
		}
		if token == tag {
			return true
		}
		if rest == "" {
			return false
		}
		line = rest[1:]
	}
	return false
}

func matchesConditionalETag(r *http.Request, scopeVary, etagRevision string) bool {
	if r == nil || (r.Method != http.MethodGet && r.Method != http.MethodHead) || scopeVary == "" || etagRevision == "" {
		return false
	}
	headers := r.Header.Values("If-None-Match")
	if len(headers) == 0 {
		return false
	}
	enc := base64.RawURLEncoding.EncodeToString
	scope := sha256.Sum256([]byte(scopeVary))
	tag := `"v1:` + enc(scope[:]) + ":" + enc([]byte(etagRevision)) + `"`
	for _, line := range headers {
		if matchesIfNoneMatchLine(line, tag) {
			return true
		}
	}
	return false
}

// ServeLookupPublicProfiles writes a conditional HTTP response for GET /api/v1/profiles/lookup
// after the caller has already performed live authentication, authorization, and guard checks.
// When the repository supports live revision checks, matching If-None-Match requests return 304
// without loading profile details or marshaling JSON; any 200 response always emits the exact
// ETagRevision belonging to the returned JSON payload.
func (s *Service) ServeLookupPublicProfiles(w http.ResponseWriter, r *http.Request, scopeVary string, ids []string) error {
	unique, err := normalizeLookupIDs(ids)
	if err != nil {
		return err
	}
	liveDigest, hasLiveRev, err := s.liveLookupRevisionDigest(r.Context(), unique)
	if err != nil {
		return err
	}
	if hasLiveRev && matchesConditionalETag(r, scopeVary, liveDigest) {
		transport.RespondConditionalJSON(w, r, transport.ConditionalOptions{
			ScopeVary:    scopeVary,
			ETagRevision: liveDigest,
			Public:       false,
			ComputeBody: func() (any, error) {
				entry, err := s.lookupPublicProfilesCached(r.Context(), unique, liveDigest)
				if err != nil {
					return nil, err
				}
				return json.RawMessage(entry.payload.RawJSON), nil
			},
		})
		return nil
	}
	entry, err := s.lookupPublicProfilesCached(r.Context(), unique, liveDigest)
	if err != nil {
		return err
	}
	transport.RespondConditionalBytes(w, r, scopeVary, false, entry.payload)
	return nil
}

func clonePublicProfileLookup(in PublicProfileLookup) PublicProfileLookup {
	return PublicProfileLookup{
		Items:      slices.Clone(in.Items),
		MissingIDs: slices.Clone(in.MissingIDs),
	}
}
