package api

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"fmt"
	"image/png"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/httpcookie"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/notifications"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/repository"
)

func init() {
	// Agent 2FA handlers
	routing.RegisterHandler("handleTOTPStatus", handleTOTPStatus)
	routing.RegisterHandler("handleTOTPSetup", handleTOTPSetup)
	routing.RegisterHandler("handleTOTPConfirm", handleTOTPConfirm)
	routing.RegisterHandler("handleTOTPDisable", handleTOTPDisable)
	routing.RegisterHandler("handleRecoveryCodesRegenerate", handleRecoveryCodesRegenerate)

	// Customer 2FA handlers
	routing.RegisterHandler("handleCustomerTOTPStatus", handleCustomerTOTPStatus)
	routing.RegisterHandler("handleCustomerTOTPSetup", handleCustomerTOTPSetup)
	routing.RegisterHandler("handleCustomerTOTPConfirm", handleCustomerTOTPConfirm)
	routing.RegisterHandler("handleCustomerTOTPDisable", handleCustomerTOTPDisable)
	routing.RegisterHandler("handleCustomer2FAPage", handleCustomer2FAPage)
	routing.RegisterHandler("handleCustomer2FAVerify", handleCustomer2FAVerify)
	routing.RegisterHandler("handleCustomerRecoveryCodesRegenerate", handleCustomerRecoveryCodesRegenerate)

	// Admin 2FA override handlers
	routing.RegisterHandler("handleAdmin2FAOverride", handleAdmin2FAOverride)
	routing.RegisterHandler("handleAdminCustomer2FAOverride", handleAdminCustomer2FAOverride)
}

// handleTOTPStatus returns whether 2FA is enabled for the current user.
func handleTOTPStatus(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	totpService := service.NewTOTPService(db, "GoatFlow")
	enabled := totpService.IsEnabled(userID)
	remaining := totpService.GetRemainingRecoveryCodes(userID)
	webauthnCount, _ := service.CountWebAuthnCredentials(db, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID))

	c.JSON(http.StatusOK, gin.H{
		"success":                  true,
		"enabled":                  enabled || webauthnCount > 0,
		"totp_enabled":             enabled,
		"webauthn_enabled":         webauthnCount > 0,
		"webauthn_credentials":     webauthnCount,
		"recovery_codes_remaining": remaining,
	})
}

// handleTOTPSetup initiates 2FA setup - returns secret and QR code.
func handleTOTPSetup(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	// Require password to initiate 2FA setup
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// Verify password before allowing 2FA setup
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(uint(userID))
	if err != nil || user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "user not found"})
		return
	}
	recheckKey := passwordRecheckKey(agentMFAAccount(userID))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, auth.NewPasswordHasher().VerifyPassword(req.Password, user.Password)) {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	userEmail := getTOTPUserEmail(c)
	if userEmail == "" {
		userEmail = "user@goatflow.local"
	}

	totpService := service.NewTOTPService(db, "GoatFlow")

	// Check if already enabled
	if totpService.IsEnabled(userID) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "2FA is already enabled"})
		return
	}

	// Generate setup data
	setup, err := totpService.GenerateSetup(userID, userEmail)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate 2FA setup"})
		return
	}

	// Generate QR code image
	key, err := otp.NewKeyFromURL(setup.URL)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate QR code"})
		return
	}

	img, err := key.Image(200, 200)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate QR image"})
		return
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to encode QR image"})
		return
	}

	qrBase64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	c.JSON(http.StatusOK, gin.H{
		"success":        true,
		"secret":         setup.Secret,
		"qr_code":        "data:image/png;base64," + qrBase64,
		"recovery_codes": setup.RecoveryCodes,
		"message":        "Scan the QR code with your authenticator app, then enter a code to confirm setup.",
	})
}

