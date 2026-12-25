package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestHostAPIInterface(t *testing.T) {
	// Test that HostAPI interface is correctly defined
	var _ HostAPI = (*testHostAPI)(nil)
}

func TestDefaultHostAPI(t *testing.T) {
	ctx := context.Background()
	host := NewDefaultHostAPI()

	// The default host is unwired: every backed operation must fail
	// loudly instead of silently pretending success.
	t.Run("DBQuery errors", func(t *testing.T) {
		if _, err := host.DBQuery(ctx, "SELECT 1"); err == nil {
			t.Error("expected error from unwired DBQuery")
		}
	})

	t.Run("DBExec errors", func(t *testing.T) {
		if _, err := host.DBExec(ctx, "UPDATE test SET x = 1"); err == nil {
			t.Error("expected error from unwired DBExec")
		}
	})

	t.Run("CacheGet errors", func(t *testing.T) {
		if _, _, err := host.CacheGet(ctx, "key"); err == nil {
			t.Error("expected error from unwired CacheGet")
		}
	})

	t.Run("CacheSet errors", func(t *testing.T) {
		if err := host.CacheSet(ctx, "key", []byte("value"), 60); err == nil {
			t.Error("expected error from unwired CacheSet")
		}
	})

	t.Run("CacheDelete errors", func(t *testing.T) {
		if err := host.CacheDelete(ctx, "key"); err == nil {
			t.Error("expected error from unwired CacheDelete")
		}
	})

	t.Run("HTTPRequest errors", func(t *testing.T) {
		if _, _, err := host.HTTPRequest(ctx, "GET", "http://example.com", nil, nil); err == nil {
			t.Error("expected error from unwired HTTPRequest")
		}
	})

	t.Run("SendEmail errors", func(t *testing.T) {
		if err := host.SendEmail(ctx, "to@test.com", "subject", "body", false); err == nil {
			t.Error("expected error from unwired SendEmail")
		}
	})

	t.Run("CustomFields error", func(t *testing.T) {
		if _, err := host.CustomFieldsGet(ctx, "Ticket", 1, nil); err == nil {
			t.Error("expected error from unwired CustomFieldsGet")
		}
		if err := host.CustomFieldsSet(ctx, "Ticket", 1, nil); err == nil {
			t.Error("expected error from unwired CustomFieldsSet")
		}
		if _, err := host.CustomFieldsQuery(ctx, "Ticket", nil); err == nil {
			t.Error("expected error from unwired CustomFieldsQuery")
		}
	})

	t.Run("Log does nothing", func(t *testing.T) {
		// Should not panic
		host.Log(ctx, "info", "test message", nil)
	})

	t.Run("ConfigGet errors", func(t *testing.T) {
		if _, err := host.ConfigGet(ctx, "key"); err == nil {
			t.Error("expected error from unwired ConfigGet")
		}
	})

	t.Run("Translate returns empty", func(t *testing.T) {
		result := host.Translate(ctx, "hello.world")
		if result != "" {
			t.Errorf("expected empty, got %s", result)
		}
	})

	t.Run("CallPlugin returns error", func(t *testing.T) {
		_, err := host.CallPlugin(ctx, "plugin", "func", nil)
		if err == nil {
			t.Error("expected error from default CallPlugin")
		}
	})
}

// testHostAPI is a complete implementation for testing
type testHostAPI struct {
	queries     []string
	execs       []string
	cacheStore  map[string][]byte
	logs        []string
	configStore map[string]string
}

func newTestHostAPI() *testHostAPI {
	return &testHostAPI{
		cacheStore:  make(map[string][]byte),
		configStore: make(map[string]string),
	}
}

func (h *testHostAPI) DBQuery(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	h.queries = append(h.queries, query)
	return []map[string]any{{"id": 1, "name": "test"}}, nil
}

func (h *testHostAPI) DBExec(ctx context.Context, query string, args ...any) (int64, error) {
	h.execs = append(h.execs, query)
	return 1, nil
}

func (h *testHostAPI) CacheGet(ctx context.Context, key string) ([]byte, bool, error) {
	v, ok := h.cacheStore[key]
	return v, ok, nil
}

func (h *testHostAPI) CacheSet(ctx context.Context, key string, value []byte, ttlSeconds int) error {
	h.cacheStore[key] = value
	return nil
}

func (h *testHostAPI) CacheDelete(ctx context.Context, key string) error {
	delete(h.cacheStore, key)
	return nil
}

func (h *testHostAPI) HTTPRequest(ctx context.Context, method, url string, headers map[string]string, body []byte) (int, []byte, error) {
	return 200, []byte(`{"status": "ok"}`), nil
}

