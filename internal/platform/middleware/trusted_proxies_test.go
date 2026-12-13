package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func TestConfigureTrustedProxies(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("unset ignores spoofed X-Forwarded-For", func(t *testing.T) {
		t.Setenv("GOATFLOW_TRUSTED_PROXIES", "")
		r := gin.New()
		ConfigureTrustedProxies(r)
		r.GET("/ip", func(c *gin.Context) {
			c.String(http.StatusOK, c.ClientIP())
		})

		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = "198.51.100.20:1234"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, "198.51.100.20", w.Body.String())
	})

	t.Run("configured CIDR honors X-Forwarded-For", func(t *testing.T) {
		t.Setenv("GOATFLOW_TRUSTED_PROXIES", "198.51.100.0/24")
		r := gin.New()
		ConfigureTrustedProxies(r)
		r.GET("/ip", func(c *gin.Context) {
			c.String(http.StatusOK, c.ClientIP())
		})

		req := httptest.NewRequest(http.MethodGet, "/ip", nil)
		req.RemoteAddr = "198.51.100.20:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, "203.0.113.9", w.Body.String())
	})
}
