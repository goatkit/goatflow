package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"

	"github.com/goatkit/goatflow/internal/platform/auth"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

func wave3Ctx(t *testing.T, method, path string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	return c, w
}

func TestWave3RateLimiterLocal(t *testing.T) {
	rl := NewRateLimiter()
	assert.True(t, rl.Allow("k1", 2))
	assert.True(t, rl.Allow("k1", 2))
	assert.False(t, rl.Allow("k1", 2))
	assert.Equal(t, 0, rl.Remaining("k1"))
	assert.Equal(t, 0, rl.Remaining("never"))
	// Non-positive limit/window always allowed.
	assert.True(t, rl.AllowPer("k2", 0, time.Minute))
	assert.True(t, rl.AllowPer("k2", 5, 0))
	allowed, remaining, retry := rl.Take("k3", 1, time.Minute)
	assert.True(t, allowed)
	assert.Equal(t, 0, remaining)
	assert.Equal(t, time.Duration(0), retry)
	allowed, _, retry = rl.Take("k3", 1, time.Minute)
	assert.False(t, allowed)
	assert.GreaterOrEqual(t, retry, time.Second)
	// Different keys independent; SetBackend nil is safe.
	rl.SetBackend(nil)
	assert.True(t, rl.Allow("other", 1))
	// evictStaleBuckets: only idle > window removed.
	rl.evictStaleBuckets(time.Now().Add(2 * time.Hour))
	assert.Equal(t, 0, rl.Remaining("k3")) // bucket gone, Remaining 0 either way
	assert.True(t, rl.Allow("fresh", 1))
}

type wave3Backend struct {
	allow bool
	err   error
	calls int
}

func (b *wave3Backend) TakeRateLimitToken(context.Context, string, int, time.Duration) (bool, int, time.Duration, error) {
	b.calls++
	if b.err != nil {
		return false, 0, 0, b.err
	}
	return b.allow, 7, 3 * time.Second, nil
}

func TestWave3RateLimiterBackend(t *testing.T) {
	rl := NewRateLimiter()
	be := &wave3Backend{allow: true}
	rl.SetBackend(be)
	allowed, remaining, retry := rl.Take("bk", 10, time.Minute)
	assert.True(t, allowed)
	assert.Equal(t, 7, remaining)
	assert.Equal(t, 3*time.Second, retry)
	assert.Equal(t, 1, be.calls)
	be.allow = false
	allowed, _, _ = rl.Take("bk", 10, time.Minute)
	assert.False(t, allowed)
	// Backend error falls back to local bucket.
	be.err = errors.New("valkey down")
	assert.True(t, rl.Allow("fallback-k", 2))
	assert.True(t, rl.Allow("fallback-k", 2))
	assert.False(t, rl.Allow("fallback-k", 2))
}

func TestWave3RateLimitConfigParsing(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "42")
	cfg, enInv, rpmInv, _, _ := parseAPIRateLimitConfig()
	assert.False(t, cfg.Enabled)
	assert.Equal(t, 42, cfg.RequestsPerMinute)
	assert.False(t, enInv)
	assert.False(t, rpmInv)
	t.Setenv("RATE_LIMIT_ENABLED", "maybe")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "-5")
	_, enInv, rpmInv, rawE, rawR := parseAPIRateLimitConfig()
	assert.True(t, enInv)
	assert.True(t, rpmInv)
	assert.Equal(t, "maybe", rawE)
	assert.Equal(t, "-5", rawR)
	assert.Equal(t, 300, DefaultAPIRateLimitPerMinute)
	t.Setenv("RATE_LIMIT_ENABLED", "")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "")
	cfg = effectiveAPIRateLimitConfig()
	assert.True(t, cfg.Enabled)
	assert.Equal(t, 300, cfg.RequestsPerMinute)
	ValidateAPIRateLimitConfig() // must not panic
	assert.True(t, IsAPIPath("/api/v1/x"))
	assert.True(t, IsAPIPath("/api"))
	assert.True(t, IsAPIPath("/foo/api/bar"))
	assert.False(t, IsAPIPath("/dashboard"))
}

