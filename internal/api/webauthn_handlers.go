package api

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/httpcookie"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/repository"
)

func init() {
	routing.RegisterHandler("handleWebAuthnRegisterBegin", handleWebAuthnRegisterBegin)
	routing.RegisterHandler("handleWebAuthnRegisterFinish", handleWebAuthnRegisterFinish)
	routing.RegisterHandler("handleWebAuthnCredentials", handleWebAuthnCredentials)
	routing.RegisterHandler("handleWebAuthnCredentialRename", handleWebAuthnCredentialRename)
	routing.RegisterHandler("handleWebAuthnCredentialDelete", handleWebAuthnCredentialDelete)
	routing.RegisterHandler("handleWebAuthnLoginBegin", handleWebAuthnLoginBegin)
	routing.RegisterHandler("handleWebAuthnLoginFinish", handleWebAuthnLoginFinish)
	routing.RegisterHandler("handlePasskeyLoginBegin", handlePasskeyLoginBegin)
	routing.RegisterHandler("handlePasskeyLoginFinish", handlePasskeyLoginFinish)

	routing.RegisterHandler("handleCustomerWebAuthnRegisterBegin", handleCustomerWebAuthnRegisterBegin)
	routing.RegisterHandler("handleCustomerWebAuthnRegisterFinish", handleCustomerWebAuthnRegisterFinish)
	routing.RegisterHandler("handleCustomerWebAuthnCredentials", handleCustomerWebAuthnCredentials)
	routing.RegisterHandler("handleCustomerWebAuthnCredentialRename", handleCustomerWebAuthnCredentialRename)
	routing.RegisterHandler("handleCustomerWebAuthnCredentialDelete", handleCustomerWebAuthnCredentialDelete)
	routing.RegisterHandler("handleCustomerWebAuthnLoginBegin", handleCustomerWebAuthnLoginBegin)
	routing.RegisterHandler("handleCustomerWebAuthnLoginFinish", handleCustomerWebAuthnLoginFinish)
	routing.RegisterHandler("handleCustomerPasskeyLoginBegin", handleCustomerPasskeyLoginBegin)
	routing.RegisterHandler("handleCustomerPasskeyLoginFinish", handleCustomerPasskeyLoginFinish)
}

func handleWebAuthnRegisterBegin(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	recheckKey := passwordRecheckKey(agentMFAAccount(userID))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	displayName, err := verifyAgentPasswordAndDisplayName(db, userID, req.Password)
	if !countPasswordRecheck(c, recheckKey, err == nil) {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.passkey.add", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": err.Error()})
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key setup unavailable"})
		return
	}
	options, err := wa.BeginRegistration(service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID), displayName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "options": options})
}

func handleWebAuthnRegisterFinish(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	displayName := getTOTPUserEmail(c)
	keyName := c.Query("name")
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key setup unavailable"})
		return
	}
	rec, err := wa.FinishRegistration(service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID), displayName, keyName, c.Request)
	if err != nil {
		log.Printf("[SECURITY] WebAuthn registration failed user_type=agent user_id=%d ip=%s err=%v", userID, c.ClientIP(), err)
		recordAccountEvent(c, agentMFAAccount(userID), "auth.passkey.add", audit.OutcomeFailure, map[string]any{"reason": "registration_failed"})
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	respondPasskeyRegistered(c, db, agentMFAAccount(userID), rec)
}

func handleWebAuthnCredentials(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	listWebAuthnCredentials(c, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID))
}

func handleWebAuthnCredentialRename(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	renameWebAuthnCredential(c, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID))
}

func handleWebAuthnCredentialDelete(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	recheckKey := passwordRecheckKey(agentMFAAccount(userID))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if _, err := verifyAgentPasswordAndDisplayName(db, userID, req.Password); !countPasswordRecheck(c, recheckKey, err == nil) {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.passkey.remove", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": err.Error()})
		return
	}
	deleteWebAuthnCredential(c, db, agentMFAAccount(userID))
}

func handleWebAuthnLoginBegin(c *gin.Context) {
	session, ok := pendingAgent2FASession(c)
	if !ok {
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key login unavailable"})
		return
	}
	options, err := wa.BeginLogin(service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(session.UserID), session.Username)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	storePasskeyNext(c)
	c.JSON(http.StatusOK, gin.H{"success": true, "options": options})
}

