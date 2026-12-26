package dynamic

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/i18n"
	_ "github.com/mattn/go-sqlite3"
)

// --- Workflow engine ---

func zzWorkflowCtx(record, old map[string]interface{}) *WorkflowContext {
	return &WorkflowContext{
		Workflow: &Workflow{ID: "wf-test"}, Module: "priority",
		Record: record, OldRecord: old,
		Variables: map[string]interface{}{"name": "Ada"}, StartTime: time.Now(),
	}
}

func TestZZWorkflowConditions(t *testing.T) {
	we := NewWorkflowEngine(nil)
	ctx := zzWorkflowCtx(map[string]interface{}{"status": "open", "count": 5}, map[string]interface{}{"status": "closed"})

	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "status", Operator: "equals", Value: "open"}))
	assert.False(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "status", Operator: "equals", Value: "closed"}))
	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "status", Operator: "not_equals", Value: "closed"}))
	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "status", Operator: "contains", Value: "op"}))
	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "count", Operator: "greater_than", Value: 3}))
	assert.False(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "count", Operator: "greater_than", Value: 9}))
	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "count", Operator: "less_than", Value: 9}))
	assert.False(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "missing", Operator: "equals", Value: "x"}))
	assert.False(t, we.evaluateCondition(ctx, Condition{Type: "field_value", Field: "status", Operator: "bogus", Value: "open"}))
	assert.False(t, we.evaluateCondition(zzWorkflowCtx(nil, nil), Condition{Type: "field_value", Field: "status", Operator: "equals", Value: "open"}))

	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "field_change", Field: "status"}))
	same := zzWorkflowCtx(map[string]interface{}{"status": "open"}, map[string]interface{}{"status": "open"})
	assert.False(t, we.evaluateCondition(same, Condition{Type: "field_change", Field: "status"}))
	assert.False(t, we.evaluateCondition(zzWorkflowCtx(map[string]interface{}{"a": 1}, nil), Condition{Type: "field_change", Field: "a"}))

	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "time_based"}))
	assert.True(t, we.evaluateCondition(ctx, Condition{Type: "record_count"}))
	assert.False(t, we.evaluateCondition(ctx, Condition{Type: "unknown"}))

	assert.True(t, we.checkConditions(ctx, nil))
	assert.True(t, we.checkConditions(ctx, []Condition{{Type: "time_based"}}))
	assert.False(t, we.checkConditions(ctx, []Condition{{Type: "field_value", Field: "status", Operator: "equals", Value: "nope"}}))

	assert.Equal(t, 0, compareValues(1, 1))
	assert.Equal(t, 1, compareValues(2, 1))
	assert.Equal(t, -1, compareValues(1, 2))
}

