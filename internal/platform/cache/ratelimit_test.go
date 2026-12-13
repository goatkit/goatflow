package cache

import (
	"context"
	"fmt"
	"net"
	"os"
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
	host := os.Getenv("VALKEY_HOST")
	if host == "" {
		host = os.Getenv("REDIS_HOST")
	}
	if host == "" {
		host = "127.0.0.1"
	}
	port := os.Getenv("VALKEY_TEST_PORT")
	if port == "" {
		port = os.Getenv("REDIS_PORT")
	}
	if port == "" {
		port = "6379"
	}
	addr := net.JoinHostPort(host, port)
	conn, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
	if err != nil {
		t.Skipf("valkey not reachable at %s: %v", addr, err)
	}
	_ = conn.Close()

	rc, err := NewRedisCache(&CacheConfig{
		RedisAddr:     []string{addr},
		RedisPassword: os.Getenv("TEST_REDIS_PASSWORD"),
		KeyPrefix:     fmt.Sprintf("test:%d:", time.Now().UnixNano()),
		DefaultTTL:    time.Minute,
		DialTimeout:   time.Second,
		ReadTimeout:   time.Second,
		WriteTimeout:  time.Second,
	})
	if err != nil {
		t.Skipf("valkey client init failed at %s: %v", addr, err)
	}
	defer func() { _ = rc.Close() }()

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
