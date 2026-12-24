package database

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "github.com/mattn/go-sqlite3"
)

// PostgreSQL adapter converts ? to $N and passes $N through untouched
// (no double conversion); MySQL adapter expands repeated $N and drops RETURNING.
func TestAdaptersPlaceholderConversion(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectExec("INSERT INTO t \\(a,b\\) VALUES \\(\\$1,\\$2\\)").WithArgs(1, "x").WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = (&PostgreSQLAdapter{}).Exec(db, "INSERT INTO t (a,b) VALUES (?,?)", 1, "x") // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err) // sql-ok: testing dollar-placeholder conversion
	// Already-converted query must not become $$1. // sql-ok: testing dollar-placeholder conversion
	mock.ExpectQuery("SELECT \\* FROM t WHERE id = \\$1").WithArgs(9).WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1)) // sql-ok: testing dollar-placeholder conversion
	rows, err := (&PostgreSQLAdapter{}).Query(db, "SELECT * FROM t WHERE id = $1", 9) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	require.NoError(t, rows.Close())
	require.NoError(t, mock.ExpectationsWereMet())

	db2, mock2, err := sqlmock.New()
	require.NoError(t, err)
	defer db2.Close()
	// Repeated $1 and out-of-order $2,$1 expand to positional ? args in order. // sql-ok: testing dollar-placeholder conversion
	mock2.ExpectQuery("SELECT \\* FROM t WHERE a = \\? AND b = \\? AND c = \\?").WithArgs("second", "first", "first").WillReturnRows(sqlmock.NewRows([]string{"n"}).AddRow(1))
	rows, err = (&MySQLAdapter{}).Query(db2, "SELECT * FROM t WHERE a = $2 AND b = $1 AND c = $1", "first", "second") // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, rows.Close()) // sql-ok: testing dollar-placeholder conversion
	// RETURNING is stripped for MySQL. // sql-ok: testing dollar-placeholder conversion
	mock2.ExpectExec("INSERT INTO t \\(a\\) VALUES \\(\\?\\)").WithArgs(5).WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = (&MySQLAdapter{}).Exec(db2, "INSERT INTO t (a) VALUES ($1) RETURNING id", 5) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	require.NoError(t, mock2.ExpectationsWereMet())
}

func TestPostgreSQLInsertWithReturningScansID(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO t (a) VALUES ($1) RETURNING id")).WithArgs(7). // sql-ok: testing dollar-placeholder conversion
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(99)) // sql-ok: testing dollar-placeholder conversion
	id, err := (&PostgreSQLAdapter{}).InsertWithReturning(db, "INSERT INTO t (a) VALUES ($1) RETURNING id", 7) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	assert.Equal(t, int64(99), id)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestMySQLInsertWithReturningUsesLastInsertID(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectExec("INSERT INTO t \\(a\\) VALUES \\(\\?\\)").WithArgs(7).WillReturnResult(sqlmock.NewResult(55, 1))
	id, err := (&MySQLAdapter{}).InsertWithReturning(db, "INSERT INTO t (a) VALUES ($1) RETURNING id", 7) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	assert.Equal(t, int64(55), id)
}

func TestAdapterDialectExpressionsDiffer(t *testing.T) {
	pg, my := &PostgreSQLAdapter{}, &MySQLAdapter{}
	assert.Equal(t, "name ILIKE $1", pg.CaseInsensitiveLike("name", "$1")) // sql-ok: testing CaseInsensitiveLike output
	assert.Equal(t, "LOWER(name) LIKE LOWER($1)", my.CaseInsensitiveLike("name", "$1"))
	assert.Equal(t, "x::integer", pg.TypeCast("x", "integer"))
	assert.Equal(t, "CAST(x AS SIGNED)", my.TypeCast("x", "integer"))
	assert.Equal(t, "CAST(x AS CHAR)", my.TypeCast("x", "text"))
	assert.Equal(t, "CAST(x AS DATETIME)", my.TypeCast("x", "timestamp"))
	assert.Equal(t, "CAST(x AS other)", my.TypeCast("x", "other"))
	assert.Equal(t, "NOW() + INTERVAL '5 minute'", pg.IntervalAdd("NOW()", 5, "MINUTE"))
	assert.Equal(t, "DATE_ADD(NOW(), INTERVAL 5 MINUTE)", my.IntervalAdd("NOW()", 5, "MINUTE"))
	// Identifiers that merely contain "returning" must survive stripping.
	assert.Equal(t, "SELECT returning_value FROM t", removeReturningClause("SELECT returning_value FROM t"))
	assert.Equal(t, "INSERT INTO t VALUES (1)", removeReturningClause("INSERT INTO t VALUES (1) RETURNING id"))
	assert.Equal(t, []interface{}{"a", "b", "a"}, remapArgsForRepeatedPlaceholders("x=$1 AND y=$2 AND z=$1", []interface{}{"a", "b"})) // sql-ok: testing dollar-placeholder conversion
	// Out-of-range index falls back to original args rather than panicking. // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{"a"}, remapArgsForRepeatedPlaceholders("x=$9", []interface{}{"a"})) // sql-ok: testing dollar-placeholder conversion
}

