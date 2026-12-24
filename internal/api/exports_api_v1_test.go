package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The exported v1 handlers resolve against the real (seeded) test database
// via the package repository singletons.
func exportsRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/v1/tickets/:id", HandleAPIv1TicketGet)
	r.GET("/api/v1/users", HandleAPIv1UsersList)
	r.GET("/api/v1/users/:id", HandleAPIv1UserGet)
	r.POST("/api/v1/users", HandleAPIv1UserCreate)
	r.PUT("/api/v1/users/:id", HandleAPIv1UserUpdate)
	r.DELETE("/api/v1/users/:id", HandleAPIv1UserDelete)
	r.GET("/api/v1/queues", HandleAPIv1QueuesList)
	r.GET("/api/v1/queues/:id", HandleAPIv1QueueGet)
	r.POST("/api/v1/queues", HandleAPIv1QueueCreate)
	r.PUT("/api/v1/queues/:id", HandleAPIv1QueueUpdate)
	r.DELETE("/api/v1/queues/:id", HandleAPIv1QueueDelete)
	r.GET("/api/v1/priorities", HandleAPIv1PrioritiesList)
	r.GET("/api/v1/priorities/:id", HandleAPIv1PriorityGet)
	r.GET("/api/v1/tickets/:id/articles", HandleAPIv1GetTicketArticles)
	r.GET("/api/v1/tickets/:id/articles/:article_id", HandleAPIv1GetTicketArticle)
	return r
}

func exportsGet(t *testing.T, r *gin.Engine, url string) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, url, nil))
	out := map[string]any{}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return w.Code, out
}

func TestAPIv1UserGet(t *testing.T) {
	_ = getTestDB(t)
	r := exportsRouter()

	code, body := exportsGet(t, r, "/api/v1/users/1")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])
	data, _ := body["data"].(map[string]any)
	require.NotNil(t, data)
	assert.EqualValues(t, 1, data["id"])
	assert.NotEmpty(t, data["login"])

	code, body = exportsGet(t, r, "/api/v1/users/999999999")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, false, body["success"])

	code, body = exportsGet(t, r, "/api/v1/users/notanid")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "Invalid user ID", body["error"])
}

func TestAPIv1UsersAndQueuesAndPrioritiesList(t *testing.T) {
	_ = getTestDB(t)
	r := exportsRouter()

	code, body := exportsGet(t, r, "/api/v1/users")
	require.Equal(t, http.StatusOK, code, body)
	users, _ := body["data"].([]any)
	require.NotEmpty(t, users)

	code, body = exportsGet(t, r, "/api/v1/queues")
	require.Equal(t, http.StatusOK, code, body)
	queues, _ := body["data"].([]any)
	require.NotEmpty(t, queues)
	// Each entry is reduced to id+name only.
	for _, q := range queues {
		entry, _ := q.(map[string]any)
		require.NotNil(t, entry["id"])
		assert.NotEmpty(t, entry["name"])
		assert.NotContains(t, entry, "signature_id")
	}

	code, body = exportsGet(t, r, "/api/v1/priorities")
	require.Equal(t, http.StatusOK, code, body)
	priorities, _ := body["data"].([]any)
	require.NotEmpty(t, priorities)

	code, body = exportsGet(t, r, "/api/v1/queues/1")
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])
	assert.NotNil(t, body["data"])

	code, _ = exportsGet(t, r, "/api/v1/queues/999999999")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = exportsGet(t, r, "/api/v1/queues/notanid")
	assert.Equal(t, http.StatusBadRequest, code)

	code, body = exportsGet(t, r, "/api/v1/priorities/1")
	require.Equal(t, http.StatusOK, code, body)
	assert.NotNil(t, body["data"])
	code, _ = exportsGet(t, r, "/api/v1/priorities/999999999")
	assert.Equal(t, http.StatusNotFound, code)
	code, _ = exportsGet(t, r, "/api/v1/priorities/notanid")
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestAPIv1TicketGetErrors(t *testing.T) {
	_ = getTestDB(t)
	r := exportsRouter()

	code, body := exportsGet(t, r, "/api/v1/tickets/notanid")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "Invalid ticket ID", body["error"])

	// No ticket with this id exists in the freshly reset test DB.
	code, body = exportsGet(t, r, "/api/v1/tickets/999999999")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "Ticket not found", body["error"])
}

func TestAPIv1StubEndpointsContract(t *testing.T) {
	r := exportsRouter()
	do := func(method, url string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, url, nil))
		out := map[string]any{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, body := do(http.MethodPost, "/api/v1/users")
	assert.Equal(t, http.StatusCreated, code)
	assert.Contains(t, body["message"], "under construction")

	code, _ = do(http.MethodPut, "/api/v1/users/1")
	assert.Equal(t, http.StatusOK, code)
	code, body = do(http.MethodDelete, "/api/v1/users/1")
	assert.Equal(t, http.StatusNoContent, code)
	assert.Empty(t, body)

	code, _ = do(http.MethodPost, "/api/v1/queues")
	assert.Equal(t, http.StatusCreated, code)
	code, _ = do(http.MethodPut, "/api/v1/queues/1")
	assert.Equal(t, http.StatusOK, code)
	code, _ = do(http.MethodDelete, "/api/v1/queues/1")
	assert.Equal(t, http.StatusNoContent, code)

	// Article stubs echo the ids they were asked about, not a fabricated row.
	code, body = do(http.MethodGet, "/api/v1/tickets/42/articles")
	require.Equal(t, http.StatusOK, code)
	data, _ := body["data"].(map[string]any)
	assert.Equal(t, "42", data["ticket_id"])
	code, body = do(http.MethodGet, "/api/v1/tickets/42/articles/7")
	require.Equal(t, http.StatusOK, code)
	data, _ = body["data"].(map[string]any)
	assert.Equal(t, "42", data["ticket_id"])
	assert.Equal(t, "7", data["article_id"])
}