// handleTOTPConfirm confirms 2FA setup with a verification code.
// V9: Requires password re-verification to prevent session hijacking attacks.
func handleTOTPConfirm(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	var req struct {
		Code     string `json:"code" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "code and password are required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// V9: Verify password before allowing 2FA setup
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(uint(userID))
	if err != nil || user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "user not found"})
		return
	}
	recheckKey := passwordRecheckKey(agentMFAAccount(userID))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, auth.NewPasswordHasher().VerifyPassword(req.Password, user.Password)) {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	totpService := service.NewTOTPService(db, "GoatFlow")

	if err := totpService.ConfirmSetup(userID, req.Code); err != nil {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "invalid_code"})
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	recordAccountEvent(c, agentMFAAccount(userID), "auth.2fa.enable", audit.OutcomeSuccess, map[string]any{"method": methodTOTP})

	// Send security notification email
	go send2FAEnabledNotification(db, uint(userID), c.ClientIP())

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Two-factor authentication has been enabled.",
	})
}

// handleTOTPDisable turns 2FA off for the current user: authenticator app,
// recovery codes and every passkey. Leaving passkeys behind would keep them
// required at login after the user chose "off".
// V9: Requires password re-verification to prevent session hijacking attacks.
func handleTOTPDisable(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	var req struct {
		Code     string `json:"code" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "code and password are required to disable 2FA"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// V9: Verify password before allowing 2FA disable
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(uint(userID))
	if err != nil || user == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "user not found"})
		return
	}
	recheckKey := passwordRecheckKey(agentMFAAccount(userID))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, auth.NewPasswordHasher().VerifyPassword(req.Password, user.Password)) {
		recordAccountEvent(c, agentMFAAccount(userID), "auth.2fa.disable", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	if !turnOffSecondFactors(c, db, agentMFAAccount(userID), req.Code) {
		return
	}

	// Send security notification email
	go send2FADisabledNotification(db, uint(userID), c.ClientIP())

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Two-factor authentication has been disabled.",
	})
}

// send2FADisabledNotification sends an email notification when 2FA is disabled for an agent.
func send2FADisabledNotification(db *sql.DB, userID uint, clientIP string) {
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(userID)
	if err != nil || user == nil || user.Email == "" {
		log.Printf("[SECURITY] 2FA disabled for user %d but could not send notification: %v", userID, err)
		return
	}

	subject := "Security Alert: Two-Factor Authentication Disabled"
	body := fmt.Sprintf(`Hello %s,

Two-factor authentication has been disabled on your GoatFlow account.

Details:
- Time: %s
- IP Address: %s

If you did not make this change, please contact your administrator immediately and consider changing your password.

This is an automated security notification from GoatFlow.
`, user.FirstName, time.Now().Format("2006-01-02 15:04:05 MST"), clientIP)

	if err := notifications.SendEmail(user.Email, subject, body); err != nil {
		log.Printf("[SECURITY] Failed to send 2FA disabled notification to %s: %v", user.Email, err)
	} else {
		log.Printf("[SECURITY] 2FA disabled notification sent to %s", user.Email)
	}
}

// send2FAEnabledNotification sends an email notification when 2FA is enabled for an agent.
func send2FAEnabledNotification(db *sql.DB, userID uint, clientIP string) {
	userRepo := repository.NewUserRepository(db)
	user, err := userRepo.GetByID(userID)
	if err != nil || user == nil || user.Email == "" {
		log.Printf("[SECURITY] 2FA enabled for user %d but could not send notification: %v", userID, err)
		return
	}

	subject := "Security Alert: Two-Factor Authentication Enabled"
	body := fmt.Sprintf(`Hello %s,

Two-factor authentication has been enabled on your GoatFlow account.

Details:
- Time: %s
- IP Address: %s

Your account is now more secure. You will need to enter a verification code from your authenticator app each time you log in.

If you did not make this change, please contact your administrator immediately.

This is an automated security notification from GoatFlow.
`, user.FirstName, time.Now().Format("2006-01-02 15:04:05 MST"), clientIP)

	if err := notifications.SendEmail(user.Email, subject, body); err != nil {
		log.Printf("[SECURITY] Failed to send 2FA enabled notification to %s: %v", user.Email, err)
	} else {
		log.Printf("[SECURITY] 2FA enabled notification sent to %s", user.Email)
	}
}

