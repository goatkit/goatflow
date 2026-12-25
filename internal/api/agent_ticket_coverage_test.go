package api

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/constants"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the agent ticket handlers: creation, notes, status,
// assign, priority, queue move, merge, bulk merge and bulk options. They pin
// status codes, JSON bodies, DB rows written/changed and authz decisions.

func agentFormCall(t *testing.T, r *gin.Engine, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func agentJSONCall(t *testing.T, r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func agentIntQuery(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	var v int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(query), args...).Scan(&v))
	return v
}

func agentCountQuery(t *testing.T, db *sql.DB, query string, args ...any) int {
	t.Helper()
	return agentIntQuery(t, db, query, args...)
}

// coverGrantQueueAccess grants userID perm on groupID's queues, removing the
// membership again at test end when this call inserted it.
func coverGrantQueueAccess(t *testing.T, db *sql.DB, userID, groupID int, perm string) {
	t.Helper()
	var existing int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ?`), userID, groupID).Scan(&existing))
	inserted := existing == 0
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), userID, groupID, perm)
	require.NoError(t, err)
	if inserted {
		t.Cleanup(func() {
			_, _ = db.Exec(database.ConvertPlaceholders(
				`DELETE FROM group_user WHERE user_id = ? AND group_id = ?`), userID, groupID)
		})
	}
}

// coverTicketRow inserts a minimal ticket and registers cleanup for everything
// the handler under test may add to it (articles, MIME data, history, time
// accounting, mail queue rows for the fixture customer).
func coverTicketRow(t *testing.T, db *sql.DB, queueID, stateID int, customerUserID string) (int, string) {
	t.Helper()
	tn := fmt.Sprintf("ACOV%d", time.Now().UnixNano()%1e12)
	var ticketID int64
	var err error
	if customerUserID != "" {
		ticketID, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, user_id, responsible_user_id,
				ticket_priority_id, ticket_state_id, customer_user_id, timeout, until_time, escalation_time,
				escalation_update_time, escalation_response_time, escalation_solution_time,
				create_time, create_by, change_time, change_by)
			VALUES (?, 'cover ticket', ?, 1, 1, 1, 1, 3, ?, ?, 0, 0, 0, 0, 0, 0,
				CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
			RETURNING id`), tn, queueID, stateID, customerUserID)
	} else {
		ticketID, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, type_id, user_id, responsible_user_id,
				ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time,
				escalation_update_time, escalation_response_time, escalation_solution_time,
				create_time, create_by, change_time, change_by)
			VALUES (?, 'cover ticket', ?, 1, 1, 1, 1, 3, ?, 0, 0, 0, 0, 0, 0,
				CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
			RETURNING id`), tn, queueID, stateID)
	}
	require.NoError(t, err)
	t.Cleanup(func() { coverDeleteTicketRows(t, db, int(ticketID)) })
	return int(ticketID), tn
}

// coverDeleteTicketRows removes a ticket and everything keyed off it in FK
// order, including rows handler code added under test.
func coverDeleteTicketRows(t *testing.T, db *sql.DB, ticketID int) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM article_data_mime_attachment WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`,
		`DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)`,
		`DELETE FROM time_accounting WHERE ticket_id = ?`,
		`DELETE FROM ticket_history WHERE ticket_id = ?`,
		`DELETE FROM article WHERE ticket_id = ?`,
		`DELETE FROM ticket WHERE id = ?`,
	} {
		_, _ = db.Exec(database.ConvertPlaceholders(q), ticketID)
	}
}