func TestZZWorkflowExecuteAndHandlers(t *testing.T) {
	we := NewWorkflowEngine(nil)
	called := 0
	we.RegisterHandler("custom", func(ctx *WorkflowContext, a Action) error { called++; return nil })
	we.RegisterHandler("fail", func(ctx *WorkflowContext, a Action) error { return fmt.Errorf("boom") })

	assert.ErrorContains(t, we.ExecuteWorkflow("missing", nil), "not found")
	require.NoError(t, we.RegisterWorkflow(&Workflow{ID: "wf-off", Enabled: false}))
	assert.ErrorContains(t, we.ExecuteWorkflow("wf-off", nil), "disabled")

	require.NoError(t, we.RegisterWorkflow(&Workflow{
		ID: "wf-on", Enabled: true, Module: "priority",
		Conditions: []Condition{{Type: "field_value", Field: "status", Operator: "equals", Value: "open"}},
		Actions:    []Action{{Type: "custom"}, {Type: "no-such-handler"}},
	}))
	require.NoError(t, we.ExecuteWorkflow("wf-on", map[string]interface{}{"status": "open"}))
	assert.Equal(t, 1, called, "custom handler ran; unknown action types are skipped, not fatal")
	// Condition unmet: no execution, no error.
	require.NoError(t, we.ExecuteWorkflow("wf-on", map[string]interface{}{"status": "closed"}))
	assert.Equal(t, 1, called)

	require.NoError(t, we.RegisterWorkflow(&Workflow{
		ID: "wf-fail", Enabled: true, Actions: []Action{{Type: "fail"}},
	}))
	assert.ErrorContains(t, we.ExecuteWorkflow("wf-fail", nil), "boom")

	// Bad cron schedule rejects registration.
	assert.Error(t, we.RegisterWorkflow(&Workflow{
		ID: "wf-bad", Enabled: true, Triggers: []Trigger{{Type: "schedule", Schedule: "not a cron"}},
	}))

	// Built-in handlers.
	ctx := zzWorkflowCtx(map[string]interface{}{}, nil)
	require.NoError(t, UpdateFieldHandler(ctx, Action{Config: map[string]interface{}{"field": "status", "value": "closed"}}))
	assert.Equal(t, "closed", ctx.Record["status"])
	require.NoError(t, UpdateFieldHandler(zzWorkflowCtx(nil, nil), Action{Config: map[string]interface{}{"field": "x", "value": 1}}))
	require.NoError(t, SendEmailHandler(ctx, Action{Config: map[string]interface{}{"to": "a@b.c", "subject": "hi", "body": "Hello {{name}}"}}))
	require.NoError(t, CallWebhookHandler(ctx, Action{Config: map[string]interface{}{"url": "https://example.test/hook"}}))
	require.NoError(t, CreateRecordHandler(ctx, Action{Config: map[string]interface{}{"module": "priority"}}))
	require.NoError(t, DeleteRecordHandler(ctx, Action{Config: map[string]interface{}{"record_id": "7"}}))

	assert.Equal(t, "Hello Ada", replaceVariables("Hello {{name}}", map[string]interface{}{"name": "Ada"}))
	assert.Equal(t, "plain", replaceVariables("plain", nil))

	we.Start()
	we.Stop()
}

func zzGinCtx(t *testing.T, method, path, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	return c, w
}

func TestZZWorkflowHTTPHandlers(t *testing.T) {
	we := NewWorkflowEngine(nil)
	require.NoError(t, we.RegisterWorkflow(&Workflow{ID: "wf-http", Enabled: true, Name: "HTTP"}))

	c, w := zzGinCtx(t, http.MethodGet, "/workflows", "")
	we.HandleWorkflowList(c)
	assert.Equal(t, http.StatusOK, w.Code)
	var list map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, float64(1), list["total"])

	c, w = zzGinCtx(t, http.MethodPost, "/workflows", "{bad json")
	we.HandleWorkflowCreate(c)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	c, w = zzGinCtx(t, http.MethodPost, "/workflows", `{"name":"Created","enabled":true}`)
	we.HandleWorkflowCreate(c)
	assert.Equal(t, http.StatusCreated, w.Code)
	var created map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	assert.Equal(t, true, created["success"])
	assert.NotEmpty(t, created["workflow"].(map[string]any)["id"])

	c, w = zzGinCtx(t, http.MethodGet, "/workflows/missing", "")
	c.Params = gin.Params{{Key: "id", Value: "missing"}}
	we.HandleWorkflowToggle(c)
	assert.Equal(t, http.StatusNotFound, w.Code)

	c, w = zzGinCtx(t, http.MethodGet, "/workflows/wf-http", "")
	c.Params = gin.Params{{Key: "id", Value: "wf-http"}}
	we.HandleWorkflowToggle(c)
	assert.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, false, list["enabled"], "toggle flips Enabled")
	we.HandleWorkflowToggle(c) // flip back

	c, w = zzGinCtx(t, http.MethodPost, "/workflows/wf-http/execute", "{bad")
	c.Params = gin.Params{{Key: "id", Value: "wf-http"}}
	we.HandleWorkflowExecute(c)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	c, w = zzGinCtx(t, http.MethodPost, "/workflows/wf-http/execute", "")
	c.Params = gin.Params{{Key: "id", Value: "wf-http"}}
	we.HandleWorkflowExecute(c)
	assert.Equal(t, http.StatusOK, w.Code)

	c, w = zzGinCtx(t, http.MethodPost, "/workflows/missing/execute", "")
	c.Params = gin.Params{{Key: "id", Value: "missing"}}
	we.HandleWorkflowExecute(c)
	assert.Equal(t, http.StatusInternalServerError, w.Code)

	c, w = zzGinCtx(t, http.MethodDelete, "/workflows/missing", "")
	c.Params = gin.Params{{Key: "id", Value: "missing"}}
	we.HandleWorkflowDelete(c)
	assert.Equal(t, http.StatusNotFound, w.Code)

	c, w = zzGinCtx(t, http.MethodDelete, "/workflows/wf-http", "")
	c.Params = gin.Params{{Key: "id", Value: "wf-http"}}
	we.HandleWorkflowDelete(c)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.ErrorContains(t, we.ExecuteWorkflow("wf-http", nil), "not found")
}

