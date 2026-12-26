package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/models"
)

func TestRedirect2FAStepCarriesNext(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("agent next is forwarded to the 2FA page", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/callback", nil)
		c.Request.RemoteAddr = "203.0.113.30:443"

		redirect2FAStep(c, &models.User{ID: 42, Login: "agent42", Role: "Agent"}, "/calendar")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login/2fa?next=%2Fcalendar", w.Header().Get("Location"))
	})

	t.Run("customer next is forwarded to the customer 2FA page", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/callback", nil)
		c.Request.RemoteAddr = "203.0.113.31:443"

		redirect2FAStep(c, &models.User{ID: 7, Login: "cust@example.com", Role: "customer"}, "/customer/tickets")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/customer/login/2fa?next=%2Fcustomer%2Ftickets", w.Header().Get("Location"))
	})

	t.Run("external next is dropped", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/callback", nil)
		c.Request.RemoteAddr = "203.0.113.32:443"

		redirect2FAStep(c, &models.User{ID: 42, Login: "agent42", Role: "Agent"}, "https://evil.example/x")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login/2fa", w.Header().Get("Location"))
	})

	t.Run("empty next leaves a plain 2FA URL", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/callback", nil)
		c.Request.RemoteAddr = "203.0.113.33:443"

		redirect2FAStep(c, &models.User{ID: 42, Login: "agent42", Role: "Agent"}, "")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login/2fa", w.Header().Get("Location"))
	})
}
