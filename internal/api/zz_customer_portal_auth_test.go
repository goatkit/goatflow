package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

// Functional tests for the customer portal sign-in lifecycle and the customer
// 2FA flows: portal login (validation, rate limiting, session row, cookies,
// agent-session wipe), the pending-2FA redirect, second-step verification
// outcomes, TOTP enrolment/disable/recovery regeneration for customers, and
// the admin 2FA override handlers.

// zzCreateCustomer inserts a customer_user with a hashed password and returns
// its id and login. Every row the test leaves behind is removed at the end.
func zzCreateCustomer(t *testing.T, prefix, password string) (int64, string) {
	t.Helper()
	db := isolatedDB(t)
	hash, err := auth.NewPasswordHasher().HashPassword(password)
	require.NoError(t, err)
	login := fmt.Sprintf("%s_%d@example.test", prefix, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, pw, first_name, last_name, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, 'Cust', 'Portal', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		login, login, prefix+"-co", hash)
	require.NoError(t, err)
	customerID := int64(id)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_preferences WHERE user_id = ?`), login)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE id = ?`), customerID)
	})
	return customerID, login
}

// zzCustomerTOTP enables TOTP for a customer and returns the active secret.
func zzCustomerEnableTOTP(t *testing.T, login string) string {
	t.Helper()
	db := isolatedDB(t)
	svc := service.NewTOTPService(db, "GoatFlow")
	setup, err := svc.GenerateSetupForCustomer(login)
	require.NoError(t, err)
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(t, err)
	require.NoError(t, svc.ConfirmSetupForCustomer(login, code))
	var secret string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'UserTOTPSecret'`),
		login).Scan(&secret))
	require.NotEmpty(t, secret)
	return secret
}

func zzCustomerTOTPCode(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	return code
}

// zzCustomerPendingCookie starts a portal login for a TOTP-enabled customer
// and returns the pending-session cookie value plus the IP/UA it is bound to.
func zzCustomerPendingCookie(t *testing.T, login string) (token, ip string) {
	t.Helper()
	ip = "198.51.100.7"
	token, err := auth.GetTOTPSessionManager().CreateCustomerSession(login, ip, "zz-test-agent")
	require.NoError(t, err)
	return token, ip
}

func zzCustomerLoginRequest(t *testing.T, login, password string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]string{"login": login, "password": password})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/customer/login", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.40:4321"
	return req
}

// zzKillCustomerSession ends the login session a handler created, read from
// the customer_session_id cookie.
func zzKillCustomerSession(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if ck := findCookie(w.Result().Cookies(), "customer_session_id"); ck != nil {
		_ = shared.GetSessionService().KillSession(ck.Value)
	}
}

func TestCustomerPortalLoginValidationAndRejection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/api/auth/customer/login", handleCustomerLogin(shared.GetJWTManager()))

	// Missing fields.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/auth/customer/login",
		strings.NewReader(`{"login":"","password":""}`)))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Unknown customer: 401, and the failure counts against the limiter.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzCustomerLoginRequest(t, fmt.Sprintf("zz-nouser-%d", time.Now().UnixNano()), "whatever"))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])
	assert.Equal(t, "invalid credentials", body["error"])

	// An agent account must not sign in through the customer portal.
	agentID, agentLogin := createHashedAgent(t, "zzcustagent", "Agent-Pw-1!")
	_ = agentID
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzCustomerLoginRequest(t, agentLogin, "Agent-Pw-1!"))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// Wrong password for a real customer.
	_, custLogin := zzCreateCustomer(t, "zzcustbadpw", "Customer-Pw-1!")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzCustomerLoginRequest(t, custLogin, "wrong-password"))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestCustomerPortalLoginSuccessIssuesSessionAndClearsAgentCookies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const password = "Customer-Pw-2!"
	_, login := zzCreateCustomer(t, "zzcustok", password)

	r := gin.New()
	r.POST("/api/auth/customer/login", handleCustomerLogin(shared.GetJWTManager()))

	req := zzCustomerLoginRequest(t, login, password)
	// A pre-existing agent session must be wiped by the customer sign-in.
	req.AddCookie(&http.Cookie{Name: "access_token", Value: "stale-agent-token"})
	req.AddCookie(&http.Cookie{Name: "session_id", Value: "stale-agent-session"})
	req.AddCookie(&http.Cookie{Name: "goatflow_lang", Value: "de"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var body struct {
		Success     bool           `json:"success"`
		AccessToken string         `json:"access_token"`
		Redirect    string         `json:"redirect"`
		User        map[string]any `json:"user"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.NotEmpty(t, body.AccessToken)
	assert.NotEmpty(t, body.Redirect)
	assert.Equal(t, login, body.User["login"])
	assert.Equal(t, "Customer", body.User["role"])
	assert.Equal(t, body.Redirect, w.Header().Get("HX-Redirect"))

	cookies := w.Result().Cookies()
	custToken := findCookie(cookies, "customer_access_token")
	require.NotNil(t, custToken)
	assert.Equal(t, body.AccessToken, custToken.Value)
	assert.NotNil(t, findCookie(cookies, "goatflow_customer_logged_in"))
	// Agent cookies are explicitly expired on customer sign-in.
	for _, name := range []string{"access_token", "session_id"} {
		ck := findCookie(cookies, name)
		require.NotNil(t, ck, name)
		assert.Negative(t, ck.MaxAge, name+" must be cleared")
	}

	// The session row is what makes the token revocable: it must exist.
	sessionID := findCookie(cookies, "customer_session_id")
	require.NotNil(t, sessionID)
	var n int
	db := isolatedDB(t)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM sessions WHERE session_id = ?`), sessionID.Value).Scan(&n))
	assert.Positive(t, n)
	zzKillCustomerSession(t, w)

	// Pre-login language landed in the customer's preferences.
	var lang string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'Language'`),
		login).Scan(&lang))
	assert.Equal(t, "de", lang)
}

