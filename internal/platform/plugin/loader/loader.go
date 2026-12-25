package loader

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"gopkg.in/yaml.v3"

	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/grpc"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
	"github.com/goatkit/goatflow/internal/platform/plugin/wasm"
	pkgplugin "github.com/goatkit/goatflow/pkg/plugin"
)

// PluginManifest is an alias for the shared manifest type.
type PluginManifest = pkgplugin.PluginManifest

// DiscoveredPlugin holds info about a plugin found but not yet loaded.
type DiscoveredPlugin struct {
	// Name is the key the plugin is tracked under. For gRPC plugins it is the
	// manifest name. For WASM plugins it is the file name until the module is
	// loaded, then the name the plugin registered with the manager.
	Name     string
	Path     string // Full path to .wasm file or plugin directory
	Type     string // "wasm" or "grpc"
	Loaded   bool   // Whether it's been loaded
	LoadedAt time.Time
}

// Loader handles discovery and loading of plugins from the filesystem.
type Loader struct {
	pluginDir string
	manager   *plugin.Manager
	logger    *slog.Logger

	// Lazy loading
	mu         sync.RWMutex
	discovered map[string]*DiscoveredPlugin // name -> discovery info

	// gRPC plugin manifests (name -> manifest)
	manifests map[string]*PluginManifest

	lazy bool // If true, don't load on discover

	// verifier checks plugin signatures before a binary is loaded; the zero
	// value (tests) accepts everything.
	verifier signing.Verifier

	// Hot reload
	watcher     *fsnotify.Watcher
	watchCtx    context.Context
	watchCancel context.CancelFunc
	watchMu     sync.Mutex
	debounce    map[string]*time.Timer // Debounce rapid file changes
}

// LoaderOption configures a Loader.
type LoaderOption func(*Loader)

// WithLazyLoading enables lazy loading - plugins are discovered but not loaded until first use.
func WithLazyLoading() LoaderOption {
	return func(l *Loader) {
		l.lazy = true
	}
}

// WithVerifier makes the loader check every gRPC binary and WASM module
// against its .sig file with v before loading it.
func WithVerifier(v signing.Verifier) LoaderOption {
	return func(l *Loader) {
		l.verifier = v
	}
}

// NewLoader creates a plugin loader for the given directory.
func NewLoader(pluginDir string, manager *plugin.Manager, logger *slog.Logger, opts ...LoaderOption) *Loader {
	if logger == nil {
		logger = slog.Default()
	}
	l := &Loader{
		pluginDir:  pluginDir,
		manager:    manager,
		logger:     logger,
		discovered: make(map[string]*DiscoveredPlugin),
		manifests:  make(map[string]*PluginManifest),
		debounce:   make(map[string]*time.Timer),
	}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

// DiscoverAll scans the plugin directory and records available plugins without loading them.
// Discovers both .wasm files and gRPC plugins (directories with plugin.yaml).
func (l *Loader) DiscoverAll() (int, error) {
	// Ensure plugin directory exists
	if _, err := os.Stat(l.pluginDir); os.IsNotExist(err) {
		l.logger.Info("plugin directory does not exist, creating", "path", l.pluginDir)
		if err := os.MkdirAll(l.pluginDir, 0o750); err != nil {
			return 0, fmt.Errorf("create plugin dir: %w", err)
		}
		return 0, nil
	}

	discovered := 0

	l.mu.RLock()
	knownWASM := make(map[string]bool, len(l.discovered))
	for _, d := range l.discovered {
		if d.Type == "wasm" {
			knownWASM[d.Path] = true
		}
	}
	l.mu.RUnlock()

	// Walk for .wasm files
	err := filepath.WalkDir(l.pluginDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return skipHiddenDir(l.pluginDir, path, d)
		}

		ext := strings.ToLower(filepath.Ext(path))
		if ext == ".wasm" {
			// A WASM plugin is only renamed to its registered name once loaded,
			// so an already known file must not be re-added under its file name.
			if knownWASM[path] {
				return nil
			}
			name := strings.TrimSuffix(filepath.Base(path), ".wasm")
			l.mu.Lock()
			l.discovered[name] = &DiscoveredPlugin{
				Name: name,
				Path: path,
				Type: "wasm",
			}
			l.mu.Unlock()
			discovered++
			l.logger.Debug("discovered WASM plugin", "name", name, "path", path)
			plugin.GetLogBuffer().Log(name, "info", fmt.Sprintf("Plugin discovered: %s (type: wasm)", name), nil)
		}
		return nil
	})
	if err != nil {
		return discovered, err
	}

	// Scan top-level directories for plugin.yaml (gRPC plugins)
	grpcCount, grpcErr := l.discoverGRPCPlugins()
	discovered += grpcCount

	if grpcErr != nil {
		return discovered, grpcErr
	}

	return discovered, nil
}

// discoverGRPCPlugins scans for directories containing plugin.yaml.
func (l *Loader) discoverGRPCPlugins() (int, error) {
	entries, err := os.ReadDir(l.pluginDir)
	if err != nil {
		return 0, fmt.Errorf("read plugin dir: %w", err)
	}

	discovered := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		manifestPath := filepath.Join(l.pluginDir, entry.Name(), "plugin.yaml")
		manifest, err := loadManifest(manifestPath)
		if err != nil {
			continue // No valid plugin.yaml, skip
		}

		if manifest.Runtime != "grpc" {
			continue
		}

		if manifest.Name == "" {
			manifest.Name = entry.Name()
		}

		l.mu.Lock()
		l.discovered[manifest.Name] = &DiscoveredPlugin{
			Name: manifest.Name,
			Path: filepath.Join(l.pluginDir, entry.Name()),
			Type: "grpc",
		}
		l.manifests[manifest.Name] = manifest
		l.mu.Unlock()
		discovered++
		l.logger.Debug("discovered gRPC plugin", "name", manifest.Name, "path", filepath.Join(l.pluginDir, entry.Name()))
		plugin.GetLogBuffer().Log(manifest.Name, "info", fmt.Sprintf("Plugin discovered: %s (type: grpc)", manifest.Name), nil)
	}

	return discovered, nil
}

