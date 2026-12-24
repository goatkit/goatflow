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

// A symlink inside the template dir pointing outside it must be rejected,
// even though the lexical name stays under the root.
func TestResolveTemplatePathRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.pongo2")
	if err := os.WriteFile(secret, []byte("SECRET"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "link.pongo2")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// A symlink to a file inside the root stays allowed.
	inside := filepath.Join(dir, "real.pongo2")
	if err := os.WriteFile(inside, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, filepath.Join(dir, "alias.pongo2")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	r := NewPongo2Renderer(dir, false)
	if _, err := r.resolveTemplatePath("link.pongo2"); err == nil {
		t.Error("symlink escaping the template dir should be rejected")
	}
	if _, err := r.resolveTemplatePath("alias.pongo2"); err != nil {
		t.Errorf("symlink staying inside the template dir rejected: %v", err)
	}
}
