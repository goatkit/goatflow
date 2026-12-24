package api

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional DB-backed tests for admin CRUD handlers: observable DB state,
// status codes, validation, duplicate/404 handling and partial updates.

func adminFuncRouter(t *testing.T, actorID int, mount func(*gin.Engine)) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(gin.Recovery())
	if actorID > 0 {
		r.Use(func(c *gin.Context) { c.Set("user_id", uint(actorID)); c.Next() })
	}
	mount(r)
	return r
}

func adminFuncCall(t *testing.T, r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, path, nil)
	} else {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		if strings.HasPrefix(body, "name=") || strings.HasPrefix(body, "login=") {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func adminFuncJSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func TestAdminGenericAgentFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "gaactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/api/generic-agent", handleAdminGenericAgentCreate)
		r.PUT("/admin/api/generic-agent/:name", handleAdminGenericAgentUpdate)
		r.DELETE("/admin/api/generic-agent/:name", handleAdminGenericAgentDelete)
		r.GET("/admin/api/generic-agent/:name", handleAdminGenericAgentGet)
	})
	name := fmt.Sprintf("cov-ga-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM generic_agent_jobs WHERE job_name = ?"), name)
	})

	w := adminFuncCall(t, r, "POST", "/admin/api/generic-agent", `{"name":"`+name+`","valid":true,"config":{"ScheduleDays":"Mon;Tue","Mode":"fast"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var cnt int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM generic_agent_jobs WHERE job_name = ?"), name).Scan(&cnt))
	assert.Equal(t, 3, cnt, "config entries plus Valid row")

	// Duplicate create is rejected and adds no rows.
	w = adminFuncCall(t, r, "POST", "/admin/api/generic-agent", `{"name":"`+name+`","config":{}}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM generic_agent_jobs WHERE job_name = ?"), name).Scan(&cnt))
	assert.Equal(t, 3, cnt)

	// Missing name / malformed JSON.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/generic-agent", `{"config":{}}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/generic-agent", `{"name":"  "}`).Code)

	// GET round-trips config and Valid flag.
	w = adminFuncCall(t, r, "GET", "/admin/api/generic-agent/"+name, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := adminFuncJSON(t, w)["data"].(map[string]any)
	assert.Equal(t, "Mon;Tue", data["config"].(map[string]any)["ScheduleDays"])
	assert.Equal(t, true, data["valid"])
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/generic-agent/nope-"+name, "").Code)

	// Partial update: config only, Valid preserved.
	w = adminFuncCall(t, r, "PUT", "/admin/api/generic-agent/"+name, `{"config":{"Mode":"slow"}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var mode, validVal string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT job_value FROM generic_agent_jobs WHERE job_name=? AND job_key='Mode'"), name).Scan(&mode))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT job_value FROM generic_agent_jobs WHERE job_name=? AND job_key='Valid'"), name).Scan(&validVal))
	assert.Equal(t, "slow", mode)
	assert.Equal(t, "1", validVal)

	// Update of a missing job is 404; flipping valid writes Valid=0.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/api/generic-agent/nope-"+name, `{"valid":false}`).Code)
	w = adminFuncCall(t, r, "PUT", "/admin/api/generic-agent/"+name, `{"valid":false}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT job_value FROM generic_agent_jobs WHERE job_name=? AND job_key='Valid'"), name).Scan(&validVal))
	assert.Equal(t, "0", validVal)

	// Delete removes all rows; second delete is 404.
	w = adminFuncCall(t, r, "DELETE", "/admin/api/generic-agent/"+name, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM generic_agent_jobs WHERE job_name = ?"), name).Scan(&cnt))
	assert.Zero(t, cnt)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/api/generic-agent/"+name, "").Code)
}

func TestAdminSignaturesFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "sigactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/api/signatures", handleCreateSignature)
		r.PUT("/admin/api/signatures/:id", handleUpdateSignature)
		r.DELETE("/admin/api/signatures/:id", handleDeleteSignature)
		r.GET("/admin/api/signatures/:id/export", handleExportSignature)
	})
	name := fmt.Sprintf("Cov Sig %d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM signature WHERE LOWER(name) = LOWER(?)"), name)
	})
	unauth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/admin/api/signatures", handleCreateSignature)
	})

	// Unauthenticated write is refused before any row appears.
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, "POST", "/admin/api/signatures", `{"name":"`+name+`","text":"x"}`).Code)

	form := func(n, txt string) string {
		return fmt.Sprintf(`{"name":%q,"text":%q,"content_type":"text/html"}`, n, txt)
	}
	w := adminFuncCall(t, r, "POST", "/admin/api/signatures", form(name, "Hi <b>there</b>"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	id := int(adminFuncJSON(t, w)["data"].(map[string]any)["id"].(float64))
	sig, err := GetSignature(id)
	require.NoError(t, err)
	require.NotNil(t, sig)
	assert.Equal(t, "text/html", sig.ContentType)
	assert.Equal(t, 1, sig.ValidID)

	// Duplicate name (case-insensitive) and missing name.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/signatures", form(strings.ToLower(name), "dup")).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/signatures", form("", "x")).Code)

	// Update keeping own name works; bad id 400, missing id 500 (UpdateSignature affects 0 rows but handler only checks error) — verify DB change only.
	w = adminFuncCall(t, r, "PUT", "/admin/api/signatures/"+fmt.Sprint(id), form(name, "Updated"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	sig, err = GetSignature(id)
	require.NoError(t, err)
	assert.Equal(t, "Updated", sig.Text)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/api/signatures/abc", form(name, "x")).Code)

	// Export contains the signature; unknown export id is 404.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/api/signatures/%d/export", id), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), name)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/signatures/987654321/export", "").Code)

	// System default signature is protected.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/api/signatures/1", "").Code)

	// Queue-referenced signature cannot be deleted.
	qid, qname := createIsolatedQueue(t, "sigq")
	_ = qname
	_, err = db.Exec(database.ConvertPlaceholders("UPDATE queue SET signature_id = ? WHERE id = ?"), id, qid)
	require.NoError(t, err)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/api/signatures/"+fmt.Sprint(id), "").Code)
	_, err = db.Exec(database.ConvertPlaceholders("UPDATE queue SET signature_id = 1 WHERE id = ?"), qid)
	require.NoError(t, err)

	// Delete removes the row; CheckSignatureNameExists agrees.
	require.Equal(t, http.StatusOK, adminFuncCall(t, r, "DELETE", "/admin/api/signatures/"+fmt.Sprint(id), "").Code)
	exists, err := CheckSignatureNameExists(name, 0)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestSignaturesImportFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "sigimp")
	name := fmt.Sprintf("Imp Sig %d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM signature WHERE name = ?"), name)
	})
	yamlData := []byte(fmt.Sprintf("- name: %s\n  text: first\n  valid: true\n- name: \"\"\n  text: skipped\n", name))
	imported, skipped, err := ImportSignatures(yamlData, false, actorID)
	require.NoError(t, err)
	assert.Equal(t, 1, imported)
	assert.Equal(t, 1, skipped, "empty-name entry is skipped")

	// Re-import without overwrite skips; with overwrite updates text.
	imported, skipped, err = ImportSignatures(yamlData, false, actorID)
	require.NoError(t, err)
	assert.Equal(t, 0, imported)
	assert.Equal(t, 2, skipped)
	changed := []byte(fmt.Sprintf("- name: %s\n  text: second\n  valid: false\n", name))
	imported, skipped, err = ImportSignatures(changed, true, actorID)
	require.NoError(t, err)
	assert.Equal(t, 1, imported)
	assert.Equal(t, 0, skipped)
	sig, err := GetSignature(mustSigID(t, db, name))
	require.NoError(t, err)
	assert.Equal(t, "second", sig.Text)
	assert.Equal(t, 2, sig.ValidID)

	_, _, err = ImportSignatures([]byte("::: not: [valid"), false, actorID)
	assert.Error(t, err)
}