func handleWebAuthnLoginFinish(c *gin.Context) {
	token, err := c.Cookie("2fa_pending")
	if err != nil || token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "no pending 2FA session"})
		return
	}
	session, ok := pendingAgent2FASession(c)
	if !ok {
		return
	}
	limiterKey := twoFactorLimiterKey(false, session.Username)
	if rejectSecondFactorIfBlocked(c, session, limiterKey) {
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key login unavailable"})
		return
	}
	if err := wa.FinishLogin(service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(session.UserID), session.Username, c.Request); err != nil {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		remaining := secondFactorFailed(c, session, token, methodPasskey)
		if remaining <= 0 {
			auth.GetTOTPSessionManager().InvalidateSession(token)
			httpcookie.SetAuth(c, "2fa_pending", "", -1)
			httpcookie.SetAuth(c, "passkey_next", "", -1)
			c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "too many failed attempts, please login again"})
			return
		}
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "security key verification failed", "attempts_remaining": remaining})
		return
	}
	auth.DefaultLoginRateLimiter.RecordSuccess(c.ClientIP(), limiterKey)
	auth.GetTOTPSessionManager().InvalidateSession(token)
	httpcookie.SetAuth(c, "2fa_pending", "", -1)
	completeAgentSecondFactorLogin(c, db, session, true)
}

func handlePasskeyLoginBegin(c *gin.Context) {
	beginPasskeyLogin(c, service.WebAuthnUserTypeAgent, "passkey_login_pending")
}

func handlePasskeyLoginFinish(c *gin.Context) {
	finishPasskeyLogin(c, service.WebAuthnUserTypeAgent, "passkey_login_pending")
}

func handleCustomerWebAuthnRegisterBegin(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	recheckKey := passwordRecheckKey(customerMFAAccount(customerLogin))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, verifyCustomerPassword(db, customerLogin, req.Password)) {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.passkey.add", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key setup unavailable"})
		return
	}
	options, err := wa.BeginRegistration(service.WebAuthnUserTypeCustomer, customerLogin, customerLogin)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "options": options})
}

func handleCustomerWebAuthnRegisterFinish(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key setup unavailable"})
		return
	}
	rec, err := wa.FinishRegistration(service.WebAuthnUserTypeCustomer, customerLogin, customerLogin, c.Query("name"), c.Request)
	if err != nil {
		log.Printf("[SECURITY] WebAuthn registration failed user_type=customer user=%s ip=%s err=%v", customerLogin, c.ClientIP(), err)
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.passkey.add", audit.OutcomeFailure, map[string]any{"reason": "registration_failed"})
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	respondPasskeyRegistered(c, db, customerMFAAccount(customerLogin), rec)
}

func handleCustomerWebAuthnCredentials(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	listWebAuthnCredentials(c, service.WebAuthnUserTypeCustomer, customerLogin)
}

func handleCustomerWebAuthnCredentialRename(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	renameWebAuthnCredential(c, service.WebAuthnUserTypeCustomer, customerLogin)
}

func handleCustomerWebAuthnCredentialDelete(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	recheckKey := passwordRecheckKey(customerMFAAccount(customerLogin))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, verifyCustomerPassword(db, customerLogin, req.Password)) {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.passkey.remove", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}
	deleteWebAuthnCredential(c, db, customerMFAAccount(customerLogin))
}

func handleCustomerWebAuthnLoginBegin(c *gin.Context) {
	session, ok := pendingCustomer2FASession(c)
	if !ok {
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key login unavailable"})
		return
	}
	options, err := wa.BeginLogin(service.WebAuthnUserTypeCustomer, session.UserLogin, session.UserLogin)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	storePasskeyNext(c)
	c.JSON(http.StatusOK, gin.H{"success": true, "options": options})
}

