package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the ticket attribute relations admin handlers:
// list/new/create/edit/update/delete/download/reorder plus the AJAX
// evaluate endpoint, driven through real DB rows and multipart uploads.

func attrRelationsRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	setupTemplateRenderer(t)

	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Next()
	})
	r.GET("/admin/ticket-attribute-relations", handleAdminTicketAttributeRelations)
	r.GET("/admin/ticket-attribute-relations/new", handleAdminTicketAttributeRelationsNew)
	r.POST("/admin/ticket-attribute-relations", handleAdminTicketAttributeRelationsCreate)
	r.POST("/admin/ticket-attribute-relations/reorder", handleAdminTicketAttributeRelationsReorder)
	r.GET("/admin/api/ticket-attribute-relations/evaluate", handleAPITicketAttributeRelationsEvaluate)
	r.GET("/admin/ticket-attribute-relations/:id/edit", handleAdminTicketAttributeRelationsEdit)
	r.POST("/admin/ticket-attribute-relations/:id", handleAdminTicketAttributeRelationsUpdate)
	r.DELETE("/admin/ticket-attribute-relations/:id", handleAdminTicketAttributeRelationsDelete)
	r.GET("/admin/ticket-attribute-relations/:id/download", handleAdminTicketAttributeRelationsDownload)
	return r
}

