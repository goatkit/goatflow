package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Wave 2 coverage: bug regressions (reply/priority 404), customer-user
// import/export/bulk, group membership, customer-group permissions,
// and standard-template CRUD. Helpers prefixed cw2.

func cw2JSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func cw2Form(t *testing.T, r *gin.Engine, method, path string, vals url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func cw2LookupID(t *testing.T, table string) int {
	t.Helper()
	var id int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM "+table+" WHERE valid_id = 1 ORDER BY id LIMIT 1")).Scan(&id))
	return id
}

func cw2Ticket(t *testing.T) int {
	t.Helper()
	id, _ := coverTicketRow(t, isolatedDB(t), 1, cw2LookupID(t, "ticket_state"), "")
	return id
}

func cw2Count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
	return n
}

func cw2Multipart(t *testing.T, path, field, filename, content string, extra url.Values) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile(field, filename)
	require.NoError(t, err)
	_, err = fw.Write([]byte(content))
	require.NoError(t, err)
	for k, vs := range extra {
		for _, v := range vs {
			require.NoError(t, mw.WriteField(k, v))
		}
	}
	require.NoError(t, mw.Close())
	req := httptest.NewRequest(http.MethodPost, path, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	return req
}

// ---------- Bug 1: handleAgentTicketReply unknown ticket ----------

func TestCoverageWave2AgentTicketReplyUnknownTicket404(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw2rep")
	db := isolatedDB(t)
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/reply", handleAgentTicketReply(db))
	})
	// Validation precedes the ticket lookup.
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", "/tickets/99999999/reply", url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", "/tickets/99999999/reply", url.Values{"to": {"no-at-sign"}}).Code)
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", "/tickets/abc/reply", url.Values{"to": {"a@example.test"}}).Code)
	// Regression: GetByID wraps sql.ErrNoRows, so a plain == check returned 500.
	w := cw2Form(t, r, "POST", "/tickets/99999999/reply", url.Values{
		"to": {"customer@example.test"}, "subject": {"Re: hi"}, "body": {"hello"},
	})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	assert.Equal(t, "Ticket not found", cw2JSON(t, w)["error"])

	// Happy path: a reply on a real ticket creates an article.
	ticketID := cw2Ticket(t)
	before := cw2Count(t, "SELECT COUNT(*) FROM article WHERE ticket_id = ?", ticketID)
	w = cw2Form(t, r, "POST", fmt.Sprintf("/tickets/%d/reply", ticketID), url.Values{
		"to": {"customer@example.test"}, "subject": {"Re: hi"}, "body": {"hello back"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, cw2JSON(t, w)["success"].(bool))
	assert.Equal(t, before+1, cw2Count(t, "SELECT COUNT(*) FROM article WHERE ticket_id = ?", ticketID))
}

// ---------- Bug 2: handleUpdateTicketPriority nonexistent priority ----------

func TestCoverageWave2UpdateTicketPriorityNotFound(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw2pri")
	grantAdminGroupMembership(t, actorID)
	ticketID := cw2Ticket(t)
	priorityID := cw2LookupID(t, "ticket_priority")
	before := cw2Count(t, "SELECT COUNT(*) FROM ticket WHERE id = ? AND ticket_priority_id = ?", ticketID, priorityID)
	_ = before
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/tickets/:id/priority", handleUpdateTicketPriority)
	})
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{}).Code)
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{"priority": {"xyz"}}).Code)
	// Regression: nonexistent priority used to surface the raw repo error as 500.
	w := cw2Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{"priority": {"999999"}})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	// Nonexistent ticket is also 404, not a silent success.
	w = cw2Form(t, r, "POST", "/tickets/99999999/priority", url.Values{"priority": {strconv.Itoa(priorityID)}})
	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())

	// Happy path updates the stored priority.
	w = cw2Form(t, r, "POST", fmt.Sprintf("/tickets/%d/priority", ticketID), url.Values{"priority": {strconv.Itoa(priorityID)}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		"SELECT ticket_priority_id FROM ticket WHERE id = ?"), ticketID).Scan(&got))
	assert.Equal(t, priorityID, got)
}

// ---------- Customer users: import / export / bulk ----------

