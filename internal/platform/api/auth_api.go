package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/httpcookie"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

var globalJWTManager *auth.JWTManager

// getJWTManager returns a singleton JWT manager.
func getJWTManager() *auth.JWTManager {
	if globalJWTManager == nil {
		globalJWTManager = shared.GetJWTManager()
	}
	return globalJWTManager
}

// HandleLoginAPI authenticates a user and returns JWT tokens.
//
//	@Summary		Login
//	@Description	Authenticate user with login/password and return JWT tokens
//	@Tags			Authentication
//	@Accept			json
//	@Produce		json
//	@Param			credentials	body		object	true	"Login credentials (login, password)"
//	@Success		200			{object}	map[string]interface{}	"JWT tokens (access_token, refresh_token)"
//	@Failure		400			{object}	map[string]interface{}	"Invalid request"
//	@Failure		401			{object}	map[string]interface{}	"Invalid credentials"
//	@Failure		403			{object}	map[string]interface{}	"Account disabled, or a second factor is enabled (use an API token)"
//	@Router			/auth/login [post]
func HandleLoginAPI(c *gin.Context) {
	var loginRequest struct {
		Login    string `json:"login" binding:"required"`
		Password string `json:"password" binding:"required"`
	}

	if err := c.ShouldBindJSON(&loginRequest); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid login request: " + err.Error(),
		})
		return
	}

	// Server-side rate limiting (fail2ban style)
	clientIP := c.ClientIP()
	if blocked, remaining := auth.DefaultLoginRateLimiter.IsBlocked(clientIP, loginRequest.Login); blocked {
		recordAPILogin(c, nil, loginRequest.Login, audit.OutcomeDenied, map[string]any{"method": "password", "reason": "rate_limited"})
		c.JSON(http.StatusTooManyRequests, gin.H{
			"success":         false,
			"error":           fmt.Sprintf("too many failed attempts, try again in %d seconds", int(remaining.Seconds())),
			"retry_after_sec": int(remaining.Seconds()),
		})
		return
	}

	// Get database connection
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"success": false,
			"error":   "Database unavailable",
		})
		return
	}

	// Create auth service
	authService := service.NewAuthService(db, getJWTManager(), auth.GetOIDCClient(), auth.GetStateStore(), shared.GetSessionService())

	// Authenticate user
	user, provider, err := authService.Login(context.Background(), loginRequest.Login, loginRequest.Password)
	if err != nil {
		auth.DefaultLoginRateLimiter.RecordFailure(clientIP, loginRequest.Login)
		recordAPILogin(c, nil, loginRequest.Login, audit.OutcomeFailure, map[string]any{"method": "password", "reason": auth.FailureReason(err)})
		if errors.Is(err, auth.ErrInvalidCredentials) || errors.Is(err, auth.ErrUserNotFound) {
			c.JSON(http.StatusUnauthorized, gin.H{
				"success": false,
				"error":   "Invalid credentials",
			})
		} else if errors.Is(err, auth.ErrUserDisabled) {
			c.JSON(http.StatusForbidden, gin.H{
				"success": false,
				"error":   "User account is disabled",
			})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{
				"success": false,
				"error":   "Authentication failed",
			})
		}
		return
	}

	// Clear rate limit on successful login
	auth.DefaultLoginRateLimiter.RecordSuccess(clientIP, loginRequest.Login)

	// The web login completes the second factor on /login/2fa before it
	// issues cookies; this endpoint has no second step, so a password alone
	// must not turn into tokens for an account that enrolled one. A failed
	// lookup refuses the login rather than skipping the factor.
	mfaRequired, err := secondFactorRequired(db, user)
	if err != nil {
		log.Printf("api login: second-factor status for %s unavailable: %v", loginRequest.Login, err)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Login temporarily unavailable",
		})
		return
	}
	if mfaRequired {
		recordAPILogin(c, user, loginRequest.Login, audit.OutcomeDenied, map[string]any{"method": auth.LoginMethod(provider), "reason": "mfa_required"})
		c.JSON(http.StatusForbidden, gin.H{
			"success": false,
			"error":   "This account requires a second factor. Sign in through the web UI, or use an API token.",
			"code":    "mfa_required",
		})
		return
	}

	// The session row is what makes the tokens revocable (admin "kill
	// session"); without it no token is issued.
	_, accessToken, refreshToken, err := authService.IssueTokens(user, c.ClientIP(), c.Request.UserAgent(), 0)
	if err != nil {
		log.Printf("api login: issue tokens for %s: %v", loginRequest.Login, err)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Login temporarily unavailable",
		})
		return
	}

	recordAPILogin(c, user, loginRequest.Login, audit.OutcomeSuccess, map[string]any{"method": auth.LoginMethod(provider), "provider": strings.ToLower(provider)})
	c.JSON(http.StatusOK, tokenPairResponse(user, accessToken, refreshToken))
}

// recordAPILogin records an auth.login on this endpoint. Without a user the
// caller is anonymous and login is the name that was tried.
func recordAPILogin(c *gin.Context, user *platformmodels.User, login, outcome string, details map[string]any) {
	e := audit.Event{Category: audit.CategoryAuth, Action: "auth.login", Outcome: outcome,
		ActorType: audit.ActorAnonymous, ActorLogin: login, Details: details}
	if user != nil {
		e.ActorType, e.ActorID, e.ActorLogin = audit.ActorAgent, int64(user.ID), user.Login // #nosec G115 -- user ids are positive auto-increment keys
		if strings.EqualFold(user.Role, "customer") {
			e.ActorType = audit.ActorCustomer
		}
	}
	audit.RecordRequest(c, e)
}

