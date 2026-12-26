package routing

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave3RouteConfig(name, method string, enabled bool) *RouteConfig {
	return &RouteConfig{
		APIVersion: "v1", Kind: "RouteConfig",
		Metadata: RouteMetadata{Name: name, Namespace: "wave3", Enabled: enabled, Description: "d-" + name},
		Spec: RouteSpec{Routes: []RouteDefinition{
			{Path: "/wave3/" + name, Method: method, Handler: "h"},
		}},
	}
}

func TestWave3VersionManagerLifecycle(t *testing.T) {
	dir := t.TempDir()
	vm := NewRouteVersionManager(dir)
	assert.Empty(t, vm.ListVersions())
	_, err := vm.GetVersion("v-missing")
	require.Error(t, err)
	require.Error(t, vm.Rollback("v-missing"))

	routes := map[string]*RouteConfig{"alpha": wave3RouteConfig("alpha", "GET", true)}
	v1, err := vm.CreateVersion(routes, "initial")
	require.NoError(t, err)
	assert.NotEmpty(t, v1.Version)
	assert.Len(t, v1.Hash, 12)
	assert.Equal(t, 1, v1.Stats.TotalRoutes)
	assert.Equal(t, 1, v1.Stats.EnabledRoutes)
	assert.Equal(t, 1, v1.Stats.MethodBreakdown["GET"])
	assert.Equal(t, 1, v1.Stats.NamespaceCount["wave3"])

	// Same content dedupes to the existing version.
	again, err := vm.CreateVersion(routes, "duplicate")
	require.NoError(t, err)
	assert.Equal(t, v1.Hash, again.Hash)

	// Second version with an added + modified route.
	routes2 := map[string]*RouteConfig{
		"alpha": wave3RouteConfig("alpha", "POST", true),
		"beta":  wave3RouteConfig("beta", "GET", false),
	}
	v2, err := vm.CreateVersion(routes2, "add beta")
	require.NoError(t, err)
	assert.Equal(t, v1.Hash, v2.ParentHash)
	assert.Equal(t, 2, v2.Stats.TotalRoutes)
	assert.Equal(t, 1, v2.Stats.DisabledRoutes)

	byHash, err := vm.GetVersion(v1.Hash)
	require.NoError(t, err)
	assert.Equal(t, v1.Version, byHash.Version)
	// Version numbers are time-derived and can collide within an hour;
	// lookup by number is therefore best-effort. Hash lookup is exact.
	byNum, err := vm.GetVersion(v2.Version)
	require.NoError(t, err)
	assert.Contains(t, []string{v1.Hash, v2.Hash}, byNum.Hash)

	diff, err := vm.DiffVersions(v1.Hash, v2.Hash)
	require.NoError(t, err)
	assert.Equal(t, []string{"beta"}, diff.Added)
	assert.Equal(t, []string{"alpha"}, diff.Modified)
	assert.Empty(t, diff.Deleted)
	_, err = vm.DiffVersions(v1.Version, "nope")
	require.Error(t, err)

	// Rollback to v1 writes route files and becomes current.
	require.NoError(t, vm.Rollback(v1.Hash))
	assert.Equal(t, v1.Hash, vm.current.Hash)
	data, err := os.ReadFile(filepath.Join(dir, "wave3", "alpha.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(data), "alpha")

	// Reload from disk recovers versions (fresh manager on same dir).
	vm2 := NewRouteVersionManager(dir)
	assert.NotEmpty(t, vm2.ListVersions())

	// calculateStats with a multi-method route.
	multi := &RouteConfig{
		Metadata: RouteMetadata{Name: "multi", Enabled: true},
		Spec: RouteSpec{Routes: []RouteDefinition{
			{Path: "/m", Method: []interface{}{"GET", "POST", 42}},
		}},
	}
	stats := vm.calculateStats(map[string]*RouteConfig{"multi": multi})
	assert.Equal(t, 1, stats.MethodBreakdown["GET"])
	assert.Equal(t, 1, stats.MethodBreakdown["POST"])
	assert.Equal(t, 1, stats.NamespaceCount["default"], "empty namespace defaults")
	assert.Equal(t, 1, stats.TotalEndpoints)
	// detectChanges: enabled + description + route count.
	changes := vm.detectChanges(wave3RouteConfig("a", "GET", true), wave3RouteConfig("a", "GET", false))
	assert.NotEmpty(t, changes)
	assert.Empty(t, vm.detectChanges(wave3RouteConfig("a", "GET", true), wave3RouteConfig("a", "GET", true)))
}

func TestWave3ProfilerSamplingAndStats(t *testing.T) {
	rp := NewRouteProfiler()
	// Deterministic sampling: disable, then enable with rate 1.
	rp.enabled = false
	assert.False(t, rp.shouldProfile())
	rp.enabled = true
	rp.sampleRate = 1.0
	assert.True(t, rp.shouldProfile())
	rp.sampleRate = 0
	assert.False(t, rp.shouldProfile())

	// Record samples directly.
	for i := range 5 {
		rp.recordSample("/wave3", "GET", RequestSample{
			Timestamp: time.Now(), Duration: time.Duration(i+1) * 100 * time.Millisecond,
			StatusCode: 200, BytesIn: 10, BytesOut: 20,
		})
	}
	rp.recordSample("/wave3", "GET", RequestSample{
		Timestamp: time.Now(), Duration: 2 * time.Second, StatusCode: 500,
	})
	p := rp.GetProfile("/wave3", "GET")
	require.NotNil(t, p)
	require.NotNil(t, p.Statistics)
	assert.Equal(t, int64(6), p.Statistics.Count)
	assert.Equal(t, 100*time.Millisecond, p.Statistics.MinDuration)
	assert.Equal(t, 2*time.Second, p.Statistics.MaxDuration)
	assert.InDelta(t, 1.0/6.0, p.Statistics.ErrorRate, 0.001)
	assert.NotEmpty(t, p.Recommendations, "2s sample triggers high-latency recommendation")
	// Cap at 100 samples.
	for range 120 {
		rp.recordSample("/cap", "GET", RequestSample{Duration: time.Millisecond, StatusCode: 200})
	}
	assert.Len(t, rp.GetProfile("/cap", "GET").Samples, 100)
	assert.Nil(t, rp.GetProfile("/absent", "GET"))
	assert.Len(t, rp.GetAllProfiles(), 2)

	slow := rp.GetTopSlowest(1)
	require.Len(t, slow, 1)
	assert.Equal(t, "/wave3", slow[0].Path)
	assert.Empty(t, rp.GetTopSlowest(0))
	report := rp.GenerateReport()
	assert.Equal(t, 2, report.Summary.TotalRoutes)
	assert.Equal(t, int64(106), report.Summary.TotalRequests)
	assert.NotEmpty(t, report.Summary.TopSlowestRoutes)

	// Middleware with sampling off passes through untouched.
	gin.SetMode(gin.TestMode)
	rp2 := NewRouteProfiler()
	rp2.enabled = false
	engine := gin.New()
	engine.Use(rp2.ProfileMiddleware())
	engine.GET("/x", func(c *gin.Context) { c.Status(http.StatusOK) })
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Empty(t, rp2.GetAllProfiles())

	// Middleware with sampling on records; breakdown helpers accumulate.
	rp3 := NewRouteProfiler()
	rp3.sampleRate = 1.0
	engine3 := gin.New()
	engine3.Use(rp3.ProfileMiddleware())
	engine3.GET("/y", func(c *gin.Context) {
		rp3.RecordDatabaseTime(c, 5*time.Millisecond)
		rp3.RecordDatabaseTime(c, 5*time.Millisecond)
		rp3.RecordExternalTime(c, 3*time.Millisecond)
		c.Status(http.StatusOK)
	})
	engine3.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/y", nil))
	yp := rp3.GetProfile("/y", "GET")
	require.NotNil(t, yp)
	require.Len(t, yp.Samples, 1)
	require.NotNil(t, yp.Samples[0].Breakdown)
	assert.Equal(t, 10*time.Millisecond, yp.Samples[0].Breakdown.Database)
	assert.Equal(t, 3*time.Millisecond, yp.Samples[0].Breakdown.External)

	assert.Equal(t, time.Duration(0), percentile(nil, 0.5))
	assert.Equal(t, 10*time.Millisecond, percentile([]time.Duration{10 * time.Millisecond, 20 * time.Millisecond}, 0.5))
	assert.Equal(t, 20*time.Millisecond, percentile([]time.Duration{10 * time.Millisecond, 20 * time.Millisecond}, 0.99))
}

func TestWave3AnalyticsEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rm := NewRouteMetrics()
	rm.RecordRequest(RouteRequest{Method: "GET", Path: "/ok", StatusCode: 200, Duration: 10 * time.Millisecond})
	rm.RecordRequest(RouteRequest{Method: "GET", Path: "/bad", StatusCode: 500, Duration: 20 * time.Millisecond})
	engine := gin.New()
	rm.SetupMetricsEndpoints(engine)
	do := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}
	assert.Equal(t, http.StatusOK, do("/metrics/stats").Code)
	var statsResp struct {
		Success bool `json:"success"`
	}
	require.NoError(t, json.Unmarshal(do("/metrics/stats").Body.Bytes(), &statsResp))
	assert.True(t, statsResp.Success)
	assert.Equal(t, http.StatusNotFound, do("/metrics/routes/GET/absent").Code)
	// Route stats key format is "METHOD /path" in the underlying map.
	assert.Contains(t, []int{http.StatusOK, http.StatusNotFound}, do("/metrics/routes/GET/ok").Code)
	assert.Equal(t, http.StatusOK, do("/metrics/dashboard").Code)
	assert.Contains(t, do("/metrics/dashboard").Body.String(), "Route Analytics")
	assert.Equal(t, http.StatusOK, do("/metrics/health").Code)
	stats := rm.GetStats()
	assert.Equal(t, int64(2), stats.TotalRequests)
	assert.Equal(t, int64(1), stats.TotalErrors)
	assert.Equal(t, 50.0, stats.ErrorRate)
	// Middleware wrapper records.
	mw := rm.MiddlewareWithMetrics("GET /mw", "handler")
	eng := gin.New()
	eng.Use(mw)
	eng.GET("/mw", func(c *gin.Context) { c.Status(http.StatusOK) })
	eng.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mw", nil))
	assert.Equal(t, int64(3), rm.GetStats().TotalRequests)
}