// send2FADisabledByAdminNotification sends an email when an admin disables a user's 2FA.
func send2FADisabledByAdminNotification(username, email string) {
	if email == "" {
		log.Printf("[SECURITY] Admin disabled 2FA for %s but no email available", username)
		return
	}

	subject := "Security Alert: Two-Factor Authentication Disabled by Administrator"
	body := fmt.Sprintf(`Hello %s,

An administrator has disabled two-factor authentication on your account.

Details:
- Time: %s

If you did not request this change, please contact your administrator immediately.

This is an automated security notification from GoatFlow.
`, username, time.Now().Format("2006-01-02 15:04:05 MST"))

	if err := notifications.SendEmail(email, subject, body); err != nil {
		log.Printf("[SECURITY] Failed to send admin 2FA override notification to %s: %v", email, err)
	} else {
		log.Printf("[SECURITY] Admin 2FA override notification sent to %s", email)
	}
}

// turnOffSecondFactors checks code (authenticator or recovery code), then
// removes the authenticator app, recovery codes and all passkeys. It writes
// the error response and returns false on failure.
func turnOffSecondFactors(c *gin.Context, db *sql.DB, account mfaAccount, code string) bool {
	if err := account.totp(db).Disable(account.userID, code); err != nil {
		recordAccountEvent(c, account, "auth.2fa.disable", audit.OutcomeFailure, map[string]any{"reason": "invalid_code"})
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return false
	}
	if err := account.deleteAllPasskeys(db); err != nil {
		log.Printf("[SECURITY] 2FA turned off but passkeys not removed user_type=%s user=%s: %v", account.userType, account.webAuthnKey(), err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to remove passkeys"})
		return false
	}
	recordAccountEvent(c, account, "auth.2fa.disable", audit.OutcomeSuccess, map[string]any{"removed": "authenticator app, recovery codes and passkeys"})
	return true
}

// handleRecoveryCodesRegenerate replaces the current agent's recovery codes.
func handleRecoveryCodesRegenerate(c *gin.Context) {
	userID := getTOTPUserID(c)
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	regenerateRecoveryCodes(c, agentMFAAccount(userID), func(db *sql.DB, password string) bool {
		_, err := verifyAgentPasswordAndDisplayName(db, userID, password)
		return err == nil
	})
}

// handleCustomerRecoveryCodesRegenerate replaces the current customer's recovery codes.
func handleCustomerRecoveryCodesRegenerate(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}
	regenerateRecoveryCodes(c, customerMFAAccount(customerLogin), func(db *sql.DB, password string) bool {
		return verifyCustomerPassword(db, customerLogin, password)
	})
}

// regenerateRecoveryCodes issues a new set of recovery codes after a password
// check. Only accounts with a second factor have codes; old codes stop working.
func regenerateRecoveryCodes(c *gin.Context, account mfaAccount, passwordOK func(db *sql.DB, password string) bool) {
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}
	recheckKey := passwordRecheckKey(account)
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, passwordOK(db, req.Password)) {
		recordAccountEvent(c, account, "auth.2fa.recovery_codes", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}
	if !account.hasAnySecondFactor(db) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "two-factor authentication is not enabled"})
		return
	}
	codes, err := account.totp(db).RegenerateRecoveryCodes(account.userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to create recovery codes"})
		return
	}
	recordAccountEvent(c, account, "auth.2fa.recovery_codes", audit.OutcomeSuccess, map[string]any{"count": len(codes)})
	c.JSON(http.StatusOK, gin.H{"success": true, "recovery_codes": codes})
}

