package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func wave3ManagerNilHost() *Manager { return NewManager(nil) }

func TestWave3PolicyFromDeclarations(t *testing.T) {
	p := policyFromDeclarations("x", nil)
	if p.PluginName != "x" || p.MemoryMB == 0 {
		t.Fatalf("defaults missing: %+v", p)
	}
	p = policyFromDeclarations("x", &ResourceRequest{
		MemoryMB: 128, CPUMillis: 200, CallTimeout: "5s", InitTimeout: "3s",
		ShutdownTimeout: "2s", MaxFileStorageBytes: 99, MaxHTTPResponseMB: 7,
		Permissions: []Permission{
			{Type: "network"}, {Type: "entity", Access: "hard_delete"}, {Type: "entity", Access: "soft_delete"},
		},
	})
	if p.MemoryMB != 128 || p.CPUMillis != 200 || p.CallTimeout != "5s" || p.InitTimeout != "3s" ||
		p.ShutdownTimeout != "2s" || p.MaxFileStorageBytes != 99 || p.MaxHTTPResponseMB != 7 {
		t.Fatalf("declared overrides not applied: %+v", p)
	}
	if len(p.Permissions) != 2 {
		t.Fatalf("hard_delete must be dropped, got %+v", p.Permissions)
	}
	// Zero fields do not override defaults.
	p2 := policyFromDeclarations("x", &ResourceRequest{})
	if p2.MemoryMB == 0 || p2.CPUMillis == 0 {
		t.Fatalf("zero request must keep defaults: %+v", p2)
	}
	if d := LimitDuration("2s", time.Second); d != 2*time.Second {
		t.Fatalf("LimitDuration=%v", d)
	}
	for _, bad := range []string{"", "nope", "-1s", "0s"} {
		if d := LimitDuration(bad, 42*time.Second); d != 42*time.Second {
			t.Fatalf("LimitDuration(%q)=%v, want fallback", bad, d)
		}
	}
}

func TestWave3ManagerPolicyCRUD(t *testing.T) {
	m := wave3ManagerNilHost()
	if _, ok := m.GetPolicy("nope"); ok {
		t.Fatal("unknown policy must miss")
	}
	if m.PolicyFor("nope") != nil || m.HasStoredPolicy("nope") {
		t.Fatal("unknown stored policy")
	}
	pol := DefaultResourcePolicy("demo")
	pol.MemoryMB = 256
	m.SetPolicy("demo", pol)
	got, ok := m.GetPolicy("demo")
	if !ok || got.MemoryMB != 256 || got.PluginName != "demo" {
		t.Fatalf("SetPolicy/GetPolicy=%+v %v", got, ok)
	}
	if !m.HasStoredPolicy("demo") {
		t.Fatal("admin policy must be stored, not declared")
	}
	if all := m.AllPolicies(); len(all) != 1 || all["demo"].MemoryMB != 256 {
		t.Fatalf("AllPolicies=%+v", all)
	}
	// ResolvePolicy returns the stored policy without consulting the DB.
	if rp := m.ResolvePolicy("demo", &ResourceRequest{MemoryMB: 1}); rp.MemoryMB != 256 {
		t.Fatalf("ResolvePolicy stored=%+v", rp)
	}
	// Unregistered plugin resolves from declarations.
	if rp := m.ResolvePolicy("fresh", &ResourceRequest{MemoryMB: 64}); rp.MemoryMB != 64 {
		t.Fatalf("ResolvePolicy declared=%+v", rp)
	}
	// ResetPolicy with no host: falls back to defaults, marks declared.
	rp, err := m.ResetPolicy("demo")
	if err != nil || rp.MemoryMB == 0 {
		t.Fatalf("ResetPolicy=%+v %v", rp, err)
	}
	if m.HasStoredPolicy("demo") {
		t.Fatal("reset policy must become declared")
	}
	// Declared policies are rebuilt from the request on each call (only
	// admin-stored policies are sticky).
	first := m.getOrCreatePolicy("fresh", &ResourceRequest{MemoryMB: 64})
	second := m.getOrCreatePolicy("fresh", &ResourceRequest{MemoryMB: 999})
	if first.MemoryMB != 64 || second.MemoryMB != 999 {
		t.Fatalf("declared policy rebuild=%v vs %v", first.MemoryMB, second.MemoryMB)
	}
	// applyCallTimeout updates a plugin implementing the setter.
	p := &wave2Plugin{reg: GKRegistration{Name: "ct"}}
	m.mu.Lock()
	m.plugins["ct"] = &registeredPlugin{plugin: p, manifest: p.reg, enabled: true}
	m.mu.Unlock()
	applyCallTimeout(p, ResourcePolicy{CallTimeout: "9s"})
	if p.callTimeout != 9*time.Second {
		t.Fatalf("call timeout=%v", p.callTimeout)
	}
	// ShutdownAll on empty manager is a no-op.
	if err := wave3ManagerNilHost().ShutdownAll(context.Background()); err != nil {
		t.Fatalf("empty ShutdownAll: %v", err)
	}
}

