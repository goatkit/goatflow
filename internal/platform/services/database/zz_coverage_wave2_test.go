package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/goatkit/goatflow/internal/platform/services/registry"
)

func wave2PGConfig() *registry.ServiceConfig {
	return &registry.ServiceConfig{
		ID: "pg-test", Name: "PG", Type: registry.ServiceTypeDatabase,
		Provider: registry.ProviderPostgres, Host: "db.example", Port: 5433,
		Username: "u", Password: "p", Database: "app",
		MaxConns: 10, MinConns: 2,
	}
}

func wave2StubPostgresOpen(t *testing.T, db *sql.DB) {
	t.Helper()
	old := postgresOpenSQL
	postgresOpenSQL = func(driverName, dsn string) (*sql.DB, error) {
		if driverName != "postgres" {
			t.Errorf("driver=%q", driverName)
		}
		return db, nil
	}
	t.Cleanup(func() { postgresOpenSQL = old })
}

func TestWave2PostgresConstructorNilConfig(t *testing.T) {
	if _, err := NewPostgresService(nil); err == nil {
		t.Fatal("nil config accepted")
	}
	if _, err := NewMySQLService(nil); err == nil {
		t.Fatal("nil MySQL config accepted")
	}
	svc, err := NewPostgresService(wave2PGConfig())
	if err != nil {
		t.Fatal(err)
	}
	pg := svc.(*PostgresService)
	if pg.health.Status != registry.StatusInitializing || pg.metrics.ServiceID != "pg-test" {
		t.Fatalf("initial state health=%+v metrics=%+v", pg.health, pg.metrics)
	}
	if pg.Type() != registry.ServiceTypeDatabase || pg.Provider() != registry.ProviderPostgres ||
		pg.ID() != "pg-test" || pg.GetConfig().ID != "pg-test" {
		t.Fatal("identity mismatch")
	}
}

func TestWave2BuildPostgresConnectionString(t *testing.T) {
	if buildPostgresConnectionString(nil) != "" {
		t.Fatal("nil config must give empty DSN")
	}
	cfg := wave2PGConfig()
	if got := buildPostgresConnectionString(cfg); got !=
		"host=db.example port=5433 user=u password=p dbname=app sslmode=disable" {
		t.Fatalf("dsn=%q", got)
	}
	cfg.TLS = true
	if !strings.Contains(buildPostgresConnectionString(cfg), "sslmode=require") {
		t.Fatalf("TLS dsn=%q", buildPostgresConnectionString(cfg))
	}
	cfg.Options = map[string]interface{}{"sslmode": "verify-full"}
	if !strings.Contains(buildPostgresConnectionString(cfg), "sslmode=verify-full") {
		t.Fatalf("override dsn=%q", buildPostgresConnectionString(cfg))
	}
	cfg.Options = map[string]interface{}{"sslmode": 42}
	if !strings.Contains(buildPostgresConnectionString(cfg), "sslmode=require") {
		t.Fatalf("non-string sslmode must fall back: %q", buildPostgresConnectionString(cfg))
	}
}

