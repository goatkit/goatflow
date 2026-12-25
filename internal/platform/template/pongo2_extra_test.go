package template

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

func writeTemplate(t *testing.T, dir, name, body string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func renderViaGin(t *testing.T, r *Pongo2Renderer, setup func(c *gin.Context), code int, name string, data interface{}) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if setup != nil {
		setup(c)
	}
	require.NoError(t, r.Render(c, code, name, data))
	return w
}

func TestResolveTemplatePathRejectsEscapes(t *testing.T) {
	dir := t.TempDir()
	r := NewPongo2Renderer(dir, false)
	for _, name := range []string{
		"/etc/passwd", "../secret.pongo2", "sub/../../secret.pongo2",
		"../dir/../secret.pongo2", "a/../b.pongo2",
	} {
		_, err := r.resolveTemplatePath(name)
		assert.Error(t, err, name)
	}
	// A missing file under the root is a lexical pass: the load fails later.
	p, err := r.resolveTemplatePath("pages/missing.pongo2")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "pages", "missing.pongo2"), p)
	// "." segments and nested paths are fine.
	p, err = r.resolveTemplatePath("./pages/./ok.pongo2")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "pages", "ok.pongo2"), p)
}

func TestInstanceCachingAndErrorFallback(t *testing.T) {
	dir := t.TempDir()
	writeTemplate(t, dir, "hello.pongo2", "v1 {{ Name }}")
	writeTemplate(t, dir, "broken.pongo2", "{% if true %}unclosed")

	// Non-debug caches: editing the file does not change the rendered output.
	r := NewPongo2Renderer(dir, false)
	out, err := r.Instance("hello.pongo2", nil).Execute(pongo2.Context{"Name": "Ann"})
	require.NoError(t, err)
	assert.Equal(t, "v1 Ann", out)
	writeTemplate(t, dir, "hello.pongo2", "v2 {{ Name }}")
	out, err = r.Instance("hello.pongo2", nil).Execute(pongo2.Context{"Name": "Ann"})
	require.NoError(t, err)
	assert.Equal(t, "v1 Ann", out, "production renderer must serve the cached template")

	// Debug reloads from disk on every Instance call.
	rd := NewPongo2Renderer(dir, true)
	out, err = rd.Instance("hello.pongo2", nil).Execute(pongo2.Context{"Name": "Ann"})
	require.NoError(t, err)
	assert.Equal(t, "v2 Ann", out)

	// Missing, traversal and syntactically broken templates degrade to the
	// safe fallback string instead of leaking an error page or file contents.
	for _, name := range []string{"missing.pongo2", "../outside.pongo2", "broken.pongo2"} {
		out, err := r.Instance(name, nil).Execute(pongo2.Context{})
		require.NoError(t, err, name)
		assert.Equal(t, "Template error", out, name)
	}
}

func TestRenderInjectsAuthenticatedUserNotHandlerData(t *testing.T) {
	dir := t.TempDir()
	writeTemplate(t, dir, "who.pongo2", "{{ User.Email }}|{{ User.FirstName }} {{ User.LastName }}|{{ IsInAdminGroup }}|{{ Greeting }}")
	r := NewPongo2Renderer(dir, false)

	// Handler-supplied User must not override the authenticated user.
	w := renderViaGin(t, r, func(c *gin.Context) {
		c.Set("user", &platformmodels.User{Email: "real@example.test", FirstName: "Real", LastName: "User"})
		c.Set("isInAdminGroup", true)
	}, http.StatusOK, "who.pongo2", gin.H{
		"User":     platformmodels.User{Email: "spoof@example.test"},
		"Greeting": "hi",
	})
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
	assert.Equal(t, "real@example.test|Real User|True|hi", w.Body.String())

	// Fallback identity is built from individual context values.
	w = renderViaGin(t, r, func(c *gin.Context) {
		c.Set("user_id", uint(42))
		c.Set("user_role", "Admin")
		c.Set("user_email", "fallback@example.test")
		c.Set("user_name", "Jane Doe")
	}, http.StatusOK, "who.pongo2", gin.H{"Greeting": "yo"})
	// No helper installed in this test: user_id alone cannot build a user.
	assert.Equal(t, "| |False|yo", w.Body.String(), "without getUserID helper the fallback user must not be fabricated")

	SetContextHelpers(nil, func(c *gin.Context, fallback uint) uint { return 42 })
	t.Cleanup(func() { SetContextHelpers(nil, nil) })
	w = renderViaGin(t, r, func(c *gin.Context) {
		c.Set("user_id", uint(42))
		c.Set("user_email", "fallback@example.test")
		c.Set("user_name", "Jane Doe")
	}, http.StatusOK, "who.pongo2", gin.H{"Greeting": "yo"})
	assert.Equal(t, "fallback@example.test|Jane Doe|False|yo", w.Body.String())

	// Customer context: the handler's Customer User is left in place.
	writeTemplate(t, dir, "cust.pongo2", "{{ User.Email }}")
	w = renderViaGin(t, r, func(c *gin.Context) {
		c.Set("is_customer", true)
	}, http.StatusOK, "cust.pongo2", gin.H{"User": platformmodels.User{Email: "customer@example.test"}})
	assert.Equal(t, "customer@example.test", w.Body.String())
}

