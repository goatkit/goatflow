package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wave3DeadCache builds a RedisCache whose client points at a dead port,
// with metrics initialised, so every operation exercises the error paths
// deterministically without a live server.
func wave3DeadCache(t *testing.T) *RedisCache {
	t.Helper()
	rc := &RedisCache{
		client:     newStandaloneClient(&CacheConfig{RedisAddr: []string{"127.0.0.1:1"}, DialTimeout: 50 * time.Millisecond, ReadTimeout: 50 * time.Millisecond, WriteTimeout: 50 * time.Millisecond}),
		defaultTTL: time.Minute,
		keyPrefix:  "wave3:",
		metrics:    sharedCacheMetrics(),
	}
	t.Cleanup(func() { _ = rc.Close() })
	return rc
}

func TestWave3DeadCacheAllOpsError(t *testing.T) {
	ctx := context.Background()
	rc := wave3DeadCache(t)
	_, err := rc.Get(ctx, "k")
	require.Error(t, err)
	require.Error(t, rc.Set(ctx, "k", "v", time.Minute))
	require.Error(t, rc.Set(ctx, "k", make(chan int), time.Minute), "unmarshalable value must error before network")
	require.Error(t, rc.Delete(ctx, "k"))
	require.Error(t, rc.Clear(ctx, "wave3:*"))
	_, err = rc.Exists(ctx, "k")
	require.Error(t, err)
	_, err = rc.TTL(ctx, "k")
	require.Error(t, err)
	require.Error(t, rc.Expire(ctx, "k", time.Minute))
	require.Error(t, rc.GetObject(ctx, "k", &struct{}{}))
	require.Error(t, rc.SetObject(ctx, "k", struct{ X int }{1}, time.Minute))
	require.Error(t, rc.Invalidate(ctx, "wave3:*"))
	require.NoError(t, rc.Pipeline(ctx, func(pipe redis.Pipeliner) error { return nil }), "empty pipeline succeeds without a command")
	require.Error(t, rc.Pipeline(ctx, func(pipe redis.Pipeliner) error { return errors.New("fn boom") }))
	_, err = rc.Info(ctx)
	require.Error(t, err)
	// GetMulti on dead server: pipeline exec fails.
	_, err = rc.GetMulti(ctx, []string{"a", "b"})
	require.Error(t, err)
	require.Error(t, rc.SetMulti(ctx, map[string]interface{}{"a": 1}, time.Minute))
	require.Error(t, rc.SetMulti(ctx, map[string]interface{}{"bad": make(chan int)}, time.Minute))
	// Empty-input shortcuts must not touch the network.
	empty, err := rc.GetMulti(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	require.NoError(t, rc.SetMulti(ctx, nil, time.Minute))
	// Rate limit against dead server errors (limit/window guards first).
	_, _, _, err = rc.TakeRateLimitToken(ctx, "k", 0, time.Minute)
	require.NoError(t, err, "limit<=0 is a no-op allow")
	_, _, _, err = rc.TakeRateLimitToken(ctx, "k", 5, 0)
	require.NoError(t, err)
	_, _, _, err = rc.TakeRateLimitToken(ctx, "k", 5, time.Minute)
	require.Error(t, err)
}

func TestWave3ZeroAndClusterDeadCache(t *testing.T) {
	ctx := context.Background()
	zero := &RedisCache{}
	_, err := zero.Get(ctx, "k")
	require.Error(t, err)
	require.Error(t, zero.Set(ctx, "k", "v", time.Minute))
	require.Error(t, zero.Delete(ctx, "k"))
	require.Error(t, zero.Clear(ctx, "*"))
	_, err = zero.Exists(ctx, "k")
	require.Error(t, err)
	require.Error(t, zero.Invalidate(ctx, "*"))
	require.Error(t, zero.Pipeline(ctx, func(pipe redis.Pipeliner) error { return nil }))
	_, err = zero.Info(ctx)
	require.Error(t, err)
	_, _, _, err = zero.TakeRateLimitToken(ctx, "k", 1, time.Minute)
	require.Error(t, err)

	cluster := &RedisCache{isCluster: true, metrics: sharedCacheMetrics(), defaultTTL: time.Minute}
	_, err = cluster.Get(ctx, "k")
	require.Error(t, err)
	require.Error(t, cluster.Close(), "nil cluster client")
	_, _, _, err = cluster.TakeRateLimitToken(ctx, "k", 1, time.Minute)
	require.Error(t, err)
}

func TestWave3ParseRedisInt64(t *testing.T) {
	v, err := parseRedisInt64(int64(7))
	require.NoError(t, err)
	assert.Equal(t, int64(7), v)
	v, err = parseRedisInt64(3)
	require.NoError(t, err)
	assert.Equal(t, int64(3), v)
	v, err = parseRedisInt64("42")
	require.NoError(t, err)
	assert.Equal(t, int64(42), v)
	v, err = parseRedisInt64([]byte("-5"))
	require.NoError(t, err)
	assert.Equal(t, int64(-5), v)
	_, err = parseRedisInt64("not-a-number")
	require.Error(t, err)
	_, err = parseRedisInt64(1.5)
	require.Error(t, err)
	_, err = parseRedisInt64(nil)
	require.Error(t, err)
}

func TestWave3LiveRedisFullRoundTrip(t *testing.T) {
	rc := newLiveRedisCache(t) // skips without a server
	ctx := context.Background()
	require.NoError(t, rc.Set(ctx, "s", "hello", time.Minute))
	got, err := rc.Get(ctx, "s")
	require.NoError(t, err)
	assert.Equal(t, []byte(`"hello"`), got, "Set JSON-marshals")
	// ttl=0 uses defaultTTL.
	require.NoError(t, rc.Set(ctx, "def", 1, 0))
	ttl, err := rc.TTL(ctx, "def")
	require.NoError(t, err)
	assert.Greater(t, ttl, time.Duration(0))
	exists, err := rc.Exists(ctx, "s")
	require.NoError(t, err)
	assert.True(t, exists)
	exists, err = rc.Exists(ctx, "absent-wave3")
	require.NoError(t, err)
	assert.False(t, exists)
	require.NoError(t, rc.Expire(ctx, "s", time.Hour))
	ttl, err = rc.TTL(ctx, "s")
	require.NoError(t, err)
	assert.Greater(t, ttl, time.Minute)

	// GetObject/SetObject round-trip.
	var obj struct {
		Name string `json:"name"`
	}
	require.NoError(t, rc.SetObject(ctx, "obj", map[string]string{"name": "wave3"}, time.Minute))
	require.NoError(t, rc.GetObject(ctx, "obj", &obj))
	assert.Equal(t, "wave3", obj.Name)
	// Miss leaves dest untouched and returns nil.
	require.NoError(t, rc.GetObject(ctx, "absent-wave3-obj", &obj))

	// GetMulti / SetMulti.
	require.NoError(t, rc.SetMulti(ctx, map[string]interface{}{"m1": "a", "m2": 2}, time.Minute))
	multi, err := rc.GetMulti(ctx, []string{"m1", "m2", "absent-wave3"})
	require.NoError(t, err)
	assert.Equal(t, []byte(`"a"`), multi["m1"])
	assert.Equal(t, []byte("2"), multi["m2"])
	_, ok := multi["absent-wave3"]
	assert.False(t, ok)

	require.NoError(t, rc.Pipeline(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, "pipe1", "x", time.Minute)
		return nil
	}))
	_, err = rc.Get(ctx, "pipe1")
	require.NoError(t, err)

	info, err := rc.Info(ctx)
	require.NoError(t, err)
	assert.Contains(t, info, "redis_info")
	assert.Contains(t, info, "key_prefix")

	require.NoError(t, rc.Clear(ctx, "s"))
	// After Clear the key is gone.
	v, err := rc.Get(ctx, "s")
	require.NoError(t, err)
	assert.Nil(t, v)
}

