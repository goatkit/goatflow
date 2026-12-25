package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the webservice JSON handlers: create/get/delete,
// duplicate detection, and transport-host SSRF guards (private IPs and
// non-http(s) schemes must be rejected before anything is stored).

func webserviceRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/api/webservices/:id", handleAdminWebserviceGet)
		r.POST("/admin/api/webservices", handleCreateWebservice)
		r.DELETE("/admin/api/webservices/:id", handleDeleteWebservice)
	})
}

func TestWebserviceCreateGetDelete(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "wsactor")
	r := webserviceRouter(t, actorID)
	name := fmt.Sprintf("cov-ws-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		rows, err := db.Query(database.ConvertPlaceholders(
			`SELECT id FROM gi_webservice_config WHERE name = ? OR name LIKE ?`), name, name+"%")
		if err == nil {
			var ids []int
			for rows.Next() {
				var id int
				if rows.Scan(&id) == nil {
					ids = append(ids, id)
				}
			}
			rows.Close()
			for _, id := range ids {
				_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gi_webservice_config_history WHERE config_id = ?`), id)
			}
		}
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gi_webservice_config WHERE name = ?`), name)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gi_webservice_config WHERE name LIKE ?`), name+"%")
	})

	w := adminFuncCall(t, r, "POST", "/admin/api/webservices",
		fmt.Sprintf(`{"name":%q,"description":"cov","valid_id":1}`, name))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	data := adminFuncJSON(t, w)["data"].(map[string]any)
	id, _ := data["id"].(float64)
	require.NotZero(t, id)
	assert.Equal(t, name, data["name"])

	var storedName string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT name FROM gi_webservice_config WHERE id = ?`), int(id)).Scan(&storedName))
	assert.Equal(t, name, storedName)

	// GET round-trips the stored row.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/api/webservices/%d", int(id)), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	// Duplicate name conflicts.
	assert.Equal(t, http.StatusConflict, adminFuncCall(t, r, "POST", "/admin/api/webservices",
		fmt.Sprintf(`{"name":%q}`, name)).Code)

	// Missing name / malformed JSON.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/webservices", `{"description":"x"}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/webservices", `{"name":"  "}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/webservices", `{broken`).Code)

	// Bad ids: non-numeric is 400, unknown is 404.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/api/webservices/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/webservices/999999999", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/admin/api/webservices/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/api/webservices/999999999", "").Code)

	// Delete removes the row; a subsequent GET is 404.
	w = adminFuncCall(t, r, "DELETE", fmt.Sprintf("/admin/api/webservices/%d", int(id)), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", fmt.Sprintf("/admin/api/webservices/%d", int(id)), "").Code)
}

func TestWebserviceCreateRejectsUnsafeTransportHost(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "wsactor2")
	r := webserviceRouter(t, actorID)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	for _, tc := range []struct {
		name, host string
	}{
		{"loopback", "http://127.0.0.1:8080/api"},
		{"link-local metadata", "http://169.254.169.254/latest/meta-data/"},
		{"localhost", "http://localhost:9000/hook"},
		{"private range", "https://192.168.1.10/hook"},
		{"non-http scheme", "ftp://example.com/hook"},
		{"no hostname", "http:///no-host"},
	} {
		wsName := fmt.Sprintf("cov-ws-bad-%s-%s", tc.name, suffix)
		body := fmt.Sprintf(`{"name":%q,"config":{"requester":{"transport":{"type":"HTTP::REST","config":{"host":%q}}}}}`, wsName, tc.host)
		w := adminFuncCall(t, r, "POST", "/admin/api/webservices", body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s (%s): %s", tc.name, tc.host, w.Body.String())
		var cnt int
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT COUNT(*) FROM gi_webservice_config WHERE name = ?`), wsName).Scan(&cnt))
		assert.Equal(t, 0, cnt, "rejected host %s must not be stored", tc.host)
	}
}
