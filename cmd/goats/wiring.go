package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/goatkit/goatflow/internal/api"
	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/email/inbound/connector"
	"github.com/goatkit/goatflow/internal/platform/notifications"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	pluginloader "github.com/goatkit/goatflow/internal/platform/plugin/loader"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/services/scheduler"
)

// This file holds the heavyweight startup steps that main() used to
// inline after prepareStartup. Each step takes its side-effecting
// collaborators as injectable dependencies so ordering, failure
// short-circuiting and gating can be tested without a live database,
// Redis, plugin directory or SMTP server. The defaults reproduce the
// original calls exactly, in the original order.

// ---------------------------------------------------------------------------
// Template renderer
// ---------------------------------------------------------------------------

// templateDeps are the injectable seams of loadTemplateRenderer.
type templateDeps struct {
	Getenv      func(string) string
	Stat        func(string) (os.FileInfo, error)
	NewRenderer func(string) (*shared.TemplateRenderer, error)
	SetGlobal   func(*shared.TemplateRenderer)
}

func (d templateDeps) withDefaults() templateDeps {
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.Stat == nil {
		d.Stat = os.Stat
	}
	if d.NewRenderer == nil {
		d.NewRenderer = shared.NewTemplateRenderer
	}
	if d.SetGlobal == nil {
		d.SetGlobal = shared.SetGlobalRenderer
	}
	return d
}

// loadTemplateRenderer resolves the template directory, builds a
// renderer and installs it as the global renderer. The global is set
// only after the renderer is built successfully, so a failure never
// leaves a half-initialised renderer visible to handlers. The returned
// error is ready to log as "FATAL: %v" (the renderer failure keeps the
// historical "failed to initialize template renderer (dir=%s)" wording).
func loadTemplateRenderer(deps templateDeps) (string, *shared.TemplateRenderer, error) {
	deps = deps.withDefaults()
	dir, err := resolveTemplateDir(deps.Getenv, deps.Stat)
	if err != nil {
		return "", nil, err
	}
	renderer, err := deps.NewRenderer(dir)
	if err != nil {
		return dir, nil, fmt.Errorf("failed to initialize template renderer (dir=%s): %w", dir, err)
	}
	deps.SetGlobal(renderer)
	return dir, renderer, nil
}

// ---------------------------------------------------------------------------
// Email transport
// ---------------------------------------------------------------------------

// emailTransportDeps are the injectable seams of initEmailTransport.
type emailTransportDeps struct {
	GetConfig   func() *config.Config
	NewProvider func(*config.EmailConfig) notifications.EmailProvider
	SetProvider func(notifications.EmailProvider)
}

func (d emailTransportDeps) withDefaults() emailTransportDeps {
	if d.GetConfig == nil {
		d.GetConfig = config.Get
	}
	if d.NewProvider == nil {
		d.NewProvider = notifications.NewSMTPProvider
	}
	if d.SetProvider == nil {
		d.SetProvider = notifications.SetEmailProvider
	}
	return d
}

// emailTransportConfigured reports whether an SMTP provider should be
// installed: the feature must be enabled and a usable address must be
// configured. A host without a port (or a whitespace-only host) used
// to install a provider that failed every send with "host:0"; such
// configurations are now treated as unconfigured, as before only the
// Enabled/Host checks were made.
func emailTransportConfigured(cfg *config.Config) bool {
	return cfg != nil && cfg.Email.Enabled && strings.TrimSpace(cfg.Email.SMTP.Host) != "" && cfg.Email.SMTP.Port > 0
}

// initEmailTransport installs the SMTP email provider when the
// configuration calls for it and reports whether one was installed.
// The provider is constructed before it is installed, and neither step
// runs for an unconfigured transport.
func initEmailTransport(deps emailTransportDeps) bool {
	deps = deps.withDefaults()
	cfg := deps.GetConfig()
	if !emailTransportConfigured(cfg) {
		log.Println("⚠️  Email provider not configured - notifications disabled")
		return false
	}
	deps.SetProvider(deps.NewProvider(&cfg.Email))
	log.Println("📧 Email provider initialized (SMTP)")
	return true
}

// ---------------------------------------------------------------------------
// Plugin loading
// ---------------------------------------------------------------------------

// pluginLoader is the subset of *pluginloader.Loader startup needs.
// It satisfies plugin.LazyLoader and plugin.Restarter, so a loader
// implementing it can be wired into the manager directly.
type pluginLoader interface {
	LoadAll(ctx context.Context) (int, []error)
	WatchDir(ctx context.Context) error
	StopWatch()
	LoadOrReload(ctx context.Context, name string) error
	Unload(ctx context.Context, name string) error
	EnsureLoaded(ctx context.Context, name string) error
	Discovered() []string
	Forget(name string)
	Reload(ctx context.Context, name string) error
}

