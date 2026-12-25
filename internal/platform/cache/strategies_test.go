package cache

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStrategyPair(t *testing.T) (*LocalCache, *RedisCache) {
	t.Helper()
	return newStoppedLocal(t, 100), newLiveRedisCache(t)
}

// jsonText decodes a value that came back from Redis (RedisCache stores
// JSON-encoded bytes); local values are returned verbatim.
func jsonText(t *testing.T, v interface{}) string {
	t.Helper()
	b, ok := v.([]byte)
	require.True(t, ok, "expected []byte from redis, got %T", v)
	var s string
	require.NoError(t, json.Unmarshal(b, &s))
	return s
}

func TestWriteThroughStrategyWithRedis(t *testing.T) {
	local, rc := newStrategyPair(t)
	s := &WriteThroughStrategy{local: local, redis: rc}
	ctx := context.Background()

	require.NoError(t, s.Set(ctx, "wt:a", "one", time.Minute))
	require.NoError(t, s.Set(ctx, "wt:b", "two", time.Minute))

	// Local hit without touching Redis.
	got, err := s.Get(ctx, "wt:a")
	require.NoError(t, err)
	assert.Equal(t, "one", got)

	// Redis-backed read populates local.
	remoteOnly := NewLocalCache(&LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour})
	defer remoteOnly.Stop()
	s2 := &WriteThroughStrategy{local: remoteOnly, redis: rc}
	got, err = s2.Get(ctx, "wt:b")
	require.NoError(t, err)
	assert.Equal(t, "two", jsonText(t, got))
	val, found := remoteOnly.Get("wt:b")
	assert.True(t, found, "redis reads must populate the local cache")
	assert.Equal(t, "two", jsonText(t, val))

	// Delete removes from both tiers.
	require.NoError(t, s.Delete(ctx, "wt:a"))
	_, found = local.Get("wt:a")
	assert.False(t, found)
	exists, err := rc.Exists(ctx, "wt:a")
	require.NoError(t, err)
	assert.False(t, exists)

	// GetMulti mixes tiers: wt:b is a local hit (verbatim), the rest miss.
	vals, err := s.GetMulti(ctx, []string{"wt:a", "wt:b", "wt:missing"})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"wt:b": "two"}, vals)

	// SetMulti writes both tiers.
	require.NoError(t, s.SetMulti(ctx, map[string]interface{}{"wt:c": "three"}, time.Minute))
	exists, err = rc.Exists(ctx, "wt:c")
	require.NoError(t, err)
	assert.True(t, exists)

	// Clear wipes the pattern from Redis and everything local.
	require.NoError(t, s.Clear(ctx, "wt:*"))
	exists, err = rc.Exists(ctx, "wt:b")
	require.NoError(t, err)
	assert.False(t, exists)
	_, found = local.Get("wt:c")
	assert.False(t, found)
}

