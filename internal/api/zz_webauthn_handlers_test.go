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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

// Functional tests for the WebAuthn/passkey handler flows: enrolment gates,
// credential list/rename/delete with their DB effects, the second-step login
// gates, the passkey sign-in completion handlers, and the ticket-detail JSON
// plus legacy redirect routes.

// zzInsertCredential adds a gk_webauthn_credential row owned by the test.
func zzInsertCredential(t *testing.T, userType, userKey, name string) int64 {
	t.Helper()
	db := isolatedDB(t)
	credID := fmt.Sprintf("zzcred_%s_%d", userKey, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO gk_webauthn_credential (user_type, user_key, credential_id, credential_json, name,
			sign_count, created_at, updated_at)
		VALUES (?, ?, ?, '{}', ?, 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP) RETURNING id`),
		userType, userKey, credID, name)
	require.NoError(t, err)
	credID64 := int64(id)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_webauthn_credential WHERE id = ?`), credID64)
	})
	return credID64
}

func zzJSONRequest(t *testing.T, method, path, body string) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.50:4000"
	return req
}

func zzAgentWebAuthnRouter(t *testing.T, userID int) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(userID))
		c.Set("username", fmt.Sprintf("agent%d", userID))
		c.Next()
	})
	r.POST("/2fa/webauthn/register/begin", handleWebAuthnRegisterBegin)
	r.POST("/2fa/webauthn/register/finish", handleWebAuthnRegisterFinish)
	r.GET("/2fa/webauthn/credentials", handleWebAuthnCredentials)
	r.POST("/2fa/webauthn/credentials/:id/rename", handleWebAuthnCredentialRename)
	r.POST("/2fa/webauthn/credentials/:id/delete", handleWebAuthnCredentialDelete)
	r.POST("/2fa/webauthn/login/begin", handleWebAuthnLoginBegin)
	r.POST("/2fa/webauthn/login/finish", handleWebAuthnLoginFinish)
	return r
}

func TestWebAuthnRegisterBeginGates(t *testing.T) {
	const password = "Agent-Pw-WebAuthn-1!"
	userID, login := createHashedAgent(t, "zzwareg", password)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(userID))
		c.Next()
	})
	r.POST("/register/begin", handleWebAuthnRegisterBegin)

	// Missing password.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", `{}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Wrong password.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", `{"password":"wrong"}`))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// Correct password: registration options come back.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", fmt.Sprintf(`{"password":"%s"}`, password)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Success bool           `json:"success"`
		Options map[string]any `json:"options"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.Contains(t, body.Options, "publicKey")

	// Unauthenticated callers are refused.
	rNoAuth := gin.New()
	rNoAuth.POST("/register/begin", handleWebAuthnRegisterBegin)
	w = httptest.NewRecorder()
	rNoAuth.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", `{"password":"x"}`))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	_ = login
}

func TestWebAuthnCredentialListRenameDelete(t *testing.T) {
	const password = "Agent-Pw-WebAuthn-2!"
	userID, _ := createHashedAgent(t, "zzwacred", password)
	userKey := service.AgentWebAuthnUserKey(userID)
	cred1 := zzInsertCredential(t, service.WebAuthnUserTypeAgent, userKey, "Yubikey one")
	zzInsertCredential(t, service.WebAuthnUserTypeAgent, userKey, "Yubikey two")

	r := zzAgentWebAuthnRouter(t, userID)

	// Unauthenticated list.
	rNoAuth := gin.New()
	rNoAuth.GET("/credentials", handleWebAuthnCredentials)
	w := httptest.NewRecorder()
	rNoAuth.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/credentials", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// List shows both credentials with the public shape only.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/2fa/webauthn/credentials", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct {
		Success     bool             `json:"success"`
		Credentials []map[string]any `json:"credentials"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.True(t, list.Success)
	require.Len(t, list.Credentials, 2)
	names := []string{}
	for _, cred := range list.Credentials {
		names = append(names, fmt.Sprint(cred["name"]))
		assert.NotContains(t, cred, "credential_json")
		assert.Contains(t, cred, "registered_host")
		assert.Contains(t, cred, "usable_here")
	}
	assert.Contains(t, names, "Yubikey one")
	assert.Contains(t, names, "Yubikey two")

	// Rename: missing name, invalid id, unknown id, then success.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/2fa/webauthn/credentials/%d/rename", cred1), `{}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/2fa/webauthn/credentials/notanumber/rename", `{"name":"x"}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/2fa/webauthn/credentials/999999/rename", `{"name":"x"}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/2fa/webauthn/credentials/%d/rename", cred1), `{"name":"Renamed key"}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var savedName string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT name FROM gk_webauthn_credential WHERE id = ?`), cred1).Scan(&savedName))
	assert.Equal(t, "Renamed key", savedName)

	// Delete: missing password, wrong password, unknown id, then success.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/2fa/webauthn/credentials/%d/delete", cred1), `{}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/2fa/webauthn/credentials/%d/delete", cred1), `{"password":"wrong"}`))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/2fa/webauthn/credentials/999999/delete",
		fmt.Sprintf(`{"password":"%s"}`, password)))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/2fa/webauthn/credentials/%d/delete", cred1), fmt.Sprintf(`{"password":"%s"}`, password)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, countRows(t, isolatedDB(t),
		`SELECT COUNT(*) FROM gk_webauthn_credential WHERE id = ?`, cred1))
	// The other credential of the same account is untouched.
	assert.Equal(t, 1, countRows(t, isolatedDB(t),
		`SELECT COUNT(*) FROM gk_webauthn_credential WHERE user_type = ? AND user_key = ?`,
		service.WebAuthnUserTypeAgent, userKey))
}

