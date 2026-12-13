package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/service"
)

func TestAPIRateLimit_UnifiedAuthJWTAndTokenIsolation(t *testing.T) {
	WithCleanDB(t)
	middleware.ResetSessionAPIRateLimiter()
	t.Cleanup(middleware.ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")

	db, err := database.GetDB()
	require.NoError(t, err)

	svc := service.NewAPITokenService(db)
	middleware.SetAPITokenVerifier(svc)
	t.Cleanup(func() { middleware.SetAPITokenVerifier(nil) })

	apiTok, err := svc.GenerateToken(context.Background(), &models.APITokenCreateRequest{Name: "rl-iso", Scopes: []string{"tickets:read"}}, 1, models.APITokenUserAgent, 1)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM user_api_tokens WHERE id = ?"), apiTok.ID)
	})
	_, err = db.Exec(database.ConvertPlaceholders("UPDATE user_api_tokens SET rate_limit = ? WHERE id = ?"), 5, apiTok.ID)
	require.NoError(t, err)

	jwtTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/v1/probe", middleware.UnifiedAuthMiddleware(shared.GetJWTManager()), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"success": true})
	})

	call := func(tok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/probe", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	for i := range 2 {
		w := call(jwtTok)
		require.Equal(t, http.StatusOK, w.Code, "jwt request %d: %s", i+1, w.Body.String())
		assert.Equal(t, "2", w.Header().Get("X-RateLimit-Limit"))
	}
	w := call(jwtTok)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Contains(t, w.Body.String(), "core:rate_limited")

	// API token for the same user uses its own per-token budget (5/hr) and is unaffected.
	wTok := call(apiTok.Token)
	require.Equal(t, http.StatusOK, wTok.Code)
	assert.Equal(t, "5", wTok.Header().Get("X-RateLimit-Limit"))
}

func TestAPIRateLimit_AuthYAMLAndSessionOrJWTChaining(t *testing.T) {
	WithCleanDB(t)
	middleware.ResetSessionAPIRateLimiter()
	t.Cleanup(middleware.ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")

	jwtTok := testSessionToken(t, 1, "root@localhost", "root@localhost", "Admin", true, 0)

	gin.SetMode(gin.TestMode)
	reg := routing.NewHandlerRegistry()
	routing.RegisterExistingHandlers(reg)
	authMW, err := reg.GetMiddleware("auth")
	require.NoError(t, err)
	require.NotNil(t, authMW)

	router := gin.New()
	router.GET("/dashboard", authMW, func(c *gin.Context) {
		c.String(http.StatusOK, "html-ok")
	})
	router.GET("/api/preferences/theme", authMW, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	router.GET("/api/v1/plugins/stacked", authMW, SessionOrJWTAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	router.GET("/api/v1/plugins/direct", SessionOrJWTAuth(), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	call := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+jwtTok)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// HTML pages behind "auth" do not consume the API rate-limit budget.
	for range 4 {
		w := call("/dashboard")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Empty(t, w.Header().Get("X-RateLimit-Limit"))
	}

	// Stacked "auth" + SessionOrJWTAuth consumes only 1 token per request, and
	// shares the per-user bucket with /api/preferences/theme and direct SessionOrJWTAuth.
	w1 := call("/api/v1/plugins/stacked")
	require.Equal(t, http.StatusOK, w1.Code)
	assert.Equal(t, "1", w1.Header().Get("X-RateLimit-Remaining"))

	w2 := call("/api/v1/plugins/direct")
	require.Equal(t, http.StatusOK, w2.Code)
	assert.Equal(t, "0", w2.Header().Get("X-RateLimit-Remaining"))

	w3 := call("/api/preferences/theme")
	require.Equal(t, http.StatusTooManyRequests, w3.Code)
	assert.Contains(t, w3.Body.String(), "core:rate_limited")
}

func TestAPIRateLimit_CustomerPortalGateAPIOnly(t *testing.T) {
	WithCleanDB(t)
	middleware.ResetSessionAPIRateLimiter()
	t.Cleanup(middleware.ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")

	db, err := database.GetDB()
	require.NoError(t, err)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	custLogin := "rl-cust-" + suffix + "@example.com"
	custID := custAttInsertCustomer(t, db, custLogin)
	custJWT := testSessionToken(t, uint(custID), custLogin, custLogin, "Customer", false, 0)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	gate := middleware.CustomerPortalGate(shared.GetJWTManager())
	router.GET("/customer/tickets", gate, func(c *gin.Context) {
		c.String(http.StatusOK, "customer-html")
	})
	router.GET("/customer/api/preferences/2fa/status", gate, func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	call := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+custJWT)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	// HTML portal pages do not consume the customer's API budget.
	for range 4 {
		w := call("/customer/tickets")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Empty(t, w.Header().Get("X-RateLimit-Limit"))
	}

	for i := range 2 {
		w := call("/customer/api/preferences/2fa/status")
		require.Equal(t, http.StatusOK, w.Code, "customer API %d", i+1)
		assert.Equal(t, "2", w.Header().Get("X-RateLimit-Limit"))
	}

	w := call("/customer/api/preferences/2fa/status")
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Contains(t, w.Body.String(), "core:rate_limited")
}

func TestAPIRateLimit_RefreshEndpoint(t *testing.T) {
	middleware.ResetSessionAPIRateLimiter()
	t.Cleanup(middleware.ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	router := NewSimpleRouter()
	for i := range middleware.DefaultRefreshRateLimitPerMinute {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{"refresh_token":"invalid"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.77:4321"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusUnauthorized, w.Code, "request %d should reach auth check", i+1)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{"refresh_token":"invalid"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.77:4321"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "core:rate_limited")
}
