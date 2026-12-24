package api

import (
	"bytes"
	"database/sql"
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

// fourthHuntRouter mounts handler behind a middleware authenticating as userID.
func fourthHuntRouter(userID int) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(userID))
		c.Next()
	})
	return r
}

func fourthHuntJSON(t *testing.T, r *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp), w.Body.String())
	return w.Code, resp
}

func insertFourthHuntSession(t *testing.T, db *sql.DB, sessionID, dataKey, dataValue string) {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(
		"INSERT INTO sessions (session_id, data_key, data_value, serialized) VALUES (?, ?, ?, 0)"),
		sessionID, dataKey, dataValue)
	require.NoError(t, err)
}

func countFourthHuntSessions(t *testing.T, db *sql.DB, sessionID string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT COUNT(*) FROM sessions WHERE session_id = ?"), sessionID).Scan(&n))
	return n
}

func TestFourthHuntResetPasswordKillsSessions(t *testing.T) {
	id, _ := createIsolatedAgent(t, "fhreset")
	db := isolatedDB(t)
	sid := fmt.Sprintf("fh-reset-%d", time.Now().UnixNano())
	insertFourthHuntSession(t, db, sid, "UserID", strconv.Itoa(id))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM sessions WHERE session_id = ?"), sid)
	})

	r := fourthHuntRouter(1)
	r.POST("/admin/users/:id/reset-password", HandleAdminUserResetPassword)
	code, resp := fourthHuntJSON(t, r, http.MethodPost, "/admin/users/"+strconv.Itoa(id)+"/reset-password",
		fmt.Sprintf(`{"password": %q}`, "NewPassw0rd"+"123"))
	require.Equal(t, http.StatusOK, code, resp)
	assert.Equal(t, 0, countFourthHuntSessions(t, db, sid), "reset must invalidate live sessions")
}

func TestFourthHuntUserUpdatePartialAndValidID(t *testing.T) {
	id, login := createIsolatedAgent(t, "fhpartial")
	db := isolatedDB(t)

	// Partial JSON: only first_name supplied; login and last_name must survive.
	r := fourthHuntRouter(1)
	r.PUT("/admin/users/:id", HandleAdminUserUpdate)
	code, resp := fourthHuntJSON(t, r, http.MethodPut, "/admin/users/"+strconv.Itoa(id), `{"first_name": "Changed"}`)
	require.Equal(t, http.StatusOK, code, resp)
	gotLogin, gotFirst, _, _ := adminTestUserRow(t, id)
	assert.Equal(t, login, gotLogin)
	assert.Equal(t, "Changed", gotFirst)
	var lastName string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT last_name FROM users WHERE id = ?"), id).Scan(&lastName))
	assert.Equal(t, "Agent", lastName)

	// valid_id outside the whitelist is rejected.
	code, resp = fourthHuntJSON(t, r, http.MethodPut, "/admin/users/"+strconv.Itoa(id), `{"valid_id": 99}`)
	assert.Equal(t, http.StatusBadRequest, code, resp)
	_, _, _, validID := adminTestUserRow(t, id)
	assert.Equal(t, 1, validID)

	// A password-only update kills live sessions.
	sid := fmt.Sprintf("fh-upd-%d", time.Now().UnixNano())
	insertFourthHuntSession(t, db, sid, "UserID", strconv.Itoa(id))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM sessions WHERE session_id = ?"), sid)
	})
	code, resp = fourthHuntJSON(t, r, http.MethodPut, "/admin/users/"+strconv.Itoa(id),
		fmt.Sprintf(`{"password": %q}`, "BrandNewPass"+"123"))
	require.Equal(t, http.StatusOK, code, resp)
	assert.Equal(t, 0, countFourthHuntSessions(t, db, sid))
}

