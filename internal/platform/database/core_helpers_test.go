package database

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- Adapter dialect expressions ---

func TestAdapterDialectExpressions(t *testing.T) {
	pg := &PostgreSQLAdapter{}
	assert.Equal(t, "name ILIKE $1", pg.CaseInsensitiveLike("name", "$1"))
	assert.Equal(t, "created_at::date", pg.TypeCast("created_at", "date"))
	assert.Equal(t, "NOW() + INTERVAL '5 minute'", pg.IntervalAdd("NOW()", 5, "MINUTE"))
	assert.Equal(t, "NOW() + INTERVAL '2 hour'", pg.IntervalAdd("NOW()", 2, "HOUR"))

	my := &MySQLAdapter{}
	assert.Equal(t, "LOWER(name) LIKE LOWER($1)", my.CaseInsensitiveLike("name", "$1"))
	assert.Equal(t, "CAST(created_at AS DATE)", my.TypeCast("created_at", "DATE"))
	assert.Equal(t, "CAST(x AS CHAR)", my.TypeCast("x", "text"))
	assert.Equal(t, "CAST(x AS CHAR)", my.TypeCast("x", "varchar"))
	assert.Equal(t, "CAST(x AS SIGNED)", my.TypeCast("x", "integer"))
	assert.Equal(t, "CAST(x AS SIGNED)", my.TypeCast("x", "int"))
	assert.Equal(t, "CAST(x AS DATETIME)", my.TypeCast("x", "timestamp"))
	assert.Equal(t, "CAST(x AS DECIMAL(10,2))", my.TypeCast("x", "DECIMAL(10,2)"), "unmapped types pass through verbatim")
	assert.Equal(t, "DATE_ADD(NOW(), INTERVAL 5 MINUTE)", my.IntervalAdd("NOW()", 5, "minute"))
}

func TestConvertQuestionMarksToDollarNeverDoubles(t *testing.T) {
	assert.Equal(t, "SELECT * FROM t WHERE a = $1 AND b = $2", convertQuestionMarksToDollar("SELECT * FROM t WHERE a = ? AND b = ?")) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t WHERE a = $1", convertQuestionMarksToDollar("SELECT * FROM t WHERE a = $1"), "already-converted SQL passes through") // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT price$ FROM t WHERE a = ?", convertQuestionMarksToDollar("SELECT price$ FROM t WHERE a = ?"),
		"any $ in the query freezes conversion rather than risking a doubled placeholder")
	assert.Equal(t, "SELECT 1", convertQuestionMarksToDollar("SELECT 1"))
}

func TestPrepareQueryForMySQLPlaceholderExpansion(t *testing.T) {
	q, args := prepareQueryForMySQL("SELECT * FROM t WHERE a = $2 AND b = $1 AND c = $1", []interface{}{"first", "second"}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, "SELECT * FROM t WHERE a = ? AND b = ? AND c = ?", q)
	assert.Equal(t, []interface{}{"second", "first", "first"}, args, "repeated and out-of-order $N expand in textual order")

	// Pre-converted ? queries pass args through, RETURNING stripped.
	q, args = prepareQueryForMySQL("INSERT INTO t (a) VALUES (?) RETURNING id", []interface{}{7})
	assert.Equal(t, "INSERT INTO t (a) VALUES (?)", q)
	assert.Equal(t, []interface{}{7}, args)

	// Out-of-range index falls back to the original args instead of panicking.
	_, args = prepareQueryForMySQL("SELECT * FROM t WHERE a = $9", []interface{}{"only"}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{"only"}, args)

	// Identifiers containing RETURNING are not clause markers.
	assert.Equal(t, "SELECT returning_value FROM t", removeReturningClause("SELECT returning_value FROM t"))
	assert.Equal(t, "INSERT INTO t (a) VALUES (?)", removeReturningClause("INSERT INTO t (a) VALUES (?) RETURNING id, name"))
}

func TestConvertQueryMySQLDialectRewrites(t *testing.T) {
	// TEST_DB_DRIVER takes precedence over DB_DRIVER (dbconfig.Driver), so
	// both must be pinned for the test to be environment-independent.
	t.Setenv("TEST_DB_DRIVER", "mysql")
	t.Setenv("DB_DRIVER", "mysql")
	assert.Equal(t, "SELECT * FROM t WHERE name LIKE ?", ConvertQuery("SELECT * FROM t WHERE name ILIKE ?"))
	assert.Equal(t, "SELECT created_at FROM t", ConvertQuery("SELECT created_at::timestamp FROM t"))
	t.Setenv("TEST_DB_DRIVER", "postgres")
	t.Setenv("DB_DRIVER", "postgres")
	assert.Contains(t, ConvertQuery("SELECT created_at::timestamp FROM t WHERE id = ?"), "::timestamp", "postgres keeps its cast syntax")
	assert.Contains(t, ConvertQuery("SELECT * FROM t WHERE name ILIKE ?"), "ILIKE")
	assert.Contains(t, ConvertQuery("SELECT * FROM t WHERE name ILIKE ?"), "$1", "postgres converts ? to $N") // sql-ok: testing dollar-placeholder conversion
}

