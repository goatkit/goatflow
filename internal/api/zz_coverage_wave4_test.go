package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func cw4JSON(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	return out
}

func cw4Count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(query), args...).Scan(&n))
	return n
}

// ---------- Email queue ----------

func TestCoverageWave4EmailQueueDeleteAndRetryAll(t *testing.T) {
	db := isolatedDB(t)
	uniq := fmt.Sprintf("cw4mq%d", time.Now().UnixNano())
	_, err := db.Exec(database.ConvertPlaceholders(
		`INSERT INTO mail_queue (attempts, recipient, raw_message, last_smtp_code, last_smtp_message, create_time)
		 VALUES (?, ?, ?, ?, ?, NOW())`), 2, uniq+"@example.test", "x", 550, "relay denied")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM mail_queue WHERE recipient = ?`), uniq+"@example.test")
	})
	var id int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM mail_queue WHERE recipient = ?`), uniq+"@example.test").Scan(&id))

	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.DELETE("/email-queue/:id", handleAdminEmailQueueDelete)
		r.POST("/email-queue/retry-all", handleAdminEmailQueueRetryAll)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "DELETE", "/email-queue/abc", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/email-queue/999999999", "").Code)

	// Retry-all clears error state on our row (other seeded rows may also reset).
	w := adminFuncCall(t, r, "POST", "/email-queue/retry-all", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])
	var code int
	var msg interface{}
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COALESCE(last_smtp_code, 0), last_smtp_message FROM mail_queue WHERE id = ?`), id).Scan(&code, &msg))
	_ = code
	assert.Nil(t, msg, "last_smtp_message should be cleared")

	w = adminFuncCall(t, r, "DELETE", "/email-queue/"+strconv.FormatInt(id, 10), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 0, cw4Count(t, `SELECT COUNT(*) FROM mail_queue WHERE id = ?`, id))
	// Second delete is a 404, not a repeat success.
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/email-queue/"+strconv.FormatInt(id, 10), "").Code)
}

// ---------- Queue API details / status ----------

func TestCoverageWave4QueueDetailsAndStatus(t *testing.T) {
	qid, qname := createIsolatedQueue(t, "cw4q")
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/api/queues/:id/details", HandleAPIQueueDetails)
		r.PUT("/api/queues/:id/status", HandleAPIQueueStatus)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/api/queues/xyz/details", "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/api/queues/999999999/details", "").Code)

	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/api/queues/%d/details", qid), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := cw4JSON(t, w)
	require.Equal(t, true, body["success"])
	data, ok := body["data"].(map[string]any)
	require.True(t, ok, "%v", body)
	assert.Equal(t, float64(qid), data["id"])
	assert.Equal(t, qname, data["name"])

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", "/api/queues/xyz/status", `{"valid_id":0}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/queues/%d/status", qid), `{bad`).Code)
	// Regression: valid_id=0 violates the FK into the seeded `valid` lookup
	// (1/2/3) and used to surface as a 500.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/queues/%d/status", qid), `{"valid_id":0}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/queues/%d/status", qid), `{"valid_id":99}`).Code)
	w = adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/queues/%d/status", qid), `{"valid_id":2}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 2, cw4Count(t, `SELECT valid_id FROM queue WHERE id = ?`, qid))
	// Idempotent restore.
	w = adminFuncCall(t, r, "PUT", fmt.Sprintf("/api/queues/%d/status", qid), `{"valid_id":1}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, cw4Count(t, `SELECT valid_id FROM queue WHERE id = ?`, qid))
}

// ---------- Agent templates ----------

func TestCoverageWave4AgentTemplates(t *testing.T) {
	db := isolatedDB(t)
	qid, _ := createIsolatedQueue(t, "cw4qt")
	uniq := fmt.Sprintf("cw4tpl%d", qid)
	var tid int64
	_, err := db.Exec(database.ConvertPlaceholders(
		`INSERT INTO standard_template (name, text, content_type, template_type, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, 'hello', 'text/plain', 'Answer', 1, NOW(), 1, NOW(), 1)`), uniq)
	require.NoError(t, err)
	// Retrieve generated id via name lookup.
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM standard_template WHERE name = ?`), uniq).Scan(&tid))
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO queue_standard_template (queue_id, standard_template_id, create_time, create_by, change_time, change_by) VALUES (?, ?, NOW(), 1, NOW(), 1)`), qid, tid)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM queue_standard_template WHERE standard_template_id = ?`), tid)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM standard_template WHERE id = ?`), tid)
	})

	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/agent/api/templates", handleGetAgentTemplates)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/agent/api/templates", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/agent/api/templates?queue_id=xyz", "").Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, r, "GET", "/agent/api/templates?queue_id=999999999", "").Code)

	w := adminFuncCall(t, r, "GET", fmt.Sprintf("/agent/api/templates?queue_id=%d", qid), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), uniq)
	// Type filter excludes it.
	w = adminFuncCall(t, r, "GET", fmt.Sprintf("/agent/api/templates?queue_id=%d&type=NopeType", qid), "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), uniq)

	// Direct function: unfiltered returns the template.
	templates, err := GetTemplatesForQueue(qid, "")
	require.NoError(t, err)
	require.Len(t, templates, 1)
	assert.Equal(t, uniq, templates[0].Name)
}

// ---------- Markdown render ----------

func TestCoverageWave4MarkdownRender(t *testing.T) {
	r := adminFuncRouter(t, 1, func(r *gin.Engine) { r.POST("/md", handleMarkdownRenderAPI) })
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/md", `{bad`).Code)
	w := adminFuncCall(t, r, "POST", "/md", `{"markdown":"# Hi\n\n<script>alert(1)</script>"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	html, _ := cw4JSON(t, w)["html"].(string)
	assert.Contains(t, html, "<h1")
	assert.NotContains(t, html, "<script>")
	assert.Equal(t, http.StatusRequestEntityTooLarge, adminFuncCall(t, r, "POST", "/md",
		`{"markdown":"`+strings.Repeat("a", (1<<20)+1)+`"}`).Code)
}

// ---------- Coachmark / wallpaper preferences ----------

func TestCoverageWave4CoachmarkAndWallpaper(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw4pref")
	r := adminFuncRouter(t, id, func(r *gin.Engine) {
		r.POST("/coachmark", HandleDismissCoachmark)
		r.POST("/wallpaper", HandleSetWallpaper)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/coachmark", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/coachmark", `{"id":""}`).Code)
	w := adminFuncCall(t, r, "POST", "/coachmark", `{"id":"welcome"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])
	assert.Equal(t, 1, cw4Count(t, `SELECT COUNT(*) FROM user_preferences WHERE user_id = ? AND preferences_key = ?`, id, "dismissed_coachmarks"))

	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/wallpaper", `{bad`).Code)
	w = adminFuncCall(t, r, "POST", "/wallpaper", `{"value":"1"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var val string
	require.NoError(t, isolatedDB(t).QueryRow(database.ConvertPlaceholders(
		`SELECT preferences_value FROM user_preferences WHERE user_id = ? AND preferences_key = 'wallpaper_enabled'`), id).Scan(&val))
	assert.Equal(t, "1", val)

	// Unauthenticated handlers succeed silently without persisting.
	rAnon := adminFuncRouter(t, 0, func(r *gin.Engine) {
		r.POST("/coachmark", HandleDismissCoachmark)
		r.POST("/wallpaper", HandleSetWallpaper)
	})
	assert.Equal(t, http.StatusOK, adminFuncCall(t, rAnon, "POST", "/coachmark", `{"id":"x"}`).Code)
	assert.Equal(t, http.StatusOK, adminFuncCall(t, rAnon, "POST", "/wallpaper", `{"value":"1"}`).Code)
}

// ---------- Salutations / customer search ----------

func TestCoverageWave4SalutationsAndCustomerSearch(t *testing.T) {
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/salutations", HandleListSalutationsAPI)
		r.GET("/customer-search", handleCustomerSearch)
	})
	w := adminFuncCall(t, r, "GET", "/salutations", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])

	// Empty query short-circuits to an empty JSON array.
	w = adminFuncCall(t, r, "GET", "/customer-search", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "[]", strings.TrimSpace(w.Body.String()))
	// Nonsense query returns a (possibly empty) JSON array, not an error.
	w = adminFuncCall(t, r, "GET", "/customer-search?q=zzz-no-such-customer-zzz", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var arr []any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &arr))
}

