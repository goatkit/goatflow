package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type wave2Plugin struct {
	reg       GKRegistration
	callErr   error
	initErr   error
	shutErr   error
	blockInit bool
	calls     int
	shuts     int
	callTimeout time.Duration
}

func (p *wave2Plugin) GKRegister() GKRegistration { return p.reg }
func (p *wave2Plugin) Init(ctx context.Context, host HostAPI) error {
	if p.blockInit {
		<-ctx.Done()
		return ctx.Err()
	}
	return p.initErr
}
func (p *wave2Plugin) Call(ctx context.Context, fn string, args json.RawMessage) (json.RawMessage, error) {
	p.calls++
	if p.callErr != nil {
		return nil, p.callErr
	}
	return json.RawMessage(`{"ok":true}`), nil
}
func (p *wave2Plugin) Shutdown(ctx context.Context) error { p.shuts++; return p.shutErr }
func (p *wave2Plugin) SetCallTimeout(d time.Duration)    { p.callTimeout = d }

func wave2Insert(t *testing.T, m *Manager, name string, enabled bool, reg GKRegistration) *wave2Plugin {
	t.Helper()
	p := &wave2Plugin{reg: reg}
	m.mu.Lock()
	m.plugins[name] = &registeredPlugin{plugin: p, manifest: reg, enabled: enabled}
	m.mu.Unlock()
	return p
}

func wave2Manager() *Manager {
	// NewManager installs a global deletion hook; that is the production
	// path and harmless across tests.
	return NewManager(&mockInnerHostAPI{})
}

func TestWave2ManagerLookupSemantics(t *testing.T) {
	m := wave2Manager()
	reg := GKRegistration{Name: "on", SkipOrgInjection: true}
	wave2Insert(t, m, "on", true, reg)
	wave2Insert(t, m, "off", false, GKRegistration{Name: "off"})
	if _, ok := m.Get("on"); !ok {
		t.Fatal("Get enabled failed")
	}
	if _, ok := m.Get("off"); ok {
		t.Fatal("Get disabled must fail")
	}
	if _, ok := m.Lookup("off"); !ok {
		t.Fatal("Lookup disabled must succeed")
	}
	if _, ok := m.Lookup("ghost"); ok || m.IsRegistered("ghost") || m.IsEnabled("ghost") {
		t.Fatal("ghost lookups must fail")
	}
	if !m.IsRegistered("off") || !m.IsEnabled("on") || m.IsEnabled("off") {
		t.Fatal("registered/enabled mismatch")
	}
	if !m.SkipsOrgInjection("on") || m.SkipsOrgInjection("off") || m.SkipsOrgInjection("ghost") {
		t.Fatal("SkipsOrgInjection mismatch")
	}
	if m.Host() == nil {
		t.Fatal("Host() nil")
	}
	if len(m.List()) != 2 {
		t.Fatalf("List=%d", len(m.List()))
	}
	if names := m.InstalledPluginNames(); len(names) != 1 || names[0] != "on" {
		t.Fatalf("InstalledPluginNames=%v", names)
	}
}

func TestWave2ManagerAggregationsEnabledOnly(t *testing.T) {
	m := wave2Manager()
	wave2Insert(t, m, "on", true, GKRegistration{
		Name: "on",
		Routes: []RouteSpec{{Method: "GET", Path: "/on"}},
		MenuItems: []MenuItemSpec{
			{ID: "m2", Location: "agent", Order: 2},
			{ID: "m1", Location: "agent", Order: 1},
			{ID: "other", Location: "admin", Order: 0},
		},
		Widgets: []WidgetSpec{{ID: "w1", Location: "agent_home"}},
		Jobs:    []JobSpec{{ID: "j1", Handler: "h"}},
		HideMenuItems: []string{"dashboard"},
		LandingPage:   "/on-home",
	})
	wave2Insert(t, m, "off", false, GKRegistration{
		Name: "off", Routes: []RouteSpec{{Path: "/off"}},
		MenuItems: []MenuItemSpec{{ID: "hidden", Location: "agent"}},
		HideMenuItems: []string{"tickets"}, LandingPage: "/off-home",
	})
	if routes := m.Routes(); len(routes) != 1 || routes[0].PluginName != "on" {
		t.Fatalf("Routes=%+v", routes)
	}
	items := m.MenuItems("agent")
	if len(items) != 2 || items[0].ID != "m1" || items[1].ID != "m2" {
		t.Fatalf("MenuItems order=%+v", items)
	}
	if got := m.MenuItems("admin"); len(got) != 1 || got[0].ID != "other" {
		t.Fatalf("admin MenuItems=%+v", got)
	}
	if w := m.Widgets("agent_home"); len(w) != 1 || w[0].ID != "w1" {
		t.Fatalf("Widgets=%+v", w)
	}
	if j := m.Jobs(); len(j) != 1 || j[0].ID != "j1" {
		t.Fatalf("Jobs=%+v", j)
	}
	if hidden := m.HiddenMenuItems(); len(hidden) != 1 || hidden[0] != "dashboard" {
		t.Fatalf("HiddenMenuItems=%v", hidden)
	}
	if m.LandingPage() != "/on-home" || m.LandingPageFor("on") != "/on-home" {
		t.Fatal("LandingPage mismatch")
	}
	if m.LandingPageFor("off") != "" || m.LandingPageFor("ghost") != "" {
		t.Fatal("LandingPageFor must be empty for disabled/unknown")
	}
	if stats, ok := m.PluginStats("on"); ok || stats != (StatsSnapshot{}) {
		t.Fatalf("PluginStats without sandbox ok=%v %+v", ok, stats)
	}
	if got := m.AllPluginStats(); len(got) != 0 {
		t.Fatalf("AllPluginStats=%v", got)
	}
}

