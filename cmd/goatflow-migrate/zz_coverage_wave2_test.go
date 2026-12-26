package main

import (
	"strings"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
)

func TestWave2ParseInsertValueForms(t *testing.T) {
	var rows [][]dumpValue
	err := parseInsert([]byte("INSERT INTO `t` (`id`,`name`,`data`,`flag`,`note`) VALUES (1, 'a\\nb', _binary 'xy', x'00ff', NULL), (2, 'it''s', 0x4142, 'yes', 'a\\%b');"), nil,
		func(columns []string, row []dumpValue) error {
			if len(columns) != 5 || columns[1] != "name" {
				t.Fatalf("columns=%v", columns)
			}
			rows = append(rows, row)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows=%d", len(rows))
	}
	if string(rows[0][0].data) != "1" || string(rows[0][1].data) != "a\nb" ||
		string(rows[0][2].data) != "xy" || rows[0][3].data[0] != 0 || rows[0][3].data[1] != 0xff ||
		!rows[0][4].null {
		t.Fatalf("row0=%+v", rows[0])
	}
	if string(rows[1][1].data) != "it's" || string(rows[1][2].data) != "AB" ||
		string(rows[1][4].data) != `a\%b` {
		t.Fatalf("row1=%+v", rows[1])
	}
	// CREATE TABLE columns used when INSERT names none.
	var gotCols []string
	err = parseInsert([]byte("INSERT INTO `t` VALUES (1, 'x');"), []string{"id", "name"},
		func(columns []string, row []dumpValue) error { gotCols = columns; return nil })
	if err != nil || len(gotCols) != 2 {
		t.Fatalf("cols fallback got=%v err=%v", gotCols, err)
	}
	// Case-insensitive VALUES keyword.
	if err := parseInsert([]byte("INSERT INTO `t` (`id`) values (5);"), nil,
		func([]string, []dumpValue) error { return nil }); err != nil {
		t.Fatalf("lowercase values: %v", err)
	}
}

func TestWave2ParseInsertErrors(t *testing.T) {
	cases := []string{
		"INSERT INTO t VALUES (1);",            // no backticks
		"INSERT INTO `t VALUES (1);",           // unterminated backtick
		"INSERT INTO `t` (`id` VALUES (1);",    // missing comma/paren in column list
		"INSERT INTO `t` (`id`) VALU (1);",     // missing VALUES
		"INSERT INTO `t` (`id`) VALUES 1;",     // missing '('
		"INSERT INTO `t` (`id`) VALUES ();",    // empty tuple: value expected
		"INSERT INTO `t` (`id`) VALUES (1 2);", // missing separator after value
		"INSERT INTO `t` (`id`) VALUES (1) x;", // junk after row
		"INSERT INTO `t` (`id`) VALUES ('oops);", // unterminated string
		"INSERT INTO `t` (`id`) VALUES (x'zz');", // bad hex
		"INSERT INTO `t` (`id`) VALUES (x'0');",  // odd-length hex
		"INSERT INTO `t` (`id`) VALUES (0xzz);",  // 0x with no hex digits
	}
	for _, stmt := range cases {
		if err := parseInsert([]byte(stmt), nil, func([]string, []dumpValue) error { return nil }); err == nil {
			t.Errorf("parseInsert(%q) accepted", stmt)
		}
	}
}

func TestWave2ValueParserQuotedEscapes(t *testing.T) {
	p := &valueParser{s: []byte(`'a\0\b\n\r\t\Z\%\_\\\'\"'`), pos: 1}
	v, err := p.quoted()
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{'a', 0, '\b', '\n', '\r', '\t', 0x1a, '\\', '%', '\\', '_', '\\', '\'', '"'}
	if string(v.data) != string(want) {
		t.Fatalf("quoted escapes got %q want %q", v.data, want)
	}
	if v.null {
		t.Fatal("quoted must not be null")
	}
	// Unterminated.
	if _, err := (&valueParser{s: []byte("'abc"), pos: 1}).quoted(); err == nil {
		t.Fatal("unterminated quoted accepted")
	}
	// Trailing backslash at EOF.
	if _, err := (&valueParser{s: []byte("'a\\"), pos: 1}).quoted(); err == nil {
		t.Fatal("dangling backslash accepted")
	}
}

func TestWave2StatementScanner(t *testing.T) {
	var s statementScanner
	if s.feed([]byte("INSERT INTO `t` VALUES ('a;b'")) {
		t.Fatal("semicolon inside string must not end statement")
	}
	if !s.feed([]byte(", 'c\\'d');")) {
		t.Fatal("escaped quote then terminator must end statement")
	}
	var s2 statementScanner
	if s2.feed([]byte("VALUES (1)")) || s2.feed([]byte(";")) != true {
		t.Fatal("plain terminator missed")
	}
}

func TestWave2ImportOrderMissingSchemaEntry(t *testing.T) {
	// Regression: a plan table absent from the target schema used to
	// panic dereferencing a nil *targetTable.
	plans := []tablePlan{data("users"), data("orphan"), data("ticket")}
	schema := targetSchema{
		"users":  {columns: []string{"id"}},
		"ticket": {columns: []string{"id"}, refs: map[string]string{"create_by": "users"}},
	}
	order, err := importOrder(plans, schema)
	if err != nil {
		t.Fatal(err)
	}
	if len(order) != 3 {
		t.Fatalf("order=%v", order)
	}
	// Empty plan and nil schema are fine.
	if order, err := importOrder(nil, nil); err != nil || len(order) != 0 {
		t.Fatalf("empty importOrder order=%v err=%v", order, err)
	}
	// A table with no schema entry but a ref chain via another entry: still ordered.
}

func TestWave2LoadTargetSchemaErrors(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(".*").WillReturnError(errBoom)
	if _, err := loadTargetSchema(db); err == nil || !strings.Contains(err.Error(), "read target schema") {
		t.Fatalf("columns error err=%v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Columns succeed, FK query fails.
	db2, mock2, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	mock2.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows(
		[]string{"table_name", "column_name", "data_type", "extra", "identity"},
	).AddRow("t1", "id", "int", "auto_increment", ""))
	mock2.ExpectQuery(".*").WillReturnError(errBoom)
	if _, err := loadTargetSchema(db2); err == nil || !strings.Contains(err.Error(), "read target foreign keys") {
		t.Fatalf("fk error err=%v", err)
	}
}

func TestWave2LoadTargetSchemaBuildsMap(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows(
		[]string{"table_name", "column_name", "data_type", "extra", "identity"},
	).AddRow("users", "id", "int", "auto_increment", "").
		AddRow("users", "payload", "blob", "", "").
		AddRow("ticket", "id", "bigint", "", "YES").
		AddRow("ticket", "create_by", "int", "", ""))
	mock.ExpectQuery(".*").WillReturnRows(sqlmock.NewRows(
		[]string{"table_name", "column_name", "referenced_table_name"},
	).AddRow("ticket", "create_by", "users"))
	schema, err := loadTargetSchema(db)
	if err != nil {
		t.Fatal(err)
	}
	u := schema["users"]
	if u == nil || len(u.columns) != 2 || !u.binary["payload"] || !u.autoID || !u.has("id") {
		t.Fatalf("users=%+v", u)
	}
	tk := schema["ticket"]
	if tk == nil || !tk.autoID || tk.refs["create_by"] != "users" {
		t.Fatalf("ticket=%+v", tk)
	}
	if self := u.selfRefs("users"); len(self) != 0 {
		t.Fatalf("selfRefs=%v", self)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

var errBoom = &wave2BoomError{}

type wave2BoomError struct{}

func (wave2BoomError) Error() string { return "boom" }

func TestWave2OpenDBDriverMismatch(t *testing.T) {
	// TEST_DB_DRIVER pins the driver; a postgres URL against a mysql pin
	// (and vice versa) must be rejected before any dial.
	t.Setenv("TEST_DB_DRIVER", "mysql")
	t.Setenv("DB_DRIVER", "")
	if _, err := openDB("postgres://u:p@127.0.0.1:1/db"); err == nil ||
		!strings.Contains(err.Error(), "DB_DRIVER selects") {
		t.Fatalf("mismatch err=%v", err)
	}
}
