package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/service/genericinterface"
)

// An update that omits valid_id must preserve the stored value, and a
// connection test for a non-REST transport must not report success.
func TestWebserviceUpdatePreservesValidIDAndTestRejectsNonREST(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	require.NoError(t, err)

	var actorID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM users ORDER BY id LIMIT 1")).Scan(&actorID))

	prev := giService
	giService = genericinterface.NewService(db)
	t.Cleanup(func() { giService = prev })

	name := fmt.Sprintf("ws-preserve-valid-%d", time.Now().UnixNano())

	svc := giService
	id, err := svc.CreateWebservice(context.Background(), &models.WebserviceConfig{
		Name:    name,
		ValidID: 1,
		Config: &models.WebserviceConfigData{
			Requester: models.RequesterConfig{
				Transport: models.TransportConfig{Type: "HTTP::SOAP"},
			},
		},
	}, actorID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM gi_webservice_config WHERE id = ?"), id)
	})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("user_id", uint(actorID)); c.Next() })
	r.PUT("/admin/webservices/:id", handleUpdateWebservice)
	r.POST("/admin/webservices/:id/test", handleTestWebservice)

	// Update without valid_id (renaming so the row actually changes:
	// MySQL counts only changed rows as affected).
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/admin/webservices/"+strconv.Itoa(id),
		strings.NewReader(`{"name":"`+name+`-updated"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	var validID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT valid_id FROM gi_webservice_config WHERE id = ?"), id).Scan(&validID))
	require.Equal(t, 1, validID, "omitted valid_id must not zero the stored value")

	// SOAP transport: connection test must be reported as unsupported.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/admin/webservices/"+strconv.Itoa(id)+"/test", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotImplemented, w.Code, w.Body.String())
}