// pluginManager is the subset of *plugin.Manager startup needs.
type pluginManager interface {
	SetLazyLoader(plugin.LazyLoader)
	SetRestarter(plugin.Restarter)
	StartHealthChecker(interval, probeTimeout time.Duration) func()
}

// pluginLoadDeps are the injectable seams of loadPlugins. NewLoader
// must be supplied by the caller: the real loader needs the concrete
// *plugin.Manager, which only run() has.
type pluginLoadDeps struct {
	Getenv            func(string) string
	SyncBundled       func(string, string) (pluginloader.BundledSyncResult, error)
	NewVerifier       func() (signing.Verifier, error)
	NewLoader         func(pluginDir string, opts ...pluginloader.LoaderOption) pluginLoader
	SetPluginDir      func(string)
	SetPluginVerifier func(signing.Verifier)
	SetPluginReloader func(func(context.Context, string) error)
	SetPluginUnloader func(func(context.Context, string) error)
}

func (d pluginLoadDeps) withDefaults() pluginLoadDeps {
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.SyncBundled == nil {
		d.SyncBundled = pluginloader.SyncBundledPlugins
	}
	if d.NewVerifier == nil {
		d.NewVerifier = signing.VerifierFromEnv
	}
	if d.SetPluginDir == nil {
		d.SetPluginDir = api.SetPluginDir
	}
	if d.SetPluginVerifier == nil {
		d.SetPluginVerifier = api.SetPluginVerifier
	}
	if d.SetPluginReloader == nil {
		d.SetPluginReloader = api.SetPluginReloader
	}
	if d.SetPluginUnloader == nil {
		d.SetPluginUnloader = api.SetPluginUnloader
	}
	return d
}

// pluginLoadResult carries what run() still needs after loadPlugins:
// the loader (for StopWatch at shutdown) and the health-checker stop
// function (deferred by the caller).
type pluginLoadResult struct {
	Loader     pluginLoader
	PluginDir  string
	Loaded     int
	LoadErrs   []error
	HealthStop func()
}

// loadPlugins performs plugin startup in the original order: sync
// bundled plugins into the (possibly volume-backed) plugin dir, set
// the plugin dir, resolve the signature verifier, build the loader,
// load every plugin, wire reload/unload/lazy loading, enable hot
// reload and start the health checker. A bundled-sync error and
// individual load errors are non-fatal (logged); a verifier error is
// fatal and aborts before any loader is built. HealthStop is nil when
// health checking is disabled.
func loadPlugins(mgr pluginManager, configDir string, deps pluginLoadDeps) (*pluginLoadResult, error) {
	deps = deps.withDefaults()

	pluginDir := resolvePluginDir(deps.Getenv, configDir)
	bundledDir := resolveBundledPluginDir(deps.Getenv)
	bundledSync, err := deps.SyncBundled(bundledDir, pluginDir)
	if err != nil {
		slog.Warn("bundled plugin sync failed", "error", err)
	}
	if len(bundledSync.Updated) > 0 {
		slog.Info("installed bundled plugin files from this release", "files", bundledSync.Updated)
	}
	if len(bundledSync.Kept) > 0 {
		slog.Warn("kept locally changed bundled plugin files; this release ships other versions (delete a file to get the bundled one)",
			"plugin_dir", pluginDir, "files", bundledSync.Kept)
	}
	deps.SetPluginDir(pluginDir)

	verifier, err := deps.NewVerifier()
	if err != nil {
		return nil, err
	}
	if !verifier.Required {
		slog.Warn("plugin signatures are not required (GOATFLOW_REQUIRE_SIGNATURES=0): unsigned plugins will load; use this only on a development system")
	}
	deps.SetPluginVerifier(verifier)

	if deps.NewLoader == nil {
		return nil, errors.New("plugin loader factory not configured")
	}
	loaderOpts := []pluginloader.LoaderOption{pluginloader.WithVerifier(verifier)}
	if pluginLazyLoadEnabled(deps.Getenv) {
		loaderOpts = append(loaderOpts, pluginloader.WithLazyLoading())
	}
	loader := deps.NewLoader(pluginDir, loaderOpts...)
	loadedCount, loadErrs := loader.LoadAll(context.Background())

	mgr.SetLazyLoader(loader)
	deps.SetPluginReloader(loader.LoadOrReload)
	deps.SetPluginUnloader(loader.Unload)

	if pluginLazyLoadEnabled(deps.Getenv) {
		log.Printf("🔌 Discovered %d WASM plugin(s) (lazy loading enabled)", loadedCount) // #nosec G706 -- integer count, no log-injection surface
	} else if loadedCount > 0 {
		log.Printf("✅ Loaded %d WASM plugin(s) from %s", loadedCount, pluginDir) // #nosec G706 -- plugin dir is operator config, not request input
	}
	for _, err := range loadErrs {
		log.Printf("⚠️  Plugin load error: %v", err)
	}

	if pluginHotReloadEnabled(deps.Getenv) {
		if err := loader.WatchDir(context.Background()); err != nil {
			log.Printf("⚠️  Plugin hot reload disabled: %v", err)
		}
	}

	var healthStop func()
	if pluginHealthCheckEnabled(deps.Getenv) {
		if pluginAutoRestartEnabled(deps.Getenv) {
			mgr.SetRestarter(loader)
		}
		healthStop = mgr.StartHealthChecker(0, 0)
	}

	return &pluginLoadResult{
		Loader:     loader,
		PluginDir:  pluginDir,
		Loaded:     loadedCount,
		LoadErrs:   loadErrs,
		HealthStop: healthStop,
	}, nil
}

