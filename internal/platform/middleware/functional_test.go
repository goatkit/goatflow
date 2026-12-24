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
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
)

// A distributed backend that always errors must not open the floodgates:
// TakeContext falls back to the local bucket, which still exhausts.
type failingBackend struct{ calls int }

func (f *failingBackend) TakeRateLimitToken(context.Context, string, int, time.Duration) (bool, int, time.Duration, error) {
	f.calls++
	return false, 0, 0, errors.New("valkey down")
}

type denyBackend struct{}

func (denyBackend) TakeRateLimitToken(context.Context, string, int, time.Duration) (bool, int, time.Duration, error) {
	return false, 0, 42 * time.Second, nil
}

func TestRateLimiterBackendErrorFallsBackToLocalBudget(t *testing.T) {
	rl := NewRateLimiter()
	be := &failingBackend{}
	rl.SetBackend(be)
	for i := range 3 {
		allowed, _, _ := rl.Take("k", 3, time.Minute)
		assert.True(t, allowed, "call %d within local budget", i+1)
	}
	allowed, _, retry := rl.Take("k", 3, time.Minute)
	assert.False(t, allowed, "local fallback must still enforce the limit")
	assert.Greater(t, retry, time.Duration(0))
	assert.GreaterOrEqual(t, be.calls, 4, "backend must have been consulted first")
}

func TestRateLimiterBackendDenialPropagatesRetryAfter(t *testing.T) {
	rl := NewRateLimiter()
	rl.SetBackend(denyBackend{})
	allowed, remaining, retry := rl.Take("k", 10, time.Minute)
	assert.False(t, allowed)
	assert.Equal(t, 0, remaining)
	assert.Equal(t, 42*time.Second, retry)
	// Clearing the backend restores local behaviour.
	rl.SetBackend(nil)
	allowed, _, _ = rl.Take("k", 10, time.Minute)
	assert.True(t, allowed)
}

func TestRateLimiterNonPositiveLimitAlwaysAllows(t *testing.T) {
	rl := NewRateLimiter()
	assert.True(t, rl.Allow("k", 0))
	assert.True(t, rl.Allow("k", -5))
	allowed, _, _ := rl.Take("k", 5, 0)
	assert.True(t, allowed, "non-positive window must not block")
}

// Exhausting the session API budget answers 429 with Retry-After, and a
// different user still has a fresh budget.
func TestAllowSessionAPIRequest429AfterBudget(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")
	ResetSessionAPIRateLimiter()
	defer ResetSessionAPIRateLimiter()

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("user_id", uint(77))
		if !AllowSessionAPIRequest(c) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	router.GET("/api/v1/ping", func(c *gin.Context) { c.Status(http.StatusOK) })

	for i := range 2 {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/ping", nil))
		assert.Equal(t, http.StatusOK, w.Code, "request %d", i+1)
		assert.Equal(t, "2", w.Header().Get("X-RateLimit-Limit"))
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/ping", nil))
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))

	// Disabled rate limiting never blocks.
	t.Setenv("RATE_LIMIT_ENABLED", "false")
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/ping", nil))
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestAllowRefreshTokenRequestPerIPBudget(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	ResetSessionAPIRateLimiter()
	defer ResetSessionAPIRateLimiter()
	// Default refresh budget is 30/min; consume it via the shared limiter key.
	router := gin.New()
	router.Use(func(c *gin.Context) {
		if !AllowRefreshTokenRequest(c) {
			return
		}
		c.Status(http.StatusOK)
	})
	router.POST("/api/v1/auth/refresh", func(c *gin.Context) { c.Status(http.StatusOK) })
	for i := range DefaultRefreshRateLimitPerMinute {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/v1/auth/refresh", nil)
		req.RemoteAddr = "203.0.113.9:1234"
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "request %d", i+1)
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/v1/auth/refresh", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestParseAPIRateLimitConfigEnv(t *testing.T) {
	t.Setenv("RATE_LIMIT_ENABLED", "off")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "7")
	cfg, enInv, rpmInv, _, _ := parseAPIRateLimitConfig()
	assert.False(t, cfg.Enabled)
	assert.Equal(t, 7, cfg.RequestsPerMinute)
	assert.False(t, enInv)
	assert.False(t, rpmInv)

	t.Setenv("RATE_LIMIT_ENABLED", "maybe")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "-3")
	cfg, enInv, rpmInv, _, _ = parseAPIRateLimitConfig()
	assert.True(t, cfg.Enabled, "invalid enabled value defaults to enabled")
	assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)
	assert.True(t, enInv)
	assert.True(t, rpmInv)

	t.Setenv("RATE_LIMIT_ENABLED", "")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "")
	cfg, _, _, _, _ = parseAPIRateLimitConfig()
	assert.True(t, cfg.Enabled)
	assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)
}