func TestWave3LiveCompressionAndRateLimit(t *testing.T) {
	rc := newLiveRedisCache(t)
	// Compression flag is read at construction; build a compressed cache
	// against the same address.
	addr := rc.client.Options().Addr
	cr, err := NewRedisCache(&CacheConfig{
		RedisAddr: []string{addr}, RedisPassword: "", KeyPrefix: "wave3c:", DefaultTTL: time.Minute,
		Compression: true, DialTimeout: 2 * time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = cr.Close() })
	ctx := context.Background()
	require.NoError(t, cr.Set(ctx, "big", "value", time.Minute))
	raw, err := cr.Get(ctx, "big")
	require.NoError(t, err)
	assert.Equal(t, []byte(`"value"`), raw, "compressed values round-trip through decompress")

	// Rate limiting: first tokens allowed, exhaustion eventually denies.
	allowed, remaining, retry, err := rc.TakeRateLimitToken(ctx, "wave3-rl", 2, time.Minute)
	require.NoError(t, err)
	assert.True(t, allowed)
	assert.Equal(t, 1, remaining)
	assert.Equal(t, time.Duration(0), retry)
	allowed, remaining, _, err = rc.TakeRateLimitToken(ctx, "wave3-rl", 2, time.Minute)
	require.NoError(t, err)
	assert.True(t, allowed)
	assert.Equal(t, 0, remaining)
	allowed, _, retry, err = rc.TakeRateLimitToken(ctx, "wave3-rl", 2, time.Minute)
	require.NoError(t, err)
	assert.False(t, allowed)
	assert.GreaterOrEqual(t, retry, time.Second)
}

