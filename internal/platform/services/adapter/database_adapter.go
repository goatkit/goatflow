// Package adapter provides service adapters for database operations.
package adapter

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"

	"github.com/goatkit/goatflow/internal/platform/dbconfig"
	"github.com/goatkit/goatflow/internal/platform/services/database"
	"github.com/goatkit/goatflow/internal/platform/services/registry"
	"github.com/goatkit/goatflow/internal/platform/tracing"
)

var (
	globalRegistry *registry.ServiceRegistry
	globalDB       database.DatabaseService
	once           sync.Once
	initErr        error
)

// directDB is the cached pool returned by GetDirectDB, keyed by driver+DSN
// so an environment change opens (and replaces) a fresh pool.
var (
	directDBMu  sync.Mutex
	directDB    *sql.DB
	directDBKey string
)

// directOpenSQL opens a *sql.DB; a package-level seam so tests can substitute
// a mock driver without a live database server.
var directOpenSQL = tracing.OpenSQL

// InitializeServiceRegistry initializes the global service registry.
func InitializeServiceRegistry() (*registry.ServiceRegistry, error) {
	once.Do(func() {
		globalRegistry = registry.NewServiceRegistry()

		// Register database factory
		dbFactory := database.NewDatabaseFactory()

		// Register PostgreSQL provider
		dbFactory.RegisterProvider(registry.ProviderPostgres, database.NewPostgresService)

		// Register MySQL provider
		dbFactory.RegisterProvider(registry.ProviderMySQL, database.NewMySQLService)

		// Register the factory with the registry
		initErr = globalRegistry.RegisterFactory(registry.ServiceTypeDatabase, dbFactory)
		if initErr != nil {
			return
		}

		// Don't auto-configure here - let the caller do it explicitly
		// This prevents initialization loops
	})

	return globalRegistry, initErr
}

// shouldAutoConfig checks if we should auto-configure from environment
// Deprecated: kept for compatibility; callers should invoke AutoConfigureDatabase directly.
// func shouldAutoConfig() bool {
//     return os.Getenv("DB_HOST") != "" || os.Getenv("DATABASE_URL") != ""
// }

// AutoConfigureDatabase configures database from environment variables.
func AutoConfigureDatabase() error {
	// Initialize registry if not already done
	reg, err := InitializeServiceRegistry()
	if err != nil {
		return err
	}

	// Build configuration from environment
	config := buildDatabaseConfig()

	// Register the database service
	service, err := reg.GetService(config.ID)
	if err != nil {
		if !strings.Contains(err.Error(), "not found") {
			return err
		}

		if err := reg.RegisterService(config); err != nil {
			if !strings.Contains(err.Error(), "already registered") {
				return fmt.Errorf("failed to register database service: %w", err)
			}
		}

		service, err = reg.GetService(config.ID)
		if err != nil {
			return err
		}
	} else {
		if updateErr := service.UpdateConfig(config); updateErr != nil {
			return fmt.Errorf("failed to update database service: %w", updateErr)
		}
	}

	dbService, ok := service.(database.DatabaseService)
	if !ok {
		return fmt.Errorf("service is not a database service")
	}

	// Ensure the underlying connection is established before returning success.
	if err := ensureDatabaseConnection(dbService); err != nil {
		return err
	}

	globalDB = dbService

	binding := &registry.ServiceBinding{
		ID:        "default-db-binding",
		AppID:     "goatflow",
		ServiceID: config.ID,
		Name:      "Primary Database",
		Purpose:   "primary",
		Priority:  100,
	}

	if err := reg.CreateBinding(binding); err != nil {
		if !strings.Contains(err.Error(), "already") {
			return err
		}
	}

	return nil
}

