package middleware

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/convert"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/httpcookie"
)

var (
	middlewareSessionService SessionChecker
	middlewareSessionOnce    sync.Once
)

func getMiddlewareSessionService() SessionChecker {
	middlewareSessionOnce.Do(func() {
		db, err := database.GetDB()
		if err != nil {
			return
		}
		if sessionServiceFactory != nil {
			middlewareSessionService = sessionServiceFactory(db)
		}
	})
	return middlewareSessionService
}

// sessionVerifiedKey caches the VerifySession result on the gin context so a
// request that passes through several auth middlewares does one lookup.
const sessionVerifiedKey = "session_verified"

// sessionTouchInterval bounds how often a busy session's last-request time is
// written. The existence check still runs on every request, so revocation is
// immediate; only the idle clock is coarser, by at most this much against a
// minimum idle timeout of constants.MinSessionIdleTimeout (300s).
const sessionTouchInterval = time.Minute

// VerifySession reports whether the session an access token names still
// exists, touching its last-request time when it does. Every auth middleware
// that accepts a JWT must call it: a killed session revokes the token
// regardless of which cookies or headers the client sends. Without a session
// checker nothing can vouch for the token, so the answer is no.
func VerifySession(c *gin.Context, claims *auth.Claims) bool {
	if v, ok := c.Get(sessionVerifiedKey); ok {
		return v == claims.SessionID
	}
	sessionSvc := getMiddlewareSessionService()
	if sessionSvc == nil || claims.SessionID == "" {
		return false
	}
	session, err := sessionSvc.GetSession(claims.SessionID)
	if err != nil || session == nil {
		return false
	}
	if time.Since(session.LastRequest) >= sessionTouchInterval {
		_ = sessionSvc.TouchSession(claims.SessionID)
	}
	c.Set(sessionVerifiedKey, claims.SessionID)
	return true
}

// clearAuthCookies expires every auth cookie, agent and customer, so a browser
// whose session was killed does not keep presenting the dead token.
func clearAuthCookies(c *gin.Context) {
	for _, name := range []string{
		"auth_token", "access_token", "session_id",
		"customer_auth_token", "customer_access_token", "customer_session_id",
	} {
		httpcookie.SetAuth(c, name, "", -1)
	}
}

type AuthMiddleware struct {
	jwtManager *auth.JWTManager
	rbac       *auth.RBAC
}

func NewAuthMiddleware(jwtManager *auth.JWTManager) *AuthMiddleware {
	return &AuthMiddleware{
		jwtManager: jwtManager,
		rbac:       auth.NewRBAC(),
	}
}

func (m *AuthMiddleware) RequireAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := m.extractToken(c)
		if token == "" {
			m.unauthorizedResponse(c, "Missing authorization token")
			return
		}

		if m.jwtManager == nil {
			m.unauthorizedResponse(c, "Authentication is not configured")
			return
		}

		claims, err := m.jwtManager.ValidateToken(token)
		if err != nil {
			m.unauthorizedResponse(c, "Invalid or expired token")
			return
		}

		if !VerifySession(c, claims) {
			clearAuthCookies(c)
			m.unauthorizedResponse(c, "Session has been terminated")
			return
		}

		// Set user information in context
		c.Set("user_id", claims.UserID)
		c.Set("user_email", claims.Email)
		c.Set("user_role", claims.Role)
		c.Set("tenant_id", claims.TenantID)
		c.Set("userID", int(claims.UserID))
		c.Set("username", claims.Login)
		c.Set("is_customer", claims.Role == "Customer")
		c.Set("tenant_host", c.Request.Host)
		c.Set("claims", claims)
		// Admin privilege is re-derived from the DB, not trusted from the
		// JWT claim, so demotion takes effect on the next request.
		c.Set("isInAdminGroup", claims.IsAdmin)
		refreshAdminClaims(c, claims.UserID, claims.Role)

		if IsAPIPath(c.Request.URL.Path) && !AllowSessionAPIRequest(c) {
			return
		}

		c.Next()
	}
}

