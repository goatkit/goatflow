package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// ---------------------------------------------------------------------------
// Template renderer
// ---------------------------------------------------------------------------

func TestLoadTemplateRendererSuccessSetsGlobalOnlyAfterBuild(t *testing.T) {
	dir := t.TempDir()
	var events []string
	var built, set *shared.TemplateRenderer
	gotDir, renderer, err := loadTemplateRenderer(templateDeps{
		Getenv: getenvFrom(map[string]string{"TEMPLATES_DIR": dir}),
		Stat:   os.Stat,
		NewRenderer: func(d string) (*shared.TemplateRenderer, error) {
			require.Equal(t, dir, d)
			events = append(events, "build")
			r, err := shared.NewTemplateRenderer(d)
			require.NoError(t, err)
			built = r
			return r, nil
		},
		SetGlobal: func(r *shared.TemplateRenderer) {
			events = append(events, "set-global")
			set = r
		},
	})
	require.NoError(t, err)
	assert.Equal(t, dir, gotDir)
	require.NotNil(t, renderer)
	assert.NotNil(t, renderer.TemplateSet(), "real renderer must be usable")
	assert.Same(t, built, set, "global must receive the built renderer")
	assert.Equal(t, []string{"build", "set-global"}, events)
}

func TestLoadTemplateRendererBuildFailureLeavesGlobalUnset(t *testing.T) {
	dir := t.TempDir()
	setGlobal := false
	gotDir, renderer, err := loadTemplateRenderer(templateDeps{
		Getenv: getenvFrom(map[string]string{"TEMPLATES_DIR": dir}),
		NewRenderer: func(string) (*shared.TemplateRenderer, error) {
			return nil, errors.New("no templates")
		},
		SetGlobal: func(*shared.TemplateRenderer) { setGlobal = true },
	})
	require.Error(t, err)
	assert.Equal(t, dir, gotDir)
	assert.Contains(t, err.Error(), "failed to initialize template renderer")
	assert.Contains(t, err.Error(), dir)
	assert.Nil(t, renderer)
	assert.False(t, setGlobal, "a failed build must not install a global renderer")
}