func (h *testHostAPI) SendEmail(ctx context.Context, to, subject, body string, html bool) error {
	return nil
}
func (h *testHostAPI) SendPushNotification(ctx context.Context, userIDs []int64, title, body, url string) (int, error) {
	return 0, nil
}

func (h *testHostAPI) Log(ctx context.Context, level, message string, fields map[string]any) {
	h.logs = append(h.logs, message)
}

func (h *testHostAPI) ConfigGet(ctx context.Context, key string) (string, error) {
	return h.configStore[key], nil
}

func (h *testHostAPI) Translate(ctx context.Context, key string, args ...any) string {
	return key
}

func (h *testHostAPI) CallPlugin(ctx context.Context, pluginName, function string, args json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(map[string]string{"called": pluginName + "." + function})
}

func (h *testHostAPI) PublishEvent(ctx context.Context, channel string, eventType string, data string) error {
	return nil
}

func (h *testHostAPI) EntitySoftDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (h *testHostAPI) EntityRestore(ctx context.Context, entityType string, entityID int64) error {
	return nil
}

func (h *testHostAPI) EntityHardDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (h *testHostAPI) RecycleBinList(ctx context.Context, entityType string) (json.RawMessage, error) {
	return nil, nil
}

func (h *testHostAPI) SecureConfigGet(ctx context.Context, key string) (string, error) {
	return "", nil
}

func (h *testHostAPI) SecureConfigSet(ctx context.Context, key string, value string) error {
	return nil
}

func (h *testHostAPI) OrgID(ctx context.Context) int64 {
	return 0
}

func (h *testHostAPI) CustomFieldsGet(ctx context.Context, entityType string, objectID int64, fields []string) (map[string]any, error) {
	return nil, nil
}

func (h *testHostAPI) CustomFieldsSet(ctx context.Context, entityType string, objectID int64, values map[string]any) error {
	return nil
}

func (h *testHostAPI) CustomFieldsQuery(ctx context.Context, entityType string, filters []CustomFieldFilter) ([]int64, error) {
	return nil, nil
}

func TestHostAPIUsage(t *testing.T) {
	ctx := context.Background()
	host := newTestHostAPI()

	t.Run("DBQuery", func(t *testing.T) {
		results, err := host.DBQuery(ctx, "SELECT * FROM test")
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if len(results) == 0 {
			t.Error("expected results")
		}
		if len(host.queries) != 1 {
			t.Errorf("expected 1 query, got %d", len(host.queries))
		}
	})

	t.Run("DBExec", func(t *testing.T) {
		affected, err := host.DBExec(ctx, "UPDATE test SET name = ?", "new")
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if affected != 1 {
			t.Errorf("expected 1 affected, got %d", affected)
		}
	})

	t.Run("Cache", func(t *testing.T) {
		// Set
		err := host.CacheSet(ctx, "key1", []byte("value1"), 60)
		if err != nil {
			t.Errorf("CacheSet failed: %v", err)
		}

		// Get
		val, found, err := host.CacheGet(ctx, "key1")
		if err != nil {
			t.Errorf("CacheGet failed: %v", err)
		}
		if !found {
			t.Error("expected to find cached value")
		}
		if string(val) != "value1" {
			t.Errorf("expected value1, got %s", string(val))
		}

		// Delete
		err = host.CacheDelete(ctx, "key1")
		if err != nil {
			t.Errorf("CacheDelete failed: %v", err)
		}

		// Verify deleted
		_, found, _ = host.CacheGet(ctx, "key1")
		if found {
			t.Error("expected value to be deleted")
		}
	})

	t.Run("HTTPRequest", func(t *testing.T) {
		status, body, err := host.HTTPRequest(ctx, "GET", "https://example.com", nil, nil)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if status != 200 {
			t.Errorf("expected 200, got %d", status)
		}
		if len(body) == 0 {
			t.Error("expected body")
		}
	})

	t.Run("Log", func(t *testing.T) {
		host.Log(ctx, "info", "test message", nil)
		if len(host.logs) != 1 {
			t.Errorf("expected 1 log, got %d", len(host.logs))
		}
	})

	t.Run("CallPlugin", func(t *testing.T) {
		result, err := host.CallPlugin(ctx, "other", "func", nil)
		if err != nil {
			t.Errorf("unexpected error: %v", err)
		}
		if result == nil {
			t.Error("expected result")
		}
	})
}

func TestPluginContextKey(t *testing.T) {
	// Test that context keys are defined and usable
	ctx := context.Background()

	// Set and retrieve caller
	ctx = context.WithValue(ctx, PluginCallerKey, "test-plugin")
	if v := ctx.Value(PluginCallerKey); v != "test-plugin" {
		t.Error("PluginCallerKey context should work")
	}

	// Set and retrieve language
	ctx = context.WithValue(ctx, PluginLanguageKey, "en")
	if v := ctx.Value(PluginLanguageKey); v != "en" {
		t.Error("PluginLanguageKey context should work")
	}
}

