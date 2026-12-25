package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for ticket reopen / delete / available-agents handlers.
// Tickets are inserted directly (seeded lookup ids are resolved from the
// DB) and deleted again at test end, including any articles created by
// the reopen handler.

func ticketActionsRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/reopen", handleReopenTicket)
		r.DELETE("/tickets/:id", handleDeleteTicket)
		r.GET("/tickets/:id/agents", handleGetAvailableAgents)
	})
}

func coverStateIDByType(t *testing.T, db *sql.DB, typeName string) int {
	t.Helper()
	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
		SELECT ts.id FROM ticket_state ts
		JOIN ticket_state_type tst ON tst.id = ts.type_id
		WHERE tst.name = ? ORDER BY ts.id LIMIT 1`), typeName).Scan(&id))
	return id
}

func coverInsertTicket(t *testing.T, db *sql.DB, queueID, stateID int) (int, string) {
	t.Helper()
	tn := fmt.Sprintf("COV%d", time.Now().UnixNano()%1e12)
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, user_id, responsible_user_id,
			ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time, escalation_update_time,
			escalation_response_time, escalation_solution_time, archive_flag, create_time, create_by, change_time, change_by)
		VALUES (?, 'cov ticket', ?, 1, 1, 1, 1, 3, ?, 0, 0, 0, 0, 0, 0, 0, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), tn, queueID, stateID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_history WHERE ticket_id = ?`), int(id))
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`), int(id))
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM article WHERE ticket_id = ?`), int(id))
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), int(id))
	})
	return int(id), tn
}

func TestReopenTicketFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "reopenactor")
	r := ticketActionsRouter(t, actorID)
	closedID := coverStateIDByType(t, db, "closed")
	openID := coverStateIDByType(t, db, "open")
	queueID, _ := createIsolatedQueue(t, "reopenqueue")
	ticketID, _ := coverInsertTicket(t, db, queueID, closedID)

	// Missing reason is a validation error and leaves the state alone.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST",
		fmt.Sprintf("/tickets/%d/reopen", ticketID), `{"notes":"no reason"}`).Code)
	var state int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT ticket_state_id FROM ticket WHERE id = ?`), ticketID).Scan(&state))
	assert.Equal(t, closedID, state)

	// A closed state as the reopen target is rejected.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST",
		fmt.Sprintf("/tickets/%d/reopen", ticketID),
		fmt.Sprintf(`{"reason":"x","state_id":%d}`, closedID)).Code)

	// Valid reopen: state flips to the open state and an article is recorded.
	w := adminFuncCall(t, r, "POST", fmt.Sprintf("/tickets/%d/reopen", ticketID),
		fmt.Sprintf(`{"reason":"customer reported again","state_id":%d}`, openID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT ticket_state_id FROM ticket WHERE id = ?`), ticketID).Scan(&state))
	assert.Equal(t, openID, state)
	var articles int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM article WHERE ticket_id = ?`), ticketID).Scan(&articles))
	assert.Equal(t, 1, articles)

	// Reopening a non-existent ticket number is 404.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "POST",
		"/tickets/COVNOPE999/reopen", `{"reason":"x"}`).Code)
}

func TestDeleteTicketFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "delactor")
	r := ticketActionsRouter(t, actorID)
	queueID, _ := createIsolatedQueue(t, "delqueue")
	_, tn := coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))

	w := adminFuncCall(t, r, "DELETE", "/tickets/"+tn, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	var cnt int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM ticket WHERE tn = ?`), tn).Scan(&cnt))
	assert.Equal(t, 0, cnt, "ticket row must be gone after delete")

	// Deleting again (or a never-existing number) is 404.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/tickets/"+tn, "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/tickets/COVNEVER999", "").Code)
}

func TestGetAvailableAgentsFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, login := createIsolatedAgent(t, "agentlistactor")
	r := ticketActionsRouter(t, actorID)
	queueID, _ := createIsolatedQueue(t, "agentlistqueue")
	ticketID, _ := coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))

	// The isolated queue belongs to group 1; granting the isolated
	// agent rw on group 1 must surface it for this ticket.
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), actorID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ? AND group_id = 1`), actorID)
	})

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/tickets/abc/agents", "").Code)

	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/tickets/%d/agents", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	agents, ok := resp["agents"].([]any)
	require.True(t, ok, "agents must be a JSON array")
	found := false
	for _, a := range agents {
		row := a.(map[string]any)
		assert.NotEmpty(t, row["login"])
		assert.Contains(t, row, "name")
		if row["login"] == login {
			found = true
			assert.Equal(t, float64(actorID), row["id"])
		}
	}
	assert.True(t, found, "rw member of the ticket queue's group must be listed")
}
