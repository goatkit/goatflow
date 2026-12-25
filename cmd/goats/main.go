// Package main provides the GOATS CLI tool.
//
//	@title			GoatFlow API
//	@version		1.0
//	@description	GoatFlow Ticket System REST API
//	@termsOfService	https://goatflow.io/terms/
//
//	@contact.name	GoatFlow Support
//	@contact.url	https://goatflow.io/support
//	@contact.email	hello@goatflow.io
//
//	@license.name	Apache-2.0
//	@license.url	https://www.apache.org/licenses/LICENSE-2.0.html
//
//	@host		localhost:8080
//	@BasePath	/api/v1
//
//	@securityDefinitions.apikey	BearerAuth
//	@in							header
//	@name						Authorization
//	@description				API token (Bearer gf_xxx) or JWT token

package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/davidbyttow/govips/v2/vips"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/goatkit/goatflow/internal/api"

	"github.com/goatkit/goatflow/internal/email/inbound/filters"
	"github.com/goatkit/goatflow/internal/email/inbound/postmaster"
	"github.com/goatkit/goatflow/internal/pdfthumb"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/deletion"
	"github.com/goatkit/goatflow/internal/platform/email/inbound/connector"
	"github.com/goatkit/goatflow/internal/platform/logging"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/platform/middleware"
	"github.com/goatkit/goatflow/internal/platform/notifications"
	"github.com/goatkit/goatflow/internal/platform/plugin"
	"github.com/goatkit/goatflow/internal/platform/plugin/core"
	pluginloader "github.com/goatkit/goatflow/internal/platform/plugin/loader"
	"github.com/goatkit/goatflow/internal/platform/plugin/signing"
	"github.com/goatkit/goatflow/internal/platform/runner"
	"github.com/goatkit/goatflow/internal/platform/search"
	platformservice "github.com/goatkit/goatflow/internal/platform/service"
	"github.com/goatkit/goatflow/internal/platform/services/adapter"
	"github.com/goatkit/goatflow/internal/platform/services/k8s"
	"github.com/goatkit/goatflow/internal/platform/shared"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
	"github.com/goatkit/goatflow/internal/platform/template"
	"github.com/goatkit/goatflow/internal/platform/tracing"
	"github.com/goatkit/goatflow/internal/platform/webhook"
	"github.com/goatkit/goatflow/internal/platform/yamlmgmt"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/runner/tasks"
	"github.com/goatkit/goatflow/internal/service"
	"github.com/goatkit/goatflow/internal/services/scheduler"
	"github.com/goatkit/goatflow/internal/storage"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

var valkeyCache *cache.RedisCache

// guardMySQL8 rejects DB_DRIVER=mysql against a MySQL 8.0 server: the
// migrations are written for MariaDB. Use DB_DRIVER=mariadb with MariaDB.
func guardMySQL8(db *sql.DB) error {
	if !strings.EqualFold(os.Getenv("DB_DRIVER"), "mysql") {
		return nil
	}
	var version string
	if err := db.QueryRow(database.ConvertPlaceholders("SELECT VERSION()")).Scan(&version); err != nil {
		return fmt.Errorf("cannot determine server version: %w", err)
	}
	if strings.Contains(version, "MariaDB") {
		return nil
	}
	return fmt.Errorf("DB_DRIVER=mysql detected MySQL %s; goatflow migrations require MariaDB — set DB_DRIVER=mariadb and point at a MariaDB server", version)
}

