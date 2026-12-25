package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for theme and reminders preferences: auth gate,
// validation, and persistence round-trips through the HTTP handlers.

func preferencesRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/api/preferences/theme", HandleGetTheme)
		r.POST("/api/preferences/theme", HandleSetTheme)
		r.GET("/api/preferences/reminders", HandleGetRemindersEnabled)
		r.POST("/api/preferences/reminders", HandleSetRemindersEnabled)
	})
}

func TestThemePreferencesRoundTrip(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "themepref")
	r := preferencesRouter(t, actorID)

	// Pick a theme the server itself accepts (fallback list when no
	// theme.css is on disk under the test cwd).
	w := adminFuncCall(t, r, "GET", "/api/preferences/theme", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	available := adminFuncJSON(t, w)["available"].([]any)
	require.NotEmpty(t, available)
	theme := available[0].(map[string]any)["id"].(string)

	// Set theme + mode, then GET must return exactly what was stored.
	w = adminFuncCall(t, r, "POST", "/api/preferences/theme",
		fmt.Sprintf(`{"theme":%q,"mode":"dark"}`, theme))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var stored string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM user_preferences WHERE user_id = ? AND preferences_key = 'Theme'`), actorID).
		Scan(&stored))
	assert.Equal(t, theme, stored)

	w = adminFuncCall(t, r, "GET", "/api/preferences/theme", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, theme, resp["theme"])
	assert.Equal(t, "dark", resp["mode"])

	// Mode-only update leaves the theme alone.
	w = adminFuncCall(t, r, "POST", "/api/preferences/theme", `{"mode":"light"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/preferences/theme", "")
	resp = adminFuncJSON(t, w)
	assert.Equal(t, theme, resp["theme"])
	assert.Equal(t, "light", resp["mode"])

	// Validation: unknown theme and bad mode are rejected and change nothing.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/preferences/theme",
		`{"theme":"definitely-not-a-theme"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/preferences/theme",
		`{"mode":"sepia"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/preferences/theme",
		`{broken`).Code)
	w = adminFuncCall(t, r, "GET", "/api/preferences/theme", "")
	assert.Equal(t, "light", adminFuncJSON(t, w)["mode"])
}

func TestThemePreferencesUnauthenticated(t *testing.T) {
	r := preferencesRouter(t, 0) // no user_id in context
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, "GET", "/api/preferences/theme", "").Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, "POST", "/api/preferences/theme",
		`{"mode":"dark"}`).Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, "GET", "/api/preferences/reminders", "").Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, r, "POST", "/api/preferences/reminders",
		`{"enabled":true}`).Code)
}

func TestRemindersPreferenceRoundTrip(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "rempref")
	r := preferencesRouter(t, actorID)

	w := adminFuncCall(t, r, "GET", "/api/preferences/reminders", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var first map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &first))

	w = adminFuncCall(t, r, "POST", "/api/preferences/reminders", `{"enabled":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	w = adminFuncCall(t, r, "GET", "/api/preferences/reminders", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["enabled"], "enabled=true must persist")

	w = adminFuncCall(t, r, "POST", "/api/preferences/reminders", `{"enabled":false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/preferences/reminders", "")
	assert.Equal(t, false, adminFuncJSON(t, w)["enabled"], "enabled=false must persist")

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/preferences/reminders",
		`{broken`).Code)
}