func TestFactoryValidationAndFeatures(t *testing.T) {
	f := NewDatabaseFactory()
	good := DatabaseConfig{Type: PostgreSQL, Host: "h", Port: "5432", Database: "d", Username: "u"}
	require.NoError(t, f.ValidateConfig(good))
	d, err := f.Create(good)
	require.NoError(t, err)
	assert.Equal(t, PostgreSQL, d.GetType())
	assert.Equal(t, 63, GetDatabaseFeatures(PostgreSQL).MaxIdentifierLength)
	assert.False(t, GetDatabaseFeatures(MySQL).SupportsReturning)
	assert.True(t, GetDatabaseFeatures(MySQL).SupportsUpsert)
	assert.Empty(t, GetDatabaseFeatures(Oracle))

	for _, bad := range []DatabaseConfig{
		{Host: "h", Port: "1", Database: "d", Username: "u"}, // no type
		{Type: PostgreSQL, Port: "1", Database: "d", Username: "u"},
		{Type: PostgreSQL, Host: "h", Database: "d", Username: "u"},
		{Type: PostgreSQL, Host: "h", Port: "1", Username: "u"},
		{Type: PostgreSQL, Host: "h", Port: "1", Database: "d"},
		{Type: DatabaseType("db2"), Host: "h", Port: "1", Database: "d", Username: "u"},
		{Type: PostgreSQL, Host: "h", Port: "1", Database: "d", Username: "u", MaxOpenConns: 2, MaxIdleConns: 5},
	} {
		_, err := f.Create(bad)
		require.Error(t, err, "%+v", bad)
	}
	// Planned types validate but yield a stub that refuses to connect.
	stub, err := f.Create(DatabaseConfig{Type: Oracle, Host: "h", Port: "1", Database: "d", Username: "u"})
	require.NoError(t, err)
	require.Error(t, stub.Connect())
	assert.Contains(t, f.GetSupportedTypes(), PostgreSQL)
	assert.NotContains(t, f.GetSupportedTypes(), Oracle)
}

func TestDriverBuildersQuoteAndBuild(t *testing.T) {
	pg := NewPostgreSQLDatabase(DatabaseConfig{})
	assert.Equal(t, `"t"`, pg.Quote("t"))
	assert.Equal(t, `'o''clock'`, pg.QuoteValue("o'clock"))
	assert.Equal(t, "NULL", pg.QuoteValue(nil))
	assert.Equal(t, "'42'", pg.QuoteValue(42))
	q, args := pg.BuildInsert("t", map[string]interface{}{"a": 1})
	assert.Contains(t, q, `INSERT INTO "t"`)
	assert.Len(t, args, 1)
	assert.Contains(t, q, "$1")
	q, args = pg.BuildUpdate("t", map[string]interface{}{"a": 1}, "id = $2", []interface{}{9}) // sql-ok: testing dollar-placeholder conversion
	assert.Contains(t, q, `"a" = $1`)
	assert.Equal(t, []interface{}{1, 9}, args)
	assert.Equal(t, `SELECT "id" FROM "t" WHERE x ORDER BY y LIMIT 3`, pg.BuildSelect("t", []string{"id"}, "x", "y", 3))
	assert.Equal(t, "LIMIT 5 OFFSET 10", pg.GetLimitClause(5, 10))
	assert.Equal(t, "OFFSET 10", pg.GetLimitClause(0, 10))
	assert.Equal(t, "CONCAT(a, b)", pg.GetConcatFunction([]string{"a", "b"}))
	assert.Equal(t, "NOW()", pg.GetDateFunction())
	require.Error(t, pg.Ping(), "Ping before Connect must fail, not hang")

	my := NewMySQLDatabase(DatabaseConfig{})
	assert.Equal(t, "`t`", my.Quote("t"))
	assert.Equal(t, "LIMIT 10, 5", my.GetLimitClause(5, 10))
	assert.Equal(t, "LIMIT 5", my.GetLimitClause(5, 0))
	assert.Equal(t, "", my.GetLimitClause(0, 0))
	assert.Equal(t, "CONCAT(a, b)", my.GetConcatFunction([]string{"a", "b"}))
	assert.Equal(t, "SELECT `id` FROM `t`", my.BuildSelect("t", []string{"id"}, "", "", 0))
	// MySQL BuildInsert/BuildUpdate are explicit stubs: empty, not a guess.
	q, args = my.BuildInsert("t", map[string]interface{}{"a": 1})
	assert.Empty(t, q)
	assert.Nil(t, args)
	assert.False(t, my.SupportsReturning())
	require.Error(t, my.Ping())
}

