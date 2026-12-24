package lambda

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// sqlmock-backed IDatabase: only BeginTx is exercised by SafeDBInterface.
type mockLambdaDB struct {
	database.IDatabase
	sqlDB *sql.DB
}

func (m *mockLambdaDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (database.ITransaction, error) {
	tx, err := m.sqlDB.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &mockLambdaTx{tx: tx}, nil
}

type mockLambdaTx struct {
	database.ITransaction
	tx *sql.Tx
}

func (t *mockLambdaTx) Query(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	return t.tx.QueryContext(ctx, database.ConvertPlaceholders(query), args...)
}
func (t *mockLambdaTx) QueryRow(ctx context.Context, query string, args ...interface{}) *sql.Row {
	return t.tx.QueryRowContext(ctx, database.ConvertPlaceholders(query), args...)
}
func (t *mockLambdaTx) Commit() error   { return t.tx.Commit() }
func (t *mockLambdaTx) Rollback() error { return t.tx.Rollback() }

func newMockLambdaDB(t *testing.T) (*SafeDBInterface, sqlmock.Sqlmock) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewSafeDBInterface(&mockLambdaDB{sqlDB: db}), mock
}

func TestIsReadOnlyQueryCommentAndWhitespaceBypass(t *testing.T) {
	rejected := []string{
		"SELECT/**/INTO t FROM x",
		"SELECT\tINTO t FROM x",
		"SELECT\nINTO t FROM x",
		"SELECT 1 -- comment\nINTO t",
		"/* lead */ SELECT INTO t FROM x",
		"INSERT INTO t VALUES (1)",
		"SELECT * FROM t; DELETE FROM t",
		"WITH x AS (SELECT 1) SELECT * FROM x",
		"UPDATE t SET a=1",
		"DELETE FROM t",
		"SELECT * FROM t WHERE x='a' INTO t2",
	}
	for _, q := range rejected {
		if isReadOnlyQuery(q) {
			t.Errorf("isReadOnlyQuery(%q) = true, want false", q)
		}
	}
	allowed := []string{
		"SELECT * FROM t",
		"  select id, name from users where id = ?",
		"SELECT * FROM t WHERE note = 'delete this'",
		"SELECT 'into' FROM t",
		"SELECT\t* FROM t",
		"/* c */ SELECT * FROM t",
	}
	for _, q := range allowed {
		if !isReadOnlyQuery(q) {
			t.Errorf("isReadOnlyQuery(%q) = false, want true", q)
		}
	}
}

func TestQueryRowScansAllColumns(t *testing.T) {
	db, mock := newMockLambdaDB(t)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, name, active, score FROM users WHERE id = ?")).
		WithArgs(7).
		WillReturnRows(sqlmock.NewRows([]string{"id", "name", "active", "score"}).
			AddRow(7, "Ada", true, 9.5))
	mock.ExpectRollback()

	row, err := db.QueryRowContext(context.Background(), database.ConvertPlaceholders("SELECT id, name, active, score FROM users WHERE id = ?"), 7)
	if err != nil {
		t.Fatalf("QueryRowContext: %v", err)
	}
	if row.data["id"] != int64(7) || row.data["name"] != "Ada" || row.data["active"] != true || row.data["score"] != 9.5 {
		t.Fatalf("row.data = %v, want all four columns with types preserved", row.data)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestQueryRowContextHonoursCancelledContext(t *testing.T) {
	db, _ := newMockLambdaDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.QueryRowContext(ctx, database.ConvertPlaceholders("SELECT 1")); err == nil {
		t.Fatal("cancelled context must abort QueryRowContext")
	}
}

func TestQueryCapsRowCount(t *testing.T) {
	db, mock := newMockLambdaDB(t)
	rows := sqlmock.NewRows([]string{"n"})
	for i := 0; i < MaxLambdaQueryRows+5; i++ {
		rows.AddRow(i)
	}
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id FROM ticket")).
		WillReturnRows(rows)
	mock.ExpectRollback()

	if _, err := db.QueryContext(context.Background(), database.ConvertPlaceholders("SELECT id FROM ticket")); err == nil {
		t.Fatal("query over row cap must error")
	} else if !containsStr(err.Error(), "row limit") {
		t.Fatalf("error = %v, want row limit", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestQueryPreservesArgTypesViaExecuteLambda(t *testing.T) {
	// End-to-end: JS numbers/booleans/null must reach the driver as
	// int64/bool/nil, not strings. sqlmock WithArgs asserts types.
	db, mock := newMockLambdaDB(t)
	mock.ExpectBegin()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT id, active FROM t WHERE n = ? AND flag = ? AND x = ?")).
		WithArgs(int64(42), true, nil).
		WillReturnRows(sqlmock.NewRows([]string{"id", "active"}).AddRow(42, true))
	mock.ExpectRollback()

	eng, err := NewEngine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	out, err := eng.ExecuteLambda(
		`var r = db.query("SELECT id, active FROM t WHERE n = ? AND flag = ? AND x = ?", 42, true, null); return JSON.stringify(r);`,
		ExecutionContext{DB: db}, DefaultLambdaConfig())
	if err != nil {
		t.Fatalf("ExecuteLambda: %v (out=%q)", err, out)
	}
	var parsed []map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("out = %q, want one-row JSON array", out)
	}
	if parsed[0]["id"] != float64(42) || parsed[0]["active"] != true {
		t.Fatalf("parsed = %v, want id=42 active=true", parsed)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("args were not preserved: %v", err)
	}
}

func containsStr(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || indexOfStr(s, substr) >= 0)
}
func indexOfStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// blockingDB blocks in Query until ctx is done, proving QueryContext is
// bound to the caller's deadline rather than a detached Background ctx.
type blockingDB struct {
	database.IDatabase
}

func (blockingDB) BeginTx(ctx context.Context, opts *sql.TxOptions) (database.ITransaction, error) {
	return &blockingTx{ctx: ctx}, nil
}

type blockingTx struct {
	database.ITransaction
	ctx context.Context
}

func (t *blockingTx) Query(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (t *blockingTx) QueryRow(ctx context.Context, query string, args ...interface{}) *sql.Row {
	<-ctx.Done()
	return nil
}
func (t *blockingTx) Rollback() error { return nil }
func (t *blockingTx) Commit() error   { return errors.New("blocking tx") }

func TestQueryContextAbortsOnDeadline(t *testing.T) {
	db := NewSafeDBInterface(blockingDB{})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := db.QueryContext(ctx, database.ConvertPlaceholders("SELECT 1"))
	if err == nil {
		t.Fatal("blocked query must abort when ctx deadline passes")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("QueryContext took %v, deadline not honoured", time.Since(start))
	}
}

func TestExecuteLambdaQueryBoundToExecutionTimeout(t *testing.T) {
	db := NewSafeDBInterface(blockingDB{})
	eng, err := NewEngine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	cfg := LambdaConfig{TimeoutMs: 150, MemoryLimitMB: 32}
	start := time.Now()
	_, err = eng.ExecuteLambda(`return JSON.stringify(db.query("SELECT 1"));`, ExecutionContext{DB: db}, cfg)
	if err == nil {
		t.Fatal("query exceeding execution deadline must abort the lambda")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("ExecuteLambda took %v, execution timeout not honoured", time.Since(start))
	}
}
