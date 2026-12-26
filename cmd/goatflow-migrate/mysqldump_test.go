package main

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeGzippedDumpFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.sql.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := gzip.NewWriter(f)
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeDumpFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.sql")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func collectRows(t *testing.T, d *mysqlDump, table string) ([]string, [][]dumpValue) {
	t.Helper()
	var cols []string
	var rows [][]dumpValue
	err := d.rows(table, func(columns []string, row []dumpValue) error {
		if cols == nil {
			cols = columns
		}
		rows = append(rows, row)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return cols, rows
}

func dumpValueString(v dumpValue) string {
	if v.null {
		return "<NULL>"
	}
	return string(v.data)
}

func TestOpenMySQLDumpIndexesTablesAndRows(t *testing.T) {
	path := writeDumpFile(t, strings.Join([]string{
		"CREATE TABLE `t` (",
		"  `id` int NOT NULL,",
		"  `name` varchar(10) DEFAULT NULL,",
		"  PRIMARY KEY (`id`)",
		") ENGINE=InnoDB;",
		"INSERT INTO `t` VALUES (1,'one'),(2,'two');",
		// mariadb-dump 11 style: one row per line, statement spans lines.
		"INSERT INTO `t` (`id`, `name`) VALUES",
		"\t(3,'three');",
		"",
	}, "\n"))
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if !strings.Contains(d.describe(), path) {
		t.Errorf("describe = %q", d.describe())
	}
	tables := d.tables()
	tt, ok := tables["t"]
	if !ok {
		t.Fatalf("tables = %v", tables)
	}
	if len(tt.columns) != 2 || tt.columns[0] != "id" || tt.columns[1] != "name" {
		t.Errorf("columns = %v", tt.columns)
	}

	n, err := d.count("t")
	if err != nil || n != 3 {
		t.Errorf("count = %d, %v", n, err)
	}

	cols, rows := collectRows(t, d, "t")
	if len(cols) != 2 || len(rows) != 3 {
		t.Fatalf("cols = %v, rows = %v", cols, rows)
	}
	want := [][]string{
		{"1", "one"},
		{"2", "two"},
		{"3", "three"},
	}
	for i, row := range rows {
		got := []string{dumpValueString(row[0]), dumpValueString(row[1])}
		if got[0] != want[i][0] || got[1] != want[i][1] {
			t.Errorf("row %d = %v, want %v", i, got, want[i])
		}
	}

	// A table the dump does not hold yields nothing.
	if n, err := d.count("missing"); err != nil || n != 0 {
		t.Errorf("count(missing) = %d, %v", n, err)
	}
}

func TestOpenMySQLDumpWithoutCreateTable(t *testing.T) {
	path := writeDumpFile(t, "INSERT INTO `x` (`id`, `v`) VALUES (1,'a'),(2,'b');\n")
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	// The column list of a --no-create-info dump comes from its INSERTs.
	cols, rows := collectRows(t, d, "x")
	if len(cols) != 2 || cols[0] != "id" || cols[1] != "v" || len(rows) != 2 {
		t.Errorf("cols = %v, rows = %d", cols, len(rows))
	}
}

func TestOpenMySQLDumpGzipped(t *testing.T) {
	path := writeGzippedDumpFile(t, strings.Join([]string{
		"CREATE TABLE `t` (",
		"  `id` int NOT NULL,",
		"  `name` varchar(10) DEFAULT NULL,",
		"  PRIMARY KEY (`id`)",
		") ENGINE=InnoDB;",
		"INSERT INTO `t` VALUES (1,'one'),(2,'two');",
		"INSERT INTO `t` (`id`, `name`) VALUES",
		"\t(3,'three');",
		"",
	}, "\n"))
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	// The temp decompression file is recorded while open and removed on Close.
	if d.tmpPath == "" {
		t.Fatal("gzip dump: tmpPath is empty")
	}
	if !strings.Contains(d.describe(), path) {
		t.Errorf("describe = %q, want operator path %q", d.describe(), path)
	}
	if n, err := d.count("t"); err != nil || n != 3 {
		t.Errorf("count = %d, %v", n, err)
	}
	cols, rows := collectRows(t, d, "t")
	if len(cols) != 2 || len(rows) != 3 {
		t.Fatalf("cols = %v, rows = %v", cols, rows)
	}
	want := [][]string{{"1", "one"}, {"2", "two"}, {"3", "three"}}
	for i, row := range rows {
		got := []string{dumpValueString(row[0]), dumpValueString(row[1])}
		if got[0] != want[i][0] || got[1] != want[i][1] {
			t.Errorf("row %d = %v, want %v", i, got, want[i])
		}
	}
	tmpPath := d.tmpPath
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tmpPath); !os.IsNotExist(err) {
		t.Errorf("temp decompression file %s still exists after Close (stat err = %v)", tmpPath, err)
	}
}

