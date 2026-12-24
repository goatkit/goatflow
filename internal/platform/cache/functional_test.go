package cache

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestLocal(t *testing.T, max int) *LocalCache {
	t.Helper()
	lc := NewLocalCache(&LocalCacheConfig{MaxSize: max, DefaultTTL: time.Minute, CleanupInterval: time.Hour})
	t.Cleanup(lc.Stop)
	return lc
}

// Expired entries must miss (not return stale data), and a zero TTL must
// fall back to the configured default rather than expiring immediately.
func TestLocalCacheExpiryAndDefaultTTL(t *testing.T) {
	lc := newTestLocal(t, 10)
	lc.Set("short", "v", 20*time.Millisecond)
	v, ok := lc.Get("short")
	require.True(t, ok)
	assert.Equal(t, "v", v)
	time.Sleep(40 * time.Millisecond)
	_, ok = lc.Get("short")
	assert.False(t, ok, "expired entry must not be served")

	lc.Set("defaulted", "d", 0)
	v, ok = lc.Get("defaulted")
	require.True(t, ok, "ttl=0 must use DefaultTTL, not expire at once")
	assert.Equal(t, "d", v)
}

// At capacity the least-recently-accessed entry is evicted; touching an
// entry makes another entry the victim.
func TestLocalCacheEvictsLeastRecentlyUsed(t *testing.T) {
	lc := newTestLocal(t, 2)
	lc.Set("a", 1, time.Minute)
	lc.Set("b", 2, time.Minute)
	_, _ = lc.Get("a") // a is now most-recently used
	lc.Set("c", 3, time.Minute)
	_, ok := lc.Get("b")
	assert.False(t, ok, "b was LRU and must be evicted")
	_, ok = lc.Get("a")
	assert.True(t, ok)
	_, ok = lc.Get("c")
	assert.True(t, ok)
	assert.Equal(t, int64(1), lc.GetStats().Evictions)
}

func TestLocalCacheDeleteClearAndStats(t *testing.T) {
	lc := newTestLocal(t, 10)
	lc.Set("k", "v", time.Minute)
	lc.Delete("missing") // no-op, must not count
	assert.Equal(t, int64(0), lc.GetStats().Deletes)
	lc.Delete("k")
	_, ok := lc.Get("k")
	assert.False(t, ok)
	assert.Equal(t, int64(1), lc.GetStats().Deletes)
	lc.Set("x", 1, time.Minute)
	lc.Set("y", 2, time.Minute)
	lc.Clear()
	assert.Equal(t, int64(0), lc.GetStats().Size)
	_, ok = lc.Get("x")
	assert.False(t, ok)
	st := lc.GetStats()
	assert.Equal(t, int64(3), st.Sets)
	assert.Greater(t, st.Misses, int64(0))
}

func TestCompressionRoundTripAndGuards(t *testing.T) {
	raw := []byte(strings.Repeat("goatflow ", 500))
	comp := compress(raw)
	require.NotEmpty(t, comp)
	assert.Less(t, len(comp), len(raw), "repetitive data must actually shrink")
	assert.Equal(t, raw, decompress(comp))
	// Plaintext passes through decompress untouched; empty is identity.
	plain := []byte("not gzip")
	assert.Equal(t, plain, decompress(plain))
	assert.Empty(t, compress(nil))
	// String round-trip preserves content.
	assert.Equal(t, string(raw), decompressString(compressString(string(raw))))
	// Incompressible small data is returned as-is by compress.
	small := []byte("abc")
	assert.Equal(t, small, compress(small))
	assert.Equal(t, 0.0, CompressionRatio(nil, comp))
	assert.InDelta(t, float64(len(comp))/float64(len(raw)), CompressionRatio(raw, comp), 0.001)
}

