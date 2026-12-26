package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setDriver(t *testing.T, d string) {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", d)
	t.Setenv("DB_DRIVER", d)
}

func TestWave3DriverPredicatesAndColumns(t *testing.T) {
	setDriver(t, "postgres")
	assert.True(t, IsPostgreSQL())
	assert.False(t, IsMySQL())
	assert.Equal(t, "type_id", TicketTypeColumn())
	assert.Equal(t, "type_id", QualifiedTicketTypeColumn(""))
	assert.Equal(t, "t.type_id", QualifiedTicketTypeColumn("t"))
	setDriver(t, "mysql")
	assert.True(t, IsMySQL())
	assert.False(t, IsPostgreSQL())
	setDriver(t, "mariadb")
	assert.True(t, IsMySQL())
	assert.Equal(t, "mariadb", GetDBDriver())
	assert.True(t, IsMySQL() || IsPostgreSQL(), "driver must normalize to a known driver")
}

func TestWave3ConvertPlaceholdersPostgres(t *testing.T) {
	setDriver(t, "postgres")
	assert.Equal(t, "SELECT * FROM t WHERE a = $1 AND b = $2", ConvertPlaceholders("SELECT * FROM t WHERE a = ? AND b = ?"))
	assert.Equal(t, "SELECT 1", ConvertPlaceholders("SELECT 1"))
	// MySQL-dialect rewrites.
	assert.Contains(t, ConvertPlaceholders("SELECT DATE_ADD(created, INTERVAL 5 DAY) FROM t"), "INTERVAL '5 day'")
	assert.Contains(t, ConvertPlaceholders("SELECT DATE_SUB(created, INTERVAL ? HOUR) FROM t WHERE id = ?"), "$1 * INTERVAL '1 hour'")
	assert.Contains(t, ConvertPlaceholders("SELECT UNIX_TIMESTAMP(created) FROM t"), "EXTRACT(EPOCH FROM created)")
	assert.Contains(t, ConvertPlaceholders("SELECT UNIX_TIMESTAMP()"), "EXTRACT(EPOCH FROM NOW())")
	assert.Contains(t, ConvertPlaceholders("SELECT CURDATE()"), "CURRENT_DATE")
	assert.Contains(t, ConvertPlaceholders("SELECT FROM_UNIXTIME(ts)"), "to_timestamp(ts)")
	assert.Contains(t, ConvertPlaceholders("SELECT UUID()"), "gen_random_uuid()")
	assert.Contains(t, ConvertPlaceholders("SELECT `name` FROM `users`"), `"name" FROM "users"`)
	assert.Equal(t, "SET session_replication_role = replica", ConvertPlaceholders("SET FOREIGN_KEY_CHECKS = 0"))
	assert.Equal(t, "SET session_replication_role = DEFAULT", ConvertPlaceholders("SET FOREIGN_KEY_CHECKS = 1;"))
	// INSERT IGNORE -> ON CONFLICT DO NOTHING, before RETURNING.
	out := ConvertPlaceholders("INSERT IGNORE INTO t (a) VALUES (?) RETURNING id")
	assert.Contains(t, out, "INSERT INTO t")
	assert.Contains(t, out, "ON CONFLICT DO NOTHING")
	assert.Contains(t, out, "RETURNING id")
	assert.NotContains(t, out, "IGNORE")
	// $N rejected, stacked query rejected.
	assert.Panics(t, func() { ConvertPlaceholders("SELECT $1") })
	assert.Panics(t, func() { ConvertPlaceholders("SELECT 1; DROP TABLE t") })
	// Semicolon inside string literal is fine.
	assert.Contains(t, ConvertPlaceholders("SELECT 'a;b' WHERE id = ?"), "$1")
}

func TestWave3ConvertPlaceholdersMySQL(t *testing.T) {
	setDriver(t, "mysql")
	assert.Equal(t, "SELECT * FROM t WHERE a = ?", ConvertPlaceholders("SELECT * FROM t WHERE a = ?"))
	assert.Contains(t, ConvertPlaceholders("SELECT name FROM t WHERE name ILIKE ?"), "name LIKE ?")
	// EXTRACT(EPOCH ...) -> UNIX_TIMESTAMP.
	assert.Contains(t, ConvertPlaceholders("SELECT EXTRACT(EPOCH FROM created)::bigint"), "UNIX_TIMESTAMP(created)")
}

