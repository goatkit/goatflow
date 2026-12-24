package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Download must use the sanitised contentDisposition helper (a filename
// with a quote must not break the header) and set nosniff.
func TestAdminAttachmentDownloadSafeHeaders(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	require.NoError(t, err)

	var actorID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM users ORDER BY id LIMIT 1")).Scan(&actorID))

	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO standard_attachment (name, content_type, content, filename, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, ?, ?, ?, 1, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?)`),
		"dl-safe-headers", "text/html", []byte("<script>alert(1)</script>"), `evil".html`, actorID, actorID)
	require.NoError(t, err)

	var id int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM standard_attachment WHERE name = ?"), "dl-safe-headers").Scan(&id))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM standard_attachment WHERE id = ?"), id)
	})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/admin/attachments/:id/download", handleAdminAttachmentDownload)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/attachments/"+strconv.Itoa(id)+"/download", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	disp := w.Header().Get("Content-Disposition")
	require.True(t, strings.HasPrefix(disp, "attachment;"), disp)
	require.NotContains(t, disp, `evil".html`, "raw quote in filename must not reach the header")
	require.Contains(t, disp, "evil")
}
