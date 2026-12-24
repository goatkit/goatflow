package api

// Functional coverage for agent/ticket/customer/API-token/plugin handlers:
// every assertion checks DB state or HTTP semantics, including ownership and
// queue-scoping negatives. Handlers are invoked directly with the context the
// auth middleware would set, so middleware-only behaviour is not re-tested.

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/service"
)

func covDB(t *testing.T) *sql.DB {
	t.Helper()
	return getTestDB(t)
}

func covLookupID(t *testing.T, db *sql.DB, table, name string) int {
	t.Helper()
	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM "+table+" WHERE name = ? AND valid_id = 1"), name).Scan(&id))
	return id
}

func covTicketField(t *testing.T, db *sql.DB, ticketID int, col string) int {
	t.Helper()
	var v int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT "+col+" FROM ticket WHERE id = ?"), ticketID).Scan(&v))
	return v
}

func covTicketFieldStr(t *testing.T, db *sql.DB, ticketID int, col string) string {
	t.Helper()
	var v string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT "+col+" FROM ticket WHERE id = ?"), ticketID).Scan(&v))
	return v
}

func covServeForm(method, route, url, body string, ctx map[string]any, h gin.HandlerFunc) *httptest.ResponseRecorder {
	return serveWriteTest(method, route, url, "application/x-www-form-urlencoded", body, ctx, h)
}

func covServeJSON(method, route, url, body string, ctx map[string]any, h gin.HandlerFunc) *httptest.ResponseRecorder {
	return serveWriteTest(method, route, url, "application/json", body, ctx, h)
}

func covJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m), w.Body.String())
	return m
}

