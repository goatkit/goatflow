package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Functional tests for the handler registry the YAML router resolves through:
// ensureCoreHandlers must register the legacy/customer names, and the
// db-wrapping closures it installs must actually work when invoked.

func TestCoreHandlerRegistryResolvesAndRuns(t *testing.T) {
	ensureCoreHandlers()
	// Idempotent: a second pass changes nothing observable.
	ensureCoreHandlers()

	for _, name := range []string{
		"handleLoginPage", "handle2FAPage", "handleAuthLogin", "handleTickets",
		"handleTicketDetail", "handleCustomerLogin", "handleCustomerDashboard",
		"handleCustomerTickets", "handleCustomerCloseTicket", "handleCustomerLogout",
		"handleHealthCheck", "handleMetrics", "handleRoot",
	} {
		h, ok := GetHandler(name)
		assert.True(t, ok, name+" must be registered")
		assert.NotNil(t, h, name)
	}
	_, ok := GetHandler("zz-no-such-handler")
	assert.False(t, ok)

	names := ListHandlers()
	assert.Contains(t, names, "handleTicketDetail")
	for i := 1; i < len(names); i++ {
		require.Less(t, names[i-1], names[i], "ListHandlers must be sorted")
	}

	// The routing resolver exposes the same handlers.
	resolver := NewRoutingHandlerResolver()
	h, err := resolver.Get("handleTicketDetail")
	require.NoError(t, err)
	assert.NotNil(t, h)
	assert.True(t, resolver.HandlerExists("handleCustomerTickets"))
	assert.False(t, resolver.IsFeatureEnabled("zz-feature-that-does-not-exist"))
	_, err = resolver.Get("zz-no-such-handler")
	assert.Error(t, err)

	// Exercise the db-wrapping closures ensureCoreHandlers installs. They must
	// reach the real handlers (observable behavior, not wiring counts).
	setupTemplateRenderer(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/root", GetHandlerOrPanic(t, "handleRoot"))
	r.GET("/health", GetHandlerOrPanic(t, "handleHealthCheck"))
	r.POST("/2fa/verify", GetHandlerOrPanic(t, "handle2FAVerify"))
	r.GET("/customer/language", func(c *gin.Context) {
		c.Set("username", "registry-customer")
		c.Set("user_role", "Customer")
		c.Next()
	}, GetHandlerOrPanic(t, "handleCustomerGetLanguage"))

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/root", nil))
	require.Equal(t, http.StatusFound, w.Code)
	assert.NotEmpty(t, w.Header().Get("Location"))

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// No pending second-factor session: the wrapper still answers 401.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/2fa/verify", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// The customer-language wrapper reaches the preference handler.
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/customer/language", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"available"`)
}

func GetHandlerOrPanic(t *testing.T, name string) gin.HandlerFunc {
	t.Helper()
	h, ok := GetHandler(name)
	require.True(t, ok, name+" must be registered")
	return h
}