func TestWave2ManagerCallErrors(t *testing.T) {
	m := wave2Manager()
	if _, err := m.Call(context.Background(), "ghost", "fn", nil); err == nil {
		t.Fatal("Call ghost accepted")
	} else {
		var nf *PluginNotFoundError
		if !errors.As(err, &nf) || nf.PluginName != "ghost" {
			t.Fatalf("Call ghost err=%T %v", err, err)
		}
		if nf.Error() != `plugin "ghost" not found` {
			t.Fatalf("not-found text=%q", nf.Error())
		}
	}
	wave2Insert(t, m, "off", false, GKRegistration{Name: "off"})
	if _, err := m.Call(context.Background(), "off", "fn", nil); err == nil {
		t.Fatal("Call disabled accepted")
	} else {
		var de *PluginDisabledError
		if !errors.As(err, &de) || de.Error() != `plugin "off" is disabled` {
			t.Fatalf("disabled err=%T %v", err, err)
		}
	}
	p := wave2Insert(t, m, "on", true, GKRegistration{Name: "on"})
	if out, err := m.Call(context.Background(), "on", "fn", nil); err != nil || string(out) != `{"ok":true}` || p.calls != 1 {
		t.Fatalf("Call on out=%s err=%v calls=%d", out, err, p.calls)
	}
	if _, err := m.CallFrom(context.Background(), "caller", "ghost", "fn", nil); err == nil {
		t.Fatal("CallFrom ghost accepted")
	} else {
		var nf *PluginNotFoundError
		if !errors.As(err, &nf) || nf.CallerPlugin != "caller" {
			t.Fatalf("CallFrom err=%T %v", err, err)
		}
		if !strings.Contains(nf.Error(), `required by "caller" to call "fn"`) {
			t.Fatalf("CallFrom text=%q", nf.Error())
		}
	}
	if _, err := m.CallFrom(context.Background(), "caller", "off", "fn", nil); err == nil {
		t.Fatal("CallFrom disabled accepted")
	}
}

func TestWave2ManagerEnableDisableUnknown(t *testing.T) {
	m := wave2Manager()
	if err := m.Enable("ghost"); err == nil {
		t.Fatal("Enable ghost accepted")
	}
	if err := m.Disable("ghost"); err == nil {
		t.Fatal("Disable ghost accepted")
	}
	// With a lazy loader that fails, Enable reports not found.
	m.SetLazyLoader(&wave2LazyLoader{ensureErr: errors.New("nope")})
	if err := m.Enable("ghost"); err == nil {
		t.Fatal("Enable via failing lazy loader accepted")
	}
}

type wave2LazyLoader struct {
	names     []string
	ensureErr error
	ensured   []string
	forgotten []string
}

func (l *wave2LazyLoader) EnsureLoaded(ctx context.Context, name string) error {
	l.ensured = append(l.ensured, name)
	return l.ensureErr
}
func (l *wave2LazyLoader) Discovered() []string { return l.names }
func (l *wave2LazyLoader) Forget(name string)   { l.forgotten = append(l.forgotten, name) }

