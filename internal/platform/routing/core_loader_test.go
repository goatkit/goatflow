package routing

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// evaluateCondition gates conditional route files on ${ENV} expressions.
func TestEvaluateConditionEnvExpressions(t *testing.T) {
	l := &RouteLoader{}

	t.Setenv("GF_TEST_FLAG", "1")
	assert.True(t, l.evaluateCondition("${GF_TEST_FLAG}"))
	t.Setenv("GF_TEST_FLAG", "0")
	assert.False(t, l.evaluateCondition("${GF_TEST_FLAG}"), "0 is falsy")
	t.Setenv("GF_TEST_FLAG", "false")
	assert.False(t, l.evaluateCondition("${GF_TEST_FLAG}"), "false is falsy")
	t.Setenv("GF_TEST_FLAG", "")
	assert.False(t, l.evaluateCondition("${GF_TEST_FLAG}"), "unset/empty without a default is falsy")

	// Default applies only when the variable is empty.
	assert.True(t, l.evaluateCondition("${GF_TEST_FLAG:yes}"))
	t.Setenv("GF_TEST_FLAG", "true")
	assert.True(t, l.evaluateCondition("${GF_TEST_FLAG:yes}"))
	assert.True(t, l.evaluateCondition("${GF_UNSET_FLAG_XYZ:fallback}"), "default text is truthy")
	assert.False(t, l.evaluateCondition("${GF_UNSET_FLAG_XYZ:}"), "empty default is falsy")
	assert.False(t, l.evaluateCondition("${GF_UNSET_FLAG_XYZ:0}"), "default 0 is falsy")

	// Unknown (non-${}) conditions default to enabled rather than silently
	// dropping the route.
	assert.True(t, l.evaluateCondition("some-other-expression"))
	assert.True(t, l.evaluateCondition(""))
}

func TestRouteLoaderEnvironmentLabelGate(t *testing.T) {
	l := &RouteLoader{environment: "production"}
	assert.True(t, l.checkEnvironment(&RouteConfig{}), "no labels means always load")
	assert.True(t, l.checkEnvironment(&RouteConfig{Metadata: RouteMetadata{Labels: map[string]string{"environment": "production, staging"}}}))
	assert.False(t, l.checkEnvironment(&RouteConfig{Metadata: RouteMetadata{Labels: map[string]string{"environment": "development"}}}))
	assert.True(t, l.checkEnvironment(&RouteConfig{Metadata: RouteMetadata{Labels: map[string]string{"tier": "core"}}}), "unrelated labels do not gate")
}

// FileRouteStore.Apply/Get/List/Delete round-trip through real YAML files.
func TestFileRouteStoreApplyGetListDelete(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	store := NewFileRouteStore(dir, gin.New(), NewHandlerRegistry())
	ctx := context.Background()
	require.NoError(t, store.Start(ctx))
	t.Cleanup(func() { _ = store.Stop() })

	cfg := &RouteConfig{
		APIVersion: "v1",
		Kind:       "Route",
		Metadata:   RouteMetadata{Name: "ping", Namespace: "ops", Version: "1.0.0"},
		Spec:       RouteSpec{Prefix: "/api/v1"},
	}
	require.NoError(t, store.Apply(ctx, cfg))
	// The file on disk is real YAML that decodes back to the same route.
	data, err := os.ReadFile(filepath.Join(dir, "ops", "ping.yaml"))
	require.NoError(t, err)
	var decoded RouteConfig
	require.NoError(t, yaml.Unmarshal(data, &decoded))
	assert.Equal(t, "/api/v1", decoded.Spec.Prefix)

	// Apply only writes the file; the in-memory index is populated on
	// Start, so a fresh store over the same directory sees the route.
	require.NoError(t, store.Stop())
	fresh := NewFileRouteStore(dir, gin.New(), NewHandlerRegistry())
	require.NoError(t, fresh.Start(ctx))
	t.Cleanup(func() { _ = fresh.Stop() })
	store = fresh

	got, err := store.Get(ctx, "ops", "ping")
	require.NoError(t, err)
	assert.Equal(t, "/api/v1", got.Spec.Prefix)
	// Get returns a copy: mutating it must not corrupt the store.
	got.Spec.Prefix = "/mutated"
	again, err := store.Get(ctx, "ops", "ping")
	require.NoError(t, err)
	assert.Equal(t, "/api/v1", again.Spec.Prefix)

	_, err = store.Get(ctx, "ops", "missing")
	assert.ErrorContains(t, err, "not found")

	list, err := store.List(ctx, "ops")
	require.NoError(t, err)
	assert.Len(t, list, 1)
	listAll, err := store.List(ctx, "")
	require.NoError(t, err)
	assert.Len(t, listAll, 1)

	require.NoError(t, store.Delete(ctx, "ops", "ping"))
	// Delete removes the file synchronously; the in-memory index is
	// reconciled asynchronously by the watcher, so only the file-level
	// outcome is asserted here.
	err = store.Delete(ctx, "ops", "ping")
	assert.ErrorContains(t, err, "not found", "deleting twice must report absence, not succeed")
}

