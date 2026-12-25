package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/routing"
)

const widgetsFixture = `
apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: widgets
  description: "Widget admin"
  namespace: default
  enabled: true
spec:
  prefix: /admin
  middleware: [auth, admin]
  routes:
    - path: /widgets
      method: GET
      handler: handleWidgets
      description: "List widgets | all of them"
    - path: /widgets/:id
      handlers:
        GET: handleWidgetShow
        DELETE: handleWidgetDelete
      description: "Widget by id"
    - path: /widgets
      method: post
      handler: handleWidgetCreate
`

const disabledFixture = `
apiVersion: goatflow.io/v1
kind: RouteGroup
metadata:
  name: hidden
  description: "Disabled group"
  enabled: false
spec:
  prefix: /hidden
  routes:
    - path: /secret
      method: GET
      handler: handleSecret
`

func writeFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o640))
}

func TestRunGeneratesAllThreeDocs(t *testing.T) {
	routes := t.TempDir()
	out := filepath.Join(t.TempDir(), "docs", "api")
	writeFixture(t, routes, "widgets.yaml", widgetsFixture)
	writeFixture(t, routes, "disabled.yaml", disabledFixture)
	writeFixture(t, routes, "notes.txt", "not a route file")

	var stdout, stderr bytes.Buffer
	code := run([]string{routes, out}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())
	assert.Contains(t, stdout.String(), "API documentation generated in "+out)
	assert.Empty(t, stderr.String())

	md, err := os.ReadFile(filepath.Join(out, "api.md"))
	require.NoError(t, err)
	mdText := string(md)
	assert.Contains(t, mdText, "## widgets")
	assert.Contains(t, mdText, "Widget admin")
	assert.Contains(t, mdText, "`/admin/widgets`")
	assert.Contains(t, mdText, "`handleWidgets`")
	// Description pipes must be escaped so the table stays one row.
	assert.Contains(t, mdText, `List widgets \| all of them`)
	// Lowercase method is upper-cased.
	assert.Contains(t, mdText, "| POST | `/admin/widgets` | `handleWidgetCreate` |")
	// Disabled groups and non-YAML files produce no docs.
	assert.NotContains(t, mdText, "hidden")
	assert.NotContains(t, mdText, "handleSecret")

	html, err := os.ReadFile(filepath.Join(out, "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(html), "<h2>widgets</h2>")
	assert.Contains(t, string(html), `class="method GET"`)
	assert.Contains(t, string(html), `<code class="path">/admin/widgets/:id</code>`)

	raw, err := os.ReadFile(filepath.Join(out, "openapi.json"))
	require.NoError(t, err)
	var doc struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]map[string]struct {
			Summary     string                   `json:"summary"`
			Tags        []string                 `json:"tags"`
			Security    []map[string][]string    `json:"security"`
			Parameters  []map[string]interface{} `json:"parameters"`
			XHandler    string                   `json:"x-handler"`
			XMiddleware []string                 `json:"x-middleware"`
			Responses   map[string]interface{}   `json:"responses"`
		} `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.Equal(t, "3.0.3", doc.OpenAPI)
	require.Contains(t, doc.Paths, "/admin/widgets")
	require.Contains(t, doc.Paths["/admin/widgets"], "get")
	require.Contains(t, doc.Paths["/admin/widgets"], "post")
	// gin params become OpenAPI path parameters.
	require.Contains(t, doc.Paths, "/admin/widgets/{id}")
	idOp := doc.Paths["/admin/widgets/{id}"]["get"]
	assert.Equal(t, "handleWidgetShow", idOp.XHandler)
	assert.Equal(t, []string{"widgets"}, idOp.Tags)
	assert.Equal(t, "Widget by id", idOp.Summary)
	require.Len(t, idOp.Parameters, 1)
	assert.Equal(t, "id", idOp.Parameters[0]["name"])
	assert.Equal(t, "path", idOp.Parameters[0]["in"])
	assert.Equal(t, true, idOp.Parameters[0]["required"])
	// Group auth middleware marks the operation as secured: bearer and
	// cookie are listed as alternative requirement objects.
	require.Len(t, idOp.Security, 2)
	assert.Contains(t, idOp.Security[0], "bearerAuth")
	assert.Contains(t, idOp.Security[1], "cookieAuth")
	assert.Equal(t, []string{"auth", "admin"}, idOp.XMiddleware)
	assert.NotContains(t, doc.Paths, "/hidden/secret")
}

func TestRunUsageErrors(t *testing.T) {
	for _, args := range [][]string{nil, {"only-one"}} {
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 1, run(args, &stdout, &stderr), "args=%v", args)
		assert.Contains(t, stdout.String(), "Usage: route-docs <routes-dir> <output-dir>")
	}
}

func TestRunMissingRoutesDirFails(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{filepath.Join(t.TempDir(), "nope"), t.TempDir()}, &stdout, &stderr)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "Failed to generate documentation")
	assert.Contains(t, stderr.String(), "loading routes")
	assert.Empty(t, stdout.String())
}

func TestRunMalformedYAMLFails(t *testing.T) {
	routes := t.TempDir()
	writeFixture(t, routes, "broken.yaml", "kind: RouteGroup\nmetadata: [unclosed\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{routes, t.TempDir()}, &stdout, &stderr)
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr.String(), "parsing")
}

func TestRunEmptyRoutesDirProducesEmptyDocs(t *testing.T) {
	out := t.TempDir()
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 0, run([]string{t.TempDir(), out}, &stdout, &stderr))
	_, err := os.Stat(filepath.Join(out, "api.md"))
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(out, "openapi.json"))
	require.NoError(t, err)
	var doc map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &doc))
	assert.JSONEq(t, `{}`, string(doc["paths"]))
}

func TestBuildGroupHandlersMapIsDeterministic(t *testing.T) {
	cfg := &routing.RouteConfig{}
	cfg.Metadata.Name = "g"
	cfg.Spec.Prefix = "/admin"
	cfg.Spec.Routes = []routing.RouteDefinition{{
		Path:     "/thing/:id",
		Handlers: map[string]string{"POST": "create", "GET": "show", "DELETE": "remove"},
	}}
	group := buildGroup("g.yaml", cfg)
	require.Len(t, group.Routes, 3)
	// Map iteration must not leak into doc order: methods are sorted.
	assert.Equal(t, []string{"DELETE", "GET", "POST"},
		[]string{group.Routes[0].Method, group.Routes[1].Method, group.Routes[2].Method})
	for _, r := range group.Routes {
		assert.Equal(t, "/admin/thing/:id", r.Path)
	}
}

func TestBuildGroupSkipsRouteWithoutHandler(t *testing.T) {
	cfg := &routing.RouteConfig{}
	cfg.Spec.Prefix = "/admin"
	cfg.Spec.Routes = []routing.RouteDefinition{{Path: "/bare", Method: "GET"}}
	group := buildGroup("g.yaml", cfg)
	assert.Empty(t, group.Routes, "a route with neither handler nor handlers expands to nothing")
}

func TestGenerateMarkdownEscapesPipesAndNewlines(t *testing.T) {
	g := &DocumentationGenerator{groups: []docGroup{{
		Name: "g", File: "g.yaml", Prefix: "/x",
		Routes: []docRoute{{Method: "GET", Path: "/x/a", Handler: "h", Description: "first\nsecond | third"}},
	}}}
	var buf bytes.Buffer
	require.NoError(t, g.generateMarkdown(&buf))
	out := buf.String()
	assert.Contains(t, out, "first second \\| third")
	assert.NotContains(t, out, "first\nsecond")
	assert.True(t, strings.Contains(out, "| GET | `/x/a` | `h` |"))
}
