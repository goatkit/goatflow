package middleware

import (
	"context"
	"log"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/apierrors"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// debugLog logs only when LOG_LEVEL=debug
func debugLog(format string, v ...interface{}) {
	if os.Getenv("LOG_LEVEL") == "debug" {
		log.Printf(format, v...)
	}
}

// APITokenVerifier is the interface for verifying API tokens.
// This breaks the import cycle between api and middleware packages.
type APITokenVerifier interface {
	VerifyToken(ctx context.Context, rawToken string) (*platformmodels.APIToken, error)
	UpdateLastUsed(ctx context.Context, tokenID int64, ip string) error
}

// Global token verifier - set by api package during init
var tokenVerifier APITokenVerifier

// SetAPITokenVerifier sets the global token verifier
func SetAPITokenVerifier(v APITokenVerifier) {
	tokenVerifier = v
}

// IsAPIToken checks if a token string is a GoatKit API token (gf_ prefix)
func IsAPIToken(token string) bool {
	return strings.HasPrefix(token, platformmodels.TokenPrefix)
}

// APITokenAuthMiddleware authenticates requests using GoatKit API tokens (gf_*).
// Sets user context similar to JWT auth for compatibility with existing handlers.
func APITokenAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := extractToken(c)
		if token == "" {
			apierrors.Error(c, apierrors.CodeUnauthorized)
			c.Abort()
			return
		}

		// Only handle gf_ tokens
		if !IsAPIToken(token) {
			apierrors.ErrorWithMessage(c, apierrors.CodeInvalidToken, "Expected API token (gf_*)")
			c.Abort()
			return
		}

		// Same context as unified_auth (admin flag, customer login, ...).
		authenticateAPIToken(c, token)
	}
}

// UnifiedAuthMiddleware handles both JWT tokens and API tokens (gf_*).
func UnifiedAuthMiddleware(jwtManager interface {
	ValidateToken(string) (*auth.Claims, error)
}) gin.HandlerFunc {
	debugLog("DEBUG: UnifiedAuthMiddleware created")
	return func(c *gin.Context) {
		debugLog("DEBUG unified_auth: processing request %s %s", c.Request.Method, c.Request.URL.Path)
		token := extractToken(c)
		if token == "" {
			debugLog("DEBUG unified_auth: no token found")
			apierrors.Error(c, apierrors.CodeUnauthorized)
			c.Abort()
			return
		}

		debugLog("DEBUG unified_auth: token found, isAPIToken=%v", IsAPIToken(token))
		if IsAPIToken(token) {
			authenticateAPIToken(c, token)
		} else {
			authenticateJWT(c, token, jwtManager)
		}
	}
}

// AuthenticateAPIToken handles gf_* token authentication. Exported so that
// other auth middlewares (e.g. SessionOrJWTAuth) can delegate to it when
// they detect an API token.
func AuthenticateAPIToken(c *gin.Context, token string) {
	authenticateAPIToken(c, token)
}

// authenticateAPIToken handles gf_* token authentication
func authenticateAPIToken(c *gin.Context, token string) {
	debugLog("DEBUG api_token: authenticating gf_* token")

	if tokenVerifier == nil {
		debugLog("DEBUG api_token: tokenVerifier is nil!")
		apierrors.Error(c, apierrors.CodeServiceUnavailable)
		c.Abort()
		return
	}

	apiToken, err := tokenVerifier.VerifyToken(c.Request.Context(), token)
	if err != nil {
		debugLog("DEBUG api_token: verification failed: %v", err)
		errMsg := err.Error()
		switch {
		case strings.Contains(errMsg, "expired"):
			apierrors.Error(c, apierrors.CodeTokenExpired)
		case strings.Contains(errMsg, "revoked"):
			apierrors.Error(c, apierrors.CodeTokenRevoked)
		default:
			apierrors.Error(c, apierrors.CodeInvalidToken)
		}
		c.Abort()
		return
	}
	debugLog("DEBUG api_token: verified token id=%d user_id=%d", apiToken.ID, apiToken.UserID)

	// Enforce the token's own request budget (user_api_tokens.rate_limit).
	if !allowAPITokenRequest(c, apiToken) {
		return
	}

	// Capture values before spawning: gin recycles the context after the
	// handler returns, so reading c inside the goroutine races the pool.
	reqCtx, tokenID, clientIP, verifier := c.Request.Context(), apiToken.ID, c.ClientIP(), tokenVerifier
	go func() {
		_ = verifier.UpdateLastUsed(reqCtx, tokenID, clientIP)
	}()

	c.Set("user_id", apiToken.UserID)
	c.Set("api_token", apiToken)
	c.Set("api_token_id", apiToken.ID)
	c.Set("api_token_scopes", apiToken.Scopes)

	if apiToken.UserType == platformmodels.APITokenUserAgent {
		c.Set("user_role", "User")
		// A token passes admin checks only when it carries the admin scope
		// ('*', 'admin:*' or no scopes = inherit) AND its owner is an admin
		// right now. Scope alone is not enough: every agent can mint an
		// unscoped token, and HasScope is true for unscoped tokens.
		if apiToken.HasScope("admin:*") && tokenOwnerIsAdmin(c, apiToken.UserID) {
			c.Set("isInAdminGroup", true)
		}
	} else {
		c.Set("user_role", "Customer")
		c.Set("is_customer", true)
		c.Set("customer_user_id", apiToken.UserID)
		login := apiToken.CustomerLogin
		if login == "" {
			login = customerLoginByID(c, apiToken.UserID)
		}
		if login != "" {
			c.Set("customer_login", login)
		}
	}

	c.Next()
}