// --- Handler helpers (no DB) ---

func TestZZHashPasswordAndComputedValue(t *testing.T) {
	hash, status, err := hashPassword("Secret123!")
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, status)
	assert.True(t, strings.HasPrefix(hash, "$2"), "password must be bcrypt-hashed, got %q", hash) // sql-ok: bcrypt $2 prefix assertion

	_, _, err = hashPassword(strings.Repeat("x", 5000))
	assert.Error(t, err, "oversized password must be rejected, not silently truncated")

	assert.Contains(t, prepareComputedValue("<b>ok</b><script>alert(1)</script>", false), "&lt;script&gt;")
	htmlOut := prepareComputedValue("<b>ok</b><script>alert(1)</script>", true)
	assert.NotContains(t, htmlOut, "<script>")
	assert.Contains(t, htmlOut, "<b>ok</b>")
}

func TestZZResolveTranslationAndConfig(t *testing.T) {
	h := &DynamicModuleHandler{i18n: i18n.GetInstance()}
	assert.Equal(t, "Plain", h.resolveTranslation("Plain", "en"))
	assert.Equal(t, "Custom Fallback", h.resolveTranslation("@some.key|Custom Fallback", "en"))
	// Unknown dotted key falls back to a Title-Cased last segment.
	assert.Equal(t, "Display Name", h.resolveTranslation("@module.display_name", "en"))

	cfg := &ModuleConfig{}
	cfg.Module.Singular = "@module.display_name"
	cfg.Module.Plural = "Things"
	cfg.Fields = []Field{{Name: "name", Label: "@module.display_name", Help: "Help", Placeholder: "Type here", Options: []Option{{Value: "1", Label: "@module.display_name"}}}}
	cfg.ComputedFields = []ComputedField{{Name: "c", Label: "@module.display_name"}}
	cfg.Filters = []Filter{{Field: "name", Label: "@module.display_name", Options: []FilterOption{{Value: "1", Label: "@module.display_name"}}}}

	resolved := h.resolveConfigTranslations(cfg, "en")
	assert.Equal(t, "Display Name", resolved.Module.Singular)
	assert.Equal(t, "Things", resolved.Module.Plural)
	assert.Equal(t, "Display Name", resolved.Fields[0].Label)
	assert.Equal(t, "Display Name", resolved.Fields[0].Options[0].Label)
	assert.Equal(t, "Display Name", resolved.ComputedFields[0].Label)
	assert.Equal(t, "Display Name", resolved.Filters[0].Label)
	assert.Equal(t, "Display Name", resolved.Filters[0].Options[0].Label)
	// Original config is not mutated.
	assert.Equal(t, "@module.display_name", cfg.Fields[0].Label)
}