// ensureDatabaseConnection guarantees the provided service has an active
// connection that responds to Ping. Retries once after forcing a reconnect to
// avoid lingering handles from an earlier failure.
func ensureDatabaseConnection(dbSvc database.DatabaseService) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	pingErr := dbSvc.Ping(ctx)
	cancel()

	if pingErr == nil && dbSvc.GetDB() != nil {
		return nil
	}

	// Attempt a forced reconnect with a longer timeout.
	reconnectCtx, reconnectCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer reconnectCancel()

	if err := dbSvc.Disconnect(reconnectCtx); err != nil {
		// Ignore disconnect errors but surface them in case reconnect fails too.
	}

	if err := dbSvc.Connect(reconnectCtx); err != nil {
		return fmt.Errorf("failed to connect to database service: %w", err)
	}

	// Final ping confirmation.
	verifyCtx, verifyCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer verifyCancel()

	if err := dbSvc.Ping(verifyCtx); err != nil {
		return fmt.Errorf("database service ping failed after reconnect: %w", err)
	}

	if dbSvc.GetDB() == nil {
		return fmt.Errorf("database service connected but returned nil *sql.DB")
	}

	return nil
}

// buildDatabaseConfig builds database configuration from environment.
func buildDatabaseConfig() *registry.ServiceConfig {
	provider := registry.ProviderMySQL
	if dbconfig.IsPostgres() {
		provider = registry.ProviderPostgres
	}

	config := &registry.ServiceConfig{
		ID:       "primary-db",
		Name:     "Primary Database",
		Type:     registry.ServiceTypeDatabase,
		Provider: provider,
		Options:  make(map[string]interface{}),
	}

	// Check for DATABASE_URL first
	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {
		// Parse DATABASE_URL
		// Format: mysql://user:password@host:port/database or postgres://...
		// This is simplified - use a proper URL parser in production
		config.Options["connection_url"] = dbURL
	} else {
		// Use individual environment variables (prefer TEST_ prefixed in test mode)
		config.Host = getEnvOrDefault("TEST_DB_HOST", dbconfig.EnvDefault("HOST", "localhost"))
		defaultPort := 3306
		if provider == registry.ProviderPostgres {
			defaultPort = 5432
		}
		config.Port = getEnvAsIntOrDefault("TEST_DB_PORT", dbconfig.EnvInt("PORT", defaultPort))
		config.Username = getEnvOrDefault("TEST_DB_USER", dbconfig.EnvDefault("USER", "goatflow_user"))
		config.Password = getEnvOrDefault("TEST_DB_PASSWORD", dbconfig.EnvDefault("PASSWORD", "goatflow_password"))
		config.Database = getEnvOrDefault("TEST_DB_NAME", dbconfig.EnvDefault("NAME", "goatflow"))

		// SSL mode
		if sslMode := os.Getenv("TEST_DB_SSLMODE"); sslMode != "" {
			config.Options["sslmode"] = sslMode
		} else if sslMode := dbconfig.Env("SSLMODE"); sslMode != "" {
			config.Options["sslmode"] = sslMode
		}

		// MySQL charset for Unicode support (only when explicitly enabled)
		if provider == registry.ProviderMySQL {
			unicodeSupport := os.Getenv("UNICODE_SUPPORT")
			if unicodeSupport == "true" || unicodeSupport == "1" || unicodeSupport == "enabled" {
				config.Options["charset"] = "utf8mb4"
			}
			// Default: no charset specified, uses database default (utf8mb3 for OTRS compatibility)
		}
	}

	// Connection pool settings
	poolCfg := resolveDBPoolConfig()
	config.MaxConns = poolCfg.maxOpenConns
	config.MinConns = poolCfg.maxIdleConns
	config.ConnMaxLifetime = poolCfg.connMaxLifetime
	config.ConnMaxIdleTime = poolCfg.connMaxIdleTime

	return config
}

// GetDatabase returns the primary database service.
func GetDatabase() (database.DatabaseService, error) {
	if globalDB == nil {
		if err := AutoConfigureDatabase(); err != nil {
			return nil, fmt.Errorf("database not initialized: %w", err)
		}
	}
	if globalDB == nil {
		return nil, fmt.Errorf("database not initialized: no service")
	}

	return globalDB, nil
}

