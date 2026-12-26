package routing

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

func clearedCookieNames(cookies []*http.Cookie) map[string]bool {
	out := make(map[string]bool, len(cookies))
	for _, ck := range cookies {
		if ck.MaxAge < 0 && ck.Value == "" {
			out[ck.Name] = true
		}
	}
	return out
}

func TestRoutingAuthClearsAllAuthAndStateCookiesOnInvalidAndKilledSession(t *testing.T) {
	gin.SetMode(gin.TestMode)

	registry := NewHandlerRegistry()
	RegisterExistingHandlers(registry)
	authMw, err := registry.GetMiddleware("auth")
	require.NoError(t, err)

	r := gin.New()
	r.GET("/dashboard", authMw, func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	r.GET("/ui/cust/", func(c *gin.Context) {
		c.Set(middleware.LoginPathContextKey, "/customer/login")
		c.Next()
	}, authMw, func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	expectedCleared := []string{
		"auth_token", "access_token", "session_id",
		"customer_auth_token", "customer_access_token", "customer_session_id",
		"goatflow_logged_in", "goatflow_customer_logged_in",
	}

	t.Run("invalid JWT clears all auth/session/state cookies and redirects with next", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		req.Header.Set("Accept", "text/html")
		req.Header.Set("Cookie", "access_token=not-a-valid-jwt; session_id=stale; goatflow_logged_in=1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/login?next=%2Fdashboard", w.Header().Get("Location"))
		cleared := clearedCookieNames(w.Result().Cookies())
		for _, name := range expectedCleared {
			assert.True(t, cleared[name], "cookie %q must be cleared on invalid token", name)
		}
	})

	t.Run("killed session clears all auth/session/state cookies and respects LoginPathContextKey", func(t *testing.T) {
		jwtMgr := shared.GetJWTManager()
		require.NotNil(t, jwtMgr)
		tok, err := jwtMgr.GenerateTokenWithLogin("nonexistent-session-id", 1, "agent1", "agent1@example.test", "Agent", false, 1)
		require.NoError(t, err)

		req := httptest.NewRequest(http.MethodGet, "/ui/cust/", nil)
		req.Header.Set("Accept", "text/html")
		req.AddCookie(&http.Cookie{Name: "access_token", Value: tok})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusSeeOther, w.Code)
		assert.Equal(t, "/customer/login?next=%2Fui%2Fcust%2F", w.Header().Get("Location"))
		cleared := clearedCookieNames(w.Result().Cookies())
		for _, name := range expectedCleared {
			assert.True(t, cleared[name], "cookie %q must be cleared on killed session", name)
		}
	})

	t.Run("API token is rejected on session-only auth middleware", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/dashboard", nil)
		req.Header.Set("Authorization", "Bearer gf_live_token_abc")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Contains(t, w.Body.String(), "API tokens are not accepted")
	})
}