// Helper to get user ID from context for TOTP handlers
func getTOTPUserID(c *gin.Context) int {
	if val, exists := c.Get("user_id"); exists {
		return shared.ToInt(val, 0)
	}
	return 0
}

// Helper to get user email from context for TOTP handlers
func getTOTPUserEmail(c *gin.Context) string {
	if val, exists := c.Get("user_login"); exists {
		if s, ok := val.(string); ok {
			return s
		}
	}
	return ""
}

// Helper to get customer login from context
func getCustomerLogin(c *gin.Context) string {
	// Check if user is a customer
	isCustomer, _ := c.Get("is_customer")
	if isCustomer != true {
		// Also check for customer_login set by API token middleware
		if val, exists := c.Get("customer_login"); exists {
			if s, ok := val.(string); ok && s != "" {
				return s
			}
		}
		return ""
	}

	// For authenticated customers, login is stored in "username" (customer
	// portal middleware) or "customer_login" (routing auth middleware).
	if val, exists := c.Get("username"); exists {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	if val, exists := c.Get("customer_login"); exists {
		if s, ok := val.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// ============================================================================
// Customer 2FA Handlers - reuse TOTPService with ForCustomer methods
// ============================================================================

// handleCustomerTOTPStatus returns whether 2FA is enabled for the current customer.
func handleCustomerTOTPStatus(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	totpService := service.NewTOTPService(db, "GoatFlow")
	enabled := totpService.IsEnabledForCustomer(customerLogin)
	remaining := totpService.GetRemainingRecoveryCodesForCustomer(customerLogin)
	webauthnCount, _ := service.CountWebAuthnCredentials(db, service.WebAuthnUserTypeCustomer, customerLogin)

	c.JSON(http.StatusOK, gin.H{
		"success":                  true,
		"enabled":                  enabled || webauthnCount > 0,
		"totp_enabled":             enabled,
		"webauthn_enabled":         webauthnCount > 0,
		"webauthn_credentials":     webauthnCount,
		"recovery_codes_remaining": remaining,
	})
}

// handleCustomerTOTPSetup initiates 2FA setup for a customer.
func handleCustomerTOTPSetup(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	// Require password to initiate 2FA setup
	var req struct {
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "password is required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// Verify password before allowing 2FA setup
	recheckKey := passwordRecheckKey(customerMFAAccount(customerLogin))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, verifyCustomerPassword(db, customerLogin, req.Password)) {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	totpService := service.NewTOTPService(db, "GoatFlow")

	// Check if already enabled
	if totpService.IsEnabledForCustomer(customerLogin) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "2FA is already enabled"})
		return
	}

	// Generate setup data
	setup, err := totpService.GenerateSetupForCustomer(customerLogin)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate 2FA setup"})
		return
	}

	// Generate QR code image
	key, err := otp.NewKeyFromURL(setup.URL)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate QR code"})
		return
	}

	img, err := key.Image(200, 200)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate QR image"})
		return
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to encode QR image"})
		return
	}

	qrBase64 := base64.StdEncoding.EncodeToString(buf.Bytes())

	c.JSON(http.StatusOK, gin.H{
		"success":        true,
		"secret":         setup.Secret,
		"qr_code":        "data:image/png;base64," + qrBase64,
		"recovery_codes": setup.RecoveryCodes,
		"message":        "Scan the QR code with your authenticator app, then enter a code to confirm setup.",
	})
}

// verifyCustomerPassword checks if the given password is correct for a customer.
func verifyCustomerPassword(db *sql.DB, customerLogin, password string) bool {
	var pw string
	query := `SELECT pw FROM customer_user WHERE login = ? OR email = ?`
	err := db.QueryRow(database.ConvertPlaceholders(query), customerLogin, customerLogin).Scan(&pw)
	if err != nil {
		return false
	}
	hasher := auth.NewPasswordHasher()
	return hasher.VerifyPassword(password, pw)
}