// loadManifest reads and parses a plugin.yaml file.
func loadManifest(path string) (*PluginManifest, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- manifest path is plugin.yaml under the host-configured plugin dir (discovery walk / fsnotify event), not request input
	if err != nil {
		return nil, err
	}
	var m PluginManifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse plugin.yaml: %w", err)
	}
	return &m, nil
}

// Discovered returns the names of discovered (but possibly not loaded) plugins.
// Implements plugin.LazyLoader interface.
func (l *Loader) Discovered() []string {
	l.mu.RLock()
	defer l.mu.RUnlock()

	result := make([]string, 0, len(l.discovered))
	for name := range l.discovered {
		result = append(result, name)
	}
	return result
}

// DiscoveredPlugins returns detailed info about discovered plugins.
func (l *Loader) DiscoveredPlugins() []*DiscoveredPlugin {
	l.mu.RLock()
	defer l.mu.RUnlock()

	result := make([]*DiscoveredPlugin, 0, len(l.discovered))
	for _, d := range l.discovered {
		result = append(result, d)
	}
	return result
}

// Forget removes a plugin from the discovered set so it no longer
// appears in Discovered(). Implements plugin.LazyLoader interface.
// Safe to call after a plugin has been uninstalled — prevents stale
// entries from lingering in the admin UI list.
func (l *Loader) Forget(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.discovered, name)
	delete(l.manifests, name)
}