func TestWebAuthnSecondStepLoginGates(t *testing.T) {
	userID, login := createIsolatedAgent(t, "zzwalogin")
	r := zzAgentWebAuthnRouter(t, userID)

	// No pending session.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/begin", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	// Garbage token: refused, cookie cleared.
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/begin", nil)
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: "not-a-token"})
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	ck := findCookie(w.Result().Cookies(), "2fa_pending")
	require.NotNil(t, ck)
	assert.Negative(t, ck.MaxAge)

	// The account needs at least one passkey for a login ceremony to start.
	zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID), "Login key")

	// Valid agent pending session: login options for the session's user.
	token, err := auth.GetTOTPSessionManager().CreateAgentSession(userID, login, "198.51.100.7", "zz-test-agent")
	require.NoError(t, err)
	defer auth.GetTOTPSessionManager().InvalidateSession(token)
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/begin", nil)
	req.RemoteAddr = "198.51.100.7:5555"
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token})
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Success bool           `json:"success"`
		Options map[string]any `json:"options"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.Contains(t, body.Options, "publicKey")

	// Finish without the pending cookie.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/finish", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestWebAuthnSecondStepLoginBeginCarriesNext(t *testing.T) {
	userID, login := createIsolatedAgent(t, "zzwaloginnext")
	r := zzAgentWebAuthnRouter(t, userID)
	zzInsertCredential(t, service.WebAuthnUserTypeAgent, service.AgentWebAuthnUserKey(userID), "Login key")

	token, err := auth.GetTOTPSessionManager().CreateAgentSession(userID, login, "198.51.100.8", "zz-test-agent")
	require.NoError(t, err)
	defer auth.GetTOTPSessionManager().InvalidateSession(token)

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/begin?next=/calendar", nil)
	req.RemoteAddr = "198.51.100.8:5555"
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token})
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	next := findCookie(w.Result().Cookies(), "passkey_next")
	require.NotNil(t, next, "passkey_next cookie was not set")
	assert.Equal(t, "/calendar", next.Value)
	assert.True(t, next.HttpOnly)
	assert.Equal(t, 300, next.MaxAge)

	// External targets are never stashed.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/2fa/webauthn/login/begin?next=https://evil.example/x", nil)
	req.RemoteAddr = "198.51.100.8:5555"
	req.AddCookie(&http.Cookie{Name: "2fa_pending", Value: token})
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Nil(t, findCookie(w.Result().Cookies(), "passkey_next"), "external next must not be stored")
}

func TestCustomerWebAuthnGatesAndManagement(t *testing.T) {
	const password = "Customer-Pw-WebAuthn-1!"
	_, login := zzCreateCustomer(t, "zzwacust", password)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		c.Set("is_customer", true)
		c.Next()
	})
	r.POST("/register/begin", handleCustomerWebAuthnRegisterBegin)
	r.GET("/credentials", handleCustomerWebAuthnCredentials)
	r.POST("/credentials/:id/rename", handleCustomerWebAuthnCredentialRename)
	r.POST("/credentials/:id/delete", handleCustomerWebAuthnCredentialDelete)

	// Register begin: missing password, wrong password, then options.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", `{}`))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin", `{"password":"wrong"}`))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost, "/register/begin",
		fmt.Sprintf(`{"password":"%s"}`, password)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// Empty credential list.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/credentials", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"credentials":[]`)

	// Register a passkey row, rename and delete it.
	cred := zzInsertCredential(t, service.WebAuthnUserTypeCustomer, login, "Cust key")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/credentials/%d/rename", cred), `{"name":"Cust key renamed"}`))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var name string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT name FROM gk_webauthn_credential WHERE id = ?`), cred).Scan(&name))
	assert.Equal(t, "Cust key renamed", name)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/credentials/%d/delete", cred), `{"password":"wrong"}`))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, zzJSONRequest(t, http.MethodPost,
		fmt.Sprintf("/credentials/%d/delete", cred), fmt.Sprintf(`{"password":"%s"}`, password)))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, countRows(t, isolatedDB(t),
		`SELECT COUNT(*) FROM gk_webauthn_credential WHERE id = ?`, cred))

	// Unauthenticated gates.
	rNoAuth := gin.New()
	rNoAuth.GET("/credentials", handleCustomerWebAuthnCredentials)
	w = httptest.NewRecorder()
	rNoAuth.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/credentials", nil))
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestCompleteSecondFactorLoginIssuesIdentityCookies(t *testing.T) {
	db := isolatedDB(t)

	// Agent completion: agent cookies set, customer cookies wiped.
	agentID, agentLogin := createHashedAgent(t, "zzwa2fa", "unused")
	{
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = "203.0.113.60:4000"
		session := &auth.PendingTOTPSession{UserID: agentID, Username: agentLogin, ClientIP: "203.0.113.60"}
		completeAgentSecondFactorLogin(c, db, session, false)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, true, body["success"])
		assert.NotEmpty(t, body["redirect"])
		cookies := w.Result().Cookies()
		assert.NotNil(t, findCookie(cookies, "access_token"))
		assert.NotNil(t, findCookie(cookies, "session_id"))
		assert.NotNil(t, findCookie(cookies, "goatflow_logged_in"))
		// A prior customer session must be wiped.
		if ck := findCookie(cookies, "customer_access_token"); ck != nil {
			assert.Negative(t, ck.MaxAge)
		}
		if ck := findCookie(cookies, "session_id"); ck != nil {
			_ = shared.GetSessionService().KillSession(ck.Value)
		}
	}

	// Customer completion: customer cookies set, agent cookies wiped.
	_, custLogin := zzCreateCustomer(t, "zzwa2facust", "unused")
	{
		var userID int64
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT id FROM customer_user WHERE login = ?`), custLogin).Scan(&userID))
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = "203.0.113.61:4000"
		session := &auth.PendingTOTPSession{UserLogin: custLogin, IsCustomer: true, ClientIP: "203.0.113.61"}
		completeCustomerSecondFactorLogin(c, db, session, false)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, true, body["success"])
		assert.NotEmpty(t, body["access_token"])
		cookies := w.Result().Cookies()
		assert.NotNil(t, findCookie(cookies, "customer_access_token"))
		assert.NotNil(t, findCookie(cookies, "customer_session_id"))
		assert.NotNil(t, findCookie(cookies, "goatflow_customer_logged_in"))
		if ck := findCookie(cookies, "access_token"); ck != nil {
			assert.Negative(t, ck.MaxAge)
		}
		zzKillCustomerSession(t, w)
	}
}

func TestHandleGetTicketJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/tickets/:id", handleGetTicket)

	// Unknown ticket number.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/NO-SUCH-TN", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])

	// Seeded ticket renders as JSON.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/TEST-0123", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, true, body["success"])
	ticket, _ := body["ticket"].(map[string]any)
	require.NotNil(t, ticket)
	assert.Equal(t, "TEST-0123", ticket["tn"])
}

func TestLegacyTicketRedirects(t *testing.T) {
	db := isolatedDB(t)
	queueID, _ := createIsolatedQueue(t, "zzlegqueue")
	stateID := coverStateIDByType(t, db, "new")
	ticketID, tn := coverInsertTicket(t, db, queueID, stateID)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/legacy/:id", HandleLegacyAgentTicketViewRedirect)

	get := func(id string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/legacy/"+id, nil))
		return w
	}

	// Empty id goes to the tickets list (no :id param resolves to empty).
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/legacy/", nil)
	HandleLegacyAgentTicketViewRedirect(c)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	assert.Equal(t, "/tickets", w.Header().Get("Location"))

	// Already a ticket number: permanent redirect to the detail page.
	w = get(tn)
	require.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "/ticket/"+tn, w.Header().Get("Location"))

	// Numeric id of a real ticket: permanent redirect to its TN.
	w = get(fmt.Sprint(ticketID))
	require.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "/ticket/"+tn, w.Header().Get("Location"))

	// Numeric id of a missing ticket: soft redirect back to the detail route.
	w = get("999999")
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/ticket/999999", w.Header().Get("Location"))
}