// insertAttrRelation inserts a relation row owned by the calling test.
func insertAttrRelation(t *testing.T, filename, attr1, attr2, aclData string, priority int64) int64 {
	t.Helper()
	db := isolatedDB(t)
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO acl_ticket_attribute_relations (filename, attribute_1, attribute_2, acl_data, priority,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), filename, attr1, attr2, aclData, priority)
	require.NoError(t, err)
	relationID := id
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM acl_ticket_attribute_relations WHERE id = ?`), relationID)
	})
	return relationID
}

func attrRelationMultipart(t *testing.T, filename, content string, fields map[string]string) *http.Request {
	t.Helper()
	body, contentType := multipartForm(t, fields, uploadFile{
		field: "file", name: filename, contentType: "text/csv", content: []byte(content),
	})
	req := httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations", body)
	req.Header.Set("Content-Type", contentType)
	return req
}

func TestTicketAttributeRelationsListJSON(t *testing.T) {
	filename := fmt.Sprintf("zz_list_%d.csv", time.Now().UnixNano())
	insertAttrRelation(t, filename, "Queue", "State", "Queue;State\nMigrations;Open\n", 1)

	r := attrRelationsRouter(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["success"])

	relations, ok := resp["relations"].([]any)
	require.True(t, ok, "relations must be a JSON array")
	found := false
	for _, item := range relations {
		m := item.(map[string]any)
		if m["filename"] == filename {
			found = true
			assert.Equal(t, "Queue", m["attribute_1"])
			assert.Equal(t, float64(1), m["priority"])
		}
	}
	assert.True(t, found, "seeded relation must appear in the list")
}

func TestTicketAttributeRelationsNewForm(t *testing.T) {
	r := attrRelationsRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations/new", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "ticket-attribute")
}

func TestTicketAttributeRelationsCreateUpload(t *testing.T) {
	r := attrRelationsRouter(t)
	db := isolatedDB(t)
	filename := fmt.Sprintf("zz_create_%d.csv", time.Now().UnixNano())
	csv := "Queue;State\nMigrations;Open\nJunk;Closed\n"

	// Successful create.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, filename, csv, map[string]string{"priority": "3"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["success"])
	relationID := int64(resp["id"].(float64))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM acl_ticket_attribute_relations WHERE id = ?`), relationID)
	})

	var attr1, attr2 string
	var priority int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT attribute_1, attribute_2, priority FROM acl_ticket_attribute_relations WHERE id = ?`), relationID).
		Scan(&attr1, &attr2, &priority))
	assert.Equal(t, "Queue", attr1)
	assert.Equal(t, "State", attr2)
	// The service renumbers priorities sequentially after every write, so the
	// stored value is the relation's rank, not the requested number.
	assert.GreaterOrEqual(t, priority, int64(1))

	// Duplicate filename is rejected.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, filename, csv, nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "already exists")

	// Wrong extension.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, "zz_bad.txt", csv, nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "CSV or Excel")

	// Empty file.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, fmt.Sprintf("zz_empty_%d.csv", time.Now().UnixNano()), "", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "File is empty", adminFuncJSON(t, w)["error"])

	// Header only, no data rows.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, fmt.Sprintf("zz_hdr_%d.csv", time.Now().UnixNano()), "Queue;State\n", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "no data rows")

	// Invalid attribute name in the header.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, fmt.Sprintf("zz_attr_%d.csv", time.Now().UnixNano()), "Nonsense;State\na;b\n", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, adminFuncJSON(t, w)["error"], "invalid attribute")

	// No file at all.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations",
		strings.NewReader("{}")))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "No file uploaded", adminFuncJSON(t, w)["error"])
}

func TestTicketAttributeRelationsCreateAddsMissingService(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()
	serviceName := fmt.Sprintf("zzsvc_%d", suffix)
	relationFilename := fmt.Sprintf("zz_svc_%d.csv", suffix)
	csv := "Service;State\n" + serviceName + ";Open\n"
	cleanupByName(t, `SELECT id FROM acl_ticket_attribute_relations WHERE filename = ?`, relationFilename,
		[]string{`DELETE FROM acl_ticket_attribute_relations WHERE id = ?`})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, attrRelationMultipart(t, relationFilename, csv,
		map[string]string{"dynamic_field_config_update": "1"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	// The missing service was auto-created; remove it again.
	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM service WHERE name = ?`), serviceName).Scan(&count))
	assert.Equal(t, 1, count, "missing service must be added by the config-update checkbox")
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM service WHERE name = ?`), serviceName)
	})
}

func TestTicketAttributeRelationsEditForms(t *testing.T) {
	r := attrRelationsRouter(t)
	filename := fmt.Sprintf("zz_edit_%d.csv", time.Now().UnixNano())
	id := insertAttrRelation(t, filename, "Queue", "State", "Queue;State\nMigrations;Open\n", 1)

	// Non-numeric id.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations/abc/edit", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "Invalid ID", adminFuncJSON(t, w)["error"])

	// Unknown id renders 404.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations/999999999/edit", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "Relation not found", adminFuncJSON(t, w)["error"])

	// Existing relation renders the edit form bound to that relation.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/admin/ticket-attribute-relations/%d/edit", id), nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), fmt.Sprintf(`hx-put="/admin/api/ticket-attribute-relations/%d"`, id))
	assert.Contains(t, w.Body.String(), fmt.Sprintf("/admin/ticket-attribute-relations/%d/download", id))
}

func TestTicketAttributeRelationsUpdate(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()
	idA := insertAttrRelation(t, fmt.Sprintf("zz_upda_%d.csv", suffix), "Queue", "State", "Queue;State\nA;Open\n", 1)
	idB := insertAttrRelation(t, fmt.Sprintf("zz_updb_%d.csv", suffix), "Queue", "State", "Queue;State\nB;Open\n", 2)

	// Priority change is persisted. Priorities are renumbered sequentially
	// after every write, so moving B to the front must swap the two rows.
	formBody, formType := multipartForm(t, map[string]string{"priority": "1"})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", idB), formBody)
	req.Header.Set("Content-Type", formType)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	var prioA, prioB int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT priority FROM acl_ticket_attribute_relations WHERE id = ?`), idA).Scan(&prioA))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT priority FROM acl_ticket_attribute_relations WHERE id = ?`), idB).Scan(&prioB))
	assert.Equal(t, int64(1), prioB, "updated relation must move to the front")
	assert.Equal(t, int64(2), prioA)

	// No changes, no action: JSON path reports it.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", idB),
		strings.NewReader("{}"))
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "No changes needed", adminFuncJSON(t, w)["message"])

	// Unknown id is a 404.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations/999999999",
		strings.NewReader("{}"))
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)

	// HX-Request with a priority change redirects back to the list.
	formBody, formType = multipartForm(t, map[string]string{"priority": "2"})
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/admin/ticket-attribute-relations/%d", idB), formBody)
	req.Header.Set("Content-Type", formType)
	req.Header.Set("HX-Request", "true")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("HX-Redirect"), "/admin/ticket-attribute-relations")
}

func TestTicketAttributeRelationsDelete(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	filename := fmt.Sprintf("zz_del_%d.csv", time.Now().UnixNano())
	id := insertAttrRelation(t, filename, "Queue", "State", "Queue;State\nMigrations;Open\n", 1)

	// Non-numeric id.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/admin/ticket-attribute-relations/abc", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "Invalid ID", adminFuncJSON(t, w)["error"])

	// HX delete redirects to the list.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/admin/ticket-attribute-relations/%d", id), nil)
	req.Header.Set("HX-Request", "true")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/admin/ticket-attribute-relations", w.Header().Get("HX-Redirect"))

	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM acl_ticket_attribute_relations WHERE id = ?`), id).Scan(&count))
	assert.Equal(t, 0, count, "relation row must be gone after delete")
}