func TestLoadTemplateRendererResolveFailureBuildsNothing(t *testing.T) {
	built, setGlobal := false, false
	_, _, err := loadTemplateRenderer(templateDeps{
		Getenv: getenvFrom(nil),
		Stat:   func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist },
		NewRenderer: func(string) (*shared.TemplateRenderer, error) {
			built = true
			return nil, nil
		},
		SetGlobal: func(*shared.TemplateRenderer) { setGlobal = true },
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TEMPLATES_DIR")
	assert.False(t, built)
	assert.False(t, setGlobal)
}

func TestLoadTemplateRendererSearchSkipsRegularFiles(t *testing.T) {
	// ./templates is a file, ./web/templates is a directory: the file
	// must be skipped, exactly as resolveTemplateDir promises.
	stat := func(path string) (os.FileInfo, error) {
		switch path {
		case "./templates":
			return &fakeFileInfo{name: "templates", isDir: false}, nil
		case "./web/templates":
			return &fakeFileInfo{name: "templates", isDir: true}, nil
		default:
			return nil, fs.ErrNotExist
		}
	}
	var builtDir string
	dir, _, err := loadTemplateRenderer(templateDeps{
		Getenv: getenvFrom(nil),
		Stat:   stat,
		NewRenderer: func(d string) (*shared.TemplateRenderer, error) {
			builtDir = d
			return &shared.TemplateRenderer{}, nil
		},
		SetGlobal: func(*shared.TemplateRenderer) {},
	})
	require.NoError(t, err)
	assert.Equal(t, "./web/templates", dir)
	assert.Equal(t, "./web/templates", builtDir)
}

// ---------------------------------------------------------------------------
// Email transport
// ---------------------------------------------------------------------------

type fakeEmailProvider struct{}

func (fakeEmailProvider) Send(context.Context, notifications.EmailMessage) error { return nil }

func TestInitEmailTransportConfigured(t *testing.T) {
	cfg := &config.Config{}
	cfg.Email.Enabled = true
	cfg.Email.SMTP.Host = "smtp.example"
	cfg.Email.SMTP.Port = 587
	var events []string
	var gotCfg *config.EmailConfig
	var gotProvider notifications.EmailProvider
	ok := initEmailTransport(emailTransportDeps{
		GetConfig: func() *config.Config { return cfg },
		NewProvider: func(c *config.EmailConfig) notifications.EmailProvider {
			events = append(events, "new")
			gotCfg = c
			return fakeEmailProvider{}
		},
		SetProvider: func(p notifications.EmailProvider) { events = append(events, "set"); gotProvider = p },
	})
	require.True(t, ok)
	assert.Same(t, &cfg.Email, gotCfg, "provider must receive the configured EmailConfig")
	assert.NotNil(t, gotProvider)
	assert.Equal(t, []string{"new", "set"}, events, "provider must be built before it is installed")
}

func TestInitEmailTransportUnconfiguredCases(t *testing.T) {
	mk := func(mutate func(*config.Config)) *config.Config {
		cfg := &config.Config{}
		cfg.Email.Enabled = true
		cfg.Email.SMTP.Host = "smtp.example"
		cfg.Email.SMTP.Port = 587
		mutate(cfg)
		return cfg
	}
	cases := map[string]*config.Config{
		"nil config":      nil,
		"disabled":        mk(func(c *config.Config) { c.Email.Enabled = false }),
		"empty host":      mk(func(c *config.Config) { c.Email.SMTP.Host = "" }),
		"whitespace host": mk(func(c *config.Config) { c.Email.SMTP.Host = "  " }),
		"zero port":       mk(func(c *config.Config) { c.Email.SMTP.Port = 0 }),
		"negative port":   mk(func(c *config.Config) { c.Email.SMTP.Port = -1 }),
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			called := false
			ok := initEmailTransport(emailTransportDeps{
				GetConfig:   func() *config.Config { return cfg },
				NewProvider: func(*config.EmailConfig) notifications.EmailProvider { called = true; return nil },
				SetProvider: func(notifications.EmailProvider) { called = true },
			})
			assert.False(t, ok)
			assert.False(t, called, "no provider may be built or installed for an unusable config")
		})
	}
}