func TestWave3ConvertUpsert(t *testing.T) {
	setDriver(t, "mysql")
	assert.Equal(t, "INSERT INTO t (a) VALUES (?) ON DUPLICATE KEY UPDATE a = VALUES(a)", ConvertUpsert("INSERT INTO t (a) VALUES (?) ON DUPLICATE KEY UPDATE a = VALUES(a)", "a"))
	setDriver(t, "postgres")
	out := ConvertUpsert("INSERT INTO t (a, b) VALUES (?, ?) ON DUPLICATE KEY UPDATE b = VALUES(b)", "a")
	assert.Contains(t, out, "ON CONFLICT (a) DO UPDATE SET b = EXCLUDED.b")
	assert.Contains(t, out, "$1")
	out = ConvertUpsert("REPLACE INTO t (a, b, c) VALUES (?, ?, ?)", "a", "b")
	assert.Contains(t, out, "INSERT INTO t")
	assert.Contains(t, out, "c = EXCLUDED.c")
	assert.NotContains(t, out, "a = EXCLUDED.a")
	// All-key REPLACE -> DO NOTHING.
	out = ConvertUpsert("REPLACE INTO t (a) VALUES (?)", "a")
	assert.Contains(t, out, "ON CONFLICT (a) DO NOTHING")
	// No conflict cols panics on postgres.
	assert.Panics(t, func() { ConvertUpsert("INSERT INTO t (a) VALUES (?)") })
}

func TestWave3ConvertQueryAndHelpers(t *testing.T) {
	setDriver(t, "postgres")
	assert.Equal(t, "SELECT * FROM t WHERE id = $1", ConvertQuery("SELECT * FROM t WHERE id = ?")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "name ILIKE pattern", (&PostgreSQLAdapter{}).CaseInsensitiveLike("name", "pattern"))
	assert.Equal(t, "v::TEXT", (&PostgreSQLAdapter{}).TypeCast("v", "TEXT"))
	assert.Equal(t, "NOW() + INTERVAL '5 minute'", (&PostgreSQLAdapter{}).IntervalAdd("NOW()", 5, "minute"))
	assert.Equal(t, "LOWER(name) LIKE LOWER(pattern)", (&MySQLAdapter{}).CaseInsensitiveLike("name", "pattern"))
	assert.Equal(t, "CAST(v AS CHAR)", (&MySQLAdapter{}).TypeCast("v", "text"))
	assert.Equal(t, "CAST(v AS SIGNED)", (&MySQLAdapter{}).TypeCast("v", "int"))
	assert.Equal(t, "CAST(v AS DATETIME)", (&MySQLAdapter{}).TypeCast("v", "timestamp"))
	assert.Equal(t, "CAST(v AS OTHER)", (&MySQLAdapter{}).TypeCast("v", "OTHER"))
	assert.Equal(t, "DATE_ADD(NOW(), INTERVAL 1 DAY)", (&MySQLAdapter{}).IntervalAdd("NOW()", 1, "day"))

	// removeReturningClause preserves identifiers containing returning.
	assert.Equal(t, "SELECT returning_value FROM t", removeReturningClause("SELECT returning_value FROM t"))
	assert.Equal(t, "INSERT INTO t (a) VALUES ($1)", removeReturningClause("INSERT INTO t (a) VALUES ($1) RETURNING id")) // sql-ok: testing dollar-placeholder conversion
	// prepareQueryForMySQL: ? passthrough + RETURNING strip; $N expansion.
	q, args := prepareQueryForMySQL("INSERT INTO t VALUES (?) RETURNING id", []interface{}{"x"})
	assert.Equal(t, "INSERT INTO t VALUES (?)", q)
	assert.Equal(t, []interface{}{"x"}, args)
	q, args = prepareQueryForMySQL("INSERT INTO t VALUES ($1, $2, $2)", []interface{}{"x", 7}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "INSERT INTO t VALUES (?, ?, ?)", q)
	assert.Equal(t, []interface{}{"x", 7, 7}, args)
	q, args = prepareQueryForMySQL("UPDATE t SET a=$2, b=$1", []interface{}{"one", "two"}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "UPDATE t SET a=?, b=?", q)
	assert.Equal(t, []interface{}{"two", "one"}, args)
	// Out-of-range index falls back to original args.
	_, args = prepareQueryForMySQL("UPDATE t SET a=$5", []interface{}{"one"}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{"one"}, args)
	assert.Equal(t, []interface{}{"x", 7, 7}, remapArgsForRepeatedPlaceholders("SELECT $1,$2,$2", []interface{}{"x", 7})) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{"x"}, remapArgsForRepeatedPlaceholders("SELECT 1", []interface{}{"x"}))
	assert.Equal(t, "SELECT 1", convertQuestionMarksToDollar("SELECT 1"))
	assert.Equal(t, "SELECT $1, $2", convertQuestionMarksToDollar("SELECT ?, ?")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT $9", convertQuestionMarksToDollar("SELECT $9")) // already $N: untouched // sql-ok: testing dollar-placeholder conversion
}

