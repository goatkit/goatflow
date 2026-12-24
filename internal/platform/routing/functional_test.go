package routing

import (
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

func init() { gin.SetMode(gin.TestMode) }

func writeRouteFile(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
}

const functionalYAML = `apiVersion: v1
kind: RouteGroup
metadata:
  name: functional
  enabled: true
spec:
  prefix: /api
  routes:
    - path: /hello
      method: GET
      handler: hello
    - path: /both
      method: [GET, POST]
      handler: hello
`

func TestLoaderRegistersYAMLRoutesAndServesThem(t *testing.T) {
	dir := t.TempDir()
	writeRouteFile(t, dir, "routes.yaml", functionalYAML)
	reg := NewHandlerRegistry()
	require.NoError(t, reg.Register("hello", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"method": c.Request.Method})
	}))
	engine := gin.New()
	loader, err := NewRouteLoader(dir, reg, engine)
	require.NoError(t, err)
	require.NoError(t, loader.LoadRoutes())
	defer loader.Close()

	for _, tc := range []struct{ method, path string }{{"GET", "/api/hello"}, {"GET", "/api/both"}, {"POST", "/api/both"}} {
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		require.Equal(t, http.StatusOK, w.Code, "%s %s", tc.method, tc.path)
	}
	// Wrong method must not be served.
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("DELETE", "/api/hello", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, loader.GetLoadedRoutes(), "routes.yaml")
}

func TestLoaderStrictModeFailsOnMissingHandler(t *testing.T) {
	dir := t.TempDir()
	writeRouteFile(t, dir, "bad.yaml", functionalYAML)
	reg := NewHandlerRegistry() // hello not registered
	loader, err := NewRouteLoader(dir, reg, gin.New(), WithStrictMode(true))
	require.NoError(t, err)
	require.ErrorContains(t, loader.LoadRoutes(), "not found")

	// Non-strict loads the file but registers nothing for the missing handler.
	loader2, err := NewRouteLoader(dir, reg, gin.New())
	require.NoError(t, err)
	require.NoError(t, loader2.LoadRoutes())
	assert.Contains(t, loader2.GetLoadedRoutes(), "bad.yaml")
}

func TestLoaderStrictModeFailsOnMissingMiddlewareAndInvalidConfig(t *testing.T) {
	yamlWithMW := `apiVersion: v1
kind: RouteGroup
metadata: {name: mw, enabled: true}
spec:
  prefix: /x
  middleware: [nope]
  routes:
    - path: /a
      method: GET
      handler: hello
`
	dir := t.TempDir()
	writeRouteFile(t, dir, "mw.yaml", yamlWithMW)
	reg := NewHandlerRegistry()
	require.NoError(t, reg.Register("hello", func(c *gin.Context) {}))
	loader, err := NewRouteLoader(dir, reg, gin.New(), WithStrictMode(true))
	require.NoError(t, err)
	require.ErrorContains(t, loader.LoadRoutes(), "middleware 'nope' not found")

	// Missing apiVersion / handler-less route are rejected at validation.
	dir2 := t.TempDir()
	writeRouteFile(t, dir2, "invalid.yaml", "kind: RouteGroup\nmetadata: {name: x}\nspec: {routes: [{path: /a}]}\n")
	loader2, err := NewRouteLoader(dir2, reg, gin.New(), WithStrictMode(true))
	require.NoError(t, err)
	require.ErrorContains(t, loader2.LoadRoutes(), "apiVersion is required")
}

