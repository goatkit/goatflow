package cache

import (
	"fmt"
	"net"
	"os"
	"testing"
	"time"
)

// liveValkeyAddr resolves a Valkey/Redis endpoint reachable from the test
// environment: explicit env override first, then the compose test stack's
// valkey service, then localhost.
func liveValkeyAddr(t *testing.T) string {
	t.Helper()
	if host := os.Getenv("VALKEY_HOST"); host != "" {
		port := os.Getenv("VALKEY_TEST_PORT")
		if port == "" {
			port = "6379"
		}
		return net.JoinHostPort(host, port)
	}
	if host := os.Getenv("REDIS_HOST"); host != "" {
		port := os.Getenv("REDIS_PORT")
		if port == "" {
			port = "6379"
		}
		return net.JoinHostPort(host, port)
	}
	for _, addr := range []string{
		net.JoinHostPort("goatflow-valkey-test", "6379"),
		"127.0.0.1:6379",
	} {
		conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return addr
		}
	}
	t.Skipf("no valkey reachable")
	t.FailNow()
	return ""
}

// newLiveRedisCache returns a RedisCache against the test Valkey with a
// unique key prefix, or skips the test when no server is reachable.
func newLiveRedisCache(t *testing.T) *RedisCache {
	t.Helper()
	addr := liveValkeyAddr(t)
	rc, err := NewRedisCache(&CacheConfig{
		RedisAddr:     []string{addr},
		RedisPassword: os.Getenv("TEST_REDIS_PASSWORD"),
		KeyPrefix:     fmt.Sprintf("ut:%d:", time.Now().UnixNano()),
		DefaultTTL:    time.Minute,
		DialTimeout:   2 * time.Second,
		ReadTimeout:   2 * time.Second,
		WriteTimeout:  2 * time.Second,
	})
	if err != nil {
		t.Skipf("valkey client init failed at %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = rc.Close() })
	return rc
}