func TestInitEmailTransportRealProviderConstruction(t *testing.T) {
	cfg := &config.Config{}
	cfg.Email.Enabled = true
	cfg.Email.SMTP.Host = "smtp.example"
	cfg.Email.SMTP.Port = 587
	var installed notifications.EmailProvider
	ok := initEmailTransport(emailTransportDeps{
		GetConfig:   func() *config.Config { return cfg },
		SetProvider: func(p notifications.EmailProvider) { installed = p },
	})
	require.True(t, ok)
	require.NotNil(t, installed)
	// The real provider accepts messages past its disabled check: an
	// empty recipient list is rejected before any network dial.
	err := installed.Send(context.Background(), notifications.EmailMessage{Subject: "hi"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no recipients")
}

// ---------------------------------------------------------------------------
// Plugin loading
// ---------------------------------------------------------------------------

type fakePluginLoader struct {
	mu        sync.Mutex
	events    *[]string
	loaded    int
	loadErrs  []error
	watchErr  error
	reloadErr error
}

func (f *fakePluginLoader) record(e string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*f.events = append(*f.events, e)
}
func (f *fakePluginLoader) LoadAll(context.Context) (int, []error) {
	f.record("load-all")
	return f.loaded, f.loadErrs
}
func (f *fakePluginLoader) WatchDir(context.Context) error {
	f.record("watch")
	return f.watchErr
}
func (f *fakePluginLoader) StopWatch() { f.record("stop-watch") }
func (f *fakePluginLoader) LoadOrReload(context.Context, string) error {
	f.record("load-or-reload")
	return f.reloadErr
}
func (f *fakePluginLoader) Unload(context.Context, string) error {
	f.record("unload")
	return nil
}
func (f *fakePluginLoader) EnsureLoaded(context.Context, string) error { return nil }
func (f *fakePluginLoader) Discovered() []string                       { return nil }
func (f *fakePluginLoader) Forget(string)                              {}
func (f *fakePluginLoader) Reload(context.Context, string) error       { return nil }

type fakePluginManager struct {
	events     *[]string
	lazyLoader plugin.LazyLoader
	restarter  plugin.Restarter
	intervals  [2]time.Duration
}

func (m *fakePluginManager) SetLazyLoader(l plugin.LazyLoader) {
	m.lazyLoader = l
	*m.events = append(*m.events, "set-lazy-loader")
}
func (m *fakePluginManager) SetRestarter(r plugin.Restarter) {
	m.restarter = r
	*m.events = append(*m.events, "set-restarter")
}
func (m *fakePluginManager) StartHealthChecker(interval, probeTimeout time.Duration) func() {
	m.intervals = [2]time.Duration{interval, probeTimeout}
	*m.events = append(*m.events, "health")
	return func() { *m.events = append(*m.events, "health-stop") }
}

func pluginDepsFor(t *testing.T, events *[]string, loader *fakePluginLoader, opts map[string]string) pluginLoadDeps {
	t.Helper()
	return pluginLoadDeps{
		Getenv: getenvFrom(opts),
		SyncBundled: func(bundledDir, pluginDir string) (pluginloader.BundledSyncResult, error) {
			*events = append(*events, "sync:"+bundledDir+":"+pluginDir)
			return pluginloader.BundledSyncResult{Updated: []string{"a.wasm"}, Kept: []string{"b.wasm"}}, nil
		},
		NewVerifier: func() (signing.Verifier, error) {
			*events = append(*events, "verifier")
			return signing.Verifier{Required: true}, nil
		},
		NewLoader: func(dir string, loaderOpts ...pluginloader.LoaderOption) pluginLoader {
			*events = append(*events, fmt.Sprintf("new-loader:%s:opts=%d", dir, len(loaderOpts)))
			return loader
		},
		SetPluginDir: func(dir string) { *events = append(*events, "set-plugin-dir:"+dir) },
		SetPluginVerifier: func(v signing.Verifier) {
			*events = append(*events, fmt.Sprintf("set-verifier:required=%v", v.Required))
		},
		SetPluginReloader: func(fn func(context.Context, string) error) {
			require.NotNil(t, fn)
			*events = append(*events, "set-reloader")
		},
		SetPluginUnloader: func(fn func(context.Context, string) error) {
			require.NotNil(t, fn)
			*events = append(*events, "set-unloader")
		},
	}
}

func TestLoadPluginsSuccessOrder(t *testing.T) {
	var events []string
	loader := &fakePluginLoader{events: &events, loaded: 3, loadErrs: []error{errors.New("bad plugin")}}
	mgr := &fakePluginManager{events: &events}

	res, err := loadPlugins(mgr, "/cfg", pluginDepsFor(t, &events, loader, nil))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Same(t, pluginLoader(loader), res.Loader)
	assert.Equal(t, "/cfg/plugins", res.PluginDir)
	assert.Equal(t, 3, res.Loaded)
	require.Len(t, res.LoadErrs, 1)
	require.NotNil(t, res.HealthStop)
	assert.Equal(t, [2]time.Duration{}, mgr.intervals, "health checker uses defaults")
	assert.Same(t, plugin.LazyLoader(loader), mgr.lazyLoader)
	assert.Same(t, plugin.Restarter(loader), mgr.restarter)

	assert.Equal(t, []string{
		"sync:bundled-plugins:/cfg/plugins",
		"set-plugin-dir:/cfg/plugins",
		"verifier",
		"set-verifier:required=true",
		"new-loader:/cfg/plugins:opts=1",
		"load-all",
		"set-lazy-loader",
		"set-reloader",
		"set-unloader",
		"watch",
		"set-restarter",
		"health",
	}, events, "bundled sync -> verifier -> load -> wiring -> watch -> health")

	res.HealthStop()
	assert.Equal(t, "health-stop", events[len(events)-1])
}

func TestLoadPluginsLazyAndDisabledFeatures(t *testing.T) {
	var events []string
	loader := &fakePluginLoader{events: &events, loaded: 2}
	mgr := &fakePluginManager{events: &events}
	res, err := loadPlugins(mgr, "/cfg", pluginDepsFor(t, &events, loader, map[string]string{
		"GOATFLOW_PLUGIN_LAZY_LOAD":    "true",
		"GOATFLOW_PLUGIN_HOT_RELOAD":   "false",
		"GOATFLOW_PLUGIN_HEALTH_CHECK": "false",
	}))
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Nil(t, res.HealthStop)
	assert.Nil(t, mgr.restarter)
	assert.Contains(t, events, "new-loader:/cfg/plugins:opts=2", "lazy load adds a second loader option")
	assert.NotContains(t, events, "watch")
	assert.NotContains(t, events, "health")
}

func TestLoadPluginsVerifierFailureShortCircuits(t *testing.T) {
	var events []string
	loader := &fakePluginLoader{events: &events}
	deps := pluginDepsFor(t, &events, loader, nil)
	deps.NewVerifier = func() (signing.Verifier, error) {
		events = append(events, "verifier")
		return signing.Verifier{}, errors.New("bad trusted key")
	}
	res, err := loadPlugins(&fakePluginManager{events: &events}, "/cfg", deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad trusted key")
	assert.Nil(t, res)
	assert.Equal(t, []string{
		"sync:bundled-plugins:/cfg/plugins",
		"set-plugin-dir:/cfg/plugins",
		"verifier",
	}, events, "no loader or verifier install may happen after a verifier failure")
}

func TestLoadPluginsSyncAndLoadErrorsAreNonFatal(t *testing.T) {
	var events []string
	loader := &fakePluginLoader{events: &events, loaded: 1, loadErrs: []error{errors.New("one bad")}, watchErr: errors.New("no inotify")}
	deps := pluginDepsFor(t, &events, loader, nil)
	deps.SyncBundled = func(string, string) (pluginloader.BundledSyncResult, error) {
		events = append(events, "sync:bundled-plugins:/cfg/plugins")
		return pluginloader.BundledSyncResult{}, errors.New("bundled dir unreadable")
	}
	res, err := loadPlugins(&fakePluginManager{events: &events}, "/cfg", deps)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, 1, res.Loaded)
	assert.Len(t, res.LoadErrs, 1)
	assert.Contains(t, events, "health", "watch failure must not prevent health checking")
}

// ---------------------------------------------------------------------------
// Scheduler registration
// ---------------------------------------------------------------------------

type fakeConnectorHandler struct{}

func (fakeConnectorHandler) Handle(context.Context, *connector.FetchedMessage) error { return nil }

func schedulerDepsFor(t *testing.T, db *sql.DB, events *[]string, jobs []*models.ScheduledJob, cfg *config.Config) schedulerDeps {
	t.Helper()
	return schedulerDeps{
		GetConfig: func() *config.Config { return cfg },
		NewService: func(d *sql.DB, opts ...scheduler.Option) *scheduler.Service {
			*events = append(*events, fmt.Sprintf("new-service:opts=%d", len(opts)))
			return scheduler.NewService(d, opts...)
		},
		RegisterPluginJobs: func(mgr *plugin.Manager, sched plugin.PlatformScheduler) int {
			require.NotNil(t, mgr)
			require.NotNil(t, sched)
			*events = append(*events, "register-plugin-jobs")
			// The adapter must actually work against the real service.
			require.NoError(t, sched.AddJob(&plugin.PlatformScheduledJob{
				Slug: "plugin-test", Handler: "plugin-test", Name: "test", Schedule: "@every 1h",
			}))
			sched.RegisterHandler("plugin-test", func(context.Context, *plugin.PlatformScheduledJob) error { return nil })
			return 2
		},
		BuildJobs: func(*config.Config) []*models.ScheduledJob { return jobs },
	}
}

func TestStartSchedulerCustomerOnlyNeverStarts(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	var events []string
	stop := startScheduler(true, nil, db, nil, nil, plugin.NewManager(nil),
		schedulerDepsFor(t, db, &events, nil, &config.Config{}))
	assert.Nil(t, stop)
	assert.Empty(t, events, "customer-only must not build or register a scheduler")
}

func TestStartSchedulerWithoutDBNeverStarts(t *testing.T) {
	var events []string
	assert.Nil(t, startScheduler(false, errors.New("down"), nil, nil, nil, plugin.NewManager(nil),
		schedulerDepsFor(t, nil, &events, nil, &config.Config{})))
	assert.Nil(t, startScheduler(false, errors.New("down"), sqlmockDB(t), nil, nil, plugin.NewManager(nil),
		schedulerDepsFor(t, nil, &events, nil, &config.Config{})), "a db error disables even with a handle")
	assert.Empty(t, events)
}

func sqlmockDB(t *testing.T) *sql.DB {
	t.Helper()
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestStartSchedulerStartsAndStopDrains(t *testing.T) {
	db := sqlmockDB(t)
	var events []string
	jobs := []*models.ScheduledJob{{Slug: "test-job", Handler: "test", Schedule: "@every 1h", TimeoutSeconds: 30}}
	cfg := &config.Config{}
	cfg.App.Timezone = "America/New_York"
	stop := startScheduler(false, nil, db, fakeConnectorHandler{}, nil, plugin.NewManager(nil),
		schedulerDepsFor(t, db, &events, jobs, cfg))
	require.NotNil(t, stop)
	// Location + email handler + jobs; no cache.
	assert.Equal(t, []string{"new-service:opts=3", "register-plugin-jobs"}, events)

	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not return: Run loop was not cancelled/awaited")
	}
	// A second stop must not hang on the already-closed drain channel.
	done = make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("second stop hung")
	}
}

func TestStartSchedulerWithCacheAndBadTimezone(t *testing.T) {
	port := startFakeRedis(t)
	cacheCfg := &config.Config{}
	cacheCfg.Valkey.Host = "127.0.0.1"
	cacheCfg.Valkey.Port = port
	valkeyCache := initValkeyCacheWith(cacheCfg, cache.NewRedisCache)
	require.NotNil(t, valkeyCache)
	defer func() { _ = valkeyCache.Close() }()

	db := sqlmockDB(t)
	var events []string
	cfg := &config.Config{}
	cfg.App.Timezone = "Not/AZone"
	// No jobs: BuildJobs returns nil, so WithJobs must be skipped.
	stop := startScheduler(false, nil, db, nil, valkeyCache, plugin.NewManager(nil),
		schedulerDepsFor(t, db, &events, nil, cfg))
	require.NotNil(t, stop, "an invalid timezone falls back to UTC instead of disabling the scheduler")
	// Location + cache only.
	assert.Equal(t, []string{"new-service:opts=2", "register-plugin-jobs"}, events)
	done := make(chan struct{})
	go func() { stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stop did not return")
	}
}

// ---------------------------------------------------------------------------
// Graceful shutdown drain
// ---------------------------------------------------------------------------

func TestServeServersDrainsInFlightRequest(t *testing.T) {
	port := freePort(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release
		_, _ = w.Write([]byte("slow-ok"))
	})
	srv := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", port), handler)

	var events []string
	done := make(chan error, 1)
	go func() {
		done <- serveServers(srv, nil,
			func() { events = append(events, "scheduler") },
			func() { events = append(events, "watch") },
			func(ctx context.Context) error {
				if _, hasDeadline := ctx.Deadline(); !hasDeadline {
					t.Error("plugin shutdown on the signal path must carry a deadline")
				}
				events = append(events, "plugins")
				return nil
			},
			serveDeps{
				Notify: func(c chan<- os.Signal, _ ...os.Signal) {
					go func() { <-entered; c <- syscall.SIGTERM }()
				},
				DrainTimeout: func() time.Duration { return 5 * time.Second },
			})
	}()

	body := make(chan string, 1)
	go func() {
		for {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port)) //nolint:noctx
			if err != nil {
				time.Sleep(20 * time.Millisecond) // server not bound yet
				continue
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			body <- string(b)
			return
		}
	}()
	<-entered
	time.Sleep(100 * time.Millisecond) // signal is in flight; handler still blocked
	close(release)

	require.NoError(t, <-done)
	assert.Equal(t, "slow-ok", <-body, "the in-flight request must complete during drain")
	assert.Equal(t, []string{"scheduler", "watch", "plugins"}, events, "plugins shut down only after the drain")
}