func coverCustomerUser(t *testing.T, db *sql.DB, prefix string) (string, string) {
	t.Helper()
	login := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()%1e9)
	email := login + "@example.test"
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, first_name, last_name, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, '1', 'Cov', 'Customer', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), login, email)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE login = ?`), login)
	})
	return login, email
}

func TestAgentCreateTicketValidation(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "actcreate")
	// No authenticated user: writes must never be attributed.
	rNoAuth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/agent/tickets", HandleAgentCreateTicket(db))
	})
	w := agentFormCall(t, rNoAuth, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"},
	})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, false, adminFuncJSON(t, w)["success"])

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/agent/tickets", HandleAgentCreateTicket(db))
	})

	// Missing subject/body.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{"body": {"y"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Subject and message are required")
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{"subject": {"x"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Non-numeric and non-existent queue/priority/type ids.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "queue_id": {"abc"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid queue ID")

	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "queue_id": {"999999"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid queue selection")

	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "priority": {"999999"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid ticket_priority selection")

	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "type_id": {"999999"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid ticket_type selection")

	// Service validation.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "service_id": {"abc"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid service ID")
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "service_id": {"999999"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid service selection")

	// State validation.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "next_state_id": {"abc"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid state ID")

	// Unknown customer user.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "customer_user_id": {"cov-no-such-cu"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid customer user selected")

	// Pending state without pending_until.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "next_state_id": {"3"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "pending_until is required for pending states")

	// Malformed pending_until on a pending state.
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject": {"x"}, "body": {"y"}, "next_state_id": {"3"}, "pending_until": {"not-a-date"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid pending until value")

	// No ticket rows may exist from the rejected requests.
	assert.Equal(t, 0, agentCountQuery(t, db, `SELECT COUNT(*) FROM ticket WHERE title = 'x'`))
}

func TestAgentCreateTicketSuccess(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "actcreate2")
	queueID, _ := createIsolatedQueue(t, "actqueue")
	cuLogin, cuEmail := coverCustomerUser(t, db, "accu")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/agent/tickets", HandleAgentCreateTicket(db))
	})

	form := url.Values{
		"subject":          {"Coverage create"},
		"body":             {"# markdown body"},
		"queue_id":         {fmt.Sprint(queueID)},
		"priority":         {"very_high"},
		"type_id":          {"2"},
		"next_state_id":    {"2"},
		"time_units":       {"15"},
		"customer_user_id": {cuLogin},
	}
	w := agentFormCall(t, r, "POST", "/agent/tickets", form)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	location := w.Header().Get("Location")
	assert.True(t, strings.HasPrefix(location, "/tickets/"), "redirect to ticket view: %s", location)
	tn := strings.TrimPrefix(location, "/tickets/")
	assert.NotEmpty(t, tn)

	ticketID := agentIntQuery(t, db, `SELECT id FROM ticket WHERE tn = ?`, tn)
	assert.Equal(t, queueID, agentIntQuery(t, db, `SELECT queue_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, 5, agentIntQuery(t, db, `SELECT ticket_priority_id FROM ticket WHERE id = ?`, ticketID), "very_high maps to priority 5")
	assert.Equal(t, 2, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, 2, agentIntQuery(t, db, `SELECT type_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, cuLogin, func() string {
		var s sql.NullString
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT customer_user_id FROM ticket WHERE id = ?`), ticketID).Scan(&s))
		return s.String
	}())
	assert.Equal(t, actorID, agentIntQuery(t, db, `SELECT create_by FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, actorID, agentIntQuery(t, db, `SELECT responsible_user_id FROM ticket WHERE id = ?`, ticketID))

	// Initial article carries the body with a markdown MIME type.
	articleID := agentIntQuery(t, db, `SELECT id FROM article WHERE ticket_id = ?`, ticketID)
	assert.Equal(t, "Coverage create", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`
			SELECT a_subject FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}())
	assert.Equal(t, "# markdown body", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_body FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}())
	assert.Contains(t, func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_content_type FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}(), "text/markdown")
	assert.Equal(t, constants.ArticleSenderAgent, agentIntQuery(t, db,
		`SELECT article_sender_type_id FROM article WHERE id = ?`, articleID))
	assert.Equal(t, 0, agentIntQuery(t, db,
		`SELECT is_visible_for_customer FROM article WHERE id = ?`, articleID), "default agent create is an internal note")

	// Time accounting row.
	assert.Equal(t, 1, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM time_accounting WHERE ticket_id = ? AND time_unit = 15`, ticketID))

	// The customer email was queued for notification (the handler queues it
	// asynchronously after the response).
	require.Eventually(t, func() bool {
		return agentCountQuery(t, db,
			`SELECT COUNT(*) FROM mail_queue WHERE recipient = ?`, cuEmail) >= 1
	}, 3*time.Second, 50*time.Millisecond, "notification email queued")

	t.Cleanup(func() {
		coverDeleteTicketRows(t, db, ticketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM mail_queue WHERE recipient = ?`), cuEmail)
	})
}