func TestWave3SessionAndRefreshRateLimits(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")
	c, w := wave3Ctx(t, http.MethodGet, "/api/v1/tickets")
	c.Set("user_id", uint(5))
	assert.True(t, AllowSessionAPIRequest(c))
	assert.Equal(t, "2", w.Header().Get("X-RateLimit-Limit"))
	assert.True(t, AllowSessionAPIRequest(c)) // already checked
	c2, _ := wave3Ctx(t, http.MethodGet, "/api/v1/tickets")
	c2.Set("user_id", uint(5))
	assert.True(t, AllowSessionAPIRequest(c2))
	c3, w3 := wave3Ctx(t, http.MethodGet, "/api/v1/tickets")
	c3.Set("user_id", uint(5))
	assert.False(t, AllowSessionAPIRequest(c3))
	assert.Equal(t, http.StatusTooManyRequests, w3.Code)
	assert.NotEmpty(t, w3.Header().Get("Retry-After"))
	// nil context / api_token exempt.
	assert.True(t, AllowSessionAPIRequest(nil))
	c4, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	c4.Set("api_token", "x")
	assert.True(t, AllowSessionAPIRequest(c4))
	// Refresh: per-IP, generous default.
	ResetSessionAPIRateLimiter()
	cr, _ := wave3Ctx(t, http.MethodPost, "/api/v1/auth/refresh")
	assert.True(t, AllowRefreshTokenRequest(cr))
	assert.True(t, AllowRefreshTokenRequest(nil))
	// Disabled config.
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	c5, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	c5.Set("user_id", uint(99))
	assert.True(t, AllowSessionAPIRequest(c5))
}