func TestWave3AdaptersViaMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	pg := &PostgreSQLAdapter{}
	mock.ExpectExec("UPDATE t SET v = \\$1").WithArgs(3).WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = pg.Exec(db, "UPDATE t SET v = ?", 3)
	require.NoError(t, err)
	mock.ExpectExec("INSERT INTO t VALUES \\(\\$1\\)").WithArgs("x").WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = pg.Exec(db, "INSERT INTO t VALUES (?)", "x") // Wait: pg.Exec converts ?->$1 // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	mock.ExpectQuery("SELECT id FROM t WHERE id = \\$1").WithArgs(5).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(5)) // sql-ok: testing dollar-placeholder conversion
	var got int
	require.NoError(t, pg.QueryRow(db, "SELECT id FROM t WHERE id = ?", 5).Scan(&got))
	assert.Equal(t, 5, got)
	// Tx variants.
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectExec("DELETE FROM t WHERE id = \\$1").WithArgs(1).WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = pg.ExecTx(tx, "DELETE FROM t WHERE id = ?", 1)
	require.NoError(t, err)
	mock.ExpectQuery("SELECT id FROM t").WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(1))
	rows, err := pg.QueryTx(tx, "SELECT id FROM t")
	require.NoError(t, err)
	assert.True(t, rows.Next())
	rows.Close()
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())

	my := &MySQLAdapter{}
	mock.ExpectExec("INSERT INTO t \\(a\\) VALUES \\(\\?\\)").WithArgs("x").WillReturnResult(sqlmock.NewResult(11, 1))
	id, err := my.InsertWithReturning(db, "INSERT INTO t (a) VALUES (?) RETURNING id", "x")
	require.NoError(t, err)
	assert.Equal(t, int64(11), id)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave3FactoryValidationAndFeatures(t *testing.T) {
	f := NewDatabaseFactory()
	_, err := f.Create(DatabaseConfig{})
	require.ErrorContains(t, err, "database type is required")
	_, err = f.Create(DatabaseConfig{Type: PostgreSQL})
	require.ErrorContains(t, err, "database host is required")
	_, err = f.Create(DatabaseConfig{Type: PostgreSQL, Host: "h"})
	require.ErrorContains(t, err, "database port is required")
	_, err = f.Create(DatabaseConfig{Type: PostgreSQL, Host: "h", Port: "5432"})
	require.ErrorContains(t, err, "database name is required")
	_, err = f.Create(DatabaseConfig{Type: PostgreSQL, Host: "h", Port: "5432", Database: "d"})
	require.ErrorContains(t, err, "database username is required")
	_, err = f.Create(DatabaseConfig{Type: "sqlite", Host: "h", Port: "1", Database: "d", Username: "u"})
	require.ErrorContains(t, err, "unsupported database type")
	_, err = f.Create(DatabaseConfig{Type: MySQL, Host: "h", Port: "3306", Database: "d", Username: "u", MaxOpenConns: -1})
	require.ErrorContains(t, err, "max_open_conns")
	_, err = f.Create(DatabaseConfig{Type: MySQL, Host: "h", Port: "3306", Database: "d", Username: "u", MaxIdleConns: -1})
	require.ErrorContains(t, err, "max_idle_conns")
	_, err = f.Create(DatabaseConfig{Type: MySQL, Host: "h", Port: "3306", Database: "d", Username: "u", MaxOpenConns: 2, MaxIdleConns: 5})
	require.ErrorContains(t, err, "greater than")
	db, err := f.Create(DatabaseConfig{Type: PostgreSQL, Host: "h", Port: "5432", Database: "d", Username: "u"})
	require.NoError(t, err)
	assert.Equal(t, PostgreSQL, db.GetType())
	db, err = f.Create(DatabaseConfig{Type: MySQL, Host: "h", Port: "3306", Database: "d", Username: "u"})
	require.NoError(t, err)
	assert.Equal(t, MySQL, db.GetType())
	db, err = f.Create(DatabaseConfig{Type: Oracle, Host: "h", Port: "1521", Database: "d", Username: "u"})
	require.NoError(t, err)
	assert.Error(t, db.Connect())
	assert.Error(t, db.Ping())
	assert.False(t, db.IsHealthy())
	assert.NoError(t, db.Close())
	_, err = db.Query(context.Background(), "SELECT 1")
	require.Error(t, err)
	_, err = db.Exec(context.Background(), "SELECT 1")
	require.Error(t, err)
	_, err = db.Begin(context.Background())
	require.Error(t, err)
	assert.Equal(t, "", db.Quote("x"))
	assert.Equal(t, "", db.QuoteValue("x"))
	assert.Equal(t, "", db.GetLimitClause(1, 1))
	assert.False(t, db.SupportsReturning())
	assert.Equal(t, []DatabaseType{PostgreSQL, MySQL}, f.GetSupportedTypes())
	// Mutating returned slice does not affect factory.
	got := f.GetSupportedTypes()
	got[0] = Oracle
	assert.Equal(t, PostgreSQL, f.GetSupportedTypes()[0])
	pg := GetDatabaseFeatures(PostgreSQL)
	assert.True(t, pg.SupportsReturning)
	my := GetDatabaseFeatures(MySQL)
	assert.False(t, my.SupportsReturning)
	assert.Equal(t, DatabaseFeatures{}, GetDatabaseFeatures(Oracle))
}