func TestCustomerPortalLoginRedirectsToSecondFactorWhenEnabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const password = "Customer-Pw-3!"
	_, login := zzCreateCustomer(t, "zzcust2fa", password)
	zzCustomerEnableTOTP(t, login)

	r := gin.New()
	r.POST("/api/auth/customer/login", handleCustomerLogin(shared.GetJWTManager()))

	// Plain request: redirect to the 2FA step, no token issued.
	req := zzCustomerLoginRequest(t, login, password)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	assert.Equal(t, "/customer/login/2fa", w.Header().Get("Location"))
	pending := findCookie(w.Result().Cookies(), "customer_2fa_pending")
	require.NotNil(t, pending)
	assert.NotEmpty(t, pending.Value)
	auth.GetTOTPSessionManager().InvalidateSession(pending.Value)

	// HTMX request: same decision as JSON with an HX-Redirect header.
	req = zzCustomerLoginRequest(t, login, password)
	req.Header.Set("HX-Request", "true")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/customer/login/2fa", w.Header().Get("HX-Redirect"))
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, true, body["requires_2fa"])
	assert.Equal(t, false, body["success"])
	assert.NotContains(t, body, "access_token")
	if p := findCookie(w.Result().Cookies(), "customer_2fa_pending"); p != nil {
		auth.GetTOTPSessionManager().InvalidateSession(p.Value)
	}
}

func TestCustomer2FAVerifyOutcomes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const password = "Customer-Pw-4!"
	_, login := zzCreateCustomer(t, "zzcustverify", password)
	secret := zzCustomerEnableTOTP(t, login)

	r := gin.New()
	r.POST("/api/auth/customer/2fa/verify", handleCustomer2FAVerify)

	post := func(body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/customer/2fa/verify",
			strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.7:5555"
		for _, ck := range cookies {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// No pending session at all.
	w := post(`{"code":"123456"}`)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// Unknown/garbage token: refused and the cookie is cleared.
	w = post(`{"code":"123456"}`, &http.Cookie{Name: "customer_2fa_pending", Value: "not-a-real-token"})
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	ck := findCookie(w.Result().Cookies(), "customer_2fa_pending")
	require.NotNil(t, ck)
	assert.Negative(t, ck.MaxAge)

	// Valid session bound to the request's IP/UA.
	token, _ := zzCustomerPendingCookie(t, login)
	pending := &http.Cookie{Name: "customer_2fa_pending", Value: token}

	// Missing code.
	w = post(`{}`, pending)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Wrong code: refused with attempts remaining; the pending cookie stays.
	w = post(`{"code":"000000"}`, pending)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])
	assert.Equal(t, "invalid verification code", body["error"])
	assert.Equal(t, float64(4), body["attempts_remaining"])

	// Correct code completes the login: token, session row, cookie cleared.
	w = post(fmt.Sprintf(`{"code":"%s"}`, zzCustomerTOTPCode(t, secret)), pending)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, true, body["success"])
	assert.NotEmpty(t, body["access_token"])
	cleared := findCookie(w.Result().Cookies(), "customer_2fa_pending")
	require.NotNil(t, cleared)
	assert.Negative(t, cleared.MaxAge)
	zzKillCustomerSession(t, w)

	// The pending session is single-use: the same token is now rejected.
	w = post(fmt.Sprintf(`{"code":"%s"}`, zzCustomerTOTPCode(t, secret)), pending)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestCustomer2FAVerifyRejectsDisabledAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	const password = "Customer-Pw-5!"
	_, login := zzCreateCustomer(t, "zzcusdisab", password)
	secret := zzCustomerEnableTOTP(t, login)

	r := gin.New()
	r.POST("/api/auth/customer/2fa/verify", handleCustomer2FAVerify)

	token, _ := zzCustomerPendingCookie(t, login)
	// Disable the account between the first and second factor.
	_, err := db.Exec(database.ConvertPlaceholders(`UPDATE customer_user SET valid_id = 2 WHERE login = ?`), login)
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/auth/customer/2fa/verify",
		strings.NewReader(fmt.Sprintf(`{"code":"%s"}`, zzCustomerTOTPCode(t, secret))))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "198.51.100.7:5555"
	req.AddCookie(&http.Cookie{Name: "customer_2fa_pending", Value: token})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.NotContains(t, body, "access_token")
	auth.GetTOTPSessionManager().InvalidateSession(token)
}

