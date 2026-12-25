package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/cache"
	"github.com/goatkit/goatflow/internal/platform/config"
	"github.com/goatkit/goatflow/internal/platform/runner"
	"github.com/goatkit/goatflow/internal/platform/search"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}

// startFakeRedis serves just enough RESP for cache.NewRedisCache's
// initial PING: any command gets +PONG (PING) or +OK (anything else).
func startFakeRedis(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go handleFakeRedisConn(conn)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func handleFakeRedisConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		var args []string
		if strings.HasPrefix(line, "*") {
			var n int
			if _, err := fmt.Sscanf(strings.TrimSpace(line), "*%d", &n); err != nil {
				return
			}
			for range n {
				hdr, err := r.ReadString('\n')
				if err != nil {
					return
				}
				var length int
				if _, err := fmt.Sscanf(strings.TrimSpace(hdr), "$%d", &length); err != nil {
					return
				}
				buf := make([]byte, length+2)
				if _, err := io.ReadFull(r, buf); err != nil {
					return
				}
				args = append(args, string(buf[:length]))
			}
		} else {
			args = []string{strings.TrimSpace(line)}
		}
		if len(args) > 0 && strings.EqualFold(args[0], "HELLO") {
			// Force go-redis's legacy AUTH fallback; a HELLO success
			// reply would have to be a full RESP3 map.
			if _, err := io.WriteString(conn, "-ERR unknown command 'hello'\r\n"); err != nil {
				return
			}
		} else if len(args) > 0 && strings.EqualFold(args[0], "PING") {
			if _, err := io.WriteString(conn, "+PONG\r\n"); err != nil {
				return
			}
		} else {
			if _, err := io.WriteString(conn, "+OK\r\n"); err != nil {
				return
			}
		}
	}
}

func TestValidateMode(t *testing.T) {
	assert.NoError(t, validateMode("server"))
	assert.NoError(t, validateMode("runner"))
	for _, bad := range []string{"", "SERVER", "Runner", "bogus", "server "} {
		assert.Error(t, validateMode(bad), "mode %q must be rejected", bad)
	}
}

func TestPrepareStartupOrderAndSuccess(t *testing.T) {
	var events []string
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	_ = mock
	deps := startupDeps{
		ValidateSecrets:  func(*config.Config) error { events = append(events, "validate"); return nil },
		NewCache:         func(*config.Config) *cache.RedisCache { events = append(events, "cache"); return nil },
		ConfigureStorage: func(*config.Config) error { events = append(events, "storage"); return nil },
		OpenDB:           func() (*sql.DB, error) { events = append(events, "db"); return db, nil },
	}
	gotDB, gotCache, err := prepareStartup("server", &config.Config{}, deps)
	require.NoError(t, err)
	assert.Equal(t, db, gotDB)
	assert.Nil(t, gotCache)
	assert.Equal(t, []string{"validate", "cache", "storage", "db"}, events)

	// Runner mode skips secret validation but keeps the rest of the order.
	events = nil
	_, _, err = prepareStartup("runner", &config.Config{}, deps)
	require.NoError(t, err)
	assert.Equal(t, []string{"cache", "storage", "db"}, events)
}

func TestPrepareStartupFailuresStopOrdering(t *testing.T) {
	var events []string
	mkDeps := func(validateErr, storageErr, dbErr error) startupDeps {
		return startupDeps{
			ValidateSecrets:  func(*config.Config) error { events = append(events, "validate"); return validateErr },
			NewCache:         func(*config.Config) *cache.RedisCache { events = append(events, "cache"); return nil },
			ConfigureStorage: func(*config.Config) error { events = append(events, "storage"); return storageErr },
			OpenDB: func() (*sql.DB, error) {
				events = append(events, "db")
				return nil, dbErr
			},
		}
	}

	events = nil
	_, _, err := prepareStartup("server", &config.Config{}, mkDeps(errors.New("weak secret"), nil, nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "weak secret")
	assert.Equal(t, []string{"validate"}, events, "secret failure must stop before cache/storage/db")

	events = nil
	_, _, err = prepareStartup("server", &config.Config{}, mkDeps(nil, errors.New("bad storage"), nil))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "article storage")
	assert.Equal(t, []string{"validate", "cache", "storage"}, events)

	events = nil
	_, _, err = prepareStartup("server", &config.Config{}, mkDeps(nil, nil, errors.New("refused")))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Database connection required")
	assert.Equal(t, []string{"validate", "cache", "storage", "db"}, events)
}