// EnsureLoaded loads a plugin by name if not already loaded (for lazy loading).
//
// Uses the manager's registry as the source of truth for "already loaded"
// rather than the discovered[].Loaded cache flag. The flag is maintained
// by several disjoint code paths (LoadAll, Reload, the fsnotify Remove
// branch, etc.) and can drift from reality — in particular, some reload/
// replace flows update the manager's registry without touching the flag,
// and vice versa. If EnsureLoaded trusts the flag alone it can either:
//
//   - Treat a not-loaded plugin as loaded and return early (user-visible
//     functionality silently missing from a dashboard/widget call).
//   - Treat an already-loaded plugin as not-loaded and try to spawn a
//     second instance, which collides with the running one (for gRPC
//     plugins that own sockets or long-lived state, the duplicate exits
//     within milliseconds with "acceptAndServe error: timeout waiting
//     for accept"), and leaves the manager's routing in a confused state
//     that loses stateful plugin data.
//
// Checking manager.Get() makes the wrong duplicate-spawn path impossible:
// if the plugin is registered in the manager, it IS loaded, full stop.
// We then refresh the flag so future callers short-circuit cheaply.
func (l *Loader) EnsureLoaded(ctx context.Context, name string) error {
	l.mu.RLock()
	d, exists := l.discovered[name]
	l.mu.RUnlock()

	if !exists {
		return fmt.Errorf("plugin %q not discovered", name)
	}

	// Ground-truth check: is the plugin actually registered in the manager?
	// Disabled plugins are registered too and must not be loaded again.
	if l.manager.IsRegistered(name) {
		// Refresh the cache flag so subsequent fast-path checks hit.
		if !d.Loaded {
			l.mu.Lock()
			d.Loaded = true
			if d.LoadedAt.IsZero() {
				d.LoadedAt = time.Now()
			}
			l.mu.Unlock()
		}
		return nil
	}

	// Not registered. If the cache flag claimed it was loaded, that's a
	// desync we should log — someone unregistered without clearing the
	// flag, or we raced with a reload. Proceed to (re)load.
	if d.Loaded {
		l.logger.Warn("EnsureLoaded: discovered.Loaded=true but manager reports not registered — reloading",
			"name", name, "type", d.Type)
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	// Re-check under the write lock — another goroutine may have won the
	// race and registered the plugin by now.
	if l.manager.IsRegistered(name) {
		d.Loaded = true
		if d.LoadedAt.IsZero() {
			d.LoadedAt = time.Now()
		}
		return nil
	}

	l.logger.Info("lazy loading plugin", "name", name, "type", d.Type)

	switch d.Type {
	case "wasm":
		registered, err := l.loadWASMPlugin(ctx, name, d.Path)
		if err != nil {
			return err
		}
		l.recordWASMLoadedLocked(d.Path, registered)
		return nil
	case "grpc":
		manifest := l.manifests[name]
		if manifest == nil {
			return fmt.Errorf("plugin %q missing manifest", name)
		}
		if err := l.loadGRPCPlugin(ctx, d.Path, manifest); err != nil {
			return err
		}
	default:
		return fmt.Errorf("plugin %q has unknown type %q", name, d.Type)
	}

	d.Loaded = true
	d.LoadedAt = time.Now()
	return nil
}

// recordWASMLoadedLocked tracks the WASM module at path under the name it
// registered with the manager, replacing any entry keyed by its file name.
// Lookups (EnsureLoaded, Reload, Discovered) use registered names, so a
// file-name key would never match the registry and trigger a reload on every
// call. Caller must hold l.mu for writing.
func (l *Loader) recordWASMLoadedLocked(path, name string) {
	for key, d := range l.discovered {
		if d.Type == "wasm" && d.Path == path {
			delete(l.discovered, key)
		}
	}
	l.discovered[name] = &DiscoveredPlugin{
		Name:     name,
		Path:     path,
		Type:     "wasm",
		Loaded:   true,
		LoadedAt: time.Now(),
	}
}

// recordWASMLoaded is recordWASMLoadedLocked for callers not holding l.mu.
func (l *Loader) recordWASMLoaded(path, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordWASMLoadedLocked(path, name)
}

// wasmNameForPath returns the name the WASM plugin at path is tracked under,
// falling back to its file name when the loader has not seen it.
func (l *Loader) wasmNameForPath(path string) string {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for name, d := range l.discovered {
		if d.Type == "wasm" && d.Path == path {
			return name
		}
	}
	return strings.TrimSuffix(filepath.Base(path), ".wasm")
}

// LoadAll discovers and loads all plugins from the plugin directory.
// If lazy loading is enabled, WASM plugins are only discovered (loaded on first call).
// gRPC plugins are always eagerly loaded because they register routes that must
// exist before the HTTP server starts accepting requests.
// Returns the number of successfully loaded/discovered plugins and any errors encountered.
func (l *Loader) LoadAll(ctx context.Context) (int, []error) {
	// If lazy loading, discover all then eagerly load everything anyway.
	// gRPC plugins always need to load at boot for route registration.
	// WASM plugins are also eager-loaded now so any plugin that declares
	// a cascade handler has it registered before the first entity delete —
	// pre-dispatch loading works too, but paying the load cost at boot is
	// cheaper than paying it inside the delete request path. A plugin that
	// really wants to stay deferred should not be discovered in the first
	// place.
	if l.lazy {
		count, err := l.DiscoverAll()
		if err != nil {
			return count, []error{err}
		}
		l.logger.Info("lazy loading enabled", "discovered", count)

		var loadErrors []error
		l.mu.RLock()
		unloaded := make([]*DiscoveredPlugin, 0, len(l.discovered))
		for _, d := range l.discovered {
			if !d.Loaded {
				unloaded = append(unloaded, d)
			}
		}
		l.mu.RUnlock()

		for _, d := range unloaded {
			var loadErr error
			switch d.Type {
			case "grpc":
				manifest := l.manifests[d.Name]
				if manifest == nil {
					continue
				}
				if loadErr = l.loadGRPCPlugin(ctx, d.Path, manifest); loadErr == nil {
					l.mu.Lock()
					d.Loaded = true
					d.LoadedAt = time.Now()
					l.mu.Unlock()
				}
			case "wasm":
				var registered string
				if registered, loadErr = l.loadWASMPlugin(ctx, d.Name, d.Path); loadErr == nil {
					l.recordWASMLoaded(d.Path, registered)
				}
			default:
				continue
			}
			if loadErr != nil {
				l.logger.Error("failed to eager-load plugin", "name", d.Name, "type", d.Type, "error", loadErr)
				loadErrors = append(loadErrors, fmt.Errorf("load %s plugin %s: %w", d.Type, d.Name, loadErr))
				continue
			}
			l.logger.Info("eager-loaded plugin at boot", "name", d.Name, "type", d.Type)
		}

		return count, loadErrors
	}

	var errors []error
	loaded := 0

	// Ensure plugin directory exists
	if _, err := os.Stat(l.pluginDir); os.IsNotExist(err) {
		l.logger.Info("plugin directory does not exist, creating", "path", l.pluginDir)
		if err := os.MkdirAll(l.pluginDir, 0o750); err != nil {
			return 0, []error{fmt.Errorf("create plugin dir: %w", err)}
		}
		return 0, nil
	}

	// Walk the plugin directory for WASM files
	err := filepath.WalkDir(l.pluginDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		// Skip hidden directories (but descend into the rest)
		if d.IsDir() {
			return skipHiddenDir(l.pluginDir, path, d)
		}

		// Load based on file extension
		ext := strings.ToLower(filepath.Ext(path))
		switch ext {
		case ".wasm":
			name := strings.TrimSuffix(filepath.Base(path), ".wasm")
			registered, err := l.loadWASMPlugin(ctx, name, path)
			if err != nil {
				l.mu.Lock()
				l.discovered[name] = &DiscoveredPlugin{Name: name, Path: path, Type: "wasm"}
				l.mu.Unlock()
				errors = append(errors, fmt.Errorf("load %s: %w", filepath.Base(path), err))
			} else {
				l.recordWASMLoaded(path, registered)
				loaded++
			}
		case ".zip":
			// TODO: Extract and load plugin package
			l.logger.Debug("skipping zip package (not yet implemented)", "path", path)
		}

		return nil
	})

	if err != nil {
		errors = append(errors, fmt.Errorf("walk plugin dir: %w", err))
	}

	// Load gRPC plugins from directories with plugin.yaml
	grpcLoaded, grpcErrors := l.loadGRPCPlugins(ctx)
	loaded += grpcLoaded
	errors = append(errors, grpcErrors...)

	return loaded, errors
}