func TestConvertPlaceholdersRejectsDollarAndStacked(t *testing.T) {
	assert.Panics(t, func() { ConvertPlaceholders("SELECT * FROM t WHERE id = $1") })
	assert.Panics(t, func() { ConvertPlaceholders("SELECT 1; DROP TABLE users") })
	// Single trailing semicolon is acceptable.
	assert.NotPanics(t, func() { ConvertPlaceholders("SELECT * FROM t WHERE id = ?;") })
}

func TestIsConnectionErrorClassification(t *testing.T) {
	assert.False(t, IsConnectionError(nil))
	assert.False(t, IsConnectionError(errors.New("syntax error")))
	assert.True(t, IsConnectionError(errors.New("dial tcp: connect: connection refused")))
	assert.True(t, IsConnectionError(sql.ErrConnDone))
	assert.True(t, IsConnectionError(context.DeadlineExceeded))
	assert.True(t, IsConnectionError(errors.New("database is closed")))
}

func TestIsSQLQueryAndStackedQuerySemantics(t *testing.T) {
	assert.True(t, IsSQLQuery("  select * from t"))
	assert.True(t, IsSQLQuery("INSERT INTO t VALUES (1)"))
	assert.False(t, IsSQLQuery("hello"))
	assert.False(t, IsSQLQuery(""))
	assert.NoError(t, CheckStackedQuery("SELECT ';' FROM t")) // semicolon in literal
	assert.NoError(t, CheckStackedQuery("SELECT 1 -- ; comment\n"))
	assert.Error(t, CheckStackedQuery("SELECT 1; SELECT 2"))
}

// Real sqlite round-trip through the QueryBuilder-free Collect helpers.
func TestCollectRowsOverSQLite(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	_, err = db.Exec(ConvertPlaceholders("CREATE TABLE nums (n INTEGER, s TEXT)"))
	require.NoError(t, err)
	_, err = db.Exec(ConvertPlaceholders("INSERT INTO nums VALUES (1,'one'),(2,'two')"))
	require.NoError(t, err)
	rows, err := db.Query(ConvertPlaceholders("SELECT n FROM nums ORDER BY n"))
	require.NoError(t, err)
	defer rows.Close()
	vals, err := CollectRows(rows, func(r *sql.Rows) (int, error) {
		var n int
		return n, r.Scan(&n)
	})
	require.NoError(t, err)
	assert.Equal(t, []int{1, 2}, vals)

	rows2, err := db.Query(ConvertPlaceholders("SELECT s FROM nums ORDER BY n"))
	require.NoError(t, err)
	defer rows2.Close()
	assert.Equal(t, []string{"one", "two"}, mustStrings(t, rows2))
}

func mustStrings(t *testing.T, rows *sql.Rows) []string {
	t.Helper()
	out, err := CollectStrings(rows)
	require.NoError(t, err)
	return out
}

func TestQueryBuilderSelectSQL(t *testing.T) {
	qb := &QueryBuilder{}
	sqlText, args, err := qb.NewSelect("id", "name").From("users").Where("active = ?", true).OrderBy("name").Limit(10).Offset(5).ToSQL()
	require.NoError(t, err)
	assert.Contains(t, sqlText, "SELECT id, name FROM users WHERE active =")
	assert.Contains(t, sqlText, "ORDER BY name")
	// LIMIT/OFFSET are bound parameters, not interpolated literals.
	assert.NotContains(t, sqlText, "LIMIT 10")
	assert.Equal(t, []interface{}{true, 10, 5}, args)
	_, _, err = qb.NewSelect("id").ToSQL()
	require.ErrorContains(t, err, "table not specified")
}
