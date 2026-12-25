package main

import (
	"database/sql"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
	pluginloader "github.com/goatkit/goatflow/internal/platform/plugin/loader"
)

// This file holds the startup/decision logic that main() used to inline, so
// it can be tested without booting the server. Each helper preserves the
// exact env precedence and defaults main() previously applied.

// parseFlags parses the CLI flags and returns the run mode. It uses a
// ContinueOnError FlagSet so callers (and tests) get an error instead of
// the process exiting inside flag.Parse.
func parseFlags(args []string) (string, error) {
	fs := flag.NewFlagSet("goats", flag.ContinueOnError)
	mode := fs.String("mode", "server", "Run mode: server (default) or runner")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	return *mode, nil
}

// envOr returns the env value for key, or def when it is unset or empty.
// It mirrors the `if v := os.Getenv(k); v == "" { v = def }` idiom used
// throughout main().
func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}

// resolveConfigDir returns CONFIG_DIR, defaulting to /app/config.
func resolveConfigDir(getenv func(string) string) string {
	return envOr(getenv, "CONFIG_DIR", "/app/config")
}

// resolvePluginDir returns PLUGIN_DIR, defaulting to <configDir>/plugins.
func resolvePluginDir(getenv func(string) string, configDir string) string {
	if v := getenv("PLUGIN_DIR"); v != "" {
		return v
	}
	return configDir + "/plugins"
}

// resolveBundledPluginDir returns the bundled-plugins override env var,
// defaulting to "bundled-plugins".
func resolveBundledPluginDir(getenv func(string) string) string {
	return envOr(getenv, pluginloader.BundledPluginDirEnv, "bundled-plugins")
}

// resolveRoutesDir returns ROUTES_DIR, defaulting to /app/routes.
func resolveRoutesDir(getenv func(string) string) string {
	return envOr(getenv, "ROUTES_DIR", "/app/routes")
}

// resolveAppPort returns APP_PORT, defaulting to "8080".
func resolveAppPort(getenv func(string) string) string {
	return envOr(getenv, "APP_PORT", "8080")
}

// resolveTemplateDir returns TEMPLATES_DIR when set. Otherwise it returns
// the first candidate directory that exists and is a directory, or an error
// naming every candidate tried.
func resolveTemplateDir(getenv func(string) string, stat func(string) (os.FileInfo, error)) (string, error) {
	if dir := getenv("TEMPLATES_DIR"); dir != "" {
		return dir, nil
	}
	candidates := []string{
		"./templates",
		"./web/templates",
		"/app/templates",
		"/app/web/templates",
	}
	for _, candidate := range candidates {
		if fi, err := stat(candidate); err == nil && fi.IsDir() {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("templates directory not found (checked %v); set TEMPLATES_DIR", candidates)
}

// metricsConfig is the resolved standalone Prometheus listener config.
type metricsConfig struct {
	Enabled bool
	Addr    string
	Port    string
	Bind    string
}

// metricsConfigFromEnv resolves METRICS_ENABLED/METRICS_PORT/METRICS_BIND.
// Enabled only for "true" (any case) or "1"; port defaults to 9090 and
// bind to 127.0.0.1.
func metricsConfigFromEnv(getenv func(string) string) metricsConfig {
	cfg := metricsConfig{
		Enabled: strings.EqualFold(getenv("METRICS_ENABLED"), "true") || getenv("METRICS_ENABLED") == "1",
		Port:    envOr(getenv, "METRICS_PORT", "9090"),
		Bind:    envOr(getenv, "METRICS_BIND", "127.0.0.1"),
	}
	cfg.Addr = cfg.Bind + ":" + cfg.Port
	return cfg
}

// Plugin feature flags: lazy load is opt-in ("true" only); hot reload,
// health checking and auto-restart are opt-out (anything but "false").
func pluginLazyLoadEnabled(getenv func(string) string) bool {
	return getenv("GOATFLOW_PLUGIN_LAZY_LOAD") == "true"
}

func pluginHotReloadEnabled(getenv func(string) string) bool {
	return getenv("GOATFLOW_PLUGIN_HOT_RELOAD") != "false"
}

func pluginHealthCheckEnabled(getenv func(string) string) bool {
	return getenv("GOATFLOW_PLUGIN_HEALTH_CHECK") != "false"
}

func pluginAutoRestartEnabled(getenv func(string) string) bool {
	return getenv("GOATFLOW_PLUGIN_AUTO_RESTART") != "false"
}

// shouldValidateSecrets reports whether startup must refuse a missing or
// weak token secret. The runner serves no HTTP, so it is exempt.
func shouldValidateSecrets(mode string) bool {
	return mode != "runner"
}

// ginModeForConfig picks Gin's mode from the resolved app environment:
// release only when production, debug otherwise.
func ginModeForConfig(cfg *config.Config) string {
	if config.IsProductionEnv(cfg) {
		return gin.ReleaseMode
	}
	return gin.DebugMode
}

// schedulerEnabled reports whether the background scheduler should start:
// never for the customer-facing-only frontend, and never without a DB.
func schedulerEnabled(customerOnly bool, dbErr error, db *sql.DB) bool {
	return !customerOnly && dbErr == nil && db != nil
}

// duplicateSettingNames returns, in encounter order, the names that appear
// more than once in settings (first occurrence wins). Entries without a
// string "name" are ignored, as before.
func duplicateSettingNames(settings []map[string]any) []string {
	seen := make(map[string]bool)
	var dups []string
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
	return dups
}

// buildHTTPServer builds an HTTP server with the shared header/idle bounds
// used for both the app and the standalone metrics listeners.
func buildHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: serverReadHeaderTimeout,
		IdleTimeout:       120 * time.Second,
	}
}

// valkeyCacheConfig builds the Redis cache config from cfg, reporting
// ok=false when caching must stay disabled: no config, no host, or no port.
// The cache TTL defaults to one hour when unset.
func valkeyCacheConfig(cfg *config.Config) (*cache.CacheConfig, bool) {
	if cfg == nil {
		return nil, false
	}
	vc := cfg.Valkey
	if vc.Host == "" || vc.Port == 0 {
		return nil, false
	}
	ttl := vc.Cache.TTL
	if ttl == 0 {
		ttl = time.Hour
	}
	return &cache.CacheConfig{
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
	}, true
}

// mysqlVersionError classifies a server VERSION() result: MariaDB is
// accepted, anything else (i.e. MySQL) is rejected because the migrations
// are written for MariaDB.
func mysqlVersionError(version string) error {
	if strings.Contains(version, "MariaDB") {
		return nil
	}
	return fmt.Errorf("DB_DRIVER=mysql detected MySQL %s; goatflow migrations require MariaDB — set DB_DRIVER=mariadb and point at a MariaDB server", version)
}

// guardMySQL8With enforces the MariaDB-only rule for a given driver,
// consulting versionFunc only when driver is mysql (case-insensitive).
func guardMySQL8With(driver string, versionFunc func() (string, error)) error {
	if !strings.EqualFold(driver, "mysql") {
		return nil
	}
	version, err := versionFunc()
	if err != nil {
		return fmt.Errorf("cannot determine server version: %w", err)
	}
	return mysqlVersionError(version)
}
