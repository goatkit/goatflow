package middleware

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/goatkit/goatflow/internal/platform/apierrors"
	"github.com/goatkit/goatflow/internal/platform/convert"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

const (
	// DefaultAPIRateLimitPerMinute is the default per-user request budget for
	// JWT/session-authenticated API calls.
	DefaultAPIRateLimitPerMinute = 300

	// DefaultRefreshRateLimitPerMinute bounds POST /api/v1/auth/refresh per client IP.
	DefaultRefreshRateLimitPerMinute = 30

	apiRateLimitCheckedKey = "api_rate_limit_checked"
	backendOpTimeout       = 250 * time.Millisecond
)

// RateLimitBackend provides distributed token-bucket storage (e.g. Valkey).
type RateLimitBackend interface {
	TakeRateLimitToken(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, remaining int, retryAfter time.Duration, err error)
}

// APIRateLimitConfig holds the effective rate-limit settings for JWT/session APIs.
type APIRateLimitConfig struct {
	Enabled           bool
	RequestsPerMinute int
}

// RateLimiter implements a token bucket rate limiter with optional distributed backend.
type RateLimiter struct {
	mu             sync.RWMutex
	buckets        map[string]*bucket
	cleanup        time.Duration
	backend        RateLimitBackend
	lastBackendErr time.Time
}

type bucket struct {
	tokens     float64
	limit      float64 // max tokens (requests per window)
	refillRate float64 // tokens per second
	window     time.Duration
	lastRefill time.Time
}

var (
	// globalRateLimiter is used by webhook and public plugin UI rate limiters.
	globalRateLimiter = NewRateLimiter()

	// apiTokenRateLimiter holds per-token buckets, isolated from other keys.
	apiTokenRateLimiter = NewRateLimiter()

	// sessionAPIRateLimiter holds per-user buckets for JWT/session API calls
	// and per-IP buckets for token refresh calls.
	sessionAPIRateLimiter = NewRateLimiter()

	apiRateLimitExceeded = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "goatflow_api_rate_limit_exceeded_total",
			Help: "Total number of API requests rejected due to rate limiting.",
		},
		[]string{"principal"},
	)
)

func init() {
	if err := prometheus.DefaultRegisterer.Register(apiRateLimitExceeded); err != nil {
		var are prometheus.AlreadyRegisteredError
		if errors.As(err, &are) {
			if existing, ok := are.ExistingCollector.(*prometheus.CounterVec); ok {
				apiRateLimitExceeded = existing
			}
		}
	}
}

// GlobalRateLimiter returns the shared rate limiter instance.
func GlobalRateLimiter() *RateLimiter {
	return globalRateLimiter
}

// SetRateLimitBackend configures the shared distributed backend (typically Valkey)
// for all platform rate limiters. Passing nil clears the backend.
func SetRateLimitBackend(b RateLimitBackend) {
	sessionAPIRateLimiter.SetBackend(b)
	apiTokenRateLimiter.SetBackend(b)
	globalRateLimiter.SetBackend(b)
}

// ResetSessionAPIRateLimiter clears in-memory session API buckets (for tests).
func ResetSessionAPIRateLimiter() {
	sessionAPIRateLimiter.mu.Lock()
	sessionAPIRateLimiter.buckets = make(map[string]*bucket)
	sessionAPIRateLimiter.lastBackendErr = time.Time{}
	sessionAPIRateLimiter.mu.Unlock()
}

// NewRateLimiter creates a new rate limiter.
func NewRateLimiter() *RateLimiter {
	rl := &RateLimiter{
		buckets: make(map[string]*bucket),
		cleanup: 10 * time.Minute,
	}
	go rl.cleanupLoop()
	return rl
}

// SetBackend installs or clears the distributed rate-limit backend.
func (rl *RateLimiter) SetBackend(b RateLimitBackend) {
	rl.mu.Lock()
	rl.backend = b
	rl.mu.Unlock()
}

// Allow checks if a request is allowed and consumes a token from a bucket of
// limit requests per hour.
func (rl *RateLimiter) Allow(key string, limit int) bool {
	return rl.AllowPer(key, limit, time.Hour)
}

