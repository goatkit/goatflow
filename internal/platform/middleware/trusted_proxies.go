package middleware

import (
	"log/slog"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// ConfigureTrustedProxies sets Gin's trusted proxy CIDR list from
// GOATFLOW_TRUSTED_PROXIES (comma-separated IPs/CIDRs). When unset, Gin is
// configured with nil so spoofed X-Forwarded-For / X-Real-IP headers are
// ignored and c.ClientIP() always returns the peer socket address.
func ConfigureTrustedProxies(r *gin.Engine) {
	if r == nil {
		return
	}
	raw := strings.TrimSpace(os.Getenv("GOATFLOW_TRUSTED_PROXIES"))
	if raw == "" {
		if err := r.SetTrustedProxies(nil); err != nil {
			slog.Warn("failed to disable trusted proxies", "error", err)
		}
		return
	}

	var proxies []string
	for _, entry := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(entry); trimmed != "" {
			proxies = append(proxies, trimmed)
		}
	}
	if len(proxies) == 0 {
		_ = r.SetTrustedProxies(nil)
		return
	}
	if err := r.SetTrustedProxies(proxies); err != nil {
		slog.Warn("invalid GOATFLOW_TRUSTED_PROXIES; ignoring forwarded headers", "value", raw, "error", err)
		_ = r.SetTrustedProxies(nil)
	}
}