// loadGRPCPlugins discovers and loads all gRPC plugins.
func (l *Loader) loadGRPCPlugins(ctx context.Context) (int, []error) {
	entries, err := os.ReadDir(l.pluginDir)
	if err != nil {
		return 0, []error{fmt.Errorf("read plugin dir for gRPC: %w", err)}
	}

	loaded := 0
	var errors []error

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		pluginDir := filepath.Join(l.pluginDir, entry.Name())
		manifestPath := filepath.Join(pluginDir, "plugin.yaml")

		manifest, err := loadManifest(manifestPath)
		if err != nil {
			continue // No valid plugin.yaml, skip
		}

		if manifest.Runtime != "grpc" {
			continue
		}

		if manifest.Name == "" {
			manifest.Name = entry.Name()
		}

		l.mu.Lock()
		l.manifests[manifest.Name] = manifest
		l.mu.Unlock()

		if err := l.loadGRPCPlugin(ctx, pluginDir, manifest); err != nil {
			errors = append(errors, fmt.Errorf("load gRPC plugin %s: %w", manifest.Name, err))
		} else {
			l.mu.Lock()
			l.discovered[manifest.Name] = &DiscoveredPlugin{
				Name:     manifest.Name,
				Path:     pluginDir,
				Type:     "grpc",
				Loaded:   true,
				LoadedAt: time.Now(),
			}
			l.mu.Unlock()
			loaded++
		}
	}

	return loaded, errors
}

// grpcBinaryPath is the plugin binary named by manifest, relative paths
// resolved against the plugin directory.
func grpcBinaryPath(pluginDir string, manifest *PluginManifest) string {
	binaryPath := manifest.Binary
	if binaryPath == "" {
		binaryPath = manifest.Name
	}
	if !filepath.IsAbs(binaryPath) {
		binaryPath = filepath.Join(pluginDir, binaryPath)
	}
	return binaryPath
}

// pluginStarter starts one instance of a plugin under policy.
type pluginStarter func(ctx context.Context, policy plugin.ResourcePolicy) (plugin.Plugin, error)

// startPlugin starts a plugin under the policy resolved from what is known
// before it runs: its name and declarations so far. Its registration may
// resolve to other launch limits (its own declarations, or a stored policy
// under the name it registers with); then the first instance is shut down
// and the plugin started once more under those. limits selects the launch
// limits the runtime applies.
func (l *Loader) startPlugin(ctx context.Context, name string, declared *plugin.ResourceRequest,
	limits func(plugin.ResourcePolicy) plugin.LaunchLimits, start pluginStarter) (plugin.Plugin, error) {
	policy := l.manager.ResolvePolicy(name, declared)
	p, err := start(ctx, policy)
	if err != nil {
		return nil, err
	}
	reg := p.GKRegister()
	resolved := l.manager.ResolvePolicy(reg.Name, reg.Resources)
	from, to := limits(policy), limits(resolved)
	if from == to {
		return p, nil
	}
	l.logger.Info("restarting plugin under its resolved limits", "name", reg.Name,
		"memory_mb", to.MemoryMB, "cpu_millis", to.CPUMillis, "network", to.Network,
		"started_memory_mb", from.MemoryMB, "started_cpu_millis", from.CPUMillis, "started_network", from.Network)
	plugin.GetLogBuffer().Log(reg.Name, "info", "Plugin restarted under its resolved resource limits", map[string]any{
		"memory_mb": to.MemoryMB, "cpu_millis": to.CPUMillis, "network": to.Network,
	})
	if err := p.Shutdown(ctx); err != nil {
		l.logger.Warn("failed to shut down plugin before restart", "name", reg.Name, "error", err)
	}
	return start(ctx, resolved)
}

// verifyBytes checks data — the exact bytes read from path — against
// path+".sig" when signatures are required. Verifying the in-memory bytes
// rather than re-reading path closes the TOCTOU window between a Check
// and the subsequent load/exec of a possibly replaced file.
func (l *Loader) verifyBytes(path string, data []byte) error {
	if !l.verifier.Required {
		return nil
	}
	sigData, err := os.ReadFile(signing.DefaultSignaturePath(path)) // #nosec G304 -- .sig path is the plugin file + ".sig"
	if err != nil {
		return fmt.Errorf("%w: %s is not signed (no %s) and plugin signatures are required; "+
			"set GOATFLOW_REQUIRE_SIGNATURES=0 only on a development system", signing.ErrUntrusted, filepath.Base(path), filepath.Base(signing.DefaultSignaturePath(path)))
	}
	signature, err := hex.DecodeString(strings.TrimSpace(string(sigData)))
	if err != nil {
		return fmt.Errorf("invalid signature format: %w", err)
	}
	if len(signature) != ed25519.SignatureSize {
		return fmt.Errorf("invalid signature length: expected %d, got %d", ed25519.SignatureSize, len(signature))
	}
	hash := sha256.Sum256(data)
	for _, key := range l.verifier.Keys {
		if ed25519.Verify(key, hash[:], signature) {
			return nil
		}
	}
	return fmt.Errorf("%w: no matching trusted key", signing.ErrUntrusted)
}

// readVerified reads path once and verifies the signature over those
// exact bytes, so the caller loads only verified content.
func (l *Loader) readVerified(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- plugin path discovered under the host-configured plugin dir
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if err := l.verifyBytes(path, data); err != nil {
		return nil, err
	}
	return data, nil
}