// AllowPer checks if a request is allowed and consumes a token from a bucket
// of limit requests per window.
func (rl *RateLimiter) AllowPer(key string, limit int, window time.Duration) bool {
	allowed, _, _ := rl.Take(key, limit, window)
	return allowed
}

// Take consumes a token using context.Background().
func (rl *RateLimiter) Take(key string, limit int, window time.Duration) (allowed bool, remaining int, retryAfter time.Duration) {
	return rl.TakeContext(context.Background(), key, limit, window)
}

// TakeContext checks if a request is allowed and consumes one token from a bucket
// of limit requests per window, delegating to the distributed backend when
// configured and falling back to the local in-memory bucket on backend error.
func (rl *RateLimiter) TakeContext(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, remaining int, retryAfter time.Duration) {
	if limit <= 0 || window <= 0 {
		return true, 0, 0
	}

	rl.mu.RLock()
	backend := rl.backend
	rl.mu.RUnlock()

	if backend != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		bctx, cancel := context.WithTimeout(ctx, backendOpTimeout)
		allowed, remaining, retryAfter, err := backend.TakeRateLimitToken(bctx, key, limit, window)
		cancel()
		if err == nil {
			return allowed, remaining, retryAfter
		}
		rl.logBackendFallback(err)
	}

	return rl.takeLocal(key, limit, window)
}

func (rl *RateLimiter) logBackendFallback(err error) {
	now := time.Now()
	rl.mu.Lock()
	shouldLog := rl.lastBackendErr.IsZero() || now.Sub(rl.lastBackendErr) >= time.Minute
	if shouldLog {
		rl.lastBackendErr = now
	}
	rl.mu.Unlock()
	if shouldLog {
		slog.Warn("rate limit backend unavailable, falling back to in-memory limiter", "error", err)
	}
}

func (rl *RateLimiter) takeLocal(key string, limit int, window time.Duration) (bool, int, time.Duration) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	refillRate := float64(limit) / window.Seconds()
	now := time.Now()
	b, exists := rl.buckets[key]
	if !exists {
		b = &bucket{
			tokens:     float64(limit),
			limit:      float64(limit),
			refillRate: refillRate,
			window:     window,
			lastRefill: now,
		}
		rl.buckets[key] = b
	} else {
		b.window = window
		if b.limit != float64(limit) || b.refillRate != refillRate {
			b.limit = float64(limit)
			b.refillRate = refillRate
		}
	}

	elapsed := now.Sub(b.lastRefill).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * b.refillRate
	}
	if b.tokens > b.limit {
		b.tokens = b.limit
	}
	b.lastRefill = now

	if b.tokens >= 1 {
		b.tokens--
		return true, int(b.tokens), 0
	}

	waitSec := 1
	if b.refillRate > 0 {
		if calc := int(math.Ceil((1.0 - b.tokens) / b.refillRate)); calc > 1 {
			waitSec = calc
		}
	}
	return false, 0, time.Duration(waitSec) * time.Second
}

// Remaining returns remaining tokens for a key in the local bucket.
func (rl *RateLimiter) Remaining(key string) int {
	rl.mu.RLock()
	defer rl.mu.RUnlock()

	if b, exists := rl.buckets[key]; exists {
		return int(b.tokens)
	}
	return 0
}

// cleanupLoop removes stale buckets periodically.
func (rl *RateLimiter) cleanupLoop() {
	ticker := time.NewTicker(rl.cleanup)
	for range ticker.C {
		rl.evictStaleBuckets(time.Now())
	}
}

// evictStaleBuckets removes buckets idle longer than their own window. A
// fixed cutoff would evict long-window buckets (e.g. the hourly API-token
// bucket) while they still hold un-refilled tokens, silently granting a
// fresh budget early.
func (rl *RateLimiter) evictStaleBuckets(now time.Time) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	for key, b := range rl.buckets {
		window := b.window
		if window <= 0 {
			window = rl.cleanup
		}
		if b.lastRefill.Before(now.Add(-window)) {
			delete(rl.buckets, key)
		}
	}
}

