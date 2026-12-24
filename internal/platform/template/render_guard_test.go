package template

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

func TestResolveTemplatePath(t *testing.T) {
	r := NewPongo2Renderer(t.TempDir(), false)
	for _, bad := range []string{"../secret.pongo2", "a/../../secret.pongo2", "/etc/passwd", "sub/../../../x"} {
		if _, err := r.resolveTemplatePath(bad); err == nil {
			t.Errorf("resolveTemplatePath(%q) should be rejected", bad)
		}
	}
	if _, err := r.resolveTemplatePath("pages/home.pongo2"); err != nil {
		t.Errorf("legitimate path rejected: %v", err)
	}
}

func TestRender_HandlerDataCannotOverrideIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "who.pongo2"), []byte("{{ User.Login }}|{{ IsInAdminGroup }}|{{ Title }}"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("user", &platformmodels.User{ID: 7, Login: "real-user"})
	c.Set("isInAdminGroup", true)

	r := NewPongo2Renderer(dir, true)
	if err := r.Render(c, 200, "who.pongo2", pongo2.Context{
		"User":           map[string]any{"Login": "spoofed"},
		"IsInAdminGroup": false,
		"Title":          "hello",
	}); err != nil {
		t.Fatalf("Render: %v", err)
	}
	body := w.Body.String()
	if !strings.Contains(body, "real-user") {
		t.Errorf("rendered %q: handler User overrode the authenticated user", body)
	}
	if strings.Contains(body, "spoofed") {
		t.Errorf("rendered %q: spoofed User leaked", body)
	}
	if !strings.Contains(body, "True") {
		t.Errorf("rendered %q: IsInAdminGroup should come from middleware", body)
	}
	if !strings.Contains(body, "hello") {
		t.Errorf("rendered %q: ordinary handler data should still render", body)
	}
}
