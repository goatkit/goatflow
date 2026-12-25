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

// Regression test for HandleAdminCustomerUsersTickets: the ticket list query
// referenced a non-existent ticket.ticket_number column (the column is tn),
// so every request failed with a SQL error and the endpoint returned 500.
func TestAdminCustomerUsersTicketsFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "cutiqueues")
	queueID, _ := createIsolatedQueue(t, "cutiqueue")
	newState := coverStateIDByType(t, db, "new")
	cuLogin, _ := coverCustomerUser(t, db, "cutickets")

	var cuID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM customer_user WHERE login = ?`), cuLogin).Scan(&cuID))
	_, tn := coverTicketRow(t, db, queueID, newState, cuLogin)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/customer-users/:id/tickets", HandleAdminCustomerUsersTickets)
	})

	// Non-numeric id.
	assert.Equal(t, http.StatusBadRequest,
		adminFuncCall(t, r, "GET", "/admin/customer-users/abc/tickets", "").Code)

	// Unknown customer user.
	assert.Equal(t, http.StatusNotFound,
		adminFuncCall(t, r, "GET", "/admin/customer-users/99999999/tickets", "").Code)

	// The customer's tickets come back with the ticket number.
	w := adminFuncCall(t, r, "GET", "/admin/customer-users/"+fmt.Sprint(cuID)+"/tickets", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	data, ok := resp["data"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, data)
	row := data[0].(map[string]any)
	assert.Equal(t, tn, row["ticket_number"])
	assert.Equal(t, "cover ticket", row["title"])
}
