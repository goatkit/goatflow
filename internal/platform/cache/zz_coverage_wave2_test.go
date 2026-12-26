package cache

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave2Local(t *testing.T) *LocalCache {
	t.Helper()
	lc := NewLocalCache(&LocalCacheConfig{MaxSize: 100, DefaultTTL: time.Minute, CleanupInterval: time.Hour})
	t.Cleanup(lc.Stop)
	return lc
}

func TestWave2LocalOnlyStrategies(t *testing.T) {
	ctx := context.Background()
	local := wave2Local(t)

	wt := &WriteThroughStrategy{local: local}
	require.NoError(t, wt.Set(ctx, "k1", "v1", time.Minute))
	v, err := wt.Get(ctx, "k1")
	require.NoError(t, err)
	assert.Equal(t, "v1", v)
	v, err = wt.Get(ctx, "missing")
	require.NoError(t, err)
	assert.Nil(t, v)

	require.NoError(t, wt.SetMulti(ctx, map[string]interface{}{"a": 1, "b": 2}, time.Minute))
	multi, err := wt.GetMulti(ctx, []string{"a", "b", "missing"})
	require.NoError(t, err)
	assert.Equal(t, 1, multi["a"])
	assert.Equal(t, 2, multi["b"])
	_, ok := multi["missing"]
	assert.False(t, ok)

	require.NoError(t, wt.Delete(ctx, "k1"))
	_, err = wt.Get(ctx, "k1")
	require.NoError(t, err)
	require.NoError(t, wt.Clear(ctx, "*"))
	assert.Equal(t, int64(0), local.GetStats().Size)

	// WriteBehind: local reads hit immediately; Set is synchronous locally.
	wb := &WriteBehindStrategy{local: local, queue: make(chan *CacheItem, 10)}
	require.NoError(t, wb.Set(ctx, "wb", "queued", time.Minute))
	v, err = wb.Get(ctx, "wb")
	require.NoError(t, err)
	assert.Equal(t, "queued", v)
	require.NoError(t, wb.Delete(ctx, "wb"))
	require.NoError(t, wb.SetMulti(ctx, map[string]interface{}{"x": "y"}, time.Minute))
	multi, err = wb.GetMulti(ctx, []string{"x"})
	require.NoError(t, err)
	assert.Equal(t, "y", multi["x"])
	require.NoError(t, wb.Clear(ctx, "*"))

	// ReadThrough with no loader: miss returns nil, not an error.
	rt := &ReadThroughStrategy{local: local}
	require.NoError(t, rt.Set(ctx, "rt", "val", time.Minute))
	v, err = rt.Get(ctx, "rt")
	require.NoError(t, err)
	assert.Equal(t, "val", v)
	v, err = rt.Get(ctx, "absent")
	require.NoError(t, err)
	assert.Nil(t, v)
	require.NoError(t, rt.SetMulti(ctx, map[string]interface{}{"p": 1}, time.Minute))
	multi, err = rt.GetMulti(ctx, []string{"p", "absent"})
	require.NoError(t, err)
	assert.Equal(t, 1, multi["p"])
	require.NoError(t, rt.Delete(ctx, "rt"))
	require.NoError(t, rt.Clear(ctx, "*"))

	// CacheAside behaves like local-only.
	ca := &CacheAsideStrategy{local: local}
	require.NoError(t, ca.Set(ctx, "ca", "z", time.Minute))
	v, err = ca.Get(ctx, "ca")
	require.NoError(t, err)
	assert.Equal(t, "z", v)
	require.NoError(t, ca.SetMulti(ctx, map[string]interface{}{"q": 9}, time.Minute))
	multi, err = ca.GetMulti(ctx, []string{"q"})
	require.NoError(t, err)
	assert.Equal(t, 9, multi["q"])
	require.NoError(t, ca.Delete(ctx, "ca"))
	require.NoError(t, ca.Clear(ctx, "*"))

	// Fully nil strategies are no-ops returning nil.
	empty := &WriteThroughStrategy{}
	require.NoError(t, empty.Set(ctx, "k", "v", time.Minute))
	v, err = empty.Get(ctx, "k")
	require.NoError(t, err)
	assert.Nil(t, v)
	require.NoError(t, empty.Delete(ctx, "k"))
	require.NoError(t, empty.Clear(ctx, "*"))
}