func TestServeServersDrainTimeoutForcesClose(t *testing.T) {
	port := freePort(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseNow()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(entered) })
		<-release // outlives the drain timeout
		_, _ = w.Write([]byte("too-late"))
	})
	srv := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", port), handler)
	pluginsStopped := make(chan struct{})
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- serveServers(srv, nil, nil, nil,
			func(context.Context) error { close(pluginsStopped); return nil },
			serveDeps{
				Notify: func(c chan<- os.Signal, _ ...os.Signal) {
					go func() { <-entered; c <- syscall.SIGTERM }()
				},
				DrainTimeout: func() time.Duration { return 200 * time.Millisecond },
			})
	}()
	go func() {
		for {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port)) //nolint:noctx
			if err != nil {
				time.Sleep(20 * time.Millisecond) // server not bound yet
				continue
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return
		}
	}()
	<-entered
	require.NoError(t, <-done)
	assert.Less(t, time.Since(start), 3*time.Second, "drain timeout must bound shutdown, not wait for the handler")
	select {
	case <-pluginsStopped:
	default:
		t.Fatal("plugins must still shut down after a forced drain")
	}
}

func TestServeServersServeErrorStopsInOrderWithoutDeadline(t *testing.T) {
	var events []string
	var pluginCtx context.Context
	err := serveServers(buildHTTPServer("127.0.0.1:0", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})),
		nil,
		func() { events = append(events, "scheduler") },
		func() { events = append(events, "watch") },
		func(ctx context.Context) error { pluginCtx = ctx; events = append(events, "plugins"); return nil },
		serveDeps{
			Listen: func(string, string) (net.Listener, error) { return nil, errors.New("address in use") },
			Notify: func(chan<- os.Signal, ...os.Signal) {},
		})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen on")
	assert.Equal(t, []string{"scheduler", "watch", "plugins"}, events)
	require.NotNil(t, pluginCtx)
	_, hasDeadline := pluginCtx.Deadline()
	assert.False(t, hasDeadline, "serve-error plugin shutdown uses the unbounded context, as before")
}

// ---------------------------------------------------------------------------
// run() early ordering
// ---------------------------------------------------------------------------

func TestRunBadModeDoesNotStartVips(t *testing.T) {
	vipsStarted := false
	deps := startupDeps{
		CheckRoot:    func() error { return nil },
		StartupVips:  func() { vipsStarted = true },
		ShutdownVips: func() {},
	}
	assert.Equal(t, 2, run([]string{"-mode", "bogus"}, deps))
	assert.False(t, vipsStarted, "mode validation must precede libvips startup")
}

func TestRunCheckRootFailurePrecedesVipsAndFlags(t *testing.T) {
	vipsStarted := false
	deps := startupDeps{
		CheckRoot:    func() error { return errors.New("refusing to run as root") },
		StartupVips:  func() { vipsStarted = true },
		ShutdownVips: func() {},
	}
	assert.Equal(t, 1, run([]string{"-bogus"}, deps))
	assert.False(t, vipsStarted)
}