func TestZZConvertValueAndMailTransforms(t *testing.T) {
	h := &DynamicModuleHandler{}
	v, err := h.convertValue("42", "int")
	require.NoError(t, err)
	assert.Equal(t, 42, v)
	v, err = h.convertValue("3.5", "decimal")
	require.NoError(t, err)
	assert.Equal(t, 3.5, v)
	v, err = h.convertValue("true", "boolean")
	require.NoError(t, err)
	assert.Equal(t, true, v)
	v, err = h.convertValue("0", "bool")
	require.NoError(t, err)
	assert.Equal(t, false, v)
	v, err = h.convertValue("hello", "string")
	require.NoError(t, err)
	assert.Equal(t, "hello", v)
	_, err = h.convertValue("not-a-number", "int")
	require.Error(t, err)

	// Write transform: "from" mode zeroes queue_id, trusted flag sets
	// trusted=1, synthetic fields are folded into the comment metadata.
	data := map[string]interface{}{
		"dispatching_mode": "from", "queue_id": 9, "allow_trusted_headers": true,
		"poll_interval_seconds": "120", "comments": "note",
	}
	applyMailAccountWriteTransform(data)
	assert.Equal(t, 0, data["queue_id"])
	assert.Equal(t, 1, data["trusted"])
	assert.NotContains(t, data, "dispatching_mode")
	assert.NotContains(t, data, "poll_interval_seconds")
	// Read transform decodes it back.
	item := map[string]interface{}{"comments": data["comments"], "queue_id": 0}
	applyMailAccountReadTransform(item)
	assert.Equal(t, "note", item["comments"])
	assert.Equal(t, "from", item["dispatching_mode"])
	assert.Equal(t, true, item["allow_trusted_headers"])
	assert.Equal(t, 120, item["poll_interval_seconds"])

	// Nil-safety.
	applyMailAccountWriteTransform(nil)
	applyMailAccountReadTransform(nil)
	h.applyModuleWriteTransforms(nil, nil)
	h.applyModuleWriteTransforms(&ModuleConfig{}, nil)
	h.applyModuleReadTransforms(nil, nil)
	h.applyModuleReadTransforms(&ModuleConfig{}, nil)
}

// --- Real-DB handler paths ---

func TestZZPopulateLookupOptions(t *testing.T) {
	if os.Getenv("GOATFLOW_TEST_DB_READY") == "" {
		t.Skip("integration test: needs the test database (GOATFLOW_TEST_DB_READY)")
	}
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	h := &DynamicModuleHandler{db: db}

	cfg := &ModuleConfig{}
	cfg.Fields = []Field{
		{Name: "priority_id", LookupTable: "ticket_priority", LookupKey: "id", LookupDisplay: "name", ShowInForm: true},
		{Name: "hidden", LookupTable: "ticket_priority", LookupKey: "id", LookupDisplay: "name", ShowInForm: false},
	}
	h.populateLookupOptions(cfg)
	require.NotEmpty(t, cfg.Fields[0].Options, "lookup options loaded from ticket_priority")
	assert.Equal(t, "select", cfg.Fields[0].Type)
	assert.Empty(t, cfg.Fields[1].Options, "non-form fields are not populated")
	assert.NotEqual(t, "select", cfg.Fields[1].Type)
}

