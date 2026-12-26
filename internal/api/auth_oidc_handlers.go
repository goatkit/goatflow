package api

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/httpcookie"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/repository"
)

func handleOIDCRedirect(c *gin.Context) {
	idStr := c.Param("id")
	if idStr == "" {
		c.AbortWithStatus(http.StatusBadRequest)
		return
	}
	providerID, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil || providerID == 0 {
		c.Redirect(http.StatusFound, "/login?error=invalid_provider")
		return
	}

	db, err := database.GetDB()
	if err != nil || db == nil {
		log.Printf("OIDC redirect: database unavailable: %v", err)
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	provider, err := repo.GetProvider(uint(providerID))
	if err != nil {
		c.Redirect(http.StatusFound, "/login?error=provider_not_found")
		return
	}

	if !provider.Enabled {
		c.Redirect(http.StatusFound, "/login?error=provider_disabled")
		return
	}

	state := generateState()
	codeVerifier := generateCodeVerifier()

	stateStore := auth.GetStateStore()
	if stateStore == nil {
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}
	entry := auth.StateData{
		ProviderID:     uint(providerID),
		ProviderType:   provider.ProviderType,
		CodeVerifier:   codeVerifier,
		BrowserBinding: bindSSOToBrowser(c, false),
		Next:           middleware.SafeNextPath(c.Query("next")),
	}
	if err := stateStore.StoreState(state, entry); err != nil {
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}

	// Build provider config from DB
	redirectURL := shared.BuildRedirectURL(c, "/auth/"+idStr+"/callback")
	cfg := &auth.OidcConfig{
		DiscoveryURL:  provider.DiscoveryURL,
		ClientID:      provider.ClientID,
		ClientSecret:  provider.ClientSecret,
		RedirectURL:   redirectURL,
		Scopes:        provider.Scopes,
		ClaimEmail:    provider.UserClaimEmail,
		ClaimName:     provider.UserClaimName,
		ClaimGroups:   provider.UserClaimGroups,
		AutoProvision: provider.AutoProvision,
	}

	prov := auth.NewOidcProvider(cfg, auth.ProviderDependencies{
		OIDCClient: auth.GetOIDCClient(),
		StateStore: stateStore,
	})

	authURL, err := prov.StartAuthFlow(c.Request.Context(), state, codeVerifier)
	if err != nil {
		stateStore.ConsumeState(state)
		log.Printf("OIDC StartAuthFlow failed for provider %d: %v", providerID, err)
		c.Redirect(http.StatusFound, "/login?error=auth_failed")
		return
	}

	c.Redirect(http.StatusFound, authURL)
}

// handleOIDCCallback processes the callback from the OIDC/OAuth2 provider.
func handleOIDCCallback(c *gin.Context) {
	code := c.Query("code")
	state := c.Query("state")
	if code == "" || state == "" {
		c.Redirect(http.StatusFound, "/login?error=missing_params")
		return
	}

	stateStore := auth.GetStateStore()
	if stateStore == nil {
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}

	// Peek at state to get provider ID — CompleteAuthFlow will consume it.
	// The state must come back from the browser that started the login; a
	// mismatch burns the state so the captured callback URL cannot be retried.
	entry, ok := stateStore.GetState(state)
	if !ok || !ssoBrowserMatches(c, entry.BrowserBinding) {
		stateStore.ConsumeState(state)
		recordLoginFailure(c, "", audit.OutcomeFailure, map[string]any{"method": methodOIDC, "reason": "invalid_state"})
		c.Redirect(http.StatusFound, "/login?error=invalid_state")
		return
	}
	providerID, providerType := entry.ProviderID, entry.ProviderType
	nextPath := middleware.SafeNextPath(entry.Next)

	// Validate provider exists in DB
	db, err := database.GetDB()
	if err != nil || db == nil {
		log.Printf("OIDC callback: database unavailable: %v", err)
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}

	repo := repository.NewIdentityProviderRepository(db)
	provider, err := repo.GetProvider(uint(providerID))
	if err != nil {
		stateStore.ConsumeState(state)
		c.Redirect(http.StatusFound, "/login?error=provider_not_found")
		return
	}

	if !provider.Enabled {
		stateStore.ConsumeState(state)
		c.Redirect(http.StatusFound, "/login?error=provider_disabled")
		return
	}

	// Verify provider type matches
	if providerType != provider.ProviderType {
		stateStore.ConsumeState(state)
		c.Redirect(http.StatusFound, "/login?error=provider_mismatch")
		return
	}

	// Build provider config from DB — must include same RedirectURL used in redirect
	callbackRedirectURL := shared.BuildRedirectURL(c, "/auth/"+strconv.FormatUint(uint64(providerID), 10)+"/callback")
	cfg := &auth.OidcConfig{
		DiscoveryURL:  provider.DiscoveryURL,
		ClientID:      provider.ClientID,
		ClientSecret:  provider.ClientSecret,
		RedirectURL:   callbackRedirectURL,
		Scopes:        provider.Scopes,
		ClaimEmail:    provider.UserClaimEmail,
		ClaimName:     provider.UserClaimName,
		ClaimGroups:   provider.UserClaimGroups,
		AutoProvision: provider.AutoProvision,
		UserTable:     provider.UserTable,
	}

	prov := auth.NewOidcProvider(cfg, auth.ProviderDependencies{
		DB:         db,
		UserRepo:   repository.NewUserRepository(db),
		OIDCClient: auth.GetOIDCClient(),
		StateStore: stateStore,
	})

	user, err := prov.CompleteAuthFlow(c.Request.Context(), code, state)
	if err != nil {
		log.Printf("OIDC CompleteAuthFlow failed for provider %d: %v", providerID, err)
		recordLoginFailure(c, "", audit.OutcomeFailure, ssoLoginDetails(methodOIDC, provider, "idp_rejected"))
		c.Redirect(http.StatusFound, "/login?error=auth_failed")
		return
	}

	mfaRequired, err := needs2FAForUser(user)
	if err != nil {
		log.Printf("OIDC login: second-factor status for user %d unavailable: %v", user.ID, err)
		c.Redirect(http.StatusFound, "/login?error=server_error")
		return
	}
	if mfaRequired {
		redirect2FAStep(c, user, nextPath)
		return
	}

	createSession(c, user, ssoLoginDetails(methodOIDC, provider, ""), nextPath)
}

func generateState() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func generateCodeVerifier() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// needs2FA reports whether an SSO-authenticated agent must still pass the
// second factor, using the same TOTP/passkey status as the password login.
// Lookup failures are returned so callers refuse the login (fail closed).
func needs2FA(userID uint) (bool, error) {
	return needs2FAForUser(&models.User{ID: userID, Role: "Agent"})
}

func needs2FAForUser(user *models.User) (bool, error) {
	if user == nil {
		return false, fmt.Errorf("missing user")
	}
	db, err := database.GetDB()
	if err != nil {
		return false, err
	}
	if strings.EqualFold(user.Role, "customer") {
		login := user.Login
		if login == "" {
			login = user.Email
		}
		status, err := customerMFAStatus(db, login)
		if err != nil {
			return false, err
		}
		return status.Enabled(), nil
	}
	status, err := agentMFAStatus(db, int(user.ID))
	if err != nil {
		return false, err
	}
	return status.Enabled(), nil
}

// redirect2FAStep sends the user to the second-factor page after an SSO
// sign-in, carrying the validated post-login destination through.
func redirect2FAStep(c *gin.Context, user *models.User, nextPath string) {
	nextPath = middleware.SafeNextPath(nextPath)
	sessionMgr := auth.GetTOTPSessionManager()
	isCustomer := strings.EqualFold(user.Role, "customer")
	if sessionMgr != nil {
		var token string
		var err error
		if isCustomer {
			login := user.Login
			if login == "" {
				login = user.Email
			}
			token, err = sessionMgr.CreateCustomerSession(login, c.ClientIP(), c.Request.UserAgent())
		} else {
			token, err = sessionMgr.CreateAgentSession(int(user.ID), user.Login, c.ClientIP(), c.Request.UserAgent())
		}
		if err != nil {
			if isCustomer {
				c.Redirect(http.StatusFound, "/customer/login?error=session_error")
			} else {
				c.Redirect(http.StatusFound, "/login?error=session_error")
			}
			return
		}
		if isCustomer {
			httpcookie.SetAuth(c, "customer_2fa_pending", token, 300)
		} else {
			httpcookie.SetAuth(c, "2fa_pending", token, 300)
		}
	}
	target := "/login/2fa"
	if isCustomer {
		target = "/customer/login/2fa"
	}
	if nextPath != "" {
		target += "?next=" + url.QueryEscape(nextPath)
	}
	c.Redirect(http.StatusFound, target)
}

// createSession completes an SSO (OIDC, SAML) login: it creates the sessions
// row, so the login is listed and killable under /admin/sessions like a
// password login, issues the token bound to it and records the sign-in.
func createSession(c *gin.Context, user *models.User, details map[string]any, nextPath string) {
	// Only same-origin absolute paths are honoured as post-login targets.
	nextPath = middleware.SafeNextPath(nextPath)
	jwtMgr := shared.GetJWTManager()
	isCustomer := strings.EqualFold(user.Role, "customer")
	errLoginTarget := "/login?error=server_error"
	if isCustomer {
		errLoginTarget = "/customer/login?error=server_error"
	}
	if jwtMgr == nil {
		c.Redirect(http.StatusFound, errLoginTarget)
		return
	}

	sessionUserType := "User"
	role := "Customer"
	isAdmin := false
	if isCustomer {
		sessionUserType = "Customer"
	} else {
		var err error
		role, isAdmin, err = resolveUserRole(user.ID)
		if errors.Is(err, errUserNotActive) {
			c.Redirect(http.StatusFound, "/login?error=auth_failed")
			return
		}
		if err != nil {
			log.Printf("sso login: %v", err)
			c.Redirect(http.StatusFound, errLoginTarget)
			return
		}
	}

	sessionID, err := newLoginSession(c, int(user.ID), user.Login, sessionUserType) // #nosec G115 -- users.id fits int
	if err != nil {
		log.Printf("sso login: create session for %s: %v", user.Login, err)
		c.Redirect(http.StatusFound, errLoginTarget)
		return
	}
	token, err := jwtMgr.GenerateTokenWithLogin(sessionID, user.ID, user.Login, user.Email, role, isAdmin, 0)
	if err != nil {
		c.Redirect(http.StatusFound, errLoginTarget)
		return
	}

	sessionTimeout := 86400
	if isCustomer {
		httpcookie.SetAuth(c, "access_token", "", -1)
		httpcookie.SetAuth(c, "auth_token", "", -1)
		httpcookie.SetAuth(c, "refresh_token", "", -1)
		httpcookie.SetAuth(c, "session_id", "", -1)
		httpcookie.SetAuthState(c, "goatflow_logged_in", "", -1)
		httpcookie.SetAuth(c, "customer_access_token", token, sessionTimeout)
		httpcookie.SetAuth(c, "customer_auth_token", token, sessionTimeout)
		httpcookie.SetAuth(c, "customer_session_id", sessionID, sessionTimeout)
		httpcookie.SetAuthState(c, "goatflow_customer_logged_in", "1", sessionTimeout)
		recordLogin(c, user, details)
		target := "/customer"
		if nextPath != "" {
			target = nextPath
		}
		c.Redirect(http.StatusFound, target)
		return
	}

	httpcookie.SetAuth(c, "customer_access_token", "", -1)
	httpcookie.SetAuth(c, "customer_auth_token", "", -1)
	httpcookie.SetAuth(c, "customer_session_id", "", -1)
	httpcookie.SetAuthState(c, "goatflow_customer_logged_in", "", -1)
	httpcookie.SetAuth(c, "access_token", token, sessionTimeout)
	httpcookie.SetAuth(c, "auth_token", token, sessionTimeout)
	httpcookie.SetAuth(c, "session_id", sessionID, sessionTimeout)
	httpcookie.SetAuthState(c, "goatflow_logged_in", "1", sessionTimeout)
	recordLogin(c, user, details)
	target := agentLandingRedirect(user.ID)
	if nextPath != "" {
		target = nextPath
	}
	c.Redirect(http.StatusFound, target)
}

// ssoLoginDetails are the audit details of an SSO sign-in through provider;
// reason is set for a refused one.
func ssoLoginDetails(method string, provider *models.IdentityProvider, reason string) map[string]any {
	d := map[string]any{"method": method, "provider": provider.Name, "provider_id": provider.ID}
	if reason != "" {
		d["reason"] = reason
	}
	return d
}
