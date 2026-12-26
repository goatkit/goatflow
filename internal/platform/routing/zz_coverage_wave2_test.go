package routing

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2RouteRegistrationRegistry(t *testing.T) {
	RegisterManualRoute("GET", "/wave2-unique")
	assert.True(t, IsRouteRegistered("GET", "/wave2-unique"))
	assert.False(t, IsRouteRegistered("POST", "/wave2-unique"))
	assert.False(t, IsRouteRegistered("GET", "/wave2-absent"))

	markRouteRegistered("PUT", "/wave2-marked")
	assert.True(t, IsRouteRegistered("PUT", "/wave2-marked"))
	assert.True(t, isRouteRegistered(gin.Default().Group("/x"), "GET", "/wave2-unique"))
	assert.False(t, isRouteRegistered(gin.Default().Group("/x"), "GET", "/wave2-absent"))
	assert.Nil(t, getRouteTree(gin.Default(), "GET"))

	engine := gin.New()
	group := engine.Group("/api")
	assert.Equal(t, "/api/items", getFullPath(group, "/items"))
	assert.Equal(t, "/api/items", getFullPath(group, "items"))
	assert.Equal(t, "/items", getFullPath(engine.Group("/"), "/items"))
}

func TestWave2SimpleRouteManager(t *testing.T) {
	gin.SetMode(gin.TestMode)
	manager := NewSimpleRouteManager(t.TempDir(), gin.New(), &simpleResolver{})
	require.NotNil(t, manager.GetStore())
	assert.NoError(t, manager.Start(context.Background()))
	assert.NoError(t, manager.Stop())
}

type simpleResolver struct{}

func (r *simpleResolver) Get(name string) (gin.HandlerFunc, error) {
	return func(c *gin.Context) { c.Status(200) }, nil
}
func (r *simpleResolver) GetMiddleware(name string) (gin.HandlerFunc, error) {
	return func(c *gin.Context) { c.Next() }, nil
}
func (r *simpleResolver) HandlerExists(name string) bool { return true }
func (r *simpleResolver) IsFeatureEnabled(name string) bool {
	return false
}

func TestWave2ProfilerAlertRulesAndAnomalies(t *testing.T) {
	rules := defaultAlertRules()
	require.Len(t, rules, 3)

	hot := &RouteProfile{Statistics: &RouteStatistics{P95Duration: 2 * time.Second}}
	assert.True(t, rules[0].Check(hot))
	assert.Contains(t, rules[0].Message(hot), "2s")
	calm := &RouteProfile{Statistics: &RouteStatistics{P95Duration: time.Millisecond}}
	assert.False(t, rules[0].Check(calm))
	assert.False(t, rules[0].Check(&RouteProfile{}))

	errHeavy := &RouteProfile{Statistics: &RouteStatistics{ErrorRate: 0.5}}
	assert.True(t, rules[1].Check(errHeavy))
	assert.False(t, rules[1].Check(calm))

	spike := &RouteProfile{Statistics: &RouteStatistics{P95Duration: 100 * time.Millisecond},
		Samples: make([]RequestSample, 11)}
	for i := range spike.Samples {
		spike.Samples[i].Duration = 50 * time.Millisecond
	}
	spike.Samples[10].Duration = time.Second
	assert.True(t, rules[2].Check(spike))
	assert.False(t, rules[2].Check(&RouteProfile{Statistics: &RouteStatistics{}}))

	profiler := NewRouteProfiler()
	profiler.profiles["GET /hot"] = hot
	profiler.detectAnomalies()
	anomalies := profiler.GetAnomalies()
	assert.NotEmpty(t, anomalies)
	assert.Equal(t, "GET /hot", anomalies[0].Route)

	// Recommendations for high latency / error rate / variance.
	recs := profiler.generateRecommendations(&RouteProfile{Statistics: &RouteStatistics{
		P95Duration: 600 * time.Millisecond, ErrorRate: 0.2, MaxDuration: 5 * time.Second, AvgBytesOut: 2 << 20,
	}})
	assert.NotEmpty(t, recs)
	assert.Empty(t, profiler.generateRecommendations(&RouteProfile{}))
}

func TestWave2RouteVersionManagerHelpers(t *testing.T) {
	vm := NewRouteVersionManager(t.TempDir())
	assert.True(t, vm.autoCommit, "auto-commit defaults on")
	vm.SetAutoCommit(false)
	assert.False(t, vm.autoCommit)
	vm.SetAutoCommit(true)
	assert.True(t, vm.autoCommit)

	from := &RouteConfig{}
	from.Metadata.Enabled = true
	from.Metadata.Description = "old"
	to := &RouteConfig{}
	to.Metadata.Enabled = false
	to.Metadata.Description = "new"
	to.Spec.Routes = []RouteDefinition{{Path: "/a"}}
	changes := vm.detectChanges(from, to)
	assert.Contains(t, changes, "enabled: true -> false")
	assert.Contains(t, changes, "description updated")
	assert.Contains(t, changes, "routes: 0 -> 1")

	stats := vm.calculateStats(map[string]*RouteConfig{
		"a": {Metadata: RouteMetadata{Namespace: "ns1", Enabled: true}, Spec: RouteSpec{Routes: []RouteDefinition{{Path: "/a"}, {Path: "/b"}}}},
		"b": {Metadata: RouteMetadata{}},
	})
	assert.Equal(t, 2, stats.TotalRoutes)
	assert.Equal(t, 2, stats.TotalEndpoints)
	assert.Equal(t, 1, stats.NamespaceCount["ns1"])
	assert.Equal(t, 1, stats.NamespaceCount["default"])
	assert.Equal(t, 1, stats.EnabledRoutes)
	assert.Equal(t, 1, stats.DisabledRoutes)
	assert.Equal(t, vm.calculateHash(map[string]*RouteConfig{"a": {}}), vm.calculateHash(map[string]*RouteConfig{"a": {}}))

	// Cleanup keeps only the newest maxVersions.
	vm.maxVersions = 1
	vm.versions["oldhash"] = &RouteVersion{Version: "v-old", Hash: "oldhash", Timestamp: time.Now().Add(-time.Hour)}
	vm.versions["newhash"] = &RouteVersion{Version: "v-new", Hash: "newhash", Timestamp: time.Now()}
	vm.cleanupOldVersions()
	_, ok := vm.versions["oldhash"]
	assert.False(t, ok)
	_, ok = vm.versions["newhash"]
	assert.True(t, ok)
}

func TestWave2ResolveRoutesDir(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOATFLOW_ROUTES_DIR", dir)
	got, err := resolveRoutesDir("./routes")
	require.NoError(t, err)
	assert.Equal(t, dir, got)

	t.Setenv("GOATFLOW_ROUTES_DIR", "")
	// In the repo checkout ./routes exists; in isolation this may fail.
	_, err = resolveRoutesDir("./routes")
	if err != nil {
		assert.Contains(t, err.Error(), "routes directory not found")
	}
}

var _ = sql.ErrNoRows