func TestWave3ManagerEnableDisableNoHost(t *testing.T) {
	m := wave3ManagerNilHost()
	if err := m.Enable("ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Enable ghost err=%v", err)
	}
	if err := m.Disable("ghost"); err == nil {
		t.Fatal("Disable ghost must error")
	}
	wave2Insert(t, m, "p1", false, GKRegistration{Name: "p1"})
	if err := m.Enable("p1"); err != nil {
		t.Fatalf("Enable with nil host must not need DB: %v", err)
	}
	if !m.IsEnabled("p1") {
		t.Fatal("Enable did not flip")
	}
	if err := m.Disable("p1"); err != nil {
		t.Fatalf("Disable: %v", err)
	}
	if m.IsEnabled("p1") {
		t.Fatal("Disable did not flip")
	}
	// Mock host: save fails (no sysconfig_default row) but in-memory flips.
	m2 := wave2Manager()
	wave2Insert(t, m2, "p2", false, GKRegistration{Name: "p2"})
	err := m2.Enable("p2")
	if err == nil {
		t.Fatal("Enable with unreachable sysconfig should report persistence failure")
	}
	if !m2.IsEnabled("p2") {
		t.Fatal("in-memory enable must flip even when persistence fails")
	}
}

func TestWave3ManagerRegisterLifecycle(t *testing.T) {
	m := wave3ManagerNilHost()
	p := &wave2Plugin{reg: GKRegistration{Name: "reg1", Resources: &ResourceRequest{MemoryMB: 111}}}
	if err := m.Register(context.Background(), p); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !m.IsRegistered("reg1") || !m.IsEnabled("reg1") {
		t.Fatal("registered plugin should be registered and enabled by default")
	}
	if _, ok := m.GetPolicy("reg1"); !ok {
		t.Fatal("Register must create a policy")
	}
	if err := m.Register(context.Background(), &wave2Plugin{reg: GKRegistration{Name: "reg1"}}); err == nil {
		t.Fatal("duplicate Register must error")
	}
	// Init failure rolls back registration and sandbox.
	bad := &wave2Plugin{reg: GKRegistration{Name: "badinit"}, initErr: errors.New("init boom")}
	if err := m.Register(context.Background(), bad); err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatalf("Register init err=%v", err)
	}
	if m.IsRegistered("badinit") {
		t.Fatal("failed init must not stay registered")
	}
	// Init timeout via a tiny InitTimeout and a blocking Init.
	slow := &wave2Plugin{reg: GKRegistration{Name: "slow", Resources: &ResourceRequest{InitTimeout: "10ms"}}, blockInit: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.Register(ctx, slow); err == nil || !strings.Contains(err.Error(), "init failed") {
		t.Fatalf("Register slow err=%v", err)
	}
	// Host-version refusal.
	future := GKRegistration{Name: "future", Version: "1.0.0", MinHostVersion: "99.0.0"}
	if err := m.Register(context.Background(), &wave2Plugin{reg: future}); err == nil {
		t.Fatal("future MinHostVersion must be refused")
	}
	// Unregister: shutdown error surfaces; success removes entry but keeps policy.
	wave2Insert(t, m, "un1", true, GKRegistration{Name: "un1"})
	m.plugins["un1"].plugin.(*wave2Plugin).shutErr = errors.New("bye")
	if err := m.Unregister(context.Background(), "un1"); err == nil {
		t.Fatal("Unregister shutdown error must surface")
	}
	// Reset shutdown error via a fresh insert.
	wave2Insert(t, m, "un2", true, GKRegistration{Name: "un2"})
	if err := m.Unregister(context.Background(), "un2"); err != nil {
		t.Fatalf("Unregister: %v", err)
	}
	if m.IsRegistered("un2") {
		t.Fatal("Unregister did not remove")
	}
	if err := m.Unregister(context.Background(), "un2"); err == nil {
		t.Fatal("Unregister missing must error")
	}
	m.Unload("reg1")
	if m.IsRegistered("reg1") || m.PolicyFor("reg1") != nil {
		t.Fatal("Unload must clear plugin, sandbox and policy")
	}
}

