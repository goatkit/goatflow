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

// TestAgent2FAVerifyHonorsNext: the 2FA page posts {code, next} as JSON;
// verification must return the requested page instead of the landing page,
// and external targets must fall back to the landing page.
func TestAgent2FAVerifyHonorsNext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := database.GetDB()
	require.NoError(t, err)
	jwtManager := shared.GetJWTManager()
	require.NotNil(t, jwtManager)

	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	login := "next2fa_" + sfx
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'x', 'Next', 'TwoFA', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`), login)
	require.NoError(t, err)
	userID := int(id)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM user_preferences WHERE user_id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
	})

	totpSvc := service.NewTOTPService(db, "GoatFlow")
	setup, err := totpSvc.GenerateSetup(userID, login+"@example.test")
	require.NoError(t, err)
	code, err := totp.GenerateCode(setup.Secret, time.Now())
	require.NoError(t, err)
	require.NoError(t, totpSvc.ConfirmSetup(userID, code))

	verify := func(next string) map[string]any {
		token, err := auth.GetTOTPSessionManager().CreateAgentSession(userID, login, "203.0.113.50", "zz-test-agent")
		require.NoError(t, err)
		payload := map[string]string{"code": zzAgentTOTPCode(t, setup.Secret)}
		if next != "" {
			payload["next"] = next
		}
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		r := gin.New()
		r.POST("/api/auth/2fa/verify", handle2FAVerify(jwtManager))
		req := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/verify", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.50:4444"
		req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		return resp
	}

	assert.Equal(t, "/ui/calendar/", verify("/ui/calendar/")["redirect"])
	assert.Equal(t, agentLandingRedirect(uint(userID)), verify("https://evil.example/x")["redirect"])
	assert.Equal(t, agentLandingRedirect(uint(userID)), verify("")["redirect"])
}

func zzAgentTOTPCode(t *testing.T, secret string) string {
	t.Helper()
	code, err := totp.GenerateCode(secret, time.Now())
	require.NoError(t, err)
	return code
}