func handleCustomerWebAuthnLoginFinish(c *gin.Context) {
	token, err := c.Cookie("customer_2fa_pending")
	if err != nil || token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "no pending 2FA session"})
		return
	}
	session, ok := pendingCustomer2FASession(c)
	if !ok {
		return
	}
	limiterKey := twoFactorLimiterKey(true, session.UserLogin)
	if rejectSecondFactorIfBlocked(c, session, limiterKey) {
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key login unavailable"})
		return
	}
	if err := wa.FinishLogin(service.WebAuthnUserTypeCustomer, session.UserLogin, session.UserLogin, c.Request); err != nil {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		remaining := secondFactorFailed(c, session, token, methodPasskey)
		if remaining <= 0 {
			auth.GetTOTPSessionManager().InvalidateSession(token)
			httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
			httpcookie.SetAuth(c, "passkey_next", "", -1)
			c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "too many failed attempts, please login again"})
			return
		}
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "security key verification failed", "attempts_remaining": remaining})
		return
	}
	auth.DefaultLoginRateLimiter.RecordSuccess(c.ClientIP(), limiterKey)
	auth.GetTOTPSessionManager().InvalidateSession(token)
	httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
	completeCustomerSecondFactorLogin(c, db, session, true)
}

func handleCustomerPasskeyLoginBegin(c *gin.Context) {
	beginPasskeyLogin(c, service.WebAuthnUserTypeCustomer, "customer_passkey_login_pending")
}

func handleCustomerPasskeyLoginFinish(c *gin.Context) {
	finishPasskeyLogin(c, service.WebAuthnUserTypeCustomer, "customer_passkey_login_pending")
}

func webAuthnDB(c *gin.Context) (*sql.DB, bool) {
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return nil, false
	}
	return db, true
}

func beginPasskeyLogin(c *gin.Context, userType, cookieName string) {
	limiterKey := passkeyLimiterKey(userType)
	if blocked, remaining := auth.DefaultLoginRateLimiter.IsBlocked(c.ClientIP(), limiterKey); blocked {
		c.JSON(http.StatusTooManyRequests, gin.H{
			"success":         false,
			"error":           fmt.Sprintf("too many failed attempts, try again in %d seconds", int(remaining.Seconds())),
			"retry_after_sec": int(remaining.Seconds()),
		})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "passkey login unavailable"})
		return
	}
	options, token, err := wa.BeginPasskeyLogin(userType)
	if err != nil {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "passkey login unavailable"})
		return
	}
	httpcookie.SetAuth(c, cookieName, token, 300)
	storePasskeyNext(c)
	c.JSON(http.StatusOK, gin.H{"success": true, "options": options})
}

// storePasskeyNext carries the post-login destination through a security-key
// ceremony: a validated ?next= from the begin request is stashed in a
// passkey_next cookie, which the finish handler reads and clears via
// takePasskeyNext, so the login returns to the requested page.
func storePasskeyNext(c *gin.Context) {
	if nextPath := middleware.SafeNextPath(c.Query("next")); nextPath != "" {
		httpcookie.SetAuth(c, "passkey_next", nextPath, 300)
	} else if _, err := c.Cookie("passkey_next"); err == nil {
		// Clear a stale cookie left by an earlier aborted ceremony so the new
		// login cannot inherit an outdated destination.
		httpcookie.SetAuth(c, "passkey_next", "", -1)
	}
}

// takePasskeyNext reads and clears the passkey_next cookie set by a begin
// handler, returning the validated post-login destination.
func takePasskeyNext(c *gin.Context) string {
	next, err := c.Cookie("passkey_next")
	httpcookie.SetAuth(c, "passkey_next", "", -1)
	if err != nil {
		return ""
	}
	return middleware.SafeNextPath(next)
}

