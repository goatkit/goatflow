package dynamic

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// newActionTestRouter loads the real modules against the test DB and also
// exposes the /:action route that ServeModule dispatches on.
func newActionTestRouter(t *testing.T) *gin.Engine {
	t.Helper()
	if os.Getenv("GOATFLOW_TEST_DB_READY") == "" {
		t.Skip("integration test: needs the test database (GOATFLOW_TEST_DB_READY)")
	}
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	h, err := NewDynamicModuleHandler(db, nil, "../../../modules")
	require.NoError(t, err)
	t.Cleanup(h.Close)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("user_id", uint(1)); c.Next() })
	r.Any("/dynamic/:module", h.ServeModule)
	r.Any("/dynamic/:module/:id", h.ServeModule)
	r.Any("/dynamic/:module/:id/:action", h.ServeModule)
	return r
}

// The details action must return field values aligned with the module's
// configured field order, not with the raw table column order (ticket_priority
// stores valid_id before color, the module lists color before valid_id).
func TestDynamicDetailsActionAlignsConfiguredFields(t *testing.T) {
	r := newActionTestRouter(t)
	db, err := database.GetDB()
	require.NoError(t, err)

	name := "dynact-" + t.Name()
	code, body := serveDynamic(t, r, http.MethodPost, "/dynamic/priority", url.Values{
		"name": {name}, "color": {"#123456"},
	})
	require.Equal(t, http.StatusCreated, code, body)
	id := idByColumn(t, "ticket_priority", "name", name)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_priority WHERE id = ?`), id) //nolint:errcheck
	})

	code, body = serveDynamic(t, r, http.MethodGet, "/dynamic/priority/"+itoa(id)+"/details", nil)
	require.Equal(t, http.StatusOK, code, body)
	data := body["data"].(map[string]any)
	assert.Equal(t, name, data["name"])
	assert.Equal(t, "#123456", data["color"], "color must not be scrambled with valid_id")
	assert.NotEqual(t, float64(1), data["color"])

	// Unknown action is rejected; reset is not supported outside sysconfig.
	code, _ = serveDynamic(t, r, http.MethodGet, "/dynamic/priority/"+itoa(id)+"/bogus", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	code, body = serveDynamic(t, r, http.MethodPost, "/dynamic/priority/"+itoa(id)+"/reset", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, body["error"], "Reset action not supported")

	// Details of a missing record is 404, not a scan error.
	code, _ = serveDynamic(t, r, http.MethodGet, "/dynamic/priority/999999999/details", nil)
	assert.Equal(t, http.StatusNotFound, code)
}

func itoa(v int) string { return strconv.Itoa(v) }

// CSV export must resolve @translation labels (no raw i18n keys in the header
// row), include every show_in_list field, and honor the ids filter.
func TestDynamicExportCSV(t *testing.T) {
	r := newActionTestRouter(t)
	db, err := database.GetDB()
	require.NoError(t, err)

	name := "dynexp-" + t.Name()
	code, body := serveDynamic(t, r, http.MethodPost, "/dynamic/priority", url.Values{
		"name": {name}, "color": {"#654321"},
	})
	require.Equal(t, http.StatusCreated, code, body)
	id := idByColumn(t, "ticket_priority", "name", name)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM ticket_priority WHERE id = ?`), id) //nolint:errcheck
	})

	// Full export.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/dynamic/priority/export", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "text/csv", w.Header().Get("Content-Type"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "priority_export_")
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	require.NotEmpty(t, lines)
	assert.NotContains(t, lines[0], "@", "header row must not leak i18n keys")
	assert.Contains(t, w.Body.String(), name)

	// ids-filtered export goes through the shared CSV writer.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/dynamic/priority/export?ids="+itoa(id), nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), name)

	// A module without export_csv refuses.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/dynamic/service/export", nil)
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