// startGRPC starts a gRPC plugin process under its resolved limits. The
// binary's signature is checked over the exact bytes loaded, before every
// start (boot, upload, hot reload and health-check restart all come
// through here).
func (l *Loader) startGRPC(ctx context.Context, binaryPath string, manifest *PluginManifest) (plugin.Plugin, error) {
	return l.startPlugin(ctx, manifest.Name, manifest.Resources, plugin.ResourcePolicy.Launch,
		func(_ context.Context, policy plugin.ResourcePolicy) (plugin.Plugin, error) {
			data, err := l.readVerified(binaryPath)
			if err != nil {
				return nil, fmt.Errorf("signature check failed for %s: %w", manifest.Name, err)
			}
			// The plugin is exec'd by path, so materialise the verified
			// bytes to a private temp file and exec that; the original
			// path is never re-read after verification. The temp file is
			// removed once the process has spawned (Linux keeps the
			// unlinked image alive for the running process).
			tmp, err := os.CreateTemp("", "goatflow-plugin-*")
			if err != nil {
				return nil, fmt.Errorf("stage verified plugin binary: %w", err)
			}
			defer func() { _ = os.Remove(tmp.Name()) }()
			if _, err := tmp.Write(data); err != nil {
				_ = tmp.Close()
				return nil, fmt.Errorf("stage verified plugin binary: %w", err)
			}
			if err := tmp.Chmod(0o700); err != nil {
				_ = tmp.Close()
				return nil, fmt.Errorf("stage verified plugin binary: %w", err)
			}
			if err := tmp.Close(); err != nil {
				return nil, fmt.Errorf("stage verified plugin binary: %w", err)
			}
			gp, err := grpc.LoadGRPCPlugin(tmp.Name(), manifest.Name, policy)
			if err != nil {
				return nil, err
			}
			// plugin.yaml declarations stand in for a registration without any.
			gp.SetDeclaredResources(manifest.Resources)
			return gp, nil
		})
}

// wasmLaunchLimits is the part of the launch limits a WASM runtime applies.
// CPUMillis is recorded here (so startPlugin relaunches when it changes and
// the resolved policy carries it) but the WASM runtime has no CPU-throttle
// option — LoadFromFile offers memory and call-timeout only. The effective
// bound today is therefore the per-call timeout (see startWASM); enforcing
// CPUMillis for WASM would need a runtime fuel/step budget. gRPC plugins,
// by contrast, get a real CPU limit via the launcher/cgroup.
func wasmLaunchLimits(policy plugin.ResourcePolicy) plugin.LaunchLimits {
	l := policy.Launch()
	return plugin.LaunchLimits{MemoryMB: l.MemoryMB, CPUMillis: l.CPUMillis}
}

// startWASM loads a WASM module under its resolved limits, checking its
// signature over the exact bytes loaded. name is what the loader knows
// the plugin as before the module reports its own.
func (l *Loader) startWASM(ctx context.Context, name, path string) (plugin.Plugin, error) {
	return l.startPlugin(ctx, name, nil, wasmLaunchLimits,
		func(ctx context.Context, policy plugin.ResourcePolicy) (plugin.Plugin, error) {
			data, err := l.readVerified(path)
			if err != nil {
				return nil, fmt.Errorf("signature check failed for WASM plugin %s: %w", filepath.Base(path), err)
			}
			wp, err := wasm.Load(ctx, data,
				wasm.WithMemoryLimitMB(policy.Launch().MemoryMB),
				wasm.WithCallTimeout(plugin.LimitDuration(policy.CallTimeout, plugin.DefaultCallTimeout)))
			if err != nil {
				return nil, err
			}
			return wp, nil
		})
}

// loadGRPCPlugin loads a single gRPC plugin from its directory.
func (l *Loader) loadGRPCPlugin(ctx context.Context, pluginDir string, manifest *PluginManifest) error {
	binaryPath := grpcBinaryPath(pluginDir, manifest)

	// Check binary exists and is executable
	info, err := os.Stat(binaryPath)
	if err != nil {
		return fmt.Errorf("binary not found at %s: %w", binaryPath, err)
	}
	if info.Mode()&0111 == 0 {
		return fmt.Errorf("binary %s is not executable", binaryPath)
	}

	l.logger.Info("loading gRPC plugin", "name", manifest.Name, "binary", binaryPath)

	gp, err := l.startGRPC(ctx, binaryPath, manifest)
	if err != nil {
		return fmt.Errorf("load gRPC plugin: %w", err)
	}

	if err := l.manager.Register(ctx, gp); err != nil {
		if shutdownErr := gp.Shutdown(ctx); shutdownErr != nil {
			l.logger.Warn("failed to shut down gRPC plugin after register error", "name", manifest.Name, "error", shutdownErr)
		}
		return fmt.Errorf("register gRPC plugin: %w", err)
	}

	l.logger.Info("loaded gRPC plugin",
		"name", manifest.Name,
		"version", manifest.Version,
	)

	plugin.GetLogBuffer().Log(manifest.Name, "info", fmt.Sprintf("Plugin loaded: %s", manifest.Name), nil)
	return nil
}

// loadWASMPlugin loads a single WASM plugin file and returns the name it
// registered with the manager. name is what the loader tracks it as so far.
func (l *Loader) loadWASMPlugin(ctx context.Context, name, path string) (string, error) {
	l.logger.Info("loading WASM plugin", "path", path)

	// Load the WASM module
	wp, err := l.startWASM(ctx, name, path)
	if err != nil {
		return "", fmt.Errorf("load wasm: %w", err)
	}

	// Get the manifest to log what we loaded
	manifest := wp.GKRegister()
	l.logger.Info("loaded plugin",
		"name", manifest.Name,
		"version", manifest.Version,
		"routes", len(manifest.Routes),
		"widgets", len(manifest.Widgets),
		"jobs", len(manifest.Jobs),
	)

	// Register with the manager
	if err := l.manager.Register(ctx, wp); err != nil {
		// Shutdown the plugin if registration fails
		if shutdownErr := wp.Shutdown(ctx); shutdownErr != nil {
			l.logger.Warn("failed to shut down WASM plugin after register error", "name", manifest.Name, "error", shutdownErr)
		}
		return "", fmt.Errorf("register: %w", err)
	}

	plugin.GetLogBuffer().Log(manifest.Name, "info", fmt.Sprintf("Plugin loaded: %s", manifest.Name), nil)
	return manifest.Name, nil
}

