package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// manifestPlugin is an in-process fake whose manifest is fully specified by
// the test, so aggregation (routes/menus/widgets/jobs/landing) is exercised
// without any subprocess.
type manifestPlugin struct {
	reg    GKRegistration
	calls  int
	initFn func() error
}

func (p *manifestPlugin) GKRegister() GKRegistration { return p.reg }
func (p *manifestPlugin) Init(context.Context, HostAPI) error {
	if p.initFn != nil {
		return p.initFn()
	}
	return nil
}
func (p *manifestPlugin) Call(_ context.Context, _ string, _ json.RawMessage) (json.RawMessage, error) {
	p.calls++
	return json.Marshal(map[string]string{"ok": "1"})
}
func (p *manifestPlugin) Shutdown(context.Context) error { return nil }

func newManifestManager(t *testing.T) *Manager {
	t.Helper()
	return NewManager(mockHostAPI2{})
}

func registerManifest(t *testing.T, m *Manager, reg GKRegistration) *manifestPlugin {
	t.Helper()
	p := &manifestPlugin{reg: reg}
	require.NoError(t, m.Register(context.Background(), p))
	return p
}

func TestManagerRegisterDuplicateAndInitFailureCleanup(t *testing.T) {
	m := newManifestManager(t)
	registerManifest(t, m, GKRegistration{Name: "dup", Version: "1.0.0"})

	err := m.Register(context.Background(), &manifestPlugin{reg: GKRegistration{Name: "dup", Version: "2.0.0"}})
	assert.ErrorContains(t, err, "already registered")

	// A plugin whose Init fails must not be left half-registered: no map
	// entry and no sandbox behind it.
	bad := &manifestPlugin{
		reg:    GKRegistration{Name: "bad-init", Version: "1.0.0"},
		initFn: func() error { return errors.New("boom") },
	}
	err = m.Register(context.Background(), bad)
	assert.ErrorContains(t, err, "init failed")
	assert.False(t, m.IsRegistered("bad-init"))
	m.mu.RLock()
	_, sandboxLeft := m.sandboxes["bad-init"]
	m.mu.RUnlock()
	assert.False(t, sandboxLeft, "failed Init must drop the sandbox")
}