func TestWave2ManagerLazyLoaderDelegation(t *testing.T) {
	m := wave2Manager()
	if m.Discovered() != nil || m.EnsureAllLoaded(context.Background()) != 0 {
		t.Fatal("no lazy loader must yield nil/0")
	}
	loader := &wave2LazyLoader{names: []string{"a", "b"}}
	m.SetLazyLoader(loader)
	if got := m.Discovered(); len(got) != 2 || got[0] != "a" {
		t.Fatalf("Discovered=%v", got)
	}
	if n := m.EnsureAllLoaded(context.Background()); n != 2 || len(loader.ensured) != 2 {
		t.Fatalf("EnsureAllLoaded n=%d ensured=%v", n, loader.ensured)
	}
	// Already-registered plugins are skipped.
	wave2Insert(t, m, "a", true, GKRegistration{Name: "a"})
	loader.ensured = nil
	if n := m.EnsureAllLoaded(context.Background()); n != 1 || len(loader.ensured) != 1 || loader.ensured[0] != "b" {
		t.Fatalf("second EnsureAllLoaded n=%d ensured=%v", n, loader.ensured)
	}
	m.Forget("a")
	if len(loader.forgotten) != 1 {
		t.Fatalf("Forget not delegated: %v", loader.forgotten)
	}
	// OnPluginLoaded fires once when something loads.
	fired := 0
	m.OnPluginLoaded = func() { fired++ }
	m.EnsureAllLoaded(context.Background())
	if fired != 1 {
		t.Fatalf("OnPluginLoaded fired %d", fired)
	}
	m.SetScheduler(nil)
	if m.Scheduler() != nil {
		t.Fatal("Scheduler should be nil")
	}
}

func TestWave2InitWithTimeout(t *testing.T) {
	p := &wave2Plugin{reg: GKRegistration{Name: "slow"}, blockInit: true}
	if err := initWithTimeout(context.Background(), p, nil, ResourcePolicy{InitTimeout: "20ms"}); err == nil ||
		!strings.Contains(err.Error(), "init timed out") {
		t.Fatalf("blocking init err=%v", err)
	}
	p2 := &wave2Plugin{reg: GKRegistration{Name: "bad"}, initErr: errors.New("nope")}
	if err := initWithTimeout(context.Background(), p2, nil, ResourcePolicy{}); err == nil || err.Error() != "nope" {
		t.Fatalf("init error err=%v", err)
	}
	if err := initWithTimeout(context.Background(), &wave2Plugin{}, nil, ResourcePolicy{}); err != nil {
		t.Fatalf("quick init err=%v", err)
	}
}

func TestWave2CheckHostVersion(t *testing.T) {
	if err := checkHostVersion(GKRegistration{Name: "p", Version: "1.0.0"}); err != nil {
		t.Fatalf("no MinHostVersion should pass: %v", err)
	}
	if err := checkHostVersion(GKRegistration{Name: "p", Version: "1.0.0", MinHostVersion: "999.0.0"}); err == nil {
		t.Fatal("future MinHostVersion accepted")
	}
}

func TestWave2ReplacePluginGuards(t *testing.T) {
	m := wave2Manager()
	if err := m.ReplacePlugin(context.Background(), "ghost", &wave2Plugin{reg: GKRegistration{Name: "ghost"}}); err == nil {
		t.Fatal("replace ghost accepted")
	}
	wave2Insert(t, m, "old", true, GKRegistration{Name: "old"})
	if err := m.ReplacePlugin(context.Background(), "old", &wave2Plugin{reg: GKRegistration{Name: "other"}}); err == nil {
		t.Fatal("replace with mismatched name accepted")
	}
	if err := m.ReplacePlugin(context.Background(), "old", &wave2Plugin{
		reg: GKRegistration{Name: "old"}, initErr: errors.New("init boom"),
	}); err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatalf("replace init failure err=%v", err)
	}
}

func TestWave2ApplyCallTimeout(t *testing.T) {
	p := &wave2Plugin{}
	applyCallTimeout(p, ResourcePolicy{CallTimeout: "7s"})
	if p.callTimeout != 7*time.Second {
		t.Fatalf("call timeout=%v", p.callTimeout)
	}
	applyCallTimeout(p, ResourcePolicy{})
	if p.callTimeout != DefaultCallTimeout {
		t.Fatalf("default call timeout=%v", p.callTimeout)
	}
	// Non-setter plugin is a no-op.
	applyCallTimeout(&wave2Plugin{}, ResourcePolicy{CallTimeout: "1s"})
}

