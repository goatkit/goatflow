package schema

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave2Helpers(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "sqlite")

	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"pg_catalog", true}, {"sql_thing", true}, {"information_schema", true},
		{"tmp_x", true}, {"temp_x", true}, {"audit_log", true}, {"foo_backup", true},
		{"foo_old", true}, {"foo_temp", true}, {"schema_migrations", true},
		{"ticket", false}, {"queue", false}, {"logbook", false},
	} {
		assert.Equal(t, tc.want, ShouldSkipTable(tc.in), tc.in)
	}

	for _, tc := range []struct{ in, want string }{
		{"bigint", "integer"}, {"int", "integer"}, {"numeric(10,2)", "decimal"},
		{"decimal", "decimal"}, {"bool", "boolean"}, {"timestamp without time zone", "datetime"},
		{"date", "datetime"}, {"time", "time"}, {"text", "text"}, {"json", "json"},
		{"uuid", "uuid"}, {"varchar", "string"}, {"character varying", "string"}, {"blob", "string"},
	} {
		assert.Equal(t, tc.want, mapDataType(tc.in), tc.in)
	}

	assert.Equal(t, "Ticket Management", formatDisplayName("ticket"))
	assert.Equal(t, "Customer User Management", formatDisplayName("customer_user"))
	assert.Equal(t, "User", formatLabel("user_id"))
	assert.Equal(t, "API URL", formatLabel("api_url"))
	assert.Equal(t, "Create", formatLabel("create_by"))
	assert.Equal(t, "Login", formatLabel("login"))
	assert.False(t, shouldShowInList("password_hash", "varchar"))
	assert.False(t, shouldShowInList("body", "text"))
	assert.False(t, shouldShowInList("anything", "text"))
	assert.True(t, shouldShowInList("title", "varchar"))
	assert.False(t, shouldShowInForm("create_time"))
	assert.False(t, shouldShowInForm("id"))
	assert.True(t, shouldShowInForm("title"))
	assert.True(t, isTextType("varchar"))
	assert.True(t, isTextType("text"))
	assert.False(t, isTextType("integer"))

	assert.True(t, validIdent("ticket_1"))
	assert.False(t, validIdent("ticket; DROP"))
	assert.False(t, validIdent("1ticket"))
	assert.False(t, validIdent(""))

	fks := []ForeignKeyInfo{{Column: "queue_id", ReferencedTable: "queue", ReferencedColumn: "id"}}
	assert.Equal(t, "queue", findForeignKey(fks, "queue_id").ReferencedTable)
	assert.Nil(t, findForeignKey(fks, "nope"))
	assert.Equal(t, "name", guessDisplayColumn("anything"))
}

func TestWave2GenerateFieldsAndComputedAndFilters(t *testing.T) {
	d := &Discovery{}
	info := &TableInfo{
		Name: "customer_user", HasValidID: true,
		Columns: []ColumnInfo{
			{Name: "id", DataType: "bigint", IsPrimaryKey: true},
			{Name: "first_name", DataType: "varchar", MaxLength: sql.NullInt64{Int64: 100, Valid: true}},
			{Name: "last_name", DataType: "varchar"},
			{Name: "queue_id", DataType: "bigint", IsForeignKey: true},
			{Name: "create_time", DataType: "timestamp"},
			{Name: "secret", DataType: "varchar"},
			{Name: "valid_id", DataType: "smallint"},
		},
		ForeignKeys: []ForeignKeyInfo{{Column: "queue_id", ReferencedTable: "queue", ReferencedColumn: "id"}},
	}
	fields := d.generateFields(info)
	require.Len(t, fields, 7)
	byName := map[string]Field{}
	for _, f := range fields {
		byName[f.Name] = f
	}
	assert.True(t, byName["id"].PrimaryKey)
	assert.False(t, byName["id"].ShowInForm)
	assert.Equal(t, "select", byName["queue_id"].Type)
	assert.Equal(t, "queue", byName["queue_id"].LookupTable)
	assert.Equal(t, "name", byName["queue_id"].LookupDisplay)
	assert.Equal(t, 100, byName["first_name"].MaxLength)
	assert.True(t, byName["first_name"].Searchable)
	assert.Equal(t, "relative", byName["create_time"].Format)
	assert.False(t, byName["secret"].ShowInList)

	computed := d.generateComputedFields(info)
	require.Len(t, computed, 2)
	assert.Equal(t, "full_name", computed[0].Name)
	assert.Equal(t, "status_badge", computed[1].Name)
	assert.Empty(t, d.generateComputedFields(&TableInfo{}))

	filters := d.generateFilters(info)
	assert.Len(t, filters, 3) // valid_id + queue_id FK + create_time range
	assert.Equal(t, "valid_id", filters[0].Field)
	assert.Equal(t, "date_range", filters[2].Type)

	// FK columns ending in _by are skipped as filters.
	info2 := &TableInfo{ForeignKeys: []ForeignKeyInfo{
		{Column: "create_by", ReferencedTable: "users", ReferencedColumn: "id"},
		{Column: "group_id", ReferencedTable: "groups", ReferencedColumn: "id"},
	}}
	assert.Len(t, d.generateFilters(info2), 1)
}

