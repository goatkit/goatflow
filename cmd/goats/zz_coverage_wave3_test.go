package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestWave3EnvResolvers(t *testing.T) {
	empty := envMap(nil)
	assert.Equal(t, "/app/config", resolveConfigDir(empty))
	assert.Equal(t, "custom", resolveConfigDir(envMap(map[string]string{"CONFIG_DIR": "custom"})))
	assert.Equal(t, "/cfg/plugins", resolvePluginDir(empty, "/cfg"))
	assert.Equal(t, "/p", resolvePluginDir(envMap(map[string]string{"PLUGIN_DIR": "/p"}), "/cfg"))
	assert.Equal(t, "bundled-plugins", resolveBundledPluginDir(empty))
	assert.Equal(t, "/app/routes", resolveRoutesDir(empty))
	assert.Equal(t, "9000", resolveRoutesDir(envMap(map[string]string{"ROUTES_DIR": "9000"})))
	assert.Equal(t, "8080", resolveAppPort(empty))
	assert.Equal(t, "1234", resolveAppPort(envMap(map[string]string{"APP_PORT": "1234"})))
	assert.Equal(t, "", envOr(empty, "X", ""))
	assert.Equal(t, "def", envOr(empty, "X", "def"))
	// Template dir: env wins, then first existing dir, then error.
	assert.Equal(t, "/x", func() string {
		d, _ := resolveTemplateDir(envMap(map[string]string{"TEMPLATES_DIR": "/x"}), nil)
		return d
	}())
	dir, err := resolveTemplateDir(empty, func(p string) (os.FileInfo, error) {
		if p == "./web/templates" {
			return os.Stat(t.TempDir()) // a real dir
		}
		return nil, os.ErrNotExist
	})
	require.NoError(t, err)
	assert.Equal(t, "./web/templates", dir)
	_, err = resolveTemplateDir(empty, func(string) (os.FileInfo, error) { return nil, os.ErrNotExist })
	require.ErrorContains(t, err, "templates directory not found")
	// Regular file is not a directory candidate.
	f := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o600))
	_, err = resolveTemplateDir(empty, func(p string) (os.FileInfo, error) {
		if p == "./templates" {
			return os.Stat(f)
		}
		return nil, os.ErrNotExist
	})
	require.Error(t, err)
}

func TestWave3MetricsAndPluginFlags(t *testing.T) {
	cfg := metricsConfigFromEnv(envMap(nil))
	assert.False(t, cfg.Enabled)
	assert.Equal(t, "127.0.0.1:9090", cfg.Addr)
	cfg = metricsConfigFromEnv(envMap(map[string]string{"METRICS_ENABLED": "TRUE", "METRICS_PORT": "9091", "METRICS_BIND": "0.0.0.0"}))
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "0.0.0.0:9091", cfg.Addr)
	assert.True(t, metricsConfigFromEnv(envMap(map[string]string{"METRICS_ENABLED": "1"})).Enabled)
	assert.False(t, metricsConfigFromEnv(envMap(map[string]string{"METRICS_ENABLED": "yes"})).Enabled)
	assert.False(t, pluginLazyLoadEnabled(envMap(nil)))
	assert.True(t, pluginLazyLoadEnabled(envMap(map[string]string{"GOATFLOW_PLUGIN_LAZY_LOAD": "true"})))
	assert.True(t, pluginHotReloadEnabled(envMap(nil)))
	assert.False(t, pluginHotReloadEnabled(envMap(map[string]string{"GOATFLOW_PLUGIN_HOT_RELOAD": "false"})))
	assert.True(t, pluginHealthCheckEnabled(envMap(map[string]string{"GOATFLOW_PLUGIN_HEALTH_CHECK": "0"})))
	assert.False(t, pluginAutoRestartEnabled(envMap(map[string]string{"GOATFLOW_PLUGIN_AUTO_RESTART": "false"})))
	assert.True(t, shouldValidateSecrets("server"))
	assert.False(t, shouldValidateSecrets("runner"))
	assert.Equal(t, gin.DebugMode, ginModeForConfig(nil))
}

