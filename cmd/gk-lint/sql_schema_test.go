package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeMigration(t *testing.T, dir, driver, name, content string) {
	t.Helper()
	sub := filepath.Join(dir, driver)
	if err := os.MkdirAll(sub, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSQLSchemaKeepsOnlyWhatBothDriversDefine(t *testing.T) {
	dir := t.TempDir()
	writeMigration(t, dir, "mysql", "000001_base.up.sql", `
-- a leading comment
CREATE TABLE `+"`users`"+` (
  `+"`id`"+` int NOT NULL,
  `+"`login`"+` varchar(200) NOT NULL,
  `+"`pw`"+` varchar(255) DEFAULT NULL,
  PRIMARY KEY (`+"`id`"+`)
) ENGINE=InnoDB;
CREATE TABLE `+"`shared`"+` (`+"`id`"+` int, `+"`a`"+` varchar(1), `+"`b`"+` varchar(2));
CREATE TABLE `+"`only_mysql`"+` (`+"`id`"+` int);
CREATE TABLE `+"`tmp`"+` (`+"`id`"+` int);
`)
	writeMigration(t, dir, "postgres", "000001_base.up.sql", `
CREATE TABLE users (id SERIAL, login VARCHAR(200), pw VARCHAR(255), extra VARCHAR(10));
CREATE TABLE shared (id INT, a VARCHAR(1), c VARCHAR(3));
CREATE TABLE only_pg (id INT);
CREATE TABLE tmp (id INT);
`)
	writeMigration(t, dir, "mysql", "000002_alter.up.sql", `
ALTER TABLE users ADD COLUMN email VARCHAR(200);
ALTER TABLE users DROP COLUMN pw;
ALTER TABLE shared CHANGE COLUMN a a2 VARCHAR(1);
ALTER TABLE users ADD INDEX idx_login (login);
DROP TABLE tmp;
`)
	writeMigration(t, dir, "postgres", "000002_alter.up.sql", `
ALTER TABLE users ADD COLUMN email VARCHAR(200);
ALTER TABLE shared ADD COLUMN c2 VARCHAR(1);
`)

	schema, err := loadSQLSchema(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(schema) != 2 {
		t.Fatalf("shared tables = %v, want users and shared only", schema)
	}
	users := schema["users"]
	for col := range users {
		if col != "id" && col != "login" && col != "email" {
			t.Errorf("users has unexpected column %q (schema %v)", col, users)
		}
	}
	if len(users) != 3 {
		t.Errorf("users columns = %v, want id, login, email", users)
	}
	shared := schema["shared"]
	if len(shared) != 1 || !shared["id"] {
		t.Errorf("shared columns = %v, want id only (a renamed on MySQL, c/c2 MySQL-only)", shared)
	}

	// A driver without migrations is an error, not an empty schema.
	oneDriver := t.TempDir()
	writeMigration(t, oneDriver, "mysql", "000001.up.sql", "CREATE TABLE t (id INT);")
	if _, err := loadSQLSchema(oneDriver); err == nil {
		t.Error("loadSQLSchema without a postgres directory: no error")
	}
}

func TestApplyMigrationDDL(t *testing.T) {
	cols := func(names ...string) map[string]bool {
		m := make(map[string]bool, len(names))
		for _, n := range names {
			m[n] = true
		}
		return m
	}
	schema := sqlSchema{"t": cols("id", "a", "b", "c", "d")}

	applyMigration(schema, "ALTER TABLE t DROP COLUMN b;")
	if schema["t"]["b"] {
		t.Error("DROP COLUMN did not remove the column")
	}
	applyMigration(schema, "ALTER TABLE t CHANGE COLUMN a z VARCHAR(1);")
	if schema["t"]["a"] || !schema["t"]["z"] {
		t.Errorf("CHANGE COLUMN: %v", schema["t"])
	}
	applyMigration(schema, "ALTER TABLE t RENAME COLUMN c TO cc;")
	if schema["t"]["c"] || !schema["t"]["cc"] {
		t.Errorf("RENAME COLUMN: %v", schema["t"])
	}
	applyMigration(schema, "ALTER TABLE t ADD COLUMN e INT;")
	if !schema["t"]["e"] {
		t.Error("ADD COLUMN did not add the column")
	}
	applyMigration(schema, "ALTER TABLE t ADD CONSTRAINT fk FOREIGN KEY (e) REFERENCES users (id);")
	if schema["t"]["fk"] || schema["t"]["CONSTRAINT"] {
		t.Error("ADD CONSTRAINT was read as a column")
	}
	// A commented-out statement is not a change.
	applyMigration(schema, "-- ALTER TABLE t ADD COLUMN ghost INT;")
	if schema["t"]["ghost"] {
		t.Error("a commented statement changed the schema")
	}
	// ALTER and DROP for a table the schema does not know are no-ops.
	applyMigration(schema, "ALTER TABLE missing ADD COLUMN x INT;")
	applyMigration(schema, "DROP TABLE missing;")

	applyMigration(schema, "CREATE TABLE u (id INT, PRIMARY KEY (id), KEY k (id), name VARCHAR(1) DEFAULT ',');")
	if len(schema["u"]) != 2 || !schema["u"]["id"] || !schema["u"]["name"] {
		t.Errorf("CREATE TABLE columns = %v, want id and name", schema["u"])
	}
	applyMigration(schema, "DROP TABLE t;")
	if _, ok := schema["t"]; ok {
		t.Error("DROP TABLE did not remove the table")
	}
}

func TestBalancedParensAndSplitTopLevel(t *testing.T) {
	if got := balancedParens("f(a,(b,c),d)", 1); got != "a,(b,c),d" {
		t.Errorf("balancedParens = %q", got)
	}
	if got := balancedParens("f('(' )", 1); got != "'(' " {
		t.Errorf("balancedParens with a quoted paren = %q", got)
	}
	if got := balancedParens("f(a", 1); got != "a" {
		t.Errorf("unbalanced balancedParens = %q", got)
	}
	got := splitTopLevel("a,fn(b,c),'x,y',d", ',')
	want := []string{"a", "fn(b,c)", "'x,y'", "d"}
	if len(got) != len(want) {
		t.Fatalf("splitTopLevel = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("splitTopLevel[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestInsideFunctionWithFrom(t *testing.T) {
	cases := []struct {
		before string
		want   bool
	}{
		{"SELECT EXTRACT(YEAR ", true},
		{"SELECT TRIM(BOTH ", true},
		{"SELECT SUBSTRING(x FROM 1 ", true},
		{"SELECT COUNT(", false},
		{"SELECT * ", false},
		{"SELECT fn(g(", false},
	}
	for _, tc := range cases {
		if got := insideFunctionWithFrom(tc.before); got != tc.want {
			t.Errorf("insideFunctionWithFrom(%q) = %v, want %v", tc.before, got, tc.want)
		}
	}
}

func TestIsSQLStatementText(t *testing.T) {
	cases := []struct {
		code string
		want bool
	}{
		{"SELECT * FROM t", true},
		{"select * from t", true},
		{"DELETE FROM t WHERE id = 1", true},
		{"FROM t JOIN u ON 1 = 1", true},
		{"Delete search from history", false}, // a sentence starts capitalised
		{"Hello world", false},
		{"update failed", false},
	}
	for _, tc := range cases {
		if got := isSQLStatementText(tc.code); got != tc.want {
			t.Errorf("isSQLStatementText(%q) = %v, want %v", tc.code, got, tc.want)
		}
	}
}

func TestCheckSQLSchemaVerdicts(t *testing.T) {
	schema := sqlSchema{"users": map[string]bool{"id": true, "login": true, "pw": true}}
	kinds := func(findings []sqlSchemaFinding) [][2]string {
		out := make([][2]string, 0, len(findings))
		for _, f := range findings {
			out = append(out, [2]string{f.kind, f.detail})
		}
		return out
	}
	cases := []struct {
		sql  string
		want [][2]string
	}{
		{"SELECT * FROM users WHERE login = ?", nil},
		{"SELECT * FROM ghosts", [][2]string{{"sql-unknown-table", "ghosts"}}},
		// The same unknown table twice is reported once.
		{"SELECT * FROM ghosts g1 JOIN ghosts g2 ON 1 = 1", [][2]string{{"sql-unknown-table", "ghosts"}}},
		{"INSERT INTO users (login, nope) VALUES (?, ?)", [][2]string{{"sql-unknown-column", "users.nope"}}},
		{"INSERT IGNORE INTO users (login) VALUES (?)", nil},
		{"INSERT INTO users VALUES (1)", nil}, // no column list to check
		{"UPDATE users SET pw = ? WHERE id = ?", nil},
		{"UPDATE users SET bogus = 1", [][2]string{{"sql-unknown-column", "users.bogus"}}},
		{"UPDATE users u SET u.pw = ?", nil}, // alias, qualified column
		{"Delete search from history", nil},  // prose, not a statement
		{"delete from ghosts", [][2]string{{"sql-unknown-table", "ghosts"}}},
		{"WITH x AS (SELECT 1 FROM ghosts) SELECT * FROM x", [][2]string{{"sql-unknown-table", "ghosts"}}},
		{"SELECT COUNT(*) FROM schema_migrations", nil}, // system table
		{"SELECT * FROM pg_class", nil},                 // driver catalogue
		{"SELECT EXTRACT(YEAR FROM d) FROM users", nil}, // FROM inside EXTRACT(
	}
	for _, tc := range cases {
		got := kinds(checkSQLSchema(schema, tc.sql))
		if len(got) != len(tc.want) {
			t.Errorf("checkSQLSchema(%q) = %v, want %v", tc.sql, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("checkSQLSchema(%q)[%d] = %v, want %v", tc.sql, i, got[i], tc.want[i])
			}
		}
	}
}