// customerLoginByID returns the login of customer_user id, or "" if unknown.
// Ownership checks compare ticket.customer_user_id with this login.
func customerLoginByID(c *gin.Context, id int) string {
	db, err := database.GetDB()
	if err != nil || db == nil || id <= 0 {
		return ""
	}
	var login string
	if err := db.QueryRowContext(c.Request.Context(), database.ConvertPlaceholders(
		`SELECT login FROM customer_user WHERE id = ?`), id).Scan(&login); err != nil {
		return ""
	}
	return login
}

// authenticateJWT handles standard JWT token authentication
func authenticateJWT(c *gin.Context, token string, jwtManager interface {
	ValidateToken(string) (*auth.Claims, error)
}) {
	claims, err := jwtManager.ValidateToken(token)
	if err != nil || !VerifySession(c, claims) {
		apierrors.Error(c, apierrors.CodeInvalidToken)
		c.Abort()
		return
	}

	c.Set("user_id", int(claims.UserID))
	c.Set("user_email", claims.Email)
	c.Set("user_role", claims.Role)
	c.Set("claims", claims)
	c.Set("isInAdminGroup", claims.IsAdmin)
	c.Set("username", claims.Login)
	c.Set("is_customer", claims.Role == "Customer")
	// Admin privilege is re-derived from the DB: a JWT minted while the
	// user was an admin must not keep admin access after demotion.
	refreshAdminClaims(c, claims.UserID, claims.Role)
	if claims.Role == "Customer" {
		c.Set("customer_login", claims.Login)
	}

	if !AllowSessionAPIRequest(c) {
		return
	}

	c.Next()
}

// tokenOwnerIsAdmin reports whether the agent owning an API token is
// currently an admin. Any lookup failure counts as not admin.
func tokenOwnerIsAdmin(c *gin.Context, userID int) bool {
	isAdmin, ok := lookupAdminGroup(c, userID)
	return ok && isAdmin
}

// lookupAdminGroup reports current admin-group membership from the DB.
// The second return is false when the lookup could not be made (no factory
// or DB, or a query error); callers then keep their claim-derived values
// rather than guessing. When the lookup succeeds, isAdmin is authoritative
// and overrides whatever a JWT claim said.
func lookupAdminGroup(c *gin.Context, userID int) (bool, bool) {
	if userID <= 0 || queueAccessCheckerFactory == nil {
		return false, false
	}
	db, err := database.GetDB()
	if err != nil || db == nil {
		return false, false
	}
	isAdmin, err := queueAccessCheckerFactory(db).IsAdmin(c.Request.Context(), uint(userID))
	if err != nil {
		return false, false
	}
	return isAdmin, true
}

// refreshAdminClaims re-derives the admin flag (and the Admin/Agent role)
// from the DB for a non-customer principal, so a user removed from the
// admin group loses admin access on their next request instead of keeping
// the JWT claim's privilege until the token expires. No-op for customers
// and when the lookup is unavailable.
func refreshAdminClaims(c *gin.Context, userID uint, role string) {
	if role == "Customer" || userID == 0 {
		return
	}
	isAdmin, ok := lookupAdminGroup(c, int(userID))
	if !ok {
		return
	}
	c.Set("isInAdminGroup", isAdmin)
	if isAdmin {
		c.Set("user_role", "Admin")
	} else if role == "Admin" {
		c.Set("user_role", "Agent")
	}
}