func TestInitValkeyCacheDisabledCases(t *testing.T) {
	mustNotCall := func(*cache.CacheConfig) (*cache.RedisCache, error) {
		t.Fatal("factory must not be called when caching is disabled")
		return nil, nil
	}
	assert.Nil(t, initValkeyCacheWith(nil, mustNotCall))
	assert.Nil(t, initValkeyCacheWith(&config.Config{}, mustNotCall))
	noPort := &config.Config{}
	noPort.Valkey.Host = "cache"
	assert.Nil(t, initValkeyCacheWith(noPort, mustNotCall))
	noHost := &config.Config{}
	noHost.Valkey.Port = 6379
	assert.Nil(t, initValkeyCacheWith(noHost, mustNotCall))
}

func TestInitValkeyCacheFactoryErrorReturnsNil(t *testing.T) {
	cfg := &config.Config{}
	cfg.Valkey.Host = "cache"
	cfg.Valkey.Port = 6379
	got := initValkeyCacheWith(cfg, func(*cache.CacheConfig) (*cache.RedisCache, error) {
		return nil, errors.New("connection refused")
	})
	assert.Nil(t, got, "a down cache must degrade to nil, not block startup")
}

func TestInitValkeyCacheSuccessAgainstFakeRedis(t *testing.T) {
	port := startFakeRedis(t)
	cfg := &config.Config{}
	cfg.Valkey.Host = "127.0.0.1"
	cfg.Valkey.Port = port
	cfg.Valkey.Password = "pw"
	cfg.Valkey.DB = 2
	cfg.Valkey.Cache.Prefix = "gf:"
	cfg.Valkey.Cache.TTL = 30 * time.Minute

	var captured *cache.CacheConfig
	got := initValkeyCacheWith(cfg, func(c *cache.CacheConfig) (*cache.RedisCache, error) {
		captured = c
		return cache.NewRedisCache(c)
	})
	require.NotNil(t, got, "PING-able server must yield a usable cache")
	defer func() { _ = got.Close() }()
	require.NotNil(t, captured)
	assert.Equal(t, []string{fmt.Sprintf("127.0.0.1:%d", port)}, captured.RedisAddr)
	assert.Equal(t, "pw", captured.RedisPassword)
	assert.Equal(t, 2, captured.RedisDB)
	assert.Equal(t, "gf:", captured.KeyPrefix)
	assert.Equal(t, 30*time.Minute, captured.DefaultTTL)
}

func TestInitValkeyCacheUnreachableReturnsNil(t *testing.T) {
	cfg := &config.Config{}
	cfg.Valkey.Host = "127.0.0.1"
	cfg.Valkey.Port = freePort(t) // nothing listening
	assert.Nil(t, initValkeyCacheWith(cfg, cache.NewRedisCache))
}

func TestServeServersSignalDrainsAndShutsDown(t *testing.T) {
	port := freePort(t)
	hit := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit <- struct{}{}
		_, _ = w.Write([]byte("ok"))
	})
	srv := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", port), handler)

	release := make(chan struct{})
	deps := serveDeps{
		Notify: func(c chan<- os.Signal, sigs ...os.Signal) {
			go func() {
				<-release
				c <- syscall.SIGTERM
			}()
		},
		DrainTimeout: func() time.Duration { return 2 * time.Second },
	}
	var events []string
	done := make(chan error, 1)
	go func() {
		done <- serveServers(srv, nil,
			func() { events = append(events, "scheduler") },
			func() { events = append(events, "watch") },
			func(context.Context) error { events = append(events, "plugins"); return nil },
			deps)
	}()

	// The server must actually serve before we signal it.
	require.Eventually(t, func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/", port)) //nolint:noctx
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}, 3*time.Second, 20*time.Millisecond)
	select {
	case <-hit:
	case <-time.After(3 * time.Second):
		t.Fatal("handler was not hit")
	}
	close(release)

	require.NoError(t, <-done)
	assert.ElementsMatch(t, []string{"scheduler", "watch", "plugins"}, events)
}

