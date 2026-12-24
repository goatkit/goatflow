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

	"github.com/goatkit/goatflow/internal/platform/database"
)

// --- helpers -----------------------------------------------------------------

func v1AuthedRouter(t *testing.T, routes func(r *gin.Engine)) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Set("user_role", "Agent")
		c.Next()
	})
	routes(r)
	return r
}

func v1Do(t *testing.T, r *gin.Engine, method, url string, body []byte) (int, map[string]any, []byte) {
	t.Helper()
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, url, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, url, nil)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	out := map[string]any{}
	if len(w.Body.Bytes()) > 0 {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), "body: %s", w.Body.String())
	}
	return w.Code, out, w.Body.Bytes()
}

func v1Data(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	require.Equal(t, true, body["success"], body)
	arr, ok := body["data"].([]any)
	require.True(t, ok, "data should be an array: %v", body)
	out := make([]map[string]any, 0, len(arr))
	for _, e := range arr {
		m, ok := e.(map[string]any)
		require.True(t, ok, "entry should be an object: %v", e)
		out = append(out, m)
	}
	return out
}

func findByName(items []map[string]any, name string) (map[string]any, bool) {
	for _, it := range items {
		if it["name"] == name {
			return it, true
		}
	}
	return nil, false
}

func insertRow(t *testing.T, query string, args ...any) int {
	t.Helper()
	db := getTestDB(t)
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(query), args...)
	require.NoError(t, err)
	return int(id)
}

func deleteRow(t *testing.T, query string, args ...any) {
	t.Helper()
	db := getTestDB(t)
	_, err := db.Exec(database.ConvertPlaceholders(query), args...)
	require.NoError(t, err)
}

func uniq(prefix string) string { return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano()) }

// --- groups ------------------------------------------------------------------

func TestListGroupsAPIValidFilterAndMemberCount(t *testing.T) {
	validName := uniq("ZZvalid-group")
	invalidName := uniq("ZZinvalid-group")
	// sql-converted: insertRow uses InsertWithReturning
	validID := insertRow(t, `INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'valid comments', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, validName)
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'invalid comments', 2, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, invalidName)
	t.Cleanup(func() {
		deleteRow(t, "DELETE FROM `groups` WHERE id = ?", validID)
		deleteRow(t, "DELETE FROM `groups` WHERE id = ?", invalidID)
	})
	agentID, _ := createIsolatedAgent(t, "groupmember")
	db := getTestDB(t)
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), agentID, validID)
	require.NoError(t, err)
	// group_user must go before the group row; registered last, runs first.
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE group_id = ?`), validID)
	})

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/groups", HandleListGroupsAPI) })

	// No auth context at all -> 401 (separate router without middleware).
	plain := gin.New()
	plain.GET("/api/v1/groups", HandleListGroupsAPI)
	w := httptest.NewRecorder()
	plain.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/groups", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// Default: valid only, sorted by name, member_count reflects group_user.
	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/groups", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	got, ok := findByName(items, validName)
	require.True(t, ok, "valid group must be listed")
	assert.Equal(t, float64(1), got["valid_id"])
	assert.Equal(t, true, got["active"])
	assert.Equal(t, float64(1), got["member_count"])
	assert.Equal(t, "valid comments", got["comments"])
	assert.NotEmpty(t, got["create_time"])
	_, listed := findByName(items, invalidName)
	assert.False(t, listed, "invalid group must not be listed by default")
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/groups?valid=false", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok = findByName(items, invalidName)
	assert.True(t, ok, "invalid group must be listed with valid=false")
	_, listed = findByName(items, validName)
	assert.False(t, listed)

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/groups?valid=all", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok1 := findByName(items, validName)
	_, ok2 := findByName(items, invalidName)
	assert.True(t, ok1 && ok2, "valid=all must list both")

	// Unknown value falls back to the valid-only default.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/groups?valid=banana", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok = findByName(items, validName)
	assert.True(t, ok)
	_, listed = findByName(items, invalidName)
	assert.False(t, listed)
}

// --- services ----------------------------------------------------------------