// LoadWASM loads a single WASM plugin by name (without .wasm extension).
func (l *Loader) LoadWASM(ctx context.Context, name string) error {
	path := filepath.Join(l.pluginDir, name+".wasm")
	_, err := l.loadWASMPlugin(ctx, name, path)
	return err
}

// LoadWASMFromPath loads a WASM plugin from an arbitrary path.
func (l *Loader) LoadWASMFromPath(ctx context.Context, path string) error {
	_, err := l.loadWASMPlugin(ctx, l.wasmNameForPath(path), path)
	return err
}

// Unload unloads a plugin by name.
func (l *Loader) Unload(ctx context.Context, name string) error {
	err := l.manager.Unregister(ctx, name)
	if err == nil {
		plugin.GetLogBuffer().Log(name, "info", fmt.Sprintf("Plugin unloaded: %s", name), nil)
	}
	return err
}

// Reload unloads and reloads a plugin by name using atomic replacement to avoid race conditions.
func (l *Loader) Reload(ctx context.Context, name string) error {
	l.mu.RLock()
	d, exists := l.discovered[name]
	manifest := l.manifests[name]
	l.mu.RUnlock()

	if !exists {
		// Fall back to legacy WASM reload for backwards compatibility
		return l.reloadWASM(ctx, name)
	}

	// Load the new plugin version first
	var newPlugin plugin.Plugin
	var err error

	switch d.Type {
	case "wasm":
		newPlugin, err = l.startWASM(ctx, name, d.Path)
		if err != nil {
			return fmt.Errorf("failed to load new WASM plugin: %w", err)
		}
	case "grpc":
		if manifest == nil {
			return fmt.Errorf("plugin %q missing manifest", name)
		}
		newPlugin, err = l.startGRPC(ctx, grpcBinaryPath(d.Path, manifest), manifest)
		if err != nil {
			return fmt.Errorf("failed to load new gRPC plugin: %w", err)
		}
	default:
		return fmt.Errorf("unknown plugin type %q", d.Type)
	}

	// Check if plugin is currently registered (a disabled one included)
	if l.manager.IsRegistered(name) {
		// Use atomic replacement to avoid race conditions
		if err := l.manager.ReplacePlugin(ctx, name, newPlugin); err != nil {
			// Shutdown the new plugin since replacement failed
			if shutdownErr := newPlugin.Shutdown(ctx); shutdownErr != nil {
				l.logger.Warn("failed to shut down replacement plugin", "name", name, "error", shutdownErr)
			}
			return fmt.Errorf("atomic replacement failed: %w", err)
		}
	} else {
		// Plugin not currently registered, just register the new one
		if err := l.manager.Register(ctx, newPlugin); err != nil {
			if shutdownErr := newPlugin.Shutdown(ctx); shutdownErr != nil {
				l.logger.Warn("failed to shut down new plugin after register error", "name", name, "error", shutdownErr)
			}
			return fmt.Errorf("register new plugin: %w", err)
		}
	}

	return nil
}

// LoadOrReload re-discovers plugins and then loads or reloads the named plugin.
// Use after uploading a new plugin to ensure it's picked up even if it wasn't
// present at startup.
func (l *Loader) LoadOrReload(ctx context.Context, name string) error {
	// Re-discover to pick up newly uploaded plugins
	if _, err := l.DiscoverAll(); err != nil {
		return fmt.Errorf("re-discover: %w", err)
	}

	// Also update the fsnotify watcher for new subdirectories
	l.watchMu.Lock()
	watcher := l.watcher
	l.watchMu.Unlock()
	if watcher != nil {
		pluginSubDir := filepath.Join(l.pluginDir, name)
		if info, err := os.Stat(pluginSubDir); err == nil && info.IsDir() {
			if err := watcher.Add(pluginSubDir); err != nil {
				l.logger.Warn("failed to watch plugin dir", "path", pluginSubDir, "error", err)
			}
		}
	}

	return l.Reload(ctx, name)
}

// reloadWASM is the legacy reload path for WASM plugins not yet discovered.
func (l *Loader) reloadWASM(ctx context.Context, name string) error {
	path := filepath.Join(l.pluginDir, name+".wasm")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return fmt.Errorf("plugin file not found: %s", path)
	}

	if _, exists := l.manager.Get(name); exists {
		if err := l.manager.Unregister(ctx, name); err != nil {
			return fmt.Errorf("unload: %w", err)
		}
	}

	_, err := l.loadWASMPlugin(ctx, name, path)
	return err
}

// WatchDir sets up a file watcher for hot reload.
// Watches for .wasm file changes and gRPC binary changes (via plugin.yaml).
func (l *Loader) WatchDir(ctx context.Context) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create watcher: %w", err)
	}

	l.watchMu.Lock()
	l.watcher = watcher
	l.watchCtx, l.watchCancel = context.WithCancel(ctx)
	w := l.watcher
	wc := l.watchCtx
	l.watchMu.Unlock()

	// Watch the main plugin directory
	if err := watcher.Add(l.pluginDir); err != nil {
		_ = watcher.Close()
		return fmt.Errorf("watch plugin dir: %w", err)
	}

	// Also watch subdirectories (for gRPC plugin binaries and WASM in folders)
	// Callback never returns an error, so WalkDir cannot fail.
	_ = filepath.WalkDir(l.pluginDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if skip := skipHiddenDir(l.pluginDir, path, d); skip != nil {
			return skip
		}
		if err := watcher.Add(path); err != nil {
			l.logger.Warn("failed to watch plugin subdir", "path", path, "error", err)
		}
		return nil
	})

	l.logger.Info("🔄 hot reload enabled", "path", l.pluginDir)

	go l.watchLoop(w, wc)
	return nil
}