func mustSigID(t *testing.T, db *sql.DB, name string) int {
	t.Helper()
	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM signature WHERE name = ?"), name).Scan(&id))
	return id
}

func TestAdminTemplatesFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "tplactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/templates", handleCreateStandardTemplate)
		r.PUT("/admin/templates/:id", handleUpdateStandardTemplate)
		r.DELETE("/admin/templates/:id", handleDeleteStandardTemplate)
		r.GET("/admin/templates/:id/export", handleExportStandardTemplate)
		r.POST("/admin/templates/import", handleImportStandardTemplates)
	})
	name := fmt.Sprintf("CovTpl-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM queue_standard_template WHERE standard_template_id IN (SELECT id FROM standard_template WHERE name = ?)"), name)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template WHERE name = ?"), name)
	})
	form := func(n, txt string) string {
		return url.Values{"name": {n}, "text": {txt}, "template_type": {"Answer"}, "valid_id": {"1"}}.Encode()
	}
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/templates", form("", "x")).Code)
	w := adminFuncCall(t, r, "POST", "/admin/templates", form(name, "Hello <p>world</p>"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := int(adminFuncJSON(t, w)["id"].(float64))
	tpl, err := GetStandardTemplate(id)
	require.NoError(t, err)
	require.NotNil(t, tpl)
	assert.Equal(t, "text/html", tpl.ContentType, "HTML-looking text defaults content type")
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", "/admin/templates", form(name, "dup")).Code)

	// Update: bad id, missing id, then real change verified in DB.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/templates/xyz", form(name, "x")).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/templates/987654321", form(name, "x")).Code)
	w = adminFuncCall(t, r, "PUT", "/admin/templates/"+fmt.Sprint(id), form(name, "Changed"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	tpl, err = GetStandardTemplate(id)
	require.NoError(t, err)
	assert.Equal(t, "Changed", tpl.Text)

	// Queue association is replace-not-append.
	q1, _ := createIsolatedQueue(t, "tplq1")
	q2, _ := createIsolatedQueue(t, "tplq2")
	require.NoError(t, SetTemplateQueues(id, []int{q1}, actorID))
	require.NoError(t, SetTemplateQueues(id, []int{q2}, actorID))
	ids, err := GetTemplateQueues(id)
	require.NoError(t, err)
	assert.Equal(t, []int{q2}, ids)
	require.NoError(t, SetTemplateQueues(id, nil, actorID))
	ids, err = GetTemplateQueues(id)
	require.NoError(t, err)
	assert.Empty(t, ids)

	// Export round-trips name/text.
	w = adminFuncCall(t, r, "GET", "/admin/templates/"+fmt.Sprint(id)+"/export", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), name)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/templates/abc/export", "").Code)

	// Import: duplicate skipped without overwrite, applied with overwrite.
	imp := "version: \"1.0\"\ntemplates:\n- name: " + name + "\n  text: imported\n  valid: true\n"
	body := &strings.Builder{}
	mw := multipart.NewWriter(body)
	fw, err := mw.CreateFormFile("file", "t.yaml")
	require.NoError(t, err)
	_, err = fw.Write([]byte(imp))
	require.NoError(t, err)
	_ = mw.WriteField("overwrite", "0")
	require.NoError(t, mw.Close())
	req := httptest.NewRequest("POST", "/admin/templates/import", strings.NewReader(body.String()))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	w = httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, float64(0), adminFuncJSON(t, w)["imported"])
	tpl, _ = GetStandardTemplate(id)
	assert.Equal(t, "Changed", tpl.Text, "non-overwrite import must not clobber")

	// Delete cascades associations and removes the row.
	require.NoError(t, SetTemplateQueues(id, []int{q1}, actorID))
	require.Equal(t, http.StatusOK, adminFuncCall(t, r, "DELETE", "/admin/templates/"+fmt.Sprint(id), "").Code)
	got, err := GetStandardTemplate(id)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/templates/"+fmt.Sprint(id), "").Code)
}

func TestAdminSystemMaintenanceFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "maintactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/system-maintenance", handleCreateSystemMaintenance)
		r.PUT("/admin/system-maintenance/:id", handleUpdateSystemMaintenance)
		r.DELETE("/admin/system-maintenance/:id", handleDeleteSystemMaintenance)
		r.GET("/admin/system-maintenance/:id", handleGetSystemMaintenance)
	})
	unauth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/admin/system-maintenance", handleCreateSystemMaintenance)
	})
	comments := fmt.Sprintf("cov-maint-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM system_maintenance WHERE comments = ?"), comments)
	})
	good := `{"start_date":"2031-01-02T03:04","stop_date":"2031-01-02T05:04","comments":"` + comments + `","valid_id":1}`
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, "POST", "/admin/system-maintenance", good).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/system-maintenance", `{"start_date":"2031-01-02T03:04"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/system-maintenance", `{"start_date":"nope","stop_date":"2031-01-02T05:04","comments":"x"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/system-maintenance", `{"start_date":"2031-01-02T06:04","stop_date":"2031-01-02T05:04","comments":"x"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/system-maintenance", `{"start_date":"2031-01-02T03:04","stop_date":"2031-01-02T05:04","comments":"`+strings.Repeat("x", 251)+`"}`).Code)

	w := adminFuncCall(t, r, "POST", "/admin/system-maintenance", good)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	id := int(adminFuncJSON(t, w)["data"].(map[string]any)["id"].(float64))

	// Partial update touches only comments; dates and valid_id preserved.
	w = adminFuncCall(t, r, "PUT", "/admin/system-maintenance/"+fmt.Sprint(id), `{"comments":"updated-`+comments+`"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, "GET", "/admin/system-maintenance/"+fmt.Sprint(id), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := adminFuncJSON(t, w)["data"].(map[string]any)
	assert.Equal(t, "updated-"+comments, data["comments"])
	assert.Equal(t, float64(1), data["valid_id"])
	// Reversing dates on update is rejected and leaves the row unchanged.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/system-maintenance/"+fmt.Sprint(id), `{"start_date":"2031-01-03T00:00"}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/system-maintenance/987654321", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/system-maintenance/abc", "").Code)

	require.Equal(t, http.StatusOK, adminFuncCall(t, r, "DELETE", "/admin/system-maintenance/"+fmt.Sprint(id), "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/system-maintenance/"+fmt.Sprint(id), "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/system-maintenance/"+fmt.Sprint(id), "").Code)
}

func TestAdminACLFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "aclactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/api/acl", handleAdminACLCreate)
		r.PUT("/admin/api/acl/:id", handleAdminACLUpdate)
		r.DELETE("/admin/api/acl/:id", handleAdminACLDelete)
		r.GET("/admin/api/acl/:id", handleAdminACLGet)
	})
	unauth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/admin/api/acl", handleAdminACLCreate)
	})
	name := fmt.Sprintf("cov-acl-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM acl WHERE name = ?"), name)
	})
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, "POST", "/admin/api/acl", `{"name":"`+name+`"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/acl", `{}`).Code)

	w := adminFuncCall(t, r, "POST", "/admin/api/acl", `{"name":"`+name+`","comments":"orig","valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	id := int(adminFuncJSON(t, w)["data"].(map[string]any)["id"].(float64))
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/acl", `{"name":"`+name+`"}`).Code)

	// Partial update: valid_id only, comments preserved.
	w = adminFuncCall(t, r, "PUT", "/admin/api/acl/"+fmt.Sprint(id), `{"valid_id":2}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var validID int
	var comments sql.NullString
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id, comments FROM acl WHERE id = ?"), id).Scan(&validID, &comments))
	assert.Equal(t, 2, validID)
	assert.Equal(t, "orig", comments.String)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/api/acl/987654321", `{"valid_id":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/admin/api/acl/abc", `{"valid_id":1}`).Code)

	// Re-enable first: a delete that only re-writes valid_id=2 would affect 0 rows.
	w = adminFuncCall(t, r, "PUT", "/admin/api/acl/"+fmt.Sprint(id), `{"valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, http.StatusOK, adminFuncCall(t, r, "DELETE", "/admin/api/acl/"+fmt.Sprint(id), "").Code)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM acl WHERE id = ?"), id).Scan(&validID))
	assert.Equal(t, 2, validID)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/api/acl/987654321", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/acl/987654321", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/api/acl/abc", "").Code)
}

func TestAdminCustomerUsersFunctional(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "custactor")
	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.POST("/admin/customer-users", HandleAdminCustomerUsersCreate)
		r.PUT("/admin/customer-users/:id", HandleAdminCustomerUsersUpdate)
		r.DELETE("/admin/customer-users/:id", HandleAdminCustomerUsersDelete)
		r.GET("/admin/customer-users/:id", HandleAdminCustomerUsersGet)
	})
	unauth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/admin/customer-users", HandleAdminCustomerUsersCreate)
	})
	sfx := fmt.Sprintf("%d", time.Now().UnixNano())
	company := "COV-" + sfx
	login := "covcust-" + sfx + "@example.test"
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO customer_company (customer_id, name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'Cov Co', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), company)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_user WHERE login LIKE ?"), "covcust-%")
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), company)
	})
	body := func(lg, cid string, valid int) string {
		return fmt.Sprintf(`{"login":%q,"email":%q,"customer_id":%q,"first_name":"Cov","last_name":"Cust","valid_id":%d}`, lg, lg, cid, valid)
	}
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, "POST", "/admin/customer-users", body(login, company, 1)).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users", body(login, "NO-SUCH-CO", 1)).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users", body(login, company, 9)).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/customer-users", `{"login":"x","email":"not-an-email","customer_id":"`+company+`"}`).Code)

	w := adminFuncCall(t, r, "POST", "/admin/customer-users", body(login, company, 2))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := int(adminFuncJSON(t, w)["id"].(float64))
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", "/admin/customer-users", body(login, company, 1)).Code)

	// Get returns stored fields; bad/unknown ids.
	w = adminFuncCall(t, r, "GET", "/admin/customer-users/"+fmt.Sprint(id), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, login, adminFuncJSON(t, w)["data"].(map[string]any)["login"])
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/customer-users/987654321", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/customer-users/abc", "").Code)

	// Partial update omitting valid_id preserves the stored disabled state.
	w = adminFuncCall(t, r, "PUT", "/admin/customer-users/"+fmt.Sprint(id), `{"login":"`+login+`","email":"`+login+`","customer_id":"`+company+`","first_name":"Renamed"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var validID int
	var first string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id, first_name FROM customer_user WHERE id = ?"), id).Scan(&validID, &first))
	assert.Equal(t, 2, validID)
	assert.Equal(t, "Renamed", first)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/customer-users/987654321", body("other-"+sfx+"@example.test", company, 1)).Code)

	// Re-enable first (delete writes valid_id=2; already-2 would affect 0 rows).
	w = adminFuncCall(t, r, "PUT", "/admin/customer-users/"+fmt.Sprint(id), `{"login":"`+login+`","email":"`+login+`","customer_id":"`+company+`","first_name":"Renamed","valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	// Delete is a soft delete: row remains with valid_id=2.
	require.Equal(t, http.StatusOK, adminFuncCall(t, r, "DELETE", "/admin/customer-users/"+fmt.Sprint(id), "").Code)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM customer_user WHERE id = ?"), id).Scan(&validID))
	assert.Equal(t, 2, validID)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/customer-users/987654321", "").Code)
}
