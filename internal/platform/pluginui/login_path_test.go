package pluginui

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/middleware"
)

// Plugin routes live under /ui/, so the login page cannot be chosen by path
// prefix. The router stamps the UI type's login path on the context before
// authentication runs, and unauthenticated HTML loads redirect there.
func TestLoginPathStampedByUIType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tt := range []struct {
		uiType string
		want   string
	}{
		{TypeCustomerApp, "/customer/login"},
		{TypeAgentApp, "/login"},
		{TypeAdminPage, "/login"},
	} {
		t.Run(tt.uiType, func(t *testing.T) {
			eng := gin.New()
			auth := UIAuth{
				Authenticate: func(c *gin.Context) {
					if v, ok := c.Get(middleware.LoginPathContextKey); ok {
						c.Header("X-Login-Path", v.(string))
					}
					c.Set("user_id", 1)
					if tt.uiType == TypeCustomerApp {
						c.Set("user_role", "Customer")
						c.Set("is_customer", true)
					} else {
						c.Set("user_role", "Agent")
						c.Set("is_customer", false)
					}
					c.Next()
				},
				Envelope: nopEnvelope,
			}
			// Admin pages additionally need the group middleware.
			if tt.uiType == TypeAdminPage {
				auth.RequireGroup = func(string) gin.HandlerFunc {
					return func(c *gin.Context) { c.Next() }
				}
			}
			require.NoError(t, registerOneUI(eng, gatedUI(tt.uiType, nil), nil, &mockCaller{}, &mockRenderer{}, auth, slog.Default()))
			w := httptest.NewRecorder()
			eng.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ui/gate_ui/", nil))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, tt.want, w.Header().Get("X-Login-Path"))
		})
	}
}