func main() {
	// Configure structured logging from LOG_FORMAT/LOG_LEVEL/LOG_OUTPUT so
	// both slog and legacy stdlib log call sites behave consistently.
	logging.Configure()
	defer logging.RunCleanupHooks()
	if err := checkNotRoot(os.Geteuid()); err != nil {
		log.Fatal(err)
	}
	closeProcFiles()

	// Initialize libvips for image processing (AVIF, HEIC, WebP, etc.)
	vips.Startup(nil)
	defer vips.Shutdown()

	// Parse command line flags
	var mode = flag.String("mode", "server", "Run mode: server (default) or runner")
	flag.Parse()

	// Initialize opt-in OpenTelemetry distributed tracing before DB/Valkey pools.
	shutdownTracing, traceErr := tracing.Init(context.Background(), tracing.Options{
		DefaultServiceName: defaultTraceServiceName(*mode),
		Environment:        os.Getenv("APP_ENV"),
	})
	if traceErr != nil {
		slog.Warn("OpenTelemetry tracing disabled due to initialization error", "error", traceErr)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(ctx); err != nil {
			slog.Warn("OpenTelemetry tracer shutdown error", "error", err)
		}
	}()

	// Initialize service registry early
	log.Println("Initializing service registry...")
	registry, err := adapter.InitializeServiceRegistry()
	if err != nil {
		log.Printf("Warning: Failed to initialize service registry: %v", err)
		// Continue anyway - fallback will be used
	} else {
		// Detect environment and adapt configuration
		detector := k8s.NewDetector()
		log.Printf("Detected environment: %s", detector.Environment())

		// Auto-configure database if environment variables are set
		if err := adapter.AutoConfigureDatabase(); err != nil {
			log.Printf("Warning: Failed to auto-configure database: %v", err)
			// Continue anyway - fallback will be used
		} else {
			log.Println("Database service registered successfully")
		}

		// Setup cleanup on shutdown
		defer func() {
			ctx := context.Background()
			if err := registry.Shutdown(ctx); err != nil {
				log.Printf("Error during registry shutdown: %v", err)
			}
		}()
	}

	// Load configuration
	configDir := os.Getenv("CONFIG_DIR")
	if configDir == "" {
		configDir = "/app/config"
	}
	if err := config.Load(configDir); err != nil {
		log.Printf("Warning: Failed to load config: %v", err)
		// Continue with defaults
	}
	// The server signs and verifies login tokens: refuse to start in production
	// with a missing, placeholder or weak secret. The runner serves no HTTP.
	if *mode != "runner" {
		if err := config.ValidateSecrets(config.Get()); err != nil {
			log.Fatalf("FATAL: %v", err)
		}
	}
	if err := lookups.LoadCountries(configDir); err != nil {
		log.Printf("Warning: falling back to embedded country list: %v", err)
	}

	// Initialize Valkey cache for poll status and other lightweight state.
	cfg := config.Get()
	valkeyCache = initValkeyCache(cfg)
	if valkeyCache != nil {
		api.SetValkeyCache(valkeyCache)
		middleware.SetRateLimitBackend(valkeyCache)
	}

	// Article attachment storage backend (storage.type / STORAGE_TYPE).
	if err := storage.Configure(storage.ConfigFromApp(cfg)); err != nil {
		log.Fatalf("FATAL: article storage: %v", err)
	}
	log.Printf("Article storage: %s", storage.Active().Backend)

	// Get database connection. The server serves DB-backed routes and its
	// health check pings the DB, so a missing connection is fatal in every
	// mode (previously only runner mode failed fast and the server bound
	// and returned 500s).
	db, dbErr := database.GetDB()
	if dbErr != nil {
		log.Fatalf("Database connection required: %v", dbErr)
	}

	// Run database migrations automatically on startup
	if db != nil {
		if err := prometheus.Register(collectors.NewDBStatsCollector(db, "goatflow")); err != nil {
			log.Printf("Warning: DB stats collector registration failed: %v", err)
		}
		log.Println("Running database migrations...")
		if err := guardMySQL8(db); err != nil {
			log.Fatalf("Database guard: %v", err)
		}
		applied, err := database.RunMigrations(db)
		if err != nil {
			log.Printf("⚠️  Migration warning: %v", err)
			// Don't fail startup - migrations use IF NOT EXISTS patterns
		} else if applied > 0 {
			log.Printf("✅ Applied %d migration(s)", applied)
		} else {
			log.Println("✅ Database schema is up to date")
		}

		// Initialize API token service (enables gf_* token authentication)
		api.InitAPITokenService(db)
	}

	// Handle runner mode
	if *mode == "runner" {
		runRunner(db)
		return
	}

	middleware.ValidateAPIRateLimitConfig()

	// First-boot admin bootstrap: on a fresh install the seeded admin
	// (root@localhost) is factory-disabled with a random password. If the
	// deployment provided GOATFLOW_ADMIN_PASSWORD (e.g. via the TrueNAS
	// install wizard), apply it as the initial admin password — strictly
	// one-shot, and never overriding a live account.
	bootstrapAdminFromEnv(db)

	// Set Gin mode
	if config.IsProductionEnv(config.Get()) {
		gin.SetMode(gin.ReleaseMode)
	} else {
		gin.SetMode(gin.DebugMode)
	}

	// Handlers are self-registered via init() into routing.GlobalHandlerMap.
	// This happens automatically when api package is imported (ensureCoreHandlers runs).
	// No manual handler registration needed here.

	// Load configuration
	configDir = os.Getenv("CONFIG_DIR")
	if configDir == "" {
		configDir = "/app/config"
	}
	if err := config.Load(configDir); err != nil {
		log.Printf("Warning: Failed to load config: %v", err)
		// Continue with defaults
	}

	// Initialize email provider
	if cfg := config.Get(); cfg != nil && cfg.Email.Enabled && cfg.Email.SMTP.Host != "" {
		smtpProvider := notifications.NewSMTPProvider(&cfg.Email)
		notifications.SetEmailProvider(smtpProvider)
		log.Println("📧 Email provider initialized (SMTP)")
	} else {
		log.Println("⚠️  Email provider not configured - notifications disabled")
	}

	// Ticket number generator wiring (prep refactor)
	setup := ticketnumber.SetupFromConfig(configDir)
	// Provide the Config.yaml settings (Auth::Providers) to the auth service.
	{
		vm := yamlmgmt.NewVersionManager(configDir)
		adapter := yamlmgmt.NewConfigAdapter(vm)
		if err := adapter.ImportConfigYAML(filepath.Join(configDir, "Config.yaml")); err != nil {
			log.Printf("Warning: auth provider order not read from Config.yaml: %v", err)
		}
		platformservice.SetConfigAdapter(adapter)
	}
	if err := platformservice.ValidateAuthProviders(); err != nil {
		log.Fatalf("Auth configuration: %v", err)
	}
	auth.SetUserRepoFactory(func(db *sql.DB) auth.UserLookup {
		return repository.NewUserRepository(db)
	})
	template.SetMaintenanceCheckerFactory(func(db *sql.DB) template.MaintenanceChecker {
		return repository.NewSystemMaintenanceRepository(db)
	})
	template.SetContextHelpers(middleware.GetLanguage, shared.GetUserIDFromCtxUint)
	middleware.SetSessionServiceFactory(func(db *sql.DB) middleware.SessionChecker {
		return service.NewSessionService(repository.NewSessionRepository(db))
	})
	middleware.SetMaintenanceCheckerFactory(func(db *sql.DB) middleware.MaintenanceChecker {
		return repository.NewSystemMaintenanceRepository(db)
	})
	middleware.SetQueueAccessCheckerFactory(func(db *sql.DB) middleware.QueueAccessChecker {
		return service.NewQueueAccessService(db)
	})
	middleware.SetTicketQueueResolverFactory(func() middleware.TicketQueueResolver {
		return &repository.TicketQueueResolverImpl{}
	})
	shared.SetSessionManagerFactory(func(db *sql.DB) shared.SessionManager {
		return service.NewSessionService(repository.NewSessionRepository(db))
	})
	ticketNumGen := setup.Generator
	systemID := setup.SystemID

	var emailHandler connector.Handler
	if db != nil {
		ticketRepo := repository.NewTicketRepository(db)
		articleRepo := repository.NewArticleRepository(db)
		ticketSvc := service.NewTicketService(ticketRepo, service.WithArticleRepository(articleRepo))
		queueRepo := repository.NewQueueRepository(db)
		dispatchRulesPath := filepath.Join(configDir, "email_dispatch.yaml")
		dispatchProvider, err := filters.NewFileDispatchRuleProvider(dispatchRulesPath)
		if err != nil {
			log.Printf("postmaster: failed to load dispatch rules: %v", err)
		}
		externalRules, err := filters.LoadExternalTicketRules(filepath.Join(configDir, "external_ticket_rules.yaml"))
		if err != nil {
			log.Printf("postmaster: failed to load external ticket rules: %v", err)
		}
		processor := postmaster.NewTicketProcessor(
			ticketSvc,
			postmaster.WithTicketProcessorQueueLookup(func(ctx context.Context, name string) (int, error) {
				queue, err := queueRepo.GetByName(name)
				if err != nil {
					return 0, err
				}
				return int(queue.ID), nil
			}),
			postmaster.WithTicketProcessorArticleLookup(articleRepo),
			postmaster.WithTicketProcessorTicketFinder(ticketRepo),
			postmaster.WithTicketProcessorQueueFinder(queueRepo),
			postmaster.WithTicketProcessorArticleStore(articleRepo),
			postmaster.WithTicketProcessorMessageLookup(articleRepo),
			postmaster.WithTicketProcessorDatabase(db),
		)
		var filterList []filters.Filter
		// DBSourceFilter runs first to apply database-configured postmaster filters
		// (equivalent to OTRS's PostMaster::PreFilterModule###000-MatchDBSource)
		filterList = append(filterList, filters.NewDBSourceFilter(db, log.Default()))
		filterList = append(filterList,
			filters.NewHeaderTokenFilter(log.Default()),
			filters.NewSubjectTokenFilter(log.Default()),
			filters.NewBodyTokenFilter(log.Default()),
			filters.NewAttachmentTokenFilter(log.Default()),
		)
		if externalFilter := filters.NewExternalTicketNumberFilter(externalRules, log.Default()); externalFilter != nil {
			filterList = append(filterList, externalFilter)
		}
		if dispatchProvider != nil {
			filterList = append(filterList, filters.NewDispatchFromMapFilter(dispatchProvider, log.Default()))
		}
		var trustedHeaders []string
		if cfg := config.Get(); cfg != nil {
			trustedHeaders = cfg.Email.Inbound.TrustedHeaders
		}
		filterList = append(filterList, filters.NewTrustedHeadersFilter(log.Default(), trustedHeaders...))
		// The decision filter runs last so explicit rules and follow-ups win.
		// The plugin manager is created later in startup, so it is read per
		// message.
		filterList = append(filterList, filters.NewDecisionFilter(
			func() filters.PluginCaller {
				if m := api.GetPluginManager(); m != nil {
					return m
				}
				return nil
			},
			func() (sysconfig.DecisionFilterConfig, error) { return sysconfig.LoadDecisionFilterConfig(db) },
			log.Default(),
		))
		chain := filters.NewChain(filterList...)
		emailHandler = &postmaster.Service{
			FilterChain: chain,
			Handler:     processor,
		}
	}

	// Initialize OIDC state store (in-memory) and the HTTP client for IdP
	// discovery/token exchanges; IdP URLs are admin-set, so the client carries
	// the webhook address guard.
	auth.SetStateStore(auth.NewMemoryStateStore())
	auth.SetOIDCClient(webhook.NewHTTPClient(30 * time.Second))

	// Create router for YAML routes
	r := gin.New()
	middleware.ConfigureTrustedProxies(r)
	r.Use(middleware.Tracing())

	customerOnly := config.CustomerFEOnly()
	if customerOnly {
		r.Use(api.CustomerOnlyGuard(true))
		log.Println("🔒 Customer FE mode: admin routes disabled")

		r.NoRoute(func(c *gin.Context) {
			c.Redirect(http.StatusFound, api.RootRedirectTarget())
		})
	}

	// Security headers (CSP, X-Frame-Options, X-Content-Type-Options, etc.)
	r.Use(middleware.SecurityHeaders())

	// Demo mode middleware (sets is_demo context on all requests when enabled)
	r.Use(middleware.DemoMode())

	// Global i18n middleware (language detection via ?lang=, cookie, user, Accept-Language)
	i18nMW := middleware.NewI18nMiddleware()
	r.Use(i18nMW.Handle())

	// Configure larger multipart memory limit for large article content
	r.MaxMultipartMemory = 128 << 20 // 128MB

	// Initialize template renderer
	templateDir := os.Getenv("TEMPLATES_DIR")
	if templateDir == "" {
		candidates := []string{
			"./templates",
			"./web/templates",
			"/app/templates",
			"/app/web/templates",
		}
		for _, candidate := range candidates {
			if fi, err := os.Stat(candidate); err == nil && fi.IsDir() {
				templateDir = candidate
				break
			}
		}
		if templateDir == "" {
			log.Fatalf("FATAL: templates directory not found (checked %v); set TEMPLATES_DIR", candidates)
		}
	}
	renderer, err := shared.NewTemplateRenderer(templateDir)
	if err != nil {
		log.Fatalf("FATAL: failed to initialize template renderer (dir=%s): %v", templateDir, err) // #nosec G706 -- TEMPLATES_DIR is operator config, not request input
	}
	shared.SetGlobalRenderer(renderer)
	log.Printf("✅ Template renderer initialized (dir=%s)", templateDir) // #nosec G706 -- TEMPLATES_DIR is operator config, not request input

	// Ticket hard deletes (recycle bin purge) remove article content through
	// the configured article store.
	deletion.SetArticleContentDeleter(storage.DeleteArticleContent)

	// Initialize plugin system
	log.Println("🔌 Initializing plugin system...")
	pluginHostOpts := []plugin.ProdHostAPIOption{plugin.WithArticleAttachmentStore(api.PluginArticleAttachmentStore{})}
	if db != nil {
		pluginHostOpts = append(pluginHostOpts, plugin.WithDB("default", db))
	}
	if valkeyCache != nil {
		pluginHostOpts = append(pluginHostOpts, plugin.WithCache(valkeyCache))
	}
	// Thumbnail service — server-side image thumbnails via libvips (govips v2.16.0).
	// govips is initialised above (vips.Startup) and the Dockerfile ships vips-dev vips-heif.
	// No Redis cache here: the wired closure calls GenerateThumbnail directly; the
	// GetOrCreateThumbnail cache path is unused until a caller adopts it.
	thumbSvc := service.NewThumbnailService(nil)
	pluginHostOpts = append(pluginHostOpts, plugin.WithThumbnailService(
		plugin.NewThumbnailGenerator(func(data []byte, contentType string, maxWidth, maxHeight int) ([]byte, string, error) {
			// PDFs: rasterise page 1 with poppler's pdftoppm — the same path the
			// platform attachment thumbnail route uses — so plugin-served
			// previews match. Image types go through libvips as before.
			if strings.EqualFold(strings.TrimSpace(contentType), "application/pdf") {
				if png, err := pdfthumb.RenderPage1(data); err == nil {
					return png, "image/png", nil
				}
				ph, phCT := service.GetPlaceholderThumbnail("application/pdf")
				return ph, phCT, nil
			}
			return thumbSvc.GenerateThumbnail(data, contentType, service.ThumbnailOptions{
				Width: maxWidth, Height: maxHeight, Quality: 85, Format: "jpeg",
			})
		}),
	))
	pluginHost := plugin.NewProdHostAPI(pluginHostOpts...)
	sseBroker := plugin.NewSSEBroker()
	pluginHost.SSEBroker = sseBroker
	api.SetPluginSSEBroker(sseBroker)
	pluginMgr := plugin.NewManager(pluginHost)
	// Wire PluginManager back to HostAPI for plugin-to-plugin calls
	pluginHost.PluginManager = pluginMgr
	api.SetPluginManager(pluginMgr)
	plugin.SetTemplatePluginManager(pluginMgr) // Enable {% use %} template tag
	templateOverrides := plugin.NewTemplateOverrideRegistry(pluginMgr)
	plugin.SetTemplateOverrides(templateOverrides)
	shared.SetTemplateOverrideProvider(templateOverrides) // Enable template overrides

	// Install the plugin-access checker so the template renderer can
	// filter customer-facing nav items against per-user entitlement
	// (see SetPluginAccessChecker docstring).
	shared.SetPluginAccessChecker(api.HasPluginAccess)

	// Wire the captive-plugin landing resolver so CustomerPortalGate can
	// redirect a captive org's customers to the right plugin path. Uses
	// the same plugin manager as every other plugin-related lookup.
	middleware.SetCaptivePluginLandingResolver(func(name string) string {
		if mgr := api.GetPluginManager(); mgr != nil {
			return mgr.LandingPageFor(name)
		}
		return ""
	})

	// Provide plugin menu items to all templates (sidebar/nav)
	shared.SetPluginMenuProvider(func(location string) []map[string]any {
		items := pluginMgr.MenuItems(location)
		result := make([]map[string]any, 0, len(items))
		for _, item := range items {
			entry := map[string]any{
				"PluginName": item.PluginName,
				"ID":         item.MenuItemSpec.ID,
				"Label":      item.MenuItemSpec.Label,
				"Icon":       item.MenuItemSpec.Icon,
				"Path":       item.MenuItemSpec.Path,
				"Order":      item.MenuItemSpec.Order,
			}
			if len(item.MenuItemSpec.Children) > 0 {
				children := make([]map[string]any, 0, len(item.MenuItemSpec.Children))
				for _, child := range item.MenuItemSpec.Children {
					children = append(children, map[string]any{
						"ID":    child.ID,
						"Label": child.Label,
						"Icon":  child.Icon,
						"Path":  child.Path,
					})
				}
				entry["Children"] = children
			}
			result = append(result, entry)
		}
		return result
	})

	// Provide hidden menu items to all templates (nav control by plugins)
	shared.SetHiddenMenuProvider(func() map[string]bool {
		items := pluginMgr.HiddenMenuItems()
		result := make(map[string]bool, len(items))
		for _, id := range items {
			result[id] = true
		}
		return result
	})

	// Provide plugin landing page for post-login redirect
	shared.SetLandingPageProvider(func() string {
		return pluginMgr.LandingPage()
	})

	// Per-agent app mode (plugin AppMode): navigation, branding and the
	// post-login landing page for the agents in a plugin's groups.
	shared.SetAppModeProvider(api.AppModeForUser)

	// Register core dashboard widgets plugin
	dashboardPlugin := core.NewDashboardPlugin()
	if err := pluginMgr.Register(context.Background(), dashboardPlugin); err != nil {
		log.Printf("⚠️  Failed to register dashboard-core plugin: %v", err)
	} else {
		log.Printf("✅ Plugin registered: %s v%s", dashboardPlugin.GKRegister().Name, dashboardPlugin.GKRegister().Version)
	}

	// Load WASM plugins from plugins directory
	pluginDir := os.Getenv("PLUGIN_DIR")
	if pluginDir == "" {
		pluginDir = filepath.Join(configDir, "plugins")
	}
	// A plugin dir on a volume outlives the image: bring the bundled plugins
	// in it up to this release's versions before loading anything.
	bundledDir := os.Getenv(pluginloader.BundledPluginDirEnv)
	if bundledDir == "" {
		bundledDir = "bundled-plugins"
	}
	bundledSync, err := pluginloader.SyncBundledPlugins(bundledDir, pluginDir)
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
	api.SetPluginDir(pluginDir) // Enable plugin uploads

	// Plugin signatures: required unless GOATFLOW_REQUIRE_SIGNATURES=0.
	verifier, err := signing.VerifierFromEnv()
	if err != nil {
		log.Fatalf("plugin signatures: %v", err)
	}
	if !verifier.Required {
		slog.Warn("plugin signatures are not required (GOATFLOW_REQUIRE_SIGNATURES=0): unsigned plugins will load; use this only on a development system")
	}
	api.SetPluginVerifier(verifier)
	loaderOpts := []pluginloader.LoaderOption{pluginloader.WithVerifier(verifier)}
	if os.Getenv("GOATFLOW_PLUGIN_LAZY_LOAD") == "true" {
		loaderOpts = append(loaderOpts, pluginloader.WithLazyLoading())
	}

	pluginLoader := pluginloader.NewLoader(pluginDir, pluginMgr, nil, loaderOpts...)
	loadedCount, loadErrs := pluginLoader.LoadAll(context.Background())

	// Wire lazy loader to manager for on-demand loading
	pluginMgr.SetLazyLoader(pluginLoader)
	api.SetPluginReloader(pluginLoader.LoadOrReload) // Enable load/reload on upload
	api.SetPluginUnloader(pluginLoader.Unload)       // Enable stop before binary replacement

	if os.Getenv("GOATFLOW_PLUGIN_LAZY_LOAD") == "true" {
		log.Printf("🔌 Discovered %d WASM plugin(s) (lazy loading enabled)", loadedCount) // #nosec G706 -- integer count, no log-injection surface
	} else if loadedCount > 0 {
		log.Printf("✅ Loaded %d WASM plugin(s) from %s", loadedCount, pluginDir) // #nosec G706 -- plugin dir is operator config, not request input
	}
	for _, err := range loadErrs {
		log.Printf("⚠️  Plugin load error: %v", err)
	}

	// Enable hot reload for plugins in development mode
	// Hot reload: enabled by default, disable with GOATFLOW_PLUGIN_HOT_RELOAD=false
	if os.Getenv("GOATFLOW_PLUGIN_HOT_RELOAD") != "false" {
		if err := pluginLoader.WatchDir(context.Background()); err != nil {
			log.Printf("⚠️  Plugin hot reload disabled: %v", err)
		}
	}

	// Plugin health checker: periodically probes every loaded plugin
	// and marks it unhealthy after N consecutive failures. Surfaces
	// silent zombie plugins (gRPC channel alive but process wedged)
	// that otherwise only get noticed when user traffic hits them.
	//
	// Auto-recovery: with the loader wired as the Restarter, unhealthy
	// plugins are auto-reloaded with exponential backoff (5s → 5min)
	// and a crash-loop guard (>5 attempts in 10min → abandon, requires
	// admin reset). Disable health checking entirely with
	// GOATFLOW_PLUGIN_HEALTH_CHECK=false; disable just auto-restart with
	// GOATFLOW_PLUGIN_AUTO_RESTART=false.
	if os.Getenv("GOATFLOW_PLUGIN_HEALTH_CHECK") != "false" {
		if os.Getenv("GOATFLOW_PLUGIN_AUTO_RESTART") != "false" {
			pluginMgr.SetRestarter(pluginLoader)
		}
		healthStop := pluginMgr.StartHealthChecker(0, 0) // defaults (60s interval, 5s probe)
		defer healthStop()
	}

	// Register plugin-defined routes with the router
	// (done later after router is created)

	// Load YAML routes through the API-backed routing resolver.
	routesDir := os.Getenv("ROUTES_DIR")
	if routesDir == "" {
		routesDir = "/app/routes"
	}

	// Mount unified dynamic engine (YAML routes + plugin routes, hot-reloadable)
	api.MountDynamicEngine(r, routesDir)

	// Auto-create groups declared by plugins (idempotent).
	api.EnsurePluginGroups()

	if dbErr == nil && db != nil {
		if err := api.SetupDynamicModules(db); err != nil {
			log.Printf("⚠️  Dynamic modules unavailable: %v", err)
		} else {
			log.Println("✅ Dynamic module system initialized")
		}
	} else {
		log.Printf("⚠️  Skipping dynamic modules (db unavailable: %v)", dbErr)
	}

	// Runtime audit: verify the core YAML API endpoints were registered
	if missing := api.MissingCoreRoutes(r); len(missing) > 0 {
		log.Printf("⚠️  Route audit: missing expected routes: %v (check the routes/*.yaml files loaded)", missing)
	} else {
		log.Printf("✅ Route audit passed: core endpoints present")
	}

	// Initialize real DB-backed ticket number store (OTRS-compatible)
	if db, dbErr := database.GetDB(); dbErr == nil && db != nil && ticketNumGen != nil {
		if _, err := db.Exec(database.ConvertPlaceholders("SELECT 1 FROM ticket_number_counter LIMIT 1")); err != nil {
			log.Printf("🚨 ticket_number_counter table not accessible: %v", err)
		} else {
			store := ticketnumber.NewDBStore(db, systemID)
			repository.SetTicketNumberGenerator(ticketNumGen, store)
			log.Printf("🧮 Ticket number store initialized (date-based=%v)", ticketNumGen.IsDateBased())
		}
	} else {
		log.Printf("⚠️  Ticket number store not initialized (dbErr=%v)", dbErr)
	}

	// Config duplicate key audit (best-effort; non-fatal)
	func() {
		vm := yamlmgmt.GetVersionManager()
		if vm == nil {
			return
		}
		adapter := yamlmgmt.NewConfigAdapter(vm)
		settings, err := adapter.GetConfigSettings()
		if err != nil || len(settings) == 0 {
			return
		}
		seen := make(map[string]bool)
		dups := []string{}
		for _, s := range settings {
			name, _ := s["name"].(string)
			if name == "" {
				continue
			}
			if seen[name] {
				dups = append(dups, name)
				continue
			}
			seen[name] = true
		}
		if len(dups) > 0 {
			log.Printf("⚠️  Duplicate config setting names detected (first occurrence wins): %v", dups)
		}
	}()

	log.Println("✅ Backend initialized successfully")

	// Scheduler ownership: the customer-facing frontend is UI-only. Running
	// the scheduler there duplicates cron jobs against the main app (built-in
	// and plugin-registered alike) — same-DB races, wasted CPU, and silent
	// row loss when a plugin uses `INSERT IGNORE` to dedupe composite keys.
	// stopScheduler cancels the scheduler and waits until its running jobs
	// have returned (bounded inside Service.Run). Nil when it never started.
	var stopScheduler func()
	switch {
	case customerOnly:
		log.Println("scheduler: disabled (CUSTOMER_FE_ONLY)")
	case dbErr != nil || db == nil:
		log.Printf("scheduler: disabled (database unavailable: %v)", dbErr)
	default:
		loc := time.UTC
		cfg := config.Get()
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
		jobs := buildSchedulerJobsFromConfig(cfg)
		if len(jobs) > 0 {
			options = append(options, scheduler.WithJobs(jobs))
		}
		sched := scheduler.NewService(db, options...)

		pluginAdapter := scheduler.NewPluginAdapter(sched)
		if pluginJobCount := plugin.RegisterPluginJobs(pluginMgr, pluginAdapter); pluginJobCount > 0 {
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
		stopScheduler = func() {
			cancel()
			<-schedDone
		}
		log.Println("scheduler: background job runner started")
	}
	// Main-engine API routes (i18n, plugin management, plugin SSE stream).
	// /admin/debug/* now live in routes/admin.yaml behind auth+admin.
	api.RegisterCoreRoutes(r, sseBroker)

	// Example of using generator early (warm path) – ensure repository updated elsewhere to accept it
	_ = ticketNumGen

	// Start server
	port := os.Getenv("APP_PORT")
	if port == "" {
		port = "8080"
	}

	fmt.Printf("Starting GoatFlow HTMX server on port %s\n", port)
	fmt.Println("Available routes:")
	fmt.Printf("  GET  /          -> Redirect to %s\n", api.RootRedirectTarget())
	fmt.Println("  GET  /customer  -> Customer dashboard")
	fmt.Println("  GET  /customer/login -> Customer login page")
	fmt.Println("  POST /customer/login -> Customer login submit")
	fmt.Println("  POST /api/auth/login -> HTMX login")

	// Serve via http.Server so SIGTERM can drain in-flight connections
	// (connection draining) instead of killing requests mid-flight.
	// Worst-case stop time is max(DRAIN_TIMEOUT, scheduler stop 5s) +
	// gracefulShutdownTimeout for plugins; the shipped compose files and
	// Helm chart give the container a stop grace period above that.
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: r,
		// Bound header reads so slow-header clients (Slowloris) cannot hold
		// connections open; bodies stay unbounded for large uploads/SSE.
		ReadHeaderTimeout: serverReadHeaderTimeout,
		// IdleTimeout must exceed ReadTimeout (default 0) to avoid the
		// "http: Server.ReadTimeout is shorter than KeepAlive" warning;
		// we rely on the default idle behaviour and cap it conservatively.
		IdleTimeout: 120 * time.Second,
	}

	// Graceful shutdown on SIGTERM/SIGINT: stop accepting new connections,
	// drain in-flight requests up to DrainTimeout, then shut down plugins.
	drainTimeout := drainTimeoutFromEnv()

	done := make(chan error, 1)
	go func() {
		// Bind the listener up-front so a port conflict fails fast,
		// matching r.Run's behaviour.
		l, err := net.Listen("tcp", srv.Addr)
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

	// Optional standalone Prometheus endpoint on METRICS_PORT (default 9090),
	// enabled when METRICS_ENABLED=true. This lets a monitoring stack scrape
	// metrics without routing through the app port. When disabled/unset the
	// /metrics route on the app port is still available.
	var metricsSrv *http.Server
	if strings.EqualFold(os.Getenv("METRICS_ENABLED"), "true") || os.Getenv("METRICS_ENABLED") == "1" {
		metricsPort := os.Getenv("METRICS_PORT")
		if metricsPort == "" {
			metricsPort = "9090"
		}
		bind := os.Getenv("METRICS_BIND")
		if bind == "" {
			bind = "127.0.0.1"
		}
		metricsSrv = &http.Server{
			Addr:              bind + ":" + metricsPort,
			Handler:           promhttp.Handler(),
			ReadHeaderTimeout: serverReadHeaderTimeout,
			IdleTimeout:       120 * time.Second,
		}
		go func() {
			if err := metricsSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("⚠️  metrics listener on %s stopped: %v", metricsPort, err) // #nosec G706 -- METRICS_PORT is operator config, not request input
			}
		}()
		log.Printf("Prometheus metrics exposed on :%s (METRICS_ENABLED)", metricsPort) // #nosec G706 -- METRICS_PORT is operator config, not request input
	}

	// Signal watcher: on SIGTERM/SIGINT, shut the server down gracefully.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)

	var stopReason string
	select {
	case sig := <-sigCh:
		stopReason = fmt.Sprintf("received %v", sig)
	case err := <-done:
		if err != nil {
			// Bind or runtime error: tear down plugins and exit non-zero.
			if stopScheduler != nil {
				stopScheduler()
			}
			pluginLoader.StopWatch()
			if err := pluginMgr.ShutdownAll(context.Background()); err != nil {
				log.Printf("⚠️  Plugin shutdown error: %v", err)
			}
			log.Fatalf("server failed: %v", err)
		}
		stopReason = "server stopped"
	}

	log.Printf("Shutting down: %s — draining connections (timeout %s)\n", stopReason, drainTimeout)

	// Stop the scheduler while HTTP drains: cancelling it aborts running
	// jobs, and stopScheduler returns once they have (at most 5s).
	schedStopped := make(chan struct{})
	go func() {
		defer close(schedStopped)
		if stopScheduler != nil {
			stopScheduler()
		}
	}()

	// Drain in-flight HTTP connections on the app port and the metrics
	// listener together, both bounded by DRAIN_TIMEOUT.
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

	// Stop plugin hot reload watcher
	pluginLoader.StopWatch()
	// Shutdown plugins gracefully — bounded so one hung plugin can't delay
	// the process exit indefinitely. Per-plugin timeouts are set from each
	// plugin's ResourcePolicy inside ShutdownAll; this outer deadline is
	// the hard cap.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), gracefulShutdownTimeout)
	if err := pluginMgr.ShutdownAll(shutdownCtx); err != nil {
		log.Printf("⚠️  Plugin shutdown error: %v", err)
	}
	shutdownCancel()
}

