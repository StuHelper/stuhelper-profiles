package profiles

import (
	"context"
	"crypto/sha256"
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
		s.publicPayloadCache = cache.New[string, transport.EncodedPayload](defaultPublicRecordCacheSize, defaultPublicCacheTTL)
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
		s.publicPayloadCache.InvalidateFunc(func(key string) bool {
			return key == publicID || strings.HasPrefix(key, prefix)
		})
		s.lookupCache.InvalidateFunc(func(key string) bool {
			return strings.Contains(key, publicID)
		})
	} else {
		s.publicRecordCache.InvalidateAll()
		s.publicPayloadCache.InvalidateAll()
		s.lookupCache.InvalidateAll()
	}
}

func (s *Service) purgePublicCache() {
	if s == nil {
		return
	}
	s.initCaches()
	s.publicRecordCache.InvalidateAll()
	s.publicPayloadCache.InvalidateAll()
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

type uncachedPublicPayload struct {
	payload transport.EncodedPayload
}

func (e *uncachedPublicPayload) Error() string { return "uncached public payload" }

func (s *Service) publicProfileEncoded(ctx context.Context, id string) (transport.EncodedPayload, error) {
	s.initCaches()
	cacheKey := id
	var expectedRev int64
	hasLiveRev := false
	if revReader, ok := s.repo.(PublicRevisionReader); ok {
		rev, err := revReader.PublicRevision(ctx, id)
		if err != nil {
			return transport.EncodedPayload{}, err
		}
		expectedRev = rev
		hasLiveRev = true
		cacheKey = id + ":" + strconv.FormatInt(rev, 10)
	}
	payload, err := s.publicPayloadCache.Get(ctx, cacheKey, func(loadCtx context.Context) (transport.EncodedPayload, error) {
		record, err := s.getPublicRecordCached(loadCtx, id)
		if err != nil {
			return transport.EncodedPayload{}, err
		}
		resolved := s.resolvePublicRecords(loadCtx, []PublicRecord{record})[0]
		raw, err := json.Marshal(resolved)
		if err != nil {
			return transport.EncodedPayload{}, ErrUnavailable
		}
		sum := sha256.Sum256(raw)
		built := transport.EncodedPayload{
			ETagRevision: strconv.FormatInt(record.Profile.Revision, 10) + ":" + hex.EncodeToString(sum[:12]),
			RawJSON:      raw,
		}
		if (hasLiveRev && record.Profile.Revision != expectedRev) || (s.Facts != nil && resolved.FactsState == "unavailable") {
			// Return the response without poisoning L3 under an outdated revision key
			// or caching a transient facts-unavailable downgrade.
			return transport.EncodedPayload{}, &uncachedPublicPayload{payload: built}
		}
		return built, nil
	})
	if err != nil {
		var uncached *uncachedPublicPayload
		if errors.As(err, &uncached) {
			return uncached.payload, nil
		}
		return transport.EncodedPayload{}, err
	}
	return payload, nil
}

// ServePublicProfile writes a conditional HTTP response for GET /api/v1/profiles/{id}
// using live revision validation and the L3 ReadThroughCache so repeated requests
// reuse pre-encoded JSON and skip DB/Facts loads and JSON marshaling.
func (s *Service) ServePublicProfile(w http.ResponseWriter, r *http.Request, scopeVary, id string) error {
	if !validUUID(id) {
		return ErrNotFound
	}
	if s.Facts == nil {
		if revReader, ok := s.repo.(PublicRevisionReader); ok {
			rev, err := revReader.PublicRevision(r.Context(), id)
			if err != nil {
				return err
			}
			return transport.RespondConditionalRevision(w, r, scopeVary, strconv.FormatInt(rev, 10), false, func() (any, error) {
				record, err := s.getPublicRecordCached(r.Context(), id)
				if err != nil {
					return nil, err
				}
				return basePublicProfile(record.Profile), nil
			})
		}
	}
	payload, err := s.publicProfileEncoded(r.Context(), id)
	if err != nil {
		return err
	}
	transport.RespondConditionalBytes(w, r, scopeVary, false, payload)
	return nil
}

// ServeLookupPublicProfiles writes a conditional HTTP response for GET /api/v1/profiles/lookup
// after the caller has already performed live authentication, authorization, and guard checks.
// When the repository supports live revision checks, matching If-None-Match requests return 304
// without loading profile details or marshaling JSON.
func (s *Service) ServeLookupPublicProfiles(w http.ResponseWriter, r *http.Request, scopeVary string, ids []string) error {
	unique, err := normalizeLookupIDs(ids)
	if err != nil {
		return err
	}
	liveDigest, hasLiveRev, err := s.liveLookupRevisionDigest(r.Context(), unique)
	if err != nil {
		return err
	}
	if hasLiveRev {
		return transport.RespondConditionalRevision(w, r, scopeVary, liveDigest, false, func() (any, error) {
			entry, err := s.lookupPublicProfilesCached(r.Context(), unique, liveDigest)
			if err != nil {
				return nil, err
			}
			return json.RawMessage(entry.payload.RawJSON), nil
		})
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