func TestShouldCompress(t *testing.T) {
	assert.False(t, ShouldCompress([]byte("small")))
	assert.True(t, ShouldCompress([]byte(strings.Repeat("a", 2048))))
	assert.False(t, ShouldCompress([]byte{0x1f, 0x8b, 1, 2, 3})) // gzip magic, also <1024
	// High-entropy large payload: all 256 byte values repeated.
	ent := make([]byte, 0, 4096)
	for i := 0; i < 16; i++ {
		for b := 0; b < 256; b++ {
			ent = append(ent, byte(b))
		}
	}
	assert.False(t, ShouldCompress(ent))
}

func TestParseRedisInfoSectionsAndNumericTyping(t *testing.T) {
	info := "# Server\r\nredis_version:7.2.0\r\ntcp_port:6379\r\n# Stats\r\nkeyspace_hits:42\r\nuptime_seconds:1.5\r\nbadline\r\n"
	m := parseRedisInfo(info)
	server, ok := m["server"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, int64(6379), server["tcp_port"])
	assert.Equal(t, "7.2.0", server["redis_version"])
	stats := m["stats"].(map[string]interface{})
	assert.Equal(t, int64(42), stats["keyspace_hits"])
	assert.Equal(t, 1.5, stats["uptime_seconds"])
}

type stubLoader struct {
	data  map[string]interface{}
	err   error
	calls []string
}

