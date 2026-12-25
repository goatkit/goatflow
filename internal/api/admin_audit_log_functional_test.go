package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
)

// Functional tests for the admin audit-log API: filtered listing and CSV
// export over rows inserted directly, plus retention-settings validation
// and persistence. Settings are restored at test end.

func auditLogRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/audit-log", HandleAdminAuditLogList)
		r.GET("/admin/audit-log/export", HandleAdminAuditLogExport)
		r.POST("/admin/audit-log/settings", HandleSaveAdminAuditSettings)
	})
}

func TestAdminAuditLogListAndExport(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "auditactor")
	r := auditLogRouter(t, actorID)
	marker := fmt.Sprintf("cov-audit-%d", time.Now().UnixNano())

	_, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO gk_audit_event (create_time, category, action, outcome, actor_type, actor_id, actor_login,
			ip_address, user_agent, target_type, target_id, target_label, details)
		VALUES (CURRENT_TIMESTAMP, 'admin', ?, 'success', 'agent', ?, 'cov-actor', '192.0.2.9', 'test',
			'cov_target', '1', 'Cov Target', '{"k":1}') RETURNING id`), marker, actorID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_audit_event WHERE action = ?`), marker)
	})

	// Filtered list finds exactly the inserted event.
	w := adminFuncCall(t, r, "GET", "/admin/audit-log?action="+marker, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	resp := adminFuncJSON(t, w)
	assert.Equal(t, true, resp["success"])
	assert.Equal(t, float64(1), resp["total"])
	events := resp["events"].([]any)
	require.Len(t, events, 1)
	assert.Equal(t, marker, events[0].(map[string]any)["action"])
	assert.Equal(t, "192.0.2.9", events[0].(map[string]any)["ip"])

	// Unknown category / outcome / bad page / inverted range are 400.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?category=bogus", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?outcome=bogus", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?page=0", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?page=abc", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?from=2026-02-01&to=2026-01-01", "").Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log?from=not-a-date", "").Code)

	// CSV export contains the header and the filtered row, with a
	// download disposition.
	w = adminFuncCall(t, r, "GET", "/admin/audit-log/export?action="+marker, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Header().Get("Content-Type"), "text/csv")
	assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment;")
	assert.True(t, strings.HasPrefix(w.Body.String(), "time_utc,category,action,"), w.Body.String())
	assert.Contains(t, w.Body.String(), marker)
	assert.Contains(t, w.Body.String(), "192.0.2.9")
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "GET", "/admin/audit-log/export?category=bogus", "").Code)
}

func TestAdminAuditSettingsSave(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "auditsaveactor")
	r := auditLogRouter(t, actorID)

	before, err := sysconfig.LoadAuditSettings(db)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = sysconfig.SaveAuditSettings(db, before, 1)
	})

	// Valid save persists.
	w := adminFuncCall(t, r, "POST", "/admin/audit-log/settings",
		`{"retention_days":30,"record_read_access":true}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	saved, err := sysconfig.LoadAuditSettings(db)
	require.NoError(t, err)
	assert.Equal(t, 30, saved.RetentionDays)
	assert.True(t, saved.RecordReadAccess)

	// Out-of-range retention is rejected and does not overwrite.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/audit-log/settings",
		`{"retention_days":-1}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/audit-log/settings",
		`{"retention_days":99999}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/audit-log/settings",
		`{broken`).Code)
	saved, err = sysconfig.LoadAuditSettings(db)
	require.NoError(t, err)
	assert.Equal(t, 30, saved.RetentionDays, "rejected saves must not change stored settings")

	// Unauthenticated save is rejected by auditUserID.
	assert.Equal(t, http.StatusUnauthorized, adminFuncCall(t, auditLogRouter(t, 0),
		"POST", "/admin/audit-log/settings", `{"retention_days":10}`).Code)
}
