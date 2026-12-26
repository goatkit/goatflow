package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/goatkit/goatflow/internal/platform/routing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave3APIRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// Auth-context injector used by the existing DB tests; here it just
	// establishes the pre-auth validation branches.
	auth := func(c *gin.Context) {
		if c.GetHeader("X-User-ID") != "" {
			var uid int
			_ = json.NewDecoder(strings.NewReader(c.GetHeader("X-User-ID"))).Decode(&uid)
			c.Set("user_id", uid)
		}
		c.Next()
	}
	r.Use(auth)
	r.GET("/users/me", HandleUserMeAPI)
	r.GET("/users/:id", HandleGetUserAPI)
	r.POST("/users", HandleCreateUserAPI)
	r.DELETE("/users/:id", HandleDeleteUserAPI)
	r.POST("/auth/refresh", HandleRefreshTokenAPI)
	r.POST("/auth/logout", HandleLogoutAPI)
	r.GET("/recycle-bin", handleAdminRecycleBinList)
	r.POST("/recycle-bin/restore", handleAdminRestore)
	r.GET("/orgs", handleAPIListOrgs)
	r.POST("/orgs", handleAPICreateOrg)
	return r
}

func wave3Do(r *gin.Engine, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestWave3UserHandlersAuthAndValidation(t *testing.T) {
	r := wave3APIRouter()
	// No auth context anywhere.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/users/me"},
		{http.MethodGet, "/users/1"},
		{http.MethodDelete, "/users/2"},
	} {
		w := wave3Do(r, tc.method, tc.path, "", nil)
		assert.Equal(t, http.StatusUnauthorized, w.Code, "%s %s", tc.method, tc.path)
	}
	// Non-numeric IDs.
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodGet, "/users/abc", "", map[string]string{"X-User-ID": "1"}).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodDelete, "/users/xyz", "", map[string]string{"X-User-ID": "1"}).Code)
	// System user and self-delete guards fire before any DB access.
	assert.Equal(t, http.StatusForbidden, wave3Do(r, http.MethodDelete, "/users/1", "", map[string]string{"X-User-ID": "9"}).Code)
	// Create: binding failures and invalid login characters.
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/users", `{bad`, map[string]string{"X-User-ID": "1"}).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/users", `{"login":"x"}`, map[string]string{"X-User-ID": "1"}).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/users",
		`{"login":"bad login","email":"a@b.c","password":"longenough"}`, map[string]string{"X-User-ID": "1"}).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/users",
		`{"login":"ok","email":"not-an-email","password":"longenough"}`, map[string]string{"X-User-ID": "1"}).Code)
	// Valid shape reaches the DB layer: 500/503 without DB, 409/201 in toolbox.
	w := wave3Do(r, http.MethodPost, "/users",
		`{"login":"wave3-new-user","email":"wave3@example.com","password":"longenough"}`, map[string]string{"X-User-ID": "1"})
	assert.Contains(t, []int{http.StatusCreated, http.StatusConflict, http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusForbidden}, w.Code)
	// Refresh: binding error before DB.
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/auth/refresh", `{}`, nil).Code)
	// Logout without any token/cookies is a harmless success.
	assert.Equal(t, http.StatusOK, wave3Do(r, http.MethodPost, "/auth/logout", "", nil).Code)
	// GetUserMe with a context whose user_id is not a usable numeric ID:
	// the injector only sets ints, so a header of "0" yields user_id 0
	// which the handler treats as invalid.
	w = wave3Do(r, http.MethodGet, "/users/me", "", map[string]string{"X-User-ID": "0"})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestWave3RegisteredHandlersAndDBGate(t *testing.T) {
	// init() registrations must resolve through the routing registry.
	for _, name := range []string{
		"HandleLoginAPI", "HandleRefreshTokenAPI", "HandleLogoutAPI", "HandleUserMeAPI",
		"HandleListUsersAPI", "HandleGetUserAPI", "HandleCreateUserAPI", "HandleUpdateUserAPI", "HandleDeleteUserAPI",
		"handleAdminRecycleBinList", "handleAdminRestore", "handleAdminHardDelete",
		"handleAdminBatchSoftDelete", "handleAdminBatchHardDelete", "handleAdminDeletionLog",
		"handleSwitchOrg", "handleListUserOrgs", "handleAPIListOrgs", "handleAPICreateOrg",
		"handleAPIUpdateOrg", "handleAPIDeleteOrg", "handleAPIListMembers", "handleAPIAddMember",
		"handleAPIRemoveMember", "handleAPIListOrgConfigs", "handleAPISetOrgConfig", "handleAPIDeleteOrgConfig",
	} {
		assert.NotNil(t, routing.GlobalHandlerMap[name], "handler %q not registered", name)
	}
	r := wave3APIRouter()
	// DB-gated wrappers: 503 without a DB, otherwise the underlying
	// handler runs (200 list / 400 bind / 404). Never a panic.
	w := wave3Do(r, http.MethodGet, "/recycle-bin", "", nil)
	assert.Contains(t, []int{http.StatusOK, http.StatusServiceUnavailable}, w.Code)
	w = wave3Do(r, http.MethodPost, "/recycle-bin/restore", `{bad`, nil)
	assert.Contains(t, []int{http.StatusBadRequest, http.StatusServiceUnavailable}, w.Code)
	w = wave3Do(r, http.MethodGet, "/orgs", "", nil)
	assert.Contains(t, []int{http.StatusOK, http.StatusServiceUnavailable}, w.Code)
	w = wave3Do(r, http.MethodPost, "/orgs", `{"name":"N","slug":"Bad_Slug"}`, nil)
	assert.Contains(t, []int{http.StatusBadRequest, http.StatusServiceUnavailable}, w.Code)
}

