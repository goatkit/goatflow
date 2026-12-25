package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginmgr "github.com/goatkit/goatflow/internal/platform/plugin"
	pkgplugin "github.com/goatkit/goatflow/pkg/plugin"
)

// pluginTaskTestHost is a benign in-process plugin.HostAPI. DBQuery returns
// no rows except for the sysconfig_default id lookup that
// Manager.savePluginSwitch performs, mirroring manager_test.go's mockHostAPI.
// With no sysconfig rows, Manager.Register leaves the plugin enabled.
type pluginTaskTestHost struct{}

func (h *pluginTaskTestHost) DBQuery(_ context.Context, query string, _ ...any) ([]map[string]any, error) {
	if strings.Contains(query, "SELECT id FROM sysconfig_default") {
		return []map[string]any{{"id": int64(1)}}, nil
	}
	return nil, nil
}
func (h *pluginTaskTestHost) DBExec(context.Context, string, ...any) (int64, error) { return 0, nil }
func (h *pluginTaskTestHost) CacheGet(context.Context, string) ([]byte, bool, error) {
	return nil, false, nil
}
func (h *pluginTaskTestHost) CacheSet(context.Context, string, []byte, int) error { return nil }
func (h *pluginTaskTestHost) CacheDelete(context.Context, string) error           { return nil }
func (h *pluginTaskTestHost) HTTPRequest(context.Context, string, string, map[string]string, []byte) (int, []byte, error) {
	return 200, nil, nil
}
func (h *pluginTaskTestHost) SendEmail(context.Context, string, string, string, bool) error {
	return nil
}
func (h *pluginTaskTestHost) SendPushNotification(context.Context, []int64, string, string, string) (int, error) {
	return 0, nil
}
func (h *pluginTaskTestHost) Log(context.Context, string, string, map[string]any) {}
func (h *pluginTaskTestHost) ConfigGet(context.Context, string) (string, error)   { return "", nil }
func (h *pluginTaskTestHost) Translate(context.Context, string, ...any) string    { return "" }
func (h *pluginTaskTestHost) CallPlugin(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) PublishEvent(context.Context, string, string, string) error { return nil }
func (h *pluginTaskTestHost) EntitySoftDelete(context.Context, string, int64, string) error {
	return nil
}
func (h *pluginTaskTestHost) EntityRestore(context.Context, string, int64) error { return nil }
func (h *pluginTaskTestHost) EntityHardDelete(context.Context, string, int64, string) error {
	return nil
}
func (h *pluginTaskTestHost) RecycleBinList(context.Context, string) (json.RawMessage, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) SecureConfigGet(context.Context, string) (string, error) { return "", nil }
func (h *pluginTaskTestHost) SecureConfigSet(context.Context, string, string) error   { return nil }
func (h *pluginTaskTestHost) OrgID(context.Context) int64                             { return 0 }
func (h *pluginTaskTestHost) CustomFieldsGet(context.Context, string, int64, []string) (map[string]any, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) CustomFieldsSet(context.Context, string, int64, map[string]any) error {
	return nil
}
func (h *pluginTaskTestHost) CustomFieldsQuery(context.Context, string, []pluginmgr.CustomFieldFilter) ([]int64, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) StoreFile(context.Context, string, []byte, map[string]string) error {
	return nil
}
func (h *pluginTaskTestHost) GetFile(context.Context, string) ([]byte, map[string]string, error) {
	return nil, nil, nil
}
func (h *pluginTaskTestHost) DeleteFile(context.Context, string) error { return nil }
func (h *pluginTaskTestHost) ListFiles(context.Context, string) ([]pluginmgr.FileInfo, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) GenerateThumbnail(context.Context, []byte, string, int, int) ([]byte, string, error) {
	return nil, "", nil
}
func (h *pluginTaskTestHost) CreateArticleAttachment(context.Context, int64, int64, string, string, []byte) (int64, error) {
	return 0, nil
}
func (h *pluginTaskTestHost) ListArticleAttachments(context.Context, int64) ([]pluginmgr.ArticleAttachment, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) ReadArticleAttachment(context.Context, int64, int64) (pluginmgr.ArticleAttachment, []byte, error) {
	return pluginmgr.ArticleAttachment{}, nil, nil
}
func (h *pluginTaskTestHost) DeleteArticleAttachment(context.Context, int64, int64) error { return nil }
func (h *pluginTaskTestHost) CreateArticle(context.Context, int64, int64, string, string, bool) (int64, error) {
	return 0, nil
}
func (h *pluginTaskTestHost) ChangeTicketStatus(context.Context, int64, int64, int64, int64) error {
	return nil
}
func (h *pluginTaskTestHost) ListTicketStates(context.Context) ([]pluginmgr.TicketStateInfo, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) ListTicketViews(context.Context) ([]pluginmgr.TicketViewInfo, error) {
	return nil, nil
}
func (h *pluginTaskTestHost) RenderMarkdownToPdf(context.Context, string, pluginmgr.PdfRenderOptions) ([]byte, error) {
	return nil, nil
}

// fakeSetupTaskPlugin is an in-process plugin.Plugin advertising two setup
// tasks. Call echoes the dispatched handler name and the raw args, and
// records every invocation.
type fakeSetupTaskPlugin struct {
	mu        sync.Mutex
	calls     []string
	callArgs  []json.RawMessage
	initHost  pluginmgr.HostAPI
	initiated bool
}

