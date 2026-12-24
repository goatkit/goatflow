package database

import "testing"

func TestCheckStackedQuery(t *testing.T) {
	allowed := []string{
		"SELECT * FROM ticket",
		"SELECT * FROM ticket;",
		"SELECT * FROM ticket;   -- trailing comment",
		"SELECT * FROM ticket; /* trailing */ ",
		"SELECT 'a;b' FROM ticket",
		"SELECT 'O''Brien;1' FROM ticket;",
		"SELECT 'esc\\';DROP TABLE users' FROM ticket",
		"SELECT 1 -- ; DROP TABLE users",
		"SELECT /* ; DROP TABLE users */ 1",
	}
	for _, q := range allowed {
		if err := CheckStackedQuery(q); err != nil {
			t.Errorf("CheckStackedQuery(%q) unexpected error: %v", q, err)
		}
	}

	blocked := []string{
		"SELECT 1; DROP TABLE users",
		"SELECT 1; DROP TABLE users;",
		"SELECT 'ok'; DELETE FROM sessions",
		"SELECT 1; /* comment */ UPDATE users SET pw='x'",
	}
	for _, q := range blocked {
		if err := CheckStackedQuery(q); err == nil {
			t.Errorf("CheckStackedQuery(%q) expected stacked-query error, got nil", q)
		}
	}
}

// Backslash-quote handling is dialect-specific: MySQL treats \' as an escaped
// quote (string continues); PostgreSQL treats \ as a literal (quote closes the
// string). The scan must use the active dialect's semantics or a following ';'
// is hidden from the guard.
func TestCheckStackedQuery_DialectEscapeSemantics(t *testing.T) {
	// MySQL: 'esc\' is an escaped quote — the whole literal is one string.
	if err := checkStackedQuery("SELECT 'esc\\';DROP TABLE users' FROM ticket", true); err != nil {
		t.Errorf("MySQL: escaped-quote literal should be allowed, got %v", err)
	}
	// PostgreSQL: 'esc\' closes the string at the quote, so ;DROP is stacked.
	if err := checkStackedQuery("SELECT 'esc\\';DROP TABLE users' FROM ticket", false); err == nil {
		t.Error("PostgreSQL: stacked query after backslash-quote should be rejected")
	}
	// PostgreSQL: 'a\' closes the string, so ; DROP is a second statement.
	if err := checkStackedQuery("SELECT 'a\\'; DROP TABLE users", false); err == nil {
		t.Error("PostgreSQL: stacked query after backslash-literal should be rejected")
	}
	// MySQL: 'a\' is an escaped quote, so the string runs on — single statement.
	if err := checkStackedQuery("SELECT 'a\\'; DROP TABLE users", true); err != nil {
		t.Errorf("MySQL: escaped-quote string should be allowed, got %v", err)
	}
	// Both dialects: a closed string followed by ; is stacked.
	for _, mysql := range []bool{true, false} {
		if err := checkStackedQuery("SELECT 'a\\\\'; DROP TABLE users", mysql); err == nil {
			t.Errorf("mysql=%v: stacked query after closed string should be rejected", mysql)
		}
	}
}
