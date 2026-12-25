package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for queue-agents and dashboard-widget handlers:
// auth gates, validation, and persistence round-trips.

func queueAgentsRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/api/v1/queues/:id/agents", HandleGetQueueAgentsAPI)
		r.GET("/api/dashboard/widgets", handleDashboardWidgetsList)
		r.GET("/api/dashboard/widgets/config", handleDashboardWidgetsConfig)
		r.POST("/api/dashboard/widgets/config", handleDashboardWidgetsUpdate)
	})
}

func TestQueueAgentsFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, login := createIsolatedAgent(t, "queueagents")
	queueID, _ := createIsolatedQueue(t, "covqueue")

	// Queue 1 belongs to group 1 (seeded 'users'); grant rw on group 1
	// for the isolated agent, then the queue-1 agents list must include
	// it. The isolated queue itself uses group 1 too.
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), actorID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ? AND group_id = 1`), actorID)
	})

	r := queueAgentsRouter(t, actorID)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/api/v1/queues/abc/agents", "").Code)

	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/api/v1/queues/%d/agents", queueID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	agents, ok := resp["agents"].([]any)
	require.True(t, ok, "agents must be an array")
	found := false
	for _, a := range agents {
		row := a.(map[string]any)
		assert.NotEmpty(t, row["login"])
		assert.Contains(t, row, "name")
		if row["login"] == login {
			found = true
		}
	}
	assert.True(t, found, "rw member of the queue's group must be listed")

	// No auth in context → 401.
	assert.Equal(t, http.StatusUnauthorized,
		adminFuncCall(t, queueAgentsRouter(t, 0), "GET", fmt.Sprintf("/api/v1/queues/%d/agents", queueID), "").Code)
}

func TestDashboardWidgetsFunctional(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "widgetactor")
	r := queueAgentsRouter(t, actorID)

	// Fresh user: config is empty (defaults), list is an array.
	w := adminFuncCall(t, r, "GET", "/api/dashboard/widgets/config", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	assert.Empty(t, adminFuncJSON(t, w)["config"])

	w = adminFuncCall(t, r, "GET", "/api/dashboard/widgets", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, ok := adminFuncJSON(t, w)["widgets"].([]any)
	assert.True(t, ok, "widgets must be an array (empty when no plugins registered)")

	// Save a config, then GET must return exactly what was saved.
	w = adminFuncCall(t, r, "POST", "/api/dashboard/widgets/config",
		`{"widgets":[{"widget_id":"cov:widget_one","enabled":false,"position":2},
		             {"widget_id":"cov:widget_two","enabled":true,"position":0}]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/dashboard/widgets/config", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	config, ok := adminFuncJSON(t, w)["config"].([]any)
	require.True(t, ok)
	require.Len(t, config, 2)
	assert.Equal(t, "cov:widget_one", config[0].(map[string]any)["widget_id"])
	assert.Equal(t, false, config[0].(map[string]any)["enabled"])
	assert.Equal(t, float64(2), config[0].(map[string]any)["position"])
	assert.Equal(t, "cov:widget_two", config[1].(map[string]any)["widget_id"])

	// Clearing with an empty list removes the preference.
	w = adminFuncCall(t, r, "POST", "/api/dashboard/widgets/config", `{"widgets":[]}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/api/dashboard/widgets/config", "")
	assert.Empty(t, adminFuncJSON(t, w)["config"])

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/api/dashboard/widgets/config",
		`{broken`).Code)

	// Unauthenticated calls are 401.
	rAnon := queueAgentsRouter(t, 0)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, rAnon, "GET", "/api/dashboard/widgets", "").Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, rAnon, "POST", "/api/dashboard/widgets/config",
		`{"widgets":[]}`).Code)
}