func setCustomerPasswordPolicy(t *testing.T, settings map[string]string) {
	t.Helper()
	db, err := database.GetDB()
	require.NoError(t, err)
	for suffix, value := range settings {
		name := "CustomerPreferencesGroups###Password::" + suffix
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO sysconfig_default (
				name, description, navigation, is_invisible, is_readonly, is_required,
				is_valid, has_configlevel, user_modification_possible, user_modification_active,
				xml_content_raw, xml_content_parsed, xml_filename, effective_value,
				is_dirty, exclusive_lock_guid, create_time, create_by, change_time, change_by
			) VALUES (?, 'test customer password policy', 'Core::Auth', 0, 0, 0,
				1, 0, 0, 0, '', '', 'Test.xml', ?, 0, '', NOW(), 1, NOW(), 1)`), name, value)
		require.NoError(t, err)
		t.Cleanup(func() {
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM sysconfig_default WHERE name = ?"), name)
		})
	}
}

func TestFourthHuntCustomerUserPolicyAndCompany(t *testing.T) {
	setCustomerPasswordPolicy(t, map[string]string{"PasswordMinSize": "12"})
	db := isolatedDB(t)
	companyID := fmt.Sprintf("fhco%d", time.Now().UnixNano())
	createTestCustomerCompany(t, db, companyID)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 10)
	login := "fh_cust_" + sfx + "@example.test"
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_user WHERE login = ?"), login)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), companyID)
	})

	r := fourthHuntRouter(1)
	r.POST("/admin/customer-users", HandleAdminCustomerUsersCreate)
	r.PUT("/admin/customer-users/:id", HandleAdminCustomerUsersUpdate)

	body := func(pw, cust string) string {
		return fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "password": %q, "valid_id": 1}`,
			login, login, cust, pw)
	}

	// Weak password rejected (policy) and nothing created.
	code, _ := fourthHuntJSON(t, r, http.MethodPost, "/admin/customer-users", body("short", companyID))
	assert.Equal(t, http.StatusBadRequest, code)
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM customer_user WHERE login = ?"), login).Scan(&n))
	assert.Equal(t, 0, n)

	// Bogus customer_id rejected.
	code, _ = fourthHuntJSON(t, r, http.MethodPost, "/admin/customer-users", body("LongEnoughPass1", "no-such-company"))
	assert.Equal(t, http.StatusBadRequest, code)

	// Compliant create succeeds.
	code, resp := fourthHuntJSON(t, r, http.MethodPost, "/admin/customer-users", body("LongEnoughPass1", companyID))
	require.Equal(t, http.StatusCreated, code, resp)
	custID := int(resp["id"].(float64))

	// Update with an out-of-whitelist valid_id is rejected.
	upd := fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "valid_id": 99}`, login, login, companyID)
	code, _ = fourthHuntJSON(t, r, http.MethodPut, "/admin/customer-users/"+strconv.Itoa(custID), upd)
	assert.Equal(t, http.StatusBadRequest, code)

	// Update omitting valid_id defaults to 1, and a weak password is rejected.
	upd = fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "password": "weak"}`, login, login, companyID)
	code, _ = fourthHuntJSON(t, r, http.MethodPut, "/admin/customer-users/"+strconv.Itoa(custID), upd)
	assert.Equal(t, http.StatusBadRequest, code)
}

func fourthHuntInsertTemplate(t *testing.T, db *sql.DB, name string, validID int, assignedQueue int) int {
	t.Helper()
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO standard_template (name, text, content_type, template_type, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, 'Hello <OTRS_TICKET_Title>', 'text/plain', 'Answer', ?, NOW(), 1, NOW(), 1) RETURNING id`),
		name, validID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM queue_standard_template WHERE standard_template_id = ?"), id)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template WHERE id = ?"), id)
	})
	if assignedQueue > 0 {
		_, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO queue_standard_template (queue_id, standard_template_id, create_time, create_by, change_time, change_by)
			VALUES (?, ?, NOW(), 1, NOW(), 1)`), assignedQueue, id)
		require.NoError(t, err)
	}
	return int(id)
}