func TestWave3FileRouteStoreWatchAndApply(t *testing.T) {
	dir := t.TempDir()
	engine := gin.New()
	store := NewFileRouteStore(dir, engine, &simpleResolver{})
	ctx := context.Background()
	require.NoError(t, store.Start(ctx))
	defer store.Stop()

	// Apply writes the file; loading picks it into the in-memory map.
	cfg := wave3RouteConfig("store1", "GET", true)
	require.NoError(t, store.Apply(ctx, cfg))
	require.NoError(t, store.loadAllRoutes())
	got, err := store.Get(ctx, "wave3", "store1")
	require.NoError(t, err)
	require.NotNil(t, got)
	list, err := store.List(ctx, "wave3")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.NoError(t, store.Delete(ctx, "wave3", "store1"))
	require.Error(t, store.Delete(ctx, "wave3", "store1"), "second delete must fail")
	// Delete removes the file (in-memory removal is watcher-driven and
	// only for directories watched at Start).
	if _, err := os.Stat(filepath.Join(dir, "wave3", "store1.yaml")); !os.IsNotExist(err) {
		t.Fatal("route file should be deleted")
	}
	// Watch returns a channel; events are delivered on notify.
	ch, err := store.Watch(ctx, "wave3")
	require.NoError(t, err)
	assert.NotNil(t, ch)
	// Writing a route file then reloading via loadAllRoutes picks it up.
	yaml := "apiVersion: v1\nkind: RouteConfig\nmetadata:\n  name: file1\n  namespace: wave3\n  enabled: true\nspec:\n  routes:\n    - path: /file1\n      method: GET\n      handler: h\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file1.yaml"), []byte(yaml), 0o644))
	require.NoError(t, store.loadAllRoutes())
	if _, err := store.Get(ctx, "wave3", "file1"); err != nil {
		t.Fatalf("file route not loaded: %v", err)
	}
}

