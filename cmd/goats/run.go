package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/davidbyttow/govips/v2/vips"

	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/runner"
	"github.com/goatkit/goatflow/internal/platform/search"
	"github.com/goatkit/goatflow/internal/runner/tasks"
	"github.com/goatkit/goatflow/internal/storage"
)

// startupDeps carries the side-effecting entry points run() needs:
// opening the database, building the Valkey cache, configuring storage,
// serving HTTP and waiting for shutdown signals. Tests inject fakes so
// startup ordering and failure paths can be exercised without a live
// database, Redis, or a bound port. A zero startupDeps is valid: every
// nil field is filled from defaultStartupDeps.
type startupDeps struct {
	Getenv           func(string) string
	CheckRoot        func() error
	OpenDB           func() (*sql.DB, error)
	ValidateSecrets  func(*config.Config) error
	NewCache         func(*config.Config) *cache.RedisCache
	ConfigureStorage func(*config.Config) error
	NewServer        func(addr string, handler http.Handler) *http.Server
	Listen           func(network, addr string) (net.Listener, error)
	NotifySignals    func(chan<- os.Signal, ...os.Signal)
	StopSignals      func(chan<- os.Signal)
	DrainTimeout     func() time.Duration
	RunRunner        func(db *sql.DB) error
	StartupVips      func()
	ShutdownVips     func()
}

func (d startupDeps) withDefaults() startupDeps {
	if d.Getenv == nil {
		d.Getenv = os.Getenv
	}
	if d.CheckRoot == nil {
		d.CheckRoot = func() error { return checkNotRoot(os.Geteuid()) }
	}
	if d.OpenDB == nil {
		d.OpenDB = func() (*sql.DB, error) { return database.GetDB() }
	}
	if d.ValidateSecrets == nil {
		d.ValidateSecrets = config.ValidateSecrets
	}
	if d.NewCache == nil {
		d.NewCache = initValkeyCache
	}
	if d.ConfigureStorage == nil {
		d.ConfigureStorage = func(cfg *config.Config) error {
			if err := storage.Configure(storage.ConfigFromApp(cfg)); err != nil {
				return err
			}
			log.Printf("Article storage: %s", storage.Active().Backend)
			return nil
		}
	}
	if d.NewServer == nil {
		d.NewServer = buildHTTPServer
	}
	if d.Listen == nil {
		d.Listen = net.Listen
	}
	if d.NotifySignals == nil {
		d.NotifySignals = signal.Notify
	}
	if d.StopSignals == nil {
		d.StopSignals = signal.Stop
	}
	if d.DrainTimeout == nil {
		d.DrainTimeout = drainTimeoutFromEnv
	}
	if d.RunRunner == nil {
		d.RunRunner = runRunner
	}
	if d.StartupVips == nil {
		d.StartupVips = func() { vips.Startup(nil) }
	}
	if d.ShutdownVips == nil {
		d.ShutdownVips = vips.Shutdown
	}
	return d
}

func defaultStartupDeps() startupDeps { return startupDeps{}.withDefaults() }

// validateMode rejects any -mode other than server or runner. Previously
// an unknown value silently fell through to the server path.
func validateMode(mode string) error {
	switch mode {
	case "server", "runner":
		return nil
	default:
		return fmt.Errorf("invalid -mode %q: want server or runner", mode)
	}
}

// prepareStartup performs the ordered pre-boot steps shared by both
// modes, preserving the original fatal ordering: secret validation
// (server only), Valkey cache init (non-fatal, nil when disabled),
// storage configuration, then a required database connection. The
// first fatal step aborts before any later step runs.
func prepareStartup(mode string, cfg *config.Config, deps startupDeps) (*sql.DB, *cache.RedisCache, error) {
	deps = deps.withDefaults()
	if shouldValidateSecrets(mode) {
		if err := deps.ValidateSecrets(cfg); err != nil {
			return nil, nil, fmt.Errorf("FATAL: %w", err)
		}
	}
	valkeyCache := deps.NewCache(cfg)
	if err := deps.ConfigureStorage(cfg); err != nil {
		return nil, nil, fmt.Errorf("FATAL: article storage: %w", err)
	}
	db, err := deps.OpenDB()
	if err != nil {
		return nil, nil, fmt.Errorf("Database connection required: %w", err)
	}
	return db, valkeyCache, nil
}