func TestWave3DuplicatesSchedulerAndHTTPServer(t *testing.T) {
	dups := duplicateSettingNames([]map[string]any{
		{"name": "a"}, {"name": "b"}, {"name": "a"}, {"nope": 1}, {"name": ""}, {"name": "a"},
	})
	assert.Equal(t, []string{"a", "a"}, dups)
	assert.Empty(t, duplicateSettingNames(nil))
	db := &sql.DB{}
	assert.False(t, schedulerEnabled(true, nil, db))
	assert.False(t, schedulerEnabled(false, errors.New("x"), db))
	assert.False(t, schedulerEnabled(false, nil, nil))
	assert.True(t, schedulerEnabled(false, nil, db))
	srv := buildHTTPServer(":8080", nil)
	assert.Equal(t, ":8080", srv.Addr)
	assert.Equal(t, 10*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 120*time.Second, srv.IdleTimeout)
	// mysqlVersionError / guard.
	assert.NoError(t, mysqlVersionError("10.11.6-MariaDB"))
	assert.ErrorContains(t, mysqlVersionError("8.0.36"), "MariaDB")
	assert.NoError(t, guardMySQL8With("postgres", func() (string, error) { return "", errors.New("must not call") }))
	assert.NoError(t, guardMySQL8With("MYSQL", func() (string, error) { return "10.11-MariaDB", nil }))
	require.Error(t, guardMySQL8With("mysql", func() (string, error) { return "8.0", nil }))
	require.Error(t, guardMySQL8With("mysql", func() (string, error) { return "", errors.New("no version") }))
	assert.Equal(t, "goatflow-runner", defaultTraceServiceName("runner"))
	assert.Equal(t, "goatflow", defaultTraceServiceName("server"))
}

func TestWave3ValkeyCacheConfig(t *testing.T) {
	_, ok := valkeyCacheConfig(nil)
	assert.False(t, ok)
	_, ok = valkeyCacheConfig(&config.Config{})
	assert.False(t, ok)
	cfg := &config.Config{}
	cfg.Valkey.Host = "localhost"
	_, ok = valkeyCacheConfig(cfg) // port 0
	assert.False(t, ok)
	cfg.Valkey.Port = 6379
	cc, ok := valkeyCacheConfig(cfg)
	require.True(t, ok)
	assert.Equal(t, []string{"localhost:6379"}, cc.RedisAddr)
	assert.Equal(t, time.Hour, cc.DefaultTTL)
	assert.Equal(t, 5*time.Second, cc.DialTimeout)
}

func TestWave3SchedulerJobsEdges(t *testing.T) {
	jobs := buildSchedulerJobsFromConfig(nil)
	assert.NotEmpty(t, jobs)
	// Filter: empty slug / empty input returns input unchanged.
	assert.Equal(t, jobs, filterJobsBySlug(jobs, ""))
	assert.Empty(t, filterJobsBySlug(nil, "x"))
	withNil := []*models.ScheduledJob{nil, {Slug: "keep"}, {Slug: "drop"}}
	filtered := filterJobsBySlug(withNil, "drop")
	require.Len(t, filtered, 1)
	assert.Equal(t, "keep", filtered[0].Slug)
	// Inbound disabled removes email-ingest; enabled with zero overrides keeps job.
	cfg := &config.Config{}
	filtered = buildSchedulerJobsFromConfig(cfg)
	for _, j := range filtered {
		assert.NotEqual(t, "email-ingest", j.Slug)
	}
	cfg.Email.Inbound.Enabled = true
	jobs = buildSchedulerJobsFromConfig(cfg)
	found := false
	for _, j := range jobs {
		if j.Slug == "email-ingest" {
			found = true
		}
	}
	assert.True(t, found)
	cfg.Email.Inbound.PollInterval = 30 * time.Second
	cfg.Email.Inbound.WorkerCount = 3
	cfg.Email.Inbound.MaxAccounts = 9
	jobs = buildSchedulerJobsFromConfig(cfg)
	for _, j := range jobs {
		if j.Slug == "email-ingest" {
			assert.Equal(t, "@every 30s", j.Schedule)
			assert.Equal(t, 3, j.Config["worker_count"])
			assert.Equal(t, 9, j.Config["max_accounts"])
		}
	}
}

func TestWave3RunRunnerDispatchSuccess(t *testing.T) {
	t.Setenv("DB_DRIVER", "mariadb")
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	ran := false
	deps := startupDeps{
		CheckRoot:   func() error { return nil },
		StartupVips: func() {}, ShutdownVips: func() {},
		Getenv:           func(string) string { return "" },
		ValidateSecrets:  func(*config.Config) error { return nil },
		NewCache:         func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:           func() (*sql.DB, error) { return db, nil },
		RunRunner:        func(*sql.DB) error { ran = true; return nil },
	}
	assert.Equal(t, 0, run([]string{"-mode", "runner"}, deps))
	assert.True(t, ran)
}

func TestWave3PrepareStartupRunnerSkipsSecrets(t *testing.T) {
	called := false
	db, _, _ := sqlmock.New()
	deps := startupDeps{
		ValidateSecrets:  func(*config.Config) error { called = true; return errors.New("bad secret") },
		NewCache:         func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:           func() (*sql.DB, error) { return db, nil },
	}
	got, _, err := prepareStartup("runner", &config.Config{}, deps)
	require.NoError(t, err)
	assert.Same(t, db, got)
	assert.False(t, called)
	_, _, err = prepareStartup("server", &config.Config{}, deps)
	require.ErrorContains(t, err, "FATAL")
}