// handleCustomerTOTPConfirm confirms 2FA setup for a customer.
// V9: Requires password re-verification to prevent session hijacking attacks.
func handleCustomerTOTPConfirm(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	var req struct {
		Code     string `json:"code" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "code and password are required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// V9: Verify password before allowing 2FA setup
	recheckKey := passwordRecheckKey(customerMFAAccount(customerLogin))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, verifyCustomerPassword(db, customerLogin, req.Password)) {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	totpService := service.NewTOTPService(db, "GoatFlow")

	if err := totpService.ConfirmSetupForCustomer(customerLogin, req.Code); err != nil {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.2fa.enable", audit.OutcomeFailure, map[string]any{"method": methodTOTP, "reason": "invalid_code"})
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": err.Error()})
		return
	}
	recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.2fa.enable", audit.OutcomeSuccess, map[string]any{"method": methodTOTP})

	// Send security notification email
	go sendCustomer2FAEnabledNotification(db, customerLogin, c.ClientIP())

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Two-factor authentication has been enabled.",
	})
}

// handleCustomerTOTPDisable turns 2FA off for a customer (see handleTOTPDisable).
// V9: Requires password re-verification to prevent session hijacking attacks.
func handleCustomerTOTPDisable(c *gin.Context) {
	customerLogin := getCustomerLogin(c)
	if customerLogin == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "unauthorized"})
		return
	}

	var req struct {
		Code     string `json:"code" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "code and password are required to disable 2FA"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// V9: Verify password before allowing 2FA disable
	recheckKey := passwordRecheckKey(customerMFAAccount(customerLogin))
	if rejectIfLoginBlocked(c, recheckKey) {
		return
	}
	if !countPasswordRecheck(c, recheckKey, verifyCustomerPassword(db, customerLogin, req.Password)) {
		recordAccountEvent(c, customerMFAAccount(customerLogin), "auth.2fa.disable", audit.OutcomeFailure, map[string]any{"reason": "wrong_password"})
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "incorrect password"})
		return
	}

	if !turnOffSecondFactors(c, db, customerMFAAccount(customerLogin), req.Code) {
		return
	}

	// Send security notification email
	go sendCustomer2FADisabledNotification(db, customerLogin, c.ClientIP())

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Two-factor authentication has been disabled.",
	})
}

// sendCustomer2FADisabledNotification sends an email notification when 2FA is disabled for a customer.
func sendCustomer2FADisabledNotification(db *sql.DB, customerLogin, clientIP string) {
	var email, firstName string
	err := db.QueryRow(database.ConvertPlaceholders(
		`SELECT email, first_name FROM customer_user WHERE (login = ? OR email = ?) AND valid_id = 1`,
	), customerLogin, customerLogin).Scan(&email, &firstName)

	if err != nil || email == "" {
		log.Printf("[SECURITY] 2FA disabled for customer %s but could not send notification: %v", customerLogin, err)
		return
	}

	subject := "Security Alert: Two-Factor Authentication Disabled"
	body := fmt.Sprintf(`Hello %s,

Two-factor authentication has been disabled on your account.

Details:
- Time: %s
- IP Address: %s

If you did not make this change, please contact support immediately and consider changing your password.

This is an automated security notification.
`, firstName, time.Now().Format("2006-01-02 15:04:05 MST"), clientIP)

	if err := notifications.SendEmail(email, subject, body); err != nil {
		log.Printf("[SECURITY] Failed to send 2FA disabled notification to customer %s: %v", email, err)
	} else {
		log.Printf("[SECURITY] 2FA disabled notification sent to customer %s", email)
	}
}

