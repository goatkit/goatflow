package dynamic

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func wave3Handler() *DynamicModuleHandler {
	return &DynamicModuleHandler{configs: make(map[string]*ModuleConfig)}
}

func TestWave3ConvertValueAndCoercions(t *testing.T) {
	h := wave3Handler()
	v, err := h.convertValue("42", "int")
	require.NoError(t, err)
	assert.Equal(t, 42, v)
	v, err = h.convertValue("3.5", "float")
	require.NoError(t, err)
	assert.Equal(t, 3.5, v)
	for _, tc := range []struct{ in, typ string }{{"true", "bool"}, {"1", "boolean"}, {"0", "bool"}, {"yes", "bool"}} {
		v, err := h.convertValue(tc.in, tc.typ)
		require.NoError(t, err)
		assert.IsType(t, true, v, tc)
	}
	v, err = h.convertValue("plain", "string")
	require.NoError(t, err)
	assert.Equal(t, "plain", v)
	_, err = h.convertValue("not-a-number", "int")
	require.Error(t, err)
	_, err = h.convertValue("not-a-float", "decimal")
	require.Error(t, err)

	assert.Equal(t, "s", coerceString("s"))
	assert.Equal(t, "b", coerceString([]byte("b")))
	assert.Equal(t, "", coerceString(nil))
	assert.Equal(t, "42", coerceString(42))
	assert.Equal(t, "x", normalizeScannedValue([]byte("x")))
	assert.Equal(t, 7, normalizeScannedValue(7))

	for _, tc := range []struct {
		in   interface{}
		want int
		ok   bool
	}{
		{int(3), 3, true}, {int64(4), 4, true}, {float64(5.9), 5, true},
		{" 12 ", 12, true}, {"nope", 0, false}, {"", 0, false}, {nil, 0, false},
		{[]byte("8"), 8, true},
	} {
		got, ok := coerceInt(tc.in)
		assert.Equal(t, tc.want, got, "%v", tc.in)
		assert.Equal(t, tc.ok, ok, "%v", tc.in)
	}
	for _, tc := range []struct {
		in   interface{}
		want bool
		ok   bool
	}{
		{true, true, true}, {"yes", true, true}, {"ON", true, true}, {"off", false, true},
		{"", false, true}, {int(2), true, true}, {int64(0), false, true},
		{float64(0.5), true, true}, {nil, false, false}, {"maybe", false, false},
	} {
		got, ok := coerceBool(tc.in)
		assert.Equal(t, tc.want, got, "%v", tc.in)
		assert.Equal(t, tc.ok, ok, "%v", tc.in)
	}
}

func TestWave3SchemaDiscoveryHelpers(t *testing.T) {
	sd := NewSchemaDiscovery(nil)
	// InferFieldType: name patterns first, then data types.
	assert.Equal(t, "password", sd.InferFieldType("user_password", "varchar"))
	assert.Equal(t, "password", sd.InferFieldType("pw", "varchar"))
	assert.Equal(t, "email", sd.InferFieldType("contact_email", "varchar"))
	assert.Equal(t, "url", sd.InferFieldType("website_url", "varchar"))
	assert.Equal(t, "phone", sd.InferFieldType("mobile_tel", "varchar"))
	assert.Equal(t, "color", sd.InferFieldType("bg_color", "varchar"))
	assert.Equal(t, "textarea", sd.InferFieldType("notes", "text"))
	assert.Equal(t, "integer", sd.InferFieldType("count", "bigint"))
	assert.Equal(t, "decimal", sd.InferFieldType("price", "decimal(10,2)"))
	assert.Equal(t, "checkbox", sd.InferFieldType("active", "boolean"))
	assert.Equal(t, "date", sd.InferFieldType("dob", "date"))
	assert.Equal(t, "datetime", sd.InferFieldType("created", "timestamp"))
	assert.Equal(t, "time", sd.InferFieldType("alarm", "time"))
	assert.Equal(t, "textarea", sd.InferFieldType("body", "text"))
	assert.Equal(t, "string", sd.InferFieldType("name", "varchar(50)"))
	assert.Equal(t, "string", sd.InferFieldType("blob", "blob"))
	assert.Equal(t, "Category", sd.toSingular("categories"))
	assert.Equal(t, "Address", sd.toSingular("addresses"))
	assert.Equal(t, "Ticket", sd.toSingular("tickets"))
	assert.Equal(t, "Statu", sd.toSingular("status"), "naive singularization strips trailing s")
	assert.Equal(t, "Categories", sd.toPlural("category"))
	assert.Equal(t, "Tickets", sd.toPlural("ticket"))
	assert.Equal(t, "Tickets", sd.toPlural("tickets"))
	assert.Equal(t, "First Name", sd.toLabel("first_name"))
	assert.Equal(t, "Id", sd.toLabel("id"))
	assert.False(t, sd.shouldShowInList(ColumnInfo{Name: "bio", DataType: "text"}))
	assert.False(t, sd.shouldShowInList(ColumnInfo{Name: "password", DataType: "varchar"}))
	assert.False(t, sd.shouldShowInList(ColumnInfo{Name: "change_by", DataType: "int"}))
	assert.True(t, sd.shouldShowInList(ColumnInfo{Name: "create_by", DataType: "int"}))
	assert.False(t, sd.shouldShowInForm(ColumnInfo{Name: "id", IsPrimaryKey: true}))
	assert.False(t, sd.shouldShowInForm(ColumnInfo{Name: "create_time"}))
	assert.True(t, sd.shouldShowInForm(ColumnInfo{Name: "title"}))
	assert.True(t, sd.isSearchable(ColumnInfo{DataType: "varchar"}))
	assert.False(t, sd.isSearchable(ColumnInfo{DataType: "int"}))
	assert.False(t, sd.isSortable(ColumnInfo{DataType: "text"}))
	assert.True(t, sd.hasColumn([]ColumnInfo{{Name: "valid_id"}}, "valid_id"))
	assert.False(t, sd.hasColumn(nil, "valid_id"))
	// Nil DB: introspection errors cleanly.
	_, err := sd.GetTables()
	require.Error(t, err)
	_, err = sd.GetTableColumns("t")
	require.Error(t, err)
	_, err = sd.GetTableConstraints("t")
	require.Error(t, err)
	_, err = sd.GenerateModuleConfig("t")
	require.Error(t, err)
}