// Schema discovery: table listing, column introspection, config generation,
// and the guarded save path.
func TestDynamicSchemaDiscovery(t *testing.T) {
	dir := t.TempDir()
	r := newModulesTestRouterFor(t, dir)

	code, body := serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=tables", nil)
	require.Equal(t, http.StatusOK, code, body)
	found := false
	for _, tbl := range body["data"].([]any) {
		if m, ok := tbl.(map[string]any); ok && m["Name"] == "ticket_priority" {
			found = true
		}
	}
	assert.True(t, found, "ticket_priority must be listed")

	code, body = serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=columns&table=ticket_priority", nil)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, "ticket_priority", body["table"])

	code, body = serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=columns", nil)
	assert.Equal(t, http.StatusBadRequest, code)

	code, body = serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=generate&table=ticket_priority", nil)
	require.Equal(t, http.StatusOK, code, body)
	cfg := body["config"].(map[string]any)
	// ModuleConfig has no JSON tags, so keys marshal in Go field-name case.
	assert.Equal(t, "ticket_priority", cfg["Module"].(map[string]any)["Table"])

	// Save refuses non-POST, blocked and unknown tables, then writes a valid one.
	code, _ = serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=save&table=ticket_priority", nil)
	assert.Equal(t, http.StatusMethodNotAllowed, code)
	code, body = serveDynamic(t, r, http.MethodPost, "/dynamic/_schema?action=save&table=users", nil)
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Contains(t, body["error"], "restricted")
	code, _ = serveDynamic(t, r, http.MethodPost, "/dynamic/_schema?action=save&table=no_such_table_xyz", nil)
	assert.Equal(t, http.StatusBadRequest, code)

	code, body = serveDynamic(t, r, http.MethodPost, "/dynamic/_schema?action=save&table=ticket_priority", nil)
	require.Equal(t, http.StatusOK, code, body)
	saved, err := os.ReadFile(filepath.Join(dir, "ticket_priority.yaml"))
	require.NoError(t, err)
	assert.Contains(t, string(saved), "ticket_priority")

	code, _ = serveDynamic(t, r, http.MethodGet, "/dynamic/_schema?action=nonsense", nil)
	assert.Equal(t, http.StatusBadRequest, code)
}

func TestCoerceBoolAndInt(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want bool
		ok   bool
	}{
		{true, true, true}, {false, false, true},
		{"true", true, true}, {"YES", true, true}, {"on", true, true}, {"1", true, true},
		{"false", false, true}, {"off", false, true}, {"no", false, true}, {"0", false, true}, {"", false, true},
		{[]byte("true"), true, true},
		{2, true, true}, {0, false, true}, {int64(3), true, true}, {float64(0.5), true, true},
		{"maybe", false, false}, {nil, false, false}, {3.5, true, true},
	} {
		got, ok := coerceBool(tc.in)
		assert.Equal(t, tc.ok, ok, "coerceBool(%v)", tc.in)
		assert.Equal(t, tc.want, got, "coerceBool(%v)", tc.in)
	}

	for _, tc := range []struct {
		in   any
		want int
		ok   bool
	}{
		{7, 7, true}, {int32(7), 7, true}, {int64(7), 7, true},
		{7.9, 7, true}, {float32(7.9), 7, true},
		{" 42 ", 42, true}, {[]byte("42"), 42, true},
		{"", 0, false}, {"abc", 0, false}, {nil, 0, false}, {"7x", 0, false},
	} {
		got, ok := coerceInt(tc.in)
		assert.Equal(t, tc.ok, ok, "coerceInt(%v)", tc.in)
		assert.Equal(t, tc.want, got, "coerceInt(%v)", tc.in)
	}
}