func TestWave2GetColumnsMySQL(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.columns")).WithArgs("queue").
		WillReturnRows(sqlmock.NewRows([]string{"c", "t", "n", "d", "l", "p", "f", "u", "cm"}).
			AddRow("id", "bigint", "NO", nil, nil, 1, 0, 0, nil).
			AddRow("name", "varchar", "YES", "x", 100, 0, 0, 1, nil))
	d := NewDiscovery(db, false)
	cols, err := d.getColumns("queue")
	require.NoError(t, err)
	require.Len(t, cols, 2)
	assert.True(t, cols[0].IsPrimaryKey)
	assert.False(t, cols[0].IsNullable)
	assert.True(t, cols[1].IsUnique)
	assert.Equal(t, int64(100), cols[1].MaxLength.Int64)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2GetColumnsPostgresAndForeignKeysAndIndexes(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "postgres")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	// getColumns (PG): args = table name (single ? in query text; mock matches any)
	mock.ExpectQuery(regexp.QuoteMeta("c.column_name")).
		WillReturnRows(sqlmock.NewRows([]string{"n", "t", "nullable", "d", "l", "pk", "fk", "u", "cm"}).
			AddRow("id", "bigint", "NO", nil, nil, true, false, false, nil))
	// getForeignKeys
	mock.ExpectQuery(regexp.QuoteMeta("table_constraints")).
		WillReturnRows(sqlmock.NewRows([]string{"c", "rt", "rc"}).AddRow("queue_id", "queue", "id"))
	// getIndexes
	mock.ExpectQuery(regexp.QuoteMeta("pg_indexes")).
		WillReturnRows(sqlmock.NewRows([]string{"name", "def", "uniq"}).AddRow("idx_name", "CREATE UNIQUE INDEX idx_name ON ticket (name)", true))

	d := NewDiscovery(db, false)
	info, err := d.GetTableInfo("ticket")
	require.NoError(t, err)
	require.Len(t, info.Columns, 1)
	assert.True(t, info.Columns[0].IsPrimaryKey)
	assert.Equal(t, "id", info.PrimaryKey)
	require.Len(t, info.ForeignKeys, 1)
	require.Len(t, info.Indexes, 1)
	assert.True(t, info.Indexes[0].IsUnique)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2GetForeignKeysMySQLAndInvalidIndexName(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("key_column_usage")).
		WillReturnRows(sqlmock.NewRows([]string{"c", "rt", "rc"}).AddRow("queue_id", "queue", "id"))
	d := NewDiscovery(db, false)
	fks, err := d.getForeignKeys("ticket")
	require.NoError(t, err)
	require.Len(t, fks, 1)
	assert.Equal(t, "queue", fks[0].ReferencedTable)

	_, err = d.getIndexes("bad;name")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid table name")
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2GetIndexesMySQLGroupsColumns(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("SHOW INDEX FROM")).WithArgs().
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Non_unique", "Key_name", "Seq_in_index", "Column_name", "Sub_part", "Collation", "Cardinality", "Index_type", "Comment", "Index_comment", "Visible", "Extra"}).
			AddRow("ticket", "0", "PRIMARY", "1", "id", nil, nil, "10", "BTREE", "", "", "YES", "").
			AddRow("ticket", "1", "idx_queue", "1", "queue_id", nil, nil, "5", "BTREE", "", "", "YES", "").
			AddRow("ticket", "1", "idx_queue", "2", "title", nil, nil, "5", "BTREE", "", "", "YES", ""))
	d := NewDiscovery(db, false)
	idx, err := d.getIndexes("ticket")
	require.NoError(t, err)
	require.Len(t, idx, 2)
	assert.Equal(t, "PRIMARY", idx[0].Name)
	assert.True(t, idx[0].IsUnique)
	assert.Equal(t, []string{"queue_id", "title"}, idx[1].Columns)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2GenerateModuleMySQL(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.columns")).
		WillReturnRows(sqlmock.NewRows([]string{"c", "t", "n", "d", "l", "p", "f", "u", "cm"}).
			AddRow("id", "bigint", "NO", nil, nil, 1, 0, 0, nil).
			AddRow("valid_id", "smallint", "NO", nil, nil, 0, 0, 0, nil).
			AddRow("deleted", "smallint", "NO", nil, nil, 0, 0, 0, nil))
	mock.ExpectQuery(regexp.QuoteMeta("key_column_usage")).
		WillReturnRows(sqlmock.NewRows([]string{"c", "rt", "rc"}))
	mock.ExpectQuery(regexp.QuoteMeta("SHOW INDEX FROM")).
		WillReturnRows(sqlmock.NewRows([]string{"Table", "Non_unique", "Key_name", "Seq_in_index", "Column_name", "Sub_part", "Collation", "Cardinality", "Index_type", "Comment", "Index_comment", "Visible", "Extra"}))
	d := NewDiscovery(db, false)
	mod, err := d.GenerateModule("thing")
	require.NoError(t, err)
	assert.Equal(t, "Thing Management", mod.Module.DisplayName)
	assert.True(t, mod.Features.SoftDelete)
	assert.Len(t, mod.Fields, 3)
	assert.Len(t, mod.Filters, 1)
	assert.NoError(t, mock.ExpectationsWereMet())
}

func TestWave2GetTablesPostgresAndQueryError(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "postgres")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.tables")).
		WillReturnRows(sqlmock.NewRows([]string{"table_name"}).AddRow("queue"))
	d := NewDiscovery(db, false)
	tables, err := d.GetTables()
	require.NoError(t, err)
	assert.Equal(t, []string{"queue"}, tables)

	mock.ExpectQuery(regexp.QuoteMeta("information_schema.tables")).WillReturnError(errors.New("boom"))
	_, err = d.GetTables()
	require.ErrorContains(t, err, "failed to query tables")
	assert.NoError(t, mock.ExpectationsWereMet())
}

var _ driver.Driver = nil // keep driver import used if sqlmock changes
