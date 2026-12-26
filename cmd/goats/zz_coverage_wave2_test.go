package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
)

func TestWave2CheckNotRoot(t *testing.T) {
	assert.ErrorIs(t, checkNotRoot(0), errRunAsRoot)
	assert.NoError(t, checkNotRoot(1000))
	assert.NoError(t, checkNotRoot(-1)) // non-Unix Geteuid
}

func TestWave2StartupDepsWithDefaultsFillsAll(t *testing.T) {
	d := startupDeps{}.withDefaults()
	require.NotNil(t, d.Getenv)
	require.NotNil(t, d.CheckRoot)
	require.NotNil(t, d.OpenDB)
	require.NotNil(t, d.ValidateSecrets)
	require.NotNil(t, d.NewCache)
	require.NotNil(t, d.ConfigureStorage)
	require.NotNil(t, d.NewServer)
	require.NotNil(t, d.Listen)
	require.NotNil(t, d.NotifySignals)
	require.NotNil(t, d.StopSignals)
	require.NotNil(t, d.DrainTimeout)
	require.NotNil(t, d.RunRunner)
	require.NotNil(t, d.StartupVips)
	require.NotNil(t, d.ShutdownVips)
	// Injected fields survive withDefaults.
	sentinel := func() error { return errors.New("mine") }
	d2 := startupDeps{CheckRoot: sentinel}.withDefaults()
	assert.ErrorContains(t, d2.CheckRoot(), "mine")
}

func TestWave2ParseFlagsPositionalStopsParsing(t *testing.T) {
	// flag package stops at the first non-flag arg: -mode after it is ignored.
	mode, err := parseFlags([]string{"extra", "-mode", "runner"})
	require.NoError(t, err)
	assert.Equal(t, "server", mode)
	mode, err = parseFlags([]string{"-mode=runner"})
	require.NoError(t, err)
	assert.Equal(t, "runner", mode)
}

func TestWave2ResolveBundledPluginDir(t *testing.T) {
	getenv := func(string) string { return "" }
	assert.Equal(t, "bundled-plugins", resolveBundledPluginDir(getenv))
	getenv = func(k string) string {
		if k == "GOATFLOW_BUNDLED_PLUGIN_DIR" {
			return "/opt/bundled"
		}
		return ""
	}
	assert.Equal(t, "/opt/bundled", resolveBundledPluginDir(getenv))
	assert.Equal(t, "/cfg/plugins", resolvePluginDir(getenv, "/cfg"))
}

func TestWave2DrainTimeoutFromEnvInvalid(t *testing.T) {
	t.Setenv("DRAIN_TIMEOUT", "bogus")
	assert.Equal(t, defaultDrainTimeout, drainTimeoutFromEnv())
	t.Setenv("DRAIN_TIMEOUT", "-5s")
	assert.Equal(t, defaultDrainTimeout, drainTimeoutFromEnv())
	t.Setenv("DRAIN_TIMEOUT", " 2s ")
	assert.Equal(t, 2*time.Second, drainTimeoutFromEnv())
}

func TestWave2DefaultTraceServiceName(t *testing.T) {
	t.Setenv("CUSTOMER_FE_ONLY", "")
	assert.Equal(t, "goatflow-runner", defaultTraceServiceName("runner"))
	assert.Equal(t, "goatflow", defaultTraceServiceName("server"))
	t.Setenv("CUSTOMER_FE_ONLY", "true")
	assert.Equal(t, "goatflow-customer-fe", defaultTraceServiceName("server"))
	// Runner takes precedence over customer-only.
	assert.Equal(t, "goatflow-runner", defaultTraceServiceName("runner"))
}

func TestWave2PrepareStartupRunnerSkipsSecretValidation(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	validated := false
	deps := startupDeps{
		ValidateSecrets: func(*config.Config) error { validated = true; return errors.New("weak") },
		NewCache:        func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:          func() (*sql.DB, error) { return db, nil },
	}
	got, cache, err := prepareStartup("runner", &config.Config{}, deps)
	require.NoError(t, err)
	assert.Same(t, db, got)
	assert.Nil(t, cache)
	assert.False(t, validated, "runner must not validate secrets")
	// Server mode validates and aborts before OpenDB.
	opened := false
	deps.OpenDB = func() (*sql.DB, error) { opened = true; return db, nil }
	_, _, err = prepareStartup("server", &config.Config{}, deps)
	require.ErrorContains(t, err, "FATAL")
	assert.True(t, validated)
	assert.False(t, opened)
}

func TestWave2RunRunnerSuccessReturnsZero(t *testing.T) {
	t.Setenv("DB_DRIVER", "mariadb")
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	ran := false
	deps := startupDeps{
		CheckRoot:        func() error { return nil },
		StartupVips:      func() {},
		ShutdownVips:     func() {},
		Getenv:           func(string) string { return "" },
		ValidateSecrets:  func(*config.Config) error { return nil },
		NewCache:         func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:           func() (*sql.DB, error) { return db, nil },
		RunRunner: func(got *sql.DB) error {
			ran = true
			assert.Same(t, db, got)
			return nil
		},
	}
	assert.Equal(t, 0, run([]string{"-mode", "runner"}, deps))
	assert.True(t, ran)
}

func TestWave2ServeServersDrainsMetricsToo(t *testing.T) {
	port := freePort(t)
	app := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", port),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	mPort := freePort(t)
	metrics := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", mPort),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	shutdownCalled := false
	err := serveServers(app, metrics, nil, nil,
		func(context.Context) error { shutdownCalled = true; return nil },
		serveDeps{
			Notify: func(c chan<- os.Signal, sigs ...os.Signal) {
				go func() { c <- syscall.SIGTERM }()
			},
			DrainTimeout: func() time.Duration { return 2 * time.Second },
		})
	require.NoError(t, err)
	assert.True(t, shutdownCalled)
}
