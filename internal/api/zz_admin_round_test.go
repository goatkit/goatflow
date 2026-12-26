package api

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

func adminRoundMultipart(t *testing.T, fields map[string]string, fileField, filename, contentType string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		require.NoError(t, mw.WriteField(k, v))
	}
	if fileField != "" {
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fileField, filename))
		if contentType != "" {
			h.Set("Content-Type", contentType)
		}
		part, err := mw.CreatePart(h)
		require.NoError(t, err)
		_, err = part.Write(content)
		require.NoError(t, err)
	}
	require.NoError(t, mw.Close())
	return &buf, mw.FormDataContentType()
}

func adminRoundSendMultipart(t *testing.T, r *gin.Engine, method, path string, fields map[string]string, fileField, filename, contentType string, content []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	buf, ct := adminRoundMultipart(t, fields, fileField, filename, contentType, content)
	req := httptest.NewRequest(method, path, buf)
	req.Header.Set("Content-Type", ct)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func adminRoundSendForm(t *testing.T, r *gin.Engine, method, path string, vals url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// TestAdminRoundAttachmentLifecycle covers create, list/search/filter, update,
// toggle, preview, download, delete, and security/validation regressions in
// internal/api/admin_attachment_handler.go.
func TestAdminRoundAttachmentLifecycle(t *testing.T) {
	db := isolatedDB(t)
	SetupTestTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "attround")
	grantAdminGroupMembership(t, actorID)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/attachments", handleAdminAttachment)
		r.POST("/admin/api/attachments", handleAdminAttachmentCreate)
		r.PUT("/admin/api/attachments/:id", handleAdminAttachmentUpdate)
		r.DELETE("/admin/api/attachments/:id", handleAdminAttachmentDelete)
		r.GET("/admin/api/attachments/:id/download", handleAdminAttachmentDownload)
		r.GET("/admin/api/attachments/:id/preview", handleAdminAttachmentPreview)
		r.POST("/admin/api/attachments/:id/toggle", handleAdminAttachmentToggle)
	})
	unauth := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/admin/api/attachments", handleAdminAttachmentCreate)
		r.PUT("/admin/api/attachments/:id", handleAdminAttachmentUpdate)
		r.DELETE("/admin/api/attachments/:id", handleAdminAttachmentDelete)
		r.POST("/admin/api/attachments/:id/toggle", handleAdminAttachmentToggle)
	})

	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	name1 := "RoundAttOne-" + suffix
	name2 := "RoundAttTwo-" + suffix
	var createdIDs []int
	t.Cleanup(func() {
		for _, id := range createdIDs {
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template_attachment WHERE standard_attachment_id = ?"), id)
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_attachment WHERE id = ?"), id)
		}
	})

	// Create validation errors & unauthenticated gate.
	w := adminFuncCall(t, r, http.MethodPost, "/admin/api/attachments", `{"not":"multipart"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": "   ", "valid_id": "1"}, "file", "a.txt", "text/plain", []byte("hi"), nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": name1, "valid_id": "99"}, "file", "a.txt", "text/plain", []byte("hi"), nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "out-of-range valid_id must return 400")

	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": name1, "valid_id": "1"}, "", "", "", nil, nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "missing file must return 400")

	w = adminRoundSendMultipart(t, unauth, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": name1, "valid_id": "1"}, "file", "a.txt", "text/plain", []byte("hi"), nil)
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// Create #1 with path traversal filename & leading/trailing spaces on name.
	pdfBytes := []byte("%PDF-1.4\n%test-pdf-payload\n")
	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": "  " + name1 + "  ", "comments": "Initial note", "valid_id": "1"},
		"file", "../../etc/report.pdf", "application/pdf", pdfBytes, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "attachmentCreated", w.Header().Get("HX-Trigger"))
	resp := adminFuncJSON(t, w)
	data := resp["data"].(map[string]any)
	id1 := int(data["id"].(float64))
	createdIDs = append(createdIDs, id1)
	assert.Equal(t, name1, data["name"], "name should be trimmed")
	assert.Equal(t, "report.pdf", data["filename"], "path traversal must be stripped")

	// Verify DB row directly.
	var storedName, storedFile, storedCT string
	var storedContent []byte
	var storedComments sql.NullString
	var storedValid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT name, filename, content_type, content, comments, valid_id FROM standard_attachment WHERE id = ?"), id1).
		Scan(&storedName, &storedFile, &storedCT, &storedContent, &storedComments, &storedValid))
	assert.Equal(t, name1, storedName)
	assert.Equal(t, "report.pdf", storedFile)
	assert.Equal(t, "application/pdf", storedCT)
	assert.Equal(t, pdfBytes, storedContent)
	assert.True(t, storedComments.Valid)
	assert.Equal(t, "Initial note", storedComments.String)
	assert.Equal(t, 1, storedValid)

	// Duplicate create rejected (even with surrounding spaces).
	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": " " + name1 + " "}, "file", "dup.txt", "text/plain", []byte("dup"), nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Create #2 with HTML content and Windows path filename + missing Content-Type.
	htmlBytes := []byte("<html><body><script>alert(1)</script></body></html>")
	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/api/attachments",
		map[string]string{"name": name2, "valid_id": "1"},
		"file", `C:\Users\evil\page.html`, "text/html", htmlBytes, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	id2 := int(adminFuncJSON(t, w)["data"].(map[string]any)["id"].(float64))
	createdIDs = append(createdIDs, id2)
	assert.Equal(t, "page.html", adminFuncJSON(t, w)["data"].(map[string]any)["filename"])

	// List page: all, search, valid filter, invalid filter.
	w = adminFuncCall(t, r, http.MethodGet, "/admin/attachments?search="+url.QueryEscape(name1)+"&valid=valid", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), name1)
	assert.NotContains(t, w.Body.String(), name2)

	w = adminFuncCall(t, r, http.MethodGet, "/admin/attachments?search="+url.QueryEscape(name1)+"&valid=invalid", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "report.pdf", "valid attachment row must be excluded by valid=invalid filter")

	// Download & Preview safety checks.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodGet, "/admin/api/attachments/bad/download", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/api/attachments/999999999/download", "").Code)
	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/api/attachments/%d/download", id1), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, pdfBytes, w.Body.Bytes())
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.True(t, strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;"))

	// Preview: PDF inline + CSP sandbox; HTML forced to attachment + octet-stream.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodGet, "/admin/api/attachments/bad/preview", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/api/attachments/999999999/preview", "").Code)

	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/api/attachments/%d/preview", id1), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, strings.HasPrefix(w.Header().Get("Content-Disposition"), "inline;"), w.Header().Get("Content-Disposition"))
	assert.Contains(t, w.Header().Get("Content-Security-Policy"), "sandbox")
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))

	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/api/attachments/%d/preview", id2), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment;"), "HTML must never render inline")
	assert.Equal(t, "application/octet-stream", w.Header().Get("Content-Type"))

	// Update regressions: bad ID, unauth, whitespace name, duplicate name, bad valid_id, missing ID.
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPut, "/admin/api/attachments/abc",
		map[string]string{"comments": "x"}, "", "", "", nil, nil).Code)
	assert.Equal(t, http.StatusUnauthorized, adminRoundSendMultipart(t, unauth, http.MethodPut, fmt.Sprintf("/admin/api/attachments/%d", id1),
		map[string]string{"comments": "x"}, "", "", "", nil, nil).Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPut, fmt.Sprintf("/admin/api/attachments/%d", id1),
		map[string]string{"name": "   "}, "", "", "", nil, nil).Code, "whitespace-only name must be rejected")
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPut, fmt.Sprintf("/admin/api/attachments/%d", id1),
		map[string]string{"name": name2}, "", "", "", nil, nil).Code, "renaming to duplicate name must return 400")
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPut, fmt.Sprintf("/admin/api/attachments/%d", id1),
		map[string]string{"valid_id": "999"}, "", "", "", nil, nil).Code, "invalid valid_id must return 400")
	assert.Equal(t, http.StatusNotFound, adminRoundSendMultipart(t, r, http.MethodPut, "/admin/api/attachments/999999999",
		map[string]string{"comments": "x"}, "", "", "", nil, nil).Code)

	// Valid update: clear comments, change valid_id, replace file with sanitized filename.
	newBytes := []byte("updated-body")
	w = adminRoundSendMultipart(t, r, http.MethodPut, fmt.Sprintf("/admin/api/attachments/%d", id1),
		map[string]string{"clear_comments": "1", "valid_id": "3"},
		"file", "../subdir/updated.txt", "text/plain", newBytes, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "attachmentUpdated", w.Header().Get("HX-Trigger"))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT filename, content_type, content, comments, valid_id FROM standard_attachment WHERE id = ?"), id1).
		Scan(&storedFile, &storedCT, &storedContent, &storedComments, &storedValid))
	assert.Equal(t, "updated.txt", storedFile)
	assert.Equal(t, "text/plain", storedCT)
	assert.Equal(t, newBytes, storedContent)
	assert.False(t, storedComments.Valid, "clear_comments=1 should NULL comments")
	assert.Equal(t, 3, storedValid)

	// Toggle: bad ID, bad JSON, invalid valid_id (0, 99), unauth, 404, then valid toggle 3->1.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, "/admin/api/attachments/bad/toggle", `{"valid_id":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/admin/api/attachments/%d/toggle", id1), `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/admin/api/attachments/%d/toggle", id1), `{}`).Code, "valid_id=0 must return 400")
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/admin/api/attachments/%d/toggle", id1), `{"valid_id":42}`).Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, http.MethodPost, fmt.Sprintf("/admin/api/attachments/%d/toggle", id1), `{"valid_id":1}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodPost, "/admin/api/attachments/999999999/toggle", `{"valid_id":1}`).Code)

	w = adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/admin/api/attachments/%d/toggle", id1), `{"valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM standard_attachment WHERE id = ?"), id1).Scan(&storedValid))
	assert.Equal(t, 1, storedValid)

	// Delete: bad ID, unauth, 404, then soft-delete sets valid_id=2.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodDelete, "/admin/api/attachments/bad", "").Code)
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, unauth, http.MethodDelete, fmt.Sprintf("/admin/api/attachments/%d", id1), "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodDelete, "/admin/api/attachments/999999999", "").Code)

	w = adminFuncCall(t, r, http.MethodDelete, fmt.Sprintf("/admin/api/attachments/%d", id1), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "attachmentDeleted", w.Header().Get("HX-Trigger"))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT valid_id FROM standard_attachment WHERE id = ?"), id1).Scan(&storedValid))
	assert.Equal(t, 2, storedValid)
}