func finishPasskeyLogin(c *gin.Context, userType, cookieName string) {
	limiterKey := passkeyLimiterKey(userType)
	if blocked, remaining := auth.DefaultLoginRateLimiter.IsBlocked(c.ClientIP(), limiterKey); blocked {
		recordLoginFailure(c, "", audit.OutcomeDenied, map[string]any{"method": methodPasskey, "reason": "rate_limited"})
		c.JSON(http.StatusTooManyRequests, gin.H{
			"success":         false,
			"error":           fmt.Sprintf("too many failed attempts, try again in %d seconds", int(remaining.Seconds())),
			"retry_after_sec": int(remaining.Seconds()),
		})
		return
	}
	token, err := c.Cookie(cookieName)
	if err != nil || token == "" {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		recordLoginFailure(c, "", audit.OutcomeFailure, map[string]any{"method": methodPasskey, "reason": "challenge_expired"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "passkey login challenge expired"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		httpcookie.SetAuth(c, cookieName, "", -1)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "passkey login unavailable"})
		return
	}
	result, err := wa.FinishPasskeyLogin(userType, token, c.Request)
	httpcookie.SetAuth(c, cookieName, "", -1)
	if err != nil {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		log.Printf("[SECURITY] passkey login failed user_type=%s ip=%s err=%v", userType, c.ClientIP(), err)
		recordLoginFailure(c, "", audit.OutcomeFailure, map[string]any{"method": methodPasskey, "reason": "assertion_failed"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "passkey login failed"})
		return
	}

	switch result.UserType {
	case service.WebAuthnUserTypeAgent:
		session, err := activeAgentPasskeySession(db, result.UserKey, c)
		if err != nil {
			auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
			agentID, _ := strconv.ParseInt(result.UserKey, 10, 64)
			recordAuth(c, "auth.login", audit.OutcomeFailure, audit.ActorAgent, agentID, "",
				map[string]any{"method": methodPasskey, "reason": "account_disabled"})
			c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "passkey login failed"})
			return
		}
		auth.DefaultLoginRateLimiter.RecordSuccess(c.ClientIP(), limiterKey)
		completeAgentSecondFactorLogin(c, db, session, false)
	case service.WebAuthnUserTypeCustomer:
		session, err := activeCustomerPasskeySession(db, result.UserKey, c)
		if err != nil {
			auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
			recordAuth(c, "auth.login", audit.OutcomeFailure, audit.ActorCustomer, 0, result.UserKey,
				map[string]any{"method": methodPasskey, "reason": "account_disabled"})
			c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "passkey login failed"})
			return
		}
		auth.DefaultLoginRateLimiter.RecordSuccess(c.ClientIP(), limiterKey)
		completeCustomerSecondFactorLogin(c, db, session, false)
	default:
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "passkey login failed"})
	}
}

func passkeyLimiterKey(userType string) string {
	return "__passkey_login__:" + userType
}

func activeAgentPasskeySession(db *sql.DB, userKey string, c *gin.Context) (*auth.PendingTOTPSession, error) {
	userID, err := strconv.Atoi(userKey)
	if err != nil || userID <= 0 {
		return nil, errorsText("invalid passkey account")
	}
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(uint(userID))
	if err != nil || user == nil || !user.IsActive() {
		return nil, errorsText("account inactive")
	}
	return &auth.PendingTOTPSession{
		UserID:     userID,
		Username:   user.Login,
		IsCustomer: false,
		ClientIP:   c.ClientIP(),
		UserAgent:  c.Request.UserAgent(),
	}, nil
}

func activeCustomerPasskeySession(db *sql.DB, login string, c *gin.Context) (*auth.PendingTOTPSession, error) {
	var validID int
	query := database.ConvertPlaceholders("SELECT valid_id FROM customer_user WHERE login = ?")
	if err := db.QueryRow(query, login).Scan(&validID); err != nil {
		return nil, err
	}
	if validID != 1 {
		return nil, errorsText("account inactive")
	}
	return &auth.PendingTOTPSession{
		UserLogin:  login,
		IsCustomer: true,
		ClientIP:   c.ClientIP(),
		UserAgent:  c.Request.UserAgent(),
	}, nil
}

func verifyAgentPasswordAndDisplayName(db *sql.DB, userID int, password string) (string, error) {
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(uint(userID))
	if err != nil || user == nil {
		return "", errorsText("user not found")
	}
	if !auth.NewPasswordHasher().VerifyPassword(password, user.Password) {
		return "", errorsText("incorrect password")
	}
	display := strings.TrimSpace(user.FirstName + " " + user.LastName)
	if display == "" {
		display = user.Login
	}
	return display, nil
}

type errorsText string

func (e errorsText) Error() string { return string(e) }

func listWebAuthnCredentials(c *gin.Context, userType, userKey string) {
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key management unavailable"})
		return
	}
	records, err := wa.ListCredentials(userType, userKey)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to load security keys"})
		return
	}
	credentials := make([]gin.H, 0, len(records))
	for i := range records {
		out := publicWebAuthnCredential(&records[i])
		origin := wa.CredentialOrigin(&records[i])
		out["registered_host"] = origin.Host
		out["usable_here"] = origin.UsableHere
		credentials = append(credentials, out)
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "credentials": credentials})
}

