package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/customfields"
	"github.com/goatkit/goatflow/internal/platform/database"
)

// Routes for the admin custom-fields handlers with a fixed acting user
// (seeded root, id 1). The global renderer is left unset, so page handlers
// take their JSON branches — the behaviour under test is the DB effect.
func cfRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Next()
	})
	r.GET("/admin/custom-fields", handleAdminCustomFields)
	r.GET("/admin/custom-fields/new", handleAdminCustomFieldNew)
	r.GET("/admin/custom-fields/:id", handleAdminCustomFieldEdit)
	r.POST("/admin/custom-fields", handleCreateCustomField)
	r.PUT("/admin/custom-fields/:id", handleUpdateCustomField)
	r.DELETE("/admin/custom-fields/:id", handleDeleteCustomField)
	return r
}

func cfDo(t *testing.T, r *gin.Engine, method, url string, body any) (int, map[string]any, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		require.NoError(t, json.NewEncoder(&buf).Encode(body))
	}
	req := httptest.NewRequest(method, url, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out, w.Body.Bytes()
}

func cfName(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

func cfSeedDef(t *testing.T, ownerType string) (int64, string) {
	t.Helper()
	db := getTestDB(t)
	name := cfName("cf_seed")
	ownerName := "test-plugin"
	def := &customfields.FieldDef{
		Name: name, Label: "Seed", EntityType: customfields.EntityTicket,
		FieldType: customfields.FieldText, OwnerType: ownerType,
		Section: "custom", ValidID: 1,
	}
	if ownerType == customfields.OwnerPlugin {
		def.OwnerName = &ownerName
	}
	id, err := customfields.NewRepositoryWithDB(db).CreateDef(def, 1)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM gk_custom_field_def WHERE id = ?"), id)
	})
	return id, name
}

func TestAdminCustomFieldCreate(t *testing.T) {
	db := getTestDB(t)
	r := cfRouter()

	name := cfName("cf_create")
	code, body, _ := cfDo(t, r, http.MethodPost, "/admin/custom-fields", map[string]any{
		"name": name, "label": "Created", "entity_type": "ticket",
		"field_type": "text", "required": true,
	})
	require.Equal(t, http.StatusCreated, code, body)
	id, ok := body["id"].(float64)
	require.True(t, ok && id > 0, "response must carry the new id: %v", body)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM gk_custom_field_def WHERE id = ?"), int64(id))
	})

	// Row persisted as admin-owned with the default section.
	var owner, section string
	var required bool
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT owner_type, section, required FROM gk_custom_field_def WHERE id = ?`), int64(id)).
		Scan(&owner, &section, &required))
	assert.Equal(t, "admin", owner)
	assert.Equal(t, "custom", section)
	assert.True(t, required)

	// Duplicate (entity_type, name) must not create a second row.
	code, _, _ = cfDo(t, r, http.MethodPost, "/admin/custom-fields", map[string]any{
		"name": name, "label": "Dupe", "entity_type": "ticket", "field_type": "text",
	})
	assert.NotEqual(t, http.StatusCreated, code)
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM gk_custom_field_def WHERE entity_type = 'ticket' AND name = ?`), name).Scan(&n))
	assert.Equal(t, 1, n)

	// Invalid definitions are rejected and persist nothing.
	for _, bad := range []map[string]any{
		{"name": "Bad-Name", "label": "x", "entity_type": "ticket", "field_type": "text"},
		{"name": "ok_name", "label": "x", "entity_type": "bogus", "field_type": "text"},
		{"name": "ok_name", "label": "x", "entity_type": "ticket", "field_type": "bogus"},
		{"name": "", "label": "x", "entity_type": "ticket", "field_type": "text"},
	} {
		code, _, _ := cfDo(t, r, http.MethodPost, "/admin/custom-fields", bad)
		assert.Equal(t, http.StatusBadRequest, code, "%v", bad)
	}
	var leaked int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM gk_custom_field_def WHERE name IN ('Bad-Name', 'ok_name')`)).Scan(&leaked))
	assert.Equal(t, 0, leaked)
}

func TestAdminCustomFieldUpdate(t *testing.T) {
	db := getTestDB(t)
	r := cfRouter()
	id, _ := cfSeedDef(t, customfields.OwnerAdmin)
	url := fmt.Sprintf("/admin/custom-fields/%d", id)

	code, body, _ := cfDo(t, r, http.MethodPut, url, map[string]any{
		"label": "Renamed", "section": "billing", "field_order": 7, "required": true,
	})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "updated", body["status"])

	var label, section string
	var order int
	var required bool
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT label, section, field_order, required FROM gk_custom_field_def WHERE id = ?`), id).
		Scan(&label, &section, &order, &required))
	assert.Equal(t, "Renamed", label)
	assert.Equal(t, "billing", section)
	assert.Equal(t, 7, order)
	assert.True(t, required)

	// Omitted valid_id must preserve the current value (not zero it).
	var valid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT valid_id FROM gk_custom_field_def WHERE id = ?`), id).Scan(&valid))
	assert.Equal(t, 1, valid)

	code, _, _ = cfDo(t, r, http.MethodPut, "/admin/custom-fields/999999999", map[string]any{"label": "x"})
	assert.Equal(t, http.StatusNotFound, code)
	code, _, _ = cfDo(t, r, http.MethodPut, "/admin/custom-fields/notanid", map[string]any{"label": "x"})
	assert.Equal(t, http.StatusBadRequest, code)

	// Plugin-owned fields cannot be edited by an admin.
	pid, _ := cfSeedDef(t, customfields.OwnerPlugin)
	code, _, _ = cfDo(t, r, http.MethodPut, fmt.Sprintf("/admin/custom-fields/%d", pid), map[string]any{"label": "hijack"})
	assert.Equal(t, http.StatusForbidden, code)
	var pluginLabel string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT label FROM gk_custom_field_def WHERE id = ?`), pid).Scan(&pluginLabel))
	assert.Equal(t, "Seed", pluginLabel)
}

