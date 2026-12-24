package database

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/goatkit/goatflow/internal/platform/services/registry"
)

func newTestMySQLService(t *testing.T) *MySQLService {
	t.Helper()
	svc, err := NewMySQLService(&registry.ServiceConfig{
		ID: "mysql-test", Name: "MySQL Test", Type: registry.ServiceTypeDatabase,
		Provider: registry.ProviderMySQL, Host: "localhost", Port: 3306,
		Username: "test", Password: "test", Database: "testdb",
		MaxConns: 10, MinConns: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	return svc.(*MySQLService)
}

func TestMySQLServiceGetDBConcurrentFirstConnectReturnsSamePool(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer mockDB.Close()
	mock.ExpectPing()

	var opens atomic.Int32
	old := mysqlOpenSQL
	mysqlOpenSQL = func(driverName, dsn string) (*sql.DB, error) {
		opens.Add(1)
		return mockDB, nil
	}
	defer func() { mysqlOpenSQL = old }()

	svc := newTestMySQLService(t)

	const callers = 16
	results := make([]*sql.DB, callers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = svc.GetDB()
		}(i)
	}
	close(start)
	wg.Wait()

	for i, db := range results {
		if db == nil {
			t.Fatalf("caller %d got nil db", i)
		}
		if db != results[0] {
			t.Fatalf("caller %d got a different pool than caller 0", i)
		}
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("expected exactly one connection attempt, got %d", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMySQLServiceConnectClosesPoolOnPingFailure(t *testing.T) {
	mockDB, mock, err := sqlmock.New(sqlmock.MonitorPingsOption(true))
	if err != nil {
		t.Fatal(err)
	}
	defer mockDB.Close()
	mock.ExpectPing().WillReturnError(errors.New("unreachable"))
	mock.ExpectClose()

	old := mysqlOpenSQL
	mysqlOpenSQL = func(driverName, dsn string) (*sql.DB, error) {
		return mockDB, nil
	}
	defer func() { mysqlOpenSQL = old }()

	svc := newTestMySQLService(t)
	if err := svc.Connect(context.Background()); err == nil {
		t.Fatal("expected Connect to fail on ping error")
	}
	svc.mu.RLock()
	stored := svc.db
	svc.mu.RUnlock()
	if stored != nil {
		t.Fatal("failed Connect must not store the pool")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