func TestWave3BuildInsertUpdateSelect(t *testing.T) {
	cfg := DatabaseConfig{Type: PostgreSQL, Host: "h", Port: "5432", Database: "d", Username: "u"}
	pg := NewPostgreSQLDatabase(cfg)
	assert.Equal(t, cfg, pg.GetConfig())
	q, vals := pg.BuildInsert("users", map[string]interface{}{"name": "alice", "id": 1})
	assert.Contains(t, q, `"users"`)
	assert.Len(t, vals, 2)
	assert.Contains(t, q, "$1")
	q, vals = pg.BuildUpdate("users", map[string]interface{}{"name": "bob"}, "id = $1", []interface{}{1}) // sql-ok: testing dollar-placeholder conversion
	assert.Contains(t, q, "UPDATE")
	assert.Equal(t, 2, len(vals))
	assert.Equal(t, `SELECT "id" FROM "t"`, pg.BuildSelect("t", []string{"id"}, "", "", 0))
	assert.Equal(t, `SELECT "id", "name" FROM "t" WHERE id = $1 ORDER BY "id" LIMIT 5`, pg.BuildSelect("t", []string{"id", "name"}, "id = $1", `"id"`, 5)) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "LIMIT 5 OFFSET 2", pg.GetLimitClause(5, 2))
	assert.Equal(t, "LIMIT 5", pg.GetLimitClause(5, 0))
	assert.Equal(t, "OFFSET 2", pg.GetLimitClause(0, 2))
	assert.Equal(t, "", pg.GetLimitClause(0, 0))
	assert.Equal(t, "NOW()", pg.GetDateFunction())
	assert.Equal(t, "CONCAT(a, b)", pg.GetConcatFunction([]string{"a", "b"}))
	assert.True(t, pg.SupportsReturning())
	assert.Equal(t, `"col"`, pg.Quote("col"))
	assert.Equal(t, "'o''clock'", pg.QuoteValue("o'clock"))
	assert.Equal(t, "NULL", pg.QuoteValue(nil))
	assert.Equal(t, "'42'", pg.QuoteValue(42))
	size := 10
	sql := pg.buildCreateTableSQL(&TableDefinition{Name: "t", Columns: []ColumnDefinition{
		{Name: "id", DataType: "INTEGER", PrimaryKey: true, NotNull: true},
		{Name: "name", DataType: "VARCHAR", Size: &size},
	}, Constraints: []ConstraintDefinition{{Type: "UNIQUE", Name: "uq_name", Columns: []string{"name"}}}})
	assert.Contains(t, sql, `CREATE TABLE "t"`)
	assert.Contains(t, sql, "PRIMARY KEY")
	assert.Contains(t, sql, "VARCHAR(10)")
	// FK constraint with nil ref guards? buildConstraintSQL derefs ReferenceTable; supply it.
	fk := new("users")
	sql = pg.buildCreateTableSQL(&TableDefinition{Name: "t2", Columns: []ColumnDefinition{{Name: "uid", DataType: "INTEGER"}},
		Constraints: []ConstraintDefinition{{Type: "FOREIGN_KEY", Name: "fk_uid", Columns: []string{"uid"}, ReferenceTable: fk, ReferenceColumns: []string{"id"}}}})
	assert.Contains(t, sql, "FOREIGN KEY")
	assert.Equal(t, "", pg.buildConstraintSQL(ConstraintDefinition{Type: "CHECK"}))

	my := NewMySQLDatabase(DatabaseConfig{Type: MySQL, Host: "h", Port: "3306", Database: "d", Username: "u", Password: "p", Options: map[string]string{"timeout": "5s"}})
	assert.Equal(t, MySQL, my.GetType())
	assert.Equal(t, "`col`", my.Quote("col"))
	assert.Equal(t, "'x'", my.QuoteValue("x"))
	q, vals = my.BuildInsert("t", map[string]interface{}{"a": 1})
	assert.Equal(t, "", q)
	assert.Nil(t, vals)
	q, vals = my.BuildUpdate("t", map[string]interface{}{"a": 1}, "id = ?", []interface{}{1})
	assert.Equal(t, "", q)
	assert.Nil(t, vals)
	assert.Contains(t, my.BuildSelect("t", []string{"id"}, "id = ?", "id", 3), "LIMIT 3")
	assert.Equal(t, "LIMIT 2, 5", my.GetLimitClause(5, 2))
	assert.Equal(t, "LIMIT 5", my.GetLimitClause(5, 0))
	assert.Equal(t, "", my.GetLimitClause(0, 2))
	assert.False(t, my.SupportsReturning())
	assert.Contains(t, my.buildDSN(), "u:p@tcp(h:3306)/d")
	assert.Contains(t, my.buildDSN(), "timeout=5s")
	assert.Contains(t, pg.buildDSN(), "host=h port=5432 user=u")
}