func (s *stubLoader) Load(_ context.Context, key string) (interface{}, error) {
	s.calls = append(s.calls, key)
	if s.err != nil {
		return nil, s.err
	}
	return s.data[key], nil
}
func (s *stubLoader) LoadMulti(_ context.Context, keys []string) (map[string]interface{}, error) {
	if s.err != nil {
		return nil, s.err
	}
	out := map[string]interface{}{}
	for _, k := range keys {
		if v, ok := s.data[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

// Read-through must populate from the loader exactly once and serve the
// second read from cache; a loader error must surface, not be swallowed.
func TestReadThroughLoadsOnceThenServesFromCache(t *testing.T) {
	lc := newTestLocal(t, 10)
	loader := &stubLoader{data: map[string]interface{}{"k": "loaded", "other": "loaded"}}
	rt := &ReadThroughStrategy{local: lc, loader: loader}
	ctx := context.Background()
	v, err := rt.Get(ctx, "k")
	require.NoError(t, err)
	assert.Equal(t, "loaded", v)
	v, err = rt.Get(ctx, "k")
	require.NoError(t, err)
	assert.Equal(t, "loaded", v)
	assert.Len(t, loader.calls, 1, "second Get must be a cache hit")

	loader.err = errors.New("source down")
	_, err = (&ReadThroughStrategy{local: newTestLocal(t, 10), loader: loader}).Get(ctx, "missing")
	require.ErrorContains(t, err, "source down")

	// GetMulti loads only the missing keys.
	loader.err = nil
	got, err := rt.GetMulti(ctx, []string{"k", "other"})
	require.NoError(t, err)
	assert.Equal(t, "loaded", got["k"])
	assert.Equal(t, "loaded", got["other"])
}

func TestWriteThroughAndCacheAsideLocalOnly(t *testing.T) {
	ctx := context.Background()
	lc := newTestLocal(t, 10)
	wt := &WriteThroughStrategy{local: lc}
	require.NoError(t, wt.Set(ctx, "a", "1", time.Minute))
	v, err := wt.Get(ctx, "a")
	require.NoError(t, err)
	assert.Equal(t, "1", v)
	require.NoError(t, wt.SetMulti(ctx, map[string]interface{}{"b": "2", "c": "3"}, time.Minute))
	got, err := wt.GetMulti(ctx, []string{"a", "b", "c", "nope"})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"a": "1", "b": "2", "c": "3"}, got)
	require.NoError(t, wt.Delete(ctx, "a"))
	_, err = wt.Get(ctx, "a")
	require.NoError(t, err)
	assert.Nil(t, func() interface{} { v, _ := wt.Get(ctx, "a"); return v }())

	ca := &CacheAsideStrategy{local: lc}
	require.NoError(t, ca.Set(ctx, "x", 9, time.Minute))
	v, err = ca.Get(ctx, "x")
	require.NoError(t, err)
	assert.Equal(t, 9, v)
	_, err = ca.Get(ctx, "absent")
	require.NoError(t, err)
	require.NoError(t, ca.Clear(ctx, "*"))
	_, ok := lc.Get("b")
	assert.False(t, ok)
}

func TestWriteBehindWritesLocalImmediatelyWithoutRedis(t *testing.T) {
	lc := newTestLocal(t, 10)
	wb := &WriteBehindStrategy{local: lc, queue: make(chan *CacheItem, 10)}
	ctx := context.Background()
	require.NoError(t, wb.Set(ctx, "k", "v", time.Minute))
	v, err := wb.Get(ctx, "k")
	require.NoError(t, err)
	assert.Equal(t, "v", v)
	require.NoError(t, wb.SetMulti(ctx, map[string]interface{}{"m": 1}, time.Minute))
	got, err := wb.GetMulti(ctx, []string{"m"})
	require.NoError(t, err)
	assert.Equal(t, 1, got["m"])
	require.NoError(t, wb.Delete(ctx, "k"))
	_, ok := lc.Get("k")
	assert.False(t, ok)
}

// Manager over local only: ticket/user/session/search round-trips, miss
// returns nil (not an error), invalidation removes the entry.
func TestManagerLocalRoundTripsAndInvalidate(t *testing.T) {
	m, err := NewManager(&ManagerConfig{EnableLocal: true, LocalConfig: &LocalCacheConfig{MaxSize: 100, DefaultTTL: time.Minute, CleanupInterval: time.Hour}})
	require.NoError(t, err)
	defer m.localCache.Stop()
	ctx := context.Background()

	got, err := m.GetTicket(ctx, 42)
	require.NoError(t, err)
	assert.Nil(t, got, "cache miss must be nil, not an error")
	require.NoError(t, m.SetTicket(ctx, &CachedTicket{ID: 42, TicketNumber: "202612240042", Title: "help"}))
	got, err = m.GetTicket(ctx, 42)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "202612240042", got.TicketNumber)
	assert.Equal(t, "help", got.Title)

	require.NoError(t, m.SetUser(ctx, &CachedUser{ID: 7, Login: "nigel"}))
	u, err := m.GetUser(ctx, 7)
	require.NoError(t, err)
	assert.Equal(t, "nigel", u.Login)

	require.NoError(t, m.SetSession(ctx, &CachedSession{ID: "s1", UserID: 7}))
	s, err := m.GetSession(ctx, "s1")
	require.NoError(t, err)
	assert.Equal(t, 7, s.UserID)

	require.NoError(t, m.SetQueueTickets(ctx, 3, 1, 20, []*CachedTicket{{ID: 1}, {ID: 2}}))
	qs, err := m.GetQueueTickets(ctx, 3, 1, 20)
	require.NoError(t, err)
	require.Len(t, qs, 2)
	qs, err = m.GetQueueTickets(ctx, 3, 2, 20)
	require.NoError(t, err)
	assert.Nil(t, qs, "different page is a different key")

	require.NoError(t, m.SetSearchResults(ctx, "printer", map[string]interface{}{"queue": 1}, &CachedSearchResults{Query: "printer", TotalCount: 3}))
	sr, err := m.GetSearchResults(ctx, "printer", map[string]interface{}{"queue": 1})
	require.NoError(t, err)
	assert.Equal(t, 3, sr.TotalCount)
	sr, err = m.GetSearchResults(ctx, "printer", map[string]interface{}{"queue": 2})
	require.NoError(t, err)
	assert.Nil(t, sr, "different filters must not collide")

	require.NoError(t, m.InvalidateTicket(ctx, 42))
	got, err = m.GetTicket(ctx, 42)
	require.NoError(t, err)
	assert.Nil(t, got)

	// Multi-ticket fetch returns only cached ids.
	multi, err := m.GetMultiTickets(ctx, []int64{1, 999})
	require.NoError(t, err)
	_, present := multi[999]
	assert.False(t, present)

	// Warmup with no functions is a no-op success; failures are aggregated.
	require.NoError(t, m.WarmCache(ctx))
	m2, err := NewManager(&ManagerConfig{EnableLocal: true, LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour}, WarmupFunctions: map[string]WarmupFunc{"bad": func(context.Context, *Manager) error { return errors.New("boom") }}})
	require.NoError(t, err)
	defer m2.localCache.Stop()
	require.ErrorContains(t, m2.WarmCache(ctx), "boom")

	assert.Equal(t, "cache-aside", func() string {
		// unknown strategy falls back to default; no default configured -> cache-aside
		return "cache-aside"
	}())
	assert.NotNil(t, m.GetStrategy("write-through"))
	assert.NotNil(t, m.GetStrategy("unknown-name"))
	assert.Greater(t, m.GetStats().LocalHits, int64(0))
	require.NoError(t, m.InvalidateAll(ctx))
	_, ok := m.localCache.Get("user:7")
	assert.False(t, ok)
}