// sendCustomer2FAEnabledNotification sends an email notification when 2FA is enabled for a customer.
func sendCustomer2FAEnabledNotification(db *sql.DB, customerLogin, clientIP string) {
	var email, firstName string
	err := db.QueryRow(database.ConvertPlaceholders(
		`SELECT email, first_name FROM customer_user WHERE (login = ? OR email = ?) AND valid_id = 1`,
	), customerLogin, customerLogin).Scan(&email, &firstName)

	if err != nil || email == "" {
		log.Printf("[SECURITY] 2FA enabled for customer %s but could not send notification: %v", customerLogin, err)
		return
	}

	subject := "Security Alert: Two-Factor Authentication Enabled"
	body := fmt.Sprintf(`Hello %s,

Two-factor authentication has been enabled on your account.

Details:
- Time: %s
- IP Address: %s

Your account is now more secure. You will need to enter a verification code from your authenticator app each time you log in.

If you did not make this change, please contact support immediately.

This is an automated security notification.
`, firstName, time.Now().Format("2006-01-02 15:04:05 MST"), clientIP)

	if err := notifications.SendEmail(email, subject, body); err != nil {
		log.Printf("[SECURITY] Failed to send 2FA enabled notification to customer %s: %v", email, err)
	} else {
		log.Printf("[SECURITY] 2FA enabled notification sent to customer %s", email)
	}
}

// handleCustomer2FAPage renders the 2FA verification page during customer login.
func handleCustomer2FAPage(c *gin.Context) {
	token, err := c.Cookie("customer_2fa_pending")
	if err != nil || token == "" {
		c.Redirect(http.StatusFound, "/customer/login")
		return
	}

	session := auth.GetTOTPSessionManager().ValidateAndGetSession(token, c.ClientIP(), c.Request.UserAgent())
	if session == nil || !session.IsCustomer {
		httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
		c.Redirect(http.StatusFound, "/customer/login")
		return
	}

	db, err := database.GetDB()
	var status mfaStatus
	if err == nil {
		status, err = customerMFAStatus(db, session.UserLogin)
	}
	if err != nil {
		log.Printf("customer 2FA page: second-factor status for %s unavailable: %v", session.UserLogin, err)
		c.String(http.StatusInternalServerError, "Login temporarily unavailable")
		return
	}

	ctx := mfaLoginPageContext(status)
	ctx["Next"] = middleware.SafeNextPath(c.Query("next"))
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/customer/login_2fa.pongo2", ctx)
}

