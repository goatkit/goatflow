package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2PostgresAdapterViaMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	a := &PostgreSQLAdapter{}

	mock.ExpectQuery("INSERT INTO t VALUES \\(\\?, \\?\\) RETURNING id").WithArgs("x", 1).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(42)))
	id, err := a.InsertWithReturning(db, "INSERT INTO t VALUES (?, ?) RETURNING id", "x", 1)
	require.NoError(t, err)
	assert.Equal(t, int64(42), id)

	mock.ExpectExec("UPDATE t SET v = \\$1").WithArgs(9).WillReturnResult(sqlmock.NewResult(0, 1)) // sql-ok: testing dollar-placeholder conversion
	_, err = a.Exec(db, "UPDATE t SET v = ?", 9)
	require.NoError(t, err)

	mock.ExpectQuery("SELECT \\* FROM t WHERE id = \\$1").WithArgs(3). // sql-ok: testing dollar-placeholder conversion
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
	rows, err := a.Query(db, "SELECT * FROM t WHERE id = ?", 3)
	require.NoError(t, err)
	assert.True(t, rows.Next())
	rows.Close()

	mock.ExpectQuery("SELECT \\* FROM t WHERE id = \\$1").WithArgs(3). // sql-ok: testing dollar-placeholder conversion
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(3))
	var got int
	require.NoError(t, a.QueryRow(db, "SELECT * FROM t WHERE id = ?", 3).Scan(&got))
	assert.Equal(t, 3, got)

	assert.Equal(t, "name ILIKE pattern", a.CaseInsensitiveLike("name", "pattern"))
	assert.Equal(t, "v::TEXT", a.TypeCast("v", "TEXT"))
	assert.Equal(t, "NOW() + INTERVAL '5 minute'", a.IntervalAdd("NOW()", 5, "minute"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2MySQLAdapterViaMock(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	a := &MySQLAdapter{}

	// $N with a repeat expands to positional ? args; RETURNING is stripped.
	mock.ExpectExec("INSERT INTO t \\(a, b, c\\) VALUES \\(\\?, \\?, \\?\\)").WithArgs("x", 7, 7).
		WillReturnResult(sqlmock.NewResult(11, 1))
	id, err := a.InsertWithReturning(db, "INSERT INTO t (a, b, c) VALUES ($1, $2, $2) RETURNING id", "x", 7) // sql-ok: testing dollar-placeholder conversion
	require.NoError(t, err)
	assert.Equal(t, int64(11), id)

	mock.ExpectExec("DELETE FROM t WHERE id = \\?").WithArgs(2).WillReturnResult(sqlmock.NewResult(0, 1))
	_, err = a.Exec(db, "DELETE FROM t WHERE id = ?", 2)
	require.NoError(t, err)

	mock.ExpectQuery("SELECT \\* FROM t WHERE id = \\?").WithArgs(2).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(2))
	rows, err := a.Query(db, "SELECT * FROM t WHERE id = ?", 2)
	require.NoError(t, err)
	assert.True(t, rows.Next())
	rows.Close()

	// Transactional variants.
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	mock.ExpectExec("UPDATE t SET v = \\?").WithArgs(1).WillReturnResult(sqlmock.NewResult(0, 1))
	_, err = a.ExecTx(tx, "UPDATE t SET v = ?", 1)
	require.NoError(t, err)
	mock.ExpectCommit()
	require.NoError(t, tx.Commit())

	assert.Equal(t, "LOWER(name) LIKE LOWER(pattern)", a.CaseInsensitiveLike("name", "pattern"))
	assert.Equal(t, "CAST(v AS CHAR)", a.TypeCast("v", "varchar"))
	assert.Equal(t, "CAST(v AS SIGNED)", a.TypeCast("v", "int"))
	assert.Equal(t, "CAST(v AS DATETIME)", a.TypeCast("v", "timestamp"))
	assert.Equal(t, "CAST(v AS OTHER)", a.TypeCast("v", "OTHER"))
	assert.Equal(t, "DATE_ADD(NOW(), INTERVAL 2 HOUR)", a.IntervalAdd("NOW()", 2, "hour"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2AdapterPureHelpersAndGetAdapter(t *testing.T) {
	assert.Equal(t, "SELECT * FROM t", removeReturningClause("SELECT * FROM t RETURNING id"))
	assert.Equal(t, "SELECT returning_value FROM t", removeReturningClause("SELECT returning_value FROM t"))
	assert.Equal(t, "SELECT * FROM t WHERE a = $1 AND b = $2", convertQuestionMarksToDollar("SELECT * FROM t WHERE a = ? AND b = ?")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t WHERE a = $1", convertQuestionMarksToDollar("SELECT * FROM t WHERE a = $1")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t", convertQuestionMarksToDollar("SELECT * FROM t"))

	// GetAdapter respects DB_DRIVER and can be reset.
	defer func() {
		adapterMu.Lock()
		dbAdapter = nil
		adapterMu.Unlock()
	}()
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "postgres")
	assert.IsType(t, &PostgreSQLAdapter{}, GetAdapter())
	adapterMu.Lock()
	dbAdapter = nil
	adapterMu.Unlock()
	t.Setenv("DB_DRIVER", "mysql")
	assert.IsType(t, &MySQLAdapter{}, GetAdapter())
	assert.Equal(t, "SELECT * FROM t WHERE a = ? AND b = ?", ConvertQuery("SELECT * FROM t WHERE a = ? AND b = ?"))
}

func TestWave2QueryBuilderSelect(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")

	qb, err := NewQueryBuilder(db)
	require.NoError(t, err)
	assert.NotNil(t, qb.DB())

	q, args, err := qb.NewSelect("id", "name").From("users").
		LeftJoin("groups g ON g.id = users.group_id").
		Where("id > ?", 10).Where("name LIKE ?", "a%").
		OrderBy("name").Limit(5).Offset(2).ToSQL()
	require.NoError(t, err)
	assert.Contains(t, q, "SELECT id, name FROM users")
	assert.Contains(t, q, "LEFT JOIN groups g ON g.id = users.group_id")
	assert.Contains(t, q, "WHERE id > ? AND name LIKE ?")
	assert.Contains(t, q, "ORDER BY name")
	assert.Contains(t, q, "LIMIT ?")
	assert.Contains(t, q, "OFFSET ?")
	assert.Equal(t, []interface{}{10, "a%", 5, 2}, args)

	_, _, err = qb.NewSelect("id").ToSQL()
	require.Error(t, err)

	// Rebind passes $N through, converts ? on MySQL (identity).
	assert.Equal(t, "SELECT * FROM t WHERE id = $1", qb.Rebind("SELECT * FROM t WHERE id = $1")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t WHERE id = ?", qb.Rebind("SELECT * FROM t WHERE id = ?")) // sql-ok: testing dollar-placeholder conversion

	// In expands a slice.
	q, args, err = qb.In("SELECT * FROM t WHERE id IN (?)", []int{1, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, "SELECT * FROM t WHERE id IN (?, ?, ?)", q)
	assert.Equal(t, []interface{}{1, 2, 3}, args)

	// Exec through sqlmock.
	mock.ExpectExec("UPDATE t SET v = \\?").WithArgs(1).WillReturnResult(sqlmock.NewResult(0, 1))
	_, err = qb.Exec("UPDATE t SET v = ?", 1)
	require.NoError(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2UnimplementedDatabase(t *testing.T) {
	factory := NewDatabaseFactory()
	db, err := factory.Create(DatabaseConfig{Type: DatabaseType("oracle"), Host: "localhost", Port: "1521", Database: "db", Username: "u"})
	require.NoError(t, err)
	require.ErrorIs(t, db.Connect(), ErrDatabaseNotImplemented)
	require.ErrorIs(t, db.Ping(), ErrDatabaseNotImplemented)
	_, qErr := db.Query(context.Background(), "SELECT 1")
	require.ErrorIs(t, qErr, ErrDatabaseNotImplemented)
	assert.Equal(t, DatabaseType("oracle"), db.GetType())
	assert.False(t, db.SupportsReturning())
	assert.Equal(t, sql.DBStats{}, db.Stats())
	assert.False(t, db.IsHealthy())
	assert.Empty(t, db.Quote("x"))
	assert.Empty(t, db.GetLimitClause(1, 2))
	_, err = db.Begin(context.Background())
	require.ErrorIs(t, err, ErrDatabaseNotImplemented)
	_, err = db.GetTableColumns(context.Background(), "t")
	require.ErrorIs(t, err, ErrDatabaseNotImplemented)
	require.NoError(t, db.Close())
}

func TestWave2SchemaConverterTypesAndErrors(t *testing.T) {
	sc := NewSchemaConverter(&unimplementedDatabase{config: DatabaseConfig{Type: MySQL}})
	assert.Equal(t, "VARCHAR", sc.convertDataType("varchar"))
	assert.Equal(t, "DOUBLE", sc.convertDataType("double precision"))
	assert.Equal(t, "weird", sc.convertDataType("weird"))
	assert.Equal(t, "INT", sc.convertXMLToMySQL("INTEGER"))
	assert.Equal(t, "DOUBLE", sc.convertXMLToMySQL("DOUBLE"))
	assert.Equal(t, "DOUBLE PRECISION", sc.convertXMLToPostgreSQL("DOUBLE"))
	assert.Equal(t, "weird", sc.convertXMLDataType("weird"))

	// ImportFromXML: missing file and malformed XML both error.
	require.Error(t, sc.ImportFromXML(filepath.Join(t.TempDir(), "nope.xml")))
	bad := filepath.Join(t.TempDir(), "bad.xml")
	require.NoError(t, os.WriteFile(bad, []byte("<database><unclosed"), 0o600))
	require.Error(t, sc.ImportFromXML(bad))

	// ExportToXML fails because the fake DB cannot describe tables.
	require.Error(t, sc.ExportToXML(filepath.Join(t.TempDir(), "out.xml")))

	// convertXMLToTableDefinition maps columns/indexes/foreign keys.
	def := sc.convertXMLToTableDefinition(XMLTable{Name: "t", Columns: []XMLColumn{{Name: "id", Type: "INTEGER", PrimaryKey: true}},
		Indexes:     []XMLIndex{{Name: "ix", Unique: true, Columns: []XMLIndexColumn{{Name: "id"}}}},
		ForeignKeys: []XMLForeignKey{{Name: "fk", Local: "id", Foreign: "id", ForeignTable: "p"}}})
	assert.Equal(t, "t", def.Name)
	require.Len(t, def.Columns, 1)
	assert.Equal(t, "INT", def.Columns[0].DataType)
	require.Len(t, def.Indexes, 1)
	require.Len(t, def.Constraints, 1)
}

func TestWave2RunMigrationsNilDB(t *testing.T) {
	_, err := RunMigrations(nil)
	require.ErrorContains(t, err, "nil")
}
