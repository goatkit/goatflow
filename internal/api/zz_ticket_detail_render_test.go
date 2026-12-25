package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/shared"
)

// Functional tests for the handleTicketDetail HTMX/page renderer: ticket
// lookup by TN and numeric fallback, 404 for unknown tickets, and the
// rendered detail page for a seeded ticket.

func ticketDetailRouter(t *testing.T) *gin.Engine {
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
		c.Set("user_id", uint(1))
		c.Set("user_role", "Admin")
		c.Next()
	})
	r.GET("/ticket/:id", handleTicketDetail)
	return r
}

func TestHandleTicketDetailNotFound(t *testing.T) {
	r := ticketDetailRouter(t)
	req := httptest.NewRequest(http.MethodGet, "/ticket/NO-SUCH-TN", nil)
	req.Header.Set("Accept", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, false, body["success"])
	assert.Equal(t, "Ticket not found", body["error"])
}

func TestHandleTicketDetailRendersSeededTicket(t *testing.T) {
	r := ticketDetailRouter(t)

	// By ticket number.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ticket/TEST-0123", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, "TEST-0123")
	assert.Contains(t, body, "Test Ticket for Attachments")

	// Numeric path falls back to the primary key when TN lookup misses.
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ticket/123", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Test Ticket for Attachments")
}

func TestHandleTicketDetailRendersCreatedTicketWithOwner(t *testing.T) {
	db := isolatedDB(t)
	queueID, _ := createIsolatedQueue(t, "tdetailq")
	stateID := coverStateIDByType(t, db, "new")
	ticketID, tn := coverInsertTicket(t, db, queueID, stateID)
	// Give the ticket a customer panel identity and an owner.
	_, err := db.Exec(database.ConvertPlaceholders(
		`UPDATE ticket SET user_id = 1, customer_user_id = 'test@example.com', customer_id = 'test-customer' WHERE id = ?`), ticketID)
	require.NoError(t, err)

	r := ticketDetailRouter(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ticket/"+tn, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	assert.Contains(t, body, tn)
	assert.Contains(t, body, "cov ticket")
	// The customer panel resolves the seeded customer user.
	assert.Contains(t, body, "test@example.com")
}