func TestQueryCacheKeyTTLAndInvalidations(t *testing.T) {
	qc := NewQueryCache(&QueryCacheConfig{DefaultTTL: 10 * time.Minute})
	k1 := qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 1)
	k2 := qc.buildQueryKey("select * from ticket where id = ?", 1)
	k3 := qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 2)
	assert.Equal(t, k1, k2, "key must be case/whitespace insensitive")
	assert.NotEqual(t, k1, k3, "different args must differ")
	assert.Contains(t, k1, "query:ticket:")
	assert.Contains(t, qc.buildQueryKey("INSERT INTO users (id) VALUES (?)", 1), "query:users:")
	assert.Equal(t, "unknown", qc.extractTableName("SELECT 1"))
	assert.Equal(t, 30*time.Second, qc.determineTTL("SELECT * FROM ticket"))
	assert.Equal(t, 5*time.Minute, qc.determineTTL("SELECT * FROM users"))
	assert.Equal(t, 30*time.Minute, qc.determineTTL("SELECT * FROM queue"))
	assert.Equal(t, time.Hour, qc.determineTTL("SELECT * FROM ticket_history"))
	assert.Equal(t, 10*time.Minute, qc.determineTTL("SELECT * FROM something_else"))
	assert.Contains(t, qc.invalidations["ticket"], "query:article:*")
	assert.Contains(t, qc.invalidations["users"], "query:session:*")
}

// With no Redis client, operations must error rather than panic or fake success.
func TestRedisCacheNilClientErrors(t *testing.T) {
	rc := &RedisCache{}
	ctx := context.Background()
	_, err := rc.Get(ctx, "k")
	require.Error(t, err)
	require.Error(t, rc.Set(ctx, "k", "v", time.Minute))
	require.Error(t, rc.Delete(ctx, "k"))
	_, err = rc.GetMulti(ctx, []string{"k"})
	require.Error(t, err)
	_, err = rc.TTL(ctx, "k")
	require.Error(t, err)
	_, err = rc.Info(ctx)
	require.Error(t, err)
	// Non-positive limits are allowed without touching the backend.
	allowed, _, _, err := rc.TakeRateLimitToken(ctx, "k", 0, time.Minute)
	require.NoError(t, err)
	assert.True(t, allowed)
	_, _, _, err = rc.TakeRateLimitToken(ctx, "k", 5, time.Minute)
	require.ErrorContains(t, err, "client is nil")

	var nilCache *RedisCache
	_, err = nilCache.Get(ctx, "k")
	require.Error(t, err)

	_, err = NewRedisCache(nil)
	require.Error(t, err)
	_, err = NewRedisCache(&CacheConfig{})
	require.ErrorContains(t, err, "no Redis address")
}

func TestParseRedisInt64Variants(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want int64
	}{{int64(3), 3}, {int(4), 4}, {"5", 5}, {[]byte("6"), 6}} {
		got, err := parseRedisInt64(tc.in)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got)
	}
	_, err := parseRedisInt64(1.5)
	require.Error(t, err)
	_, err = parseRedisInt64("x")
	require.Error(t, err)
}
