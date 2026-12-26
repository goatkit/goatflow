package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pquerna/otp/totp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

func zzRoundClearedCookie(cookies []*http.Cookie, name string) bool {
	ck := findCookie(cookies, name)
	return ck != nil && ck.MaxAge < 0 && ck.Value == ""
}

// TestAuthLoginNextNoFallthroughAndSymmetricCookies verifies HandleAuthLogin
// uses strict NextFromRequest precedence (unsafe body next must NOT fall
// through to ?next=), clears opposite-role cookies including state markers,
// and forwards safe ?next= through the 2FA handoff.
func TestAuthLoginNextNoFallthroughAndSymmetricCookies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)

	const custPw = "Cust-Round-Pw-1!"
	_, custLogin := zzCreateCustomer(t, "zzauthcust", custPw)

	const agentPw = "Agent-Round-Pw-1!"
	agentID, agentLogin := createHashedAgent(t, "zzauthagent", agentPw)

	r := gin.New()
	r.POST("/api/auth/login", HandleAuthLogin)

	// Unsafe JSON next MUST NOT fall through to a safe ?next= query string.
	t.Run("unsafe JSON next rejects without falling through to query", func(t *testing.T) {
		body, _ := json.Marshal(map[string]string{
			"login":    custLogin,
			"password": custPw,
			"next":     "https://evil.example/steal",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/ui/calendar/", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.101:5000"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, "/customer", resp["redirect"])

		// Customer login clears all opposite-role agent cookies including refresh_token and goatflow_logged_in.
		cookies := w.Result().Cookies()
		for _, cleared := range []string{"access_token", "auth_token", "refresh_token", "session_id", "goatflow_logged_in"} {
			assert.True(t, zzRoundClearedCookie(cookies, cleared), "agent cookie %q must be cleared on customer login", cleared)
		}
		zzKillCustomerSession(t, w)
	})

	// Unsafe form next MUST NOT fall through to a safe ?next= query string.
	t.Run("unsafe form next rejects without falling through to query", func(t *testing.T) {
		form := url.Values{
			"username": {agentLogin},
			"password": {agentPw},
			"next":     {"//evil.example/bounce"},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/tickets", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "203.0.113.102:5000"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
		assert.Equal(t, agentLandingRedirect(uint(agentID)), w.Header().Get("Location"))
		cookies := w.Result().Cookies()
		for _, cleared := range []string{"customer_access_token", "customer_auth_token", "customer_session_id", "goatflow_customer_logged_in"} {
			assert.True(t, zzRoundClearedCookie(cookies, cleared), "customer cookie %q must be cleared on agent login", cleared)
		}
		if sid := findCookie(cookies, "session_id"); sid != nil && sid.Value != "" {
			_ = shared.GetSessionService().KillSession(sid.Value)
		}
	})

	// Agent with 2FA enabled forwards validated next to /login/2fa?next=... across JSON and HTMX.
	t.Run("2FA handoff preserves safe next and drops unsafe next", func(t *testing.T) {
		totpSvc := service.NewTOTPService(db, "GoatFlow")
		setup, err := totpSvc.GenerateSetup(agentID, agentLogin)
		require.NoError(t, err)
		code, err := totp.GenerateCode(setup.Secret, time.Now())
		require.NoError(t, err)
		require.NoError(t, totpSvc.ConfirmSetup(agentID, code))

		// JSON request with safe next.
		body, _ := json.Marshal(map[string]string{"username": agentLogin, "password": agentPw, "next": "/ui/calendar/"})
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.103:5000"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, true, resp["requires_2fa"])
		assert.Equal(t, "/login/2fa?next=%2Fui%2Fcalendar%2F", resp["redirect"])
		if ck := findCookie(w.Result().Cookies(), "2fa_pending"); ck != nil {
			auth.GetTOTPSessionManager().InvalidateSession(ck.Value)
		}

		// HTMX request with unsafe form next and safe query next: drops both -> /login/2fa.
		form := url.Values{"username": {agentLogin}, "password": {agentPw}, "next": {"https://evil.example"}}
		req = httptest.NewRequest(http.MethodPost, "/api/auth/login?next=/dashboard", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Request", "true")
		req.RemoteAddr = "203.0.113.103:5001"
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login/2fa", w.Header().Get("Location"))
		if ck := findCookie(w.Result().Cookies(), "2fa_pending"); ck != nil {
			auth.GetTOTPSessionManager().InvalidateSession(ck.Value)
		}
	})

	// Missing credentials return 400 JSON.
	t.Run("missing credentials JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"login":"only"}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

// TestLoginPageStaleCookieValidationAndCustomerFENext verifies handleLoginPage
// never redirect-loops on stale/expired/revoked/customer access_token cookies,
// redirects active authenticated agents to safe ?next=, and preserves ?next=
// when CUSTOMER_FE_ONLY redirects to /customer/login.
func TestLoginPageStaleCookieValidationAndCustomerFENext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	jwtMgr := shared.GetJWTManager()
	require.NotNil(t, jwtMgr)
	sessionSvc := shared.GetSessionService()
	require.NotNil(t, sessionSvc)

	r := gin.New()
	r.GET("/login", handleLoginPage)
	r.GET("/customer/login", handleCustomerLoginPage)

	t.Run("invalid access_token cookie renders login and clears stale cookies", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/login?next=/ui/calendar/", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: "garbage-expired-jwt"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code, "stale token must NOT bounce in a redirect loop")
		cookies := w.Result().Cookies()
		for _, cleared := range []string{"access_token", "auth_token", "session_id", "goatflow_logged_in"} {
			assert.True(t, zzRoundClearedCookie(cookies, cleared), "stale cookie %q must be cleared", cleared)
		}
	})

	t.Run("revoked session JWT cookie renders login and clears stale cookies", func(t *testing.T) {
		tok, err := jwtMgr.GenerateTokenWithLogin("revoked-session-xyz", 1, "root@localhost", "root@localhost", "Agent", false, 1)
		require.NoError(t, err)
		req := httptest.NewRequest(http.MethodGet, "/login?next=/dashboard", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: tok})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code, "killed session JWT must NOT redirect to /dashboard")
		assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "access_token"))
	})

	t.Run("valid active agent session redirects to safe next or dashboard", func(t *testing.T) {
		agentID, agentLogin := createIsolatedAgent(t, "zzloginpg")
		sid, err := sessionSvc.CreateSession(agentID, agentLogin, "User", "203.0.113.110", "test-ua")
		require.NoError(t, err)
		t.Cleanup(func() { _ = sessionSvc.KillSession(sid) })
		tok, err := jwtMgr.GenerateTokenWithLogin(sid, uint(agentID), agentLogin, agentLogin, "Agent", false, 1)
		require.NoError(t, err)

		// Safe next honoured.
		req := httptest.NewRequest(http.MethodGet, "/login?next=/ui/calendar/", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: tok})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/ui/calendar/", w.Header().Get("Location"))

		// External next falls back to /dashboard.
		req = httptest.NewRequest(http.MethodGet, "/login?next=https://evil.example/x", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: tok})
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/dashboard", w.Header().Get("Location"))
	})

	t.Run("CUSTOMER_FE_ONLY preserves safe next and drops unsafe next", func(t *testing.T) {
		t.Setenv("CUSTOMER_FE_ONLY", "true")

		req := httptest.NewRequest(http.MethodGet, "/login?next=/ui/portal/", nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/customer/login?next=%2Fui%2Fportal%2F", w.Header().Get("Location"))

		req = httptest.NewRequest(http.MethodGet, "/login?next=//evil.example", nil)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/customer/login", w.Header().Get("Location"))
	})

	t.Run("customer login page clears lingering agent cookies and redirects active customer to next", func(t *testing.T) {
		custID, custLogin := zzCreateCustomer(t, "zzcustpg", "Pw-123456!")
		// Unauthenticated customer with lingering agent cookie -> clears all agent cookies.
		req := httptest.NewRequest(http.MethodGet, "/customer/login?next=/ui/portal/", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: "old-agent-token"})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
		for _, cleared := range []string{"access_token", "auth_token", "refresh_token", "session_id", "goatflow_logged_in"} {
			assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), cleared), "agent cookie %q must be cleared on customer login page", cleared)
		}

		// Signed-in customer redirects to validated next.
		sid, err := sessionSvc.CreateSession(int(custID), custLogin, "Customer", "203.0.113.111", "test-ua")
		require.NoError(t, err)
		t.Cleanup(func() { _ = sessionSvc.KillSession(sid) })
		tok, err := jwtMgr.GenerateTokenWithLogin(sid, uint(custID), custLogin, custLogin+"@example.test", "Customer", false, 0)
		require.NoError(t, err)

		req = httptest.NewRequest(http.MethodGet, "/customer/login?next=/ui/portal/", nil)
		req.AddCookie(&http.Cookie{Name: "customer_access_token", Value: tok})
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/ui/portal/", w.Header().Get("Location"))
	})
}