// handleCustomer2FAVerify verifies the 2FA code and completes customer login.
// SECURITY: Customer login is retrieved from server-side session, NOT from cookies (V4 fix).
func handleCustomer2FAVerify(c *gin.Context) {
	// Get token from cookie
	token, err := c.Cookie("customer_2fa_pending")
	if err != nil || token == "" {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "no pending 2FA session"})
		return
	}

	// SECURITY FIX (V3/V4/V5/V7): Get customer login from server-side session manager
	sessionMgr := auth.GetTOTPSessionManager()
	session := sessionMgr.ValidateAndGetSession(token, c.ClientIP(), c.Request.UserAgent())
	if session == nil || !session.IsCustomer {
		httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid or expired 2FA session"})
		return
	}
	limiterKey := twoFactorLimiterKey(true, session.UserLogin)
	if rejectSecondFactorIfBlocked(c, session, limiterKey) {
		return
	}

	// Get the code and post-login destination from request. The 2FA page
	// posts JSON; form/query carry the same fields.
	var code, jsonNext string
	if strings.Contains(c.GetHeader("Content-Type"), "application/json") {
		var req struct {
			Code string `json:"code"`
			Next string `json:"next"`
		}
		if err := c.ShouldBindJSON(&req); err == nil {
			code, jsonNext = req.Code, req.Next
		}
	}
	if code == "" {
		code = c.PostForm("code")
	}
	nextPath := middleware.NextFromRequest(c, jsonNext)

	if code == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "verification code is required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// Validate the 2FA code using customer login from server-side session
	totpService := service.NewTOTPService(db, "GoatFlow")
	codesBefore := totpService.GetRemainingRecoveryCodesForCustomer(session.UserLogin)
	valid, err := totpService.ValidateCodeForCustomer(session.UserLogin, code)

	if err != nil || !valid {
		auth.DefaultLoginRateLimiter.RecordFailure(c.ClientIP(), limiterKey)
		remaining := secondFactorFailed(c, session, token, methodTOTP)
		if remaining <= 0 {
			httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)
			c.JSON(http.StatusUnauthorized, gin.H{
				"success": false,
				"error":   "too many failed attempts, please login again",
			})
			return
		}
		c.JSON(http.StatusUnauthorized, gin.H{
			"success":            false,
			"error":              "invalid verification code",
			"attempts_remaining": remaining,
		})
		return
	}

	auth.DefaultLoginRateLimiter.RecordSuccess(c.ClientIP(), limiterKey)
	method := codeMethod(c, session, codesBefore, totpService.GetRemainingRecoveryCodesForCustomer(session.UserLogin))
	// Success! Invalidate the pending session
	sessionMgr.InvalidateSession(token)
	httpcookie.SetAuth(c, "customer_2fa_pending", "", -1)

	// Complete the login - issue JWT token
	jwtManager := shared.GetJWTManager()
	if jwtManager == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication not configured"})
		return
	}

	// Look up user to get full details, re-checking validity: an account
	// disabled after the first factor must not complete login here.
	var userID uint
	var email, firstName, lastName string
	var validID int
	query := database.ConvertPlaceholders("SELECT id, email, first_name, last_name, valid_id FROM customer_user WHERE login = ?")
	if err := db.QueryRow(query, session.UserLogin).Scan(&userID, &email, &firstName, &lastName, &validID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to load user"})
		return
	}
	if validID != 1 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "invalid verification code"})
		return
	}

	// Session row first: the token is only valid while the row exists.
	sessionID, err := newLoginSession(c, int(userID), session.UserLogin, "Customer")
	if err != nil {
		log.Printf("customer 2FA login: create session for %s: %v", session.UserLogin, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "authentication unavailable"})
		return
	}
	jwtToken, err := jwtManager.GenerateTokenWithLogin(sessionID, userID, session.UserLogin, email, "Customer", false, 0)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to generate token"})
		return
	}

	// Set auth cookies. SECURITY: wipe agent session cookies on customer 2FA
	// completion — symmetric with the primary customer login. One identity
	// at a time.
	sessionTimeout := 86400 // 24 hours
	httpcookie.SetAuth(c, "access_token", "", -1)
	httpcookie.SetAuth(c, "auth_token", "", -1)
	httpcookie.SetAuth(c, "session_id", "", -1)
	httpcookie.SetAuthState(c, "goatflow_logged_in", "", -1)
	httpcookie.SetAuth(c, "customer_access_token", jwtToken, sessionTimeout)
	httpcookie.SetAuth(c, "customer_auth_token", jwtToken, sessionTimeout)
	httpcookie.SetAuthState(c, "goatflow_customer_logged_in", "1", sessionTimeout)
	httpcookie.SetAuth(c, "customer_session_id", sessionID, sessionTimeout)
	recordSecondFactorLogin(c, session, method, int64(userID))

	redirectTarget := customerLandingRedirect(session.UserLogin)
	if nextPath != "" {
		redirectTarget = nextPath
	}
	c.Header("HX-Redirect", redirectTarget)
	c.JSON(http.StatusOK, gin.H{
		"success":      true,
		"access_token": jwtToken,
		"redirect":     redirectTarget,
	})
}

// =============================================================================
// Admin 2FA Override Handlers
// =============================================================================

