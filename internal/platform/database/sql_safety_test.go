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
