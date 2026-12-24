package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

// A YAML load failure (unknown middleware) must not swap in a partially
// built engine: the previously installed engine keeps serving.
func TestRebuildDynamicEngineKeepsPreviousEngineOnYAMLFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dir := t.TempDir()
	yaml := `apiVersion: v1
kind: RouteGroup
metadata:
  name: bad
  enabled: true
spec:
  prefix: /api
  middleware:
    - no-such-middleware
  routes:
    - path: /ok
      method: GET
      handler: handleOK
`
	if err := os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatalf("write yaml: %v", err)
	}

	prevDir := dynRouteDir
	dynMu.RLock()
	prevEng := dynEngine
	dynMu.RUnlock()
	sentinel := gin.New()
	dynMu.Lock()
	dynEngine = sentinel
	dynMu.Unlock()
	t.Cleanup(func() {
		dynRouteDir = prevDir
		dynMu.Lock()
		dynEngine = prevEng
		dynMu.Unlock()
	})

	dynRouteDir = dir
	RebuildDynamicEngine()

	dynMu.RLock()
	got := dynEngine
	dynMu.RUnlock()
	if got != sentinel {
		t.Fatal("RebuildDynamicEngine swapped in a new engine after a failed YAML load")
	}
}
