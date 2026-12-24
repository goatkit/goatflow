package shared

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestBuildRedirectURLIgnoresSpoofedForwardedHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("GOATFLOW_TRUSTED_PROXIES", "10.0.0.0/8")

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest("GET", "http://internal.example/page", nil)
	req.RemoteAddr = "192.168.1.50:12345" // untrusted peer
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "evil.example")
	c.Request = req

	if got := BuildRedirectURL(c, "/next"); got != "http://internal.example/next" {
		t.Errorf("untrusted peer: got %q, want spoofed headers ignored", got)
	}

	// A trusted proxy peer may forward scheme/host.
	req2 := httptest.NewRequest("GET", "http://internal.example/page", nil)
	req2.RemoteAddr = "10.1.2.3:12345"
	req2.Header.Set("X-Forwarded-Proto", "https")
	req2.Header.Set("X-Forwarded-Host", "public.example")
	c.Request = req2
	if got := BuildRedirectURL(c, "/next"); got != "https://public.example/next" {
		t.Errorf("trusted peer: got %q, want forwarded headers honoured", got)
	}
}
