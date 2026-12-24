package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/shared"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/routing"
)

// stubTokenVerifier returns a fixed token for any gf_* credential, so scope
// middleware can be exercised without a database-backed token store.
type stubTokenVerifier struct{ token *platformmodels.APIToken }

func (s *stubTokenVerifier) VerifyToken(_ context.Context, _ string) (*platformmodels.APIToken, error) {
	return s.token, nil
}

func (s *stubTokenVerifier) UpdateLastUsed(_ context.Context, _ int64, _ string) error { return nil }

func apiV1GlobalEngine(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	src, err := os.ReadFile("../../routes/api-v1-global.yaml")
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "api-v1-global.yaml"), src, 0o600))
	r := gin.New()
	r.Use(gin.Recovery())
	require.NoError(t, routing.LoadYAMLRoutes(r, dir, NewRoutingHandlerResolver()))
	return r
}

func apiV1ScopeRequest(t *testing.T, r *gin.Engine, method, path, token string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// TestAPIV1ReadOnlyTokenRejectedOnWriteRoutes serves
// routes/api-v1-global.yaml exactly as production loads it: a
// tickets:read-only API token must be refused on write routes by the scope
// middleware, while a read route passes the scope gate.
func TestAPIV1ReadOnlyTokenRejectedOnWriteRoutes(t *testing.T) {
	r := apiV1GlobalEngine(t)
	middleware.SetAPITokenVerifier(&stubTokenVerifier{token: &platformmodels.APIToken{
		ID: 42, UserID: 1, UserType: platformmodels.APITokenUserAgent,
		Scopes: []string{"tickets:read"}, RateLimit: 1000,
	}})
	t.Cleanup(func() { middleware.SetAPITokenVerifier(nil) })
	raw := "gf_readonlytoken_00000000000000000000000000000000"

	code, body := apiV1ScopeRequest(t, r, http.MethodPost, "/api/v1/tickets", raw)
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "missing required scope")

	// Article writes need articles:write, not tickets:read.
	code, body = apiV1ScopeRequest(t, r, http.MethodPost, "/api/v1/tickets/1/articles", raw)
	assert.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "missing required scope")

	// Read route: scope passes; the handler itself answers (400 for the
	// empty search body) instead of a scope 403.
	code, body = apiV1ScopeRequest(t, r, http.MethodPost, "/api/v1/search", raw)
	require.NotEqual(t, http.StatusForbidden, code, body)
	assert.NotContains(t, body, "missing required scope")
}

// TestDemotedAdminLosesAdminAccess mints a JWT claiming admin, then removes
// the user from the admin group: the same token must stop passing the
// `admin` middleware because admin status is re-derived from the DB.
func TestDemotedAdminLosesAdminAccess(t *testing.T) {
	db, err := database.GetDB()
	require.NoError(t, err)
	require.NotNil(t, db)

	login := fmt.Sprintf("demoted-%d", time.Now().UnixNano())
	var userID int64
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, 'x', 'Demo', 'Ted', 1, NOW(), 1, NOW(), 1)`), login)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM users WHERE login = ?`), login).Scan(&userID))
	var adminGroupID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM `+"`groups`"+` WHERE name = 'admin' AND valid_id = 1 LIMIT 1`)).Scan(&adminGroupID))
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		 VALUES (?, ?, 'rw', NOW(), 1, NOW(), 1)`), userID, adminGroupID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
	})

	r := apiV1GlobalEngine(t)
	token := testSessionToken(t, uint(userID), login, login, "Admin", true, 0)
	req := func() (int, string) {
		httpReq := httptest.NewRequest(http.MethodPost, "/api/v1/priorities", strings.NewReader(`{}`))
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httpReq)
		return w.Code, w.Body.String()
	}

	code, body := req()
	require.NotEqual(t, http.StatusForbidden, code, "admin-group member must pass the admin gate: %s", body)

	_, err = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ? AND group_id = ?`), userID, adminGroupID)
	require.NoError(t, err)

	code, body = req()
	assert.Equal(t, http.StatusForbidden, code, "demoted user must lose admin access: %s", body)
}

// TestCustomerLogoutKillsTokenBoundSession: logout must kill the session
// bound to the presented token (claims.SessionID), not only the sessions
// named by cookies, so the token is unusable immediately afterwards.
func TestCustomerLogoutKillsTokenBoundSession(t *testing.T) {
	sessionID := testSession(t, 7, "cust@example.test", "Customer")
	token, err := shared.GetJWTManager().GenerateTokenWithLogin(sessionID, 7, "cust@example.test", "cust@example.test", "Customer", false, 0)
	require.NoError(t, err)

	sessions := shared.GetSessionService()
	require.NotNil(t, sessions)
	_, err = sessions.GetSession(sessionID)
	require.NoError(t, err, "session live before logout")

	// No session cookies: only the Bearer token names the session.
	req := httptest.NewRequest(http.MethodGet, "/customer/logout", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	handleCustomerLogout(c)

	_, err = sessions.GetSession(sessionID)
	assert.Error(t, err, "token-bound session must be killed by customer logout")
}

// TestResolveUserRoleRejectsDisabledUser: 2FA completion re-checks
// valid_id=1, so an account disabled after the first factor cannot
// finish login through resolveUserRole.
func TestResolveUserRoleRejectsDisabledUser(t *testing.T) {
	db, err := database.GetDB()
	require.NoError(t, err)
	require.NotNil(t, db)

	login := fmt.Sprintf("disabled2fa-%d", time.Now().UnixNano())
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, 'x', 'Dis', 'Abled', 2, NOW(), 1, NOW(), 1)`), login)
	require.NoError(t, err)
	var userID int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM users WHERE login = ?`), login).Scan(&userID))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
	})

	_, _, err = resolveUserRole(uint(userID))
	assert.ErrorIs(t, err, errUserNotActive)

	_, _, err = resolveUserRole(999999999)
	assert.ErrorIs(t, err, errUserNotActive)
}