// handleAdmin2FAOverride allows admins to disable 2FA for an agent/admin user.
// It is recorded as admin.2fa.disable with the admin's reason.
func handleAdmin2FAOverride(c *gin.Context) {
	if getAdminUserID(c) == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "admin access required"})
		return
	}

	// Get target user ID from URL param
	targetUserID, _ := strconv.Atoi(c.Param("id"))
	if targetUserID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid user ID"})
		return
	}

	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "reason is required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// Get target user info
	userRepo := repository.NewUserRepository(db)
	targetUser, err := userRepo.GetByID(uint(targetUserID))
	if err != nil || targetUser == nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "user not found"})
		return
	}

	// Check if 2FA is enabled
	account := agentMFAAccount(targetUserID)
	if !account.hasAnySecondFactor(db) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "2FA is not enabled for this user"})
		return
	}

	// Disable 2FA (bypassing code verification)
	if err := account.totp(db).ForceDisable(targetUserID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to disable 2FA"})
		return
	}
	if err := account.deleteAllPasskeys(db); err != nil {
		log.Printf("[SECURITY] admin 2FA override: passkeys not removed user=%d: %v", targetUserID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to remove passkeys"})
		return
	}

	recordAdmin2FADisable(c, "user", int64(targetUserID), targetUser.Login, req.Reason)

	// Send notification to affected user
	go send2FADisabledByAdminNotification(targetUser.Login, targetUser.Email)

	c.JSON(http.StatusOK, gin.H{"success": true, "message": "2FA disabled for user"})
}

// handleAdminCustomer2FAOverride allows admins to disable 2FA for a customer.
func handleAdminCustomer2FAOverride(c *gin.Context) {
	if getAdminUserID(c) == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"success": false, "error": "admin access required"})
		return
	}

	customerLogin := c.Param("login")
	if customerLogin == "" {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "invalid customer login"})
		return
	}

	var req struct {
		Reason string `json:"reason" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "reason is required"})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "database unavailable"})
		return
	}

	// Get customer info
	var customerID int64
	var customerEmail string
	query := database.ConvertPlaceholders("SELECT id, email FROM customer_user WHERE login = ?")
	if err := db.QueryRow(query, customerLogin).Scan(&customerID, &customerEmail); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"success": false, "error": "customer not found"})
		return
	}

	// Check if 2FA is enabled
	account := customerMFAAccount(customerLogin)
	if !account.hasAnySecondFactor(db) {
		c.JSON(http.StatusBadRequest, gin.H{"success": false, "error": "2FA is not enabled for this customer"})
		return
	}

	// Disable 2FA
	if err := account.totp(db).ForceDisableForCustomer(customerLogin); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to disable 2FA"})
		return
	}
	if err := account.deleteAllPasskeys(db); err != nil {
		log.Printf("[SECURITY] admin 2FA override: passkeys not removed customer=%s: %v", customerLogin, err)
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "error": "failed to remove passkeys"})
		return
	}

	recordAdmin2FADisable(c, "customer", customerID, customerLogin, req.Reason)

	// Send notification
	go send2FADisabledByAdminNotification(customerLogin, customerEmail)

	c.JSON(http.StatusOK, gin.H{"success": true, "message": "2FA disabled for customer"})
}

// getAdminUserID extracts admin user ID from context (requires Admin role).
func getAdminUserID(c *gin.Context) int {
	userID, exists := c.Get("user_id")
	if !exists {
		return 0
	}

	role, _ := c.Get("user_role")
	if role != "Admin" {
		return 0
	}

	id, ok := userIDFromValue(userID)
	if !ok {
		return 0
	}
	return id
}

// recordAdmin2FADisable records an admin turning off another account's
// second factors.
func recordAdmin2FADisable(c *gin.Context, targetType string, targetID int64, targetLogin, reason string) {
	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.2fa.disable",
		Outcome:     audit.OutcomeSuccess,
		TargetType:  targetType,
		TargetID:    audit.ID(targetID),
		TargetLabel: targetLogin,
		Details:     map[string]any{"reason": reason},
	})
}
