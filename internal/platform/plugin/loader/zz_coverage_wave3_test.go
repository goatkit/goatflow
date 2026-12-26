package loader

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/goatkit/goatflow/internal/platform/plugin"
)

func wave3Loader(t *testing.T, dir string, opts ...LoaderOption) *Loader {
	t.Helper()
	return NewLoader(dir, plugin.NewManager(nil), nil, opts...)
}

func wave3WriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWave3DiscoverAllMissingDirCreatesIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "plugins")
	l := wave3Loader(t, dir)
	n, err := l.DiscoverAll()
	if err != nil || n != 0 {
		t.Fatalf("DiscoverAll missing dir=%d %v", n, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("plugin dir not created: %v", err)
	}
}

func TestWave3DiscoverAllWASMAndGRPC(t *testing.T) {
	dir := t.TempDir()
	wave3WriteFile(t, filepath.Join(dir, "alpha.wasm"), "wasm-bytes")
	wave3WriteFile(t, filepath.Join(dir, "sub", "beta.wasm"), "wasm")
	wave3WriteFile(t, filepath.Join(dir, ".hidden", "gamma.wasm"), "hidden")
	wave3WriteFile(t, filepath.Join(dir, "grpc1", "plugin.yaml"), "name: grpc1\nruntime: grpc\nbinary: grpc1-bin\nversion: 1.0.0\n")
	wave3WriteFile(t, filepath.Join(dir, "notgrpc", "plugin.yaml"), "name: notgrpc\nruntime: wasm\n")
	wave3WriteFile(t, filepath.Join(dir, "broken", "plugin.yaml"), "name: [unclosed")
	wave3WriteFile(t, filepath.Join(dir, "readme.txt"), "hello")

	l := wave3Loader(t, dir)
	n, err := l.DiscoverAll()
	if err != nil {
		t.Fatalf("DiscoverAll: %v", err)
	}
	if n != 3 {
		t.Fatalf("discovered=%d, want 3 (alpha, beta, grpc1)", n)
	}
	byName := map[string]bool{}
	for _, p := range l.DiscoveredPlugins() {
		byName[p.Name] = true
		if p.Type == "wasm" && p.Loaded {
			t.Fatalf("discovery must not load %s", p.Name)
		}
	}
	for _, want := range []string{"alpha", "beta", "grpc1"} {
		if !byName[want] {
			t.Fatalf("missing %q in %v", want, byName)
		}
	}
	if byName["gamma"] || byName["notgrpc"] || byName["broken"] {
		t.Fatalf("hidden/non-grpc/broken must be skipped: %v", byName)
	}
	// Re-discovery does not duplicate known WASM files.
	n, err = l.DiscoverAll()
	if err != nil || n != 1 {
		t.Fatalf("second DiscoverAll=%d %v, want only grpc1 re-counted", n, err)
	}
	if len(l.Discovered()) != 3 {
		t.Fatalf("Discovered len=%d", len(l.Discovered()))
	}
	l.Forget("alpha")
	if len(l.Discovered()) != 2 {
		t.Fatalf("Forget alpha: %v", l.Discovered())
	}
}

func TestWave3SkipHiddenAndInHiddenDir(t *testing.T) {
	root := "/plugins"
	if err := skipHiddenDir(root, "/plugins/.hidden", fakeEntry{name: ".hidden", isDir: true}); err != fs.SkipDir {
		t.Fatalf("skipHiddenDir dot=%v", err)
	}
	if err := skipHiddenDir(root, "/plugins/visible", fakeEntry{name: "visible", isDir: true}); err != nil {
		t.Fatalf("skipHiddenDir visible=%v", err)
	}
	if err := skipHiddenDir(root, root, fakeEntry{name: ".hidden", isDir: true}); err != nil {
		t.Fatalf("skipHiddenDir at root itself must not skip: %v", err)
	}
	if inHiddenDir(root, "/plugins/.gk-staging/x.wasm") {
		// Expected true
	} else {
		t.Fatal("inHiddenDir nested dot must be true")
	}
	if inHiddenDir(root, "/plugins/visible/x.wasm") {
		t.Fatal("visible path must not be hidden")
	}
	if inHiddenDir(root, "/plugins") {
		t.Fatal("root itself is not hidden")
	}
	if inHiddenDir(root, "/other/.hidden") {
		t.Fatal("outside root is not hidden")
	}
}

