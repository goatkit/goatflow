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

// TestPluginUIUnauthenticatedAndWrongRoleRedirects verifies the full pluginui
// middleware chain: unauthenticated browser loads redirect to the UI role's
// login page with ?next=, wrong-principal browser loads redirect to that UI
// role's login page (never the opposite one), and non-browser/HTMX requests
// get JSON 401/403 instead of redirects.
func TestPluginUIUnauthenticatedAndWrongRoleRedirects(t *testing.T) {
	gin.SetMode(gin.TestMode)

	redirectAuth := func(c *gin.Context) {
		switch c.GetHeader("X-Test-Principal") {
		case "agent":
			c.Set("user_id", 1)
			c.Set("user_role", "Agent")
			c.Set("is_customer", false)
			c.Next()
		case "customer":
			c.Set("user_id", 2)
			c.Set("user_role", "Customer")
			c.Set("is_customer", true)
			c.Next()
		default:
			if middleware.IsHTMLPageRequest(c) {
				c.Redirect(http.StatusSeeOther, middleware.LoginRedirectURL(c))
			} else {
				c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			}
			c.Abort()
		}
	}

	eng := gin.New()
	auth := UIAuth{
		Authenticate: redirectAuth,
		RequireGroup: func(string) gin.HandlerFunc { return func(c *gin.Context) { c.Next() } },
		Envelope:     nopEnvelope,
	}

	custUI := gatedUI(TypeCustomerApp, nil)
	custUI.FullID = "cust_portal"
	agentUI := gatedUI(TypeAgentApp, nil)
	agentUI.FullID = "agent_desk"

	require.NoError(t, registerOneUI(eng, custUI, nil, &mockCaller{}, &mockRenderer{}, auth, slog.Default()))
	require.NoError(t, registerOneUI(eng, agentUI, nil, &mockCaller{}, &mockRenderer{}, auth, slog.Default()))

	// Unauthenticated HTML GET to customer_app -> /customer/login?next=...
	req := httptest.NewRequest(http.MethodGet, "/ui/cust_portal/", nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/customer/login?next=%2Fui%2Fcust_portal%2F", w.Header().Get("Location"))

	// Unauthenticated HTML GET to agent_app -> /login?next=...
	req = httptest.NewRequest(http.MethodGet, "/ui/agent_desk/", nil)
	req.Header.Set("Accept", "text/html")
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login?next=%2Fui%2Fagent_desk%2F", w.Header().Get("Location"))

	// Agent hitting customer_app HTML GET -> /customer/login (NOT /login!).
	req = httptest.NewRequest(http.MethodGet, "/ui/cust_portal/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Test-Principal", "agent")
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// Customer hitting agent_app HTML GET -> /login.
	req = httptest.NewRequest(http.MethodGet, "/ui/agent_desk/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("X-Test-Principal", "customer")
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))

	// HTMX request from wrong principal gets 403 JSON, not redirect.
	req = httptest.NewRequest(http.MethodGet, "/ui/cust_portal/", nil)
	req.Header.Set("Accept", "text/html")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-Test-Principal", "agent")
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)

	// Unauthenticated JSON request gets 401 JSON, not redirect.
	req = httptest.NewRequest(http.MethodGet, "/ui/cust_portal/", nil)
	req.Header.Set("Accept", "application/json")
	w = httptest.NewRecorder()
	eng.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}