// ---------- Sessions ----------

func TestCoverageWave4KillSessions(t *testing.T) {
	id, _ := createIsolatedAgent(t, "cw4sess")
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.POST("/sessions/user/:user_id/kill", handleKillUserSessions)
		r.POST("/sessions/kill-all", handleKillAllSessions)
	})
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/sessions/user/xyz/kill", "").Code)
	w := adminFuncCall(t, r, "POST", fmt.Sprintf("/sessions/user/%d/kill", id), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])

	// Kill-all requires explicit confirmation.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/sessions/kill-all", `{"confirm":false}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/sessions/kill-all", `{bad`).Code)
}

// ---------- Admin SQL ----------

func TestCoverageWave4AdminExecuteSQL(t *testing.T) {
	r := adminFuncRouter(t, 1, func(r *gin.Engine) { r.POST("/admin/sql", HandleAdminExecuteSQL) })
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/sql", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/sql", `{"query":"DELETE FROM queue WHERE id = 1"}`).Code)
	w := adminFuncCall(t, r, "POST", "/admin/sql", `{"query":"SELECT 1 AS one"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "one")
	// Unknown table is a 400 query failure, not a 500 crash.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/sql", `{"query":"SELECT * FROM cw4_no_such_table"}`).Code)
}

// ---------- Signatures export ----------

func TestCoverageWave4SignaturesExportAll(t *testing.T) {
	sigs, err := GetAllSignatures()
	require.NoError(t, err)
	assert.NotNil(t, sigs)
	data, err := ExportAllSignatures()
	require.NoError(t, err)
	assert.NotEmpty(t, data)

	r := adminFuncRouter(t, 1, func(r *gin.Engine) { r.GET("/signatures/export", handleExportSignatures) })
	w := adminFuncCall(t, r, "GET", "/signatures/export", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Disposition"), "signatures_export.yaml")
	assert.NotEmpty(t, w.Body.Bytes())
}

// ---------- Basic handlers / service worker config / MCP info ----------

func TestCoverageWave4BasicHandlers(t *testing.T) {
	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) { c.Set("route_config", map[string]any{"redirect_to": "/dashboard", "redirect_code": float64(301)}); c.Next() })
	r.GET("/redir", HandleRedirect)
	w := adminFuncCall(t, r, "GET", "/redir", "")
	assert.Equal(t, http.StatusMovedPermanently, w.Code)
	assert.Equal(t, "/dashboard", w.Header().Get("Location"))

	r2 := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/sw-config", HandleServiceWorkerConfig)
		r.GET("/mcp-info", HandleMCPInfo)
		r.GET("/tmpl", HandleTemplate)
	})
	w = adminFuncCall(t, r2, "GET", "/sw-config", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = adminFuncCall(t, r2, "GET", "/mcp-info", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "tools_count")

	// HandleTemplate without route_config -> 500.
	r3 := adminFuncRouter(t, 1, func(r *gin.Engine) { r.GET("/tmpl", HandleTemplate) })
	assert.Equal(t, http.StatusInternalServerError, adminFuncCall(t, r3, "GET", "/tmpl", "").Code)
	// HandleRedirect without route_config -> /login redirect.
	r4 := adminFuncRouter(t, 1, func(r *gin.Engine) { r.GET("/redir", HandleRedirect) })
	w = adminFuncCall(t, r4, "GET", "/redir", "")
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "/login", w.Header().Get("Location"))
}

// ---------- Setup API ----------

func TestCoverageWave4SetupAPI(t *testing.T) {
	// The setup assistant service is constructed lazily from the test DB,
	// so recce/tasks answer 200 and malformed payloads are 400s.
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/setup/recce", HandleAPISetupRecce)
		r.GET("/setup/tasks", HandleAPISetupTasks)
		r.POST("/setup/wizard", HandleAPISetupWizard)
		r.POST("/setup/onboard", HandleAPISetupOnboardCustomer)
	})
	w := adminFuncCall(t, r, "GET", "/setup/recce", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])
	w = adminFuncCall(t, r, "GET", "/setup/tasks", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/setup/wizard", `{bad`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/setup/onboard", `{bad`).Code)
	// Empty wizard payload is a domain failure (422), never a 500.
	w = adminFuncCall(t, r, "POST", "/setup/wizard", `{}`)
	assert.Contains(t, []int{http.StatusOK, http.StatusUnprocessableEntity}, w.Code, w.Body.String())
}

// ---------- Dynamic field screen config ----------

func TestCoverageWave4DynamicFieldScreenConfig(t *testing.T) {
	// Nonexistent field/screen -> empty result, no error.
	fields, err := GetScreenConfigForField(999999999)
	require.NoError(t, err)
	assert.Empty(t, fields)
	rows, err := GetScreenConfigForScreen("cw4-no-such-screen")
	require.NoError(t, err)
	assert.Empty(t, rows)
}

// ---------- Batch 2: misc zero-coverage handlers ----------

func TestCoverageWave4CannedResponseStatisticsAuthz(t *testing.T) {
	rAnon := adminFuncRouter(t, 0, func(r *gin.Engine) { r.GET("/canned/stats", handleGetCannedResponseStatistics) })
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, rAnon, "GET", "/canned/stats", "").Code)

	// Customer role is forbidden even with an id present.
	rCust := gin.New()
	rCust.Use(func(c *gin.Context) { c.Set("user_id", uint(1)); c.Set("user_role", "customer"); c.Next() })
	rCust.GET("/canned/stats", handleGetCannedResponseStatistics)
	assert.Equal(t, http.StatusForbidden, adminFuncCall(t, rCust, "GET", "/canned/stats", "").Code)

	id, _ := createIsolatedAgent(t, "cw4canned")
	r := adminFuncRouter(t, id, func(r *gin.Engine) { r.GET("/canned/stats", handleGetCannedResponseStatistics) })
	w := adminFuncCall(t, r, "GET", "/canned/stats", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "total_count")
}

func TestCoverageWave4MiscNilAndErrorGates(t *testing.T) {
	r := adminFuncRouter(t, 1, func(r *gin.Engine) {
		r.GET("/vapid", handleGetVAPIDKey)
		r.GET("/tokens/users/:userId/tokens", HandleAdminListTargetTokens)
		r.POST("/webservices/history/:historyId/restore", handleRestoreWebserviceHistory)
		r.GET("/portal-settings/:id", handleAdminCustomerPortalSettings(isolatedDB(t)))
	})
	// VAPID either generates keys (200) or reports misconfiguration (500).
	assert.Contains(t, []int{http.StatusOK, http.StatusInternalServerError}, adminFuncCall(t, r, "GET", "/vapid", "").Code)
	// Token service is not initialized in tests (503); a malformed id is a client error either way.
	assert.Contains(t, []int{http.StatusBadRequest, http.StatusServiceUnavailable},
		adminFuncCall(t, r, "GET", "/tokens/users/xyz/tokens", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/webservices/history/abc/restore", "").Code)
	// Portal settings for a specific customer render as JSON.
	w := adminFuncCall(t, r, "GET", "/portal-settings/cw4-nonexistent-customer", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, cw4JSON(t, w)["success"])
	assert.Equal(t, "cw4-nonexistent-customer", cw4JSON(t, w)["customer_id"])
}
