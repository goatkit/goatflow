package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/shared"
)

// Functional tests for handleTickets: the queue-access 403 for
// non-admins, and the rendered list for queue admins. The global
// template renderer is installed for the test and restored afterwards.

func ticketListRouter(t *testing.T, actorID int, queueAdmin bool, accessible []uint) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := os.Getenv("TEMPLATES_DIR")
	if dir == "" {
		dir = "templates"
	}
	renderer, err := shared.NewTemplateRenderer(dir)
	require.NoError(t, err)
	prev := shared.GetGlobalRenderer()
	shared.SetGlobalRenderer(renderer)
	t.Cleanup(func() { shared.SetGlobalRenderer(prev) })

	r := gin.New()
	r.Use(gin.Recovery())
	r.Use(func(c *gin.Context) {
		if actorID > 0 {
			c.Set("user_id", uint(actorID))
		}
		c.Set("is_queue_admin", queueAdmin)
		if accessible != nil {
			c.Set("accessible_queue_ids", accessible)
		}
		c.Next()
	})
	r.GET("/tickets", handleTickets)
	return r
}

func TestHandleTicketsQueueAccessForbidden(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "ticketlist")
	// Non-admin with no accessible queues asking for queue 1 → 403 JSON.
	r := ticketListRouter(t, actorID, false, []uint{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets?queue=1", nil))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Equal(t, false, adminFuncJSON(t, w)["success"])
	_ = db
}

func TestHandleTicketsRendersForQueueAdmin(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "ticketlistadmin")
	queueID, _ := createIsolatedQueue(t, "ticketlistqueue")
	coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))

	r := ticketListRouter(t, actorID, true, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "cov ticket", "created ticket must appear in the rendered list")

	// page=0 is clamped instead of erroring.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets?page=0", nil))
	assert.Equal(t, http.StatusOK, w.Code)
}