// gracefulShutdownTimeout is the overall ceiling on how long goatflow
// will wait for plugins to shut down before exiting. Per-plugin
// deadlines are shorter (from each plugin's ResourcePolicy) and are
// applied inside Manager.ShutdownAll; this value just bounds the total.
const gracefulShutdownTimeout = 30 * time.Second

// serverReadHeaderTimeout bounds how long the HTTP listeners wait for a
// client's request headers, so slow-header (Slowloris) clients cannot pin
// connections open. Request bodies are not covered: large uploads and SSE
// streams keep working.
const serverReadHeaderTimeout = 10 * time.Second

// defaultDrainTimeout is how long shutdown waits for in-flight HTTP
// requests when DRAIN_TIMEOUT is unset or invalid. With the scheduler
// stop (5s, in parallel) and the plugin cap above, a server stops within
// 35s; the runner uses the same value to wait for cancelled tasks.
const defaultDrainTimeout = 5 * time.Second

// drainTimeoutFromEnv reads DRAIN_TIMEOUT. An unusable value is logged as
// an error and the default is used, so a typo never blocks a restart.
func drainTimeoutFromEnv() time.Duration {
	d, err := parseDrainTimeout(os.Getenv("DRAIN_TIMEOUT"))
	if err != nil {
		log.Printf("❌ %v; using the default %s", err, defaultDrainTimeout)
	}
	return d
}

