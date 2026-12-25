package example

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/goatkit/goatflow/internal/platform/plugin"
)

// mockHostAPI for testing
type mockHostAPI struct {
	logs []string
}

func (m *mockHostAPI) DBQuery(ctx context.Context, query string, args ...any) ([]map[string]any, error) {
	return nil, nil
}
func (m *mockHostAPI) DBExec(ctx context.Context, query string, args ...any) (int64, error) {
	return 0, nil
}
func (m *mockHostAPI) CacheGet(ctx context.Context, key string) ([]byte, bool, error) {
	return nil, false, nil
}
func (m *mockHostAPI) CacheSet(ctx context.Context, key string, value []byte, ttlSeconds int) error {
	return nil
}
func (m *mockHostAPI) CacheDelete(ctx context.Context, key string) error { return nil }
func (m *mockHostAPI) HTTPRequest(ctx context.Context, method, url string, headers map[string]string, body []byte) (int, []byte, error) {
	return 200, nil, nil
}
func (m *mockHostAPI) SendEmail(ctx context.Context, to, subject, body string, html bool) error {
	return nil
}
func (m *mockHostAPI) SendPushNotification(ctx context.Context, userIDs []int64, title, body, url string) (int, error) {
	return 0, nil
}
func (m *mockHostAPI) Log(ctx context.Context, level, message string, fields map[string]any) {
	m.logs = append(m.logs, message)
}
func (m *mockHostAPI) ConfigGet(ctx context.Context, key string) (string, error) { return "", nil }