func TestManagerCallUnknownAndDisabledDoNotDispatch(t *testing.T) {
	m := newManifestManager(t)
	p := registerManifest(t, m, GKRegistration{Name: "gated", Version: "1.0.0"})

	_, err := m.Call(context.Background(), "ghost", "fn", nil)
	var notFound *PluginNotFoundError
	assert.ErrorAs(t, err, &notFound)
	assert.Equal(t, "ghost", notFound.PluginName)

	m.mu.Lock()
	m.plugins["gated"].enabled = false
	m.mu.Unlock()
	_, err = m.Call(context.Background(), "gated", "fn", nil)
	var disabled *PluginDisabledError
	assert.ErrorAs(t, err, &disabled)
	assert.Equal(t, 0, p.calls, "disabled plugin must not be dispatched")

	m.mu.Lock()
	m.plugins["gated"].enabled = true
	m.mu.Unlock()
	out, err := m.Call(context.Background(), "gated", "fn", nil)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"ok":"1"`)
	assert.Equal(t, 1, p.calls)

	_, err = m.CallFrom(context.Background(), "gated", "ghost", "fn", nil)
	var notFound2 *PluginNotFoundError
	assert.ErrorAs(t, err, &notFound2)
	assert.Equal(t, "ghost", notFound2.PluginName)
	assert.Equal(t, "gated", notFound2.CallerPlugin)
}

func TestManagerAggregationOnlyFromEnabledPlugins(t *testing.T) {
	m := newManifestManager(t)
	registerManifest(t, m, GKRegistration{
		Name: "on", Version: "1.0.0",
		Routes:        []RouteSpec{{Path: "/on", Handler: "h"}},
		MenuItems:     []MenuItemSpec{{ID: "on-menu", Location: "main", Order: 2}},
		Widgets:       []WidgetSpec{{ID: "on-widget", Location: "dashboard"}},
		Jobs:          []JobSpec{{ID: "on-job"}},
		HideMenuItems: []string{"dashboard"},
		LandingPage:   "/on",
	})
	off := registerManifest(t, m, GKRegistration{
		Name: "off", Version: "1.0.0",
		Routes:        []RouteSpec{{Path: "/off", Handler: "h"}},
		MenuItems:     []MenuItemSpec{{ID: "off-menu", Location: "main", Order: 1}},
		Widgets:       []WidgetSpec{{ID: "off-widget", Location: "dashboard"}},
		Jobs:          []JobSpec{{ID: "off-job"}},
		HideMenuItems: []string{"tickets"},
		LandingPage:   "/off",
	})
	// mockHostAPI2 errors on every DBQuery, so loadPluginSwitch leaves both
	// plugins disabled; force the intended states explicitly.
	m.mu.Lock()
	m.plugins["on"].enabled = true
	m.plugins["off"].enabled = false
	m.mu.Unlock()

	assert.Len(t, m.List(), 2, "List includes disabled plugins")
	assert.Len(t, m.Routes(), 1)
	assert.Equal(t, "/on", m.Routes()[0].RouteSpec.Path)
	assert.Len(t, m.MenuItems("main"), 1)
	assert.Equal(t, "on-menu", m.MenuItems("main")[0].ID)
	assert.Empty(t, m.MenuItems("elsewhere"), "location filters menu items")
	assert.Len(t, m.Widgets("dashboard"), 1)
	assert.Len(t, m.AllWidgets("dashboard"), 1)
	assert.Len(t, m.Jobs(), 1)
	assert.Equal(t, "on-job", m.Jobs()[0].ID)
	assert.Equal(t, []string{"dashboard"}, m.HiddenMenuItems(), "disabled plugin's hide list must not leak in")
	assert.Equal(t, "/on", m.LandingPage())
	assert.Equal(t, "/on", m.LandingPageFor("on"))
	assert.Equal(t, "", m.LandingPageFor("off"), "disabled plugin has no landing page")
	assert.Equal(t, "", m.LandingPageFor("ghost"))
	assert.Contains(t, m.InstalledPluginNames(), "on")
	assert.NotContains(t, m.InstalledPluginNames(), "off")

	_, ok := m.Get("on")
	assert.True(t, ok)
	_, ok = m.Get("ghost")
	assert.False(t, ok)
	_, ok = m.Lookup("off")
	assert.True(t, ok, "Lookup reports registration regardless of enabled state")
	assert.True(t, m.IsEnabled("on"))
	assert.False(t, m.IsEnabled("off"))

	// Unload removes every trace.
	m.Unload("on")
	assert.False(t, m.IsRegistered("on"))
	assert.Empty(t, m.Routes())
	assert.Len(t, m.List(), 1)
	_ = off
}

func TestManagerEnableDisableUnknownAndHostIdentity(t *testing.T) {
	host := mockHostAPI2{}
	m := NewManager(host)
	assert.ErrorContains(t, m.Enable("ghost"), "not found")
	assert.ErrorContains(t, m.Disable("ghost"), "not found")
	assert.Equal(t, HostAPI(host), m.Host(), "Host returns the exact HostAPI given at construction")
	assert.Nil(t, m.PolicyFor("ghost"))
	assert.Empty(t, m.AllPolicies())
	_, ok := m.PluginStats("ghost")
	assert.False(t, ok)
	assert.Empty(t, m.AllPluginStats())
	assert.Nil(t, m.Discovered(), "no lazy loader means no discovered names")
	assert.Nil(t, m.Scheduler())
}

// fakeLazyLoader registers a plugin on demand through the manager.
type fakeLazyLoader struct {
	discovered []string
	manager    *Manager
}

func (f *fakeLazyLoader) EnsureLoaded(ctx context.Context, name string) error {
	if name != "lazy" {
		return errors.New("not discovered")
	}
	if _, ok := f.manager.plugins[name]; ok {
		return nil
	}
	if err := f.manager.Register(ctx, &manifestPlugin{reg: GKRegistration{Name: "lazy", Version: "1.0.0"}}); err != nil {
		return err
	}
	// The failing host leaves the switch off; enable it so the lazy load
	// is observable through Call.
	f.manager.mu.Lock()
	f.manager.plugins[name].enabled = true
	f.manager.mu.Unlock()
	return nil
}
func (f *fakeLazyLoader) Discovered() []string { return f.discovered }
func (f *fakeLazyLoader) Forget(name string) {
	for i, n := range f.discovered {
		if n == name {
			f.discovered = append(f.discovered[:i], f.discovered[i+1:]...)
		}
	}
}

func TestManagerLazyLoadOnCallAndEnsureAllLoaded(t *testing.T) {
	m := newManifestManager(t)
	loader := &fakeLazyLoader{discovered: []string{"lazy", "unknown"}, manager: m}
	m.SetLazyLoader(loader)
	loaded := 0
	m.OnPluginLoaded = func() { loaded++ }

	assert.Equal(t, []string{"lazy", "unknown"}, m.Discovered())
	out, err := m.Call(context.Background(), "lazy", "fn", nil)
	require.NoError(t, err)
	assert.Contains(t, string(out), `"ok":"1"`)
	assert.Equal(t, 1, loaded, "lazy load during Call fires OnPluginLoaded once")
	assert.True(t, m.IsRegistered("lazy"))

	// EnsureAllLoaded loads what is still missing and skips already-loaded.
	assert.Equal(t, 0, m.EnsureAllLoaded(context.Background()), "unknown load failure does not count, already-loaded is skipped")
	m.Forget("unknown")
	assert.Equal(t, []string{"lazy"}, m.Discovered())
	m.Forget("lazy")
	assert.Empty(t, m.Discovered())
}

// --- Sandbox gate decisions ---

func sandboxWithPolicy(t *testing.T, perms ...Permission) *SandboxedHostAPI {
	t.Helper()
	return NewSandboxedHostAPI(mockHostAPI2{}, "probe", ResourcePolicy{
		PluginName:  "probe",
		Status:      "approved",
		Permissions: perms,
	})
}

func TestSandboxConfigKeySensitivePatternsWhenUnscoped(t *testing.T) {
	s := sandboxWithPolicy(t, Permission{Type: "config", Access: "read"})
	assert.True(t, s.isConfigKeyAllowed("feature.flags"))
	assert.False(t, s.isConfigKeyAllowed("db.password"), "sensitive substrings are refused even with an unscoped grant")
	assert.False(t, s.isConfigKeyAllowed("API_SECRET_TOKEN"))
	assert.False(t, s.isConfigKeyAllowed("ldap.url"))
	assert.False(t, s.isConfigKeyAllowed("aws.access_key"))

	// A scoped grant allows only its pattern; the sensitive-pattern check
	// only applies to unscoped grants.
	scoped := sandboxWithPolicy(t, Permission{Type: "config", Access: "read", Scope: []string{"feature.*"}})
	assert.True(t, scoped.isConfigKeyAllowed("feature.flags"))
	assert.False(t, scoped.isConfigKeyAllowed("other.key"))
	assert.False(t, scoped.isConfigKeyAllowed("featurex"), "wildcard match must respect the dot boundary")

	// Blocked status refuses everything.
	blocked := NewSandboxedHostAPI(mockHostAPI2{}, "probe", ResourcePolicy{
		PluginName: "probe", Status: "blocked",
		Permissions: []Permission{{Type: "config", Access: "read"}},
	})
	assert.False(t, blocked.isConfigKeyAllowed("feature.flags"))
}

func TestSandboxEmailRecipientScopeDecisions(t *testing.T) {
	domain := sandboxWithPolicy(t, Permission{Type: "email", Scope: []string{"@example.com"}})
	assert.True(t, domain.isEmailRecipientAllowed("anyone@example.com"))
	assert.True(t, domain.isEmailRecipientAllowed("ANYONE@EXAMPLE.COM"), "domain matching is case-insensitive")
	assert.False(t, domain.isEmailRecipientAllowed("someone@evil-example.com"), "suffix must be the whole domain")
	assert.False(t, domain.isEmailRecipientAllowed("someone@example.com.evil.com"))

	exact := sandboxWithPolicy(t, Permission{Type: "email", Scope: []string{"boss@example.com"}})
	assert.True(t, exact.isEmailRecipientAllowed("boss@example.com"))
	assert.False(t, exact.isEmailRecipientAllowed("other@example.com"))

	open := sandboxWithPolicy(t, Permission{Type: "email"})
	assert.True(t, open.isEmailRecipientAllowed("anyone@anywhere.test"), "unscoped email grant allows any recipient")
}

func TestSandboxPrefixFieldNames(t *testing.T) {
	s := sandboxWithPolicy(t)
	assert.Nil(t, s.prefixFieldNames(nil), "nil means all fields and stays nil")
	assert.Equal(t, []string{fieldPrefix("probe") + "score"}, s.prefixFieldNames([]string{"score"}))
	assert.Equal(t, []string{fieldPrefix("probe") + "score"}, s.prefixFieldNames([]string{fieldPrefix("probe") + "score"}),
		"already-prefixed names are not double-prefixed")
}

// --- Article text sanitization ---

func TestSanitizeArticleTextStripsNonBMP(t *testing.T) {
	assert.Equal(t, "", sanitizeArticleText(""))
	assert.Equal(t, "plain BMP text", sanitizeArticleText("plain BMP text"))
	assert.Equal(t, "Hello  world", sanitizeArticleText("Hello 😀 world"),
		"emoji above U+FFFF must be stripped for utf8mb3 storage; surrounding spaces stay")
	assert.Equal(t, "café €", sanitizeArticleText("café €"), "BMP non-ASCII is preserved")
	assert.Equal(t, "ab", sanitizeArticleText("a🎉b"))
}