// RequireScope middleware checks that the API token has the required scope.
// It also enforces AgentOnly and RequireRole restrictions from the scope definition.
func RequireScope(scope string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if _, exists := c.Get("api_token"); !exists {
			c.Next()
			return
		}

		apiToken, _ := c.Get("api_token")
		token, ok := apiToken.(*platformmodels.APIToken)
		if !ok {
			apierrors.Error(c, apierrors.CodeInternalError)
			c.Abort()
			return
		}

		// Check if token has the scope
		if !token.HasScope(scope) {
			apierrors.ErrorWithMessage(c, apierrors.CodeForbidden, "Token missing required scope: "+scope)
			c.Abort()
			return
		}

		// Check scope restrictions (AgentOnly, RequireRole)
		userRole, _ := c.Get("user_role")
		roleStr, _ := userRole.(string)
		isCustomer := token.UserType == platformmodels.APITokenUserCustomer

		if !platformmodels.IsScopeAllowed(scope, roleStr, isCustomer) {
			if isCustomer {
				apierrors.ErrorWithMessage(c, apierrors.CodeForbidden, "This endpoint is not available to customers")
			} else {
				apierrors.ErrorWithMessage(c, apierrors.CodeForbidden, "Insufficient role for scope: "+scope)
			}
			c.Abort()
			return
		}

		c.Next()
	}
}

// ExtractToken extracts an auth token from the request. It checks the
// Authorization header first (Bearer JWT or raw API token), then falls
// back to cookies. On /customer paths customer-specific cookies are
// checked before agent cookies to avoid session conflicts in the same
// browser. The query parameter "token" is only accepted for browser
// transports that cannot reliably set headers: WebSocket upgrades and
// known same-origin SSE endpoints.
func ExtractToken(c *gin.Context) string {
	// 1. Authorization header
	if authHeader := c.GetHeader("Authorization"); authHeader != "" {
		parts := strings.Split(authHeader, " ")
		if len(parts) == 2 && strings.EqualFold(parts[0], "bearer") {
			return parts[1]
		}
		// Raw API token without "Bearer " prefix (convenience for Swagger UI)
		if len(parts) == 1 && IsAPIToken(parts[0]) {
			return parts[0]
		}
	}

	// 2. Query parameter for WebSocket/SSE transports only
	if token := c.Query("token"); token != "" && allowsQueryToken(c) {
		return token
	}

	// 3. Cookies — customer-specific first on /customer paths
	if strings.HasPrefix(c.Request.URL.Path, "/customer") {
		for _, name := range []string{"customer_auth_token", "customer_access_token"} {
			if cookie, err := c.Cookie(name); err == nil && cookie != "" {
				return cookie
			}
		}
	}

	// 4. Standard cookies (agent portal + fallback for all paths)
	for _, name := range []string{"auth_token", "access_token", "customer_auth_token", "token"} {
		if cookie, err := c.Cookie(name); err == nil && cookie != "" {
			return cookie
		}
	}

	return ""
}

// extractToken is an unexported alias kept for internal callers.
func extractToken(c *gin.Context) string { return ExtractToken(c) }

func allowsQueryToken(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	if isWebSocketUpgrade(c.Request) {
		return true
	}
	if c.Request.Method != http.MethodGet {
		return false
	}
	return isAllowedSSEPath(c.Request.URL.Path)
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		headerContainsToken(r.Header.Get("Connection"), "upgrade")
}

func headerContainsToken(headerValue, token string) bool {
	for _, part := range strings.Split(headerValue, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

func isAllowedSSEPath(path string) bool {
	switch path {
	case "/api/mcp/sse",
		"/api/v1/sse",
		"/api/dashboard/activity-stream",
		"/dashboard/api/activity-stream":
		return true
	}
	return isPluginSSEPath(path)
}

func isPluginSSEPath(path string) bool {
	const prefix = "/api/v1/plugins/"
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(path, prefix), "/")
	return len(parts) == 3 && parts[0] != "" && parts[1] == "events" && parts[2] != ""
}