// StopWatch stops the file watcher.
func (l *Loader) StopWatch() {
	l.watchMu.Lock()
	defer l.watchMu.Unlock()

	if l.watchCancel != nil {
		l.watchCancel()
	}
	if l.watcher != nil {
		_ = l.watcher.Close()
		l.watcher = nil
	}
}

// watchLoop processes file system events.
// watcher and watchCtx are captured at goroutine spawn time under watchMu so
// that StopWatch (which mutates l.watcher/l.watchCtx) cannot race with reads
// here.
func (l *Loader) watchLoop(watcher *fsnotify.Watcher, watchCtx context.Context) {
	if watcher == nil {
		return
	}
	events := watcher.Events
	errors := watcher.Errors
	for {
		select {
		case <-watchCtx.Done():
			return

		case event, ok := <-events:
			if !ok {
				return
			}
			l.handleFSEvent(watcher, event)

		case err, ok := <-errors:
			if !ok {
				return
			}
			l.logger.Error("watcher error", "error", err)
		}
	}
}

// handleFSEvent processes a single file system event with debouncing.
// watcher is the captured watcher passed down from watchLoop, so reads here
// never race with StopWatch (which nils l.watcher under watchMu).
func (l *Loader) handleFSEvent(watcher *fsnotify.Watcher, event fsnotify.Event) {
	path := event.Name
	baseName := filepath.Base(path)

	if inHiddenDir(l.pluginDir, path) {
		return
	}

	// New subdirectory created — watch it and check for plugin.yaml
	if event.Op&fsnotify.Create != 0 {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			if watcher != nil {
				if err := watcher.Add(path); err != nil {
					l.logger.Warn("failed to watch new plugin subdir", "path", path, "error", err)
				}
			}
			// Check if the new directory already contains a plugin.yaml
			manifestPath := filepath.Join(path, "plugin.yaml")
			if _, err := os.Stat(manifestPath); err == nil {
				l.handleFSEvent(watcher, fsnotify.Event{
					Name: manifestPath,
					Op:   fsnotify.Create,
				})
			}
			return
		}
	}

	// Check if this is a WASM file
	isWASM := strings.HasSuffix(strings.ToLower(baseName), ".wasm")

	// Check if this is a gRPC plugin binary change
	isGRPC := l.isGRPCBinaryPath(path)

	// Check if a new plugin.yaml was added (new gRPC plugin)
	isManifest := baseName == "plugin.yaml"

	if !isWASM && !isGRPC && !isManifest {
		return
	}

	// Debounce rapid changes (e.g., during build)
	l.watchMu.Lock()
	if timer, exists := l.debounce[path]; exists {
		timer.Stop()
	}
	l.debounce[path] = time.AfterFunc(500*time.Millisecond, func() {
		if isManifest {
			l.processManifestChange(watcher, event)
		} else if isGRPC {
			l.processGRPCBinaryChange(event)
		} else {
			l.processFileChange(event)
		}
	})
	l.watchMu.Unlock()
}

// isGRPCBinaryPath checks if the changed file is a known gRPC plugin binary.
func (l *Loader) isGRPCBinaryPath(path string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()

	for _, manifest := range l.manifests {
		binaryName := manifest.Binary
		if binaryName == "" {
			binaryName = manifest.Name
		}

		// Check if this path matches any known gRPC binary
		dir := filepath.Dir(path)
		pluginDir := filepath.Join(l.pluginDir, manifest.Name)

		// Match by directory + binary name
		if dir == pluginDir && filepath.Base(path) == filepath.Base(binaryName) {
			return true
		}

		// Also match by full resolved path
		resolvedBinary := binaryName
		if !filepath.IsAbs(resolvedBinary) {
			resolvedBinary = filepath.Join(pluginDir, resolvedBinary)
		}
		if path == resolvedBinary {
			return true
		}
	}

	return false
}

// pluginNameForBinaryPath returns the plugin name for a gRPC binary path.
func (l *Loader) pluginNameForBinaryPath(path string) string {
	l.mu.RLock()
	defer l.mu.RUnlock()

	for name, manifest := range l.manifests {
		binaryName := manifest.Binary
		if binaryName == "" {
			binaryName = manifest.Name
		}

		dir := filepath.Dir(path)
		pluginDir := filepath.Join(l.pluginDir, name)

		if dir == pluginDir && filepath.Base(path) == filepath.Base(binaryName) {
			return name
		}

		resolvedBinary := binaryName
		if !filepath.IsAbs(resolvedBinary) {
			resolvedBinary = filepath.Join(pluginDir, resolvedBinary)
		}
		if path == resolvedBinary {
			return name
		}
	}

	return ""
}