func TestFourthHuntAgentTemplateByID(t *testing.T) {
	db := isolatedDB(t)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 10)

	// Valid but unassigned template: 404 for an admin caller.
	unassigned := fourthHuntInsertTemplate(t, db, "fh_unassigned_"+sfx, 1, 0)
	r := fourthHuntRouter(1)
	r.GET("/agent/api/templates/:id", handleGetAgentTemplate)
	code, _ := fourthHuntJSON(t, r, http.MethodGet, "/agent/api/templates/"+strconv.Itoa(unassigned), "")
	assert.Equal(t, http.StatusNotFound, code)

	// Invalid template assigned to a queue: 404.
	invalid := fourthHuntInsertTemplate(t, db, "fh_invalid_"+sfx, 2, 1)
	code, _ = fourthHuntJSON(t, r, http.MethodGet, "/agent/api/templates/"+strconv.Itoa(invalid), "")
	assert.Equal(t, http.StatusNotFound, code)

	// Assigned valid template: admin caller gets it.
	assigned := fourthHuntInsertTemplate(t, db, "fh_assigned_"+sfx, 1, 1)
	code, resp := fourthHuntJSON(t, r, http.MethodGet, "/agent/api/templates/"+strconv.Itoa(assigned), "")
	require.Equal(t, http.StatusOK, code, resp)

	// Non-admin caller with no queue access: 403.
	agentID, _ := createIsolatedAgent(t, "fhtmpl")
	r2 := fourthHuntRouter(agentID)
	r2.GET("/agent/api/templates/:id", handleGetAgentTemplate)
	code, _ = fourthHuntJSON(t, r2, http.MethodGet, "/agent/api/templates/"+strconv.Itoa(assigned), "")
	assert.Equal(t, http.StatusForbidden, code)

	// ticket_id for a nonexistent ticket is rejected before substitution.
	code, _ = fourthHuntJSON(t, r, http.MethodGet,
		"/agent/api/templates/"+strconv.Itoa(assigned)+"?ticket_id=987654321", "")
	assert.Equal(t, http.StatusNotFound, code)
}