// TestAdminRoundTemplatesLifecycle covers pages, CRUD, queue & attachment
// associations, transactional rollback safety, export/import, and security/bug
// regressions in internal/api/admin_templates_handlers.go.
func TestAdminRoundTemplatesLifecycle(t *testing.T) {
	db := isolatedDB(t)
	SetupTestTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "tplround")
	grantAdminGroupMembership(t, actorID)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/templates", handleAdminStandardTemplates)
		r.GET("/admin/templates/new", handleAdminStandardTemplateNew)
		r.GET("/admin/templates/import", handleAdminStandardTemplateImport)
		r.GET("/admin/templates/export-all", handleExportAllStandardTemplates)
		r.GET("/admin/templates/:id", handleAdminStandardTemplateEdit)
		r.GET("/admin/templates/:id/queues", handleAdminStandardTemplateQueues)
		r.PUT("/admin/templates/:id/queues", handleUpdateStandardTemplateQueues)
		r.GET("/admin/templates/:id/attachments", handleAdminStandardTemplateAttachments)
		r.PUT("/admin/templates/:id/attachments", handleUpdateStandardTemplateAttachments)
		r.GET("/admin/templates/:id/export", handleExportStandardTemplate)
		r.POST("/admin/templates", handleCreateStandardTemplate)
		r.PUT("/admin/templates/:id", handleUpdateStandardTemplate)
		r.DELETE("/admin/templates/:id", handleDeleteStandardTemplate)
		r.POST("/admin/templates/import", handleImportStandardTemplates)
	})

	q1, q1Name := createIsolatedQueue(t, "tplrq1")
	q2, _ := createIsolatedQueue(t, "tplrq2")

	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	attName := "TplRoundAtt-" + suffix
	attID64, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO standard_attachment
			(name, filename, content_type, content, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'doc.txt', 'text/plain', ?, 'tpl att', 1, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)
		RETURNING id
	`), attName, []byte("attachment-data"), actorID, actorID)
	require.NoError(t, err)
	attID := int(attID64)

	tplName := "RoundTpl-" + suffix
	tplEvilName := `RoundTplEvil"` + suffix
	tplImportedName := "RoundTplImp-" + suffix
	t.Cleanup(func() {
		for _, n := range []string{tplName, tplEvilName, tplImportedName} {
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM queue_standard_template WHERE standard_template_id IN (SELECT id FROM standard_template WHERE LOWER(name) = LOWER(?))"), n)
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template_attachment WHERE standard_template_id IN (SELECT id FROM standard_template WHERE LOWER(name) = LOWER(?))"), n)
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template WHERE LOWER(name) = LOWER(?)"), n)
		}
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_template_attachment WHERE standard_attachment_id = ?"), attID)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_attachment WHERE id = ?"), attID)
	})

	// Pages: list, new, import render cleanly.
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, http.MethodGet, "/admin/templates/new", "").Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, http.MethodGet, "/admin/templates/import", "").Code)

	// Validation: invalid valid_id rejected.
	w := adminRoundSendForm(t, r, http.MethodPost, "/admin/templates", url.Values{
		"name": {tplName}, "text": {"Body"}, "valid_id": {"99"},
	}, nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "out-of-range valid_id must return 400")

	// Create template with multiple types.
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/templates", url.Values{
		"name":          {tplName},
		"text":          {"Plain response text"},
		"template_type": {"Forward", "Answer"},
		"comments":      {"Round test comment"},
		"valid_id":      {"1"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	tplID := int(adminFuncJSON(t, w)["id"].(float64))

	// Create second template via HTMX with a quote in its name (for export header test).
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/templates", url.Values{
		"name": {tplEvilName}, "text": {"Evil header test"}, "valid_id": {"2"},
	}, map[string]string{"HX-Request": "true"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/admin/templates", w.Header().Get("HX-Redirect"))
	var evilID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM standard_template WHERE name = ?"), tplEvilName).Scan(&evilID))

	// List page with filters & sorting.
	w = adminFuncCall(t, r, http.MethodGet, "/admin/templates?search="+url.QueryEscape(tplName)+"&valid=valid&type=Answer&sort=queue_count&order=desc", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), tplName)
	assert.NotContains(t, w.Body.String(), tplEvilName)

	w = adminFuncCall(t, r, http.MethodGet, "/admin/templates?search="+url.QueryEscape(tplEvilName)+"&valid=invalid&sort=change_time&order=asc", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "RoundTplEvil&quot;"+suffix, "template name with quote must render HTML-escaped in list")

	// Edit page: valid, bad ID, missing ID.
	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d", tplID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), tplName)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodGet, "/admin/templates/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/templates/999999999", "").Code)

	// Update: empty content_type/template_type retain defaults, HTMX redirect works, duplicate rename returns 409.
	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/admin/templates/%d", tplID), url.Values{
		"name": {tplEvilName}, "text": {"conflict"},
	}, nil)
	assert.Equal(t, http.StatusConflict, w.Code)

	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/admin/templates/%d", tplID), url.Values{
		"name": {tplName}, "text": {"Updated plain text"}, "valid_id": {"1"},
	}, map[string]string{"HX-Request": "true"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/admin/templates", w.Header().Get("HX-Redirect"))
	gotTpl, err := GetStandardTemplate(tplID)
	require.NoError(t, err)
	assert.Equal(t, "text/plain", gotTpl.ContentType)
	assert.Equal(t, "Answer", gotTpl.TemplateType)

	// Queue assignments: page, PUT with duplicate & invalid <=0 IDs deduplicated, HTMX Referer redirect.
	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d/queues", tplID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodGet, "/admin/templates/bad/queues", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/templates/999999999/queues", "").Code)

	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/admin/templates/%d/queues", tplID), url.Values{
		"queue_ids": {strconv.Itoa(q1), strconv.Itoa(q1), "0", "-5", strconv.Itoa(q2)},
	}, map[string]string{"HX-Request": "true", "Referer": "http://localhost/admin/queue-templates"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/admin/queue-templates", w.Header().Get("HX-Redirect"))
	qIDs, err := GetTemplateQueues(tplID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{q1, q2}, qIDs)

	// Transaction rollback regression: assigning a non-existent queue ID fails
	// and MUST NOT wipe the existing [q1, q2] assignments.
	err = SetTemplateQueues(tplID, []int{999999999}, actorID)
	assert.Error(t, err)
	qIDs, err = GetTemplateQueues(tplID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{q1, q2}, qIDs, "failed SetTemplateQueues must roll back DELETE")

	// Attachment assignments: page, PUT with duplicates, HTMX Referer redirect, rollback safety.
	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d/attachments", tplID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/templates/999999999/attachments", "").Code)

	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/admin/templates/%d/attachments", tplID), url.Values{
		"attachment_ids": {strconv.Itoa(attID), strconv.Itoa(attID), "0"},
	}, map[string]string{"HX-Request": "true", "Referer": "http://localhost/admin/template-attachments"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "/admin/template-attachments", w.Header().Get("HX-Redirect"))
	aIDs, err := GetTemplateAttachments(tplID)
	require.NoError(t, err)
	assert.Equal(t, []int{attID}, aIDs)

	err = SetTemplateAttachments(tplID, []int{999999999}, actorID)
	assert.Error(t, err)
	aIDs, err = GetTemplateAttachments(tplID)
	require.NoError(t, err)
	assert.Equal(t, []int{attID}, aIDs, "failed SetTemplateAttachments must roll back DELETE")

	// Export regressions: 404 on missing template, safe Content-Disposition on quote in name, ExportAll.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodGet, "/admin/templates/999999999/export", "").Code,
		"missing template export must return 404, not 500")

	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d/export", evilID), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.NotContains(t, w.Header().Get("Content-Disposition"), `evil"`+suffix, "raw quote must be escaped in Content-Disposition")

	w = adminFuncCall(t, r, http.MethodGet, fmt.Sprintf("/admin/templates/%d/export", tplID), "")
	require.Equal(t, http.StatusOK, w.Code)
	var singleExp TemplateExportFile
	require.NoError(t, yaml.Unmarshal(w.Body.Bytes(), &singleExp))
	require.Len(t, singleExp.Templates, 1)
	assert.Contains(t, singleExp.Templates[0].Queues, q1Name)
	assert.Contains(t, singleExp.Templates[0].Attachments, attName)

	w = adminFuncCall(t, r, http.MethodGet, "/admin/templates/export-all", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, w.Body.String(), tplName)

	// Import regressions: empty file 400, missing file 400, case-insensitive overwrite, new template with queue+attachment.
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPost, "/admin/templates/import",
		nil, "", "", "", nil, nil).Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPost, "/admin/templates/import",
		nil, "file", "empty.yaml", "application/x-yaml", []byte{}, nil).Code, "0-byte import must return 400, not 500")

	importYAML := fmt.Sprintf(`version: "1.0"