func TestWave3EnsureLoadedUnknownAndMissingManifest(t *testing.T) {
	l := wave3Loader(t, t.TempDir())
	if err := l.EnsureLoaded(context.Background(), "ghost"); err == nil {
		t.Fatal("EnsureLoaded undiscovered must error")
	}
	// Discovered grpc entry without a manifest.
	l.discovered["bare"] = &DiscoveredPlugin{Name: "bare", Path: t.TempDir(), Type: "grpc"}
	if err := l.EnsureLoaded(context.Background(), "bare"); err == nil {
		t.Fatal("EnsureLoaded without manifest must error")
	}
	// Unknown type.
	l.discovered["weird"] = &DiscoveredPlugin{Name: "weird", Path: t.TempDir(), Type: "quantum"}
	if err := l.EnsureLoaded(context.Background(), "weird"); err == nil {
		t.Fatal("EnsureLoaded unknown type must error")
	}
}

func TestWave3ReloadAndLoadOrReloadUnknown(t *testing.T) {
	dir := t.TempDir()
	l := wave3Loader(t, dir)
	// Unknown name falls back to legacy WASM reload: file missing.
	if err := l.Reload(context.Background(), "nope"); err == nil {
		t.Fatal("Reload unknown must error (missing wasm file)")
	}
	if err := l.Unload(context.Background(), "nope"); err == nil {
		t.Fatal("Unload unknown must error")
	}
	if err := l.LoadOrReload(context.Background(), "nope"); err == nil {
		t.Fatal("LoadOrReload unknown must error")
	}
	// Discovered grpc with missing manifest in Reload.
	l.discovered["grpcx"] = &DiscoveredPlugin{Name: "grpcx", Path: dir, Type: "grpc"}
	if err := l.Reload(context.Background(), "grpcx"); err == nil {
		t.Fatal("Reload grpc without manifest must error")
	}
	l.discovered["odd"] = &DiscoveredPlugin{Name: "odd", Path: dir, Type: "quantum"}
	if err := l.Reload(context.Background(), "odd"); err == nil {
		t.Fatal("Reload unknown type must error")
	}
}

func TestWave3LoadWASMMissingAndBadMagic(t *testing.T) {
	dir := t.TempDir()
	l := wave3Loader(t, dir)
	if err := l.LoadWASM(context.Background(), "ghost"); err == nil {
		t.Fatal("LoadWASM missing must error")
	}
	if err := l.LoadWASMFromPath(context.Background(), filepath.Join(dir, "absent.wasm")); err == nil {
		t.Fatal("LoadWASMFromPath missing must error")
	}
	// A file that is not a WASM module: startWASM fails cleanly.
	bad := filepath.Join(dir, "bad.wasm")
	wave3WriteFile(t, bad, "not a wasm module at all")
	if err := l.LoadWASMFromPath(context.Background(), bad); err == nil {
		t.Fatal("LoadWASMFromPath bad magic must error")
	}
}

func TestWave3HandleFSEventIgnoresIrrelevant(t *testing.T) {
	dir := t.TempDir()
	l := wave3Loader(t, dir)
	// Non-plugin files are ignored (no debounce timer, no panic).
	l.handleFSEvent(nil, fsnotify.Event{Name: filepath.Join(dir, "readme.txt"), Op: fsnotify.Create})
	l.handleFSEvent(nil, fsnotify.Event{Name: filepath.Join(dir, ".hidden", "x.wasm"), Op: fsnotify.Create})
	if len(l.debounce) != 0 {
		t.Fatalf("irrelevant events must not debounce: %v", l.debounce)
	}
	// Hidden-dir checks via helpers used by WatchDir.
	if !inHiddenDir(dir, filepath.Join(dir, ".cache", "x")) {
		t.Fatal("dot component must be hidden")
	}
}