func TestFourthHuntAssignAndPriorityBogusTargets(t *testing.T) {
	db := isolatedDB(t)
	r := fourthHuntRouter(1)
	r.POST("/tickets/:id/assign", handleAgentTicketAssign(db))
	r.POST("/tickets/:id/priority", handleAgentTicketPriority(db))

	post := func(path string, form url.Values) int {
		req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	assert.Equal(t, http.StatusBadRequest, post("/tickets/1/assign", url.Values{"user_id": {"987654321"}}))
	assert.Equal(t, http.StatusBadRequest, post("/tickets/1/priority", url.Values{"priority_id": {"987654"}}))
	// Valid targets but a nonexistent ticket: 404, not silent success.
	assert.Equal(t, http.StatusNotFound, post("/tickets/987654321/assign", url.Values{"user_id": {"1"}}))
	assert.Equal(t, http.StatusNotFound, post("/tickets/987654321/priority", url.Values{"priority_id": {"3"}}))
}

func TestFourthHuntEmailRetryNotFound(t *testing.T) {
	r := gin.New()
	r.POST("/admin/email-queue/:id/retry", handleAdminEmailQueueRetry)
	req, _ := http.NewRequest(http.MethodPost, "/admin/email-queue/987654321/retry", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestFourthHuntUploadAllRejected(t *testing.T) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("attachment", "evil.exe")
	require.NoError(t, err)
	_, err = fw.Write([]byte("MZ"))
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req := httptest.NewRequest(http.MethodPost, "/customer/tickets/1/attachments", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	require.NoError(t, req.ParseMultipartForm(10<<20))
	require.NotNil(t, req.MultipartForm)
	files := getFormFiles(req.MultipartForm)
	require.Len(t, files, 1)
	stored, failed := processFormAttachmentsCounted(files, attachmentProcessParams{
		ctx: req.Context(), db: isolatedDB(t), ticketID: 1, articleID: 1, userID: 1,
	})
	assert.Equal(t, 0, stored)
	assert.Equal(t, 1, failed)
}

type fourthHuntFailStore struct{}

func (fourthHuntFailStore) Query(string, ...any) (*sql.Rows, error) { return nil, fmt.Errorf("boom") }
func (fourthHuntFailStore) Exec(string, ...any) (sql.Result, error) { return nil, fmt.Errorf("boom") }

func TestFourthHuntSaveRolePermissionsPropagatesFailure(t *testing.T) {
	err := saveRolePermissions(fourthHuntFailStore{}, 1, []string{"view_tickets"}, 1)
	require.Error(t, err)
}

func TestFourthHuntLastAdminAndSelfDisableGuards(t *testing.T) {
	actor, _ := createIsolatedAgent(t, "fhactor")
	target, _ := createIsolatedAgent(t, "fhtarget")
	grantAdminGroupMembership(t, target)

	// Self-disable refused.
	r := fourthHuntRouter(target)
	r.PUT("/admin/users/:id/status", HandleAdminUsersStatus)
	code, _ := fourthHuntJSON(t, r, http.MethodPut, "/admin/users/"+strconv.Itoa(target)+"/status", `{"valid_id": 2}`)
	assert.Equal(t, http.StatusForbidden, code)
	_, _, _, validID := adminTestUserRow(t, target)
	assert.Equal(t, 1, validID)

	// Last-admin: strip every seeded admin membership except the target's,
	// then disabling the sole remaining admin must be refused.
	db := isolatedDB(t)
	rows, err := db.Query(database.ConvertPlaceholders(`
		SELECT gu.user_id, gu.group_id, gu.permission_key FROM group_user gu
		JOIN `+"`groups`"+` g ON g.id = gu.group_id
		WHERE LOWER(g.name) = 'admin' AND gu.user_id <> ?`), target)
	require.NoError(t, err)
	type membership struct{ userID, groupID int; key string }
	var stripped []membership
	for rows.Next() {
		var m membership
		require.NoError(t, rows.Scan(&m.userID, &m.groupID, &m.key))
		stripped = append(stripped, m)
	}
	require.NoError(t, rows.Err())
	_ = rows.Close()
	for _, m := range stripped {
		_, err := db.Exec(database.ConvertPlaceholders(
			"DELETE FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = ?"), m.userID, m.groupID, m.key)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		for _, m := range stripped {
			_, _ = db.Exec(database.ConvertPlaceholders(`
				INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
				SELECT ?, ?, ?, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1
				WHERE NOT EXISTS (SELECT 1 FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = ?)`),
				m.userID, m.groupID, m.key, m.userID, m.groupID, m.key)
		}
	})

	r2 := fourthHuntRouter(actor)
	r2.PUT("/admin/users/:id/status", HandleAdminUsersStatus)
	code, _ = fourthHuntJSON(t, r2, http.MethodPut, "/admin/users/"+strconv.Itoa(target)+"/status", `{"valid_id": 2}`)
	assert.Equal(t, http.StatusConflict, code)
	_, _, _, validID = adminTestUserRow(t, target)
	assert.Equal(t, 1, validID)
}

func TestFourthHuntAdminTicketsPageClamp(t *testing.T) {
	SetupTestTemplateRenderer(t)
	r := fourthHuntRouter(1)
	r.GET("/admin/tickets", HandleAdminTickets)
	req, _ := http.NewRequest(http.MethodGet, "/admin/tickets?page=0", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String()[:min(200, len(w.Body.String()))])
}

func TestFourthHuntAgentCreateExistenceChecks(t *testing.T) {
	db := isolatedDB(t)
	r := fourthHuntRouter(1)
	r.POST("/agent/tickets", HandleAgentCreateTicket(db))
	form := url.Values{
		"subject": {"hello"}, "body": {"world"}, "queue_id": {"987654"},
		"priority": {"3"}, "type_id": {"1"},
	}
	req, _ := http.NewRequest(http.MethodPost, "/agent/tickets", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

func TestFourthHuntIdentityProviderActor(t *testing.T) {
	actor, _ := createIsolatedAgent(t, "fhactoridp")
	name := "fh-idp-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	r := fourthHuntRouter(actor)
	r.POST("/admin/identity-providers", handleAdminIdentityProviderCreate)
	form := url.Values{
		"name": {name}, "provider_type": {"oidc"}, "client_id": {"fh-client"},
	}
	req, _ := http.NewRequest(http.MethodPost, "/admin/identity-providers", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	db := isolatedDB(t)
	var createBy, changeBy int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT create_by, change_by FROM gk_identity_provider WHERE name = ?"), name).Scan(&createBy, &changeBy))
	assert.Equal(t, actor, createBy)
	assert.Equal(t, actor, changeBy)
	_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM gk_identity_provider WHERE name = ?"), name)
}