// Translate mirrors ProdHostAPI for a key with no loaded translation: it echoes the key.
func (m *mockHostAPI) Translate(ctx context.Context, key string, args ...any) string {
	return key
}
func (m *mockHostAPI) CallPlugin(ctx context.Context, pluginName, function string, args json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func (m *mockHostAPI) PublishEvent(ctx context.Context, channel string, eventType string, data string) error {
	return nil
}

func (m *mockHostAPI) EntitySoftDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (m *mockHostAPI) EntityRestore(ctx context.Context, entityType string, entityID int64) error {
	return nil
}

func (m *mockHostAPI) EntityHardDelete(ctx context.Context, entityType string, entityID int64, reason string) error {
	return nil
}

func (m *mockHostAPI) RecycleBinList(ctx context.Context, entityType string) (json.RawMessage, error) {
	return nil, nil
}

func (m *mockHostAPI) SecureConfigGet(ctx context.Context, key string) (string, error) {
	return "", nil
}

func (m *mockHostAPI) SecureConfigSet(ctx context.Context, key string, value string) error {
	return nil
}

func (m *mockHostAPI) OrgID(ctx context.Context) int64 {
	return 0
}

func (m *mockHostAPI) CustomFieldsGet(ctx context.Context, entityType string, objectID int64, fields []string) (map[string]any, error) {
	return nil, nil
}

func (m *mockHostAPI) CustomFieldsSet(ctx context.Context, entityType string, objectID int64, values map[string]any) error {
	return nil
}

func (m *mockHostAPI) CustomFieldsQuery(ctx context.Context, entityType string, filters []plugin.CustomFieldFilter) ([]int64, error) {
	return nil, nil
}

func TestHelloPlugin(t *testing.T) {
	ctx := context.Background()
	host := &mockHostAPI{}

	p := NewHelloPlugin()

	t.Run("GKRegister", func(t *testing.T) {
		reg := p.GKRegister()

		if reg.Name != "hello" {
			t.Errorf("expected name 'hello', got %s", reg.Name)
		}
		if reg.Version != "1.0.0" {
			t.Errorf("expected version '1.0.0', got %s", reg.Version)
		}
		if len(reg.Routes) == 0 {
			t.Error("expected at least one route")
		}
	})

	t.Run("Init", func(t *testing.T) {
		err := p.Init(ctx, host)
		if err != nil {
			t.Errorf("Init failed: %v", err)
		}
	})

	t.Run("Call_hello", func(t *testing.T) {
		args, _ := json.Marshal(map[string]string{"name": "TestUser"})
		result, err := p.Call(ctx, "hello", args)
		if err != nil {
			t.Fatalf("Call failed: %v", err)
		}

		var response map[string]any
		if err := json.Unmarshal(result, &response); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		msg, ok := response["message"].(string)
		if !ok {
			t.Fatal("response should have 'message'")
		}
		if msg != "Hello, TestUser!" {
			t.Errorf("untranslated greeting should fall back to English, got %q", msg)
		}
	})

	t.Run("Call_hello_default_name", func(t *testing.T) {
		// Call without name arg
		result, err := p.Call(ctx, "hello", nil)
		if err != nil {
			t.Fatalf("Call failed: %v", err)
		}

		var response map[string]any
		json.Unmarshal(result, &response)

		msg := response["message"].(string)
		// Should use default name
		if msg != "Hello, World!" {
			t.Errorf("expected default-name greeting, got %q", msg)
		}
	})

	t.Run("Call_stats", func(t *testing.T) {
		result, err := p.Call(ctx, "stats", nil)
		if err != nil {
			t.Fatalf("Call failed: %v", err)
		}

		var response map[string]any
		if err := json.Unmarshal(result, &response); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		// Check for expected stats fields
		if _, ok := response["call_count"]; !ok {
			t.Error("expected 'call_count' in stats")
		}
	})

	t.Run("Call_widget", func(t *testing.T) {
		result, err := p.Call(ctx, "widget", nil)
		if err != nil {
			t.Fatalf("Call failed: %v", err)
		}

		var response map[string]string
		if err := json.Unmarshal(result, &response); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		html, ok := response["html"]
		if !ok {
			t.Error("expected 'html' in widget response")
		}
		if html == "" {
			t.Error("html should not be empty")
		}
	})

	t.Run("Call_scheduled_hello", func(t *testing.T) {
		result, err := p.Call(ctx, "scheduled_hello", nil)
		if err != nil {
			t.Fatalf("Call failed: %v", err)
		}

		var response map[string]bool
		if err := json.Unmarshal(result, &response); err != nil {
			t.Fatalf("Failed to parse response: %v", err)
		}

		if !response["ok"] {
			t.Error("expected ok=true in response")
		}
	})

	t.Run("Call_unknown_function", func(t *testing.T) {
		_, err := p.Call(ctx, "nonexistent", nil)
		if err == nil {
			t.Error("expected error for unknown function")
		}
	})

	t.Run("Call_hello_invalid_args", func(t *testing.T) {
		if _, err := p.Call(ctx, "hello", json.RawMessage(`{"name":`)); err == nil {
			t.Error("expected error for malformed hello args")
		}
	})

	t.Run("Shutdown", func(t *testing.T) {
		err := p.Shutdown(ctx)
		if err != nil {
			t.Errorf("Shutdown failed: %v", err)
		}
	})
}

func TestHelloPluginRoutes(t *testing.T) {
	p := NewHelloPlugin()
	reg := p.GKRegister()

	// Check routes are defined correctly
	routePaths := make(map[string]bool)
	for _, r := range reg.Routes {
		routePaths[r.Path] = true
	}

	if !routePaths["/api/plugins/hello"] {
		t.Error("expected /api/plugins/hello route")
	}
	if !routePaths["/api/plugins/hello/stats"] {
		t.Error("expected /api/plugins/hello/stats route")
	}
}

func TestHelloPluginMenuItems(t *testing.T) {
	p := NewHelloPlugin()
	reg := p.GKRegister()

	if len(reg.MenuItems) == 0 {
		t.Error("expected at least one menu item")
	}

	found := false
	for _, mi := range reg.MenuItems {
		if mi.ID == "hello-menu" {
			found = true
			if mi.Location != "admin" {
				t.Errorf("expected admin location, got %s", mi.Location)
			}
		}
	}
	if !found {
		t.Error("expected hello-menu menu item")
	}
}

// File storage stubs
func (m *mockHostAPI) CreateArticleAttachment(ctx context.Context, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) RenderMarkdownToPdf(ctx context.Context, markdown string, options plugin.PdfRenderOptions) ([]byte, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) CreateArticle(ctx context.Context, ticketID, createdBy int64, subject, body string, visibleToCustomer bool) (int64, error) {
	return 0, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) ChangeTicketStatus(ctx context.Context, ticketID, stateID, userID int64, untilTime int64) error {
	return fmt.Errorf("not implemented")
}
func (m *mockHostAPI) ListTicketStates(ctx context.Context) ([]plugin.TicketStateInfo, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) ListTicketViews(ctx context.Context) ([]plugin.TicketViewInfo, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *mockHostAPI) ListArticleAttachments(ctx context.Context, articleID int64) ([]plugin.ArticleAttachment, error) {
	return nil, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) DeleteArticleAttachment(ctx context.Context, articleID, attachmentID int64) error {
	return fmt.Errorf("not implemented")
}

func (m *mockHostAPI) ReadArticleAttachment(ctx context.Context, articleID, fileID int64) (plugin.ArticleAttachment, []byte, error) {
	return plugin.ArticleAttachment{}, nil, fmt.Errorf("not implemented")
}
func (m *mockHostAPI) StoreFile(ctx context.Context, key string, data []byte, metadata map[string]string) error {
	return nil
}
func (m *mockHostAPI) GetFile(ctx context.Context, key string) ([]byte, map[string]string, error) {
	return nil, nil, nil
}
func (m *mockHostAPI) DeleteFile(ctx context.Context, key string) error { return nil }
func (m *mockHostAPI) ListFiles(ctx context.Context, prefix string) ([]plugin.FileInfo, error) {
	return nil, nil
}

func (m *mockHostAPI) GenerateThumbnail(_ context.Context, _ []byte, _ string, _, _ int) ([]byte, string, error) {
	return nil, "", fmt.Errorf("not implemented")
}
