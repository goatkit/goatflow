package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/config"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// IsCustomerPrincipal reports whether the authenticated caller is a customer:
// a customer JWT (role "Customer") or a customer API token. Customer ids live
// in customer_user, whose id space overlaps users.id, so a customer must never
// be treated as an agent with the same numeric id.
func IsCustomerPrincipal(c *gin.Context) bool {
	if v, ok := c.Get("is_customer"); ok {
		if b, isBool := v.(bool); isBool && b {
			return true
		}
	}
	if role, ok := c.Get("user_role"); ok && role == "Customer" {
		return true
	}
	if v, ok := c.Get("api_token"); ok {
		if tok, isTok := v.(*platformmodels.APIToken); isTok && tok.UserType != platformmodels.APITokenUserAgent {
			return true
		}
	}
	return false
}

// isAuthenticated reports whether an auth middleware identified the caller.
func isAuthenticated(c *gin.Context) bool {
	_, hasID := c.Get("user_id")
	_, hasRole := c.Get("user_role")
	return hasID && hasRole
}

// denyPrincipal answers an authorization refusal: 401 when nobody is
// authenticated, 403 otherwise. Browser page requests are redirected to the
// matching login page instead of getting a JSON body.
func resolveLoginPath(c *gin.Context) string {
	if v, ok := c.Get(LoginPathContextKey); ok {
		if p, isStr := v.(string); isStr && (p == "/login" || p == "/customer/login") {
			return p
		}
	}
	if strings.HasPrefix(c.Request.URL.Path, "/customer") || config.CustomerFEOnly() {
		return "/customer/login"
	}
	return "/login"
}

func denyPrincipal(c *gin.Context, status int, msg string) {
	if c.Request.Method == http.MethodGet && wantsHTMLPage(c) {
		c.Redirect(http.StatusSeeOther, resolveLoginPath(c))
		c.Abort()
		return
	}
	c.JSON(status, gin.H{"success": false, "error": msg})
	c.Abort()
}

func wantsHTMLPage(c *gin.Context) bool {
	p := c.Request.URL.Path
	if p == "/api" || strings.HasPrefix(p, "/api/") || strings.Contains(p, "/api/") {
		return false
	}
	if c.GetHeader("HX-Request") != "" {
		return false
	}
	return strings.Contains(strings.ToLower(c.GetHeader("Accept")), "text/html")
}

// IsHTMLPageRequest reports whether the request is a browser page load
// (not an API or HTMX fragment request). Such requests get a redirect to
// the login page instead of a JSON 401 when unauthenticated.
func IsHTMLPageRequest(c *gin.Context) bool { return wantsHTMLPage(c) }

// SafeNextPath validates a post-login redirect target: only same-origin
// absolute paths are allowed. Returns "" for anything else (external URLs,
// protocol-relative URLs, backslash tricks, control characters).
func SafeNextPath(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return ""
	}
	if strings.Contains(next, "\\") || strings.Contains(next, "://") {
		return ""
	}
	for _, r := range next {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return next
}

// LoginPathContextKey carries a UI-role-specific login path set by the
// plugin UI router (e.g. "/customer/login" for customer_app UIs, whose
// routes live under /ui/ and so cannot be identified by path prefix).
const LoginPathContextKey = "login_path"

// NextFromRequest extracts a validated post-login redirect target from a
// login/verify request: form field first, then a JSON body value, then the
// query string. Returns "" when no safe target is present.
func NextFromRequest(c *gin.Context, jsonNext string) string {
	// First non-empty source wins; an unsafe value is rejected outright
	// rather than falling through to a lower-precedence source.
	if v := c.PostForm("next"); v != "" {
		return SafeNextPath(v)
	}
	if jsonNext != "" {
		return SafeNextPath(jsonNext)
	}
	return SafeNextPath(c.Query("next"))
}

// LoginRedirectURL builds the login page URL for an unauthenticated
// request, preserving the requested page as ?next= so a successful login
// returns the user there. A UI-role-specific login path set on the context
// wins over path-prefix and CustomerFEOnly heuristics.
func LoginRedirectURL(c *gin.Context) string {
	loginPath := resolveLoginPath(c)
	if c.Request.URL.Path == loginPath {
		return loginPath
	}
	if next := SafeNextPath(c.Request.URL.RequestURI()); next != "" && next != loginPath {
		return loginPath + "?next=" + url.QueryEscape(next)
	}
	return loginPath
}

// RequireAgent admits authenticated agents (agent JWTs and agent API tokens)
// and refuses customers and anonymous callers.
func RequireAgent() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isAuthenticated(c) {
			denyPrincipal(c, http.StatusUnauthorized, "Authentication required")
			return
		}
		if IsCustomerPrincipal(c) {
			denyPrincipal(c, http.StatusForbidden, "Agent access required")
			return
		}
		c.Next()
	}
}

// RequireCustomer admits authenticated customers (customer JWTs and customer
// API tokens) and refuses agents and anonymous callers.
func RequireCustomer() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isAuthenticated(c) {
			denyPrincipal(c, http.StatusUnauthorized, "Authentication required")
			return
		}
		if !IsCustomerPrincipal(c) {
			denyPrincipal(c, http.StatusForbidden, "Customer access required")
			return
		}
		c.Next()
	}
}