func TestBuildFilterWhereClause(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &DynamicModuleHandler{}
	cfg := &ModuleConfig{}
	cfg.Module.Table = "ticket_priority"
	cfg.Fields = []Field{
		{Name: "id", DBColumn: "id"},
		{Name: "name", DBColumn: "name", Searchable: true},
		{Name: "queue_id", DBColumn: "queue_id", Searchable: true, LookupTable: "queue", LookupKey: "id", LookupDisplay: "name"},
	}
	cfg.Filters = []Filter{
		{Field: "valid_id", Type: "select"},
		{Field: "name", Type: "text"},
		{Field: "create_time", Type: "date_range"},
		{Field: "color", Type: "multi_select"},
	}
	build := func(query string) (string, []interface{}) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/dynamic/priority?"+query, nil)
		return h.buildFilterWhereClause(c, cfg)
	}

	where, args := build("")
	assert.Equal(t, "", where)
	assert.Nil(t, args)

	where, args = build("search=red")
	assert.Contains(t, where, "LOWER(ticket_priority.name) LIKE LOWER(?)")
	assert.Contains(t, where, "LOWER(ticket_priority.queue_id) LIKE LOWER(?)")
	assert.Contains(t, where, "ticket_priority.queue_id IN (SELECT id FROM queue WHERE LOWER(name) LIKE LOWER(?))")
	// One arg per searchable field plus one per lookup subquery.
	assert.Equal(t, []interface{}{"%red%", "%red%", "%red%"}, args)

	where, args = build("filter_valid_id=2")
	assert.Equal(t, "valid_id = ?", where)
	assert.Equal(t, []interface{}{"2"}, args)

	where, args = build("filter_name=abc")
	assert.Equal(t, "LOWER(name) LIKE LOWER(?)", where)
	assert.Equal(t, []interface{}{"%abc%"}, args)

	// date_range still requires the base filter param to be present.
	where, args = build("filter_create_time=2026-01-01&filter_create_time_from=2026-01-01&filter_create_time_to=2026-01-31")
	assert.Equal(t, "create_time >= ? AND create_time <= ?", where)
	assert.Equal(t, []interface{}{"2026-01-01", "2026-01-31 23:59:59"}, args)

	where, args = build("filter_color=%23111,%23222")
	assert.Equal(t, "color IN (?, ?)", where)
	assert.Equal(t, []interface{}{"#111", "#222"}, args)

	// Users-module group filter resolves through group_user.
	userCfg := &ModuleConfig{}
	userCfg.Module.Name = "users"
	userCfg.Module.Table = "users"
	userCfg.Filters = []Filter{{Field: "group_id", Type: "multi_select"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/dynamic/users?filter_group_id=1,2", nil)
	where, args = h.buildFilterWhereClause(c, userCfg)
	assert.Equal(t, "id IN (SELECT user_id FROM group_user WHERE group_id IN (?, ?))", where)
	assert.Equal(t, []interface{}{"1", "2"}, args)
}

func TestAuditHelpers(t *testing.T) {
	changes := map[string]any{
		"pw":       map[string]any{"from": "old", "to": "new"},
		"name":     map[string]any{"from": "a", "to": "b"},
		"api_key2": map[string]any{"from": "x", "to": "y"},
	}
	// redactChanges hides every value in the Changes result.
	redactChanges(changes)
	for _, k := range []string{"pw", "name", "api_key2"} {
		assert.Equal(t, map[string]any{"from": "[redacted]", "to": "[redacted]"}, changes[k], "field %s", k)
	}

	assert.Nil(t, nullValue(sql.NullString{}))
	assert.Equal(t, "v", nullValue(sql.NullString{Valid: true, String: "v"}))

	assert.Equal(t, "n1", auditLabel(map[string]any{"name": "n1", "login": "l"}))
	assert.Equal(t, "l", auditLabel(map[string]any{"login": "l"}))
	assert.Equal(t, "", auditLabel(map[string]any{"name": "", "id": 5}))
	assert.Equal(t, "", auditLabel(nil))

	assert.True(t, auditSkipColumn("create_by"))
	assert.False(t, auditSkipColumn("name"))
}

func TestGetAvailableModules(t *testing.T) {
	if os.Getenv("GOATFLOW_TEST_DB_READY") == "" {
		t.Skip("integration test: needs the test database (GOATFLOW_TEST_DB_READY)")
	}
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	h, err := NewDynamicModuleHandler(db, nil, "../../../modules")
	require.NoError(t, err)
	t.Cleanup(h.Close)

	modules := h.GetAvailableModules()
	assert.Contains(t, modules, "priority")
	assert.Contains(t, modules, "users")
	assert.NotContains(t, modules, "does_not_exist")
}
