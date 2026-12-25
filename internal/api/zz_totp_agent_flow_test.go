package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the agent TOTP 2FA flow: status, setup (password
// gated), confirm (password + valid code), recovery-code regeneration and
// disable — each asserted through HTTP status, JSON shape and the resulting
// user_preferences state.

func createHashedAgent(t *testing.T, prefix, password string) (int, string) {
	t.Helper()
	db := isolatedDB(t)
	hash, err := auth.NewPasswordHasher().HashPassword(password)
	require.NoError(t, err)
	login := fmt.Sprintf("%s_%d@example.test", prefix, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'Tot', 'Agent', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`), login, hash)
	require.NoError(t, err)
	userID := int(id)
	t.Cleanup(func() { deleteIsolatedRows(t, userID, agentCleanup) })
	return userID, login
}

func totpFlowRouter(userID int, login string) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(userID))
		c.Set("username", login)
		c.Set("user_login", login)
		c.Next()
	})
	r.GET("/2fa/status", handleTOTPStatus)
	r.POST("/2fa/setup", handleTOTPSetup)
	r.POST("/2fa/confirm", handleTOTPConfirm)
	r.POST("/2fa/disable", handleTOTPDisable)
	r.POST("/2fa/recovery", handleRecoveryCodesRegenerate)
	return r
}

func totpDo(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(t, err)
		reader = bytes.NewReader(b)
	}
	httpReq := httptest.NewRequest(method, path, reader)
	httpReq.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, httpReq)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestTOTPFlowEndToEnd(t *testing.T) {
	const password = "Tot-flow-Pw-1!"
	userID, login := createHashedAgent(t, "totflow", password)
	r := totpFlowRouter(userID, login)

	// Status: nothing enabled yet.
	code, body := totpDo(t, r, http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])
	assert.Equal(t, false, body["enabled"])
	assert.Equal(t, false, body["totp_enabled"])

	// Setup requires the password.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{})
	require.Equal(t, http.StatusBadRequest, code, body)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{"password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	assert.Equal(t, "incorrect password", body["error"])

	// Correct password: secret, QR image and recovery codes come back.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{"password": password})
	require.Equal(t, http.StatusOK, code, body)
	secret, _ := body["secret"].(string)
	require.NotEmpty(t, secret)
	assert.Contains(t, body["qr_code"], "data:image/png;base64,")
	recovery, _ := body["recovery_codes"].([]any)
	require.NotEmpty(t, recovery, "setup must issue recovery codes")

	// Re-setup while still pending is allowed (regenerates the pending secret);
	// the "already enabled" refusal only applies once confirmed (checked below).
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{"password": password})
	require.Equal(t, http.StatusOK, code, body)
	secret, _ = body["secret"].(string)
	require.NotEmpty(t, secret)

	// Confirm with a wrong password and an invalid code are both refused.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/confirm", map[string]string{"code": "123456", "password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	validCode, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/confirm", map[string]string{"code": "000000", "password": password})
	require.Equal(t, http.StatusBadRequest, code, body)

	// Valid code enables 2FA; status now reports it.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/confirm", map[string]string{"code": validCode, "password": password})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])

	// Once enabled, setup is refused.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/setup", map[string]string{"password": password})
	require.Equal(t, http.StatusBadRequest, code, body)
	assert.Equal(t, "2FA is already enabled", body["error"])

	var enabled []byte
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM user_preferences WHERE user_id = ? AND preferences_key = 'UserTOTPEnabled'`),
		userID).Scan(&enabled))
	assert.Equal(t, "1", string(enabled), "UserTOTPEnabled must be set after confirm")

	code, body = totpDo(t, r, http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["enabled"])
	assert.Equal(t, true, body["totp_enabled"])

	// Recovery codes can be regenerated with the password.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/recovery", map[string]string{"password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/recovery", map[string]string{"password": password})
	require.Equal(t, http.StatusOK, code, body)
	newRecovery, _ := body["recovery_codes"].([]any)
	assert.NotEmpty(t, newRecovery)

	// Disable with a wrong password is refused; with a valid code it turns off.
	code, body = totpDo(t, r, http.MethodPost, "/2fa/disable", map[string]string{"code": "000000", "password": "wrong"})
	require.Equal(t, http.StatusUnauthorized, code, body)
	disableCode, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	code, body = totpDo(t, r, http.MethodPost, "/2fa/disable", map[string]string{"code": disableCode, "password": password})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])

	code, body = totpDo(t, r, http.MethodGet, "/2fa/status", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, false, body["enabled"], "2FA must be off after disable")
}

func TestTOTPHandlersRejectAnonymous(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New() // no user_id middleware
	r.GET("/2fa/status", handleTOTPStatus)
	r.POST("/2fa/setup", handleTOTPSetup)
	r.POST("/2fa/confirm", handleTOTPConfirm)
	r.POST("/2fa/disable", handleTOTPDisable)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/2fa/status"},
		{http.MethodPost, "/2fa/setup"},
		{http.MethodPost, "/2fa/confirm"},
		{http.MethodPost, "/2fa/disable"},
	} {
		w := httptest.NewRecorder()
		httpReq := httptest.NewRequest(tc.method, tc.path, nil)
		httpReq.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(w, httpReq)
		require.Equal(t, http.StatusUnauthorized, w.Code, "%s %s", tc.method, tc.path)
	}
}