func TestOpenMySQLDumpGzippedWithoutCreateTable(t *testing.T) {
	path := writeGzippedDumpFile(t, "INSERT INTO `x` (`id`, `v`) VALUES (1,'a'),(2,'b');\n")
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	cols, rows := collectRows(t, d, "x")
	if len(cols) != 2 || cols[0] != "id" || cols[1] != "v" || len(rows) != 2 {
		t.Errorf("cols = %v, rows = %d", cols, len(rows))
	}
}

func TestOpenMySQLDumpGzipContentWinsOverExtension(t *testing.T) {
	// Magic bytes are authoritative: gzip content in a .sql file is
	// decompressed, not treated as plain SQL.
	path := filepath.Join(t.TempDir(), "dump.sql")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := gzip.NewWriter(f)
	if _, err := w.Write([]byte("INSERT INTO `x` (`id`) VALUES (7);\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if n, err := d.count("x"); err != nil || n != 1 {
		t.Errorf("count = %d, %v", n, err)
	}
}

func TestOpenMySQLDumpGzExtensionNotGzip(t *testing.T) {
	// Plain SQL named .gz is a misnamed file, not a plain dump.
	path := filepath.Join(t.TempDir(), "dump.sql.gz")
	if err := os.WriteFile(path, []byte("INSERT INTO `x` (`id`) VALUES (1);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openMySQLDump(path); err == nil || !strings.Contains(err.Error(), "not gzip-compressed") {
		t.Errorf("plain SQL with .gz extension: %v", err)
	}
}

func TestOpenMySQLDumpCorruptGzip(t *testing.T) {
	// Valid gzip header, then garbage: decompression must fail loudly,
	// not silently index zero tables.
	path := filepath.Join(t.TempDir(), "corrupt.sql.gz")
	if err := os.WriteFile(path, append([]byte{0x1f, 0x8b, 0x08, 0x00}, []byte("not a gzip stream")...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openMySQLDump(path); err == nil {
		t.Error("corrupt gzip: expected error, got nil (would index zero tables)")
	}
	// Truncated valid gzip stream.
	path = filepath.Join(t.TempDir(), "truncated.sql.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := gzip.NewWriter(f)
	if _, err := w.Write([]byte("INSERT INTO `x` (`id`) VALUES (1);\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data[:len(data)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openMySQLDump(path); err == nil {
		t.Error("truncated gzip: expected error, got nil (would index zero tables)")
	}
}
func TestOpenMySQLDumpErrors(t *testing.T) {
	if _, err := openMySQLDump(filepath.Join(t.TempDir(), "missing.sql")); err == nil {
		t.Error("missing dump file: no error")
	}
	if _, err := openMySQLDump(writeDumpFile(t, "INSERT INTO `unclosed VALUES (1);\n")); err == nil ||
		!strings.Contains(err.Error(), "malformed INSERT") {
		t.Errorf("INSERT with an unterminated identifier: %v", err)
	}
	if _, err := openMySQLDump(writeDumpFile(t, "INSERT INTO `t` VALUES\n(1,")); err == nil ||
		!strings.Contains(err.Error(), "ends inside an INSERT") {
		t.Errorf("dump ending mid-INSERT: %v", err)
	}
}

func TestRowsDetectsColumnCountMismatch(t *testing.T) {
	path := writeDumpFile(t, "CREATE TABLE `t` (\n`id` int,\n`name` varchar(2)\n);\nINSERT INTO `t` VALUES (1,'a','b');\n")
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	err = d.rows("t", func([]string, []dumpValue) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "row has 3 values for 2 columns") {
		t.Errorf("mismatched row: %v", err)
	}
}

func TestRowsWithoutCreateTableAndColumnList(t *testing.T) {
	path := writeDumpFile(t, "INSERT INTO `t` VALUES (1);\n")
	d, err := openMySQLDump(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	err = d.rows("t", func([]string, []dumpValue) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "no CREATE TABLE for `t` and its INSERT names no columns") {
		t.Errorf("column-less INSERT: %v", err)
	}
}

func TestBacktickName(t *testing.T) {
	cases := []struct {
		in   string
		name string
		ok   bool
	}{
		{"`abc` x", "abc", true},
		{"`a`b` c", "a", true}, // only the first pair delimits the identifier
		{"abc", "", false},
		{"`unterminated", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		name, ok := backtickName([]byte(tc.in))
		if name != tc.name || ok != tc.ok {
			t.Errorf("backtickName(%q) = %q, %v", tc.in, name, ok)
		}
	}
}

func TestStatementScanner(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"SELECT 1;", true},
		{"SELECT ';'", false},
		{"SELECT ';';", true},
		{"a\\'; b", false}, // the backslash escapes the quote, the ; stays inside
		{"no terminator", false},
	}
	for _, tc := range cases {
		s := statementScanner{}
		if got := s.feed([]byte(tc.in)); got != tc.want {
			t.Errorf("statementScanner.feed(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func parseOneRow(t *testing.T, stmt string) ([]string, []dumpValue) {
	t.Helper()
	var cols []string
	var row []dumpValue
	err := parseInsert([]byte(stmt), nil, func(columns []string, r []dumpValue) error {
		cols, row = columns, r
		return nil
	})
	if err != nil {
		t.Fatalf("parseInsert(%q): %v", stmt, err)
	}
	return cols, row
}

func TestParseInsertValues(t *testing.T) {
	stmt := "INSERT INTO `t` (`id`, `v`) VALUES (1, NULL), (2, 'a\\'b'), (3, 0x4142), (4, x'4344'), (5, _binary 'e'), (6, 'f\\0g\\nh\\%i');"
	cols, rows := func() ([]string, [][]dumpValue) {
		var c []string
		var all [][]dumpValue
		err := parseInsert([]byte(stmt), nil, func(columns []string, r []dumpValue) error {
			if c == nil {
				c = columns
			}
			all = append(all, r)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return c, all
	}()
	if len(cols) != 2 || cols[0] != "id" || cols[1] != "v" {
		t.Fatalf("columns = %v", cols)
	}
	if len(rows) != 6 {
		t.Fatalf("rows = %d, want 6", len(rows))
	}
	if string(rows[0][0].data) != "1" || !rows[0][1].null {
		t.Errorf("row 0 = %v, %v", rows[0][0], rows[0][1])
	}
	if got := string(rows[1][1].data); got != "a'b" {
		t.Errorf("escaped quote = %q", got)
	}
	if got := string(rows[2][1].data); got != "AB" {
		t.Errorf("0x hex = %q", got)
	}
	if got := string(rows[3][1].data); got != "CD" {
		t.Errorf("x'' hex = %q", got)
	}
	if got := string(rows[4][1].data); got != "e" {
		t.Errorf("_binary introducer = %q", got)
	}
	want := "f\x00g\nh\\%i"
	if got := string(rows[5][1].data); got != want {
		t.Errorf("escapes = %q, want %q", got, want)
	}
}

func TestParseInsertQuotedEscapes(t *testing.T) {
	stmt := "INSERT INTO `t` VALUES ('\\0\\b\\n\\r\\t\\Z\\\\''dou''ble');"
	_, row := parseOneRow(t, stmt)
	want := "\x00\b\n\r\t\x1a\\'dou'ble"
	if got := string(row[0].data); got != want {
		t.Errorf("escapes = %q, want %q", got, want)
	}
}

func TestParseInsertErrors(t *testing.T) {
	cases := []struct{ stmt, want string }{
		{"INSERT INTO t VALUES (1);", "malformed INSERT"},
		{"INSERT INTO `t` (id) VALUES (1);", "column name expected"},
		{"INSERT INTO `t` SET (1);", "VALUES expected"},
		{"INSERT INTO `t` VALUES (1) (2);", "',' or ';' expected after row"},
		{"INSERT INTO `t` VALUES ('abc", "unterminated string"},
		{"INSERT INTO `t` VALUES (0x4);", "hex literal"},
		{"INSERT INTO `t` VALUES (1", "',' or ')' expected after value"},
	}
	for _, tc := range cases {
		err := parseInsert([]byte(tc.stmt), nil, func([]string, []dumpValue) error { return nil })
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("parseInsert(%q) = %v, want %q", tc.stmt, err, tc.want)
		}
	}
}
