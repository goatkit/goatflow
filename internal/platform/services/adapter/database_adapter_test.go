package adapter

import (
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
)

func clearPoolEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"DB_MAX_OPEN_CONNS",
		"DB_MAX_CONNECTIONS",
		"DB_MAX_CONNS",
		"DB_MAX_IDLE_CONNS",
		"DB_MAX_IDLE_CONNECTIONS",
		"DB_MIN_CONNS",
		"DB_CONN_MAX_LIFETIME",
		"DB_CONNECTION_MAX_LIFETIME",
		"DB_CONN_MAX_IDLE_TIME",
	} {
		t.Setenv(k, "")
	}
}

func TestGetDirectDBReturnsCachedHandle(t *testing.T) {
	t.Setenv("APP_ENV", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "")
	t.Setenv("DB_MYSQL_HOST", "direct-cache-test-host")
	t.Setenv("DB_MYSQL_USER", "cacheuser")
	t.Setenv("DB_MYSQL_PASSWORD", "cachepass")
	t.Setenv("DB_MYSQL_NAME", "cachedb")

	// Start from a clean cache so the test is independent of other tests.
	directDBMu.Lock()
	if directDB != nil {
		_ = directDB.Close()
	}
	directDB, directDBKey = nil, ""
	directDBMu.Unlock()
	t.Cleanup(func() {
		directDBMu.Lock()
		defer directDBMu.Unlock()
		if directDB != nil {
			_ = directDB.Close()
			directDB, directDBKey = nil, ""
		}
	})

	mockDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectPing()

	var opens atomic.Int32
	old := directOpenSQL
	directOpenSQL = func(driverName, dsn string) (*sql.DB, error) {
		opens.Add(1)
		return mockDB, nil
	}
	defer func() { directOpenSQL = old }()

	first := GetDirectDB()
	second := GetDirectDB()
	if first == nil || second == nil {
		t.Fatalf("expected non-nil handles, got %v and %v", first, second)
	}
	if first != second {
		t.Fatal("expected GetDirectDB to return the same cached pool on repeated calls")
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("expected exactly one pool open, got %d", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestResolveDBPoolConfigDefaults(t *testing.T) {
	clearPoolEnv(t)

	cfg := resolveDBPoolConfig()
	if cfg.maxOpenConns != defaultDBMaxOpenConns {
		t.Fatalf("maxOpenConns = %d, want %d", cfg.maxOpenConns, defaultDBMaxOpenConns)
	}
	if cfg.maxIdleConns != defaultDBMaxIdleConns {
		t.Fatalf("maxIdleConns = %d, want %d", cfg.maxIdleConns, defaultDBMaxIdleConns)
	}
	if cfg.connMaxLifetime != defaultDBConnMaxLifetime {
		t.Fatalf("connMaxLifetime = %v, want %v", cfg.connMaxLifetime, defaultDBConnMaxLifetime)
	}
	if cfg.connMaxIdleTime != defaultDBConnMaxIdleTime {
		t.Fatalf("connMaxIdleTime = %v, want %v", cfg.connMaxIdleTime, defaultDBConnMaxIdleTime)
	}
}

func TestResolveDBPoolConfigPrecedenceAndAliases(t *testing.T) {
	clearPoolEnv(t)
	t.Setenv("DB_MAX_CONNECTIONS", "80")
	t.Setenv("DB_MAX_IDLE_CONNECTIONS", "20")
	t.Setenv("DB_CONNECTION_MAX_LIFETIME", "30m")

	cfg := resolveDBPoolConfig()
	if cfg.maxOpenConns != 80 || cfg.maxIdleConns != 20 || cfg.connMaxLifetime != 30*time.Minute {
		t.Fatalf("legacy alias config mismatch: %+v", cfg)
	}

	// Primary env vars override legacy aliases.
	t.Setenv("DB_MAX_OPEN_CONNS", "64")
	t.Setenv("DB_MAX_IDLE_CONNS", "32")
	t.Setenv("DB_CONN_MAX_LIFETIME", "10m")
	t.Setenv("DB_CONN_MAX_IDLE_TIME", "2m")

	cfg = resolveDBPoolConfig()
	if cfg.maxOpenConns != 64 || cfg.maxIdleConns != 32 || cfg.connMaxLifetime != 10*time.Minute || cfg.connMaxIdleTime != 2*time.Minute {
		t.Fatalf("primary env override mismatch: %+v", cfg)
	}
}

func TestResolveDBPoolConfigClampingAndInvalidFallback(t *testing.T) {
	clearPoolEnv(t)
	t.Setenv("DB_MAX_OPEN_CONNS", "30")
	t.Setenv("DB_MAX_IDLE_CONNS", "100")

	cfg := resolveDBPoolConfig()
	if cfg.maxOpenConns != 30 || cfg.maxIdleConns != 30 {
		t.Fatalf("expected idle conns clamped to max open (30): %+v", cfg)
	}

	clearPoolEnv(t)
	t.Setenv("DB_MAX_OPEN_CONNS", "0")
	t.Setenv("DB_MAX_IDLE_CONNS", "-5")
	t.Setenv("DB_CONN_MAX_LIFETIME", "not-a-duration")
	t.Setenv("DB_CONN_MAX_IDLE_TIME", "-10s")

	cfg = resolveDBPoolConfig()
	if cfg.maxOpenConns != defaultDBMaxOpenConns || cfg.maxIdleConns != defaultDBMaxIdleConns ||
		cfg.connMaxLifetime != defaultDBConnMaxLifetime || cfg.connMaxIdleTime != defaultDBConnMaxIdleTime {
		t.Fatalf("expected invalid values to fall back to defaults: %+v", cfg)
	}
}