func TestCovAgentTicketStatus(t *testing.T) {
	db := covDB(t)
	openID := covLookupID(t, db, "ticket_state", "open")
	pendingID := covLookupID(t, db, "ticket_state", "pending reminder")
	ctx := map[string]any{"user_id": uint(1), "user_role": "Admin"}
	id := createWriteTestTicket(t, db, nil)

	w := covServeForm("POST", "/tickets/:id/status", fmt.Sprintf("/tickets/%d/status", id),
		"status_id="+strconv.Itoa(openID), ctx, handleAgentTicketStatus(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, openID, covTicketField(t, db, id, "ticket_state_id"))
	require.Equal(t, 1, covTicketField(t, db, id, "change_by"))

	w = covServeForm("POST", "/tickets/:id/status", fmt.Sprintf("/tickets/%d/status", id),
		"status_id="+strconv.Itoa(pendingID), ctx, handleAgentTicketStatus(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, openID, covTicketField(t, db, id, "ticket_state_id"))

	w = covServeForm("POST", "/tickets/:id/status", fmt.Sprintf("/tickets/%d/status", id),
		"status_id="+strconv.Itoa(pendingID)+"&pending_until=2030-01-02T15:04", ctx, handleAgentTicketStatus(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, pendingID, covTicketField(t, db, id, "ticket_state_id"))
	require.Greater(t, covTicketField(t, db, id, "until_time"), 0)

	w = covServeForm("POST", "/tickets/:id/status", fmt.Sprintf("/tickets/%d/status", id),
		"status_id=999999", ctx, handleAgentTicketStatus(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, pendingID, covTicketField(t, db, id, "ticket_state_id"))
	w = covServeForm("POST", "/tickets/:id/status", fmt.Sprintf("/tickets/%d/status", id),
		"status_id=abc", ctx, handleAgentTicketStatus(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestCovAgentTicketAssignAndPriority(t *testing.T) {
	db := covDB(t)
	assignee, _ := createIsolatedAgent(t, "covassign")
	highID := covLookupID(t, db, "ticket_priority", "4 high")
	ctx := map[string]any{"user_id": uint(1), "user_role": "Admin"}
	id := createWriteTestTicket(t, db, nil)

	w := covServeForm("POST", "/tickets/:id/assign", fmt.Sprintf("/tickets/%d/assign", id),
		"user_id="+strconv.Itoa(assignee), ctx, handleAgentTicketAssign(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, assignee, covTicketField(t, db, id, "responsible_user_id"))
	require.Equal(t, 1, covTicketField(t, db, id, "change_by"))

	w = covServeForm("POST", "/tickets/:id/assign", fmt.Sprintf("/tickets/%d/assign", id),
		"user_id=999999", ctx, handleAgentTicketAssign(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, assignee, covTicketField(t, db, id, "responsible_user_id"))

	w = covServeForm("POST", "/tickets/:id/assign", fmt.Sprintf("/tickets/%d/assign", id), "", ctx, handleAgentTicketAssign(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = covServeForm("POST", "/tickets/:id/assign", "/tickets/999999/assign",
		"user_id="+strconv.Itoa(assignee), ctx, handleAgentTicketAssign(db))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = covServeForm("POST", "/tickets/:id/priority", fmt.Sprintf("/tickets/%d/priority", id),
		"priority_id="+strconv.Itoa(highID), ctx, handleAgentTicketPriority(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, highID, covTicketField(t, db, id, "ticket_priority_id"))

	w = covServeForm("POST", "/tickets/:id/priority", fmt.Sprintf("/tickets/%d/priority", id),
		"priority_id=999999", ctx, handleAgentTicketPriority(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, highID, covTicketField(t, db, id, "ticket_priority_id"))

	w = covServeForm("POST", "/tickets/:id/priority", "/tickets/999999/priority",
		"priority_id="+strconv.Itoa(highID), ctx, handleAgentTicketPriority(db))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCovHandleAssignTicketAPI(t *testing.T) {
	db := covDB(t)
	assignee, _ := createIsolatedAgent(t, "covapiassign")
	ctx := map[string]any{"user_id": uint(1), "user_role": "Admin"}
	id := createWriteTestTicket(t, db, nil)

	w := covServeJSON("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id),
		fmt.Sprintf(`{"assigned_to": %d, "comment": "taking over"}`, assignee), ctx, HandleAssignTicketAPI)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, assignee, covTicketField(t, db, id, "responsible_user_id"))
	require.True(t, covJSON(t, w)["success"] == true, w.Body.String())

	w = covServeJSON("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id),
		`{"assigned_to": 999999}`, ctx, HandleAssignTicketAPI)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, assignee, covTicketField(t, db, id, "responsible_user_id"))

	w = covServeJSON("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id), `{}`, ctx, HandleAssignTicketAPI)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = covServeJSON("POST", "/:id/assign", "/999999/assign",
		fmt.Sprintf(`{"assigned_to": %d}`, assignee), ctx, HandleAssignTicketAPI)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	w = covServeJSON("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id),
		fmt.Sprintf(`{"assigned_to": %d}`, assignee), map[string]any{}, HandleAssignTicketAPI)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())
}

func TestCovTicketActionHandlersAssignAndStatus(t *testing.T) {
	db := covDB(t)
	assignee, _ := createIsolatedAgent(t, "covactassign")
	ctx := map[string]any{"user_id": uint(1), "user_role": "Admin"}
	id := createWriteTestTicket(t, db, nil)

	w := covServeForm("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id),
		"user_id="+strconv.Itoa(assignee), ctx, handleAssignTicket)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, assignee, covTicketField(t, db, id, "user_id"))
	require.Equal(t, assignee, covTicketField(t, db, id, "responsible_user_id"))

	w = covServeForm("POST", "/:id/assign", "/999999/assign",
		"user_id="+strconv.Itoa(assignee), ctx, handleAssignTicket)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	w = covServeForm("POST", "/:id/assign", fmt.Sprintf("/%d/assign", id),
		"user_id="+strconv.Itoa(assignee), map[string]any{}, handleAssignTicket)
	require.Equal(t, http.StatusUnauthorized, w.Code, w.Body.String())

	openID := covLookupID(t, db, "ticket_state", "open")
	w = covServeForm("POST", "/:id/status", fmt.Sprintf("/%d/status", id), "status=open", ctx, handleUpdateTicketStatus)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, openID, covTicketField(t, db, id, "ticket_state_id"))

	w = covServeForm("POST", "/:id/status", fmt.Sprintf("/%d/status", id), "status=pending reminder", ctx, handleUpdateTicketStatus)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, openID, covTicketField(t, db, id, "ticket_state_id"))

	w = covServeForm("POST", "/:id/status", fmt.Sprintf("/%d/status", id), "status=no-such-state", ctx, handleUpdateTicketStatus)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, openID, covTicketField(t, db, id, "ticket_state_id"))
}

func TestCovBulkPriorityAndStatus(t *testing.T) {
	db := covDB(t)
	adminID, _ := createIsolatedAgent(t, "covbulkadmin")
	grantAdminGroupMembership(t, adminID)
	ctx := map[string]any{"user_id": uint(adminID), "user_role": "Admin"}
	highID := covLookupID(t, db, "ticket_priority", "4 high")
	openID := covLookupID(t, db, "ticket_state", "open")
	id1 := createWriteTestTicket(t, db, nil)
	id2 := createWriteTestTicket(t, db, nil)

	w := covServeJSON("POST", "/bulk/priority", "/bulk/priority",
		fmt.Sprintf(`{"ticket_ids": [%d, %d], "priority_id": %d}`, id1, id2, highID), ctx, handleBulkTicketPriority(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	res := covJSON(t, w)
	require.Equal(t, float64(2), res["succeeded"])
	require.Equal(t, highID, covTicketField(t, db, id1, "ticket_priority_id"))
	require.Equal(t, highID, covTicketField(t, db, id2, "ticket_priority_id"))

	w = covServeJSON("POST", "/bulk/priority", "/bulk/priority",
		fmt.Sprintf(`{"ticket_ids": [%d], "priority_id": 999999}`, id1), ctx, handleBulkTicketPriority(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = covServeJSON("POST", "/bulk/priority", "/bulk/priority",
		fmt.Sprintf(`{"ticket_ids": [], "priority_id": %d}`, highID), ctx, handleBulkTicketPriority(db))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = covServeJSON("POST", "/bulk/status", "/bulk/status",
		fmt.Sprintf(`{"ticket_ids": [%d, 999999], "status_id": %d}`, id1, openID), ctx, handleBulkTicketStatus(db))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	res = covJSON(t, w)
	require.Equal(t, float64(1), res["succeeded"])
	require.Equal(t, float64(1), res["failed"])
	require.Equal(t, openID, covTicketField(t, db, id1, "ticket_state_id"))
}

func covMultipart(t *testing.T, fields map[string]string, filename, content string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		require.NoError(t, mw.WriteField(k, v))
	}
	if filename != "" {
		part, err := mw.CreateFormFile("attachment", filename)
		require.NoError(t, err)
		_, err = io.WriteString(part, content)
		require.NoError(t, err)
	}
	require.NoError(t, mw.Close())
	return &buf, mw.FormDataContentType()
}

func TestCovCreateTicketWithAttachments(t *testing.T) {
	db := covDB(t)
	// Seeded admin user 1 passes the create-queue authz check; acting as an
	// isolated agent would leave its id stamped on the created article.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/tickets", func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Set("user_role", "Admin")
		c.Next()
	}, handleCreateTicketWithAttachments)

	body, ct := covMultipart(t, map[string]string{
		"title": "Cov create with log", "customer_email": "cov-customer@example.test",
		"body": "Something broke, see attached log", "priority": "4 high", "queue_id": "1",
	}, "error.log", "ERROR: boom\n")
	req := httptest.NewRequest("POST", "/tickets", body)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	resp := covJSON(t, w)
	require.True(t, resp["success"] == true)
	newID := int(resp["id"].(float64))
	t.Cleanup(func() { purgeWriteTestTicket(db, newID) })
	require.Equal(t, "Cov create with log", covTicketFieldStr(t, db, newID, "title"))
	require.Equal(t, covLookupID(t, db, "ticket_priority", "4 high"), covTicketField(t, db, newID, "ticket_priority_id"))
	require.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, newID))
	require.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM article a JOIN article_data_mime m ON m.article_id = a.id WHERE a.ticket_id = ? AND m.a_body LIKE '%Something broke%'`, newID))
	if atts, ok := resp["attachments"]; ok {
		require.Len(t, atts.([]any), 1)
	}

	body, ct = covMultipart(t, map[string]string{
		"title": "No body", "customer_email": "cov-customer@example.test",
	}, "", "")
	req = httptest.NewRequest("POST", "/tickets", body)
	req.Header.Set("Content-Type", ct)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Body is required")
}

func TestCovCustomerTicketViewAndReplyScoping(t *testing.T) {
	db := covDB(t)
	setupTemplateRenderer(t)
	login := fmt.Sprintf("cov-cust-%d@example.test", os.Getpid()*1000+len(t.Name()))
	_ = custAttInsertCustomer(t, db, login)
	otherLogin := fmt.Sprintf("cov-other-%d@example.test", os.Getpid()*2000+len(t.Name()))
	_ = custAttInsertCustomer(t, db, otherLogin)
	tn := fmt.Sprintf("COV%d", os.Getpid())
	ticketID := custAttInsertTicket(t, db, tn, login)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/customer/tickets/:id", func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		c.Next()
	}, handleCustomerTicketView(db))
	r.POST("/customer/tickets/:id/reply", func(c *gin.Context) {
		c.Set("username", login)
		c.Set("user_role", "Customer")
		c.Next()
	}, handleCustomerTicketReply(db))

	req := httptest.NewRequest("GET", fmt.Sprintf("/customer/tickets/%d", ticketID), nil)
	req.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), tn)

	r2 := gin.New()
	r2.GET("/customer/tickets/:id", func(c *gin.Context) {
		c.Set("username", otherLogin)
		c.Set("user_role", "Customer")
		c.Next()
	}, handleCustomerTicketView(db))
	req = httptest.NewRequest("GET", fmt.Sprintf("/customer/tickets/%d", ticketID), nil)
	req.Header.Set("Accept", "application/json")
	w = httptest.NewRecorder()
	r2.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	pendingID := covLookupID(t, db, "ticket_state", "pending reminder")
	_, err := db.Exec(database.ConvertPlaceholders(`UPDATE ticket SET ticket_state_id = ? WHERE id = ?`), pendingID, ticketID)
	require.NoError(t, err)
	articlesBefore := countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID)

	req = httptest.NewRequest("POST", fmt.Sprintf("/customer/tickets/%d/reply", ticketID),
		strings.NewReader("message=customer+follow-up+message"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusSeeOther, w.Code, w.Body.String())
	require.Contains(t, w.Header().Get("Location"), fmt.Sprintf("/customer/tickets/%d", ticketID))
	require.Equal(t, articlesBefore+1, countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))
	require.Equal(t, covLookupID(t, db, "ticket_state", "open"), covTicketField(t, db, ticketID, "ticket_state_id"))
	require.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM article a JOIN article_data_mime m ON m.article_id = a.id WHERE a.ticket_id = ? AND m.a_body = 'customer follow-up message' AND a.is_visible_for_customer = 1`, ticketID))

	before := countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID)
	req = httptest.NewRequest("POST", fmt.Sprintf("/customer/tickets/%d/reply", ticketID),
		strings.NewReader("message="))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Equal(t, before, countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))

	r3 := gin.New()
	r3.POST("/customer/tickets/:id/reply", func(c *gin.Context) {
		c.Set("username", otherLogin)
		c.Set("user_role", "Customer")
		c.Next()
	}, handleCustomerTicketReply(db))
	req = httptest.NewRequest("POST", fmt.Sprintf("/customer/tickets/%d/reply", ticketID),
		strings.NewReader("message=should+not+appear"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	r3.ServeHTTP(w, req)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, before, countRows(t, db, `SELECT COUNT(*) FROM article WHERE ticket_id = ?`, ticketID))
}

func covTokenService(t *testing.T) *service.APITokenService {
	t.Helper()
	db := covDB(t)
	prev := apiTokenService
	SetAPITokenService(service.NewAPITokenService(db))
	t.Cleanup(func() { apiTokenService = prev })
	return apiTokenService
}

func covTokenRow(t *testing.T, db *sql.DB, id int64) (revoked bool, scopes string) {
	t.Helper()
	var rev sql.NullTime
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT revoked_at, scopes FROM user_api_tokens WHERE id = ?`), id).Scan(&rev, &scopes))
	return rev.Valid, scopes
}

func TestCovAPITokenMintRevokeAndScopeCeilings(t *testing.T) {
	covTokenService(t)
	db := covDB(t)
	agentID, _ := createIsolatedAgent(t, "covtoken")
	otherID, _ := createIsolatedAgent(t, "covtokenother")
	agentCtx := map[string]any{"user_id": uint(agentID), "user_role": "User"}

	w := covServeJSON("POST", "/tokens", "/tokens",
		`{"name": "bad", "scopes": ["admin:users"], "expires_in": "30d"}`, agentCtx, HandleCreateToken)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	require.Equal(t, 0, countRows(t, db, `SELECT COUNT(*) FROM user_api_tokens WHERE user_id = ? AND user_type = 'agent' AND name = 'bad'`, agentID))

	w = covServeJSON("POST", "/tokens", "/tokens",
		`{"name": "cov-own", "scopes": ["tickets:read"], "expires_in": "30d"}`, agentCtx, HandleCreateToken)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	resp := covJSON(t, w)
	tokenID := int64(resp["id"].(float64))
	require.NotEmpty(t, resp["token"])
	revoked, scopes := covTokenRow(t, db, tokenID)
	require.False(t, revoked)
	require.Contains(t, scopes, "tickets:read")

	scopedCtx := map[string]any{"user_id": uint(agentID), "user_role": "User",
		"api_token": &platformmodels.APIToken{Scopes: []string{"tickets:read"}}}
	w = covServeJSON("POST", "/tokens", "/tokens",
		`{"name": "esc", "scopes": ["tickets:write"], "expires_in": "30d"}`, scopedCtx, HandleCreateToken)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = covServeJSON("POST", "/tokens", "/tokens",
		`{"name": "full", "scopes": [], "expires_in": "30d"}`, scopedCtx, HandleCreateToken)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = covServeJSON("POST", "/tokens", "/tokens",
		`{"name": "within", "scopes": ["tickets:read"], "expires_in": "30d"}`, scopedCtx, HandleCreateToken)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = covServeJSON("DELETE", "/tokens/:id", fmt.Sprintf("/tokens/%d", tokenID),
		"", map[string]any{"user_id": uint(otherID), "user_role": "User"}, HandleRevokeToken)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	revoked, _ = covTokenRow(t, db, tokenID)
	require.False(t, revoked)

	w = covServeJSON("DELETE", "/tokens/:id", fmt.Sprintf("/tokens/%d", tokenID),
		"", agentCtx, HandleRevokeToken)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	revoked, _ = covTokenRow(t, db, tokenID)
	require.True(t, revoked)

	w = covServeJSON("DELETE", "/tokens/:id", fmt.Sprintf("/tokens/%d", tokenID),
		"", agentCtx, HandleRevokeToken)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCovAdminAPITokenHandlers(t *testing.T) {
	covTokenService(t)
	db := covDB(t)
	targetID, _ := createIsolatedAgent(t, "covadmtarget")
	adminCtx := map[string]any{"user_id": uint(1), "user_role": "Admin"}

	w := covServeJSON("POST", "/users/:userId/tokens", fmt.Sprintf("/users/%d/tokens", targetID),
		`{"name": "admin-minted", "scopes": ["tickets:read"], "expires_in": "30d"}`, adminCtx, HandleAdminCreateTargetToken)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	tokenID := int64(covJSON(t, w)["id"].(float64))
	require.Equal(t, 1, countRows(t, db, `SELECT COUNT(*) FROM user_api_tokens WHERE id = ? AND user_id = ? AND user_type = 'agent'`, tokenID, targetID))

	w = covServeJSON("POST", "/users/:userId/tokens", fmt.Sprintf("/users/%d/tokens", targetID),
		`{"name": "x", "scopes": ["bogus:scope"], "expires_in": "30d"}`, adminCtx, HandleAdminCreateTargetToken)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	custID := custAttInsertCustomer(t, db, fmt.Sprintf("cov-adm-cust-%d@example.test", os.Getpid()))
	w = covServeJSON("POST", "/customer-users/:customerId/tokens", fmt.Sprintf("/customer-users/%d/tokens", custID),
		`{"name": "x", "scopes": ["admin:users"], "expires_in": "30d"}`, adminCtx, HandleAdminCreateTargetToken)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = covServeJSON("GET", "/tokens", "/tokens", "", adminCtx, HandleAdminListAllTokens)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NotContains(t, w.Body.String(), "token_hash")

	otherID, _ := createIsolatedAgent(t, "covadmother")
	w = covServeJSON("DELETE", "/users/:userId/tokens/:tokenId", fmt.Sprintf("/users/%d/tokens/%d", otherID, tokenID),
		"", adminCtx, HandleAdminRevokeTargetToken)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	revoked, _ := covTokenRow(t, db, tokenID)
	require.False(t, revoked)
	w = covServeJSON("DELETE", "/users/:userId/tokens/:tokenId", fmt.Sprintf("/users/%d/tokens/%d", targetID, tokenID),
		"", adminCtx, HandleAdminRevokeTargetToken)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	revoked, _ = covTokenRow(t, db, tokenID)
	require.True(t, revoked)

	w = covServeJSON("DELETE", "/tokens/:id", fmt.Sprintf("/tokens/%d", tokenID),
		"", adminCtx, HandleAdminRevokeToken)
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
}

func TestCovPluginEnableDisable(t *testing.T) {
	_, mgr := setupPluginTestRouter(t)
	prev := pluginManager
	t.Cleanup(func() { pluginManager = prev })
	require.True(t, mgr.IsEnabled("hello"))

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/plugins/:name/disable", HandlePluginDisable)
	r.POST("/plugins/:name/enable", HandlePluginEnable)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/hello/disable", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.False(t, mgr.IsEnabled("hello"))

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/hello/enable", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.True(t, mgr.IsEnabled("hello"))

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/nope/disable", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	require.True(t, mgr.IsEnabled("hello"))

	pluginManager = nil
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/hello/disable", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code, w.Body.String())
	_ = plugin.NewManager(nil)
}

func TestCovPluginPolicy(t *testing.T) {
	_, mgr := setupPluginTestRouter(t)
	prev := pluginManager
	t.Cleanup(func() { pluginManager = prev })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/plugins/:name/policy", HandlePluginPolicyGet)
	r.PUT("/plugins/:name/policy", HandlePluginPolicyUpdate)
	r.DELETE("/plugins/:name/policy", HandlePluginPolicyReset)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/plugins/hello/policy", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `"name":"hello"`)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/plugins/nope/policy", nil))
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	before, ok := mgr.GetPolicy("hello")
	require.True(t, ok)
	req := httptest.NewRequest("PUT", "/plugins/hello/policy", strings.NewReader(`{"memory_mb": 8}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	after, _ := mgr.GetPolicy("hello")
	require.Equal(t, before, after)

	req = httptest.NewRequest("PUT", "/plugins/hello/policy", strings.NewReader(`{"cpu_millis": 500, "status": "approved"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	after, _ = mgr.GetPolicy("hello")
	require.Equal(t, 500, after.CPUMillis)
	require.Equal(t, "approved", after.Status)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/plugins/hello/policy", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.False(t, mgr.HasStoredPolicy("hello"))
}

func TestCovPluginUploadValidation(t *testing.T) {
	dir := t.TempDir()
	prevDir := pluginDir
	SetPluginDir(dir)
	t.Cleanup(func() { SetPluginDir(prevDir) })

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/plugins/upload", HandlePluginUpload)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/upload", nil))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("plugin", "evil.exe")
	require.NoError(t, err)
	_, err = io.WriteString(part, "MZ fake")
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req := httptest.NewRequest("POST", "/plugins/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	entries, _ := os.ReadDir(dir)
	require.Empty(t, entries)

	buf.Reset()
	mw = multipart.NewWriter(&buf)
	part, err = mw.CreateFormFile("plugin", "not-a-plugin.zip")
	require.NoError(t, err)
	_, err = io.WriteString(part, "PK not a real package")
	require.NoError(t, err)
	require.NoError(t, mw.Close())
	req = httptest.NewRequest("POST", "/plugins/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Invalid plugin package")
	entries, _ = os.ReadDir(dir)
	require.Empty(t, entries, "rejected upload left files behind")

	SetPluginDir("")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/plugins/upload", nil))
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
}
