package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestTryRenderPluginTemplate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	SetupTestTemplateRenderer(t)

	newCtx := func() (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/calendar", nil)
		return c, w
	}

	t.Run("valid pages template renders", func(t *testing.T) {
		c, w := newCtx()
		if !tryRenderPluginTemplate(c, map[string]any{"template": "pages/calendar/index.pongo2", "title": "Calendar", "active_page": "calendar"}) {
			t.Fatal("expected valid pages/ template to render")
		}
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="gkCalendarApp"`) {
			t.Fatalf("unexpected render: code=%d body=%.200s", w.Code, w.Body.String())
		}
	})

	for _, bad := range []string{
		"../secret.pongo2",
		"pages/../layouts/base.pongo2",
		"pages/..\\layouts\\base.pongo2",
		"pages/calendar//index.pongo2",
		"pages/calendar/index.html",
		"pages/calendar/index.pongo2\x00.txt",
		"layouts/base.pongo2",
		"plugin_wrapper.pongo2",
		"",
	} {
		t.Run("invalid template falls through: "+bad, func(t *testing.T) {
			c, w := newCtx()
			if tryRenderPluginTemplate(c, map[string]any{"template": bad, "html": "<p>fallback</p>"}) {
				t.Fatalf("expected %q to fall through", bad)
			}
			if w.Code != http.StatusOK || w.Body.Len() != 0 {
				t.Fatalf("fall-through must not write response: code=%d body=%q", w.Code, w.Body.String())
			}
		})
	}

	t.Run("missing template key falls through", func(t *testing.T) {
		c, _ := newCtx()
		if tryRenderPluginTemplate(c, map[string]any{"html": "<p>x</p>"}) {
			t.Fatal("missing template must fall through")
		}
	})

	t.Run("nonexistent pages template file falls through without writing 500", func(t *testing.T) {
		c, w := newCtx()
		if tryRenderPluginTemplate(c, map[string]any{"template": "pages/does_not_exist/index.pongo2", "html": "<p>fallback</p>"}) {
			t.Fatal("nonexistent template file must fall through")
		}
		if w.Code != http.StatusOK || w.Body.Len() != 0 {
			t.Fatalf("fall-through must not write error response: code=%d body=%q", w.Code, w.Body.String())
		}
	})
}
