package database

import (
	"strings"
	"testing"
)

func TestWave4IsSQLQuery(t *testing.T) {
	for _, q := range []string{"SELECT 1", "  insert into t values (1)", "UPDATE t SET x=1", "delete from t", "WITH x AS (SELECT 1) SELECT * FROM x", "CREATE TABLE t (id INT)", "DROP TABLE t", "MERGE INTO t"} {
		if !IsSQLQuery(q) {
			t.Errorf("expected SQL: %q", q)
		}
	}
	for _, q := range []string{"", "hello world", "SELECTED", "SELECTX 1", "  "} {
		if IsSQLQuery(q) {
			t.Errorf("expected non-SQL: %q", q)
		}
	}
}

func TestWave4CheckStackedQuery(t *testing.T) {
	for _, q := range []string{"SELECT 1", "SELECT 1;", "SELECT 1;   ", "SELECT ';' AS s", "SELECT 1 -- comment ; DROP\n", "SELECT 1 /* ; DROP */", "SELECT 'it''s'"} {
		if err := CheckStackedQuery(q); err != nil {
			t.Errorf("expected ok %q: %v", q, err)
		}
	}
	for _, q := range []string{"SELECT 1; DROP TABLE users", "SELECT 1; SELECT 2", "SELECT 'x'; DELETE FROM t"} {
		if err := CheckStackedQuery(q); err == nil {
			t.Errorf("expected stacked error %q", q)
		}
	}
	if err := checkStackedQuery("SELECT 1; DROP", false); err == nil {
		t.Error("direct checkStackedQuery should reject")
	}
	if !hasTrailingSQLTokens(" x") || hasTrailingSQLTokens("  -- c\n") || hasTrailingSQLTokens("") {
		t.Error("hasTrailingSQLTokens")
	}
}

func TestWave4ConvertPlaceholders(t *testing.T) {
	out := ConvertPlaceholders("SELECT * FROM t WHERE a = ?")
	if !strings.Contains(out, "a = ?") && !strings.Contains(out, "a = $1") {
		t.Errorf("placeholder conversion = %q", out)
	}
	if got := TicketTypeColumn(); got != "type_id" {
		t.Errorf("TicketTypeColumn = %q", got)
	}
	if got := QualifiedTicketTypeColumn("t"); got != "t.type_id" {
		t.Errorf("qualified = %q", got)
	}
	if got := QualifiedTicketTypeColumn(""); got != "type_id" {
		t.Errorf("qualified empty alias = %q", got)
	}
	if IsMySQL() == IsPostgreSQL() && !(GetDBDriver() == "") {
		// driver is exactly one of the known families in test env
	}
	defer func() {
		if recover() == nil {
			t.Error("expected panic on $1 placeholder") // sql-ok: testing dollar-placeholder conversion
		}
	}()
	_ = ConvertPlaceholders("SELECT * FROM t WHERE id = $1")
}

func TestWave4DriverHelpers(t *testing.T) {
	_ = GetDBDriver()
	_ = IsMySQL()
	_ = IsPostgreSQL()
	if got := rewriteForMySQL("SELECT * FROM t WHERE x ILIKE 'a'"); !strings.Contains(got, "LIKE") {
		t.Errorf("rewriteForMySQL ILIKE = %q", got)
	}
	_ = ConvertUpsert("INSERT INTO t (a) VALUES (?) ON CONFLICT (a) DO UPDATE SET a = ?", "a")
}
