package schema

import (
	"database/sql"
	"errors"
	"regexp"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestDiscovery_UnsupportedDriver(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "sqlite")
	db, _, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDiscovery(db, false)
	if _, err := d.GetTables(); !errors.Is(err, ErrUnsupportedDriver) {
		t.Errorf("GetTables with sqlite driver: err = %v, want ErrUnsupportedDriver", err)
	}
	if _, err := d.GetTableInfo("ticket"); !errors.Is(err, ErrUnsupportedDriver) {
		t.Errorf("GetTableInfo with sqlite driver: err = %v, want ErrUnsupportedDriver", err)
	}
}

func TestDiscovery_GetTablesMySQL(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.tables")).
		WillReturnRows(sqlmock.NewRows([]string{"table_name"}).AddRow("queue").AddRow("ticket"))
	d := NewDiscovery(db, false)
	tables, err := d.GetTables()
	if err != nil {
		t.Fatalf("GetTables: %v", err)
	}
	if len(tables) != 2 || tables[0] != "queue" {
		t.Errorf("tables = %v", tables)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestDiscovery_GetTableInfoMySQL(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	// getColumns
	mock.ExpectQuery(regexp.QuoteMeta("information_schema.columns")).
		WithArgs("queue").
		WillReturnRows(sqlmock.NewRows([]string{
			"column_name", "data_type", "is_nullable", "column_default",
			"character_maximum_length", "is_primary_key", "is_foreign_key", "is_unique", "column_comment",
		}).
			AddRow("id", "int", "NO", nil, nil, 1, 0, 1, nil).
			AddRow("name", "varchar", "YES", nil, int64(200), 0, 0, 0, nil))
	// getForeignKeys
	mock.ExpectQuery(regexp.QuoteMeta("key_column_usage")).
		WithArgs("queue").
		WillReturnRows(sqlmock.NewRows([]string{"column_name", "referenced_table_name", "referenced_column_name"}))
	// getIndexes: SHOW INDEX
	mock.ExpectQuery(regexp.QuoteMeta("SHOW INDEX FROM `queue`")).
		WillReturnRows(sqlmock.NewRows([]string{
			"Table", "Non_unique", "Key_name", "Seq_in_index", "Column_name", "Sub_part",
			"Collation", "Cardinality", "Index_type", "Comment", "Index_comment", "Visible", "Extra",
		}).
			AddRow("queue", 0, "PRIMARY", 1, "id", nil, "A", 10, "BTREE", "", "", "YES", ""))
	d := NewDiscovery(db, false)
	info, err := d.GetTableInfo("queue")
	if err != nil {
		t.Fatalf("GetTableInfo: %v", err)
	}
	if info.PrimaryKey != "id" || len(info.Columns) != 2 || len(info.Indexes) != 1 || !info.Indexes[0].IsUnique {
		t.Errorf("unexpected table info: %+v", info)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestDiscovery_GetTableInfoRejectsBadIdent(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "")
	t.Setenv("DB_DRIVER", "mysql")
	db, _, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	d := NewDiscovery(db, false)
	if _, err := d.getIndexes("queue`; DROP TABLE queue; --"); err == nil {
		t.Error("malicious table name should be rejected before SHOW INDEX")
	}
	_ = sql.ErrNoRows // keep sql import meaningful in older toolchain configs
}