func TestWave3WatchDirAndStopWatch(t *testing.T) {
	dir := t.TempDir()
	wave3WriteFile(t, filepath.Join(dir, "sub", "keep.txt"), "x")
	l := wave3Loader(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := l.WatchDir(ctx); err != nil {
		t.Fatalf("WatchDir: %v", err)
	}
	if l.watcher == nil {
		t.Fatal("watcher not set")
	}
	l.StopWatch()
	if l.watcher != nil {
		t.Fatal("StopWatch must clear watcher")
	}
	// WatchDir on a missing dir fails.
	l2 := wave3Loader(t, filepath.Join(dir, "does-not-exist"))
	if err := l2.WatchDir(ctx); err == nil {
		t.Fatal("WatchDir missing dir must error")
	}
	l2.StopWatch() // no-op safe
	// watchLoop with nil watcher returns immediately.
	done := make(chan struct{})
	go func() { l.watchLoop(nil, context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchLoop(nil) must return")
	}
}

func TestWave3ProcessManifestChangeBadAndNonGRPC(t *testing.T) {
	dir := t.TempDir()
	l := wave3Loader(t, dir)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	l.watchCtx = ctx
	// Bad yaml: logs and returns without registering.
	badDir := filepath.Join(dir, "badp")
	badPath := filepath.Join(badDir, "plugin.yaml")
	wave3WriteFile(t, badPath, "name: [unclosed")
	l.processManifestChange(nil, fsnotify.Event{Name: badPath, Op: fsnotify.Create})
	if len(l.discovered) != 0 {
		t.Fatalf("bad manifest must not register: %v", l.discovered)
	}
	// Non-grpc runtime: ignored.
	wasmDir := filepath.Join(dir, "wasm-p")
	wasmPath := filepath.Join(wasmDir, "plugin.yaml")
	wave3WriteFile(t, wasmPath, "name: wasmp\nruntime: wasm\n")
	l.processManifestChange(nil, fsnotify.Event{Name: wasmPath, Op: fsnotify.Create})
	if len(l.discovered) != 0 {
		t.Fatalf("wasm manifest must not register as grpc: %v", l.discovered)
	}
	// Remove event for an unknown plugin: no panic, entries cleared.
	l.processManifestChange(nil, fsnotify.Event{Name: badPath, Op: fsnotify.Remove})
	// processFileChange Remove for unknown plugin: Unregister errors internally, no panic.
	l.processFileChange(fsnotify.Event{Name: filepath.Join(dir, "gone.wasm"), Op: fsnotify.Remove})
	// processGRPCBinaryChange with cancelled watchCtx returns early.
	cancelled, cancel2 := context.WithCancel(context.Background())
	cancel2()
	l.watchCtx = cancelled
	l.processGRPCBinaryChange(fsnotify.Event{Name: filepath.Join(dir, "x"), Op: fsnotify.Create})
	// pluginNameForBinaryPath / isGRPCBinaryPath with a known manifest.
	l.manifests["gp"] = &PluginManifest{Name: "gp", Binary: "gp-bin"}
	binPath := filepath.Join(dir, "gp", "gp-bin")
	if !l.isGRPCBinaryPath(binPath) || l.pluginNameForBinaryPath(binPath) != "gp" {
		t.Fatal("grpc binary path recognition failed")
	}
	if l.isGRPCBinaryPath(filepath.Join(dir, "other")) || l.pluginNameForBinaryPath(filepath.Join(dir, "other")) != "" {
		t.Fatal("unknown binary path must not match")
	}
}

func TestWave3VerifyBytesAndReadVerifiedNoVerifier(t *testing.T) {
	dir := t.TempDir()
	l := wave3Loader(t, dir)
	// No verifier configured: verifyBytes is a no-op, readVerified reads.
	path := filepath.Join(dir, "mod.wasm")
	wave3WriteFile(t, path, "payload")
	if err := l.verifyBytes(path, []byte("payload")); err != nil {
		t.Fatalf("verifyBytes without verifier: %v", err)
	}
	data, err := l.readVerified(path)
	if err != nil || string(data) != "payload" {
		t.Fatalf("readVerified=%q %v", data, err)
	}
	if _, err := l.readVerified(filepath.Join(dir, "missing.wasm")); err == nil {
		t.Fatal("readVerified missing must error")
	}
	// startGRPC with a missing binary errors, not panics.
	if _, err := l.startGRPC(context.Background(), filepath.Join(dir, "nope-bin"), &PluginManifest{Name: "x"}); err == nil {
		t.Fatal("startGRPC missing binary must error")
	}
	// loadGRPCPlugin with a missing manifest/binary errors.
	if err := l.loadGRPCPlugin(context.Background(), dir, &PluginManifest{Name: "x", Runtime: "grpc"}); err == nil {
		t.Fatal("loadGRPCPlugin missing binary must error")
	}
	// LoadAll on an empty dir loads nothing.
	empty := wave3Loader(t, t.TempDir())
	n, errs := empty.LoadAll(context.Background())
	if n != 0 || len(errs) != 0 {
		t.Fatalf("LoadAll empty=%d %v", n, errs)
	}
}