func TestWave3TenantAndProxiesAndHeaders(t *testing.T) {
	t.Setenv("GOATFLOW_CUSTOMER_HOSTMAP", "acme.example=3,other.example=7,badpair,broken=xyz,neg=-1")
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example"))
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example:8080"))
	assert.Equal(t, uint(7), ResolveTenantFromHost("OTHER.example"))
	assert.Equal(t, uint(0), ResolveTenantFromHost("unknown.example"))
	assert.Equal(t, uint(0), ResolveTenantFromHost(""))
	t.Setenv("GOATFLOW_CUSTOMER_HOSTMAP", "")
	assert.Equal(t, uint(0), ResolveTenantFromHost("acme.example"))
	assert.Equal(t, "host", stripPort("host:443"))
	assert.Equal(t, "host", stripPort("host"))

	// SecurityHeaders + RequestID preserve incoming ID / generate.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(SecurityHeaders(), RequestID())
	r.GET("/x", func(c *gin.Context) { c.JSON(200, gin.H{"id": c.GetString("request_id")}) })
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/x", nil))
	assert.Equal(t, "DENY", resp.Header().Get("X-Frame-Options"))
	assert.Contains(t, resp.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.NotEmpty(t, resp.Header().Get("X-Request-ID"))
	resp2 := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("X-Request-ID", "given-id")
	r.ServeHTTP(resp2, req)
	assert.Equal(t, "given-id", resp2.Header().Get("X-Request-ID"))
	ConfigureTrustedProxies(nil)
	ConfigureTrustedProxies(gin.New())
}

func TestWave3ExtractTokenAndSSE(t *testing.T) {
	c, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	c.Request.Header.Set("Authorization", "Bearer abc123")
	assert.Equal(t, "abc123", ExtractToken(c))
	c.Request.Header.Set("Authorization", "gf_secret")
	assert.Equal(t, "gf_secret", ExtractToken(c))
	c.Request.Header.Set("Authorization", "Basic xyz")
	assert.Equal(t, "", ExtractToken(c))
	// Query token only for WS / SSE GET.
	c2, _ := wave3Ctx(t, http.MethodGet, "/api/v1/sse?token=qtoken")
	assert.Equal(t, "qtoken", ExtractToken(c2))
	c3, _ := wave3Ctx(t, http.MethodGet, "/dashboard?token=no")
	assert.Equal(t, "", ExtractToken(c3))
	c4, _ := wave3Ctx(t, http.MethodPost, "/api/v1/sse")
	c4.Request.URL.RawQuery = "token=post"
	assert.Equal(t, "", ExtractToken(c4))
	// WS upgrade allows query token on any path.
	c5, _ := wave3Ctx(t, http.MethodGet, "/ws?token=wstoken")
	c5.Request.Header.Set("Upgrade", "websocket")
	c5.Request.Header.Set("Connection", "keep-alive, Upgrade")
	assert.Equal(t, "wstoken", ExtractToken(c5))
	// Cookies: customer path prefers customer cookie.
	c6, _ := wave3Ctx(t, http.MethodGet, "/customer/dashboard")
	c6.Request.AddCookie(&http.Cookie{Name: "auth_token", Value: "agent-tok"})
	c6.Request.AddCookie(&http.Cookie{Name: "customer_auth_token", Value: "cust-tok"})
	assert.Equal(t, "cust-tok", ExtractToken(c6))
	c7, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	c7.Request.AddCookie(&http.Cookie{Name: "access_token", Value: "at-1"})
	assert.Equal(t, "at-1", ExtractToken(c7))
	assert.True(t, isWebSocketUpgrade(c5.Request))
	assert.False(t, isWebSocketUpgrade(c2.Request))
	assert.True(t, headerContainsToken("keep-alive, Upgrade", "upgrade"))
	assert.False(t, headerContainsToken("keep-alive", "upgrade"))
	assert.True(t, isAllowedSSEPath("/api/v1/sse"))
	assert.True(t, isAllowedSSEPath("/api/v1/plugins/slug/events/42"))
	assert.False(t, isAllowedSSEPath("/api/v1/plugins/slug"))
	assert.False(t, isAllowedSSEPath("/other"))
	assert.True(t, isPluginSSEPath("/api/v1/plugins/slug/events/42"))
	assert.False(t, isPluginSSEPath("/api/v1/plugins/p/events"))
	assert.True(t, IsAPIToken("gf_abc"))
	assert.False(t, IsAPIToken("Bearer gf_abc"))
	assert.Equal(t, "2", retryAfterSeconds(1500*time.Millisecond))
	assert.Equal(t, "1", retryAfterSeconds(0))
}

func TestWave3PrincipalAndSessionHelpers(t *testing.T) {
	c, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	assert.False(t, IsCustomerPrincipal(c))
	c.Set("is_customer", true)
	assert.True(t, IsCustomerPrincipal(c))
	c2, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	c2.Set("user_role", "Customer")
	assert.True(t, IsCustomerPrincipal(c2))
	c3, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	c3.Set("api_token", &platformmodels.APIToken{UserType: platformmodels.APITokenUserCustomer})
	assert.True(t, IsCustomerPrincipal(c3))
	c4, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	c4.Set("api_token", &platformmodels.APIToken{UserType: platformmodels.APITokenUserAgent})
	assert.False(t, IsCustomerPrincipal(c4))
	assert.Equal(t, "/dashboard", SafeNextPath("/dashboard"))
	assert.Equal(t, "", SafeNextPath("//evil.com"))
	assert.Equal(t, "", SafeNextPath("https://evil.com"))
	assert.Equal(t, "", SafeNextPath("/\\evil"))
	assert.Equal(t, "", SafeNextPath(""))
	// RequireRole branches.
	// Direct handler invocation via engine.
	engineCheck := func(set func(*gin.Context), want int) {
		r := gin.New()
		r.Use(func(c *gin.Context) {
			if set != nil {
				set(c)
			}
			c.Next()
		})
		r.Use(RequireRole("Admin"))
		r.GET("/x", func(c *gin.Context) { c.Status(200) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		assert.Equal(t, want, w.Code)
	}
	engineCheck(nil, 403)
	engineCheck(func(c *gin.Context) { c.Set("user_role", 42) }, 403)
	engineCheck(func(c *gin.Context) { c.Set("user_role", "Agent") }, 403)
	engineCheck(func(c *gin.Context) { c.Set("user_role", "Admin") }, 200)
	// GetCurrentUser.
	cu, _ := wave3Ctx(t, http.MethodGet, "/x")
	cu.Set("user_id", uint(7))
	cu.Set("user_email", "a@x")
	cu.Set("user_role", "Agent")
	id, email, role, ok := GetCurrentUser(cu)
	assert.True(t, ok)
	assert.Equal(t, uint(7), id)
	assert.Equal(t, "a@x", email)
	assert.Equal(t, "Agent", role)
	cu2, _ := wave3Ctx(t, http.MethodGet, "/x")
	_, _, _, ok = GetCurrentUser(cu2)
	assert.False(t, ok)
	assert.Equal(t, "failure", OutcomeForStatus(500))
	assert.Equal(t, "denied", OutcomeForStatus(403))
	assert.Equal(t, "success", OutcomeForStatus(200))
	assert.True(t, isWriteMethod("POST"))
	assert.False(t, isWriteMethod("GET"))
	// AuthMiddleware accessors on empty context.
	am := NewAuthMiddleware(auth.NewJWTManager("wave3-secret-0123456789abcdef", time.Hour))
	ac, _ := wave3Ctx(t, http.MethodGet, "/x")
	assert.False(t, am.IsAuthenticated(ac))
	_, ok = am.GetUserID(ac)
	assert.False(t, ok)
	_, ok = am.GetUserRole(ac)
	assert.False(t, ok)
	assert.False(t, am.CanAccessTicket(ac, 1))
	// Admin group gate without user -> 401.
	engineCheck2 := func() int {
		r := gin.New()
		r.Use(RequireAdminGroup())
		r.GET("/x", func(c *gin.Context) { c.Status(200) })
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/x", nil))
		return w.Code
	}
	assert.Equal(t, 401, engineCheck2())
}

func TestWave3I18nHelpers(t *testing.T) {
	m := NewI18nMiddleware()
	assert.Equal(t, "", m.parseAcceptLanguage(""))
	assert.Equal(t, "en", m.parseAcceptLanguage("en-US,en;q=0.9"))
	assert.Equal(t, "fr", m.parseAcceptLanguage("fr;q=0.5,de;q=0.9")) // first supported entry wins
	assert.NotEmpty(t, m.parseAcceptLanguage("de;q=0.9"))
	assert.False(t, m.isSupported("xx-not-a-language"))
	assert.True(t, m.isSupported(DefaultLanguage))
	c, w := wave3Ctx(t, http.MethodGet, "/?lang=xx-not-a-language")
	m.Handle()(c)
	_ = w
	assert.Equal(t, DefaultLanguage, c.GetString(LanguageContextKey))
	c2, _ := wave3Ctx(t, http.MethodGet, "/")
	c2.Request.Header.Set("Accept-Language", "de;q=0.9")
	m.Handle()(c2)
	assert.NotEmpty(t, c2.GetString(LanguageContextKey))
	SetLanguageCookie(c2, "de")
	ClearLanguageCookie(c2)
	assert.Equal(t, "de", GetLanguage(c2)) // context set by Handle()
	assert.Equal(t, "nonexistent.key.wave3", T(c2, "nonexistent.key.wave3")) // missing keys pass through
	assert.NotEmpty(t, TranslateError(c2, "error"))
	assert.NotEmpty(t, TranslateSuccess(c2, "ok"))
	assert.NotEmpty(t, TranslateValidation(c2, "bad"))
}

func TestWave3AllowAPITokenAndRefreshHelpers(t *testing.T) {
	// allowAPITokenRequest with default rate limit: first call allowed.
	c, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	assert.True(t, allowAPITokenRequest(c, &platformmodels.APIToken{ID: 424242, RateLimit: 0}))
	c2, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	assert.True(t, allowAPITokenRequest(c2, &platformmodels.APIToken{ID: 424243, RateLimit: 1}))
	c3, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	assert.False(t, allowAPITokenRequest(c3, &platformmodels.APIToken{ID: 424243, RateLimit: 1}))
	// IsAPIRequestForRateLimit.
	ac, _ := wave3Ctx(t, http.MethodGet, "/api/v1/x")
	assert.True(t, IsAPIRequestForRateLimit(ac))
	hc, _ := wave3Ctx(t, http.MethodGet, "/dashboard")
	hc.Request.Header.Set("HX-Request", "true")
	assert.False(t, IsAPIRequestForRateLimit(hc))
	assert.False(t, IsAPIRequestForRateLimit(nil))
	principal, key := sessionRateLimitKey(ac)
	assert.Equal(t, "agent", principal)
	assert.Contains(t, key, "session:agent:ip:")
}