func parseAPIRateLimitConfig() (cfg APIRateLimitConfig, enabledInvalid bool, rpmInvalid bool, rawEnabled string, rawRPM string) {
	cfg = APIRateLimitConfig{
		Enabled:           true,
		RequestsPerMinute: DefaultAPIRateLimitPerMinute,
	}

	rawEnabled = strings.TrimSpace(os.Getenv("RATE_LIMIT_ENABLED"))
	if rawEnabled != "" {
		switch strings.ToLower(rawEnabled) {
		case "true", "1", "yes", "on":
			cfg.Enabled = true
		case "false", "0", "no", "off":
			cfg.Enabled = false
		default:
			enabledInvalid = true
		}
	}

	rawRPM = strings.TrimSpace(os.Getenv("RATE_LIMIT_REQUESTS_PER_MINUTE"))
	if rawRPM != "" {
		n, err := strconv.Atoi(rawRPM)
		if err != nil || n <= 0 {
			rpmInvalid = true
		} else {
			cfg.RequestsPerMinute = n
		}
	}

	return cfg, enabledInvalid, rpmInvalid, rawEnabled, rawRPM
}

func effectiveAPIRateLimitConfig() APIRateLimitConfig {
	cfg, _, _, _, _ := parseAPIRateLimitConfig()
	return cfg
}

// ValidateAPIRateLimitConfig logs warnings for invalid rate-limit env settings
// and records the effective configuration once at server startup.
func ValidateAPIRateLimitConfig() {
	cfg, enabledInvalid, rpmInvalid, rawEnabled, rawRPM := parseAPIRateLimitConfig()
	if enabledInvalid {
		slog.Warn("invalid RATE_LIMIT_ENABLED value; defaulting to enabled", "value", rawEnabled)
	}
	if rpmInvalid {
		slog.Warn("invalid RATE_LIMIT_REQUESTS_PER_MINUTE value; using default", "value", rawRPM, "default", DefaultAPIRateLimitPerMinute)
	}
	slog.Info("API rate limiting configured", "enabled", cfg.Enabled, "requests_per_minute", cfg.RequestsPerMinute)
}

// IsAPIPath reports whether path is an API route rather than an HTML page.
func IsAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/") || strings.Contains(path, "/api/")
}

// isHTMXRequest reports whether the request is an HTMX fragment navigation
// (HX-Request: true), as opposed to a full-page or API request.
func isHTMXRequest(c *gin.Context) bool {
	return c != nil && c.Request != nil && strings.EqualFold(c.GetHeader("HX-Request"), "true")
}

// IsAPIRequestForRateLimit reports whether the request should be subject to the
// general API rate limit (API path or non-HTML client request). HTMX page
// navigations to non-API paths are exempt: they are interactive UI fragments,
// not API calls, and charging them against the API budget caused spurious
// 429s during normal browsing. HTMX requests to /api/ paths still count.
func IsAPIRequestForRateLimit(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	if IsAPIPath(c.Request.URL.Path) {
		return true
	}
	if isHTMXRequest(c) {
		return false
	}
	return !wantsHTMLPage(c)
}

func sessionRateLimitKey(c *gin.Context) (principal string, key string) {
	principal = "agent"
	if IsCustomerPrincipal(c) {
		principal = "customer"
	}

	var ident string
	if v, ok := c.Get("user_id"); ok {
		if uid := convert.ToUint(v, 0); uid > 0 {
			ident = strconv.FormatUint(uint64(uid), 10)
		}
	}
	if ident == "" {
		for _, ctxKey := range []string{"customer_login", "username", "user_email"} {
			if s := strings.TrimSpace(c.GetString(ctxKey)); s != "" {
				ident = s
				break
			}
		}
	}
	if ident == "" {
		ident = "ip:" + c.ClientIP()
	}

	return principal, "session:" + principal + ":" + ident
}

func writeRateLimitHeaders(c *gin.Context, limit, remaining int) {
	if remaining < 0 {
		remaining = 0
	}
	c.Header("X-RateLimit-Limit", strconv.Itoa(limit))
	c.Header("X-RateLimit-Remaining", strconv.Itoa(remaining))
}