func (p *fakeSetupTaskPlugin) GKRegister() pluginmgr.GKRegistration {
	return pluginmgr.GKRegistration{
		Name:    "fake-setup-plugin",
		Version: "1.2.3",
		SetupTasks: []pkgplugin.SetupTaskSpec{
			{ID: "provision_widget", Title: "Provision widget", Description: "Create the widget.", Icon: "fa-cube", Handler: "handleProvisionWidget", Category: "widgets"},
			{ID: "configure_widget", Title: "Configure widget", Description: "Tune the widget.", Icon: "fa-sliders", Handler: "handleConfigureWidget", Category: "widgets"},
		},
	}
}

func (p *fakeSetupTaskPlugin) Init(_ context.Context, host pluginmgr.HostAPI) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.initHost = host
	p.initiated = true
	return nil
}

func (p *fakeSetupTaskPlugin) Call(_ context.Context, fn string, args json.RawMessage) (json.RawMessage, error) {
	p.mu.Lock()
	p.calls = append(p.calls, fn)
	p.callArgs = append(p.callArgs, args)
	p.mu.Unlock()
	return json.Marshal(map[string]any{"handler": fn, "args": json.RawMessage(args)})
}

func (p *fakeSetupTaskPlugin) Shutdown(context.Context) error { return nil }

func (p *fakeSetupTaskPlugin) callLog() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...)
}

func newPluginTaskService(t *testing.T) (*SetupAssistantService, *pluginmgr.Manager, *fakeSetupTaskPlugin) {
	t.Helper()
	mgr := pluginmgr.NewManager(&pluginTaskTestHost{})
	fake := &fakeSetupTaskPlugin{}
	require.NoError(t, mgr.Register(context.Background(), fake))
	require.True(t, fake.initiated, "Register should call Init")
	require.NotNil(t, fake.initHost)
	return NewSetupAssistantService(nil, mgr), mgr, fake
}

func TestPluginTask_GetPluginTasksMapsAllFields(t *testing.T) {
	svc, _, _ := newPluginTaskService(t)

	tasks := svc.GetPluginTasks()
	require.Len(t, tasks, 2)

	assert.Equal(t, PluginSetupTask{
		Plugin: "fake-setup-plugin", ID: "provision_widget", Title: "Provision widget",
		Description: "Create the widget.", Icon: "fa-cube", Category: "widgets", Handler: "handleProvisionWidget",
	}, tasks[0])
	assert.Equal(t, PluginSetupTask{
		Plugin: "fake-setup-plugin", ID: "configure_widget", Title: "Configure widget",
		Description: "Tune the widget.", Icon: "fa-sliders", Category: "widgets", Handler: "handleConfigureWidget",
	}, tasks[1])
}

func TestPluginTask_GetAllTasksCoreFirst(t *testing.T) {
	svc, _, _ := newPluginTaskService(t)

	all := svc.GetAllTasks()
	require.Len(t, all, len(svc.GetCoreTasks())+2)
	for i, core := range svc.GetCoreTasks() {
		assert.Equal(t, core, all[i], "core task %d must precede plugin tasks", i)
	}
	assert.Equal(t, "provision_widget", all[len(all)-2].ID)
	assert.Equal(t, "configure_widget", all[len(all)-1].ID)
	assert.Equal(t, "fake-setup-plugin", all[len(all)-1].Plugin)
}

func TestPluginTask_CallPluginTaskDispatchesHandler(t *testing.T) {
	svc, _, fake := newPluginTaskService(t)

	resp, err := svc.CallPluginTask(context.Background(), "fake-setup-plugin", "configure_widget", []byte(`{"widget":"w1"}`))
	require.NoError(t, err)

	var got struct {
		Handler string          `json:"handler"`
		Args    json.RawMessage `json:"args"`
	}
	require.NoError(t, json.Unmarshal(resp, &got))
	assert.Equal(t, "handleConfigureWidget", got.Handler)
	assert.JSONEq(t, `{"widget":"w1"}`, string(got.Args))
	assert.Equal(t, []string{"handleConfigureWidget"}, fake.callLog())
}

func TestPluginTask_CallPluginTaskErrors(t *testing.T) {
	svc, _, fake := newPluginTaskService(t)

	_, err := svc.CallPluginTask(context.Background(), "no-such-plugin", "provision_widget", []byte(`{}`))
	require.ErrorContains(t, err, `plugin "no-such-plugin" has no setup task "provision_widget"`)

	_, err = svc.CallPluginTask(context.Background(), "fake-setup-plugin", "no-such-task", []byte(`{}`))
	require.ErrorContains(t, err, `plugin "fake-setup-plugin" has no setup task "no-such-task"`)

	assert.Empty(t, fake.callLog(), "failed resolution must not dispatch")

	nilSvc := NewSetupAssistantService(nil, nil)
	_, err = nilSvc.CallPluginTask(context.Background(), "fake-setup-plugin", "provision_widget", []byte(`{}`))
	require.ErrorContains(t, err, "plugin manager unavailable")
}

func TestPluginTask_CallPluginTaskDisabledPlugin(t *testing.T) {
	svc, mgr, fake := newPluginTaskService(t)
	require.NoError(t, mgr.Disable("fake-setup-plugin"))

	_, err := svc.CallPluginTask(context.Background(), "fake-setup-plugin", "provision_widget", []byte(`{}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fake-setup-plugin")
	// Manager.Call refuses disabled plugins before dispatching.
	assert.Empty(t, fake.callLog())

	require.NoError(t, mgr.Enable("fake-setup-plugin"))
	resp, err := svc.CallPluginTask(context.Background(), "fake-setup-plugin", "provision_widget", []byte(`{}`))
	require.NoError(t, err)
	assert.Contains(t, string(resp), `"handleProvisionWidget"`)
	assert.Equal(t, []string{"handleProvisionWidget"}, fake.callLog())
}