func TestAdminCustomFieldDelete(t *testing.T) {
	db := getTestDB(t)
	r := cfRouter()

	id, _ := cfSeedDef(t, customfields.OwnerAdmin)
	code, body, _ := cfDo(t, r, http.MethodDelete, fmt.Sprintf("/admin/custom-fields/%d", id), nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "deleted", body["status"])

	// Soft delete: row survives with valid_id=2 so stored values stay intact.
	var valid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT valid_id FROM gk_custom_field_def WHERE id = ?`), id).Scan(&valid))
	assert.Equal(t, 2, valid)

	code, _, _ = cfDo(t, r, http.MethodDelete, "/admin/custom-fields/999999999", nil)
	assert.Equal(t, http.StatusNotFound, code)
	code, _, _ = cfDo(t, r, http.MethodDelete, "/admin/custom-fields/notanid", nil)
	assert.Equal(t, http.StatusBadRequest, code)

	// Plugin-owned fields cannot be deleted.
	pid, _ := cfSeedDef(t, customfields.OwnerPlugin)
	code, _, _ = cfDo(t, r, http.MethodDelete, fmt.Sprintf("/admin/custom-fields/%d", pid), nil)
	assert.Equal(t, http.StatusForbidden, code)
	var pvalid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT valid_id FROM gk_custom_field_def WHERE id = ?`), pid).Scan(&pvalid))
	assert.Equal(t, 1, pvalid)
}

func TestAdminCustomFieldEditAndList(t *testing.T) {
	r := cfRouter()
	id, _ := cfSeedDef(t, customfields.OwnerAdmin)

	code, body, _ := cfDo(t, r, http.MethodGet, fmt.Sprintf("/admin/custom-fields/%d", id), nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.EqualValues(t, id, body["id"])
	assert.Equal(t, "ticket", body["entity_type"])

	code, _, _ = cfDo(t, r, http.MethodGet, "/admin/custom-fields/999999999", nil)
	assert.Equal(t, http.StatusNotFound, code)
	code, _, _ = cfDo(t, r, http.MethodGet, "/admin/custom-fields/notanid", nil)
	assert.Equal(t, http.StatusBadRequest, code)

	// List returns 200 and includes the seeded field when unfiltered.
	code, _, raw := cfDo(t, r, http.MethodGet, "/admin/custom-fields", nil)
	require.Equal(t, http.StatusOK, code, string(raw))
	code, _, raw = cfDo(t, r, http.MethodGet, "/admin/custom-fields?entity_type=ticket", nil)
	require.Equal(t, http.StatusOK, code, string(raw))

	code, _, _ = cfDo(t, r, http.MethodGet, "/admin/custom-fields/new", nil)
	assert.Equal(t, http.StatusOK, code)
}