func TestWave3ManagerLocalOnlyEndToEnd(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true, EnableRedis: false,
		LocalConfig: &LocalCacheConfig{MaxSize: 100, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)
	ctx := context.Background()
	// Ticket round-trip via write-through (local) / read-through.
	require.NoError(t, m.SetTicket(ctx, &CachedTicket{ID: 42, TicketNumber: "202642", Title: "wave3"}))
	got, err := m.GetTicket(ctx, 42)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "202642", got.TicketNumber)
	miss, err := m.GetTicket(ctx, 9999)
	require.NoError(t, err)
	assert.Nil(t, miss)

	require.NoError(t, m.SetUser(ctx, &CachedUser{ID: 7, Login: "wave3user"}))
	u, err := m.GetUser(ctx, 7)
	require.NoError(t, err)
	require.NotNil(t, u)
	assert.Equal(t, "wave3user", u.Login)

	require.NoError(t, m.SetSession(ctx, &CachedSession{ID: "sess1", UserID: 7}))
	sess, err := m.GetSession(ctx, "sess1")
	require.NoError(t, err)
	require.NotNil(t, sess)
	assert.Equal(t, 7, sess.UserID)

	require.NoError(t, m.SetQueueTickets(ctx, 3, 1, 10, []*CachedTicket{{ID: 1, Title: "q"}}))
	qt, err := m.GetQueueTickets(ctx, 3, 1, 10)
	require.NoError(t, err)
	require.Len(t, qt, 1)
	assert.Equal(t, "q", qt[0].Title)

	require.NoError(t, m.SetSearchResults(ctx, "wave3", map[string]interface{}{"q": 1}, &CachedSearchResults{TotalCount: 2}))
	sr, err := m.GetSearchResults(ctx, "wave3", map[string]interface{}{"q": 1})
	require.NoError(t, err)
	require.NotNil(t, sr)
	assert.Equal(t, 2, sr.TotalCount)

	multi, err := m.GetMultiTickets(ctx, []int64{42, 9999})
	require.NoError(t, err)
	assert.Contains(t, multi, int64(42))
	assert.NotContains(t, multi, int64(9999))

	stats := m.GetStats()
	assert.Greater(t, stats.LocalHits+stats.LocalMisses, int64(0))
	assert.Greater(t, stats.LocalSize, int64(0))

	require.NoError(t, m.InvalidateTicket(ctx, 42))
	after, err := m.GetTicket(ctx, 42)
	require.NoError(t, err)
	assert.Nil(t, after)
	require.NoError(t, m.InvalidatePattern(ctx, "ticket:*"))
	require.NoError(t, m.InvalidateAll(ctx))
}