// initValkeyCache builds the Valkey cache via cache.NewRedisCache.
func initValkeyCache(cfg *config.Config) *cache.RedisCache {
	return initValkeyCacheWith(cfg, cache.NewRedisCache)
}

// initValkeyCacheWith is initValkeyCache with the client factory
// injected. Disabled configurations (see valkeyCacheConfig) return nil
// without calling the factory; a factory error is logged and also
// returns nil, so a down cache never blocks startup.
func initValkeyCacheWith(cfg *config.Config, factory func(*cache.CacheConfig) (*cache.RedisCache, error)) *cache.RedisCache {
	redisCfg, ok := valkeyCacheConfig(cfg)
	if !ok {
		return nil
	}
	cacheClient, err := factory(redisCfg)
	if err != nil {
		log.Printf("valkey cache disabled: %v", err)
		return nil
	}
	return cacheClient
}

// serveDeps are the injectable seams of serveServers.
type serveDeps struct {
	Listen       func(network, addr string) (net.Listener, error)
	Notify       func(chan<- os.Signal, ...os.Signal)
	StopNotify   func(chan<- os.Signal)
	DrainTimeout func() time.Duration
}

func (d serveDeps) withDefaults() serveDeps {
	if d.Listen == nil {
		d.Listen = net.Listen
	}
	if d.Notify == nil {
		d.Notify = signal.Notify
	}
	if d.StopNotify == nil {
		d.StopNotify = signal.Stop
	}
	if d.DrainTimeout == nil {
		d.DrainTimeout = drainTimeoutFromEnv
	}
	return d
}

