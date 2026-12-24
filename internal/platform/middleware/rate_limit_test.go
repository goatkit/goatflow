package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// =============================================================================
// RATE LIMITER CORE TESTS
// =============================================================================

func TestRateLimiter_AllowsRequestsWithinLimit(t *testing.T) {
	rl := NewRateLimiter()
	key := "test:within-limit"
	limit := 10

	// Should allow 'limit' requests
	for i := 0; i < limit; i++ {
		allowed := rl.Allow(key, limit)
		assert.True(t, allowed, "request %d should be allowed", i+1)
	}
}

func TestRateLimiter_BlocksRequestsOverLimit(t *testing.T) {
	rl := NewRateLimiter()
	key := "test:over-limit"
	limit := 5

	// Exhaust the limit
	for i := 0; i < limit; i++ {
		rl.Allow(key, limit)
	}

	// Next request should be blocked
	allowed := rl.Allow(key, limit)
	assert.False(t, allowed, "request over limit should be blocked")
}

func TestRateLimiter_DifferentKeysHaveSeparateLimits(t *testing.T) {
	rl := NewRateLimiter()
	limit := 3

	// Exhaust key1
	for i := 0; i < limit; i++ {
		rl.Allow("key1", limit)
	}

	// key1 should be blocked
	assert.False(t, rl.Allow("key1", limit), "key1 should be blocked")

	// key2 should still work
	assert.True(t, rl.Allow("key2", limit), "key2 should be allowed")
}

func TestRateLimiter_RemainingReturnsCorrectCount(t *testing.T) {
	rl := NewRateLimiter()
	key := "test:remaining"
	limit := 10

	// Use 3 tokens
	for i := 0; i < 3; i++ {
		rl.Allow(key, limit)
	}

	remaining := rl.Remaining(key)
	// Should have 7 remaining (10 - 3)
	assert.Equal(t, 7, remaining, "should have 7 tokens remaining")
}

func TestRateLimiter_RemainingReturnsZeroForUnknownKey(t *testing.T) {
	rl := NewRateLimiter()
	remaining := rl.Remaining("unknown:key")
	assert.Equal(t, 0, remaining, "unknown key should return 0 remaining")
}

// =============================================================================
// PER-TOKEN LIMIT (user_api_tokens.rate_limit)
// =============================================================================

func tokenLimitRouter(token *platformmodels.APIToken) *gin.Engine {
	router := gin.New()
	router.GET("/test", func(c *gin.Context) {
		if !allowAPITokenRequest(c, token) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	return router
}

func serveTokenLimit(router *gin.Engine) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/test", nil))
	return w
}

func TestAllowAPITokenRequest_EnforcesTokenLimit(t *testing.T) {
	old := apiTokenRateLimiter
	apiTokenRateLimiter = NewRateLimiter()
	defer func() { apiTokenRateLimiter = old }()

	router := tokenLimitRouter(&platformmodels.APIToken{ID: 101, RateLimit: 3})
	for i := range 3 {
		w := serveTokenLimit(router)
		assert.Equal(t, http.StatusOK, w.Code, "request %d", i+1)
		assert.Equal(t, "3", w.Header().Get("X-RateLimit-Limit"))
		assert.Equal(t, strconv.Itoa(2-i), w.Header().Get("X-RateLimit-Remaining"))
	}

	w := serveTokenLimit(router)
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "1200", w.Header().Get("Retry-After"), "3/hour refills one request every 1200s")
	assert.Equal(t, "0", w.Header().Get("X-RateLimit-Remaining"))

	other := tokenLimitRouter(&platformmodels.APIToken{ID: 102, RateLimit: 3})
	assert.Equal(t, http.StatusOK, serveTokenLimit(other).Code, "another token has its own budget")
}

func TestAllowAPITokenRequest_UnsetLimitUsesDefault(t *testing.T) {
	old := apiTokenRateLimiter
	apiTokenRateLimiter = NewRateLimiter()
	defer func() { apiTokenRateLimiter = old }()

	w := serveTokenLimit(tokenLimitRouter(&platformmodels.APIToken{ID: 201, RateLimit: 0}))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, strconv.Itoa(platformmodels.DefaultRateLimit), w.Header().Get("X-RateLimit-Limit"))
}