func TestWave3SchemaConverterTypes(t *testing.T) {
	// Oracle stub gives GetType() == Oracle for the default branch.
	conv := NewSchemaConverter(newUnimplementedDatabase(DatabaseConfig{Type: Oracle}))
	assert.Equal(t, "INTEGER", conv.convertDataType("integer"))
	assert.Equal(t, "VARCHAR", conv.convertDataType("character varying"))
	assert.Equal(t, "weird", conv.convertDataType("weird"))
	assert.Equal(t, "INTEGER", conv.convertXMLDataType("INTEGER")) // default branch returns xmlType
	pgConv := NewSchemaConverter(NewPostgreSQLDatabase(DatabaseConfig{Type: PostgreSQL}))
	assert.Equal(t, "DOUBLE PRECISION", pgConv.convertXMLDataType("DOUBLE"))
	assert.Equal(t, "INTEGER", pgConv.convertXMLDataType("INTEGER"))
	myConv := NewSchemaConverter(NewMySQLDatabase(DatabaseConfig{Type: MySQL}))
	assert.Equal(t, "INT", myConv.convertXMLDataType("INTEGER"))
	assert.Equal(t, "DOUBLE", myConv.convertXMLDataType("DOUBLE"))
}

func TestWave3SQLSafetyAndErrors(t *testing.T) {
	assert.True(t, IsSQLQuery("SELECT 1"))
	assert.True(t, IsSQLQuery("  insert into t values (1)"))
	assert.True(t, IsSQLQuery("WITH x AS (SELECT 1) SELECT * FROM x"))
	assert.False(t, IsSQLQuery("hello"))
	assert.False(t, IsSQLQuery(""))
	assert.False(t, IsSQLQuery("SELECTX"))
	assert.NoError(t, CheckStackedQuery("SELECT 1"))
	assert.NoError(t, CheckStackedQuery("SELECT 1;"))
	assert.NoError(t, CheckStackedQuery("SELECT ';'"))
	assert.NoError(t, CheckStackedQuery("SELECT 1 -- comment ; still comment\n"))
	assert.NoError(t, CheckStackedQuery("SELECT 1 /* ; */"))
	assert.Error(t, CheckStackedQuery("SELECT 1; DROP TABLE t"))
	assert.Error(t, CheckStackedQuery("SELECT 1; -- c\n SELECT 2"))
	// Direct checkStackedQuery with MySQL escapes: \' hides ;.
	assert.NoError(t, checkStackedQuery(`SELECT 'a\'; still string'`, true))
	assert.Error(t, checkStackedQuery(`SELECT 'a\'; DROP`, false))
	assert.NoError(t, checkStackedQuery("", true))
	assert.False(t, IsConnectionError(nil))
	assert.True(t, IsConnectionError(sql.ErrConnDone))
	assert.True(t, IsConnectionError(context.DeadlineExceeded))
	assert.True(t, IsConnectionError(errors.New("dial tcp: connection refused")))
	assert.True(t, IsConnectionError(errors.New("database is closed")))
	assert.False(t, IsConnectionError(errors.New("syntax error")))
	assert.Equal(t, "", Env("WHATEVER_MISSING"))
	_ = sql.ErrTxDone
}