func TestCoverageWave2CustomerUsersImportExportBulk(t *testing.T) {
	SetupTestTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "cw2cu")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	company := "CW2CO-" + sfx
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO customer_company (customer_id, name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'CW2 Co', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), company)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_user WHERE login LIKE ?"), "cw2imp-%")
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), company)
	})
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/customer-users/import", HandleAdminCustomerUsersImportForm)
		r.POST("/admin/customer-users/import", HandleAdminCustomerUsersImport)
		r.GET("/admin/customer-users/export", HandleAdminCustomerUsersExport)
		r.POST("/admin/customer-users/bulk-action", HandleAdminCustomerUsersBulkAction)
	})

	// Import form renders (renderer may be shared from other tests; either path is 200).
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/admin/customer-users/import", "").Code)

	// No file uploaded.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users/import", "").Code)
	// Header only.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, cw2Multipart(t, "/admin/customer-users/import", "csv_file", "import.csv", "login,email,customer_id\n", nil))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	good := fmt.Sprintf("cw2imp-%s@example.test,%s@example.test,%s,Dr,Cw,Imp\n", sfx, sfx, company)
	csvBody := "login,email,customer_id,title,first_name,last_name\n" + good +
		"missing-fields,,,,,\n" + fmt.Sprintf("cw2imp-%s@example.test,dup@example.test,%s,,,\n", sfx, company)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, cw2Multipart(t, "/admin/customer-users/import", "csv_file", "import.csv", csvBody, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	out := cw2JSON(t, w)
	assert.Equal(t, float64(1), out["imported"])
	assert.Equal(t, float64(2), out["failed"]) // missing fields + duplicate login
	assert.Equal(t, 1, cw2Count(t, "SELECT COUNT(*) FROM customer_user WHERE login = ?",
		fmt.Sprintf("cw2imp-%s@example.test", sfx)))

	// Export is CSV and includes the imported row.
	w = adminFuncCall(t, r, "GET", "/admin/customer-users/export", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "text/csv")
	assert.Contains(t, w.Body.String(), "login,email,customer_id")
	assert.Contains(t, w.Body.String(), fmt.Sprintf("cw2imp-%s@example.test", sfx))

	// Bulk action validation.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users/bulk-action", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users/bulk-action",
		`{"action":"bogus","ids":["1"]}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users/bulk-action",
		`{"action":"disable","ids":["not-a-number"]}`).Code)

	// Disable then re-enable the imported user via bulk action.
	var uid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM customer_user WHERE login = ?"), fmt.Sprintf("cw2imp-%s@example.test", sfx)).Scan(&uid))
	w = adminFuncCall(t, r, "POST", "/admin/customer-users/bulk-action",
		fmt.Sprintf(`{"action":"disable","ids":["%d"]}`, uid))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, float64(1), cw2JSON(t, w)["rows_affected"])
	var validID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM customer_user WHERE id = ?"), uid).Scan(&validID))
	assert.Equal(t, 2, validID)
	w = adminFuncCall(t, r, "POST", "/admin/customer-users/bulk-action",
		fmt.Sprintf(`{"action":"enable","ids":["%d"]}`, uid))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM customer_user WHERE id = ?"), uid).Scan(&validID))
	assert.Equal(t, 1, validID)
}

// ---------- Admin users list + group membership ----------

func TestCoverageWave2AdminUsersListAndGroupMembership(t *testing.T) {
	actorID, actorLogin := createIsolatedAgent(t, "cw2list")
	grantAdminGroupMembership(t, actorID)
	memberID, _ := createIsolatedAgent(t, "cw2member")
	groupID, _ := createIsolatedGroup(t, "cw2grp")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/users", HandleAdminUsersList)
		r.GET("/admin/groups/:id/users", HandleAdminGroupsUsers)
		r.POST("/admin/groups/:id/users", HandleAdminGroupsAddUser)
		r.DELETE("/admin/groups/:id/users/:userId", HandleAdminGroupsRemoveUser)
	})

	w := adminFuncCall(t, r, "GET", "/admin/users", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	logins := map[string]bool{}
	for _, u := range cw2JSON(t, w)["users"].([]any) {
		logins[u.(map[string]any)["login"].(string)] = true
	}
	assert.True(t, logins[actorLogin], "isolated actor should be listed")

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/groups/abc/users", "").Code)
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/groups/%d/users", groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, cw2JSON(t, w)["users"])

	// Add user: bad ids, happy path, idempotent re-add (no duplicate row).
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/groups/abc/users", `{"user_id":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", fmt.Sprintf("/admin/groups/%d/users", groupID), `{"user_id":0}`).Code)
	for range 2 {
		w = adminFuncCall(t, r, "POST", fmt.Sprintf("/admin/groups/%d/users", groupID),
			fmt.Sprintf(`{"user_id":%d}`, memberID))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	assert.Equal(t, 1, cw2Count(t, "SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = 'rw'", memberID, groupID))
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/groups/%d/users", groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Len(t, cw2JSON(t, w)["users"], 1)

	// Remove user: bad ids then happy path.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/groups/abc/users/1", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", fmt.Sprintf("/admin/groups/%d/users/abc", groupID), "").Code)
	w = adminFuncCall(t, r, "DELETE", fmt.Sprintf("/admin/groups/%d/users/%d", groupID, memberID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw2Count(t, "SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ?", memberID, groupID))
}

// ---------- Customer-group permissions (by-group update + lookup) ----------

func TestCoverageWave2CustomerGroupPermissionsByGroup(t *testing.T) {
	actorID, _ := createIsolatedAgent(t, "cw2cgp")
	grantAdminGroupMembership(t, actorID)
	db := isolatedDB(t)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	company := "CW2GP-" + sfx
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO customer_company (customer_id, name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'CW2 GP Co', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), company)
	require.NoError(t, err)
	groupID, _ := createIsolatedGroup(t, "cw2gpgrp")
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM group_customer WHERE customer_id = ?"), company)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), company)
	})
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/customer-groups/:id/by-group", handleAdminCustomerGroupByGroup)
		r.POST("/admin/customer-groups/:id/by-group", handleAdminCustomerGroupByGroupUpdate)
		r.GET("/admin/customer-groups/permissions", handleGetCustomerGroupPermissions)
	})

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/customer-groups/abc/by-group", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/customer-groups/987654321/by-group", "").Code)
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", "/admin/customer-groups/abc/by-group", url.Values{}).Code)

	// Lookup: neither param, bad group_id, then by customer and by group.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/customer-groups/permissions", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/customer-groups/permissions?group_id=abc", "").Code)
	w := adminFuncCall(t, r, "GET", "/admin/customer-groups/permissions?group_id="+strconv.Itoa(groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Empty(t, cw2JSON(t, w)["permissions"].(map[string]any))

	// Grant rw for this company in this group via the form handler.
	w = cw2Form(t, r, "POST", fmt.Sprintf("/admin/customer-groups/%d/by-group", groupID), url.Values{
		"permissions[" + company + "][rw]": {"1"},
		"permissions[" + company + "][ro]": {"0"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw2Count(t, "SELECT COUNT(*) FROM group_customer WHERE group_id = ? AND customer_id = ? AND permission_key = 'rw' AND permission_value = 1", groupID, company))
	assert.Equal(t, 0, cw2Count(t, "SELECT COUNT(*) FROM group_customer WHERE group_id = ? AND customer_id = ? AND permission_key = 'ro'", groupID, company))

	w = adminFuncCall(t, r, "GET", "/admin/customer-groups/permissions?customer_id="+company, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	perms := cw2JSON(t, w)["permissions"].(map[string]any)
	assert.True(t, perms[strconv.Itoa(groupID)].(map[string]any)["rw"].(bool))

	// By-group page (JSON via Accept) reflects the grant.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/customer-groups/%d/by-group", groupID), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, cw2JSON(t, w)["permissions"].(map[string]any)[company].(map[string]any)["rw"].(bool))
}

// ---------- Standard templates ----------

func TestCoverageWave2StandardTemplatesCRUD(t *testing.T) {
	SetupTestTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "cw2tpl")
	grantAdminGroupMembership(t, actorID)
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	name := "CW2 Template " + sfx
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/templates", handleAdminStandardTemplates)
		r.GET("/admin/templates/new", handleAdminStandardTemplateNew)
		r.GET("/admin/templates/:id/edit", handleAdminStandardTemplateEdit)
		r.POST("/admin/templates", handleCreateStandardTemplate)
		r.PUT("/admin/templates/:id", handleUpdateStandardTemplate)
		r.DELETE("/admin/templates/:id", handleDeleteStandardTemplate)
		r.GET("/admin/templates/:id/export", handleExportStandardTemplate)
		r.GET("/admin/templates/export-all", handleExportAllStandardTemplates)
		r.GET("/admin/templates/import", handleAdminStandardTemplateImport)
	})
	t.Cleanup(func() {
		_, _ = isolatedDB(t).Exec(database.ConvertPlaceholders("DELETE FROM standard_template WHERE name = ?"), name)
	})

	// Pages fall back to plain HTML without a renderer; either way 200.
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/admin/templates", "").Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/admin/templates/new", "").Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/admin/templates/import", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/templates/abc/edit", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/templates/987654321/edit", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/templates/abc/export", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/templates/987654321/export", "").Code)

	// Create: missing name, then happy path, then duplicate.
	assert.Equal(t, http.StatusBadRequest, cw2Form(t, r, "POST", "/admin/templates", url.Values{"text": {"x"}}).Code)
	w := cw2Form(t, r, "POST", "/admin/templates", url.Values{
		"name": {name}, "text": {"Hello <b>world</b>"}, "template_type": {"Answer"}, "valid_id": {"1"},
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	tid := int(cw2JSON(t, w)["id"].(float64))
	assert.Equal(t, 1, cw2Count(t, "SELECT COUNT(*) FROM standard_template WHERE id = ? AND name = ?", tid, name))
	w = cw2Form(t, r, "POST", "/admin/templates", url.Values{
		"name": {name}, "text": {"dup"}, "template_type": {"Answer"},
	})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// Edit/export/update/delete around the created row.
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/templates/%d/edit", tid), "").Code)
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/templates/%d/export", tid), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), name)
	w = cw2Form(t, r, "PUT", fmt.Sprintf("/admin/templates/%d", tid), url.Values{
		"name": {name}, "text": {"Updated body"}, "template_type": {"Answer"},
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var text string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		"SELECT text FROM standard_template WHERE id = ?"), tid).Scan(&text))
	assert.Equal(t, "Updated body", text)

	// Export-all still works with the row present.
	w = adminFuncCall(t, r, "GET", "/admin/templates/export-all", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "application/x-yaml")

	w = adminFuncCall(t, r, "DELETE", fmt.Sprintf("/admin/templates/%d", tid), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw2Count(t, "SELECT COUNT(*) FROM standard_template WHERE id = ?", tid))
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", fmt.Sprintf("/admin/templates/%d", tid), "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/templates/abc", "").Code)
}