// GetDatabaseForApp returns a database service bound to a specific application.
func GetDatabaseForApp(appID string, purpose string) (database.DatabaseService, error) {
	reg, err := InitializeServiceRegistry()
	if err != nil {
		return nil, err
	}

	service, err := reg.GetBoundService(appID, purpose)
	if err != nil {
		return nil, err
	}

	dbService, ok := service.(database.DatabaseService)
	if !ok {
		return nil, fmt.Errorf("bound service is not a database service")
	}

	return dbService, nil
}

// GetDB returns a *sql.DB for compatibility with existing code.
func GetDB() (*sql.DB, error) {
	if globalDB != nil {
		if db := globalDB.GetDB(); db != nil {
			return db, nil
		}
		return nil, fmt.Errorf("database not initialized: no db instance")
	}

	// Try direct connection first (bypass service registry)
	if db := GetDirectDB(); db != nil {
		return db, nil
	}

	// Fallback to service registry
	dbService, err := GetDatabase()
	if err != nil {
		return nil, err
	}

	db := dbService.GetDB()
	if db == nil {
		return nil, fmt.Errorf("database not initialized: no db instance")
	}
	return db, nil
}

// GetDirectDB returns a direct database connection using environment
// variables, cached by driver+DSN: repeated calls return the same pool
// instead of opening (and leaking) a fresh one per call.
func GetDirectDB() *sql.DB {
	if os.Getenv("APP_ENV") == "test" {
		if dbconfig.Env("HOST") == "" && os.Getenv("DATABASE_URL") == "" {
			return nil
		}
	}
	driver := "mysql"
	if dbconfig.IsPostgres() {
		driver = "postgres"
	}

	// Check for DATABASE_URL first
	if dbURL := os.Getenv("DATABASE_URL"); dbURL != "" {
		return cachedDirectDB(driver, dbURL)
	}

	// Use individual environment variables (namespaced per driver via dbconfig)
	host := dbconfig.EnvDefault("HOST", "localhost")
	user := dbconfig.EnvDefault("USER", "otrs")
	password := dbconfig.EnvDefault("PASSWORD", "CHANGEME")
	name := dbconfig.EnvDefault("NAME", "otrs")

	var dsn string
	if driver == "postgres" {
		sslMode := dbconfig.EnvDefault("SSLMODE", "disable")
		dsn = fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=%s connect_timeout=5",
			host, dbconfig.EnvInt("PORT", 5432), user, password, name, sslMode)
	} else {
		dsn = fmt.Sprintf("%s:%s@tcp(%s:%d)/%s?parseTime=true&multiStatements=true&timeout=5s",
			user, password, host, dbconfig.EnvInt("PORT", 3306), name)
	}
	return cachedDirectDB(driver, dsn)
}

// cachedDirectDB returns the cached pool for driver+dsn, opening and pinging
// a new one only when the key changes or no pool is cached.
func cachedDirectDB(driver, dsn string) *sql.DB {
	key := driver + "\x00" + dsn
	directDBMu.Lock()
	defer directDBMu.Unlock()
	if directDB != nil && directDBKey == key {
		return directDB
	}
	if directDB != nil {
		_ = directDB.Close()
		directDB, directDBKey = nil, ""
	}
	if db := openAndPing(driver, dsn); db != nil {
		directDB, directDBKey = db, key
	}
	return directDB
}

// openAndPing opens a connection pool and verifies it within a bounded time,
// returning nil when the server is unreachable.
func openAndPing(driver, dsn string) *sql.DB {
	db, err := directOpenSQL(driver, dsn)
	if err != nil {
		return nil
	}
	applyConnectionPool(db, resolveDBPoolConfig())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close() // unreachable server; the ping error decides the result
		return nil
	}
	return db
}