func TestWave2GetOrCreatePolicyRebuildsDeclared(t *testing.T) {
	m := NewManager(nil)
	req := &ResourceRequest{MemoryMB: 64}
	p1 := m.getOrCreatePolicy("p", req)
	if p1.MemoryMB != 64 || m.HasStoredPolicy("p") {
		t.Fatalf("declared policy p1=%+v stored=%v", p1, m.HasStoredPolicy("p"))
	}
	// Declared policies are rebuilt when declarations change.
	p2 := m.getOrCreatePolicy("p", &ResourceRequest{MemoryMB: 128})
	if p2.MemoryMB != 128 {
		t.Fatalf("rebuild p2=%+v", p2)
	}
	// Stored policy wins and is not rebuilt.
	stored := DefaultResourcePolicy("p")
	stored.MemoryMB = 32
	m.SetPolicy("p", stored)
	if got := m.getOrCreatePolicy("p", &ResourceRequest{MemoryMB: 999}); got.MemoryMB != 32 || !m.HasStoredPolicy("p") {
		t.Fatalf("stored policy got=%+v", got)
	}
	if got, ok := m.GetPolicy("p"); !ok || got.MemoryMB != 32 {
		t.Fatalf("GetPolicy=%+v %v", got, ok)
	}
	if m.PolicyFor("p") == nil || m.PolicyFor("ghost") != nil {
		t.Fatal("PolicyFor mismatch")
	}
	if len(m.AllPolicies()) != 1 {
		t.Fatalf("AllPolicies=%v", m.AllPolicies())
	}
	if _, ok := m.GetPolicy("ghost"); ok {
		t.Fatal("GetPolicy ghost ok")
	}
}

func TestWave2ResetPolicyWithHost(t *testing.T) {
	host := &wave2Host{execErr: errors.New("db down")}
	m := NewManager(host)
	if _, err := m.ResetPolicy("p"); err == nil || !strings.Contains(err.Error(), "delete stored policy") {
		t.Fatalf("ResetPolicy host error err=%v", err)
	}
	host.execErr = nil
	got, err := m.ResetPolicy("p")
	if err != nil {
		t.Fatal(err)
	}
	if got.PluginName != "p" || got.MemoryMB != DefaultMemoryMB {
		t.Fatalf("reset policy=%+v", got)
	}
	if m.HasStoredPolicy("p") {
		t.Fatal("reset policy must be declared, not stored")
	}
	// Nil host resets from defaults without DB access.
	m2 := NewManager(nil)
	if _, err := m2.ResetPolicy("x"); err != nil {
		t.Fatalf("nil-host reset: %v", err)
	}
}

type wave2Host struct {
	*mockInnerHostAPI
	queryRows [][]map[string]any
	queryErr  error
	execErr   error
	execRes   int64
	execCalls int
}

func (h *wave2Host) DBQuery(_ context.Context, _ string, _ ...any) ([]map[string]any, error) {
	if h.queryErr != nil {
		return nil, h.queryErr
	}
	if len(h.queryRows) > 0 {
		rows := h.queryRows[0]
		h.queryRows = h.queryRows[1:]
		return rows, nil
	}
	return nil, nil
}
func (h *wave2Host) DBExec(_ context.Context, _ string, _ ...any) (int64, error) {
	h.execCalls++
	if h.execErr != nil {
		return 0, h.execErr
	}
	return h.execRes, nil
}

func TestWave2LoadPolicy(t *testing.T) {
	m := NewManager(nil)
	if _, err := m.loadPolicy(context.Background(), "p"); err == nil {
		t.Fatal("nil-host loadPolicy accepted")
	}
	host := &wave2Host{mockInnerHostAPI: &mockInnerHostAPI{}}
	m = NewManager(host)
	if _, err := m.loadPolicy(context.Background(), "p"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("empty loadPolicy err=%v", err)
	}
	host.queryRows = [][]map[string]any{{{"effective_value": `{"plugin_name":"p","memory_mb":77}`}}}
	pol, err := m.loadPolicy(context.Background(), "p")
	if err != nil || pol.MemoryMB != 77 {
		t.Fatalf("loadPolicy pol=%+v err=%v", pol, err)
	}
	host.queryRows = [][]map[string]any{{{"effective_value": `{bad`}}}
	if _, err := m.loadPolicy(context.Background(), "p"); err == nil || !strings.Contains(err.Error(), "invalid policy JSON") {
		t.Fatalf("bad JSON loadPolicy err=%v", err)
	}
	// Non-string effective_value falls through to not found.
	host.queryRows = [][]map[string]any{{{"effective_value": 42}}}
	if _, err := m.loadPolicy(context.Background(), "p"); err == nil {
		t.Fatal("non-string policy accepted")
	}
	host.queryErr = errors.New("db gone")
	if _, err := m.loadPolicy(context.Background(), "p"); err == nil {
		t.Fatal("query error swallowed")
	}
}

