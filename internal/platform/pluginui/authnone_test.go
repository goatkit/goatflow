package pluginui

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestAuthNoneRejectedForPrivilegedUITypes: explicitly configuring
// auth.method "none" on an admin/agent/customer UI must not register it
// publicly. Only public_page and kiosk may be unauthenticated.
func TestAuthNoneRejectedForPrivilegedUITypes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, uiType := range []string{TypeAdminPage, TypeAgentApp, TypeCustomerApp} {
		t.Run(uiType, func(t *testing.T) {
			eng := gin.New()
			caller := &mockCaller{}
			err := registerOneUI(eng, gatedUI(uiType, &UIAuthConfig{Method: AuthNone}), nil, caller, &mockRenderer{}, headerAuth(), slog.Default())
			if err == nil {
				t.Fatalf("registerOneUI with auth none succeeded for %s", uiType)
			}
			w := httptest.NewRecorder()
			eng.ServeHTTP(w, httptest.NewRequest("GET", "/ui/gate_ui/", nil))
			if w.Code != http.StatusNotFound {
				t.Errorf("status %d, want 404 (route must not be registered)", w.Code)
			}
			if len(caller.calls) != 0 {
				t.Errorf("plugin was called %d times for a rejected public UI", len(caller.calls))
			}
		})
	}
}

func TestAuthNoneAllowedForPublicUITypes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, uiType := range []string{TypePublicPage, TypeKiosk} {
		t.Run(uiType, func(t *testing.T) {
			eng := gin.New()
			if err := registerOneUI(eng, gatedUI(uiType, &UIAuthConfig{Method: AuthNone}), nil, &mockCaller{}, &mockRenderer{}, headerAuth(), slog.Default()); err != nil {
				t.Fatalf("registerOneUI: %v", err)
			}
			w := httptest.NewRecorder()
			eng.ServeHTTP(w, httptest.NewRequest("GET", "/ui/gate_ui/", nil))
			if w.Code != http.StatusOK {
				t.Errorf("anonymous status %d, want 200 (body %s)", w.Code, w.Body.String())
			}
		})
	}
}