func TestRenderDataShapesAndHelpers(t *testing.T) {
	dir := t.TempDir()
	writeTemplate(t, dir, "d.pongo2", "{{ Data }}|{{ t(\"some.unknown_key\") }}|{{ getLang }}|{{ IsRTL }}")
	r := NewPongo2Renderer(dir, false)

	// Scalar data lands under the Data key; unknown i18n keys are humanized.
	w := renderViaGin(t, r, nil, http.StatusOK, "d.pongo2", "scalar")
	assert.Equal(t, "scalar|Unknown key||False", w.Body.String())

	// pongo2.Context and map data merge the same way; lang helpers follow
	// the injected language helper.
	writeTemplate(t, dir, "l.pongo2", "{{ getLang }}|{{ getDirection }}|{{ Lang }}|{{ Direction }}")
	SetContextHelpers(func(c *gin.Context) string { return "ar" }, nil)
	t.Cleanup(func() { SetContextHelpers(nil, nil) })
	w = renderViaGin(t, r, nil, http.StatusOK, "l.pongo2", map[string]interface{}{})
	assert.Equal(t, "ar|rtl|ar|rtl", w.Body.String())
}

func TestHTMLWritesTemplateErrorStatusOnExecuteFailure(t *testing.T) {
	dir := t.TempDir()
	// A template that parses but fails at execution (division by zero).
	writeTemplate(t, dir, "boom.pongo2", "{{ 1 / 0 }}")
	r := NewPongo2Renderer(dir, false)
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	r.HTML(c, http.StatusOK, "boom.pongo2", nil)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.Contains(t, w.Body.String(), "Template error:")

	// A missing template still renders the fallback (200), not a 500.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	r.HTML(c, http.StatusOK, "missing.pongo2", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "Template error", w.Body.String())
}

type fakeMaintenanceChecker struct{}

func (fakeMaintenanceChecker) IsActive() (*platformmodels.SystemMaintenance, error) { return nil, nil }
func (fakeMaintenanceChecker) IsComing(int) (*platformmodels.SystemMaintenance, error) {
	return nil, nil
}

func TestSetMaintenanceCheckerFactoryWithoutDB(t *testing.T) {
	// Installing a factory must not panic, and Render still works when no
	// database is initialised (the maintenance context is skipped).
	SetMaintenanceCheckerFactory(func(*sql.DB) MaintenanceChecker { return fakeMaintenanceChecker{} })
	t.Cleanup(func() { SetMaintenanceCheckerFactory(nil) })
	dir := t.TempDir()
	writeTemplate(t, dir, "plain.pongo2", "plain {{ V }}")
	r := NewPongo2Renderer(dir, false)
	w := renderViaGin(t, r, nil, http.StatusOK, "plain.pongo2", gin.H{"V": "ok"})
	assert.Equal(t, "plain ok", w.Body.String())
}