templates:
  - name: ""
    text: skipped
  - name: "%s"
    text: "Overwritten via lowercase name"
    valid: true
  - name: "%s"
    text: "Imported brand new"
    template_type: "Note"
    valid: true
    queues:
      - "%s"
    attachments:
      - "%s"
`, strings.ToLower(tplName), tplImportedName, q1Name, attName)

	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/templates/import",
		map[string]string{"overwrite": "1"}, "file", "import.yaml", "application/x-yaml", []byte(importYAML), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	impResp := adminFuncJSON(t, w)
	assert.Equal(t, float64(2), impResp["imported"], "both case-insensitive overwrite and new template must import")
	assert.Equal(t, float64(1), impResp["skipped"], "empty-name entry skipped")

	gotTpl, err = GetStandardTemplate(tplID)
	require.NoError(t, err)
	assert.Equal(t, "Overwritten via lowercase name", gotTpl.Text, "case-insensitive overwrite must update existing row")

	var impID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM standard_template WHERE name = ?"), tplImportedName).Scan(&impID))
	impQueues, err := GetTemplateQueues(impID)
	require.NoError(t, err)
	assert.Equal(t, []int{q1}, impQueues)
	impAtts, err := GetTemplateAttachments(impID)
	require.NoError(t, err)
	assert.Equal(t, []int{attID}, impAtts)

	// HTMX import emits toast trigger + HX-Redirect.
	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/templates/import",
		map[string]string{"overwrite": "0"}, "file", "import.yaml", "application/x-yaml", []byte(importYAML),
		map[string]string{"HX-Request": "true"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/admin/templates", w.Header().Get("HX-Redirect"))
	assert.Contains(t, w.Header().Get("HX-Trigger"), "showToast")

	// Atomic delete removes template and both join tables.
	w = adminFuncCall(t, r, http.MethodDelete, fmt.Sprintf("/admin/templates/%d", tplID), "")
	require.Equal(t, http.StatusOK, w.Code)
	qAfter, err := GetTemplateQueues(tplID)
	require.NoError(t, err)
	assert.Empty(t, qAfter)
	aAfter, err := GetTemplateAttachments(tplID)
	require.NoError(t, err)
	assert.Empty(t, aAfter)
}

// TestAdminRoundDynamicFieldsLifecycle covers CRUD across field types,
// validation regressions, screen configs, and export/import end to end in
// internal/api/admin_dynamic_fields_handlers.go.
func TestAdminRoundDynamicFieldsLifecycle(t *testing.T) {
	db := isolatedDB(t)
	SetupTestTemplateRenderer(t)
	actorID, _ := createIsolatedAgent(t, "dfround")
	grantAdminGroupMembership(t, actorID)

	r := adminFuncRouter(t, actorID, func(r *gin.Engine) {
		RegisterDynamicFieldRoutes(r.Group("/api"), r.Group("/admin"))
	})

	ts := strconv.FormatInt(time.Now().UnixNano()%1_000_000_000, 10)
	textName := "RoundDFText" + ts
	areaName := "RoundDFArea" + ts
	dateName := "RoundDFDate" + ts
	dropName := "RoundDFDrop" + ts
	autoName := "RoundDFAuto" + ts
	impName := "RoundDFImp" + ts
	internalName := "RoundDFInt" + ts
	allNames := []string{textName, areaName, dateName, dropName, autoName, impName, internalName}
	t.Cleanup(func() {
		for _, n := range allNames {
			var fid int
			if err := db.QueryRow(database.ConvertPlaceholders("SELECT id FROM dynamic_field WHERE name = ?"), n).Scan(&fid); err == nil && fid > 0 {
				_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM dynamic_field_screen_config WHERE field_id = ?"), fid)
				_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM dynamic_field_value WHERE field_id = ?"), fid)
				_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM dynamic_field WHERE id = ?"), fid)
			}
		}
	})

	// Validation regressions on POST /api/dynamic-fields.
	badCases := []struct {
		desc string
		vals url.Values
	}{
		{"javascript link XSS", url.Values{"name": {textName}, "field_type": {DFTypeText}, "link": {"javascript:alert(1)"}}},
		{"data link XSS", url.Values{"name": {textName}, "field_type": {DFTypeText}, "link": {"data:text/html,<b>x</b>"}}},
		{"invalid regex", url.Values{"name": {textName}, "field_type": {DFTypeText}, "regex_list": {"[unclosed"}}},
		{"invalid valid_id", url.Values{"name": {textName}, "field_type": {DFTypeText}, "valid_id": {"99"}}},
		{"negative rows", url.Values{"name": {areaName}, "field_type": {DFTypeTextArea}, "rows": {"-3"}}},
		{"negative cols", url.Values{"name": {areaName}, "field_type": {DFTypeTextArea}, "cols": {"-1"}}},
		{"negative years_in_past", url.Values{"name": {dateName}, "field_type": {DFTypeDate}, "years_in_past": {"-5"}}},
		{"negative years_in_future", url.Values{"name": {dateName}, "field_type": {DFTypeDateTime}, "years_in_future": {"-2"}}},
		{"non-alphanumeric name", url.Values{"name": {"Bad-Name!"}, "field_type": {DFTypeText}}},
		{"dropdown without values", url.Values{"name": {dropName}, "field_type": {DFTypeDropdown}}},
		{"invalid object_type", url.Values{"name": {textName}, "field_type": {DFTypeText}, "object_type": {"Bogus"}}},
	}
	for _, tc := range badCases {
		w := adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", tc.vals, nil)
		assert.Equal(t, http.StatusBadRequest, w.Code, "case %s: %s", tc.desc, w.Body.String())
	}

	// Create Text field with safe https link + valid regex.
	w := adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name":          {textName},
		"label":         {"Tracker Reference"},
		"field_type":    {DFTypeText},
		"object_type":   {DFObjectTicket},
		"field_order":   {"5"},
		"valid_id":      {"1"},
		"default_value": {"TRK-000"},
		"regex_list":    {`^TRK-[0-9]+$`},
		"link":          {"https://tracker.example.test/item/123"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	textID := int(adminFuncJSON(t, w)["id"].(float64))

	df, err := GetDynamicField(textID)
	require.NoError(t, err)
	require.NotNil(t, df)
	require.NotNil(t, df.Config)
	assert.Equal(t, "https://tracker.example.test/item/123", df.Config.Link)
	require.Len(t, df.Config.RegExList, 1)
	assert.Equal(t, `^TRK-[0-9]+$`, df.Config.RegExList[0].Value)

	// Duplicate name returns 409.
	w = adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name": {textName}, "field_type": {DFTypeText},
	}, nil)
	assert.Equal(t, http.StatusConflict, w.Code)

	// Create TextArea, Date, Dropdown (with key=val, possible_none, translatable), and AutoConfig Checkbox.
	w = adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name": {areaName}, "field_type": {DFTypeTextArea}, "rows": {"6"}, "cols": {"80"},
	}, map[string]string{"HX-Request": "true"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/admin/dynamic-fields", w.Header().Get("HX-Redirect"))

	w = adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name": {dateName}, "field_type": {DFTypeDateTime}, "years_in_past": {"3"}, "years_in_future": {"7"}, "date_restriction": {"disable_past_dates"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name": {dropName}, "field_type": {DFTypeDropdown}, "possible_values": {"a=Alpha\nb=Beta\nGamma"},
		"possible_none": {"1"}, "translatable_values": {"1"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	dropID := int(adminFuncJSON(t, w)["id"].(float64))
	dropDF, err := GetDynamicField(dropID)
	require.NoError(t, err)
	assert.Equal(t, "Alpha", dropDF.Config.PossibleValues["a"])
	assert.Equal(t, "Gamma", dropDF.Config.PossibleValues["Gamma"])
	assert.Equal(t, 1, dropDF.Config.PossibleNone)
	assert.Equal(t, 1, dropDF.Config.TranslatableValues)

	w = adminRoundSendForm(t, r, http.MethodPost, "/api/dynamic-fields", url.Values{
		"name": {autoName}, "field_type": {DFTypeCheckbox}, "auto_config": {"1"}, "default_value": {"1"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	autoID := int(adminFuncJSON(t, w)["id"].(float64))
	autoDF, err := GetDynamicField(autoID)
	require.NoError(t, err)
	assert.Equal(t, "1", autoDF.Config.DefaultValue)

	// GET /api/dynamic-fields filters.
	w = adminFuncCall(t, r, http.MethodGet, "/api/dynamic-fields?object_type=Ticket&field_type=Dropdown", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), dropName)
	assert.NotContains(t, w.Body.String(), textName)

	// Update field: bad ID, 404, invalid form/validate, duplicate rename 409, valid HTMX & JSON update.
	assert.Equal(t, http.StatusBadRequest, adminRoundSendForm(t, r, http.MethodPut, "/api/dynamic-fields/bad", url.Values{"name": {textName}, "field_type": {DFTypeText}}, nil).Code)
	assert.Equal(t, http.StatusNotFound, adminRoundSendForm(t, r, http.MethodPut, "/api/dynamic-fields/999999999", url.Values{"name": {textName}, "field_type": {DFTypeText}}, nil).Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d", textID), url.Values{"name": {textName}, "field_type": {DFTypeText}, "link": {"javascript:void(0)"}}, nil).Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d", textID), url.Values{"name": {"Bad-Name!"}, "field_type": {DFTypeText}}, nil).Code)
	assert.Equal(t, http.StatusConflict, adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d", textID), url.Values{"name": {dropName}, "field_type": {DFTypeText}}, nil).Code)

	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d", textID), url.Values{
		"name": {textName}, "label": {"JSON Updated Tracker"}, "field_type": {DFTypeText}, "object_type": {DFObjectTicket}, "valid_id": {"1"},
	}, nil)
	require.Equal(t, http.StatusOK, w.Code)

	w = adminRoundSendForm(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d", textID), url.Values{
		"name": {textName}, "label": {"Updated Tracker"}, "field_type": {DFTypeText}, "object_type": {DFObjectTicket}, "valid_id": {"1"},
	}, map[string]string{"HX-Request": "true"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "/admin/dynamic-fields", w.Header().Get("HX-Redirect"))
	df, _ = GetDynamicField(textID)
	assert.Equal(t, "Updated Tracker", df.Label)

	// Screen config regressions & persistence.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, "/api/dynamic-fields/bad/screen", `{"screen_key":"AgentTicketPhone","config_value":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/api/dynamic-fields/%d/screen", textID), `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPut, "/api/dynamic-fields/bad/screens", `{"configs":{"AgentTicketPhone":1}}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d/screens", textID), `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d/screens", textID), `{"configs":{"":1}}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/api/dynamic-fields/%d/screen", textID), `{"screen_key":"","config_value":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/api/dynamic-fields/%d/screen", textID), `{"screen_key":"AgentTicketPhone","config_value":5}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodPost, "/api/dynamic-fields/999999999/screen", `{"screen_key":"AgentTicketPhone","config_value":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d/screens", textID), `{"configs":{"AgentTicketPhone":-1}}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodPut, "/api/dynamic-fields/999999999/screens", `{"configs":{"AgentTicketPhone":1}}`).Code)

	w = adminFuncCall(t, r, http.MethodPost, fmt.Sprintf("/api/dynamic-fields/%d/screen", textID), `{"screen_key":"AgentTicketPhone","config_value":2}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r, http.MethodPut, fmt.Sprintf("/api/dynamic-fields/%d/screens", textID), `{"configs":{"AgentTicketPhone":1,"AgentTicketZoom":1}}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	screenFields, err := GetDynamicFieldsForScreen(DFObjectTicket, "AgentTicketZoom")
	require.NoError(t, err)
	foundOnScreen := false
	for _, sf := range screenFields {
		if sf.ID == textID {
			foundOnScreen = true
			break
		}
	}
	assert.True(t, foundOnScreen, "saved screen config must appear in GetDynamicFieldsForScreen")

	// Export page & action: empty selection redirects; selected field + screen exports YAML.
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, http.MethodGet, "/admin/dynamic-fields/export", "").Code)
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/export", url.Values{}, nil)
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Contains(t, w.Header().Get("Location"), "error=no_selection")

	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/export", url.Values{
		"field_config":  {textName},
		"screen_config": {textName},
	}, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	exportedYAML := w.Body.Bytes()
	assert.Contains(t, string(exportedYAML), textName)
	assert.Contains(t, string(exportedYAML), "AgentTicketZoom")

	// Import page, action (missing file, empty file, invalid YAML, valid preview), and confirm.
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, http.MethodGet, "/admin/dynamic-fields/import", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPost, "/admin/dynamic-fields/import",
		nil, "", "", "", nil, nil).Code)
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPost, "/admin/dynamic-fields/import",
		nil, "yaml_file", "empty.yml", "application/x-yaml", []byte{}, nil).Code, "empty file must return 400")
	assert.Equal(t, http.StatusBadRequest, adminRoundSendMultipart(t, r, http.MethodPost, "/admin/dynamic-fields/import",
		nil, "yaml_file", "bad.yml", "application/x-yaml", []byte(":::not yaml ["), nil).Code)

	impYAML := strings.ReplaceAll(string(exportedYAML), textName, impName)
	w = adminRoundSendMultipart(t, r, http.MethodPost, "/admin/dynamic-fields/import",
		nil, "yaml_file", "fields.yml", "application/x-yaml", []byte(impYAML), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), impName)

	// Confirm error redirects.
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/import/confirm", url.Values{}, nil)
	assert.Equal(t, http.StatusFound, w.Code)
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/import/confirm", url.Values{"yaml_data": {"!!!not-base64!!!"}}, nil)
	assert.Equal(t, http.StatusFound, w.Code)
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/import/confirm", url.Values{"yaml_data": {base64.StdEncoding.EncodeToString([]byte("nope: true"))}}, nil)
	assert.Equal(t, http.StatusFound, w.Code)

	// Confirm actual import creates field in DB.
	w = adminRoundSendForm(t, r, http.MethodPost, "/admin/dynamic-fields/import/confirm", url.Values{
		"yaml_data":     {base64.StdEncoding.EncodeToString([]byte(impYAML))},
		"field_config":  {impName},
		"screen_config": {impName},
		"overwrite":     {"1"},
	}, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	impField, err := GetDynamicFieldByName(impName)
	require.NoError(t, err)
	require.NotNil(t, impField, "confirmed import must persist field in DB")

	// Internal field cannot be deleted (403); normal field deletes cleanly via HTMX.
	internalID, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO dynamic_field (internal_field, name, label, field_order, field_type, object_type, config, valid_id, create_time, create_by, change_time, change_by)
		VALUES (1, ?, 'Internal', 1, 'Text', 'Ticket', '---', 1, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)
		RETURNING id
	`), internalName, actorID, actorID)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, adminFuncCall(t, r, http.MethodDelete, fmt.Sprintf("/api/dynamic-fields/%d", internalID), "").Code)

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, http.MethodDelete, "/api/dynamic-fields/bad", "").Code)
	w = adminFuncCall(t, r, http.MethodDelete, fmt.Sprintf("/api/dynamic-fields/%d", autoID), "")
	require.Equal(t, http.StatusOK, w.Code)
	deletedDF, err := GetDynamicField(autoID)
	require.NoError(t, err)
	assert.Nil(t, deletedDF)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, http.MethodDelete, fmt.Sprintf("/api/dynamic-fields/%d", autoID), "").Code)

	// HTMX delete emits HX-Trigger: fieldDeleted.
	reqDel := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/dynamic-fields/%d", dropID), nil)
	reqDel.Header.Set("HX-Request", "true")
	wDel := httptest.NewRecorder()
	r.ServeHTTP(wDel, reqDel)
	require.Equal(t, http.StatusOK, wDel.Code)
	assert.Equal(t, "fieldDeleted", wDel.Header().Get("HX-Trigger"))
}

// TestAdminRoundCalendarTemplateEscaping verifies that templates/pages/calendar/index.pongo2
// renders clean JSON in #calendar-i18n without HTML entity corruption (&amp; / &#39;)
// across locales and preserves the month-rollover and recurring-master fixes.
func TestAdminRoundCalendarTemplateEscaping(t *testing.T) {
	gin.SetMode(gin.TestMode)
	renderer, err := shared.NewTemplateRenderer(filepath.Join("..", "..", "templates"))
	require.NoError(t, err)

	renderForLang := func(lang string) (string, map[string]string) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/calendar", nil)
		c.Request.AddCookie(&http.Cookie{Name: "lang", Value: lang})
		renderer.HTML(c, http.StatusOK, "pages/calendar/index.pongo2", pongo2.Context{
			"PluginTitle": "Calendar",
			"ActivePage":  "calendar",
			"User":        map[string]any{"Login": "agent"},
		})
		require.Equal(t, http.StatusOK, w.Code)
		body := w.Body.String()
		re := regexp.MustCompile(`(?s)<script id="calendar-i18n" type="application/json">(.*?)</script>`)
		m := re.FindStringSubmatch(body)
		require.Len(t, m, 2, "missing calendar-i18n JSON script")
		var dict map[string]string
		require.NoError(t, json.Unmarshal([]byte(m[1]), &dict), "invalid JSON for lang=%s: %s", lang, m[1])
		return body, dict
	}

	bodyEN, dictEN := renderForLang("en")
	assert.Equal(t, "Settings & sharing…", dictEN["settingsAndSharing"], "must not contain &amp; entity")
	assert.Equal(t, "Details & iCal…", dictEN["detailsAndIcal"], "must not contain &amp; entity")
	assert.Equal(t, "Calendar Settings & Sharing", dictEN["editCalendarHeading"], "must not contain &amp; entity")
	assert.Equal(t, "iCal Subscription & Export", dictEN["icalSectionHeading"], "must not contain &amp; entity")

	_, dictTLH := renderForLang("tlh")
	assert.Equal(t, "wa'leS pagh", dictTLH["title"], "must not contain &#39; entity")

	// Verify key JS fixes are present in rendered output.
	assert.Contains(t, bodyEN, "new Date(state.cursor.getFullYear(), state.cursor.getMonth() - 1, 1)")
	assert.Contains(t, bodyEN, "new Date(state.cursor.getFullYear(), state.cursor.getMonth() + 1, 1)")
	assert.Contains(t, bodyEN, "setApptModalWritable")
	assert.Contains(t, bodyEN, "ap.is_occurrence && masterID")
}