func TestWave2ReadThroughLoader(t *testing.T) {
	ctx := context.Background()
	local := wave2Local(t)
	rt := &ReadThroughStrategy{
		local:  local,
		loader: &wave2Loader{values: map[string]interface{}{"loaded": "from-source"}},
	}
	v, err := rt.Get(ctx, "loaded")
	require.NoError(t, err)
	assert.Equal(t, "from-source", v)
	// Second read is served from local cache.
	v, err = rt.Get(ctx, "loaded")
	require.NoError(t, err)
	assert.Equal(t, "from-source", v)

	multi, err := rt.GetMulti(ctx, []string{"loaded", "other"})
	require.NoError(t, err)
	assert.Equal(t, "from-source", multi["loaded"])
	assert.Equal(t, "multi-value", multi["other"])
}

type wave2Loader struct{ values map[string]interface{} }

func (l *wave2Loader) Load(ctx context.Context, key string) (interface{}, error) {
	if v, ok := l.values[key]; ok {
		return v, nil
	}
	return nil, nil
}
func (l *wave2Loader) LoadMulti(ctx context.Context, keys []string) (map[string]interface{}, error) {
	out := map[string]interface{}{}
	for _, k := range keys {
		if v, ok := l.values[k]; ok {
			out[k] = v
		} else {
			out[k] = "multi-value"
		}
	}
	return out, nil
}

func TestWave2ManagerLocalOnlyRoundTrips(t *testing.T) {
	ctx := context.Background()
	m, err := NewManager(&ManagerConfig{
		EnableLocal: true,
		LocalConfig: &LocalCacheConfig{MaxSize: 100, DefaultTTL: time.Minute, CleanupInterval: time.Hour},
	})
	require.NoError(t, err)
	defer m.localCache.Stop()

	ticket := &CachedTicket{ID: 42, Title: "Wave2 ticket"}
	require.NoError(t, m.SetTicket(ctx, ticket))
	got, err := m.GetTicket(ctx, 42)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "Wave2 ticket", got.Title)
	got, err = m.GetTicket(ctx, 999)
	require.NoError(t, err)
	assert.Nil(t, got)
	require.NoError(t, m.InvalidateTicket(ctx, 42))
	got, err = m.GetTicket(ctx, 42)
	require.NoError(t, err)
	assert.Nil(t, got)

	user := &CachedUser{ID: 7, Login: "wave2"}
	require.NoError(t, m.SetUser(ctx, user))
	gotUser, err := m.GetUser(ctx, 7)
	require.NoError(t, err)
	require.NotNil(t, gotUser)
	assert.Equal(t, "wave2", gotUser.Login)

	sess := &CachedSession{ID: "s1", UserID: 7}
	require.NoError(t, m.SetSession(ctx, sess))
	gotSess, err := m.GetSession(ctx, "s1")
	require.NoError(t, err)
	require.NotNil(t, gotSess)
	assert.Equal(t, 7, gotSess.UserID)

	results := &CachedSearchResults{Query: "hello", TotalCount: 1}
	require.NoError(t, m.SetSearchResults(ctx, "hello", map[string]interface{}{"queue": 1}, results))
	gotRes, err := m.GetSearchResults(ctx, "hello", map[string]interface{}{"queue": 1})
	require.NoError(t, err)
	require.NotNil(t, gotRes)
	assert.Equal(t, 1, gotRes.TotalCount)

	// Unknown strategy falls back to cache-aside.
	assert.NotNil(t, m.GetStrategy("does-not-exist"))
	assert.NotNil(t, m.GetStrategy("write-through"))
	assert.NotNil(t, m.GetStats())
	require.NoError(t, m.InvalidatePattern(ctx, "ticket:*"))
	require.NoError(t, m.InvalidateAll(ctx))
}
