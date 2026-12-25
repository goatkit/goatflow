package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCustomer2FAVerifyHonorsNext: the customer 2FA page posts {code, next}
// as JSON; verification must return the requested page instead of the
// customer landing page, and external targets must fall back.
func TestCustomer2FAVerifyHonorsNext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const password = "Customer-Next-2FA!"
	_, login := zzCreateCustomer(t, "zzcustnext", password)
	secret := zzCustomerEnableTOTP(t, login)

	r := gin.New()
	r.POST("/api/auth/customer/2fa/verify", handleCustomer2FAVerify)

	post := func(next string) map[string]any {
		token, _ := zzCustomerPendingCookie(t, login)
		payload := map[string]string{"code": zzCustomerTOTPCode(t, secret)}
		if next != "" {
			payload["next"] = next
		}
		body, err := json.Marshal(payload)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodPost, "/api/auth/customer/2fa/verify", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "198.51.100.7:5555"
		req.AddCookie(&http.Cookie{Name: "customer_2fa_pending", Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, true, resp["success"])
		zzKillCustomerSession(t, w)
		return resp
	}

	assert.Equal(t, "/ui/portal/", post("/ui/portal/")["redirect"])
	assert.Equal(t, customerLandingRedirect(login), post("https://evil.example/x")["redirect"])
	assert.Equal(t, customerLandingRedirect(login), post("")["redirect"])
}
