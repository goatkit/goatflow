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

func wave2Router() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	NewI18nHandlers().RegisterRoutes(r.Group("/api/v1"))
	r.POST("/auth/login", HandleLoginAPI)
	r.POST("/auth/refresh", HandleRefreshTokenAPI)
	r.POST("/auth/logout", HandleLogoutAPI)
	r.GET("/api/v1/custom-fields/definitions/:id", handleAPIGetCustomFieldDef)
	r.GET("/api/v1/:entity_type/:id/custom-fields", handleAPIGetCustomFieldValues)
	return r
}

func wave2Do(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestWave2I18nHandlers(t *testing.T) {
	r := wave2Router()

	w := wave2Do(r, http.MethodGet, "/api/v1/i18n/languages", "")
	assert.Equal(t, http.StatusOK, w.Code)
	var langs struct {
		Languages []struct {
			Code string `json:"code"`
		} `json:"languages"`
		Current string `json:"current"`
		Default string `json:"default"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &langs))
	require.NotEmpty(t, langs.Languages)
	assert.NotEmpty(t, langs.Default)

	// SetLanguage: supported and unsupported.
	w = wave2Do(r, http.MethodPost, "/api/v1/i18n/language", `{"language":"en"}`)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.NotEmpty(t, w.Header().Get("Set-Cookie"))
	w = wave2Do(r, http.MethodPost, "/api/v1/i18n/language", `{"language":"xx-not-a-language"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = wave2Do(r, http.MethodPost, "/api/v1/i18n/language", `{bad json`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Translations: unsupported language 404, supported returns the map.
	w = wave2Do(r, http.MethodGet, "/api/v1/i18n/translations/xx-not-a-language", "")
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = wave2Do(r, http.MethodGet, "/api/v1/i18n/translations/en", "")
	assert.Equal(t, http.StatusOK, w.Code)

	// Current translations and translate.
	w = wave2Do(r, http.MethodGet, "/api/v1/i18n/translations", "")
	assert.Equal(t, http.StatusOK, w.Code)
	w = wave2Do(r, http.MethodPost, "/api/v1/i18n/translate", `{"key":"login","language":"en"}`)
	assert.Equal(t, http.StatusOK, w.Code)
	w = wave2Do(r, http.MethodPost, "/api/v1/i18n/translate", `{bad`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Stats are the documented static summary.
	w = wave2Do(r, http.MethodGet, "/api/v1/i18n/stats", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"total_users":1000`)
}

func TestWave2AuthHandlersRejectBadInput(t *testing.T) {
	r := wave2Router()
	w := wave2Do(r, http.MethodPost, "/auth/login", `{not json`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = wave2Do(r, http.MethodPost, "/auth/login", `{"login":"x"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Refresh with bad JSON is a 400 (rate-limit gate passes when disabled/default).
	w = wave2Do(r, http.MethodPost, "/auth/refresh", `{not json`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Logout without any token is a harmless success.
	w = wave2Do(r, http.MethodPost, "/auth/logout", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"success":true`)
}

func TestWave2ExtractToken(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	assert.Equal(t, "", ExtractToken(c))
	c.Request.Header.Set("Authorization", "Bearer abc123")
	assert.Equal(t, "abc123", ExtractToken(c))
}

func TestWave2CustomFieldHandlerValidation(t *testing.T) {
	r := wave2Router()
	w := wave2Do(r, http.MethodGet, "/api/v1/custom-fields/definitions/not-a-number", "")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = wave2Do(r, http.MethodGet, "/api/v1/bogus/xyz/custom-fields", "")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = wave2Do(r, http.MethodGet, "/api/v1/bogus_type/1/custom-fields", "")
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestWave2CustomFieldAccessUnauthenticated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	_, err := newCustomFieldAccess(c)
	require.Error(t, err)
	assert.Nil(t, customFieldAccessOrAbort(c))
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// check() pure branches: contact is readable/writable by any agent,
	// queue id <= 0 is not found, non-admin writes to agent fields are forbidden.
	a := &customFieldAccess{}
	status, err := a.check("contact", 1, true)
	require.NoError(t, err)
	assert.Equal(t, 0, status)
	status, err = a.check("queue", 0, false)
	require.NoError(t, err)
	assert.Equal(t, http.StatusNotFound, status)
	status, err = a.check("agent", 1, true)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, status)
	status, err = a.check("agent", 1, false)
	require.NoError(t, err)
	assert.Equal(t, 0, status)

	// readable filters out refused ids (all refused for a non-admin write-style
	// check is not used here; use queue<=0 ids for the read path).
	a2 := &customFieldAccess{}
	kept, err := a2.readable("queue", []int64{0, -1})
	require.NoError(t, err)
	assert.Empty(t, kept)
}