func TestWave3HandlerConstructionErrors(t *testing.T) {
	// Missing modules directory: loadAllConfigs fails.
	_, err := NewDynamicModuleHandler(nil, nil, filepath.Join(t.TempDir(), "missing"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load configs")

	// Empty dir loads fine; bad YAML file is warned and skipped.
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte("module: [unclosed"), 0o644))
	h, err := NewDynamicModuleHandler(nil, nil, dir)
	require.NoError(t, err)
	t.Cleanup(h.Close)
	assert.Empty(t, h.GetAvailableModules())
}

func TestWave3ServeModuleRouting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := wave3Handler()
	h.configs["known"] = &ModuleConfig{}
	h.configs["known"].Module.Name = "known"
	h.configs["known"].Module.Table = "known"
	r := gin.New()
	r.Any("/dynamic/:module", h.ServeModule)
	r.Any("/dynamic/:module/:id", h.ServeModule)
	r.Any("/dynamic/:module/:id/:action", h.ServeModule)
	do := func(method, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	assert.Equal(t, http.StatusNotFound, do(http.MethodGet, "/dynamic/unknown").Code)
	// isAPIRequest detection.
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	assert.False(t, h.isAPIRequest(c))
	c.Request.Header.Set("X-Requested-With", "XMLHttpRequest")
	assert.True(t, h.isAPIRequest(c))
	c.Request.Header.Del("X-Requested-With")
	c.Request.Header.Set("Accept", "application/json")
	assert.True(t, h.isAPIRequest(c))
	// query/queryRow/exec on nil DB panic in sql; guard by using a closed
	// sqlite DB instead for error propagation.
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	h.db = db
	_, err = h.exec("SELECT 1 WHERE ? = ?", 1)
	// sqlite accepts this; an invalid statement must error.
	_, err = h.exec("INSERT INTO nope VALUES (1)")
	require.Error(t, err)
	_, err = h.query("SELECT * FROM nope")
	require.Error(t, err)
	assert.NotNil(t, h.queryRow("SELECT 1"))
	require.NoError(t, db.Close())
}

