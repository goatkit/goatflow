package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func writeRoutesDir(t *testing.T, doc string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "test.yaml"), []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOATFLOW_ROUTES_DIR", dir)
	return dir
}

func TestRegisterYAMLRoutesUnmappedHandlerFails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	RegisterHandler("handleLoaderTestKnown", func(c *gin.Context) { c.Status(200) })
	writeRoutesDir(t, `apiVersion: v1
kind: RouteGroup
metadata:
  name: loader-test
  enabled: true
spec:
  prefix: /loader-test
  routes:
    - path: /known
      method: GET
      handler: handleLoaderTestKnown
    - path: /missing
      method: GET
      handler: handleLoaderTestNoSuchHandler
`)
	err := registerYAMLRoutes(gin.New())
	if err == nil {
		t.Fatal("registerYAMLRoutes succeeded with an unmapped handler; want error")
	}
	if !strings.Contains(err.Error(), "handleLoaderTestNoSuchHandler") {
		t.Fatalf("error %q does not name the unmapped handler", err)
	}
}

func TestRegisterYAMLRoutesMappedHandlerSucceeds(t *testing.T) {
	gin.SetMode(gin.TestMode)
	RegisterHandler("handleLoaderTestOnly", func(c *gin.Context) { c.Status(200) })
	writeRoutesDir(t, `apiVersion: v1
kind: RouteGroup
metadata:
  name: loader-test-ok
  enabled: true
spec:
  prefix: /loader-test-ok
  routes:
    - path: /only
      method: GET
      handler: handleLoaderTestOnly
`)
	// Redirects and handlers-map routes (no handler field) are not
	// unmapped; only a named handler with no registration fails.
	if err := registerYAMLRoutes(gin.New()); err != nil {
		t.Fatalf("registerYAMLRoutes with mapped handler: %v", err)
	}
}