func TestListServicesAPIValidFilterAndShape(t *testing.T) {
	validName := uniq("ZZvalid-service")
	invalidName := uniq("ZZinvalid-service")
	// sql-converted: insertRow uses InsertWithReturning
	validID := insertRow(t, `INSERT INTO service (name, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'svc comments', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, validName)
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO service (name, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'svc invalid', 2, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, invalidName)
	t.Cleanup(func() {
		deleteRow(t, "DELETE FROM service WHERE id IN (?, ?)", validID, invalidID)
	})

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/services", HandleListServicesAPI) })

	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/services", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	got, ok := findByName(items, validName)
	require.True(t, ok)
	assert.Equal(t, "svc comments", got["comments"])
	assert.Equal(t, float64(1), got["valid_id"])
	_, listed := findByName(items, invalidName)
	assert.False(t, listed)

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/services?valid=0", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok = findByName(items, invalidName)
	assert.True(t, ok)
	_, listed = findByName(items, validName)
	assert.False(t, listed)

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/services?valid=all", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok1 := findByName(items, validName)
	_, ok2 := findByName(items, invalidName)
	assert.True(t, ok1 && ok2)

	plain := gin.New()
	plain.GET("/api/v1/services", HandleListServicesAPI)
	w := httptest.NewRecorder()
	plain.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/services", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// --- priorities ---------------------------------------------------------------

func TestListPrioritiesAPIValidFilter(t *testing.T) {
	validName := uniq("ZZvalid-priority")
	invalidName := uniq("ZZinvalid-priority")
	// sql-converted: insertRow uses InsertWithReturning
	validID := insertRow(t, `INSERT INTO ticket_priority (name, valid_id, color, create_time, create_by, change_time, change_by)
		VALUES (?, 1, '#a1b2c3', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, validName)
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO ticket_priority (name, valid_id, color, create_time, create_by, change_time, change_by)
		VALUES (?, 2, '#000000', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, invalidName)
	t.Cleanup(func() {
		deleteRow(t, "DELETE FROM ticket_priority WHERE id IN (?, ?)", validID, invalidID)
	})

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/priorities", HandleListPrioritiesAPI) })

	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/priorities", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	got, ok := findByName(items, validName)
	require.True(t, ok)
	assert.Equal(t, "#a1b2c3", got["color"])
	assert.Equal(t, float64(validID), got["id"])
	_, listed := findByName(items, invalidName)
	assert.False(t, listed)

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/priorities?valid=false", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok = findByName(items, invalidName)
	assert.True(t, ok)
	_, listed = findByName(items, validName)
	assert.False(t, listed)

	// Ordered by id: the valid row was inserted before the invalid row.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/priorities?valid=all", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	var validIdx, invalidIdx = -1, -1
	for i, it := range items {
		if it["name"] == validName {
			validIdx = i
		}
		if it["name"] == invalidName {
			invalidIdx = i
		}
	}
	assert.True(t, validIdx >= 0 && invalidIdx > validIdx, "id order: valid %d before invalid %d", validIdx, invalidIdx)
}

// --- types -------------------------------------------------------------------

func TestListTypesAPIValidFilter(t *testing.T) {
	validName := uniq("ZZvalid-type")
	invalidName := uniq("ZZinvalid-type")
	// sql-converted: insertRow uses InsertWithReturning
	validID := insertRow(t, `INSERT INTO ticket_type (name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, validName)
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO ticket_type (name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 2, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, invalidName)
	t.Cleanup(func() {
		deleteRow(t, "DELETE FROM ticket_type WHERE id IN (?, ?)", validID, invalidID)
	})

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/types", HandleListTypesAPI) })

	for _, url := range []string{"/api/v1/types", "/api/v1/types?valid=true", "/api/v1/types?valid=banana"} {
		code, body, _ := v1Do(t, r, http.MethodGet, url, nil)
		require.Equal(t, http.StatusOK, code, body)
		items := v1Data(t, body)
		_, ok := findByName(items, validName)
		assert.True(t, ok, "%s must list the valid type", url)
		_, listed := findByName(items, invalidName)
		assert.False(t, listed, "%s must hide the invalid type", url)
	}

	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/types?valid=false", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	_, ok := findByName(items, invalidName)
	assert.True(t, ok)
	// Shape is exactly id/name/valid_id.
	got, _ := findByName(items, invalidName)
	assert.Len(t, got, 3)
	assert.Equal(t, float64(invalidID), got["id"])

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/types?valid=all", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok1 := findByName(items, validName)
	_, ok2 := findByName(items, invalidName)
	assert.True(t, ok1 && ok2)
}

// --- states ------------------------------------------------------------------

func TestListStatesAPIValidOnly(t *testing.T) {
	validName := uniq("ZZvalid-state")
	invalidName := uniq("ZZinvalid-state")
	// sql-converted: insertRow uses InsertWithReturning
	validID := insertRow(t, `INSERT INTO ticket_state (name, type_id, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 2, 'state test', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, validName)
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO ticket_state (name, type_id, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 2, 'state test', 2, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`, invalidName)
	t.Cleanup(func() {
		deleteRow(t, "DELETE FROM ticket_state WHERE id IN (?, ?)", validID, invalidID)
	})

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/states", HandleListStatesAPI) })
	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/states", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	got, ok := findByName(items, validName)
	require.True(t, ok)
	assert.Equal(t, float64(validID), got["id"])
	assert.Equal(t, float64(1), got["valid_id"])
	_, listed := findByName(items, invalidName)
	assert.False(t, listed, "invalid states must never be listed")
}

// --- queues: valid filter + stats --------------------------------------------

func TestListQueuesAPIValidFilterAndStats(t *testing.T) {
	_, validName := createIsolatedQueue(t, "ZZvalid-queue")
	invalidName := uniq("ZZinvalid-queue")
	// sql-converted: insertRow uses InsertWithReturning
	invalidID := insertRow(t, `INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id, unlock_timeout,
		follow_up_id, follow_up_lock, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 1, 1, 1, 0, 1, 0, 'isolated test queue', 2, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`, invalidName)
	t.Cleanup(func() { deleteIsolatedRows(t, invalidID, queueCleanup) })

	r := v1AuthedRouter(t, func(r *gin.Engine) { r.GET("/api/v1/queues", HandleListQueuesAPI) })

	code, body, _ := v1Do(t, r, http.MethodGet, "/api/v1/queues?valid=1", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	got, ok := findByName(items, validName)
	require.True(t, ok, "valid=1 must list the valid queue")
	assert.Equal(t, float64(1), got["valid_id"])
	assert.Equal(t, true, got["valid"])
	_, listed := findByName(items, invalidName)
	assert.False(t, listed)

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/queues?valid=2", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, listed = findByName(items, validName)
	assert.False(t, listed, "valid=2 must exclude valid queues")
	// Permission lookup only grants valid queues, so an invalid queue is
	// never reachable through this endpoint even when asked for explicitly.
	_, listed = findByName(items, invalidName)
	assert.False(t, listed, "invalid queues are outside the permission scope")

	// Unrecognised valid values are ignored: the valid queue still appears.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/queues?valid=99", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	_, ok = findByName(items, validName)
	assert.True(t, ok, "valid=99 must not filter")

	// include_stats attaches ticket counts for a readable queue.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/queues?valid=1&include_stats=true", nil)
	require.Equal(t, http.StatusOK, code, body)
	items = v1Data(t, body)
	got, ok = findByName(items, validName)
	require.True(t, ok)
	assert.Contains(t, got, "ticket_count")
	assert.Contains(t, got, "open_tickets")
	assert.Contains(t, got, "closed_tickets")
	assert.Contains(t, got, "pending_tickets")
}

// --- lookup handlers (HTMX vs JSON) -------------------------------------------

func TestLookupHandlersHTMXAndJSON(t *testing.T) {
	_ = getTestDB(t)
	r := gin.New()
	r.GET("/api/lookups/priorities", HandleGetPriorities)
	r.GET("/api/lookups/types", HandleGetTypes)
	r.GET("/api/lookups/queues", HandleGetQueues)

	// JSON: priorities carry value/label/active.
	code, body, _ := v1Do(t, r, http.MethodGet, "/api/lookups/priorities", nil)
	require.Equal(t, http.StatusOK, code, body)
	items := v1Data(t, body)
	require.NotEmpty(t, items)
	for _, it := range items {
		assert.NotEmpty(t, it["value"])
		assert.NotEmpty(t, it["label"])
		_, hasActive := it["active"]
		assert.True(t, hasActive)
	}

	// HTMX: HTML options only, the "normal" priority is pre-selected.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/lookups/priorities", nil)
	req.Header.Set("HX-Request", "true")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
	assert.Contains(t, w.Body.String(), `<option value="">Select priority</option>`)
	// Values are "<id> <name>", so the handler's == "normal" pre-select
	// never fires; the normal option is present but not marked selected.
	assert.Contains(t, w.Body.String(), `<option value="3 normal">Normal</option>`)
	assert.NotContains(t, w.Body.String(), "selected")

	// HTMX types: option values are numeric type ids.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/lookups/types", nil)
	req.Header.Set("HX-Request", "true")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `<option value="">Select type</option>`)
	assert.Regexp(t, `<option value="[0-9]+">`, w.Body.String())

	// HTMX queues: only active queues become options.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/lookups/queues", nil)
	req.Header.Set("HX-Request", "true")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `<option value="">Select queue</option>`)
	assert.Regexp(t, `<option value="[0-9]+">`, w.Body.String())
}

func TestInvalidateLookupCacheRequiresAdminRole(t *testing.T) {
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("user_role", "Agent"); c.Next() })
	r.POST("/api/lookups/invalidate", HandleInvalidateLookupCache)
	code, body, _ := v1Do(t, r, http.MethodPost, "/api/lookups/invalidate", nil)
	assert.Equal(t, http.StatusForbidden, code)
	assert.Equal(t, false, body["success"])
	assert.Equal(t, "Admin access required", body["error"])

	r = gin.New()
	r.Use(func(c *gin.Context) { c.Set("user_role", "Admin"); c.Next() })
	r.POST("/api/lookups/invalidate", HandleInvalidateLookupCache)
	code, body, _ = v1Do(t, r, http.MethodPost, "/api/lookups/invalidate", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["success"])
}

// --- API v1 exports: stubs and reduced list shapes ----------------------------

func TestAPIv1StubAndReducedListShapes(t *testing.T) {
	_ = getTestDB(t)
	r := exportsRouter()

	// Write stubs answer without touching the DB and pin their contract.
	code, body, _ := v1Do(t, r, http.MethodPost, "/api/v1/users", []byte(`{"login":"x"}`))
	require.Equal(t, http.StatusCreated, code, body)
	assert.Equal(t, true, body["success"])
	assert.Contains(t, body["message"], "under construction")
	assert.Contains(t, body, "data")

	code, body, _ = v1Do(t, r, http.MethodPut, "/api/v1/users/1", []byte(`{}`))
	require.Equal(t, http.StatusOK, code, body)
	assert.Contains(t, body["message"], "under construction")

	code, _, raw := v1Do(t, r, http.MethodDelete, "/api/v1/users/1", nil)
	assert.Equal(t, http.StatusNoContent, code)
	assert.Empty(t, raw)

	code, body, _ = v1Do(t, r, http.MethodPost, "/api/v1/queues", []byte(`{}`))
	require.Equal(t, http.StatusCreated, code, body)
	assert.Contains(t, body["message"], "under construction")

	code, body, _ = v1Do(t, r, http.MethodPut, "/api/v1/queues/1", []byte(`{}`))
	require.Equal(t, http.StatusOK, code, body)

	code, _, _ = v1Do(t, r, http.MethodDelete, "/api/v1/queues/1", nil)
	assert.Equal(t, http.StatusNoContent, code)

	// Article stubs echo the path ids.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/tickets/42/articles", nil)
	require.Equal(t, http.StatusOK, code, body)
	data, _ := body["data"].(map[string]any)
	require.NotNil(t, data)
	assert.Equal(t, "42", data["ticket_id"])

	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/tickets/42/articles/7", nil)
	require.Equal(t, http.StatusOK, code, body)
	data, _ = body["data"].(map[string]any)
	require.NotNil(t, data)
	assert.Equal(t, "42", data["ticket_id"])
	assert.Equal(t, "7", data["article_id"])

	// Users list includes the seeded admin and real fields.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/users", nil)
	require.Equal(t, http.StatusOK, code, body)
	users := v1Data(t, body)
	require.NotEmpty(t, users)
	assert.Contains(t, users[0], "login")

	// Queues and priorities lists are reduced to exactly id+name.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/queues", nil)
	require.Equal(t, http.StatusOK, code, body)
	for _, q := range v1Data(t, body) {
		assert.Len(t, q, 2, "queue entries must be id+name only: %v", q)
		assert.NotEmpty(t, q["name"])
	}
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/priorities", nil)
	require.Equal(t, http.StatusOK, code, body)
	for _, p := range v1Data(t, body) {
		assert.Len(t, p, 2, "priority entries must be id+name only: %v", p)
		assert.NotEmpty(t, p["name"])
	}
	// A non-existent id is 404, not an empty 200.
	code, body, _ = v1Do(t, r, http.MethodGet, "/api/v1/priorities/999999999", nil)
	assert.Equal(t, http.StatusNotFound, code)
	assert.Equal(t, "Priority not found", body["error"])
}

// --- dynamic field export / import ---------------------------------------------

func TestDynamicFieldExportImportRoundTrip(t *testing.T) {
	db := getTestDB(t)
	name := uniq("ZZDynField")
	// sql-converted: insertRow uses InsertWithReturning
	insertRow(t, `INSERT INTO dynamic_field (internal_field, name, label, field_order, field_type, object_type, config, valid_id, create_time, create_by, change_time, change_by)
		VALUES (0, ?, 'ZZ label', 3, 'Text', 'Ticket', ?, 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`, name, "---\nDefaultValue: x\n")
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM dynamic_field WHERE name = ?"), name)
	})

	export, err := ExportDynamicFields([]string{name}, false)
	require.NoError(t, err)
	item, ok := export.DynamicFields[name]
	require.True(t, ok)
	assert.Equal(t, "ZZ label", item.Label)
	assert.Equal(t, "Text", item.FieldType)
	assert.Equal(t, "Ticket", item.ObjectType)
	assert.Equal(t, 3, item.FieldOrder)
	assert.Equal(t, 1, item.ValidID)

	// Unknown field names are silently omitted from the export.
	empty, err := ExportDynamicFields([]string{"ZZDoesNotExist"}, false)
	require.NoError(t, err)
	assert.NotContains(t, empty.DynamicFields, "ZZDoesNotExist")
	assert.Empty(t, empty.DynamicFields)

	// YAML round-trip preserves the field.
	data, err := ExportDynamicFieldsYAML([]string{name}, false)
	require.NoError(t, err)
	assert.Contains(t, string(data), name)
	parsed, err := ParseDynamicFieldsYAML(data)
	require.NoError(t, err)
	assert.Equal(t, item, parsed.DynamicFields[name])

	// A document without a DynamicFields section is rejected.
	_, err = ParseDynamicFieldsYAML([]byte("Other: 1\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no DynamicFields")

	// Preview: existing field will overwrite, a new one will be created.
	preview, err := GetImportPreview(&DynamicFieldExport{DynamicFields: map[string]DynamicFieldExportItem{
		name:         {Name: name, Label: "new label", FieldType: "Text", ObjectType: "Ticket"},
		"ZZNewField": {Name: "ZZNewField", Label: "fresh", FieldType: "Text", ObjectType: "Ticket"},
	}})
	require.NoError(t, err)
	byName := map[string]ImportPreviewItem{}
	for _, p := range preview {
		byName[p.Name] = p
	}
	require.Contains(t, byName, name)
	assert.True(t, byName[name].Exists)
	assert.True(t, byName[name].WillOverwrite)
	assert.False(t, byName[name].WillCreate)
	require.Contains(t, byName, "ZZNewField")
	assert.True(t, byName["ZZNewField"].WillCreate)

	// Import creates the new field; re-import without overwrite skips it;
	// with overwrite it updates the label in the DB.
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM dynamic_field WHERE name = 'ZZNewField'"))
	})
	newExport := &DynamicFieldExport{DynamicFields: map[string]DynamicFieldExportItem{
		"ZZNewField": {Name: "ZZNewField", Label: "fresh", FieldType: "Text", ObjectType: "Ticket"},
	}}
	res, err := ImportDynamicFields(newExport, []string{"ZZNewField"}, nil, false, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"ZZNewField"}, res.Created)
	assert.Empty(t, res.Skipped)
	assert.Empty(t, res.Errors)
	var storedLabel string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT label FROM dynamic_field WHERE name = 'ZZNewField'")).Scan(&storedLabel))
	assert.Equal(t, "fresh", storedLabel)

	res, err = ImportDynamicFields(newExport, []string{"ZZNewField"}, nil, false, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"ZZNewField"}, res.Skipped)
	assert.Empty(t, res.Created)

	updated := &DynamicFieldExport{DynamicFields: map[string]DynamicFieldExportItem{
		"ZZNewField": {Name: "ZZNewField", Label: "renamed", FieldType: "Text", ObjectType: "Ticket"},
	}}
	res, err = ImportDynamicFields(updated, []string{"ZZNewField"}, nil, true, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"ZZNewField"}, res.Updated)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT label FROM dynamic_field WHERE name = 'ZZNewField'")).Scan(&storedLabel))
	assert.Equal(t, "renamed", storedLabel)

	// Unselected fields are left alone; invalid types are reported, not stored.
	res, err = ImportDynamicFields(newExport, []string{"SomeOther"}, nil, false, 1)
	require.NoError(t, err)
	assert.Empty(t, res.Created)
	bad := &DynamicFieldExport{DynamicFields: map[string]DynamicFieldExportItem{
		"ZZBadType": {Name: "ZZBadType", Label: "bad", FieldType: "NotAType", ObjectType: "Ticket"},
	}}
	res, err = ImportDynamicFields(bad, []string{"ZZBadType"}, nil, false, 1)
	require.NoError(t, err)
	require.Len(t, res.Errors, 1)
	assert.Contains(t, res.Errors[0], "invalid field type")
	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT COUNT(*) FROM dynamic_field WHERE name = 'ZZBadType'")).Scan(&count))
	assert.Zero(t, count)
}