func TestWave3ManagerCallSemantics(t *testing.T) {
	m := wave3ManagerNilHost()
	wave2Insert(t, m, "on", true, GKRegistration{Name: "on"})
	wave2Insert(t, m, "off", false, GKRegistration{Name: "off"})
	out, err := m.Call(context.Background(), "on", "Do", []byte(`{}`))
	if err != nil || string(out) != `{"ok":true}` {
		t.Fatalf("Call enabled=%s %v", out, err)
	}
	_, err = m.Call(context.Background(), "off", "Do", []byte(`{}`))
	if _, ok := err.(*PluginDisabledError); !ok {
		t.Fatalf("Call disabled err=%T %v", err, err)
	}
	_, err = m.Call(context.Background(), "ghost", "Do", nil)
	if _, ok := err.(*PluginNotFoundError); !ok {
		t.Fatalf("Call ghost err=%T %v", err, err)
	}
	out, err = m.CallFrom(context.Background(), "caller", "on", "Do", []byte(`{}`))
	if err != nil || string(out) != `{"ok":true}` {
		t.Fatalf("CallFrom=%s %v", out, err)
	}
	_, err = m.CallFrom(context.Background(), "caller", "off", "Do", nil)
	if _, ok := err.(*PluginDisabledError); !ok || !strings.Contains(err.Error(), "caller") {
		t.Fatalf("CallFrom disabled=%v", err)
	}
	_, err = m.CallFrom(context.Background(), "caller", "ghost", "Do", nil)
	if _, ok := err.(*PluginNotFoundError); !ok || !strings.Contains(err.Error(), "caller") {
		t.Fatalf("CallFrom ghost=%v", err)
	}
	// Call error types stringify with and without caller context.
	if got := (&PluginNotFoundError{PluginName: "x"}).Error(); !strings.Contains(got, `"x" not found`) {
		t.Fatalf("not found string=%q", got)
	}
	if got := (&PluginDisabledError{PluginName: "x", CallerPlugin: "c"}).Error(); !strings.Contains(got, "disabled") {
		t.Fatalf("disabled string=%q", got)
	}
}

func TestWave3ManagerReplacePlugin(t *testing.T) {
	m := wave3ManagerNilHost()
	old := &wave2Plugin{reg: GKRegistration{Name: "rep"}}
	if err := m.Register(context.Background(), old); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := m.ReplacePlugin(context.Background(), "ghost", &wave2Plugin{reg: GKRegistration{Name: "ghost"}}); err == nil {
		t.Fatal("ReplacePlugin ghost must error")
	}
	if err := m.ReplacePlugin(context.Background(), "rep", &wave2Plugin{reg: GKRegistration{Name: "other"}}); err == nil {
		t.Fatal("ReplacePlugin name mismatch must error")
	}
	replacement := &wave2Plugin{reg: GKRegistration{Name: "rep"}}
	if err := m.ReplacePlugin(context.Background(), "rep", replacement); err != nil {
		t.Fatalf("ReplacePlugin: %v", err)
	}
	got, ok := m.Lookup("rep")
	if !ok || got != replacement {
		t.Fatal("ReplacePlugin did not swap instance")
	}
	if old.shuts != 1 {
		t.Fatalf("old plugin shutdowns=%d, want 1", old.shuts)
	}
	if !m.IsEnabled("rep") {
		t.Fatal("ReplacePlugin must preserve enabled state")
	}
	// Init failure leaves the old plugin in place.
	bad := &wave2Plugin{reg: GKRegistration{Name: "rep"}, initErr: errors.New("no")}
	if err := m.ReplacePlugin(context.Background(), "rep", bad); err == nil {
		t.Fatal("ReplacePlugin init failure must error")
	}
	if got, _ := m.Lookup("rep"); got != replacement {
		t.Fatal("failed replacement must keep old instance")
	}
}