func renameWebAuthnCredential(c *gin.Context, userType, userKey string) {
	var req struct {
		Name string `json:"name" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "name is required"})
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid credential id"})
		return
	}
	db, ok := webAuthnDB(c)
	if !ok {
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key management unavailable"})
		return
	}
	if err := wa.RenameCredential(userType, userKey, id, req.Name); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "failed to rename security key"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// deleteWebAuthnCredential removes one passkey. Removing the last second
// factor also drops the recovery codes, which turns 2FA off.
func deleteWebAuthnCredential(c *gin.Context, db *sql.DB, account mfaAccount) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid credential id"})
		return
	}
	wa, err := service.NewWebAuthnService(db, c.Request)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "security key management unavailable"})
		return
	}
	if err := wa.DeleteCredential(account.userType, account.webAuthnKey(), id); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "failed to remove security key"})
		return
	}
	recordAccountEvent(c, account, "auth.passkey.remove", audit.OutcomeSuccess, map[string]any{"passkey_id": id})
	if err := account.clearRecoveryCodesIfNoSecondFactor(db); err != nil {
		log.Printf("[SECURITY] failed to clear recovery codes after last passkey removed user_type=%s user=%s: %v", account.userType, account.webAuthnKey(), err)
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// respondPasskeyRegistered answers a successful passkey registration. An
// account without recovery codes gets its first set here, returned once as
// recovery_codes so the user can save them.
func respondPasskeyRegistered(c *gin.Context, db *sql.DB, account mfaAccount, rec *service.WebAuthnCredentialRecord) {
	recordAccountEvent(c, account, "auth.passkey.add", audit.OutcomeSuccess, map[string]any{"passkey_id": rec.ID, "name": rec.Name})
	resp := gin.H{"success": true, "credential": publicWebAuthnCredential(rec)}
	codes, err := account.totp(db).EnsureRecoveryCodes(account.userID)
	if err != nil {
		log.Printf("[SECURITY] failed to issue recovery codes after passkey registration user_type=%s user=%s: %v", account.userType, account.webAuthnKey(), err)
	}
	if len(codes) > 0 {
		recordAccountEvent(c, account, "auth.2fa.recovery_codes", audit.OutcomeSuccess, map[string]any{"count": len(codes), "issued_with": "first passkey"})
		resp["recovery_codes"] = codes
	}
	c.JSON(http.StatusOK, resp)
}

func publicWebAuthnCredential(rec *service.WebAuthnCredentialRecord) gin.H {
	out := gin.H{
		"id":            rec.ID,
		"name":          rec.Name,
		"sign_count":    rec.SignCount,
		"credential_id": rec.CredentialID,
		"created_at":    rec.CreatedAt,
		"updated_at":    rec.UpdatedAt,
	}
	if rec.LastUsedAt != nil {
		out["last_used_at"] = rec.LastUsedAt
	}
	return out
}

func pendingAgent2FASession(c *gin.Context) (*auth.PendingTOTPSession, bool) {
	token, err := c.Cookie("2fa_pending")
	if err != nil || token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "no pending 2FA session"})
		return nil, false
	}
	session := auth.GetTOTPSessionManager().ValidateAndGetSession(token, c.ClientIP(), c.Request.UserAgent())
	if session == nil || session.IsCustomer {
		httpcookie.SetAuth(c, "2fa_pending", "", -1)
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid or expired 2FA session"})
		return nil, false
	}
	return session, true
}

func pendingCustomer2FASession(c *gin.Context) (*auth.PendingTOTPSession, bool) {
	token, err := c.Cookie("customer_2fa_pending")
	if err != nil || token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "no pending 2FA session"})
		return nil, false
	}
	session := auth.GetTOTPSessionManager().ValidateAndGetSession(token, c.ClientIP(), c.Request.UserAgent())
	if session == nil || !session.IsCustomer {
		httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid or expired 2FA session"})
		return nil, false
	}
	return session, true
}

// completeAgentSecondFactorLogin signs the agent of session in after a
// passkey: as the second factor of a password or SSO sign-in, or on its own.
func completeAgentSecondFactorLogin(c *gin.Context, db *sql.DB, session *auth.PendingTOTPSession, secondFactor bool) {
	jwtManager := shared.GetJWTManager()
	if jwtManager == nil {
		log.Printf("passkey login: JWT manager unavailable for user %d", session.UserID)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication unavailable"})
		return
	}
	role, isAdmin, err := resolveUserRole(uint(session.UserID))
	if errors.Is(err, errUserNotActive) {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid or expired session - please login again"})
		return
	}
	if err != nil {
		log.Printf("passkey login: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate token"})
		return
	}
	sessionID, err := newLoginSession(c, session.UserID, session.Username, "User")
	if err != nil {
		log.Printf("passkey login: create session for user %d: %v", session.UserID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication unavailable"})
		return
	}
	token, err := jwtManager.GenerateTokenWithLogin(sessionID, uint(session.UserID), session.Username, session.Username, role, isAdmin, 1)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate token"})
		return
	}

	sessionTimeout := constants.DefaultSessionTimeout
	prefService := service.NewUserPreferencesService(db)
	if userTimeout := prefService.GetSessionTimeout(session.UserID); userTimeout > 0 {
		sessionTimeout = userTimeout
	}
	httpcookie.SetAuth(c, "customer_access_token", "", -1)
	httpcookie.SetAuth(c, "customer_auth_token", "", -1)
	httpcookie.SetAuth(c, "customer_session_id", "", -1)
	httpcookie.SetAuthState(c, "goatflow_customer_logged_in", "", -1)
	httpcookie.SetAuth(c, "access_token", token, sessionTimeout)
	httpcookie.SetAuth(c, "auth_token", token, sessionTimeout)
	httpcookie.SetAuthState(c, "goatflow_logged_in", "1", sessionTimeout)
	if userTheme := prefService.GetTheme(session.UserID); userTheme != "" {
		c.SetCookie("goatflow_theme", userTheme, sessionTimeout, "/", "", false, false)
	}
	if userThemeMode := prefService.GetThemeMode(session.UserID); userThemeMode != "" {
		c.SetCookie("goatflow_mode", userThemeMode, sessionTimeout, "/", "", false, false)
	}
	httpcookie.SetAuth(c, "session_id", sessionID, sessionTimeout)
	recordPasskeyLogin(c, session, secondFactor, 0)
	target := agentLandingRedirect(uint(session.UserID))
	if next := takePasskeyNext(c); next != "" {
		target = next
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "redirect": target})
}

// completeCustomerSecondFactorLogin is completeAgentSecondFactorLogin for a
// customer.
func completeCustomerSecondFactorLogin(c *gin.Context, db *sql.DB, session *auth.PendingTOTPSession, secondFactor bool) {
	jwtManager := shared.GetJWTManager()
	if jwtManager == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication not configured"})
		return
	}
	var userID uint
	var email, firstName, lastName string
	var validID int
	query := database.ConvertPlaceholders("SELECT id, email, first_name, last_name, valid_id FROM customer_user WHERE login = ?")
	if err := db.QueryRow(query, session.UserLogin).Scan(&userID, &email, &firstName, &lastName, &validID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to load user"})
		return
	}
	if validID != 1 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid or expired session - please login again"})
		return
	}
	_ = firstName
	_ = lastName
	sessionID, err := newLoginSession(c, int(userID), session.UserLogin, "Customer")
	if err != nil {
		log.Printf("customer passkey login: create session for %s: %v", session.UserLogin, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication unavailable"})
		return
	}
	jwtToken, err := jwtManager.GenerateTokenWithLogin(sessionID, userID, session.UserLogin, email, "Customer", false, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate token"})
		return
	}
	sessionTimeout := 86400
	httpcookie.SetAuth(c, "access_token", "", -1)
	httpcookie.SetAuth(c, "auth_token", "", -1)
	httpcookie.SetAuth(c, "session_id", "", -1)
	httpcookie.SetAuthState(c, "goatflow_logged_in", "", -1)
	httpcookie.SetAuth(c, "customer_access_token", jwtToken, sessionTimeout)
	httpcookie.SetAuth(c, "customer_auth_token", jwtToken, sessionTimeout)
	httpcookie.SetAuthState(c, "goatflow_customer_logged_in", "1", sessionTimeout)
	httpcookie.SetAuth(c, "customer_session_id", sessionID, sessionTimeout)
	recordPasskeyLogin(c, session, secondFactor, int64(userID))
	target := customerLandingRedirect(session.UserLogin)
	if next := takePasskeyNext(c); next != "" {
		target = next
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "access_token": jwtToken, "redirect": target})
}