func TestWave3ManagerWarmupAndStrategyFallback(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true, LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
		DefaultStrategy: "write-through",
		WarmupFunctions: map[string]WarmupFunc{
			"ok": func(context.Context, *Manager) error { return nil },
		},
	})
	require.NoError(t, err)
	assert.NotNil(t, m.GetStrategy("nope"), "unknown strategy falls back to default")
	assert.NotNil(t, m.GetStrategy("write-through"))
	// No warmup functions on a second manager is a no-op.
	m2, err := NewManager(&ManagerConfig{EnableLocal: true, LocalConfig: &LocalCacheConfig{MaxSize: 5, DefaultTTL: time.Minute, CleanupInterval: time.Hour}})
	require.NoError(t, err)
	require.NoError(t, m2.WarmCache(context.Background()))
	// A failing warmup function is reported, not swallowed.
	m3 := &Manager{config: &ManagerConfig{WarmupFunctions: map[string]WarmupFunc{
		"bad": func(context.Context, *Manager) error { return errors.New("warm fail") },
	}}, strategies: map[string]CacheStrategy{}}
	require.Error(t, m3.WarmCache(context.Background()))
	// Redis-enabled with bad config fails construction.
	_, err = NewManager(&ManagerConfig{EnableRedis: true, RedisConfig: &CacheConfig{RedisAddr: []string{"127.0.0.1:1"}, DialTimeout: 50 * time.Millisecond, ReadTimeout: 50 * time.Millisecond}})
	require.Error(t, err)
	_, err = NewManager(&ManagerConfig{EnableRedis: true, RedisConfig: nil})
	require.NoError(t, err, "EnableRedis without RedisConfig is skipped")
}

func TestWave3StrategiesWithDeadRedis(t *testing.T) {
	ctx := context.Background()
	local := NewLocalCache(&LocalCacheConfig{MaxSize: 20, DefaultTTL: time.Minute, CleanupInterval: time.Hour})
	t.Cleanup(local.Stop)
	dead := wave3DeadCache(t)

	// Local hits short-circuit a dead Redis for reads.
	wt := &WriteThroughStrategy{local: local, redis: dead}
	require.Error(t, wt.Set(ctx, "wt-local", "v", time.Minute))
	// Set writes local first then Redis (dead) -> error, but local retains.
	require.Error(t, wt.Set(ctx, "wt-redis", "v", time.Minute))
	v, err := wt.Get(ctx, "wt-redis")
	require.NoError(t, err, "local hit must not consult dead Redis")
	assert.Equal(t, "v", v)
	require.Error(t, wt.Delete(ctx, "wt-redis"))
	_, err = wt.Get(ctx, "wt-absent")
	require.Error(t, err, "miss falls through to dead Redis")
	require.Error(t, wt.Clear(ctx, "*"))
	_, err = wt.GetMulti(ctx, []string{"wt-absent"})
	require.Error(t, err)
	require.Error(t, wt.SetMulti(ctx, map[string]interface{}{"x": 1}, time.Minute))

	// CacheAside / ReadThrough / WriteBehind behave the same on miss.
	_, err = (&CacheAsideStrategy{local: local, redis: dead}).Get(ctx, "absent")
	require.Error(t, err)
	_, err = (&ReadThroughStrategy{local: local, redis: dead}).Get(ctx, "absent")
	require.Error(t, err)
	_, err = (&WriteBehindStrategy{local: local, redis: dead, queue: make(chan *CacheItem, 2)}).Get(ctx, "absent")
	require.Error(t, err)

	// WriteBehind Start with a cancelled context returns promptly and
	// drains without panicking when redis is present (dead) or nil.
	cancelCtx, cancel := context.WithCancel(context.Background())
	wb := &WriteBehindStrategy{local: local, redis: dead, queue: make(chan *CacheItem, 2)}
	wb.Start(cancelCtx)
	require.NoError(t, wb.Set(ctx, "wb-q", "v", time.Minute))
	cancel()
	time.Sleep(20 * time.Millisecond)
}

