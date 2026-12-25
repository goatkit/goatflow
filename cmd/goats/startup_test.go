package main

import (
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/config"
)

// getenvFrom returns an os.Getenv-compatible lookup backed by m.
func getenvFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParseFlagsDefaultsToServer(t *testing.T) {
	mode, err := parseFlags(nil)
	require.NoError(t, err)
	assert.Equal(t, "server", mode)

	mode, err = parseFlags([]string{"-mode", "runner"})
	require.NoError(t, err)
	assert.Equal(t, "runner", mode)

	mode, err = parseFlags([]string{"--mode=runner"})
	require.NoError(t, err)
	assert.Equal(t, "runner", mode)
}

func TestParseFlagsUnknownFlagErrors(t *testing.T) {
	_, err := parseFlags([]string{"-bogus"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bogus")

	// Positional args are ignored, matching flag.Parse behaviour.
	mode, err := parseFlags([]string{"positional"})
	require.NoError(t, err)
	assert.Equal(t, "server", mode)
}

func TestResolveConfigDirEnvPrecedence(t *testing.T) {
	assert.Equal(t, "/app/config", resolveConfigDir(getenvFrom(nil)))
	assert.Equal(t, "/app/config", resolveConfigDir(getenvFrom(map[string]string{"CONFIG_DIR": ""})))
	assert.Equal(t, "/srv/cfg", resolveConfigDir(getenvFrom(map[string]string{"CONFIG_DIR": "/srv/cfg"})))
}

func TestResolveDirDefaults(t *testing.T) {
	empty := getenvFrom(nil)
	assert.Equal(t, "/cfg/plugins", resolvePluginDir(empty, "/cfg"))
	assert.Equal(t, "bundled-plugins", resolveBundledPluginDir(empty))
	assert.Equal(t, "/app/routes", resolveRoutesDir(empty))
	assert.Equal(t, "8080", resolveAppPort(empty))

	env := getenvFrom(map[string]string{
		"PLUGIN_DIR":                  "/plugins",
		"GOATFLOW_BUNDLED_PLUGIN_DIR": "/bundled",
		"ROUTES_DIR":                  "/routes",
		"APP_PORT":                    "3000",
	})
	assert.Equal(t, "/plugins", resolvePluginDir(env, "/cfg"))
	assert.Equal(t, "/bundled", resolveBundledPluginDir(env))
	assert.Equal(t, "/routes", resolveRoutesDir(env))
	assert.Equal(t, "3000", resolveAppPort(env))
}

func TestResolveTemplateDirEnvWins(t *testing.T) {
	// An explicit TEMPLATES_DIR is used even when it would not stat.
	stat := func(string) (os.FileInfo, error) { return nil, errors.New("nope") }
	dir, err := resolveTemplateDir(getenvFrom(map[string]string{"TEMPLATES_DIR": "/custom"}), stat)
	require.NoError(t, err)
	assert.Equal(t, "/custom", dir)
}

func TestResolveTemplateDirSearchesCandidates(t *testing.T) {
	// First candidate is a regular file, second is a directory: the file
	// must be skipped and the directory returned.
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
	dir, err := resolveTemplateDir(getenvFrom(nil), stat)
	require.NoError(t, err)
	assert.Equal(t, "./web/templates", dir)
}

func TestResolveTemplateDirNoneFound(t *testing.T) {
	stat := func(string) (os.FileInfo, error) { return nil, fs.ErrNotExist }
	_, err := resolveTemplateDir(getenvFrom(nil), stat)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "TEMPLATES_DIR")
	assert.Contains(t, err.Error(), "./templates")
}

type fakeFileInfo struct {
	name  string
	isDir bool
}

func (f *fakeFileInfo) Name() string { return f.name }
func (f *fakeFileInfo) Size() int64  { return 0 }
func (f *fakeFileInfo) Mode() fs.FileMode {
	if f.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (f *fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f *fakeFileInfo) IsDir() bool        { return f.isDir }
func (f *fakeFileInfo) Sys() any           { return nil }

func TestMetricsConfigFromEnv(t *testing.T) {
	cfg := metricsConfigFromEnv(getenvFrom(nil))
	assert.False(t, cfg.Enabled)
	assert.Equal(t, "127.0.0.1:9090", cfg.Addr)
	assert.Equal(t, "9090", cfg.Port)
	assert.Equal(t, "127.0.0.1", cfg.Bind)

	for _, v := range []string{"true", "TRUE", "1"} {
		assert.True(t, metricsConfigFromEnv(getenvFrom(map[string]string{"METRICS_ENABLED": v})).Enabled, v)
	}
	for _, v := range []string{"", "yes", "0", "false"} {
		assert.False(t, metricsConfigFromEnv(getenvFrom(map[string]string{"METRICS_ENABLED": v})).Enabled, v)
	}

	cfg = metricsConfigFromEnv(getenvFrom(map[string]string{
		"METRICS_ENABLED": "true", "METRICS_PORT": "9999", "METRICS_BIND": "0.0.0.0",
	}))
	assert.Equal(t, "0.0.0.0:9999", cfg.Addr)
}

func TestPluginFeatureFlags(t *testing.T) {
	empty := getenvFrom(nil)
	assert.False(t, pluginLazyLoadEnabled(empty))
	assert.True(t, pluginHotReloadEnabled(empty))
	assert.True(t, pluginHealthCheckEnabled(empty))
	assert.True(t, pluginAutoRestartEnabled(empty))

	// Lazy load is opt-in only for exactly "true".
	assert.False(t, pluginLazyLoadEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_LAZY_LOAD": "1"})))
	assert.True(t, pluginLazyLoadEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_LAZY_LOAD": "true"})))

	// The others are opt-out only for exactly "false".
	assert.False(t, pluginHotReloadEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_HOT_RELOAD": "false"})))
	assert.True(t, pluginHotReloadEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_HOT_RELOAD": "0"})))
	assert.False(t, pluginHealthCheckEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_HEALTH_CHECK": "false"})))
	assert.False(t, pluginAutoRestartEnabled(getenvFrom(map[string]string{"GOATFLOW_PLUGIN_AUTO_RESTART": "false"})))
}

func TestShouldValidateSecrets(t *testing.T) {
	assert.True(t, shouldValidateSecrets("server"))
	assert.True(t, shouldValidateSecrets(""))
	assert.False(t, shouldValidateSecrets("runner"))
}

func TestGinModeForConfig(t *testing.T) {
	t.Setenv("APP_ENV", "")
	assert.Equal(t, gin.DebugMode, ginModeForConfig(nil))

	prod := &config.Config{}
	prod.App.Env = "prod"
	assert.Equal(t, gin.ReleaseMode, ginModeForConfig(prod))

	dev := &config.Config{}
	dev.App.Env = "development"
	assert.Equal(t, gin.DebugMode, ginModeForConfig(dev))
}

func TestSchedulerEnabled(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	_ = mock

	assert.False(t, schedulerEnabled(true, nil, db), "customer-only never schedules")
	assert.False(t, schedulerEnabled(false, errors.New("down"), db))
	assert.False(t, schedulerEnabled(false, nil, nil))
	assert.True(t, schedulerEnabled(false, nil, db))
}

func TestDuplicateSettingNames(t *testing.T) {
	assert.Empty(t, duplicateSettingNames(nil))
	assert.Empty(t, duplicateSettingNames([]map[string]any{{"name": "a"}, {"name": "b"}}))
	// Non-string / empty names are ignored, not reported.
	assert.Empty(t, duplicateSettingNames([]map[string]any{{"name": 42}, {"other": "x"}, {"name": ""}, {"name": ""}}))

	got := duplicateSettingNames([]map[string]any{
		{"name": "a"}, {"name": "b"}, {"name": "a"}, {"name": "c"}, {"name": "b"}, {"name": "a"},
	})
	assert.Equal(t, []string{"a", "b", "a"}, got, "duplicates reported in encounter order")
}

func TestBuildHTTPServerServes(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	srv := buildHTTPServer("127.0.0.1:0", handler)
	assert.Equal(t, serverReadHeaderTimeout, srv.ReadHeaderTimeout)
	assert.Equal(t, 120*time.Second, srv.IdleTimeout)

	ln, err := net.Listen("tcp", srv.Addr)
	require.NoError(t, err)
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/") //nolint:noctx // short-lived smoke probe
	require.NoError(t, err)
	defer resp.Body.Close()
	bodyBytes, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "ok", string(bodyBytes))
}

func TestValkeyCacheConfigDisabledCases(t *testing.T) {
	for _, cfg := range []*config.Config{
		nil,
		{}, // no host, no port
		{Valkey: config.ValkeyConfig{Host: "cache"}}, // no port
		{Valkey: config.ValkeyConfig{Port: 6379}},    // no host
	} {
		got, ok := valkeyCacheConfig(cfg)
		assert.False(t, ok)
		assert.Nil(t, got)
	}
}

func TestValkeyCacheConfigBuildsFromConfig(t *testing.T) {
	cfg := &config.Config{}
	cfg.Valkey.Host = "cache.internal"
	cfg.Valkey.Port = 6380
	cfg.Valkey.Password = "pw"
	cfg.Valkey.DB = 2
	cfg.Valkey.MaxRetries = 3
	cfg.Valkey.PoolSize = 10
	cfg.Valkey.MinIdleConns = 2
	cfg.Valkey.Cache.Prefix = "gf:"
	cfg.Valkey.Cache.TTL = 30 * time.Second

	got, ok := valkeyCacheConfig(cfg)
	require.True(t, ok)
	assert.Equal(t, []string{"cache.internal:6380"}, got.RedisAddr)
	assert.Equal(t, "pw", got.RedisPassword)
	assert.Equal(t, 2, got.RedisDB)
	assert.False(t, got.ClusterMode)
	assert.Equal(t, 30*time.Second, got.DefaultTTL)
	assert.Equal(t, "gf:", got.KeyPrefix)
	assert.Equal(t, 3, got.MaxRetries)
	assert.Equal(t, 10, got.PoolSize)
	assert.Equal(t, 2, got.MinIdleConns)
	assert.Equal(t, 5*time.Second, got.DialTimeout)
	assert.Equal(t, 5*time.Second, got.ReadTimeout)
	assert.Equal(t, 5*time.Second, got.WriteTimeout)

	// Unset TTL defaults to one hour.
	cfg.Valkey.Cache.TTL = 0
	got, ok = valkeyCacheConfig(cfg)
	require.True(t, ok)
	assert.Equal(t, time.Hour, got.DefaultTTL)
}

func TestGuardMySQL8WithNonMySQLSkipsQuery(t *testing.T) {
	called := false
	versionFunc := func() (string, error) { called = true; return "8.0.36", nil }
	for _, driver := range []string{"", "mariadb", "postgres", "MYSQL "} {
		// Note: "MYSQL " (trailing space) is not EqualFold-equal, so it
		// also skips the query — pinned as-is.
		assert.NoError(t, guardMySQL8With(driver, versionFunc), driver)
	}
	assert.False(t, called, "version must not be queried for non-mysql drivers")
}

func TestGuardMySQL8WithRejectsMySQL(t *testing.T) {
	err := guardMySQL8With("mysql", func() (string, error) { return "8.0.36", nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "8.0.36")
	assert.Contains(t, err.Error(), "MariaDB")

	err = guardMySQL8With("MySQL", func() (string, error) { return "MariaDB 10.11.6-MariaDB", nil })
	assert.NoError(t, err, "MariaDB reported over the mysql driver is accepted")
}

func TestGuardMySQL8WithQueryErrorWrapped(t *testing.T) {
	err := guardMySQL8With("mysql", func() (string, error) { return "", errors.New("boom") })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot determine server version")
	assert.Contains(t, err.Error(), "boom")
}

func TestGuardMySQL8AgainstMockDB(t *testing.T) {
	withMySQLDriver(t)

	db, mock := newMockDB(t)
	t.Setenv("DB_DRIVER", "mariadb")
	require.NoError(t, guardMySQL8(db))
	assert.NoError(t, mock.ExpectationsWereMet(), "no query for non-mysql driver")

	db2, mock2 := newMockDB(t)
	t.Setenv("DB_DRIVER", "mysql")
	mock2.ExpectQuery("SELECT VERSION()").
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("MariaDB 11.4.2-MariaDB"))
	require.NoError(t, guardMySQL8(db2))
	assert.NoError(t, mock2.ExpectationsWereMet())

	db3, mock3 := newMockDB(t)
	mock3.ExpectQuery("SELECT VERSION()").
		WillReturnRows(sqlmock.NewRows([]string{"VERSION()"}).AddRow("8.0.36"))
	err := guardMySQL8(db3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "8.0.36")
	assert.NoError(t, mock3.ExpectationsWereMet())
}

func TestDrainTimeoutFromEnv(t *testing.T) {
	t.Setenv("DRAIN_TIMEOUT", "15s")
	assert.Equal(t, 15*time.Second, drainTimeoutFromEnv())

	t.Setenv("DRAIN_TIMEOUT", "soon")
	assert.Equal(t, defaultDrainTimeout, drainTimeoutFromEnv())
}

func TestDefaultTraceServiceName(t *testing.T) {
	t.Setenv("CUSTOMER_FE_ONLY", "1")
	assert.Equal(t, "goatflow-runner", defaultTraceServiceName("runner"))

	t.Setenv("CUSTOMER_FE_ONLY", "1")
	assert.Equal(t, "goatflow-customer-fe", defaultTraceServiceName("server"))

	t.Setenv("CUSTOMER_FE_ONLY", "")
	assert.Equal(t, "goatflow", defaultTraceServiceName("server"))
}
