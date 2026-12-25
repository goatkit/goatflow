package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the small admin debug endpoints and the session
// kill handler: real DB state changes and refusal shapes.

func TestHandleDebugTicketNumberReportsGenerator(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/admin/debug/ticket-number", HandleDebugTicketNumber)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/debug/ticket-number", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Success bool `json:"success"`
		Data    struct {
			Generator string `json:"generator"`
			DateBased bool   `json:"date_based"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.Success)
	// TestMain initialises the DateChecksum generator.
	assert.Equal(t, "DateChecksum", body.Data.Generator)
	assert.True(t, body.Data.DateBased)
}

func TestHandleDebugConfigSourcesWithoutVersionManager(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/admin/debug/config-sources", HandleDebugConfigSources)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/debug/config-sources", nil))
	// The config version manager is not initialised in the API test process:
	// the handler must answer 503 rather than panic or leak config contents.
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])
}

func TestHandleKillSessionTerminatesRow(t *testing.T) {
	db := isolatedDB(t)
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.DELETE("/admin/api/sessions/:id", handleKillSession)

	sessionID := fmt.Sprintf("killtest%d", time.Now().UnixNano())
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO sessions (session_id, data_key, data_value, serialized)
		VALUES (?, 'user_id', '1', 0)`), sessionID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM sessions WHERE session_id = ?`), sessionID)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/admin/api/sessions/"+sessionID, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, true, body["success"])

	// The session row is gone.
	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM sessions WHERE session_id = ?`), sessionID).Scan(&count))
	assert.Equal(t, 0, count)

	// Killing an unknown session is a 404, not a 500.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/admin/api/sessions/does-not-exist", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, "Session not found", body["error"])
}