func TestWave3BuildFilterWhereClause(t *testing.T) {
	h := wave3Handler()
	cfg := &ModuleConfig{
		Fields: []Field{
			{Name: "title", DBColumn: "title", Searchable: true},
			{Name: "queue_id", DBColumn: "queue_id", Searchable: true, LookupTable: "queue", LookupDisplay: "name", LookupKey: "id"},
			{Name: "secret", DBColumn: "secret"},
		},
		Filters: []Filter{
			{Field: "state_id", Type: "select"},
			{Field: "title", Type: "text"},
			{Field: "created", Type: "date_range"},
			{Field: "queue_id", Type: "multi_select"},
			{Field: "custom", Type: "unknown_type"},
		},
	}
	cfg.Module.Name = "tickets"
	cfg.Module.Table = "ticket"
	mk := func(query string) *gin.Context {
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/?"+query, nil)
		return c
	}
	// No params: empty clause.
	clause, args := h.buildFilterWhereClause(mk(""), cfg)
	assert.Equal(t, "", clause)
	assert.Nil(t, args)
	// Search expands searchable fields + lookup subquery.
	clause, args = h.buildFilterWhereClause(mk("search=foo"), cfg)
	assert.Contains(t, clause, "LOWER(ticket.title) LIKE LOWER(?)")
	assert.Contains(t, clause, "FROM queue WHERE LOWER(name)")
	assert.Equal(t, []interface{}{"%foo%", "%foo%", "%foo%"}, args, "title + queue field + lookup subquery")
	// Filters of every type.
	clause, args = h.buildFilterWhereClause(mk("filter_state_id=2&filter_title=bar&filter_created_from=2026-01-01&filter_created_to=2026-01-31&filter_queue_id=1,2&filter_custom=x"), cfg)
	assert.Contains(t, clause, "state_id = ?")
	assert.Contains(t, clause, "LOWER(title) LIKE LOWER(?)")
	assert.Contains(t, clause, "created >= ?")
	assert.Contains(t, clause, "created <= ?")
	assert.Contains(t, args, "2026-01-31 23:59:59")
	assert.Contains(t, clause, "queue_id IN (?, ?)")
	assert.Contains(t, clause, "custom = ?")
}

func TestWave3ParseUserGroupIDs(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT)`)
	require.NoError(t, err)
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`INSERT INTO groups VALUES (1, 'admins'), (2, 'agents')`)
	require.NoError(t, err)
	h := &DynamicModuleHandler{db: db}
	ids, err := h.parseUserGroupIDs("1, 2")
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, ids)
	ids, err = h.parseUserGroupIDs("1,,1")
	require.NoError(t, err)
	assert.Equal(t, []int{1}, ids, "duplicates collapse")
	_, err = h.parseUserGroupIDs("notanumber")
	require.Error(t, err)
	_, err = h.parseUserGroupIDs("99")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not exist")
	ids, err = h.parseUserGroupIDs("")
	require.NoError(t, err)
	assert.Empty(t, ids)
}

func TestWave3WorkflowHTTPHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	we := NewWorkflowEngine(nil)
	r := gin.New()
	r.GET("/workflows", we.HandleWorkflowList)
	r.POST("/workflows", we.HandleWorkflowCreate)
	r.POST("/workflows/:id/execute", we.HandleWorkflowExecute)
	r.POST("/workflows/:id/toggle", we.HandleWorkflowToggle)
	r.DELETE("/workflows/:id", we.HandleWorkflowDelete)
	do := func(method, path, body string) *httptest.ResponseRecorder {
		var req *http.Request
		if body == "" {
			req = httptest.NewRequest(method, path, nil)
		} else {
			req = httptest.NewRequest(method, path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	assert.Equal(t, http.StatusBadRequest, do(http.MethodPost, "/workflows", `{bad`).Code)
	assert.Equal(t, http.StatusCreated, do(http.MethodPost, "/workflows", `{"id":""}`).Code, "server assigns the ID")
	w := do(http.MethodPost, "/workflows", `{"name":"W1","enabled":true,"module":"priority"}`)
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Workflow struct {
			ID string `json:"id"`
		} `json:"workflow"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.Workflow.ID)
	wfID := created.Workflow.ID
	w = do(http.MethodGet, "/workflows", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), wfID)
	assert.Equal(t, http.StatusInternalServerError, do(http.MethodPost, "/workflows/nope/execute", `{}`).Code)
	assert.Equal(t, http.StatusOK, do(http.MethodPost, "/workflows/"+wfID+"/execute", `{}`).Code)
	assert.Equal(t, http.StatusNotFound, do(http.MethodPost, "/workflows/nope/toggle", ``).Code)
	w = do(http.MethodPost, "/workflows/"+wfID+"/toggle", "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"enabled":false`)
	assert.Equal(t, http.StatusNotFound, do(http.MethodDelete, "/workflows/nope", "").Code)
	assert.Equal(t, http.StatusOK, do(http.MethodDelete, "/workflows/"+wfID, "").Code)
	assert.Equal(t, http.StatusInternalServerError, do(http.MethodPost, "/workflows/"+wfID+"/execute", `{}`).Code)
	_ = fmt.Sprint()
}
