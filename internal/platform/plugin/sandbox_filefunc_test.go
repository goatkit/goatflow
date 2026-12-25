package plugin

import (
	"context"
	"testing"
)

// Even a readwrite grant on every table must not let a plugin read or
// write files outside the database.
func TestSandbox_RejectsPrivilegedFileFunctions(t *testing.T) {
	policy := ResourcePolicy{Status: "approved", Permissions: []Permission{
		{Type: "db", Access: "readwrite"},
	}}
	ctx := context.Background()
	rejected := []string{
		"SELECT LOAD_FILE('/etc/passwd')",
		"SELECT pg_read_file('/etc/passwd')",
		"SELECT pg_read_binary_file('/etc/passwd')",
		"SELECT * FROM pg_ls_dir('/')",
		"SELECT lo_import('/etc/passwd')",
		"SELECT * FROM ticket INTO OUTFILE '/tmp/x'",
		"SELECT * FROM ticket INTO DUMPFILE '/tmp/x'",
		"LOAD DATA INFILE '/tmp/x' INTO TABLE ticket",
		"SELECT LOAD_FILE('/etc/passwd') /* comment */",
	}
	for _, q := range rejected {
		inner := &mockInnerHostAPI{}
		if _, err := NewSandboxedHostAPI(inner, "p", policy).DBQuery(ctx, q); err == nil {
			t.Errorf("DBQuery %q: expected rejection, got nil", q)
		}
		if _, err := NewSandboxedHostAPI(inner, "p", policy).DBExec(ctx, q); err == nil {
			t.Errorf("DBExec %q: expected rejection, got nil", q)
		}
		if inner.queryCalls != 0 || inner.execCalls != 0 {
			t.Errorf("%q reached the inner host API", q)
		}
	}
	// The words inside a string literal are data, not a file access.
	if _, err := NewSandboxedHostAPI(&mockInnerHostAPI{}, "p", policy).DBQuery(ctx, "SELECT 'LOAD_FILE(/etc/passwd)' FROM ticket"); err != nil {
		t.Errorf("string literal naming LOAD_FILE rejected: %v", err)
	}
}
