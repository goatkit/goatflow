package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// seedCtx installs an authenticated identity the way auth middleware would.
func seedCtx(c *gin.Context, userID any, role string, extra map[string]any) {
	if userID != nil {
		c.Set("user_id", userID)
	}
	if role != "" {
		c.Set("user_role", role)
	}
	for k, v := range extra {
		c.Set(k, v)
	}
}

func serve(t *testing.T, mw gin.HandlerFunc, setup func(*gin.Context), method, path string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if setup != nil {
			setup(c)
		}
		c.Next()
	})
	r.Use(mw)
	r.Handle(method, path, func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRequireAgentAndCustomerPrincipalMatrix(t *testing.T) {
	jsonHeaders := map[string]string{"Accept": "application/json"}

	// Anonymous: 401 on both.
	assert.Equal(t, http.StatusUnauthorized, serve(t, RequireAgent(), nil, "GET", "/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusUnauthorized, serve(t, RequireCustomer(), nil, "GET", "/x", jsonHeaders).Code)

	// Agent JWT: admitted to agent, refused from customer routes.
	assert.Equal(t, http.StatusOK, serve(t, RequireAgent(), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusForbidden, serve(t, RequireCustomer(), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/x", jsonHeaders).Code)

	// Customer JWT (role Customer): admitted to customer, refused from agent.
	assert.Equal(t, http.StatusOK, serve(t, RequireCustomer(), func(c *gin.Context) {
		seedCtx(c, 9, "Customer", nil)
	}, "GET", "/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusForbidden, serve(t, RequireAgent(), func(c *gin.Context) {
		seedCtx(c, 9, "Customer", nil)
	}, "GET", "/x", jsonHeaders).Code)

	// A customer API token is a customer even when its role was set to "User".
	assert.True(t, IsCustomerPrincipal(func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set("api_token", &platformmodels.APIToken{UserType: platformmodels.APITokenUserCustomer})
		return c
	}()))
	assert.False(t, IsCustomerPrincipal(func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set("api_token", &platformmodels.APIToken{UserType: platformmodels.APITokenUserAgent})
		return c
	}()))
}

func TestDenyPrincipalRedirectsBrowserPageRequestsToLogin(t *testing.T) {
	html := map[string]string{"Accept": "text/html"}
	w := serve(t, RequireAgent(), nil, "GET", "/dashboard", html)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))

	w = serve(t, RequireCustomer(), nil, "GET", "/customer/home", html)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// API paths never redirect, even with an HTML Accept header.
	w = serve(t, RequireAgent(), nil, "GET", "/api/v1/x", html)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	// HTMX page navigation is not a browser page load either.
	w = serve(t, RequireAgent(), nil, "GET", "/dashboard", map[string]string{"Accept": "text/html", "HX-Request": "true"})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	// Non-GET requests never redirect.
	w = serve(t, RequireAgent(), nil, "POST", "/dashboard", html)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestRequireRoleDecisions(t *testing.T) {
	w := serve(t, RequireRole("Admin"), nil, "GET", "/x", nil)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = serve(t, RequireRole("Admin"), func(c *gin.Context) { c.Set("user_role", 42) }, "GET", "/x", nil)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = serve(t, RequireRole("Admin", "Agent"), func(c *gin.Context) { c.Set("user_role", "Agent") }, "GET", "/x", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	w = serve(t, RequireRole("Admin"), func(c *gin.Context) { c.Set("user_role", "agent") }, "GET", "/x", nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "role matching is exact, not case-insensitive")
}

func TestRequirePermissionFamily(t *testing.T) {
	rbac := auth.NewRBAC()
	jsonHeaders := map[string]string{"Accept": "application/json"}

	// No role: API gets 403 JSON, browser gets redirected to login.
	assert.Equal(t, http.StatusForbidden, serve(t, RequirePermission(rbac, auth.PermissionAdminAccess), nil, "GET", "/api/v1/x", jsonHeaders).Code)
	w := serve(t, RequirePermission(rbac, auth.PermissionAdminAccess), nil, "GET", "/admin", nil)
	assert.Equal(t, http.StatusSeeOther, w.Code)
	assert.Equal(t, "/login?error=access_denied", w.Header().Get("Location"))

	// Agent lacks admin access; admin passes; any-of passes for agents.
	assert.Equal(t, http.StatusForbidden, serve(t, RequirePermission(rbac, auth.PermissionAdminAccess), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusOK, serve(t, RequirePermission(rbac, auth.PermissionAdminAccess), func(c *gin.Context) {
		seedCtx(c, 1, "Admin", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusOK, serve(t, RequireAnyPermission(rbac, auth.PermissionAdminAccess, auth.PermissionTicketRead), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusOK, serve(t, RequireAgentAccess(rbac), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusForbidden, serve(t, RequireAgentAccess(rbac), func(c *gin.Context) {
		seedCtx(c, 1, "Customer", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
	assert.Equal(t, http.StatusForbidden, serve(t, RequireAdminAccess(rbac), func(c *gin.Context) {
		seedCtx(c, 1, "Agent", nil)
	}, "GET", "/api/v1/x", jsonHeaders).Code)
}

func TestGetCurrentUserRequiresFullIdentity(t *testing.T) {
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		return c
	}
	c := newCtx()
	_, _, _, ok := GetCurrentUser(c)
	assert.False(t, ok)
	c.Set("user_id", 5)
	c.Set("user_role", "Agent")
	_, _, _, ok = GetCurrentUser(c)
	assert.False(t, ok, "email is required too")
	c.Set("user_email", "a@x")
	id, email, role, ok := GetCurrentUser(c)
	assert.True(t, ok)
	assert.Equal(t, uint(5), id)
	assert.Equal(t, "a@x", email)
	assert.Equal(t, "Agent", role)
}

func TestOptionalAuthLeavesAnonymousAndRevokedAnonymous(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useFakeSessions(t, "live")
	m := auth.NewJWTManager("middleware-auth-suite-signing-key-0123456789", time.Hour)

	run := func(token string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(OptionalAuth(m))
		r.GET("/x", func(c *gin.Context) {
			_, authenticated := c.Get("authenticated")
			c.JSON(http.StatusOK, gin.H{"authenticated": authenticated})
		})
		req := httptest.NewRequest("GET", "/x", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	assert.Contains(t, run("").Body.String(), `"authenticated":false`)
	good, err := m.GenerateTokenWithLogin("live", 3, "alice", "a@x", "Agent", false, 1)
	require.NoError(t, err)
	assert.Contains(t, run(good).Body.String(), `"authenticated":true`)
	killed, err := m.GenerateTokenWithLogin("killed", 3, "alice", "a@x", "Agent", false, 1)
	require.NoError(t, err)
	assert.Contains(t, run(killed).Body.String(), `"authenticated":false`, "a killed session must not authenticate, even with a valid token")
	assert.Contains(t, run("garbage").Body.String(), `"authenticated":false`)
}

func TestRequireAdminGroupWithoutUserID(t *testing.T) {
	w := serve(t, RequireAdminGroup(), nil, "GET", "/admin", nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "no user_id in context must be refused before any DB lookup")
}

func TestAdminAuditOutcomeMappingAndWriteMethod(t *testing.T) {
	assert.Equal(t, "denied", OutcomeForStatus(http.StatusUnauthorized))
	assert.Equal(t, "denied", OutcomeForStatus(http.StatusForbidden))
	assert.Equal(t, "success", OutcomeForStatus(http.StatusOK))
	assert.Equal(t, "success", OutcomeForStatus(http.StatusCreated))
	assert.Equal(t, "success", OutcomeForStatus(http.StatusFound))
	assert.Equal(t, "failure", OutcomeForStatus(http.StatusBadRequest))
	assert.Equal(t, "failure", OutcomeForStatus(http.StatusInternalServerError))
	assert.True(t, isWriteMethod("POST"))
	assert.True(t, isWriteMethod("PUT"))
	assert.True(t, isWriteMethod("PATCH"))
	assert.True(t, isWriteMethod("DELETE"))
	assert.False(t, isWriteMethod("GET"))
	assert.False(t, isWriteMethod("HEAD"))

	// Read requests pass through AuditAdminWrite untouched.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(AuditAdminWrite)
	r.GET("/x", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestExtractTokenSourcesAndQueryTokenRestriction(t *testing.T) {
	newCtx := func(method, path string) (*gin.Context, *http.Request) {
		req := httptest.NewRequest(method, path, nil)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		return c, req
	}
	c, req := newCtx("GET", "/x")
	req.Header.Set("Authorization", "Bearer abc123")
	assert.Equal(t, "abc123", ExtractToken(c))

	c, req = newCtx("GET", "/x")
	req.Header.Set("Authorization", "gf_abc123")
	assert.Equal(t, "gf_abc123", ExtractToken(c), "raw gf_ tokens are accepted without Bearer")

	c, req = newCtx("GET", "/x")
	req.Header.Set("Authorization", "Basic dXNlcjpwYXNz")
	assert.Empty(t, ExtractToken(c), "non-Bearer, non-gf Authorization headers carry no token")

	// Query tokens only on WebSocket upgrades and allow-listed SSE paths.
	c, req = newCtx("GET", "/x?token=querytok")
	assert.Empty(t, ExtractToken(c), "plain GET query tokens are refused")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "keep-alive, Upgrade")
	assert.Equal(t, "querytok", ExtractToken(c))

	c, _ = newCtx("POST", "/api/v1/plugins/p/events/ch?token=querytok")
	assert.Empty(t, ExtractToken(c), "query tokens require GET")

	// Customer cookies win on /customer paths.
	c, _ = newCtx("GET", "/customer/home")
	c.Request.AddCookie(&http.Cookie{Name: "auth_token", Value: "agenttok"})
	c.Request.AddCookie(&http.Cookie{Name: "customer_auth_token", Value: "custtok"})
	assert.Equal(t, "custtok", ExtractToken(c))
	c, _ = newCtx("GET", "/home")
	c.Request.AddCookie(&http.Cookie{Name: "auth_token", Value: "agenttok"})
	c.Request.AddCookie(&http.Cookie{Name: "customer_auth_token", Value: "custtok"})
	assert.Equal(t, "agenttok", ExtractToken(c))
	assert.True(t, IsAPIToken("gf_123"))
	assert.False(t, IsAPIToken("abc123"))
}

func TestRequireScopeDecisions(t *testing.T) {
	// No api_token in context: the middleware is a no-op for JWT callers.
	assert.Equal(t, http.StatusOK, serve(t, RequireScope("tickets:read"), nil, "GET", "/x", nil).Code)

	withToken := func(scopes []string, userType platformmodels.APITokenUserType, role string) func(*gin.Context) {
		return func(c *gin.Context) {
			c.Set("api_token", &platformmodels.APIToken{Scopes: scopes, UserType: userType})
			c.Set("user_role", role)
		}
	}
	assert.Equal(t, http.StatusOK, serve(t, RequireScope("tickets:read"), withToken([]string{"tickets:*"}, platformmodels.APITokenUserAgent, "User"), "GET", "/x", nil).Code)
	assert.Equal(t, http.StatusForbidden, serve(t, RequireScope("tickets:read"), withToken([]string{"admin:*"}, platformmodels.APITokenUserAgent, "User"), "GET", "/x", nil).Code)
	assert.Equal(t, http.StatusOK, serve(t, RequireScope("tickets:read"), withToken([]string{"tickets:read"}, platformmodels.APITokenUserCustomer, "Customer"), "GET", "/x", nil).Code,
		"non-agent-only scopes are available to customer tokens")
	assert.Equal(t, http.StatusForbidden, serve(t, RequireScope("admin:*"), withToken([]string{"admin:*"}, platformmodels.APITokenUserCustomer, "Customer"), "GET", "/x", nil).Code,
		"agent-only scopes must refuse customer tokens even when the scope string matches")
}

func TestAPITokenMiddlewareRejectsNonAPITokenAndMissingVerifier(t *testing.T) {
	SetAPITokenVerifier(nil)
	w := serve(t, APITokenAuthMiddleware(), nil, "GET", "/x", map[string]string{"Authorization": "Bearer not-a-gf-token"})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	w = serve(t, APITokenAuthMiddleware(), nil, "GET", "/x", map[string]string{"Authorization": "gf_abc"})
	assert.Equal(t, http.StatusServiceUnavailable, w.Code, "no verifier configured must not authenticate anything")
}

func TestI18nAcceptLanguageAndCookieFallback(t *testing.T) {
	m := NewI18nMiddleware()
	assert.Equal(t, "en", m.parseAcceptLanguage("en-US,en;q=0.9,es;q=0.8"))
	assert.Equal(t, "de", m.parseAcceptLanguage("xx;q=0.9,de;q=0.8"), "unsupported first entries are skipped")
	assert.Equal(t, "", m.parseAcceptLanguage(""))
	assert.Equal(t, "", m.parseAcceptLanguage("xx-YY,zz;q=0.5"))
	assert.True(t, m.isSupported("en"))
	assert.False(t, m.isSupported("xx"))

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/", nil)
	assert.Equal(t, DefaultLanguage, GetLanguage(c))
	c.Request.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	assert.Equal(t, "de", GetLanguage(c))
	c.Request = httptest.NewRequest("GET", "/", nil)
	c.Request.AddCookie(&http.Cookie{Name: "lang", Value: "xx"})
	assert.Equal(t, DefaultLanguage, GetLanguage(c), "unsupported cookie values fall back to the default")
}

func TestRateLimitConfigHelpers(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "not-a-bool")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "banana")
	assert.NotPanics(t, func() { ValidateAPIRateLimitConfig() }, "invalid env must warn and default, not crash startup")

	cfg, enabledInvalid, rpmInvalid, _, _ := parseAPIRateLimitConfig()
	assert.True(t, enabledInvalid)
	assert.True(t, rpmInvalid)
	assert.True(t, cfg.Enabled, "invalid enabled value defaults to enabled")
	assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)

	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "42")
	cfg, enabledInvalid, rpmInvalid, _, _ = parseAPIRateLimitConfig()
	assert.False(t, enabledInvalid)
	assert.False(t, rpmInvalid)
	assert.False(t, cfg.Enabled)
	assert.Equal(t, 42, cfg.RequestsPerMinute)
	assert.Equal(t, "1", retryAfterSeconds(0))
	assert.Equal(t, "1", retryAfterSeconds(500*time.Millisecond))
	assert.Equal(t, "2", retryAfterSeconds(1500*time.Millisecond))

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set("user_id", 7)
	principal, key := sessionRateLimitKey(c)
	assert.Equal(t, "agent", principal)
	assert.Equal(t, "session:agent:7", key)
	c.Set("is_customer", true)
	principal, _ = sessionRateLimitKey(c)
	assert.Equal(t, "customer", principal)
}

func TestDatabaseHealthCheckBypassesStaticAndHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(DatabaseHealthCheck())
	r.GET("/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	r.GET("/static/app.css", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	r.GET("/api/v1/x", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
	r.GET("/page", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })

	// Static and health endpoints never touch the database.
	for _, path := range []string{"/health", "/static/app.css"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		assert.Equal(t, http.StatusOK, w.Code, path)
	}
	// With no database configured, API requests get JSON 503 and pages get
	// HTML 503. When a live test database is reachable (toolbox), the
	// request proceeds to the handler instead — either outcome proves the
	// check ran; only the 503 shape is pinned when it happens.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/x", nil))
	if w.Code == http.StatusServiceUnavailable {
		assert.Contains(t, w.Body.String(), "Database connection failed")
	} else {
		assert.Equal(t, http.StatusOK, w.Code)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/page", nil))
	if w.Code == http.StatusServiceUnavailable {
		assert.Contains(t, w.Body.String(), "<html")
	} else {
		assert.Equal(t, http.StatusOK, w.Code)
	}
}

func TestIsDatabaseCheckAPIRequestClassification(t *testing.T) {
	newCtx := func(path string, headers map[string]string) *gin.Context {
		req := httptest.NewRequest("GET", path, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		return c
	}
	assert.True(t, isDatabaseCheckAPIRequest(newCtx("/api/v1/x", nil)))
	assert.True(t, isDatabaseCheckAPIRequest(newCtx("/page", map[string]string{"Accept": "application/json"})))
	assert.True(t, isDatabaseCheckAPIRequest(newCtx("/page", map[string]string{"Content-Type": "application/json"})))
	assert.False(t, isDatabaseCheckAPIRequest(newCtx("/page", map[string]string{"Accept": "text/html"})))
	assert.False(t, isDatabaseCheckAPIRequest(newCtx("/api", nil)), "bare /api without trailing slash is not an API check path")
}