func TestWave3ManagerAggregatesAndStats(t *testing.T) {
	m := wave3ManagerNilHost()
	if _, err := m.ListTicketViews(context.Background()); err != nil || m.LandingPage() != "" {
		t.Fatalf("empty manager ListTicketViews/LandingPage=%v", err)
	}
	wave2Insert(t, m, "on", true, GKRegistration{Name: "on", LandingPage: "/home", HideMenuItems: []string{"a", "b"}})
	wave2Insert(t, m, "off", false, GKRegistration{Name: "off", LandingPage: "/off", HideMenuItems: []string{"c"}})
	if got := m.LandingPage(); got != "/home" {
		t.Fatalf("LandingPage=%q", got)
	}
	if got := m.LandingPageFor("on"); got != "/home" {
		t.Fatalf("LandingPageFor=%q", got)
	}
	if got := m.LandingPageFor("off"); got != "" {
		t.Fatalf("disabled LandingPageFor=%q", got)
	}
	if got := m.LandingPageFor("ghost"); got != "" {
		t.Fatalf("ghost LandingPageFor=%q", got)
	}
	if got := m.HiddenMenuItems(); len(got) != 2 {
		t.Fatalf("HiddenMenuItems=%v", got)
	}
	if names := m.InstalledPluginNames(); len(names) != 1 || names[0] != "on" {
		t.Fatalf("InstalledPluginNames=%v", names)
	}
	// Stats with no sandboxes.
	if _, ok := m.PluginStats("on"); ok {
		t.Fatal("PluginStats without sandbox must miss")
	}
	if len(m.AllPluginStats()) != 0 {
		t.Fatal("AllPluginStats without sandboxes must be empty")
	}
	// ShutdownAll reports failures and clears the registry.
	wave2Insert(t, m, "bad-shut", true, GKRegistration{Name: "bad-shut"})
	m.plugins["bad-shut"].plugin.(*wave2Plugin).shutErr = errors.New("shutdown boom")
	err := m.ShutdownAll(context.Background())
	if err == nil || !strings.Contains(err.Error(), "shutdown errors") {
		t.Fatalf("ShutdownAll err=%v", err)
	}
	if len(m.List()) != 0 {
		t.Fatal("ShutdownAll must clear registry")
	}
}

func TestWave3ManagerLazyAndScheduler(t *testing.T) {
	m := wave3ManagerNilHost()
	if m.Scheduler() != nil || m.Discovered() != nil {
		t.Fatal("no scheduler/lazy loader must return nil")
	}
	if n := m.EnsureAllLoaded(context.Background()); n != 0 {
		t.Fatalf("EnsureAllLoaded without loader=%d", n)
	}
	m.Forget("ghost") // no-op without loader
	type fakeSched struct{ PlatformScheduler }
	m.SetScheduler(fakeSched{})
	if m.Scheduler() == nil {
		t.Fatal("Scheduler not set")
	}
	// A lazy loader that fails to load makes Enable report not found.
	m.SetLazyLoader(&wave3FailLoader{})
	if err := m.Enable("ghost"); err == nil {
		t.Fatal("Enable via failing lazy loader must error")
	}
	if _, err := m.Call(context.Background(), "ghost", "Fn", nil); err == nil {
		t.Fatal("Call via failing lazy loader must error")
	}
	if _, err := m.CallFrom(context.Background(), "c", "ghost", "Fn", nil); err == nil {
		t.Fatal("CallFrom via failing lazy loader must error")
	}
	// json envelope sanity: Call with _user_id still dispatches.
	wave2Insert(t, m, "on", true, GKRegistration{Name: "on"})
	out, err := m.Call(context.Background(), "on", "Fn", []byte(`{"_user_id":5}`))
	if err != nil || string(out) != `{"ok":true}` {
		t.Fatalf("Call envelope=%s %v", out, err)
	}
	var _ json.RawMessage
}

type wave3FailLoader struct{}

func (wave3FailLoader) Discovered() []string { return []string{"ghost"} }
func (wave3FailLoader) EnsureLoaded(context.Context, string) error {
	return errors.New("load failed")
}
func (wave3FailLoader) Forget(string) {}