// parseDrainTimeout parses a DRAIN_TIMEOUT value. Empty means the default;
// anything that is not a positive Go duration returns the default and an
// error naming the bad value.
func parseDrainTimeout(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return defaultDrainTimeout, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return defaultDrainTimeout, fmt.Errorf("invalid DRAIN_TIMEOUT %q: want a positive Go duration such as 5s or 1m", v)
	}
	return d, nil
}

func initValkeyCache(cfg *config.Config) *cache.RedisCache {
	if cfg == nil {
		return nil
	}
	vc := cfg.Valkey
	if vc.Host == "" || vc.Port == 0 {
		return nil
	}
	ttl := vc.Cache.TTL
	if ttl == 0 {
		ttl = time.Hour
	}
	redisCfg := &cache.CacheConfig{
		RedisAddr:     []string{vc.GetValkeyAddr()},
		RedisPassword: vc.Password,
		RedisDB:       vc.DB,
		ClusterMode:   false,
		DefaultTTL:    ttl,
		KeyPrefix:     vc.Cache.Prefix,
		MaxRetries:    vc.MaxRetries,
		PoolSize:      vc.PoolSize,
		MinIdleConns:  vc.MinIdleConns,
		DialTimeout:   5 * time.Second,
		ReadTimeout:   5 * time.Second,
		WriteTimeout:  5 * time.Second,
	}

	cacheClient, err := cache.NewRedisCache(redisCfg)
	if err != nil {
		log.Printf("valkey cache disabled: %v", err)
		return nil
	}
	return cacheClient
}