func TestRequireAuthRejectsExpiredAndBadSignature(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("APP_ENV", "production")
	jwtManager := auth.NewJWTManager("middleware-functional-signing-key-0123456789", time.Hour)
	useFakeSessions(t, "live")
	m := NewAuthMiddleware(jwtManager)
	router := gin.New()
	router.Use(m.RequireAuth())
	router.GET("/protected", func(c *gin.Context) { c.Status(http.StatusOK) })

	shortLived := auth.NewJWTManager("middleware-functional-signing-key-0123456789", time.Nanosecond)
	expired, err := shortLived.GenerateTokenWithDuration("live", 1, "a@b.c", "a@b.c", "Agent", false, 0, time.Nanosecond)
	time.Sleep(2 * time.Millisecond)
	require.NoError(t, err)
	other := auth.NewJWTManager("middleware-functional-signing-key-9876543210", time.Hour)
	wrongSig, err := other.GenerateTokenWithLogin("live", 1, "a@b.c", "a@b.c", "Agent", false, 0)
	require.NoError(t, err)
	for name, tok := range map[string]string{"expired": expired, "wrong-signature": wrongSig, "garbage": "not-a-jwt"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/protected", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
		assert.Contains(t, w.Body.String(), "Invalid or expired token", name)
	}
	// Missing token.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/protected", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "Missing authorization token")
}

func TestRequireRoleAndGetCurrentUser(t *testing.T) {
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set("user_id", uint(5))
		c.Set("user_email", "a@b.c")
		c.Set("user_role", "Agent")
		c.Next()
	})
	router.GET("/agent", RequireRole("Agent", "Admin"), func(c *gin.Context) {
		id, email, role, ok := GetCurrentUser(c)
		c.JSON(200, gin.H{"id": id, "email": email, "role": role, "ok": ok})
	})
	router.GET("/admin", RequireRole("Admin"), func(c *gin.Context) { c.Status(200) })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/agent", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"email":"a@b.c"`)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/admin", nil))
	assert.Equal(t, http.StatusForbidden, w.Code)

	// No identity at all -> forbidden (session RequireRole), and GetCurrentUser fails.
	bare := gin.New()
	bare.GET("/x", RequireRole("Agent"), func(c *gin.Context) { c.Status(200) })
	w = httptest.NewRecorder()
	bare.ServeHTTP(w, httptest.NewRequest("GET", "/x", nil))
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestSecurityHeadersAndRequestID(t *testing.T) {
	router := gin.New()
	router.Use(SecurityHeaders(), RequestID())
	router.GET("/x", func(c *gin.Context) { c.Status(200) })
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest("GET", "/x", nil))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.NotEmpty(t, w.Header().Get("X-Request-ID"))

	// A client-supplied request ID is preserved, not replaced.
	w = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/x", nil)
	req.Header.Set("X-Request-ID", "trace-123")
	router.ServeHTTP(w, req)
	assert.Equal(t, "trace-123", w.Header().Get("X-Request-ID"))
}

func TestResolveTenantFromHost(t *testing.T) {
	t.Setenv("GOATFLOW_CUSTOMER_HOSTMAP", "acme.example=3,beta.example=4,broken,gamma.example=xyz")
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example"))
	assert.Equal(t, uint(3), ResolveTenantFromHost("acme.example:8443"), "port must be stripped")
	assert.Equal(t, uint(4), ResolveTenantFromHost("BETA.EXAMPLE"))
	assert.Equal(t, uint(0), ResolveTenantFromHost("unknown.example"))
	assert.Equal(t, uint(0), ResolveTenantFromHost("gamma.example"), "non-numeric id ignored")
	assert.Equal(t, uint(0), ResolveTenantFromHost(""))
	t.Setenv("GOATFLOW_CUSTOMER_HOSTMAP", "")
	assert.Equal(t, uint(0), ResolveTenantFromHost("acme.example"))
}

func TestAPIPathClassification(t *testing.T) {
	assert.True(t, IsAPIPath("/api/v1/tickets"))
	assert.True(t, IsAPIPath("/api"))
	assert.True(t, IsAPIPath("/customer/api/x"))
	assert.False(t, IsAPIPath("/tickets"))
	assert.False(t, IsAPIPath("/"))
}

func TestExtractTokenSources(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/api/x", nil)
	assert.Equal(t, "", ExtractToken(c))
	c.Request.Header.Set("Authorization", "Bearer abc")
	assert.Equal(t, "abc", ExtractToken(c))
	c.Request.Header.Del("Authorization")
	c.Request.AddCookie(&http.Cookie{Name: "auth_token", Value: "cookie-tok"})
	assert.Equal(t, "cookie-tok", ExtractToken(c))
}