func retryAfterSeconds(retryAfter time.Duration) string {
	sec := int((retryAfter + time.Second - 1) / time.Second)
	if sec < 1 {
		sec = 1
	}
	return strconv.Itoa(sec)
}

// AllowSessionAPIRequest enforces the general per-user rate limit on
// JWT/session-authenticated API requests. It sets X-RateLimit-* headers and,
// when the budget is spent, records the rejection metric, returns 429 with
// Retry-After, aborts the request and returns false.
func AllowSessionAPIRequest(c *gin.Context) bool {
	if c == nil {
		return true
	}
	if c.Request != nil && isHTMXRequest(c) && !IsAPIPath(c.Request.URL.Path) {
		return true
	}
	if _, already := c.Get(apiRateLimitCheckedKey); already {
		return true
	}
	if _, hasAPIToken := c.Get("api_token"); hasAPIToken {
		return true
	}
	c.Set(apiRateLimitCheckedKey, true)

	cfg := effectiveAPIRateLimitConfig()
	if !cfg.Enabled {
		return true
	}

	principal, key := sessionRateLimitKey(c)
	var reqCtx context.Context
	if c.Request != nil {
		reqCtx = c.Request.Context()
	}
	allowed, remaining, retryAfter := sessionAPIRateLimiter.TakeContext(reqCtx, key, cfg.RequestsPerMinute, time.Minute)
	writeRateLimitHeaders(c, cfg.RequestsPerMinute, remaining)
	if allowed {
		return true
	}

	apiRateLimitExceeded.WithLabelValues(principal).Inc()
	c.Header("Retry-After", retryAfterSeconds(retryAfter))
	apierrors.Error(c, apierrors.CodeRateLimited)
	c.Abort()
	return false
}

// AllowRefreshTokenRequest enforces a per-IP rate limit on POST /api/v1/auth/refresh.
func AllowRefreshTokenRequest(c *gin.Context) bool {
	if c == nil {
		return true
	}
	cfg := effectiveAPIRateLimitConfig()
	if !cfg.Enabled {
		return true
	}

	key := "refresh:ip:" + c.ClientIP()
	var reqCtx context.Context
	if c.Request != nil {
		reqCtx = c.Request.Context()
	}
	allowed, remaining, retryAfter := sessionAPIRateLimiter.TakeContext(reqCtx, key, DefaultRefreshRateLimitPerMinute, time.Minute)
	writeRateLimitHeaders(c, DefaultRefreshRateLimitPerMinute, remaining)
	if allowed {
		return true
	}

	apiRateLimitExceeded.WithLabelValues("refresh_ip").Inc()
	c.Header("Retry-After", retryAfterSeconds(retryAfter))
	apierrors.Error(c, apierrors.CodeRateLimited)
	c.Abort()
	return false
}

// allowAPITokenRequest enforces user_api_tokens.rate_limit (requests per hour,
// DefaultRateLimit when unset) for a request authenticated by apiToken. It
// sets the X-RateLimit-* headers and, when the budget is spent, answers 429
// with Retry-After, aborts the request and returns false.
func allowAPITokenRequest(c *gin.Context, apiToken *platformmodels.APIToken) bool {
	limit := apiToken.RateLimit
	if limit <= 0 {
		limit = platformmodels.DefaultRateLimit
	}
	key := "token:" + strconv.FormatInt(apiToken.ID, 10)
	var reqCtx context.Context
	if c.Request != nil {
		reqCtx = c.Request.Context()
	}
	allowed, remaining, retryAfter := apiTokenRateLimiter.TakeContext(reqCtx, key, limit, time.Hour)

	writeRateLimitHeaders(c, limit, remaining)
	if allowed {
		return true
	}
	apiRateLimitExceeded.WithLabelValues("token").Inc()
	c.Header("Retry-After", retryAfterSeconds(retryAfter))
	apierrors.Error(c, apierrors.CodeRateLimited)
	c.Abort()
	return false
}