// runRunner starts the background task runner.
func runRunner(db *sql.DB) {
	log.Println("Starting GoatFlow background task runner...")

	// Create task registry
	registry := runner.NewTaskRegistry()

	// Get email configuration
	emailCfg := config.Get()
	if emailCfg == nil {
		log.Fatal("Configuration not available")
	}

	// Register email queue task
	emailTask := tasks.NewEmailQueueTask(db, &emailCfg.Email)
	registry.Register(emailTask)

	// Register session cleanup task
	sessionCleanupTask := tasks.NewSessionCleanupTask(db)
	registry.Register(sessionCleanupTask)

	// Register outbound webhook dispatch task
	registry.Register(tasks.NewWebhookDispatchTask(db))

	// Register ticket notification rule evaluation (Admin -> Ticket Notifications)
	registry.Register(tasks.NewNotificationEventsTask(db))

	// Keep the Zinc/Elasticsearch index in sync (SEARCH_BACKEND=zinc|elasticsearch)
	if searchCfg, err := search.ConfigFromEnv(); err != nil {
		log.Printf("search-index task not registered: %v", err)
	} else if searchCfg != nil {
		registry.Register(tasks.NewSearchIndexTask(db, search.NewExternalBackend(*searchCfg)))
	}

	log.Printf("Registered %d background tasks", len(registry.All()))

	// SIGTERM/SIGINT cancel ctx: the runner stops scheduling, cancels its
	// running tasks and waits up to DRAIN_TIMEOUT for them to return.
	taskRunner := runner.NewRunner(registry, drainTimeoutFromEnv())
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := taskRunner.Start(ctx); err != nil {
		if ctx.Err() != nil {
			// Stopping: tasks outlived DRAIN_TIMEOUT and are abandoned.
			log.Printf("Runner stopped: %v", err)
			return
		}
		log.Fatalf("Runner failed: %v", err)
	}
}

func defaultTraceServiceName(mode string) string {
	if mode == "runner" {
		return "goatflow-runner"
	}
	if config.CustomerFEOnly() {
		return "goatflow-customer-fe"
	}
	return "goatflow"
}
