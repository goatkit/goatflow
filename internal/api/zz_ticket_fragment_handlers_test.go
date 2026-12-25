package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the ticket tab HTMX fragments: history and links.

func ticketFragmentRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setupTemplateRenderer(t)

	r := gin.New()
	r.Use(gin.Recovery())
	r.GET("/tickets/:id/history", HandleTicketHistoryFragment)
	r.GET("/tickets/:id/links", HandleTicketLinksFragment)
	return r
}

func TestTicketFragmentInvalidID(t *testing.T) {
	r := ticketFragmentRouter(t)
	for _, path := range []string{"/tickets/abc/history", "/tickets/abc/links"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusBadRequest, w.Code, path)
		assert.Equal(t, "Invalid ticket id", w.Body.String())
	}
}

func TestTicketHistoryFragmentRenders(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "fraghist")
	queueID, _ := createIsolatedQueue(t, "fraghistq")
	ticketID, _ := coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))

	// No history yet: the fragment says so.
	r := ticketFragmentRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/"+strconv.Itoa(ticketID)+"/history", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "No history available.")

	// Seed a history entry and assert the rendered row.
	var historyTypeID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM ticket_history_type WHERE name = 'NewTicket' LIMIT 1`)).Scan(&historyTypeID))
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO ticket_history (name, history_type_id, ticket_id, type_id, queue_id, owner_id,
			priority_id, state_id, create_time, create_by, change_time, change_by)
		VALUES ('Ticket created', ?, ?, 1, ?, ?, 3, ?, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)`),
		historyTypeID, ticketID, queueID, actorID, coverStateIDByType(t, db, "new"), actorID, actorID)
	require.NoError(t, err)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/"+strconv.Itoa(ticketID)+"/history", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, "Ticket created")
	assert.Contains(t, body, "Isolated Agent", "history actor must resolve to the creator's name")
	assert.NotContains(t, body, "No history available.")
}

func TestTicketLinksFragmentRenders(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "fraglink")
	queueID, _ := createIsolatedQueue(t, "fraglinkq")
	stateID := coverStateIDByType(t, db, "new")
	idA, tnA := coverInsertTicket(t, db, queueID, stateID)
	idB, tnB := coverInsertTicket(t, db, queueID, stateID)

	var objectID, typeID, stateLinkID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM link_object WHERE name = 'Ticket'`)).Scan(&objectID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM link_type WHERE name = 'Normal'`)).Scan(&typeID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM link_state WHERE name = 'Valid'`)).Scan(&stateLinkID))

	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO link_relation (source_object_id, source_key, target_object_id, target_key,
			type_id, state_id, create_time, create_by)
		VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, ?)`),
		objectID, strconv.Itoa(idA), objectID, strconv.Itoa(idB), typeID, stateLinkID, actorID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(
			`DELETE FROM link_relation WHERE source_key = ? AND target_key = ?`),
			strconv.Itoa(idA), strconv.Itoa(idB))
	})

	r := ticketFragmentRouter(t)

	// Outbound direction from A's perspective.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/"+strconv.Itoa(idA)+"/links", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, tnB)
	assert.Contains(t, body, "Normal (Outbound)")
	assert.Contains(t, body, "Isolated Agent")

	// Inbound direction from B's perspective.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/"+strconv.Itoa(idB)+"/links", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), tnA)
	assert.Contains(t, w.Body.String(), "Normal (Inbound)")

	// A ticket without links renders the empty state.
	idC, _ := coverInsertTicket(t, db, queueID, stateID)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets/"+strconv.Itoa(idC)+"/links", nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "No links recorded for this ticket.")
}