func TestWave3QueryBuilderSelect(t *testing.T) {
	setDriver(t, "postgres")
	db, _, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	qb, err := NewQueryBuilder(db)
	require.NoError(t, err)
	assert.NotNil(t, qb.DB())
	assert.Equal(t, "SELECT * FROM t WHERE id = $1", qb.Rebind("SELECT * FROM t WHERE id = ?")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t WHERE id = $1", qb.Rebind("SELECT * FROM t WHERE id = $1")) // already converted // sql-ok: testing dollar-placeholder conversion
	q, args, err := qb.NewSelect("id", "name").From("users").Where("id = ?", 1).Where("valid = ?", 1).OrderBy("id").Limit(5).Offset(2).ToSQL()
	require.NoError(t, err)
	assert.Contains(t, q, "SELECT id, name FROM users")
	assert.Contains(t, q, "WHERE id = $1 AND valid = $2") // sql-ok: testing dollar-placeholder conversion
	assert.Contains(t, q, "LIMIT $3")
	assert.Equal(t, []interface{}{1, 1, 5, 2}, args)
	q, args, err = qb.NewSelect().From("t").LeftJoin("o ON o.id = t.id").ToSQL()
	require.NoError(t, err)
	assert.Contains(t, q, "SELECT * FROM t LEFT JOIN o ON o.id = t.id")
	assert.Empty(t, args)
	_, _, err = qb.NewSelect().Where("x = ?", 1).ToSQL()
	require.ErrorContains(t, err, "table not specified")
	// In() expands slice placeholders.
	q, args, err = qb.In("SELECT * FROM t WHERE id IN (?)", []interface{}{1, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, "SELECT * FROM t WHERE id IN ($1, $2, $3)", q) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{1, 2, 3}, args)
}

func TestWave3CollectRows(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectQuery("SELECT name FROM t").WillReturnRows(sqlmock.NewRows([]string{"name"}).AddRow("a").AddRow("b"))
	// sql-converted: sqlmock probe, no placeholders
	rows, err := db.Query("SELECT name FROM t")
	require.NoError(t, err)
	names, err := CollectStrings(rows)
	require.NoError(t, err)
	assert.Equal(t, []string{"a", "b"}, names)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave3GetAdapterCached(t *testing.T) {
	a1 := GetAdapter()
	a2 := GetAdapter()
	assert.Same(t, a1, a2)
	assert.NotNil(t, a1)
}
