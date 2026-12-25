package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStoppedLocal(t *testing.T, max int) *LocalCache {
	t.Helper()
	lc := NewLocalCache(&LocalCacheConfig{
		MaxSize:         max,
		DefaultTTL:      time.Minute,
		CleanupInterval: time.Hour, // long: the goroutine must not race the test
	})
	t.Cleanup(lc.Stop)
	return lc
}

func TestLocalCacheCleanupRemovesExpiredItems(t *testing.T) {
	lc := newStoppedLocal(t, 10)
	lc.Set("fresh", "v", time.Hour)
	lc.Set("stale", "v", time.Millisecond)
	time.Sleep(10 * time.Millisecond)

	lc.cleanup()

	_, found := lc.Get("fresh")
	assert.True(t, found, "unexpired items survive cleanup")
	_, found = lc.Get("stale")
	assert.False(t, found, "expired items must be removed by cleanup")
	assert.GreaterOrEqual(t, lc.GetStats().Evictions, int64(1))
}

func TestLocalCacheDefaultTTLUsedWhenZero(t *testing.T) {
	lc := newStoppedLocal(t, 10)
	lc.Set("k", "v", 0) // 0 means "use the configured default"
	_, found := lc.Get("k")
	assert.True(t, found)
}

func TestManagerInvalidatePatternClearsLocal(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)

	require.NoError(t, m.SetTicket(context.Background(), &CachedTicket{ID: 1, Title: "t"}))
	require.NoError(t, m.SetTicket(context.Background(), &CachedTicket{ID: 2, Title: "t"}))

	require.NoError(t, m.InvalidatePattern(context.Background(), "ticket:*"))

	got, err := m.GetTicket(context.Background(), 1)
	require.NoError(t, err)
	assert.Nil(t, got, "pattern invalidation must drop matching local keys")
}

func TestManagerWarmCacheCollectsFailures(t *testing.T) {
	sentinel := errors.New("warmup boom")
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
		WarmupFunctions: map[string]WarmupFunc{
			"ok":  func(context.Context, *Manager) error { return nil },
			"bad": func(context.Context, *Manager) error { return sentinel },
		},
	})
	require.NoError(t, err)

	err = m.WarmCache(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad")
	assert.Contains(t, err.Error(), sentinel.Error())
}

func TestManagerStrategyFallback(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal:     true,
		DefaultStrategy: "read-through",
		LocalConfig:     &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)

	// Unknown names fall back to the configured default.
	assert.NotNil(t, m.GetStrategy("no-such-strategy"))
	assert.IsType(t, &ReadThroughStrategy{}, m.GetStrategy("no-such-strategy"))

	// Without a configured default the fallback is cache-aside.
	m2, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)
	assert.IsType(t, &CacheAsideStrategy{}, m2.GetStrategy("nope"))
}

func TestManagerGetStatsHitRate(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 10, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)
	ctx := context.Background()

	require.NoError(t, m.SetUser(ctx, &CachedUser{ID: 5, Login: "u"}))
	_, err = m.GetUser(ctx, 5) // hit
	require.NoError(t, err)
	_, err = m.GetUser(ctx, 6) // miss
	require.NoError(t, err)

	stats := m.GetStats()
	assert.Equal(t, int64(1), stats.LocalHits)
	assert.Equal(t, int64(1), stats.LocalMisses)
	assert.InDelta(t, 0.5, stats.HitRate, 0.001)
}

func TestManagerLocalRoundTripsViaStrategies(t *testing.T) {
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 100, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)
	ctx := context.Background()

	require.NoError(t, m.SetSession(ctx, &CachedSession{ID: "s1", UserID: 9}))
	sess, err := m.GetSession(ctx, "s1")
	require.NoError(t, err)
	require.NotNil(t, sess)
	assert.Equal(t, "s1", sess.ID)

	require.NoError(t, m.InvalidateTicket(ctx, 42))

	require.NoError(t, m.SetSearchResults(ctx, "q", map[string]interface{}{"a": 1},
		&CachedSearchResults{TotalCount: 3}))
	res, err := m.GetSearchResults(ctx, "q", map[string]interface{}{"a": 1})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, 3, res.TotalCount)
}