// processManifestChange handles plugin.yaml create/modify events.
func (l *Loader) processManifestChange(watcher *fsnotify.Watcher, event fsnotify.Event) {
	path := event.Name
	pluginDir := filepath.Dir(path)

	switch {
	case event.Op&(fsnotify.Create|fsnotify.Write) != 0:
		manifest, err := loadManifest(path)
		if err != nil {
			l.logger.Error("failed to parse new plugin.yaml", "path", path, "error", err)
			return
		}

		if manifest.Runtime != "grpc" {
			return
		}

		if manifest.Name == "" {
			manifest.Name = filepath.Base(pluginDir)
		}

		l.logger.Info("🔌 new gRPC plugin detected", "name", manifest.Name)

		l.mu.Lock()
		l.manifests[manifest.Name] = manifest
		l.discovered[manifest.Name] = &DiscoveredPlugin{
			Name: manifest.Name,
			Path: pluginDir,
			Type: "grpc",
		}
		l.mu.Unlock()

		// Try to load it
		if err := l.loadGRPCPlugin(l.watchCtx, pluginDir, manifest); err != nil {
			l.logger.Error("failed to load new gRPC plugin", "name", manifest.Name, "error", err)
		} else {
			l.mu.Lock()
			d := l.discovered[manifest.Name]
			d.Loaded = true
			d.LoadedAt = time.Now()
			l.mu.Unlock()
			l.logger.Info("✅ gRPC plugin loaded", "name", manifest.Name)
		}

		// Watch the plugin subdirectory for binary changes
		if watcher != nil {
			if err := watcher.Add(pluginDir); err != nil {
				l.logger.Warn("failed to watch plugin dir", "path", pluginDir, "error", err)
			}
		}

	case event.Op&fsnotify.Remove != 0:
		// plugin.yaml removed — unload the plugin
		name := filepath.Base(pluginDir)

		l.mu.RLock()
		// Try to find by directory name matching a known plugin
		for n, d := range l.discovered {
			if d.Path == pluginDir {
				name = n
				break
			}
		}
		l.mu.RUnlock()

		l.logger.Info("🗑️ gRPC plugin manifest removed", "name", name)
		if err := l.manager.Unregister(l.watchCtx, name); err != nil {
			l.logger.Warn("failed to unregister removed gRPC plugin", "name", name, "error", err)
		}

		l.mu.Lock()
		delete(l.discovered, name)
		delete(l.manifests, name)
		l.mu.Unlock()
	}

	// Clean up debounce timer
	l.watchMu.Lock()
	delete(l.debounce, event.Name)
	l.watchMu.Unlock()
}

// processGRPCBinaryChange handles gRPC plugin binary create/modify events.
func (l *Loader) processGRPCBinaryChange(event fsnotify.Event) {
	// Check if watch context is cancelled before processing
	select {
	case <-l.watchCtx.Done():
		return
	default:
	}

	name := l.pluginNameForBinaryPath(event.Name)
	if name == "" {
		return
	}

	switch {
	case event.Op&(fsnotify.Create|fsnotify.Write) != 0:
		l.logger.Info("🔄 gRPC plugin binary changed, reloading", "name", name)
		if err := l.Reload(l.watchCtx, name); err != nil {
			l.logger.Error("failed to reload gRPC plugin", "name", name, "error", err)
		} else {
			l.mu.Lock()
			if d, ok := l.discovered[name]; ok {
				d.Loaded = true
				d.LoadedAt = time.Now()
			}
			l.mu.Unlock()
			l.logger.Info("✅ gRPC plugin reloaded", "name", name)
		}

	case event.Op&fsnotify.Remove != 0:
		l.logger.Info("🗑️ gRPC plugin binary removed", "name", name)
		if err := l.manager.Unregister(l.watchCtx, name); err != nil {
			l.logger.Warn("failed to unregister gRPC plugin", "name", name, "error", err)
		}

		l.mu.Lock()
		if d, ok := l.discovered[name]; ok {
			d.Loaded = false
		}
		l.mu.Unlock()
	}

	// Clean up debounce timer
	l.watchMu.Lock()
	delete(l.debounce, event.Name)
	l.watchMu.Unlock()
}

// processFileChange handles WASM file changes (original behaviour).
func (l *Loader) processFileChange(event fsnotify.Event) {
	path := event.Name
	name := l.wasmNameForPath(path)

	switch {
	case event.Op&fsnotify.Create == fsnotify.Create:
		l.logger.Info("🔌 new plugin detected", "name", name)
		if registered, err := l.loadWASMPlugin(l.watchCtx, name, path); err != nil {
			l.logger.Error("failed to load new plugin", "name", name, "error", err)
		} else {
			l.recordWASMLoaded(path, registered)
			l.logger.Info("✅ plugin loaded", "name", registered)
		}

	case event.Op&fsnotify.Write == fsnotify.Write:
		l.logger.Info("🔄 plugin modified, reloading", "name", name)
		if err := l.Reload(l.watchCtx, name); err != nil {
			l.logger.Error("failed to reload plugin", "name", name, "error", err)
		} else {
			l.logger.Info("✅ plugin reloaded", "name", name)
		}

	case event.Op&fsnotify.Remove == fsnotify.Remove:
		l.logger.Info("🗑️ plugin removed", "name", name)
		if err := l.manager.Unregister(l.watchCtx, name); err != nil {
			l.logger.Warn("failed to unregister removed plugin", "name", name, "error", err)
		}

	case event.Op&fsnotify.Rename == fsnotify.Rename:
		// Treat rename as remove (the new name will trigger a Create)
		l.logger.Info("🔄 plugin renamed/moved", "name", name)
		if err := l.manager.Unregister(l.watchCtx, name); err != nil {
			l.logger.Warn("failed to unregister renamed plugin", "name", name, "error", err)
		}
	}

	// Clean up debounce timer
	l.watchMu.Lock()
	delete(l.debounce, path)
	l.watchMu.Unlock()
}

// skipHiddenDir returns fs.SkipDir for a dot-prefixed directory below root,
// such as the marketplace's .gk-staging-* dirs, which hold half-installed
// plugin versions the loader must not pick up. Other directories return nil.
func skipHiddenDir(root, path string, d fs.DirEntry) error {
	if path != root && strings.HasPrefix(d.Name(), ".") {
		return fs.SkipDir
	}
	return nil
}

// inHiddenDir reports whether path is, or lies under, a dot-prefixed entry
// below root (see skipHiddenDir).
func inHiddenDir(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}
