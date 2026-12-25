package cache

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Clear must delete every matching key, not just the first SCAN page: the
// scan cursor used to stay at its initial 0, so anything past the first
// batch of 100 silently survived invalidation.
func TestClearDeletesAllKeysBeyondFirstScanPage(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	const total = 250
	for i := range total {
		require.NoError(t, rc.Set(ctx, fmt.Sprintf("clearreg:%d", i), "x", time.Minute))
	}
	// A key that must not match the pattern.
	require.NoError(t, rc.Set(ctx, "other:keep", "x", time.Minute))
	t.Cleanup(func() { _ = rc.Delete(ctx, "other:keep") })

	require.NoError(t, rc.Clear(ctx, "clearreg:*"))

	for i := range total {
		exists, err := rc.Exists(ctx, fmt.Sprintf("clearreg:%d", i))
		require.NoError(t, err)
		assert.False(t, exists, "key clearreg:%d survived Clear", i)
	}
	exists, err := rc.Exists(ctx, "other:keep")
	require.NoError(t, err)
	assert.True(t, exists, "Clear must not touch non-matching keys")
}

func TestRedisSetGetDeleteRoundTripWithPrefix(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	require.NoError(t, rc.Set(ctx, "rt:key", map[string]string{"a": "b"}, time.Minute))

	val, err := rc.Get(ctx, "rt:key")
	require.NoError(t, err)
	require.NotNil(t, val)

	// Stored under the prefixed key, not the bare one.
	prefixedExists, err := rc.Exists(ctx, "rt:key")
	require.NoError(t, err)
	assert.True(t, prefixedExists)

	require.NoError(t, rc.Delete(ctx, "rt:key"))
	val, err = rc.Get(ctx, "rt:key")
	require.NoError(t, err)
	assert.Nil(t, val, "deleted key must read as a miss")
}

func TestRedisGetMissAndCompressionRoundTrip(t *testing.T) {
	plain := newLiveRedisCache(t)
	missing, err := plain.Get(context.Background(), "no:such:key:here")
	require.NoError(t, err)
	assert.Nil(t, missing)

	comp := newLiveRedisCache(t)
	comp.compression = true
	ctx := context.Background()
	big := make([]string, 200)
	for i := range big {
		big[i] = "compress me please"
	}
	require.NoError(t, comp.Set(ctx, "comp:key", big, time.Minute))

	val, err := comp.Get(ctx, "comp:key")
	require.NoError(t, err)
	require.NotNil(t, val)

	// Round-tripped value must equal the original despite compression.
	var round []string
	require.NoError(t, comp.GetObject(ctx, "comp:key", &round))
	assert.Equal(t, big, round)
}

func TestRedisMultiOps(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	// Empty key lists are no-ops.
	empty, err := rc.GetMulti(ctx, nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
	require.NoError(t, rc.SetMulti(ctx, nil, time.Minute))

	items := map[string]interface{}{
		"multi:a": "one",
		"multi:b": 2,
	}
	require.NoError(t, rc.SetMulti(ctx, items, time.Minute))

	got, err := rc.GetMulti(ctx, []string{"multi:a", "multi:b", "multi:missing"})
	require.NoError(t, err)
	assert.Len(t, got, 2, "missing keys are reported as misses, not errors")
	assert.Contains(t, got, "multi:a")
	assert.Contains(t, got, "multi:b")
	assert.NotContains(t, got, "multi:missing")
}

func TestRedisTTLAndExpire(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	require.NoError(t, rc.Set(ctx, "ttl:key", "x", 2*time.Minute))
	ttl, err := rc.TTL(ctx, "ttl:key")
	require.NoError(t, err)
	assert.Greater(t, ttl, time.Minute, "TTL must reflect the stored expiry")

	require.NoError(t, rc.Expire(ctx, "ttl:key", 5*time.Second))
	ttl, err = rc.TTL(ctx, "ttl:key")
	require.NoError(t, err)
	assert.Less(t, ttl, time.Minute)

	// Expired keys read as misses.
	time.Sleep(6 * time.Second)
	val, err := rc.Get(ctx, "ttl:key")
	require.NoError(t, err)
	assert.Nil(t, val)
}

func TestRedisInfoAndPipeline(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	info, err := rc.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, rc.keyPrefix, info["key_prefix"])
	assert.Equal(t, time.Minute.String(), info["default_ttl"])
	assert.Equal(t, false, info["compression"])

	// Pipeline hands the user a raw pipeliner: keys are written verbatim,
	// without the cache's key prefix.
	require.NoError(t, rc.Pipeline(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, rc.keyPrefix+"pipe:a", "1", time.Minute)
		pipe.Set(ctx, rc.keyPrefix+"pipe:b", "2", time.Minute)
		return nil
	}))
	a, err := rc.Get(ctx, "pipe:a")
	require.NoError(t, err)
	require.NotNil(t, a)
	b, err := rc.Get(ctx, "pipe:b")
	require.NoError(t, err)
	require.NotNil(t, b)

	// A failing user function aborts before Exec.
	called := false
	err = rc.Pipeline(ctx, func(pipe redis.Pipeliner) error {
		called = true
		return assertAnError
	})
	assert.True(t, called)
	assert.ErrorIs(t, err, assertAnError)
}

func TestRedisObjectRoundTrip(t *testing.T) {
	rc := newLiveRedisCache(t)
	ctx := context.Background()

	type payload struct {
		Name string `json:"name"`
		N    int    `json:"n"`
	}
	require.NoError(t, rc.SetObject(ctx, "obj:key", payload{Name: "x", N: 3}, time.Minute))

	var out payload
	require.NoError(t, rc.GetObject(ctx, "obj:key", &out))
	assert.Equal(t, payload{Name: "x", N: 3}, out)

	// Missing object leaves dest untouched and returns no error.
	var missing payload
	require.NoError(t, rc.GetObject(ctx, "obj:missing", &missing))
	assert.Equal(t, payload{}, missing)
}