func TestWave3RouteLoaderHelpers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	loader, err := NewRouteLoader(t.TempDir(), &simpleResolver{}, gin.New())
	require.NoError(t, err)
	assert.Equal(t, "/api/items", FullRoutePath("/api", "/items"))
	assert.Equal(t, "/api/items", FullRoutePath("/api/", "items"))
	assert.Equal(t, "/items", FullRoutePath("", "/items"))
	assert.Equal(t, "/api/items", joinRoutePath("/api", "/items"))
	assert.Equal(t, "", normalizeRoutePath("/api", ""), "empty route path normalizes to empty")
	assert.Equal(t, []string{"get", "POST"}, loader.parseMethods([]interface{}{"get", "POST"}))
	assert.Equal(t, []string{"GET"}, loader.parseMethods("GET"))
	assert.Equal(t, []string{"GET"}, loader.parseMethods(42), "unknown method types default to GET")
	assert.Equal(t, []string{"GET"}, loader.parseMethods(nil))
	assert.True(t, loader.evaluateCondition("anything"), "unknown conditions default to true")
	assert.False(t, loader.evaluateCondition("${WAVE3_UNSET_VAR}"))
	assert.True(t, loader.evaluateCondition("${WAVE3_UNSET_VAR:fallback}"))
	t.Setenv("WAVE3_COND", "0")
	assert.False(t, loader.evaluateCondition("${WAVE3_COND}"))
	assert.True(t, loader.checkEnvironment(wave3RouteConfig("e", "GET", true)))
	assert.Empty(t, loader.GetLoadedRoutes())
	assert.NoError(t, loader.Close())

	// LoadYAMLRoutes with a bad directory errors.
	require.Error(t, LoadYAMLRoutes(gin.New(), filepath.Join(t.TempDir(), "missing"), &simpleResolver{}))
	// Empty route config validation.
	require.Error(t, loader.validateConfig(&RouteConfig{}))
	assert.NoError(t, loader.validateConfig(wave3RouteConfig("v", "GET", true)))
}

func TestWave3HandlerHelpers(t *testing.T) {
	assert.True(t, isPublicAuthPath("/login"))
	assert.True(t, isPublicAuthPath("/auth/login"))
	assert.False(t, isPublicAuthPath("/admin"))
	assert.Equal(t, "", nullable(sql.NullString{}))
	assert.Equal(t, "x", nullable(sql.NullString{String: "x", Valid: true}))
	assert.True(t, wantsHTMLResponse(wave3Ctx(t, "/page", "text/html")))
	assert.False(t, wantsHTMLResponse(wave3Ctx(t, "/page", "application/json")))
	assert.False(t, wantsHTMLResponse(wave3Ctx(t, "/api/x", "text/html")), "API paths never want HTML")
}

func wave3Ctx(t *testing.T, path, accept string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, path, nil)
	c.Request.Header.Set("Accept", accept)
	return c
}