// secondFactorRequired reports whether the account has TOTP or a passkey
// enrolled (the same status the web login gates on). Accounts with no users
// row (ID 0, static providers) cannot enrol one.
func secondFactorRequired(db *sql.DB, user *platformmodels.User) (bool, error) {
	totp := service.NewTOTPService(db, "GoatFlow")
	if strings.EqualFold(user.Role, "Customer") {
		enabled, _, err := totp.LoginStatusForCustomer(user.Login)
		if err != nil || enabled {
			return enabled, err
		}
		n, err := service.CountWebAuthnCredentials(db, service.WebAuthnUserTypeCustomer, user.Login)
		return n > 0, err
	}
	if user.ID == 0 {
		return false, nil
	}
	userID := int(user.ID) // #nosec G115 -- users.id is a positive auto-increment key
	enabled, _, err := totp.LoginStatus(userID)
	if err != nil || enabled {
		return enabled, err
	}
	n, err := service.CountWebAuthnCredentials(db, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID))
	return n > 0, err
}

// tokenPairResponse is the body returned by login and refresh.
func tokenPairResponse(user *platformmodels.User, accessToken, refreshToken string) gin.H {
	jwtManager := getJWTManager()
	return gin.H{
		"success": true,
		"user": gin.H{
			"id":         user.ID,
			"login":      user.Login,
			"email":      user.Email,
			"first_name": user.FirstName,
			"last_name":  user.LastName,
			"role":       user.Role,
		},
		"access_token":       accessToken,
		"refresh_token":      refreshToken,
		"token_type":         "Bearer",
		"expires_in":         int(jwtManager.TokenDuration().Seconds()),
		"refresh_expires_in": int(jwtManager.RefreshTokenDuration().Seconds()),
	}
}

// HandleRefreshTokenAPI exchanges a refresh token for a new access token and a
// new (rotated) refresh token.
//
//	@Summary		Refresh token
//	@Description	Exchange a refresh token (from login or a previous refresh) for a new access token and refresh token. The account is reloaded, so role and admin flag are current; disabled or deleted accounts are rejected.
//	@Tags			Authentication
//	@Accept			json
//	@Produce		json
//	@Param			token	body		object	true	"Refresh token: {\"refresh_token\": \"...\"}"
//	@Success		200		{object}	map[string]interface{}	"Same body as login: user, access_token, refresh_token, token_type, expires_in, refresh_expires_in"
//	@Failure		400		{object}	map[string]interface{}	"Missing refresh_token"
//	@Failure		401		{object}	map[string]interface{}	"Invalid, expired or revoked-account refresh token"
//	@Router			/auth/refresh [post]
func HandleRefreshTokenAPI(c *gin.Context) {
	if !middleware.AllowRefreshTokenRequest(c) {
		return
	}
	var refreshRequest struct {
		RefreshToken string `json:"refresh_token" binding:"required"`
	}

	if err := c.ShouldBindJSON(&refreshRequest); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid refresh request: " + err.Error(),
		})
		return
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"success": false,
			"error":   "Database unavailable",
		})
		return
	}

	authService := service.NewAuthService(db, getJWTManager(), auth.GetOIDCClient(), auth.GetStateStore(), shared.GetSessionService())
	user, accessToken, refreshToken, err := authService.Refresh(c.Request.Context(), refreshRequest.RefreshToken)
	if err != nil {
		if errors.Is(err, service.ErrRefreshRejected) {
			c.JSON(http.StatusUnauthorized, gin.H{
				"success": false,
				"error":   "Invalid or expired refresh token",
			})
			return
		}
		log.Printf("auth refresh: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Token refresh failed",
		})
		return
	}

	c.JSON(http.StatusOK, tokenPairResponse(user, accessToken, refreshToken))
}

// HandleLogoutAPI logs out a user: it kills the session bound to the
// presented token (and any session cookies), so the token stops working
// instead of remaining valid until expiry. Without a valid token it is a
// harmless no-op success for clients that only clear local state.
func HandleLogoutAPI(c *gin.Context) {
	if token := middleware.ExtractToken(c); token != "" && !middleware.IsAPIToken(token) {
		if jwtManager := getJWTManager(); jwtManager != nil {
			if claims, err := jwtManager.ValidateToken(token); err == nil && claims != nil && claims.SessionID != "" {
				if sessionSvc := shared.GetSessionService(); sessionSvc != nil {
					_ = sessionSvc.KillSession(claims.SessionID)
				}
			}
		}
	}
	if sessionSvc := shared.GetSessionService(); sessionSvc != nil {
		for _, name := range []string{"session_id", "customer_session_id"} {
			if sessionID, err := c.Cookie(name); err == nil && sessionID != "" {
				_ = sessionSvc.KillSession(sessionID)
			}
		}
	}
	for _, name := range []string{"auth_token", "access_token", "token", "refresh_token", "session_id",
		"customer_auth_token", "customer_access_token", "customer_session_id"} {
		httpcookie.SetAuth(c, name, "", -1)
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Successfully logged out",
	})
}

// ExtractToken delegates to the canonical middleware.ExtractToken.
func ExtractToken(c *gin.Context) string {
	return middleware.ExtractToken(c)
}