func TestLoaderEnvironmentAndFeatureGating(t *testing.T) {
	yaml := `apiVersion: v1
kind: RouteGroup
metadata:
  name: envgated
  enabled: true
  labels: {environment: production}
spec:
  prefix: /prod
  routes:
    - path: /only
      method: GET
      handler: hello
      features: [beta]
`
	dir := t.TempDir()
	writeRouteFile(t, dir, "env.yaml", yaml)
	reg := NewHandlerRegistry()
	require.NoError(t, reg.Register("hello", func(c *gin.Context) { c.Status(200) }))
	// development env + beta off: nothing registered, no error.
	engine := gin.New()
	loader, err := NewRouteLoader(dir, reg, engine, WithEnvironment("development"))
	require.NoError(t, err)
	require.NoError(t, loader.LoadRoutes())
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/prod/only", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)

	// production + beta on: served.
	reg.SetFeature("beta", true)
	engine2 := gin.New()
	loader2, err := NewRouteLoader(dir, reg, engine2, WithEnvironment("production"))
	require.NoError(t, err)
	require.NoError(t, loader2.LoadRoutes())
	w = httptest.NewRecorder()
	engine2.ServeHTTP(w, httptest.NewRequest("GET", "/prod/only", nil))
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestLoaderGroupMiddlewareRunsBeforeHandler(t *testing.T) {
	yaml := `apiVersion: v1
kind: RouteGroup
metadata: {name: guarded, enabled: true}
spec:
  prefix: /g
  middleware: [mark]
  routes:
    - path: /x
      method: GET
      handler: hello
`
	dir := t.TempDir()
	writeRouteFile(t, dir, "g.yaml", yaml)
	reg := NewHandlerRegistry()
	require.NoError(t, reg.RegisterMiddleware("mark", func(c *gin.Context) {
		c.Set("marked", true)
		c.Next()
	}))
	require.NoError(t, reg.Register("hello", func(c *gin.Context) {
		_, ok := c.Get("marked")
		if !ok {
			c.Status(500)
			return
		}
		c.Status(200)
	}))
	engine := gin.New()
	loader, err := NewRouteLoader(dir, reg, engine)
	require.NoError(t, err)
	require.NoError(t, loader.LoadRoutes())
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/g/x", nil))
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestLoaderDisabledGroupRegistersNothing(t *testing.T) {
	dir := t.TempDir()
	writeRouteFile(t, dir, "off.yaml", `apiVersion: v1
kind: RouteGroup
metadata: {name: off, enabled: false}
spec:
  prefix: /off
  routes: [{path: /x, method: GET, handler: hello}]
`)
	reg := NewHandlerRegistry()
	require.NoError(t, reg.Register("hello", func(c *gin.Context) { c.Status(200) }))
	engine := gin.New()
	loader, err := NewRouteLoader(dir, reg, engine)
	require.NoError(t, err)
	require.NoError(t, loader.LoadRoutes())
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/off/x", nil))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRegistryDuplicateRegisterAndChain(t *testing.T) {
	reg := NewHandlerRegistry()
	h := func(c *gin.Context) {}
	require.NoError(t, reg.Register("h", h))
	require.ErrorContains(t, reg.Register("h", h), "already registered")
	require.NoError(t, reg.RegisterMiddleware("m", h))
	require.ErrorContains(t, reg.RegisterMiddleware("m", h), "already registered")
	reg2 := NewHandlerRegistry()
	require.NoError(t, reg2.RegisterMiddleware("m", h))
	require.ErrorContains(t, reg2.RegisterMiddleware("m", h), "already registered")
	reg2.Override("h", h) // override of absent is allowed
	require.True(t, reg2.HandlerExists("h"))
	require.True(t, reg2.MiddlewareExists("m"))
	require.False(t, reg2.HandlerExists("nope"))
	_, err := reg2.Get("nope")
	require.Error(t, err)
	assert.Panics(t, func() { reg2.MustGet("nope") })

	// Chain preserves middleware order and ends with the handler.
	chain, err := reg2.GetHandlerChain([]string{"m"}, "h")
	require.NoError(t, err)
	assert.Len(t, chain, 2)
	_, err = reg2.GetHandlerChain([]string{"missing"}, "h")
	require.ErrorContains(t, err, "middleware missing")
	_, err = reg2.GetHandlerChain(nil, "missing")
	require.ErrorContains(t, err, "handler missing")

	require.Error(t, reg2.RegisterBatch(map[string]gin.HandlerFunc{"h": h}))
	reg2.OverrideBatch(map[string]gin.HandlerFunc{"h2": h})
	assert.True(t, reg2.HandlerExists("h2"))
	require.Error(t, reg2.RegisterMiddlewareBatch(map[string]gin.HandlerFunc{"m": h}))
	reg2.SetFeature("beta", true)
	assert.True(t, reg2.IsFeatureEnabled("beta"))
	assert.False(t, reg2.IsFeatureEnabled("other"))
	assert.Contains(t, reg2.ListHandlers(), "h")
	assert.Contains(t, reg2.ListMiddleware(), "m")
	assert.Len(t, reg2.GetAllHandlers(), 2)
	reg2.Clear()
	assert.Empty(t, reg2.ListHandlers())
	assert.False(t, reg2.IsFeatureEnabled("beta"))
}

func TestParseYAMLDocumentsReturnsAllDocuments(t *testing.T) {
	docs, err := ParseYAMLDocuments[RouteConfig]([]byte("apiVersion: v1\nkind: K\nmetadata: {name: one}\n---\napiVersion: v1\nkind: K\nmetadata: {name: two}\n"))
	require.NoError(t, err)
	require.Len(t, docs, 2)
	assert.Equal(t, "one", docs[0].Metadata.Name)
	assert.Equal(t, "two", docs[1].Metadata.Name)
	_, err = ParseYAMLDocuments[RouteConfig]([]byte("apiVersion: [unclosed"))
	require.Error(t, err)
}

func TestRouteVersionManagerDedupesAndRollsBack(t *testing.T) {
	dir := t.TempDir()
	vm := NewRouteVersionManager(dir)
	routes := map[string]*RouteConfig{"a": {APIVersion: "v1", Kind: "K", Metadata: RouteMetadata{Name: "a"}}}
	v1, err := vm.CreateVersion(routes, "first")
	require.NoError(t, err)
	assert.Equal(t, 1, v1.Stats.TotalRoutes)
	// Identical config is deduplicated, not a second version.
	again, err := vm.CreateVersion(routes, "duplicate")
	require.NoError(t, err)
	assert.Equal(t, v1.Hash, again.Hash)
	assert.Len(t, vm.ListVersions(), 1)

	routes2 := map[string]*RouteConfig{"b": {APIVersion: "v1", Kind: "K", Metadata: RouteMetadata{Name: "b"}}}
	v2, err := vm.CreateVersion(routes2, "second")
	require.NoError(t, err)
	assert.NotEqual(t, v1.Hash, v2.Hash)
	assert.Equal(t, v1.Hash, v2.ParentHash)
	got, err := vm.GetVersion(v2.Hash)
	require.NoError(t, err)
	assert.Equal(t, v2.Hash, got.Hash)
	_, err = vm.GetVersion("nope")
	require.ErrorContains(t, err, "version not found")
	// Version numbers are date+hour based, so both versions share one;
	// address them by hash instead.
	diff, err := vm.DiffVersions(v1.Hash, v2.Hash)
	require.NoError(t, err)
	assert.Equal(t, []string{"b"}, diff.Added)
	assert.Equal(t, []string{"a"}, diff.Deleted)
	// Reload from disk in a fresh manager sees both versions.
	vm2 := NewRouteVersionManager(dir)
	assert.Len(t, vm2.ListVersions(), 2)
	require.NoError(t, vm.Rollback(v1.Version))
	require.Error(t, vm.Rollback("nope"))
}

func TestProfilerRecordsSamplesAndStats(t *testing.T) {
	p := NewRouteProfiler()
	p.sampleRate = 1.0
	engine := gin.New()
	engine.Use(p.ProfileMiddleware())
	engine.GET("/slow", func(c *gin.Context) { p.RecordDatabaseTime(c, 10*time.Millisecond); c.Status(200) })
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/slow", nil))
	require.Equal(t, http.StatusOK, w.Code)
	prof := p.GetProfile("/slow", "GET")
	require.NotNil(t, prof)
	require.NotEmpty(t, prof.Samples)
	assert.Equal(t, 10*time.Millisecond, prof.Samples[0].Breakdown.Database)
	report := p.GenerateReport()
	require.NotNil(t, report)
	assert.Len(t, p.GetTopSlowest(5), 1)
	assert.Nil(t, p.GetProfile("/missing", "GET"))
}

func TestAnalyticsMiddlewareRecordsRequest(t *testing.T) {
	m := NewRouteMetrics()
	engine := gin.New()
	engine.Use(m.MiddlewareWithMetrics("/x", "h"))
	engine.GET("/x", func(c *gin.Context) { c.Status(200) })
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, httptest.NewRequest("GET", "/x", nil))
	require.Equal(t, http.StatusOK, w.Code)
	stats := m.GetStats()
	assert.Equal(t, int64(1), stats.TotalRequests)
}