func TestGKRegistration(t *testing.T) {
	reg := GKRegistration{
		Name:        "test-plugin",
		Version:     "1.0.0",
		Description: "Test plugin",
		Author:      "Test Author",
		License:     "MIT",
		Routes: []RouteSpec{
			{Method: "GET", Path: "/api/test", Handler: "test"},
		},
		MenuItems: []MenuItemSpec{
			{ID: "test-menu", Label: "Test", Location: "admin"},
		},
		Widgets: []WidgetSpec{
			{ID: "test-widget", Title: "Test Widget", Location: "admin_home"},
		},
		Jobs: []JobSpec{
			{ID: "test-job", Schedule: "0 * * * *", Handler: "job"},
		},
	}

	if reg.Name != "test-plugin" {
		t.Errorf("expected test-plugin, got %s", reg.Name)
	}
	if len(reg.Routes) != 1 {
		t.Errorf("expected 1 route, got %d", len(reg.Routes))
	}
	if len(reg.MenuItems) != 1 {
		t.Errorf("expected 1 menu item, got %d", len(reg.MenuItems))
	}
	if len(reg.Widgets) != 1 {
		t.Errorf("expected 1 widget, got %d", len(reg.Widgets))
	}
	if len(reg.Jobs) != 1 {
		t.Errorf("expected 1 job, got %d", len(reg.Jobs))
	}
}

func TestRouteSpec(t *testing.T) {
	route := RouteSpec{
		Method:      "POST",
		Path:        "/api/v1/test",
		Handler:     "handle_test",
		Middleware:  []string{"auth", "admin"},
		Description: "Test route",
	}

	if route.Method != "POST" {
		t.Error("method mismatch")
	}
	if len(route.Middleware) != 2 {
		t.Error("middleware count mismatch")
	}
}

func TestWidgetSpec(t *testing.T) {
	widget := WidgetSpec{
		ID:          "stats-widget",
		Title:       "Statistics",
		Description: "Shows stats",
		Handler:     "render_stats",
		Location:    "agent_home",
		Size:        "medium",
	}

	if widget.ID != "stats-widget" {
		t.Error("id mismatch")
	}
	if widget.Size != "medium" {
		t.Error("size mismatch")
	}
}

func TestJobSpecStruct(t *testing.T) {
	job := JobSpec{
		ID:          "cleanup",
		Schedule:    "0 0 * * *",
		Handler:     "run_cleanup",
		Description: "Daily cleanup",
		Enabled:     true,
		Timeout:     "5m",
	}

	if job.ID != "cleanup" {
		t.Error("id mismatch")
	}
	if !job.Enabled {
		t.Error("should be enabled")
	}
}

// File storage stubs
func (m *testHostAPI) CreateArticleAttachment(ctx context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *testHostAPI) RenderMarkdownToPdf(ctx context.Context, markdown string, options PdfRenderOptions) ([]byte, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *testHostAPI) CreateArticle(ctx context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *testHostAPI) ChangeTicketStatus(ctx context.Context, ticketID, stateID, userID int64, untilTime int64) error {
	return fmt.Errorf("not implemented")
}
func (m *testHostAPI) ListTicketStates(ctx context.Context) ([]TicketStateInfo, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *testHostAPI) ListTicketViews(ctx context.Context) ([]TicketViewInfo, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *testHostAPI) ListArticleAttachments(ctx context.Context, articleID int64) ([]ArticleAttachment, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *testHostAPI) DeleteArticleAttachment(ctx context.Context, articleID, attachmentID int64) error {
	return fmt.Errorf("not implemented")
}

func (m *testHostAPI) ReadArticleAttachment(ctx context.Context, articleID, fileID int64) (ArticleAttachment, []byte, error) {
	return ArticleAttachment{}, nil, fmt.Errorf("not implemented")
}
func (m *testHostAPI) StoreFile(ctx context.Context, key string, data []byte, metadata map[string]string) error {
	return nil
}
func (m *testHostAPI) GetFile(ctx context.Context, key string) ([]byte, map[string]string, error) {
	return nil, nil, nil
}
func (m *testHostAPI) DeleteFile(ctx context.Context, key string) error { return nil }
func (m *testHostAPI) ListFiles(ctx context.Context, prefix string) ([]FileInfo, error) {
	return nil, nil
}
func (m *testHostAPI) GenerateThumbnail(_ context.Context, _ []byte, _ string, _, _ int) ([]byte, string, error) {
	return nil, "", fmt.Errorf("not implemented")
}