func TestWave3I18nRemainingEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewI18nHandlers().RegisterRoutes(r.Group("/api/v1"))
	// Coverage / missing / export / validate / language-name helpers.
	w := wave3Do(r, http.MethodGet, "/api/v1/i18n/coverage", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	w = wave3Do(r, http.MethodGet, "/api/v1/i18n/missing/en", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	w = wave3Do(r, http.MethodGet, "/api/v1/i18n/export/en", "", nil)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
	w = wave3Do(r, http.MethodGet, "/api/v1/i18n/validate/en", "", nil)
	assert.Contains(t, []int{http.StatusOK, http.StatusBadRequest}, w.Code)
	w = wave3Do(r, http.MethodGet, "/api/v1/i18n/validate/xx-nope", "", nil)
	assert.Contains(t, []int{http.StatusOK, http.StatusNotFound, http.StatusBadRequest}, w.Code)
	h := NewI18nHandlers()
	require.NotEmpty(t, h.getLanguageName("en"))
	require.NotEmpty(t, h.getLanguageNativeName("en"))
	assert.Equal(t, "English", h.getLanguageName("en"))
	// Translate: unknown key returns the key itself, not an error.
	w = wave3Do(r, http.MethodPost, "/api/v1/i18n/translate", `{"key":"wave3.no.such.key","language":"en"}`, nil)
	assert.Equal(t, http.StatusOK, w.Code)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Contains(t, resp, "translation")
}

func TestWave3CustomFieldHandlersDBGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	// init() in custom_fields_api_handlers.go registers routes on a
	// global registry only when loaded via routing; call the handlers
	// directly to cover their validation branches.
	r.GET("/defs/:id", handleAPIGetCustomFieldDef)
	r.GET("/:entity_type/:id/custom-fields", handleAPIGetCustomFieldValues)
	r.POST("/:entity_type/:id/custom-fields", handleAPISetCustomFieldValues)
	r.POST("/query", handleAPIQueryCustomFields)
	// Bad IDs fail before DB access.
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodGet, "/defs/not-a-number", "", nil).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodGet, "/ticket/xyz/custom-fields", "", nil).Code)
	assert.Equal(t, http.StatusBadRequest, wave3Do(r, http.MethodPost, "/ticket/1/custom-fields", `{bad`, nil).Code)
	// Valid shape reaches the access layer: 401 without auth context.
	assert.Contains(t, []int{http.StatusUnauthorized, http.StatusInternalServerError, http.StatusNotFound}, wave3Do(r, http.MethodGet, "/defs/1", "", nil).Code)
}
