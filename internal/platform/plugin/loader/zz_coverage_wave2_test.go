package loader

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
)

func wave2Loader(t *testing.T, dir string, opts ...LoaderOption) *Loader {
	t.Helper()
	return NewLoader(dir, plugin.NewManager(nil), nil, opts...)
}

func wave2Write(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

func TestWave2LoadManifest(t *testing.T) {
	dir := t.TempDir()
	if _, err := loadManifest(filepath.Join(dir, "nope.yaml")); err == nil {
		t.Fatal("missing manifest accepted")
	}
	bad := filepath.Join(dir, "bad.yaml")
	wave2Write(t, bad, "name: [unclosed", 0o644)
	if _, err := loadManifest(bad); err == nil || !strings.Contains(err.Error(), "parse plugin.yaml") {
		t.Fatalf("invalid yaml err=%v", err)
	}
	good := filepath.Join(dir, "plugin.yaml")
	wave2Write(t, good, "name: demo\ndescription: x\nruntime: grpc\nbinary: demo-bin\nversion: 1.2.3\n", 0o644)
	m, err := loadManifest(good)
	if err != nil || m.Name != "demo" || m.Runtime != "grpc" || m.Binary != "demo-bin" || m.Version != "1.2.3" {
		t.Fatalf("manifest=%+v err=%v", m, err)
	}
}

func TestWave2GRPCBinaryPath(t *testing.T) {
	dir := "/plugins/demo"
	if got := grpcBinaryPath(dir, &PluginManifest{Name: "demo"}); got != filepath.Join(dir, "demo") {
		t.Fatalf("default binary=%q", got)
	}
	if got := grpcBinaryPath(dir, &PluginManifest{Name: "demo", Binary: "bin/x"}); got != filepath.Join(dir, "bin/x") {
		t.Fatalf("relative binary=%q", got)
	}
	if got := grpcBinaryPath(dir, &PluginManifest{Name: "demo", Binary: "/abs/x"}); got != "/abs/x" {
		t.Fatalf("absolute binary=%q", got)
	}
}

func TestWave2WasmLaunchLimitsDropsNetwork(t *testing.T) {
	got := wasmLaunchLimits(plugin.ResourcePolicy{
		MemoryMB: 64, CPUMillis: 250,
		Permissions: []plugin.Permission{{Type: plugin.PermissionNetwork}},
	})
	if got == (plugin.LaunchLimits{MemoryMB: 64, CPUMillis: 250, Network: true}) {
		t.Fatal("WASM launch limits must not carry network")
	}
}

func TestWave2VerifyBytes(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plug.wasm")
	data := []byte("fake wasm bytes")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// Not required: accept anything.
	l := wave2Loader(t, dir)
	if err := l.verifyBytes(path, data); err != nil {
		t.Fatal(err)
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherPub := ed25519.PublicKey(otherPriv[32:])
	verifier := signing.Verifier{Required: true, Keys: []ed25519.PublicKey{otherPub}}
	l = wave2Loader(t, dir, WithVerifier(verifier))
	if err := l.verifyBytes(path, data); !errors.Is(err, signing.ErrUntrusted) {
		t.Fatalf("missing sig err=%v", err)
	}
	// Bad hex.
	if err := os.WriteFile(path+".sig", []byte("zz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.verifyBytes(path, data); err == nil || !strings.Contains(err.Error(), "invalid signature format") {
		t.Fatalf("bad hex err=%v", err)
	}
	// Wrong length.
	if err := os.WriteFile(path+".sig", []byte(hex.EncodeToString([]byte("short"))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.verifyBytes(path, data); err == nil || !strings.Contains(err.Error(), "invalid signature length") {
		t.Fatalf("bad length err=%v", err)
	}
	// Valid signature from a different (untrusted) key.
	hash := sha256.Sum256(data)
	if err := os.WriteFile(path+".sig", []byte(hex.EncodeToString(ed25519.Sign(priv, hash[:]))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.verifyBytes(path, data); !errors.Is(err, signing.ErrUntrusted) {
		t.Fatalf("untrusted key err=%v", err)
	}
	// Trusted key accepts.
	l = wave2Loader(t, dir, WithVerifier(signing.Verifier{
		Required: true, Keys: []ed25519.PublicKey{ed25519.PublicKey(priv[32:])},
	}))
	if err := l.verifyBytes(path, data); err != nil {
		t.Fatalf("trusted key: %v", err)
	}
	// readVerified: missing file, then signed file round-trip.
	if _, err := l.readVerified(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("readVerified missing accepted")
	}
	got, err := l.readVerified(path)
	if err != nil || string(got) != string(data) {
		t.Fatalf("readVerified got=%q err=%v", got, err)
	}
}

func TestWave2DiscoverAllCreatesDirAndSkipsHidden(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plugins")
	l := wave2Loader(t, dir)
	n, err := l.DiscoverAll()
	if err != nil || n != 0 {
		t.Fatalf("create dir n=%d err=%v", n, err)
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		t.Fatalf("dir not created: %v", err)
	}
	wave2Write(t, filepath.Join(dir, "visible.wasm"), "x", 0o644)
	wave2Write(t, filepath.Join(dir, ".hidden", "secret.wasm"), "x", 0o644)
	n, err = l.DiscoverAll()
	if err != nil {
		t.Fatal(err)
	}
	// Only visible.wasm is discoverable; the hidden directory is skipped.
	// Re-discovery must not double count known WASM files.
	if n != 1 {
		t.Fatalf("discovered=%d want 1 (visible only)", n)
	}
	if n, err = l.DiscoverAll(); err != nil || n != 0 {
		t.Fatalf("second discover n=%d err=%v (known wasm must be skipped)", n, err)
	}
	if names := l.Discovered(); len(names) != 1 || names[0] != "visible" {
		t.Fatalf("Discovered=%v", names)
	}
	if got := l.DiscoveredPlugins(); len(got) != 1 || got[0].Type != "wasm" || got[0].Loaded {
		t.Fatalf("DiscoveredPlugins=%+v", got)
	}
	l.Forget("visible")
	if len(l.Discovered()) != 0 {
		t.Fatal("Forget did not remove entry")
	}
	// Forget of unknown name is a no-op.
	l.Forget("ghost")
}

func TestWave2DiscoverGRPCPlugins(t *testing.T) {
	dir := t.TempDir()
	wave2Write(t, filepath.Join(dir, "grpcp", "plugin.yaml"), "name: grpcp\nruntime: grpc\n", 0o644)
	wave2Write(t, filepath.Join(dir, "named", "plugin.yaml"), "name: custom-name\nruntime: grpc\n", 0o644)
	wave2Write(t, filepath.Join(dir, "wasmrt", "plugin.yaml"), "name: wasmrt\nruntime: wasm\n", 0o644)
	wave2Write(t, filepath.Join(dir, "bad", "plugin.yaml"), "name: [broken", 0o644)
	wave2Write(t, filepath.Join(dir, "nobin", "other.txt"), "x", 0o644)
	wave2Write(t, filepath.Join(dir, "stray.txt"), "x", 0o644)
	l := wave2Loader(t, dir)
	n, err := l.DiscoverAll()
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("grpc discovered=%d want 2", n)
	}
	if _, ok := l.manifests["grpcp"]; !ok {
		t.Fatal("grpcp manifest not stored")
	}
	if _, ok := l.manifests["custom-name"]; !ok {
		t.Fatal("custom-name manifest not stored")
	}
	if _, ok := l.discovered["named"]; ok {
		t.Fatal("dir-named entry must be keyed by manifest name")
	}
}

func TestWave2EnsureLoadedErrors(t *testing.T) {
	ctx := context.Background()
	l := wave2Loader(t, t.TempDir())
	if err := l.EnsureLoaded(ctx, "ghost"); err == nil || !strings.Contains(err.Error(), "not discovered") {
		t.Fatalf("unknown err=%v", err)
	}
	l.discovered["bogus"] = &DiscoveredPlugin{Name: "bogus", Type: "bogus"}
	if err := l.EnsureLoaded(ctx, "bogus"); err == nil || !strings.Contains(err.Error(), "unknown type") {
		t.Fatalf("bogus type err=%v", err)
	}
	l.discovered["g"] = &DiscoveredPlugin{Name: "g", Type: "grpc", Path: l.pluginDir}
	if err := l.EnsureLoaded(ctx, "g"); err == nil || !strings.Contains(err.Error(), "missing manifest") {
		t.Fatalf("missing manifest err=%v", err)
	}
	// WASM entry pointing at a nonexistent file fails in the load path.
	l.discovered["w"] = &DiscoveredPlugin{Name: "w", Type: "wasm", Path: filepath.Join(l.pluginDir, "w.wasm")}
	if err := l.EnsureLoaded(ctx, "w"); err == nil {
		t.Fatal("missing wasm file accepted")
	}
}

func TestWave2LoadGRPCPluginBinaryChecks(t *testing.T) {
	dir := t.TempDir()
	l := wave2Loader(t, dir)
	ctx := context.Background()
	if err := l.loadGRPCPlugin(ctx, dir, &PluginManifest{Name: "demo"}); err == nil ||
		!strings.Contains(err.Error(), "binary not found") {
		t.Fatalf("missing binary err=%v", err)
	}
	wave2Write(t, filepath.Join(dir, "demo"), "bin", 0o644)
	if err := l.loadGRPCPlugin(ctx, dir, &PluginManifest{Name: "demo"}); err == nil ||
		!strings.Contains(err.Error(), "not executable") {
		t.Fatalf("non-executable err=%v", err)
	}
}

func TestWave2LoadAllCollectsErrors(t *testing.T) {
	dir := t.TempDir()
	wave2Write(t, filepath.Join(dir, "bad.wasm"), "not a wasm module", 0o644)
	wave2Write(t, filepath.Join(dir, "pkg.zip"), "zip", 0o644)
	wave2Write(t, filepath.Join(dir, "grpcp", "plugin.yaml"), "name: grpcp\nruntime: grpc\n", 0o644)
	l := wave2Loader(t, dir)
	loaded, errs := l.LoadAll(context.Background())
	if loaded != 0 {
		t.Fatalf("loaded=%d", loaded)
	}
	if len(errs) != 2 {
		t.Fatalf("errors=%v want wasm + grpc binary errors", errs)
	}
	// Lazy path: same failures, reported as load errors.
	l2 := wave2Loader(t, dir, WithLazyLoading())
	if _, errs := l2.LoadAll(context.Background()); len(errs) != 2 {
		t.Fatalf("lazy errors=%v", errs)
	}
	// LoadWASM / LoadWASMFromPath on missing files.
	if err := l.LoadWASM(context.Background(), "absent"); err == nil {
		t.Fatal("LoadWASM missing accepted")
	}
	if err := l.LoadWASMFromPath(context.Background(), filepath.Join(dir, "absent.wasm")); err == nil {
		t.Fatal("LoadWASMFromPath missing accepted")
	}
	if _, err := l.startWASM(context.Background(), "x", filepath.Join(dir, "absent.wasm")); err == nil {
		t.Fatal("startWASM missing accepted")
	}
}

func TestWave2UnloadAndReloadFallback(t *testing.T) {
	dir := t.TempDir()
	l := wave2Loader(t, dir)
	ctx := context.Background()
	if err := l.Unload(ctx, "ghost"); err == nil {
		t.Fatal("unload unknown accepted")
	}
	if err := l.Reload(ctx, "ghost"); err == nil || !strings.Contains(err.Error(), "plugin file not found") {
		t.Fatalf("reload unknown err=%v", err)
	}
	// Discovered but bad WASM: reload attempts the load and fails.
	l.discovered["bad"] = &DiscoveredPlugin{Name: "bad", Type: "wasm", Path: filepath.Join(dir, "bad.wasm")}
	wave2Write(t, filepath.Join(dir, "bad.wasm"), "garbage", 0o644)
	if err := l.Reload(ctx, "bad"); err == nil || !strings.Contains(err.Error(), "failed to load new WASM plugin") {
		t.Fatalf("reload bad wasm err=%v", err)
	}
	// LoadOrReload re-discovers then fails the same way.
	if err := l.LoadOrReload(ctx, "bad"); err == nil {
		t.Fatal("LoadOrReload bad accepted")
	}
}

func TestWave2StartPluginStarterError(t *testing.T) {
	l := wave2Loader(t, t.TempDir())
	_, err := l.startPlugin(context.Background(), "p", nil, plugin.ResourcePolicy.Launch,
		func(context.Context, plugin.ResourcePolicy) (plugin.Plugin, error) {
			return nil, errors.New("spawn failed")
		})
	if err == nil || err.Error() != "spawn failed" {
		t.Fatalf("err=%v", err)
	}
}

func TestWave2HiddenHelpers(t *testing.T) {
	root := "/plugins"
	if skipHiddenDir(root, root, &fakeEntry{name: "plugins", isDir: true}) != nil {
		t.Fatal("root itself must not be skipped")
	}
	if skipHiddenDir(root, "/plugins/.staging", &fakeEntry{name: ".staging", isDir: true}) == nil {
		t.Fatal("hidden dir must be skipped")
	}
	if skipHiddenDir(root, "/plugins/real", &fakeEntry{name: "real", isDir: true}) != nil {
		t.Fatal("normal dir must not be skipped")
	}
	if !inHiddenDir(root, "/plugins/.hidden/x.wasm") || !inHiddenDir(root, "/plugins/a/.b/c") {
		t.Fatal("inHiddenDir missed hidden component")
	}
	if inHiddenDir(root, "/plugins/a/b.wasm") || inHiddenDir(root, root) || inHiddenDir(root, "/other/x") {
		t.Fatal("inHiddenDir false positive")
	}
}

type fakeEntry struct{ name string; isDir bool }

func (f fakeEntry) Name() string               { return f.name }
func (f fakeEntry) IsDir() bool                { return f.isDir }
func (f fakeEntry) Type() os.FileMode          { return 0 }
func (f fakeEntry) Info() (os.FileInfo, error) { return nil, errors.New("no info") }

func TestWave2WatchDirInvalidAndStop(t *testing.T) {
	l := wave2Loader(t, filepath.Join(t.TempDir(), "missing"))
	if err := l.WatchDir(context.Background()); err == nil {
		t.Fatal("watch missing dir accepted")
	}
	l.StopWatch() // safe with no watcher
	dir := t.TempDir()
	l = wave2Loader(t, dir)
	if err := l.WatchDir(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.StopWatch()
	l.StopWatch() // idempotent
}

func TestWave2HandleFSEventFiltering(t *testing.T) {
	dir := t.TempDir()
	l := wave2Loader(t, dir)
	l.watchCtx, l.watchCancel = context.WithCancel(context.Background())
	defer l.watchCancel()
	// Hidden paths and irrelevant files are ignored without debouncing.
	l.handleFSEvent(nil, fsnotify.Event{Name: filepath.Join(dir, ".hidden", "x.wasm"), Op: fsnotify.Create})
	l.handleFSEvent(nil, fsnotify.Event{Name: filepath.Join(dir, "notes.txt"), Op: fsnotify.Write})
	if len(l.debounce) != 0 {
		t.Fatalf("debounce set for ignored events: %v", l.debounce)
	}
	// A WASM write debounces (timer fires after 500ms; stop it first).
	l.handleFSEvent(nil, fsnotify.Event{Name: filepath.Join(dir, "p.wasm"), Op: fsnotify.Write})
	if len(l.debounce) != 1 {
		t.Fatalf("debounce=%v", l.debounce)
	}
	for _, tm := range l.debounce {
		tm.Stop()
	}
}

func TestWave2GRPCBinaryPathMatching(t *testing.T) {
	dir := t.TempDir()
	l := wave2Loader(t, dir)
	l.manifests["demo"] = &PluginManifest{Name: "demo", Binary: "demo-bin"}
	if !l.isGRPCBinaryPath(filepath.Join(dir, "demo", "demo-bin")) {
		t.Fatal("binary path not matched")
	}
	if l.isGRPCBinaryPath(filepath.Join(dir, "demo", "other")) {
		t.Fatal("other file matched as binary")
	}
	if got := l.pluginNameForBinaryPath(filepath.Join(dir, "demo", "demo-bin")); got != "demo" {
		t.Fatalf("name=%q", got)
	}
	if got := l.pluginNameForBinaryPath(filepath.Join(dir, "demo", "other")); got != "" {
		t.Fatalf("name=%q want empty", got)
	}
}

func TestWave2ProcessManifestAndBinaryChangeGuards(t *testing.T) {
	dir := t.TempDir()
	l := wave2Loader(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	l.watchCtx = ctx
	// Remove branch deletes discovery state even when unregister fails.
	l.discovered["demo"] = &DiscoveredPlugin{Name: "demo", Path: filepath.Join(dir, "demo"), Type: "grpc"}
	l.manifests["demo"] = &PluginManifest{Name: "demo", Runtime: "grpc"}
	l.processManifestChange(nil, fsnotify.Event{Name: filepath.Join(dir, "demo", "plugin.yaml"), Op: fsnotify.Remove})
	if _, ok := l.discovered["demo"]; ok {
		t.Fatal("removed manifest still discovered")
	}
	if _, ok := l.manifests["demo"]; ok {
		t.Fatal("removed manifest still stored")
	}
	// Create branch with unparseable manifest: no state change, no panic.
	l.processManifestChange(nil, fsnotify.Event{Name: filepath.Join(dir, "bad", "plugin.yaml"), Op: fsnotify.Create})
	// Non-grpc runtime manifest is ignored.
	wave2Write(t, filepath.Join(dir, "w", "plugin.yaml"), "name: w\nruntime: wasm\n", 0o644)
	l.processManifestChange(nil, fsnotify.Event{Name: filepath.Join(dir, "w", "plugin.yaml"), Op: fsnotify.Create})
	if _, ok := l.discovered["w"]; ok {
		t.Fatal("non-grpc manifest recorded")
	}
	// Binary change with cancelled watch context returns immediately.
	cancel()
	l.manifests["demo"] = &PluginManifest{Name: "demo", Binary: "demo"}
	l.processGRPCBinaryChange(fsnotify.Event{Name: filepath.Join(dir, "demo", "demo"), Op: fsnotify.Write})
	// Binary change for unknown path returns immediately.
	l2 := wave2Loader(t, dir)
	l2.watchCtx, l2.watchCancel = context.WithCancel(context.Background())
	defer l2.watchCancel()
	l2.processGRPCBinaryChange(fsnotify.Event{Name: filepath.Join(dir, "ghost", "x"), Op: fsnotify.Write})
}