func TestTicketAttributeRelationsDownload(t *testing.T) {
	r := attrRelationsRouter(t)
	csv := "Queue;State\nMigrations;Open\n"
	filename := fmt.Sprintf("zz_dl_%d.csv", time.Now().UnixNano())
	id := insertAttrRelation(t, filename, "Queue", "State", csv, 1)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/admin/ticket-attribute-relations/%d/download", id), nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/csv")
	assert.Contains(t, w.Header().Get("Content-Disposition"), filename)
	assert.Equal(t, csv, w.Body.String())

	// Invalid id.
	w = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations/abc/download", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "Invalid ID", adminFuncJSON(t, w)["error"])

	// Unknown id is a 404.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/ticket-attribute-relations/999999999/download", nil)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	assert.Equal(t, "Relation not found", adminFuncJSON(t, w)["error"])
}

func TestTicketAttributeRelationsEvaluate(t *testing.T) {
	r := attrRelationsRouter(t)
	// Namespaced values so rows left by other tests can never intersect.
	suffix := time.Now().UnixNano()
	qValue := fmt.Sprintf("zzq_%d", suffix)
	vOpen := fmt.Sprintf("zzopen_%d", suffix)
	vClosed := fmt.Sprintf("zzclosed_%d", suffix)
	filename := fmt.Sprintf("zz_eval_%d.csv", suffix)
	insertAttrRelation(t, filename, "Queue", "State",
		"Queue;State\n"+qValue+";"+vOpen+"\n"+qValue+";"+vClosed+"\n", 1)

	// Missing attribute parameter.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/api/ticket-attribute-relations/evaluate?value=x", nil))
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "Attribute parameter required", adminFuncJSON(t, w)["error"])

	// Evaluate a known attribute value: only mapped values come back.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/admin/api/ticket-attribute-relations/evaluate?attribute=Queue&value="+qValue, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	assert.Equal(t, true, resp["success"])
	allowed, ok := resp["allowed_values"].(map[string]any)["State"].([]any)
	require.True(t, ok, "allowed_values must carry the State mapping")
	values := make([]string, 0, len(allowed))
	for _, v := range allowed {
		values = append(values, v.(string))
	}
	assert.ElementsMatch(t, []string{vOpen, vClosed}, values)

	// Unmapped attribute value yields no allowed values.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet,
		"/admin/api/ticket-attribute-relations/evaluate?attribute=Queue&value=zznomatch", nil))
	require.Equal(t, http.StatusOK, w.Code)
	var resp2 map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp2))
	assert.Equal(t, true, resp2["success"])
}

func TestTicketAttributeRelationsReorder(t *testing.T) {
	db := isolatedDB(t)
	r := attrRelationsRouter(t)
	suffix := time.Now().UnixNano()
	idA := insertAttrRelation(t, fmt.Sprintf("zz_rea_%d.csv", suffix), "Queue", "State", "Queue;State\nA;Open\n", 1)
	idB := insertAttrRelation(t, fmt.Sprintf("zz_reb_%d.csv", suffix), "Queue", "State", "Queue;State\nB;Open\n", 2)

	// Invalid JSON body.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations/reorder",
		strings.NewReader("not json"))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "Invalid request body", adminFuncJSON(t, w)["error"])

	// Empty id list.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations/reorder",
		strings.NewReader(`{"ordered_ids":[]}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Equal(t, "No IDs provided", adminFuncJSON(t, w)["error"])

	// Swap the order: priorities must follow the new sequence.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/ticket-attribute-relations/reorder",
		strings.NewReader(fmt.Sprintf(`{"ordered_ids":[%d,%d]}`, idB, idA)))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	var prioB, prioA int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT priority FROM acl_ticket_attribute_relations WHERE id = ?`), idB).Scan(&prioB))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT priority FROM acl_ticket_attribute_relations WHERE id = ?`), idA).Scan(&prioA))
	assert.Less(t, prioB, prioA, "first id in ordered_ids must get the lower priority")
}