// =============================================================================
// DISTRIBUTED BACKEND & FALLBACK
// =============================================================================

type stubRateLimitBackend struct {
	calls      int
	lastKey    string
	lastLimit  int
	lastWindow time.Duration
	allowed    bool
	remaining  int
	retryAfter time.Duration
	err        error
}

func (s *stubRateLimitBackend) TakeRateLimitToken(_ context.Context, key string, limit int, window time.Duration) (bool, int, time.Duration, error) {
	s.calls++
	s.lastKey = key
	s.lastLimit = limit
	s.lastWindow = window
	return s.allowed, s.remaining, s.retryAfter, s.err
}

func TestRateLimiter_TakeContextBackendAndFallback(t *testing.T) {
	rl := NewRateLimiter()
	backend := &stubRateLimitBackend{
		allowed:    true,
		remaining:  42,
		retryAfter: 0,
	}
	rl.SetBackend(backend)

	allowed, rem, retry := rl.TakeContext(context.Background(), "session:agent:1", 100, time.Minute)
	assert.True(t, allowed)
	assert.Equal(t, 42, rem)
	assert.Equal(t, time.Duration(0), retry)
	assert.Equal(t, 1, backend.calls)
	assert.Equal(t, "session:agent:1", backend.lastKey)
	assert.Equal(t, 100, backend.lastLimit)
	assert.Equal(t, time.Minute, backend.lastWindow)

	// When backend returns an error, TakeContext falls back to the local bucket.
	backend.err = errors.New("valkey timeout")
	for i := range 2 {
		allowed, rem, retry = rl.TakeContext(context.Background(), "fallback:k", 2, time.Minute)
		assert.True(t, allowed, "local fallback request %d", i+1)
		assert.Equal(t, 1-i, rem)
		assert.Equal(t, time.Duration(0), retry)
	}
	allowed, rem, retry = rl.TakeContext(context.Background(), "fallback:k", 2, time.Minute)
	assert.False(t, allowed)
	assert.Equal(t, 0, rem)
	assert.GreaterOrEqual(t, retry, time.Second)
}

// =============================================================================
// GENERAL JWT / SESSION API RATE LIMITING
// =============================================================================

func sessionLimitRouter(setupCtx func(*gin.Context)) *gin.Engine {
	router := gin.New()
	router.GET("/api/v1/tickets", func(c *gin.Context) {
		if setupCtx != nil {
			setupCtx(c)
		}
		if !AllowSessionAPIRequest(c) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true})
	})
	return router
}

func TestAllowSessionAPIRequest_EnforcesLimitAndHeaders(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Cleanup(ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "3")

	router := sessionLimitRouter(func(c *gin.Context) {
		c.Set("user_id", uint(7))
		c.Set("user_role", "Agent")
		c.Set("is_customer", false)
	})

	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "request %d", i+1)
		assert.Equal(t, "3", w.Header().Get("X-RateLimit-Limit"))
		assert.Equal(t, strconv.Itoa(2-i), w.Header().Get("X-RateLimit-Remaining"))
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "3", w.Header().Get("X-RateLimit-Limit"))
	assert.Equal(t, "0", w.Header().Get("X-RateLimit-Remaining"))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "core:rate_limited")
}

func TestAllowSessionAPIRequest_IsolatesAgentAndCustomerAndUsersOnSameIP(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Cleanup(ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "1")

	agent1 := sessionLimitRouter(func(c *gin.Context) {
		c.Set("user_id", uint(42))
		c.Set("user_role", "Agent")
		c.Set("is_customer", false)
	})
	customer1 := sessionLimitRouter(func(c *gin.Context) {
		c.Set("user_id", uint(42))
		c.Set("user_role", "Customer")
		c.Set("is_customer", true)
	})
	agent2 := sessionLimitRouter(func(c *gin.Context) {
		c.Set("user_id", uint(43))
		c.Set("user_role", "Agent")
		c.Set("is_customer", false)
	})

	call := func(r *gin.Engine) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil)
		req.RemoteAddr = "198.51.100.10:12345"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	assert.Equal(t, http.StatusOK, call(agent1))
	assert.Equal(t, http.StatusTooManyRequests, call(agent1))
	assert.Equal(t, http.StatusOK, call(customer1), "customer id 42 must not collide with agent id 42")
	assert.Equal(t, http.StatusOK, call(agent2), "agent id 43 on same IP has its own bucket")
}