func TestServeServersListenConflictReturnsError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = ln.Close() }()

	srv := buildHTTPServer(ln.Addr().String(), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	pluginsStopped := false
	err = serveServers(srv, nil, nil,
		func() {},
		func(context.Context) error { pluginsStopped = true; return nil },
		serveDeps{Notify: func(chan<- os.Signal, ...os.Signal) {}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "listen on")
	assert.True(t, pluginsStopped, "serve error must still shut plugins down")
}

func TestServeServersNilCallbacksDoNotPanic(t *testing.T) {
	port := freePort(t)
	srv := buildHTTPServer(fmt.Sprintf("127.0.0.1:%d", port),
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	deps := serveDeps{
		Notify: func(c chan<- os.Signal, sigs ...os.Signal) {
			go func() { c <- syscall.SIGINT }()
		},
		DrainTimeout: func() time.Duration { return time.Second },
	}
	assert.NoError(t, serveServers(srv, nil, nil, nil, nil, deps))
}

func TestBuildRunnerRegistryTaskSets(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	keys := func(reg *runner.TaskRegistry) []string {
		var names []string
		for name := range reg.All() {
			names = append(names, name)
		}
		return names
	}
	assert.ElementsMatch(t,
		[]string{"email-queue-processor", "session-cleanup", "webhook-dispatch", "notification-events"},
		keys(buildRunnerRegistry(db, &config.EmailConfig{}, nil)))

	withSearch := buildRunnerRegistry(db, &config.EmailConfig{}, &search.ExternalConfig{
		Flavor: search.FlavorZinc, Endpoint: "http://zinc:4080",
	})
	assert.ElementsMatch(t,
		[]string{"email-queue-processor", "session-cleanup", "webhook-dispatch", "notification-events", "search-index"},
		keys(withSearch))
}

func TestRunRunnerWithNilConfig(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	err = runRunnerWith(db, runnerDeps{
		GetConfig: func() *config.Config { return nil },
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Configuration not available")
}

func TestRunRunnerWithCleanStop(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	var captured *runner.TaskRegistry
	err = runRunnerWith(db, runnerDeps{
		GetConfig:    func() *config.Config { return &config.Config{} },
		SearchConfig: func() (*search.ExternalConfig, error) { return nil, nil },
		NewRunner: func(reg *runner.TaskRegistry, _ time.Duration) *runner.Runner {
			captured = reg
			return runner.NewRunner(reg, time.Second)
		},
		NewSignalContext: func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			return ctx, cancel
		},
		DrainTimeout: func() time.Duration { return time.Second },
	})
	require.NoError(t, err)
	require.NotNil(t, captured)
	assert.Len(t, captured.All(), 4, "no search backend configured")
}

func TestRunRunnerWithSearchErrorStillRuns(t *testing.T) {
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	var captured *runner.TaskRegistry
	err = runRunnerWith(db, runnerDeps{
		GetConfig: func() *config.Config { return &config.Config{} },
		SearchConfig: func() (*search.ExternalConfig, error) {
			return nil, errors.New("SEARCH_BACKEND=bogus is not supported")
		},
		NewRunner: func(reg *runner.TaskRegistry, _ time.Duration) *runner.Runner {
			captured = reg
			return runner.NewRunner(reg, time.Second)
		},
		NewSignalContext: func(context.Context, ...os.Signal) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			return ctx, cancel
		},
		DrainTimeout: func() time.Duration { return time.Second },
	})
	require.NoError(t, err)
	require.NotNil(t, captured)
	_, hasSearch := captured.All()["search-index"]
	assert.False(t, hasSearch, "bad search config must not register the search task")
	assert.Len(t, captured.All(), 4)
}

func TestRunInvalidModeAndFlagReturn2(t *testing.T) {
	deps := startupDeps{CheckRoot: func() error { return nil }, StartupVips: func() {}, ShutdownVips: func() {}}
	assert.Equal(t, 2, run([]string{"-mode", "bogus"}, deps))
	assert.Equal(t, 2, run([]string{"-bogus"}, deps))
}

func TestRunCheckRootReturns1(t *testing.T) {
	assert.Equal(t, 1, run([]string{}, startupDeps{CheckRoot: func() error { return errors.New("refusing to run as root") }, StartupVips: func() {}, ShutdownVips: func() {}}))
}

func TestRunDBFailureReturns1(t *testing.T) {
	deps := startupDeps{
		CheckRoot:        func() error { return nil },
		StartupVips:      func() {},
		ShutdownVips:     func() {},
		Getenv:           func(string) string { return "" },
		ValidateSecrets:  func(*config.Config) error { return nil },
		NewCache:         func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:           func() (*sql.DB, error) { return nil, errors.New("connection refused") },
	}
	assert.Equal(t, 1, run([]string{}, deps))
}

func TestRunRunnerDispatchErrorReturns1(t *testing.T) {
	// Non-mysql driver so the MariaDB guard does not query the fake DB.
	t.Setenv("DB_DRIVER", "mariadb")
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	deps := startupDeps{
		CheckRoot:        func() error { return nil },
		StartupVips:      func() {},
		ShutdownVips:     func() {},
		Getenv:           func(string) string { return "" },
		ValidateSecrets:  func(*config.Config) error { return nil },
		NewCache:         func(*config.Config) *cache.RedisCache { return nil },
		ConfigureStorage: func(*config.Config) error { return nil },
		OpenDB:           func() (*sql.DB, error) { return db, nil },
		RunRunner:        func(*sql.DB) error { return errors.New("runner boom") },
	}
	assert.Equal(t, 1, run([]string{"-mode", "runner"}, deps))
}