func TestCustomer2FAPageRendersOnlyWithPendingSession(t *testing.T) {
	setupTemplateRenderer(t)
	gin.SetMode(gin.TestMode)
	const password = "Customer-Pw-6!"
	_, login := zzCreateCustomer(t, "zzcustpage", password)
	zzCustomerEnableTOTP(t, login)

	r := gin.New()
	r.GET("/customer/login/2fa", handleCustomer2FAPage)

	// No cookie: back to the login page.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/customer/login/2fa", nil))
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/customer/login", w.Header().Get("Location"))

	// Valid pending session: the second-step page renders.
	token, _ := zzCustomerPendingCookie(t, login)
	req := httptest.NewRequest(http.MethodGet, "/customer/login/2fa", nil)
	req.RemoteAddr = "198.51.100.7:5555"
	req.AddCookie(&http.Cookie{Name: "customer_2fa_pending", Value: token})
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "2fa")
	auth.GetTOTPSessionManager().InvalidateSession(token)
}

func TestCustomerTOTPEnrolmentAndDisableFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	const password = "Customer-Pw-7!"
	_, login := zzCreateCustomer(t, "zzcusttotp", password)

	r := gin.New()
	custMW := func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		c.Set("is_customer", true)
		c.Next()
	}
	r.Use(custMW)
	r.GET("/2fa/status", handleCustomerTOTPStatus)
	r.POST("/2fa/setup", handleCustomerTOTPSetup)
	r.POST("/2fa/confirm", handleCustomerTOTPConfirm)
	r.POST("/2fa/disable", handleCustomerTOTPDisable)
	r.POST("/2fa/recovery", handleCustomerRecoveryCodesRegenerate)

	do := func(method, path string, body any) (int, map[string]any) {
		return totpDo(t, r, method, path, body)
	}

	// Status before enrolment.
	code, body := do(http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, false, body["enabled"])
	assert.Equal(t, false, body["totp_enabled"])

	// Setup: password gated.
	code, body = do(http.MethodPost, "/2fa/setup", map[string]string{"password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = do(http.MethodPost, "/2fa/setup", map[string]string{"password": password})
	require.Equal(t, http.StatusOK, code, body)
	secret, _ := body["secret"].(string)
	require.NotEmpty(t, secret)
	assert.Contains(t, body["qr_code"], "data:image/png;base64,")
	codes, _ := body["recovery_codes"].([]any)
	assert.Len(t, codes, 8)
	// The pending secret is staged, not active.
	var pending string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'UserTOTPPendingSecret'`),
		login).Scan(&pending))
	assert.Equal(t, secret, pending)

	// Confirm: missing fields, wrong password, invalid code.
	code, body = do(http.MethodPost, "/2fa/confirm", map[string]string{"code": "123456"})
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = do(http.MethodPost, "/2fa/confirm", map[string]any{"code": "123456", "password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = do(http.MethodPost, "/2fa/confirm", map[string]any{"code": "000000", "password": password})
	require.Equal(t, http.StatusBadRequest, code, body)

	// Confirm with the real code enables 2FA.
	code, body = do(http.MethodPost, "/2fa/confirm", map[string]any{"code": zzCustomerTOTPCode(t, secret), "password": password})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "Two-factor authentication has been enabled.", body["message"])

	// Setup again while enabled is refused.
	code, body = do(http.MethodPost, "/2fa/setup", map[string]string{"password": password})
	require.Equal(t, http.StatusBadRequest, code, body)
	assert.Contains(t, body["error"], "already enabled")

	// Status now reports enabled with 8 recovery codes.
	code, body = do(http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["enabled"])
	assert.Equal(t, float64(8), body["recovery_codes_remaining"])

	// Recovery regeneration: wrong password refused, right password replaces
	// the codes.
	code, body = do(http.MethodPost, "/2fa/recovery", map[string]string{"password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = do(http.MethodPost, "/2fa/recovery", map[string]string{"password": password})
	require.Equal(t, http.StatusOK, code, body)
	newCodes, _ := body["recovery_codes"].([]any)
	assert.Len(t, newCodes, 8)
	for _, old := range codes {
		assert.NotContains(t, fmt.Sprint(newCodes), old)
	}

	// Disable: wrong password, then wrong code, then the real code.
	code, body = do(http.MethodPost, "/2fa/disable", map[string]any{"code": zzCustomerTOTPCode(t, secret), "password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = do(http.MethodPost, "/2fa/disable", map[string]any{"code": "000000", "password": password})
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = do(http.MethodPost, "/2fa/disable", map[string]any{"code": zzCustomerTOTPCode(t, secret), "password": password})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "Two-factor authentication has been disabled.", body["message"])

	// 2FA fully off: recovery codes dropped with the last second factor.
	code, body = do(http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, false, body["enabled"])
	assert.Equal(t, float64(0), body["recovery_codes_remaining"])

	// Recovery regeneration without any second factor is refused.
	code, body = do(http.MethodPost, "/2fa/recovery", map[string]string{"password": password})
	require.Equal(t, http.StatusBadRequest, code, body)
}

func TestCustomerTOTPUnauthenticatedGates(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/2fa/status", handleCustomerTOTPStatus)
	r.POST("/2fa/setup", handleCustomerTOTPSetup)
	r.POST("/2fa/recovery", handleCustomerRecoveryCodesRegenerate)

	code, body := totpDo(t, r, http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{"password": "x"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/recovery", map[string]string{"password": "x"})
	require.Equal(t, http.StatusUnauthorized, code, body)
}

// zzAdminRouter wires an admin-override route with the given admin id (0 = no
// admin context).
func zzAdminRouter(t *testing.T, adminID int, path string, h gin.HandlerFunc) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if adminID > 0 {
		r.Use(func(c *gin.Context) {
			c.Set("user_id", uint(adminID))
			c.Set("user_role", "Admin")
			c.Next()
		})
	}
	r.POST(path, h)
	return r
}

func TestAdmin2FAOverrideForAgent(t *testing.T) {
	db := isolatedDB(t)
	const password = "Agent-Pw-9!"
	userID, agentLogin := createHashedAgent(t, "zzovragent", password)
	// Enable the agent's TOTP through the same service the handlers use.
	svc := service.NewTOTPService(db, "GoatFlow")
	setup, err := svc.GenerateSetup(userID, agentLogin)
	require.NoError(t, err)
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(t, err)
	require.NoError(t, svc.ConfirmSetup(userID, code))
	require.True(t, svc.IsEnabled(userID))

	r := zzAdminRouter(t, userID, "/admin/users/:id/2fa/override", handleAdmin2FAOverride)

	// Missing reason.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/users/%d/2fa/override", userID),
		strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Unknown user.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/users/999999/2fa/override",
		strings.NewReader(`{"reason":"support reset"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Override succeeds: the agent's 2FA is off.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/users/%d/2fa/override", userID),
		strings.NewReader(`{"reason":"support reset"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, svc.IsEnabled(userID), "admin override must disable the agent's TOTP")

	// A second override finds nothing left to disable.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/users/%d/2fa/override", userID),
		strings.NewReader(`{"reason":"again"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Non-admin callers are refused.
	rNoAdmin := zzAdminRouter(t, 0, "/admin/users/:id/2fa/override", handleAdmin2FAOverride)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/users/%d/2fa/override", userID),
		strings.NewReader(`{"reason":"sneaky"}`))
	req.Header.Set("Content-Type", "application/json")
	rNoAdmin.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestAdmin2FAOverrideForCustomer(t *testing.T) {
	const password = "Customer-Pw-8!"
	_, login := zzCreateCustomer(t, "zzovrcust", password)
	zzCustomerEnableTOTP(t, login)

	r := zzAdminRouter(t, 1, "/admin/customers/:login/2fa/override", handleAdminCustomer2FAOverride)

	// Unknown customer.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/customers/no-such-customer/2fa/override",
		strings.NewReader(`{"reason":"support reset"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Missing reason.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/customers/"+login+"/2fa/override",
		strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Override succeeds: the customer's 2FA is off.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/customers/"+login+"/2fa/override",
		strings.NewReader(`{"reason":"support reset"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	db := isolatedDB(t)
	var enabled string
	err := db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM customer_preferences WHERE user_id = ? AND preferences_key = 'UserTOTPEnabled'`),
		login).Scan(&enabled)
	assert.Error(t, err, "2FA preference must be gone after the admin override")

	// Second override: nothing left to disable.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/customers/"+login+"/2fa/override",
		strings.NewReader(`{"reason":"again"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}