func TestAllowSessionAPIRequest_RespectsDisableAndSkipsTokensAndDeduplicates(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Cleanup(ResetSessionAPIRateLimiter)

	t.Run("disabled via env", func(t *testing.T) {
		t.Setenv("RATE_LIMIT_ENABLED", "false")
		t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "1")
		router := sessionLimitRouter(func(c *gin.Context) {
			c.Set("user_id", uint(5))
			c.Set("user_role", "Agent")
		})
		for range 4 {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil))
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Empty(t, w.Header().Get("X-RateLimit-Limit"))
		}
	})

	t.Run("skips api_token callers", func(t *testing.T) {
		ResetSessionAPIRateLimiter()
		t.Setenv("RATE_LIMIT_ENABLED", "true")
		t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "1")
		router := sessionLimitRouter(func(c *gin.Context) {
			c.Set("user_id", uint(5))
			c.Set("api_token", &platformmodels.APIToken{ID: 99})
		})
		for range 3 {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil))
			assert.Equal(t, http.StatusOK, w.Code)
		}
	})

	t.Run("deduplicates within same gin context", func(t *testing.T) {
		ResetSessionAPIRateLimiter()
		t.Setenv("RATE_LIMIT_ENABLED", "true")
		t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "2")
		router := gin.New()
		router.GET("/api/v1/stacked", func(c *gin.Context) {
			c.Set("user_id", uint(88))
			c.Set("user_role", "Agent")
			require.True(t, AllowSessionAPIRequest(c))
			require.True(t, AllowSessionAPIRequest(c))
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/stacked", nil))
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, "1", w.Header().Get("X-RateLimit-Remaining"), "two calls in one request consume only 1 token")
	})

	t.Run("invalid env values fall back safely", func(t *testing.T) {
		t.Setenv("RATE_LIMIT_ENABLED", "maybe")
		t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "-5")
		cfg := effectiveAPIRateLimitConfig()
		assert.True(t, cfg.Enabled)
		assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)

		t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "not-a-number")
		cfg = effectiveAPIRateLimitConfig()
		assert.Equal(t, DefaultAPIRateLimitPerMinute, cfg.RequestsPerMinute)
	})
}

func TestAllowRefreshTokenRequest_EnforcesPerIPLimit(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Cleanup(ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")

	router := gin.New()
	router.POST("/api/v1/auth/refresh", func(c *gin.Context) {
		if !AllowRefreshTokenRequest(c) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})

	for i := range DefaultRefreshRateLimitPerMinute {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
		req.RemoteAddr = "203.0.113.5:1000"
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, "refresh %d", i+1)
		assert.Equal(t, strconv.Itoa(DefaultRefreshRateLimitPerMinute), w.Header().Get("X-RateLimit-Limit"))
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	req.RemoteAddr = "203.0.113.5:1000"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	assert.Equal(t, "0", w.Header().Get("X-RateLimit-Remaining"))
	assert.NotEmpty(t, w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), "core:rate_limited")

	// Different IP still succeeds.
	req2 := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	req2.RemoteAddr = "203.0.113.6:1000"
	w2 := httptest.NewRecorder()
	router.ServeHTTP(w2, req2)
	assert.Equal(t, http.StatusOK, w2.Code)
}