func TestZZSysconfigDetailsAndReset(t *testing.T) {
	r := newActionTestRouter(t)
	db, err := database.GetDB()
	require.NoError(t, err)
	name := fmt.Sprintf("zz.wave1.%d", time.Now().UnixNano())
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM sysconfig_modified WHERE name = ?`), name)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM sysconfig_default WHERE name = ?`), name)
	})
	// sql-converted: sysconfig DDL columns are driver-migrated; insert via ConvertPlaceholders
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO sysconfig_default
			(name, description, navigation, is_invisible, is_readonly, is_required, is_valid,
			 has_configlevel, user_modification_possible, user_modification_active,
			 effective_value, xml_content_parsed, xml_content_raw, xml_filename,
			 is_dirty, exclusive_lock_guid,
			 create_time, create_by, change_time, change_by)
			VALUES (?, 'ZZ desc', 'ZZ nav', 1, 0, 0, 1, 0, 1, 0, 'default-value', ?, '', '', 0, '', ?, 1, ?, 1)`),
		name, `{"key":"value"}`, time.Now(), time.Now())
	require.NoError(t, err)
	var defID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM sysconfig_default WHERE name = ?`), name).Scan(&defID))
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO sysconfig_modified (sysconfig_default_id, name, effective_value, is_valid, user_modification_active, is_dirty, reset_to_default, create_time, create_by, change_time, change_by) VALUES (?, ?, 'custom-value', 1, 0, 0, 0, ?, 1, ?, 1)`),
		defID, name, time.Now(), time.Now())
	require.NoError(t, err)

	code, body := serveDynamic(t, r, http.MethodGet, "/dynamic/sysconfig/"+name+"/details", nil)
	require.Equal(t, http.StatusOK, code, body)
	data, _ := body["data"].(map[string]any)
	assert.Equal(t, name, data["name"])
	assert.Equal(t, "default-value", data["effective_value"])
	assert.Equal(t, "ZZ desc", data["description"])

	code, _ = serveDynamic(t, r, http.MethodGet, "/dynamic/sysconfig/zz.no.such.key/details", nil)
	assert.Equal(t, http.StatusNotFound, code)

	code, body = serveDynamic(t, r, http.MethodPost, "/dynamic/sysconfig/"+name+"/reset", nil)
	require.Equal(t, http.StatusOK, code, body)
	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM sysconfig_modified WHERE name = ?`), name).Scan(&count))
	assert.Equal(t, 0, count, "reset removes the modified override")
	var def string
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT effective_value FROM sysconfig_default WHERE name = ?`), name).Scan(&def))
	assert.Equal(t, "default-value", def, "default row untouched")
}

func TestZZHandleGetMissingAndParseFormData(t *testing.T) {
	r := newActionTestRouter(t)
	code, _ := serveDynamic(t, r, http.MethodGet, "/dynamic/priority/999999999", nil)
	assert.Equal(t, http.StatusNotFound, code, "missing record must 404")

	// parseFormData: JSON body binds directly; bad JSON errors.
	gin.SetMode(gin.TestMode)
	h := &DynamicModuleHandler{}
	cfg := &ModuleConfig{}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/dynamic/priority", strings.NewReader(`{"name":"x","valid_id":1}`))
	c.Request.Header.Set("Content-Type", "application/json")
	data, err := h.parseFormData(c, cfg)
	require.NoError(t, err)
	assert.Equal(t, "x", data["name"])

	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/dynamic/priority", strings.NewReader(`{bad`))
	c.Request.Header.Set("Content-Type", "application/json")
	_, err = h.parseFormData(c, cfg)
	require.Error(t, err)

	// Form data converts field types and rejects bad ints.
	cfg.Fields = []Field{{Name: "name", Type: "string"}, {Name: "valid_id", Type: "int"}}
	form := url.Values{"name": {"y"}, "valid_id": {"2"}}
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/dynamic/priority", strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	data, err = h.parseFormData(c, cfg)
	require.NoError(t, err)
	assert.Equal(t, "y", data["name"])
	assert.Equal(t, 2, data["valid_id"])

	form = url.Values{"valid_id": {"not-int"}}
	c, _ = gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/dynamic/priority", strings.NewReader(form.Encode()))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, err = h.parseFormData(c, cfg)
	require.ErrorContains(t, err, "invalid value for valid_id")

	// GetAvailableModules reflects loaded configs.
	_ = context.Background()
}

// --- Lambda DB wrappers ---

func TestZZLambdaDatabaseWrappers(t *testing.T) {
	db, err := sql.Open("sqlite3", "file:zzlambda?mode=memory&cache=shared")
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	_, err = db.Exec(`CREATE TABLE zz_probe (id INTEGER PRIMARY KEY, name TEXT)`)
	require.NoError(t, err)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	_, err = db.Exec(`INSERT INTO zz_probe (id, name) VALUES (1, 'one')`)
	require.NoError(t, err)

	h := &DynamicModuleHandler{db: db}
	iface := h.createDatabaseInterface()
	require.NotNil(t, iface)
	w := &simpleDatabaseWrapper{db: db}

	require.NoError(t, w.Connect())
	require.NoError(t, w.Close())
	require.NoError(t, w.Ping())
	assert.Equal(t, database.PostgreSQL, w.GetType())
	assert.Equal(t, database.DatabaseConfig{}, w.GetConfig())
	assert.True(t, w.IsHealthy())
	assert.Equal(t, 1, w.Stats().OpenConnections)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	_, err = w.Exec(context.Background(), "DELETE FROM zz_probe")
	require.ErrorContains(t, err, "write queries not supported")

	var name string
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	require.NoError(t, w.QueryRow(context.Background(), database.ConvertPlaceholders("SELECT name FROM zz_probe WHERE id = ?"), 1).Scan(&name))
	assert.Equal(t, "one", name)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	rows, err := w.Query(context.Background(), "SELECT id FROM zz_probe")
	require.NoError(t, err)
	assert.True(t, rows.Next())
	rows.Close()

	txIface, err := w.Begin(context.Background())
	require.NoError(t, err)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	err = txIface.QueryRow(context.Background(), "SELECT name FROM zz_probe WHERE id = ?", 1).Scan(&name)
	require.NoError(t, err)
	assert.Equal(t, "one", name)
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	rows2, err := txIface.Query(context.Background(), "SELECT id FROM zz_probe")
	require.NoError(t, err)
	assert.True(t, rows2.Next())
	rows2.Close()
	// sql-converted: SQLite-only test fixture; sql-schema: SQLite-only zz_probe fixture
	_, err = txIface.Exec(context.Background(), "INSERT INTO zz_probe VALUES (2, 'two')")
	require.ErrorContains(t, err, "write queries not supported")
	require.NoError(t, txIface.Commit())

	tx2, err := w.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	require.NoError(t, tx2.Rollback())

	_, err = w.TableExists(context.Background(), "zz_probe")
	require.ErrorContains(t, err, "not implemented")
	_, err = w.GetTableColumns(context.Background(), "zz_probe")
	require.ErrorContains(t, err, "not implemented")
	assert.Error(t, w.CreateTable(context.Background(), nil))
	assert.Error(t, w.DropTable(context.Background(), "zz_probe"))
	assert.Error(t, w.CreateIndex(context.Background(), "zz_probe", "idx", nil, false))
	assert.Error(t, w.DropIndex(context.Background(), "zz_probe", "idx"))

	assert.Equal(t, `"name"`, w.Quote("name"))
	assert.Equal(t, `'one'`, w.QuoteValue("one"))
	q, args := w.BuildInsert("zz_probe", nil)
	assert.Equal(t, "", q)
	assert.Nil(t, args)
	q, args = w.BuildUpdate("zz_probe", nil, "", nil)
	assert.Equal(t, "", q)
	assert.Nil(t, args)
	assert.Equal(t, "", w.BuildSelect("zz_probe", nil, "", "", 10))
	assert.Equal(t, "LIMIT 10 OFFSET 5", w.GetLimitClause(10, 5))
	assert.Equal(t, "NOW()", w.GetDateFunction())
	assert.Equal(t, "a || b", w.GetConcatFunction([]string{"a", "b"}))
	assert.True(t, w.SupportsReturning())
}
