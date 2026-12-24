package shared

import (
	"net"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// BuildRedirectURL constructs an absolute URL from the gin request context.
// X-Forwarded-Proto / X-Forwarded-Host are honoured only when the direct
// peer is a trusted proxy (GOATFLOW_TRUSTED_PROXIES, the same list
// middleware.ConfigureTrustedProxies installs on the engine); otherwise a
// client could spoof the scheme/host of generated redirect URLs.
func BuildRedirectURL(c *gin.Context, path string) string {
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	host := c.Request.Host
	if trustedProxyPeer(c) {
		if proto := strings.ToLower(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto"))); proto == "http" || proto == "https" {
			scheme = proto
		}
		if fwdHost := strings.TrimSpace(c.GetHeader("X-Forwarded-Host")); fwdHost != "" && !strings.ContainsAny(fwdHost, " \t\r\n") {
			host = fwdHost
		}
	}
	return scheme + "://" + host + path
}

// trustedProxyPeer reports whether the direct TCP peer is listed in
// GOATFLOW_TRUSTED_PROXIES (comma-separated IPs or CIDRs).
func trustedProxyPeer(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	raw := strings.TrimSpace(os.Getenv("GOATFLOW_TRUSTED_PROXIES"))
	if raw == "" {
		return false
	}
	host, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		host = c.Request.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil {
		return false
	}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if ip := net.ParseIP(entry); ip != nil {
			if ip.Equal(peer) {
				return true
			}
			continue
		}
		if _, cidr, err := net.ParseCIDR(entry); err == nil && cidr.Contains(peer) {
			return true
		}
	}
	return false
}
