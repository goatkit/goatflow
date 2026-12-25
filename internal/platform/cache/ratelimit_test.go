package cache

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTakeRateLimitToken_Guards(t *testing.T) {
	var nilCache *RedisCache
	_, _, _, err := nilCache.TakeRateLimitToken(context.Background(), "k", 10, time.Minute)
	require.Error(t, err)

	emptyCache := &RedisCache{}
	_, _, _, err = emptyCache.TakeRateLimitToken(context.Background(), "k", 10, time.Minute)
	require.Error(t, err)

	allowed, rem, retry, err := nilCache.TakeRateLimitToken(context.Background(), "k", 0, time.Minute)
	require.NoError(t, err)
	assert.True(t, allowed)
	assert.Equal(t, 0, rem)
	assert.Equal(t, time.Duration(0), retry)

	allowed, rem, retry, err = nilCache.TakeRateLimitToken(context.Background(), "k", 10, 0)
	require.NoError(t, err)
	assert.True(t, allowed)
	assert.Equal(t, 0, rem)
	assert.Equal(t, time.Duration(0), retry)
}

func TestTakeRateLimitToken_LiveValkey(t *testing.T) {
	rc := newLiveRedisCache(t)

	ctx := context.Background()
	key := "user:1"
	for i := range 3 {
		allowed, rem, retry, err := rc.TakeRateLimitToken(ctx, key, 3, time.Minute)
		require.NoError(t, err)
		assert.True(t, allowed, "request %d should be allowed", i+1)
		assert.Equal(t, 2-i, rem)
		assert.Equal(t, time.Duration(0), retry)
	}

	allowed, rem, retry, err := rc.TakeRateLimitToken(ctx, key, 3, time.Minute)
	require.NoError(t, err)
	assert.False(t, allowed)
	assert.Equal(t, 0, rem)
	assert.GreaterOrEqual(t, retry, time.Second)
}