func TestWriteBehindStrategyDrainsQueueToRedis(t *testing.T) {
	local, rc := newStrategyPair(t)
	s := &WriteBehindStrategy{local: local, redis: rc, queue: make(chan *CacheItem, 10)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)

	require.NoError(t, s.Set(ctx, "wb:a", "value", time.Minute))
	// Local write is immediate; the Redis write is asynchronous.
	val, found := local.Get("wb:a")
	assert.True(t, found)
	assert.Equal(t, "value", val)

	require.Eventually(t, func() bool {
		exists, err := rc.Exists(ctx, "wb:a")
		return err == nil && exists
	}, 2*time.Second, 20*time.Millisecond, "write-behind must flush the queue to Redis")

	// Delete queues a nil-value item; the drainer removes it from Redis.
	require.NoError(t, s.Delete(ctx, "wb:a"))
	require.Eventually(t, func() bool {
		exists, err := rc.Exists(ctx, "wb:a")
		return err == nil && !exists
	}, 2*time.Second, 20*time.Millisecond, "write-behind deletes must flush to Redis")

	// SetMulti and Clear behave like write-through plus queueing.
	require.NoError(t, s.SetMulti(ctx, map[string]interface{}{"wb:b": 1}, time.Minute))
	require.Eventually(t, func() bool {
		exists, err := rc.Exists(ctx, "wb:b")
		return err == nil && exists
	}, 2*time.Second, 20*time.Millisecond)

	vals, err := s.GetMulti(ctx, []string{"wb:b"})
	require.NoError(t, err)
	assert.Contains(t, vals, "wb:b")

	require.NoError(t, s.Clear(ctx, "wb:*"))
	exists, err := rc.Exists(ctx, "wb:b")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestReadThroughStrategyWithAllTiers(t *testing.T) {
	local, rc := newStrategyPair(t)
	loader := &stubLoader{data: map[string]interface{}{
		"rt:fromsource": "loaded",
		"rt:second":     "second",
	}}
	s := &ReadThroughStrategy{local: local, redis: rc, loader: loader}
	ctx := context.Background()

	// Miss everywhere: loader fills result and both cache tiers.
	got, err := s.Get(ctx, "rt:fromsource")
	require.NoError(t, err)
	assert.Equal(t, "loaded", got)
	exists, err := rc.Exists(ctx, "rt:fromsource")
	require.NoError(t, err)
	assert.True(t, exists, "loader results must be cached in Redis")

	// Loader error surfaces.
	loader.err = assertAnError
	_, err = s.Get(ctx, "rt:error")
	assert.ErrorIs(t, err, assertAnError)
	loader.err = nil

	// GetMulti: local hit, redis hit, loader fill.
	local.Set("rt:local", "L", time.Minute)
	require.NoError(t, rc.Set(ctx, "rt:redis", "R", time.Minute))
	vals, err := s.GetMulti(ctx, []string{"rt:local", "rt:redis", "rt:second", "rt:absent"})
	require.NoError(t, err)
	assert.Equal(t, "L", vals["rt:local"])
	assert.Equal(t, "R", jsonText(t, vals["rt:redis"]))
	assert.Equal(t, "second", vals["rt:second"], "loader-backed keys are included")
	assert.NotContains(t, vals, "rt:absent")

	// SetMulti, Delete, Clear.
	require.NoError(t, s.SetMulti(ctx, map[string]interface{}{"rt:m": "M"}, time.Minute))
	exists, err = rc.Exists(ctx, "rt:m")
	require.NoError(t, err)
	assert.True(t, exists)

	require.NoError(t, s.Delete(ctx, "rt:m"))
	exists, err = rc.Exists(ctx, "rt:m")
	require.NoError(t, err)
	assert.False(t, exists)

	require.NoError(t, s.Clear(ctx, "rt:*"))
	exists, err = rc.Exists(ctx, "rt:redis")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestCacheAsideStrategyWithRedis(t *testing.T) {
	local, rc := newStrategyPair(t)
	s := &CacheAsideStrategy{local: local, redis: rc}
	ctx := context.Background()

	// Cache-aside never loads from a source: misses are plain misses.
	got, err := s.Get(ctx, "ca:absent")
	require.NoError(t, err)
	assert.Nil(t, got)

	require.NoError(t, s.Set(ctx, "ca:a", "A", time.Minute))
	got, err = s.Get(ctx, "ca:a")
	require.NoError(t, err)
	assert.Equal(t, "A", got)

	// Redis-only entry readable through the strategy.
	bare := NewLocalCache(&LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour})
	defer bare.Stop()
	s2 := &CacheAsideStrategy{local: bare, redis: rc}
	got, err = s2.Get(ctx, "ca:a")
	require.NoError(t, err)
	assert.Equal(t, "A", jsonText(t, got))

	// ca:a was deleted from both tiers above; only a fresh set shows up.
	require.NoError(t, s.Set(ctx, "ca:a", "A", time.Minute))
	vals, err := s.GetMulti(ctx, []string{"ca:a", "ca:missing"})
	require.NoError(t, err)
	assert.Equal(t, map[string]interface{}{"ca:a": "A"}, vals)

	require.NoError(t, s.SetMulti(ctx, map[string]interface{}{"ca:b": "B"}, time.Minute))
	exists, err := rc.Exists(ctx, "ca:b")
	require.NoError(t, err)
	assert.True(t, exists)

	require.NoError(t, s.Delete(ctx, "ca:a"))
	exists, err = rc.Exists(ctx, "ca:a")
	require.NoError(t, err)
	assert.False(t, exists)

	require.NoError(t, s.Clear(ctx, "ca:*"))
	exists, err = rc.Exists(ctx, "ca:b")
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestManagerRedisInitFailure(t *testing.T) {
	_, err := NewManager(&ManagerConfig{
		EnableRedis: true,
		RedisConfig: &CacheConfig{RedisAddr: []string{"127.0.0.1:1"}, DialTimeout: 200 * time.Millisecond},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create Redis cache")
}

func TestGetClientClusterWithoutNode(t *testing.T) {
	rc := &RedisCache{isCluster: true}
	assert.Nil(t, rc.getClient(), "cluster mode without a cluster client has no client")
	_, err := rc.requireClient()
	assert.Error(t, err)
}
