package database

import (
	"fmt"
	"strings"
)

// sqlKeywords are the leading keywords that mark a string as a SQL query.
// Used by IsSQLQuery, the heuristic the lint rule uses to decide whether a
// fmt.Sprintf format string warrants inspection. Mirrors the implicit pattern
// used throughout the codebase — no new heuristic invented here.
var sqlKeywords = []string{
	"SELECT", "INSERT", "UPDATE", "DELETE", "MERGE",
	"WITH", "CREATE", "ALTER", "DROP",
}

// IsSQLQuery returns true if the string looks like a SQL query — i.e. its
// first non-whitespace token is a SQL DML/DDL keyword. Used by the gk-lint
// sql-sprintf rule to decide whether a fmt.Sprintf format string warrants
// inspection, and safe to call on arbitrary input.
func IsSQLQuery(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return false
	}
	upper := strings.ToUpper(trimmed)
	for _, kw := range sqlKeywords {
		if upper == kw || strings.HasPrefix(upper, kw+" ") || strings.HasPrefix(upper, kw+"\t") || strings.HasPrefix(upper, kw+"\n") {
			return true
		}
		// WITH (…) and SELECT/INSERT/UPDATE/DELETE may be followed by a paren
		// in some dialects, but the common case is keyword + whitespace.
	}
	return false
}

// CheckStackedQuery returns an error if the query contains more than one
// statement separated by ';' outside of a string literal — the most common
// SQL injection pattern (e.g. "SELECT ... ; DROP TABLE users").
//
// CheckStackedQuery rejects SQL containing multiple statements separated by ';'.
//
// The scan tracks single-quoted string literals (with both '' and \' escapes),
// -- line comments, and /* ... */ block comments. A single trailing ';' followed
// only by whitespace or comments is accepted; any non-whitespace token after an
// unquoted ';' is flagged as a stacked query.
func CheckStackedQuery(query string) error {
	return checkStackedQuery(query, IsMySQL())
}

func checkStackedQuery(query string, mysqlEscapes bool) error {
	inString := false

	for i := 0; i < len(query); i++ {
		c := query[i]

		if inString {
			// Backslash escapes a quote only under MySQL's default string
			// semantics. PostgreSQL (standard_conforming_strings=on, the
			// default since 9.1) treats backslash as a literal, so 'a\'
			// closes the string there; applying MySQL escapes on the
			// PostgreSQL path would hide a following ';' from the scan.
			if mysqlEscapes && c == '\\' && i+1 < len(query) {
				i++
				continue
			}
			if c == '\'' {
				if i+1 < len(query) && query[i+1] == '\'' {
					i++
					continue
				}
				inString = false
			}
			continue
		}

		// Skip -- line comments
		if c == '-' && i+1 < len(query) && query[i+1] == '-' {
			i += 2
			for i < len(query) && query[i] != '\n' {
				i++
			}
			continue
		}

		// Skip /* ... */ block comments
		if c == '/' && i+1 < len(query) && query[i+1] == '*' {
			i += 2
			for i+1 < len(query) && !(query[i] == '*' && query[i+1] == '/') {
				i++
			}
			i++
			continue
		}

		switch c {
		case '\'':
			inString = true
		case ';':
			if hasTrailingSQLTokens(query[i+1:]) {
				return fmt.Errorf("stacked query detected: multiple statements separated by ';'")
			}
			return nil
		}
	}
	return nil
}

func hasTrailingSQLTokens(tail string) bool {
	for i := 0; i < len(tail); i++ {
		c := tail[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			continue
		}
		if c == '-' && i+1 < len(tail) && tail[i+1] == '-' {
			i += 2
			for i < len(tail) && tail[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(tail) && tail[i+1] == '*' {
			i += 2
			for i+1 < len(tail) && !(tail[i] == '*' && tail[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		return true
	}
	return false
}
