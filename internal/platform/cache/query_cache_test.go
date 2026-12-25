package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newQueryCache(t *testing.T) (*QueryCache, *RedisCache) {
	t.Helper()
	rc := newLiveRedisCache(t)
	qc := NewQueryCache(&QueryCacheConfig{RedisCache: rc, DefaultTTL: 90 * time.Second})
	return qc, rc
}

func TestQueryCacheSetGetRoundTrip(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()
	query := "SELECT id FROM ticket WHERE queue_id = ?"
	result := []interface{}{"a", "b", "c"}

	require.NoError(t, qc.Set(ctx, query, result, 7))

	got, err := qc.Get(ctx, query, 7)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, query, got.Query)
	assert.Equal(t, 3, got.Count, "slice results are counted")
	assert.False(t, got.ExpiresAt.IsZero())
	assert.True(t, got.ExpiresAt.After(time.Now()), "ticket queries get a 30s TTL")
}

func TestQueryCacheGetMissReturnsNil(t *testing.T) {
	qc, _ := newQueryCache(t)
	got, err := qc.Get(context.Background(), "SELECT * FROM nowhere_table", 1)
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestQueryCacheIgnoresAndRemovesExpiredEntry(t *testing.T) {
	qc, rc := newQueryCache(t)
	ctx := context.Background()
	query := "SELECT * FROM queue"
	key := qc.buildQueryKey(query)

	// Plant an entry that is already expired.
	stale := &QueryResult{
		Query:     query,
		Result:    "stale",
		CachedAt:  time.Now().Add(-time.Hour),
		ExpiresAt: time.Now().Add(-time.Minute),
	}
	require.NoError(t, rc.SetObject(ctx, key, stale, time.Minute))

	got, err := qc.Get(ctx, query)
	require.NoError(t, err)
	assert.Nil(t, got, "expired entries must not be served")

	// Best-effort delete of the stale key.
	exists, err := rc.Exists(ctx, key)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestQueryCacheGetOrSetCachesAndServes(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()
	query := "SELECT count(*) FROM users"

	calls := 0
	executor := func() (interface{}, error) {
		calls++
		return "first", nil
	}
	first, err := qc.GetOrSet(ctx, query, nil, executor)
	require.NoError(t, err)
	assert.Equal(t, "first", first)

	// Second call must be served from cache: the executor would now return
	// a different value, so a cache hit is observable in the result.
	second, err := qc.GetOrSet(ctx, query, nil, func() (interface{}, error) {
		calls++
		return "second", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "first", second, "cached value must win over a fresh execution")
	assert.Equal(t, 1, calls)
}

func TestQueryCacheGetOrSetPropagatesExecutorError(t *testing.T) {
	qc, _ := newQueryCache(t)
	query := "SELECT * FROM ticket"
	got, err := qc.GetOrSet(context.Background(), query, nil, func() (interface{}, error) {
		return nil, assertAnError
	})
	assert.ErrorIs(t, err, assertAnError)
	assert.Nil(t, got)

	// Nothing was cached, so the next call executes again.
	got, err = qc.GetOrSet(context.Background(), query, nil, func() (interface{}, error) {
		return "fresh", nil
	})
	require.NoError(t, err)
	assert.Equal(t, "fresh", got)
}

var assertAnError = errors.New("query cache test error")

func TestQueryCacheWarmUpSkipsFailures(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()

	err := qc.WarmUp(ctx, []WarmUpQuery{
		{Query: "SELECT * FROM ticket", Executor: func() (interface{}, error) {
			return nil, assertAnError
		}},
		{Query: "SELECT * FROM ticket"}, // no executor
		{Query: "SELECT * FROM queue", Args: []interface{}{3}, Executor: func() (interface{}, error) {
			return []interface{}{"q"}, nil
		}},
	})
	require.NoError(t, err, "warm-up continues past failures")

	got, err := qc.Get(ctx, "SELECT * FROM queue", 3)
	require.NoError(t, err)
	require.NotNil(t, got, "successful warm-up entries are cached")
}

func TestQueryCacheInvalidateTable(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()

	ticketQuery := "SELECT * FROM ticket WHERE id = ?"
	otherQuery := "SELECT * FROM users WHERE id = ?"
	require.NoError(t, qc.Set(ctx, ticketQuery, "t", 1))
	require.NoError(t, qc.Set(ctx, otherQuery, "q", 1))

	require.NoError(t, qc.InvalidateTable(ctx, "ticket"))

	got, err := qc.Get(ctx, ticketQuery, 1)
	require.NoError(t, err)
	assert.Nil(t, got, "ticket invalidation must drop the ticket query key")

	got, err = qc.Get(ctx, otherQuery, 1)
	require.NoError(t, err)
	assert.NotNil(t, got, "unrelated queries survive table invalidation")
}

func TestQueryCacheInvalidateAll(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()
	require.NoError(t, qc.Set(ctx, "SELECT * FROM ticket", "t", 1))
	require.NoError(t, qc.Set(ctx, "SELECT * FROM users", "u", 1))

	require.NoError(t, qc.InvalidateAll(ctx))

	got, err := qc.Get(ctx, "SELECT * FROM ticket")
	require.NoError(t, err)
	assert.Nil(t, got)
	got, err = qc.Get(ctx, "SELECT * FROM users")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestQueryCacheStats(t *testing.T) {
	qc, _ := newQueryCache(t)
	stats, err := qc.GetStats(context.Background())
	require.NoError(t, err)
	assert.Contains(t, stats, "redis_info")
	assert.Contains(t, stats, "query_count")
	assert.Equal(t, "1m30s", stats["default_ttl"])
}

func TestQueryCacheKeyNormalizationAndTableExtraction(t *testing.T) {
	qc := &QueryCache{invalidations: map[string][]string{}}

	// Same query modulo case/whitespace collapses to the same key.
	assert.Equal(t,
		qc.buildQueryKey("SELECT * FROM   ticket WHERE id = 1"),
		qc.buildQueryKey("select * from ticket where id = 1"),
		"key must be case/space insensitive for the same query")
	// Different args must not collide.
	assert.NotEqual(t,
		qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 1),
		qc.buildQueryKey("SELECT * FROM ticket WHERE id = ?", 2))

	assert.Equal(t, "ticket", qc.extractTableName("select * from ticket where id = 1"))
	assert.Equal(t, "users", qc.extractTableName("UPDATE users SET x = 1"))
	assert.Equal(t, "article", qc.extractTableName("INSERT INTO article (a) VALUES (1)"))
	assert.Equal(t, "history", qc.extractTableName("DELETE FROM history WHERE id = 1"))
	assert.Equal(t, "unknown", qc.extractTableName("select 1"))
}

func TestQueryCacheDeterminesTTLLayers(t *testing.T) {
	qc := &QueryCache{defaultTTL: 42 * time.Second}
	assert.Equal(t, 30*time.Second, qc.determineTTL("SELECT * FROM ticket"))
	assert.Equal(t, 30*time.Second, qc.determineTTL("select * from tickets where id=1"), "plural tickets still short TTL")
	assert.NotEqual(t, 30*time.Second, qc.determineTTL("SELECT * FROM ticket_history"), "history is not ticket TTL")
	assert.Equal(t, 5*time.Minute, qc.determineTTL("SELECT * FROM users"))
	assert.Equal(t, 5*time.Minute, qc.determineTTL("SELECT * FROM customer_user"))
	assert.Equal(t, 30*time.Minute, qc.determineTTL("SELECT * FROM queue"))
	assert.Equal(t, 30*time.Minute, qc.determineTTL("SELECT * FROM role"))
	assert.Equal(t, 30*time.Minute, qc.determineTTL("SELECT * FROM sysconfig"))
	assert.Equal(t, 1*time.Hour, qc.determineTTL("SELECT * FROM ticket_history"))
	assert.Equal(t, 1*time.Hour, qc.determineTTL("SELECT * FROM some_log"))
	assert.Equal(t, 42*time.Second, qc.determineTTL("SELECT * FROM misc_table"), "falls back to default TTL")
}

func TestCacheableQueryExecute(t *testing.T) {
	qc, _ := newQueryCache(t)
	ctx := context.Background()
	query := "SELECT * FROM queue WHERE id = ?"

	// No executor is an error, not a panic.
	cq := qc.NewCacheableQuery(query, []interface{}{1})
	_, err := cq.Execute(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no executor")

	calls := 0
	cq = cq.WithTTL(time.Minute).WithExecutor(func() (interface{}, error) {
		calls++
		return "row", nil
	})
	got, err := cq.Execute(ctx)
	require.NoError(t, err)
	assert.Equal(t, "row", got)

	got, err = cq.Execute(ctx)
	require.NoError(t, err)
	assert.Equal(t, "row", got, "second Execute is served from cache")
	assert.Equal(t, 1, calls)

	require.NoError(t, cq.Invalidate(ctx))
	got, err = cq.Execute(ctx)
	require.NoError(t, err)
	assert.Equal(t, "row", got)
	assert.Equal(t, 2, calls, "invalidate forces re-execution")
}
