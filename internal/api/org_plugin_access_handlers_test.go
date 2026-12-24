package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func opaRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Next()
	})
	r.GET("/admin/api/organisations/:id/plugin-access", handleAPIListOrgPluginAccess)
	r.POST("/admin/api/organisations/:id/plugin-access", handleAPISetOrgPluginAccess)
	r.DELETE("/admin/api/organisations/:id/plugin-access/:plugin", handleAPIDeleteOrgPluginAccess)
	r.POST("/admin/api/organisations/:id/captive-plugin", handleAPISetCaptivePlugin)
	return r
}

func opaDo(t *testing.T, r *gin.Engine, method, url string, body any) (int, map[string]any) {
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
	return w.Code, out
}

func opaAccessCount(t *testing.T, db *sql.DB, orgID int64, plugin string) int {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM gk_org_plugin_access WHERE org_id = ? AND plugin_name = ?`), orgID, plugin).Scan(&n))
	return n
}

func TestOrgPluginAccessSetReplaceDisable(t *testing.T) {
	db := getTestDB(t)
	r := opaRouter()
	orgID := selfAuthzOrg(t, db, "opa-"+strconv.FormatInt(opaSeq(), 10), "")
	plugin := "opa-plugin"
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_org_plugin_access WHERE org_id = ?`), orgID)
	})
	base := fmt.Sprintf("/admin/api/organisations/%d/plugin-access", orgID)

	// List is empty before any binding.
	code, body := opaDo(t, r, http.MethodGet, base, nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Empty(t, body["plugin_access"])

	g1, _ := createIsolatedGroup(t, "opa_g1")
	g2, _ := createIsolatedGroup(t, "opa_g2")

	// Set binds plugin to g1.
	code, body = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": plugin, "group_id": g1})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, plugin, body["plugin_name"])
	assert.EqualValues(t, g1, body["group_id"])

	code, body = opaDo(t, r, http.MethodGet, base, nil)
	require.Equal(t, http.StatusOK, code, body)
	items, _ := body["plugin_access"].([]any)
	require.Len(t, items, 1)
	assert.Equal(t, plugin, items[0].(map[string]any)["plugin_name"])
	assert.EqualValues(t, g1, items[0].(map[string]any)["group_id"])

	// Re-setting replaces the group: still exactly one binding (idempotent replace).
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": plugin, "group_id": g2})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 1, opaAccessCount(t, db, orgID, plugin))
	var gid int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT group_id FROM gk_org_plugin_access WHERE org_id = ? AND plugin_name = ?`), orgID, plugin).Scan(&gid))
	assert.Equal(t, g2, gid)

	// group_id=0 disables: binding removed.
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": plugin, "group_id": 0})
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 0, opaAccessCount(t, db, orgID, plugin))

	// DELETE is equivalent to disabling.
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": plugin, "group_id": g1})
	require.Equal(t, http.StatusOK, code)
	code, body = opaDo(t, r, http.MethodDelete, base+"/"+plugin, nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "disabled", body["status"])
	assert.Equal(t, 0, opaAccessCount(t, db, orgID, plugin))

	// Validation: empty plugin, negative group, malformed org id.
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": "  ", "group_id": g1})
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"plugin_name": plugin, "group_id": -1})
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = opaDo(t, r, http.MethodGet, "/admin/api/organisations/notanid/plugin-access", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	code, _ = opaDo(t, r, http.MethodGet, "/admin/api/organisations/0/plugin-access", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, 0, opaAccessCount(t, db, orgID, plugin))
}

func TestOrgCaptivePluginGating(t *testing.T) {
	db := getTestDB(t)
	r := opaRouter()
	orgID := selfAuthzOrg(t, db, "opa-captive-"+strconv.FormatInt(opaSeq(), 10), "")
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_org_plugin_access WHERE org_id = ?`), orgID)
	})
	base := fmt.Sprintf("/admin/api/organisations/%d/captive-plugin", orgID)

	// Enabling capture for a plugin that is not enabled for the org is refused.
	code, _ := opaDo(t, r, http.MethodPost, base, map[string]any{"captive_plugin": "ghost-plugin"})
	assert.Equal(t, http.StatusBadRequest, code)
	var cp sql.NullString
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT captive_plugin FROM gk_organisation WHERE id = ?`), orgID).Scan(&cp))
	assert.False(t, cp.Valid)

	// Once the plugin is bound, capture succeeds and persists.
	gid, _ := createIsolatedGroup(t, "opa_cap")
	code, _ = opaDo(t, r, http.MethodPost,
		fmt.Sprintf("/admin/api/organisations/%d/plugin-access", orgID),
		map[string]any{"plugin_name": "cap-plugin", "group_id": gid})
	require.Equal(t, http.StatusOK, code)
	code, body := opaDo(t, r, http.MethodPost, base, map[string]any{"captive_plugin": "cap-plugin"})
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "cap-plugin", body["captive_plugin"])
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT captive_plugin FROM gk_organisation WHERE id = ?`), orgID).Scan(&cp))
	require.True(t, cp.Valid)
	assert.Equal(t, "cap-plugin", cp.String)

	// Clearing (empty string) is always allowed, even if the binding later goes away.
	code, _ = opaDo(t, r, http.MethodPost, base, map[string]any{"captive_plugin": ""})
	require.Equal(t, http.StatusOK, code)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT captive_plugin FROM gk_organisation WHERE id = ?`), orgID).Scan(&cp))
	assert.False(t, cp.Valid)
}

var opaSeqN int64

func opaSeq() int64 {
	opaSeqN++
	return opaSeqN*1000000007 + 42
}