// --- Driver builders / DDL generation ---

func TestDriverQuoteValueAndLimitClauses(t *testing.T) {
	pg := NewPostgreSQLDatabase(DatabaseConfig{})
	assert.Equal(t, `"id"`, pg.Quote("id"))
	assert.Equal(t, `'o''clock'`, pg.QuoteValue("o'clock"))
	assert.Equal(t, "NULL", pg.QuoteValue(nil))
	assert.Equal(t, "'42'", pg.QuoteValue(42))
	assert.Equal(t, "LIMIT 5 OFFSET 10", pg.GetLimitClause(5, 10))
	assert.Equal(t, "OFFSET 10", pg.GetLimitClause(0, 10))
	assert.Equal(t, "", pg.GetLimitClause(0, 0))
	assert.True(t, pg.SupportsReturning())

	my := NewMySQLDatabase(DatabaseConfig{})
	assert.Equal(t, "`id`", my.Quote("id"))
	assert.Equal(t, `'o''clock'`, my.QuoteValue("o'clock"))
	assert.Equal(t, "NULL", my.QuoteValue(nil))
	assert.Equal(t, "LIMIT 10, 5", my.GetLimitClause(5, 10), "MySQL LIMIT is offset,count")
	assert.Equal(t, "LIMIT 5", my.GetLimitClause(5, 0))
	assert.Equal(t, "", my.GetLimitClause(0, 0))
	assert.False(t, my.SupportsReturning())

	// Unconnected drivers fail fast instead of hanging.
	assert.Error(t, pg.Ping())
	assert.Error(t, my.Ping())
	assert.NoError(t, pg.Close())
	assert.NoError(t, my.Close())
	assert.Equal(t, PostgreSQL, pg.GetType())
	assert.Equal(t, MySQL, my.GetType())
}

func TestPostgreSQLBuildInsertAndUpdatePlaceholders(t *testing.T) {
	pg := NewPostgreSQLDatabase(DatabaseConfig{})
	q, args := pg.BuildInsert("t", map[string]interface{}{"a": 1, "b": "x"})
	require.Len(t, args, 2)
	assert.Contains(t, q, `INSERT INTO "t"`)
	assert.Contains(t, q, `VALUES ($1, $2)`)
	// Map iteration order is unspecified: pin the invariant that the
	// placeholder numbering matches the column order and each column
	// binds exactly one arg.
	cols, phs := insertParts(t, q)
	require.Len(t, cols, 2)
	require.Len(t, phs, 2)
	require.Equal(t, "$1", phs[0])
	require.Equal(t, "$2", phs[1])
	bound := map[string]interface{}{cols[0]: args[0], cols[1]: args[1]}
	assert.Equal(t, map[string]interface{}{`"a"`: 1, `"b"`: "x"}, bound)

	q, args = pg.BuildUpdate("t", map[string]interface{}{"a": 1}, "id = $2", []interface{}{9}) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, `UPDATE "t" SET "a" = $1 WHERE id = $2`, q) // sql-ok: testing dollar-placeholder conversion
	assert.Equal(t, []interface{}{1, 9}, args, "SET args precede WHERE args")
}

// insertParts splits the exact shape BuildInsert emits —
// INSERT INTO "t" ("a", "b") VALUES ($1, $2) — into its column and // sql-ok: testing dollar-placeholder conversion
// placeholder lists.
func insertParts(t *testing.T, q string) ([]string, []string) {
	t.Helper()
	valsIdx := strings.Index(q, "VALUES (")
	require.GreaterOrEqual(t, valsIdx, 0, q)
	colsPart := q[:valsIdx]
	open := strings.Index(colsPart, "(")
	require.GreaterOrEqual(t, open, 0, q)
	cols := strings.Split(colsPart[open+1:len(colsPart)-2], ", ")
	phs := strings.Split(q[valsIdx+len("VALUES ("):len(q)-1], ", ")
	return cols, phs
}

