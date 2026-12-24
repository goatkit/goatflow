package cache

import (
	"context"
	"testing"
	"time"
)

func TestNewRedisCacheNilAndEmptyConfig(t *testing.T) {
	if _, err := NewRedisCache(nil); err == nil {
		t.Fatal("nil config must return error, not panic")
	}
	if _, err := NewRedisCache(&CacheConfig{}); err == nil {
		t.Fatal("empty RedisAddr must return error, not panic")
	}
	if _, err := NewRedisCache(&CacheConfig{ClusterMode: true}); err == nil {
		t.Fatal("cluster mode with empty RedisAddr must return error, not panic")
	}
}

func TestNewRedisCacheWiresMaxRetriesAndMaxConnAge(t *testing.T) {
	cfg := &CacheConfig{
		RedisAddr:    []string{"127.0.0.1:6379"},
		MaxRetries:   7,
		MaxConnAge:   42 * time.Second,
		DialTimeout:  time.Second,
		ReadTimeout:  time.Second,
		WriteTimeout: time.Second,
	}
	standalone := newStandaloneClient(cfg)
	defer func() { _ = standalone.Close() }()
	opts := standalone.Options()
	if opts.MaxRetries != 7 {
		t.Fatalf("standalone MaxRetries = %d, want 7", opts.MaxRetries)
	}
	if opts.ConnMaxLifetime != 42*time.Second {
		t.Fatalf("standalone ConnMaxLifetime = %v, want 42s (MaxConnAge)", opts.ConnMaxLifetime)
	}

	cluster := newClusterClient(cfg)
	defer func() { _ = cluster.Close() }()
	copts := cluster.Options()
	if copts.MaxRetries != 7 {
		t.Fatalf("cluster MaxRetries = %d, want 7", copts.MaxRetries)
	}
	if copts.ConnMaxLifetime != 42*time.Second {
		t.Fatalf("cluster ConnMaxLifetime = %v, want 42s (MaxConnAge)", copts.ConnMaxLifetime)
	}
}

// Double construction against an unreachable server must return errors
// (ping fails) but never panic on duplicate metric registration.
func TestNewRedisCacheTwiceDoesNotPanic(t *testing.T) {
	cfg := &CacheConfig{
		RedisAddr:   []string{"127.0.0.1:1"},
		DialTimeout: 100 * time.Millisecond,
		ReadTimeout: 100 * time.Millisecond,
	}
	for i := 0; i < 2; i++ {
		if _, err := NewRedisCache(cfg); err == nil {
			t.Fatalf("call %d: expected connection error", i)
		}
	}
	if sharedMetrics == nil {
		t.Fatal("shared metrics not initialised")
	}
}

func TestRedisCacheNilClientMethodsReturnErrors(t *testing.T) {
	ctx := context.Background()
	var nilCache *RedisCache
	if _, err := nilCache.Get(ctx, "k"); err == nil {
		t.Fatal("nil cache Get must error, not panic")
	}
	if err := nilCache.Set(ctx, "k", "v", time.Minute); err == nil {
		t.Fatal("nil cache Set must error, not panic")
	}
	if err := nilCache.Close(); err == nil {
		t.Fatal("nil cache Close must error, not panic")
	}
	zero := &RedisCache{}
	if _, err := zero.Get(ctx, "k"); err == nil {
		t.Fatal("zero-value cache Get must error, not panic")
	}
	if _, err := zero.TTL(ctx, "k"); err == nil {
		t.Fatal("zero-value cache TTL must error, not panic")
	}
	if err := zero.Expire(ctx, "k", time.Minute); err == nil {
		t.Fatal("zero-value cache Expire must error, not panic")
	}
	if err := zero.Close(); err == nil {
		t.Fatal("zero-value cache Close must error, not panic")
	}
}