// ---------------------------------------------------------------------------
// Scheduler registration
// ---------------------------------------------------------------------------

// schedulerDeps are the injectable seams of startScheduler.
type schedulerDeps struct {
	GetConfig          func() *config.Config
	NewService         func(db *sql.DB, opts ...scheduler.Option) *scheduler.Service
	RegisterPluginJobs func(mgr *plugin.Manager, sched plugin.PlatformScheduler) int
	BuildJobs          func(*config.Config) []*models.ScheduledJob
}

func (d schedulerDeps) withDefaults() schedulerDeps {
	if d.GetConfig == nil {
		d.GetConfig = config.Get
	}
	if d.NewService == nil {
		d.NewService = scheduler.NewService
	}
	if d.RegisterPluginJobs == nil {
		d.RegisterPluginJobs = plugin.RegisterPluginJobs
	}
	if d.BuildJobs == nil {
		d.BuildJobs = buildSchedulerJobsFromConfig
	}
	return d
}

// startScheduler starts the background scheduler unless this process
// is the customer-facing-only frontend or has no usable database, and
// returns a stop function that cancels the service and waits for its
// Run loop to return. It returns nil when the scheduler was not
// started. Plugin jobs are registered before Run starts so they are
// scheduled on the first tick, and the email handler, cache and
// config-derived jobs are only wired when present.
func startScheduler(customerOnly bool, dbErr error, db *sql.DB, emailHandler connector.Handler, valkeyCache *cache.RedisCache, pluginMgr *plugin.Manager, deps schedulerDeps) func() {
	if customerOnly {
		log.Println("scheduler: disabled (CUSTOMER_FE_ONLY)")
		return nil
	}
	if !schedulerEnabled(customerOnly, dbErr, db) {
		log.Printf("scheduler: disabled (database unavailable: %v)", dbErr)
		return nil
	}
	deps = deps.withDefaults()

	loc := time.UTC
	cfg := deps.GetConfig()
	if cfg != nil && cfg.App.Timezone != "" {
		if tz, err := time.LoadLocation(cfg.App.Timezone); err != nil {
			log.Printf("scheduler: invalid timezone %q, falling back to UTC: %v", cfg.App.Timezone, err)
		} else {
			loc = tz
		}
	}
	options := []scheduler.Option{scheduler.WithLocation(loc)}
	if emailHandler != nil {
		options = append(options, scheduler.WithEmailHandler(emailHandler))
	}
	if valkeyCache != nil {
		options = append(options, scheduler.WithCache(valkeyCache))
	}
	if jobs := deps.BuildJobs(cfg); len(jobs) > 0 {
		options = append(options, scheduler.WithJobs(jobs))
	}
	sched := deps.NewService(db, options...)

	pluginAdapter := scheduler.NewPluginAdapter(sched)
	if pluginJobCount := deps.RegisterPluginJobs(pluginMgr, pluginAdapter); pluginJobCount > 0 {
		log.Printf("✅ Registered %d plugin job(s) with scheduler", pluginJobCount)
	}

	ctx, cancel := context.WithCancel(context.Background())
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		if err := sched.Run(ctx); err != nil {
			log.Printf("scheduler: stopped: %v", err)
		}
	}()
	log.Println("scheduler: background job runner started")
	return func() {
		cancel()
		<-schedDone
	}
}