// serveServers binds srv's listener up front (so a port conflict fails
// fast, like r.Run), serves until a shutdown signal or a serve error,
// and then drains. On a serve error it stops the scheduler and plugin
// watcher, shuts plugins down with no deadline, and returns the error
// for the caller to report. On a signal it drains both HTTP servers
// (bounded by DrainTimeout) while the scheduler stops in parallel,
// then shuts plugins down under gracefulShutdownTimeout.
func serveServers(srv, metricsSrv *http.Server, stopScheduler func(), stopWatch func(), shutdownPlugins func(context.Context) error, deps serveDeps) error {
	deps = deps.withDefaults()

	done := make(chan error, 1)
	go func() {
		l, err := deps.Listen("tcp", srv.Addr)
		if err != nil {
			done <- fmt.Errorf("listen on %s: %w", srv.Addr, err)
			return
		}
		if err := srv.Serve(l); err != nil && err != http.ErrServerClosed {
			done <- err
			return
		}
		done <- nil
	}()

	sigCh := make(chan os.Signal, 1)
	deps.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer deps.StopNotify(sigCh)

	var stopReason string
	select {
	case sig := <-sigCh:
		stopReason = fmt.Sprintf("received %v", sig)
	case err := <-done:
		if err != nil {
			if stopScheduler != nil {
				stopScheduler()
			}
			if stopWatch != nil {
				stopWatch()
			}
			if shutdownPlugins != nil {
				if err := shutdownPlugins(context.Background()); err != nil {
					log.Printf("⚠️  Plugin shutdown error: %v", err)
				}
			}
			return err
		}
		stopReason = "server stopped"
	}

	drainTimeout := deps.DrainTimeout()
	log.Printf("Shutting down: %s — draining connections (timeout %s)\n", stopReason, drainTimeout)

	schedStopped := make(chan struct{})
	go func() {
		defer close(schedStopped)
		if stopScheduler != nil {
			stopScheduler()
		}
	}()

	drainCtx, drainCancel := context.WithTimeout(context.Background(), drainTimeout)
	metricsDrained := make(chan struct{})
	go func() {
		defer close(metricsDrained)
		if metricsSrv != nil && metricsSrv.Shutdown(drainCtx) != nil {
			_ = metricsSrv.Close()
		}
	}()
	if err := srv.Shutdown(drainCtx); err != nil {
		log.Printf("⚠️  Connection drain incomplete: %v (forcing close)", err)
		_ = srv.Close()
	}
	<-metricsDrained
	drainCancel()
	<-schedStopped

	if stopWatch != nil {
		stopWatch()
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
	if shutdownPlugins != nil {
		if err := shutdownPlugins(shutdownCtx); err != nil {
			log.Printf("⚠️  Plugin shutdown error: %v", err)
		}
	}
	shutdownCancel()
	return nil
}

// runnerDeps are the injectable seams of runRunnerWith.
type runnerDeps struct {
	GetConfig        func() *config.Config
	SearchConfig     func() (*search.ExternalConfig, error)
	NewRunner        func(*runner.TaskRegistry, time.Duration) *runner.Runner
	NewSignalContext func(context.Context, ...os.Signal) (context.Context, context.CancelFunc)
	DrainTimeout     func() time.Duration
}

func (d runnerDeps) withDefaults() runnerDeps {
	if d.GetConfig == nil {
		d.GetConfig = config.Get
	}
	if d.SearchConfig == nil {
		d.SearchConfig = search.ConfigFromEnv
	}
	if d.NewRunner == nil {
		d.NewRunner = runner.NewRunner
	}
	if d.NewSignalContext == nil {
		d.NewSignalContext = signal.NotifyContext
	}
	if d.DrainTimeout == nil {
		d.DrainTimeout = drainTimeoutFromEnv
	}
	return d
}

// buildRunnerRegistry registers the four always-on background tasks and,
// when a search backend is configured, the search-index task.
func buildRunnerRegistry(db *sql.DB, emailCfg *config.EmailConfig, searchCfg *search.ExternalConfig) *runner.TaskRegistry {
	registry := runner.NewTaskRegistry()
	registry.Register(tasks.NewEmailQueueTask(db, emailCfg))
	registry.Register(tasks.NewSessionCleanupTask(db))
	registry.Register(tasks.NewWebhookDispatchTask(db))
	registry.Register(tasks.NewNotificationEventsTask(db))
	if searchCfg != nil {
		registry.Register(tasks.NewSearchIndexTask(db, search.NewExternalBackend(*searchCfg)))
	}
	return registry
}

// runRunner starts the background task runner. It returns an error only
// for a missing configuration or a non-shutdown Start failure; a Start
// error caused by context cancellation (tasks outliving DRAIN_TIMEOUT)
// is logged and reported as a clean stop, as before.
func runRunner(db *sql.DB) error {
	return runRunnerWith(db, runnerDeps{})
}

func runRunnerWith(db *sql.DB, deps runnerDeps) error {
	deps = deps.withDefaults()
	log.Println("Starting GoatFlow background task runner...")

	emailCfg := deps.GetConfig()
	if emailCfg == nil {
		return errors.New("Configuration not available")
	}

	var searchCfg *search.ExternalConfig
	if cfg, err := deps.SearchConfig(); err != nil {
		log.Printf("search-index task not registered: %v", err)
	} else {
		searchCfg = cfg
	}

	registry := buildRunnerRegistry(db, &emailCfg.Email, searchCfg)
	log.Printf("Registered %d background tasks", len(registry.All()))

	taskRunner := deps.NewRunner(registry, deps.DrainTimeout())
	ctx, stop := deps.NewSignalContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := taskRunner.Start(ctx); err != nil {
		if ctx.Err() != nil {
			log.Printf("Runner stopped: %v", err)
			return nil
		}
		return err
	}
	return nil
}
