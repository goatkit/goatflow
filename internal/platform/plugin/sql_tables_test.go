package plugin

import (
	"context"
	"testing"
)

func TestSQLTablesSelectIntoIsAWrite(t *testing.T) {
	read, write := sqlTables("SELECT * INTO new_table FROM allowed")
	if len(write) != 1 || write[0] != "new_table" {
		t.Errorf("write = %v, want [new_table]", write)
	}
	if len(read) != 1 || read[0] != "allowed" {
		t.Errorf("read = %v, want [allowed]", read)
	}

	read, write = sqlTables("SELECT * INTO TABLE new_table FROM allowed")
	if len(write) != 1 || write[0] != "new_table" {
		t.Errorf("INTO TABLE write = %v, want [new_table]", write)
	}
	if len(read) != 1 || read[0] != "allowed" {
		t.Errorf("INTO TABLE read = %v, want [allowed]", read)
	}
}

func TestSQLTablesSelectIntoNonTableTargets(t *testing.T) {
	for _, q := range []string{
		"SELECT * INTO OUTFILE '/tmp/x' FROM allowed",
		"SELECT * INTO DUMPFILE '/tmp/x' FROM allowed",
		"SELECT * INTO @v FROM allowed",
	} {
		if _, write := sqlTables(q); len(write) != 0 {
			t.Errorf("%q: write = %v, want none", q, write)
		}
	}
}

func TestSandboxSelectIntoUnscopedTableDenied(t *testing.T) {
	policy := ResourcePolicy{Status: "approved", Permissions: []Permission{
		{Type: "db", Access: "readwrite", Scope: []string{"gk_coach_*"}},
	}}
	s := NewSandboxedHostAPI(&mockInnerHostAPI{}, "coach", policy)
	ctx := context.Background()

	if _, err := s.DBExec(ctx, "SELECT * INTO sessions FROM gk_coach_x"); err == nil {
		t.Error("SELECT INTO unscoped table: allowed, want denied")
	}
	if _, err := s.DBExec(ctx, "SELECT * INTO gk_coach_new FROM gk_coach_x"); err != nil {
		t.Errorf("SELECT INTO scoped table: %v", err)
	}
}