func TestAgentCreateTicketPendingAndCustomerEmail(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "actcreate3")
	queueID, _ := createIsolatedQueue(t, "actqueue3")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/agent/tickets", HandleAgentCreateTicket(db))
	})

	// Pending state with a valid pending_until stores until_time.
	w := agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject":       {"pending cov"},
		"body":          {"body"},
		"queue_id":      {fmt.Sprint(queueID)},
		"next_state_id": {"3"},
		"pending_until": {"2030-01-02T15:04"},
	})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	tn := strings.TrimPrefix(w.Header().Get("Location"), "/tickets/")
	pendingTicketID := agentIntQuery(t, db, `SELECT id FROM ticket WHERE tn = ?`, tn)
	assert.True(t, agentIntQuery(t, db, `SELECT until_time FROM ticket WHERE id = ?`, pendingTicketID) > 0)
	t.Cleanup(func() { coverDeleteTicketRows(t, db, pendingTicketID) })

	// A customer email (not user id) is resolved to the customer user record.
	cuLogin, cuEmail := coverCustomerUser(t, db, "accu2")
	w = agentFormCall(t, r, "POST", "/agent/tickets", url.Values{
		"subject":        {"email cov"},
		"body":           {"body"},
		"queue_id":       {fmt.Sprint(queueID)},
		"customer_email": {cuEmail},
	})
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	tn = strings.TrimPrefix(w.Header().Get("Location"), "/tickets/")
	emailTicketID := agentIntQuery(t, db, `SELECT id FROM ticket WHERE tn = ?`, tn)
	var custUser sql.NullString
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT customer_user_id FROM ticket WHERE id = ?`), emailTicketID).Scan(&custUser))
	assert.Equal(t, cuLogin, custUser.String, "email resolved to existing customer user login")
	t.Cleanup(func() {
		coverDeleteTicketRows(t, db, emailTicketID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM mail_queue WHERE recipient = ?`), cuEmail)
	})
}

func TestAgentTicketNoteFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "noteactor")
	queueID, _ := createIsolatedQueue(t, "notequeue")
	newState := coverStateIDByType(t, db, "new")
	openState := coverStateIDByType(t, db, "open")
	pendingState := coverStateIDByType(t, db, "pending reminder")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, "")
	_ = openState
	_ = pendingState

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/note", handleAgentTicketNote(db))
	})
	path := fmt.Sprintf("/tickets/%d/note", ticketID)

	// Validation.
	w := agentFormCall(t, r, "POST", path, url.Values{"body": {"   "}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Note body required")

	w = agentFormCall(t, r, "POST", "/tickets/abc/note", url.Values{"body": {"x"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid ticket id")

	w = agentFormCall(t, r, "POST", "/tickets/99999999/note", url.Values{"body": {"x"}})
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Ticket not found")

	// Successful internal note.
	w = agentFormCall(t, r, "POST", path, url.Values{"body": {"internal note body"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := adminFuncJSON(t, w)
	assert.Equal(t, true, body["success"])
	articleID := int(body["article_id"].(float64))
	assert.True(t, articleID > 0)

	assert.Equal(t, constants.CommunicationChannelInternal, agentIntQuery(t, db,
		`SELECT communication_channel_id FROM article WHERE id = ?`, articleID))
	assert.Equal(t, 0, agentIntQuery(t, db,
		`SELECT is_visible_for_customer FROM article WHERE id = ?`, articleID))
	assert.Equal(t, "Internal Note", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_subject FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}())
	assert.Equal(t, "internal note body", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_body FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}())
	assert.True(t, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ? AND name LIKE 'Internal note added%'`, ticketID) >= 1)
	assert.Equal(t, actorID, agentIntQuery(t, db, `SELECT change_by FROM ticket WHERE id = ?`, ticketID))

	// JSON body variant with custom subject and phone channel.
	w = agentJSONCall(t, r, "POST", path, `{"body":"json note body"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	jsonArticle := int(adminFuncJSON(t, w)["article_id"].(float64))
	assert.Equal(t, "json note body", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_body FROM article_data_mime WHERE article_id = ?`), jsonArticle).Scan(&s))
		return s
	}())

	// Invalid JSON is rejected.
	w = agentJSONCall(t, r, "POST", path, `{"body":`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid JSON format")

	// Channel and visibility flags.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"visible note"}, "communication_channel_id": {"2"},
		"is_visible_for_customer": {"1"}, "subject": {"Custom subj"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	visArticle := int(adminFuncJSON(t, w)["article_id"].(float64))
	assert.Equal(t, constants.CommunicationChannelPhone, agentIntQuery(t, db,
		`SELECT communication_channel_id FROM article WHERE id = ?`, visArticle))
	assert.Equal(t, 1, agentIntQuery(t, db,
		`SELECT is_visible_for_customer FROM article WHERE id = ?`, visArticle))
	assert.Equal(t, "Custom subj", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_subject FROM article_data_mime WHERE article_id = ?`), visArticle).Scan(&s))
		return s
	}())
	// The visible-note notification goroutine must not blow up without a customer.
	time.Sleep(50 * time.Millisecond)

	// Unknown channel falls back to internal.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"chan cov"}, "communication_channel_id": {"99"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	chanArticle := int(adminFuncJSON(t, w)["article_id"].(float64))
	assert.Equal(t, constants.CommunicationChannelInternal, agentIntQuery(t, db,
		`SELECT communication_channel_id FROM article WHERE id = ?`, chanArticle))

	// Time accounting.
	w = agentFormCall(t, r, "POST", path, url.Values{"body": {"timed note"}, "time_units": {"30"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM time_accounting WHERE ticket_id = ? AND time_unit = 30`, ticketID))

	// State change through the note.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"state note"}, "next_state_id": {fmt.Sprint(openState)},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, openState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.True(t, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ? AND name LIKE 'State%'`, ticketID) >= 1)

	// Pending state requires a parseable pending time.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"pend"}, "next_state_id": {fmt.Sprint(pendingState)},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Pending time required for pending states")

	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"pend"}, "next_state_id": {fmt.Sprint(pendingState)}, "pending_until": {"garbage"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid pending time format")

	w = agentFormCall(t, r, "POST", path, url.Values{
		"body": {"pend"}, "next_state_id": {fmt.Sprint(pendingState)}, "pending_until": {"2030-01-02T15:04"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pendingState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.True(t, agentIntQuery(t, db, `SELECT until_time FROM ticket WHERE id = ?`, ticketID) > 0)
	assert.True(t, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ? AND name LIKE 'Pending until%'`, ticketID) >= 1)

	// Unknown next state is rejected.
	w = agentFormCall(t, r, "POST", path, url.Values{"body": {"x"}, "next_state_id": {"999999"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid next state selection")
}

func TestAgentTicketStatusFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "statusactor")
	queueID, _ := createIsolatedQueue(t, "statusqueue")
	newState := coverStateIDByType(t, db, "new")
	openState := coverStateIDByType(t, db, "open")
	pendingState := coverStateIDByType(t, db, "pending reminder")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, "")

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/status", handleAgentTicketStatus(db))
	})
	path := fmt.Sprintf("/tickets/%d/status", ticketID)

	assert.Equal(t, http.StatusBadRequest,
		agentFormCall(t, r, "POST", path, url.Values{"status_id": {"abc"}}).Code)
	assert.Equal(t, http.StatusBadRequest,
		agentFormCall(t, r, "POST", "/tickets/abc/status", url.Values{"status_id": {"2"}}).Code)
	assert.Equal(t, http.StatusBadRequest,
		agentFormCall(t, r, "POST", path, url.Values{"status_id": {"999999"}}).Code,
		"unknown state is rejected")

	// Pending state without a time.
	w := agentFormCall(t, r, "POST", path, url.Values{"status_id": {fmt.Sprint(pendingState)}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Pending time is required for pending states")

	// Pending state with a malformed time.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"status_id": {fmt.Sprint(pendingState)}, "pending_until": {"nope"},
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid pending time format")

	// Pending state with a valid time.
	w = agentFormCall(t, r, "POST", path, url.Values{
		"status_id": {fmt.Sprint(pendingState)}, "pending_until": {"2030-01-02T15:04"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, pendingState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.True(t, agentIntQuery(t, db, `SELECT until_time FROM ticket WHERE id = ?`, ticketID) > 0)

	// Non-pending state clears until_time.
	w = agentFormCall(t, r, "POST", path, url.Values{"status_id": {fmt.Sprint(openState)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, openState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, ticketID))
	assert.Equal(t, 0, agentIntQuery(t, db, `SELECT until_time FROM ticket WHERE id = ?`, ticketID))

	// Missing ticket reports a failure (500) rather than pretending success.
	w = agentFormCall(t, r, "POST", "/tickets/99999999/status", url.Values{"status_id": {fmt.Sprint(openState)}})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestAgentTicketAssignAndPriorityFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "assignactor")
	targetID, _ := createIsolatedAgent(t, "assigntarget")
	queueID, _ := createIsolatedQueue(t, "assignqueue")
	newState := coverStateIDByType(t, db, "new")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, "")

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/assign", handleAgentTicketAssign(db))
		r.POST("/tickets/:id/priority", handleAgentTicketPriority(db))
	})
	assignPath := fmt.Sprintf("/tickets/%d/assign", ticketID)
	prioPath := fmt.Sprintf("/tickets/%d/priority", ticketID)

	// Assign validation.
	w := agentFormCall(t, r, "POST", assignPath, url.Values{})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "No agent selected")
	w = agentFormCall(t, r, "POST", assignPath, url.Values{"user_id": {"abc"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid agent ID")
	w = agentFormCall(t, r, "POST", assignPath, url.Values{"user_id": {"999999"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Agent not found")
	w = agentFormCall(t, r, "POST", "/tickets/99999999/assign", url.Values{"user_id": {fmt.Sprint(targetID)}})
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Assign succeeds and updates the responsible user.
	w = agentFormCall(t, r, "POST", assignPath, url.Values{"user_id": {fmt.Sprint(targetID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])
	assert.Equal(t, targetID, agentIntQuery(t, db, `SELECT responsible_user_id FROM ticket WHERE id = ?`, ticketID))

	// Priority validation and update.
	w = agentFormCall(t, r, "POST", prioPath, url.Values{"priority_id": {"abc"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = agentFormCall(t, r, "POST", prioPath, url.Values{"priority_id": {"999999"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Priority not found")
	w = agentFormCall(t, r, "POST", "/tickets/99999999/priority", url.Values{"priority_id": {"4"}})
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = agentFormCall(t, r, "POST", prioPath, url.Values{"priority_id": {"4"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 4, agentIntQuery(t, db, `SELECT ticket_priority_id FROM ticket WHERE id = ?`, ticketID))
}

func TestAgentTicketQueueMoveFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "moveactor")
	queueID, _ := createIsolatedQueue(t, "movequeue")
	targetQueueID, _ := createIsolatedQueue(t, "movetarget")
	newState := coverStateIDByType(t, db, "new")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, "")

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/queue", handleAgentTicketQueue(db))
	})
	path := fmt.Sprintf("/tickets/%d/queue", ticketID)

	// Invalid queue id.
	w := agentFormCall(t, r, "POST", path, url.Values{"queue_id": {"abc"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid queue")
	w = agentFormCall(t, r, "POST", path, url.Values{"queue_id": {"999999"}})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid queue")

	// Without move_into on the target queue's group the move is refused.
	w = agentFormCall(t, r, "POST", path, url.Values{"queue_id": {fmt.Sprint(targetQueueID)}})
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "No permission to move tickets into this queue")
	assert.Equal(t, queueID, agentIntQuery(t, db, `SELECT queue_id FROM ticket WHERE id = ?`, ticketID))

	// With access the ticket moves.
	coverGrantQueueAccess(t, db, actorID, 1, "rw") // isolated queues live in group 1
	w = agentFormCall(t, r, "POST", path, url.Values{"queue_id": {fmt.Sprint(targetQueueID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, targetQueueID, agentIntQuery(t, db, `SELECT queue_id FROM ticket WHERE id = ?`, ticketID))
}

func TestAgentTicketMergeFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "mergeactor")
	queueID, _ := createIsolatedQueue(t, "mergequeue")
	newState := coverStateIDByType(t, db, "new")
	sourceID, sourceTN := coverTicketRow(t, db, queueID, newState, "")
	targetID, targetTN := coverTicketRow(t, db, queueID, newState, "")
	coverGrantQueueAccess(t, db, actorID, 1, "rw")
	mergedState := agentIntQuery(t, db, `SELECT id FROM ticket_state WHERE name = 'merged'`)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/merge", handleAgentTicketMerge(db))
	})
	path := fmt.Sprintf("/tickets/%d/merge", sourceID)

	// Validation.
	assert.Equal(t, http.StatusBadRequest,
		agentFormCall(t, r, "POST", "/tickets/abc/merge", url.Values{"target_tn": {targetTN}}).Code)
	w := agentFormCall(t, r, "POST", path, url.Values{})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Target ticket number required")
	w = agentFormCall(t, r, "POST", path, url.Values{"target_tn": {"COVNOPE999"}})
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Target ticket not found")

	// An agent without read access on the target gets 404 (existence hidden).
	otherID, _ := createIsolatedAgent(t, "mergeother")
	rNoAccess := adminFuncRouter(t, otherID, func(r *gin.Engine) {
		r.POST("/tickets/:id/merge", handleAgentTicketMerge(db))
	})
	w = agentFormCall(t, rNoAccess, "POST", path, url.Values{"target_tn": {targetTN}})
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, newState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, sourceID),
		"source untouched when merge is refused")

	// Successful merge: articles move, source closes as merged.
	_, _ = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO article (ticket_id, article_sender_type_id, communication_channel_id,
			is_visible_for_customer, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 3, 0, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), sourceID)
	w = agentFormCall(t, r, "POST", path, url.Values{"target_tn": {targetTN}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	assert.Equal(t, targetTN, resp["target_ticket"])
	assert.Equal(t, 0, agentCountQuery(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, sourceID),
		"source articles moved to target")
	assert.Equal(t, mergedState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, sourceID))
	assert.True(t, agentCountQuery(t, db,
		`SELECT COUNT(*) FROM ticket_history WHERE ticket_id = ? AND name LIKE '%merge%'`, targetID) >= 1,
		"merge recorded on target")
	_ = sourceTN
}

func TestBulkTicketMergeFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "bmergeactor")
	queueID, _ := createIsolatedQueue(t, "bmergequeue")
	// A queue in a group the actor is not a member of: isolated queues land
	// in group 1, so this one gets its own group to stay unreachable.
	otherGroupID, _ := createIsolatedGroup(t, "bmergegroup")
	otherQueueName := fmt.Sprintf("bmergeother_%d", time.Now().UnixNano())
	var otherQueueID64 int64
	otherQueueID64, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id, unlock_timeout,
			follow_up_id, follow_up_lock, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 1, 1, 1, 0, 1, 0, 'isolated unreachable queue', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), otherQueueName, otherGroupID)
	require.NoError(t, err)
	otherQueueID := int(otherQueueID64)
	t.Cleanup(func() { deleteIsolatedRows(t, otherQueueID, queueCleanup) })
	newState := coverStateIDByType(t, db, "new")
	targetID, _ := coverTicketRow(t, db, queueID, newState, "")
	src1ID, _ := coverTicketRow(t, db, queueID, newState, "")
	src2ID, _ := coverTicketRow(t, db, otherQueueID, newState, "") // no access for the actor
	coverGrantQueueAccess(t, db, actorID, 1, "rw")
	mergedState := agentIntQuery(t, db, `SELECT id FROM ticket_state WHERE name = 'merged'`)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/agent/tickets/bulk-merge", handleBulkTicketMerge(db))
	})

	// Validation.
	w := adminFuncCall(t, r, "POST", "/agent/tickets/bulk-merge",
		fmt.Sprintf(`{"ticket_ids":[],"target_ticket_id":%d}`, targetID))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "No tickets selected")
	w = adminFuncCall(t, r, "POST", "/agent/tickets/bulk-merge",
		fmt.Sprintf(`{"ticket_ids":[%d],"target_ticket_id":0}`, src1ID))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid target ticket")
	w = adminFuncCall(t, r, "POST", "/agent/tickets/bulk-merge",
		fmt.Sprintf(`{"ticket_ids":[%d],"target_ticket_id":%d}`, targetID, targetID))
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "No source tickets to merge")

	// Partial success: src1 merges, src2 is reported as not found.
	w = adminFuncCall(t, r, "POST", "/agent/tickets/bulk-merge",
		fmt.Sprintf(`{"ticket_ids":[%d,%d],"target_ticket_id":%d}`, src1ID, src2ID, targetID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, false, resp["success"], "partial failure marks the whole result unsuccessful")
	assert.Equal(t, float64(2), resp["total"])
	assert.Equal(t, float64(1), resp["succeeded"])
	assert.Equal(t, float64(1), resp["failed"])
	errs, ok := resp["errors"].([]any)
	require.True(t, ok)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "not found")

	assert.Equal(t, 0, agentCountQuery(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, src1ID))
	assert.Equal(t, mergedState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, src1ID))
	assert.Equal(t, newState, agentIntQuery(t, db, `SELECT ticket_state_id FROM ticket WHERE id = ?`, src2ID),
		"inaccessible source left alone")

	// Missing ticket in the accessible set is reported, not fatal.
	src3ID, _ := coverTicketRow(t, db, queueID, newState, "")
	_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket WHERE id = ?`), src3ID)
	w = adminFuncCall(t, r, "POST", "/agent/tickets/bulk-merge",
		fmt.Sprintf(`{"ticket_ids":[%d],"target_ticket_id":%d}`, src3ID, targetID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp = adminFuncJSON(t, w)
	assert.Equal(t, float64(0), resp["succeeded"])
	assert.Equal(t, float64(1), resp["failed"])
}

func TestGetBulkActionOptionsFunctional(t *testing.T) {
	db := isolatedDB(t)
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/agent/tickets/bulk-options", handleGetBulkActionOptions(db))
	})

	w := adminFuncCall(t, r, "GET", "/agent/tickets/bulk-options?type=status", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	states, ok := adminFuncJSON(t, w)["states"].([]any)
	require.True(t, ok)
	assert.True(t, len(states) > 0)
	var sawPending bool
	for _, s := range states {
		m := s.(map[string]any)
		if m["name"] == "pending reminder" {
			assert.Equal(t, true, m["isPending"])
			sawPending = true
		}
	}
	assert.True(t, sawPending, "pending states flagged")

	w = adminFuncCall(t, r, "GET", "/agent/tickets/bulk-options?type=priority", "")
	require.Equal(t, http.StatusOK, w.Code)
	prios, ok := adminFuncJSON(t, w)["priorities"].([]any)
	require.True(t, ok)
	assert.True(t, len(prios) >= 5)

	w = adminFuncCall(t, r, "GET", "/agent/tickets/bulk-options?type=queue", "")
	require.Equal(t, http.StatusOK, w.Code)
	queues, ok := adminFuncJSON(t, w)["queues"].([]any)
	require.True(t, ok)
	assert.True(t, len(queues) > 0)

	w = adminFuncCall(t, r, "GET", "/agent/tickets/bulk-options?type=agent", "")
	require.Equal(t, http.StatusOK, w.Code)
	agents, ok := adminFuncJSON(t, w)["agents"].([]any)
	require.True(t, ok)
	assert.True(t, len(agents) > 0)

	w = adminFuncCall(t, r, "GET", "/agent/tickets/bulk-options?type=bogus", "")
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "Invalid action type")
}

func TestAgentTicketPhoneFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "phoneactor")
	queueID, _ := createIsolatedQueue(t, "phonequeue")
	newState := coverStateIDByType(t, db, "new")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, "")

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/phone", handleAgentTicketPhone(db))
	})

	assert.Equal(t, http.StatusBadRequest,
		agentFormCall(t, r, "POST", "/tickets/abc/phone", url.Values{"body": {"x"}}).Code)

	w := agentFormCall(t, r, "POST", fmt.Sprintf("/tickets/%d/phone", ticketID), url.Values{"body": {"called customer"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	articleID := int(adminFuncJSON(t, w)["article_id"].(float64))
	assert.Equal(t, constants.CommunicationChannelPhone, agentIntQuery(t, db,
		`SELECT communication_channel_id FROM article WHERE id = ?`, articleID))
	assert.Equal(t, 1, agentIntQuery(t, db,
		`SELECT is_visible_for_customer FROM article WHERE id = ?`, articleID))
	assert.Equal(t, "Phone call note", func() string {
		var s string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT a_subject FROM article_data_mime WHERE article_id = ?`), articleID).Scan(&s))
		return s
	}())

	// A missing ticket fails the article FK: the handler must not claim success.
	w = agentFormCall(t, r, "POST", "/tickets/99999999/phone", url.Values{"body": {"x"}})
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestGetTicketTemplateVariablesFunctional(t *testing.T) {
	db := isolatedDB(t)
	queueID, queueName := createIsolatedQueue(t, "tmplqueue")
	newState := coverStateIDByType(t, db, "new")
	ticketID, tn := coverTicketRow(t, db, queueID, newState, "")

	vars := GetTicketTemplateVariables(ticketID)
	assert.Equal(t, tn, vars["TICKET_TicketNumber"])
	assert.Equal(t, "cover ticket", vars["TICKET_Title"])
	assert.Equal(t, queueName, vars["TICKET_Queue"])
	assert.Equal(t, "", vars["CUSTOMER_UserFirstname"])

	missing := GetTicketTemplateVariables(99999999)
	assert.Empty(t, missing)
}

func TestHandleTicketCustomerUsersFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "cuactor")
	queueID, _ := createIsolatedQueue(t, "cuqueue")
	newState := coverStateIDByType(t, db, "new")
	cuLogin, cuEmail := coverCustomerUser(t, db, "cuticket")
	ticketID, _ := coverTicketRow(t, db, queueID, newState, cuLogin)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/tickets/:id/customer-users", handleTicketCustomerUsers(db))
	})

	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/tickets/%d/customer-users", ticketID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	assert.Equal(t, cuLogin, resp["current"])
	options, ok := resp["customer_users"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, options)
	var current map[string]any
	for _, o := range options {
		m := o.(map[string]any)
		if m["login"] == cuLogin {
			current = m
		}
	}
	require.NotNil(t, current, "fixture customer user listed")
	assert.Equal(t, true, current["is_current"])
	assert.Equal(t, cuEmail, current["email"])

	// A ticket without a customer still answers: no current customer is
	// marked, and the list is not filtered to one company.
	ticketID2, _ := coverTicketRow(t, db, queueID, newState, "")
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/tickets/%d/customer-users", ticketID2), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp = adminFuncJSON(t, w)
	assert.Equal(t, "", resp["current"])
	options2, ok := resp["customer_users"].([]any)
	require.True(t, ok)
	for _, o := range options2 {
		assert.Equal(t, false, o.(map[string]any)["is_current"])
	}
}