// RegisterDatabaseService registers a custom database service.
func RegisterDatabaseService(config *registry.ServiceConfig) error {
	reg, err := InitializeServiceRegistry()
	if err != nil {
		return err
	}

	return reg.RegisterService(config)
}

// MigrateDatabase migrates from one database to another.
func MigrateDatabase(fromServiceID, toServiceID string, strategy registry.MigrationStrategy) error {
	reg, err := InitializeServiceRegistry()
	if err != nil {
		return err
	}

	migration, err := reg.StartMigration(fromServiceID, toServiceID, strategy)
	if err != nil {
		return err
	}

	// Wait for migration to complete (simplified)
	ctx := context.Background()
	for {
		m, err := reg.GetMigration(migration.ID)
		if err != nil {
			return err
		}

		if m.Status == "completed" {
			return nil
		}

		if m.Status == "failed" {
			return fmt.Errorf("migration failed: %s", m.Error)
		}

		// Wait and check again
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1 * time.Second):
			continue
		}
	}
}

// Helper functions

func getEnvOrDefault(key, defaultValue string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return defaultValue
}

const (
	defaultDBMaxOpenConns    = 50
	defaultDBMaxIdleConns    = 25
	defaultDBConnMaxLifetime = 15 * time.Minute
	defaultDBConnMaxIdleTime = 5 * time.Minute
)

type dbPoolConfig struct {
	maxOpenConns    int
	maxIdleConns    int
	connMaxLifetime time.Duration
	connMaxIdleTime time.Duration
}

func resolveDBPoolConfig() dbPoolConfig {
	maxOpen := getEnvAsIntMultiOrDefault(defaultDBMaxOpenConns, 1, "DB_MAX_OPEN_CONNS", "DB_MAX_CONNECTIONS", "DB_MAX_CONNS")
	maxIdle := getEnvAsIntMultiOrDefault(defaultDBMaxIdleConns, 0, "DB_MAX_IDLE_CONNS", "DB_MAX_IDLE_CONNECTIONS", "DB_MIN_CONNS")
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}
	return dbPoolConfig{
		maxOpenConns:    maxOpen,
		maxIdleConns:    maxIdle,
		connMaxLifetime: getEnvAsDurationMultiOrDefault(defaultDBConnMaxLifetime, "DB_CONN_MAX_LIFETIME", "DB_CONNECTION_MAX_LIFETIME"),
		connMaxIdleTime: getEnvAsDurationMultiOrDefault(defaultDBConnMaxIdleTime, "DB_CONN_MAX_IDLE_TIME"),
	}
}

func applyConnectionPool(db *sql.DB, cfg dbPoolConfig) {
	if db == nil {
		return
	}
	db.SetMaxOpenConns(cfg.maxOpenConns)
	db.SetMaxIdleConns(cfg.maxIdleConns)
	db.SetConnMaxLifetime(cfg.connMaxLifetime)
	db.SetConnMaxIdleTime(cfg.connMaxIdleTime)
}

func getEnvAsIntMultiOrDefault(defaultValue, minAllowed int, keys ...string) int {
	for _, key := range keys {
		if value := os.Getenv(key); value != "" {
			if intVal, err := strconv.Atoi(value); err == nil && intVal >= minAllowed {
				return intVal
			}
		}
	}
	return defaultValue
}

func getEnvAsDurationMultiOrDefault(defaultValue time.Duration, keys ...string) time.Duration {
	for _, key := range keys {
		if value := os.Getenv(key); value != "" {
			if d, err := time.ParseDuration(value); err == nil && d > 0 {
				return d
			}
		}
	}
	return defaultValue
}

func getEnvAsIntOrDefault(key string, defaultValue int) int {
	if value := os.Getenv(key); value != "" {
		if intVal, err := strconv.Atoi(value); err == nil {
			return intVal
		}
	}
	return defaultValue
}