func TestPostgreSQLCreateTableSQL(t *testing.T) {
	pg := NewPostgreSQLDatabase(DatabaseConfig{})
	def := &TableDefinition{
		Name: "article",
		Columns: []ColumnDefinition{
			{Name: "id", DataType: "INTEGER", PrimaryKey: true, NotNull: true},
			{Name: "title", DataType: "VARCHAR", Size: new(255), NotNull: true},
			{Name: "amount", DataType: "DECIMAL", Precision: new(10), Scale: new(2)},
		},
		Constraints: []ConstraintDefinition{
			{Name: "fk_ticket", Type: "FOREIGN_KEY", Columns: []string{"ticket_id"}, ReferenceTable: new("ticket"), ReferenceColumns: []string{"id"}, OnDelete: new("CASCADE")},
			{Name: "uq_title", Type: "UNIQUE", Columns: []string{"title"}},
			{Name: "mystery", Type: "CHECK", Columns: []string{"amount"}},
		},
	}
	sqlText := pg.buildCreateTableSQL(def)
	assert.Contains(t, sqlText, `CREATE TABLE "article"`)
	assert.Contains(t, sqlText, `"title" VARCHAR(255) NOT NULL`)
	assert.Contains(t, sqlText, `"amount" DECIMAL(10,2)`)
	assert.Contains(t, sqlText, `PRIMARY KEY ("id")`)
	assert.Contains(t, sqlText, `CONSTRAINT "fk_ticket" FOREIGN KEY (ticket_id) REFERENCES ticket (id) ON DELETE CASCADE`)
	assert.Contains(t, sqlText, `CONSTRAINT "uq_title" UNIQUE (title)`)
	assert.NotContains(t, sqlText, "mystery", "unknown constraint types emit nothing rather than invalid SQL")
}

func TestPostgreSQLBuildDSN(t *testing.T) {
	pg := NewPostgreSQLDatabase(DatabaseConfig{
		Host: "db", Port: "5433", Username: "u", Password: "p", Database: "d", SSLMode: "require",
		Options: map[string]string{"connect_timeout": "5"},
	})
	assert.Equal(t, "host=db port=5433 user=u password=p dbname=d sslmode=require connect_timeout=5", pg.buildDSN())

	my := NewMySQLDatabase(DatabaseConfig{
		Host: "db", Port: "3307", Username: "u", Password: "p", Database: "d",
		Options: map[string]string{"charset": "utf8mb4"},
	})
	assert.Contains(t, my.buildDSN(), "u:p@tcp(db:3307)/d")
	assert.Contains(t, my.buildDSN(), "parseTime=true")
	assert.Contains(t, my.buildDSN(), "charset=utf8mb4")
}

// --- Factory / schema conversion ---

func TestFactorySupportedTypesIsACopy(t *testing.T) {
	f := NewDatabaseFactory()
	types := f.GetSupportedTypes()
	assert.Equal(t, []DatabaseType{PostgreSQL, MySQL}, types)
	types[0] = DatabaseType("hacked")
	assert.Equal(t, PostgreSQL, f.GetSupportedTypes()[0], "mutating the returned slice must not corrupt the factory")
	assert.Empty(t, GetDatabaseFeatures(DatabaseType("db2")))
}

func TestSchemaConverterTypeMappings(t *testing.T) {
	pg := NewSchemaConverter(NewPostgreSQLDatabase(DatabaseConfig{}))
	assert.Equal(t, "VARCHAR", pg.convertDataType("character varying"))
	assert.Equal(t, "INTEGER", pg.convertDataType("serial"))
	assert.Equal(t, "weird_type", pg.convertDataType("weird_type"), "unmapped DB types pass through verbatim")
	assert.Equal(t, "DOUBLE PRECISION", pg.convertXMLDataType("DOUBLE"))
	assert.Equal(t, "INTEGER", pg.convertXMLDataType("INTEGER"))
	assert.Equal(t, "custom", pg.convertXMLDataType("custom"))

	my := NewSchemaConverter(NewMySQLDatabase(DatabaseConfig{}))
	assert.Equal(t, "INT", my.convertXMLDataType("INTEGER"), "MySQL maps INTEGER to INT")
	assert.Equal(t, "DOUBLE", my.convertXMLDataType("DOUBLE"))

	// Import failures surface, not silently succeed.
	require.Error(t, pg.ImportFromXML("/definitely/not/a/schema.xml"))
	bad := os.TempDir() + "/goatflow-bad-schema-test.xml"
	require.NoError(t, os.WriteFile(bad, []byte("<database><unclosed>"), 0o644))
	defer os.Remove(bad)
	require.Error(t, pg.ImportFromXML(bad))
}