func TestFileRouteStoreApplyRejectsInvalidConfig(t *testing.T) {
	store := NewFileRouteStore(t.TempDir(), gin.New(), NewHandlerRegistry())
	err := store.Apply(context.Background(), &RouteConfig{})
	assert.Error(t, err, "an invalid RouteConfig must not be written to disk")
}

func TestShouldRegisterYAMLAPIRouteAllowList(t *testing.T) {
	assert.True(t, shouldRegisterYAMLAPIRoute("/api/lookups/queues"), "exact allow-list entry")
	assert.True(t, shouldRegisterYAMLAPIRoute("/api/queues/42"), "prefix allow-list entry")
	assert.True(t, shouldRegisterYAMLAPIRoute("/api/canned-responses"), "exact entry that is also a prefix")
	assert.False(t, shouldRegisterYAMLAPIRoute("/api/v1/tickets"))
	assert.False(t, shouldRegisterYAMLAPIRoute("/tickets"))
}

func TestFileRouteStoreStopWithoutStart(t *testing.T) {
	store := NewFileRouteStore(t.TempDir(), gin.New(), NewHandlerRegistry())
	assert.NoError(t, store.Stop(), "Stop on a never-started store is safe")
}

func TestProfilerBreakdownAccumulatesOnSameContext(t *testing.T) {
	rp := NewRouteProfiler()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/x", nil)
	rp.RecordDatabaseTime(c, 10)
	rp.RecordExternalTime(c, 5)
	rp.RecordDatabaseTime(c, 7)
	breakdown, exists := c.Get("duration_breakdown")
	require.True(t, exists)
	db := breakdown.(*DurationBreakdown)
	assert.Equal(t, time.Duration(17), db.Database, "repeated database recordings accumulate on one breakdown")
	assert.Equal(t, time.Duration(5), db.External)
}

func TestProfilerGetAllProfilesReturnsCopy(t *testing.T) {
	rp := NewRouteProfiler()
	rp.recordSample("/slow", "GET", RequestSample{Duration: 50, StatusCode: 200})
	all := rp.GetAllProfiles()
	require.Len(t, all, 1)
	all["tampered"] = &RouteProfile{}
	assert.Len(t, rp.GetAllProfiles(), 1, "mutating the returned map must not corrupt profiler state")
	anomalies := rp.GetAnomalies()
	anomalies = append(anomalies, PerformanceAnomaly{Route: "fake"})
	assert.Empty(t, rp.GetAnomalies(), "anomaly slice is a copy")
}

func TestRouteLoaderLoadYAMLRoutesRejectsBadDirectory(t *testing.T) {
	gin.SetMode(gin.TestMode)
	err := LoadYAMLRoutes(gin.New(), filepath.Join(t.TempDir(), "no-such-dir"), NewHandlerRegistry())
	assert.Error(t, err)
}

func TestParseYAMLDocumentsEmptyAndInvalid(t *testing.T) {
	docs, err := ParseYAMLDocuments[RouteConfig]([]byte(""))
	require.NoError(t, err)
	assert.Empty(t, docs)
	_, err = ParseYAMLDocuments[RouteConfig]([]byte("{invalid: ["))
	assert.Error(t, err)
}