func TestWave2PostgresConnectAndHealth(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer mockDB.Close()
	wave2StubPostgresOpen(t, mockDB)
	mock.ExpectPing()

	svc, _ := NewPostgresService(wave2PGConfig())
	pg := svc.(*PostgresService)
	if err := pg.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if pg.health.Status != registry.StatusHealthy {
		t.Fatalf("health=%+v", pg.health)
	}
	if pg.GetDB() != mockDB {
		t.Fatal("GetDB mismatch")
	}
	// Healthy ping through the live pool.
	mock.ExpectPing()
	if err := pg.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	mock.ExpectPing()
	h, err := pg.Health(context.Background())
	if err != nil || h.Status != registry.StatusHealthy {
		t.Fatalf("health=%+v err=%v", h, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWave2PostgresConnectPingFailure(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer mockDB.Close()
	wave2StubPostgresOpen(t, mockDB)
	mock.ExpectPing().WillReturnError(errors.New("refused"))
	mock.ExpectClose()

	svc, _ := NewPostgresService(wave2PGConfig())
	if err := svc.Connect(context.Background()); err == nil || !strings.Contains(err.Error(), "failed to ping") {
		t.Fatalf("connect err=%v", err)
	}
	if svc.GetDB() != nil {
		t.Fatal("failed connect must not store pool")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWave2PostgresConnectOpenFailure(t *testing.T) {
	old := postgresOpenSQL
	postgresOpenSQL = func(string, string) (*sql.DB, error) { return nil, errors.New("no driver") }
	defer func() { postgresOpenSQL = old }()
	svc, _ := NewPostgresService(wave2PGConfig())
	if err := svc.Connect(context.Background()); err == nil || !strings.Contains(err.Error(), "failed to open") {
		t.Fatalf("err=%v", err)
	}
	// Nil-config service (constructed directly) errors before dialing.
	bare := &PostgresService{health: &registry.ServiceHealth{}, metrics: &registry.ServiceMetrics{}}
	if err := bare.Connect(context.Background()); err == nil || !strings.Contains(err.Error(), "not set") {
		t.Fatalf("bare connect err=%v", err)
	}
}

func TestWave2PostgresUnconnectedGuards(t *testing.T) {
	svc, _ := NewPostgresService(wave2PGConfig())
	pg := svc.(*PostgresService)
	ctx := context.Background()
	if err := pg.Ping(ctx); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("ping err=%v", err)
	}
	// sql-converted: unconnected guard probe, no placeholders
	if _, err := pg.Query(ctx, "SELECT 1"); err == nil {
		t.Fatal("unconnected Query accepted")
	}
	// sql-converted: unconnected guard probe, no placeholders
	if _, err := pg.Exec(ctx, "SELECT 1"); err == nil {
		t.Fatal("unconnected Exec accepted")
	}
	if _, err := pg.BeginTx(ctx, nil); err == nil {
		t.Fatal("unconnected BeginTx accepted")
	}
	if _, err := pg.GetSchemaVersion(); err == nil {
		t.Fatal("unconnected GetSchemaVersion accepted")
	}
	if h, err := pg.Health(ctx); err == nil || h.Status != registry.StatusUnhealthy {
		t.Fatalf("unconnected health h=%+v err=%v", h, err)
	}
	// Metrics without a connection returns the initial metrics.
	if m, err := pg.Metrics(ctx); err != nil || m.ServiceID != "pg-test" {
		t.Fatalf("metrics m=%+v err=%v", m, err)
	}
	// Setters are no-ops without a pool; Disconnect is a no-op.
	pg.SetMaxOpenConns(5)
	pg.SetMaxIdleConns(1)
	pg.SetConnMaxLifetime(time.Minute)
	if err := pg.Disconnect(ctx); err != nil {
		t.Fatalf("disconnect unconnected: %v", err)
	}
	if pg.ID() != "pg-test" {
		t.Fatal("ID mismatch")
	}
	bare := &PostgresService{}
	if bare.ID() != "" {
		t.Fatalf("nil-config ID=%q", bare.ID())
	}
}

func TestWave2PostgresQueryExecAndMetrics(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer mockDB.Close()
	wave2StubPostgresOpen(t, mockDB)
	mock.ExpectPing()
	rows := sqlmock.NewRows([]string{"id"}).AddRow(1)
	mock.ExpectQuery("SELECT id FROM t").WillReturnRows(rows)
	mock.ExpectExec("UPDATE t").WillReturnResult(sqlmock.NewResult(0, 3))
	svc, _ := NewPostgresService(wave2PGConfig())
	pg := svc.(*PostgresService)
	if err := pg.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	// sql-converted: sqlmock probe, no placeholders; sql-schema: sqlmock fixture table t
	got, err := pg.Query(context.Background(), "SELECT id FROM t")
	if err != nil {
		t.Fatal(err)
	}
	var id int
	if !got.Next() || got.Scan(&id) != nil || id != 1 {
		t.Fatalf("query row id=%d", id)
	}
	got.Close()
	// sql-converted: sqlmock probe, no placeholders; sql-schema: sqlmock fixture table t
	res, err := pg.Exec(context.Background(), "UPDATE t")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 3 {
		t.Fatalf("affected=%d", n)
	}
	if pg.metrics.Requests != 2 {
		t.Fatalf("requests=%d want 2", pg.metrics.Requests)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWave2PostgresNotImplementedAndUpdateConfig(t *testing.T) {
	svc, _ := NewPostgresService(wave2PGConfig())
	ctx := context.Background()
	if err := svc.RunMigrations(ctx, "x"); err == nil {
		t.Fatal("migrations should be unimplemented")
	}
	if err := svc.Backup(ctx, "x"); err == nil {
		t.Fatal("backup should be unimplemented")
	}
	if err := svc.Restore(ctx, "x"); err == nil {
		t.Fatal("restore should be unimplemented")
	}
	if err := svc.UpdateConfig(nil); err == nil {
		t.Fatal("nil UpdateConfig accepted")
	}
	// UpdateConfig disconnects then reconnects; with the open seam failing
	// it must surface the connect error and adopt the new config.
	old := postgresOpenSQL
	postgresOpenSQL = func(string, string) (*sql.DB, error) { return nil, errors.New("down") }
	defer func() { postgresOpenSQL = old }()
	if err := svc.UpdateConfig(wave2PGConfig()); err == nil {
		t.Fatal("UpdateConfig with failing dial accepted")
	}
	if svc.GetConfig().ID != "pg-test" || svc.ID() != "pg-test" {
		t.Fatal("config not adopted")
	}
}

func TestWave2PostgresDisconnectClosesPool(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	wave2StubPostgresOpen(t, mockDB)
	mock.ExpectPing()
	mock.ExpectClose()
	svc, _ := NewPostgresService(wave2PGConfig())
	if err := svc.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := svc.Disconnect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if svc.GetDB() != nil || svc.(*PostgresService).health.Status != registry.StatusUnhealthy {
		t.Fatal("disconnect did not clear pool/health")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWave2DatabaseFactory(t *testing.T) {
	f := NewDatabaseFactory()
	if _, err := f.CreateService(wave2PGConfig()); err == nil ||
		!strings.Contains(err.Error(), "unsupported database provider") {
		t.Fatalf("unknown provider err=%v", err)
	}
	f.RegisterProvider(registry.ProviderPostgres, func(c *registry.ServiceConfig) (DatabaseService, error) {
		return NewPostgresService(c)
	})
	svc, err := f.CreateService(wave2PGConfig())
	if err != nil || svc.ID() != "pg-test" {
		t.Fatalf("create svc=%v err=%v", svc, err)
	}
	providers := f.SupportedProviders()
	if len(providers) != 1 || providers[0] != registry.ProviderPostgres {
		t.Fatalf("providers=%v", providers)
	}
}

func TestWave2DatabasePool(t *testing.T) {
	primary, _ := NewPostgresService(wave2PGConfig())
	r1, _ := NewPostgresService(&registry.ServiceConfig{ID: "r1", Provider: registry.ProviderPostgres})
	r2, _ := NewPostgresService(&registry.ServiceConfig{ID: "r2", Provider: registry.ProviderPostgres})
	if p := NewDatabasePool(primary, nil, StrategyRoundRobin).Replica(); p != primary {
		t.Fatal("no replicas must return primary")
	}
	if p := NewDatabasePool(primary, []DatabaseService{r1, r2}, StrategyPrimary).Replica(); p != primary {
		t.Fatal("primary-only must return primary")
	}
	if p := NewDatabasePool(primary, []DatabaseService{r1, r2}, StrategyRoundRobin).Replica(); p != r1 {
		t.Fatal("round-robin must return first replica")
	}
	pool := NewDatabasePool(primary, []DatabaseService{r1}, StrategyLeastConn)
	if pool.Primary() != primary || pool.Replica() != r1 {
		t.Fatal("pool primary/replica mismatch")
	}
}