func TestSchemaConverterTableDefinitionMapping(t *testing.T) {
	pg := NewSchemaConverter(NewPostgreSQLDatabase(DatabaseConfig{}))
	def := pg.convertXMLToTableDefinition(XMLTable{
		Name: "thing",
		Columns: []XMLColumn{
			{Name: "id", Type: "INTEGER", PrimaryKey: true, AutoIncrement: true},
			{Name: "label", Type: "VARCHAR", Size: new(100), Required: true},
		},
		Indexes:     []XMLIndex{{Name: "idx_label", Unique: true, Columns: []XMLIndexColumn{{Name: "label"}}}},
		ForeignKeys: []XMLForeignKey{{Name: "fk", Local: "id", Foreign: "id", ForeignTable: "parent"}},
	})
	require.Len(t, def.Columns, 2)
	assert.True(t, def.Columns[0].PrimaryKey)
	assert.True(t, def.Columns[0].AutoIncrement)
	assert.Equal(t, "VARCHAR", def.Columns[1].DataType)
	require.NotNil(t, def.Columns[1].Size)
	assert.Equal(t, 100, *def.Columns[1].Size)
	require.Len(t, def.Indexes, 1)
	assert.True(t, def.Indexes[0].Unique)
	require.Len(t, def.Constraints, 1)
	assert.Equal(t, "FOREIGN_KEY", def.Constraints[0].Type)
	assert.Equal(t, "parent", *def.Constraints[0].ReferenceTable)
}

// --- Migration helpers ---

func TestBuildDatabaseURL(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	t.Setenv("DB_DRIVER", "mysql")
	t.Setenv("DB_MYSQL_HOST", "mariadb-test")
	t.Setenv("DB_MYSQL_PORT", "3307")
	t.Setenv("DB_MYSQL_USER", "u1")
	t.Setenv("DB_MYSQL_PASSWORD", "p1")
	t.Setenv("DB_MYSQL_NAME", "db1")
	url, err := buildDatabaseURL("mysql")
	require.NoError(t, err)
	assert.Equal(t, "mysql://u1:p1@tcp(mariadb-test:3307)/db1?multiStatements=true", url)

	t.Setenv("TEST_DB_DRIVER", "postgres")
	t.Setenv("DB_DRIVER", "postgres")
	t.Setenv("DB_PGSQL_HOST", "pg-test")
	t.Setenv("DB_PGSQL_PORT", "5433")
	t.Setenv("DB_PGSQL_USER", "u2")
	t.Setenv("DB_PGSQL_PASSWORD", "p2")
	t.Setenv("DB_PGSQL_NAME", "db2")
	t.Setenv("DB_PGSQL_SSLMODE", "require")
	url, err = buildDatabaseURL("postgres")
	require.NoError(t, err)
	assert.Equal(t, "postgres://u2:p2@pg-test:5433/db2?sslmode=require", url)

	_, err = buildDatabaseURL("sqlite")
	assert.ErrorContains(t, err, "unsupported database driver")
}

func TestFirstNonEmptyAndFindMigrateBinary(t *testing.T) {
	assert.Equal(t, "b", firstNonEmpty("", "b", "c"))
	assert.Equal(t, "", firstNonEmpty("", ""))
	assert.Equal(t, "a", firstNonEmpty("a"))
	// With an empty PATH, only a fixed-location candidate can be found;
	// otherwise no binary is reported.
	t.Setenv("PATH", t.TempDir())
	for _, candidate := range []string{"./migrate", "/app/migrate", "/usr/local/bin/migrate"} {
		if _, err := os.Stat(candidate); err == nil {
			assert.Equal(t, candidate, findMigrateBinary())
			return
		}
	}
	assert.Empty(t, findMigrateBinary())
}

func TestTicketTypeColumnHelpers(t *testing.T) {
	assert.Equal(t, "type_id", TicketTypeColumn())
	assert.Equal(t, "type_id", QualifiedTicketTypeColumn(""))
	assert.Equal(t, "t.type_id", QualifiedTicketTypeColumn("t"))
}

func TestUnimplementedDatabaseRefusesEverything(t *testing.T) {
	f := NewDatabaseFactory()
	stub, err := f.Create(DatabaseConfig{Type: Oracle, Host: "h", Port: "1", Database: "d", Username: "u"})
	require.NoError(t, err)
	err = stub.Connect()
	require.ErrorIs(t, err, ErrDatabaseNotImplemented)
	_, err = stub.Query(context.Background(), "SELECT 1")
	assert.ErrorIs(t, err, ErrDatabaseNotImplemented)
	assert.ErrorIs(t, stub.Ping(), ErrDatabaseNotImplemented)
	assert.NoError(t, stub.Close(), "Close on a never-connected stub is a no-op")
	assert.Empty(t, stub.Quote("x"))
	assert.False(t, stub.IsHealthy())
}
