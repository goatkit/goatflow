package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type recordingPlugin struct {
	name  string
	calls int
}

func (p *recordingPlugin) GKRegister() GKRegistration {
	return GKRegistration{Name: p.name, Version: "1.0.0"}
}
func (p *recordingPlugin) Init(context.Context, HostAPI) error {
	return nil
}
func (p *recordingPlugin) Shutdown(context.Context) error { return nil }
func (p *recordingPlugin) Call(context.Context, string, json.RawMessage) (json.RawMessage, error) {
	p.calls++
	return json.Marshal(map[string]string{"ok": "1"})
}

// persistFailHost fails every DBQuery, so savePluginEnabled cannot find a
// sysconfig_default row and persistence fails.
type persistFailHost struct{ mockHostAPI2 }

type mockHostAPI2 struct{}

func (mockHostAPI2) DBQuery(context.Context, string, ...any) ([]map[string]any, error) {
	return nil, errors.New("db down")
}
func (mockHostAPI2) DBExec(context.Context, string, ...any) (int64, error) { return 0, nil }
func (mockHostAPI2) CacheGet(context.Context, string) ([]byte, bool, error) {
	return nil, false, nil
}
func (mockHostAPI2) CacheSet(context.Context, string, []byte, int) error { return nil }
func (mockHostAPI2) CacheDelete(context.Context, string) error           { return nil }
func (mockHostAPI2) HTTPRequest(context.Context, string, string, map[string]string, []byte) (int, []byte, error) {
	return 200, nil, nil
}
func (mockHostAPI2) SendEmail(context.Context, string, string, string, bool) error { return nil }
func (mockHostAPI2) SendPushNotification(context.Context, []int64, string, string, string) (int, error) {
	return 0, nil
}
func (mockHostAPI2) Log(context.Context, string, string, map[string]any) {}
func (mockHostAPI2) ConfigGet(context.Context, string) (string, error)   { return "", nil }
func (mockHostAPI2) Translate(context.Context, string, ...any) string    { return "" }
func (mockHostAPI2) CallPlugin(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (mockHostAPI2) PublishEvent(context.Context, string, string, string) error { return nil }
func (mockHostAPI2) EntitySoftDelete(context.Context, string, int64, string) error {
	return nil
}
func (mockHostAPI2) EntityRestore(context.Context, string, int64) error { return nil }
func (mockHostAPI2) EntityHardDelete(context.Context, string, int64, string) error {
	return nil
}
func (mockHostAPI2) RecycleBinList(context.Context, string) (json.RawMessage, error) {
	return nil, nil
}
func (mockHostAPI2) SecureConfigGet(context.Context, string) (string, error) { return "", nil }
func (mockHostAPI2) SecureConfigSet(context.Context, string, string) error   { return nil }
func (mockHostAPI2) OrgID(context.Context) int64                             { return 0 }
func (mockHostAPI2) CustomFieldsGet(context.Context, string, int64, []string) (map[string]any, error) {
	return nil, nil
}
func (mockHostAPI2) CustomFieldsSet(context.Context, string, int64, map[string]any) error {
	return nil
}
func (mockHostAPI2) CustomFieldsQuery(context.Context, string, []CustomFieldFilter) ([]int64, error) {
	return nil, nil
}
func (mockHostAPI2) CreateArticleAttachment(context.Context, int64, int64, string, string, []byte) (int64, error) {
	return 0, nil
}
func (mockHostAPI2) ListArticleAttachments(context.Context, int64) ([]ArticleAttachment, error) {
	return nil, nil
}
func (mockHostAPI2) DeleteArticleAttachment(context.Context, int64, int64) error { return nil }
func (mockHostAPI2) ReadArticleAttachment(context.Context, int64, int64) (ArticleAttachment, []byte, error) {
	return ArticleAttachment{}, nil, nil
}
func (mockHostAPI2) RenderMarkdownToPdf(context.Context, string, PdfRenderOptions) ([]byte, error) {
	return nil, nil
}
func (mockHostAPI2) CreateArticle(context.Context, int64, int64, string, string, bool) (int64, error) {
	return 0, nil
}
func (mockHostAPI2) ChangeTicketStatus(context.Context, int64, int64, int64, int64) error {
	return nil
}
func (mockHostAPI2) ListTicketStates(context.Context) ([]TicketStateInfo, error) { return nil, nil }
func (mockHostAPI2) ListTicketViews(context.Context) ([]TicketViewInfo, error)   { return nil, nil }
func (mockHostAPI2) StoreFile(context.Context, string, []byte, map[string]string) error {
	return nil
}
func (mockHostAPI2) GetFile(context.Context, string) ([]byte, map[string]string, error) {
	return nil, nil, nil
}
func (mockHostAPI2) DeleteFile(context.Context, string) error              { return nil }
func (mockHostAPI2) ListFiles(context.Context, string) ([]FileInfo, error) { return nil, nil }
func (mockHostAPI2) GenerateThumbnail(context.Context, []byte, string, int, int) ([]byte, string, error) {
	return nil, "", nil
}

func TestCallDisableBetweenCheckAndDispatchDoesNotExecute(t *testing.T) {
	mgr := NewManager(mockHostAPI2{})
	p := &recordingPlugin{name: "demo"}
	if err := mgr.Register(context.Background(), p); err != nil {
		t.Fatalf("Register: %v", err)
	}
	// The failing host leaves the plugin disabled on load; force it on so
	// the disable below is the only reason the call must not dispatch.
	mgr.mu.Lock()
	mgr.plugins["demo"].enabled = true
	mgr.mu.Unlock()
	// Simulate a disable landing after the initial lookup but before the
	// final re-check: the dispatch must not happen.
	mgr.beforeFinalCheck = func() {
		mgr.mu.Lock()
		mgr.plugins["demo"].enabled = false
		mgr.mu.Unlock()
	}
	_, err := mgr.Call(context.Background(), "demo", "fn", nil)
	if err == nil {
		t.Fatal("Call after disable: want error")
	}
	var disabled *PluginDisabledError
	if !errors.As(err, &disabled) {
		t.Fatalf("err = %v, want PluginDisabledError", err)
	}
	if p.calls != 0 {
		t.Errorf("plugin dispatched %d times, want 0", p.calls)
	}
}

func TestReplacePluginPreservesAppMode(t *testing.T) {
	mgr := NewManager(mockHostAPI2{})
	old := &recordingPlugin{name: "demo"}
	if err := mgr.Register(context.Background(), old); err != nil {
		t.Fatalf("Register: %v", err)
	}
	mgr.mu.Lock()
	mgr.plugins["demo"].enabled = true
	mgr.plugins["demo"].appMode = true
	mgr.mu.Unlock()

	if err := mgr.ReplacePlugin(context.Background(), "demo", &recordingPlugin{name: "demo"}); err != nil {
		t.Fatalf("ReplacePlugin: %v", err)
	}
	mgr.mu.RLock()
	got := mgr.plugins["demo"].appMode
	mgr.mu.RUnlock()
	if !got {
		t.Error("appMode lost on hot reload")
	}
}

func TestEnableDisablePersistenceFailureSurfaces(t *testing.T) {
	mgr := NewManager(mockHostAPI2{})
	if err := mgr.Register(context.Background(), &recordingPlugin{name: "demo"}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	mgr.mu.Lock()
	mgr.plugins["demo"].enabled = true
	mgr.mu.Unlock()
	if err := mgr.Disable("demo"); err == nil {
		t.Fatal("Disable with failing persistence: want error")
	}
	// In-memory state still flips (a broken DB must not take the plugin
	// offline), but the caller learns the switch did not persist.
	if mgr.IsEnabled("demo") {
		t.Error("in-memory state should flip even when persistence fails")
	}
	if err := mgr.Enable("demo"); err == nil {
		t.Fatal("Enable with failing persistence: want error")
	}
	if !mgr.IsEnabled("demo") {
		t.Error("in-memory state should flip even when persistence fails")
	}
}