// TestAgent2FAVerifyRejectsCustomerSessionAndEnforcesStrictNext verifies a
// customer pending 2FA token cannot be submitted to the agent 2FA verify
// endpoint, and invalid codes/missing inputs are handled cleanly.
func TestAgent2FAVerifyRejectsCustomerSessionAndEnforcesStrictNext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	jwtMgr := shared.GetJWTManager()
	require.NotNil(t, jwtMgr)

	r := gin.New()
	r.POST("/api/auth/2fa/verify", handle2FAVerify(jwtMgr))

	// Customer pending session presented in 2fa_pending cookie MUST be rejected and cleared.
	_, custLogin := zzCreateCustomer(t, "zz2facross", "Pw-123456!")
	custToken, custIP := zzCustomerPendingCookie(t, custLogin)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/2fa/verify", strings.NewReader(`{"code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = custIP + ":5555"
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: custToken})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "2fa_pending"))

	// Missing cookie returns 401.
	req = httptest.NewRequest(http.MethodPost, "/api/auth/2fa/verify", strings.NewReader(`{"code":"123456"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// Valid agent session with empty code returns 400.
	agentID, agentLogin := createIsolatedAgent(t, "zz2faempty")
	agentToken, err := auth.GetTOTPSessionManager().CreateAgentSession(agentID, agentLogin, "203.0.113.112", "ua")
	require.NoError(t, err)
	t.Cleanup(func() { auth.GetTOTPSessionManager().InvalidateSession(agentToken) })
	req = httptest.NewRequest(http.MethodPost, "/api/auth/2fa/verify", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.112:5555"
	req.Header.Set("User-Agent", "ua")
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: agentToken})
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// TestSSOCreateSessionRoleActiveAndCookieHygiene verifies SSO createSession
// derives admin membership from DB group_user, refuses disabled agents, clears
// opposite-role cookies, and handles customer SSO + next redirects.
func TestSSOCreateSessionRoleActiveAndCookieHygiene(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)
	jwtMgr := shared.GetJWTManager()
	require.NotNil(t, jwtMgr)

	// Admin group membership is derived from DB even if models.User.Role is empty/Agent.
	t.Run("derives Admin role from DB group_user", func(t *testing.T) {
		adminID, adminLogin := createIsolatedAgent(t, "zzssoadmin")
		grantAdminGroupMembership(t, adminID)

		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/acs", nil)
		createSession(c, &models.User{ID: uint(adminID), Login: adminLogin, Email: adminLogin, Role: "Agent"}, map[string]any{"method": methodSAML}, "/admin")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/admin", w.Header().Get("Location"))
		cookies := w.Result().Cookies()
		tok := findCookie(cookies, "access_token")
		require.NotNil(t, tok)
		claims, err := jwtMgr.ValidateToken(tok.Value)
		require.NoError(t, err)
		assert.Equal(t, "Admin", claims.Role)
		assert.True(t, claims.IsAdmin)
		assert.True(t, zzRoundClearedCookie(cookies, "goatflow_customer_logged_in"))
		if sid := findCookie(cookies, "session_id"); sid != nil {
			_ = shared.GetSessionService().KillSession(sid.Value)
		}
	})

	// Disabled agent (valid_id != 1) is refused and gets no session cookies.
	t.Run("refuses inactive agent", func(t *testing.T) {
		agentID, agentLogin := createIsolatedAgent(t, "zzssoinact")
		_, err := db.Exec(database.ConvertPlaceholders(`UPDATE users SET valid_id = 2 WHERE id = ?`), agentID)
		require.NoError(t, err)

		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/acs", nil)
		createSession(c, &models.User{ID: uint(agentID), Login: agentLogin, Email: agentLogin, Role: "Agent"}, map[string]any{"method": methodSAML}, "/dashboard")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login?error=auth_failed", w.Header().Get("Location"))
		assert.Nil(t, findCookie(w.Result().Cookies(), "access_token"))
	})

	// Customer SSO clears agent cookies (incl. refresh_token and goatflow_logged_in) and honours safe next.
	t.Run("customer SSO clears agent cookies and honours next", func(t *testing.T) {
		custID, custLogin := zzCreateCustomer(t, "zzssocust", "Pw-123456!")
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/auth/1/callback", nil)
		createSession(c, &models.User{ID: uint(custID), Login: custLogin, Email: custLogin + "@example.test", Role: "Customer"}, map[string]any{"method": methodOIDC}, "/ui/portal/")

		require.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/ui/portal/", w.Header().Get("Location"))
		cookies := w.Result().Cookies()
		for _, cleared := range []string{"access_token", "auth_token", "refresh_token", "session_id", "goatflow_logged_in"} {
			assert.True(t, zzRoundClearedCookie(cookies, cleared), "agent cookie %q must be cleared on customer SSO", cleared)
		}
		assert.NotNil(t, findCookie(cookies, "customer_access_token"))
		zzKillCustomerSession(t, w)
	})
}

// TestOIDCAndSAMLRedirectCallbackEdgeCases covers state consumption on error
// paths and SAML redirect/callback/metadata error gates.
func TestOIDCAndSAMLRedirectCallbackEdgeCases(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/auth/:id/oidc", handleOIDCRedirect)
	r.GET("/auth/:id/callback", handleOIDCCallback)
	r.GET("/auth/:id/saml", handleSAMLRedirect)
	r.POST("/auth/:id/acs", handleSAMLCallback)
	r.GET("/auth/:id/metadata", handleSAMLMetadata)

	// OIDC callback consumes state when provider is missing so it cannot be replayed.
	t.Run("OIDC callback burns state on missing provider", func(t *testing.T) {
		store := auth.NewMemoryStateStore()
		auth.SetStateStore(store)
		t.Cleanup(func() { auth.SetStateStore(auth.NewMemoryStateStore()) })

		// Bind browser cookie.
		wBind := httptest.NewRecorder()
		cBind, _ := gin.CreateTestContext(wBind)
		cBind.Request = httptest.NewRequest(http.MethodGet, "/auth/999999/oidc", nil)
		binding := bindSSOToBrowser(cBind, false)
		bindCookie := wBind.Result().Cookies()
		require.NotEmpty(t, bindCookie)

		require.NoError(t, store.StoreState("burn-me-state", auth.StateData{
			ProviderID:     999999,
			ProviderType:   "oidc",
			BrowserBinding: binding,
			Next:           "/calendar",
		}))

		req := httptest.NewRequest(http.MethodGet, "/auth/999999/callback?code=abc&state=burn-me-state", nil)
		for _, ck := range bindCookie {
			req.AddCookie(ck)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/login?error=provider_not_found", w.Header().Get("Location"))

		_, stillThere := store.GetState("burn-me-state")
		assert.False(t, stillThere, "state must be consumed on provider_not_found")
	})

	// SAML redirect/callback/metadata error paths.
	t.Run("SAML invalid/missing provider and missing POST params", func(t *testing.T) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/notanumber/saml", nil))
		assert.Equal(t, "/login?error=invalid_provider", w.Header().Get("Location"))

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/999999/saml", nil))
		assert.Equal(t, "/login?error=provider_not_found", w.Header().Get("Location"))

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/auth/notanumber/acs", nil))
		assert.Equal(t, "/login?error=missing_provider", w.Header().Get("Location"))

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/auth/999999/acs", nil))
		assert.Equal(t, "/login?error=missing_params", w.Header().Get("Location"))

		form := url.Values{"SAMLResponse": {"dummy"}}
		req := httptest.NewRequest(http.MethodPost, "/auth/999999/acs", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, "/login?error=provider_not_found", w.Header().Get("Location"))

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/notanumber/metadata", nil))
		assert.Equal(t, http.StatusBadRequest, w.Code)

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/999999/metadata", nil))
		assert.Equal(t, http.StatusNotFound, w.Code)
	})
}

// TestCustomerLoginFallbackAndTOTPAdminOverrides verifies getCustomerLogin
// honours customer_login when is_customer=true (routing auth middleware shape),
// and exercises customer TOTP setup/confirm/regenerate/disable + admin overrides.
func TestCustomerLoginFallbackAndTOTPAdminOverrides(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)

	// Regression: is_customer=true with customer_login (no username) must resolve.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Set("is_customer", true)
	c.Set("customer_login", "cust_from_routing@example.test")
	assert.Equal(t, "cust_from_routing@example.test", getCustomerLogin(c))

	// Customer TOTP lifecycle using customer_login context key.
	const custPw = "Cust-TOTP-Round-1!"
	_, custLogin := zzCreateCustomer(t, "zzcusttotp", custPw)
	rCust := gin.New()
	rCust.Use(func(c *gin.Context) {
		c.Set("is_customer", true)
		c.Set("customer_login", custLogin)
		c.Next()
	})
	rCust.GET("/status", handleCustomerTOTPStatus)
	rCust.POST("/setup", handleCustomerTOTPSetup)
	rCust.POST("/confirm", handleCustomerTOTPConfirm)
	rCust.POST("/recovery", handleCustomerRecoveryCodesRegenerate)
	rCust.POST("/disable", handleCustomerTOTPDisable)

	// Status initially disabled.
	w = httptest.NewRecorder()
	rCust.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/status", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"enabled":false`)

	// Setup -> Confirm -> Regenerate -> Disable.
	w = httptest.NewRecorder()
	rCust.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/setup", fmt.Sprintf(`{"password":%q}`, custPw)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var setupResp struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &setupResp))
	require.NotEmpty(t, setupResp.Secret)

	code := zzCustomerTOTPCode(t, setupResp.Secret)
	w = httptest.NewRecorder()
	rCust.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/confirm", fmt.Sprintf(`{"password":%q,"code":%q}`, custPw, code)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Second setup while already enabled returns 400.
	w = httptest.NewRecorder()
	rCust.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/setup", fmt.Sprintf(`{"password":%q}`, custPw)))
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Regenerate recovery codes returns new codes.
	w = httptest.NewRecorder()
	rCust.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/recovery", fmt.Sprintf(`{"password":%q}`, custPw)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"recovery_codes"`)

	// Admin 2FA override disables customer 2FA and removes passkeys.
	zzInsertCredential(t, service.WebAuthnUserTypeCustomer, custLogin, "Cust Key")
	adminID, _ := createIsolatedAgent(t, "zzadminovr")
	grantAdminGroupMembership(t, adminID)
	rAdmin := gin.New()
	rAdmin.Use(func(c *gin.Context) {
		c.Set("user_id", uint(adminID))
		c.Set("user_role", "Admin")
		c.Next()
	})
	rAdmin.POST("/admin/users/:id/2fa/override", handleAdmin2FAOverride)
	rAdmin.POST("/admin/customers/:login/2fa/override", handleAdminCustomer2FAOverride)

	w = httptest.NewRecorder()
	rAdmin.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/admin/customers/"+custLogin+"/2fa/override", `{"reason":"lost device"}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, service.NewTOTPService(db, "GoatFlow").IsEnabledForCustomer(custLogin))
	assert.Equal(t, 0, countRows(t, db, `SELECT COUNT(*) FROM gk_webauthn_credential WHERE user_type = ? AND user_key = ?`, service.WebAuthnUserTypeCustomer, custLogin))

	// Override again when already disabled -> 400.
	w = httptest.NewRecorder()
	rAdmin.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/admin/customers/"+custLogin+"/2fa/override", `{"reason":"repeat"}`))
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Admin agent 2FA override: enable passkey on target agent, then override.
	targetID, _ := createIsolatedAgent(t, "zzagentovr")
	zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(targetID), "Agent Key")
	w = httptest.NewRecorder()
	rAdmin.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, fmt.Sprintf("/admin/users/%d/2fa/override", targetID), `{"reason":"key lost"}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, countRows(t, db, `SELECT COUNT(*) FROM gk_webauthn_credential WHERE user_type = ? AND user_key = ?`, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(targetID)))
}

// TestWebAuthnHandlersEdgeCasesAndRegressions covers the remaining uncovered
// branches and bug fixes in webauthn_handlers.go:
//   - stale passkey_next cookie cleared when begin has empty/unsafe next
//   - renameWebAuthnCredential returns 500 (not panic) when NewWebAuthnService fails
//   - handleWebAuthnLoginFinish & handleCustomerWebAuthnLoginFinish rate-limit
//     blocklist + attempt exhaustion clears pending & passkey_next cookies
//   - passwordless passkey begin/finish (agent & customer)
//   - registration finish failure paths, respondPasskeyRegistered recovery codes,
//     last-passkey deletion clearing recovery codes, and inactive account refusals.
func TestWebAuthnHandlersEdgeCasesAndRegressions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := isolatedDB(t)

	// Bug 15 regression: stale passkey_next cookie is cleared when begin has empty or unsafe ?next=.
	t.Run("storePasskeyNext clears stale cookie on empty or unsafe next", func(t *testing.T) {
		for _, target := range []string{"/begin", "/begin?next=https://evil.example/x"} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, target, nil)
			c.Request.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/stale-dest"})
			storePasskeyNext(c)
			assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "passkey_next"), "stale passkey_next must be cleared for %s", target)
		}
	})

	// Bug 16 regression: renameWebAuthnCredential returns 500 instead of panicking when NewWebAuthnService fails.
	t.Run("renameWebAuthnCredential handles NewWebAuthnService error without panic", func(t *testing.T) {
		agentID, _ := createIsolatedAgent(t, "zzwarename500")
		credID := zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(agentID), "Key")
		// Invalid RP ID containing control characters triggers webauthn.New error.
		t.Setenv("GOATFLOW_WEBAUTHN_RP_ID", "bad\x7fhost")

		r := zzAgentWebAuthnRouter(t, agentID)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, fmt.Sprintf("/2fa/webauthn/credentials/%d/rename", credID), `{"name":"New"}`))
		require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), "unavailable")
	})

	// Bug 17 regression: agent & customer WebAuthn 2FA finish enforce rate limit
	// and clear pending + passkey_next cookies when attempts are exhausted.
	t.Run("agent WebAuthn 2FA finish enforces lockout and clears cookies on exhaustion", func(t *testing.T) {
		agentID, agentLogin := createIsolatedAgent(t, "zzwa2falock")
		zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(agentID), "Key")
		r := zzAgentWebAuthnRouter(t, agentID)

		const ip = "203.0.113.120"
		token, err := auth.GetTOTPSessionManager().CreateAgentSession(agentID, agentLogin, ip, "ua-lock")
		require.NoError(t, err)
		t.Cleanup(func() { auth.GetTOTPSessionManager().InvalidateSession(token) })

		// Exhaust pending session attempts with invalid WebAuthn assertion payloads.
		var lastW *httptest.ResponseRecorder
		for range 6 {
			req := httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/finish", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "ua-lock")
			req.RemoteAddr = ip + ":4444"
			req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token})
			req.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/ui/calendar/"})
			lastW = httptest.NewRecorder()
			r.ServeHTTP(lastW, req)
			if zzRoundClearedCookie(lastW.Result().Cookies(), "2fa_pending") {
				break
			}
		}
		require.NotNil(t, lastW)
		assert.Equal(t, http.StatusUnauthorized, lastW.Code)
		assert.True(t, zzRoundClearedCookie(lastW.Result().Cookies(), "2fa_pending"), "2fa_pending must be cleared on attempt exhaustion")
		assert.True(t, zzRoundClearedCookie(lastW.Result().Cookies(), "passkey_next"), "passkey_next must be cleared on attempt exhaustion")
		assert.Nil(t, auth.GetTOTPSessionManager().ValidateAndGetSession(token, ip, "ua-lock"), "pending session must be invalidated")

		// A fresh pending session from the same rate-limited IP/user must be blocked (429).
		limiterKey := twoFactorLimiterKey(false, agentLogin)
		for range 10 {
			auth.DefaultLoginRateLimiter.RecordFailure(ip, limiterKey)
		}
		t.Cleanup(func() { auth.DefaultLoginRateLimiter.RecordSuccess(ip, limiterKey) })

		token2, err := auth.GetTOTPSessionManager().CreateAgentSession(agentID, agentLogin, ip, "ua-lock")
		require.NoError(t, err)
		t.Cleanup(func() { auth.GetTOTPSessionManager().InvalidateSession(token2) })
		req := httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/finish", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "ua-lock")
		req.RemoteAddr = ip + ":4444"
		req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token2})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	})

	t.Run("customer WebAuthn 2FA begin and finish gates and exhaustion", func(t *testing.T) {
		_, custLogin := zzCreateCustomer(t, "zzwacust2fa", "Pw-123456!")
		zzInsertCredential(t, service.WebAuthnUserTypeCustomer, custLogin, "Cust Key")

		r := gin.New()
		r.POST("/customer/2fa/webauthn/begin", handleCustomerWebAuthnLoginBegin)
		r.POST("/customer/2fa/webauthn/finish", handleCustomerWebAuthnLoginFinish)

		// Missing cookie on begin & finish -> 401.
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/customer/2fa/webauthn/begin", nil))
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/customer/2fa/webauthn/finish", nil))
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		// Valid customer pending session: begin returns options and stashes ?next=.
		const ip = "203.0.113.121"
		token, err := auth.GetTOTPSessionManager().CreateCustomerSession(custLogin, ip, "ua-c")
		require.NoError(t, err)
		t.Cleanup(func() { auth.GetTOTPSessionManager().InvalidateSession(token) })

		req := httptest.NewRequest(http.MethodPost, "/customer/2fa/webauthn/begin?next=/ui/portal/", nil)
		req.Header.Set("User-Agent", "ua-c")
		req.RemoteAddr = ip + ":4444"
		req.AddCookie(&http.Cookie{Name: "customer_2fa_pending", Value: token})
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		ck := findCookie(w.Result().Cookies(), "passkey_next")
		require.NotNil(t, ck)
		assert.Equal(t, "/ui/portal/", ck.Value)

		// Exhausting finish attempts clears customer_2fa_pending and passkey_next.
		var lastW *httptest.ResponseRecorder
		for range 6 {
			req = httptest.NewRequest(http.MethodPost, "/customer/2fa/webauthn/finish", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "ua-c")
			req.RemoteAddr = ip + ":4444"
			req.AddCookie(&http.Cookie{Name: "customer_2fa_pending", Value: token})
			req.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/ui/portal/"})
			lastW = httptest.NewRecorder()
			r.ServeHTTP(lastW, req)
			if zzRoundClearedCookie(lastW.Result().Cookies(), "customer_2fa_pending") {
				break
			}
		}
		require.NotNil(t, lastW)
		assert.Equal(t, http.StatusUnauthorized, lastW.Code)
		assert.True(t, zzRoundClearedCookie(lastW.Result().Cookies(), "customer_2fa_pending"))
		assert.True(t, zzRoundClearedCookie(lastW.Result().Cookies(), "passkey_next"))
	})

	// Passwordless passkey login begin + finish (agent & customer).
	t.Run("passkey login begin and finish error/cookie flows", func(t *testing.T) {
		r := gin.New()
		r.POST("/passkey/begin", handlePasskeyLoginBegin)
		r.POST("/passkey/finish", handlePasskeyLoginFinish)
		r.POST("/customer/passkey/begin", handleCustomerPasskeyLoginBegin)
		r.POST("/customer/passkey/finish", handleCustomerPasskeyLoginFinish)

		// Agent passkey begin sets pending cookie + passkey_next.
		req := httptest.NewRequest(http.MethodPost, "/passkey/begin?next=/tickets", nil)
		req.RemoteAddr = "203.0.113.122:4444"
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		pending := findCookie(w.Result().Cookies(), "passkey_login_pending")
		require.NotNil(t, pending)
		assert.NotEmpty(t, pending.Value)
		nextCk := findCookie(w.Result().Cookies(), "passkey_next")
		require.NotNil(t, nextCk)
		assert.Equal(t, "/tickets", nextCk.Value)

		// Agent passkey finish without cookie -> 401.
		req = httptest.NewRequest(http.MethodPost, "/passkey/finish", strings.NewReader(`{}`))
		req.RemoteAddr = "203.0.113.123:4444"
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		// Agent passkey finish with bad assertion -> 401 and clears pending cookie.
		req = httptest.NewRequest(http.MethodPost, "/passkey/finish", strings.NewReader(`{}`))
		req.RemoteAddr = "203.0.113.122:4444"
		req.AddCookie(pending)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "passkey_login_pending"))

		// Customer passkey begin + finish without cookie.
		req = httptest.NewRequest(http.MethodPost, "/customer/passkey/begin?next=/ui/portal/", nil)
		req.RemoteAddr = "203.0.113.124:4444"
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.NotNil(t, findCookie(w.Result().Cookies(), "customer_passkey_login_pending"))

		req = httptest.NewRequest(http.MethodPost, "/customer/passkey/finish", strings.NewReader(`{}`))
		req.RemoteAddr = "203.0.113.125:4444"
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	// Registration finish gates (unauthorized and invalid attestation).
	t.Run("register finish gates for agent and customer", func(t *testing.T) {
		rNoAuth := gin.New()
		rNoAuth.POST("/agent/finish", handleWebAuthnRegisterFinish)
		rNoAuth.POST("/cust/finish", handleCustomerWebAuthnRegisterFinish)
		w := httptest.NewRecorder()
		rNoAuth.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/agent/finish", nil))
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		w = httptest.NewRecorder()
		rNoAuth.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/cust/finish", nil))
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		agentID, _ := createIsolatedAgent(t, "zzwaregfin")
		rAgent := zzAgentWebAuthnRouter(t, agentID)
		w = httptest.NewRecorder()
		rAgent.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/2fa/webauthn/register/finish?name=MyKey", `{}`))
		assert.Equal(t, http.StatusBadRequest, w.Code)

		_, custLogin := zzCreateCustomer(t, "zzwacustfin", "Pw-123456!")
		rCust := gin.New()
		rCust.Use(func(c *gin.Context) {
			c.Set("is_customer", true)
			c.Set("customer_login", custLogin)
			c.Next()
		})
		rCust.POST("/finish", handleCustomerWebAuthnRegisterFinish)
		w = httptest.NewRecorder()
		rCust.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/finish?name=CustKey", `{}`))
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	// activeAgentPasskeySession & activeCustomerPasskeySession + completeSecondFactorLogin
	// with passkey_next cookie and inactive-account refusal.
	t.Run("passkey session activation and completion with next + inactive refusal", func(t *testing.T) {
		agentID, agentLogin := createIsolatedAgent(t, "zzwaactive")
		_, custLogin := zzCreateCustomer(t, "zzwacustact", "Pw-123456!")

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = "203.0.113.126:4000"

		sess, err := activeAgentPasskeySession(db, fmt.Sprint(agentID), c)
		require.NoError(t, err)
		assert.Equal(t, agentID, sess.UserID)
		assert.Equal(t, agentLogin, sess.Username)

		_, err = activeAgentPasskeySession(db, "not-an-id", c)
		require.Error(t, err)

		custSess, err := activeCustomerPasskeySession(db, custLogin, c)
		require.NoError(t, err)
		assert.True(t, custSess.IsCustomer)
		assert.Equal(t, custLogin, custSess.UserLogin)

		// completeAgentSecondFactorLogin honours passkey_next cookie and clears it.
		w := httptest.NewRecorder()
		c2, _ := gin.CreateTestContext(w)
		c2.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c2.Request.RemoteAddr = "203.0.113.126:4001"
		c2.Request.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/ui/calendar/"})
		completeAgentSecondFactorLogin(c2, db, sess, true)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "/ui/calendar/", body["redirect"])
		assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "passkey_next"))
		if sid := findCookie(w.Result().Cookies(), "session_id"); sid != nil {
			_ = shared.GetSessionService().KillSession(sid.Value)
		}

		// completeCustomerSecondFactorLogin honours passkey_next cookie and clears it.
		w = httptest.NewRecorder()
		c3, _ := gin.CreateTestContext(w)
		c3.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c3.Request.RemoteAddr = "203.0.113.126:4002"
		c3.Request.AddCookie(&http.Cookie{Name: "passkey_next", Value: "/ui/portal/"})
		completeCustomerSecondFactorLogin(c3, db, custSess, true)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		body = nil
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, "/ui/portal/", body["redirect"])
		assert.True(t, zzRoundClearedCookie(w.Result().Cookies(), "passkey_next"))
		zzKillCustomerSession(t, w)

		// Deactivating both accounts causes active*PasskeySession and complete*Login to refuse with 401.
		_, err = db.Exec(database.ConvertPlaceholders(`UPDATE users SET valid_id = 2 WHERE id = ?`), agentID)
		require.NoError(t, err)
		_, err = db.Exec(database.ConvertPlaceholders(`UPDATE customer_user SET valid_id = 2 WHERE login = ?`), custLogin)
		require.NoError(t, err)

		_, err = activeAgentPasskeySession(db, fmt.Sprint(agentID), c)
		require.Error(t, err)
		_, err = activeCustomerPasskeySession(db, custLogin, c)
		require.Error(t, err)

		w = httptest.NewRecorder()
		c4, _ := gin.CreateTestContext(w)
		c4.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		completeAgentSecondFactorLogin(c4, db, sess, false)
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		w = httptest.NewRecorder()
		c5, _ := gin.CreateTestContext(w)
		c5.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		completeCustomerSecondFactorLogin(c5, db, custSess, false)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	// respondPasskeyRegistered issues recovery codes once, and removing last passkey clears them.
	t.Run("respondPasskeyRegistered issues recovery codes and last delete clears them", func(t *testing.T) {
		const pw = "Agent-Recov-1!"
		agentID, _ := createHashedAgent(t, "zzwarecov", pw)
		credID := zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(agentID), "First Key")

		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/register/finish", nil)
		now := time.Now()
		respondPasskeyRegistered(c, db, agentMFAAccount(agentID), &service.WebAuthnCredentialRecord{
			ID: credID, Name: "First Key", CredentialID: "cid", LastUsedAt: &now,
		})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		codes, _ := resp["recovery_codes"].([]any)
		assert.NotEmpty(t, codes, "first passkey registration must issue recovery codes")

		// Deleting the sole passkey clears recovery codes as well.
		r := zzAgentWebAuthnRouter(t, agentID)
		w = httptest.NewRecorder()
		r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, fmt.Sprintf("/2fa/webauthn/credentials/%d/delete", credID), fmt.Sprintf(`{"password":%q}`, pw)))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, 0, service.NewTOTPService(db, "GoatFlow").GetRemainingRecoveryCodes(agentID))
	})
}