func TestWave2SaveAndGlobalSysconfig(t *testing.T) {
	// Nil host: savePolicy is a no-op.
	if err := NewManager(nil).savePolicy(context.Background(), "p", &ResourcePolicy{PluginName: "p"}); err != nil {
		t.Fatalf("nil-host savePolicy: %v", err)
	}
	host := &wave2Host{mockInnerHostAPI: &mockInnerHostAPI{}, execRes: 1}
	m := NewManager(host)
	if err := m.setGlobalSysconfig(context.Background(), 0, "k", "v"); err != nil {
		t.Fatalf("update path: %v", err)
	}
	if host.execCalls != 1 {
		t.Fatalf("update path execCalls=%d want 1", host.execCalls)
	}
	// No row updated: insert path runs second.
	host.execCalls = 0
	host.execRes = 0
	if err := m.setGlobalSysconfig(context.Background(), 7, "k", "v"); err != nil {
		t.Fatal(err)
	}
	if host.execCalls != 2 {
		t.Fatalf("insert path execCalls=%d want 2", host.execCalls)
	}
	// Update error short-circuits (no insert attempt).
	host.execCalls = 0
	host.execErr = errors.New("db down")
	if err := m.setGlobalSysconfig(context.Background(), 0, "k", "v"); err == nil || host.execCalls != 1 {
		t.Fatalf("update error err=%v calls=%d", err, host.execCalls)
	}
	host.execErr = nil
	if err := m.savePolicy(context.Background(), "p", &ResourcePolicy{PluginName: "p", MemoryMB: 64}); err != nil {
		t.Fatalf("savePolicy: %v", err)
	}
}

func TestWave2ProdHostAPIPureHelpers(t *testing.T) {
	h := NewProdHostAPI()
	if _, err := h.getDB("default"); err == nil || err.Error() != "no databases configured" {
		t.Fatalf("getDB empty err=%v", err)
	}
	h2 := NewProdHostAPI(WithDB("analytics", nil), WithDefaultDB("analytics"))
	if _, err := h2.getDB("ghost"); err == nil {
		t.Fatal("getDB ghost accepted")
	}
	// WithDefaultDB points "" at analytics; its nil *sql.DB is present, no error.
	if _, err := h2.getDB(""); err != nil {
		t.Fatalf("getDB default: %v", err)
	}
	if name, clean := h.parseDBPrefix("@analytics:SELECT 1"); name != "analytics" || clean != "SELECT 1" {
		t.Fatalf("parseDBPrefix=%q %q", name, clean)
	}
	for in, want := range map[string][2]string{
		"SELECT 1": {"", "SELECT 1"},
		"@noColon": {"", "@noColon"},
		"@:x":      {"", "@:x"},
		"":         {"", ""},
	} {
		if name, clean := h.parseDBPrefix(in); name != want[0] || clean != want[1] {
			t.Fatalf("parseDBPrefix(%q)=%q %q want %v", in, name, clean, want)
		}
	}
	if indexByte("abc", 'b') != 1 || indexByte("abc", 'z') != -1 || indexByte("", 'a') != -1 {
		t.Fatal("indexByte mismatch")
	}
	called := false
	r := NewPdfRenderer(func(ctx context.Context, md string, opts PdfRenderOptions) ([]byte, error) {
		called = true
		return []byte("pdf:" + md), nil
	})
	out, err := r.RenderMarkdownToPdf(context.Background(), "# hi", PdfRenderOptions{})
	if err != nil || string(out) != "pdf:# hi" || !called {
		t.Fatalf("PdfRenderer out=%q err=%v", out, err)
	}
	g := NewThumbnailGenerator(func(data []byte, ct string, w, ht int) ([]byte, string, error) {
		return []byte("thumb"), "image/png", nil
	})
	thumb, ct, err := g.GenerateThumbnail([]byte("x"), "image/png", 10, 10)
	if err != nil || string(thumb) != "thumb" || ct != "image/png" {
		t.Fatalf("ThumbnailGenerator %q %q %v", thumb, ct, err)
	}
	// Option wiring.
	var mgr *Manager
	h3 := NewProdHostAPI(WithPluginManager(mgr), WithLogger(nil), WithDefaultDB("other"))
	if h3.PluginManager != nil || h3.defaultDB != "other" || h3.databases == nil {
		t.Fatalf("options wiring %+v", h3)
	}
}

func TestWave2Unload(t *testing.T) {
	m := wave2Manager()
	p := wave2Insert(t, m, "p", true, GKRegistration{Name: "p"})
	m.Unload("ghost") // no-op
	m.Unload("p")
	if m.IsRegistered("p") {
		t.Fatal("Unload left plugin registered")
	}
	if p.shuts != 0 {
		t.Fatalf("Unload must not shut the plugin down (host uninstall path): shuts=%d", p.shuts)
	}
}