func TestIsAPIPathAndRequestClassification(t *testing.T) {
	assert.True(t, IsAPIPath("/api"))
	assert.True(t, IsAPIPath("/api/v1/tickets"))
	assert.True(t, IsAPIPath("/customer/api/v1/tokens"))
	assert.True(t, IsAPIPath("/admin/api/audit-log"))
	assert.False(t, IsAPIPath("/dashboard"))
	assert.False(t, IsAPIPath("/customer/tickets"))

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/dashboard", nil)
	c.Request.Header.Set("Accept", "text/html")
	assert.False(t, IsAPIRequestForRateLimit(c))

	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/plugins/kb/articles", nil)
	c.Request.Header.Set("Accept", "text/html")
	assert.True(t, IsAPIRequestForRateLimit(c))

	c.Request = httptest.NewRequest(http.MethodGet, "/plugins/kb/data", nil)
	c.Request.Header.Set("Accept", "application/json")
	assert.True(t, IsAPIRequestForRateLimit(c))
}

func TestRateLimiter_EvictStaleBucketsUsesOwnWindow(t *testing.T) {
	rl := NewRateLimiter()
	now := time.Now()

	// Hourly bucket (API-token path) idle 15 minutes: past the old fixed
	// 10-minute cutoff, but well inside its own 1h window.
	allowed, _, _ := rl.Take("token:hourly", 2, time.Hour)
	require.True(t, allowed)
	rl.mu.Lock()
	rl.buckets["token:hourly"].lastRefill = now.Add(-15 * time.Minute)
	rl.buckets["token:hourly"].tokens = 0 // spent budget must survive eviction
	rl.mu.Unlock()

	rl.evictStaleBuckets(now)
	_, exists := rl.buckets["token:hourly"]
	require.True(t, exists, "hourly bucket idle 15m must be retained")
	allowed, _, _ = rl.Take("token:hourly", 2, time.Hour)
	assert.False(t, allowed, "retained hourly bucket must not grant a fresh budget")

	// A per-minute bucket idle 15 minutes is stale and must be evicted.
	allowed, _, _ = rl.Take("session:minute", 5, time.Minute)
	require.True(t, allowed)
	rl.mu.Lock()
	rl.buckets["session:minute"].lastRefill = now.Add(-15 * time.Minute)
	rl.mu.Unlock()
	rl.evictStaleBuckets(now)
	_, exists = rl.buckets["session:minute"]
	assert.False(t, exists, "minute bucket idle 15m must be evicted")

	// Hourly bucket past its own window is evicted.
	rl.mu.Lock()
	rl.buckets["token:hourly"].lastRefill = now.Add(-61 * time.Minute)
	rl.mu.Unlock()
	rl.evictStaleBuckets(now)
	_, exists = rl.buckets["token:hourly"]
	assert.False(t, exists, "hourly bucket idle >1h must be evicted")
}

func TestIsAPIRequestForRateLimit_HTMXPageNavigationExempt(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)

	c.Request = httptest.NewRequest(http.MethodGet, "/admin/tickets", nil)
	c.Request.Header.Set("HX-Request", "true")
	c.Request.Header.Set("Accept", "text/html")
	assert.False(t, IsAPIRequestForRateLimit(c), "HTMX page navigation must not count against the API budget")

	// HTMX requests to /api/ paths are still API requests.
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/tickets", nil)
	c.Request.Header.Set("HX-Request", "true")
	assert.True(t, IsAPIRequestForRateLimit(c))

	// Non-HTMX JSON request to a page path still counts.
	c.Request = httptest.NewRequest(http.MethodGet, "/admin/tickets", nil)
	c.Request.Header.Set("Accept", "application/json")
	assert.True(t, IsAPIRequestForRateLimit(c))
}

func TestAllowSessionAPIRequest_HTMXPageNavigationExempt(t *testing.T) {
	ResetSessionAPIRateLimiter()
	t.Cleanup(ResetSessionAPIRateLimiter)
	t.Setenv("RATE_LIMIT_ENABLED", "true")
	t.Setenv("RATE_LIMIT_REQUESTS_PER_MINUTE", "1")

	router := gin.New()
	router.GET("/admin/tickets", func(c *gin.Context) {
		c.Set("user_id", uint(9))
		if !AllowSessionAPIRequest(c) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
	for i := range 3 {
		req := httptest.NewRequest(http.MethodGet, "/admin/tickets", nil)
		req.Header.Set("HX-Request", "true")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code, "HTMX navigation %d must be exempt", i+1)
	}
}