func TestWave3QueryCacheOverLiveRedis(t *testing.T) {
	rc := newLiveRedisCache(t)
	qc := NewQueryCache(&QueryCacheConfig{RedisCache: rc, DefaultTTL: 5 * time.Minute})
	ctx := context.Background()
	// Pure helpers.
	assert.Equal(t, "query:ticket:"+qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 1)[len("query:ticket:"):], qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 1))
	assert.Equal(t, qc.buildQueryKey("  SELECT   * FROM Ticket "), qc.buildQueryKey("select * from ticket"), "whitespace/case normalized")
	assert.Equal(t, "ticket", qc.extractTableName("select * from ticket where id=1"))
	assert.Equal(t, "queue", qc.extractTableName("UPDATE queue SET x=1"))
	assert.Equal(t, "users", qc.extractTableName("INSERT INTO users (id) VALUES (1)"))
	assert.Equal(t, "article", qc.extractTableName("DELETE FROM article WHERE id=1"))
	assert.Equal(t, "unknown", qc.extractTableName("select 1"))
	assert.Equal(t, "unknown", qc.extractTableName("select * from "))
	assert.Equal(t, 30*time.Second, qc.determineTTL("select * from ticket"))
	assert.Equal(t, time.Hour, qc.determineTTL("select * from ticket_history"))
	assert.Equal(t, 5*time.Minute, qc.determineTTL("select * from users"))
	assert.Equal(t, 30*time.Minute, qc.determineTTL("select * from queue"))
	assert.Equal(t, 5*time.Minute, qc.determineTTL("select * from unrelated"))

	// GetOrSet executes once, then serves from cache.
	calls := 0
	exec := func() (interface{}, error) { calls++; return []interface{}{"a", "b"}, nil }
	got, err := qc.GetOrSet(ctx, "SELECT * FROM ticket WHERE id = ?", []interface{}{1}, exec)
	require.NoError(t, err)
	assert.Equal(t, []interface{}{"a", "b"}, got)
	got, err = qc.GetOrSet(ctx, "SELECT * FROM ticket WHERE id = ?", []interface{}{1}, exec)
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "second call must hit cache")
	cached, err := qc.Get(ctx, "SELECT * FROM ticket WHERE id = ?", 1)
	require.NoError(t, err)
	require.NotNil(t, cached)
	assert.Equal(t, 2, cached.Count)
	// Executor error propagates and is not cached.
	_, err = qc.GetOrSet(ctx, "SELECT * FROM queue", nil, func() (interface{}, error) { return nil, errors.New("db down") })
	require.Error(t, err)
	// WarmUp skips nil executors and failing executors, caches good ones.
	require.NoError(t, qc.WarmUp(ctx, []WarmUpQuery{
		{Query: "SELECT * FROM users", Executor: nil},
		{Query: "SELECT * FROM users", Executor: func() (interface{}, error) { return nil, errors.New("no") }},
		{Query: "SELECT * FROM users WHERE id = 9", Executor: func() (interface{}, error) { return "warm", nil }},
	}))
	cached, err = qc.Get(ctx, "SELECT * FROM users WHERE id = 9")
	require.NoError(t, err)
	require.NotNil(t, cached)

	cq := qc.NewCacheableQuery("SELECT * FROM queue WHERE id = ?", []interface{}{3}).WithTTL(time.Minute).
		WithExecutor(func() (interface{}, error) { return "q3", nil })
	v, err := cq.Execute(ctx)
	require.NoError(t, err)
	assert.Equal(t, "q3", v)
	require.NoError(t, cq.Invalidate(ctx))
	_, err = qc.Get(ctx, "SELECT * FROM queue WHERE id = ?", 3)
	require.NoError(t, err)
	// No executor is an explicit error.
	_, err = qc.NewCacheableQuery("SELECT 1", nil).Execute(ctx)
	require.Error(t, err)

	stats, err := qc.GetStats(ctx)
	require.NoError(t, err)
	assert.Contains(t, stats, "redis_info")
	assert.Equal(t, "5m0s", stats["default_ttl"])

	require.NoError(t, qc.InvalidateTable(ctx, "ticket"))
	require.NoError(t, qc.InvalidateTable(ctx, "wave3_unknown_table"))
	require.NoError(t, qc.InvalidateAll(ctx))
}

func TestWave3QueryCacheDeadRedisErrorPaths(t *testing.T) {
	qc := NewQueryCache(&QueryCacheConfig{RedisCache: wave3DeadCache(t), DefaultTTL: time.Minute})
	ctx := context.Background()
	_, err := qc.Get(ctx, "SELECT 1")
	require.Error(t, err)
	require.Error(t, qc.Set(ctx, "SELECT 1", "v"))
	require.Error(t, qc.InvalidateTable(ctx, "ticket"))
	require.Error(t, qc.InvalidateAll(ctx))
	_, err = qc.GetStats(ctx)
	require.Error(t, err)
	// GetOrSet: cache miss error is tolerated, executor runs.
	got, err := qc.GetOrSet(ctx, "SELECT 1", nil, func() (interface{}, error) { return "fresh", nil })
	require.NoError(t, err)
	assert.Equal(t, "fresh", got)
}