func (m *AuthMiddleware) RequireRole(roles ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// First ensure user is authenticated
		userRole, exists := c.Get("user_role")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "User not authenticated",
			})
			c.Abort()
			return
		}

		// Check if user has required role
		roleStr := userRole.(string)
		for _, role := range roles {
			if roleStr == role {
				c.Next()
				return
			}
		}

		c.JSON(http.StatusForbidden, gin.H{
			"error": "Insufficient permissions",
		})
		c.Abort()
	}
}

func (m *AuthMiddleware) RequirePermission(permission auth.Permission) gin.HandlerFunc {
	return func(c *gin.Context) {
		// First ensure user is authenticated
		userRole, exists := c.Get("user_role")
		if !exists {
			c.JSON(http.StatusUnauthorized, gin.H{
				"error": "User not authenticated",
			})
			c.Abort()
			return
		}

		// Check if user has required permission
		if !m.rbac.HasPermission(userRole.(string), permission) {
			c.JSON(http.StatusForbidden, gin.H{
				"error": "Insufficient permissions",
			})
			c.Abort()
			return
		}

		c.Next()
	}
}

func (m *AuthMiddleware) OptionalAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		m.identify(c)
		c.Next()
	}
}

// identify sets the caller's identity from a valid JWT, if any, without
// running the rest of the handler chain. Callers that must decide after
// identification (e.g. CustomerPortalGate) use this instead of OptionalAuth,
// whose c.Next() would run the route handler before their check.
func (m *AuthMiddleware) identify(c *gin.Context) {
	token := m.extractToken(c)
	if token == "" {
		return
	}
	claims, err := m.jwtManager.ValidateToken(token)
	if err != nil || !VerifySession(c, claims) {
		return
	}
	c.Set("user_id", claims.UserID)
	c.Set("user_email", claims.Email)
	c.Set("user_role", claims.Role)
	c.Set("tenant_id", claims.TenantID)
	c.Set("userID", int(claims.UserID))
	c.Set("username", claims.Login)
	c.Set("is_customer", claims.Role == "Customer")
	if claims.Role == "Customer" {
		c.Set("customer_login", claims.Login)
	}
	c.Set("tenant_host", c.Request.Host)
	c.Set("claims", claims)
	c.Set("authenticated", true)
}

func (m *AuthMiddleware) extractToken(c *gin.Context) string {
	return ExtractToken(c)
}

func (m *AuthMiddleware) unauthorizedResponse(c *gin.Context, message string) {
	accept := c.GetHeader("Accept")
	if strings.Contains(accept, "text/html") {
		loginPath := "/login"
		if strings.HasPrefix(c.Request.URL.Path, "/customer") {
			loginPath = "/customer/login"
		} else if config.CustomerFEOnly() {
			loginPath = "/customer/login"
		}
		c.Redirect(http.StatusFound, loginPath)
		c.Abort()
		return
	}

	c.JSON(http.StatusUnauthorized, gin.H{
		"error": message,
	})
	c.Abort()
}

func (m *AuthMiddleware) IsAuthenticated(c *gin.Context) bool {
	_, exists := c.Get("user_id")
	return exists
}

func (m *AuthMiddleware) GetUserID(c *gin.Context) (uint, bool) {
	if _, exists := c.Get("user_id"); !exists {
		return 0, false
	}
	return getUserIDFromCtxUint(c, 0), true
}

// getUserIDFromCtxUint extracts the authenticated user's ID from gin context as uint.
func getUserIDFromCtxUint(c *gin.Context, fallback uint) uint {
	v, ok := c.Get("user_id")
	if !ok {
		return fallback
	}
	return convert.ToUint(v, fallback)
}

func (m *AuthMiddleware) GetUserRole(c *gin.Context) (string, bool) {
	role, exists := c.Get("user_role")
	if !exists {
		return "", false
	}
	return role.(string), true
}

func (m *AuthMiddleware) CanAccessTicket(c *gin.Context, ticketOwnerID uint) bool {
	role, roleExists := m.GetUserRole(c)
	userID, userExists := m.GetUserID(c)

	if !roleExists || !userExists {
		return false
	}

	return m.rbac.CanAccessTicket(role, ticketOwnerID, userID)
}
